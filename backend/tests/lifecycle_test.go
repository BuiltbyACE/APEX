package tests

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"path/filepath"
	"sort"
	"strings"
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

type l02RowQuerier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func l02QueryString(t *testing.T, q l02RowQuerier, query string, args ...any) string {
	t.Helper()
	var s string
	if err := q.QueryRowContext(context.Background(), query, args...).Scan(&s); err != nil {
		t.Fatalf("query string failed (%s): %v", query, err)
	}
	return s
}

func l02StaffFinalizeURL(h *harness, sittingID string) string {
	return h.edgeURL() + "/api/v1/edge/sittings/" + sittingID + "/finalize"
}

func l02SetState(t *testing.T, h *harness, sittingID, state string) {
	t.Helper()
	if _, err := h.edgeSrv.Service.DB.ExecContext(context.Background(), `UPDATE sittings SET state = ? WHERE sitting_id = ?`, state, sittingID); err != nil {
		t.Fatalf("set sitting state %s: %v", state, err)
	}
}

func l02SetDeadline(t *testing.T, h *harness, sittingID string, deadline time.Time) {
	t.Helper()
	v := deadline.UTC().Format(time.RFC3339Nano)
	if _, err := h.edgeSrv.Service.DB.ExecContext(context.Background(), `UPDATE sittings SET deadline_at = ? WHERE sitting_id = ?`, v, sittingID); err != nil {
		t.Fatalf("set deadline: %v", err)
	}
}

func TestL02StaffFinalizeRouteReceiptAndAudit(t *testing.T) {
	h := newHarness(t, sebConfigKey)
	ctx := context.Background()
	sit := uuid.NewString()
	code := "CODE-L02-FIN-" + uuid.NewString()
	provisionState(t, h, sit, code, "ACTIVE")
	c := newCandidate(t, h, sit, "", filepath.Join(h.dir, "l02-fin.json"))
	c.authenticate(code)
	c.typeAnswer(testQuestion(1), "first", false)
	c.typeAnswer(testQuestion(2), "second", false)
	c.flush()

	// Legacy path must stay unregistered (locked security_test.go:1992-1998) and write nothing.
	st, body := h.do(http.MethodPost, h.edgeURL()+"/api/v1/sittings/"+sit+"/finalize",
		map[string]string{"reason": "legacy route"}, h.operatorHeaders())
	if st != http.StatusNotFound {
		t.Fatalf("legacy finalize route status=%d body=%s want 404", st, string(body))
	}
	if n := countRows(t, h, `SELECT COUNT(*) FROM submissions WHERE sitting_id = ?`, sit); n != 0 {
		t.Fatalf("legacy route created submissions=%d", n)
	}

	st, body = h.do(http.MethodPost, l02StaffFinalizeURL(h, sit),
		map[string]string{"reason": "  paper collected  "}, h.staffHeaders())
	if st != http.StatusOK {
		t.Fatalf("staff finalize status=%d body=%s want 200", st, string(body))
	}
	r1 := decode[contracts.Receipt](t, body)
	if r1.Revision != 1 || r1.Status != "SUBMITTED" || r1.SittingID != sit || r1.Epoch != 1 || r1.FinalSeq != 2 || r1.SubmissionID == "" {
		t.Fatalf("staff finalize receipt=%+v", r1)
	}
	if r1.SubmittedAt == "" {
		t.Fatalf("empty submitted_at on receipt")
	}
	if got := l02QueryString(t, h.edgeSrv.Service.DB, `SELECT state FROM sittings WHERE sitting_id = ?`, sit); got != "SUBMITTED" {
		t.Fatalf("sitting state=%s want SUBMITTED", got)
	}
	if n := countRows(t, h, `SELECT COUNT(*) FROM submissions WHERE sitting_id = ? AND submission_id = ? AND status = 'SUBMITTED'`, sit, r1.SubmissionID); n != 1 {
		t.Fatalf("submissions rows=%d want 1", n)
	}
	if n := countRows(t, h, `SELECT COUNT(*) FROM submission_revisions WHERE submission_id = ? AND revision = 1 AND sitting_id = ? AND epoch = 1 AND final_seq = 2 AND status = 'SUBMITTED' AND cause = 'staff_finalize' AND actor_id = ? AND reason = 'paper collected'`, r1.SubmissionID, sit, invigilatorID); n != 1 {
		t.Fatalf("submission_revisions row mismatch count=%d", n)
	}
	if n := countRows(t, h, `SELECT COUNT(*) FROM sitting_transitions WHERE sitting_id = ? AND from_state = 'ACTIVE' AND to_state = 'SUBMITTED' AND actor_type = 'staff' AND actor_id = ? AND reason = 'paper collected'`, sit, invigilatorID); n != 1 {
		t.Fatalf("sitting_transitions row mismatch count=%d", n)
	}
	if n := countRows(t, h, `SELECT COUNT(*) FROM staff_audit WHERE action = 'finalize_sitting' AND target = ? AND actor = ? AND role = 'invigilator' AND reason = 'paper collected'`, sit, invigilatorID); n != 1 {
		t.Fatalf("staff_audit finalize_sitting count=%d want 1", n)
	}
	payloadJSON := l02QueryString(t, h.edgeSrv.Service.DB, `SELECT o.payload_json FROM outbox o JOIN outbox_index oi ON oi.outbox_id = o.outbox_id WHERE o.item_type = 'receipt' AND oi.sitting_id = ?`, sit)
	var obMap map[string]any
	if err := json.Unmarshal([]byte(payloadJSON), &obMap); err != nil {
		t.Fatalf("decode outbox payload: %v", err)
	}
	revVal, ok := obMap["revision"].(float64)
	if !ok || revVal != 1 || obMap["submission_id"] != r1.SubmissionID {
		t.Fatalf("outbox receipt payload=%s want revision 1", payloadJSON)
	}
	if n := countRows(t, h, `SELECT COUNT(*) FROM outbox o JOIN outbox_index oi ON oi.outbox_id = o.outbox_id WHERE o.item_type = 'receipt' AND oi.sitting_id = ? AND o.dedup_key = ?`, sit, "receipt:"+r1.SubmissionID); n != 1 {
		t.Fatalf("receipt outbox rows=%d want 1", n)
	}
	if n := countRows(t, h, `SELECT COUNT(*) FROM events WHERE sitting_id = ?`, sit); n != 0 {
		t.Fatalf("finalize emitted events=%d want 0", n)
	}

	// Staff replay (even from operator with a different reason) returns stored receipt with zero new rows.
	st, body = h.do(http.MethodPost, l02StaffFinalizeURL(h, sit),
		map[string]string{"reason": "operator second call"}, h.operatorHeaders())
	if st != http.StatusOK {
		t.Fatalf("staff finalize replay status=%d body=%s want 200", st, string(body))
	}
	r2 := decode[contracts.Receipt](t, body)
	if r2 != r1 {
		t.Fatalf("staff finalize replay receipt=%+v want %+v", r2, r1)
	}
	if n := countRows(t, h, `SELECT COUNT(*) FROM submission_revisions WHERE submission_id = ?`, r1.SubmissionID); n != 1 {
		t.Fatalf("replay submission_revisions=%d want 1", n)
	}
	if n := countRows(t, h, `SELECT COUNT(*) FROM sitting_transitions WHERE sitting_id = ?`, sit); n != 1 {
		t.Fatalf("replay transitions=%d want 1", n)
	}
	if n := countRows(t, h, `SELECT COUNT(*) FROM staff_audit WHERE target = ?`, sit); n != 1 {
		t.Fatalf("replay staff_audit=%d want 1", n)
	}
	if n := countRows(t, h, `SELECT COUNT(*) FROM outbox o JOIN outbox_index oi ON oi.outbox_id = o.outbox_id WHERE o.item_type = 'receipt' AND oi.sitting_id = ?`, sit); n != 1 {
		t.Fatalf("replay receipt outbox=%d want 1", n)
	}

	// Domain Finalize after staff finalize also returns the existing receipt without writes.
	rd, err := h.edgeSrv.Service.Finalize(ctx, sit, "domain retry")
	if err != nil || rd != r1 {
		t.Fatalf("domain Finalize after staff receipt got (%+v, %v) want (%+v, nil)", rd, err, r1)
	}
	if n := countRows(t, h, `SELECT COUNT(*) FROM submission_revisions WHERE submission_id = ?`, r1.SubmissionID); n != 1 {
		t.Fatalf("domain retry changed submission_revisions=%d", n)
	}
}

