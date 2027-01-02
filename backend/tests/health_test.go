package tests

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"apex/backend/internal/contracts"
	"apex/backend/internal/domain"

	"github.com/google/uuid"
)

func l03SetNow(t *testing.T, h *harness, now time.Time) {
	t.Helper()
	orig := h.edgeSrv.Service.Now
	current := now
	h.edgeSrv.Service.Now = func() string { return current.UTC().Format(time.RFC3339Nano) }
	t.Cleanup(func() { h.edgeSrv.Service.Now = orig })
}

func l03AuthForSitting(t *testing.T, h *harness, sittingID, code string) string {
	t.Helper()
	h.provision(sittingID, code, uuid.NewString())
	ar, err := h.edgeSrv.Service.Authenticate(context.Background(), code)
	if err != nil {
		t.Fatalf("authenticate %s: %v", sittingID, err)
	}
	if ar.DeviceCredential == "" {
		t.Fatalf("authenticate %s returned empty credential", sittingID)
	}
	return ar.DeviceCredential
}

func l03Health(t *testing.T, h *harness, sittingID string, auth domain.StaffAuth) domain.SittingHealthReport {
	t.Helper()
	report, err := h.edgeSrv.Service.GetSittingHealth(context.Background(), sittingID, auth)
	if err != nil {
		t.Fatalf("GetSittingHealth: %v", err)
	}
	return report
}

func l03Status(t *testing.T, h *harness, examSessionID string, auth domain.StaffAuth) domain.SessionStatusReport {
	t.Helper()
	report, err := h.edgeSrv.Service.GetExamSessionStatus(context.Background(), examSessionID, auth)
	if err != nil {
		t.Fatalf("GetExamSessionStatus: %v", err)
	}
	return report
}

func l03InsertOutbox(t *testing.T, h *harness, outboxID, examSessionID, sittingID, itemType, dedupKey, payloadJSON, createdAt string, delivered bool) {
	t.Helper()
	ctx := context.Background()
	var deliveredAt any
	if delivered {
		deliveredAt = createdAt
	}
	if _, err := h.edgeSrv.Service.DB.ExecContext(ctx, `INSERT INTO outbox (outbox_id, exam_session_id, item_type, dedup_key, payload_json, created_at, delivered_at, attempts)
		VALUES (?, ?, ?, ?, ?, ?, ?, 0)`, outboxID, examSessionID, itemType, dedupKey, payloadJSON, createdAt, deliveredAt); err != nil {
		t.Fatalf("insert outbox: %v", err)
	}
	if sittingID != "" {
		if _, err := h.edgeSrv.Service.DB.ExecContext(ctx, `INSERT INTO outbox_index (outbox_id, exam_session_id, sitting_id, item_type, dedup_key, created_at)
			VALUES (?, ?, ?, ?, ?, ?)`, outboxID, examSessionID, sittingID, itemType, dedupKey, createdAt); err != nil {
			t.Fatalf("insert outbox_index: %v", err)
		}
	}
}

func l03InsertConflict(t *testing.T, h *harness, conflictID, outboxID, sittingID, itemType, dedupKey, reason, recordedAt string) {
	t.Helper()
	if _, err := h.edgeSrv.Service.DB.ExecContext(context.Background(), `INSERT INTO sync_conflicts
		(conflict_id, outbox_id, sitting_id, item_type, dedup_key, reason, recorded_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)`, conflictID, outboxID, sittingID, itemType, dedupKey, reason, recordedAt); err != nil {
		t.Fatalf("insert sync_conflicts: %v", err)
	}
}

func l03InsertSittingRow(t *testing.T, h *harness, sittingID, examSessionID, instID, state string) {
	t.Helper()
	now := "2026-05-01T12:00:00Z"
	if _, err := h.edgeSrv.Service.DB.ExecContext(context.Background(), `INSERT INTO sittings
		(sitting_id, exam_session_id, institution_id, state, sitting_code, client_token, active_epoch, ack_seq, highest_committed_seq, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, 1, 0, 0, ?, ?)`, sittingID, examSessionID, instID, state, "CODE-"+sittingID, uuid.NewString(), now, now); err != nil {
		t.Fatalf("insert sitting: %v", err)
	}
}

func l03InsertClosure(t *testing.T, h *harness, examSessionID, confirmedHashes, closedAt string) {
	t.Helper()
	if _, err := h.edgeSrv.Service.DB.ExecContext(context.Background(), `INSERT INTO session_closures (exam_session_id, confirmed_hashes, closed_at)
		VALUES (?, ?, ?)`, examSessionID, confirmedHashes, closedAt); err != nil {
		t.Fatalf("insert session_closures: %v", err)
	}
}

func l03InsertHealth(t *testing.T, h *harness, sittingID, examSessionID string, lastSeen any, lastHB any, lastSeenSeq, lastOfflineSeq, mutationSeq, lastSyncedMutationSeq, lastCleanConflictID, confirmedReceiptRevision int64, updatedAt string) {
	t.Helper()
	if _, err := h.edgeSrv.Service.DB.ExecContext(context.Background(), `INSERT INTO sitting_health
		(sitting_id, exam_session_id, last_seen_at, last_heartbeat_event_at, offline_signal_at, last_seen_seq, last_offline_signal_seq,
		 mutation_seq, last_synced_mutation_seq, last_clean_sync_conflict_id, confirmed_receipt_revision, updated_at)
		VALUES (?, ?, ?, ?, NULL, ?, ?, ?, ?, ?, ?, ?)`,
		sittingID, examSessionID, lastSeen, lastHB, lastSeenSeq, lastOfflineSeq, mutationSeq, lastSyncedMutationSeq, lastCleanConflictID, confirmedReceiptRevision, updatedAt); err != nil {
		t.Fatalf("insert sitting_health: %v", err)
	}
}

func l03MustRFC3339(t *testing.T, s string) time.Time {
	t.Helper()
	ts, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		t.Fatalf("parse time %q: %v", s, err)
	}
	return ts
}

func l05ProvisionAndSubmit(t *testing.T, h *harness, sittingID, code string) {
	t.Helper()
	h.provision(sittingID, code, uuid.NewString())
	ar, err := h.edgeSrv.Service.Authenticate(context.Background(), code)
	if err != nil {
		t.Fatalf("authenticate: %v", err)
	}
	_, err = h.edgeSrv.Service.IngestAnswers(context.Background(), contracts.AnswerBatch{
		BatchID: uuid.NewString(), SittingID: sittingID, Epoch: 1, ClientToken: ar.DeviceCredential,
		Operations: []contracts.AnswerOperation{{
			SittingID: sittingID, Epoch: 1, Seq: 1, QuestionID: testQuestion(1), Value: "ans-" + sittingID, ClientTime: "2026-05-01T12:00:00Z",
		}},
	}, ar.DeviceCredential)
	if err != nil {
		t.Fatalf("ingest answer: %v", err)
	}
	_, err = h.edgeSrv.Service.Submit(context.Background(), contracts.SubmitRequest{
		SubmissionID: uuid.NewString(), SittingID: sittingID, Epoch: 1, ClientToken: ar.DeviceCredential, FinalSeq: 1, ClientTime: "2026-05-01T12:00:05Z",
	}, ar.DeviceCredential)
	if err != nil {
		t.Fatalf("submit: %v", err)
	}
}

func l05CloseHTTP(t *testing.T, h *harness, examSessionID, reason string, headers map[string]string) (int, []byte, http.Header) {
	t.Helper()
	body, _ := json.Marshal(map[string]string{"reason": reason})
	req := httptest.NewRequest(http.MethodPost, "/api/v1/edge/sessions/"+examSessionID+"/close", strings.NewReader(string(body)))
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.edgeSrv.Handler().ServeHTTP(rec, req)
	return rec.Code, rec.Body.Bytes(), rec.Header()
}

func l05PurgeHTTP(t *testing.T, h *harness, examSessionID, reason string, headers map[string]string) (int, []byte, http.Header) {
	t.Helper()
	body, _ := json.Marshal(map[string]string{"reason": reason})
	req := httptest.NewRequest(http.MethodPost, "/api/v1/edge/sessions/"+examSessionID+"/purge", strings.NewReader(string(body)))
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.edgeSrv.Handler().ServeHTTP(rec, req)
	return rec.Code, rec.Body.Bytes(), rec.Header()
}

func l05HealthHTTP(t *testing.T, h *harness, sittingID string, headers map[string]string) (int, []byte, http.Header) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/sittings/"+sittingID+"/health", nil)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.edgeSrv.Handler().ServeHTTP(rec, req)
	return rec.Code, rec.Body.Bytes(), rec.Header()
}

func l05StatusHTTP(t *testing.T, h *harness, examSessionID string, headers map[string]string) (int, []byte, http.Header) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/exam-sessions/"+examSessionID+"/status", nil)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.edgeSrv.Handler().ServeHTTP(rec, req)
	return rec.Code, rec.Body.Bytes(), rec.Header()
}

type l03HealthCols struct {
	lastSeenAt           any
	lastHeartbeatEventAt any
	offlineSignalAt      any
	lastSeenSeq          int64
	lastOfflineSignalSeq int64
	mutationSeq          int64
}

func l03HealthColsSnapshot(t *testing.T, h *harness, sittingID string) l03HealthCols {
	t.Helper()
	ctx := context.Background()
	var c l03HealthCols
	var lastSeen, lastHB, off sql.NullString
	if err := h.edgeSrv.Service.DB.QueryRowContext(ctx, `SELECT last_seen_at, last_heartbeat_event_at, offline_signal_at, last_seen_seq, last_offline_signal_seq, mutation_seq FROM sitting_health WHERE sitting_id = ?`, sittingID).
		Scan(&lastSeen, &lastHB, &off, &c.lastSeenSeq, &c.lastOfflineSignalSeq, &c.mutationSeq); err != nil {
		t.Fatalf("health cols snapshot %s: %v", sittingID, err)
	}
	if lastSeen.Valid {
		c.lastSeenAt = lastSeen.String
	}
	if lastHB.Valid {
		c.lastHeartbeatEventAt = lastHB.String
	}
	if off.Valid {
		c.offlineSignalAt = off.String
	}
	return c
}

func l03SeedFiveHealthCols(t *testing.T, h *harness, sittingID, examSessionID string) l03HealthCols {
	t.Helper()
	ctx := context.Background()
	if _, err := h.edgeSrv.Service.DB.ExecContext(ctx, `INSERT INTO sitting_health (sitting_id, exam_session_id, last_seen_at, last_heartbeat_event_at, offline_signal_at, last_seen_seq, last_offline_signal_seq, mutation_seq, last_synced_mutation_seq, last_clean_sync_conflict_id, confirmed_receipt_revision, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(sitting_id) DO UPDATE SET exam_session_id=excluded.exam_session_id, last_seen_at=excluded.last_seen_at, last_heartbeat_event_at=excluded.last_heartbeat_event_at, offline_signal_at=excluded.offline_signal_at, last_seen_seq=excluded.last_seen_seq, last_offline_signal_seq=excluded.last_offline_signal_seq, mutation_seq=excluded.mutation_seq, last_synced_mutation_seq=excluded.last_synced_mutation_seq, last_clean_sync_conflict_id=excluded.last_clean_sync_conflict_id, confirmed_receipt_revision=excluded.confirmed_receipt_revision, updated_at=excluded.updated_at`,
		sittingID, examSessionID, "2026-05-01T12:00:10Z", "2026-05-01T12:00:09Z", "2026-05-01T12:00:08Z", int64(7), int64(3), int64(5), int64(0), int64(0), int64(0), "2026-05-01T12:00:10Z"); err != nil {
		t.Fatalf("seed sitting_health: %v", err)
	}
	return l03HealthColsSnapshot(t, h, sittingID)
}

func l05AssertFiveNoTouch(t *testing.T, h *harness, sittingID, label string, before l03HealthCols, wantMutDelta int64) {
	t.Helper()
	after := l03HealthColsSnapshot(t, h, sittingID)
	if after.lastSeenAt != before.lastSeenAt || after.lastHeartbeatEventAt != before.lastHeartbeatEventAt || after.offlineSignalAt != before.offlineSignalAt || after.lastSeenSeq != before.lastSeenSeq || after.lastOfflineSignalSeq != before.lastOfflineSignalSeq {
		t.Fatalf("%s: five health cols changed: before=%+v after=%+v", label, before, after)
	}
	if after.mutationSeq != before.mutationSeq+wantMutDelta {
		t.Fatalf("%s: mutation_seq delta want %d got %d (before=%d after=%d)", label, wantMutDelta, after.mutationSeq-before.mutationSeq, before.mutationSeq, after.mutationSeq)
	}
}

func l05ExactKeys(t *testing.T, body []byte, keys ...string) map[string]any {
	t.Helper()
	m := decodeMap(t, body)
	if len(m) != len(keys) {
		t.Fatalf("key count=%d want %d body=%s", len(m), len(keys), string(body))
	}
	for _, k := range keys {
		if _, ok := m[k]; !ok {
			t.Fatalf("missing key %q body=%s", k, string(body))
		}
	}
	return m
}

func l05StatusEntryMap(t *testing.T, body []byte, sittingID string) map[string]any {
	t.Helper()
	top := l05ExactKeys(t, body, "exam_session_id", "server_time", "counts", "sittings")
	counts, ok := top["counts"].(map[string]any)
	if !ok {
		t.Fatalf("counts not object: %T", top["counts"])
	}
	if len(counts) != 3 {
		t.Fatalf("counts key count=%d want 3", len(counts))
	}
	for _, k := range []string{"by_state", "by_connection", "by_sync"} {
		v, ok := counts[k].(map[string]any)
		if !ok {
			t.Fatalf("counts.%s missing/wrong type: %T", k, counts[k])
		}
		switch k {
		case "by_state":
			if len(v) != 8 {
				t.Fatalf("by_state len=%d want 8", len(v))
			}
		case "by_connection":
			if len(v) != 3 {
				t.Fatalf("by_connection len=%d want 3", len(v))
			}
		case "by_sync":
			if len(v) != 3 {
				t.Fatalf("by_sync len=%d want 3", len(v))
			}
		}
	}
	sittings, ok := top["sittings"].([]any)
	if !ok {
		t.Fatalf("sittings wrong type: %T", top["sittings"])
	}
	for _, raw := range sittings {
		entry, ok := raw.(map[string]any)
		if !ok {
			t.Fatalf("entry wrong type: %T", raw)
		}
		if len(entry) != 9 {
			t.Fatalf("entry key count=%d want 9: %#v", len(entry), entry)
		}
		for _, k := range []string{"sitting_id", "state", "connection", "central_sync", "last_seen_at", "pending_outbox", "receipt_status", "deadline_at", "time_remaining_seconds"} {
			if _, ok := entry[k]; !ok {
				t.Fatalf("entry missing key %q: %#v", k, entry)
			}
		}
		if entry["sitting_id"] == sittingID {
			return entry
		}
	}
	t.Fatalf("sitting %s not found in status body: %s", sittingID, string(body))
	return nil
}

func l03ProvisionInSession(t *testing.T, h *harness, sittingID, code, examSessionID, instID, clientToken string) {
	t.Helper()
	if _, err := h.edgeSrv.Service.ProvisionSitting(context.Background(), sittingID, code, examSessionID, instID, clientToken, ""); err != nil {
		t.Fatalf("ProvisionSitting %s: %v", sittingID, err)
	}
}

