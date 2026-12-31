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

type l04QMeta struct {
	Sit     string
	Session string
	Disp    string
	Reason  string
	RType   string
}

type l04Snapshot struct {
	Decisions   int
	Audit       int
	Outbox      int
	OutboxIndex int
	Revisions   int
	Quarantine  int
	AnswerOps   int
	Mutation    int
}

func l04StaffHeaders(id, secret string) map[string]string {
	return map[string]string{"X-Staff-ID": id, "X-Staff-Token": secret}
}

func l04QueueURL(h *harness, rawQuery string) string {
	u := h.edgeURL() + "/api/v1/review/queue"
	if rawQuery != "" {
		u += "?" + rawQuery
	}
	return u
}

func l04DetailURL(h *harness, qid string) string {
	return h.edgeURL() + "/api/v1/quarantine/" + qid
}

func l04DecisionURL(h *harness, qid string) string {
	return h.edgeURL() + "/api/v1/quarantine/" + qid + "/decision"
}

func l04JSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal json: %v", err)
	}
	return string(b)
}

func l04PayloadMap(t *testing.T, v any) map[string]any {
	t.Helper()
	m := map[string]any{}
	if err := json.Unmarshal([]byte(l04JSON(t, v)), &m); err != nil {
		t.Fatalf("unmarshal payload map: %v", err)
	}
	return m
}