func TestL02StaffFinalizeAuthReasonAndStateGates(t *testing.T) {
	h := newHarness(t, sebConfigKey)
	ctx := context.Background()
	sit := uuid.NewString()
	provisionState(t, h, sit, "CODE-L02-GATE-"+uuid.NewString(), "ACTIVE")
	url := l02StaffFinalizeURL(h, sit)

	longRunes := make([]rune, 2001)
	for i := range longRunes {
		longRunes[i] = 'x'
	}
	longReason := string(longRunes)

	cases := []struct {
		name    string
		raw     string
		headers map[string]string
		want    int
	}{
		{"empty reason", `{"reason":""}`, h.staffHeaders(), http.StatusBadRequest},
		{"whitespace reason", `{"reason":"   "}`, h.staffHeaders(), http.StatusBadRequest},
		{"missing reason field", `{}`, h.staffHeaders(), http.StatusBadRequest},
		{"over 2000 rune reason", `{"reason":"` + longReason + `"}`, h.staffHeaders(), http.StatusBadRequest},
		{"unknown body field", `{"reason":"ok","extra":1}`, h.staffHeaders(), http.StatusBadRequest},
		{"malformed json", `{"reason":`, h.staffHeaders(), http.StatusBadRequest},
		{"no staff headers", `{"reason":"ok"}`, nil, http.StatusForbidden},
		{"wrong staff secret", `{"reason":"ok"}`, map[string]string{"X-Staff-ID": invigilatorID, "X-Staff-Token": "wrong"}, http.StatusForbidden},
		{"mismatched staff id", `{"reason":"ok"}`, map[string]string{"X-Staff-ID": operatorID, "X-Staff-Token": invigilatorSecret}, http.StatusForbidden},
		{"device credential only", `{"reason":"ok"}`, map[string]string{"X-Device-Credential": uuid.NewString()}, http.StatusForbidden},
	}
	for _, tc := range cases {
		st, body := h.doRaw(http.MethodPost, url, []byte(tc.raw), tc.headers)
		if st != tc.want {
			t.Fatalf("%s: status=%d body=%s want %d", tc.name, st, string(body), tc.want)
		}
	}

	// Candidate device credential and candidate token cannot act as staff credentials.
	sitCand := uuid.NewString()
	codeCand := "CODE-L02-CAND-" + uuid.NewString()
	provisionState(t, h, sitCand, codeCand, "ACTIVE")
	c := newCandidate(t, h, sitCand, "", filepath.Join(h.dir, "l02-gate.json"))
	c.authenticate(codeCand)
	st, _ := h.do(http.MethodPost, url, map[string]string{"reason": "ok"}, map[string]string{"X-Staff-Token": c.clientToken})
	if st != http.StatusForbidden {
		t.Fatalf("candidate device credential as staff token status=%d want 403", st)
	}
	st, _ = h.do(http.MethodPost, url, map[string]string{"reason": "ok"}, map[string]string{"X-Staff-ID": invigilatorID, "X-Staff-Token": codeCand})
	if st != http.StatusForbidden {
		t.Fatalf("candidate sitting code as staff token status=%d want 403", st)
	}

	// Cross-institution staff rejected with 403.
	otherID := "inv-other-" + uuid.NewString()
	otherSecret := "secret-other-" + uuid.NewString()
	h.edgeSrv.StaffCredentials[otherID] = domain.StaffAccount{Secret: otherSecret, Role: domain.RoleInvigilator, InstitutionID: uuid.NewString()}
	h.edgeSrv.Service.StaffCredentials = h.edgeSrv.StaffCredentials
	st, _ = h.do(http.MethodPost, url, map[string]string{"reason": "cross tenant"}, map[string]string{"X-Staff-ID": otherID, "X-Staff-Token": otherSecret})
	if st != http.StatusForbidden {
		t.Fatalf("cross-institution finalize status=%d want 403", st)
	}

	if n := countRows(t, h, `SELECT COUNT(*) FROM submissions WHERE sitting_id = ?`, sit); n != 0 {
		t.Fatalf("failed auth/reason attempts created submissions=%d", n)
	}
	if n := countRows(t, h, `SELECT COUNT(*) FROM sitting_transitions WHERE sitting_id = ?`, sit); n != 0 {
		t.Fatalf("failed auth/reason attempts created transitions=%d", n)
	}
	if n := countRows(t, h, `SELECT COUNT(*) FROM staff_audit WHERE target = ?`, sit); n != 0 {
		t.Fatalf("failed auth/reason attempts created staff_audit=%d", n)
	}

	// Non-finalizable states return 409 with zero writes.
	for _, state := range []string{"SCHEDULED", "CHECKING", "TERMINATED", "CANCELLED"} {
		s := uuid.NewString()
		provisionState(t, h, s, "CODE-L02-ST-"+uuid.NewString(), state)
		st, body := h.do(http.MethodPost, l02StaffFinalizeURL(h, s), map[string]string{"reason": "try"}, h.staffHeaders())
		if st != http.StatusConflict {
			t.Fatalf("state %s staff finalize status=%d body=%s want 409", state, st, string(body))
		}
		if _, err := h.edgeSrv.Service.Finalize(ctx, s, "try"); err == nil {
			t.Fatalf("state %s domain Finalize unexpectedly succeeded", state)
		} else if domain.HTTPStatus(err) != http.StatusConflict {
			t.Fatalf("state %s domain Finalize status=%d want 409", state, domain.HTTPStatus(err))
		}
		if n := countRows(t, h, `SELECT COUNT(*) FROM submissions WHERE sitting_id = ?`, s); n != 0 {
			t.Fatalf("state %s created submissions=%d", state, n)
		}
		if n := countRows(t, h, `SELECT COUNT(*) FROM sitting_transitions WHERE sitting_id = ?`, s); n != 0 {
			t.Fatalf("state %s created transitions=%d", state, n)
		}
		if n := countRows(t, h, `SELECT COUNT(*) FROM staff_audit WHERE target = ?`, s); n != 0 {
			t.Fatalf("state %s created staff_audit=%d", state, n)
		}
	}

	// TIME_EXPIRED and SUSPENDED are finalizable by staff; SUSPENDED also by domain Finalize.
	sitTE := uuid.NewString()
	provisionState(t, h, sitTE, "CODE-L02-TE-"+uuid.NewString(), "TIME_EXPIRED")
	st, body := h.do(http.MethodPost, l02StaffFinalizeURL(h, sitTE), map[string]string{"reason": "close out expired"}, h.operatorHeaders())
	if st != http.StatusOK {
		t.Fatalf("TIME_EXPIRED operator finalize status=%d body=%s want 200", st, string(body))
	}
	if r := decode[contracts.Receipt](t, body); r.Status != "SUBMITTED" || r.Revision != 1 {
		t.Fatalf("TIME_EXPIRED receipt=%+v", r)
	}
	if n := countRows(t, h, `SELECT COUNT(*) FROM sitting_transitions WHERE sitting_id = ? AND from_state = 'TIME_EXPIRED' AND to_state = 'SUBMITTED'`, sitTE); n != 1 {
		t.Fatalf("TIME_EXPIRED->SUBMITTED transition count=%d want 1", n)
	}

	sitSusp := uuid.NewString()
	provisionState(t, h, sitSusp, "CODE-L02-SUSP-"+uuid.NewString(), "SUSPENDED")
	st, body = h.do(http.MethodPost, l02StaffFinalizeURL(h, sitSusp), map[string]string{"reason": "close suspended"}, h.staffHeaders())
	if st != http.StatusOK {
		t.Fatalf("SUSPENDED staff finalize status=%d body=%s want 200", st, string(body))
	}

	// Unknown sitting returns 404 for staff route and domain Finalize.
	st, _ = h.do(http.MethodPost, l02StaffFinalizeURL(h, uuid.NewString()), map[string]string{"reason": "missing"}, h.staffHeaders())
	if st != http.StatusNotFound {
		t.Fatalf("unknown sitting staff finalize status=%d want 404", st)
	}
	if _, err := h.edgeSrv.Service.Finalize(ctx, uuid.NewString(), "missing"); err == nil || domain.HTTPStatus(err) != http.StatusNotFound {
		t.Fatalf("unknown sitting domain Finalize err=%v want 404", err)
	}
}

func TestL02FinalizeInconsistentStateAndClosedSession(t *testing.T) {
	h := newHarness(t, sebConfigKey)
	ctx := context.Background()

	// SUBMITTED state with no receipt row is inconsistent: staff finalize must 409 with 0 writes.
	sitBad := uuid.NewString()
	provisionState(t, h, sitBad, "CODE-L02-BADSUB-"+uuid.NewString(), "SUBMITTED")
	_, err := h.edgeSrv.Service.FinalizeByStaff(ctx, sitBad, domain.StaffAuth{ID: invigilatorID, Secret: invigilatorSecret}, "inconsistent")
	if err == nil || domain.HTTPStatus(err) != http.StatusConflict {
		t.Fatalf("SUBMITTED-without-receipt FinalizeByStaff err=%v want 409", err)
	}
	st, body := h.do(http.MethodPost, l02StaffFinalizeURL(h, sitBad), map[string]string{"reason": "inconsistent"}, h.staffHeaders())
	if st != http.StatusConflict {
		t.Fatalf("SUBMITTED-without-receipt HTTP status=%d body=%s want 409", st, string(body))
	}
	if n := countRows(t, h, `SELECT COUNT(*) FROM submissions WHERE sitting_id = ?`, sitBad); n != 0 {
		t.Fatalf("inconsistent sitting submissions=%d want 0", n)
	}
	if n := countRows(t, h, `SELECT COUNT(*) FROM submission_revisions WHERE sitting_id = ?`, sitBad); n != 0 {
		t.Fatalf("inconsistent sitting submission_revisions=%d want 0", n)
	}
	if n := countRows(t, h, `SELECT COUNT(*) FROM staff_audit WHERE target = ?`, sitBad); n != 0 {
		t.Fatalf("inconsistent sitting staff_audit=%d want 0", n)
	}

	// Closed session rejects both FinalizeByStaff and domain Finalize when no receipt exists.
	sessClosed := uuid.NewString()
	sitClosed := uuid.NewString()
	if _, err := h.edgeSrv.Service.ProvisionSitting(ctx, sitClosed, "CODE-L02-CLS-"+uuid.NewString(), sessClosed, institution, uuid.NewString(), ""); err != nil {
		t.Fatalf("provision closed-session sitting: %v", err)
	}
	if _, err := h.edgeSrv.Service.DB.ExecContext(ctx, `INSERT INTO session_closures (exam_session_id, confirmed_hashes, closed_at) VALUES (?, '{}', ?)`, sessClosed, contracts.UTCNow()); err != nil {
		t.Fatalf("insert session closure: %v", err)
	}
	if _, err := h.edgeSrv.Service.FinalizeByStaff(ctx, sitClosed, domain.StaffAuth{ID: operatorID, Secret: operatorSecret}, "closed session"); err == nil || domain.HTTPStatus(err) != http.StatusConflict {
		t.Fatalf("closed session FinalizeByStaff err=%v want 409", err)
	} else if !strings.Contains(err.Error(), string(domain.CodeAlreadyClosed)) {
		t.Fatalf("closed session FinalizeByStaff err=%v want SESSION_CLOSED code", err)
	}
	st, body = h.do(http.MethodPost, l02StaffFinalizeURL(h, sitClosed), map[string]string{"reason": "closed session"}, h.operatorHeaders())
	if st != http.StatusConflict {
		t.Fatalf("closed session HTTP status=%d body=%s want 409", st, string(body))
	}
	if _, err := h.edgeSrv.Service.Finalize(ctx, sitClosed, "closed session"); err == nil || domain.HTTPStatus(err) != http.StatusConflict {
		t.Fatalf("closed session domain Finalize err=%v want 409", err)
	}
	if n := countRows(t, h, `SELECT COUNT(*) FROM submissions WHERE sitting_id = ?`, sitClosed); n != 0 {
		t.Fatalf("closed session created submissions=%d", n)
	}
	if n := countRows(t, h, `SELECT COUNT(*) FROM sitting_transitions WHERE sitting_id = ?`, sitClosed); n != 0 {
		t.Fatalf("closed session created transitions=%d", n)
	}
	if n := countRows(t, h, `SELECT COUNT(*) FROM staff_audit WHERE target = ?`, sitClosed); n != 0 {
		t.Fatalf("closed session created staff_audit=%d", n)
	}

	// Cross-institution auth on domain method is 403.
	if _, err := h.edgeSrv.Service.FinalizeByStaff(ctx, uuid.NewString(), domain.StaffAuth{ID: invigilatorID, Secret: "bad-secret"}, "ok"); err == nil || domain.HTTPStatus(err) != http.StatusForbidden {
		t.Fatalf("bad staff secret domain FinalizeByStaff err=%v want 403", err)
	}
}

