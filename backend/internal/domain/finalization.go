package domain

import (
	"context"
	"time"

	"github.com/google/uuid"
)

func (s *Service) GrantTimeByStaff(ctx context.Context, sittingID string, auth StaffAuth, extendSeconds int, reason string) (SittingLifecycleResult, error) {
	trimmed, err := validateStaffReason(reason)
	if err != nil {
		return SittingLifecycleResult{}, err
	}
	if extendSeconds < 1 || extendSeconds > 3600 {
		return SittingLifecycleResult{}, newError(CodeInvalidInput, "extend_seconds must be between 1 and 3600")
	}
	if err := s.verifyStaff(auth, "", RoleInvigilator); err != nil {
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
	role, err := s.checkStaffSittingScopeTx(ctx, tx, auth, st, RoleInvigilator)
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
	nowT, err := time.Parse(time.RFC3339Nano, now)
	if err != nil {
		return SittingLifecycleResult{}, err
	}
	baseT := nowT
	var oldDeadline any
	if st.DeadlineAt != nil && *st.DeadlineAt != "" {
		deadlineT, err := time.Parse(time.RFC3339Nano, *st.DeadlineAt)
		if err != nil {
			return SittingLifecycleResult{}, err
		}
		oldDeadline = *st.DeadlineAt
		if deadlineT.After(nowT) {
			baseT = deadlineT
		}
	}
	newDeadlineT := baseT.Add(time.Duration(extendSeconds) * time.Second)
	newDeadlineStr := newDeadlineT.UTC().Format(time.RFC3339Nano)
	if _, err := tx.ExecContext(ctx, `UPDATE sittings SET deadline_at = ?, updated_at = ? WHERE sitting_id = ?`, newDeadlineStr, now, sittingID); err != nil {
		return SittingLifecycleResult{}, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO time_grants
		(grant_id, sitting_id, exam_session_id, staff_id, role, extend_seconds, old_deadline_at, new_deadline_at, reason, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		uuid.NewString(), st.SittingID, st.ExamSessionID, auth.ID, role, extendSeconds, oldDeadline, newDeadlineStr, trimmed, now); err != nil {
		return SittingLifecycleResult{}, err
	}
	if err := s.auditStaffTx(ctx, tx, auth.ID, role, "grant_time", sittingID, trimmed, now); err != nil {
		return SittingLifecycleResult{}, err
	}
	if err := tx.Commit(); err != nil {
		return SittingLifecycleResult{}, err
	}
	return SittingLifecycleResult{
		SittingID:     st.SittingID,
		ExamSessionID: st.ExamSessionID,
		FromState:     st.State,
		State:         st.State,
		DeadlineAt:    &newDeadlineStr,
		ServerTime:    now,
	}, nil
}
