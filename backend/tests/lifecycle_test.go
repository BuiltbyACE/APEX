package tests

import (
	"context"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"apex/backend/internal/contracts"
	"apex/backend/internal/domain"

	"github.com/google/uuid"
)

func countRows(t *testing.T, h *harness, query string, args ...any) int {
	t.Helper()
	return scalarInt(t, context.Background(), h.edgeSrv.Service.DB, query, args...)
}

func provisionState(t *testing.T, h *harness, sittingID, code, state string) {
	t.Helper()
	h.provision(sittingID, code, uuid.NewString())
	if state != "ACTIVE" {
		if _, err := h.edgeSrv.Service.DB.ExecContext(context.Background(), `UPDATE sittings SET state = ? WHERE sitting_id = ?`, state, sittingID); err != nil {
			t.Fatalf("set state %s: %v", state, err)
		}
	}
}

func TestL01PauseResumeTerminateLifecycleAndAudit(t *testing.T) {
	h := newHarness(t, sebConfigKey)
	sit := uuid.NewString()
	code := "CODE-L01-PAUSE-" + uuid.NewString()
	provisionState(t, h, sit, code, "ACTIVE")

	st, body := h.do(http.MethodPost, h.edgeURL()+"/api/v1/sittings/"+sit+"/pause", map[string]string{"reason": " bathroom break "}, h.staffHeaders())
	if st != http.StatusOK {
		t.Fatalf("pause status=%d body=%s", st, string(body))
	}
	res := decode[domain.SittingLifecycleResult](t, body)
	if res.FromState != "ACTIVE" || res.State != "SUSPENDED" || res.SittingID != sit || res.ExamSessionID != sessionID {
		t.Fatalf("pause result=%+v", res)
	}
	if n := countRows(t, h, `SELECT COUNT(*) FROM sitting_transitions WHERE sitting_id = ? AND from_state='ACTIVE' AND to_state='SUSPENDED' AND actor_type='staff' AND actor_id=? AND reason='bathroom break'`, sit, invigilatorID); n != 1 {
		t.Fatalf("pause transition rows=%d", n)
	}
	if n := countRows(t, h, `SELECT COUNT(*) FROM staff_audit WHERE action='pause_sitting' AND target=? AND actor=? AND role='invigilator' AND reason='bathroom break'`, sit, invigilatorID); n != 1 {
		t.Fatalf("pause audit rows=%d", n)
	}

	st, body = h.do(http.MethodPost, h.edgeURL()+"/api/v1/sittings/"+sit+"/resume", map[string]string{"reason": "resume now"}, h.staffHeaders())
	if st != http.StatusOK {
		t.Fatalf("resume status=%d body=%s", st, string(body))
	}
	res = decode[domain.SittingLifecycleResult](t, body)
	if res.FromState != "SUSPENDED" || res.State != "ACTIVE" {
		t.Fatalf("resume result=%+v", res)
	}

	st, body = h.do(http.MethodPost, h.edgeURL()+"/api/v1/sittings/"+sit+"/terminate", map[string]string{"reason": "misconduct"}, h.staffHeaders())
	if st != http.StatusOK {
		t.Fatalf("terminate status=%d body=%s", st, string(body))
	}
	res = decode[domain.SittingLifecycleResult](t, body)
	if res.FromState != "ACTIVE" || res.State != "TERMINATED" {
		t.Fatalf("terminate result=%+v", res)
	}
	if n := countRows(t, h, `SELECT COUNT(*) FROM sitting_transitions WHERE sitting_id = ?`, sit); n != 3 {
		t.Fatalf("transition count=%d want 3", n)
	}
	if n := countRows(t, h, `SELECT COUNT(*) FROM staff_audit WHERE target = ?`, sit); n != 3 {
		t.Fatalf("audit count=%d want 3", n)
	}
}