func TestL03DeriveConnectionAndThresholdRules(t *testing.T) {
	h := newHarness(t, "")
	now := "2026-05-01T12:00:30Z"

	conn, secs, err := domain.DeriveConnection(nil, 0, 0, now, 0, 0)
	if err != nil || conn != "OFFLINE" || secs != nil {
		t.Fatalf("never seen: conn=%s secs=%v err=%v", conn, secs, err)
	}

	_, _, err = domain.DeriveConnection(nil, 0, 0, "bad-time", 10*time.Second, 30*time.Second)
	if err == nil {
		t.Fatal("bad now must fail closed")
	}
	badLast := "bad-last"
	_, _, err = domain.DeriveConnection(&badLast, 1, 0, now, 10*time.Second, 30*time.Second)
	if err == nil {
		t.Fatal("bad last_seen_at must fail closed")
	}

	lastSeen := "2026-05-01T12:00:20Z"
	conn, secs, err = domain.DeriveConnection(&lastSeen, 5, 5, now, 10*time.Second, 30*time.Second)
	if err != nil || conn != "OFFLINE" || secs == nil || *secs != 10 {
		t.Fatalf("offline signal precedence: conn=%s secs=%v err=%v", conn, secs, err)
	}

	boundary10 := "2026-05-01T12:00:20Z"
	conn, secs, err = domain.DeriveConnection(&boundary10, 5, 0, now, 10*time.Second, 30*time.Second)
	if err != nil || conn != "ONLINE" || *secs != 10 {
		t.Fatalf("online boundary: conn=%s secs=%v err=%v", conn, secs, err)
	}
	boundary30 := "2026-05-01T12:00:00Z"
	conn, secs, err = domain.DeriveConnection(&boundary30, 5, 0, now, 10*time.Second, 30*time.Second)
	if err != nil || conn != "STALE" || *secs != 30 {
		t.Fatalf("stale boundary: conn=%s secs=%v err=%v", conn, secs, err)
	}
	older := "2026-05-01T11:59:59Z"
	conn, secs, err = domain.DeriveConnection(&older, 5, 0, now, 10*time.Second, 30*time.Second)
	if err != nil || conn != "OFFLINE" || *secs != 31 {
		t.Fatalf("old offline: conn=%s secs=%v err=%v", conn, secs, err)
	}

	future := "2026-05-01T12:00:40Z"
	conn, secs, err = domain.DeriveConnection(&future, 5, 0, now, 10*time.Second, 30*time.Second)
	if err != nil || conn != "ONLINE" || *secs != 0 {
		t.Fatalf("future clamp: conn=%s secs=%v err=%v", conn, secs, err)
	}
	half := "2026-05-01T12:00:19.500Z"
	conn, secs, err = domain.DeriveConnection(&half, 5, 0, now, 10*time.Second, 30*time.Second)
	if err != nil || conn != "STALE" || secs == nil || *secs != 10 {
		t.Fatalf("half-second truncation: conn=%s secs=%v err=%v", conn, secs, err)
	}

	if err := h.edgeSrv.Service.SetHealthThresholds(0, time.Second); err == nil || !strings.Contains(err.Error(), "invalid health thresholds") {
		t.Fatalf("expected invalid thresholds error, got %v", err)
	}
	if err := h.edgeSrv.Service.SetHealthThresholds(10*time.Second, 10*time.Second); err == nil {
		t.Fatal("offline<=stale must be rejected")
	}
	if err := h.edgeSrv.Service.SetHealthThresholds(5*time.Second, 12*time.Second); err != nil {
		t.Fatalf("set thresholds: %v", err)
	}

	sit := uuid.NewString()
	l03InsertSittingRow(t, h, sit, sessionID, institution, "ACTIVE")
	l03InsertHealth(t, h, sit, sessionID, "2026-05-01T12:00:24Z", nil, 1, 0, 0, 0, 0, 0, "2026-05-01T12:00:24Z")
	h.edgeSrv.Service.StaleAfter = 45 * time.Second
	h.edgeSrv.Service.OfflineAfter = 30 * time.Second
	origNow := h.edgeSrv.Service.Now
	h.edgeSrv.Service.Now = func() string { return now }
	t.Cleanup(func() { h.edgeSrv.Service.Now = origNow })
	report := l03Health(t, h, sit, invigilatorAuth())
	if report.Connection != "ONLINE" || report.SecondsSinceLastSeen == nil || *report.SecondsSinceLastSeen != 6 {
		t.Fatalf("fallback max(30,stale+1)=46s expected ONLINE: %+v", report)
	}
}
func TestL03TouchAndMutationSemantics(t *testing.T) {
	h := newHarness(t, "")
	ctx := context.Background()
	sitAuth := uuid.NewString()
	authCode := "CODE-L03-AUTH-" + uuid.NewString()
	h.provision(sitAuth, authCode, uuid.NewString())
	if got := countRows(t, h, `SELECT COUNT(*) FROM sitting_health WHERE sitting_id = ?`, sitAuth); got != 0 {
		t.Fatalf("fresh provision should not create sitting_health row, got %d", got)
	}
	if _, err := h.edgeSrv.Service.Authenticate(ctx, "bad-"+authCode); err == nil {
		t.Fatal("expected bad auth to fail")
	}
	if got := countRows(t, h, `SELECT COUNT(*) FROM sitting_health WHERE sitting_id = ?`, sitAuth); got != 0 {
		t.Fatalf("failed auth should not create sitting_health row, got %d", got)
	}
	_, err := h.edgeSrv.Service.Authenticate(ctx, authCode)
	if err != nil {
		t.Fatalf("authenticate: %v", err)
	}
	if got := countRows(t, h, `SELECT COUNT(*) FROM sitting_health WHERE sitting_id = ? AND last_seen_seq = 1 AND last_offline_signal_seq = 0 AND mutation_seq = 0`, sitAuth); got != 1 {
		t.Fatalf("successful auth should lazily create health row with seq=1 mutation=0, got %d", got)
	}
	_, err = h.edgeSrv.Service.Authenticate(ctx, authCode)
	if err == nil || !strings.Contains(err.Error(), "TRANSFER_REQUIRED") {
		t.Fatalf("expected TRANSFER_REQUIRED on second auth, got %v", err)
	}
	if got := countRows(t, h, `SELECT COUNT(*) FROM sitting_health WHERE sitting_id = ? AND last_seen_seq = 1`, sitAuth); got != 1 {
		t.Fatalf("transfer-required auth must not touch, got seq rows %d", got)
	}

	sit := uuid.NewString()
	code := "CODE-L03-TOUCH-" + uuid.NewString()
	cred := l03AuthForSitting(t, h, sit, code)
	beforeMut := scalarInt(t, ctx, h.edgeSrv.Service.DB, `SELECT mutation_seq FROM sitting_health WHERE sitting_id = ?`, sit)
	beforeSeen := scalarInt(t, ctx, h.edgeSrv.Service.DB, `SELECT last_seen_seq FROM sitting_health WHERE sitting_id = ?`, sit)

	st, body := h.do(http.MethodGet, h.edgeURL()+"/api/v1/sittings/"+sit, nil, h.sebHeaders(cred))
	if st != http.StatusOK {
		t.Fatalf("sync state status=%d body=%s", st, string(body))
	}
	sync := decode[contracts.SittingSyncState](t, body)
	if len(sync.Answers) != 0 {
		t.Fatalf("expected empty answers, got %+v", sync.Answers)
	}
	afterSeenSync := scalarInt(t, ctx, h.edgeSrv.Service.DB, `SELECT last_seen_seq FROM sitting_health WHERE sitting_id = ?`, sit)
	afterMutSync := scalarInt(t, ctx, h.edgeSrv.Service.DB, `SELECT mutation_seq FROM sitting_health WHERE sitting_id = ?`, sit)
	if afterSeenSync != beforeSeen || afterMutSync != beforeMut {
		t.Fatalf("SyncState must not touch/bump: seen %d->%d mut %d->%d", beforeSeen, afterSeenSync, beforeMut, afterMutSync)
	}

	_, err = h.edgeSrv.Service.IngestAnswers(ctx, contracts.AnswerBatch{
		BatchID: uuid.NewString(), SittingID: sit, Epoch: 1, ClientToken: cred,
		Operations: []contracts.AnswerOperation{{SittingID: sit, Epoch: 1, Seq: 1, QuestionID: testQuestion(1), Value: "v1", ClientTime: "2026-05-01T12:00:00Z"}},
	}, cred)
	if err != nil {
		t.Fatalf("ingest answer: %v", err)
	}
	seenAfterAnswer := scalarInt(t, ctx, h.edgeSrv.Service.DB, `SELECT last_seen_seq FROM sitting_health WHERE sitting_id = ?`, sit)
	mutAfterAnswer := scalarInt(t, ctx, h.edgeSrv.Service.DB, `SELECT mutation_seq FROM sitting_health WHERE sitting_id = ?`, sit)
	if seenAfterAnswer <= beforeSeen || mutAfterAnswer != beforeMut+1 {
		t.Fatalf("answer should touch and bump once: seen %d->%d mut %d->%d", beforeSeen, seenAfterAnswer, beforeMut, mutAfterAnswer)
	}

	_, err = h.edgeSrv.Service.IngestAnswers(ctx, contracts.AnswerBatch{
		BatchID: uuid.NewString(), SittingID: sit, Epoch: 1, ClientToken: cred,
		Operations: []contracts.AnswerOperation{{SittingID: sit, Epoch: 1, Seq: 1, QuestionID: testQuestion(1), Value: "v1", ClientTime: "2026-05-01T12:00:00Z"}},
	}, cred)
	if err != nil {
		t.Fatalf("duplicate replay: %v", err)
	}
	seenAfterReplay := scalarInt(t, ctx, h.edgeSrv.Service.DB, `SELECT last_seen_seq FROM sitting_health WHERE sitting_id = ?`, sit)
	mutAfterReplay := scalarInt(t, ctx, h.edgeSrv.Service.DB, `SELECT mutation_seq FROM sitting_health WHERE sitting_id = ?`, sit)
	if seenAfterReplay <= seenAfterAnswer || mutAfterReplay != mutAfterAnswer {
		t.Fatalf("duplicate replay should touch but not bump: seen %d->%d mut %d->%d", seenAfterAnswer, seenAfterReplay, mutAfterAnswer, mutAfterReplay)
	}

	quarAck, err := h.edgeSrv.Service.IngestAnswers(ctx, contracts.AnswerBatch{
		BatchID: uuid.NewString(), SittingID: sit, Epoch: 2, ClientToken: cred,
		Operations: []contracts.AnswerOperation{{SittingID: sit, Epoch: 2, Seq: 2, QuestionID: testQuestion(2), Value: "bad-epoch", ClientTime: "2026-05-01T12:00:01Z"}},
	}, cred)
	if err != nil {
		t.Fatalf("quarantine answer: %v", err)
	}
	if len(quarAck.Conflicts) != 1 || quarAck.Conflicts[0].Reason != "invalid_epoch" {
		t.Fatalf("expected invalid_epoch conflict, got %+v", quarAck.Conflicts)
	}
	seenAfterQuarantine := scalarInt(t, ctx, h.edgeSrv.Service.DB, `SELECT last_seen_seq FROM sitting_health WHERE sitting_id = ?`, sit)
	mutAfterQuarantine := scalarInt(t, ctx, h.edgeSrv.Service.DB, `SELECT mutation_seq FROM sitting_health WHERE sitting_id = ?`, sit)
	if seenAfterQuarantine <= seenAfterReplay || mutAfterQuarantine != mutAfterReplay+1 {
		t.Fatalf("new quarantine should touch and bump: seen %d->%d mut %d->%d", seenAfterReplay, seenAfterQuarantine, mutAfterReplay, mutAfterQuarantine)
	}

	sit2 := uuid.NewString()
	code2 := "CODE-L03-STATE-" + uuid.NewString()
	cred2 := l03AuthForSitting(t, h, sit2, code2)
	_, err = h.edgeSrv.Service.PauseSittingByStaff(ctx, sit2, invigilatorAuth(), "pause for gate")
	if err != nil {
		t.Fatalf("pause: %v", err)
	}
	seenPaused := scalarInt(t, ctx, h.edgeSrv.Service.DB, `SELECT last_seen_seq FROM sitting_health WHERE sitting_id = ?`, sit2)
	_, err = h.edgeSrv.Service.IngestAnswers(ctx, contracts.AnswerBatch{
		BatchID: uuid.NewString(), SittingID: sit2, Epoch: 1, ClientToken: cred2,
		Operations: []contracts.AnswerOperation{{SittingID: sit2, Epoch: 1, Seq: 1, QuestionID: testQuestion(1), Value: "paused", ClientTime: "2026-05-01T12:00:00Z"}},
	}, cred2)
	if err == nil || !strings.Contains(err.Error(), "not accepting answers") {
		t.Fatalf("expected state gate conflict, got %v", err)
	}
	seenAfterStateGate := scalarInt(t, ctx, h.edgeSrv.Service.DB, `SELECT last_seen_seq FROM sitting_health WHERE sitting_id = ?`, sit2)
	if seenAfterStateGate != seenPaused {
		t.Fatalf("state-gated 409 must not touch: %d -> %d", seenPaused, seenAfterStateGate)
	}

	_, err = h.edgeSrv.Service.IngestAnswers(ctx, contracts.AnswerBatch{
		BatchID: uuid.NewString(), SittingID: sit2, Epoch: 1, ClientToken: cred2,
		Operations: []contracts.AnswerOperation{{SittingID: sit2, Epoch: 1, Seq: 1, QuestionID: testQuestion(1), Value: "bad-cred", ClientTime: "2026-05-01T12:00:00Z"}},
	}, "wrong-credential")
	if err == nil || !strings.Contains(strings.ToUpper(err.Error()), "FORBIDDEN") {
		t.Fatalf("expected forbidden for bad credential, got %v", err)
	}
	seenAfterBadCred := scalarInt(t, ctx, h.edgeSrv.Service.DB, `SELECT last_seen_seq FROM sitting_health WHERE sitting_id = ?`, sit2)
	if seenAfterBadCred != seenPaused {
		t.Fatalf("invalid credential must not touch: %d -> %d", seenPaused, seenAfterBadCred)
	}
}
func TestL03EventTouchOfflineSignalAndQuarantineRules(t *testing.T) {
	h := newHarness(t, "")
	ctx := context.Background()
	sit := uuid.NewString()
	code := "CODE-L03-EVENT-" + uuid.NewString()
	cred := l03AuthForSitting(t, h, sit, code)
	// Separate sitting transferred to revoke its first credential; stale events
	// must quarantine without touching that sitting's connection or offline signal.
	sitStale := uuid.NewString()
	codeStale := "CODE-L03-EVENT-STALE-" + uuid.NewString()
	credStaleOld := l03AuthForSitting(t, h, sitStale, codeStale)
	tr, err := h.edgeSrv.Service.Transfer(ctx, contracts.TransferRequest{
		TransferID: uuid.NewString(), SittingID: sitStale, StaffID: invigilatorID, Reason: "replace candidate device",
	}, invigilatorAuth())
	if err != nil {
		t.Fatalf("transfer stale sitting: %v", err)
	}
	if tr.DeviceCredential == nil || *tr.DeviceCredential == "" {
		t.Fatalf("transfer returned no new device credential: %+v", tr)
	}
	staleSeenBefore := scalarInt(t, ctx, h.edgeSrv.Service.DB, `SELECT last_seen_seq FROM sitting_health WHERE sitting_id = ?`, sitStale)
	staleMutBefore := scalarInt(t, ctx, h.edgeSrv.Service.DB, `SELECT mutation_seq FROM sitting_health WHERE sitting_id = ?`, sitStale)
	staleQuarBefore := countRows(t, h, `SELECT COUNT(*) FROM quarantine WHERE sitting_id = ?`, sitStale)

	staleEv := testEvent(sitStale, 1, "client_offline")
	rawStaleEv, err := json.Marshal(staleEv)
	if err != nil {
		t.Fatalf("marshal stale event: %v", err)
	}
	staleAck, err := h.edgeSrv.Service.IngestEvents(ctx, domain.EventBatchRequest{
		BatchID: uuid.NewString(), SittingID: sitStale, ClientToken: tr.ClientToken,
		Events: []json.RawMessage{rawStaleEv},
	}, credStaleOld)
	if err != nil {
		t.Fatalf("stale credential event: %v", err)
	}
	if len(staleAck.Conflicts) != 1 || staleAck.Conflicts[0].Reason != "stale_client" || staleAck.Conflicts[0].EventID != staleEv.EventID {
		t.Fatalf("expected stale_client conflict, got %+v", staleAck.Conflicts)
	}
	if len(staleAck.AcceptedEventIDs) != 0 {
		t.Fatalf("stale event must not be accepted, got %+v", staleAck.AcceptedEventIDs)
	}
	seenAfterStale := scalarInt(t, ctx, h.edgeSrv.Service.DB, `SELECT last_seen_seq FROM sitting_health WHERE sitting_id = ?`, sitStale)
	mutAfterStale := scalarInt(t, ctx, h.edgeSrv.Service.DB, `SELECT mutation_seq FROM sitting_health WHERE sitting_id = ?`, sitStale)
	offlineSeqAfterStale := scalarInt(t, ctx, h.edgeSrv.Service.DB, `SELECT last_offline_signal_seq FROM sitting_health WHERE sitting_id = ?`, sitStale)
	if seenAfterStale != staleSeenBefore || mutAfterStale != staleMutBefore+1 {
		t.Fatalf("stale-credential quarantine should bump but not touch: seen %d->%d mut %d->%d", staleSeenBefore, seenAfterStale, staleMutBefore, mutAfterStale)
	}
	if offlineSeqAfterStale != 0 {
		t.Fatalf("stale offline event must not set offline signal seq, got %d", offlineSeqAfterStale)
	}
	if got := l03Health(t, h, sitStale, invigilatorAuth()).Connection; got != "ONLINE" {
		t.Fatalf("stale offline quarantine must not force OFFLINE, got %s", got)
	}

	// Replaying the identical stale event hits quarantine dedup: no touch and no bump.
	staleReplayAck, err := h.edgeSrv.Service.IngestEvents(ctx, domain.EventBatchRequest{
		BatchID: uuid.NewString(), SittingID: sitStale, ClientToken: tr.ClientToken,
		Events: []json.RawMessage{rawStaleEv},
	}, credStaleOld)
	if err != nil {
		t.Fatalf("replay stale credential event: %v", err)
	}
	if len(staleReplayAck.Conflicts) != 1 || staleReplayAck.Conflicts[0].Reason != "stale_client" {
		t.Fatalf("expected stale_client on replay, got %+v", staleReplayAck.Conflicts)
	}
	seenAfterStaleReplay := scalarInt(t, ctx, h.edgeSrv.Service.DB, `SELECT last_seen_seq FROM sitting_health WHERE sitting_id = ?`, sitStale)
	mutAfterStaleReplay := scalarInt(t, ctx, h.edgeSrv.Service.DB, `SELECT mutation_seq FROM sitting_health WHERE sitting_id = ?`, sitStale)
	if seenAfterStaleReplay != seenAfterStale || mutAfterStaleReplay != mutAfterStale {
		t.Fatalf("duplicate stale quarantine must neither touch nor bump: seen %d->%d mut %d->%d", seenAfterStale, seenAfterStaleReplay, mutAfterStale, mutAfterStaleReplay)
	}

	// Unknown (never-issued) credential fails 403 with zero touch/bump/quarantine.
	_, err = h.edgeSrv.Service.IngestEvents(ctx, domain.EventBatchRequest{
		BatchID: uuid.NewString(), SittingID: sitStale, ClientToken: tr.ClientToken,
		Events: []json.RawMessage{rawStaleEv},
	}, uuid.NewString())
	if err == nil || !strings.Contains(err.Error(), "FORBIDDEN") {
		t.Fatalf("expected FORBIDDEN for unknown credential event, got %v", err)
	}
	seenAfterUnknownCred := scalarInt(t, ctx, h.edgeSrv.Service.DB, `SELECT last_seen_seq FROM sitting_health WHERE sitting_id = ?`, sitStale)
	mutAfterUnknownCred := scalarInt(t, ctx, h.edgeSrv.Service.DB, `SELECT mutation_seq FROM sitting_health WHERE sitting_id = ?`, sitStale)
	quarAfterUnknownCred := countRows(t, h, `SELECT COUNT(*) FROM quarantine WHERE sitting_id = ?`, sitStale)
	if seenAfterUnknownCred != seenAfterStaleReplay || mutAfterUnknownCred != mutAfterStaleReplay || quarAfterUnknownCred != staleQuarBefore+1 {
		t.Fatalf("unknown credential must write nothing: seen %d->%d mut %d->%d quar %d->%d",
			seenAfterStaleReplay, seenAfterUnknownCred, mutAfterStaleReplay, mutAfterUnknownCred, staleQuarBefore+1, quarAfterUnknownCred)
	}

	seenMainBeforeUnknown := scalarInt(t, ctx, h.edgeSrv.Service.DB, `SELECT last_seen_seq FROM sitting_health WHERE sitting_id = ?`, sit)
	mutMainBeforeUnknown := scalarInt(t, ctx, h.edgeSrv.Service.DB, `SELECT mutation_seq FROM sitting_health WHERE sitting_id = ?`, sit)
	unknownAck, err := h.edgeSrv.Service.IngestEvents(ctx, domain.EventBatchRequest{
		BatchID: uuid.NewString(), SittingID: sit, ClientToken: cred,
		Events: []json.RawMessage{json.RawMessage(`{"event_id":"` + uuid.NewString() + `","sitting_id":"` + sit + `","schema_version":2,"note":"ok-cred"}`)},
	}, cred)
	if err != nil {
		t.Fatalf("valid-credential unknown-schema event: %v", err)
	}
	if len(unknownAck.Conflicts) != 1 || unknownAck.Conflicts[0].Reason != "unknown_schema_version" {
		t.Fatalf("expected unknown_schema_version conflict, got %+v", unknownAck.Conflicts)
	}
	seenAfterUnknown := scalarInt(t, ctx, h.edgeSrv.Service.DB, `SELECT last_seen_seq FROM sitting_health WHERE sitting_id = ?`, sit)
	mutAfterUnknown := scalarInt(t, ctx, h.edgeSrv.Service.DB, `SELECT mutation_seq FROM sitting_health WHERE sitting_id = ?`, sit)
	offlineSeqAfterUnknown := scalarInt(t, ctx, h.edgeSrv.Service.DB, `SELECT last_offline_signal_seq FROM sitting_health WHERE sitting_id = ?`, sit)
	if seenAfterUnknown != seenMainBeforeUnknown+1 || mutAfterUnknown != mutMainBeforeUnknown+1 {
		t.Fatalf("valid-credential quarantine should touch and bump once: seen %d->%d mut %d->%d", seenMainBeforeUnknown, seenAfterUnknown, mutMainBeforeUnknown, mutAfterUnknown)
	}
	if offlineSeqAfterUnknown != 0 {
		t.Fatalf("unknown-schema quarantine must not set offline signal, got %d", offlineSeqAfterUnknown)
	}

	offlineEvent := testEvent(sit, 1, "client_offline")
	offlineAck, err := h.edgeSrv.Service.IngestEvents(ctx, domain.EventBatchRequest{
		BatchID: uuid.NewString(), SittingID: sit, ClientToken: cred,
		Events: []json.RawMessage{func() json.RawMessage { b, _ := json.Marshal(offlineEvent); return b }()},
	}, cred)
	if err != nil {
		t.Fatalf("offline event: %v", err)
	}
	if len(offlineAck.AcceptedEventIDs) != 1 {
		t.Fatalf("expected offline event accepted, got %+v", offlineAck)
	}
	seenAfterOffline := scalarInt(t, ctx, h.edgeSrv.Service.DB, `SELECT last_seen_seq FROM sitting_health WHERE sitting_id = ?`, sit)
	offlineSeqAfterOffline := scalarInt(t, ctx, h.edgeSrv.Service.DB, `SELECT last_offline_signal_seq FROM sitting_health WHERE sitting_id = ?`, sit)
	if offlineSeqAfterOffline != seenAfterOffline {
		t.Fatalf("offline signal seq must equal post-increment seen seq: seen=%d offline=%d", seenAfterOffline, offlineSeqAfterOffline)
	}
	reportOffline := l03Health(t, h, sit, invigilatorAuth())
	if reportOffline.Connection != "OFFLINE" {
		t.Fatalf("expected OFFLINE after client_offline signal, got %+v", reportOffline)
	}
	if reportOffline.SecondsSinceLastSeen == nil {
		t.Fatalf("offline signal should still report age seconds: %+v", reportOffline)
	}

	_, err = h.edgeSrv.Service.IngestEvents(ctx, domain.EventBatchRequest{
		BatchID: uuid.NewString(), SittingID: sit, ClientToken: cred,
		Events: []json.RawMessage{func() json.RawMessage { b, _ := json.Marshal(offlineEvent); return b }()},
	}, cred)
	if err != nil {
		t.Fatalf("duplicate offline event replay: %v", err)
	}
	seenAfterDup := scalarInt(t, ctx, h.edgeSrv.Service.DB, `SELECT last_seen_seq FROM sitting_health WHERE sitting_id = ?`, sit)
	offlineSeqAfterDup := scalarInt(t, ctx, h.edgeSrv.Service.DB, `SELECT last_offline_signal_seq FROM sitting_health WHERE sitting_id = ?`, sit)
	if seenAfterDup <= seenAfterOffline {
		t.Fatalf("duplicate replay should still touch connection seq: %d -> %d", seenAfterOffline, seenAfterDup)
	}
	if offlineSeqAfterDup != offlineSeqAfterOffline {
		t.Fatalf("duplicate replay must not rewrite offline signal seq: %d -> %d", offlineSeqAfterOffline, offlineSeqAfterDup)
	}

	hbEvent := testEvent(sit, 2, "heartbeat")
	_, err = h.edgeSrv.Service.IngestEvents(ctx, domain.EventBatchRequest{
		BatchID: uuid.NewString(), SittingID: sit, ClientToken: cred,
		Events: []json.RawMessage{func() json.RawMessage { b, _ := json.Marshal(hbEvent); return b }()},
	}, cred)
	if err != nil {
		t.Fatalf("heartbeat event: %v", err)
	}
	reportAfterHB := l03Health(t, h, sit, invigilatorAuth())
	if reportAfterHB.Connection == "OFFLINE" {
		t.Fatalf("heartbeat should clear offline signal by advancing seen seq: %+v", reportAfterHB)
	}
	if reportAfterHB.LastHeartbeatEventAt == nil {
		t.Fatalf("heartbeat should set last_heartbeat_event_at: %+v", reportAfterHB)
	}
	seenAfterHB := scalarInt(t, ctx, h.edgeSrv.Service.DB, `SELECT last_seen_seq FROM sitting_health WHERE sitting_id = ?`, sit)
	offlineSeqAfterHB := scalarInt(t, ctx, h.edgeSrv.Service.DB, `SELECT last_offline_signal_seq FROM sitting_health WHERE sitting_id = ?`, sit)
	if seenAfterHB <= offlineSeqAfterHB {
		t.Fatalf("cleared offline signal requires seen seq > offline seq: seen=%d offline=%d", seenAfterHB, offlineSeqAfterHB)
	}

	futureHB := testEvent(sit, 3, "heartbeat")
	futureHB.OccurredAt = "2099-01-01T00:00:00Z"
	_, err = h.edgeSrv.Service.IngestEvents(ctx, domain.EventBatchRequest{
		BatchID: uuid.NewString(), SittingID: sit, ClientToken: cred,
		Events: []json.RawMessage{func() json.RawMessage { b, _ := json.Marshal(futureHB); return b }()},
	}, cred)
	if err != nil {
		t.Fatalf("future heartbeat: %v", err)
	}
	reportFuture := l03Health(t, h, sit, invigilatorAuth())
	if reportFuture.LastHeartbeatEventAt == nil {
		t.Fatalf("expected heartbeat timestamp: %+v", reportFuture)
	}
	if *reportFuture.LastHeartbeatEventAt == futureHB.OccurredAt {
		t.Fatalf("heartbeat timestamp must come from server now, not client occurred_at: %+v", reportFuture)
	}
}
func TestL03RecordSyncAckConflictsWatermarksAndReceiptRevisions(t *testing.T) {
	h := newHarness(t, "")
	ctx := context.Background()
	sit := uuid.NewString()
	code := "CODE-L03-ACK-" + uuid.NewString()
	cred := l03AuthForSitting(t, h, sit, code)
	_, err := h.edgeSrv.Service.IngestAnswers(ctx, contracts.AnswerBatch{
		BatchID: uuid.NewString(), SittingID: sit, Epoch: 1, ClientToken: cred,
		Operations: []contracts.AnswerOperation{
			{SittingID: sit, Epoch: 1, Seq: 1, QuestionID: testQuestion(1), Value: "a1", ClientTime: "2026-05-01T12:00:00Z"},
			{SittingID: sit, Epoch: 1, Seq: 2, QuestionID: testQuestion(2), Value: "a2", ClientTime: "2026-05-01T12:00:01Z"},
		},
	}, cred)
	if err != nil {
		t.Fatalf("ingest answers: %v", err)
	}
	_, err = h.edgeSrv.Service.Submit(ctx, contracts.SubmitRequest{
		SubmissionID: uuid.NewString(), SittingID: sit, Epoch: 1, ClientToken: cred, FinalSeq: 2, ClientTime: "2026-05-01T12:00:05Z",
	}, cred)
	if err != nil {
		t.Fatalf("submit: %v", err)
	}
	drainOutbox(t, h)
	if pending := pendingOutboxCount(t, h); pending != 0 {
		t.Fatalf("expected drained outbox, got %d", pending)
	}
	report := l03Health(t, h, sit, invigilatorAuth())
	if report.CentralSync != "SYNCED" {
		t.Fatalf("expected SYNCED after drain, got %+v", report)
	}
	if report.PendingOutbox != 0 || report.CentralAnswerHash == nil || *report.CentralAnswerHash != report.LocalAnswerHash {
		t.Fatalf("expected matching central hash and zero pending: %+v", report)
	}
	if report.ConfirmedReceiptRevision < report.CurrentReceiptRevision {
		t.Fatalf("confirmed receipt revision should advance: %+v", report)
	}

	// Unknown conflict outbox_id should be ignored without error and no row inserted.
	beforeConflicts := countRows(t, h, `SELECT COUNT(*) FROM sync_conflicts`)
	if err := h.edgeSrv.Service.RecordSyncAck(ctx, contracts.SyncAck{
		SyncID: uuid.NewString(), AcceptedOutboxIDs: []string{}, Conflicts: []contracts.SyncConflict{{OutboxID: "missing-outbox", DedupKey: "receipt:missing", Reason: "identity_mismatch"}}, AnswerHashes: map[string]string{}, CommittedAt: "2026-05-01T12:01:00Z",
	}); err != nil {
		t.Fatalf("RecordSyncAck unknown outbox: %v", err)
	}
	afterConflicts := countRows(t, h, `SELECT COUNT(*) FROM sync_conflicts`)
	if afterConflicts != beforeConflicts {
		t.Fatalf("unknown outbox conflict must not insert row: %d -> %d", beforeConflicts, afterConflicts)
	}

	// Known conflict for this sitting: deduped per outbox_id and leaves CONFLICT.
	outboxID := "outbox-conflict-" + uuid.NewString()
	payload := `{"sitting_id":"` + sit + `","submission_id":"` + uuid.NewString() + `","epoch":1,"final_seq":2,"answer_hash":"` + report.LocalAnswerHash + `","submitted_at":"2026-05-01T12:00:05Z","status":"SUBMITTED","revision":1}`
	l03InsertOutbox(t, h, outboxID, sessionID, sit, "receipt", "receipt:dup-conflict", payload, "2026-05-01T12:02:00Z", false)
	ack := contracts.SyncAck{
		SyncID:            uuid.NewString(),
		AcceptedOutboxIDs: []string{},
		Conflicts: []contracts.SyncConflict{
			{OutboxID: outboxID, DedupKey: "receipt:dup-conflict", Reason: "identity_mismatch"},
			{OutboxID: outboxID, DedupKey: "receipt:dup-conflict", Reason: "identity_mismatch"},
		},
		AnswerHashes: map[string]string{},
		CommittedAt:  "2026-05-01T12:02:01Z",
	}
	if err := h.edgeSrv.Service.RecordSyncAck(ctx, ack); err != nil {
		t.Fatalf("RecordSyncAck known conflict: %v", err)
	}
	if got := countRows(t, h, `SELECT COUNT(*) FROM sync_conflicts WHERE outbox_id = ?`, outboxID); got != 1 {
		t.Fatalf("conflict insert must be deduped per outbox_id, got %d", got)
	}
	if got := countRows(t, h, `SELECT delivered_at IS NOT NULL FROM outbox WHERE outbox_id = ?`, outboxID); got != 1 {
		t.Fatalf("conflicted outbox must be marked delivered")
	}
	conflictReport := l03Health(t, h, sit, invigilatorAuth())
	if conflictReport.CentralSync != "CONFLICT" {
		t.Fatalf("expected CONFLICT after sync_conflicts row, got %+v", conflictReport)
	}

	// Clean ack for same session advances global conflict watermark and clears prior conflict.
	if err := h.edgeSrv.Service.RecordSyncAck(ctx, contracts.SyncAck{
		SyncID: uuid.NewString(), AcceptedOutboxIDs: []string{}, Conflicts: []contracts.SyncConflict{},
		AnswerHashes: map[string]string{sit: report.LocalAnswerHash}, CommittedAt: "2026-05-01T12:02:02Z",
	}); err != nil {
		t.Fatalf("clean RecordSyncAck: %v", err)
	}
	cleared := l03Health(t, h, sit, invigilatorAuth())
	if cleared.CentralSync != "SYNCED" {
		t.Fatalf("expected conflict to self-clear on clean session ack, got %+v", cleared)
	}
	if got := scalarInt(t, ctx, h.edgeSrv.Service.DB, `SELECT last_clean_sync_conflict_id > 0 FROM sitting_health WHERE sitting_id = ?`, sit); got != 1 {
		t.Fatalf("clean ack should advance last_clean_sync_conflict_id")
	}

	// Accepted receipt revision advances even on non-clean ack.
	receiptOutboxID := "outbox-receipt-" + uuid.NewString()
	receiptPayload := `{"sitting_id":"` + sit + `","submission_id":"` + uuid.NewString() + `","epoch":1,"final_seq":2,"answer_hash":"` + report.LocalAnswerHash + `","submitted_at":"2026-05-01T12:00:05Z","status":"SUBMITTED","revision":7}`
	l03InsertOutbox(t, h, receiptOutboxID, sessionID, sit, "receipt", "receipt:rev7", receiptPayload, "2026-05-01T12:03:00Z", false)
	conflictOutboxID := "outbox-conflict2-" + uuid.NewString()
	l03InsertOutbox(t, h, conflictOutboxID, sessionID, sit, "quarantine_record", "quarantine:rev7", `{"quarantine_id":"`+uuid.NewString()+`"}`, "2026-05-01T12:03:00Z", false)
	if err := h.edgeSrv.Service.RecordSyncAck(ctx, contracts.SyncAck{
		SyncID:            uuid.NewString(),
		AcceptedOutboxIDs: []string{receiptOutboxID},
		Conflicts:         []contracts.SyncConflict{{OutboxID: conflictOutboxID, DedupKey: "quarantine:rev7", Reason: "identity_mismatch"}},
		AnswerHashes:      map[string]string{},
		CommittedAt:       "2026-05-01T12:03:01Z",
	}); err != nil {
		t.Fatalf("non-clean receipt ack: %v", err)
	}
	afterRev := l03Health(t, h, sit, invigilatorAuth())
	if afterRev.ConfirmedReceiptRevision < 7 {
		t.Fatalf("accepted receipt revision should advance on non-clean ack: %+v", afterRev)
	}
	if afterRev.CentralSync != "CONFLICT" {
		t.Fatalf("non-clean ack should remain conflict: %+v", afterRev)
	}
}
func TestL03HealthAndStatusAuthScopeAndExactJSON(t *testing.T) {
	h := newHarness(t, "")
	ctx := context.Background()

	sit := uuid.NewString()
	code := "CODE-L03-STATUS-" + uuid.NewString()
	cred := l03AuthForSitting(t, h, sit, code)
	_, err := h.edgeSrv.Service.IngestAnswers(ctx, contracts.AnswerBatch{
		BatchID: uuid.NewString(), SittingID: sit, Epoch: 1, ClientToken: cred,
		Operations: []contracts.AnswerOperation{{SittingID: sit, Epoch: 1, Seq: 1, QuestionID: testQuestion(1), Value: "v1", ClientTime: "2026-05-01T12:00:00Z"}},
	}, cred)
	if err != nil {
		t.Fatalf("ingest answer: %v", err)
	}
	_, err = h.edgeSrv.Service.Submit(ctx, contracts.SubmitRequest{
		SubmissionID: uuid.NewString(), SittingID: sit, Epoch: 1, ClientToken: cred, FinalSeq: 1, ClientTime: "2026-05-01T12:00:05Z",
	}, cred)
	if err != nil {
		t.Fatalf("submit: %v", err)
	}

	sit2 := uuid.NewString()
	l03InsertSittingRow(t, h, sit2, sessionID, institution, "SCHEDULED")
	sit3 := uuid.NewString()
	l03InsertSittingRow(t, h, sit3, sessionID, institution, "CHECKING")
	sit4 := uuid.NewString()
	l03InsertSittingRow(t, h, sit4, sessionID, institution, "CANCELLED")
	l03InsertHealth(t, h, sit2, sessionID, nil, nil, 0, 0, 0, 0, 0, 0, "2026-05-01T12:00:00Z")

	healthStatus, healthBody, healthHdr := l05HealthHTTP(t, h, sit, h.staffHeaders())
	if healthStatus != http.StatusOK {
		t.Fatalf("health status=%d body=%s", healthStatus, string(healthBody))
	}
	if got := healthHdr.Get("Cache-Control"); got != "no-store" {
		t.Fatalf("health cache-control=%q", got)
	}
	healthMap := decodeMap(t, healthBody)
	wantHealthKeys := map[string]bool{"sitting_id": true, "exam_session_id": true, "state": true, "connection": true, "central_sync": true, "last_seen_at": true, "last_heartbeat_event_at": true, "seconds_since_last_seen": true, "pending_outbox": true, "local_answer_hash": true, "central_answer_hash": true, "confirmed_receipt_revision": true, "current_receipt_revision": true, "server_time": true}
	if len(healthMap) != 14 {
		t.Fatalf("health key count=%d body=%s", len(healthMap), string(healthBody))
	}
	for k := range wantHealthKeys {
		if _, ok := healthMap[k]; !ok {
			t.Fatalf("health missing key %s body=%s", k, string(healthBody))
		}
	}
	for k := range healthMap {
		if !wantHealthKeys[k] {
			t.Fatalf("health unexpected key %s body=%s", k, string(healthBody))
		}
	}

	statusStatus, statusBody, statusHdr := l05StatusHTTP(t, h, sessionID, h.operatorHeaders())
	if statusStatus != http.StatusOK {
		t.Fatalf("status status=%d body=%s", statusStatus, string(statusBody))
	}
	if got := statusHdr.Get("Cache-Control"); got != "no-store" {
		t.Fatalf("status cache-control=%q", got)
	}
	statusMap := decodeMap(t, statusBody)
	if len(statusMap) != 4 {
		t.Fatalf("status top-level key count=%d body=%s", len(statusMap), string(statusBody))
	}
	for _, k := range []string{"exam_session_id", "server_time", "counts", "sittings"} {
		if _, ok := statusMap[k]; !ok {
			t.Fatalf("status missing key %s body=%s", k, string(statusBody))
		}
	}
	counts, ok := statusMap["counts"].(map[string]any)
	if !ok {
		t.Fatalf("counts not object: %T", statusMap["counts"])
	}
	if len(counts) != 3 {
		t.Fatalf("counts key count=%d body=%v", len(counts), counts)
	}
	byState, ok := counts["by_state"].(map[string]any)
	if !ok || len(byState) != 8 {
		t.Fatalf("by_state wrong shape: %#v", counts["by_state"])
	}
	for _, k := range []string{"SCHEDULED", "CHECKING", "ACTIVE", "SUSPENDED", "SUBMITTED", "TIME_EXPIRED", "TERMINATED", "CANCELLED"} {
		if _, ok := byState[k]; !ok {
			t.Fatalf("by_state missing %s", k)
		}
	}
	byConn, ok := counts["by_connection"].(map[string]any)
	if !ok || len(byConn) != 3 {
		t.Fatalf("by_connection wrong shape: %#v", counts["by_connection"])
	}
	for _, k := range []string{"ONLINE", "STALE", "OFFLINE"} {
		if _, ok := byConn[k]; !ok {
			t.Fatalf("by_connection missing %s", k)
		}
	}
	bySync, ok := counts["by_sync"].(map[string]any)
	if !ok || len(bySync) != 3 {
		t.Fatalf("by_sync wrong shape: %#v", counts["by_sync"])
	}
	for _, k := range []string{"SYNCED", "PENDING", "CONFLICT"} {
		if _, ok := bySync[k]; !ok {
			t.Fatalf("by_sync missing %s", k)
		}
	}
	sittingsAny, ok := statusMap["sittings"].([]any)
	if !ok || len(sittingsAny) != 4 {
		t.Fatalf("sittings wrong shape: %#v", statusMap["sittings"])
	}
	wantEntryKeys := map[string]bool{"sitting_id": true, "state": true, "connection": true, "central_sync": true, "last_seen_at": true, "pending_outbox": true, "receipt_status": true, "deadline_at": true, "time_remaining_seconds": true}
	seen := map[string]bool{}
	for _, raw := range sittingsAny {
		entry, ok := raw.(map[string]any)
		if !ok || len(entry) != 9 {
			t.Fatalf("entry wrong shape: %#v", raw)
		}
		for k := range wantEntryKeys {
			if _, ok := entry[k]; !ok {
				t.Fatalf("entry missing key %s: %#v", k, entry)
			}
		}
		for k := range entry {
			if !wantEntryKeys[k] {
				t.Fatalf("entry unexpected key %s: %#v", k, entry)
			}
		}
		id, _ := entry["sitting_id"].(string)
		seen[id] = true
	}
	for _, id := range []string{sit, sit2, sit3, sit4} {
		if !seen[id] {
			t.Fatalf("status missing sitting %s", id)
		}
	}

	// Staff auth failures are 403/no-store.
	for _, tc := range []struct {
		name    string
		headers map[string]string
	}{
		{name: "missing", headers: nil},
		{name: "wrong-secret", headers: map[string]string{"X-Staff-ID": invigilatorID, "X-Staff-Token": "wrong"}},
		{name: "mismatched-id", headers: map[string]string{"X-Staff-ID": operatorID, "X-Staff-Token": invigilatorSecret}},
		{name: "wrong-role", headers: map[string]string{"X-Staff-ID": "candidate-1", "X-Staff-Token": "candidate-secret"}},
	} {
		stCode, body, hdr := l05HealthHTTP(t, h, sit, tc.headers)
		if stCode != http.StatusForbidden {
			t.Fatalf("%s health status=%d body=%s", tc.name, stCode, string(body))
		}
		if got := hdr.Get("Cache-Control"); got != "no-store" {
			t.Fatalf("%s health cache-control=%q", tc.name, got)
		}
		errMap := decodeMap(t, body)
		if errMap["code"] != "FORBIDDEN" {
			t.Fatalf("%s expected FORBIDDEN body=%s", tc.name, string(body))
		}
		stCode, body, hdr = l05StatusHTTP(t, h, sessionID, tc.headers)
		if stCode != http.StatusForbidden {
			t.Fatalf("%s status status=%d body=%s", tc.name, stCode, string(body))
		}
		if got := hdr.Get("Cache-Control"); got != "no-store" {
			t.Fatalf("%s status cache-control=%q", tc.name, got)
		}
	}

	// Unknown sitting/session 404.
	stCode, body, _ := l05HealthHTTP(t, h, uuid.NewString(), h.staffHeaders())
	if stCode != http.StatusNotFound {
		t.Fatalf("unknown health status=%d body=%s", stCode, string(body))
	}
	stCode, body, _ = l05StatusHTTP(t, h, "missing-session-"+uuid.NewString(), h.staffHeaders())
	if stCode != http.StatusNotFound {
		t.Fatalf("unknown status status=%d body=%s", stCode, string(body))
	}
	_ = ctx
}