func TestL02DomainFinalizeVerbatimReasonAndReplay(t *testing.T) {
	h := newHarness(t, sebConfigKey)
	ctx := context.Background()

	sit := uuid.NewString()
	code := "CODE-L02-DOM-" + uuid.NewString()
	provisionState(t, h, sit, code, "ACTIVE")
	c := newCandidate(t, h, sit, "", filepath.Join(h.dir, "l02-dom.json"))
	c.authenticate(code)
	c.typeAnswer(testQuestion(1), "v1", false)
	c.typeAnswer(testQuestion(2), "v2", false)
	c.flush()

	r1, err := h.edgeSrv.Service.Finalize(ctx, sit, "")
	if err != nil {
		t.Fatalf("domain Finalize blank reason: %v", err)
	}
	if r1.Revision != 1 || r1.Status != "SUBMITTED" || r1.FinalSeq != 2 || r1.Epoch != 1 {
		t.Fatalf("domain Finalize receipt=%+v", r1)
	}
	if got := l02QueryString(t, h.edgeSrv.Service.DB, `SELECT state FROM sittings WHERE sitting_id = ?`, sit); got != "SUBMITTED" {
		t.Fatalf("domain Finalize left state=%s want SUBMITTED", got)
	}
	if got := l02QueryString(t, h.edgeSrv.Service.DB, `SELECT reason FROM submission_revisions WHERE submission_id = ? AND revision = 1`, r1.SubmissionID); got != "" {
		t.Fatalf("submission_revisions.reason=%q want verbatim blank", got)
	}
	if n := countRows(t, h, `SELECT COUNT(*) FROM submission_revisions WHERE submission_id = ? AND revision = 1 AND cause = 'domain_finalize' AND actor_id = 'edge-finalize' AND reason = ''`, r1.SubmissionID); n != 1 {
		t.Fatalf("domain submission_revisions mismatch count=%d", n)
	}
	if n := countRows(t, h, `SELECT COUNT(*) FROM sitting_transitions WHERE sitting_id = ? AND from_state = 'ACTIVE' AND to_state = 'SUBMITTED' AND actor_type = 'system' AND actor_id = 'edge-finalize' AND reason = 'domain finalize'`, sit); n != 1 {
		t.Fatalf("domain fallback transition reason mismatch count=%d", n)
	}
	if n := countRows(t, h, `SELECT COUNT(*) FROM staff_audit WHERE target = ?`, sit); n != 0 {
		t.Fatalf("domain Finalize wrote staff_audit=%d want 0", n)
	}
	if n := countRows(t, h, `SELECT COUNT(*) FROM events WHERE sitting_id = ?`, sit); n != 0 {
		t.Fatalf("domain Finalize wrote events=%d want 0", n)
	}
	// One answer batch ingest bump + one commitSubmission bump = mutation_seq 2.
	if n := countRows(t, h, `SELECT COUNT(*) FROM sitting_health WHERE sitting_id = ? AND mutation_seq = 2`, sit); n != 1 {
		t.Fatalf("mutation_seq after domain Finalize != 2")
	}

	r2, err := h.edgeSrv.Service.Finalize(ctx, sit, "second call")
	if err != nil || r2 != r1 {
		t.Fatalf("domain Finalize replay got (%+v, %v) want (%+v, nil)", r2, err, r1)
	}
	if n := countRows(t, h, `SELECT COUNT(*) FROM submission_revisions WHERE submission_id = ?`, r1.SubmissionID); n != 1 {
		t.Fatalf("replay changed submission_revisions=%d", n)
	}
	if n := countRows(t, h, `SELECT COUNT(*) FROM sitting_transitions WHERE sitting_id = ?`, sit); n != 1 {
		t.Fatalf("replay changed transitions=%d", n)
	}
	if n := countRows(t, h, `SELECT COUNT(*) FROM outbox o JOIN outbox_index oi ON oi.outbox_id = o.outbox_id WHERE o.item_type = 'receipt' AND oi.sitting_id = ?`, sit); n != 1 {
		t.Fatalf("replay changed receipt outbox=%d", n)
	}
	if n := countRows(t, h, `SELECT COUNT(*) FROM sitting_health WHERE sitting_id = ? AND mutation_seq = 2`, sit); n != 1 {
		t.Fatalf("replay bumped mutation_seq")
	}

	// Non-blank reason is stored verbatim (untrimmed) in both revision and transition.
	sit2 := uuid.NewString()
	provisionState(t, h, sit2, "CODE-L02-DOM2-"+uuid.NewString(), "TIME_EXPIRED")
	r3, err := h.edgeSrv.Service.Finalize(ctx, sit2, "  verbatim domain  ")
	if err != nil {
		t.Fatalf("domain Finalize verbatim reason: %v", err)
	}
	if got := l02QueryString(t, h.edgeSrv.Service.DB, `SELECT reason FROM submission_revisions WHERE submission_id = ?`, r3.SubmissionID); got != "  verbatim domain  " {
		t.Fatalf("revision reason=%q want verbatim untrimmed", got)
	}
	if got := l02QueryString(t, h.edgeSrv.Service.DB, `SELECT reason FROM sitting_transitions WHERE sitting_id = ? AND to_state = 'SUBMITTED'`, sit2); got != "  verbatim domain  " {
		t.Fatalf("transition reason=%q want verbatim untrimmed", got)
	}

	// Whitespace-only reason uses transition fallback while revision keeps whitespace verbatim.
	sit3 := uuid.NewString()
	provisionState(t, h, sit3, "CODE-L02-DOM3-"+uuid.NewString(), "SUSPENDED")
	r4, err := h.edgeSrv.Service.Finalize(ctx, sit3, "   ")
	if err != nil {
		t.Fatalf("domain Finalize whitespace reason: %v", err)
	}
	if got := l02QueryString(t, h.edgeSrv.Service.DB, `SELECT reason FROM submission_revisions WHERE submission_id = ?`, r4.SubmissionID); got != "   " {
		t.Fatalf("whitespace revision reason=%q want verbatim spaces", got)
	}
	if got := l02QueryString(t, h.edgeSrv.Service.DB, `SELECT reason FROM sitting_transitions WHERE sitting_id = ? AND to_state = 'SUBMITTED'`, sit3); got != "domain finalize" {
		t.Fatalf("whitespace transition reason=%q want fallback", got)
	}

	// Existing receipt check precedes closed-session check in domain Finalize.
	sessClosed := uuid.NewString()
	sit4 := uuid.NewString()
	if _, err := h.edgeSrv.Service.ProvisionSitting(ctx, sit4, "CODE-L02-DOM4-"+uuid.NewString(), sessClosed, institution, uuid.NewString(), ""); err != nil {
		t.Fatal(err)
	}
	r5, err := h.edgeSrv.Service.Finalize(ctx, sit4, "before close")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.edgeSrv.Service.DB.ExecContext(ctx, `INSERT INTO session_closures (exam_session_id, confirmed_hashes, closed_at) VALUES (?, '{}', ?)`, sessClosed, contracts.UTCNow()); err != nil {
		t.Fatal(err)
	}
	r6, err := h.edgeSrv.Service.Finalize(ctx, sit4, "after close")
	if err != nil || r6 != r5 {
		t.Fatalf("Finalize existing receipt on closed session got (%+v, %v) want (%+v, nil)", r6, err, r5)
	}
}

func TestL02CandidateSubmitReceiptRevisionAndCentralParity(t *testing.T) {
	h := newHarness(t, sebConfigKey)
	ctx := context.Background()
	sit := uuid.NewString()
	code := "CODE-L02-SUB-" + uuid.NewString()
	provisionState(t, h, sit, code, "ACTIVE")
	c := newCandidate(t, h, sit, "", filepath.Join(h.dir, "l02-sub.json"))
	c.authenticate(code)
	c.typeAnswer(testQuestion(1), "ans1", false)
	c.typeAnswer(testQuestion(2), "ans2", false)
	c.flush()

	r := c.submit()
	if r.Revision != 1 || r.Status != "SUBMITTED" || r.FinalSeq != 2 || r.SittingID != sit {
		t.Fatalf("candidate submit receipt=%+v", r)
	}
	if n := countRows(t, h, `SELECT COUNT(*) FROM submission_revisions WHERE submission_id = ? AND revision = 1 AND cause = 'candidate_submit' AND actor_id = ? AND reason = 'candidate submit'`, r.SubmissionID, sit); n != 1 {
		t.Fatalf("candidate submission_revisions mismatch count=%d", n)
	}
	if n := countRows(t, h, `SELECT COUNT(*) FROM sitting_transitions WHERE sitting_id = ? AND from_state = 'ACTIVE' AND to_state = 'SUBMITTED' AND actor_type = 'candidate' AND actor_id = ? AND reason = 'candidate submit'`, sit, sit); n != 1 {
		t.Fatalf("candidate transition mismatch count=%d", n)
	}
	if n := countRows(t, h, `SELECT COUNT(*) FROM staff_audit WHERE target = ?`, sit); n != 0 {
		t.Fatalf("candidate submit wrote staff_audit=%d", n)
	}

	// Idempotent retry returns identical receipt including revision.
	rRetry := c.submit()
	if rRetry != r {
		t.Fatalf("submit retry receipt=%+v want %+v", rRetry, r)
	}
	if n := countRows(t, h, `SELECT COUNT(*) FROM submission_revisions WHERE submission_id = ?`, r.SubmissionID); n != 1 {
		t.Fatalf("submit retry submission_revisions=%d want 1", n)
	}

	drainOutbox(t, h)
	if n := scalarInt(t, ctx, h.centralStore, `SELECT COUNT(*) FROM submissions WHERE submission_id = ? AND sitting_id = ? AND final_seq = 2 AND status = 'SUBMITTED'`, r.SubmissionID, sit); n != 1 {
		t.Fatalf("central submissions row count=%d want 1", n)
	}
	if n := scalarInt(t, ctx, h.centralStore, `SELECT COUNT(*) FROM submission_revisions WHERE submission_id = ? AND revision = 1 AND cause = 'central_sync' AND actor_id = 'central-sync' AND reason = '' AND final_seq = 2`, r.SubmissionID); n != 1 {
		t.Fatalf("central submission_revisions rev 1 count=%d want 1", n)
	}
}