func TestL01CancelAndActivateTransitions(t *testing.T) {
	h := newHarness(t, sebConfigKey)
	sit := uuid.NewString()
	code := "CODE-L01-CANCEL-" + uuid.NewString()
	provisionState(t, h, sit, code, "SCHEDULED")

	st, body := h.do(http.MethodPost, h.edgeURL()+"/api/v1/sittings/"+sit+"/activate", map[string]string{"reason": "start check-in"}, h.staffHeaders())
	if st != http.StatusOK {
		t.Fatalf("activate status=%d body=%s", st, string(body))
	}
	res := decode[domain.SittingLifecycleResult](t, body)
	if res.FromState != "SCHEDULED" || res.State != "ACTIVE" {
		t.Fatalf("activate result=%+v", res)
	}

	sit2 := uuid.NewString()
	code2 := "CODE-L01-CANCEL2-" + uuid.NewString()
	provisionState(t, h, sit2, code2, "CHECKING")
	st, body = h.do(http.MethodPost, h.edgeURL()+"/api/v1/sittings/"+sit2+"/cancel", map[string]string{"reason": "candidate absent"}, h.staffHeaders())
	if st != http.StatusOK {
		t.Fatalf("cancel status=%d body=%s", st, string(body))
	}
	res = decode[domain.SittingLifecycleResult](t, body)
	if res.FromState != "CHECKING" || res.State != "CANCELLED" {
		t.Fatalf("cancel result=%+v", res)
	}
}

func TestL01WrongStateConflictWritesNothing(t *testing.T) {
	h := newHarness(t, sebConfigKey)
	sit := uuid.NewString()
	code := "CODE-L01-WRONG-" + uuid.NewString()
	provisionState(t, h, sit, code, "ACTIVE")

	st, body := h.do(http.MethodPost, h.edgeURL()+"/api/v1/sittings/"+sit+"/resume", map[string]string{"reason": "not suspended"}, h.staffHeaders())
	if st != http.StatusConflict {
		t.Fatalf("wrong-state status=%d body=%s want 409", st, string(body))
	}
	if n := countRows(t, h, `SELECT COUNT(*) FROM sitting_transitions WHERE sitting_id = ?`, sit); n != 0 {
		t.Fatalf("transitions=%d want 0", n)
	}
	if n := countRows(t, h, `SELECT COUNT(*) FROM staff_audit WHERE target = ? AND action='resume_sitting'`, sit); n != 0 {
		t.Fatalf("audit rows=%d want 0", n)
	}
	var state string
	if err := h.edgeSrv.Service.DB.QueryRowContext(context.Background(), `SELECT state FROM sittings WHERE sitting_id = ?`, sit).Scan(&state); err != nil {
		t.Fatal(err)
	}
	if state != "ACTIVE" {
		t.Fatalf("state changed to %s", state)
	}
}

func TestL01StaffAuthRoleTenantAndReasonValidation(t *testing.T) {
	h := newHarness(t, sebConfigKey)
	sit := uuid.NewString()
	code := "CODE-L01-AUTH-" + uuid.NewString()
	provisionState(t, h, sit, code, "ACTIVE")

	st, _ := h.do(http.MethodPost, h.edgeURL()+"/api/v1/sittings/"+sit+"/pause", map[string]string{"reason": "ok"}, map[string]string{
		"X-Staff-ID": invigilatorID, "X-Staff-Token": "wrong-secret",
	})
	if st != http.StatusForbidden {
		t.Fatalf("wrong secret status=%d want 403", st)
	}
	st, _ = h.do(http.MethodPost, h.edgeURL()+"/api/v1/sittings/"+sit+"/pause", map[string]string{"reason": "ok"}, h.operatorHeaders())
	if st != http.StatusForbidden {
		t.Fatalf("operator pause status=%d want 403", st)
	}
	otherInv := "inv-other-" + uuid.NewString()
	otherSecret := "secret-other-" + uuid.NewString()
	h.edgeSrv.StaffCredentials[otherInv] = domain.StaffAccount{Secret: otherSecret, Role: domain.RoleInvigilator, InstitutionID: "other-inst"}
	h.edgeSrv.Service.StaffCredentials = h.edgeSrv.StaffCredentials
	st, _ = h.do(http.MethodPost, h.edgeURL()+"/api/v1/sittings/"+sit+"/pause", map[string]string{"reason": "ok"}, map[string]string{
		"X-Staff-ID": otherInv, "X-Staff-Token": otherSecret,
	})
	if st != http.StatusForbidden {
		t.Fatalf("cross-institution status=%d want 403", st)
	}
	st, _ = h.do(http.MethodPost, h.edgeURL()+"/api/v1/sittings/"+sit+"/pause", map[string]string{"reason": "   "}, h.staffHeaders())
	if st != http.StatusBadRequest {
		t.Fatalf("blank reason status=%d want 400", st)
	}
	st, _ = h.doRaw(http.MethodPost, h.edgeURL()+"/api/v1/sittings/"+sit+"/pause", []byte(`{"reason":"ok","extra":1}`), h.staffHeaders())
	if st != http.StatusBadRequest {
		t.Fatalf("unknown field status=%d want 400", st)
	}
	if n := countRows(t, h, `SELECT COUNT(*) FROM staff_audit WHERE target = ?`, sit); n != 0 {
		t.Fatalf("audit rows=%d want 0", n)
	}
	if n := countRows(t, h, `SELECT COUNT(*) FROM sitting_transitions WHERE sitting_id = ?`, sit); n != 0 {
		t.Fatalf("transition rows=%d want 0", n)
	}
}