func l04InsertQuarantine(t *testing.T, h *harness, sit, reason, recordType, disposition string, raw map[string]any, quarantinedAt string) string {
	t.Helper()
	qid := uuid.NewString()
	rec := contracts.QuarantineRecord{
		QuarantineID:  qid,
		SittingID:     sit,
		Reason:        reason,
		RecordType:    recordType,
		RawPayload:    raw,
		QuarantinedAt: quarantinedAt,
		Disposition:   disposition,
	}
	rawKey := l04JSON(t, raw)
	rawJSON := l04JSON(t, rec)
	if _, err := h.edgeSrv.Service.DB.ExecContext(context.Background(), `INSERT INTO quarantine
		(quarantine_id, sitting_id, reason, record_type, raw_key, raw_json, quarantined_at, disposition)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		qid, sit, reason, recordType, rawKey, rawJSON, quarantinedAt, disposition); err != nil {
		t.Fatalf("insert l04 quarantine: %v", err)
	}
	return qid
}

func l04AnswerRaw(sit string, epoch, seq int, val string) map[string]any {
	return map[string]any{
		"sitting_id":  sit,
		"epoch":       epoch,
		"seq":         seq,
		"question_id": testQuestion(int(seq)),
		"value":       val,
		"client_time": contracts.UTCNow(),
	}
}

func l04MutationSeq(t *testing.T, h *harness, sit string) int {
	t.Helper()
	return scalarInt(t, context.Background(), h.edgeSrv.Service.DB,
		`SELECT COALESCE((SELECT mutation_seq FROM sitting_health WHERE sitting_id = ?), 0)`, sit)
}

func l04TakeSnapshot(t *testing.T, h *harness, sit string) l04Snapshot {
	t.Helper()
	ctx := context.Background()
	db := h.edgeSrv.Service.DB
	return l04Snapshot{
		Decisions:   scalarInt(t, ctx, db, `SELECT COUNT(*) FROM review_decisions`),
		Audit:       scalarInt(t, ctx, db, `SELECT COUNT(*) FROM staff_audit`),
		Outbox:      scalarInt(t, ctx, db, `SELECT COUNT(*) FROM outbox`),
		OutboxIndex: scalarInt(t, ctx, db, `SELECT COUNT(*) FROM outbox_index`),
		Revisions:   scalarInt(t, ctx, db, `SELECT COUNT(*) FROM submission_revisions`),
		Quarantine:  scalarInt(t, ctx, db, `SELECT COUNT(*) FROM quarantine`),
		AnswerOps:   scalarInt(t, ctx, db, `SELECT COUNT(*) FROM answer_ops WHERE sitting_id = ?`, sit),
		Mutation:    l04MutationSeq(t, h, sit),
	}
}

func l04QuarantineRowState(t *testing.T, h *harness, qid string) string {
	t.Helper()
	return l02QueryString(t, h.edgeSrv.Service.DB,
		`SELECT disposition || '|' || raw_key || '|' || quarantined_at || '|' || raw_json FROM quarantine WHERE quarantine_id = ?`, qid)
}

func l04PendingBySeq(t *testing.T, h *harness, sit string) map[int64]string {
	t.Helper()
	rows, err := h.edgeSrv.Service.DB.QueryContext(context.Background(),
		`SELECT raw_json FROM quarantine WHERE sitting_id = ? AND disposition = 'PENDING_REVIEW' AND record_type = 'answer_operation'`, sit)
	if err != nil {
		t.Fatalf("query pending quarantine: %v", err)
	}
	defer rows.Close()
	out := map[int64]string{}
	for rows.Next() {
		var rawJSON string
		if err := rows.Scan(&rawJSON); err != nil {
			t.Fatalf("scan raw_json: %v", err)
		}
		var rec contracts.QuarantineRecord
		if err := json.Unmarshal([]byte(rawJSON), &rec); err != nil {
			t.Fatalf("unmarshal quarantine raw_json: %v", err)
		}
		var seq int64
		switch v := rec.RawPayload["seq"].(type) {
		case float64:
			seq = int64(v)
		case int64:
			seq = v
		default:
			t.Fatalf("quarantine %s raw payload missing numeric seq", rec.QuarantineID)
		}
		out[seq] = rec.QuarantineID
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("pending quarantine rows: %v", err)
	}
	return out
}

func l04DecideOK(t *testing.T, h *harness, qid string, in domain.ReviewDecisionInput, hdr map[string]string) domain.ReviewDecisionResult {
	t.Helper()
	st, body := h.do(http.MethodPost, l04DecisionURL(h, qid), in, hdr)
	if st != http.StatusOK {
		t.Fatalf("decision status=%d want 200 body=%s", st, string(body))
	}
	return decode[domain.ReviewDecisionResult](t, body)
}

func l04DecideErr(t *testing.T, h *harness, qid string, in domain.ReviewDecisionInput, hdr map[string]string, wantStatus int, wantCode string) string {
	t.Helper()
	st, body := h.do(http.MethodPost, l04DecisionURL(h, qid), in, hdr)
	if st != wantStatus {
		t.Fatalf("decision status=%d want %d body=%s", st, wantStatus, string(body))
	}
	var e domain.Error
	if err := json.Unmarshal(body, &e); err != nil {
		t.Fatalf("decode error body %s: %v", string(body), err)
	}
	if wantCode != "" && string(e.Code) != wantCode {
		t.Fatalf("decision error code=%s want %s body=%s", string(e.Code), wantCode, string(body))
	}
	return e.Message
}

func l04CanonicalHash(t *testing.T, sit string, ops []contracts.AnswerOperation) string {
	t.Helper()
	h, _, err := contracts.CanonicalAnswerHash(sit, ops)
	if err != nil {
		t.Fatalf("CanonicalAnswerHash: %v", err)
	}
	return h
}

func l04CentralQuarantineBatch(t *testing.T, q contracts.QuarantineRecord, obID string) contracts.SyncBatch {
	t.Helper()
	return contracts.SyncBatch{
		SyncID:        uuid.NewString(),
		EdgeDeviceID:  "edge-l04-central",
		ExamSessionID: sessionID,
		SentAt:        contracts.UTCNow(),
		Items: []contracts.SyncItem{{
			OutboxID: obID,
			ItemType: "quarantine_record",
			DedupKey: "quarantine:" + q.QuarantineID,
			Payload:  l04PayloadMap(t, q),
		}},
	}
}

func l04CentralApply(t *testing.T, h *harness, batch contracts.SyncBatch) contracts.SyncAck {
	t.Helper()
	ack, err := h.centralSrv.Apply(context.Background(), batch)
	if err != nil {
		t.Fatalf("central Apply: %v", err)
	}
	return ack
}

func l04AssertItemAccepted(t *testing.T, ack contracts.SyncAck, obID string) {
	t.Helper()
	if len(ack.AcceptedOutboxIDs) != 1 || ack.AcceptedOutboxIDs[0] != obID || len(ack.Conflicts) != 0 {
		t.Fatalf("want item %s accepted with 0 conflicts, got accepted=%v conflicts=%+v", obID, ack.AcceptedOutboxIDs, ack.Conflicts)
	}
}

func l04AssertItemConflict(t *testing.T, ack contracts.SyncAck, obID, reason, wantDedup string) {
	t.Helper()
	if len(ack.AcceptedOutboxIDs) != 0 || len(ack.Conflicts) != 1 {
		t.Fatalf("want single conflict, got accepted=%v conflicts=%+v", ack.AcceptedOutboxIDs, ack.Conflicts)
	}
	c := ack.Conflicts[0]
	if c.OutboxID != obID || c.Reason != reason || c.DedupKey != wantDedup {
		t.Fatalf("conflict=%+v want outbox=%s reason=%s dedup=%s", c, obID, reason, wantDedup)
	}
}

func l04CentralAnswerItem(t *testing.T, op contracts.AnswerOperation) contracts.SyncItem {
	t.Helper()
	return contracts.SyncItem{
		OutboxID: uuid.NewString(),
		ItemType: "answer_operation",
		DedupKey: op.SittingID + "/answer/" + op.QuestionID,
		Payload:  l04PayloadMap(t, op),
	}
}

func l04CentralReceiptItem(subID, sitID, status, hash string, finalSeq int) contracts.SyncItem {
	return contracts.SyncItem{
		OutboxID: uuid.NewString(),
		ItemType: "receipt",
		DedupKey: "receipt:" + subID,
		Payload: map[string]any{
			"submission_id": subID,
			"sitting_id":    sitID,
			"epoch":         1,
			"final_seq":     finalSeq,
			"answer_hash":   hash,
			"submitted_at":  "2026-12-30T03:00:00Z",
			"status":        status,
			"revision":      1,
		},
	}
}

func l04DrainEdge(t *testing.T, h *harness) {
	t.Helper()
	ctx := context.Background()
	for i := 0; i < 60; i++ {
		pending := scalarInt(t, ctx, h.edgeSrv.Service.DB, `SELECT COUNT(*) FROM outbox WHERE delivered_at IS NULL`)
		if pending == 0 {
			return
		}
		n, err := h.edgeSrv.Sender.SendOnce(ctx)
		if err != nil {
			t.Fatalf("SendOnce drain error: %v", err)
		}
		if n == 0 {
			t.Fatalf("SendOnce sent 0 with %d pending outbox rows", pending)
		}
	}
	if pending := scalarInt(t, ctx, h.edgeSrv.Service.DB, `SELECT COUNT(*) FROM outbox WHERE delivered_at IS NULL`); pending != 0 {
		t.Fatalf("outbox still has %d pending rows after bounded drain", pending)
	}
}

func TestL04ReviewQueueFiltersAuthAndTenantScope(t *testing.T) {
	h := newHarness(t, sebConfigKey)
	ctx := context.Background()

	otherInst := uuid.NewString()
	otherStaffID, otherStaffSecret := "invigilator-other", "other-staff-secret"
	viewerID, viewerSecret := "viewer-1", "viewer-secret"
	extraStaff := map[string]domain.StaffAccount{
		otherStaffID: {Secret: otherStaffSecret, Role: domain.RoleInvigilator, InstitutionID: otherInst},
		viewerID:     {Secret: viewerSecret, Role: "viewer", InstitutionID: institution},
	}
	for id, acct := range extraStaff {
		h.edgeSrv.StaffCredentials[id] = acct
		h.edgeSrv.Service.StaffCredentials[id] = acct
	}

	sitA := uuid.NewString()
	sitB, sessB := uuid.NewString(), uuid.NewString()
	sitBulk := uuid.NewString()
	sitOther, sessOther := uuid.NewString(), uuid.NewString()
	provisionState(t, h, sitA, "CODE-L04-QA-"+uuid.NewString(), "ACTIVE")
	if _, err := h.edgeSrv.Service.ProvisionSitting(ctx, sitB, "CODE-L04-QB-"+uuid.NewString(), sessB, institution, uuid.NewString(), ""); err != nil {
		t.Fatalf("provision sitB: %v", err)
	}
	provisionState(t, h, sitBulk, "CODE-L04-QBULK-"+uuid.NewString(), "ACTIVE")
	if _, err := h.edgeSrv.Service.ProvisionSitting(ctx, sitOther, "CODE-L04-QO-"+uuid.NewString(), sessOther, otherInst, uuid.NewString(), ""); err != nil {
		t.Fatalf("provision sitOther: %v", err)
	}

	metaByID := map[string]l04QMeta{}
	addQ := func(sit, sess, reason, rtype, disp, ts string, raw map[string]any) string {
		id := l04InsertQuarantine(t, h, sit, reason, rtype, disp, raw, ts)
		metaByID[id] = l04QMeta{Sit: sit, Session: sess, Disp: disp, Reason: reason, RType: rtype}
		return id
	}

	const ts10 = "2026-12-30T00:00:10Z"
	q1 := addQ(sitA, sessionID, "after_deadline", "answer_operation", "PENDING_REVIEW", ts10, l04AnswerRaw(sitA, 1, 11, "v1"))
	q2 := addQ(sitA, sessionID, "after_deadline", "answer_operation", "PENDING_REVIEW", ts10, l04AnswerRaw(sitA, 1, 12, "v2"))
	q3 := addQ(sitA, sessionID, "after_deadline", "answer_operation", "ACCEPTED", ts10, l04AnswerRaw(sitA, 1, 13, "v3"))
	q6 := addQ(sitB, sessB, "after_deadline", "answer_operation", "PENDING_REVIEW", "2026-12-30T00:00:15Z", l04AnswerRaw(sitB, 1, 14, "v6"))
	q4 := addQ(sitA, sessionID, "stale_epoch", "answer_operation", "REJECTED", "2026-12-30T00:00:20Z", l04AnswerRaw(sitA, 1, 15, "v4"))
	q5 := addQ(sitA, sessionID, "unknown_schema_version", "event_envelope", "PENDING_REVIEW", "2026-12-30T00:00:30Z",
		map[string]any{"event_id": uuid.NewString(), "sitting_id": sitA, "schema_version": 2})
	qOther := addQ(sitOther, sessOther, "after_deadline", "answer_operation", "PENDING_REVIEW", "2026-12-30T00:00:05Z", l04AnswerRaw(sitOther, 1, 77, "other-inst"))

	baseBulk := time.Date(2026, 12, 30, 2, 0, 0, 0, time.UTC)
	bulkIDs := make([]string, 0, 505)
	for i := 0; i < 505; i++ {
		ts := baseBulk.Add(time.Duration(i) * time.Second).UTC().Format(time.RFC3339Nano)
		id := addQ(sitBulk, sessionID, "content_conflict", "transfer", "PENDING_REVIEW", ts,
			map[string]any{"bulk_seq": i, "sitting_id": sitBulk})
		bulkIDs = append(bulkIDs, id)
	}

	type tsID struct{ ts, id string }
	head := []tsID{
		{ts10, q1}, {ts10, q2}, {ts10, q3},
		{"2026-12-30T00:00:15Z", q6},
		{"2026-12-30T00:00:20Z", q4},
		{"2026-12-30T00:00:30Z", q5},
	}
	sort.Slice(head, func(i, j int) bool {
		if head[i].ts != head[j].ts {
			return head[i].ts < head[j].ts
		}
		return head[i].id < head[j].id
	})
	expectedFull := make([]string, 0, 511)
	for _, p := range head {
		expectedFull = append(expectedFull, p.id)
	}
	expectedFull = append(expectedFull, bulkIDs...)

	// Auth failures: missing, wrong, mismatched, disallowed role -> 403.
	if st, _ := h.do(http.MethodGet, l04QueueURL(h, ""), nil, nil); st != http.StatusForbidden {
		t.Fatalf("queue no token status=%d want 403", st)
	}
	if st, _ := h.do(http.MethodGet, l04QueueURL(h, ""), nil, l04StaffHeaders(invigilatorID, "wrong-secret")); st != http.StatusForbidden {
		t.Fatalf("queue wrong token status=%d want 403", st)
	}
	if st, _ := h.do(http.MethodGet, l04QueueURL(h, ""), nil, l04StaffHeaders("not-the-owner", invigilatorSecret)); st != http.StatusForbidden {
		t.Fatalf("queue mismatched X-Staff-ID status=%d want 403", st)
	}
	viewerHdr := l04StaffHeaders(viewerID, viewerSecret)
	if st, _ := h.do(http.MethodGet, l04QueueURL(h, ""), nil, viewerHdr); st != http.StatusForbidden {
		t.Fatalf("queue disallowed role status=%d want 403", st)
	}
	if st, _ := h.do(http.MethodGet, l04DetailURL(h, q1), nil, viewerHdr); st != http.StatusForbidden {
		t.Fatalf("detail disallowed role status=%d want 403", st)
	}
	if st, _ := h.do(http.MethodGet, l04QueueURL(h, ""), nil, h.operatorHeaders()); st != http.StatusOK {
		t.Fatalf("queue operator role status=%d want 200", st)
	}

	// Invalid filters and limit/offset parsing -> 400.
	badQueries := []string{
		"disposition=BOGUS",
		"disposition=pending_review",
		"reason=bogus_reason",
		"record_type=bogus_type",
		"limit=-1",
		"offset=-1",
		"limit=abc",
		"offset=abc",
		"limit=",
		"offset=",
		"limit=1&limit=2",
		"offset=0&offset=1",
	}
	for _, rawQ := range badQueries {
		if st, body := h.do(http.MethodGet, l04QueueURL(h, rawQ), nil, h.staffHeaders()); st != http.StatusBadRequest {
			t.Fatalf("queue bad query %s status=%d want 400 body=%s", rawQ, st, string(body))
		}
	}
	if _, err := h.edgeSrv.Service.ListReviewQueue(ctx, domain.ReviewQueueFilter{Limit: -1}, domain.StaffAuth{ID: invigilatorID, Secret: invigilatorSecret}); err == nil || domain.HTTPStatus(err) != http.StatusBadRequest {
		t.Fatalf("domain ListReviewQueue negative limit err=%v want 400", err)
	}
	if _, err := h.edgeSrv.Service.ListReviewQueue(ctx, domain.ReviewQueueFilter{Offset: -1}, domain.StaffAuth{ID: invigilatorID, Secret: invigilatorSecret}); err == nil || domain.HTTPStatus(err) != http.StatusBadRequest {
		t.Fatalf("domain ListReviewQueue negative offset err=%v want 400", err)
	}

	checkQueue := func(rawQ string, hdr map[string]string, wantIDs []string) domain.ReviewQueuePage {
		t.Helper()
		st, body := h.do(http.MethodGet, l04QueueURL(h, rawQ), nil, hdr)
		if st != http.StatusOK {
			t.Fatalf("queue %s status=%d want 200 body=%s", rawQ, st, string(body))
		}
		page := decode[domain.ReviewQueuePage](t, body)
		if page.Items == nil {
			t.Fatalf("queue %s returned nil items slice (want non-nil)", rawQ)
		}
		if page.Total != len(wantIDs) {
			t.Fatalf("queue %s total=%d want %d", rawQ, page.Total, len(wantIDs))
		}
		start := page.Offset
		if start > len(wantIDs) {
			start = len(wantIDs)
		}
		end := start + page.Limit
		if end > len(wantIDs) {
			end = len(wantIDs)
		}
		if len(page.Items) != end-start {
			t.Fatalf("queue %s len(items)=%d want %d (limit=%d offset=%d)", rawQ, len(page.Items), end-start, page.Limit, page.Offset)
		}
		for i := 0; i < end-start; i++ {
			if page.Items[i].QuarantineID != wantIDs[start+i] {
				t.Fatalf("queue %s item[%d] id=%s want %s", rawQ, i, page.Items[i].QuarantineID, wantIDs[start+i])
			}
		}
		return page
	}
	filterIDs := func(pred func(l04QMeta) bool) []string {
		out := []string{}
		for _, id := range expectedFull {
			if pred(metaByID[id]) {
				out = append(out, id)
			}
		}
		return out
	}

	// Default limit 100, explicit limit=0 default, clamp 500, offset paging, tie-break order.
	pDef := checkQueue("", h.staffHeaders(), expectedFull)
	if pDef.Limit != 100 || pDef.Offset != 0 || len(pDef.Items) != 100 {
		t.Fatalf("default page limit=%d offset=%d len=%d want 100/0/100", pDef.Limit, pDef.Offset, len(pDef.Items))
	}
	if p0 := checkQueue("limit=0", h.staffHeaders(), expectedFull); p0.Limit != 100 {
		t.Fatalf("limit=0 resolved limit=%d want 100", p0.Limit)
	}
	pClamp := checkQueue("limit=9999", h.staffHeaders(), expectedFull)
	if pClamp.Limit != 500 || len(pClamp.Items) != 500 {
		t.Fatalf("clamped page limit=%d len=%d want 500/500", pClamp.Limit, len(pClamp.Items))
	}
	pSecond := checkQueue("limit=500&offset=500", h.staffHeaders(), expectedFull)
	if pSecond.Offset != 500 || len(pSecond.Items) != 11 {
		t.Fatalf("second page offset=%d len=%d want 500/11", pSecond.Offset, len(pSecond.Items))
	}
	pSlice := checkQueue("limit=7&offset=3", h.staffHeaders(), expectedFull)
	for i := 0; i < 7; i++ {
		if pSlice.Items[i].QuarantineID != expectedFull[3+i] {
			t.Fatalf("offset slice mismatch at %d", i)
		}
	}
	// Explicit (quarantined_at, quarantine_id) tie-break at ts10 among q1, q2, q3.
	ts10Set := map[string]bool{q1: true, q2: true, q3: true}
	gotTS10 := []string{}
	for _, it := range pDef.Items {
		if ts10Set[it.QuarantineID] {
			gotTS10 = append(gotTS10, it.QuarantineID)
		}
	}
	sort.Strings(gotTS10)
	wantTS10 := []string{q1, q2, q3}
	sort.Strings(wantTS10)
	for i := range wantTS10 {
		if gotTS10[i] != wantTS10[i] {
			t.Fatalf("tie-break order mismatch got=%v want=%v", gotTS10, wantTS10)
		}
	}

	// Every filter dimension and combinations.
	checkQueue("sitting_id="+sitA, h.staffHeaders(), filterIDs(func(m l04QMeta) bool { return m.Sit == sitA }))
	checkQueue("exam_session_id="+sessB, h.staffHeaders(), filterIDs(func(m l04QMeta) bool { return m.Session == sessB }))
	checkQueue("exam_session_id="+uuid.NewString(), h.staffHeaders(), nil)
	checkQueue("disposition=ACCEPTED", h.staffHeaders(), filterIDs(func(m l04QMeta) bool { return m.Disp == "ACCEPTED" }))
	checkQueue("disposition=REJECTED", h.staffHeaders(), filterIDs(func(m l04QMeta) bool { return m.Disp == "REJECTED" }))
	checkQueue("disposition=PENDING_REVIEW", h.staffHeaders(), filterIDs(func(m l04QMeta) bool { return m.Disp == "PENDING_REVIEW" }))
	checkQueue("reason=after_deadline", h.staffHeaders(), filterIDs(func(m l04QMeta) bool { return m.Reason == "after_deadline" }))
	checkQueue("reason=stale_epoch", h.staffHeaders(), filterIDs(func(m l04QMeta) bool { return m.Reason == "stale_epoch" }))
	checkQueue("record_type=event_envelope", h.staffHeaders(), filterIDs(func(m l04QMeta) bool { return m.RType == "event_envelope" }))
	pTr := checkQueue("record_type=transfer&limit=500", h.staffHeaders(), filterIDs(func(m l04QMeta) bool { return m.RType == "transfer" }))
	for _, it := range pTr.Items {
		if it.RecordType != "transfer" {
			t.Fatalf("record_type filter leaked type %s", it.RecordType)
		}
	}
	checkQueue("sitting_id="+sitA+"&disposition=PENDING_REVIEW&reason=after_deadline&record_type=answer_operation",
		h.staffHeaders(), filterIDs(func(m l04QMeta) bool {
			return m.Sit == sitA && m.Disp == "PENDING_REVIEW" && m.Reason == "after_deadline" && m.RType == "answer_operation"
		}))

	// Institution scoping: default staff never sees other-institution rows even filtering by its sitting_id.
	for _, id := range expectedFull {
		if id == qOther {
			t.Fatal("expectedFull accidentally contains qOther")
		}
	}
	pCross := checkQueue("sitting_id="+sitOther, h.staffHeaders(), []string{})
	if pCross.Total != 0 || len(pCross.Items) != 0 {
		t.Fatalf("cross-tenant sitting filter total=%d len=%d want 0/0", pCross.Total, len(pCross.Items))
	}
	stCrossBody, bodyCrossRaw := h.do(http.MethodGet, l04QueueURL(h, "sitting_id="+sitOther), nil, h.staffHeaders())
	if stCrossBody != http.StatusOK || !strings.Contains(string(bodyCrossRaw), `"items":[]`) {
		t.Fatalf("cross-tenant empty items must serialize as []: status=%d body=%s", stCrossBody, string(bodyCrossRaw))
	}
	otherHdr := l04StaffHeaders(otherStaffID, otherStaffSecret)
	pOtherOnly := checkQueue("", otherHdr, []string{qOther})
	if len(pOtherOnly.Items) != 1 || pOtherOnly.Items[0].QuarantineID != qOther {
		t.Fatalf("other institution staff queue wrong items: %+v", pOtherOnly.Items)
	}
	checkQueue("exam_session_id="+sessionID, otherHdr, []string{})
	checkQueue("sitting_id="+sitA, otherHdr, []string{})

	// Detail: missing 404, cross-tenant 403, own 200 with non-nil empty decisions, operator 200.
	if st, _ := h.do(http.MethodGet, l04DetailURL(h, uuid.NewString()), nil, h.staffHeaders()); st != http.StatusNotFound {
		t.Fatalf("detail missing status=%d want 404", st)
	}
	if st, _ := h.do(http.MethodGet, l04DetailURL(h, qOther), nil, h.staffHeaders()); st != http.StatusForbidden {
		t.Fatalf("detail cross-tenant status=%d want 403", st)
	}
	if st, _ := h.do(http.MethodGet, l04DetailURL(h, q1), nil, nil); st != http.StatusForbidden {
		t.Fatalf("detail no auth status=%d want 403", st)
	}
	stDet, bodyDet := h.do(http.MethodGet, l04DetailURL(h, q1), nil, h.staffHeaders())
	if stDet != http.StatusOK {
		t.Fatalf("detail own status=%d want 200 body=%s", stDet, string(bodyDet))
	}
	det := decode[domain.QuarantineDetail](t, bodyDet)
	if det.Item.QuarantineID != q1 || det.Item.Disposition != "PENDING_REVIEW" || det.Decisions == nil || len(det.Decisions) != 0 {
		t.Fatalf("detail own unexpected payload: %+v", det)
	}
	if !strings.Contains(string(bodyDet), `"decisions":[]`) {
		t.Fatalf("detail decisions must serialize as [] when empty: %s", string(bodyDet))
	}
	if st, _ := h.do(http.MethodGet, l04DetailURL(h, q1), nil, h.operatorHeaders()); st != http.StatusOK {
		t.Fatalf("detail operator status=%d want 200", st)
	}
	if st, _ := h.do(http.MethodGet, l04DetailURL(h, qOther), nil, otherHdr); st != http.StatusOK {
		t.Fatalf("detail other staff on own tenant status=%d want 200", st)
	}

	// Locked old finalize route stays 404 (real staff finalize lives under /api/v1/edge/...).
	if st, _ := h.do(http.MethodPost, h.edgeURL()+"/api/v1/sittings/"+sitA+"/finalize", map[string]string{"reason": "locked route"}, h.staffHeaders()); st != http.StatusNotFound {
		t.Fatalf("locked old finalize route status=%d want 404", st)
	}
}

func TestL04DecideValidationReplayAndOrderErrors(t *testing.T) {
	h := newHarness(t, sebConfigKey)
	ctx := context.Background()

	otherInst, sessOther, sessClosed := uuid.NewString(), uuid.NewString(), uuid.NewString()
	otherStaffID, otherStaffSecret := "invigilator-other-dec", "other-dec-secret"
	viewerID, viewerSecret := "viewer-dec", "viewer-dec-secret"
	extraStaff := map[string]domain.StaffAccount{
		otherStaffID: {Secret: otherStaffSecret, Role: domain.RoleInvigilator, InstitutionID: otherInst},
		viewerID:     {Secret: viewerSecret, Role: "auditor", InstitutionID: institution},
	}
	for id, acct := range extraStaff {
		h.edgeSrv.StaffCredentials[id] = acct
		h.edgeSrv.Service.StaffCredentials[id] = acct
	}

	sitA := uuid.NewString()
	sitOther := uuid.NewString()
	sitClosed := uuid.NewString()
	provisionState(t, h, sitA, "CODE-L04-DVA-"+uuid.NewString(), "ACTIVE")
	if _, err := h.edgeSrv.Service.ProvisionSitting(ctx, sitOther, "CODE-L04-DVO-"+uuid.NewString(), sessOther, otherInst, uuid.NewString(), ""); err != nil {
		t.Fatalf("provision sitOther: %v", err)
	}
	if _, err := h.edgeSrv.Service.ProvisionSitting(ctx, sitClosed, "CODE-L04-DVC-"+uuid.NewString(), sessClosed, institution, uuid.NewString(), ""); err != nil {
		t.Fatalf("provision sitClosed: %v", err)
	}

	qVal := l04InsertQuarantine(t, h, sitA, "unknown_schema_version", "event_envelope", "PENDING_REVIEW",
		map[string]any{"event_id": uuid.NewString(), "sitting_id": sitA, "schema_version": 2}, "2026-12-30T01:00:00Z")
	qAuth := l04InsertQuarantine(t, h, sitA, "after_deadline", "event_envelope", "PENDING_REVIEW",
		map[string]any{"event_id": uuid.NewString(), "sitting_id": sitA, "schema_version": 2}, "2026-12-30T01:00:01Z")
	qReplay := l04InsertQuarantine(t, h, sitA, "content_conflict", "event_envelope", "PENDING_REVIEW",
		map[string]any{"event_id": uuid.NewString(), "sitting_id": sitA, "note": "replay"}, "2026-12-30T01:00:02Z")
	qTerm := l04InsertQuarantine(t, h, sitA, "after_deadline", "answer_operation", "ACCEPTED",
		l04AnswerRaw(sitA, 1, 51, "already"), "2026-12-30T01:00:03Z")
	qRowDecided := l04InsertQuarantine(t, h, sitA, "after_deadline", "event_envelope", "PENDING_REVIEW",
		map[string]any{"event_id": uuid.NewString(), "sitting_id": sitA}, "2026-12-30T01:00:04Z")
	qOther := l04InsertQuarantine(t, h, sitOther, "after_deadline", "event_envelope", "PENDING_REVIEW",
		map[string]any{"event_id": uuid.NewString(), "sitting_id": sitOther}, "2026-12-30T01:00:05Z")
	qClosed := l04InsertQuarantine(t, h, sitClosed, "after_deadline", "event_envelope", "PENDING_REVIEW",
		map[string]any{"event_id": uuid.NewString(), "sitting_id": sitClosed}, "2026-12-30T01:00:06Z")

	// 1. HTTP body/input validation -> 400 with zero decision rows.
	snapStart := l04TakeSnapshot(t, h, sitA)
	badInputs := []domain.ReviewDecisionInput{
		{DecisionID: "not-a-uuid", Decision: "REJECTED", Reason: "ok"},
		{DecisionID: "", Decision: "REJECTED", Reason: "ok"},
		{DecisionID: uuid.NewString(), Decision: "ACCEPT", Reason: "ok"},
		{DecisionID: uuid.NewString(), Decision: "accepted", Reason: "ok"},
		{DecisionID: uuid.NewString(), Decision: "", Reason: "ok"},
		{DecisionID: uuid.NewString(), Decision: "REJECTED", Reason: ""},
		{DecisionID: uuid.NewString(), Decision: "REJECTED", Reason: " \t\n  "},
		{DecisionID: uuid.NewString(), Decision: "REJECTED", Reason: strings.Repeat("é", 2001)},
	}
	for i, in := range badInputs {
		msg := l04DecideErr(t, h, qVal, in, h.staffHeaders(), http.StatusBadRequest, "INVALID_INPUT")
		if msg == "" {
			t.Fatalf("bad input %d returned empty message", i)
		}
	}
	rawBadBodies := [][]byte{
		[]byte(`{"decision_id":"` + uuid.NewString() + `","decision":"REJECTED","reason":"ok","unknown_field":1}`),
		[]byte(`{"decision_id":"` + uuid.NewString() + `","decision":"REJECTED","reason":"ok"} {"decision_id":"x"}`),
		[]byte(`{"decision_id":`),
		[]byte{},
	}
	for i, raw := range rawBadBodies {
		st, body := h.doRaw(http.MethodPost, l04DecisionURL(h, qVal), raw, h.staffHeaders())
		if st != http.StatusBadRequest {
			t.Fatalf("raw bad body %d status=%d want 400 body=%s", i, st, string(body))
		}
	}
	if snap := l04TakeSnapshot(t, h, sitA); snap != snapStart {
		t.Fatalf("invalid inputs caused writes: before=%+v after=%+v", snapStart, snap)
	}

	// Exactly 2000 runes (multibyte, 6000 bytes) accepted after trimming outer spaces.
	reason2000 := strings.Repeat("界", 2000)
	decVal := domain.ReviewDecisionInput{DecisionID: uuid.NewString(), Decision: "ACCEPTED", Reason: "  " + reason2000 + "\t"}
	resVal := l04DecideOK(t, h, qVal, decVal, h.staffHeaders())
	if resVal.Reason != reason2000 || resVal.Decision != "ACCEPTED" || resVal.Replayed || resVal.ActorID != invigilatorID || resVal.Role != "invigilator" {
		t.Fatalf("2000-rune decision result mismatch: reason len=%d role=%s replayed=%v", len([]rune(resVal.Reason)), resVal.Role, resVal.Replayed)
	}
	if resVal.PromotedEpoch != nil || resVal.PromotedSeq != nil {
		t.Fatalf("non-answer ACCEPT must not promote: %+v", resVal)
	}
	if got := l02QueryString(t, h.edgeSrv.Service.DB, `SELECT reason FROM review_decisions WHERE decision_id = ?`, decVal.DecisionID); got != reason2000 {
		t.Fatalf("stored reason not trimmed or wrong runes: runes=%d", len([]rune(got)))
	}

	// 2. Auth ordering and staff checks.
	// HTTP auth runs before body decode.
	stBadAuth, _ := h.doRaw(http.MethodPost, l04DecisionURL(h, qAuth), []byte("{"), l04StaffHeaders(invigilatorID, "bad-secret"))
	if stBadAuth != http.StatusForbidden {
		t.Fatalf("bad token + malformed body status=%d want 403", stBadAuth)
	}
	stNoAuth, _ := h.doRaw(http.MethodPost, l04DecisionURL(h, qAuth), []byte("{"), nil)
	if stNoAuth != http.StatusForbidden {
		t.Fatalf("no token + malformed body status=%d want 403", stNoAuth)
	}
	// Domain input validation runs before verifyStaff.
	if _, err := h.edgeSrv.Service.DecideQuarantine(ctx, qAuth,
		domain.ReviewDecisionInput{DecisionID: "bad-id", Decision: "BAD", Reason: ""},
		domain.StaffAuth{ID: invigilatorID, Secret: "wrong-secret"}); err == nil || domain.HTTPStatus(err) != http.StatusBadRequest {
		t.Fatalf("domain invalid input + bad secret err=%v want 400", err)
	}
	if _, err := h.edgeSrv.Service.DecideQuarantine(ctx, qAuth,
		domain.ReviewDecisionInput{DecisionID: uuid.NewString(), Decision: "ACCEPTED", Reason: strings.Repeat("x", 2001)},
		domain.StaffAuth{ID: invigilatorID, Secret: "wrong-secret"}); err == nil || domain.HTTPStatus(err) != http.StatusBadRequest {
		t.Fatalf("domain 2001-rune reason + bad secret err=%v want 400", err)
	}
	// Valid input + wrong secret / unknown staff / empty auth -> 403.
	validAuthIn := domain.ReviewDecisionInput{DecisionID: uuid.NewString(), Decision: "REJECTED", Reason: "auth check"}
	for _, auth := range []domain.StaffAuth{
		{ID: invigilatorID, Secret: "wrong-secret"},
		{ID: "unknown-staff", Secret: invigilatorSecret},
		{},
	} {
		if _, err := h.edgeSrv.Service.DecideQuarantine(ctx, qAuth, validAuthIn, auth); err == nil || domain.HTTPStatus(err) != http.StatusForbidden {
			t.Fatalf("domain auth=%+v err=%v want 403", auth, err)
		}
	}
	// Disallowed role -> 403 on HTTP decision and domain decision.
	l04DecideErr(t, h, qAuth, domain.ReviewDecisionInput{DecisionID: uuid.NewString(), Decision: "REJECTED", Reason: "role check"},
		l04StaffHeaders(viewerID, viewerSecret), http.StatusForbidden, "FORBIDDEN")
	if _, err := h.edgeSrv.Service.DecideQuarantine(ctx, qAuth, validAuthIn, domain.StaffAuth{ID: viewerID, Secret: viewerSecret}); err == nil || domain.HTTPStatus(err) != http.StatusForbidden {
		t.Fatalf("domain viewer role err=%v want 403", err)
	}
	if got := scalarInt(t, ctx, h.edgeSrv.Service.DB, `SELECT COUNT(*) FROM review_decisions WHERE quarantine_id = ?`, qAuth); got != 0 {
		t.Fatalf("qAuth should have 0 decisions after auth failures, got %d", got)
	}

	// 3. Missing 404 and cross-tenant scope before replay oracle.
	l04DecideErr(t, h, uuid.NewString(), domain.ReviewDecisionInput{DecisionID: uuid.NewString(), Decision: "REJECTED", Reason: "missing"},
		h.staffHeaders(), http.StatusNotFound, "NOT_FOUND")
	otherHdr := l04StaffHeaders(otherStaffID, otherStaffSecret)
	sharedDecID := uuid.NewString()
	resOther := l04DecideOK(t, h, qOther, domain.ReviewDecisionInput{DecisionID: sharedDecID, Decision: "REJECTED", Reason: "other tenant choice"}, otherHdr)
	if resOther.Replayed || resOther.ActorID != otherStaffID {
		t.Fatalf("unexpected other staff decision: %+v", resOther)
	}
	// Default staff (different institution) with exact replay params on qOther -> 403, not replay/mismatch oracle.
	l04DecideErr(t, h, qOther, domain.ReviewDecisionInput{DecisionID: sharedDecID, Decision: "REJECTED", Reason: "other tenant choice"},
		h.staffHeaders(), http.StatusForbidden, "FORBIDDEN")
	if _, err := h.edgeSrv.Service.DecideQuarantine(ctx, qOther,
		domain.ReviewDecisionInput{DecisionID: sharedDecID, Decision: "REJECTED", Reason: "other tenant choice"},
		domain.StaffAuth{ID: invigilatorID, Secret: invigilatorSecret}); err == nil || domain.HTTPStatus(err) != http.StatusForbidden {
		t.Fatalf("domain cross-tenant replay err=%v want 403", err)
	}
	if got := scalarInt(t, ctx, h.edgeSrv.Service.DB, `SELECT COUNT(*) FROM review_decisions WHERE quarantine_id = ?`, qOther); got != 1 {
		t.Fatalf("cross-tenant attempts changed qOther decisions count=%d want 1", got)
	}
	// Same decision_id on an in-scope but different quarantine -> 409 global decision_id mismatch.
	l04DecideErr(t, h, qAuth, domain.ReviewDecisionInput{DecisionID: sharedDecID, Decision: "REJECTED", Reason: "other tenant choice"},
		h.staffHeaders(), http.StatusConflict, "CONFLICT")

	// 4. Closed session check precedes decision_id replay (409 SESSION_CLOSED for replay and fresh, 0 writes).
	sessClosedDecID := uuid.NewString()
	l04DecideOK(t, h, qClosed, domain.ReviewDecisionInput{DecisionID: sessClosedDecID, Decision: "REJECTED", Reason: "before close"}, h.staffHeaders())
	if _, err := h.edgeSrv.Service.DB.ExecContext(ctx, `INSERT INTO session_closures (exam_session_id, confirmed_hashes, closed_at) VALUES (?, '{}', ?)`, sessClosed, contracts.UTCNow()); err != nil {
		t.Fatalf("insert session closure: %v", err)
	}
	snapClosed := l04TakeSnapshot(t, h, sitClosed)
	qClosedState := l04QuarantineRowState(t, h, qClosed)
	msgClosedReplay := l04DecideErr(t, h, qClosed, domain.ReviewDecisionInput{DecisionID: sessClosedDecID, Decision: "REJECTED", Reason: "before close"},
		h.staffHeaders(), http.StatusConflict, "SESSION_CLOSED")
	if msgClosedReplay != "exam session is closed" {
		t.Fatalf("closed replay message=%q want 'exam session is closed'", msgClosedReplay)
	}
	l04DecideErr(t, h, qClosed, domain.ReviewDecisionInput{DecisionID: uuid.NewString(), Decision: "ACCEPTED", Reason: "after close"},
		h.staffHeaders(), http.StatusConflict, "SESSION_CLOSED")
	if _, err := h.edgeSrv.Service.DecideQuarantine(ctx, qClosed,
		domain.ReviewDecisionInput{DecisionID: sessClosedDecID, Decision: "REJECTED", Reason: "before close"},
		domain.StaffAuth{ID: invigilatorID, Secret: invigilatorSecret}); err == nil || domain.HTTPStatus(err) != http.StatusConflict {
		t.Fatalf("domain closed replay err=%v want 409", err)
	}
	if snap := l04TakeSnapshot(t, h, sitClosed); snap != snapClosed {
		t.Fatalf("closed session requests caused writes: before=%+v after=%+v", snapClosed, snap)
	}
	if got := l04QuarantineRowState(t, h, qClosed); got != qClosedState {
		t.Fatal("closed session requests mutated quarantine row")
	}

	// 5. Exact replay (zero writes) and decision_id mismatch variants.
	inFirst := domain.ReviewDecisionInput{DecisionID: uuid.NewString(), Decision: "REJECTED", Reason: "  confirm reject  "}
	resFirst := l04DecideOK(t, h, qReplay, inFirst, h.staffHeaders())
	if resFirst.Replayed || resFirst.Reason != "confirm reject" {
		t.Fatalf("first decision result unexpected: %+v", resFirst)
	}
	snapReplay := l04TakeSnapshot(t, h, sitA)
	qReplayState := l04QuarantineRowState(t, h, qReplay)

	replayViaHTTP := domain.ReviewDecisionInput{DecisionID: inFirst.DecisionID, Decision: "REJECTED", Reason: "confirm reject"}
	resRep := l04DecideOK(t, h, qReplay, replayViaHTTP, h.staffHeaders())
	if !resRep.Replayed || resRep.Reason != "confirm reject" || resRep.CreatedAt != resFirst.CreatedAt || resRep.DecisionID != inFirst.DecisionID {
		t.Fatalf("HTTP replay result mismatch: %+v", resRep)
	}
	resDomRep, err := h.edgeSrv.Service.DecideQuarantine(ctx, qReplay, inFirst, domain.StaffAuth{ID: invigilatorID, Secret: invigilatorSecret})
	if err != nil || !resDomRep.Replayed || resDomRep.DecisionID != inFirst.DecisionID {
		t.Fatalf("domain exact replay res=%+v err=%v", resDomRep, err)
	}
	if snap := l04TakeSnapshot(t, h, sitA); snap != snapReplay {
		t.Fatalf("exact replay caused writes/bumps: before=%+v after=%+v", snapReplay, snap)
	}
	if got := l04QuarantineRowState(t, h, qReplay); got != qReplayState {
		t.Fatal("exact replay mutated quarantine row")
	}

	msgDiffReason := l04DecideErr(t, h, qReplay,
		domain.ReviewDecisionInput{DecisionID: inFirst.DecisionID, Decision: "REJECTED", Reason: "changed reason"},
		h.staffHeaders(), http.StatusConflict, "CONFLICT")
	if msgDiffReason != "decision_id already used with different parameters" {
		t.Fatalf("decision_id mismatch message=%q", msgDiffReason)
	}
	l04DecideErr(t, h, qReplay,
		domain.ReviewDecisionInput{DecisionID: inFirst.DecisionID, Decision: "ACCEPTED", Reason: "confirm reject"},
		h.staffHeaders(), http.StatusConflict, "CONFLICT")
	// Different actor (operator in same institution) with same decision_id -> 409 mismatch.
	if _, err := h.edgeSrv.Service.DecideQuarantine(ctx, qReplay,
		domain.ReviewDecisionInput{DecisionID: inFirst.DecisionID, Decision: "REJECTED", Reason: "confirm reject"},
		domain.StaffAuth{ID: operatorID, Secret: operatorSecret}); err == nil || domain.HTTPStatus(err) != http.StatusConflict {
		t.Fatalf("different actor same decision_id err=%v want 409", err)
	}
	// Different quarantine_id with same decision_id -> 409 mismatch and target untouched.
	l04DecideErr(t, h, qAuth, domain.ReviewDecisionInput{DecisionID: inFirst.DecisionID, Decision: "REJECTED", Reason: "confirm reject"},
		h.staffHeaders(), http.StatusConflict, "CONFLICT")
	if snap := l04TakeSnapshot(t, h, sitA); snap != snapReplay {
		t.Fatalf("decision_id mismatch attempts caused writes: before=%+v after=%+v", snapReplay, snap)
	}
	if got := l04QuarantineRowState(t, h, qReplay); got != qReplayState {
		t.Fatal("decision_id mismatch attempts mutated qReplay")
	}

	// 6. Already-decided: terminal disposition from prior decision, manual terminal disposition, and pre-existing decision row with PENDING disposition.
	l04DecideErr(t, h, qReplay, domain.ReviewDecisionInput{DecisionID: uuid.NewString(), Decision: "ACCEPTED", Reason: "second decision"},
		h.staffHeaders(), http.StatusConflict, "CONFLICT")
	l04DecideErr(t, h, qTerm, domain.ReviewDecisionInput{DecisionID: uuid.NewString(), Decision: "REJECTED", Reason: "override terminal"},
		h.staffHeaders(), http.StatusConflict, "CONFLICT")
	if got := l02QueryString(t, h.edgeSrv.Service.DB, `SELECT disposition FROM quarantine WHERE quarantine_id = ?`, qTerm); got != "ACCEPTED" {
		t.Fatalf("qTerm disposition changed to %s want ACCEPTED", got)
	}
	if _, err := h.edgeSrv.Service.DB.ExecContext(ctx, `INSERT INTO review_decisions
		(decision_id, quarantine_id, sitting_id, exam_session_id, actor_id, role, decision, reason, promoted_epoch, promoted_seq, created_at)
		VALUES (?, ?, ?, ?, ?, ?, 'REJECTED', 'preexisting row', NULL, NULL, ?)`,
		uuid.NewString(), qRowDecided, sitA, sessionID, invigilatorID, "invigilator", contracts.UTCNow()); err != nil {
		t.Fatalf("insert preexisting decision row: %v", err)
	}
	msgAlready := l04DecideErr(t, h, qRowDecided, domain.ReviewDecisionInput{DecisionID: uuid.NewString(), Decision: "ACCEPTED", Reason: "fresh"},
		h.staffHeaders(), http.StatusConflict, "CONFLICT")
	if msgAlready != "quarantine item already decided" {
		t.Fatalf("already decided message=%q want 'quarantine item already decided'", msgAlready)
	}
}

func TestL04DecideAcceptPromotesAnswerAndRefreshesReceipt(t *testing.T) {
	h := newHarness(t, sebConfigKey)
	ctx := context.Background()

	sit := uuid.NewString()
	code := "CODE-L04-ACC-" + uuid.NewString()
	provisionState(t, h, sit, code, "ACTIVE")
	c := newCandidate(t, h, sit, "", filepath.Join(h.dir, "l04-acc.json"))
	c.authenticate(code)
	op1 := c.typeAnswer(testQuestion(1), "first-answer", true)
	op2 := c.typeAnswer(testQuestion(2), "second-answer", true)
	if op1.Seq != 1 || op2.Seq != 2 {
		t.Fatalf("expected seq 1 and 2, got %d and %d", op1.Seq, op2.Seq)
	}
	r1 := c.submit()
	if r1.Status != "SUBMITTED" || r1.FinalSeq != 2 || r1.Revision != 1 {
		t.Fatalf("rev1 receipt unexpected: %+v", r1)
	}
	subID, subAt := r1.SubmissionID, r1.SubmittedAt
	if got := scalarInt(t, ctx, h.edgeSrv.Service.DB, `SELECT COUNT(*) FROM submission_revisions WHERE submission_id = ?`, subID); got != 1 {
		t.Fatalf("initial revision rows=%d want 1", got)
	}

	op3 := c.typeAnswer(testQuestion(3), "late-third", false)
	if op3.Seq != 3 {
		t.Fatalf("late op seq=%d want 3", op3.Seq)
	}
	ack, status := c.flush()
	if status != http.StatusOK || ack.Status != "PARTIAL_CONFLICT" || ack.AckSeq != 2 || ack.HighestCommittedSeq != 2 || len(ack.Conflicts) != 1 {
		t.Fatalf("late flush ack unexpected: status=%d ack=%+v", status, ack)
	}
	cf := ack.Conflicts[0]
	if cf.Seq != 3 || cf.Reason != "after_deadline" || cf.Epoch != 1 {
		t.Fatalf("late conflict unexpected: %+v", cf)
	}

	qid := l02QueryString(t, h.edgeSrv.Service.DB,
		`SELECT quarantine_id FROM quarantine WHERE sitting_id = ? AND disposition = 'PENDING_REVIEW' AND record_type = 'answer_operation'`, sit)
	if got := scalarInt(t, ctx, h.edgeSrv.Service.DB, `SELECT COUNT(*) FROM quarantine WHERE sitting_id = ?`, sit); got != 1 {
		t.Fatalf("quarantine count=%d want 1", got)
	}
	if got := l02QueryString(t, h.edgeSrv.Service.DB, `SELECT status FROM submissions WHERE sitting_id = ?`, sit); got != "AWAITING_REVIEW" {
		t.Fatalf("post-late submissions status=%s want AWAITING_REVIEW", got)
	}
	if got := scalarInt(t, ctx, h.edgeSrv.Service.DB, `SELECT final_seq FROM submissions WHERE sitting_id = ?`, sit); got != 2 {
		t.Fatalf("post-late final_seq=%d want 2", got)
	}
	if got := l02QueryString(t, h.edgeSrv.Service.DB, `SELECT answer_hash FROM submissions WHERE sitting_id = ?`, sit); got != r1.AnswerHash {
		t.Fatalf("post-late hash changed: %s want %s", got, r1.AnswerHash)
	}
	if n := scalarInt(t, ctx, h.edgeSrv.Service.DB, `SELECT COUNT(*) FROM submission_revisions
		WHERE submission_id = ? AND revision = 2 AND cause = 'late_arrival' AND actor_id = 'system' AND reason = 'late arrival answer quarantine'
		AND status = 'AWAITING_REVIEW' AND final_seq = 2 AND answer_hash = ? AND epoch = 1 AND submitted_at = ?`, subID, r1.AnswerHash, subAt); n != 1 {
		t.Fatalf("rev 2 late_arrival row count=%d want 1", n)
	}
	if got := scalarInt(t, ctx, h.edgeSrv.Service.DB, `SELECT COUNT(*) FROM submission_revisions WHERE submission_id = ?`, subID); got != 2 {
		t.Fatalf("revision rows after late=%d want 2", got)
	}
	if n := scalarInt(t, ctx, h.edgeSrv.Service.DB, `SELECT COUNT(*) FROM outbox WHERE item_type = 'receipt' AND dedup_key = ?`, "receipt:"+subID+":2"); n != 1 {
		t.Fatalf("rev 2 receipt outbox count=%d want 1", n)
	}

	// Identical late re-ingest: same quarantine row, 0 new quarantine/outbox/revision/mutation writes.
	snapBeforeReingest := l04TakeSnapshot(t, h, sit)
	ack2, st2 := c.flush()
	if st2 != http.StatusOK || ack2.Status != "PARTIAL_CONFLICT" || len(ack2.Conflicts) != 1 || ack2.Conflicts[0].Seq != 3 {
		t.Fatalf("re-ingest ack unexpected: status=%d ack=%+v", st2, ack2)
	}
	if snap := l04TakeSnapshot(t, h, sit); snap != snapBeforeReingest {
		t.Fatalf("identical late re-ingest caused writes: before=%+v after=%+v", snapBeforeReingest, snap)
	}
	if got := l02QueryString(t, h.edgeSrv.Service.DB, `SELECT quarantine_id FROM quarantine WHERE sitting_id = ?`, sit); got != qid {
		t.Fatalf("re-ingest quarantine_id changed: %s want %s", got, qid)
	}

	// Pre-decision detail and immutable quarantine fields.
	stDet, bodyDet := h.do(http.MethodGet, l04DetailURL(h, qid), nil, h.staffHeaders())
	if stDet != http.StatusOK {
		t.Fatalf("detail status=%d want 200", stDet)
	}
	detBefore := decode[domain.QuarantineDetail](t, bodyDet)
	if detBefore.Item.Disposition != "PENDING_REVIEW" || len(detBefore.Decisions) != 0 || detBefore.Decisions == nil {
		t.Fatalf("detail before decision unexpected: %+v", detBefore)
	}
	rawPayloadBefore := l04JSON(t, detBefore.Item.RawPayload)
	var rawKeyBefore, quarantinedAtBefore string
	if err := h.edgeSrv.Service.DB.QueryRowContext(ctx, `SELECT raw_key, quarantined_at FROM quarantine WHERE quarantine_id = ?`, qid).Scan(&rawKeyBefore, &quarantinedAtBefore); err != nil {
		t.Fatalf("read raw_key/quarantined_at: %v", err)
	}

	snapBeforeAccept := l04TakeSnapshot(t, h, sit)
	inAccept := domain.ReviewDecisionInput{DecisionID: uuid.NewString(), Decision: "ACCEPTED", Reason: "  verified late answer  "}
	res := l04DecideOK(t, h, qid, inAccept, h.operatorHeaders())
	if res.DecisionID != inAccept.DecisionID || res.QuarantineID != qid || res.SittingID != sit || res.ExamSessionID != sessionID {
		t.Fatalf("decision result identifiers wrong: %+v", res)
	}
	if res.ActorID != operatorID || res.Role != "operator" || res.Decision != "ACCEPTED" || res.Reason != "verified late answer" || res.Replayed {
		t.Fatalf("decision result actor/role/reason wrong: %+v", res)
	}
	if res.PromotedEpoch == nil || *res.PromotedEpoch != 1 || res.PromotedSeq == nil || *res.PromotedSeq != 3 {
		t.Fatalf("promoted epoch/seq wrong: %+v", res)
	}

	// Promoted answer row and answer outbox.
	if n := scalarInt(t, ctx, h.edgeSrv.Service.DB, `SELECT COUNT(*) FROM answer_ops WHERE sitting_id = ? AND epoch = 1 AND seq = 3 AND question_id = ? AND value = ? AND client_time = ?`,
		sit, op3.QuestionID, op3.Value, op3.ClientTime); n != 1 {
		t.Fatalf("promoted answer_ops row count=%d want 1", n)
	}
	if n := scalarInt(t, ctx, h.edgeSrv.Service.DB, `SELECT COUNT(*) FROM outbox_index WHERE sitting_id = ? AND item_type = 'answer_operation' AND dedup_key = ?`,
		sit, sit+"/1/3"); n != 1 {
		t.Fatalf("promoted answer outbox_index count=%d want 1", n)
	}
	if n := scalarInt(t, ctx, h.edgeSrv.Service.DB, `SELECT COUNT(*) FROM outbox WHERE item_type = 'answer_operation' AND dedup_key = ?`, sit+"/1/3"); n != 1 {
		t.Fatalf("promoted answer outbox count=%d want 1", n)
	}
	if got := scalarInt(t, ctx, h.edgeSrv.Service.DB, `SELECT ack_seq FROM sittings WHERE sitting_id = ?`, sit); got != 3 {
		t.Fatalf("sittings ack_seq=%d want 3", got)
	}
	if got := scalarInt(t, ctx, h.edgeSrv.Service.DB, `SELECT highest_committed_seq FROM sittings WHERE sitting_id = ?`, sit); got != 3 {
		t.Fatalf("sittings highest_committed_seq=%d want 3", got)
	}

	// Quarantine row: disposition/raw_json updated, raw_key/quarantined_at/RawPayload unchanged, old PENDING outbox kept.
	if got := l02QueryString(t, h.edgeSrv.Service.DB, `SELECT disposition FROM quarantine WHERE quarantine_id = ?`, qid); got != "ACCEPTED" {
		t.Fatalf("quarantine disposition=%s want ACCEPTED", got)
	}
	var rawKeyAfter, quarantinedAtAfter, rawJSONAfter string
	if err := h.edgeSrv.Service.DB.QueryRowContext(ctx, `SELECT raw_key, quarantined_at, raw_json FROM quarantine WHERE quarantine_id = ?`, qid).Scan(&rawKeyAfter, &quarantinedAtAfter, &rawJSONAfter); err != nil {
		t.Fatalf("read post-decision quarantine: %v", err)
	}
	if rawKeyAfter != rawKeyBefore || quarantinedAtAfter != quarantinedAtBefore {
		t.Fatalf("raw_key or quarantined_at changed")
	}
	var storedQ contracts.QuarantineRecord
	if err := json.Unmarshal([]byte(rawJSONAfter), &storedQ); err != nil {
		t.Fatalf("unmarshal post-decision raw_json: %v", err)
	}
	if storedQ.Disposition != "ACCEPTED" || storedQ.QuarantineID != qid || storedQ.QuarantinedAt != quarantinedAtBefore || l04JSON(t, storedQ.RawPayload) != rawPayloadBefore {
		t.Fatalf("stored raw_json fields inconsistent: %+v", storedQ)
	}
	qDedup := "quarantine:" + qid
	if n := scalarInt(t, ctx, h.edgeSrv.Service.DB, `SELECT COUNT(*) FROM outbox WHERE item_type = 'quarantine_record' AND dedup_key = ?`, qDedup); n != 2 {
		t.Fatalf("quarantine outbox rows (old PENDING + new ACCEPTED)=%d want 2", n)
	}
	if n := scalarInt(t, ctx, h.edgeSrv.Service.DB, `SELECT COUNT(*) FROM outbox WHERE dedup_key = ? AND instr(payload_json, ?) > 0`, qDedup, `"disposition":"PENDING_REVIEW"`); n != 1 {
		t.Fatalf("old PENDING quarantine outbox rows=%d want 1", n)
	}
	if n := scalarInt(t, ctx, h.edgeSrv.Service.DB, `SELECT COUNT(*) FROM outbox WHERE dedup_key = ? AND instr(payload_json, ?) > 0`, qDedup, `"disposition":"ACCEPTED"`); n != 1 {
		t.Fatalf("new ACCEPTED quarantine outbox rows=%d want 1", n)
	}

	// Decision row columns.
	if n := scalarInt(t, ctx, h.edgeSrv.Service.DB, `SELECT COUNT(*) FROM review_decisions
		WHERE decision_id = ? AND quarantine_id = ? AND sitting_id = ? AND exam_session_id = ? AND actor_id = ? AND role = 'operator'
		AND decision = 'ACCEPTED' AND reason = 'verified late answer' AND promoted_epoch = 1 AND promoted_seq = 3`,
		inAccept.DecisionID, qid, sit, sessionID, operatorID); n != 1 {
		t.Fatalf("review_decisions row mismatch count=%d want 1", n)
	}

	// Receipt rev 3: SUBMITTED final_seq 3 with all 3 hashes, immutable submission_id/epoch/submitted_at, rev 3 row + outbox.
	wantHash3 := l04CanonicalHash(t, sit, []contracts.AnswerOperation{op1, op2, op3})
	if wantHash3 == r1.AnswerHash {
		t.Fatal("hash over 3 ops unexpectedly equals hash over 2 ops")
	}
	if got := l02QueryString(t, h.edgeSrv.Service.DB, `SELECT status FROM submissions WHERE sitting_id = ?`, sit); got != "SUBMITTED" {
		t.Fatalf("post-accept status=%s want SUBMITTED", got)
	}
	if got := scalarInt(t, ctx, h.edgeSrv.Service.DB, `SELECT final_seq FROM submissions WHERE sitting_id = ?`, sit); got != 3 {
		t.Fatalf("post-accept final_seq=%d want 3", got)
	}
	if got := l02QueryString(t, h.edgeSrv.Service.DB, `SELECT answer_hash FROM submissions WHERE sitting_id = ?`, sit); got != wantHash3 {
		t.Fatalf("post-accept answer_hash=%s want %s", got, wantHash3)
	}
	if got := l02QueryString(t, h.edgeSrv.Service.DB, `SELECT submission_id || '|' || epoch || '|' || submitted_at FROM submissions WHERE sitting_id = ?`, sit); got != subID+"|1|"+subAt {
		t.Fatalf("immutable submission fields changed: %s", got)
	}
	if n := scalarInt(t, ctx, h.edgeSrv.Service.DB, `SELECT COUNT(*) FROM submission_revisions
		WHERE submission_id = ? AND revision = 3 AND cause = 'review_decision' AND actor_id = ? AND reason = 'verified late answer'
		AND status = 'SUBMITTED' AND final_seq = 3 AND answer_hash = ? AND epoch = 1 AND submitted_at = ?`,
		subID, operatorID, wantHash3, subAt); n != 1 {
		t.Fatalf("rev 3 review_decision row count=%d want 1", n)
	}
	if n := scalarInt(t, ctx, h.edgeSrv.Service.DB, `SELECT COUNT(*) FROM submission_revisions WHERE submission_id = ?`, subID); n != 3 {
		t.Fatalf("total submission_revisions=%d want 3", n)
	}
	if n := scalarInt(t, ctx, h.edgeSrv.Service.DB, `SELECT COUNT(*) FROM outbox WHERE item_type = 'receipt' AND dedup_key = ?`, "receipt:"+subID+":3"); n != 1 {
		t.Fatalf("rev 3 receipt outbox count=%d want 1", n)
	}

	// Exactly one mutation bump and one staff_audit row, and exact 3 outbox fan-out rows.
	snapAfterAccept := l04TakeSnapshot(t, h, sit)
	wantSnap := l04Snapshot{
		Decisions:   snapBeforeAccept.Decisions + 1,
		Audit:       snapBeforeAccept.Audit + 1,
		Outbox:      snapBeforeAccept.Outbox + 3,
		OutboxIndex: snapBeforeAccept.OutboxIndex + 3,
		Revisions:   snapBeforeAccept.Revisions + 1,
		Quarantine:  snapBeforeAccept.Quarantine,
		AnswerOps:   snapBeforeAccept.AnswerOps + 1,
		Mutation:    snapBeforeAccept.Mutation + 1,
	}
	if snapAfterAccept != wantSnap {
		t.Fatalf("accept snapshot delta wrong: got %+v want %+v", snapAfterAccept, wantSnap)
	}
	if n := scalarInt(t, ctx, h.edgeSrv.Service.DB, `SELECT COUNT(*) FROM staff_audit
		WHERE action = 'review_decision' AND target = ? AND actor = ? AND role = 'operator' AND reason = 'verified late answer'`, qid, operatorID); n != 1 {
		t.Fatalf("staff_audit review_decision row count=%d want 1", n)
	}

	// Detail after decision shows the single decision.
	stDet2, bodyDet2 := h.do(http.MethodGet, l04DetailURL(h, qid), nil, h.staffHeaders())
	if stDet2 != http.StatusOK {
		t.Fatalf("post-decision detail status=%d want 200", stDet2)
	}
	detAfter := decode[domain.QuarantineDetail](t, bodyDet2)
	if detAfter.Item.Disposition != "ACCEPTED" || len(detAfter.Decisions) != 1 {
		t.Fatalf("post-decision detail unexpected: %+v", detAfter)
	}
	d0 := detAfter.Decisions[0]
	if d0.DecisionID != inAccept.DecisionID || d0.Replayed || d0.Role != "operator" || d0.PromotedEpoch == nil || *d0.PromotedEpoch != 1 || d0.PromotedSeq == nil || *d0.PromotedSeq != 3 {
		t.Fatalf("detail decision entry wrong: %+v", d0)
	}

	// Replay after promotion preserves promoted pointers and writes nothing.
	replayIn := domain.ReviewDecisionInput{DecisionID: inAccept.DecisionID, Decision: "ACCEPTED", Reason: "verified late answer"}
	resRep := l04DecideOK(t, h, qid, replayIn, h.operatorHeaders())
	if !resRep.Replayed || resRep.PromotedEpoch == nil || *resRep.PromotedEpoch != 1 || resRep.PromotedSeq == nil || *resRep.PromotedSeq != 3 || resRep.CreatedAt != res.CreatedAt {
		t.Fatalf("promoted replay lost pointers or flags: %+v", resRep)
	}
	if snap := l04TakeSnapshot(t, h, sit); snap != snapAfterAccept {
		t.Fatalf("promoted replay caused writes: before=%+v after=%+v", snapAfterAccept, snap)
	}
}

func TestL04DecideRejectNonAnswerAndSlotConflict(t *testing.T) {
	h := newHarness(t, sebConfigKey)
	ctx := context.Background()

	// Part A: REJECT last pending answer -> AWAITING_REVIEW flips to SUBMITTED with unchanged hash/final_seq.
	sitR := uuid.NewString()
	codeR := "CODE-L04-REJ-" + uuid.NewString()
	provisionState(t, h, sitR, codeR, "ACTIVE")
	cR := newCandidate(t, h, sitR, "", filepath.Join(h.dir, "l04-rej.json"))
	cR.authenticate(codeR)
	cR.typeAnswer(testQuestion(1), "keep-me", true)
	rR := cR.submit()
	if rR.Status != "SUBMITTED" || rR.FinalSeq != 1 {
		t.Fatalf("sitR rev1 receipt unexpected: %+v", rR)
	}
	cR.typeAnswer(testQuestion(2), "reject-me", false)
	ackR, stR := cR.flush()
	if stR != http.StatusOK || ackR.Status != "PARTIAL_CONFLICT" {
		t.Fatalf("sitR late flush unexpected: %d %+v", stR, ackR)
	}
	qR := l02QueryString(t, h.edgeSrv.Service.DB, `SELECT quarantine_id FROM quarantine WHERE sitting_id = ? AND disposition = 'PENDING_REVIEW'`, sitR)
	if got := l02QueryString(t, h.edgeSrv.Service.DB, `SELECT status FROM submissions WHERE sitting_id = ?`, sitR); got != "AWAITING_REVIEW" {
		t.Fatalf("sitR status before reject=%s want AWAITING_REVIEW", got)
	}
	snapR0 := l04TakeSnapshot(t, h, sitR)
	resR := l04DecideOK(t, h, qR, domain.ReviewDecisionInput{DecisionID: uuid.NewString(), Decision: "REJECTED", Reason: "reject late answer"}, h.staffHeaders())
	if resR.PromotedEpoch != nil || resR.PromotedSeq != nil || resR.Decision != "REJECTED" {
		t.Fatalf("reject result must not promote: %+v", resR)
	}
	if got := l02QueryString(t, h.edgeSrv.Service.DB, `SELECT disposition FROM quarantine WHERE quarantine_id = ?`, qR); got != "REJECTED" {
		t.Fatalf("qR disposition=%s want REJECTED", got)
	}
	if n := scalarInt(t, ctx, h.edgeSrv.Service.DB, `SELECT COUNT(*) FROM answer_ops WHERE sitting_id = ?`, sitR); n != 1 {
		t.Fatalf("sitR answer_ops count=%d want 1 (no promotion on reject)", n)
	}
	if n := scalarInt(t, ctx, h.edgeSrv.Service.DB, `SELECT COUNT(*) FROM outbox WHERE item_type = 'answer_operation' AND dedup_key = ?`, sitR+"/1/2"); n != 0 {
		t.Fatalf("rejected answer emitted answer outbox rows=%d want 0", n)
	}
	if got := l02QueryString(t, h.edgeSrv.Service.DB, `SELECT status FROM submissions WHERE sitting_id = ?`, sitR); got != "SUBMITTED" {
		t.Fatalf("sitR status after reject=%s want SUBMITTED", got)
	}
	if got := l02QueryString(t, h.edgeSrv.Service.DB, `SELECT answer_hash FROM submissions WHERE sitting_id = ?`, sitR); got != rR.AnswerHash {
		t.Fatalf("sitR hash after reject changed")
	}
	if n := scalarInt(t, ctx, h.edgeSrv.Service.DB, `SELECT COUNT(*) FROM submission_revisions
		WHERE submission_id = ? AND revision = 3 AND cause = 'review_decision' AND status = 'SUBMITTED' AND final_seq = 1 AND answer_hash = ? AND submitted_at = ?`,
		rR.SubmissionID, rR.AnswerHash, rR.SubmittedAt); n != 1 {
		t.Fatalf("sitR rev 3 row count=%d want 1", n)
	}
	snapR1 := l04TakeSnapshot(t, h, sitR)
	if snapR1.Mutation != snapR0.Mutation+1 || snapR1.AnswerOps != snapR0.AnswerOps || snapR1.Revisions != snapR0.Revisions+1 || snapR1.Outbox != snapR0.Outbox+2 {
		t.Fatalf("sitR reject snapshot delta wrong: before=%+v after=%+v", snapR0, snapR1)
	}

	// Part B: two pending answers; rejecting one leaves AWAITING_REVIEW with 0 new revisions (+1 mutation); accepting the other promotes it.
	sitTwo := uuid.NewString()
	codeTwo := "CODE-L04-TWO-" + uuid.NewString()
	provisionState(t, h, sitTwo, codeTwo, "ACTIVE")
	cTwo := newCandidate(t, h, sitTwo, "", filepath.Join(h.dir, "l04-two.json"))
	cTwo.authenticate(codeTwo)
	op1Two := cTwo.typeAnswer(testQuestion(1), "base-one", true)
	rTwo := cTwo.submit()
	if rTwo.Status != "SUBMITTED" || rTwo.FinalSeq != 1 {
		t.Fatalf("sitTwo rev1 receipt unexpected: %+v", rTwo)
	}
	cTwo.typeAnswer(testQuestion(2), "late-two", false)
	opLate3 := cTwo.typeAnswer(testQuestion(3), "late-three", false)
	ackTwo, stTwo := cTwo.flush()
	if stTwo != http.StatusOK || ackTwo.Status != "PARTIAL_CONFLICT" || len(ackTwo.Conflicts) != 2 || ackTwo.AckSeq != 1 {
		t.Fatalf("sitTwo double late flush unexpected: status=%d ack=%+v", stTwo, ackTwo)
	}
	bySeq := l04PendingBySeq(t, h, sitTwo)
	if len(bySeq) != 2 || bySeq[2] == "" || bySeq[3] == "" {
		t.Fatalf("expected pending quarantine for seq 2 and 3, got %v", bySeq)
	}
	qSeq2, qSeq3 := bySeq[2], bySeq[3]
	if got := l02QueryString(t, h.edgeSrv.Service.DB, `SELECT status FROM submissions WHERE sitting_id = ?`, sitTwo); got != "AWAITING_REVIEW" {
		t.Fatalf("sitTwo status=%s want AWAITING_REVIEW", got)
	}

	snapB0 := l04TakeSnapshot(t, h, sitTwo)
	resB1 := l04DecideOK(t, h, qSeq2, domain.ReviewDecisionInput{DecisionID: uuid.NewString(), Decision: "REJECTED", Reason: "drop seq 2"}, h.staffHeaders())
	if resB1.PromotedEpoch != nil || resB1.PromotedSeq != nil {
		t.Fatalf("reject seq2 promoted something: %+v", resB1)
	}
	if got := l02QueryString(t, h.edgeSrv.Service.DB, `SELECT status FROM submissions WHERE sitting_id = ?`, sitTwo); got != "AWAITING_REVIEW" {
		t.Fatalf("sitTwo after partial reject status=%s want AWAITING_REVIEW", got)
	}
	if got := l02QueryString(t, h.edgeSrv.Service.DB, `SELECT answer_hash FROM submissions WHERE sitting_id = ?`, sitTwo); got != rTwo.AnswerHash {
		t.Fatal("sitTwo hash changed after partial reject")
	}
	snapB1 := l04TakeSnapshot(t, h, sitTwo)
	if snapB1 != (l04Snapshot{
		Decisions:   snapB0.Decisions + 1,
		Audit:       snapB0.Audit + 1,
		Outbox:      snapB0.Outbox + 1,
		OutboxIndex: snapB0.OutboxIndex + 1,
		Revisions:   snapB0.Revisions,
		Quarantine:  snapB0.Quarantine,
		AnswerOps:   snapB0.AnswerOps,
		Mutation:    snapB0.Mutation + 1,
	}) {
		t.Fatalf("partial reject snapshot delta wrong: before=%+v after=%+v", snapB0, snapB1)
	}

	resB2 := l04DecideOK(t, h, qSeq3, domain.ReviewDecisionInput{DecisionID: uuid.NewString(), Decision: "ACCEPTED", Reason: "keep seq 3"}, h.staffHeaders())
	if resB2.PromotedEpoch == nil || *resB2.PromotedEpoch != 1 || resB2.PromotedSeq == nil || *resB2.PromotedSeq != 3 {
		t.Fatalf("accept seq3 did not promote seq 3: %+v", resB2)
	}
	wantHashTwo := l04CanonicalHash(t, sitTwo, []contracts.AnswerOperation{op1Two, opLate3})
	if got := l02QueryString(t, h.edgeSrv.Service.DB, `SELECT status FROM submissions WHERE sitting_id = ?`, sitTwo); got != "SUBMITTED" {
		t.Fatalf("sitTwo final status=%s want SUBMITTED", got)
	}
	// final_seq is consecutive ack from 1: seq 2 rejected so seq 3 alone leaves final_seq at 1.
	if got := scalarInt(t, ctx, h.edgeSrv.Service.DB, `SELECT final_seq FROM submissions WHERE sitting_id = ?`, sitTwo); got != 1 {
		t.Fatalf("sitTwo final_seq=%d want 1 (consecutive gap at 2)", got)
	}
	if got := l02QueryString(t, h.edgeSrv.Service.DB, `SELECT answer_hash FROM submissions WHERE sitting_id = ?`, sitTwo); got != wantHashTwo {
		t.Fatalf("sitTwo final hash=%s want %s", got, wantHashTwo)
	}
	if got := scalarInt(t, ctx, h.edgeSrv.Service.DB, `SELECT ack_seq FROM sittings WHERE sitting_id = ?`, sitTwo); got != 1 {
		t.Fatalf("sitTwo sittings ack_seq=%d want 1", got)
	}
	if got := scalarInt(t, ctx, h.edgeSrv.Service.DB, `SELECT highest_committed_seq FROM sittings WHERE sitting_id = ?`, sitTwo); got != 3 {
		t.Fatalf("sitTwo highest_committed_seq=%d want 3", got)
	}
	if n := scalarInt(t, ctx, h.edgeSrv.Service.DB, `SELECT COUNT(*) FROM outbox WHERE item_type = 'answer_operation' AND dedup_key = ?`, sitTwo+"/1/2"); n != 0 {
		t.Fatalf("rejected seq2 emitted answer outbox rows=%d want 0", n)
	}
	if n := scalarInt(t, ctx, h.edgeSrv.Service.DB, `SELECT COUNT(*) FROM outbox WHERE item_type = 'answer_operation' AND dedup_key = ?`, sitTwo+"/1/3"); n != 1 {
		t.Fatalf("accepted seq3 answer outbox rows=%d want 1", n)
	}

	// Part C: ACCEPT event_envelope and transfer quarantine -> disposition only, no domain rows/item outbox, receipt unchanged, +1 mutation each.
	sitC := uuid.NewString()
	codeC := "CODE-L04-NONANS-" + uuid.NewString()
	provisionState(t, h, sitC, codeC, "ACTIVE")
	cC := newCandidate(t, h, sitC, "", filepath.Join(h.dir, "l04-nonans.json"))
	cC.authenticate(codeC)
	cC.typeAnswer(testQuestion(1), "ans-c", true)
	rC := cC.submit()

	evRaw := []byte(`{"event_id":"` + uuid.NewString() + `","sitting_id":"` + sitC + `","schema_version":2,"future_field":"kept verbatim"}`)
	evAck, err := h.edgeSrv.Service.IngestEvents(ctx, domain.EventBatchRequest{
		BatchID: uuid.NewString(), SittingID: sitC, ClientToken: cC.clientToken, Events: []json.RawMessage{json.RawMessage(evRaw)},
	}, cC.clientToken)
	if err != nil || len(evAck.Conflicts) != 1 || evAck.Conflicts[0].Reason != "unknown_schema_version" {
		t.Fatalf("IngestEvents unknown_schema_version ack=%+v err=%v", evAck, err)
	}
	qEv := l02QueryString(t, h.edgeSrv.Service.DB,
		`SELECT quarantine_id FROM quarantine WHERE sitting_id = ? AND record_type = 'event_envelope' AND disposition = 'PENDING_REVIEW'`, sitC)

	snapC0 := l04TakeSnapshot(t, h, sitC)
	eventsBefore := scalarInt(t, ctx, h.edgeSrv.Service.DB, `SELECT COUNT(*) FROM events WHERE sitting_id = ?`, sitC)
	evOutboxBefore := scalarInt(t, ctx, h.edgeSrv.Service.DB, `SELECT COUNT(*) FROM outbox WHERE item_type = 'event_envelope'`)
	resCEv := l04DecideOK(t, h, qEv, domain.ReviewDecisionInput{DecisionID: uuid.NewString(), Decision: "ACCEPTED", Reason: "keep event envelope"}, h.staffHeaders())
	if resCEv.PromotedEpoch != nil || resCEv.PromotedSeq != nil {
		t.Fatalf("event ACCEPT must not set promoted pointers: %+v", resCEv)
	}
	if got := l02QueryString(t, h.edgeSrv.Service.DB, `SELECT disposition FROM quarantine WHERE quarantine_id = ?`, qEv); got != "ACCEPTED" {
		t.Fatalf("qEv disposition=%s want ACCEPTED", got)
	}
	if got := scalarInt(t, ctx, h.edgeSrv.Service.DB, `SELECT COUNT(*) FROM events WHERE sitting_id = ?`, sitC); got != eventsBefore {
		t.Fatalf("event ACCEPT inserted into events table: %d want %d", got, eventsBefore)
	}
	if got := scalarInt(t, ctx, h.edgeSrv.Service.DB, `SELECT COUNT(*) FROM outbox WHERE item_type = 'event_envelope'`); got != evOutboxBefore {
		t.Fatalf("event ACCEPT emitted event outbox rows: %d want %d", got, evOutboxBefore)
	}
	snapC1 := l04TakeSnapshot(t, h, sitC)
	if snapC1.Revisions != snapC0.Revisions || snapC1.Mutation != snapC0.Mutation+1 || snapC1.Outbox != snapC0.Outbox+1 || snapC1.Decisions != snapC0.Decisions+1 {
		t.Fatalf("event ACCEPT snapshot delta wrong: before=%+v after=%+v", snapC0, snapC1)
	}
	if got := l02QueryString(t, h.edgeSrv.Service.DB, `SELECT status FROM submissions WHERE sitting_id = ?`, sitC); got != "SUBMITTED" || rC.Status != "SUBMITTED" {
		t.Fatalf("sitC receipt status changed unexpectedly: %s", got)
	}

	qTr := l04InsertQuarantine(t, h, sitC, "content_conflict", "transfer",
		"PENDING_REVIEW", map[string]any{"transfer_id": uuid.NewString(), "sitting_id": sitC, "new_epoch": 2}, "2026-12-30T04:00:00Z")
	snapCT0 := l04TakeSnapshot(t, h, sitC)
	resCTr := l04DecideOK(t, h, qTr, domain.ReviewDecisionInput{DecisionID: uuid.NewString(), Decision: "ACCEPTED", Reason: "review transfer record"}, h.operatorHeaders())
	if resCTr.PromotedEpoch != nil || resCTr.PromotedSeq != nil {
		t.Fatalf("transfer ACCEPT must not set promoted pointers: %+v", resCTr)
	}
	if got := l02QueryString(t, h.edgeSrv.Service.DB, `SELECT disposition FROM quarantine WHERE quarantine_id = ?`, qTr); got != "ACCEPTED" {
		t.Fatalf("qTr disposition=%s want ACCEPTED", got)
	}
	if n := scalarInt(t, ctx, h.edgeSrv.Service.DB, `SELECT COUNT(*) FROM transfers WHERE sitting_id = ?`, sitC); n != 0 {
		t.Fatalf("transfer quarantine ACCEPT created transfers rows=%d want 0", n)
	}
	if n := scalarInt(t, ctx, h.edgeSrv.Service.DB, `SELECT COUNT(*) FROM outbox WHERE dedup_key = ?`, "quarantine:"+qTr); n != 1 {
		t.Fatalf("transfer quarantine decision outbox rows=%d want 1", n)
	}
	snapCT1 := l04TakeSnapshot(t, h, sitC)
	if snapCT1.Revisions != snapCT0.Revisions || snapCT1.Mutation != snapCT0.Mutation+1 || snapCT1.Outbox != snapCT0.Outbox+1 {
		t.Fatalf("transfer ACCEPT snapshot delta wrong: before=%+v after=%+v", snapCT0, snapCT1)
	}

	// Part D: occupied answer slot ACCEPT -> 409 exact message and full rollback.
	sitOcc := uuid.NewString()
	codeOcc := "CODE-L04-OCC-" + uuid.NewString()
	provisionState(t, h, sitOcc, codeOcc, "ACTIVE")
	cOcc := newCandidate(t, h, sitOcc, "", filepath.Join(h.dir, "l04-occ.json"))
	cOcc.authenticate(codeOcc)
	opOcc1 := cOcc.typeAnswer(testQuestion(1), "orig-value", true)
	conflictOp := contracts.AnswerOperation{
		SittingID: sitOcc, Epoch: 1, Seq: 1, QuestionID: opOcc1.QuestionID, Value: "conflicting-value", ClientTime: contracts.UTCNow(),
	}
	ackOcc, err := h.edgeSrv.Service.IngestAnswers(ctx, contracts.AnswerBatch{
		BatchID: uuid.NewString(), SittingID: sitOcc, Epoch: 1, ClientToken: cOcc.clientToken, Operations: []contracts.AnswerOperation{conflictOp},
	}, cOcc.clientToken)
	if err != nil || ackOcc.Status != "PARTIAL_CONFLICT" || len(ackOcc.Conflicts) != 1 || ackOcc.Conflicts[0].Reason != "content_conflict" {
		t.Fatalf("occupied conflict ingest ack=%+v err=%v", ackOcc, err)
	}
	qOcc := l02QueryString(t, h.edgeSrv.Service.DB,
		`SELECT quarantine_id FROM quarantine WHERE sitting_id = ? AND disposition = 'PENDING_REVIEW' AND record_type = 'answer_operation'`, sitOcc)
	snapOcc := l04TakeSnapshot(t, h, sitOcc)
	qOccState := l04QuarantineRowState(t, h, qOcc)

	msgOcc := l04DecideErr(t, h, qOcc, domain.ReviewDecisionInput{DecisionID: uuid.NewString(), Decision: "ACCEPTED", Reason: "try overwrite"},
		h.staffHeaders(), http.StatusConflict, "CONFLICT")
	if msgOcc != "content conflict: answer slot already committed" {
		t.Fatalf("occupied slot message=%q want 'content conflict: answer slot already committed'", msgOcc)
	}
	_, errDomOcc := h.edgeSrv.Service.DecideQuarantine(ctx, qOcc,
		domain.ReviewDecisionInput{DecisionID: uuid.NewString(), Decision: "ACCEPTED", Reason: "try overwrite domain"},
		domain.StaffAuth{ID: invigilatorID, Secret: invigilatorSecret})
	if errDomOcc == nil || errDomOcc.Error() != "CONFLICT: content conflict: answer slot already committed" || domain.HTTPStatus(errDomOcc) != http.StatusConflict {
		t.Fatalf("domain occupied slot err=%v", errDomOcc)
	}
	if snap := l04TakeSnapshot(t, h, sitOcc); snap != snapOcc {
		t.Fatalf("occupied slot conflict was not rolled back: before=%+v after=%+v", snapOcc, snap)
	}
	if got := l04QuarantineRowState(t, h, qOcc); got != qOccState {
		t.Fatal("occupied slot conflict mutated quarantine row")
	}
	if got := l02QueryString(t, h.edgeSrv.Service.DB, `SELECT value FROM answer_ops WHERE sitting_id = ? AND epoch = 1 AND seq = 1`, sitOcc); got != "orig-value" {
		t.Fatalf("occupied slot original answer overwritten: %s", got)
	}

	// Part E: raw_payload sitting_id mismatch -> 409 rollback.
	sitM := uuid.NewString()
	provisionState(t, h, sitM, "CODE-L04-MIS-"+uuid.NewString(), "ACTIVE")
	rawWrongSit := l04AnswerRaw(uuid.NewString(), 1, 9, "wrong-sitting")
	qWrongSit := l04InsertQuarantine(t, h, sitM, "after_deadline", "answer_operation", "PENDING_REVIEW", rawWrongSit, "2026-12-30T04:10:00Z")
	snapWS := l04TakeSnapshot(t, h, sitM)
	qWSState := l04QuarantineRowState(t, h, qWrongSit)
	msgWS := l04DecideErr(t, h, qWrongSit, domain.ReviewDecisionInput{DecisionID: uuid.NewString(), Decision: "ACCEPTED", Reason: "mismatched sitting"},
		h.staffHeaders(), http.StatusConflict, "CONFLICT")
	if msgWS != "invalid quarantined answer payload" {
		t.Fatalf("wrong sitting message=%q want 'invalid quarantined answer payload'", msgWS)
	}
	if snap := l04TakeSnapshot(t, h, sitM); snap != snapWS || l04QuarantineRowState(t, h, qWrongSit) != qWSState {
		t.Fatal("mismatched sitting_id ACCEPT was not rolled back cleanly")
	}

	// Part F: malformed raw_payload (seq as string) -> unmarshal 409 rollback.
	rawStrSeq := l04AnswerRaw(sitM, 1, 10, "bad-seq")
	rawStrSeq["seq"] = "ten"
	qStrSeq := l04InsertQuarantine(t, h, sitM, "content_conflict", "answer_operation", "PENDING_REVIEW", rawStrSeq, "2026-12-30T04:11:00Z")
	snapSS := l04TakeSnapshot(t, h, sitM)
	qSSState := l04QuarantineRowState(t, h, qStrSeq)
	msgSS := l04DecideErr(t, h, qStrSeq, domain.ReviewDecisionInput{DecisionID: uuid.NewString(), Decision: "ACCEPTED", Reason: "malformed seq"},
		h.staffHeaders(), http.StatusConflict, "CONFLICT")
	if msgSS != "invalid quarantined answer payload" {
		t.Fatalf("string seq message=%q want 'invalid quarantined answer payload'", msgSS)
	}
	_, errDomSS := h.edgeSrv.Service.DecideQuarantine(ctx, qStrSeq,
		domain.ReviewDecisionInput{DecisionID: uuid.NewString(), Decision: "ACCEPTED", Reason: "malformed seq domain"},
		domain.StaffAuth{ID: operatorID, Secret: operatorSecret})
	if errDomSS == nil || domain.HTTPStatus(errDomSS) != http.StatusConflict {
		t.Fatalf("domain string seq err=%v want 409", errDomSS)
	}
	if snap := l04TakeSnapshot(t, h, sitM); snap != snapSS || l04QuarantineRowState(t, h, qStrSeq) != qSSState {
		t.Fatal("string seq ACCEPT was not rolled back cleanly")
	}
}

func TestL04CentralQuarantineDispositionLatticeAndAnswerHashUnion(t *testing.T) {
	h := newHarness(t, sebConfigKey)
	ctx := context.Background()

	sitQ := uuid.NewString()
	mkQ := func(qid, reason, rtype, disp, rawVal string) contracts.QuarantineRecord {
		return contracts.QuarantineRecord{
			QuarantineID:  qid,
			SittingID:     sitQ,
			Reason:        reason,
			RecordType:    rtype,
			RawPayload:    map[string]any{"sitting_id": sitQ, "seq": 7, "value": rawVal},
			QuarantinedAt: "2026-12-30T05:00:00Z",
			Disposition:   disp,
		}
	}
	sendQ := func(q contracts.QuarantineRecord) (contracts.SyncAck, string) {
		ob := uuid.NewString()
		ack := l04CentralApply(t, h, l04CentralQuarantineBatch(t, q, ob))
		return ack, ob
	}
	centralQState := func(qid string) string {
		return l02QueryString(t, h.centralStore, `SELECT disposition || '|' || raw_json FROM quarantine WHERE quarantine_id = ?`, qid)
	}
	dispositionOf := func(qid string) string {
		return l02QueryString(t, h.centralStore, `SELECT disposition FROM quarantine WHERE quarantine_id = ?`, qid)
	}

	// Lattice A: PENDING -> identical no-op -> ACCEPTED -> stale PENDING no-op -> REJECTED conflict.
	qid1 := uuid.NewString()
	ack, ob := sendQ(mkQ(qid1, "after_deadline", "answer_operation", "PENDING_REVIEW", "v1"))
	l04AssertItemAccepted(t, ack, ob)
	if got := dispositionOf(qid1); got != "PENDING_REVIEW" {
		t.Fatalf("qid1 initial disposition=%s want PENDING_REVIEW", got)
	}
	ack, ob = sendQ(mkQ(qid1, "after_deadline", "answer_operation", "PENDING_REVIEW", "v1"))
	l04AssertItemAccepted(t, ack, ob)
	if got := dispositionOf(qid1); got != "PENDING_REVIEW" {
		t.Fatalf("qid1 identical no-op changed disposition=%s", got)
	}

	ack, ob = sendQ(mkQ(qid1, "after_deadline", "answer_operation", "ACCEPTED", "v1"))
	l04AssertItemAccepted(t, ack, ob)
	if got := dispositionOf(qid1); got != "ACCEPTED" {
		t.Fatalf("qid1 PENDING->ACCEPTED disposition=%s want ACCEPTED", got)
	}
	var storedCentralQ contracts.QuarantineRecord
	if err := json.Unmarshal([]byte(l02QueryString(t, h.centralStore, `SELECT raw_json FROM quarantine WHERE quarantine_id = ?`, qid1)), &storedCentralQ); err != nil {
		t.Fatalf("unmarshal central raw_json: %v", err)
	}
	if storedCentralQ.Disposition != "ACCEPTED" {
		t.Fatalf("central raw_json disposition not updated: %+v", storedCentralQ)
	}

	// Stale PENDING after ACCEPTED is an accepted no-op, not a regression and not a conflict.
	ack, ob = sendQ(mkQ(qid1, "after_deadline", "answer_operation", "PENDING_REVIEW", "v1"))
	l04AssertItemAccepted(t, ack, ob)
	if got := dispositionOf(qid1); got != "ACCEPTED" {
		t.Fatalf("stale PENDING regressed ACCEPTED to %s", got)
	}

	stateBeforeConflict := centralQState(qid1)
	ack, ob = sendQ(mkQ(qid1, "after_deadline", "answer_operation", "REJECTED", "v1"))
	l04AssertItemConflict(t, ack, ob, "content_conflict", "quarantine:"+qid1)
	if got := dispositionOf(qid1); got != "ACCEPTED" || centralQState(qid1) != stateBeforeConflict {
		t.Fatal("ACCEPTED->REJECTED conflict modified central row")
	}

	// Identity mismatch conflicts even with identical disposition or stale-allowed direction.
	rawMismatch := mkQ(qid1, "after_deadline", "answer_operation", "ACCEPTED", "tampered-value")
	ack, ob = sendQ(rawMismatch)
	l04AssertItemConflict(t, ack, ob, "content_conflict", "quarantine:"+qid1)

	reasonMismatch := mkQ(qid1, "content_conflict", "answer_operation", "ACCEPTED", "v1")
	ack, ob = sendQ(reasonMismatch)
	l04AssertItemConflict(t, ack, ob, "content_conflict", "quarantine:"+qid1)

	typeMismatch := mkQ(qid1, "after_deadline", "event_envelope", "ACCEPTED", "v1")
	ack, ob = sendQ(typeMismatch)
	l04AssertItemConflict(t, ack, ob, "content_conflict", "quarantine:"+qid1)

	sitMismatchQ := mkQ(qid1, "after_deadline", "answer_operation", "ACCEPTED", "v1")
	sitMismatchQ.SittingID = uuid.NewString()
	ack, ob = sendQ(sitMismatchQ)
	l04AssertItemConflict(t, ack, ob, "content_conflict", "quarantine:"+qid1)

	if got := dispositionOf(qid1); got != "ACCEPTED" || centralQState(qid1) != stateBeforeConflict {
		t.Fatal("identity mismatch conflict modified target central row")
	}
	// Central conflict side-effect rows use record_type of the item (quarantine_record) and reason content_conflict.
	if n := scalarInt(t, ctx, h.centralStore, `SELECT COUNT(*) FROM quarantine WHERE reason = 'content_conflict' AND record_type = 'quarantine_record'`); n < 5 {
		t.Fatalf("central conflict quarantine side-effect rows=%d want >=5", n)
	}

	// Lattice B: PENDING -> REJECTED -> stale PENDING no-op -> ACCEPTED conflict; raw_payload change on PENDING conflicts.
	qid2 := uuid.NewString()
	ack, ob = sendQ(mkQ(qid2, "after_deadline", "answer_operation", "PENDING_REVIEW", "p2"))
	l04AssertItemAccepted(t, ack, ob)
	ack, ob = sendQ(mkQ(qid2, "after_deadline", "answer_operation", "REJECTED", "p2"))
	l04AssertItemAccepted(t, ack, ob)
	if got := dispositionOf(qid2); got != "REJECTED" {
		t.Fatalf("qid2 disposition=%s want REJECTED", got)
	}
	ack, ob = sendQ(mkQ(qid2, "after_deadline", "answer_operation", "PENDING_REVIEW", "p2"))
	l04AssertItemAccepted(t, ack, ob)
	if got := dispositionOf(qid2); got != "REJECTED" {
		t.Fatalf("qid2 stale PENDING regressed to %s", got)
	}
	ack, ob = sendQ(mkQ(qid2, "after_deadline", "answer_operation", "ACCEPTED", "p2"))
	l04AssertItemConflict(t, ack, ob, "content_conflict", "quarantine:"+qid2)
	if got := dispositionOf(qid2); got != "REJECTED" {
		t.Fatalf("qid2 REJECTED->ACCEPTED conflict changed disposition=%s", got)
	}

	qid3 := uuid.NewString()
	ack, ob = sendQ(mkQ(qid3, "after_deadline", "answer_operation", "PENDING_REVIEW", "orig-p3"))
	l04AssertItemAccepted(t, ack, ob)
	ack, ob = sendQ(mkQ(qid3, "after_deadline", "answer_operation", "PENDING_REVIEW", "changed-p3"))
	l04AssertItemConflict(t, ack, ob, "content_conflict", "quarantine:"+qid3)
	if got := dispositionOf(qid3); got != "PENDING_REVIEW" {
		t.Fatalf("qid3 changed by conflicting PENDING item: %s", got)
	}

	// New rows with terminal dispositions insert directly as terminal.
	qid4, qid5 := uuid.NewString(), uuid.NewString()
	ack, ob = sendQ(mkQ(qid4, "after_deadline", "answer_operation", "REJECTED", "direct-rej"))
	l04AssertItemAccepted(t, ack, ob)
	ack, ob = sendQ(mkQ(qid5, "after_deadline", "answer_operation", "ACCEPTED", "direct-acc"))
	l04AssertItemAccepted(t, ack, ob)
	if got := dispositionOf(qid4); got != "REJECTED" {
		t.Fatalf("direct REJECTED insert disposition=%s", got)
	}
	if got := dispositionOf(qid5); got != "ACCEPTED" {
		t.Fatalf("direct ACCEPTED insert disposition=%s", got)
	}

	// computeAnswerHashes SQL UNION: answer_ops-only sittings, receipt-only sittings, and both, plus persistence on later receipt-only batch.
	sitOpsOnly := uuid.NewString()
	sitSubOnly := uuid.NewString()
	sitBoth := uuid.NewString()
	sitReceiptLater := uuid.NewString()

	ctNow := contracts.UTCNow()
	opA1 := contracts.AnswerOperation{SittingID: sitOpsOnly, Epoch: 1, Seq: 1, QuestionID: testQuestion(1), Value: "u-a1", ClientTime: ctNow}
	opA2 := contracts.AnswerOperation{SittingID: sitOpsOnly, Epoch: 1, Seq: 2, QuestionID: testQuestion(2), Value: "u-a2", ClientTime: ctNow}
	opB1 := contracts.AnswerOperation{SittingID: sitBoth, Epoch: 1, Seq: 1, QuestionID: testQuestion(3), Value: "u-b1", ClientTime: ctNow}

	batchU1 := contracts.SyncBatch{
		SyncID:        uuid.NewString(),
		EdgeDeviceID:  "edge-l04-union",
		ExamSessionID: sessionID,
		SentAt:        ctNow,
		Items: []contracts.SyncItem{
			l04CentralAnswerItem(t, opA1),
			l04CentralAnswerItem(t, opA2),
			l04CentralAnswerItem(t, opB1),
			l04CentralReceiptItem(uuid.NewString(), sitSubOnly, "SUBMITTED", strings.Repeat("c", 64), 0),
			l04CentralReceiptItem(uuid.NewString(), sitBoth, "SUBMITTED", strings.Repeat("e", 64), 1),
		},
	}
	ackU1 := l04CentralApply(t, h, batchU1)
	if len(ackU1.AcceptedOutboxIDs) != 5 || len(ackU1.Conflicts) != 0 {
		t.Fatalf("U1 batch accepted=%d conflicts=%+v want 5 accepted 0 conflicts", len(ackU1.AcceptedOutboxIDs), ackU1.Conflicts)
	}
	wantHashOpsOnly := l04CanonicalHash(t, sitOpsOnly, []contracts.AnswerOperation{opA1, opA2})
	wantHashBoth := l04CanonicalHash(t, sitBoth, []contracts.AnswerOperation{opB1})
	wantHashSubOnly := l04CanonicalHash(t, sitSubOnly, nil)
	if got := ackU1.AnswerHashes[sitOpsOnly]; got != wantHashOpsOnly {
		t.Fatalf("U1 answer_hashes missing/wrong for answer_ops-only sitting: got %q want %q (all=%v)", got, wantHashOpsOnly, ackU1.AnswerHashes)
	}
	if got := ackU1.AnswerHashes[sitBoth]; got != wantHashBoth || got == strings.Repeat("e", 64) {
		t.Fatalf("U1 answer_hashes for both sitting=%q want computed %q (not receipt's stored hash)", got, wantHashBoth)
	}
	if got := ackU1.AnswerHashes[sitSubOnly]; got != wantHashSubOnly || len(got) != 64 {
		t.Fatalf("U1 answer_hashes for receipt-only sitting=%q want %q", got, wantHashSubOnly)
	}

	// Later batch carries ONLY a receipt for an unrelated sitting: answer_ops-only sitting hash must still be computed and present.
	batchU2 := contracts.SyncBatch{
		SyncID:        uuid.NewString(),
		EdgeDeviceID:  "edge-l04-union",
		ExamSessionID: sessionID,
		SentAt:        contracts.UTCNow(),
		Items: []contracts.SyncItem{
			l04CentralReceiptItem(uuid.NewString(), sitReceiptLater, "SUBMITTED", strings.Repeat("f", 64), 3),
		},
	}
	ackU2 := l04CentralApply(t, h, batchU2)
	if len(ackU2.AcceptedOutboxIDs) != 1 || len(ackU2.Conflicts) != 0 {
		t.Fatalf("U2 receipt-only batch unexpected ack: %+v", ackU2)
	}
	if got := ackU2.AnswerHashes[sitOpsOnly]; got != wantHashOpsOnly {
		t.Fatalf("receipt-only batch dropped answer_ops-only sitting hash: got %q want %q", got, wantHashOpsOnly)
	}
	if got := ackU2.AnswerHashes[sitBoth]; got != wantHashBoth {
		t.Fatalf("receipt-only batch changed both-sitting hash: got %q want %q", got, wantHashBoth)
	}
	if got := ackU2.AnswerHashes[sitReceiptLater]; got != l04CanonicalHash(t, sitReceiptLater, nil) {
		t.Fatalf("receipt-only batch missing new receipt-only sitting hash: got %q", got)
	}
}

func TestL04EdgeToCentralEndToEndReviewAndLateArrival(t *testing.T) {
	h := newHarness(t, sebConfigKey)
	ctx := context.Background()

	sit := uuid.NewString()
	code := "CODE-L04-E2E-" + uuid.NewString()
	provisionState(t, h, sit, code, "ACTIVE")
	c := newCandidate(t, h, sit, "", filepath.Join(h.dir, "l04-e2e.json"))
	c.authenticate(code)
	op1 := c.typeAnswer(testQuestion(1), "e2e-one", true)
	op2 := c.typeAnswer(testQuestion(2), "e2e-two", true)
	r1 := c.submit()
	if r1.Status != "SUBMITTED" || r1.FinalSeq != 2 {
		t.Fatalf("e2e rev1 receipt unexpected: %+v", r1)
	}

	// Sync initial committed answers and rev1 receipt to central first.
	l04DrainEdge(t, h)
	if got := l02QueryString(t, h.centralStore, `SELECT status FROM submissions WHERE sitting_id = ?`, sit); got != "SUBMITTED" {
		t.Fatalf("central initial status=%s want SUBMITTED", got)
	}
	if got := l02QueryString(t, h.centralStore, `SELECT answer_hash FROM submissions WHERE sitting_id = ?`, sit); got != r1.AnswerHash {
		t.Fatalf("central initial hash=%s want %s", got, r1.AnswerHash)
	}
	if got := l02QueryString(t, h.edgeSrv.Service.DB, `SELECT answer_hash FROM central_hashes WHERE sitting_id = ?`, sit); got != r1.AnswerHash {
		t.Fatalf("edge central_hashes after initial drain=%s want %s", got, r1.AnswerHash)
	}

	// Late answer after submit -> edge quarantine + AWAITING_REVIEW receipt rev2, then sync to central.
	op3 := c.typeAnswer(testQuestion(3), "e2e-late-three", false)
	ack, stAck := c.flush()
	if stAck != http.StatusOK || ack.Status != "PARTIAL_CONFLICT" || len(ack.Conflicts) != 1 || ack.Conflicts[0].Seq != 3 || ack.Conflicts[0].Reason != "after_deadline" {
		t.Fatalf("e2e late flush unexpected: status=%d ack=%+v", stAck, ack)
	}
	qid := l02QueryString(t, h.edgeSrv.Service.DB,
		`SELECT quarantine_id FROM quarantine WHERE sitting_id = ? AND disposition = 'PENDING_REVIEW' AND record_type = 'answer_operation'`, sit)
	l04DrainEdge(t, h)
	if got := l02QueryString(t, h.centralStore, `SELECT disposition FROM quarantine WHERE quarantine_id = ?`, qid); got != "PENDING_REVIEW" {
		t.Fatalf("central quarantine disposition before decision=%s want PENDING_REVIEW", got)
	}
	if got := l02QueryString(t, h.centralStore, `SELECT status FROM submissions WHERE sitting_id = ?`, sit); got != "AWAITING_REVIEW" {
		t.Fatalf("central status before decision=%s want AWAITING_REVIEW", got)
	}
	if n := scalarInt(t, ctx, h.centralStore, `SELECT COUNT(*) FROM submission_revisions WHERE submission_id = ? AND revision = 2 AND status = 'AWAITING_REVIEW'`, r1.SubmissionID); n != 1 {
		t.Fatalf("central rev 2 row count=%d want 1", n)
	}

	// Staff ACCEPT on edge promotes seq 3 and refreshes edge receipt to rev3 SUBMITTED.
	res := l04DecideOK(t, h, qid, domain.ReviewDecisionInput{DecisionID: uuid.NewString(), Decision: "ACCEPTED", Reason: "verified late e2e answer"}, h.staffHeaders())
	if res.PromotedEpoch == nil || *res.PromotedEpoch != 1 || res.PromotedSeq == nil || *res.PromotedSeq != 3 {
		t.Fatalf("e2e promotion pointers wrong: %+v", res)
	}
	wantHash3 := l04CanonicalHash(t, sit, []contracts.AnswerOperation{op1, op2, op3})
	if got := l02QueryString(t, h.edgeSrv.Service.DB, `SELECT status FROM submissions WHERE sitting_id = ?`, sit); got != "SUBMITTED" {
		t.Fatalf("edge post-decision status=%s want SUBMITTED", got)
	}
	if got := l02QueryString(t, h.edgeSrv.Service.DB, `SELECT answer_hash FROM submissions WHERE sitting_id = ?`, sit); got != wantHash3 {
		t.Fatalf("edge post-decision hash=%s want %s", got, wantHash3)
	}

	// Inject an additional undelivered stale PENDING copy of the quarantine_record into edge outbox so a
	// stale PENDING item travels alongside (and regardless of ordering with) the ACCEPTED copy.
	// Reuse the exact stored RawPayload/identity so central raw_key identity matches byte-for-byte.
	var storedQRaw string
	if err := h.edgeSrv.Service.DB.QueryRowContext(ctx, `SELECT raw_json FROM quarantine WHERE quarantine_id = ?`, qid).Scan(&storedQRaw); err != nil {
		t.Fatalf("read stored quarantine raw_json: %v", err)
	}
	var staleQ contracts.QuarantineRecord
	if err := json.Unmarshal([]byte(storedQRaw), &staleQ); err != nil {
		t.Fatalf("unmarshal stored quarantine: %v", err)
	}
	staleQ.Disposition = "PENDING_REVIEW"
	staleJSON := l04JSON(t, staleQ)
	if _, err := h.edgeSrv.Service.DB.ExecContext(ctx, `INSERT INTO outbox
		(outbox_id, exam_session_id, item_type, dedup_key, payload_json, created_at)
		VALUES (?, ?, 'quarantine_record', ?, ?, ?)`,
		uuid.NewString(), sessionID, "quarantine:"+qid, staleJSON, contracts.UTCNow()); err != nil {
		t.Fatalf("insert stale PENDING outbox copy: %v", err)
	}

	l04DrainEdge(t, h)

	// Central monotonic lattice converged to ACCEPTED despite stale PENDING in flight.
	if got := l02QueryString(t, h.centralStore, `SELECT disposition FROM quarantine WHERE quarantine_id = ?`, qid); got != "ACCEPTED" {
		t.Fatalf("central quarantine disposition after sync=%s want ACCEPTED", got)
	}
	// Promoted answer_ops row exists on central (seq 3 promoted, seq 1 and 2 intact).
	if n := scalarInt(t, ctx, h.centralStore, `SELECT COUNT(*) FROM answer_ops WHERE sitting_id = ?`, sit); n != 3 {
		t.Fatalf("central answer_ops count=%d want 3", n)
	}
	if got := l02QueryString(t, h.centralStore, `SELECT value FROM answer_ops WHERE sitting_id = ? AND epoch = 1 AND seq = 3`, sit); got != "e2e-late-three" {
		t.Fatalf("central promoted seq3 value=%s want 'e2e-late-three'", got)
	}
	if got := l02QueryString(t, h.centralStore, `SELECT value FROM answer_ops WHERE sitting_id = ? AND epoch = 1 AND seq = 1`, sit); got != "e2e-one" {
		t.Fatalf("central seq1 value=%s want 'e2e-one'", got)
	}
	// Central submission receipt matches edge rev3 SUBMITTED receipt (immutable identity fields + hash/final_seq/status).
	if got := l02QueryString(t, h.centralStore, `SELECT submission_id || '|' || epoch || '|' || final_seq || '|' || status || '|' || answer_hash || '|' || submitted_at FROM submissions WHERE sitting_id = ?`, sit); got != r1.SubmissionID+"|1|3|SUBMITTED|"+wantHash3+"|"+r1.SubmittedAt {
		t.Fatalf("central submission receipt mismatch: %s", got)
	}
	// Central's own computed answer hash (from UNION over central answer_ops) matches edge receipt hash and was recorded on edge.
	if got := l02QueryString(t, h.edgeSrv.Service.DB, `SELECT answer_hash FROM central_hashes WHERE sitting_id = ?`, sit); got != wantHash3 {
		t.Fatalf("edge central_hashes after final drain=%s want %s", got, wantHash3)
	}
	// Every outbox row on edge, including all quarantine copies, is marked delivered.
	if n := scalarInt(t, ctx, h.edgeSrv.Service.DB, `SELECT COUNT(*) FROM outbox WHERE delivered_at IS NULL`); n != 0 {
		t.Fatalf("edge pending outbox after drain=%d want 0", n)
	}
	if n := scalarInt(t, ctx, h.edgeSrv.Service.DB, `SELECT COUNT(*) FROM outbox WHERE dedup_key = ? AND delivered_at IS NULL`, "quarantine:"+qid); n != 0 {
		t.Fatalf("undelivered quarantine outbox copies=%d want 0", n)
	}
}