func TestL02ReceiptStatusReflectsPendingAnswerQuarantine(t *testing.T) {
	h := newHarness(t, sebConfigKey)
	ctx := context.Background()

	insertQ := func(sit, recordType, disposition, key string) {
		t.Helper()
		if _, err := h.edgeSrv.Service.DB.ExecContext(ctx, `INSERT INTO quarantine
			(quarantine_id, sitting_id, reason, record_type, raw_key, raw_json, quarantined_at, disposition)
			VALUES (?, ?, 'content_conflict', ?, ?, '{}', ?, ?)`,
			uuid.NewString(), sit, recordType, key, contracts.UTCNow(), disposition); err != nil {
			t.Fatalf("insert quarantine: %v", err)
		}
	}

	sitPending := uuid.NewString()
	provisionState(t, h, sitPending, "CODE-L02-QP-"+uuid.NewString(), "ACTIVE")
	insertQ(sitPending, "answer_operation", "PENDING_REVIEW", "k-pending-ans")
	insertQ(sitPending, "event_envelope", "PENDING_REVIEW", "k-pending-ev")
	rPending, err := h.edgeSrv.Service.Finalize(ctx, sitPending, "review pending")
	if err != nil {
		t.Fatal(err)
	}
	if rPending.Status != "AWAITING_REVIEW" {
		t.Fatalf("pending answer quarantine status=%s want AWAITING_REVIEW", rPending.Status)
	}
	if got := l02QueryString(t, h.edgeSrv.Service.DB, `SELECT status FROM submissions WHERE submission_id = ?`, rPending.SubmissionID); got != "AWAITING_REVIEW" {
		t.Fatalf("submissions status=%s want AWAITING_REVIEW", got)
	}
	if got := l02QueryString(t, h.edgeSrv.Service.DB, `SELECT status FROM submission_revisions WHERE submission_id = ?`, rPending.SubmissionID); got != "AWAITING_REVIEW" {
		t.Fatalf("revision status=%s want AWAITING_REVIEW", got)
	}
	if err := h.edgeSrv.Service.V.Validate("receipt", rPending); err != nil {
		t.Fatalf("AWAITING_REVIEW receipt failed schema: %v", err)
	}

	sitClean := uuid.NewString()
	provisionState(t, h, sitClean, "CODE-L02-QC-"+uuid.NewString(), "ACTIVE")
	insertQ(sitClean, "event_envelope", "PENDING_REVIEW", "k-event-only")
	insertQ(sitClean, "answer_operation", "ACCEPTED", "k-accepted-ans")
	insertQ(sitClean, "answer_operation", "REJECTED", "k-rejected-ans")
	rClean, err := h.edgeSrv.Service.FinalizeByStaff(ctx, sitClean, domain.StaffAuth{ID: invigilatorID, Secret: invigilatorSecret}, "clean review state")
	if err != nil {
		t.Fatal(err)
	}
	if rClean.Status != "SUBMITTED" {
		t.Fatalf("non-pending/non-answer quarantine status=%s want SUBMITTED", rClean.Status)
	}
}