func TestL05ExpireAndGrantTime(t *testing.T) {
	h := newHarness(t, sebConfigKey)
	sit := uuid.NewString()
	code := "CODE-L05-EXPIRE-" + uuid.NewString()
	provisionState(t, h, sit, code, "ACTIVE")
	deadline := time.Date(2026, 1, 2, 10, 0, 0, 0, time.UTC).Format(time.RFC3339Nano)
	if _, err := h.edgeSrv.Service.DB.ExecContext(context.Background(), `UPDATE sittings SET deadline_at = ? WHERE sitting_id = ?`, deadline, sit); err != nil {
		t.Fatal(err)
	}
	fixedNow := time.Date(2026, 1, 2, 9, 0, 0, 0, time.UTC)
	h.edgeSrv.Service.Now = func() string { return fixedNow.Format(time.RFC3339Nano) }

	st, body := h.do(http.MethodPost, h.edgeURL()+"/api/v1/sittings/"+sit+"/time-grant", map[string]any{"reason": "extra time", "extend_seconds": 90}, h.staffHeaders())
	if st != http.StatusOK {
		t.Fatalf("time-grant status=%d body=%s", st, string(body))
	}
	res := decode[domain.SittingLifecycleResult](t, body)
	wantDeadline := time.Date(2026, 1, 2, 10, 1, 30, 0, time.UTC).Format(time.RFC3339Nano)
	if res.DeadlineAt == nil || *res.DeadlineAt != wantDeadline {
		t.Fatalf("deadline got=%v want=%s", res.DeadlineAt, wantDeadline)
	}
	if n := countRows(t, h, `SELECT COUNT(*) FROM time_grants WHERE sitting_id = ? AND extend_seconds = 90 AND reason='extra time'`, sit); n != 1 {
		t.Fatalf("time_grants rows=%d", n)
	}

	auto := "2026-01-02T10:05:00+02:00"
	st, body = h.do(http.MethodPost, h.edgeURL()+"/api/v1/sittings/"+sit+"/expire", map[string]any{"reason": "deadline reached", "auto_finalize_at": auto}, h.operatorHeaders())
	if st != http.StatusOK {
		t.Fatalf("expire status=%d body=%s", st, string(body))
	}
	res = decode[domain.SittingLifecycleResult](t, body)
	if res.State != "TIME_EXPIRED" {
		t.Fatalf("expire state=%s", res.State)
	}
	var stored string
	if err := h.edgeSrv.Service.DB.QueryRowContext(context.Background(), `SELECT auto_finalize_at FROM sitting_state_meta WHERE sitting_id = ?`, sit).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored != time.Date(2026, 1, 2, 8, 5, 0, 0, time.UTC).Format(time.RFC3339Nano) {
		t.Fatalf("auto_finalize_at=%s", stored)
	}

	st, body = h.do(http.MethodPost, h.edgeURL()+"/api/v1/sittings/"+sit+"/expire", map[string]any{"reason": "bad", "auto_finalize_at": "not-a-time"}, h.operatorHeaders())
	if st != http.StatusBadRequest {
		t.Fatalf("bad auto_finalize_at status=%d body=%s want 400", st, string(body))
	}
}

