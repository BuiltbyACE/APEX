package domain

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"apex/backend/internal/contracts"
	"apex/backend/internal/store"
)

// Service implements the durability core on the edge (and can be hosted by
// central when remote sittings are built later). Every write commits domain rows
// and outbox rows in one SQLite transaction before returning an acknowledgement.
type Service struct {
	DB                        *store.DB
	V                         *contracts.Validator
	StaffToken                string // dev-mode only shared fallback; never honored when DevMode is false
	StaffCredentials          map[string]StaffAccount
	DevMode                   bool
	Now                       func() string
	FinalizeDelay             time.Duration
	StaleAfter                time.Duration
	OfflineAfter              time.Duration
	RetentionBeforeCommitHook func(ctx context.Context, sessionID string) error
}

func NewService(db *store.DB, v *contracts.Validator, staffToken string) *Service {
	return &Service{
		DB:            db,
		V:             v,
		StaffToken:    staffToken,
		Now:           contracts.UTCNow,
		FinalizeDelay: 0,
		StaleAfter:    10 * time.Second,
		OfflineAfter:  30 * time.Second,
	}
}

type Sitting struct {
	SittingID           string
	ExamSessionID       string
	InstitutionID       string
	State               string
	ClientToken         string
	ActiveEpoch         int64
	AckSeq              int64
	HighestCommittedSeq int64
	DeadlineAt          *string
}

// ProvisionSitting stands in for the signed exam package of step 5. It creates
// a synthetic sitting with its initial client token and epoch 1.
func (s *Service) ProvisionSitting(ctx context.Context, sittingID, sittingCode, sessionID, institutionID, clientToken, deadline string) (Sitting, error) {
	if sittingID == "" || sessionID == "" || institutionID == "" || clientToken == "" {
		return Sitting{}, newError(CodeInvalidInput, "sitting_id, exam_session_id, institution_id and client_token are required")
	}
	now := s.Now()
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return Sitting{}, err
	}
	defer tx.Rollback()
	st, err := s.provisionSittingTx(ctx, tx, sittingID, sittingCode, sessionID, institutionID, clientToken, deadline, "ACTIVE", now)
	if err != nil {
		return Sitting{}, err
	}
	if err := tx.Commit(); err != nil {
		return Sitting{}, err
	}
	return st, nil
}

type AuthenticateResponse struct {
	SittingID           string `json:"sitting_id"`
	ExamSessionID       string `json:"exam_session_id"`
	DeviceCredential    string `json:"device_credential"`
	Epoch               int64  `json:"epoch"`
	HighestCommittedSeq int64  `json:"highest_committed_seq"`
	State               string `json:"state"`
}

// Authenticate resolves a one-time sitting code against edge-local records only
// (no central call) and atomically mints a fresh device credential bound to
// (sitting_id, active_epoch). Only the SHA-256 hash of the credential is stored.
// A second presentation of the code while an active non-revoked credential
// exists returns TRANSFER_REQUIRED with no credential. Expired, terminal or
// unknown codes never mint a credential.
func (s *Service) Authenticate(ctx context.Context, code string) (AuthenticateResponse, error) {
	if code == "" {
		return AuthenticateResponse{}, newError(CodeInvalidInput, "sitting_code is required")
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return AuthenticateResponse{}, err
	}
	defer tx.Rollback()
	now := s.Now()
	var (
		resp       AuthenticateResponse
		deadlineNS sql.NullString
	)
	err = tx.QueryRowContext(ctx, `SELECT sitting_id, exam_session_id, active_epoch,
		highest_committed_seq, state, deadline_at FROM sittings WHERE sitting_code = ?`, code).Scan(
		&resp.SittingID, &resp.ExamSessionID, &resp.Epoch,
		&resp.HighestCommittedSeq, &resp.State, &deadlineNS)
	if err == sql.ErrNoRows {
		return AuthenticateResponse{}, newError(CodeNotFound, "unknown sitting_code")
	}
	if err != nil {
		return AuthenticateResponse{}, err
	}
	if isTerminalSittingState(resp.State) {
		return AuthenticateResponse{}, newError(CodeConflict, "sitting is no longer active")
	}
	if deadlineNS.Valid && deadlineNS.String != "" {
		nowT, errNow := time.Parse(time.RFC3339Nano, now)
		deadlineT, errDeadline := time.Parse(time.RFC3339Nano, deadlineNS.String)
		if errDeadline != nil {
			return AuthenticateResponse{}, newError(CodeForbidden, "sitting deadline is invalid")
		}
		if errNow != nil || !nowT.Before(deadlineT) {
			return AuthenticateResponse{}, newError(CodeForbidden, "sitting code is expired")
		}
	}
	var one int
	err = tx.QueryRowContext(ctx, `SELECT 1 FROM device_credentials
		WHERE sitting_id = ? AND epoch = ? AND revoked_at IS NULL LIMIT 1`,
		resp.SittingID, resp.Epoch).Scan(&one)
	if err == nil {
		return AuthenticateResponse{}, newError(CodeTransferNeeded, "transfer required: an active device credential already exists")
	}
	if err != sql.ErrNoRows {
		return AuthenticateResponse{}, err
	}
	deviceCred := uuid.NewString()
	if _, err := tx.ExecContext(ctx, `INSERT INTO device_credentials
		(credential_hash, sitting_id, epoch, issued_at, revoked_at) VALUES (?, ?, ?, ?, NULL)`,
		sha256Hex(deviceCred), resp.SittingID, resp.Epoch, now); err != nil {
		return AuthenticateResponse{}, err
	}
	if err := s.touchConnectionTx(ctx, tx, resp.SittingID, resp.ExamSessionID, now, false, false); err != nil {
		return AuthenticateResponse{}, err
	}
	if err := tx.Commit(); err != nil {
		return AuthenticateResponse{}, err
	}
	resp.DeviceCredential = deviceCred
	return resp, nil
}

func (s *Service) getSitting(ctx context.Context, tx *sql.Tx, sittingID string) (Sitting, error) {
	var st Sitting
	var deadline sql.NullString
	row := tx.QueryRowContext(ctx, `SELECT sitting_id, exam_session_id, institution_id, state,
		client_token, active_epoch, ack_seq, highest_committed_seq, deadline_at FROM sittings WHERE sitting_id = ?`, sittingID)
	err := row.Scan(&st.SittingID, &st.ExamSessionID, &st.InstitutionID, &st.State,
		&st.ClientToken, &st.ActiveEpoch, &st.AckSeq, &st.HighestCommittedSeq, &deadline)
	if err == sql.ErrNoRows {
		return Sitting{}, newError(CodeNotFound, "sitting not found", map[string]string{"sitting_id": sittingID})
	}
	if err != nil {
		return Sitting{}, err
	}
	if deadline.Valid {
		st.DeadlineAt = &deadline.String
	}
	return st, nil
}