func TestL02ProcessDueDeadlinesTransitionsMetaAndInstantCompare(t *testing.T) {
	h := newHarness(t, sebConfigKey)
	ctx := context.Background()
	fixedNow := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	currentNow := fixedNow
	h.edgeSrv.Service.Now = func() string { return currentNow.Format(time.RFC3339Nano) }
	h.edgeSrv.Service.FinalizeDelay = 0

	// Phase 1: due ACTIVE sitting with FinalizeDelay=0 transitions ACTIVE -> TIME_EXPIRED -> SUBMITTED in one tx.
	sitA := uuid.NewString()
	provisionState(t, h, sitA, "CODE-L02-DLA-"+uuid.NewString(), "ACTIVE")
	l02SetDeadline(t, h, sitA, fixedNow.Add(-time.Minute))

	rep, err := h.edgeSrv.Service.ProcessDueDeadlines(ctx)
	if err != nil {
		t.Fatalf("sweep phase 1: %v", err)
	}
	if rep.ExpiredSittingIDs == nil || rep.FinalizedSittingIDs == nil {
		t.Fatal("report slices must be non-nil")
	}
	if len(rep.ExpiredSittingIDs) != 1 || rep.ExpiredSittingIDs[0] != sitA || len(rep.FinalizedSittingIDs) != 1 || rep.FinalizedSittingIDs[0] != sitA {
		t.Fatalf("phase 1 report=%+v", rep)
	}
	if n := countRows(t, h, `SELECT COUNT(*) FROM sitting_transitions WHERE sitting_id = ?`, sitA); n != 2 {
		t.Fatalf("phase 1 sitting_transitions=%d want 2", n)
	}
	if n := countRows(t, h, `SELECT COUNT(*) FROM sitting_transitions WHERE sitting_id = ? AND from_state = 'ACTIVE' AND to_state = 'TIME_EXPIRED' AND actor_type = 'system' AND actor_id = 'deadline-sweep' AND reason = 'deadline reached'`, sitA); n != 1 {
		t.Fatalf("phase 1 ACTIVE->TIME_EXPIRED transition count=%d", n)
	}
	if n := countRows(t, h, `SELECT COUNT(*) FROM sitting_transitions WHERE sitting_id = ? AND from_state = 'TIME_EXPIRED' AND to_state = 'SUBMITTED' AND actor_type = 'system' AND actor_id = 'deadline-sweep' AND reason = 'auto finalize after deadline'`, sitA); n != 1 {
		t.Fatalf("phase 1 TIME_EXPIRED->SUBMITTED transition count=%d", n)
	}
	if got := l02QueryString(t, h.edgeSrv.Service.DB, `SELECT state FROM sittings WHERE sitting_id = ?`, sitA); got != "SUBMITTED" {
		t.Fatalf("phase 1 state=%s want SUBMITTED", got)
	}
	if n := countRows(t, h, `SELECT COUNT(*) FROM submissions WHERE sitting_id = ?`, sitA); n != 1 {
		t.Fatalf("phase 1 submissions=%d want 1", n)
	}
	if n := countRows(t, h, `SELECT COUNT(*) FROM submission_revisions sr JOIN submissions s ON s.submission_id = sr.submission_id WHERE s.sitting_id = ? AND sr.revision = 1 AND sr.cause = 'deadline_auto_finalize' AND sr.actor_id = 'deadline-sweep' AND sr.reason = 'auto finalize after deadline'`, sitA); n != 1 {
		t.Fatalf("phase 1 deadline_auto_finalize revision mismatch count=%d", n)
	}
	if n := countRows(t, h, `SELECT COUNT(*) FROM outbox o JOIN outbox_index oi ON oi.outbox_id = o.outbox_id WHERE o.item_type = 'receipt' AND oi.sitting_id = ?`, sitA); n != 1 {
		t.Fatalf("phase 1 receipt outbox=%d want 1", n)
	}
	if n := countRows(t, h, `SELECT COUNT(*) FROM staff_audit WHERE target = ?`, sitA); n != 0 {
		t.Fatalf("phase 1 staff_audit=%d want 0", n)
	}
	if n := countRows(t, h, `SELECT COUNT(*) FROM events WHERE sitting_id = ?`, sitA); n != 0 {
		t.Fatalf("phase 1 events=%d want 0", n)
	}

	// Idempotent rerun writes nothing and returns non-nil empty slices.
	rep, err = h.edgeSrv.Service.ProcessDueDeadlines(ctx)
	if err != nil {
		t.Fatalf("rerun sweep: %v", err)
	}
	if rep.ExpiredSittingIDs == nil || rep.FinalizedSittingIDs == nil || len(rep.ExpiredSittingIDs) != 0 || len(rep.FinalizedSittingIDs) != 0 {
		t.Fatalf("rerun report=%+v want non-nil empty", rep)
	}
	if n := countRows(t, h, `SELECT COUNT(*) FROM sitting_transitions WHERE sitting_id = ?`, sitA); n != 2 {
		t.Fatalf("rerun changed transitions=%d want 2", n)
	}

	// Phase 2: positive FinalizeDelay defers auto-finalize until auto_finalize_at instant.
	h.edgeSrv.Service.FinalizeDelay = 10 * time.Minute
	sitB := uuid.NewString()
	provisionState(t, h, sitB, "CODE-L02-DLB-"+uuid.NewString(), "SUSPENDED")
	l02SetDeadline(t, h, sitB, fixedNow.Add(-30*time.Second))

	rep, err = h.edgeSrv.Service.ProcessDueDeadlines(ctx)
	if err != nil {
		t.Fatalf("sweep phase 2a: %v", err)
	}
	if len(rep.ExpiredSittingIDs) != 1 || rep.ExpiredSittingIDs[0] != sitB || len(rep.FinalizedSittingIDs) != 0 {
		t.Fatalf("phase 2a report=%+v", rep)
	}
	if got := l02QueryString(t, h.edgeSrv.Service.DB, `SELECT state FROM sittings WHERE sitting_id = ?`, sitB); got != "TIME_EXPIRED" {
		t.Fatalf("phase 2a state=%s want TIME_EXPIRED", got)
	}
	wantAuto := fixedNow.Add(10 * time.Minute).UTC().Format(time.RFC3339Nano)
	if got := l02QueryString(t, h.edgeSrv.Service.DB, `SELECT auto_finalize_at FROM sitting_state_meta WHERE sitting_id = ?`, sitB); got != wantAuto {
		t.Fatalf("auto_finalize_at=%s want %s", got, wantAuto)
	}
	if n := countRows(t, h, `SELECT COUNT(*) FROM submissions WHERE sitting_id = ?`, sitB); n != 0 {
		t.Fatalf("phase 2a submissions=%d want 0", n)
	}

	currentNow = fixedNow.Add(9 * time.Minute)
	rep, err = h.edgeSrv.Service.ProcessDueDeadlines(ctx)
	if err != nil {
		t.Fatalf("sweep phase 2b: %v", err)
	}
	if len(rep.ExpiredSittingIDs) != 0 || len(rep.FinalizedSittingIDs) != 0 {
		t.Fatalf("phase 2b premature report=%+v", rep)
	}
	if n := countRows(t, h, `SELECT COUNT(*) FROM submissions WHERE sitting_id = ?`, sitB); n != 0 {
		t.Fatalf("phase 2b premature submissions=%d", n)
	}

	currentNow = fixedNow.Add(10 * time.Minute) // exact boundary now == auto_finalize_at
	rep, err = h.edgeSrv.Service.ProcessDueDeadlines(ctx)
	if err != nil {
		t.Fatalf("sweep phase 2c: %v", err)
	}
	if len(rep.ExpiredSittingIDs) != 0 || len(rep.FinalizedSittingIDs) != 1 || rep.FinalizedSittingIDs[0] != sitB {
		t.Fatalf("phase 2c report=%+v", rep)
	}
	if n := countRows(t, h, `SELECT COUNT(*) FROM sitting_transitions WHERE sitting_id = ?`, sitB); n != 2 {
		t.Fatalf("phase 2c transitions=%d want 2", n)
	}

	// Phase 3: staff /expire without auto_finalize_at stores NULL meta and never auto-finalizes.
	h.edgeSrv.Service.FinalizeDelay = 0
	sitC := uuid.NewString()
	provisionState(t, h, sitC, "CODE-L02-DLC-"+uuid.NewString(), "ACTIVE")
	l02SetDeadline(t, h, sitC, fixedNow.Add(-time.Hour))
	st, body := h.do(http.MethodPost, h.edgeURL()+"/api/v1/sittings/"+sitC+"/expire", map[string]string{"reason": "staff manual expiry"}, h.staffHeaders())
	if st != http.StatusOK {
		t.Fatalf("staff expire status=%d body=%s", st, string(body))
	}
	if n := countRows(t, h, `SELECT COUNT(*) FROM sitting_state_meta WHERE sitting_id = ? AND auto_finalize_at IS NULL`, sitC); n != 1 {
		t.Fatalf("staff expire auto_finalize_at must be NULL (count=%d)", n)
	}
	currentNow = fixedNow.Add(2 * time.Hour)
	rep, err = h.edgeSrv.Service.ProcessDueDeadlines(ctx)
	if err != nil {
		t.Fatalf("sweep phase 3: %v", err)
	}
	if len(rep.ExpiredSittingIDs) != 0 || len(rep.FinalizedSittingIDs) != 0 {
		t.Fatalf("phase 3 NULL-meta row swept: %+v", rep)
	}
	if got := l02QueryString(t, h.edgeSrv.Service.DB, `SELECT state FROM sittings WHERE sitting_id = ?`, sitC); got != "TIME_EXPIRED" {
		t.Fatalf("NULL-meta sitting state=%s want TIME_EXPIRED", got)
	}
	if n := countRows(t, h, `SELECT COUNT(*) FROM submissions WHERE sitting_id = ?`, sitC); n != 0 {
		t.Fatalf("NULL-meta sitting finalized without auto_finalize_at")
	}

	// Phase 4: non-UTC offsets compare by instant, never lexically.
	// Reference now is 2026-05-01T12:20:00Z.
	currentNow = time.Date(2026, 5, 1, 12, 20, 0, 0, time.UTC)
	sitD := uuid.NewString()
	sitE := uuid.NewString()
	provisionState(t, h, sitD, "CODE-L02-DLD-"+uuid.NewString(), "TIME_EXPIRED")
	provisionState(t, h, sitE, "CODE-L02-DLE-"+uuid.NewString(), "TIME_EXPIRED")
	// sitD due exactly at 12:20Z expressed as 14:20+02:00 (lexically greater than now string).
	dAuto := "2026-05-01T14:20:00+02:00"
	// sitE due at 12:25Z (future) expressed as 11:25-01:00 (lexically smaller than now string).
	eAuto := "2026-05-01T11:25:00-01:00"
	if _, err := h.edgeSrv.Service.DB.ExecContext(ctx, `UPDATE sitting_state_meta SET entered_at = ?, auto_finalize_at = ? WHERE sitting_id = ?`, currentNow.Format(time.RFC3339Nano), dAuto, sitD); err != nil {
		t.Fatal(err)
	}
	if _, err := h.edgeSrv.Service.DB.ExecContext(ctx, `UPDATE sitting_state_meta SET entered_at = ?, auto_finalize_at = ? WHERE sitting_id = ?`, currentNow.Format(time.RFC3339Nano), eAuto, sitE); err != nil {
		t.Fatal(err)
	}
	rep, err = h.edgeSrv.Service.ProcessDueDeadlines(ctx)
	if err != nil {
		t.Fatalf("sweep phase 4a: %v", err)
	}
	if len(rep.FinalizedSittingIDs) != 1 || rep.FinalizedSittingIDs[0] != sitD {
		t.Fatalf("phase 4a FinalizedSittingIDs=%v want [%s]", rep.FinalizedSittingIDs, sitD)
	}
	if got := l02QueryString(t, h.edgeSrv.Service.DB, `SELECT state FROM sittings WHERE sitting_id = ?`, sitE); got != "TIME_EXPIRED" {
		t.Fatalf("sitE (future instant, lexical < now) state=%s want TIME_EXPIRED", got)
	}

	currentNow = time.Date(2026, 5, 1, 12, 25, 0, 0, time.UTC)
	rep, err = h.edgeSrv.Service.ProcessDueDeadlines(ctx)
	if err != nil {
		t.Fatalf("sweep phase 4b: %v", err)
	}
	if len(rep.FinalizedSittingIDs) != 1 || rep.FinalizedSittingIDs[0] != sitE {
		t.Fatalf("phase 4b FinalizedSittingIDs=%v want [%s]", rep.FinalizedSittingIDs, sitE)
	}

	// Phase 5: closed sessions are skipped entirely while open due sittings still process.
	sessClosed := uuid.NewString()
	sitF := uuid.NewString()
	pastStr := currentNow.Add(-time.Minute).UTC().Format(time.RFC3339Nano)
	if _, err := h.edgeSrv.Service.ProvisionSitting(ctx, sitF, "CODE-L02-DLF-"+uuid.NewString(), sessClosed, institution, uuid.NewString(), pastStr); err != nil {
		t.Fatal(err)
	}
	if _, err := h.edgeSrv.Service.DB.ExecContext(ctx, `INSERT INTO session_closures (exam_session_id, confirmed_hashes, closed_at) VALUES (?, '{}', ?)`, sessClosed, currentNow.Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	sitG := uuid.NewString()
	provisionState(t, h, sitG, "CODE-L02-DLG-"+uuid.NewString(), "ACTIVE")
	l02SetDeadline(t, h, sitG, currentNow.Add(-time.Minute))
	rep, err = h.edgeSrv.Service.ProcessDueDeadlines(ctx)
	if err != nil {
		t.Fatalf("sweep phase 5: %v", err)
	}
	if !sort.StringsAreSorted(rep.ExpiredSittingIDs) || !sort.StringsAreSorted(rep.FinalizedSittingIDs) {
		t.Fatalf("report slices not sorted: %+v", rep)
	}
	if len(rep.ExpiredSittingIDs) != 1 || rep.ExpiredSittingIDs[0] != sitG || len(rep.FinalizedSittingIDs) != 1 || rep.FinalizedSittingIDs[0] != sitG {
		t.Fatalf("phase 5 report=%+v want only sitG", rep)
	}
	if got := l02QueryString(t, h.edgeSrv.Service.DB, `SELECT state FROM sittings WHERE sitting_id = ?`, sitF); got != "ACTIVE" {
		t.Fatalf("closed-session sitting state=%s want ACTIVE", got)
	}
	if n := countRows(t, h, `SELECT COUNT(*) FROM sitting_transitions WHERE sitting_id = ?`, sitF); n != 0 {
		t.Fatalf("closed-session sitting got transitions=%d", n)
	}
	if n := countRows(t, h, `SELECT COUNT(*) FROM submissions WHERE sitting_id = ?`, sitF); n != 0 {
		t.Fatalf("closed-session sitting got submissions=%d", n)
	}
}

func TestL02ProcessDueDeadlinesFailClosedMalformedTimestamps(t *testing.T) {
	h := newHarness(t, sebConfigKey)
	ctx := context.Background()

	sitNow := uuid.NewString()
	provisionState(t, h, sitNow, "CODE-L02-BADNOW-"+uuid.NewString(), "ACTIVE")
	savedNow := h.edgeSrv.Service.Now
	h.edgeSrv.Service.Now = func() string { return "not-a-timestamp" }
	if _, err := h.edgeSrv.Service.ProcessDueDeadlines(ctx); err == nil {
		t.Fatal("malformed Now must fail ProcessDueDeadlines")
	}
	h.edgeSrv.Service.Now = savedNow

	sitDL := uuid.NewString()
	provisionState(t, h, sitDL, "CODE-L02-BADDL-"+uuid.NewString(), "ACTIVE")
	if _, err := h.edgeSrv.Service.DB.ExecContext(ctx, `UPDATE sittings SET deadline_at = 'bad-deadline' WHERE sitting_id = ?`, sitDL); err != nil {
		t.Fatal(err)
	}
	if _, err := h.edgeSrv.Service.ProcessDueDeadlines(ctx); err == nil {
		t.Fatal("malformed deadline_at must fail closed")
	}
	if got := l02QueryString(t, h.edgeSrv.Service.DB, `SELECT state FROM sittings WHERE sitting_id = ?`, sitDL); got != "ACTIVE" {
		t.Fatalf("malformed deadline rollback state=%s want ACTIVE", got)
	}
	if n := countRows(t, h, `SELECT COUNT(*) FROM sitting_transitions WHERE sitting_id = ?`, sitDL); n != 0 {
		t.Fatalf("malformed deadline wrote transitions=%d", n)
	}
	if n := countRows(t, h, `SELECT COUNT(*) FROM submissions WHERE sitting_id = ?`, sitDL); n != 0 {
		t.Fatalf("malformed deadline wrote submissions=%d", n)
	}

	if _, err := h.edgeSrv.Service.DB.ExecContext(ctx, `UPDATE sittings SET deadline_at = NULL WHERE sitting_id = ?`, sitDL); err != nil {
		t.Fatal(err)
	}
	sitAuto := uuid.NewString()
	provisionState(t, h, sitAuto, "CODE-L02-BADAUTO-"+uuid.NewString(), "TIME_EXPIRED")
	if _, err := h.edgeSrv.Service.DB.ExecContext(ctx, `UPDATE sitting_state_meta SET auto_finalize_at = 'bad-auto' WHERE sitting_id = ?`, sitAuto); err != nil {
		t.Fatal(err)
	}
	if _, err := h.edgeSrv.Service.ProcessDueDeadlines(ctx); err == nil {
		t.Fatal("malformed auto_finalize_at must fail closed")
	}
	if got := l02QueryString(t, h.edgeSrv.Service.DB, `SELECT state FROM sittings WHERE sitting_id = ?`, sitAuto); got != "TIME_EXPIRED" {
		t.Fatalf("malformed auto_finalize_at rollback state=%s want TIME_EXPIRED", got)
	}
	if n := countRows(t, h, `SELECT COUNT(*) FROM submissions WHERE sitting_id = ?`, sitAuto); n != 0 {
		t.Fatalf("malformed auto_finalize_at wrote submissions=%d", n)
	}
	if n := countRows(t, h, `SELECT COUNT(*) FROM sitting_transitions WHERE sitting_id = ?`, sitAuto); n != 0 {
		t.Fatalf("malformed auto_finalize_at wrote transitions=%d", n)
	}
}

func TestL02GrantTimeBoundsAndMetaPreservation(t *testing.T) {
	h := newHarness(t, sebConfigKey)
	ctx := context.Background()
	fixedNow := time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)
	h.edgeSrv.Service.Now = func() string { return fixedNow.Format(time.RFC3339Nano) }

	sit := uuid.NewString()
	provisionState(t, h, sit, "CODE-L02-GT-"+uuid.NewString(), "ACTIVE")
	entered := fixedNow.Add(-time.Hour).UTC().Format(time.RFC3339Nano)
	autoAt := fixedNow.Add(30 * time.Minute).UTC().Format(time.RFC3339Nano)
	resMeta, err := h.edgeSrv.Service.DB.ExecContext(ctx, `UPDATE sitting_state_meta SET entered_at = ?, auto_finalize_at = ? WHERE sitting_id = ?`, entered, autoAt, sit)
	if err != nil {
		t.Fatal(err)
	}
	if n, _ := resMeta.RowsAffected(); n != 1 {
		t.Fatalf("meta update rows=%d want 1", n)
	}

	// Operator role not allowed for time grants (invigilator only).
	st, _ := h.do(http.MethodPost, h.edgeURL()+"/api/v1/sittings/"+sit+"/time-grant",
		map[string]any{"reason": "op grant", "extend_seconds": 60}, h.operatorHeaders())
	if st != http.StatusForbidden {
		t.Fatalf("operator time-grant status=%d want 403", st)
	}
	// Out-of-range extend_seconds (0 and 3601) rejected 400.
	for _, secs := range []int{0, -5, 3601} {
		st, _ = h.do(http.MethodPost, h.edgeURL()+"/api/v1/sittings/"+sit+"/time-grant",
			map[string]any{"reason": "bad bounds", "extend_seconds": secs}, h.staffHeaders())
		if st != http.StatusBadRequest {
			t.Fatalf("extend_seconds=%d status=%d want 400", secs, st)
		}
	}

	// extend_seconds=1 allowed; meta entered_at/auto_finalize_at and state untouched.
	res, err := h.edgeSrv.Service.GrantTimeByStaff(ctx, sit, domain.StaffAuth{ID: invigilatorID, Secret: invigilatorSecret}, 1, "  grant one  ")
	if err != nil {
		t.Fatalf("GrantTimeByStaff 1s: %v", err)
	}
	want1 := fixedNow.Add(time.Second).UTC().Format(time.RFC3339Nano)
	if res.DeadlineAt == nil || *res.DeadlineAt != want1 || res.FromState != "ACTIVE" || res.State != "ACTIVE" {
		t.Fatalf("grant 1s result=%+v want deadline %s", res, want1)
	}
	if got := l02QueryString(t, h.edgeSrv.Service.DB, `SELECT entered_at FROM sitting_state_meta WHERE sitting_id = ?`, sit); got != entered {
		t.Fatalf("time grant changed meta entered_at=%s want %s", got, entered)
	}
	if got := l02QueryString(t, h.edgeSrv.Service.DB, `SELECT auto_finalize_at FROM sitting_state_meta WHERE sitting_id = ?`, sit); got != autoAt {
		t.Fatalf("time grant changed meta auto_finalize_at=%s want %s", got, autoAt)
	}
	if n := countRows(t, h, `SELECT COUNT(*) FROM sitting_transitions WHERE sitting_id = ?`, sit); n != 0 {
		t.Fatalf("time grant wrote transitions=%d want 0", n)
	}
	if n := countRows(t, h, `SELECT COALESCE(SUM(mutation_seq), 0) FROM sitting_health WHERE sitting_id = ?`, sit); n != 0 {
		t.Fatalf("time grant bumped sitting_health mutation_seq (sum=%d)", n)
	}
	if n := countRows(t, h, `SELECT COUNT(*) FROM staff_audit WHERE target = ? AND action = 'grant_time' AND reason = 'grant one'`, sit); n != 1 {
		t.Fatalf("time grant audit rows=%d want 1", n)
	}
	if n := countRows(t, h, `SELECT COUNT(*) FROM time_grants WHERE sitting_id = ? AND extend_seconds = 1 AND reason = 'grant one'`, sit); n != 1 {
		t.Fatalf("time_grants row mismatch count=%d", n)
	}

	// Future deadline base: extend from existing deadline (now < deadline), then 3600 boundary.
	futureBase := fixedNow.Add(10 * time.Minute).UTC().Format(time.RFC3339Nano)
	if _, err := h.edgeSrv.Service.DB.ExecContext(ctx, `UPDATE sittings SET deadline_at = ? WHERE sitting_id = ?`, futureBase, sit); err != nil {
		t.Fatal(err)
	}
	res2, err := h.edgeSrv.Service.GrantTimeByStaff(ctx, sit, domain.StaffAuth{ID: invigilatorID, Secret: invigilatorSecret}, 3600, "max grant")
	if err != nil {
		t.Fatalf("GrantTimeByStaff 3600s: %v", err)
	}
	want3600 := fixedNow.Add(70 * time.Minute).UTC().Format(time.RFC3339Nano)
	if res2.DeadlineAt == nil || *res2.DeadlineAt != want3600 {
		t.Fatalf("grant 3600s deadline=%v want %s", res2.DeadlineAt, want3600)
	}

	// TIME_EXPIRED is not grantable; null deadline grants from now.
	sitTE := uuid.NewString()
	provisionState(t, h, sitTE, "CODE-L02-GTTE-"+uuid.NewString(), "TIME_EXPIRED")
	if _, err := h.edgeSrv.Service.GrantTimeByStaff(ctx, sitTE, domain.StaffAuth{ID: invigilatorID, Secret: invigilatorSecret}, 60, "nope"); err == nil || domain.HTTPStatus(err) != http.StatusConflict {
		t.Fatalf("time grant on TIME_EXPIRED err=%v want 409", err)
	}

	sitNull := uuid.NewString()
	provisionState(t, h, sitNull, "CODE-L02-GTNULL-"+uuid.NewString(), "SUSPENDED")
	resNull, err := h.edgeSrv.Service.GrantTimeByStaff(ctx, sitNull, domain.StaffAuth{ID: invigilatorID, Secret: invigilatorSecret}, 60, "null deadline")
	if err != nil {
		t.Fatalf("GrantTimeByStaff null deadline: %v", err)
	}
	wantNull := fixedNow.Add(time.Minute).UTC().Format(time.RFC3339Nano)
	if resNull.DeadlineAt == nil || *resNull.DeadlineAt != wantNull || resNull.FromState != "SUSPENDED" || resNull.State != "SUSPENDED" {
		t.Fatalf("null deadline grant result=%+v want deadline %s from SUSPENDED", resNull, wantNull)
	}
	if n := countRows(t, h, `SELECT COUNT(*) FROM sitting_transitions WHERE sitting_id = ?`, sitNull); n != 0 {
		t.Fatalf("null deadline grant wrote transitions=%d", n)
	}
}