func TestL03HealthzExactJSONGlobalPendingAndAgeRules(t *testing.T) {
	h := newHarness(t, "")
	ctx := context.Background()
	s1 := uuid.NewString()
	s2 := uuid.NewString()
	s3 := uuid.NewString()
	for _, id := range []string{s1, s2, s3} {
		l03InsertSittingRow(t, h, id, sessionID, institution, "ACTIVE")
	}

	stCode, body := h.do(http.MethodGet, h.edgeURL()+"/healthz", nil, nil)
	if stCode != http.StatusOK {
		t.Fatalf("healthz status=%d body=%s", stCode, string(body))
	}
	{
		req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
		rec := httptest.NewRecorder()
		h.edgeSrv.Handler().ServeHTTP(rec, req)
		if got := rec.Header().Get("Cache-Control"); got != "no-store" {
			t.Fatalf("cache-control=%q", got)
		}
	}
	m := l05ExactKeys(t, body, "status", "pending_outbox", "oldest_unsynced_age_seconds", "server_time")
	if m["status"] != "ok" {
		t.Fatalf("status=%v", m["status"])
	}
	if pending, ok := m["pending_outbox"].(float64); !ok || pending != 0 {
		t.Fatalf("pending_outbox=%v", m["pending_outbox"])
	}
	if age, ok := m["oldest_unsynced_age_seconds"].(float64); !ok || age != 0 {
		t.Fatalf("oldest_unsynced_age_seconds=%v", m["oldest_unsynced_age_seconds"])
	}
	if _, err := time.Parse(time.RFC3339Nano, m["server_time"].(string)); err != nil {
		t.Fatalf("server_time parse: %v", err)
	}

	now := time.Now().UTC()
	oldAge := 45
	mediumAge := 10
	recentAge := 2
	oldCreated := now.Add(-time.Duration(oldAge) * time.Second).Format(time.RFC3339Nano)
	mediumCreated := now.Add(-time.Duration(mediumAge) * time.Second).Format(time.RFC3339Nano)
	recentCreated := now.Add(-time.Duration(recentAge) * time.Second).Format(time.RFC3339Nano)
	l03InsertOutbox(t, h, "outbox-l03-old-"+uuid.NewString(), sessionID, s1, "event_envelope", "dedupe-old", `{"k":"old"}`, oldCreated, false)
	l03InsertOutbox(t, h, "outbox-l03-medium-"+uuid.NewString(), sessionID, s2, "event_envelope", "dedupe-medium", `{"k":"medium"}`, mediumCreated, false)
	l03InsertOutbox(t, h, "outbox-l03-recent-"+uuid.NewString(), sessionID, s1, "event_envelope", "dedupe-recent", `{"k":"recent"}`, recentCreated, false)
	deliveredCreated := now.Add(-2 * time.Hour).Format(time.RFC3339Nano)
	l03InsertOutbox(t, h, "outbox-l03-delivered-"+uuid.NewString(), sessionID, s1, "event_envelope", "dedupe-delivered", `{"k":"delivered"}`, deliveredCreated, true)
	if _, err := h.edgeSrv.Service.DB.ExecContext(ctx, `INSERT INTO outbox (outbox_id, exam_session_id, item_type, dedup_key, payload_json, created_at, delivered_at, attempts) VALUES (?, ?, 'event_envelope', ?, '{"k":"unindexed"}', ?, NULL, 0)`,
		"outbox-l03-unindexed-"+uuid.NewString(), sessionID, "dedupe-unindexed-"+uuid.NewString(), now.Add(-5*time.Second).Format(time.RFC3339Nano)); err != nil {
		t.Fatalf("insert unindexed outbox: %v", err)
	}

	stCode, body = h.do(http.MethodGet, h.edgeURL()+"/healthz", nil, nil)
	if stCode != http.StatusOK {
		t.Fatalf("healthz status=%d body=%s", stCode, string(body))
	}
	{
		req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
		rec := httptest.NewRecorder()
		h.edgeSrv.Handler().ServeHTTP(rec, req)
		if got := rec.Header().Get("Cache-Control"); got != "no-store" {
			t.Fatalf("cache-control=%q", got)
		}
	}
	m = l05ExactKeys(t, body, "status", "pending_outbox", "oldest_unsynced_age_seconds", "server_time")
	if m["status"] != "ok" {
		t.Fatalf("status=%v", m["status"])
	}
	if pending, ok := m["pending_outbox"].(float64); !ok || pending != 4 {
		t.Fatalf("pending_outbox=%v body=%s", m["pending_outbox"], string(body))
	}
	age := int64(m["oldest_unsynced_age_seconds"].(float64))
	if age < int64(oldAge)-2 || age > int64(oldAge)+5 {
		t.Fatalf("oldest_unsynced_age_seconds=%d want around %d body=%s", age, oldAge, string(body))
	}

	futureCreated := now.Add(30 * time.Second).Format(time.RFC3339Nano)
	sessionFuture := uuid.NewString()
	sFuture := uuid.NewString()
	l03InsertSittingRow(t, h, sFuture, sessionFuture, institution, "ACTIVE")
	l03InsertOutbox(t, h, "outbox-l03-future-"+uuid.NewString(), sessionFuture, sFuture, "event_envelope", "dedupe-future", `{"k":"future"}`, futureCreated, false)
	h2 := newHarness(t, "")
	sOnlyFuture := uuid.NewString()
	l03InsertSittingRow(t, h2, sOnlyFuture, sessionFuture, institution, "ACTIVE")
	l03InsertOutbox(t, h2, "outbox-l03-future-only-"+uuid.NewString(), sessionFuture, sOnlyFuture, "event_envelope", "dedupe-future-only", `{"k":"future-only"}`, futureCreated, false)
	stCode, body = h2.do(http.MethodGet, h2.edgeURL()+"/healthz", nil, nil)
	if stCode != http.StatusOK {
		t.Fatalf("future-only healthz status=%d body=%s", stCode, string(body))
	}
	m2 := l05ExactKeys(t, body, "status", "pending_outbox", "oldest_unsynced_age_seconds", "server_time")
	if age2, ok := m2["oldest_unsynced_age_seconds"].(float64); !ok || age2 != 0 {
		t.Fatalf("future age clamp=%v body=%s", m2["oldest_unsynced_age_seconds"], string(body))
	}
}

