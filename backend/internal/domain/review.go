package domain

import (
	"context"
	"database/sql"
	"encoding/json"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"

	"apex/backend/internal/contracts"
)

// ReviewDecisionInput is the staff decision body for a quarantined record.
type ReviewDecisionInput struct {
	DecisionID string `json:"decision_id"`
	Decision   string `json:"decision"`
	Reason     string `json:"reason"`
}

// ReviewDecisionResult is the stored review decision plus a computed replay flag.
// Replayed is never persisted; it is true only on idempotent decision_id replay.
type ReviewDecisionResult struct {
	DecisionID    string `json:"decision_id"`
	QuarantineID  string `json:"quarantine_id"`
	SittingID     string `json:"sitting_id"`
	ExamSessionID string `json:"exam_session_id"`
	ActorID       string `json:"actor_id"`
	Role          string `json:"role"`
	Decision      string `json:"decision"`
	Reason        string `json:"reason"`
	PromotedEpoch *int64 `json:"promoted_epoch"`
	PromotedSeq   *int64 `json:"promoted_seq"`
	CreatedAt     string `json:"created_at"`
	Replayed      bool   `json:"replayed"`
}

// ReviewQueueFilter carries validated review queue query filters.
type ReviewQueueFilter struct {
	SittingID     string
	ExamSessionID string
	Disposition   string
	Reason        string
	RecordType    string
	Limit         int
	Offset        int
}

// ReviewQueuePage is one page of quarantine records visible to the caller.
type ReviewQueuePage struct {
	Items  []contracts.QuarantineRecord `json:"items"`
	Total  int                          `json:"total"`
	Limit  int                          `json:"limit"`
	Offset int                          `json:"offset"`
}

// QuarantineDetail is a single quarantine record and its decision history.
type QuarantineDetail struct {
	Item      contracts.QuarantineRecord `json:"item"`
	Decisions []ReviewDecisionResult     `json:"decisions"`
}

func validReviewDisposition(v string) bool {
	switch v {
	case "PENDING_REVIEW", "ACCEPTED", "REJECTED":
		return true
	}
	return false
}

func validQuarantineReasonFilter(v string) bool {
	switch v {
	case "stale_epoch", "invalid_epoch", "stale_client", "content_conflict",
		"after_deadline", "unknown_schema_version", "invalid_payload":
		return true
	}
	return false
}

func validQuarantineRecordTypeFilter(v string) bool {
	switch v {
	case "answer_operation", "event_envelope", "submission", "quarantine_record", "transfer":
		return true
	}
	return false
}