func TestL01SubmitGatesAndTransferTerminalGate(t *testing.T) {
	h := newHarness(t, sebConfigKey)
	ctx := context.Background()

	sitPaused := uuid.NewString()
	codePaused := "CODE-L01-PAUSED-" + uuid.NewString()
	provisionState(t, h, sitPaused, codePaused, "ACTIVE")
	c := newCandidate(t, h, sitPaused, "", filepath.Join(h.dir, "l01-paused.json"))
	c.authenticate(codePaused)
	c.typeAnswer(testQuestion(1), "answer", false)
	st, _ := h.do(http.MethodPost, h.edgeURL()+"/api/v1/sittings/"+sitPaused+"/pause", map[string]string{"reason": "pause"}, h.staffHeaders())
	if st != http.StatusOK {
		t.Fatalf("pause status=%d", st)
	}
	// Flush is not used because harness.flush logs/fails on non-200; call endpoint directly.
	batch := contracts.AnswerBatch{BatchID: uuid.NewString(), SittingID: sitPaused, Epoch: c.epoch, ClientToken: c.clientToken, Operations: []contracts.AnswerOperation{{
		SittingID: sitPaused, Epoch: c.epoch, Seq: 1, QuestionID: testQuestion(1), Value: "answer", ClientTime: contracts.UTCNow(),
	}}}
	st, body := h.do(http.MethodPost, h.edgeURL()+"/api/v1/sittings/"+sitPaused+"/answers", batch, h.sebHeaders(c.clientToken))
	if st != http.StatusConflict {
		t.Fatalf("paused answer status=%d body=%s want 409", st, string(body))
	}
	if n := countRows(t, h, `SELECT COUNT(*) FROM answer_ops WHERE sitting_id = ?`, sitPaused); n != 0 {
		t.Fatalf("answer rows=%d want 0", n)
	}

	st, body = h.do(http.MethodPost, h.edgeURL()+"/api/v1/sittings/"+sitPaused+"/submit", contracts.SubmitRequest{SubmissionID: uuid.NewString(), SittingID: sitPaused, Epoch: c.epoch, ClientToken: c.clientToken, FinalSeq: 0, ClientTime: contracts.UTCNow()}, h.sebHeaders(c.clientToken))
	if st != http.StatusConflict {
		t.Fatalf("submit paused status=%d body=%s want 409", st, string(body))
	}

	sitDeadline := uuid.NewString()
	codeDeadline := "CODE-L01-DEAD-" + uuid.NewString()
	provisionState(t, h, sitDeadline, codeDeadline, "ACTIVE")
	future := time.Now().UTC().Add(5 * time.Minute).Format(time.RFC3339Nano)
	if _, err := h.edgeSrv.Service.DB.ExecContext(ctx, `UPDATE sittings SET deadline_at = ? WHERE sitting_id = ?`, future, sitDeadline); err != nil {
		t.Fatal(err)
	}
	c2 := newCandidate(t, h, sitDeadline, "", filepath.Join(h.dir, "l01-dead.json"))
	c2.authenticate(codeDeadline)
	past := time.Now().UTC().Add(-1 * time.Minute).Format(time.RFC3339Nano)
	if _, err := h.edgeSrv.Service.DB.ExecContext(ctx, `UPDATE sittings SET deadline_at = ? WHERE sitting_id = ?`, past, sitDeadline); err != nil {
		t.Fatal(err)
	}
	st, body = h.do(http.MethodPost, h.edgeURL()+"/api/v1/sittings/"+sitDeadline+"/submit", contracts.SubmitRequest{SubmissionID: uuid.NewString(), SittingID: sitDeadline, Epoch: c2.epoch, ClientToken: c2.clientToken, FinalSeq: 0, ClientTime: contracts.UTCNow()}, h.sebHeaders(c2.clientToken))
	if st != http.StatusConflict {
		t.Fatalf("submit deadline status=%d body=%s want 409", st, string(body))
	}

	sitTerm := uuid.NewString()
	codeTerm := "CODE-L01-TERM-" + uuid.NewString()
	provisionState(t, h, sitTerm, codeTerm, "ACTIVE")
	st, _ = h.do(http.MethodPost, h.edgeURL()+"/api/v1/sittings/"+sitTerm+"/terminate", map[string]string{"reason": "end"}, h.staffHeaders())
	if st != http.StatusOK {
		t.Fatalf("terminate status=%d", st)
	}
	st, body = h.do(http.MethodPost, h.edgeURL()+"/api/v1/sittings/"+sitTerm+"/transfer", contracts.TransferRequest{TransferID: uuid.NewString(), SittingID: sitTerm, StaffID: invigilatorID, Reason: "move"}, h.staffHeaders())
	if st != http.StatusConflict {
		t.Fatalf("transfer terminal status=%d body=%s want 409", st, string(body))
	}
	if n := countRows(t, h, `SELECT COUNT(*) FROM transfers WHERE sitting_id = ?`, sitTerm); n != 0 {
		t.Fatalf("transfers=%d want 0", n)
	}
}

