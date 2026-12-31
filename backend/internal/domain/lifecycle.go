package domain

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
)

type SittingLifecycleResult struct {
	SittingID     string  `json:"sitting_id"`
	ExamSessionID string  `json:"exam_session_id"`
	FromState     string  `json:"from_state"`
	State         string  `json:"state"`
	DeadlineAt    *string `json:"deadline_at"`
	ServerTime    string  `json:"server_time"`
}

func validateStaffReason(reason string) (string, error) {
	trimmed := strings.TrimSpace(reason)
	if trimmed == "" || utf8.RuneCountInString(trimmed) > 2000 {
		return "", newError(CodeInvalidInput, "reason is required")
	}
	return trimmed, nil
}

func allowedTransition(from, to string) bool {
	if from == to {
		return false
	}
	switch from {
	case "SCHEDULED":
		return to == "CHECKING" || to == "ACTIVE" || to == "CANCELLED"
	case "CHECKING":
		return to == "ACTIVE" || to == "CANCELLED"
	case "ACTIVE":
		return to == "SUSPENDED" || to == "TIME_EXPIRED" || to == "SUBMITTED" || to == "TERMINATED"
	case "SUSPENDED":
		return to == "ACTIVE" || to == "TIME_EXPIRED" || to == "SUBMITTED" || to == "TERMINATED"
	case "TIME_EXPIRED":
		return to == "SUBMITTED" || to == "TERMINATED"
	default:
		return false
	}
}

func (s *Service) transitionSittingTx(ctx context.Context, tx *sql.Tx, sittingID, to, actorType, actorID, reason, now string, autoFinalizeAt *string) (Sitting, error) {
	st, err := s.getSitting(ctx, tx, sittingID)
	if err != nil {
		return Sitting{}, err
	}
	if st.State == to || !allowedTransition(st.State, to) {
		return Sitting{}, newError(CodeConflict, "invalid sitting state transition")
	}
	if _, err := tx.ExecContext(ctx, `UPDATE sittings SET state = ?, updated_at = ? WHERE sitting_id = ?`, to, now, sittingID); err != nil {
		return Sitting{}, err
	}
	var auto any
	if to == "TIME_EXPIRED" && autoFinalizeAt != nil {
		auto = *autoFinalizeAt
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO sitting_state_meta (sitting_id, exam_session_id, entered_at, auto_finalize_at)
		VALUES (?, ?, ?, ?)
		ON CONFLICT(sitting_id) DO UPDATE SET exam_session_id = excluded.exam_session_id, entered_at = excluded.entered_at, auto_finalize_at = excluded.auto_finalize_at`,
		st.SittingID, st.ExamSessionID, now, auto); err != nil {
		return Sitting{}, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO sitting_transitions
		(transition_id, sitting_id, exam_session_id, from_state, to_state, actor_type, actor_id, reason, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		uuid.NewString(), st.SittingID, st.ExamSessionID, st.State, to, actorType, actorID, reason, now); err != nil {
		return Sitting{}, err
	}
	st.State = to
	return st, nil
}

func (s *Service) provisionSittingTx(ctx context.Context, tx *sql.Tx, sittingID, sittingCode, sessionID, institutionID, clientToken, deadline, initialState, now string) (Sitting, error) {
	if sittingID == "" || sessionID == "" || institutionID == "" || clientToken == "" {
		return Sitting{}, newError(CodeInvalidInput, "sitting_id, exam_session_id, institution_id and client_token are required")
	}
	switch initialState {
	case "SCHEDULED", "CHECKING", "ACTIVE":
	default:
		return Sitting{}, newError(CodeInvalidInput, "invalid initial sitting state")
	}
	var closedOne int
	err := tx.QueryRowContext(ctx, `SELECT 1 FROM session_closures WHERE exam_session_id = ?`, sessionID).Scan(&closedOne)
	if err == nil {
		return Sitting{}, newError(CodeAlreadyClosed, "exam session is closed")
	}
	if err != sql.ErrNoRows {
		return Sitting{}, err
	}
	_, err = tx.ExecContext(ctx, `
		INSERT INTO sittings (sitting_id, sitting_code, exam_session_id, institution_id, state, client_token,
			active_epoch, ack_seq, highest_committed_seq, deadline_at, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, 1, 0, 0, ?, ?, ?)`,
		sittingID, nullString(sittingCode), sessionID, institutionID, initialState, clientToken, nullString(deadline), now, now)
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE constraint failed") {
			return Sitting{}, newError(CodeConflict, "sitting already exists")
		}
		return Sitting{}, fmt.Errorf("provision sitting: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO session_assessment_class (exam_session_id, assessment_class, created_at)
		VALUES (?, 'MOCK', ?)
		ON CONFLICT (exam_session_id) DO NOTHING`, sessionID, now); err != nil {
		return Sitting{}, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO sitting_state_meta (sitting_id, exam_session_id, entered_at, auto_finalize_at)
		VALUES (?, ?, ?, NULL)`, sittingID, sessionID, now); err != nil {
		return Sitting{}, err
	}
	return Sitting{
		SittingID: sittingID, ExamSessionID: sessionID, InstitutionID: institutionID,
		State: initialState, ClientToken: clientToken, ActiveEpoch: 1,
		DeadlineAt: nullable(deadline),
	}, nil
}

func (s *Service) checkStaffSittingScopeTx(ctx context.Context, tx *sql.Tx, auth StaffAuth, st Sitting, roles ...string) (string, error) {
	if err := s.verifyStaff(auth, st.InstitutionID, roles...); err != nil {
		return "", err
	}
	role := RoleOperator
	if acct, ok := s.StaffCredentials[auth.ID]; ok && acct.Role != "" {
		role = acct.Role
	}
	return role, nil
}

func (s *Service) bumpMutationTx(ctx context.Context, tx *sql.Tx, sittingID, examSessionID, now string) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO sitting_health
		(sitting_id, exam_session_id, mutation_seq, last_mutation_at, updated_at)
		VALUES (?, ?, 1, ?, ?)
		ON CONFLICT(sitting_id) DO UPDATE SET
			exam_session_id = excluded.exam_session_id,
			mutation_seq = sitting_health.mutation_seq + 1,
			last_mutation_at = excluded.last_mutation_at,
			updated_at = excluded.updated_at`,
		sittingID, examSessionID, now, now)
	return err
}