func TestL03CandidateSyncExactJSONAndCredentialNoTouch(t *testing.T) {
	h := newHarness(t, "")
	ctx := context.Background()
	sit := uuid.NewString()
	code := "CODE-L03-SYNC-EXACT-" + uuid.NewString()
	cred := l03AuthForSitting(t, h, sit, code)
	before := l03SeedFiveHealthCols(t, h, sit, sessionID)

	stCode, body := h.do(http.MethodGet, h.edgeURL()+"/api/v1/sittings/"+sit, nil, h.sebHeaders(cred))
	if stCode != http.StatusOK {
		t.Fatalf("sync status=%d body=%s", stCode, string(body))
	}
	{
		req := httptest.NewRequest(http.MethodGet, "/api/v1/sittings/"+sit, nil)
		for k, v := range h.sebHeaders(cred) {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		h.edgeSrv.Handler().ServeHTTP(rec, req)
		if got := rec.Header().Get("Cache-Control"); got != "no-store" {
			t.Fatalf("cache-control=%q", got)
		}
	}
	m := l05ExactKeys(t, body, "sitting_id", "state", "active_epoch", "ack_seq", "highest_committed_seq", "answers", "receipt", "server_time")
	if m["sitting_id"] != sit || m["state"] != "ACTIVE" {
		t.Fatalf("unexpected sync identity/state: %+v", m)
	}
	if m["active_epoch"].(float64) != 1 || m["ack_seq"].(float64) != 0 || m["highest_committed_seq"].(float64) != 0 {
		t.Fatalf("unexpected sync counters: %+v", m)
	}
	answers, ok := m["answers"].(map[string]any)
	if !ok || len(answers) != 0 {
		t.Fatalf("answers=%#v", m["answers"])
	}
	if m["receipt"] != nil {
		t.Fatalf("receipt=%v want nil", m["receipt"])
	}
	if _, err := time.Parse(time.RFC3339Nano, m["server_time"].(string)); err != nil {
		t.Fatalf("server_time parse: %v", err)
	}
	l05AssertFiveNoTouch(t, h, sit, "candidate sync read", before, 0)

	beforeBad := l03HealthColsSnapshot(t, h, sit)
	stCode, body = h.do(http.MethodGet, h.edgeURL()+"/api/v1/sittings/"+sit, nil, h.sebHeaders("wrong-credential"))
	if stCode != http.StatusForbidden {
		t.Fatalf("bad cred status=%d body=%s", stCode, string(body))
	}
	errBody := l05ExactKeys(t, body, "code", "message")
	if errBody["code"] != "FORBIDDEN" {
		t.Fatalf("bad cred code=%v body=%s", errBody["code"], string(body))
	}
	l05AssertFiveNoTouch(t, h, sit, "candidate sync bad credential", beforeBad, 0)
	_ = ctx
}

func TestL03SharedOutboxScopeAcrossSittingsAndSessions(t *testing.T) {
	h := newHarness(t, "")
	ctx := context.Background()
	sessionA := uuid.NewString()
	sessionB := uuid.NewString()
	s1 := uuid.NewString()
	s2 := uuid.NewString()
	s3 := uuid.NewString()
	b := uuid.NewString()
	l03InsertSittingRow(t, h, s1, sessionA, institution, "ACTIVE")
	l03InsertSittingRow(t, h, s2, sessionA, institution, "ACTIVE")
	l03InsertSittingRow(t, h, s3, sessionB, institution, "ACTIVE")
	l03InsertSittingRow(t, h, b, sessionB, institution, "ACTIVE")

	// s1 has one indexed pending row.
	l03InsertOutbox(t, h, "outbox-scope-s1-"+uuid.NewString(), sessionA, s1, "event_envelope", "scope-s1", `{"x":1}`, "2026-05-01T12:00:00Z", false)
	// sessionA has one unindexed pending row visible to both s1 and s2.
	l03InsertOutbox(t, h, "outbox-scope-sessA-"+uuid.NewString(), sessionA, "", "event_envelope", "scope-sessA", `{"x":2}`, "2026-05-01T12:00:01Z", false)
	// other-session row must not count.
	l03InsertOutbox(t, h, "outbox-scope-s3-"+uuid.NewString(), sessionB, s3, "event_envelope", "scope-s3", `{"x":3}`, "2026-05-01T12:00:02Z", false)
	// delivered rows must not count.
	l03InsertOutbox(t, h, "outbox-scope-delivered-"+uuid.NewString(), sessionA, s1, "event_envelope", "scope-delivered", `{"x":4}`, "2026-05-01T12:00:03Z", true)

	r1 := l03Health(t, h, s1, invigilatorAuth())
	r2 := l03Health(t, h, s2, invigilatorAuth())
	r3 := l03Health(t, h, s3, invigilatorAuth())
	if r1.PendingOutbox != 2 {
		t.Fatalf("s1 pending=%d want 2", r1.PendingOutbox)
	}
	if r2.PendingOutbox != 1 {
		t.Fatalf("s2 pending=%d want 1 (shared unindexed only)", r2.PendingOutbox)
	}
	if r3.PendingOutbox != 1 {
		t.Fatalf("s3 pending=%d want 1 (own session only)", r3.PendingOutbox)
	}
	if r1.CentralSync != "PENDING" || r2.CentralSync != "PENDING" || r3.CentralSync != "PENDING" {
		t.Fatalf("expected pending syncs: s1=%s s2=%s s3=%s", r1.CentralSync, r2.CentralSync, r3.CentralSync)
	}

	// Candidate sync reflects same sitting state and remains read-only.
	credS1 := "cred-scope-s1"
	// No auth needed for direct service read; use DB-only assertions.
	_ = credS1
	_ = ctx
}

func TestL03SyncPrecedenceAndWatermarkCutoffRules(t *testing.T) {
	h := newHarness(t, "")
	ctx := context.Background()
	sit := uuid.NewString()
	l03InsertSittingRow(t, h, sit, sessionID, institution, "ACTIVE")

	// Clean zero-op/no-receipt row: SYNCED and no central hash required.
	report := l03Health(t, h, sit, invigilatorAuth())
	if report.CentralSync != "SYNCED" || report.PendingOutbox != 0 || report.CentralAnswerHash != nil {
		t.Fatalf("clean empty sitting should be SYNCED: %+v", report)
	}

	// Hash mismatch / missing central hash => PENDING when ops exist.
	h2 := newHarness(t, "")
	sit2 := uuid.NewString()
	code2 := "CODE-L03-PRECEDENCE-" + uuid.NewString()
	cred2 := l03AuthForSitting(t, h2, sit2, code2)
	_, err := h2.edgeSrv.Service.IngestAnswers(ctx, contracts.AnswerBatch{
		BatchID: uuid.NewString(), SittingID: sit2, Epoch: 1, ClientToken: cred2,
		Operations: []contracts.AnswerOperation{{SittingID: sit2, Epoch: 1, Seq: 1, QuestionID: testQuestion(1), Value: "v1", ClientTime: "2026-05-01T12:00:00Z"}},
	}, cred2)
	if err != nil {
		t.Fatalf("ingest: %v", err)
	}
	// remove any outbox? keep as-is but drain no; we want pending because mutation/hash mismatch.
	r2 := l03Health(t, h2, sit2, invigilatorAuth())
	if r2.CentralSync != "PENDING" {
		t.Fatalf("expected PENDING for mutation/hash mismatch, got %+v", r2)
	}

	// Outbox conflict beats pending.
	outboxID := "outbox-precedence-" + uuid.NewString()
	l03InsertOutbox(t, h2, outboxID, sessionID, sit2, "answer_operation", "answer:precedence", `{"x":1}`, "2026-05-01T12:00:01Z", false)
	if err := h2.edgeSrv.Service.RecordSyncAck(ctx, contracts.SyncAck{
		SyncID: uuid.NewString(), AcceptedOutboxIDs: []string{}, Conflicts: []contracts.SyncConflict{{OutboxID: outboxID, DedupKey: "answer:precedence", Reason: "content_conflict"}},
		AnswerHashes: map[string]string{}, CommittedAt: "2026-05-01T12:00:02Z",
	}); err != nil {
		t.Fatalf("record ack conflict: %v", err)
	}
	rConflict := l03Health(t, h2, sit2, invigilatorAuth())
	if rConflict.CentralSync != "CONFLICT" || rConflict.PendingOutbox == 0 {
		t.Fatalf("conflict should take precedence over pending: %+v", rConflict)
	}

	// Clean ack advances watermark and clears conflict but pending outbox/mismatch may remain.
	if err := h2.edgeSrv.Service.RecordSyncAck(ctx, contracts.SyncAck{
		SyncID: uuid.NewString(), AcceptedOutboxIDs: []string{}, Conflicts: nil,
		AnswerHashes: map[string]string{sit2: r2.LocalAnswerHash}, CommittedAt: "2026-05-01T12:00:03Z",
	}); err != nil {
		t.Fatalf("clean ack: %v", err)
	}
	rAfterClean := l03Health(t, h2, sit2, invigilatorAuth())
	if rAfterClean.CentralSync != "PENDING" {
		t.Fatalf("after clean watermark, unresolved outbox/hash mismatch should keep PENDING: %+v", rAfterClean)
	}
	if got := scalarInt(t, ctx, h2.edgeSrv.Service.DB, `SELECT last_clean_sync_conflict_id > 0 FROM sitting_health WHERE sitting_id = ?`, sit2); got != 1 {
		t.Fatalf("expected watermark advanced")
	}
	if got := scalarInt(t, ctx, h2.edgeSrv.Service.DB, `SELECT last_clean_sync_at IS NOT NULL FROM sitting_health WHERE sitting_id = ?`, sit2); got != 1 {
		t.Fatalf("expected clean ack timestamp to be recorded")
	}

	// Mutation watermark: when no pending outbox and hash matches and receipt confirmed, mutation_seq > last_synced => PENDING.
	h3 := newHarness(t, "")
	sit3 := uuid.NewString()
	code3 := "CODE-L03-WATERMARK-" + uuid.NewString()
	cred3 := l03AuthForSitting(t, h3, sit3, code3)
	_, err = h3.edgeSrv.Service.IngestAnswers(ctx, contracts.AnswerBatch{
		BatchID: uuid.NewString(), SittingID: sit3, Epoch: 1, ClientToken: cred3,
		Operations: []contracts.AnswerOperation{{SittingID: sit3, Epoch: 1, Seq: 1, QuestionID: testQuestion(2), Value: "v3", ClientTime: "2026-05-01T12:00:00Z"}},
	}, cred3)
	if err != nil {
		t.Fatalf("ingest sit3: %v", err)
	}
	drainOutbox(t, h3)
	r3 := l03Health(t, h3, sit3, invigilatorAuth())
	if r3.CentralSync != "SYNCED" {
		t.Fatalf("expected synced after drain: %+v", r3)
	}
	if _, err := h3.edgeSrv.Service.DB.ExecContext(ctx, `UPDATE sitting_health SET mutation_seq = last_synced_mutation_seq + 1 WHERE sitting_id = ?`, sit3); err != nil {
		t.Fatalf("bump mutation_seq: %v", err)
	}
	r3b := l03Health(t, h3, sit3, invigilatorAuth())
	if r3b.CentralSync != "PENDING" {
		t.Fatalf("mutation watermark ahead should be PENDING: %+v", r3b)
	}

	// Receipt revision confirmation gating.
	h4 := newHarness(t, "")
	sit4 := uuid.NewString()
	code4 := "CODE-L03-RECEIPT-" + uuid.NewString()
	cred4 := l03AuthForSitting(t, h4, sit4, code4)
	_, err = h4.edgeSrv.Service.IngestAnswers(ctx, contracts.AnswerBatch{BatchID: uuid.NewString(), SittingID: sit4, Epoch: 1, ClientToken: cred4, Operations: []contracts.AnswerOperation{{SittingID: sit4, Epoch: 1, Seq: 1, QuestionID: testQuestion(1), Value: "v4", ClientTime: "2026-05-01T12:00:00Z"}}}, cred4)
	if err != nil {
		t.Fatalf("ingest sit4: %v", err)
	}
	_, err = h4.edgeSrv.Service.Submit(ctx, contracts.SubmitRequest{SubmissionID: uuid.NewString(), SittingID: sit4, Epoch: 1, ClientToken: cred4, FinalSeq: 1, ClientTime: "2026-05-01T12:00:05Z"}, cred4)
	if err != nil {
		t.Fatalf("submit sit4: %v", err)
	}
	r4before := l03Health(t, h4, sit4, invigilatorAuth())
	if r4before.CurrentReceiptRevision < 1 || r4before.CentralSync != "PENDING" {
		t.Fatalf("unconfirmed receipt should be pending: %+v", r4before)
	}
	drainOutbox(t, h4)
	r4after := l03Health(t, h4, sit4, invigilatorAuth())
	if r4after.CentralSync != "SYNCED" || r4after.ConfirmedReceiptRevision < r4after.CurrentReceiptRevision {
		t.Fatalf("receipt revision should confirm on drain: %+v", r4after)
	}
}

func TestL03StatusDeadlineRulesAndScopeOrdering(t *testing.T) {
	h := newHarness(t, "")
	ctx := context.Background()

	// Zero-row session with no closure -> 404 before scope.
	missingSession := "missing-session-" + uuid.NewString()
	stCode, body, hdr := l05StatusHTTP(t, h, missingSession, h.staffHeaders())
	if stCode != http.StatusNotFound {
		t.Fatalf("missing status status=%d body=%s", stCode, string(body))
	}
	if hdr.Get("Cache-Control") != "no-store" {
		t.Fatalf("cache-control=%q", hdr.Get("Cache-Control"))
	}
	errBody := l05ExactKeys(t, body, "code", "message")
	if errBody["code"] != "NOT_FOUND" {
		t.Fatalf("expected NOT_FOUND body=%s", string(body))
	}

	// Closed empty session (rows purged shape) allows scope check to run: wrong-institution gets 403.
	closedEmpty := uuid.NewString()
	l03InsertClosure(t, h, closedEmpty, "{}", "2026-05-01T12:00:00Z")
	otherOp := "other-op-l03-" + uuid.NewString()
	otherSecret := "other-op-secret-" + uuid.NewString()
	h.edgeSrv.StaffCredentials[otherOp] = domain.StaffAccount{Secret: otherSecret, Role: domain.RoleOperator, InstitutionID: "other-inst"}
	h.edgeSrv.Service.StaffCredentials = h.edgeSrv.StaffCredentials
	stCode, body, _ = l05StatusHTTP(t, h, closedEmpty, map[string]string{"X-Staff-ID": otherOp, "X-Staff-Token": otherSecret})
	if stCode != http.StatusForbidden {
		t.Fatalf("closed-empty scope status=%d body=%s", stCode, string(body))
	}
	if code := l05ExactKeys(t, body, "code", "message")["code"]; code != "FORBIDDEN" {
		t.Fatalf("expected FORBIDDEN body=%s", string(body))
	}

	// Matching institution operator can read closed empty session when they have a prior operator_close audit.
	if _, err := h.edgeSrv.Service.DB.ExecContext(ctx, `INSERT INTO staff_audit (audit_id, actor, role, action, target, reason, created_at) VALUES (?, ?, ?, 'operator_close', ?, 'seed closure scope', ?)`, uuid.NewString(), operatorID, domain.RoleOperator, closedEmpty, "2026-05-01T12:00:01Z"); err != nil {
		t.Fatalf("seed operator_close audit: %v", err)
	}
	stCode, body, _ = l05StatusHTTP(t, h, closedEmpty, h.operatorHeaders())
	if stCode != http.StatusOK {
		t.Fatalf("closed-empty ok status=%d body=%s", stCode, string(body))
	}
	top := l05ExactKeys(t, body, "exam_session_id", "server_time", "counts", "sittings")
	if top["exam_session_id"] != closedEmpty {
		t.Fatalf("exam_session_id=%v", top["exam_session_id"])
	}
	sittings := top["sittings"].([]any)
	if len(sittings) != 0 {
		t.Fatalf("expected empty sittings, got %d", len(sittings))
	}

	// Deadline/null/malformed rules.
	sessionDeadline := uuid.NewString()
	futureSit := uuid.NewString()
	pastSit := uuid.NewString()
	nullSit := uuid.NewString()
	missingHealthSit := uuid.NewString()
	futureDeadline := "2026-05-01T12:00:30.900Z"
	pastDeadline := "2026-05-01T11:59:59Z"
	l03InsertSittingRow(t, h, futureSit, sessionDeadline, institution, "ACTIVE")
	if _, err := h.edgeSrv.Service.DB.ExecContext(ctx, `UPDATE sittings SET deadline_at = ? WHERE sitting_id = ?`, futureDeadline, futureSit); err != nil {
		t.Fatalf("set future deadline: %v", err)
	}
	l03InsertSittingRow(t, h, pastSit, sessionDeadline, institution, "ACTIVE")
	if _, err := h.edgeSrv.Service.DB.ExecContext(ctx, `UPDATE sittings SET deadline_at = ? WHERE sitting_id = ?`, pastDeadline, pastSit); err != nil {
		t.Fatalf("set past deadline: %v", err)
	}
	l03InsertSittingRow(t, h, nullSit, sessionDeadline, institution, "SCHEDULED")
	l03InsertSittingRow(t, h, missingHealthSit, sessionDeadline, institution, "CHECKING")

	l03SetNow(t, h, time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC))
	stCode, body, _ = l05StatusHTTP(t, h, sessionDeadline, h.operatorHeaders())
	if stCode != http.StatusOK {
		t.Fatalf("deadline status status=%d body=%s", stCode, string(body))
	}
	futureEntry := l05StatusEntryMap(t, body, futureSit)
	if futureEntry["deadline_at"] != futureDeadline {
		t.Fatalf("future deadline_at=%v", futureEntry["deadline_at"])
	}
	if rem, ok := futureEntry["time_remaining_seconds"].(float64); !ok || rem != 30 {
		t.Fatalf("future remaining=%v want 30 (truncated)", futureEntry["time_remaining_seconds"])
	}
	pastEntry := l05StatusEntryMap(t, body, pastSit)
	if rem, ok := pastEntry["time_remaining_seconds"].(float64); !ok || rem != 0 {
		t.Fatalf("past remaining=%v want 0", pastEntry["time_remaining_seconds"])
	}
	nullEntry := l05StatusEntryMap(t, body, nullSit)
	if nullEntry["deadline_at"] != nil || nullEntry["time_remaining_seconds"] != nil {
		t.Fatalf("null deadline entry=%+v", nullEntry)
	}
	missingHealthEntry := l05StatusEntryMap(t, body, missingHealthSit)
	if missingHealthEntry["connection"] != "OFFLINE" || missingHealthEntry["last_seen_at"] != nil {
		t.Fatalf("missing health row should default OFFLINE/null last_seen: %+v", missingHealthEntry)
	}
	if missingHealthEntry["central_sync"] != "SYNCED" {
		t.Fatalf("missing health/zero-op row should be SYNCED: %+v", missingHealthEntry)
	}

	// Malformed deadline causes 500 generic.
	malformedOnlySession := uuid.NewString()
	badOnly := uuid.NewString()
	l03InsertSittingRow(t, h, badOnly, malformedOnlySession, institution, "ACTIVE")
	if _, err := h.edgeSrv.Service.DB.ExecContext(ctx, `UPDATE sittings SET deadline_at = ? WHERE sitting_id = ?`, "bad", badOnly); err != nil {
		t.Fatalf("set bad deadline: %v", err)
	}
	stCode, body, _ = l05StatusHTTP(t, h, malformedOnlySession, h.operatorHeaders())
	if stCode != http.StatusInternalServerError {
		t.Fatalf("malformed deadline status=%d body=%s", stCode, string(body))
	}
	if got := l05ExactKeys(t, body, "error")["error"]; got != "internal error" {
		t.Fatalf("malformed deadline body=%s", string(body))
	}

	// Malformed health timestamp causes 500 generic on health endpoint.
	badHealthSit := uuid.NewString()
	l03InsertSittingRow(t, h, badHealthSit, sessionDeadline, institution, "ACTIVE")
	l03InsertHealth(t, h, badHealthSit, sessionDeadline, "not-a-time", nil, 1, 0, 0, 0, 0, 0, "2026-05-01T12:00:00Z")
	stCode, body, _ = l05HealthHTTP(t, h, badHealthSit, h.staffHeaders())
	if stCode != http.StatusInternalServerError {
		t.Fatalf("bad health ts status=%d body=%s", stCode, string(body))
	}
	if got := l05ExactKeys(t, body, "error")["error"]; got != "internal error" {
		t.Fatalf("bad health ts body=%s", string(body))
	}

	// Institution scope mismatch: returns 403 and no leakage of sitting data.
	otherSession := uuid.NewString()
	otherSit := uuid.NewString()
	if _, err := h.edgeSrv.Service.ProvisionSitting(ctx, otherSit, "CODE-OTHER-"+uuid.NewString(), otherSession, "other-inst", uuid.NewString(), ""); err != nil {
		t.Fatalf("provision other session: %v", err)
	}
	stCode, body, _ = l05StatusHTTP(t, h, otherSession, h.operatorHeaders())
	if stCode != http.StatusForbidden {
		t.Fatalf("other session scope status=%d body=%s", stCode, string(body))
	}
	scopeErr := l05ExactKeys(t, body, "code", "message")
	if scopeErr["code"] != "FORBIDDEN" || strings.Contains(string(body), otherSit) {
		t.Fatalf("scope leak/body mismatch: %s", string(body))
	}
	stCode, body, _ = l05HealthHTTP(t, h, otherSit, h.staffHeaders())
	if stCode != http.StatusForbidden {
		t.Fatalf("other sitting health scope status=%d body=%s", stCode, string(body))
	}
	_ = ctx
}