func TestL01TransferMutationBumpAndStrictReasonValidation(t *testing.T) {
	h := newHarness(t, sebConfigKey)
	sit := uuid.NewString()
	code := "CODE-L01-TRANSFER-" + uuid.NewString()
	provisionState(t, h, sit, code, "ACTIVE")
	c := newCandidate(t, h, sit, "", filepath.Join(h.dir, "l01-transfer.json"))
	c.authenticate(code)
	c.typeAnswer(testQuestion(1), "ok", true)
	c.flush()

	r := make([]rune, 2001)
	for i := range r {
		r[i] = 'a'
	}
	longReason := string(r)
	st, body := h.do(http.MethodPost, h.edgeURL()+"/api/v1/sittings/"+sit+"/transfer", contracts.TransferRequest{TransferID: uuid.NewString(), SittingID: sit, StaffID: invigilatorID, Reason: longReason}, h.staffHeaders())
	if st != http.StatusBadRequest {
		t.Fatalf("long reason status=%d body=%s want 400", st, string(body))
	}

	transferID := uuid.NewString()
	st, body = h.do(http.MethodPost, h.edgeURL()+"/api/v1/sittings/"+sit+"/transfer", contracts.TransferRequest{TransferID: transferID, SittingID: sit, StaffID: invigilatorID, Reason: " seat move "}, h.staffHeaders())
	if st != http.StatusOK {
		t.Fatalf("transfer status=%d body=%s", st, string(body))
	}
	// Answer insert bumps mutation_seq once; a non-replay transfer bumps it once more.
	if n := countRows(t, h, `SELECT COUNT(*) FROM sitting_health WHERE sitting_id = ? AND mutation_seq = 2`, sit); n != 1 {
		t.Fatalf("mutation bump rows=%d want 1 (seq=2)", n)
	}
	st, body = h.do(http.MethodPost, h.edgeURL()+"/api/v1/sittings/"+sit+"/transfer", contracts.TransferRequest{TransferID: transferID, SittingID: sit, StaffID: invigilatorID, Reason: " seat move "}, h.staffHeaders())
	if st != http.StatusOK {
		t.Fatalf("replay transfer status=%d body=%s", st, string(body))
	}
	if n := countRows(t, h, `SELECT COUNT(*) FROM sitting_health WHERE sitting_id = ? AND mutation_seq = 2`, sit); n != 1 {
		t.Fatalf("mutation bump after replay rows=%d want 1 (seq=2)", n)
	}
}

func TestL01ExpireRequiresReasonAndStrictJSON(t *testing.T) {
	h := newHarness(t, sebConfigKey)
	sit := uuid.NewString()
	code := "CODE-L01-STRICT-" + uuid.NewString()
	provisionState(t, h, sit, code, "ACTIVE")
	st, _ := h.do(http.MethodPost, h.edgeURL()+"/api/v1/sittings/"+sit+"/expire", map[string]any{"reason": "ok", "extra": true}, h.operatorHeaders())
	if st != http.StatusBadRequest {
		t.Fatalf("expire unknown field status=%d want 400", st)
	}
	st, _ = h.do(http.MethodPost, h.edgeURL()+"/api/v1/sittings/"+sit+"/time-grant", map[string]any{"reason": "ok", "extend_seconds": "5"}, h.staffHeaders())
	if st != http.StatusBadRequest {
		t.Fatalf("time-grant wrong type status=%d want 400", st)
	}
	st, _ = h.do(http.MethodPost, h.edgeURL()+"/api/v1/sittings/"+sit+"/time-grant", map[string]any{"reason": "ok", "extend_seconds": 0}, h.staffHeaders())
	if st != http.StatusBadRequest {
		t.Fatalf("time-grant zero status=%d want 400", st)
	}
}
