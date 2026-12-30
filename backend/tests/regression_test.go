package tests

import (
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"

	"apex/backend/internal/contracts"
	"apex/backend/internal/domain"
)

func drainOutbox(t *testing.T, h *harness) {
	t.Helper()
	for i := 0; i < 100; i++ {
		if syncNow(t, h) == 0 {
			return
		}
	}
	t.Fatal("outbox did not drain after 100 sync rounds")
}

func pendingOutboxCount(t *testing.T, h *harness) int {
	t.Helper()
	var n int
	if err := h.edgeSrv.Service.DB.QueryRowContext(context.Background(),
		`SELECT COUNT(*) FROM outbox WHERE delivered_at IS NULL`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// Submit is documented as idempotent per sitting: retries after a lost response
// (same or new submission_id, including after an edge restart) return the stored
// receipt. Reusing a submission_id on another sitting is a clean conflict, not a 500.
func TestSubmitIdempotencyContract(t *testing.T) {
	h := newHarness(t, "")
	sittingID := uuid.NewString()
	code := "CODE-SUB-IDEM-" + uuid.NewString()
	token := uuid.NewString()
	h.provision(sittingID, code, token)
	c := newCandidate(t, h, sittingID, token, filepath.Join(h.dir, "sub-idem.json"))
	c.authenticate(code)
	c.typeAnswer(testQuestion(1), "v1", true)
	c.typeAnswer(testQuestion(2), "v2", true)

	r1 := c.submit()
	req2 := contracts.SubmitRequest{
		SubmissionID: uuid.NewString(), SittingID: sittingID, Epoch: 1,
		ClientToken: c.clientToken, FinalSeq: 2, ClientTime: contracts.UTCNow(),
	}
	status, body := h.do(http.MethodPost, h.edgeURL()+"/api/v1/sittings/"+sittingID+"/submit", req2, h.sebHeaders(c.clientToken))
	if status != http.StatusOK {
		t.Fatalf("submit retry with a different submission_id returned %d, want 200: %s", status, string(body))
	}
	r2 := decode[contracts.Receipt](t, body)
	if r2 != r1 {
		t.Fatalf("idempotent retry changed receipt: got %+v want %+v", r2, r1)
	}

	h.restartEdge()
	status, body = h.do(http.MethodPost, h.edgeURL()+"/api/v1/sittings/"+sittingID+"/submit",
		contracts.SubmitRequest{
			SubmissionID: uuid.NewString(), SittingID: sittingID, Epoch: 1,
			ClientToken: c.clientToken, FinalSeq: 2, ClientTime: contracts.UTCNow(),
		}, h.sebHeaders(c.clientToken))
	if status != http.StatusOK || decode[contracts.Receipt](t, body) != r1 {
		t.Fatalf("submit retry after edge restart failed: status=%d body=%s", status, string(body))
	}

	// A submission_id already used by sitting A must not collide with a 500 on sitting B.
	sittingB := uuid.NewString()
	codeB := "CODE-SUB-IDEM-B-" + uuid.NewString()
	tokenB := uuid.NewString()
	h.provision(sittingB, codeB, tokenB)
	cB := newCandidate(t, h, sittingB, tokenB, filepath.Join(h.dir, "sub-idem-b.json"))
	cB.authenticate(codeB)
	cB.typeAnswer(testQuestion(1), "b1", true)
	status, _ = h.do(http.MethodPost, h.edgeURL()+"/api/v1/sittings/"+sittingB+"/submit",
		contracts.SubmitRequest{
			SubmissionID: r1.SubmissionID, SittingID: sittingB, Epoch: 1,
			ClientToken: cB.clientToken, FinalSeq: 1, ClientTime: contracts.UTCNow(),
		}, h.sebHeaders(cB.clientToken))
	if status != http.StatusConflict {
		t.Fatalf("reusing submission_id on another sitting returned %d, want 409", status)
	}

	var subs, receiptOutbox int
	_ = h.edgeSrv.Service.DB.QueryRowContext(context.Background(),
		`SELECT COUNT(*) FROM submissions WHERE sitting_id = ?`, sittingID).Scan(&subs)
	_ = h.edgeSrv.Service.DB.QueryRowContext(context.Background(),
		`SELECT COUNT(*) FROM outbox WHERE item_type = 'receipt' AND json_extract(payload_json, '$.sitting_id') = ?`,
		sittingID).Scan(&receiptOutbox)
	if subs != 1 || receiptOutbox != 1 {
		t.Fatalf("expected exactly 1 submission and 1 receipt outbox item, got subs=%d outbox=%d", subs, receiptOutbox)
	}
}

// An unknown future schema_version must be quarantined with unknown_schema_version
// (kept verbatim, including fields v1 does not know), never dropped with HTTP 400.
func TestEventUnknownSchemaVersionQuarantinedWithRawPayload(t *testing.T) {
	h := newHarness(t, "")
	sittingID := uuid.NewString()
	code := "CODE-EV-VER-" + uuid.NewString()
	token := uuid.NewString()
	h.provision(sittingID, code, token)
	c := newCandidate(t, h, sittingID, token, filepath.Join(h.dir, "ev-ver.json"))
	c.authenticate(code)

	ev1 := testEvent(sittingID, 1, "camera_started")
	ev2ID := uuid.NewString()
	ev2 := map[string]any{
		"event_id": ev2ID, "event_type": "future_event", "schema_version": 2,
		"category": "observation", "institution_id": institution, "exam_session_id": sessionID,
		"sitting_id": sittingID, "epoch": 1, "source": "candidate_runtime",
		"occurred_at": contracts.UTCNow(), "payload": map[string]any{"note": "from the future"},
		"v2_only_field": "must-survive-in-quarantine",
	}
	batch := map[string]any{
		"batch_id": uuid.NewString(), "sitting_id": sittingID, "client_token": token,
		"events": []any{ev1, ev2},
	}
	status, body := h.do(http.MethodPost, h.edgeURL()+"/api/v1/sittings/"+sittingID+"/events", batch, h.sebHeaders(c.clientToken))
	if status != http.StatusOK {
		t.Fatalf("event batch with schema_version 2 returned %d, want 200: %s", status, string(body))
	}
	if err := h.edgeSrv.Validator.ValidateJSON("event-ack", body); err != nil {
		t.Fatalf("returned EventAck failed event-ack schema: %v", err)
	}
	ack := decode[contracts.EventAck](t, body)
	if len(ack.AcceptedEventIDs) != 1 || ack.AcceptedEventIDs[0] != ev1.EventID {
		t.Fatalf("v1 sibling event was not accepted: %+v", ack)
	}
	if len(ack.Conflicts) != 1 || ack.Conflicts[0].EventID != ev2ID || ack.Conflicts[0].Reason != "unknown_schema_version" {
		t.Fatalf("expected unknown_schema_version conflict for v2 event, got %+v", ack.Conflicts)
	}

	var rawQ string
	if err := h.edgeSrv.Service.DB.QueryRowContext(context.Background(),
		`SELECT raw_json FROM quarantine WHERE sitting_id = ? AND reason = 'unknown_schema_version'`, sittingID).Scan(&rawQ); err != nil {
		t.Fatalf("unknown_schema_version quarantine row missing on edge: %v", err)
	}
	var q contracts.QuarantineRecord
	if err := json.Unmarshal([]byte(rawQ), &q); err != nil {
		t.Fatal(err)
	}
	if err := h.edgeSrv.Validator.Validate("quarantine-record", q); err != nil {
		t.Fatalf("edge quarantine record fails schema: %v", err)
	}
	if q.RawPayload["v2_only_field"] != "must-survive-in-quarantine" {
		t.Fatalf("quarantine did not keep full raw unknown-version payload: %+v", q.RawPayload)
	}

	drainOutbox(t, h)
	var centralQ int
	_ = h.centralStore.QueryRowContext(context.Background(),
		`SELECT COUNT(*) FROM quarantine WHERE sitting_id = ? AND reason = 'unknown_schema_version'`, sittingID).Scan(&centralQ)
	if centralQ != 1 {
		t.Fatalf("expected 1 unknown_schema_version record on central, got %d", centralQ)
	}
}

// Zero sequence cursors are real domain states (nothing committed yet, or a seq
// gap where consecutive ack stays 0, or a blank-sheet Finalize with final_seq 0).
// Wire schemas and ack validation must accept them, and central must sync them.
func TestZeroSequenceCursorsAndBlankFinalizeSync(t *testing.T) {
	h := newHarness(t, "")
	sittingID := uuid.NewString()
	code := "CODE-ZERO-SEQ-" + uuid.NewString()
	token := uuid.NewString()
	h.provision(sittingID, code, token)
	c := newCandidate(t, h, sittingID, token, filepath.Join(h.dir, "zero.json"))
	c.authenticate(code)

	status, body := h.do(http.MethodGet, h.edgeURL()+"/api/v1/sittings/"+sittingID, nil, h.sebHeaders(c.clientToken))
	if status != http.StatusOK {
		t.Fatalf("sync state status %d: %s", status, string(body))
	}
	if err := h.edgeSrv.Validator.ValidateJSON("sitting-sync-state", body); err != nil {
		t.Fatalf("fresh sitting sync state fails sitting-sync-state schema (ack_seq 0): %v", err)
	}

	// Commit seq 2 before seq 1: consecutive ack_seq stays 0 while status is ACCEPTED.
	gapBatch := contracts.AnswerBatch{
		BatchID: uuid.NewString(), SittingID: sittingID, Epoch: 1, ClientToken: token,
		Operations: []contracts.AnswerOperation{{
			SittingID: sittingID, Epoch: 1, Seq: 2, QuestionID: testQuestion(2),
			Value: "seq-two-first", ClientTime: contracts.UTCNow(),
		}},
	}
	status, body = h.do(http.MethodPost, h.edgeURL()+"/api/v1/sittings/"+sittingID+"/answers", gapBatch, h.sebHeaders(c.clientToken))
	if status != http.StatusOK {
		t.Fatalf("answers status %d: %s", status, string(body))
	}
	if err := h.edgeSrv.Validator.ValidateJSON("answer-ack", body); err != nil {
		t.Fatalf("AnswerAck with ack_seq=0 fails answer-ack schema: %v body=%s", err, string(body))
	}

	// Separate sitting finalized with zero answers: final_seq = 0 receipt.
	emptySitting := uuid.NewString()
	_, err := h.edgeSrv.Service.ProvisionSitting(context.Background(), emptySitting, "CODE-EMPTY-"+uuid.NewString(), sessionID, institution, uuid.NewString(), "")
	if err != nil {
		t.Fatal(err)
	}
	emptyReceipt, err := h.edgeSrv.Service.Finalize(context.Background(), emptySitting, "deadline with zero answers")
	if err != nil {
		t.Fatalf("finalize empty sitting: %v", err)
	}
	if emptyReceipt.FinalSeq != 0 {
		t.Fatalf("expected final_seq 0 for empty sitting, got %d", emptyReceipt.FinalSeq)
	}
	if err := h.edgeSrv.Validator.Validate("receipt", emptyReceipt); err != nil {
		t.Fatalf("blank Finalize receipt fails receipt schema: %v", err)
	}

	drainOutbox(t, h)
	var centralSubs int
	_ = h.centralStore.QueryRowContext(context.Background(),
		`SELECT COUNT(*) FROM submissions WHERE sitting_id = ?`, emptySitting).Scan(&centralSubs)
	if centralSubs != 1 {
		t.Fatalf("blank finalize receipt did not sync to central (count=%d)", centralSubs)
	}
}

// One poison, malformed or conflicting item must never abort a central sync batch
// or wedge the edge outbox, and sender-supplied dedup_key or received_at must not
// cause false conflicts or bypass deduplication.
func TestCentralPoisonAndConflictingItemsIsolated(t *testing.T) {
	h := newHarness(t, "")
	sittingID := uuid.NewString()
	code := "CODE-POISON-" + uuid.NewString()
	token := uuid.NewString()
	h.provision(sittingID, code, token)
	c := newCandidate(t, h, sittingID, token, filepath.Join(h.dir, "poison.json"))
	c.authenticate(code)
	for i := 1; i <= 3; i++ {
		c.typeAnswer(testQuestion(i), "orig-"+strings.Repeat("x", i), true)
	}
	ev := testEvent(sittingID, 1, "camera_started")
	c.sendEvent(ev)
	r1 := c.submit()
	drainOutbox(t, h)

	// Fetch E1 as stored on central (canonical without received_at) to replay with a different received_at.
	var storedCanon string
	if err := h.centralStore.QueryRowContext(context.Background(),
		`SELECT canonical_json FROM events WHERE event_id = ?`, ev.EventID).Scan(&storedCanon); err != nil {
		t.Fatal(err)
	}
	var evReplay map[string]any
	if err := json.Unmarshal([]byte(storedCanon), &evReplay); err != nil {
		t.Fatal(err)
	}
	evReplay["received_at"] = "2030-01-01T00:00:00.000Z"

	ids := make([]string, 9)
	for i := range ids {
		ids[i] = uuid.NewString()
	}
	futureEv := map[string]any{
		"event_id": uuid.NewString(), "event_type": "future_event", "schema_version": 2,
		"category": "technical", "institution_id": institution, "exam_session_id": sessionID,
		"sitting_id": sittingID, "epoch": 1, "source": "candidate_runtime",
		"occurred_at": contracts.UTCNow(), "payload": map[string]any{},
	}
	conflictReceipt := r1
	conflictReceipt.SubmissionID = uuid.NewString()
	conflictReceipt.AnswerHash = strings.Repeat("a", 64)

	batch := contracts.SyncBatch{
		SyncID: uuid.NewString(), EdgeDeviceID: "edge-test-1", ExamSessionID: sessionID,
		SentAt: contracts.UTCNow(),
		Items: []contracts.SyncItem{
			{OutboxID: ids[0], ItemType: "answer_operation", DedupKey: "spoofed-dedup-key", Payload: map[string]any{
				"sitting_id": sittingID, "epoch": 1, "seq": 1, "question_id": testQuestion(1),
				"value": "tampered-overwrite", "client_time": contracts.UTCNow(),
			}},
			{OutboxID: ids[1], ItemType: "answer_operation", DedupKey: "bad-payload-1", Payload: map[string]any{
				"sitting_id": sittingID, "epoch": 1, "seq": 99,
			}},
			{OutboxID: ids[2], ItemType: "answer_operation", DedupKey: "bad-payload-2", Payload: map[string]any{
				"foo": "bar",
			}},
			{OutboxID: ids[3], ItemType: "receipt", DedupKey: "conflict-receipt", Payload: toMap(t, conflictReceipt)},
			{OutboxID: ids[4], ItemType: "event_envelope", DedupKey: "future-event", Payload: futureEv},
			{OutboxID: ids[5], ItemType: "event_envelope", DedupKey: "event-replay", Payload: evReplay},
			{OutboxID: ids[6], ItemType: "answer_operation", DedupKey: "fresh-op", Payload: map[string]any{
				"sitting_id": sittingID, "epoch": 1, "seq": 4, "question_id": testQuestion(4),
				"value": "good-item-after-poison", "client_time": contracts.UTCNow(),
			}},
			{OutboxID: ids[7], ItemType: "quarantine_record", DedupKey: "bad-q", Payload: map[string]any{
				"quarantine_id": "not-a-uuid",
			}},
			{OutboxID: ids[8], ItemType: "transfer", DedupKey: "bad-tr", Payload: map[string]any{
				"transfer_id": "also-not-a-uuid",
			}},
		},
	}

	rawBatch, err := json.Marshal(batch)
	if err != nil {
		t.Fatal(err)
	}
	status, body := h.doRaw(http.MethodPost, h.centralHTTP.URL+"/api/v1/edge/sync", rawBatch,
		h.signCentralHeaders(batch.EdgeDeviceID, rawBatch))
	if status != http.StatusOK {
		t.Fatalf("central sync batch with poison items returned HTTP %d, want 200: %s", status, string(body))
	}
	if err := h.centralSrv.V.ValidateJSON("sync-ack", body); err != nil {
		t.Fatalf("central HTTP SyncAck failed sync-ack schema: %v body=%s", err, string(body))
	}
	ack := decode[contracts.SyncAck](t, body)

	accepted := map[string]bool{}
	for _, id := range ack.AcceptedOutboxIDs {
		accepted[id] = true
	}
	conflictReason := map[string]string{}
	for _, cf := range ack.Conflicts {
		if conflictReason[cf.OutboxID] != "" || accepted[cf.OutboxID] {
			t.Fatalf("outbox item %s reported twice in SyncAck", cf.OutboxID)
		}
		conflictReason[cf.OutboxID] = cf.Reason
	}
	for _, id := range ids {
		if accepted[id] == (conflictReason[id] != "") {
			t.Fatalf("outbox item %s not accounted for exactly once: accepted=%v conflict=%q", id, accepted[id], conflictReason[id])
		}
	}

	wantConflicts := map[string]string{
		ids[0]: "content_conflict",
		ids[1]: "invalid_payload",
		ids[2]: "invalid_payload",
		ids[3]: "content_conflict",
		ids[4]: "unknown_schema_version",
		ids[7]: "invalid_payload",
		ids[8]: "invalid_payload",
	}
	for id, want := range wantConflicts {
		if got := conflictReason[id]; got != want {
			t.Errorf("item %s conflict reason = %q, want %q", id, got, want)
		}
	}
	for _, id := range []string{ids[5], ids[6]} {
		if !accepted[id] {
			t.Errorf("expected item %s to be accepted, got conflict %q", id, conflictReason[id])
		}
	}

	var val1, val4 string
	if err := h.centralStore.QueryRowContext(context.Background(),
		`SELECT value FROM answer_ops WHERE sitting_id = ? AND epoch = 1 AND seq = 1`, sittingID).Scan(&val1); err != nil {
		t.Fatal(err)
	}
	if err := h.centralStore.QueryRowContext(context.Background(),
		`SELECT value FROM answer_ops WHERE sitting_id = ? AND epoch = 1 AND seq = 4`, sittingID).Scan(&val4); err != nil {
		t.Fatalf("good item after poison was not stored: %v", err)
	}
	if val1 != "orig-x" || val4 != "good-item-after-poison" {
		t.Fatalf("answer data wrong after mixed batch: seq1=%q seq4=%q", val1, val4)
	}
	var totalOps, totalEvents, totalSubs int
	_ = h.centralStore.QueryRowContext(context.Background(), `SELECT COUNT(*) FROM answer_ops WHERE sitting_id = ?`, sittingID).Scan(&totalOps)
	_ = h.centralStore.QueryRowContext(context.Background(), `SELECT COUNT(*) FROM events WHERE sitting_id = ?`, sittingID).Scan(&totalEvents)
	_ = h.centralStore.QueryRowContext(context.Background(), `SELECT COUNT(*) FROM submissions WHERE sitting_id = ?`, sittingID).Scan(&totalSubs)
	if totalOps != 4 || totalEvents != 1 || totalSubs != 1 {
		t.Fatalf("central counts wrong after mixed batch: ops=%d events=%d subs=%d (want 4/1/1)", totalOps, totalEvents, totalSubs)
	}

	rows, err := h.centralStore.QueryContext(context.Background(), `SELECT raw_json FROM quarantine`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			t.Fatal(err)
		}
		var q contracts.QuarantineRecord
		if err := json.Unmarshal([]byte(raw), &q); err != nil {
			t.Fatal(err)
		}
		if err := h.centralSrv.V.Validate("quarantine-record", q); err != nil {
			t.Errorf("central quarantine row %d fails quarantine-record schema: %v raw=%s", n, err, raw)
		}
		n++
	}
	if n != 7 {
		t.Fatalf("expected 7 new quarantine rows from the 7 conflicted items, got %d", n)
	}

	// Replaying the original op after conflicts must still dedup cleanly (conflict
	// handling must not poison sync_dedup against the accepted original).
	replayOrig := batch.Items[6] // seq 4 good op
	replayOrig.OutboxID = uuid.NewString()
	batch2 := contracts.SyncBatch{
		SyncID: uuid.NewString(), EdgeDeviceID: "edge-test-1", ExamSessionID: sessionID,
		SentAt: contracts.UTCNow(), Items: []contracts.SyncItem{replayOrig},
	}
	ack2, err := h.centralSrv.Apply(context.Background(), batch2)
	if err != nil || len(ack2.AcceptedOutboxIDs) != 1 || len(ack2.Conflicts) != 0 {
		t.Fatalf("idempotent replay after conflicts failed: ack=%+v err=%v", ack2, err)
	}
}

func toMap(t *testing.T, v any) map[string]any {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

// Cached sync_id responses are only valid for the identical sender and batch.
func TestCentralSyncIDReplayChecksBatchIdentity(t *testing.T) {
	h := newHarness(t, "")
	sittingID := uuid.NewString()
	item := contracts.SyncItem{
		OutboxID: uuid.NewString(), ItemType: "answer_operation", DedupKey: "k1",
		Payload: map[string]any{
			"sitting_id": sittingID, "epoch": 1, "seq": 1, "question_id": testQuestion(1),
			"value": "v1", "client_time": contracts.UTCNow(),
		},
	}
	base := contracts.SyncBatch{
		SyncID: uuid.NewString(), EdgeDeviceID: "edge-A", ExamSessionID: sessionID,
		SentAt: contracts.UTCNow(), Items: []contracts.SyncItem{item},
	}
	send := func(b contracts.SyncBatch) int {
		raw, err := json.Marshal(b)
		if err != nil {
			t.Fatal(err)
		}
		status, _ := h.doRaw(http.MethodPost, h.centralHTTP.URL+"/api/v1/edge/sync", raw,
			h.signCentralHeaders(b.EdgeDeviceID, raw))
		return status
	}
	if s := send(base); s != http.StatusOK {
		t.Fatalf("initial batch status %d, want 200", s)
	}
	if s := send(base); s != http.StatusOK {
		t.Fatalf("identical retry with same sync_id status %d, want 200", s)
	}
	wrongDevice := base
	wrongDevice.EdgeDeviceID = "edge-B"
	if s := send(wrongDevice); s != http.StatusConflict {
		t.Fatalf("reused sync_id with different edge_device_id returned %d, want 409", s)
	}
	wrongSession := base
	wrongSession.ExamSessionID = uuid.NewString()
	if s := send(wrongSession); s != http.StatusConflict {
		t.Fatalf("reused sync_id with different exam_session_id returned %d, want 409", s)
	}
	wrongItems := base
	wrongItems.Items = []contracts.SyncItem{item}
	wrongItems.Items[0].OutboxID = uuid.NewString()
	if s := send(wrongItems); s != http.StatusConflict {
		t.Fatalf("reused sync_id with different outbox items returned %d, want 409", s)
	}
	if s := send(base); s != http.StatusOK {
		t.Fatalf("original batch retry after rejected sync_id reuse returned %d, want 200", s)
	}
	var ops int
	_ = h.centralStore.QueryRowContext(context.Background(), `SELECT COUNT(*) FROM answer_ops`).Scan(&ops)
	if ops != 1 {
		t.Fatalf("expected 1 answer_op after sync_id replays, got %d", ops)
	}
}

// An operator must not close/purge a session while any sitting in it is still
// unsubmitted (even if all its answer ops synced), and writes after close are sealed.
func TestOperatorCloseBlocksUnsubmittedSittingsAndSealsSession(t *testing.T) {
	h := newHarness(t, "")
	sittingA := uuid.NewString()
	sittingB := uuid.NewString()
	codeA := "CODE-CL-A-" + uuid.NewString()
	codeB := "CODE-CL-B-" + uuid.NewString()
	h.provision(sittingA, codeA, uuid.NewString())
	h.provision(sittingB, codeB, uuid.NewString())

	ctx := context.Background()
	st := h.edgeSrv.Service
	creds := map[string]string{}
	for _, id := range []string{sittingA, sittingB} {
		code := codeA
		if id == sittingB {
			code = codeB
		}
		ar, err := st.Authenticate(ctx, code)
		if err != nil {
			t.Fatal(err)
		}
		creds[id] = ar.DeviceCredential
		_, err = st.IngestAnswers(ctx, contracts.AnswerBatch{
			BatchID: uuid.NewString(), SittingID: id, Epoch: 1, ClientToken: ar.DeviceCredential,
			Operations: []contracts.AnswerOperation{{
				SittingID: id, Epoch: 1, Seq: 1, QuestionID: testQuestion(1), Value: "ans", ClientTime: contracts.UTCNow(),
			}},
		}, ar.DeviceCredential)
		if err != nil {
			t.Fatal(err)
		}
	}
	tkA := creds[sittingA]
	if _, err := st.Submit(ctx, contracts.SubmitRequest{
		SubmissionID: uuid.NewString(), SittingID: sittingA, Epoch: 1, ClientToken: tkA, FinalSeq: 1, ClientTime: contracts.UTCNow(),
	}, tkA); err != nil {
		t.Fatal(err)
	}
	drainOutbox(t, h)
	if pendingOutboxCount(t, h) != 0 {
		t.Fatal("expected all outbox rows delivered before close attempt")
	}

	opAuth := domain.StaffAuth{ID: operatorID, Secret: operatorSecret}
	closeBody := map[string]string{"reason": "operator close after central confirmation"}
	status, body := h.do(http.MethodPost, h.edgeURL()+"/api/v1/edge/sessions/"+sessionID+"/close", closeBody, h.operatorHeaders())
	if status != http.StatusConflict {
		t.Fatalf("close with an unsubmitted sitting returned HTTP %d, want 409: %s", status, string(body))
	}
	closeReport := decode[map[string]any](t, body)
	unsub, _ := closeReport["unsubmitted_sittings"].([]any)
	if len(unsub) != 1 || unsub[0] != sittingB {
		t.Fatalf("expected close report to list unsubmitted sitting B, got %v", closeReport["unsubmitted_sittings"])
	}
	if err := st.PurgeClosedSession(ctx, sessionID, opAuth, "attempt purge before close"); err == nil {
		t.Fatal("PurgeClosedSession succeeded for a session with unsubmitted work")
	}

	// Operator explicitly finalizes the remaining sitting, syncs, then closes.
	if _, err := st.Finalize(ctx, sittingB, "operator finalization at close"); err != nil {
		t.Fatal(err)
	}
	drainOutbox(t, h)
	for attempt := 0; attempt < 2; attempt++ {
		status, body = h.do(http.MethodPost, h.edgeURL()+"/api/v1/edge/sessions/"+sessionID+"/close", closeBody, h.operatorHeaders())
		if status != http.StatusOK {
			t.Fatalf("close attempt %d after all sittings finalized+synced returned %d: %s", attempt, status, string(body))
		}
	}

	// Closed sessions reject new client writes (SESSION_CLOSED, HTTP 409), never false Saved.
	batch := contracts.AnswerBatch{
		BatchID: uuid.NewString(), SittingID: sittingA, Epoch: 1, ClientToken: tkA,
		Operations: []contracts.AnswerOperation{{
			SittingID: sittingA, Epoch: 1, Seq: 2, QuestionID: testQuestion(2), Value: "after-close", ClientTime: contracts.UTCNow(),
		}},
	}
	status, body = h.do(http.MethodPost, h.edgeURL()+"/api/v1/sittings/"+sittingA+"/answers", batch, h.sebHeaders(tkA))
	if status != http.StatusConflict {
		t.Fatalf("answer write after operator close returned %d, want 409: %s", status, string(body))
	}
	if de := decode[domain.Error](t, body); de.Code != domain.CodeAlreadyClosed {
		t.Fatalf("expected SESSION_CLOSED error code after close, got %+v", de)
	}

	if err := st.PurgeClosedSession(ctx, sessionID, opAuth, "purge after verified close"); err != nil {
		t.Fatalf("purge after valid close: %v", err)
	}
}

// Outbox batches sent to central must contain a single exam_session_id.
func TestSenderNeverMixesExamSessionsInOneBatch(t *testing.T) {
	h := newHarness(t, "")
	otherSession := uuid.NewString()
	sittingA := uuid.NewString()
	sittingB := uuid.NewString()
	codeA := "CODE-SA-" + uuid.NewString()
	codeB := "CODE-SB-" + uuid.NewString()
	h.provision(sittingA, codeA, uuid.NewString())
	_, err := h.edgeSrv.Service.ProvisionSitting(context.Background(), sittingB, codeB, otherSession, institution, uuid.NewString(), "")
	if err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	for _, pair := range [][2]string{{sittingA, codeA}, {sittingB, codeB}} {
		id := pair[0]
		ar, err := h.edgeSrv.Service.Authenticate(ctx, pair[1])
		if err != nil {
			t.Fatal(err)
		}
		_, err = h.edgeSrv.Service.IngestAnswers(ctx, contracts.AnswerBatch{
			BatchID: uuid.NewString(), SittingID: id, Epoch: 1, ClientToken: ar.DeviceCredential,
			Operations: []contracts.AnswerOperation{
				{SittingID: id, Epoch: 1, Seq: 1, QuestionID: testQuestion(1), Value: "v1", ClientTime: contracts.UTCNow()},
				{SittingID: id, Epoch: 1, Seq: 2, QuestionID: testQuestion(2), Value: "v2", ClientTime: contracts.UTCNow()},
			},
		}, ar.DeviceCredential)
		if err != nil {
			t.Fatal(err)
		}
	}

	// A single syncNow call sends one batch: it must not put both sessions into it.
	syncNow(t, h)
	rows, err := h.centralStore.QueryContext(ctx, `SELECT DISTINCT sitting_id FROM answer_ops`)
	if err != nil {
		t.Fatal(err)
	}
	var sessionsSeen map[string]bool = map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		switch id {
		case sittingA:
			sessionsSeen[sessionID] = true
		case sittingB:
			sessionsSeen[otherSession] = true
		}
	}
	rows.Close()
	if len(sessionsSeen) > 1 {
		t.Fatalf("one outbox batch mixed exam sessions: saw %d sessions in central after one SendOnce", len(sessionsSeen))
	}

	drainOutbox(t, h)
	if pendingOutboxCount(t, h) != 0 {
		t.Fatal("outbox still has undelivered rows after drain")
	}
	var totalOps int
	_ = h.centralStore.QueryRowContext(ctx, `SELECT COUNT(*) FROM answer_ops`).Scan(&totalOps)
	if totalOps != 4 {
		t.Fatalf("expected 4 answer ops on central from both sessions, got %d", totalOps)
	}
}