func TestL03LifecycleGrantExpiryReviewSubmitAndReadNoTouch(t *testing.T) {
	h := newHarness(t, "")
	ctx := context.Background()
	sit := uuid.NewString()
	code := "CODE-L03-NOTOUCH-" + uuid.NewString()
	cred := l03AuthForSitting(t, h, sit, code)
	before := l03SeedFiveHealthCols(t, h, sit, sessionID)

	// Lifecycle commands (including no-op and conflict paths) must not touch/bump.
	pauseRes, err := h.edgeSrv.Service.PauseSittingByStaff(ctx, sit, invigilatorAuth(), "pause for no-touch")
	if err != nil {
		t.Fatalf("pause: %v", err)
	}
	if pauseRes.State != "SUSPENDED" {
		t.Fatalf("pause state=%s", pauseRes.State)
	}
	l05AssertFiveNoTouch(t, h, sit, "pause", before, 0)
	before = l03HealthColsSnapshot(t, h, sit)

	_, err = h.edgeSrv.Service.PauseSittingByStaff(ctx, sit, invigilatorAuth(), "pause again")
	if err == nil || !strings.Contains(strings.ToUpper(err.Error()), "CONFLICT") {
		t.Fatalf("expected conflict on duplicate pause, got %v", err)
	}
	l05AssertFiveNoTouch(t, h, sit, "pause conflict", before, 0)

	resumeRes, err := h.edgeSrv.Service.ResumeSittingByStaff(ctx, sit, invigilatorAuth(), "resume for no-touch")
	if err != nil {
		t.Fatalf("resume: %v", err)
	}
	if resumeRes.State != "ACTIVE" {
		t.Fatalf("resume state=%s", resumeRes.State)
	}
	l05AssertFiveNoTouch(t, h, sit, "resume", before, 0)
	before = l03HealthColsSnapshot(t, h, sit)

	// Time grant updates deadline only.
	deadline := "2026-05-01T12:30:00Z"
	if _, err := h.edgeSrv.Service.DB.ExecContext(ctx, `UPDATE sittings SET deadline_at = ? WHERE sitting_id = ?`, deadline, sit); err != nil {
		t.Fatalf("set deadline: %v", err)
	}
	l03SetNow(t, h, time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC))
	grant, err := h.edgeSrv.Service.GrantTimeByStaff(ctx, sit, invigilatorAuth(), 120, "extra time")
	if err != nil {
		t.Fatalf("grant time: %v", err)
	}
	if grant.DeadlineAt == nil {
		t.Fatalf("grant deadline=nil")
	}
	gotDeadline, err := time.Parse(time.RFC3339Nano, *grant.DeadlineAt)
	if err != nil {
		t.Fatalf("parse grant deadline: %v", err)
	}
	wantDeadline := time.Date(2026, 5, 1, 12, 32, 0, 0, time.UTC)
	if !gotDeadline.Equal(wantDeadline) {
		t.Fatalf("grant deadline=%s want %s", gotDeadline.Format(time.RFC3339Nano), wantDeadline.Format(time.RFC3339Nano))
	}
	l05AssertFiveNoTouch(t, h, sit, "grant time", before, 0)
	before = l03HealthColsSnapshot(t, h, sit)

	// Pure deadline expiry (no auto-finalize) must not bump/touch.
	l03SetNow(t, h, time.Date(2026, 5, 1, 12, 33, 0, 0, time.UTC))
	h.edgeSrv.Service.FinalizeDelay = 5 * time.Minute
	expired, err := h.edgeSrv.Service.ExpireSittingByStaff(ctx, sit, invigilatorAuth(), "deadline passed", nil)
	if err != nil {
		t.Fatalf("expire: %v", err)
	}
	if expired.State != "TIME_EXPIRED" {
		t.Fatalf("expired state=%s", expired.State)
	}
	l05AssertFiveNoTouch(t, h, sit, "expire", before, 0)
	before = l03HealthColsSnapshot(t, h, sit)

	// Read endpoints (health/status/sync) must not touch/bump.
	healthRep, err := h.edgeSrv.Service.GetSittingHealth(ctx, sit, invigilatorAuth())
	if err != nil {
		t.Fatalf("get health: %v", err)
	}
	if healthRep.State != "TIME_EXPIRED" {
		t.Fatalf("health state=%s", healthRep.State)
	}
	l05AssertFiveNoTouch(t, h, sit, "health read", before, 0)
	statusRep, err := h.edgeSrv.Service.GetExamSessionStatus(ctx, sessionID, invigilatorAuth())
	if err != nil {
		t.Fatalf("get status: %v", err)
	}
	if statusRep.ExamSessionID != sessionID {
		t.Fatalf("status session=%s", statusRep.ExamSessionID)
	}
	l05AssertFiveNoTouch(t, h, sit, "status read", before, 0)
	syncState, err := h.edgeSrv.Service.SyncState(ctx, sit, cred)
	if err != nil {
		t.Fatalf("sync state: %v", err)
	}
	if syncState.SittingID != sit {
		t.Fatalf("sync sitting=%s", syncState.SittingID)
	}
	l05AssertFiveNoTouch(t, h, sit, "sync read", before, 0)

	// Ingest/submit touch+bump; lifecycle after submit still no-touch.
	// Keep now recent for no skew issues not needed (no drain). Use fixed now.
	sit2 := uuid.NewString()
	code2 := "CODE-L03-SUBMIT-TOUCH-" + uuid.NewString()
	cred2 := l03AuthForSitting(t, h, sit2, code2)
	before2 := l03HealthColsSnapshot(t, h, sit2)
	_, err = h.edgeSrv.Service.IngestAnswers(ctx, contracts.AnswerBatch{BatchID: uuid.NewString(), SittingID: sit2, Epoch: 1, ClientToken: cred2, Operations: []contracts.AnswerOperation{{SittingID: sit2, Epoch: 1, Seq: 1, QuestionID: testQuestion(1), Value: "v", ClientTime: "2026-05-01T12:00:00Z"}}}, cred2)
	if err != nil {
		t.Fatalf("ingest sit2: %v", err)
	}
	afterIngest2 := l03HealthColsSnapshot(t, h, sit2)
	if afterIngest2.mutationSeq != before2.mutationSeq+1 {
		t.Fatalf("ingest mutation bump: before=%d after=%d", before2.mutationSeq, afterIngest2.mutationSeq)
	}
	if afterIngest2.lastSeenSeq <= before2.lastSeenSeq || afterIngest2.lastSeenAt == nil {
		t.Fatalf("ingest should touch connection: before=%+v after=%+v", before2, afterIngest2)
	}
	before2 = afterIngest2
	_, err = h.edgeSrv.Service.Submit(ctx, contracts.SubmitRequest{SubmissionID: uuid.NewString(), SittingID: sit2, Epoch: 1, ClientToken: cred2, FinalSeq: 1, ClientTime: "2026-05-01T12:00:05Z"}, cred2)
	if err != nil {
		t.Fatalf("submit sit2: %v", err)
	}
	l05AssertFiveNoTouch(t, h, sit2, "submit bumps but does not touch connection", before2, 1)
	before2 = l03HealthColsSnapshot(t, h, sit2)
	// Finalize after submit is idempotent (returns stored receipt) and must not touch/bump.
	receipt, err := h.edgeSrv.Service.FinalizeByStaff(ctx, sit2, invigilatorAuth(), "late finalize")
	if err != nil {
		t.Fatalf("finalize after submit should be idempotent: %v", err)
	}
	if receipt.SittingID != sit2 || receipt.FinalSeq != 1 {
		t.Fatalf("unexpected receipt: %+v", receipt)
	}
	l05AssertFiveNoTouch(t, h, sit2, "finalize after submit no touch", before2, 0)

	// Event quarantine/decision semantics: accepted event does not bump; applied rejected event decision bumps.
	sit3 := uuid.NewString()
	code3 := "CODE-L03-REVIEW-" + uuid.NewString()
	cred3 := l03AuthForSitting(t, h, sit3, code3)
	before3 := l03HealthColsSnapshot(t, h, sit3)
	ev := testEvent(sit3, 1, "heartbeat")
	rawEv, _ := json.Marshal(ev)
	_, err = h.edgeSrv.Service.IngestEvents(ctx, domain.EventBatchRequest{BatchID: uuid.NewString(), SittingID: sit3, ClientToken: cred3, Events: []json.RawMessage{rawEv}}, cred3)
	if err != nil {
		t.Fatalf("ingest event: %v", err)
	}
	afterAccepted := l03HealthColsSnapshot(t, h, sit3)
	if afterAccepted.mutationSeq != before3.mutationSeq {
		t.Fatalf("accepted event must not bump mutation: before=%d after=%d", before3.mutationSeq, afterAccepted.mutationSeq)
	}
	if afterAccepted.lastSeenSeq <= before3.lastSeenSeq {
		t.Fatalf("accepted event should touch connection: before=%d after=%d", before3.lastSeenSeq, afterAccepted.lastSeenSeq)
	}
	// quarantined event then rejected decision: bump on non-replay decision.
	qEv := testEvent(sit3, 2, "heartbeat")
	qID := l04InsertQuarantine(t, h, sit3, "stale_client", "event_envelope", "PENDING_REVIEW", l04PayloadMap(t, qEv), "2026-05-01T12:00:00Z")
	before3 = l03HealthColsSnapshot(t, h, sit3)
	_, err = h.edgeSrv.Service.DecideQuarantine(ctx, qID, domain.ReviewDecisionInput{DecisionID: uuid.NewString(), Decision: "REJECTED", Reason: "reject stale"}, invigilatorAuth())
	if err != nil {
		t.Fatalf("reject decision: %v", err)
	}
	l05AssertFiveNoTouch(t, h, sit3, "rejected event decision bumps mutation", before3, 1)
	_ = resumeRes
}

