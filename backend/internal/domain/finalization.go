package domain

import (
	"context"
	"database/sql"
	"errors"
	"sort"
	"strings"
	"time"

	"apex/backend/internal/contracts"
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

func (s *Service) commitSubmission(ctx context.Context, tx *sql.Tx, st Sitting, submissionID string, epoch, finalSeq int64, actorType, actorID, cause, reason, now string) (contracts.Receipt, error) {
	ops, err := s.committedOps(ctx, tx, st.SittingID)
	if err != nil {
		return contracts.Receipt{}, err
	}
	hash, _, err := contracts.CanonicalAnswerHash(st.SittingID, ops)
	if err != nil {
		return contracts.Receipt{}, err
	}
	var pending int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM quarantine WHERE sitting_id = ? AND disposition = 'PENDING_REVIEW' AND record_type = 'answer_operation'`, st.SittingID).Scan(&pending); err != nil {
		return contracts.Receipt{}, err
	}
	status := "SUBMITTED"
	if pending > 0 {
		status = "AWAITING_REVIEW"
	}
	transitionReason := reason
	if strings.TrimSpace(transitionReason) == "" {
		transitionReason = "domain finalize"
	}
	st2, err := s.transitionSittingTx(ctx, tx, st.SittingID, "SUBMITTED", actorType, actorID, transitionReason, now, nil)
	if err != nil {
		return contracts.Receipt{}, err
	}
	st = st2
	receipt := contracts.Receipt{
		SubmissionID: submissionID,
		SittingID:    st.SittingID,
		Epoch:        epoch,
		FinalSeq:     finalSeq,
		AnswerHash:   hash,
		SubmittedAt:  now,
		Status:       status,
		Revision:     1,
	}
	if err := s.V.Validate("receipt", receipt); err != nil {
		return contracts.Receipt{}, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO submissions
		(submission_id, sitting_id, epoch, final_seq, answer_hash, status, submitted_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)`,
		receipt.SubmissionID, receipt.SittingID, receipt.Epoch, receipt.FinalSeq,
		receipt.AnswerHash, receipt.Status, receipt.SubmittedAt); err != nil {
		return contracts.Receipt{}, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO submission_revisions
		(submission_id, revision, sitting_id, epoch, final_seq, answer_hash, status, submitted_at, cause, actor_id, reason, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		receipt.SubmissionID, 1, receipt.SittingID, receipt.Epoch, receipt.FinalSeq,
		receipt.AnswerHash, receipt.Status, receipt.SubmittedAt, cause, actorID, reason, now); err != nil {
		return contracts.Receipt{}, err
	}
	if err := outboxTx(ctx, tx, st.ExamSessionID, st.SittingID, "receipt", "receipt:"+receipt.SubmissionID, receipt, now); err != nil {
		return contracts.Receipt{}, err
	}
	if err := s.bumpMutationTx(ctx, tx, st.SittingID, st.ExamSessionID, now); err != nil {
		return contracts.Receipt{}, err
	}
	return receipt, nil
}

func (s *Service) FinalizeByStaff(ctx context.Context, sittingID string, auth StaffAuth, reason string) (contracts.Receipt, error) {
	trimmed, err := validateStaffReason(reason)
	if err != nil {
		return contracts.Receipt{}, err
	}
	if err := s.verifyStaff(auth, "", RoleInvigilator, RoleOperator); err != nil {
		return contracts.Receipt{}, err
	}
	now := s.Now()
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return contracts.Receipt{}, err
	}
	defer tx.Rollback()
	st, err := s.getSitting(ctx, tx, sittingID)
	if err != nil {
		return contracts.Receipt{}, err
	}
	role, err := s.checkStaffSittingScopeTx(ctx, tx, auth, st, RoleInvigilator, RoleOperator)
	if err != nil {
		return contracts.Receipt{}, err
	}
	if closed, err := s.isSessionClosedTx(ctx, tx, st.ExamSessionID); err != nil {
		return contracts.Receipt{}, err
	} else if closed {
		return contracts.Receipt{}, newError(CodeAlreadyClosed, "exam session is closed")
	}
	if st.State == "SUBMITTED" {
		existing, err := s.getReceipt(ctx, tx, sittingID)
		if err != nil {
			return contracts.Receipt{}, err
		}
		if existing != nil {
			if err := tx.Commit(); err != nil {
				return contracts.Receipt{}, err
			}
			return *existing, nil
		}
		return contracts.Receipt{}, newError(CodeConflict, "sitting is SUBMITTED without a receipt")
	}
	if st.State != "ACTIVE" && st.State != "SUSPENDED" && st.State != "TIME_EXPIRED" {
		return contracts.Receipt{}, newError(CodeConflict, "sitting is not finalizable in state "+st.State)
	}
	seqs, err := s.committedSeqs(ctx, tx, sittingID)
	if err != nil {
		return contracts.Receipt{}, err
	}
	finalSeq := consecutiveAck(seqs)
	receipt, err := s.commitSubmission(ctx, tx, st, uuid.NewString(), st.ActiveEpoch, finalSeq, "staff", auth.ID, "staff_finalize", trimmed, now)
	if err != nil {
		return contracts.Receipt{}, err
	}
	if err := s.auditStaffTx(ctx, tx, auth.ID, role, "finalize_sitting", sittingID, trimmed, now); err != nil {
		return contracts.Receipt{}, err
	}
	if err := tx.Commit(); err != nil {
		return contracts.Receipt{}, err
	}
	return receipt, nil
}