// ListReviewQueue returns institution-scoped quarantine records for staff.
// Institution filter mismatches match zero rows (never leak existence via 403).
func (s *Service) ListReviewQueue(ctx context.Context, f ReviewQueueFilter, auth StaffAuth) (ReviewQueuePage, error) {
	if err := s.verifyStaff(auth, "", RoleInvigilator, RoleOperator); err != nil {
		return ReviewQueuePage{}, err
	}
	if f.Disposition != "" && !validReviewDisposition(f.Disposition) {
		return ReviewQueuePage{}, newError(CodeInvalidInput, "invalid disposition filter")
	}
	if f.Reason != "" && !validQuarantineReasonFilter(f.Reason) {
		return ReviewQueuePage{}, newError(CodeInvalidInput, "invalid reason filter")
	}
	if f.RecordType != "" && !validQuarantineRecordTypeFilter(f.RecordType) {
		return ReviewQueuePage{}, newError(CodeInvalidInput, "invalid record_type filter")
	}
	if f.Limit < 0 {
		return ReviewQueuePage{}, newError(CodeInvalidInput, "limit must be non-negative")
	}
	if f.Offset < 0 {
		return ReviewQueuePage{}, newError(CodeInvalidInput, "offset must be non-negative")
	}
	limit := f.Limit
	if limit == 0 {
		limit = 100
	}
	if limit > 500 {
		limit = 500
	}

	instID := ""
	if acct, ok := s.StaffCredentials[auth.ID]; ok {
		instID = acct.InstitutionID
	}

	where := " WHERE 1 = 1"
	args := []any{}
	if instID != "" {
		where += " AND s.institution_id = ?"
		args = append(args, instID)
	}
	if f.SittingID != "" {
		where += " AND q.sitting_id = ?"
		args = append(args, f.SittingID)
	}
	if f.ExamSessionID != "" {
		where += " AND s.exam_session_id = ?"
		args = append(args, f.ExamSessionID)
	}
	if f.Disposition != "" {
		where += " AND q.disposition = ?"
		args = append(args, f.Disposition)
	}
	if f.Reason != "" {
		where += " AND q.reason = ?"
		args = append(args, f.Reason)
	}
	if f.RecordType != "" {
		where += " AND q.record_type = ?"
		args = append(args, f.RecordType)
	}

	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return ReviewQueuePage{}, err
	}
	defer tx.Rollback()

	var total int
	if err := tx.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM quarantine q JOIN sittings s ON s.sitting_id = q.sitting_id`+where,
		args...).Scan(&total); err != nil {
		return ReviewQueuePage{}, err
	}

	pageArgs := append(append([]any{}, args...), limit, f.Offset)
	rows, err := tx.QueryContext(ctx,
		`SELECT q.raw_json FROM quarantine q JOIN sittings s ON s.sitting_id = q.sitting_id`+
			where+` ORDER BY q.quarantined_at ASC, q.quarantine_id ASC LIMIT ? OFFSET ?`, pageArgs...)
	if err != nil {
		return ReviewQueuePage{}, err
	}
	items := []contracts.QuarantineRecord{}
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			rows.Close()
			return ReviewQueuePage{}, err
		}
		var rec contracts.QuarantineRecord
		if err := json.Unmarshal([]byte(raw), &rec); err != nil {
			rows.Close()
			return ReviewQueuePage{}, err
		}
		items = append(items, rec)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return ReviewQueuePage{}, err
	}
	if err := rows.Close(); err != nil {
		return ReviewQueuePage{}, err
	}
	return ReviewQueuePage{Items: items, Total: total, Limit: limit, Offset: f.Offset}, nil
}

func loadQuarantineByIDTx(ctx context.Context, tx *sql.Tx, quarantineID string) (contracts.QuarantineRecord, error) {
	var id, rawJSON, disposition string
	err := tx.QueryRowContext(ctx, `SELECT quarantine_id, raw_json, disposition FROM quarantine WHERE quarantine_id = ?`,
		quarantineID).Scan(&id, &rawJSON, &disposition)
	if err == sql.ErrNoRows {
		return contracts.QuarantineRecord{}, newError(CodeNotFound, "quarantine item not found")
	}
	if err != nil {
		return contracts.QuarantineRecord{}, err
	}
	var rec contracts.QuarantineRecord
	if err := json.Unmarshal([]byte(rawJSON), &rec); err != nil {
		return contracts.QuarantineRecord{}, err
	}
	rec.QuarantineID = id
	rec.Disposition = disposition
	return rec, nil
}

func scanReviewDecision(scan func(dest ...any) error) (ReviewDecisionResult, error) {
	var r ReviewDecisionResult
	var pe, ps sql.NullInt64
	err := scan(&r.DecisionID, &r.QuarantineID, &r.SittingID, &r.ExamSessionID,
		&r.ActorID, &r.Role, &r.Decision, &r.Reason, &pe, &ps, &r.CreatedAt)
	if err != nil {
		return ReviewDecisionResult{}, err
	}
	if pe.Valid {
		v := pe.Int64
		r.PromotedEpoch = &v
	}
	if ps.Valid {
		v := ps.Int64
		r.PromotedSeq = &v
	}
	return r, nil
}

const reviewDecisionCols = `decision_id, quarantine_id, sitting_id, exam_session_id, actor_id, role, decision, reason, promoted_epoch, promoted_seq, created_at`

// GetQuarantineDetail returns one quarantine item and its decision history.
// Missing items return 404; cross-institution items return 403.
func (s *Service) GetQuarantineDetail(ctx context.Context, quarantineID string, auth StaffAuth) (QuarantineDetail, error) {
	if err := s.verifyStaff(auth, "", RoleInvigilator, RoleOperator); err != nil {
		return QuarantineDetail{}, err
	}
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return QuarantineDetail{}, err
	}
	defer tx.Rollback()

	q, err := loadQuarantineByIDTx(ctx, tx, quarantineID)
	if err != nil {
		return QuarantineDetail{}, err
	}
	st, err := s.getSitting(ctx, tx, q.SittingID)
	if err != nil {
		return QuarantineDetail{}, err
	}
	if err := s.verifyStaff(auth, st.InstitutionID, RoleInvigilator, RoleOperator); err != nil {
		return QuarantineDetail{}, err
	}

	rows, err := tx.QueryContext(ctx, `SELECT `+reviewDecisionCols+` FROM review_decisions WHERE quarantine_id = ? ORDER BY created_at ASC, decision_id ASC`, quarantineID)
	if err != nil {
		return QuarantineDetail{}, err
	}
	decisions := []ReviewDecisionResult{}
	for rows.Next() {
		r, err := scanReviewDecision(rows.Scan)
		if err != nil {
			rows.Close()
			return QuarantineDetail{}, err
		}
		r.Replayed = false
		decisions = append(decisions, r)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return QuarantineDetail{}, err
	}
	if err := rows.Close(); err != nil {
		return QuarantineDetail{}, err
	}
	return QuarantineDetail{Item: q, Decisions: decisions}, nil
}

// DecideQuarantine applies a terminal ACCEPTED or REJECTED staff decision to a
// quarantined record atomically with audit, outbox and receipt revision refresh.
func (s *Service) DecideQuarantine(ctx context.Context, quarantineID string, in ReviewDecisionInput, auth StaffAuth) (ReviewDecisionResult, error) {
	if _, err := uuid.Parse(in.DecisionID); err != nil {
		return ReviewDecisionResult{}, newError(CodeInvalidInput, "invalid decision_id")
	}
	if in.Decision != "ACCEPTED" && in.Decision != "REJECTED" {
		return ReviewDecisionResult{}, newError(CodeInvalidInput, "decision must be ACCEPTED or REJECTED")
	}
	trimmed := strings.TrimSpace(in.Reason)
	if trimmed == "" || utf8.RuneCountInString(trimmed) > 2000 {
		return ReviewDecisionResult{}, newError(CodeInvalidInput, "reason must be non-blank and at most 2000 runes")
	}
	if err := s.verifyStaff(auth, "", RoleInvigilator, RoleOperator); err != nil {
		return ReviewDecisionResult{}, err
	}

	now := s.Now()
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return ReviewDecisionResult{}, err
	}
	defer tx.Rollback()

	q, err := loadQuarantineByIDTx(ctx, tx, quarantineID)
	if err != nil {
		return ReviewDecisionResult{}, err
	}
	st, err := s.getSitting(ctx, tx, q.SittingID)
	if err != nil {
		return ReviewDecisionResult{}, err
	}
	role, err := s.checkStaffSittingScopeTx(ctx, tx, auth, st, RoleInvigilator, RoleOperator)
	if err != nil {
		return ReviewDecisionResult{}, err
	}
	if closed, err := s.isSessionClosedTx(ctx, tx, st.ExamSessionID); err != nil {
		return ReviewDecisionResult{}, err
	} else if closed {
		return ReviewDecisionResult{}, newError(CodeAlreadyClosed, "exam session is closed")
	}

	existing, err := scanReviewDecision(tx.QueryRowContext(ctx,
		`SELECT `+reviewDecisionCols+` FROM review_decisions WHERE decision_id = ?`, in.DecisionID).Scan)
	if err == nil {
		if existing.QuarantineID == quarantineID && existing.ActorID == auth.ID &&
			existing.Decision == in.Decision && existing.Reason == trimmed {
			existing.Replayed = true
			if err := tx.Commit(); err != nil {
				return ReviewDecisionResult{}, err
			}
			return existing, nil
		}
		return ReviewDecisionResult{}, newError(CodeConflict, "decision_id already used with different parameters")
	}
	if err != sql.ErrNoRows {
		return ReviewDecisionResult{}, err
	}

	alreadyDecided := q.Disposition != "PENDING_REVIEW"
	if !alreadyDecided {
		var one int
		err := tx.QueryRowContext(ctx, `SELECT 1 FROM review_decisions WHERE quarantine_id = ?`, quarantineID).Scan(&one)
		if err == nil {
			alreadyDecided = true
		} else if err != sql.ErrNoRows {
			return ReviewDecisionResult{}, err
		}
	}
	if alreadyDecided {
		return ReviewDecisionResult{}, newError(CodeConflict, "quarantine item already decided")
	}

	var promotedEpoch, promotedSeq *int64
	mutationChanged := false
	if in.Decision == "ACCEPTED" && q.RecordType == "answer_operation" {
		rawOp, err := json.Marshal(q.RawPayload)
		if err != nil {
			return ReviewDecisionResult{}, newError(CodeConflict, "invalid quarantined answer payload")
		}
		var op contracts.AnswerOperation
		if err := json.Unmarshal(rawOp, &op); err != nil || op.SittingID != q.SittingID {
			return ReviewDecisionResult{}, newError(CodeConflict, "invalid quarantined answer payload")
		}
		var occupied int
		err = tx.QueryRowContext(ctx, `SELECT 1 FROM answer_ops WHERE sitting_id = ? AND epoch = ? AND seq = ?`,
			op.SittingID, op.Epoch, op.Seq).Scan(&occupied)
		if err == nil {
			return ReviewDecisionResult{}, newError(CodeConflict, "content conflict: answer slot already committed")
		}
		if err != sql.ErrNoRows {
			return ReviewDecisionResult{}, err
		}
		cj, err := canonicalJSON(op)
		if err != nil {
			return ReviewDecisionResult{}, err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO answer_ops
			(sitting_id, epoch, seq, question_id, value, client_time, canonical_json, committed_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			op.SittingID, op.Epoch, op.Seq, op.QuestionID, op.Value, op.ClientTime, cj, now); err != nil {
			return ReviewDecisionResult{}, err
		}
		pe, ps := op.Epoch, op.Seq
		promotedEpoch, promotedSeq = &pe, &ps
		if err := outboxTx(ctx, tx, st.ExamSessionID, q.SittingID, "answer_operation", answerDedupKey(op), op, now); err != nil {
			return ReviewDecisionResult{}, err
		}
		mutationChanged = true
	}

	q.Disposition = in.Decision
	updatedRaw, err := canonicalJSON(q)
	if err != nil {
		return ReviewDecisionResult{}, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE quarantine SET disposition = ?, raw_json = ? WHERE quarantine_id = ?`,
		q.Disposition, updatedRaw, q.QuarantineID); err != nil {
		return ReviewDecisionResult{}, err
	}

	if _, err := tx.ExecContext(ctx, `INSERT INTO review_decisions
		(decision_id, quarantine_id, sitting_id, exam_session_id, actor_id, role, decision, reason, promoted_epoch, promoted_seq, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		in.DecisionID, q.QuarantineID, q.SittingID, st.ExamSessionID, auth.ID, role, in.Decision, trimmed,
		promotedEpoch, promotedSeq, now); err != nil {
		return ReviewDecisionResult{}, err
	}
	res := ReviewDecisionResult{
		DecisionID:    in.DecisionID,
		QuarantineID:  q.QuarantineID,
		SittingID:     q.SittingID,
		ExamSessionID: st.ExamSessionID,
		ActorID:       auth.ID,
		Role:          role,
		Decision:      in.Decision,
		Reason:        trimmed,
		PromotedEpoch: promotedEpoch,
		PromotedSeq:   promotedSeq,
		CreatedAt:     now,
		Replayed:      false,
	}

	if err := outboxTx(ctx, tx, st.ExamSessionID, q.SittingID, "quarantine_record", "quarantine:"+q.QuarantineID, q, now); err != nil {
		return ReviewDecisionResult{}, err
	}
	if _, _, err := s.refreshSeqs(ctx, tx, q.SittingID, now); err != nil {
		return ReviewDecisionResult{}, err
	}
	mutationChanged = true
	receiptChanged, err := s.refreshReceiptTx(ctx, tx, q.SittingID, "review_decision", auth.ID, trimmed, now)
	if err != nil {
		return ReviewDecisionResult{}, err
	}
	if mutationChanged || receiptChanged {
		if err := s.bumpMutationTx(ctx, tx, q.SittingID, st.ExamSessionID, now); err != nil {
			return ReviewDecisionResult{}, err
		}
	}
	if err := s.auditStaffTx(ctx, tx, auth.ID, role, "review_decision", q.QuarantineID, trimmed, now); err != nil {
		return ReviewDecisionResult{}, err
	}
	if err := tx.Commit(); err != nil {
		return ReviewDecisionResult{}, err
	}
	return res, nil
}

// refreshReceiptTx recomputes (final_seq, answer_hash, status) from live committed
// answers and pending answer quarantine rows. When the sitting has no receipt or
// the tuple is unchanged it performs zero writes and returns changed=false. It
// never calls bumpMutationTx itself; callers bump at most once per transaction.
func (s *Service) refreshReceiptTx(ctx context.Context, tx *sql.Tx, sittingID, cause, actorID, reason, now string) (bool, error) {
	st, err := s.getSitting(ctx, tx, sittingID)
	if err != nil {
		return false, err
	}
	receipt, err := s.getReceipt(ctx, tx, sittingID)
	if err != nil {
		return false, err
	}
	if receipt == nil {
		return false, nil
	}

	committed, err := s.committedOps(ctx, tx, sittingID)
	if err != nil {
		return false, err
	}
	hash, _, err := contracts.CanonicalAnswerHash(sittingID, committed)
	if err != nil {
		return false, err
	}
	seqs, err := s.committedSeqs(ctx, tx, sittingID)
	if err != nil {
		return false, err
	}
	finalSeq := consecutiveAck(seqs)

	var pending int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM quarantine
		WHERE sitting_id = ? AND disposition = 'PENDING_REVIEW' AND record_type = 'answer_operation'`, sittingID).Scan(&pending); err != nil {
		return false, err
	}
	status := "SUBMITTED"
	if pending > 0 {
		status = "AWAITING_REVIEW"
	}

	if receipt.FinalSeq == finalSeq && receipt.AnswerHash == hash && receipt.Status == status {
		return false, nil
	}

	newRev := receipt.Revision + 1
	if _, err := tx.ExecContext(ctx, `UPDATE submissions SET final_seq = ?, answer_hash = ?, status = ? WHERE sitting_id = ?`,
		finalSeq, hash, status, sittingID); err != nil {
		return false, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO submission_revisions
		(submission_id, revision, sitting_id, epoch, final_seq, answer_hash, status, submitted_at, cause, actor_id, reason, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		receipt.SubmissionID, newRev, sittingID, receipt.Epoch, finalSeq, hash, status,
		receipt.SubmittedAt, cause, actorID, reason, now); err != nil {
		return false, err
	}
	next := contracts.Receipt{
		SubmissionID: receipt.SubmissionID,
		SittingID:    sittingID,
		Epoch:        receipt.Epoch,
		FinalSeq:     finalSeq,
		AnswerHash:   hash,
		Status:       status,
		SubmittedAt:  receipt.SubmittedAt,
		Revision:     newRev,
	}
	if err := s.V.Validate("receipt", next); err != nil {
		return false, err
	}
	if err := outboxTx(ctx, tx, st.ExamSessionID, sittingID, "receipt", "receipt:"+receipt.SubmissionID+":"+strconv.FormatInt(newRev, 10), next, now); err != nil {
		return false, err
	}
	return true, nil
}