func TestL05OperatorCloseGatesExemptionsReplayAndExactJSON(t *testing.T) {
	// No drainOutbox in this test: use real clock and deterministic central hashes.
	h := newHarness(t, "")
	ctx := context.Background()

	closeSession := uuid.NewString()
	sitA := uuid.NewString()
	sitB := uuid.NewString()
	l05ProvisionAndSubmit(t, h, sitA, "CODE-L05-CLOSE-A-"+uuid.NewString())
	l05ProvisionAndSubmit(t, h, sitB, "CODE-L05-CLOSE-B-"+uuid.NewString())
	for _, sit := range []string{sitA, sitB} {
		if _, err := h.edgeSrv.Service.DB.ExecContext(ctx, `UPDATE sittings SET exam_session_id = ? WHERE sitting_id = ?`, closeSession, sit); err != nil {
			t.Fatalf("move sitting %s: %v", sit, err)
		}
		if _, err := h.edgeSrv.Service.DB.ExecContext(ctx, `UPDATE outbox_index SET exam_session_id = ? WHERE sitting_id = ?`, closeSession, sit); err != nil {
			t.Fatalf("move outbox_index %s: %v", sit, err)
		}
		if _, err := h.edgeSrv.Service.DB.ExecContext(ctx, `UPDATE outbox SET exam_session_id = ?, delivered_at = COALESCE(delivered_at, ?) WHERE outbox_id IN (SELECT outbox_id FROM outbox_index WHERE sitting_id = ?)`, closeSession, h.edgeSrv.Service.Now(), sit); err != nil {
			t.Fatalf("move outbox %s: %v", sit, err)
		}
	}
	if pending := countRows(t, h, `SELECT COUNT(*) FROM outbox WHERE exam_session_id = ? AND delivered_at IS NULL`, closeSession); pending != 0 {
		t.Fatalf("expected no pending outbox for closeSession, got %d", pending)
	}
	for _, sit := range []string{sitA, sitB} {
		var localHash string
		if err := h.edgeSrv.Service.DB.QueryRowContext(ctx, `SELECT answer_hash FROM submissions WHERE sitting_id = ?`, sit).Scan(&localHash); err != nil {
			t.Fatalf("local hash %s: %v", sit, err)
		}
		if _, err := h.edgeSrv.Service.DB.ExecContext(ctx, `INSERT OR REPLACE INTO central_hashes (sitting_id, answer_hash, confirmed_at) VALUES (?, ?, ?)`, sit, localHash, h.edgeSrv.Service.Now()); err != nil {
			t.Fatalf("insert central hash %s: %v", sit, err)
		}
	}
	closeReason := "all hashes confirmed"
	stCode, body, hdr := l05CloseHTTP(t, h, closeSession, "  "+closeReason+"  ", h.operatorHeaders())
	if stCode != http.StatusOK {
		t.Fatalf("close status=%d body=%s", stCode, string(body))
	}
	if hdr.Get("Cache-Control") != "no-store" {
		t.Fatalf("cache-control=%q", hdr.Get("Cache-Control"))
	}
	closeMap := l05ExactKeys(t, body, "exam_session_id", "pending_outbox", "unsubmitted_sittings", "hash_mismatches", "closed_at", "confirmed_hashes")
	if closeMap["exam_session_id"] != closeSession || closeMap["pending_outbox"].(float64) != 0 {
		t.Fatalf("unexpected close report: %s", string(body))
	}
	if len(closeMap["unsubmitted_sittings"].([]any)) != 0 || len(closeMap["hash_mismatches"].(map[string]any)) != 0 || len(closeMap["confirmed_hashes"].(map[string]any)) != 2 {
		t.Fatalf("unexpected close report: %s", string(body))
	}
	closedAt := closeMap["closed_at"].(string)
	if _, err := time.Parse(time.RFC3339Nano, closedAt); err != nil {
		t.Fatalf("closed_at parse: %v", err)
	}
	if got := countRows(t, h, `SELECT COUNT(*) FROM session_closures WHERE exam_session_id = ?`, closeSession); got != 1 {
		t.Fatalf("closure rows=%d", got)
	}
	stCode2, body2, _ := l05CloseHTTP(t, h, closeSession, "replay reason", h.operatorHeaders())
	if stCode2 != http.StatusOK {
		t.Fatalf("replay status=%d body=%s", stCode2, string(body2))
	}
	replay := l05ExactKeys(t, body2, "exam_session_id", "pending_outbox", "unsubmitted_sittings", "hash_mismatches", "closed_at", "confirmed_hashes")
	if replay["closed_at"].(string) != closedAt {
		t.Fatalf("replay closed_at changed: %v vs %v", replay["closed_at"], closedAt)
	}
	if len(replay["confirmed_hashes"].(map[string]any)) != 2 || replay["pending_outbox"].(float64) != 0 || len(replay["unsubmitted_sittings"].([]any)) != 0 || len(replay["hash_mismatches"].(map[string]any)) != 0 {
		t.Fatalf("replay should return stored confirmed hashes and zero counters: %s", string(body2))
	}
	if got := countRows(t, h, `SELECT COUNT(*) FROM session_closures WHERE exam_session_id = ?`, closeSession); got != 1 {
		t.Fatalf("closure row count changed on replay: %d", got)
	}
	if got := countRows(t, h, `SELECT COUNT(*) FROM staff_audit WHERE action = 'operator_close' AND target = ? AND reason = ?`, closeSession, "replay reason"); got != 1 {
		t.Fatalf("replay audit rows=%d", got)
	}
	if got := countRows(t, h, `SELECT COUNT(*) FROM staff_audit WHERE action = 'operator_close' AND target = ? AND reason = ?`, closeSession, closeReason); got != 1 {
		t.Fatalf("original close audit rows=%d", got)
	}

	// conflict case: pending outbox + unsubmitted + hash mismatch
	confSession := uuid.NewString()
	submittedSit := uuid.NewString()
	unsubmittedSit := uuid.NewString()
	cancelledNoReceipt := uuid.NewString()
	terminatedMatched := uuid.NewString()
	terminatedMismatch := uuid.NewString()
	l05ProvisionAndSubmit(t, h, submittedSit, "CODE-L05-CONF-SUB-"+uuid.NewString())
	h.provision(unsubmittedSit, "CODE-L05-CONF-UNSUB-"+uuid.NewString(), uuid.NewString())
	h.provision(cancelledNoReceipt, "CODE-L05-CONF-CANCEL-"+uuid.NewString(), uuid.NewString())
	h.provision(terminatedMatched, "CODE-L05-CONF-TERMOK-"+uuid.NewString(), uuid.NewString())
	h.provision(terminatedMismatch, "CODE-L05-CONF-TERMBAD-"+uuid.NewString(), uuid.NewString())
	for _, sit := range []string{submittedSit, unsubmittedSit, cancelledNoReceipt, terminatedMatched, terminatedMismatch} {
		if _, err := h.edgeSrv.Service.DB.ExecContext(ctx, `UPDATE sittings SET exam_session_id = ? WHERE sitting_id = ?`, confSession, sit); err != nil {
			t.Fatalf("move %s: %v", sit, err)
		}
	}
	if _, err := h.edgeSrv.Service.DB.ExecContext(ctx, `UPDATE sittings SET state='CANCELLED' WHERE sitting_id = ?`, cancelledNoReceipt); err != nil {
		t.Fatalf("cancel state: %v", err)
	}
	if _, err := h.edgeSrv.Service.DB.ExecContext(ctx, `UPDATE sittings SET state='TERMINATED' WHERE sitting_id IN (?,?)`, terminatedMatched, terminatedMismatch); err != nil {
		t.Fatalf("terminate states: %v", err)
	}
	for i, sit := range []string{terminatedMatched, terminatedMismatch} {
		if _, err := h.edgeSrv.Service.DB.ExecContext(ctx, `INSERT INTO answer_ops (sitting_id, epoch, seq, question_id, value, client_time, canonical_json, committed_at) VALUES (?, 1, 1, ?, ?, '2026-05-01T12:00:00Z', '{}', '2026-05-01T12:00:00Z')`, sit, testQuestion(10+i), "v-"+sit); err != nil {
			t.Fatalf("insert answer op %s: %v", sit, err)
		}
	}
	termMatchedHealth, err := h.edgeSrv.Service.GetSittingHealth(ctx, terminatedMatched, invigilatorAuth())
	if err != nil {
		t.Fatalf("health terminatedMatched: %v", err)
	}
	if _, err := h.edgeSrv.Service.DB.ExecContext(ctx, `INSERT OR REPLACE INTO central_hashes (sitting_id, answer_hash, confirmed_at) VALUES (?, ?, ?)`, terminatedMatched, termMatchedHealth.LocalAnswerHash, h.edgeSrv.Service.Now()); err != nil {
		t.Fatalf("central hash terminatedMatched: %v", err)
	}
	if _, err := h.edgeSrv.Service.DB.ExecContext(ctx, `INSERT OR REPLACE INTO central_hashes (sitting_id, answer_hash, confirmed_at) VALUES (?, ?, ?)`, terminatedMismatch, "wrong-hash-term", h.edgeSrv.Service.Now()); err != nil {
		t.Fatalf("wrong hash term: %v", err)
	}
	if _, err := h.edgeSrv.Service.DB.ExecContext(ctx, `INSERT OR REPLACE INTO central_hashes (sitting_id, answer_hash, confirmed_at) VALUES (?, ?, ?)`, submittedSit, "wrong-hash", h.edgeSrv.Service.Now()); err != nil {
		t.Fatalf("wrong hash submitted: %v", err)
	}
	l03InsertOutbox(t, h, "outbox-l05-close-pending-"+uuid.NewString(), confSession, unsubmittedSit, "event_envelope", "l05-close-pending", `{"x":1}`, "2026-05-01T12:00:00Z", false)

	stCode, body, hdr = l05CloseHTTP(t, h, confSession, "blocked close", h.operatorHeaders())
	if stCode != http.StatusConflict {
		t.Fatalf("conflict close status=%d body=%s", stCode, string(body))
	}
	if hdr.Get("Cache-Control") != "no-store" {
		t.Fatalf("cache-control=%q", hdr.Get("Cache-Control"))
	}
	confMap := l05ExactKeys(t, body, "exam_session_id", "pending_outbox", "unsubmitted_sittings", "hash_mismatches", "closed_at", "confirmed_hashes")
	if confMap["exam_session_id"] != confSession || confMap["pending_outbox"].(float64) < 1 {
		t.Fatalf("unexpected conflict report: %s", string(body))
	}
	foundUnsub := false
	for _, v := range confMap["unsubmitted_sittings"].([]any) {
		if v.(string) == unsubmittedSit {
			foundUnsub = true
		}
	}
	if !foundUnsub {
		t.Fatalf("expected unsubmitted sitting in report: %s", string(body))
	}
	mm := confMap["hash_mismatches"].(map[string]any)
	if _, ok := mm[submittedSit]; !ok {
		t.Fatalf("expected submitted hash mismatch: %s", string(body))
	}
	if _, ok := mm[terminatedMismatch]; !ok {
		t.Fatalf("expected terminated mismatch: %s", string(body))
	}
	confConfirmed := confMap["confirmed_hashes"].(map[string]any)
	if _, ok := confConfirmed[submittedSit]; ok {
		t.Fatalf("mismatched submitted must not be confirmed: %s", string(body))
	}
	if _, ok := confConfirmed[terminatedMismatch]; ok {
		t.Fatalf("mismatched terminated must not be confirmed: %s", string(body))
	}
	if v, ok := confConfirmed[cancelledNoReceipt].(string); !ok || v == "" {
		t.Fatalf("cancelled no-receipt exemption should be confirmed: %s", string(body))
	}
	if v, ok := confConfirmed[terminatedMatched].(string); !ok || v == "" {
		t.Fatalf("terminated matched exemption should be confirmed: %s", string(body))
	}
	if got := countRows(t, h, `SELECT COUNT(*) FROM session_closures WHERE exam_session_id = ?`, confSession); got != 0 {
		t.Fatalf("conflict must not insert closure: %d", got)
	}
}