func lifecycleResult(st Sitting, fromState, now string) SittingLifecycleResult {
	return SittingLifecycleResult{
		SittingID:     st.SittingID,
		ExamSessionID: st.ExamSessionID,
		FromState:     fromState,
		State:         st.State,
		DeadlineAt:    st.DeadlineAt,
		ServerTime:    now,
	}
}

func (s *Service) lifecycleCommand(ctx context.Context, sittingID string, auth StaffAuth, reason, action, to string, roles []string, allowedFrom map[string]bool, autoFinalizeAt *string) (SittingLifecycleResult, error) {
	trimmed, err := validateStaffReason(reason)
	if err != nil {
		return SittingLifecycleResult{}, err
	}
	if err := s.verifyStaff(auth, "", roles...); err != nil {
		return SittingLifecycleResult{}, err
	}
	now := s.Now()
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return SittingLifecycleResult{}, err
	}
	defer tx.Rollback()
	st, err := s.getSitting(ctx, tx, sittingID)
	if err != nil {
		return SittingLifecycleResult{}, err
	}
	role, err := s.checkStaffSittingScopeTx(ctx, tx, auth, st, roles...)
	if err != nil {
		return SittingLifecycleResult{}, err
	}
	if closed, err := s.isSessionClosedTx(ctx, tx, st.ExamSessionID); err != nil {
		return SittingLifecycleResult{}, err
	} else if closed {
		return SittingLifecycleResult{}, newError(CodeAlreadyClosed, "exam session is closed")
	}
	if len(allowedFrom) > 0 && !allowedFrom[st.State] {
		return SittingLifecycleResult{}, newError(CodeConflict, "invalid sitting state for action")
	}
	fromState := st.State
	st2, err := s.transitionSittingTx(ctx, tx, sittingID, to, "staff", auth.ID, trimmed, now, autoFinalizeAt)
	if err != nil {
		return SittingLifecycleResult{}, err
	}
	if err := s.auditStaffTx(ctx, tx, auth.ID, role, action, sittingID, trimmed, now); err != nil {
		return SittingLifecycleResult{}, err
	}
	if err := tx.Commit(); err != nil {
		return SittingLifecycleResult{}, err
	}
	return lifecycleResult(st2, fromState, now), nil
}