func TestL02StartDeadlineWorkerLifecycle(t *testing.T) {
	// 1. interval <= 0 disables the worker: already-closed done channel, nil error,
	// and zero startup catch-up (edge.New also starts no implicit worker).
	h := newHarness(t, sebConfigKey)
	sitOff := uuid.NewString()
	provisionState(t, h, sitOff, "CODE-L02-WOFF-"+uuid.NewString(), "ACTIVE")
	l02SetDeadline(t, h, sitOff, time.Now().Add(-time.Minute))
	for _, interval := range []time.Duration{0, -time.Second} {
		done, err := h.edgeSrv.StartDeadlineWorker(context.Background(), interval)
		if err != nil || done == nil {
			t.Fatalf("disabled worker (interval=%s) got done=%v err=%v", interval, done, err)
		}
		select {
		case <-done:
		default:
			t.Fatalf("disabled worker (interval=%s) done channel not already closed on return", interval)
		}
	}
	if got := l02QueryString(t, h.edgeSrv.Service.DB, `SELECT state FROM sittings WHERE sitting_id = ?`, sitOff); got != "ACTIVE" {
		t.Fatalf("disabled worker ran catch-up: state=%s want ACTIVE", got)
	}
	if n := countRows(t, h, `SELECT COUNT(*) FROM submissions WHERE sitting_id = ?`, sitOff); n != 0 {
		t.Fatalf("disabled worker created submissions=%d want 0", n)
	}

	// 2. Startup sweep failure returns (nil, err).
	hErr := newHarness(t, sebConfigKey)
	sitBadDL := uuid.NewString()
	provisionState(t, hErr, sitBadDL, "CODE-L02-WBAD-"+uuid.NewString(), "ACTIVE")
	if _, err := hErr.edgeSrv.Service.DB.ExecContext(context.Background(), `UPDATE sittings SET deadline_at = 'bad-deadline' WHERE sitting_id = ?`, sitBadDL); err != nil {
		t.Fatal(err)
	}
	doneErr, errErr := hErr.edgeSrv.StartDeadlineWorker(context.Background(), 50*time.Millisecond)
	if errErr == nil || doneErr != nil {
		t.Fatalf("startup sweep error: got done=%v err=%v, want nil done and non-nil error", doneErr, errErr)
	}

	// 3. Positive interval: synchronous startup catch-up before return, periodic
	// ticker sweeps later rows, and cancel closes done within a bounded watchdog.
	hRun := newHarness(t, sebConfigKey)
	hRun.edgeSrv.Service.FinalizeDelay = 0
	sitStart := uuid.NewString()
	provisionState(t, hRun, sitStart, "CODE-L02-WSTART-"+uuid.NewString(), "ACTIVE")
	l02SetDeadline(t, hRun, sitStart, time.Now().Add(-time.Minute))
	if got := l02QueryString(t, hRun.edgeSrv.Service.DB, `SELECT state FROM sittings WHERE sitting_id = ?`, sitStart); got != "ACTIVE" {
		t.Fatalf("edge.New started an implicit deadline worker: sitStart state=%s", got)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done, err := hRun.edgeSrv.StartDeadlineWorker(ctx, 80*time.Millisecond)
	if err != nil || done == nil {
		t.Fatalf("StartDeadlineWorker positive interval failed: done=%v err=%v", done, err)
	}
	// Catch-up must have completed synchronously before StartDeadlineWorker returned.
	if got := l02QueryString(t, hRun.edgeSrv.Service.DB, `SELECT state FROM sittings WHERE sitting_id = ?`, sitStart); got != "SUBMITTED" {
		t.Fatalf("startup catch-up incomplete on return: sitStart state=%s want SUBMITTED", got)
	}
	if n := countRows(t, hRun, `SELECT COUNT(*) FROM submissions WHERE sitting_id = ?`, sitStart); n != 1 {
		t.Fatalf("startup catch-up submissions=%d want 1", n)
	}
	if n := countRows(t, hRun, `SELECT COUNT(*) FROM submission_revisions sr JOIN submissions s ON s.submission_id = sr.submission_id WHERE s.sitting_id = ? AND sr.revision = 1 AND sr.cause = 'deadline_auto_finalize'`, sitStart); n != 1 {
		t.Fatalf("startup catch-up revision rows=%d want 1", n)
	}
	if n := countRows(t, hRun, `SELECT COUNT(*) FROM sitting_transitions WHERE sitting_id = ?`, sitStart); n != 2 {
		t.Fatalf("startup catch-up transitions=%d want 2", n)
	}
	select {
	case <-done:
		t.Fatal("worker done channel closed while ctx still active")
	default:
	}

	// Periodic ticker path: row becomes due only after startup catch-up finished.
	sitTick := uuid.NewString()
	provisionState(t, hRun, sitTick, "CODE-L02-WTICK-"+uuid.NewString(), "ACTIVE")
	l02SetDeadline(t, hRun, sitTick, time.Now().Add(-time.Second))

	pollCtx, cancelPoll := context.WithTimeout(context.Background(), 5*time.Second)
	pollTicker := time.NewTicker(20 * time.Millisecond)
	defer pollTicker.Stop()
	defer cancelPoll()
	for {
		st := l02QueryString(t, hRun.edgeSrv.Service.DB, `SELECT state FROM sittings WHERE sitting_id = ?`, sitTick)
		if st == "SUBMITTED" {
			break
		}
		select {
		case <-pollCtx.Done():
			t.Fatalf("periodic ticker did not finalize sitTick within bound (last state=%s)", st)
		case <-pollTicker.C:
		}
	}
	if n := countRows(t, hRun, `SELECT COUNT(*) FROM submissions WHERE sitting_id = ?`, sitTick); n != 1 {
		t.Fatalf("periodic ticker submissions for sitTick=%d want 1", n)
	}
	select {
	case <-done:
		t.Fatal("worker stopped before cancel")
	default:
	}

	cancel()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("worker did not close done within 3s after cancel")
	}
}