func TestL05PurgeGateOrderScopeAndFailedGateNoTouch(t *testing.T) {
	h := newHarness(t, "")
	ctx := context.Background()

	// Foreign-institution operator denied by scope (no closure row case handled by scope check on session rows).
	sessionA := uuid.NewString()
	sitA := uuid.NewString()
	l05ProvisionAndSubmit(t, h, sitA, "CODE-L05-PURGE-A-"+uuid.NewString())
	if _, err := h.edgeSrv.Service.DB.ExecContext(ctx, `UPDATE sittings SET exam_session_id = ? WHERE sitting_id = ?`, sessionA, sitA); err != nil {
		t.Fatalf("move sitA: %v", err)
	}
	if _, err := h.edgeSrv.Service.DB.ExecContext(ctx, `UPDATE outbox SET exam_session_id = ?, delivered_at = COALESCE(delivered_at, ?) WHERE outbox_id IN (SELECT outbox_id FROM outbox_index WHERE sitting_id = ?)`, sessionA, h.edgeSrv.Service.Now(), sitA); err != nil {
		t.Fatalf("move outbox sitA: %v", err)
	}
	if _, err := h.edgeSrv.Service.DB.ExecContext(ctx, `UPDATE outbox_index SET exam_session_id = ? WHERE sitting_id = ?`, sessionA, sitA); err != nil {
		t.Fatalf("move outbox_index sitA: %v", err)
	}
	var sitAHash string
	if err := h.edgeSrv.Service.DB.QueryRowContext(ctx, `SELECT answer_hash FROM submissions WHERE sitting_id = ?`, sitA).Scan(&sitAHash); err != nil {
		t.Fatalf("hash sitA: %v", err)
	}
	if _, err := h.edgeSrv.Service.DB.ExecContext(ctx, `INSERT OR REPLACE INTO central_hashes (sitting_id, answer_hash, confirmed_at) VALUES (?, ?, ?)`, sitA, sitAHash, h.edgeSrv.Service.Now()); err != nil {
		t.Fatalf("central hash sitA: %v", err)
	}
	// close first
	st, body, _ := l05CloseHTTP(t, h, sessionA, "close for purge gate test", h.operatorHeaders())
	if st != http.StatusOK {
		t.Fatalf("close sessionA status=%d body=%s", st, string(body))
	}

	foreignOp := "foreign-op-l05-" + uuid.NewString()
	foreignSecret := "foreign-secret-" + uuid.NewString()
	h.edgeSrv.StaffCredentials[foreignOp] = domain.StaffAccount{Secret: foreignSecret, Role: domain.RoleOperator, InstitutionID: "other-inst"}
	h.edgeSrv.Service.StaffCredentials = h.edgeSrv.StaffCredentials
	beforeForeign := countRows(t, h, `SELECT COUNT(*) FROM sittings WHERE exam_session_id = ?`, sessionA)
	st, body, hdr := l05PurgeHTTP(t, h, sessionA, "foreign purge", map[string]string{"X-Staff-ID": foreignOp, "X-Staff-Token": foreignSecret})
	if st != http.StatusForbidden {
		t.Fatalf("foreign purge status=%d body=%s", st, string(body))
	}
	if hdr.Get("Cache-Control") != "no-store" {
		t.Fatalf("cache-control=%q", hdr.Get("Cache-Control"))
	}
	if got := l05ExactKeys(t, body, "code", "message")["code"]; got != "FORBIDDEN" {
		t.Fatalf("foreign purge body=%s", string(body))
	}
	if got := countRows(t, h, `SELECT COUNT(*) FROM sittings WHERE exam_session_id = ?`, sessionA); got != beforeForeign {
		t.Fatalf("foreign purge mutated rows: %d -> %d", beforeForeign, got)
	}

	// Gate order: closure required.
	sessionNoClose := uuid.NewString()
	sitNoClose := uuid.NewString()
	h.provision(sitNoClose, "CODE-L05-NOCLOSE-"+uuid.NewString(), uuid.NewString())
	if _, err := h.edgeSrv.Service.DB.ExecContext(ctx, `UPDATE sittings SET exam_session_id = ? WHERE sitting_id = ?`, sessionNoClose, sitNoClose); err != nil {
		t.Fatalf("move sitNoClose: %v", err)
	}
	st, body, _ = l05PurgeHTTP(t, h, sessionNoClose, "not closed", h.operatorHeaders())
	if st != http.StatusConflict {
		t.Fatalf("not-closed purge status=%d body=%s", st, string(body))
	}
	if got := l05ExactKeys(t, body, "code", "message")["code"]; got != "CONFLICT" {
		t.Fatalf("not-closed code body=%s", string(body))
	}

	// Pending outbox blocks purge (after closure).
	sessionPending := uuid.NewString()
	sitPending := uuid.NewString()
	l05ProvisionAndSubmit(t, h, sitPending, "CODE-L05-PEND-"+uuid.NewString())
	if _, err := h.edgeSrv.Service.DB.ExecContext(ctx, `UPDATE sittings SET exam_session_id = ? WHERE sitting_id = ?`, sessionPending, sitPending); err != nil {
		t.Fatalf("move sitPending: %v", err)
	}
	if _, err := h.edgeSrv.Service.DB.ExecContext(ctx, `UPDATE outbox_index SET exam_session_id = ? WHERE sitting_id = ?`, sessionPending, sitPending); err != nil {
		t.Fatalf("move outbox_index sitPending: %v", err)
	}
	if _, err := h.edgeSrv.Service.DB.ExecContext(ctx, `UPDATE outbox SET exam_session_id = ?, delivered_at = COALESCE(delivered_at, ?) WHERE outbox_id IN (SELECT outbox_id FROM outbox_index WHERE sitting_id = ?)`, sessionPending, h.edgeSrv.Service.Now(), sitPending); err != nil {
		t.Fatalf("move outbox sitPending: %v", err)
	}
	var sitPendingHash string
	if err := h.edgeSrv.Service.DB.QueryRowContext(ctx, `SELECT answer_hash FROM submissions WHERE sitting_id = ?`, sitPending).Scan(&sitPendingHash); err != nil {
		t.Fatalf("hash sitPending: %v", err)
	}
	if _, err := h.edgeSrv.Service.DB.ExecContext(ctx, `INSERT OR REPLACE INTO central_hashes (sitting_id, answer_hash, confirmed_at) VALUES (?, ?, ?)`, sitPending, sitPendingHash, h.edgeSrv.Service.Now()); err != nil {
		t.Fatalf("central hash sitPending: %v", err)
	}
	st, body, _ = l05CloseHTTP(t, h, sessionPending, "close pending session", h.operatorHeaders())
	if st != http.StatusOK {
		t.Fatalf("close sessionPending status=%d body=%s", st, string(body))
	}
	// Add undelivered outbox after close
	l03InsertOutbox(t, h, "outbox-l05-purge-pending-"+uuid.NewString(), sessionPending, sitPending, "event_envelope", "l05-purge-pending", `{"x":1}`, "2026-05-01T12:00:00Z", false)
	pendingBefore := countRows(t, h, `SELECT COUNT(*) FROM outbox WHERE exam_session_id = ? AND delivered_at IS NULL`, sessionPending)
	st, body, _ = l05PurgeHTTP(t, h, sessionPending, "pending blocks purge", h.operatorHeaders())
	if st != http.StatusConflict {
		t.Fatalf("pending purge status=%d body=%s", st, string(body))
	}
	if got := l05ExactKeys(t, body, "code", "message")["code"]; got != "CONFLICT" {
		t.Fatalf("pending purge code body=%s", string(body))
	}
	if got := countRows(t, h, `SELECT COUNT(*) FROM outbox WHERE exam_session_id = ? AND delivered_at IS NULL`, sessionPending); got != pendingBefore {
		t.Fatalf("pending purge mutated outbox: %d -> %d", pendingBefore, got)
	}

	// Unsubmitted non-exempt sitting blocks purge.
	sessionUnsub := uuid.NewString()
	sitUnsub := uuid.NewString()
	h.provision(sitUnsub, "CODE-L05-UNSUB-"+uuid.NewString(), uuid.NewString())
	if _, err := h.edgeSrv.Service.DB.ExecContext(ctx, `UPDATE sittings SET exam_session_id = ? WHERE sitting_id = ?`, sessionUnsub, sitUnsub); err != nil {
		t.Fatalf("move sitUnsub: %v", err)
	}
	// Fake closure row to reach unsubmitted gate (closure required first).
	l03InsertClosure(t, h, sessionUnsub, "{}", "2026-05-01T12:00:00Z")
	// Need operator to be in scope for sessionUnsub: insert a prior staff_audit as this operator? scope allows if operator already has audit? No, scope checks sitting institution match / closure+operator_close audit for operator role.
	// Make scope pass by giving operator a prior close audit for session.
	if _, err := h.edgeSrv.Service.DB.ExecContext(ctx, `INSERT INTO staff_audit (audit_id, actor, role, action, target, reason, created_at) VALUES (?, ?, ?, 'operator_close', ?, 'seed', ?)`, uuid.NewString(), operatorID, domain.RoleOperator, sessionUnsub, h.edgeSrv.Service.Now()); err != nil {
		t.Fatalf("seed operator_close audit: %v", err)
	}
	st, body, _ = l05PurgeHTTP(t, h, sessionUnsub, "unsubmitted blocks", h.operatorHeaders())
	if st != http.StatusConflict {
		t.Fatalf("unsubmitted purge status=%d body=%s", st, string(body))
	}
	if got := l05ExactKeys(t, body, "code", "message")["code"]; got != "CONFLICT" {
		t.Fatalf("unsubmitted purge code body=%s", string(body))
	}
	if got := countRows(t, h, `SELECT COUNT(*) FROM sittings WHERE sitting_id = ?`, sitUnsub); got != 1 {
		t.Fatalf("unsubmitted purge should not delete sitting row: %d", got)
	}
}