func (s *Service) PauseSittingByStaff(ctx context.Context, sittingID string, auth StaffAuth, reason string) (SittingLifecycleResult, error) {
	return s.lifecycleCommand(ctx, sittingID, auth, reason, "pause_sitting", "SUSPENDED", []string{RoleInvigilator}, map[string]bool{"ACTIVE": true}, nil)
}

func (s *Service) ResumeSittingByStaff(ctx context.Context, sittingID string, auth StaffAuth, reason string) (SittingLifecycleResult, error) {
	return s.lifecycleCommand(ctx, sittingID, auth, reason, "resume_sitting", "ACTIVE", []string{RoleInvigilator}, map[string]bool{"SUSPENDED": true}, nil)
}

func (s *Service) TerminateSittingByStaff(ctx context.Context, sittingID string, auth StaffAuth, reason string) (SittingLifecycleResult, error) {
	return s.lifecycleCommand(ctx, sittingID, auth, reason, "terminate_sitting", "TERMINATED", []string{RoleInvigilator}, map[string]bool{"ACTIVE": true, "SUSPENDED": true, "TIME_EXPIRED": true}, nil)
}

func (s *Service) CancelSittingByStaff(ctx context.Context, sittingID string, auth StaffAuth, reason string) (SittingLifecycleResult, error) {
	return s.lifecycleCommand(ctx, sittingID, auth, reason, "cancel_sitting", "CANCELLED", []string{RoleInvigilator}, map[string]bool{"SCHEDULED": true, "CHECKING": true}, nil)
}

func (s *Service) ActivateSittingByStaff(ctx context.Context, sittingID string, auth StaffAuth, reason string) (SittingLifecycleResult, error) {
	return s.lifecycleCommand(ctx, sittingID, auth, reason, "activate_sitting", "ACTIVE", []string{RoleInvigilator}, map[string]bool{"SCHEDULED": true, "CHECKING": true}, nil)
}

func (s *Service) ExpireSittingByStaff(ctx context.Context, sittingID string, auth StaffAuth, reason string, autoFinalizeAt *string) (SittingLifecycleResult, error) {
	trimmed, err := validateStaffReason(reason)
	if err != nil {
		return SittingLifecycleResult{}, err
	}
	var normalizedAuto *string
	if autoFinalizeAt != nil {
		t, err := time.Parse(time.RFC3339Nano, *autoFinalizeAt)
		if err != nil {
			return SittingLifecycleResult{}, newError(CodeInvalidInput, "invalid auto_finalize_at")
		}
		v := t.UTC().Format(time.RFC3339Nano)
		normalizedAuto = &v
	}
	if err := s.verifyStaff(auth, "", RoleInvigilator, RoleOperator); err != nil {
		return SittingLifecycleResult{}, err
	}
	now := s.Now()
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return SittingLifecycleResult{}, err
	}
	defer tx.Rollback()
	st, err := s.getSitting(ctx, tx, sittingID)
	if err != nil {
		return SittingLifecycleResult{}, err
	}
	role, err := s.checkStaffSittingScopeTx(ctx, tx, auth, st, RoleInvigilator, RoleOperator)
	if err != nil {
		return SittingLifecycleResult{}, err
	}
	if closed, err := s.isSessionClosedTx(ctx, tx, st.ExamSessionID); err != nil {
		return SittingLifecycleResult{}, err
	} else if closed {
		return SittingLifecycleResult{}, newError(CodeAlreadyClosed, "exam session is closed")
	}
	if st.State != "ACTIVE" && st.State != "SUSPENDED" {
		return SittingLifecycleResult{}, newError(CodeConflict, "invalid sitting state for action")
	}
	fromState := st.State
	st2, err := s.transitionSittingTx(ctx, tx, sittingID, "TIME_EXPIRED", "staff", auth.ID, trimmed, now, normalizedAuto)
	if err != nil {
		return SittingLifecycleResult{}, err
	}
	if err := s.auditStaffTx(ctx, tx, auth.ID, role, "expire_sitting", sittingID, trimmed, now); err != nil {
		return SittingLifecycleResult{}, err
	}
	if err := tx.Commit(); err != nil {
		return SittingLifecycleResult{}, err
	}
	return lifecycleResult(st2, fromState, now), nil
}