func TestL02CentralReceiptRevisionCompatibility(t *testing.T) {
	h := newHarness(t, sebConfigKey)
	ctx := context.Background()

	if n := scalarInt(t, ctx, h.centralStore, `SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'sittings'`); n != 0 {
		t.Fatalf("central unexpectedly has sittings table (count=%d)", n)
	}

	hashA := strings.Repeat("a", 64)
	hashB := strings.Repeat("b", 64)
	const subAt = "2026-12-25T06:00:01Z"
	const subAt2 = "2026-12-25T06:00:02Z"

	baseReceipt := func(subID, sitID string) map[string]any {
		return map[string]any{
			"submission_id": subID,
			"sitting_id":    sitID,
			"epoch":         1,
			"final_seq":     10,
			"answer_hash":   hashA,
			"submitted_at":  subAt,
			"status":        "SUBMITTED",
		}
	}
	cloneMap := func(m map[string]any) map[string]any {
		c := make(map[string]any, len(m)+1)
		for k, v := range m {
			c[k] = v
		}
		return c
	}
	cInt := func(query string, args ...any) int {
		return scalarInt(t, ctx, h.centralStore, query, args...)
	}
	cStr := func(query string, args ...any) string {
		return l02QueryString(t, h.centralStore, query, args...)
	}

	applyOne := func(payload map[string]any, itemDedup string) (contracts.SyncAck, string) {
		t.Helper()
		obID := uuid.NewString()
		if itemDedup == "" {
			itemDedup = "dk-" + obID
		}
		batch := contracts.SyncBatch{
			SyncID:        uuid.NewString(),
			EdgeDeviceID:  "edge-central-l02",
			ExamSessionID: sessionID,
			SentAt:        contracts.UTCNow(),
			Items: []contracts.SyncItem{{
				OutboxID: obID, ItemType: "receipt", DedupKey: itemDedup, Payload: payload,
			}},
		}
		ack, err := h.centralSrv.Apply(ctx, batch)
		if err != nil {
			t.Fatalf("central Apply failed: %v", err)
		}
		return ack, obID
	}
	expectAccepted := func(ack contracts.SyncAck, obID, label string) {
		t.Helper()
		if len(ack.AcceptedOutboxIDs) != 1 || ack.AcceptedOutboxIDs[0] != obID || len(ack.Conflicts) != 0 {
			t.Fatalf("%s: expected clean accept for %s, got accepted=%v conflicts=%+v", label, obID, ack.AcceptedOutboxIDs, ack.Conflicts)
		}
	}
	expectConflict := func(ack contracts.SyncAck, obID, wantReason, wantDedup, label string) {
		t.Helper()
		if len(ack.AcceptedOutboxIDs) != 0 || len(ack.Conflicts) != 1 {
			t.Fatalf("%s: expected 1 conflict 0 accepted, got accepted=%v conflicts=%+v", label, ack.AcceptedOutboxIDs, ack.Conflicts)
		}
		c := ack.Conflicts[0]
		if c.OutboxID != obID || c.Reason != wantReason || (wantDedup != "" && c.DedupKey != wantDedup) {
			t.Fatalf("%s: conflict=%+v want outbox=%s reason=%s dedup=%s", label, c, obID, wantReason, wantDedup)
		}
	}

	sub1 := uuid.NewString()
	sit1 := uuid.NewString()
	p1 := baseReceipt(sub1, sit1)

	// 1. Omitted revision -> effective revision 1, dedup key receipt:<sub>, central_sync history row.
	ack, ob := applyOne(cloneMap(p1), "")
	expectAccepted(ack, ob, "initial omitted revision")
	if n := cInt(`SELECT COUNT(*) FROM submissions WHERE submission_id = ? AND sitting_id = ? AND epoch = 1 AND final_seq = 10 AND answer_hash = ? AND status = 'SUBMITTED' AND submitted_at = ?`, sub1, sit1, hashA, subAt); n != 1 {
		t.Fatalf("central submissions initial row mismatch count=%d", n)
	}
	if n := cInt(`SELECT COUNT(*) FROM submission_revisions WHERE submission_id = ? AND revision = 1 AND final_seq = 10 AND cause = 'central_sync' AND actor_id = 'central-sync' AND reason = ''`, sub1); n != 1 {
		t.Fatalf("central initial submission_revisions rev 1 row mismatch count=%d", n)
	}
	if n := cInt(`SELECT COUNT(*) FROM sync_dedup WHERE item_type = 'receipt' AND dedup_key = ?`, "receipt:"+sub1); n != 1 {
		t.Fatalf("rev 1 sync_dedup key receipt:<sub> count=%d want 1", n)
	}

	// 2. Explicit revision 1 identical tuple -> idempotent accept with 0 extra revision rows.
	p1Explicit := cloneMap(p1)
	p1Explicit["revision"] = 1
	ack, ob = applyOne(p1Explicit, "")
	expectAccepted(ack, ob, "explicit rev 1 identical replay")
	if n := cInt(`SELECT COUNT(*) FROM submission_revisions WHERE submission_id = ?`, sub1); n != 1 {
		t.Fatalf("explicit rev 1 replay added revision rows: count=%d", n)
	}

	// 3. Same revision number with different mutable tuple -> content_conflict.
	p1Diff := cloneMap(p1)
	p1Diff["final_seq"] = 99
	p1Diff["revision"] = 1
	ack, ob = applyOne(p1Diff, "")
	expectConflict(ack, ob, "content_conflict", "receipt:"+sub1, "same rev 1 different tuple")
	if got := cInt(`SELECT final_seq FROM submissions WHERE submission_id = ?`, sub1); got != 10 {
		t.Fatalf("same-rev conflict mutated submissions.final_seq=%d want 10", got)
	}
	if n := cInt(`SELECT COUNT(*) FROM submission_revisions WHERE submission_id = ?`, sub1); n != 1 {
		t.Fatalf("same-rev conflict added submission_revisions rows=%d want 1", n)
	}
	if n := cInt(`SELECT COUNT(*) FROM quarantine WHERE sitting_id = ? AND record_type = 'submission' AND reason = 'content_conflict'`, sit1); n != 1 {
		t.Fatalf("same-rev conflict central quarantine rows=%d want 1", n)
	}

	// 4. Identity mismatches (submission_id, epoch, submitted_at) never update and always conflict,
	// even on higher revision numbers. Mutable fields are not identity.
	pEpoch := cloneMap(p1)
	pEpoch["revision"] = 2
	pEpoch["epoch"] = 2
	pEpoch["final_seq"] = 11
	ack, ob = applyOne(pEpoch, "")
	expectConflict(ack, ob, "content_conflict", "receipt:"+sub1+":2", "higher rev epoch mismatch")

	pTime := cloneMap(p1)
	pTime["revision"] = 2
	pTime["submitted_at"] = subAt2
	ack, ob = applyOne(pTime, "")
	expectConflict(ack, ob, "content_conflict", "receipt:"+sub1+":2", "higher rev submitted_at mismatch")

	subCollisionSameSit := uuid.NewString()
	pSubID := cloneMap(p1)
	pSubID["revision"] = 2
	pSubID["submission_id"] = subCollisionSameSit
	pSubID["final_seq"] = 11
	ack, ob = applyOne(pSubID, "")
	expectConflict(ack, ob, "content_conflict", "receipt:"+subCollisionSameSit+":2", "same sitting different submission_id")
	if n := cInt(`SELECT COUNT(*) FROM submissions WHERE submission_id = ?`, subCollisionSameSit); n != 0 {
		t.Fatalf("identity mismatch inserted colliding submission_id rows=%d", n)
	}
	if got := cInt(`SELECT final_seq FROM submissions WHERE sitting_id = ?`, sit1); got != 10 {
		t.Fatalf("identity mismatch changed submissions.final_seq=%d want 10", got)
	}

	// 5. Higher revision updates mutable tuple (final_seq, answer_hash, status), preserves identity,
	// appends immutable revision history row and uses receipt:<sub>:<rev> dedup key.
	p2 := cloneMap(p1)
	p2["revision"] = 2
	p2["final_seq"] = 12
	p2["answer_hash"] = hashB
	p2["status"] = "AWAITING_REVIEW"
	ack, ob = applyOne(p2, "")
	expectAccepted(ack, ob, "rev 2 update")
	if n := cInt(`SELECT COUNT(*) FROM submissions WHERE sitting_id = ? AND submission_id = ? AND epoch = 1 AND final_seq = 12 AND answer_hash = ? AND status = 'AWAITING_REVIEW' AND submitted_at = ?`, sit1, sub1, hashB, subAt); n != 1 {
		t.Fatalf("rev 2 submissions mutable update/identity preserve mismatch count=%d", n)
	}
	if n := cInt(`SELECT COUNT(*) FROM submission_revisions WHERE submission_id = ?`, sub1); n != 2 {
		t.Fatalf("rev 2 submission_revisions total count=%d want 2", n)
	}
	if n := cInt(`SELECT COUNT(*) FROM submission_revisions WHERE submission_id = ? AND revision = 1 AND final_seq = 10 AND status = 'SUBMITTED' AND answer_hash = ?`, sub1, hashA); n != 1 {
		t.Fatalf("rev 1 history row was altered count=%d", n)
	}
	if n := cInt(`SELECT COUNT(*) FROM submission_revisions WHERE submission_id = ? AND revision = 2 AND final_seq = 12 AND status = 'AWAITING_REVIEW' AND answer_hash = ? AND cause = 'central_sync' AND actor_id = 'central-sync' AND reason = ''`, sub1, hashB); n != 1 {
		t.Fatalf("rev 2 history row mismatch count=%d", n)
	}
	if n := cInt(`SELECT COUNT(*) FROM sync_dedup WHERE item_type = 'receipt' AND dedup_key = ?`, "receipt:"+sub1+":2"); n != 1 {
		t.Fatalf("rev 2 sync_dedup key receipt:<sub>:2 count=%d want 1", n)
	}

	// Higher-rev idempotent replay with identical tuple -> accepted, no new row.
	ack, ob = applyOne(cloneMap(p2), "")
	expectAccepted(ack, ob, "rev 2 identical replay")
	if n := cInt(`SELECT COUNT(*) FROM submission_revisions WHERE submission_id = ?`, sub1); n != 2 {
		t.Fatalf("rev 2 replay added revision rows=%d want 2", n)
	}

	// 6. Stale lower revision -> accepted no-op (outbox acked, zero state/history/quarantine writes),
	// even when its tuple differs from current stored state.
	qBefore := cInt(`SELECT COUNT(*) FROM quarantine WHERE sitting_id = ?`, sit1)
	pStale := cloneMap(p1)
	pStale["final_seq"] = 5 // differs from both rev 1 (10) and current (12)
	ack, ob = applyOne(pStale, "")
	expectAccepted(ack, ob, "stale rev 1 no-op")
	if got := cInt(`SELECT final_seq FROM submissions WHERE submission_id = ?`, sub1); got != 12 {
		t.Fatalf("stale revision regressed submissions.final_seq=%d want 12", got)
	}
	if got := cStr(`SELECT status FROM submissions WHERE submission_id = ?`, sub1); got != "AWAITING_REVIEW" {
		t.Fatalf("stale revision regressed submissions.status=%s", got)
	}
	if got := cStr(`SELECT answer_hash FROM submissions WHERE submission_id = ?`, sub1); got != hashB {
		t.Fatalf("stale revision changed submissions.answer_hash=%s", got)
	}
	if n := cInt(`SELECT COUNT(*) FROM submission_revisions WHERE submission_id = ?`, sub1); n != 2 {
		t.Fatalf("stale revision inserted submission_revisions count=%d want 2", n)
	}
	if qAfter := cInt(`SELECT COUNT(*) FROM quarantine WHERE sitting_id = ?`, sit1); qAfter != qBefore {
		t.Fatalf("stale accepted no-op wrote quarantine rows: before=%d after=%d", qBefore, qAfter)
	}

	// 7. Skip-ahead higher revision is allowed and writes only that exact revision number.
	p5 := cloneMap(p1)
	p5["revision"] = 5
	p5["final_seq"] = 20
	p5["answer_hash"] = hashA
	p5["status"] = "SUBMITTED"
	ack, ob = applyOne(p5, "")
	expectAccepted(ack, ob, "rev 5 skip-ahead")
	if got := cInt(`SELECT final_seq FROM submissions WHERE submission_id = ?`, sub1); got != 20 {
		t.Fatalf("rev 5 skip-ahead final_seq=%d want 20", got)
	}
	if n := cInt(`SELECT COUNT(*) FROM submission_revisions WHERE submission_id = ?`, sub1); n != 3 {
		t.Fatalf("after rev 5 skip-ahead revision rows=%d want 3", n)
	}
	if n := cInt(`SELECT COUNT(*) FROM submission_revisions WHERE submission_id = ? AND revision IN (3, 4)`, sub1); n != 0 {
		t.Fatalf("skip-ahead backfilled intermediate revisions count=%d", n)
	}
	p3 := cloneMap(p1)
	p3["revision"] = 3
	p3["final_seq"] = 15
	ack, ob = applyOne(p3, "")
	expectAccepted(ack, ob, "stale rev 3 after skip-ahead")
	if got := cInt(`SELECT final_seq FROM submissions WHERE submission_id = ?`, sub1); got != 20 {
		t.Fatalf("rev 3 regressed skip-ahead state final_seq=%d want 20", got)
	}
	if n := cInt(`SELECT COUNT(*) FROM submission_revisions WHERE submission_id = ?`, sub1); n != 3 {
		t.Fatalf("stale rev 3 inserted history row count=%d want 3", n)
	}

	// 8. submission_id collision on a different sitting (no row for r.SittingID) -> content_conflict.
	sit2 := uuid.NewString()
	pColl := baseReceipt(sub1, sit2)
	ack, ob = applyOne(pColl, "")
	expectConflict(ack, ob, "content_conflict", "receipt:"+sub1, "submission_id collision on other sitting")
	if n := cInt(`SELECT COUNT(*) FROM submissions WHERE sitting_id = ?`, sit2); n != 0 {
		t.Fatalf("collision inserted submissions row for sit2 count=%d", n)
	}
	if n := cInt(`SELECT COUNT(*) FROM submissions WHERE submission_id = ?`, sub1); n != 1 {
		t.Fatalf("collision duplicated submission_id count=%d want 1", n)
	}
	if n := cInt(`SELECT COUNT(*) FROM submission_revisions WHERE submission_id = ?`, sub1); n != 3 {
		t.Fatalf("collision inserted submission_revisions count=%d want 3", n)
	}
	if n := cInt(`SELECT COUNT(*) FROM quarantine WHERE sitting_id = ? AND record_type = 'submission' AND reason = 'content_conflict'`, sit2); n != 1 {
		t.Fatalf("collision central quarantine row count=%d want 1", n)
	}

	// 9. Invalid explicit revisions rejected by schema as invalid_payload (including explicit null),
	// never written to submissions/submission_revisions, isolated into quarantine. Omitted revision stays valid.
	badVals := []struct {
		label string
		val   any
	}{
		{"zero", 0},
		{"negative", -1},
		{"fractional", 1.5},
		{"string", "1"},
		{"null", nil},
	}
	for _, bv := range badVals {
		subB := uuid.NewString()
		sitB := uuid.NewString()
		pB := baseReceipt(subB, sitB)
		pB["revision"] = bv.val
		dk := "item-dk-" + uuid.NewString()
		ack, ob = applyOne(pB, dk)
		expectConflict(ack, ob, "invalid_payload", dk, "invalid revision "+bv.label)
		if n := cInt(`SELECT COUNT(*) FROM submissions WHERE sitting_id = ? OR submission_id = ?`, sitB, subB); n != 0 {
			t.Fatalf("invalid revision %s inserted submissions rows=%d", bv.label, n)
		}
		if n := cInt(`SELECT COUNT(*) FROM submission_revisions WHERE submission_id = ?`, subB); n != 0 {
			t.Fatalf("invalid revision %s inserted submission_revisions rows=%d", bv.label, n)
		}
		if n := cInt(`SELECT COUNT(*) FROM quarantine WHERE sitting_id = ? AND reason = 'invalid_payload' AND record_type = 'submission'`, sitB); n != 1 {
			t.Fatalf("invalid revision %s quarantine count=%d want 1", bv.label, n)
		}
	}
	// Invalid revision targeting an already-stored sitting also fails before any lookup/mutation.
	for _, badRev := range []any{0, nil} {
		pBadExisting := cloneMap(p1)
		pBadExisting["revision"] = badRev
		pBadExisting["final_seq"] = 777
		ack, ob = applyOne(pBadExisting, "")
		expectConflict(ack, ob, "invalid_payload", "", "invalid revision on existing sitting")
	}
	if got := cInt(`SELECT final_seq FROM submissions WHERE submission_id = ?`, sub1); got != 20 {
		t.Fatalf("invalid revision mutated existing submissions.final_seq=%d want 20", got)
	}
	if n := cInt(`SELECT COUNT(*) FROM submission_revisions WHERE submission_id = ?`, sub1); n != 3 {
		t.Fatalf("invalid revision on existing sitting added history rows=%d want 3", n)
	}

	// 10. Mixed multi-item batch: SyncAck reports per-outbox_id 1:1 across accepted and conflicts,
	// and valid items in the same batch commit despite sibling conflicts.
	subM1, sitM1 := uuid.NewString(), uuid.NewString()
	obA, obB, obC, obD := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	pA := baseReceipt(subM1, sitM1) // omitted revision -> rev 1
	pB2 := cloneMap(p1)
	pB2["revision"] = 6
	pB2["final_seq"] = 25
	pC := cloneMap(p1)
	pC["revision"] = 6
	pC["final_seq"] = 999 // same rev 6 as pB2 but different tuple -> content_conflict after pB2 applies
	pD := cloneMap(p1)
	pD["revision"] = 0
	batch := contracts.SyncBatch{
		SyncID:        uuid.NewString(),
		EdgeDeviceID:  "edge-central-l02",
		ExamSessionID: sessionID,
		SentAt:        contracts.UTCNow(),
		Items: []contracts.SyncItem{
			{OutboxID: obA, ItemType: "receipt", DedupKey: "m-a", Payload: pA},
			{OutboxID: obB, ItemType: "receipt", DedupKey: "m-b", Payload: pB2},
			{OutboxID: obC, ItemType: "receipt", DedupKey: "m-c", Payload: pC},
			{OutboxID: obD, ItemType: "receipt", DedupKey: "m-d", Payload: pD},
		},
	}
	mAck, err := h.centralSrv.Apply(ctx, batch)
	if err != nil {
		t.Fatalf("mixed batch Apply error: %v", err)
	}
	if len(mAck.AcceptedOutboxIDs) != 2 || len(mAck.Conflicts) != 2 {
		t.Fatalf("mixed batch ack counts accepted=%d conflicts=%d want 2/2 (%+v)", len(mAck.AcceptedOutboxIDs), len(mAck.Conflicts), mAck)
	}
	seen := map[string]int{}
	for _, id := range mAck.AcceptedOutboxIDs {
		seen[id]++
	}
	for _, c := range mAck.Conflicts {
		seen[c.OutboxID]++
	}
	for _, id := range []string{obA, obB, obC, obD} {
		if seen[id] != 1 {
			t.Fatalf("mixed batch outbox_id %s accounted %d times want exactly 1", id, seen[id])
		}
	}
	for _, c := range mAck.Conflicts {
		switch c.OutboxID {
		case obC:
			if c.Reason != "content_conflict" {
				t.Fatalf("obC conflict reason=%s want content_conflict", c.Reason)
			}
		case obD:
			if c.Reason != "invalid_payload" {
				t.Fatalf("obD conflict reason=%s want invalid_payload", c.Reason)
			}
		default:
			t.Fatalf("unexpected conflict outbox_id=%s", c.OutboxID)
		}
	}
	if n := cInt(`SELECT COUNT(*) FROM submissions WHERE submission_id = ? AND final_seq = 10`, subM1); n != 1 {
		t.Fatalf("sibling conflict rolled back accepted item A count=%d", n)
	}
	if got := cInt(`SELECT final_seq FROM submissions WHERE submission_id = ?`, sub1); got != 25 {
		t.Fatalf("sibling conflict rolled back accepted item B final_seq=%d want 25", got)
	}
	if n := cInt(`SELECT COUNT(*) FROM submission_revisions WHERE submission_id = ? AND revision = 6 AND final_seq = 25`, sub1); n != 1 {
		t.Fatalf("item B rev 6 history row missing count=%d", n)
	}
	if got := cStr(`SELECT submitted_at FROM submissions WHERE submission_id = ?`, sub1); got != subAt {
		t.Fatalf("central revisions changed immutable submitted_at=%s want %s", got, subAt)
	}
}