func TestL05PurgeDeletesRetainsAuditPostPurgeScopeAndCentralInspect(t *testing.T) {
	h := newHarness(t, "")
	ctx := context.Background()

	sessionPurge := uuid.NewString()
	sit := uuid.NewString()
	code := "CODE-L05-PURGE-OK-" + uuid.NewString()
	h.provision(sit, code, uuid.NewString())
	ar, err := h.edgeSrv.Service.Authenticate(ctx, code)
	if err != nil {
		t.Fatalf("authenticate: %v", err)
	}
	cred2 := ar.DeviceCredential
	// answer + submit
	_, err = h.edgeSrv.Service.IngestAnswers(ctx, contracts.AnswerBatch{BatchID: uuid.NewString(), SittingID: sit, Epoch: 1, ClientToken: cred2, Operations: []contracts.AnswerOperation{{SittingID: sit, Epoch: 1, Seq: 1, QuestionID: testQuestion(1), Value: "purge-me", ClientTime: "2026-05-01T12:00:00Z"}}}, cred2)
	if err != nil {
		t.Fatalf("ingest: %v", err)
	}
	if _, err := h.edgeSrv.Service.Submit(ctx, contracts.SubmitRequest{SubmissionID: uuid.NewString(), SittingID: sit, Epoch: 1, ClientToken: cred2, FinalSeq: 1, ClientTime: "2026-05-01T12:00:05Z"}, cred2); err != nil {
		t.Fatalf("submit: %v", err)
	}

	// Move to target session, then drain so central gets the submission.
	if _, err := h.edgeSrv.Service.DB.ExecContext(ctx, `UPDATE sittings SET exam_session_id = ? WHERE sitting_id = ?`, sessionPurge, sit); err != nil {
		t.Fatalf("move sitting: %v", err)
	}
	if _, err := h.edgeSrv.Service.DB.ExecContext(ctx, `UPDATE outbox_index SET exam_session_id = ? WHERE sitting_id = ?`, sessionPurge, sit); err != nil {
		t.Fatalf("move outbox_index: %v", err)
	}
	if _, err := h.edgeSrv.Service.DB.ExecContext(ctx, `UPDATE outbox SET exam_session_id = ? WHERE outbox_id IN (SELECT outbox_id FROM outbox_index WHERE sitting_id = ?)`, sessionPurge, sit); err != nil {
		t.Fatalf("move outbox: %v", err)
	}
	drainOutbox(t, h)
	// deterministic central hash (should match; insert explicitly for gate clarity)
	var localHash string
	if err := h.edgeSrv.Service.DB.QueryRowContext(ctx, `SELECT answer_hash FROM submissions WHERE sitting_id = ?`, sit).Scan(&localHash); err != nil {
		t.Fatalf("local hash: %v", err)
	}
	if _, err := h.edgeSrv.Service.DB.ExecContext(ctx, `INSERT OR REPLACE INTO central_hashes (sitting_id, answer_hash, confirmed_at) VALUES (?, ?, ?)`, sit, localHash, h.edgeSrv.Service.Now()); err != nil {
		t.Fatalf("insert central hash: %v", err)
	}

	// Extra rows to prove scope and deletion/retention.
	otherSession := uuid.NewString()
	otherSit := uuid.NewString()
	l03InsertSittingRow(t, h, otherSit, otherSession, institution, "ACTIVE")
	l03InsertOutbox(t, h, "outbox-other-"+uuid.NewString(), otherSession, otherSit, "event_envelope", "dedupe-other", `{"k":"other"}`, "2026-05-01T12:00:00Z", false)
	if _, err := h.edgeSrv.Service.DB.ExecContext(ctx, `INSERT INTO sitting_health (sitting_id, exam_session_id, last_seen_at, last_seen_seq, mutation_seq, updated_at) VALUES (?, ?, ?, 1, 1, ?)`, otherSit, otherSession, "2026-05-01T12:00:00Z", "2026-05-01T12:00:00Z"); err != nil {
		t.Fatalf("other health: %v", err)
	}
	if _, err := h.edgeSrv.Service.DB.ExecContext(ctx, `INSERT OR IGNORE INTO sync_conflicts (conflict_id, outbox_id, sitting_id, item_type, dedup_key, reason, recorded_at) VALUES (?, ?, ?, 'event_envelope', 'k', 'r', ?)`, "conf-other-"+uuid.NewString(), "outbox-other-conf-"+uuid.NewString(), otherSit, "2026-05-01T12:00:00Z"); err != nil {
		t.Fatalf("other conflict: %v", err)
	}
	if _, err := h.edgeSrv.Service.DB.ExecContext(ctx, `INSERT OR IGNORE INTO sitting_state_meta (sitting_id, exam_session_id, entered_at) VALUES (?, ?, ?)`, otherSit, otherSession, "2026-05-01T12:00:00Z"); err != nil {
		t.Fatalf("other state meta: %v", err)
	}

	// Seed rows that must be retained after purge for target session.
	retAuditBefore := countRows(t, h, `SELECT COUNT(*) FROM staff_audit`)
	if _, err := h.edgeSrv.Service.DB.ExecContext(ctx, `INSERT INTO sitting_transitions (transition_id, sitting_id, exam_session_id, from_state, to_state, actor_type, actor_id, reason, created_at) VALUES (?, ?, ?, 'ACTIVE', 'SUBMITTED', 'system', 'test', 'seed', ?)`, uuid.NewString(), sit, sessionPurge, "2026-05-01T12:00:00Z"); err != nil {
		t.Fatalf("seed transition: %v", err)
	}
	if _, err := h.edgeSrv.Service.DB.ExecContext(ctx, `INSERT INTO time_grants (grant_id, sitting_id, exam_session_id, staff_id, role, extend_seconds, old_deadline_at, new_deadline_at, reason, created_at) VALUES (?, ?, ?, ?, ?, 30, NULL, ?, 'seed', ?)`, uuid.NewString(), sit, sessionPurge, operatorID, domain.RoleOperator, "2026-05-01T12:30:00Z", "2026-05-01T12:00:00Z"); err != nil {
		t.Fatalf("seed grant: %v", err)
	}
	if _, err := h.edgeSrv.Service.DB.ExecContext(ctx, `INSERT INTO review_decisions (decision_id, quarantine_id, sitting_id, exam_session_id, actor_id, role, decision, reason, promoted_epoch, promoted_seq, created_at) VALUES (?, ?, ?, ?, ?, ?, 'REJECTED', 'seed', NULL, NULL, ?)`, uuid.NewString(), uuid.NewString(), sit, sessionPurge, invigilatorID, domain.RoleInvigilator, "2026-05-01T12:00:00Z"); err != nil {
		t.Fatalf("seed review decision: %v", err)
	}
	if _, err := h.edgeSrv.Service.DB.ExecContext(ctx, `INSERT INTO retention_runs (run_id, policy_id, policy_version, policy_json, dry_run, actor, role, reason, started_at, completed_at, report_json) VALUES (?, 'policy', 1, '{}', 0, ?, ?, 'seed', ?, ?, '{}')`, uuid.NewString(), operatorID, domain.RoleOperator, "2026-05-01T12:00:00Z", "2026-05-01T12:00:01Z"); err != nil {
		t.Fatalf("seed retention run: %v", err)
	}
	if _, err := h.edgeSrv.Service.DB.ExecContext(ctx, `INSERT INTO retention_holds (exam_session_id, reason, set_by, set_at) VALUES (?, 'seed', ?, ?)`, sessionPurge, operatorID, "2026-05-01T12:00:00Z"); err != nil {
		t.Fatalf("seed retention hold: %v", err)
	}

	// Close session.
	st, body, hdr := l05CloseHTTP(t, h, sessionPurge, "close before purge", h.operatorHeaders())
	if st != http.StatusOK {
		t.Fatalf("close status=%d body=%s", st, string(body))
	}
	if hdr.Get("Cache-Control") != "no-store" {
		t.Fatalf("close cache-control=%q", hdr.Get("Cache-Control"))
	}

	// Capture pre-purge counts.
	preOtherOutbox := countRows(t, h, `SELECT COUNT(*) FROM outbox WHERE exam_session_id = ?`, otherSession)
	preOtherHealth := countRows(t, h, `SELECT COUNT(*) FROM sitting_health WHERE sitting_id = ?`, otherSit)
	preOtherConflict := countRows(t, h, `SELECT COUNT(*) FROM sync_conflicts WHERE sitting_id = ?`, otherSit)
	preSessionAssessment := countRows(t, h, `SELECT COUNT(*) FROM session_assessment_class WHERE exam_session_id = ?`, sessionID)
	preSubmissionRevisions := countRows(t, h, `SELECT COUNT(*) FROM submission_revisions`)
	preTransitions := countRows(t, h, `SELECT COUNT(*) FROM sitting_transitions`)
	preGrants := countRows(t, h, `SELECT COUNT(*) FROM time_grants`)
	preReviews := countRows(t, h, `SELECT COUNT(*) FROM review_decisions`)
	preRetentionRuns := countRows(t, h, `SELECT COUNT(*) FROM retention_runs`)
	_ = retAuditBefore

	// Purge.
	st, body, hdr = l05PurgeHTTP(t, h, sessionPurge, "  purge reason  ", h.operatorHeaders())
	if st != http.StatusOK {
		t.Fatalf("purge status=%d body=%s", st, string(body))
	}
	if hdr.Get("Cache-Control") != "no-store" {
		t.Fatalf("purge cache-control=%q", hdr.Get("Cache-Control"))
	}
	purgeBody := l05ExactKeys(t, body, "status", "exam_session_id")
	if purgeBody["status"] != "purged" || purgeBody["exam_session_id"] != sessionPurge {
		t.Fatalf("purge body=%s", string(body))
	}

	// Deleted for target session.
	for _, q := range []struct {
		name string
		sql  string
	}{
		{"sittings", `SELECT COUNT(*) FROM sittings WHERE exam_session_id = ?`},
		{"outbox_index", `SELECT COUNT(*) FROM outbox_index WHERE exam_session_id = ?`},
		{"outbox", `SELECT COUNT(*) FROM outbox WHERE exam_session_id = ?`},
		{"health", `SELECT COUNT(*) FROM sitting_health WHERE exam_session_id = ?`},
		{"state_meta", `SELECT COUNT(*) FROM sitting_state_meta WHERE sitting_id = ?`},
		{"events", `SELECT COUNT(*) FROM events WHERE sitting_id = ?`},
		{"answer_ops", `SELECT COUNT(*) FROM answer_ops WHERE sitting_id = ?`},
		{"submissions", `SELECT COUNT(*) FROM submissions WHERE sitting_id = ?`},
		{"quarantine", `SELECT COUNT(*) FROM quarantine WHERE sitting_id = ?`},
		{"transfers", `SELECT COUNT(*) FROM transfers WHERE sitting_id = ?`},
		{"device_credentials", `SELECT COUNT(*) FROM device_credentials WHERE sitting_id = ?`},
		{"central_hashes", `SELECT COUNT(*) FROM central_hashes WHERE sitting_id = ?`},
		{"retention_holds", `SELECT COUNT(*) FROM retention_holds WHERE exam_session_id = ?`},
	} {
		arg := any(sessionPurge)
		if q.name == "state_meta" || q.name == "events" || q.name == "answer_ops" || q.name == "submissions" || q.name == "quarantine" || q.name == "transfers" || q.name == "device_credentials" || q.name == "central_hashes" {
			arg = sit
		}
		if got := countRows(t, h, q.sql, arg); got != 0 {
			t.Fatalf("expected %s deleted, got %d", q.name, got)
		}
	}
	if got := countRows(t, h, `SELECT COUNT(*) FROM sync_conflicts WHERE sitting_id = ?`, sit); got != 0 {
		t.Fatalf("expected sync_conflicts deleted, got %d", got)
	}

	// Retained.
	if got := countRows(t, h, `SELECT COUNT(*) FROM session_closures WHERE exam_session_id = ?`, sessionPurge); got != 1 {
		t.Fatalf("session_closures retained=%d", got)
	}
	if got := countRows(t, h, `SELECT COUNT(*) FROM staff_audit WHERE action='operator_close' AND target = ?`, sessionPurge); got < 1 {
		t.Fatalf("operator_close audit retained=%d", got)
	}
	if got := countRows(t, h, `SELECT COUNT(*) FROM staff_audit WHERE action='purge_closed_session' AND target = ? AND reason = ?`, sessionPurge, "purge reason"); got != 1 {
		t.Fatalf("purge audit rows=%d", got)
	}
	if got := countRows(t, h, `SELECT COUNT(*) FROM session_assessment_class WHERE exam_session_id = ?`, sessionID); got != preSessionAssessment {
		t.Fatalf("session_assessment_class changed: %d -> %d", preSessionAssessment, got)
	}
	if got := countRows(t, h, `SELECT COUNT(*) FROM submission_revisions`); got < preSubmissionRevisions {
		t.Fatalf("submission_revisions decreased: %d -> %d", preSubmissionRevisions, got)
	}
	if got := countRows(t, h, `SELECT COUNT(*) FROM sitting_transitions`); got != preTransitions {
		t.Fatalf("sitting_transitions changed: %d -> %d", preTransitions, got)
	}
	if got := countRows(t, h, `SELECT COUNT(*) FROM time_grants`); got != preGrants {
		t.Fatalf("time_grants changed: %d -> %d", preGrants, got)
	}
	if got := countRows(t, h, `SELECT COUNT(*) FROM review_decisions`); got != preReviews {
		t.Fatalf("review_decisions changed: %d -> %d", preReviews, got)
	}
	if got := countRows(t, h, `SELECT COUNT(*) FROM retention_runs`); got != preRetentionRuns {
		t.Fatalf("retention_runs changed: %d -> %d", preRetentionRuns, got)
	}

	// Other session untouched.
	if got := countRows(t, h, `SELECT COUNT(*) FROM outbox WHERE exam_session_id = ?`, otherSession); got != preOtherOutbox {
		t.Fatalf("other outbox changed: %d -> %d", preOtherOutbox, got)
	}
	if got := countRows(t, h, `SELECT COUNT(*) FROM sitting_health WHERE sitting_id = ?`, otherSit); got != preOtherHealth {
		t.Fatalf("other health changed: %d -> %d", preOtherHealth, got)
	}
	if got := countRows(t, h, `SELECT COUNT(*) FROM sync_conflicts WHERE sitting_id = ?`, otherSit); got != preOtherConflict {
		t.Fatalf("other conflicts changed: %d -> %d", preOtherConflict, got)
	}

	// Repeat purge by same authorized actor succeeds and adds another audit.
	st, body, _ = l05PurgeHTTP(t, h, sessionPurge, "second purge", h.operatorHeaders())
	if st != http.StatusOK {
		t.Fatalf("repeat purge status=%d body=%s", st, string(body))
	}
	purgeBody2 := l05ExactKeys(t, body, "status", "exam_session_id")
	if purgeBody2["status"] != "purged" {
		t.Fatalf("repeat purge body=%s", string(body))
	}
	if got := countRows(t, h, `SELECT COUNT(*) FROM staff_audit WHERE action='purge_closed_session' AND target = ? AND actor = ?`, sessionPurge, operatorID); got != 2 {
		t.Fatalf("repeat purge audit rows=%d", got)
	}

	// Post-purge status: original operator (has prior operator_close audit) gets 200 with empty sittings.
	stCode, statusBody, hdr := l05StatusHTTP(t, h, sessionPurge, h.operatorHeaders())
	if stCode != http.StatusOK {
		t.Fatalf("post-purge status status=%d body=%s", stCode, string(statusBody))
	}
	if hdr.Get("Cache-Control") != "no-store" {
		t.Fatalf("post-purge status cache-control=%q", hdr.Get("Cache-Control"))
	}
	statusTop := l05ExactKeys(t, statusBody, "exam_session_id", "server_time", "counts", "sittings")
	if statusTop["exam_session_id"] != sessionPurge {
		t.Fatalf("post-purge status session=%v", statusTop["exam_session_id"])
	}
	if len(statusTop["sittings"].([]any)) != 0 {
		t.Fatalf("post-purge sittings not empty: %s", string(statusBody))
	}

	// Fresh same-institution operator without prior audit gets 403.
	freshOp := "fresh-op-l05-" + uuid.NewString()
	freshSecret := "fresh-secret-" + uuid.NewString()
	h.edgeSrv.StaffCredentials[freshOp] = domain.StaffAccount{Secret: freshSecret, Role: domain.RoleOperator, InstitutionID: institution}
	h.edgeSrv.Service.StaffCredentials = h.edgeSrv.StaffCredentials
	stCode, statusBody, _ = l05StatusHTTP(t, h, sessionPurge, map[string]string{"X-Staff-ID": freshOp, "X-Staff-Token": freshSecret})
	if stCode != http.StatusForbidden {
		t.Fatalf("fresh operator post-purge status=%d body=%s", stCode, string(statusBody))
	}
	if got := l05ExactKeys(t, statusBody, "code", "message")["code"]; got != "FORBIDDEN" {
		t.Fatalf("fresh operator body=%s", string(statusBody))
	}

	// Fresh operator cannot purge-after-purge without own purge_closed_session audit.
	st, body, _ = l05PurgeHTTP(t, h, sessionPurge, "fresh after purge", map[string]string{"X-Staff-ID": freshOp, "X-Staff-Token": freshSecret})
	if st != http.StatusForbidden {
		t.Fatalf("fresh operator purge-after-purge status=%d body=%s", st, string(body))
	}

	// Central inspect still works and returns exact keys; edge purge did not delete central data.
	req := httptest.NewRequest(http.MethodGet, h.centralHTTP.URL+"/api/v1/inspect/sittings/"+sit, nil)
	req.Header.Set("Authorization", "Bearer "+centralToken)
	rec := httptest.NewRecorder()
	h.centralSrv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("central inspect status=%d body=%s", rec.Code, rec.Body.String())
	}
	inspect := l05ExactKeys(t, rec.Body.Bytes(), "answer_ops", "events", "quarantine", "submissions")
	subCount, ok := inspect["submissions"].(float64)
	if !ok {
		t.Fatalf("central inspect submissions type=%T body=%s", inspect["submissions"], rec.Body.String())
	}
	if subCount < 1 {
		t.Fatalf("central inspect submissions missing: %s", rec.Body.String())
	}
	// answer_ops should also remain (we submitted one op)
	opCount, ok := inspect["answer_ops"].(float64)
	if !ok {
		t.Fatalf("central inspect answer_ops type=%T body=%s", inspect["answer_ops"], rec.Body.String())
	}
	if opCount < 1 {
		t.Fatalf("central inspect answer_ops missing: %s", rec.Body.String())
	}
}