type DeadlineSweepReport struct {
	ExpiredSittingIDs   []string `json:"expired_sitting_ids"`
	FinalizedSittingIDs []string `json:"finalized_sitting_ids"`
}

func (s *Service) ProcessDueDeadlines(ctx context.Context) (DeadlineSweepReport, error) {
	report := DeadlineSweepReport{ExpiredSittingIDs: []string{}, FinalizedSittingIDs: []string{}}
	nowStr := s.Now()
	nowT, err := time.Parse(time.RFC3339Nano, nowStr)
	if err != nil {
		return report, err
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT sitting_id FROM sittings WHERE state IN ('ACTIVE', 'SUSPENDED', 'TIME_EXPIRED') ORDER BY sitting_id`)
	if err != nil {
		return report, err
	}
	var candidates []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return report, err
		}
		candidates = append(candidates, id)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return report, err
	}
	if err := rows.Close(); err != nil {
		return report, err
	}

	for _, sittingID := range candidates {
		var expired, finalized bool
		err := func() error {
			tx, err := s.DB.BeginTx(ctx, nil)
			if err != nil {
				return err
			}
			defer tx.Rollback()
			st, err := s.getSitting(ctx, tx, sittingID)
			if err != nil {
				var de *Error
				if errors.As(err, &de) && de.Code == CodeNotFound {
					return nil
				}
				return err
			}
			closed, err := s.isSessionClosedTx(ctx, tx, st.ExamSessionID)
			if err != nil {
				return err
			}
			if closed {
				return nil
			}
			if (st.State == "ACTIVE" || st.State == "SUSPENDED") && st.DeadlineAt != nil && *st.DeadlineAt != "" {
				deadlineT, err := time.Parse(time.RFC3339Nano, *st.DeadlineAt)
				if err != nil {
					return err
				}
				if !nowT.Before(deadlineT) {
					autoAt := nowStr
					if s.FinalizeDelay > 0 {
						autoAt = nowT.Add(s.FinalizeDelay).UTC().Format(time.RFC3339Nano)
					}
					if _, err := s.transitionSittingTx(ctx, tx, sittingID, "TIME_EXPIRED", "system", "deadline-sweep", "deadline reached", nowStr, &autoAt); err != nil {
						return err
					}
					st.State = "TIME_EXPIRED"
					expired = true
				}
			}
			if st.State == "TIME_EXPIRED" {
				var autoFinalizeAt sql.NullString
				err := tx.QueryRowContext(ctx, `SELECT auto_finalize_at FROM sitting_state_meta WHERE sitting_id = ?`, sittingID).Scan(&autoFinalizeAt)
				if err != nil && err != sql.ErrNoRows {
					return err
				}
				if err == nil && autoFinalizeAt.Valid && autoFinalizeAt.String != "" {
					autoT, err := time.Parse(time.RFC3339Nano, autoFinalizeAt.String)
					if err != nil {
						return err
					}
					if !nowT.Before(autoT) {
						existing, err := s.getReceipt(ctx, tx, sittingID)
						if err != nil {
							return err
						}
						if existing == nil {
							seqs, err := s.committedSeqs(ctx, tx, sittingID)
							if err != nil {
								return err
							}
							finalSeq := consecutiveAck(seqs)
							if _, err := s.commitSubmission(ctx, tx, st, uuid.NewString(), st.ActiveEpoch, finalSeq, "system", "deadline-sweep", "deadline_auto_finalize", "auto finalize after deadline", nowStr); err != nil {
								return err
							}
							finalized = true
						}
					}
				}
			}
			if !expired && !finalized {
				return nil
			}
			return tx.Commit()
		}()
		if err != nil {
			return report, err
		}
		if expired {
			report.ExpiredSittingIDs = append(report.ExpiredSittingIDs, sittingID)
		}
		if finalized {
			report.FinalizedSittingIDs = append(report.FinalizedSittingIDs, sittingID)
		}
	}
	sort.Strings(report.ExpiredSittingIDs)
	sort.Strings(report.FinalizedSittingIDs)
	return report, nil
}
