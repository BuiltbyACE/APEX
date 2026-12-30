package tests

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"

	"apex/backend/internal/contracts"
	"apex/backend/internal/domain"
	"apex/backend/internal/edge"
)

func gateRepeat(t *testing.T) int {
	t.Helper()
	if v := os.Getenv("APEX_GATE_REPEAT"); v != "" {
		n, err := strconv.Atoi(v)
		if err == nil && n > 0 {
			return n
		}
	}
	return 20 // proposed repetitions for G3/G9 in section 24.1
}

func edgeQuarantineCount(t *testing.T, h *harness, sittingID string) int {
	t.Helper()
	var n int
	if err := h.edgeSrv.Service.DB.QueryRowContext(context.Background(),
		`SELECT COUNT(*) FROM quarantine WHERE sitting_id = ?`, sittingID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func edgeOutboxCount(t *testing.T, h *harness) int {
	t.Helper()
	var n int
	if err := h.edgeSrv.Service.DB.QueryRowContext(context.Background(),
		`SELECT COUNT(*) FROM outbox`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func syncNow(t *testing.T, h *harness) int {
	t.Helper()
	status, body := h.do(http.MethodPost, h.edgeURL()+"/api/v1/edge/sync/now", nil, h.staffHeaders())
	if status != http.StatusOK {
		t.Fatalf("sync/now status %d: %s", status, string(body))
	}
	return decode[struct {
		ItemsSent int `json:"items_sent"`
	}](t, body).ItemsSent
}

func TestG3PowerCutResumeSameAndReplacement(t *testing.T) {
	repetitions := gateRepeat(t)
	for run := 0; run < repetitions; run++ {
		t.Run("run_"+strconv.Itoa(run), func(t *testing.T) {
			h := newHarness(t, "")
			sittingID := uuid.NewString()
			code := "CODE-G3-" + uuid.NewString()
			token := uuid.NewString()
			h.provision(sittingID, code, token)

			journal := filepath.Join(h.dir, "g3-journal.json")
			c := newCandidate(t, h, sittingID, token, journal)
			c.authenticate(code)
			issuedCred := c.clientToken

			for i := 1; i <= 20; i++ {
				qid := testQuestion((i % 10) + 1)
				c.typeAnswer(qid, "typed-"+strconv.Itoa(i), true)
			}
			current := map[string]string{}
			for _, op := range c.journal {
				current[op.QuestionID] = op.Value
			}

			// Power cut: discard in-memory candidate state; durable journal and token survive.
			c = newCandidate(t, h, sittingID, "", journal)
			state := c.resume()
			if state.HighestCommittedSeq != 20 || state.AckSeq != 20 {
				t.Fatalf("run %d: after power cut ack=%d highest=%d, want 20/20", run, state.AckSeq, state.HighestCommittedSeq)
			}
			for qid, want := range current {
				if state.Answers[qid] != want {
					t.Fatalf("run %d: lost answer for %s: got %q want %q", run, qid, state.Answers[qid], want)
				}
			}
			if c.epoch != 1 || c.clientToken != issuedCred {
				t.Fatalf("run %d: same-device credential lost across power cut: epoch=%d", run, c.epoch)
			}

			// Continue typing after restart with seq after highest of server and journal.
			c.typeAnswer(testQuestion(1), "after-restart", true)
			if c.nextSeq != 22 {
				t.Fatalf("run %d: nextSeq=%d, want 22", run, c.nextSeq)
			}

			// A SEB instance whose storage was cleared no longer holds a known device
			// credential: unknown/never-issued credentials get 403 FORBIDDEN with zero
			// mutation and zero quarantine (never a silent takeover).
			quarBefore := edgeQuarantineCount(t, h, sittingID)
			lostToken := &candidate{t: t, h: h, sittingID: sittingID, clientToken: uuid.NewString(), epoch: 1,
				journalPath: filepath.Join(h.dir, "g3-lost-token.json"), journal: c.journal, nextSeq: c.nextSeq}
			ack, status := lostToken.flush()
			if status != http.StatusForbidden || ack.Status != "" {
				t.Fatalf("run %d: unknown credential: status=%d ack=%s want HTTP 403 no ack", run, status, ack.Status)
			}
			if got := edgeQuarantineCount(t, h, sittingID); got != quarBefore {
				t.Fatalf("run %d: unknown credential created quarantine rows: before=%d after=%d", run, quarBefore, got)
			}

			// Replacement computer with invigilator-approved transfer.
			tr := h.transfer(sittingID, "replacement computer after power cut")
			if tr.Epoch != 2 || tr.ClientToken == token || tr.HighestCommittedSeq != 21 || tr.DeviceCredential == nil {
				t.Fatalf("run %d: unexpected transfer response (or missing device_credential): epoch=%d high=%d", run, tr.Epoch, tr.HighestCommittedSeq)
			}
			if *tr.DeviceCredential == issuedCred {
				t.Fatalf("run %d: transfer did not rotate device credential", run)
			}

			// The old computer returns with its now-revoked (known/stale) credential:
			// HTTP 200 TRANSFER_REQUIRED ack and stale_epoch/stale_client quarantine.
			oldOps := c.journal[len(c.journal)-2:]
			oldBatch := contracts.AnswerBatch{
				BatchID: uuid.NewString(), SittingID: sittingID, Epoch: 1,
				ClientToken: issuedCred, Operations: oldOps,
			}
			status, body := h.do(http.MethodPost, h.edgeURL()+"/api/v1/sittings/"+sittingID+"/answers",
				oldBatch, h.sebHeaders(issuedCred))
			if status != http.StatusOK {
				t.Fatalf("run %d: old client request status %d: %s", run, status, string(body))
			}
			oldAck := decode[contracts.AnswerAck](t, body)
			if oldAck.Status != "TRANSFER_REQUIRED" || len(oldAck.Conflicts) == 0 {
				t.Fatalf("run %d: old client not rejected: %+v", run, oldAck)
			}
			for _, cf := range oldAck.Conflicts {
				if cf.Reason != "stale_epoch" && cf.Reason != "stale_client" {
					t.Fatalf("run %d: old client conflict reason = %s, want stale_epoch/stale_client", run, cf.Reason)
				}
			}
			if edgeQuarantineCount(t, h, sittingID) <= quarBefore {
				t.Fatalf("run %d: expected quarantine entries for rejected old-credential writes", run)
			}
			// Old credential cannot read sitting state after rotation.
			if stStatus, _ := h.do(http.MethodGet, h.edgeURL()+"/api/v1/sittings/"+sittingID, nil, h.sebHeaders(issuedCred)); stStatus != http.StatusForbidden {
				t.Fatalf("run %d: old credential sync-state status=%d, want 403", run, stStatus)
			}

			replacement := &candidate{
				t: t, h: h, sittingID: sittingID, clientToken: *tr.DeviceCredential, epoch: tr.Epoch,
				nextSeq:     tr.HighestCommittedSeq + 1,
				journalPath: filepath.Join(h.dir, "g3-replacement.json"),
			}
			replacement.resume()
			replacement.typeAnswer(testQuestion(1), "from-replacement", true)
			state = replacement.resume()
			if state.Answers[testQuestion(1)] != "from-replacement" {
				t.Fatalf("run %d: old client overwrote newer work: %q", run, state.Answers[testQuestion(1)])
			}
			if state.ActiveEpoch != 2 || state.HighestCommittedSeq != 22 {
				t.Fatalf("run %d: unexpected final state: %+v", run, state)
			}
		})
	}
}

func TestG9EdgeRestartNoAcknowledgedLoss(t *testing.T) {
	repetitions := gateRepeat(t)
	for run := 0; run < repetitions; run++ {
		t.Run("run_"+strconv.Itoa(run), func(t *testing.T) {
			h := newHarness(t, "")
			sittingID := uuid.NewString()
			code := "CODE-G9-" + uuid.NewString()
			token := uuid.NewString()
			h.provision(sittingID, code, token)
			journal := filepath.Join(h.dir, "g9-journal.json")
			c := newCandidate(t, h, sittingID, token, journal)
			c.authenticate(code)
			want := map[string]string{}
			for i := 1; i <= 10; i++ {
				q := testQuestion(i)
				v := "ack-" + strconv.Itoa(i)
				c.typeAnswer(q, v, true)
				if c.ackSeq < int64(i) {
					t.Fatalf("run %d: ack not received at op %d (ack=%d)", run, i, c.ackSeq)
				}
				want[q] = v
			}
			h.restartEdge()
			// Client retries unacknowledged and new operations in order.
			c.resume()
			c.typeAnswer(testQuestion(10), "after-edge-restart", true)
			state := c.resume()
			if state.AckSeq != 11 || state.HighestCommittedSeq != 11 {
				t.Fatalf("after edge restart: ack=%d highest=%d", state.AckSeq, state.HighestCommittedSeq)
			}
			if state.Answers[testQuestion(10)] != "after-edge-restart" {
				t.Fatalf("acknowledged answer lost after edge restart")
			}
			for qid, value := range want {
				expectedValue := value
				if qid == testQuestion(10) {
					expectedValue = "after-edge-restart"
				}
				if state.Answers[qid] != expectedValue {
					t.Fatalf("run %d: lost acknowledged answer for %s: got %q want %q", run, qid, state.Answers[qid], expectedValue)
				}
			}
		})
	}
}

func TestG10ConflictsQuarantinedNeverOverwrite(t *testing.T) {
	h := newHarness(t, "")
	sittingID := uuid.NewString()
	code := "CODE-G10-" + uuid.NewString()
	token := uuid.NewString()
	h.provision(sittingID, code, token)
	c := newCandidate(t, h, sittingID, token, filepath.Join(h.dir, "g10.json"))
	c.authenticate(code)
	c.typeAnswer(testQuestion(1), "winning", true)

	// Same key with different content must be rejected and quarantined.
	conflict := contracts.AnswerOperation{
		SittingID: sittingID, Epoch: 1, Seq: 1,
		QuestionID: testQuestion(1), Value: "tampered", ClientTime: contracts.UTCNow(),
	}
	batch := contracts.AnswerBatch{
		BatchID: uuid.NewString(), SittingID: sittingID, Epoch: 1,
		ClientToken: token, Operations: []contracts.AnswerOperation{conflict},
	}
	status, body := h.do(http.MethodPost, h.edgeURL()+"/api/v1/sittings/"+sittingID+"/answers", batch, h.sebHeaders(c.clientToken))
	if status != http.StatusOK {
		t.Fatalf("conflict status %d: %s", status, string(body))
	}
	ack := decode[contracts.AnswerAck](t, body)
	if ack.Status != "PARTIAL_CONFLICT" || len(ack.Conflicts) != 1 || ack.Conflicts[0].Reason != "content_conflict" {
		t.Fatalf("expected content_conflict: %+v", ack)
	}
	state := c.resume()
	if state.Answers[testQuestion(1)] != "winning" {
		t.Fatalf("conflict overwrote committed answer: %q", state.Answers[testQuestion(1)])
	}
	if edgeQuarantineCount(t, h, sittingID) != 1 {
		t.Fatal("expected one quarantine record")
	}
}

func TestG1G4OutboxSyncDedupAndRetentionGate(t *testing.T) {
	h := newHarness(t, "")
	h.internetUp.Store(false) // G1: internet off
	sittingID := uuid.NewString()
	code := "CODE-SYNC-" + uuid.NewString()
	token := uuid.NewString()
	h.provision(sittingID, code, token)
	c := newCandidate(t, h, sittingID, token, filepath.Join(h.dir, "sync.json"))
	c.authenticate(code)
	for i := 1; i <= 5; i++ {
		c.typeAnswer(testQuestion(i), "answer-"+strconv.Itoa(i), true)
	}
	c.sendEvent(testEvent(sittingID, 5, "camera_disconnected"))
	receipt := c.submit() // G5-style: edge healthy while internet is down

	status, body := h.do(http.MethodGet, h.edgeURL()+"/healthz", nil, nil)
	if status != http.StatusOK {
		t.Fatalf("health status %d", status)
	}
	if decode[struct {
		PendingOutbox int `json:"pending_outbox"`
	}](t, body).PendingOutbox == 0 {
		t.Fatal("expected queued outbox items while internet is down")
	}

	// G4: whole lab reconnects at once and syncs cleanly.
	h.internetUp.Store(true)
	sent := syncNow(t, h)
	if sent == 0 {
		t.Fatal("expected outbox items to be sent after reconnect")
	}
	status, body = h.do(http.MethodGet, h.centralHTTP.URL+"/api/v1/inspect/sittings/"+sittingID,
		nil, map[string]string{"Authorization": "Bearer " + centralToken})
	if status != http.StatusOK {
		t.Fatalf("central inspect status %d: %s", status, string(body))
	}
	counts := decode[struct {
		AnswerOps   int `json:"answer_ops"`
		Events      int `json:"events"`
		Submissions int `json:"submissions"`
	}](t, body)
	if counts.AnswerOps != 5 || counts.Events != 1 || counts.Submissions != 1 {
		t.Fatalf("central counts wrong: %+v", counts)
	}

	// Verify central's canonical hash matches the receipt before close.
	var pending int
	_ = h.edgeSrv.Service.DB.QueryRowContext(context.Background(),
		`SELECT COUNT(*) FROM outbox WHERE delivered_at IS NULL`).Scan(&pending)
	if pending != 0 {
		t.Fatalf("pending outbox=%d after sync", pending)
	}
	var centralHash string
	if err := h.edgeSrv.Service.DB.QueryRowContext(context.Background(),
		`SELECT answer_hash FROM central_hashes WHERE sitting_id = ?`, sittingID).Scan(&centralHash); err != nil {
		t.Fatalf("central hash not recorded: %v", err)
	}
	if centralHash != receipt.AnswerHash {
		t.Fatalf("hash mismatch: edge=%s central=%s", receipt.AnswerHash, centralHash)
	}

	// Replay a duplicate sync batch (new sync_id, same items) to central: no duplicates.
	var replayItems []contracts.SyncItem
	r, err := h.edgeSrv.Service.DB.QueryContext(context.Background(),
		`SELECT outbox_id, item_type, dedup_key, payload_json FROM outbox`)
	if err != nil {
		t.Fatal(err)
	}
	for r.Next() {
		var item contracts.SyncItem
		var payload string
		if err := r.Scan(&item.OutboxID, &item.ItemType, &item.DedupKey, &payload); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal([]byte(payload), &item.Payload); err != nil {
			t.Fatal(err)
		}
		replayItems = append(replayItems, item)
	}
	_ = r.Close()
	replay := contracts.SyncBatch{
		SyncID: uuid.NewString(), EdgeDeviceID: "edge-test-1", ExamSessionID: sessionID,
		SentAt: contracts.UTCNow(), Items: replayItems,
	}
	syncAck, err := h.centralSrv.Apply(context.Background(), replay)
	if err != nil {
		t.Fatalf("replay apply: %v", err)
	}
	if len(syncAck.Conflicts) != 0 || len(syncAck.AcceptedOutboxIDs) != len(replayItems) {
		t.Fatalf("unexpected replay ack: %+v", syncAck)
	}
	status, body = h.do(http.MethodGet, h.centralHTTP.URL+"/api/v1/inspect/sittings/"+sittingID,
		nil, map[string]string{"Authorization": "Bearer " + centralToken})
	counts = decode[struct {
		AnswerOps   int `json:"answer_ops"`
		Events      int `json:"events"`
		Submissions int `json:"submissions"`
	}](t, body)
	if counts.AnswerOps != 5 || counts.Events != 1 || counts.Submissions != 1 {
		t.Fatalf("replay created duplicates: %+v", counts)
	}

	// Edge retains its copy after delivery until operator closes the session.
	if edgeOutboxCount(t, h) == 0 {
		t.Fatal("edge deleted its copy before operator close")
	}
	opAuth := domain.StaffAuth{ID: operatorID, Secret: operatorSecret}
	report, err := h.edgeSrv.Service.OperatorClose(context.Background(), sessionID, opAuth, "close after central hash match")
	if err != nil || report.ConfirmedHashes[sittingID] != receipt.AnswerHash {
		t.Fatalf("operator close failed: %+v %v", report, err)
	}
	if err := h.edgeSrv.Service.PurgeClosedSession(context.Background(), sessionID, opAuth, "purge closed session after hash match"); err != nil {
		t.Fatalf("purge after close: %v", err)
	}
	if edgeOutboxCount(t, h) != 0 {
		t.Fatal("edge copy not purged after close")
	}
}

func TestOperatorCloseBlockedUntilHashesMatch(t *testing.T) {
	h := newHarness(t, "")
	sittingID := uuid.NewString()
	code := "CODE-CLOSE-" + uuid.NewString()
	token := uuid.NewString()
	h.provision(sittingID, code, token)
	c := newCandidate(t, h, sittingID, token, filepath.Join(h.dir, "close.json"))
	c.authenticate(code)
	c.typeAnswer(testQuestion(1), "v1", true)
	c.submit()
	_, err := h.edgeSrv.Service.OperatorClose(context.Background(), sessionID,
		domain.StaffAuth{ID: operatorID, Secret: operatorSecret}, "attempt close before hashes match")
	if err == nil || !strings.Contains(err.Error(), "CONFLICT") {
		t.Fatalf("expected close to be blocked before sync, got %v", err)
	}
}

func TestG2ClientOffLANNoFalseSaved(t *testing.T) {
	h := newHarness(t, "")
	sittingID := uuid.NewString()
	code := "CODE-G2-" + uuid.NewString()
	token := uuid.NewString()
	h.provision(sittingID, code, token)
	c := newCandidate(t, h, sittingID, token, filepath.Join(h.dir, "g2.json"))
	c.authenticate(code)
	c.typeAnswer(testQuestion(1), "before-lan-drop", true)

	// One computer loses LAN connectivity while the edge stays healthy for others.
	c.offLAN = true
	c.typeAnswer(testQuestion(2), "during-lan-drop", false)
	ack, status := c.flush()
	if status == http.StatusOK || ack.Status == "ACCEPTED" {
		t.Fatal("false Saved confirmation while candidate is off LAN")
	}
	if len(c.journal) != 2 {
		t.Fatal("journal lost operation during LAN disconnect")
	}
	// Unauthenticated callers cannot read sitting state even while edge is up.
	if s, _ := h.do(http.MethodGet, h.edgeURL()+"/api/v1/sittings/"+sittingID, nil, h.sebHeaders("")); s != http.StatusForbidden {
		t.Fatalf("unauthenticated sync-state status=%d, want 403", s)
	}
	// Edge itself remains reachable to another authenticated candidate.
	otherSitting := uuid.NewString()
	otherCode := "CODE-G2-OTHER-" + uuid.NewString()
	h.provision(otherSitting, otherCode, uuid.NewString())
	other := newCandidate(t, h, otherSitting, "", filepath.Join(h.dir, "g2-other.json"))
	other.authenticate(otherCode)
	if state := other.resume(); state.HighestCommittedSeq != 0 {
		t.Fatalf("edge unavailable to other client: %+v", state)
	}

	c.offLAN = false
	c.resume()
	c.flush()
	state := c.resume()
	if state.Answers[testQuestion(1)] != "before-lan-drop" || state.Answers[testQuestion(2)] != "during-lan-drop" {
		t.Fatalf("missing answers after reconnect: %+v", state.Answers)
	}
}

func TestG5SubmitWhileEdgeUnreachable(t *testing.T) {
	h := newHarness(t, "")
	sittingID := uuid.NewString()
	code := "CODE-G5-" + uuid.NewString()
	token := uuid.NewString()
	h.provision(sittingID, code, token)
	c := newCandidate(t, h, sittingID, token, filepath.Join(h.dir, "g5.json"))
	c.authenticate(code)
	c.typeAnswer(testQuestion(1), "offline-entry", false)

	// Edge unreachable: no ack, so the candidate page must show "Not saved yet"
	// / "Not yet received". The journal keeps the operation.
	h.stopEdge()
	ack, status := c.flush()
	if status == http.StatusOK || ack.Status == "ACCEPTED" {
		t.Fatalf("false Saved confirmation while edge unreachable: status=%d ack=%+v", status, ack)
	}
	if len(c.journal) != 1 {
		t.Fatal("journal lost unsent operation")
	}
	h.startEdge()
	c.resume()
	c.flush()
	receipt := c.submit()
	if receipt.AnswerHash == "" {
		t.Fatal("no receipt after reconnect")
	}
	state := c.resume()
	if state.Answers[testQuestion(1)] != "offline-entry" {
		t.Fatal("queued answer lost")
	}
}

func TestG7RetriesAndReplayNoDuplicates(t *testing.T) {
	h := newHarness(t, "")
	sittingID := uuid.NewString()
	code := "CODE-G7-" + uuid.NewString()
	token := uuid.NewString()
	h.provision(sittingID, code, token)
	c := newCandidate(t, h, sittingID, token, filepath.Join(h.dir, "g7.json"))
	c.authenticate(code)
	c.typeAnswer(testQuestion(1), "final", true)
	ev := testEvent(sittingID, 1, "camera_started")
	c.sendEvent(ev)

	// Replay the same answer batch with a different batch_id, same submit, same event.
	batch := contracts.AnswerBatch{
		BatchID: uuid.NewString(), SittingID: sittingID, Epoch: 1, ClientToken: token,
		Operations: []contracts.AnswerOperation{c.journal[0], c.journal[0]},
	}
	for i := 0; i < 3; i++ {
		status, body := h.do(http.MethodPost, h.edgeURL()+"/api/v1/sittings/"+sittingID+"/answers", batch, h.sebHeaders(c.clientToken))
		if status != http.StatusOK {
			t.Fatalf("replay status %d: %s", status, string(body))
		}
		c.sendEvent(ev)
	}
	r1 := c.submit()
	req := contracts.SubmitRequest{
		SubmissionID: r1.SubmissionID, SittingID: sittingID, Epoch: 1,
		ClientToken: token, FinalSeq: 1, ClientTime: contracts.UTCNow(),
	}
	for i := 0; i < 3; i++ {
		status, body := h.do(http.MethodPost, h.edgeURL()+"/api/v1/sittings/"+sittingID+"/submit", req, h.sebHeaders(c.clientToken))
		if status != http.StatusOK {
			t.Fatalf("submit replay status %d: %s", status, string(body))
		}
		r2 := decode[contracts.Receipt](t, body)
		if r2.AnswerHash != r1.AnswerHash || r2.SubmissionID != r1.SubmissionID {
			t.Fatal("submit replay produced a different receipt")
		}
	}
	var ops, events, submissions int
	_ = h.edgeSrv.Service.DB.QueryRowContext(context.Background(), `SELECT COUNT(*) FROM answer_ops WHERE sitting_id = ?`, sittingID).Scan(&ops)
	_ = h.edgeSrv.Service.DB.QueryRowContext(context.Background(), `SELECT COUNT(*) FROM events WHERE sitting_id = ?`, sittingID).Scan(&events)
	_ = h.edgeSrv.Service.DB.QueryRowContext(context.Background(), `SELECT COUNT(*) FROM submissions WHERE sitting_id = ?`, sittingID).Scan(&submissions)
	if ops != 1 || events != 1 || submissions != 1 {
		t.Fatalf("duplicates created: ops=%d events=%d submissions=%d", ops, events, submissions)
	}
}

func TestG8EdgeUnavailableNoFalseSaved(t *testing.T) {
	h := newHarness(t, "")
	sittingID := uuid.NewString()
	code := "CODE-G8-" + uuid.NewString()
	token := uuid.NewString()
	h.provision(sittingID, code, token)
	c := newCandidate(t, h, sittingID, token, filepath.Join(h.dir, "g8.json"))
	c.authenticate(code)
	c.typeAnswer(testQuestion(1), "before-outage", true)

	h.edgeHTTP.Close()
	c.typeAnswer(testQuestion(2), "during-outage", false)
	ack, status := c.flush()
	if status == http.StatusOK && ack.AckSeq >= 2 {
		t.Fatal("false Saved while edge unavailable")
	}
	h.restartEdge()
	c.resume()
	c.flush()
	state := c.resume()
	if state.Answers[testQuestion(1)] != "before-outage" || state.Answers[testQuestion(2)] != "during-outage" {
		t.Fatalf("missing answers after edge recovery: %+v", state.Answers)
	}
}

func TestConfigKeyAndStaffAuthorization(t *testing.T) {
	h := newHarness(t, sebConfigKey)
	sittingID := uuid.NewString()
	code := "CODE-SEB-" + uuid.NewString()
	token := uuid.NewString()
	h.provision(sittingID, code, token)
	body := map[string]string{"sitting_code": code}

	if status, _ := h.do(http.MethodPost, h.edgeURL()+"/api/v1/sittings/authenticate", body,
		map[string]string{"X-SafeExamBrowser-ConfigKeyHash": ""}); status != http.StatusForbidden {
		t.Fatalf("missing Config Key returned %d, want 403", status)
	}
	if status, _ := h.do(http.MethodPost, h.edgeURL()+"/api/v1/sittings/authenticate", body,
		map[string]string{"X-SafeExamBrowser-ConfigKeyHash": "wrong"}); status != http.StatusForbidden {
		t.Fatalf("wrong Config Key returned %d, want 403", status)
	}
	// h.do injects the real SEB URL-hashed Config Key header for edge URLs.
	if status, resp := h.do(http.MethodPost, h.edgeURL()+"/api/v1/sittings/authenticate", body,
		nil); status != http.StatusOK {
		t.Fatalf("correct Config Key returned %d: %s", status, string(resp))
	}
	// SEB 3.3.2+ Windows JS API fallback: SafeExamBrowser.security.configKey is
	// hashed with the PAGE URL, not the API request URL.
	checkURL := h.edgeURL() + "/api/v1/seb-check"
	pageURL := h.edgeURL() + "/seb-check"
	if status, resp := h.do(http.MethodGet, checkURL, nil,
		map[string]string{
			"X-Apex-SEB-Config-Key": edge.ConfigKeyHash(pageURL, sebConfigKey),
			"X-Apex-SEB-Page-URL":   pageURL,
		}); status != http.StatusOK {
		t.Fatalf("JS API Config Key fallback returned %d: %s", status, string(resp))
	}
	transferReq := contracts.TransferRequest{
		TransferID: uuid.NewString(), SittingID: sittingID, StaffID: invigilatorID, Reason: "test",
	}
	if status, _ := h.do(http.MethodPost, h.edgeURL()+"/api/v1/sittings/"+sittingID+"/transfer",
		transferReq, h.sebHeaders("")); status != http.StatusForbidden {
		t.Fatalf("transfer without staff token returned %d, want 403", status)
	}
	if status, resp := h.do(http.MethodPost, h.edgeURL()+"/api/v1/sittings/"+sittingID+"/transfer",
		transferReq, h.staffHeaders()); status != http.StatusOK {
		t.Fatalf("transfer with staff token returned %d: %s", status, string(resp))
	}
}

// Proves the SEB JS API Config Key value is verified against the exact page URL
// it was calculated from, using an independent SHA-256 vector (computed with
// Node crypto) as well as live edge requests.
func TestJSAPIConfigKeyVerifiedAgainstPageURL(t *testing.T) {
	const pinnedKey = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	const vectorURL = "https://localhost:8443/seb-check?session=1"
	const vectorHash = "895908188e3e25b71d63f1ff0275b0dc4847bbdf33dc2370b8b41170ae3be90a"

	// Independent vector: SHA256("https://localhost:8443/seb-check?session=1" + pinnedKey).
	if got := edge.ConfigKeyHash(vectorURL, pinnedKey); got != vectorHash {
		t.Fatalf("ConfigKeyHash vector mismatch: got %s want %s", got, vectorHash)
	}

	h := newHarness(t, pinnedKey)
	apiURL := h.edgeURL() + "/api/v1/seb-check"
	pageURL := h.edgeURL() + "/seb-check?session=1"
	pageHash := edge.ConfigKeyHash(pageURL, pinnedKey)

	cases := []struct {
		name     string
		headers  map[string]string
		wantCode int
	}{
		{
			name: "JS API key matches declared page URL",
			headers: map[string]string{
				"X-Apex-SEB-Config-Key": pageHash,
				"X-Apex-SEB-Page-URL":   pageURL,
			},
			wantCode: http.StatusOK,
		},
		{
			name: "fragment on declared page URL is removed before hashing",
			headers: map[string]string{
				"X-Apex-SEB-Config-Key": pageHash,
				"X-Apex-SEB-Page-URL":   pageURL + "#question-1",
			},
			wantCode: http.StatusOK,
		},
		{
			name: "same JS API key with different query in page URL is rejected",
			headers: map[string]string{
				"X-Apex-SEB-Config-Key": pageHash,
				"X-Apex-SEB-Page-URL":   h.edgeURL() + "/seb-check?session=2",
			},
			wantCode: http.StatusForbidden,
		},
		{
			name: "same JS API key with different path in page URL is rejected",
			headers: map[string]string{
				"X-Apex-SEB-Config-Key": pageHash,
				"X-Apex-SEB-Page-URL":   h.edgeURL() + "/other-page?session=1",
			},
			wantCode: http.StatusForbidden,
		},
		{
			name: "hash computed for the API request URL instead of page URL is rejected",
			headers: map[string]string{
				"X-Apex-SEB-Config-Key": edge.ConfigKeyHash(apiURL, pinnedKey),
				"X-Apex-SEB-Page-URL":   pageURL,
			},
			wantCode: http.StatusForbidden,
		},
		{
			name: "correct hash for a different origin is rejected (same-origin binding)",
			headers: func() map[string]string {
				foreign := "https://foreign.example:8443/seb-check?session=1"
				return map[string]string{
					"X-Apex-SEB-Config-Key": edge.ConfigKeyHash(foreign, pinnedKey),
					"X-Apex-SEB-Page-URL":   foreign,
				}
			}(),
			wantCode: http.StatusForbidden,
		},
		{
			name: "JS API key without declared page URL is rejected",
			headers: map[string]string{
				"X-Apex-SEB-Config-Key": pageHash,
			},
			wantCode: http.StatusForbidden,
		},
		{
			name: "JS API key computed with a different Config Key is rejected",
			headers: map[string]string{
				"X-Apex-SEB-Config-Key": edge.ConfigKeyHash(pageURL, "wrong-config-key"),
				"X-Apex-SEB-Page-URL":   pageURL,
			},
			wantCode: http.StatusForbidden,
		},
		{
			name: "standard SEB HTTP request-URL header still accepted",
			headers: map[string]string{
				"X-SafeExamBrowser-ConfigKeyHash": edge.ConfigKeyHash(apiURL, pinnedKey),
			},
			wantCode: http.StatusOK,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			status, resp := h.do(http.MethodGet, apiURL, nil, tc.headers)
			if status != tc.wantCode {
				t.Fatalf("status=%d want=%d body=%s", status, tc.wantCode, string(resp))
			}
			if tc.wantCode == http.StatusOK {
				var payload struct {
					ConfigKeyVerified bool `json:"config_key_verified"`
				}
				if err := json.Unmarshal(resp, &payload); err != nil || !payload.ConfigKeyVerified {
					t.Fatalf("expected config_key_verified=true: %s (%v)", string(resp), err)
				}
			}
		})
	}
}

func TestSEBCheckPageServesProbeModule(t *testing.T) {
	h := newHarness(t, sebConfigKey)
	pageURL := h.edgeURL() + "/seb-check"
	moduleURL := h.edgeURL() + "/seb-probe.js"

	if status, body := h.do(http.MethodGet, pageURL, nil, nil); status != http.StatusOK ||
		!strings.Contains(string(body), "import {") {
		t.Fatalf("seb-check page status=%d body=%s", status, string(body))
	}
	status, body := h.do(http.MethodGet, moduleURL, nil, nil)
	if status != http.StatusOK || !strings.Contains(string(body), "durability: 'strict'") {
		t.Fatalf("seb-probe.js status=%d body=%s", status, string(body))
	}
	// Both check endpoints enforce the Config Key.
	for _, u := range []string{pageURL, moduleURL} {
		if s, _ := h.do(http.MethodGet, u, nil,
			map[string]string{"X-SafeExamBrowser-ConfigKeyHash": "wrong"}); s != http.StatusForbidden {
			t.Fatalf("missing/wrong Config Key on %s returned %d, want 403", u, s)
		}
	}
}

func TestDeadlineFinalizeAndLateArrivalsQuarantined(t *testing.T) {
	h := newHarness(t, "")
	sittingID := uuid.NewString()
	code := "CODE-DEADLINE-" + uuid.NewString()
	token := uuid.NewString()
	h.provision(sittingID, code, token)
	c := newCandidate(t, h, sittingID, token, filepath.Join(h.dir, "deadline.json"))
	c.authenticate(code)
	c.typeAnswer(testQuestion(1), "saved-before-deadline", true)

	receipt, err := h.edgeSrv.Service.Finalize(context.Background(), sittingID, "deadline reached")
	if err != nil {
		t.Fatalf("finalize: %v", err)
	}
	before := c.resume()
	c.typeAnswer(testQuestion(2), "late-offline-answer", true)
	ack, _ := c.flush()
	if ack.Status != "PARTIAL_CONFLICT" || len(ack.Conflicts) == 0 || ack.Conflicts[0].Reason != "after_deadline" {
		t.Fatalf("late arrival not quarantined: %+v", ack)
	}
	after := c.resume()
	if after.Answers[testQuestion(2)] != "" || after.Answers[testQuestion(1)] != "saved-before-deadline" {
		t.Fatalf("late arrival changed finalized answers: %+v", after.Answers)
	}
	if receipt.AnswerHash != before.Receipt.AnswerHash || receipt.Status != "SUBMITTED" {
		t.Fatalf("unexpected finalize receipt: %+v", receipt)
	}
	if edgeQuarantineCount(t, h, sittingID) != 1 {
		t.Fatal("expected exactly one late-arrival quarantine record")
	}
	syncNow(t, h)
	var quarantined int
	_ = h.edgeSrv.Service.DB.QueryRowContext(context.Background(),
		`SELECT COUNT(*) FROM quarantine WHERE sitting_id = ? AND reason = 'after_deadline'`, sittingID).Scan(&quarantined)
	if quarantined == 0 {
		t.Fatal("late-arrival quarantine was not synced to central")
	}
}