// isSessionClosedTx reports whether OperatorClose has sealed this session so no
// new writes can commit after its hashes were confirmed.
func (s *Service) isSessionClosedTx(ctx context.Context, tx *sql.Tx, sessionID string) (bool, error) {
	var one int
	err := tx.QueryRowContext(ctx, `SELECT 1 FROM session_closures WHERE exam_session_id = ?`, sessionID).Scan(&one)
	if err == sql.ErrNoRows {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

func (s *Service) committedSeqs(ctx context.Context, tx *sql.Tx, sittingID string) ([]int64, error) {
	rows, err := tx.QueryContext(ctx, `SELECT seq FROM answer_ops WHERE sitting_id = ? ORDER BY seq`, sittingID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var seqs []int64
	for rows.Next() {
		var seq int64
		if err := rows.Scan(&seq); err != nil {
			return nil, err
		}
		seqs = append(seqs, seq)
	}
	return seqs, rows.Err()
}

// consecutiveAck returns the highest continuous seq starting from 1.
func consecutiveAck(seqs []int64) int64 {
	var ack int64
	for _, seq := range seqs {
		if seq == ack+1 {
			ack = seq
		} else if seq > ack+1 {
			break
		}
	}
	return ack
}

func (s *Service) committedOps(ctx context.Context, tx *sql.Tx, sittingID string) ([]contracts.AnswerOperation, error) {
	rows, err := tx.QueryContext(ctx, `SELECT sitting_id, epoch, seq, question_id, value, client_time
		FROM answer_ops WHERE sitting_id = ? ORDER BY epoch, seq`, sittingID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ops []contracts.AnswerOperation
	for rows.Next() {
		var op contracts.AnswerOperation
		if err := rows.Scan(&op.SittingID, &op.Epoch, &op.Seq, &op.QuestionID, &op.Value, &op.ClientTime); err != nil {
			return nil, err
		}
		ops = append(ops, op)
	}
	return ops, rows.Err()
}

func (s *Service) getReceipt(ctx context.Context, tx *sql.Tx, sittingID string) (*contracts.Receipt, error) {
	var r contracts.Receipt
	err := tx.QueryRowContext(ctx, `SELECT s.submission_id, s.sitting_id, s.epoch, s.final_seq, s.answer_hash, s.status, s.submitted_at,
		(SELECT COALESCE(MAX(sr.revision), 1) FROM submission_revisions sr WHERE sr.submission_id = s.submission_id)
		FROM submissions s WHERE s.sitting_id = ?`, sittingID).Scan(
		&r.SubmissionID, &r.SittingID, &r.Epoch, &r.FinalSeq, &r.AnswerHash, &r.Status, &r.SubmittedAt, &r.Revision)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &r, nil
}

// SyncState is the resume endpoint: it reports the server's highest committed
// seq, active epoch, current answers, and receipt (if any).
func (s *Service) SyncState(ctx context.Context, sittingID, credential string) (contracts.SittingSyncState, error) {
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return contracts.SittingSyncState{}, err
	}
	defer tx.Rollback()
	st, err := s.getSitting(ctx, tx, sittingID)
	if err != nil {
		return contracts.SittingSyncState{}, err
	}
	switch cs := s.checkCredentialTx(ctx, tx, st.SittingID, st.ActiveEpoch, credential); cs {
	case credOK:
	default:
		// Stale/revoked credential must re-authenticate via staff transfer; unknown
		// or cross-sitting credentials are indistinguishable from forbidden access.
		if cs == credStale {
			return contracts.SittingSyncState{}, newError(CodeTransferNeeded, "device credential is stale; transfer required")
		}
		return contracts.SittingSyncState{}, newError(CodeForbidden, "valid device credential required")
	}
	seqs, err := s.committedSeqs(ctx, tx, sittingID)
	if err != nil {
		return contracts.SittingSyncState{}, err
	}
	ops, err := s.committedOps(ctx, tx, sittingID)
	if err != nil {
		return contracts.SittingSyncState{}, err
	}
	receipt, err := s.getReceipt(ctx, tx, sittingID)
	if err != nil {
		return contracts.SittingSyncState{}, err
	}
	highest := int64(0)
	if len(seqs) > 0 {
		highest = seqs[len(seqs)-1]
	}
	winners := contracts.WinningAnswers(sittingID, ops)
	answers := make(map[string]string, len(winners))
	for qid, op := range winners {
		answers[qid] = op.Value
	}
	state := contracts.SittingSyncState{
		SittingID:           sittingID,
		State:               st.State,
		ActiveEpoch:         st.ActiveEpoch,
		AckSeq:              consecutiveAck(seqs),
		HighestCommittedSeq: highest,
		Answers:             answers,
		Receipt:             receipt,
		ServerTime:          s.Now(),
	}
	if err := s.V.Validate("sitting-sync-state", state); err != nil {
		return contracts.SittingSyncState{}, err
	}
	return state, nil
}

func canonicalJSON(v any) (string, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

func asMap(v any) (map[string]any, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, err
	}
	return m, nil
}

type quarantineInput struct {
	Reason     string
	RecordType string
	Raw        any
}

func quarantineTx(ctx context.Context, tx *sql.Tx, sittingID, now string, q quarantineInput) (contracts.QuarantineRecord, bool, error) {
	rawMap, err := asMap(q.Raw)
	if err != nil {
		return contracts.QuarantineRecord{}, false, err
	}
	rawKey, err := canonicalJSON(rawMap)
	if err != nil {
		return contracts.QuarantineRecord{}, false, err
	}
	rec := contracts.QuarantineRecord{
		QuarantineID:  uuid.NewString(),
		SittingID:     sittingID,
		Reason:        q.Reason,
		RecordType:    q.RecordType,
		RawPayload:    rawMap,
		QuarantinedAt: now,
		Disposition:   "PENDING_REVIEW",
	}
	cj, err := canonicalJSON(rec)
	if err != nil {
		return contracts.QuarantineRecord{}, false, err
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO quarantine
		(quarantine_id, sitting_id, reason, record_type, raw_key, raw_json, quarantined_at, disposition)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (sitting_id, reason, record_type, raw_key) DO NOTHING`,
		rec.QuarantineID, rec.SittingID, rec.Reason, rec.RecordType, rawKey, cj, rec.QuarantinedAt, rec.Disposition)
	if err != nil {
		return contracts.QuarantineRecord{}, false, err
	}
	rows, err := res.RowsAffected()
	if err != nil {
		return contracts.QuarantineRecord{}, false, err
	}
	inserted := rows > 0
	// On retry, reuse the existing quarantine_id so outbox dedup stays stable.
	var existingID, existingJSON string
	err = tx.QueryRowContext(ctx, `SELECT quarantine_id, raw_json FROM quarantine
		WHERE sitting_id = ? AND reason = ? AND record_type = ? AND raw_key = ?`,
		sittingID, q.Reason, q.RecordType, rawKey).Scan(&existingID, &existingJSON)
	if err != nil {
		return contracts.QuarantineRecord{}, false, err
	}
	if err := json.Unmarshal([]byte(existingJSON), &rec); err != nil {
		return contracts.QuarantineRecord{}, false, err
	}
	rec.QuarantineID = existingID
	return rec, inserted, nil
}

func outboxTx(ctx context.Context, tx *sql.Tx, sessionID, sittingID, itemType, dedupKey string, payload any, now string) error {
	m, err := asMap(payload)
	if err != nil {
		return err
	}
	cj, err := json.Marshal(m)
	if err != nil {
		return err
	}
	outboxID := uuid.NewString()
	if _, err := tx.ExecContext(ctx, `INSERT INTO outbox
		(outbox_id, exam_session_id, item_type, dedup_key, payload_json, created_at)
		VALUES (?, ?, ?, ?, ?, ?)`,
		outboxID, sessionID, itemType, dedupKey, string(cj), now); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO outbox_index
		(outbox_id, exam_session_id, sitting_id, item_type, dedup_key, created_at)
		VALUES (?, ?, ?, ?, ?, ?)`,
		outboxID, sessionID, sittingID, itemType, dedupKey, now)
	return err
}

func answerDedupKey(op contracts.AnswerOperation) string {
	return fmt.Sprintf("%s/%d/%d", op.SittingID, op.Epoch, op.Seq)
}

// IngestAnswers commits a batch of full-value answer operations atomically with
// their outbox entries. Identical replays are ignored; conflicting keys, stale
// epochs and stale client tokens are quarantined and never overwrite answers.
func (s *Service) IngestAnswers(ctx context.Context, batch contracts.AnswerBatch, credential string) (contracts.AnswerAck, error) {
	if err := s.V.Validate("answer-batch", batch); err != nil {
		return contracts.AnswerAck{}, newError(CodeInvalidInput, "invalid answer batch")
	}
	now := s.Now()
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return contracts.AnswerAck{}, err
	}
	defer tx.Rollback()

	st, err := s.getSitting(ctx, tx, batch.SittingID)
	if err != nil {
		return contracts.AnswerAck{}, err
	}
	if closed, err := s.isSessionClosedTx(ctx, tx, st.ExamSessionID); err != nil {
		return contracts.AnswerAck{}, err
	} else if closed {
		return contracts.AnswerAck{}, newError(CodeAlreadyClosed, "exam session is closed")
	}
	// Unknown/never-issued/wrong-sitting credentials fail closed with 403 and zero
	// mutation or quarantine; known-but-stale credentials are quarantined as stale.
	cs := s.checkCredentialTx(ctx, tx, st.SittingID, st.ActiveEpoch, credential)
	if cs == credInvalid {
		return contracts.AnswerAck{}, newError(CodeForbidden, "valid device credential required")
	}
	ack := contracts.AnswerAck{
		SittingID:  batch.SittingID,
		Epoch:      st.ActiveEpoch,
		Conflicts:  []contracts.AckConflict{},
		ServerTime: now,
	}
	if st.State == "SCHEDULED" || st.State == "CHECKING" || st.State == "SUSPENDED" {
		return contracts.AnswerAck{}, newError(CodeConflict, "sitting is not accepting answers in state "+st.State)
	}
	tokenMatch := cs == credOK
	nowT, err := time.Parse(time.RFC3339Nano, now)
	if err != nil {
		return contracts.AnswerAck{}, err
	}
	var deadlineT time.Time
	if st.DeadlineAt != nil && *st.DeadlineAt != "" {
		deadlineT, err = time.Parse(time.RFC3339Nano, *st.DeadlineAt)
		if err != nil {
			return contracts.AnswerAck{}, newError(CodeForbidden, "sitting deadline is invalid")
		}
	}
	opsInsertedCount := 0
	anyNewQuarantineInserted := false
	insertedNewAnswerQuarantine := false

	for _, op := range batch.Operations {
		if op.SittingID != batch.SittingID || op.Epoch != batch.Epoch {
			return contracts.AnswerAck{}, newError(CodeInvalidInput, "operation must match batch sitting_id and epoch")
		}
		conflict := contracts.AckConflict{SittingID: op.SittingID, Epoch: op.Epoch, Seq: op.Seq}

		// Terminal sittings never accept new operations: they are reviewed by a person.
		if isTerminalSittingState(st.State) {
			conflict.Reason = "after_deadline"
			ack.Status = "PARTIAL_CONFLICT"
			ack.Conflicts = append(ack.Conflicts, conflict)
			q, inserted, err := quarantineTx(ctx, tx, st.SittingID, now, quarantineInput{
				Reason: "after_deadline", RecordType: "answer_operation", Raw: op,
			})
			if err != nil {
				return contracts.AnswerAck{}, err
			}
			if inserted {
				if err := outboxTx(ctx, tx, st.ExamSessionID, st.SittingID, "quarantine_record", "quarantine:"+q.QuarantineID, q, now); err != nil {
					return contracts.AnswerAck{}, err
				}
				anyNewQuarantineInserted = true
				insertedNewAnswerQuarantine = true
			}
			continue
		}

		if !tokenMatch || op.Epoch != st.ActiveEpoch {
			reason := "stale_epoch"
			if tokenMatch && op.Epoch > st.ActiveEpoch {
				reason = "invalid_epoch"
			} else if !tokenMatch && op.Epoch == st.ActiveEpoch {
				reason = "stale_client"
			}
			conflict.Reason = reason
			ack.Status = "PARTIAL_CONFLICT"
			if !tokenMatch {
				ack.Status = "TRANSFER_REQUIRED"
			}
			ack.Conflicts = append(ack.Conflicts, conflict)
			q, inserted, err := quarantineTx(ctx, tx, st.SittingID, now, quarantineInput{
				Reason: reason, RecordType: "answer_operation", Raw: op,
			})
			if err != nil {
				return contracts.AnswerAck{}, err
			}
			if inserted {
				if err := outboxTx(ctx, tx, st.ExamSessionID, st.SittingID, "quarantine_record", "quarantine:"+q.QuarantineID, q, now); err != nil {
					return contracts.AnswerAck{}, err
				}
				anyNewQuarantineInserted = true
				insertedNewAnswerQuarantine = true
			}
			continue
		}

		if st.DeadlineAt != nil && *st.DeadlineAt != "" && !nowT.Before(deadlineT) {
			conflict.Reason = "after_deadline"
			ack.Status = "PARTIAL_CONFLICT"
			ack.Conflicts = append(ack.Conflicts, conflict)
			q, inserted, err := quarantineTx(ctx, tx, st.SittingID, now, quarantineInput{
				Reason: "after_deadline", RecordType: "answer_operation", Raw: op,
			})
			if err != nil {
				return contracts.AnswerAck{}, err
			}
			if inserted {
				if err := outboxTx(ctx, tx, st.ExamSessionID, st.SittingID, "quarantine_record", "quarantine:"+q.QuarantineID, q, now); err != nil {
					return contracts.AnswerAck{}, err
				}
				anyNewQuarantineInserted = true
				insertedNewAnswerQuarantine = true
			}
			continue
		}

		cj, err := canonicalJSON(op)
		if err != nil {
			return contracts.AnswerAck{}, err
		}
		var existing string
		err = tx.QueryRowContext(ctx, `SELECT canonical_json FROM answer_ops
			WHERE sitting_id = ? AND epoch = ? AND seq = ?`, op.SittingID, op.Epoch, op.Seq).Scan(&existing)
		if err == nil {
			if existing == cj {
				continue // identical replay, ignored
			}
			conflict.Reason = "content_conflict"
			ack.Status = "PARTIAL_CONFLICT"
			ack.Conflicts = append(ack.Conflicts, conflict)
			q, inserted, err := quarantineTx(ctx, tx, st.SittingID, now, quarantineInput{
				Reason: "content_conflict", RecordType: "answer_operation", Raw: op,
			})
			if err != nil {
				return contracts.AnswerAck{}, err
			}
			if inserted {
				if err := outboxTx(ctx, tx, st.ExamSessionID, st.SittingID, "quarantine_record", "quarantine:"+q.QuarantineID, q, now); err != nil {
					return contracts.AnswerAck{}, err
				}
				anyNewQuarantineInserted = true
				insertedNewAnswerQuarantine = true
			}
			continue
		}
		if err != sql.ErrNoRows {
			return contracts.AnswerAck{}, err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO answer_ops
			(sitting_id, epoch, seq, question_id, value, client_time, canonical_json, committed_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			op.SittingID, op.Epoch, op.Seq, op.QuestionID, op.Value, op.ClientTime, cj, now); err != nil {
			return contracts.AnswerAck{}, err
		}
		if err := outboxTx(ctx, tx, st.ExamSessionID, st.SittingID, "answer_operation", answerDedupKey(op), op, now); err != nil {
			return contracts.AnswerAck{}, err
		}
		opsInsertedCount++
	}

	ackSeq, highest, err := s.refreshSeqs(ctx, tx, st.SittingID, now)
	if err != nil {
		return contracts.AnswerAck{}, err
	}
	ack.AckSeq = ackSeq
	ack.HighestCommittedSeq = highest
	if ack.Status == "" {
		ack.Status = "ACCEPTED"
	}
	if err := s.V.Validate("answer-ack", ack); err != nil {
		return contracts.AnswerAck{}, err
	}
	receiptChanged := false
	if insertedNewAnswerQuarantine {
		receiptChanged, err = s.refreshReceiptTx(ctx, tx, st.SittingID, "late_arrival", "system", "late arrival answer quarantine", now)
		if err != nil {
			return contracts.AnswerAck{}, err
		}
	}
	if opsInsertedCount > 0 || anyNewQuarantineInserted || receiptChanged {
		if err := s.bumpMutationTx(ctx, tx, st.SittingID, st.ExamSessionID, now); err != nil {
			return contracts.AnswerAck{}, err
		}
	}
	if cs == credOK {
		if err := s.touchConnectionTx(ctx, tx, st.SittingID, st.ExamSessionID, now, false, false); err != nil {
			return contracts.AnswerAck{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return contracts.AnswerAck{}, err
	}
	return ack, nil
}

func (s *Service) refreshSeqs(ctx context.Context, tx *sql.Tx, sittingID, now string) (int64, int64, error) {
	seqs, err := s.committedSeqs(ctx, tx, sittingID)
	if err != nil {
		return 0, 0, err
	}
	ack := consecutiveAck(seqs)
	highest := int64(0)
	if len(seqs) > 0 {
		highest = seqs[len(seqs)-1]
	}
	_, err = tx.ExecContext(ctx, `UPDATE sittings SET ack_seq = ?, highest_committed_seq = ?, updated_at = ?
		WHERE sitting_id = ?`, ack, highest, now, sittingID)
	return ack, highest, err
}

// Submit confirms every operation up to final_seq is committed, computes the
// canonical answer hash, commits the receipt and outbox entry, and returns it.
// Repeated submits with the same or a different submission_id return the
// existing receipt.
func (s *Service) Submit(ctx context.Context, req contracts.SubmitRequest, credential string) (contracts.Receipt, error) {
	if err := s.V.Validate("submit-request", req); err != nil {
		return contracts.Receipt{}, newError(CodeInvalidInput, "invalid submit request")
	}
	now := s.Now()
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return contracts.Receipt{}, err
	}
	defer tx.Rollback()

	st, err := s.getSitting(ctx, tx, req.SittingID)
	if err != nil {
		return contracts.Receipt{}, err
	}
	switch cs := s.checkCredentialTx(ctx, tx, st.SittingID, st.ActiveEpoch, credential); cs {
	case credOK:
	case credStale:
		return contracts.Receipt{}, newError(CodeTransferNeeded, "device credential is stale; transfer required")
	default:
		return contracts.Receipt{}, newError(CodeForbidden, "valid device credential required")
	}
	existing, err := s.getReceipt(ctx, tx, req.SittingID)
	if err != nil {
		return contracts.Receipt{}, err
	}
	// Idempotent by sitting_id: any repeat submit for an already-submitted sitting
	// returns the stored receipt (retries after a lost response survive restart and
	// never need the original submission_id).
	if existing != nil {
		return *existing, nil
	}
	if closed, err := s.isSessionClosedTx(ctx, tx, st.ExamSessionID); err != nil {
		return contracts.Receipt{}, err
	} else if closed {
		return contracts.Receipt{}, newError(CodeAlreadyClosed, "exam session is closed")
	}
	if st.State != "ACTIVE" {
		return contracts.Receipt{}, newError(CodeConflict, "sitting is not ACTIVE")
	}
	if st.DeadlineAt != nil && *st.DeadlineAt != "" {
		nowT, err := time.Parse(time.RFC3339Nano, now)
		if err != nil {
			return contracts.Receipt{}, newError(CodeForbidden, "sitting deadline is invalid")
		}
		deadlineT, err := time.Parse(time.RFC3339Nano, *st.DeadlineAt)
		if err != nil {
			return contracts.Receipt{}, newError(CodeForbidden, "sitting deadline is invalid")
		}
		if !nowT.Before(deadlineT) {
			return contracts.Receipt{}, newError(CodeConflict, "sitting deadline has passed")
		}
	}
	// A submission_id already used by a different sitting is a clean conflict (409),
	// never a primary-key constraint failure (500).
	var otherSitting string
	err = tx.QueryRowContext(ctx, `SELECT sitting_id FROM submissions WHERE submission_id = ?`, req.SubmissionID).Scan(&otherSitting)
	if err == nil {
		return contracts.Receipt{}, newError(CodeConflict, "submission_id belongs to another sitting")
	}
	if err != sql.ErrNoRows {
		return contracts.Receipt{}, err
	}
	if req.Epoch != st.ActiveEpoch {
		return contracts.Receipt{}, newError(CodeTransferNeeded, "submit requires the active epoch")
	}
	seqs, err := s.committedSeqs(ctx, tx, req.SittingID)
	if err != nil {
		return contracts.Receipt{}, err
	}
	ack := consecutiveAck(seqs)
	if ack < req.FinalSeq {
		return contracts.Receipt{}, newError(CodeMissingOps,
			fmt.Sprintf("server holds operations only up to seq %d", ack),
			map[string]int64{"ack_seq": ack, "final_seq": req.FinalSeq})
	}
	receipt, err := s.commitSubmission(ctx, tx, st, req.SubmissionID, req.Epoch, req.FinalSeq, "candidate", st.SittingID, "candidate_submit", "candidate submit", now)
	if err != nil {
		return contracts.Receipt{}, err
	}
	if err := tx.Commit(); err != nil {
		return contracts.Receipt{}, err
	}
	return receipt, nil
}

// Finalize is a domain-only internal primitive (never bound to HTTP and never
// auto-bound with staff identity; staff HTTP uses FinalizeByStaff with StaffAuth,
// non-blank reason and staff_audit, and ProcessDueDeadlines uses commitSubmission
// with actor_type = 'system' and sitting_transitions audit).
func (s *Service) Finalize(ctx context.Context, sittingID, reason string) (contracts.Receipt, error) {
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
	existing, err := s.getReceipt(ctx, tx, sittingID)
	if err != nil {
		return contracts.Receipt{}, err
	}
	if existing != nil {
		return *existing, nil
	}
	if closed, err := s.isSessionClosedTx(ctx, tx, st.ExamSessionID); err != nil {
		return contracts.Receipt{}, err
	} else if closed {
		return contracts.Receipt{}, newError(CodeAlreadyClosed, "exam session is closed")
	}
	if st.State != "ACTIVE" && st.State != "SUSPENDED" && st.State != "TIME_EXPIRED" {
		return contracts.Receipt{}, newError(CodeConflict, "sitting is not finalizable in state "+st.State)
	}
	seqs, err := s.committedSeqs(ctx, tx, sittingID)
	if err != nil {
		return contracts.Receipt{}, err
	}
	finalSeq := consecutiveAck(seqs)
	receipt, err := s.commitSubmission(ctx, tx, st, uuid.NewString(), st.ActiveEpoch, finalSeq, "system", "edge-finalize", "domain_finalize", reason, now)
	if err != nil {
		return contracts.Receipt{}, err
	}
	if err := tx.Commit(); err != nil {
		return contracts.Receipt{}, err
	}
	return receipt, nil
}

// EventBatchRequest carries the exact raw event objects of an incoming batch so
// events with unknown schema versions can be quarantined verbatim (including
// fields and values a v1 struct would drop).
type EventBatchRequest struct {
	BatchID     string
	SittingID   string
	ClientToken string
	Events      []json.RawMessage
}

// IngestEvents deduplicates by event_id and quarantines conflicting payloads or
// unknown schema versions. received_at is server-owned. The outer batch is
// validated against event-batch (which enforces the full v1 eventEnvelope only
// for schema_version == 1); each quarantined event is stored from its raw JSON.
func (s *Service) IngestEvents(ctx context.Context, batch EventBatchRequest, credential string) (contracts.EventAck, error) {
	rawEnvelope, err := json.Marshal(struct {
		BatchID     string            `json:"batch_id"`
		SittingID   string            `json:"sitting_id"`
		ClientToken string            `json:"client_token"`
		Events      []json.RawMessage `json:"events"`
	}{batch.BatchID, batch.SittingID, batch.ClientToken, batch.Events})
	if err != nil {
		return contracts.EventAck{}, newError(CodeInvalidInput, "invalid event batch")
	}
	if err := s.V.ValidateJSON("event-batch", rawEnvelope); err != nil {
		return contracts.EventAck{}, newError(CodeInvalidInput, "invalid event batch")
	}
	now := s.Now()
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return contracts.EventAck{}, err
	}
	defer tx.Rollback()
	st, err := s.getSitting(ctx, tx, batch.SittingID)
	if err != nil {
		return contracts.EventAck{}, err
	}
	if closed, err := s.isSessionClosedTx(ctx, tx, st.ExamSessionID); err != nil {
		return contracts.EventAck{}, err
	} else if closed {
		return contracts.EventAck{}, newError(CodeAlreadyClosed, "exam session is closed")
	}
	cs := s.checkCredentialTx(ctx, tx, st.SittingID, st.ActiveEpoch, credential)
	if cs == credInvalid {
		return contracts.EventAck{}, newError(CodeForbidden, "valid device credential required")
	}
	ack := contracts.EventAck{
		SittingID:        batch.SittingID,
		AcceptedEventIDs: []string{},
		Conflicts:        []contracts.EventConflict{},
		ServerTime:       now,
	}
	tokenMatch := cs == credOK
	eventsAnyNewQuarantineInserted := false
	hasHeartbeat, hasOffline := false, false
	for _, rawEv := range batch.Events {
		var m map[string]any
		dec := json.NewDecoder(bytes.NewReader(rawEv))
		dec.UseNumber()
		if err := dec.Decode(&m); err != nil {
			return contracts.EventAck{}, newError(CodeInvalidInput, "event must be a JSON object")
		}
		evID, _ := m["event_id"].(string)
		evSittingID, _ := m["sitting_id"].(string)
		schemaVersion := schemaVersionOf(m["schema_version"])
		if evSittingID != batch.SittingID {
			return contracts.EventAck{}, newError(CodeInvalidInput, "event sitting_id must match batch")
		}
		// Tenant/session binding rule (S-03): an event whose exam_session_id or
		// institution_id is present and non-empty must match the sitting; for
		// schema_version == 1 both fields are also mandatory. Any mismatch (or
		// missing v1 field) rejects the ENTIRE batch with 400 INVALID_INPUT and
		// rolls back all inserts so 0 new events and 0 new quarantine rows commit.
		// Non-v1 events omitting these fields are still quarantined verbatim with
		// unknown_schema_version below (never silently coerced or accepted).
		evSession, _ := m["exam_session_id"].(string)
		evInst, _ := m["institution_id"].(string)
		if (evSession != "" && evSession != st.ExamSessionID) || (schemaVersion == 1 && evSession == "") {
			return contracts.EventAck{}, newError(CodeInvalidInput, "event exam_session_id does not match sitting")
		}
		if (evInst != "" && evInst != st.InstitutionID) || (schemaVersion == 1 && evInst == "") {
			return contracts.EventAck{}, newError(CodeInvalidInput, "event institution_id does not match sitting")
		}
		var conflictReason string
		switch {
		case schemaVersion != 1:
			conflictReason = "unknown_schema_version"
		case !tokenMatch:
			conflictReason = "stale_client"
		}
		if conflictReason == "" {
			var ev contracts.EventEnvelope
			if err := json.Unmarshal(rawEv, &ev); err != nil {
				return contracts.EventAck{}, newError(CodeInvalidInput, "invalid event envelope")
			}
			ev.ReceivedAt = now
			canon := string(ev.CanonicalEventBytes())
			var existing string
			err := tx.QueryRowContext(ctx, `SELECT canonical_json FROM events WHERE event_id = ?`, ev.EventID).Scan(&existing)
			if err == nil {
				if existing == canon {
					ack.AcceptedEventIDs = append(ack.AcceptedEventIDs, ev.EventID)
					continue
				}
				conflictReason = "content_conflict"
			} else if err != sql.ErrNoRows {
				return contracts.EventAck{}, err
			} else {
				if _, err := tx.ExecContext(ctx, `INSERT INTO events (event_id, sitting_id, canonical_json, received_at)
					VALUES (?, ?, ?, ?)`, ev.EventID, ev.SittingID, canon, now); err != nil {
					return contracts.EventAck{}, err
				}
				payload, err := canonicalJSON(ev)
				if err != nil {
					return contracts.EventAck{}, err
				}
				if err := outboxTx(ctx, tx, st.ExamSessionID, st.SittingID, "event_envelope", "event:"+ev.EventID, json.RawMessage(payload), now); err != nil {
					return contracts.EventAck{}, err
				}
				if ev.Category == "technical" && ev.EventType == "heartbeat" {
					hasHeartbeat = true
				}
				if ev.Category == "technical" && ev.EventType == "client_offline" {
					hasOffline = true
				}
				ack.AcceptedEventIDs = append(ack.AcceptedEventIDs, ev.EventID)
				continue
			}
		}
		ack.Conflicts = append(ack.Conflicts, contracts.EventConflict{EventID: evID, Reason: conflictReason})
		q, inserted, err := quarantineTx(ctx, tx, st.SittingID, now, quarantineInput{
			Reason: conflictReason, RecordType: "event_envelope", Raw: m,
		})
		if err != nil {
			return contracts.EventAck{}, err
		}
		if inserted {
			if err := outboxTx(ctx, tx, st.ExamSessionID, st.SittingID, "quarantine_record", "quarantine:"+q.QuarantineID, q, now); err != nil {
				return contracts.EventAck{}, err
			}
			eventsAnyNewQuarantineInserted = true
		}
	}
	if err := s.V.Validate("event-ack", ack); err != nil {
		return contracts.EventAck{}, err
	}
	if eventsAnyNewQuarantineInserted {
		if err := s.bumpMutationTx(ctx, tx, st.SittingID, st.ExamSessionID, now); err != nil {
			return contracts.EventAck{}, err
		}
	}
	if cs == credOK {
		if err := s.touchConnectionTx(ctx, tx, st.SittingID, st.ExamSessionID, now, hasOffline, hasHeartbeat); err != nil {
			return contracts.EventAck{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return contracts.EventAck{}, err
	}
	return ack, nil
}

func schemaVersionOf(v any) int64 {
	switch n := v.(type) {
	case json.Number:
		i, err := n.Int64()
		if err != nil {
			return -1
		}
		return i
	case float64:
		return int64(n)
	case int:
		return int64(n)
	case int64:
		return n
	default:
		return -1
	}
}

// Transfer requires an authenticated invigilator (named StaffAccount, or the
// explicit DevMode StaffToken fallback). In one transaction it records transfer
// and staff_audit rows, revokes old device credentials, bumps active_epoch,
// stores the non-secret client_token reference, mints a new device credential
// bound to the new epoch and enqueues a credential-free outbox transfer item.
// The plaintext device_credential is returned once to the caller only; idempotent
// replays return the stored transfer fields without re-issuing a credential.
func (s *Service) Transfer(ctx context.Context, req contracts.TransferRequest, auth StaffAuth) (contracts.TransferResponse, error) {
	if err := s.V.Validate("transfer-request", req); err != nil {
		return contracts.TransferResponse{}, newError(CodeInvalidInput, "invalid transfer request")
	}
	trimmedReason := strings.TrimSpace(req.Reason)
	if trimmedReason == "" || utf8.RuneCountInString(trimmedReason) > 2000 {
		return contracts.TransferResponse{}, newError(CodeInvalidInput, "reason is required")
	}
	if err := s.verifyStaff(auth, "", RoleInvigilator); err != nil {
		return contracts.TransferResponse{}, err
	}
	if req.StaffID != auth.ID {
		return contracts.TransferResponse{}, newError(CodeForbidden, "staff_id does not match authenticated actor")
	}
	now := s.Now()
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return contracts.TransferResponse{}, err
	}
	defer tx.Rollback()

	st, err := s.getSitting(ctx, tx, req.SittingID)
	if err != nil {
		return contracts.TransferResponse{}, err
	}
	if err := s.verifyStaff(auth, st.InstitutionID, RoleInvigilator); err != nil {
		return contracts.TransferResponse{}, err
	}

	var resp contracts.TransferResponse
	err = tx.QueryRowContext(ctx, `SELECT transfer_id, sitting_id, new_epoch, new_client_token, highest_committed_seq, transferred_at, staff_id, reason
		FROM transfers WHERE transfer_id = ?`, req.TransferID).Scan(
		&resp.TransferID, &resp.SittingID, &resp.Epoch, &resp.ClientToken, &resp.HighestCommittedSeq, &resp.TransferredAt, &resp.StaffID, &resp.Reason)
	if err == nil {
		if resp.SittingID != req.SittingID || resp.StaffID != req.StaffID || resp.Reason != req.Reason {
			return contracts.TransferResponse{}, newError(CodeConflict, "transfer_id belongs to a different transfer")
		}
		return resp, nil
	}
	if err != sql.ErrNoRows {
		return contracts.TransferResponse{}, err
	}
	if closed, err := s.isSessionClosedTx(ctx, tx, st.ExamSessionID); err != nil {
		return contracts.TransferResponse{}, err
	} else if closed {
		return contracts.TransferResponse{}, newError(CodeAlreadyClosed, "exam session is closed")
	}
	// SUBMITTED/TIME_EXPIRED remain transferable for credential-rotation/recovery flows;
	// TERMINATED/CANCELLED are hard terminal and cannot be transferred.
	if st.State == "TERMINATED" || st.State == "CANCELLED" {
		return contracts.TransferResponse{}, newError(CodeConflict, "sitting is not transferable in terminal state")
	}
	newCred := uuid.NewString()
	role := RoleInvigilator
	if acct, ok := s.StaffCredentials[auth.ID]; ok && acct.Role != "" {
		role = acct.Role
	}
	resp = contracts.TransferResponse{
		TransferID:          req.TransferID,
		SittingID:           req.SittingID,
		Epoch:               st.ActiveEpoch + 1,
		ClientToken:         uuid.NewString(),
		HighestCommittedSeq: st.HighestCommittedSeq,
		TransferredAt:       now,
		StaffID:             req.StaffID,
		Reason:              req.Reason,
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO transfers
		(transfer_id, sitting_id, staff_id, reason, new_epoch, new_client_token, highest_committed_seq, transferred_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		resp.TransferID, resp.SittingID, resp.StaffID, resp.Reason, resp.Epoch, resp.ClientToken,
		resp.HighestCommittedSeq, resp.TransferredAt); err != nil {
		return contracts.TransferResponse{}, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE sittings SET active_epoch = ?, client_token = ?, updated_at = ?
		WHERE sitting_id = ?`, resp.Epoch, resp.ClientToken, now, resp.SittingID); err != nil {
		return contracts.TransferResponse{}, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE device_credentials SET revoked_at = ?
		WHERE sitting_id = ? AND revoked_at IS NULL`, now, resp.SittingID); err != nil {
		return contracts.TransferResponse{}, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO device_credentials
		(credential_hash, sitting_id, epoch, issued_at, revoked_at) VALUES (?, ?, ?, ?, NULL)`,
		sha256Hex(newCred), resp.SittingID, resp.Epoch, now); err != nil {
		return contracts.TransferResponse{}, err
	}
	if err := s.auditStaffTx(ctx, tx, auth.ID, role, "transfer", req.SittingID, req.Reason, now); err != nil {
		return contracts.TransferResponse{}, err
	}
	// Outbox/central copy never carries the plaintext device credential.
	outResp := resp
	outResp.DeviceCredential = nil
	payload, err := canonicalJSON(outResp)
	if err != nil {
		return contracts.TransferResponse{}, err
	}
	if err := outboxTx(ctx, tx, st.ExamSessionID, st.SittingID, "transfer", "transfer:"+resp.TransferID, json.RawMessage(payload), now); err != nil {
		return contracts.TransferResponse{}, err
	}
	if err := s.bumpMutationTx(ctx, tx, st.SittingID, st.ExamSessionID, now); err != nil {
		return contracts.TransferResponse{}, err
	}
	if err := tx.Commit(); err != nil {
		return contracts.TransferResponse{}, err
	}
	resp.DeviceCredential = &newCred
	return resp, nil
}

type OutboxRow struct {
	OutboxID      string
	ExamSessionID string
	ItemType      string
	DedupKey      string
	Payload       map[string]any
	CreatedAt     string
	Attempts      int64
}

func (s *Service) PendingOutbox(ctx context.Context, limit int) ([]OutboxRow, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT outbox_id, exam_session_id, item_type, dedup_key, payload_json, created_at, attempts
		FROM outbox WHERE delivered_at IS NULL ORDER BY created_at, outbox_id LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanOutboxRows(rows)
}

// PendingOutboxForSession returns pending items for a single exam session so a
// sync batch never mixes exam_session_id values.
func (s *Service) PendingOutboxForSession(ctx context.Context, sessionID string, limit int) ([]OutboxRow, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT outbox_id, exam_session_id, item_type, dedup_key, payload_json, created_at, attempts
		FROM outbox WHERE delivered_at IS NULL AND exam_session_id = ? ORDER BY created_at, outbox_id LIMIT ?`, sessionID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanOutboxRows(rows)
}

func scanOutboxRows(rows *sql.Rows) ([]OutboxRow, error) {
	var out []OutboxRow
	for rows.Next() {
		var r OutboxRow
		var payload string
		if err := rows.Scan(&r.OutboxID, &r.ExamSessionID, &r.ItemType, &r.DedupKey, &payload, &r.CreatedAt, &r.Attempts); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(payload), &r.Payload); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// RecordSyncAck marks every acknowledged outbox item delivered (never deleted)
// and records central's computed answer hashes for the operator-close gate.
func (s *Service) RecordSyncAck(ctx context.Context, ack contracts.SyncAck) error {
	now := s.Now()
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	seen := map[string]bool{}
	for _, id := range ack.AcceptedOutboxIDs {
		if _, err := tx.ExecContext(ctx, `UPDATE outbox SET delivered_at = ?, attempts = attempts + 1
			WHERE outbox_id = ? AND delivered_at IS NULL`, now, id); err != nil {
			return err
		}
		seen[id] = true
	}
	for _, c := range ack.Conflicts {
		if _, err := tx.ExecContext(ctx, `UPDATE outbox SET delivered_at = ?, attempts = attempts + 1
			WHERE outbox_id = ? AND delivered_at IS NULL`, now, c.OutboxID); err != nil {
			return err
		}
		seen[c.OutboxID] = true
	}
	for sittingID, hash := range ack.AnswerHashes {
		if _, err := tx.ExecContext(ctx, `INSERT INTO central_hashes (sitting_id, answer_hash, confirmed_at)
			VALUES (?, ?, ?) ON CONFLICT(sitting_id) DO UPDATE SET answer_hash = excluded.answer_hash, confirmed_at = excluded.confirmed_at`,
			sittingID, hash, now); err != nil {
			return err
		}
	}

	// L-03 watermarks: deduplicated conflict log per outbox_id plus per-sitting
	// conflict counts for this ack (unknown outbox IDs are skipped entirely).
	ackConflictCount := map[string]int{}
	seenConflictOutbox := map[string]bool{}
	for _, c := range ack.Conflicts {
		if seenConflictOutbox[c.OutboxID] {
			continue
		}
		seenConflictOutbox[c.OutboxID] = true
		var examSessionID, outboxItemType, dedupKey, payloadJSON, idxSittingID, idxItemType string
		err := tx.QueryRowContext(ctx, `SELECT o.exam_session_id, o.item_type, o.dedup_key, o.payload_json,
			COALESCE(oi.sitting_id, ''), COALESCE(oi.item_type, '')
			FROM outbox o LEFT JOIN outbox_index oi ON o.outbox_id = oi.outbox_id
			WHERE o.outbox_id = ?`, c.OutboxID).Scan(
			&examSessionID, &outboxItemType, &dedupKey, &payloadJSON, &idxSittingID, &idxItemType)
		if err == sql.ErrNoRows {
			continue
		}
		if err != nil {
			return err
		}
		sittingID := idxSittingID
		if sittingID == "" {
			var payloadMap map[string]any
			if err := json.Unmarshal([]byte(payloadJSON), &payloadMap); err != nil {
				return err
			}
			sittingID, _ = payloadMap["sitting_id"].(string)
		}
		itemType := idxItemType
		if itemType == "" {
			itemType = outboxItemType
		}
		dk := dedupKey
		if dk == "" {
			dk = c.DedupKey
		}
		var exists int
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM sync_conflicts WHERE outbox_id = ?)`, c.OutboxID).Scan(&exists); err != nil {
			return err
		}
		if exists == 0 {
			if _, err := tx.ExecContext(ctx, `INSERT INTO sync_conflicts
				(conflict_id, outbox_id, sitting_id, item_type, dedup_key, reason, recorded_at)
				VALUES (?, ?, ?, ?, ?, ?, ?)`,
				uuid.NewString(), c.OutboxID, sittingID, itemType, dk, c.Reason, now); err != nil {
				return err
			}
		}
		if sittingID != "" {
			ackConflictCount[sittingID]++
		}
	}
	var maxConflictID int64
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(id), 0) FROM sync_conflicts`).Scan(&maxConflictID); err != nil {
		return err
	}

	acceptedMaxRev := map[string]int64{}
	affectedSessions := map[string]bool{}
	seenAccounted := map[string]bool{}
	accountedIDs := []string{}
	for _, id := range ack.AcceptedOutboxIDs {
		if !seenAccounted[id] {
			seenAccounted[id] = true
			accountedIDs = append(accountedIDs, id)
		}
	}
	for _, c := range ack.Conflicts {
		if !seenAccounted[c.OutboxID] {
			seenAccounted[c.OutboxID] = true
			accountedIDs = append(accountedIDs, c.OutboxID)
		}
	}
	sort.Strings(accountedIDs)
	for _, outboxID := range accountedIDs {
		var examSessionID string
		err := tx.QueryRowContext(ctx, `SELECT exam_session_id FROM outbox WHERE outbox_id = ?`, outboxID).Scan(&examSessionID)
		if err == sql.ErrNoRows {
			continue
		}
		if err != nil {
			return err
		}
		if examSessionID != "" {
			affectedSessions[examSessionID] = true
		}
	}
	hashSittingIDs := make([]string, 0, len(ack.AnswerHashes))
	for sittingID := range ack.AnswerHashes {
		hashSittingIDs = append(hashSittingIDs, sittingID)
	}
	sort.Strings(hashSittingIDs)
	for _, sittingID := range hashSittingIDs {
		var examSessionID string
		err := tx.QueryRowContext(ctx, `SELECT exam_session_id FROM sittings WHERE sitting_id = ?`, sittingID).Scan(&examSessionID)
		if err == sql.ErrNoRows {
			continue
		}
		if err != nil {
			return err
		}
		if examSessionID != "" {
			affectedSessions[examSessionID] = true
		}
	}

	acceptedSeen := map[string]bool{}
	acceptedIDs := []string{}
	for _, id := range ack.AcceptedOutboxIDs {
		if !acceptedSeen[id] {
			acceptedSeen[id] = true
			acceptedIDs = append(acceptedIDs, id)
		}
	}
	sort.Strings(acceptedIDs)
	for _, outboxID := range acceptedIDs {
		var sittingID, itemType, payloadJSON string
		err := tx.QueryRowContext(ctx, `SELECT COALESCE(oi.sitting_id, ''), COALESCE(oi.item_type, o.item_type), o.payload_json
			FROM outbox o LEFT JOIN outbox_index oi ON o.outbox_id = oi.outbox_id
			WHERE o.outbox_id = ?`, outboxID).Scan(&sittingID, &itemType, &payloadJSON)
		if err == sql.ErrNoRows {
			continue
		}
		if err != nil {
			return err
		}
		if itemType != "receipt" {
			continue
		}
		var r contracts.Receipt
		if err := json.Unmarshal([]byte(payloadJSON), &r); err != nil {
			return err
		}
		rev := r.Revision
		if rev < 1 {
			rev = 1
		}
		sid := sittingID
		if sid == "" {
			sid = r.SittingID
		}
		if sid != "" && rev > acceptedMaxRev[sid] {
			acceptedMaxRev[sid] = rev
		}
	}

	sessionIDs := make([]string, 0, len(affectedSessions))
	for sessionID := range affectedSessions {
		sessionIDs = append(sessionIDs, sessionID)
	}
	sort.Strings(sessionIDs)
	for _, sessionID := range sessionIDs {
		rows, err := tx.QueryContext(ctx, `SELECT sitting_id FROM sittings WHERE exam_session_id = ? ORDER BY sitting_id`, sessionID)
		if err != nil {
			return err
		}
		sittingIDs := []string{}
		for rows.Next() {
			var sittingID string
			if err := rows.Scan(&sittingID); err != nil {
				rows.Close()
				return err
			}
			sittingIDs = append(sittingIDs, sittingID)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()

		for _, sittingID := range sittingIDs {
			if _, err := tx.ExecContext(ctx, `INSERT INTO sitting_health (sitting_id, exam_session_id, updated_at)
				VALUES (?, ?, ?) ON CONFLICT(sitting_id) DO NOTHING`, sittingID, sessionID, now); err != nil {
				return err
			}
			var curMut, confRev int64
			if err := tx.QueryRowContext(ctx, `SELECT mutation_seq, confirmed_receipt_revision FROM sitting_health WHERE sitting_id = ?`,
				sittingID).Scan(&curMut, &confRev); err != nil {
				return err
			}
			ops, err := s.committedOps(ctx, tx, sittingID)
			if err != nil {
				return err
			}
			localHash, _, err := contracts.CanonicalAnswerHash(sittingID, ops)
			if err != nil {
				return err
			}
			receipt, err := s.getReceipt(ctx, tx, sittingID)
			if err != nil {
				return err
			}
			nextConfRev := confRev
			if acceptedMaxRev[sittingID] > nextConfRev {
				nextConfRev = acceptedMaxRev[sittingID]
			}
			hashGateOK := (len(ops) == 0 && receipt == nil) || ack.AnswerHashes[sittingID] == localHash
			clean := ackConflictCount[sittingID] == 0 && hashGateOK
			if clean {
				if _, err := tx.ExecContext(ctx, `UPDATE sitting_health
					SET confirmed_receipt_revision = ?, last_clean_sync_at = ?, last_clean_sync_conflict_id = ?,
						last_synced_mutation_seq = ?, updated_at = ?
					WHERE sitting_id = ?`, nextConfRev, now, maxConflictID, curMut, now, sittingID); err != nil {
					return err
				}
			} else {
				if _, err := tx.ExecContext(ctx, `UPDATE sitting_health
					SET confirmed_receipt_revision = ?, updated_at = ?
					WHERE sitting_id = ?`, nextConfRev, now, sittingID); err != nil {
					return err
				}
			}
		}
	}
	return tx.Commit()
}

type CloseReport struct {
	ExamSessionID       string            `json:"exam_session_id"`
	PendingOutbox       int               `json:"pending_outbox"`
	UnsubmittedSittings []string          `json:"unsubmitted_sittings"`
	HashMismatches      map[string]string `json:"hash_mismatches"`
	ClosedAt            string            `json:"closed_at"`
	ConfirmedHashes     map[string]string `json:"confirmed_hashes"`
}

// OperatorClose enforces the retention gate: nothing may be deleted until
// every sitting in the session has a submission, all outbox items are delivered,
// central has confirmed matching submission hashes, and an operator closes the
// session. Closing seals the session against further writes and is idempotent.
func (s *Service) OperatorClose(ctx context.Context, sessionID string, auth StaffAuth, reason string) (CloseReport, error) {
	trimmedReason, err := validateStaffReason(reason)
	if err != nil {
		return CloseReport{}, err
	}
	if err := s.verifyStaff(auth, "", RoleOperator); err != nil {
		return CloseReport{}, err
	}
	now := s.Now()
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return CloseReport{}, err
	}
	defer tx.Rollback()
	role, err := s.checkStaffSessionScopeTx(ctx, tx, auth, sessionID)
	if err != nil {
		return CloseReport{}, err
	}

	var priorConfirmed, priorClosedAt string
	err = tx.QueryRowContext(ctx, `SELECT confirmed_hashes, closed_at FROM session_closures WHERE exam_session_id = ?`, sessionID).
		Scan(&priorConfirmed, &priorClosedAt)
	if err == nil {
		report := CloseReport{
			ExamSessionID:       sessionID,
			PendingOutbox:       0,
			UnsubmittedSittings: []string{},
			HashMismatches:      map[string]string{},
			ClosedAt:            priorClosedAt,
			ConfirmedHashes:     map[string]string{},
		}
		if err := json.Unmarshal([]byte(priorConfirmed), &report.ConfirmedHashes); err != nil {
			return CloseReport{}, err
		}
		if err := s.auditStaffTx(ctx, tx, auth.ID, role, "operator_close", sessionID, trimmedReason, now); err != nil {
			return CloseReport{}, err
		}
		if err := tx.Commit(); err != nil {
			return CloseReport{}, err
		}
		return report, nil
	}
	if err != sql.ErrNoRows {
		return CloseReport{}, err
	}

	var pending int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM outbox WHERE exam_session_id = ? AND delivered_at IS NULL`, sessionID).Scan(&pending); err != nil {
		return CloseReport{}, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT st.sitting_id, st.state, s.answer_hash, c.answer_hash
		FROM sittings st
		LEFT JOIN submissions s ON s.sitting_id = st.sitting_id
		LEFT JOIN central_hashes c ON c.sitting_id = st.sitting_id
		WHERE st.exam_session_id = ?`, sessionID)
	if err != nil {
		return CloseReport{}, err
	}
	type closeSittingRow struct {
		sittingID           string
		state               string
		edgeHash, centralHs sql.NullString
	}
	closeRows := []closeSittingRow{}
	for rows.Next() {
		var r closeSittingRow
		if err := rows.Scan(&r.sittingID, &r.state, &r.edgeHash, &r.centralHs); err != nil {
			rows.Close()
			return CloseReport{}, err
		}
		closeRows = append(closeRows, r)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return CloseReport{}, err
	}
	rows.Close()

	report := CloseReport{
		ExamSessionID:       sessionID,
		PendingOutbox:       pending,
		UnsubmittedSittings: []string{},
		HashMismatches:      map[string]string{},
		ConfirmedHashes:     map[string]string{},
		ClosedAt:            now,
	}
	for _, r := range closeRows {
		switch {
		case r.edgeHash.Valid:
			if !r.centralHs.Valid || r.centralHs.String != r.edgeHash.String {
				report.HashMismatches[r.sittingID] = "edge=" + r.edgeHash.String + " central=" + r.centralHs.String
			} else {
				report.ConfirmedHashes[r.sittingID] = r.edgeHash.String
			}
		case r.state == "CANCELLED" || r.state == "TERMINATED":
			ops, err := s.committedOps(ctx, tx, r.sittingID)
			if err != nil {
				return CloseReport{}, err
			}
			localHash, _, err := contracts.CanonicalAnswerHash(r.sittingID, ops)
			if err != nil {
				return CloseReport{}, err
			}
			if (len(ops) == 0 && !r.centralHs.Valid) || (r.centralHs.Valid && r.centralHs.String == localHash) {
				report.ConfirmedHashes[r.sittingID] = localHash
			} else {
				report.HashMismatches[r.sittingID] = "edge=" + localHash + " central=" + r.centralHs.String
			}
		default:
			report.UnsubmittedSittings = append(report.UnsubmittedSittings, r.sittingID)
		}
	}
	sort.Strings(report.UnsubmittedSittings)
	if pending > 0 || len(report.UnsubmittedSittings) > 0 || len(report.HashMismatches) > 0 {
		return report, newError(CodeConflict, "session cannot be closed yet", report)
	}
	confirmed, err := canonicalJSON(report.ConfirmedHashes)
	if err != nil {
		return CloseReport{}, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO session_closures (exam_session_id, confirmed_hashes, closed_at)
		VALUES (?, ?, ?)`, sessionID, confirmed, now); err != nil {
		return CloseReport{}, err
	}
	if err := s.auditStaffTx(ctx, tx, auth.ID, role, "operator_close", sessionID, trimmedReason, now); err != nil {
		return CloseReport{}, err
	}
	if err := tx.Commit(); err != nil {
		return CloseReport{}, err
	}
	return report, nil
}

// PurgeClosedSession removes the edge's copy only after OperatorClose succeeded.
// staff_audit rows (and central audit records) survive purge by design.
func (s *Service) PurgeClosedSession(ctx context.Context, sessionID string, auth StaffAuth, reason string) error {
	trimmedReason, err := validateStaffReason(reason)
	if err != nil {
		return err
	}
	if err := s.verifyStaff(auth, "", RoleOperator); err != nil {
		return err
	}
	now := s.Now()
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	role, err := s.checkStaffSessionScopeTx(ctx, tx, auth, sessionID)
	if err != nil {
		return err
	}
	if acct, ok := s.StaffCredentials[auth.ID]; ok && acct.InstitutionID != "" {
		var sittingCount int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM sittings WHERE exam_session_id = ?`, sessionID).Scan(&sittingCount); err != nil {
			return err
		}
		if sittingCount == 0 {
			var purgeOne int
			err := tx.QueryRowContext(ctx, `SELECT 1 FROM staff_audit
				WHERE action = 'purge_closed_session' AND target = ? AND actor = ? LIMIT 1`, sessionID, auth.ID).Scan(&purgeOne)
			if err == sql.ErrNoRows {
				return newError(CodeForbidden, "staff institution scope mismatch")
			}
			if err != nil {
				return err
			}
		}
	}
	var closed string
	err = tx.QueryRowContext(ctx, `SELECT closed_at FROM session_closures WHERE exam_session_id = ?`, sessionID).Scan(&closed)
	if err == sql.ErrNoRows {
		return newError(CodeConflict, "session is not closed")
	}
	if err != nil {
		return err
	}
	var pendingOutbox int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM outbox WHERE exam_session_id = ? AND delivered_at IS NULL`, sessionID).Scan(&pendingOutbox); err != nil {
		return err
	}
	if pendingOutbox > 0 {
		return newError(CodeConflict, "outbox is not fully delivered")
	}
	var unsubmitted int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM sittings st
		LEFT JOIN submissions s ON s.sitting_id = st.sitting_id
		WHERE st.exam_session_id = ? AND s.sitting_id IS NULL
		AND st.state NOT IN ('CANCELLED', 'TERMINATED')`, sessionID).Scan(&unsubmitted); err != nil {
		return err
	}
	if unsubmitted > 0 {
		return newError(CodeConflict, "session has unsubmitted sittings")
	}
	for _, query := range []string{
		`DELETE FROM outbox_index WHERE exam_session_id = ?`,
		`DELETE FROM sitting_health WHERE exam_session_id = ?`,
		`DELETE FROM retention_holds WHERE exam_session_id = ?`,
		`DELETE FROM sync_conflicts WHERE sitting_id IN (SELECT sitting_id FROM sittings WHERE exam_session_id = ?)`,
		`DELETE FROM sitting_state_meta WHERE sitting_id IN (SELECT sitting_id FROM sittings WHERE exam_session_id = ?)`,
	} {
		if _, err := tx.ExecContext(ctx, query, sessionID); err != nil {
			return err
		}
	}
	for _, table := range []string{"outbox", "answer_ops", "events", "quarantine", "transfers", "submissions", "central_hashes", "device_credentials", "sittings"} {
		query := fmt.Sprintf(`DELETE FROM %s WHERE sitting_id IN (SELECT sitting_id FROM sittings WHERE exam_session_id = ?)`, table)
		if table == "outbox" {
			query = `DELETE FROM outbox WHERE exam_session_id = ?`
		}
		if _, err := tx.ExecContext(ctx, query, sessionID); err != nil {
			return err
		}
	}
	if err := s.auditStaffTx(ctx, tx, auth.ID, role, "purge_closed_session", sessionID, trimmedReason, now); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Service) checkStaffSessionScopeTx(ctx context.Context, tx *sql.Tx, auth StaffAuth, sessionID string) (string, error) {
	role := RoleOperator
	if acct, ok := s.StaffCredentials[auth.ID]; ok {
		if acct.Role != "" {
			role = acct.Role
		}
		if acct.InstitutionID != "" {
			var mismatch int
			if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM sittings
				WHERE exam_session_id = ? AND institution_id <> ?`, sessionID, acct.InstitutionID).Scan(&mismatch); err != nil {
				return "", err
			}
			if mismatch > 0 {
				return "", newError(CodeForbidden, "staff institution scope mismatch")
			}
			var sittingCount int
			if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM sittings
				WHERE exam_session_id = ?`, sessionID).Scan(&sittingCount); err != nil {
				return "", err
			}
			if sittingCount == 0 {
				var auditOne int
				err := tx.QueryRowContext(ctx, `SELECT 1 FROM staff_audit
					WHERE target = ? AND actor = ? LIMIT 1`, sessionID, auth.ID).Scan(&auditOne)
				if err == sql.ErrNoRows {
					return "", newError(CodeForbidden, "staff institution scope mismatch")
				}
				if err != nil {
					return "", err
				}
			}
		}
	}
	return role, nil
}

func nullString(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func nullable(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// SortedQuestionIDs is used by tests to assert deterministic answer ordering.
func SortedQuestionIDs(m map[string]string) []string {
	ids := make([]string, 0, len(m))
	for k := range m {
		ids = append(ids, k)
	}
	sort.Strings(ids)
	return ids
}
