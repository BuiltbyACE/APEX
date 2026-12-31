// Package central implements the stub central receiver used by the
// edge-to-central outbox milestone. It stores the full operation stream, events,
// receipts and quarantined records with idempotent deduplication, and computes
// canonical answer hashes from its own committed data before acknowledging.
package central

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"apex/backend/internal/contracts"
	"apex/backend/internal/deviceauth"
	"apex/backend/internal/domain"
	"apex/backend/internal/store"
)

type Config struct {
	AuthToken   string
	TLSCertPath string
	TLSKeyPath  string
	DevMode     bool
}

// ValidateConfig enforces non-dev central startup safety: an explicit bearer
// token and a valid TLS certificate/key pair are mandatory unless DevMode is set.
func ValidateConfig(cfg Config) error {
	if cfg.DevMode {
		return nil
	}
	if strings.TrimSpace(cfg.AuthToken) == "" {
		return fmt.Errorf("non-dev central startup requires AuthToken")
	}
	if strings.TrimSpace(cfg.TLSCertPath) == "" || strings.TrimSpace(cfg.TLSKeyPath) == "" {
		return fmt.Errorf("non-dev central startup requires TLS cert and key paths")
	}
	if _, err := tls.LoadX509KeyPair(cfg.TLSCertPath, cfg.TLSKeyPath); err != nil {
		return fmt.Errorf("non-dev central startup TLS cert/key invalid")
	}
	return nil
}

type Server struct {
	DB               *store.DB
	V                *contracts.Validator
	AuthToken        string
	DevMode          bool
	StaffCredentials map[string]domain.StaffAccount
	DeviceSecrets    map[string]string
	deviceMu         sync.RWMutex
	Now              func() string
}

func New(db *store.DB, v *contracts.Validator, authToken string) *Server {
	return &Server{
		DB: db, V: v, AuthToken: authToken, Now: contracts.UTCNow,
		StaffCredentials: map[string]domain.StaffAccount{},
		DeviceSecrets:    map[string]string{},
	}
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	mux.HandleFunc("POST /api/v1/edge/sync", s.sync)
	mux.HandleFunc("GET /api/v1/inspect/sittings/{id}", s.inspect)
	return mux
}

func sha256HexStr(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func secretEqualStr(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	ha := sha256.Sum256([]byte(a))
	hb := sha256.Sum256([]byte(b))
	return subtle.ConstantTimeCompare(ha[:], hb[:]) == 1
}

func (s *Server) checkAuth(r *http.Request) bool {
	if s.AuthToken == "" {
		return false
	}
	return secretEqualStr(r.Header.Get("Authorization"), "Bearer "+s.AuthToken)
}

// ConfigureDeviceSecret loads a provisioned device secret at startup without
// clearing a persisted revocation. Use RegisterDevice to explicitly re-admit.
func (s *Server) ConfigureDeviceSecret(ctx context.Context, id, secret string) error {
	if strings.TrimSpace(id) == "" || strings.TrimSpace(secret) == "" {
		return fmt.Errorf("device id and secret are required")
	}
	if _, err := s.DB.ExecContext(ctx, `INSERT INTO edge_devices (edge_device_id, secret_hash, created_at, revoked_at)
		VALUES (?, ?, ?, NULL)
		ON CONFLICT(edge_device_id) DO UPDATE SET secret_hash = excluded.secret_hash`,
		id, sha256HexStr(secret), s.Now()); err != nil {
		return err
	}
	s.deviceMu.Lock()
	s.DeviceSecrets[id] = secret
	s.deviceMu.Unlock()
	return nil
}

// RegisterDevice registers (or re-enables) an edge device with its secret.
func (s *Server) RegisterDevice(ctx context.Context, id, secret string) error {
	if strings.TrimSpace(id) == "" || strings.TrimSpace(secret) == "" {
		return fmt.Errorf("device id and secret are required")
	}
	if _, err := s.DB.ExecContext(ctx, `INSERT INTO edge_devices (edge_device_id, secret_hash, created_at, revoked_at)
		VALUES (?, ?, ?, NULL)
		ON CONFLICT(edge_device_id) DO UPDATE SET secret_hash = excluded.secret_hash, revoked_at = NULL`,
		id, sha256HexStr(secret), s.Now()); err != nil {
		return err
	}
	s.deviceMu.Lock()
	s.DeviceSecrets[id] = secret
	s.deviceMu.Unlock()
	return nil
}

// RevokeDevice durably marks the device revoked and removes its cached secret.
func (s *Server) RevokeDevice(ctx context.Context, id string) error {
	if _, err := s.DB.ExecContext(ctx, `UPDATE edge_devices SET revoked_at = ? WHERE edge_device_id = ?`, s.Now(), id); err != nil {
		return err
	}
	s.deviceMu.Lock()
	delete(s.DeviceSecrets, id)
	s.deviceMu.Unlock()
	return nil
}

func (s *Server) deviceSecret(id string) (string, bool) {
	s.deviceMu.RLock()
	defer s.deviceMu.RUnlock()
	sec, ok := s.DeviceSecrets[id]
	return sec, ok
}

// verifyDeviceHMAC checks timestamp freshness, registered non-revoked device
// status, stored secret hash, and HMAC signature in constant time.
func (s *Server) verifyDeviceHMAC(r *http.Request, raw []byte) (string, int) {
	devID := r.Header.Get(deviceauth.HeaderDeviceID)
	ts := r.Header.Get(deviceauth.HeaderTimestamp)
	sig := r.Header.Get(deviceauth.HeaderSignature)
	if devID == "" || ts == "" || sig == "" {
		return "", http.StatusUnauthorized
	}
	tStamp, errT := time.Parse(time.RFC3339Nano, ts)
	tNow, errN := time.Parse(time.RFC3339Nano, s.Now())
	if errT != nil || errN != nil {
		return "", http.StatusUnauthorized
	}
	skew := tNow.Sub(tStamp)
	if skew < 0 {
		skew = -skew
	}
	if skew > 5*time.Minute {
		return "", http.StatusUnauthorized
	}
	secret, ok := s.deviceSecret(devID)
	if !ok || secret == "" {
		return "", http.StatusForbidden
	}
	var storedHash string
	var revoked sql.NullString
	err := s.DB.QueryRowContext(r.Context(), `SELECT secret_hash, revoked_at FROM edge_devices WHERE edge_device_id = ?`, devID).
		Scan(&storedHash, &revoked)
	if err != nil || revoked.Valid || !secretEqualStr(storedHash, sha256HexStr(secret)) {
		return "", http.StatusForbidden
	}
	if !deviceauth.Verify(secret, devID, ts, sig, raw) {
		return "", http.StatusUnauthorized
	}
	return devID, 0
}

func (s *Server) sync(w http.ResponseWriter, r *http.Request) {
	raw := readBody(r)
	if s.AuthToken != "" || !s.DevMode {
		if !s.checkAuth(r) {
			writeError(w, http.StatusForbidden, "unauthorized")
			return
		}
	}
	headerDeviceID := ""
	if !s.DevMode {
		devID, status := s.verifyDeviceHMAC(r, raw)
		if status != 0 {
			writeError(w, status, "unauthorized")
			return
		}
		headerDeviceID = devID
	}
	var batch contracts.SyncBatch
	if err := s.V.DecodeJSON("sync-batch", raw, &batch); err != nil {
		writeError(w, http.StatusBadRequest, "invalid sync batch")
		return
	}
	if !s.DevMode && headerDeviceID != batch.EdgeDeviceID {
		writeError(w, http.StatusForbidden, "unauthorized")
		return
	}
	ack, err := s.Apply(r.Context(), batch)
	if err != nil {
		var de *domain.Error
		if errors.As(err, &de) {
			writeError(w, domain.HTTPStatus(err), de.Message)
			return
		}
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	writeJSON(w, http.StatusOK, ack)
}

// Apply commits accepted items, per-item quarantines and the ack record in one
// transaction. A poison, malformed or conflicting item is isolated into
// SyncAck.conflicts and quarantine; it never aborts the batch or blocks the edge
// outbox. Batch-level validation (sync-batch schema) and sync_id identity
// mismatches are still rejected as whole requests.
func (s *Server) Apply(ctx context.Context, batch contracts.SyncBatch) (contracts.SyncAck, error) {
	now := s.Now()
	if err := s.V.Validate("sync-batch", batch); err != nil {
		return contracts.SyncAck{}, domain.NewInvalidInput("invalid sync batch")
	}
	requestHash, err := batchRequestHash(batch)
	if err != nil {
		return contracts.SyncAck{}, err
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return contracts.SyncAck{}, err
	}
	defer tx.Rollback()

	var cached, storedDevice, storedSession string
	err = tx.QueryRowContext(ctx, `SELECT edge_device_id, exam_session_id, ack_json FROM sync_batches WHERE sync_id = ?`, batch.SyncID).
		Scan(&storedDevice, &storedSession, &cached)
	if err == nil {
		// A cached sync_id response is only valid for the identical sender, session
		// and item set; reusing sync_id for anything else is a 409 and leaves the
		// original cached ack untouched.
		if storedDevice != batch.EdgeDeviceID || storedSession != batch.ExamSessionID {
			return contracts.SyncAck{}, domain.NewConflict("sync_id reused with different edge_device_id or exam_session_id")
		}
		var storedHash string
		hashErr := tx.QueryRowContext(ctx, `SELECT request_hash FROM sync_batch_requests WHERE sync_id = ?`, batch.SyncID).Scan(&storedHash)
		if hashErr == nil && storedHash != requestHash {
			return contracts.SyncAck{}, domain.NewConflict("sync_id reused with different items")
		}
		if hashErr != nil && hashErr != sql.ErrNoRows {
			return contracts.SyncAck{}, hashErr
		}
		var ack contracts.SyncAck
		if err := json.Unmarshal([]byte(cached), &ack); err != nil {
			return contracts.SyncAck{}, err
		}
		return ack, nil
	}
	if err != sql.ErrNoRows {
		return contracts.SyncAck{}, err
	}

	ack := contracts.SyncAck{
		SyncID:            batch.SyncID,
		AcceptedOutboxIDs: []string{},
		Conflicts:         []contracts.SyncConflict{},
		AnswerHashes:      map[string]string{},
		CommittedAt:       now,
	}
	accounted := map[string]bool{}
	for _, item := range batch.Items {
		if accounted[item.OutboxID] {
			continue // each outbox_id is accounted for at most once per ack
		}
		accounted[item.OutboxID] = true

		payloadBytes, err := canonicalBytes(item.Payload)
		if err != nil {
			// Non-marshalable payload values cannot arrive via JSON, but stay safe.
			ack.Conflicts = append(ack.Conflicts, contracts.SyncConflict{
				OutboxID: item.OutboxID, DedupKey: nonEmptyKey(item.DedupKey, item.OutboxID), Reason: "invalid_payload",
			})
			if err := s.centralQuarantineTx(ctx, tx, item, "invalid_payload", now); err != nil {
				return contracts.SyncAck{}, err
			}
			continue
		}

		reason, dedupKey, err := s.applyItem(ctx, tx, item, payloadBytes, batch.ExamSessionID, now)
		if err != nil {
			return contracts.SyncAck{}, err
		}
		dedupKey = nonEmptyKey(dedupKey, item.DedupKey)
		dedupKey = nonEmptyKey(dedupKey, item.OutboxID)
		if reason != "" {
			ack.Conflicts = append(ack.Conflicts, contracts.SyncConflict{
				OutboxID: item.OutboxID, DedupKey: dedupKey, Reason: reason,
			})
			if err := s.centralQuarantineTx(ctx, tx, item, reason, now); err != nil {
				return contracts.SyncAck{}, err
			}
			continue
		}
		// sync_dedup is an observability index of accepted canonical keys only;
		// authoritative idempotency lives in the domain tables themselves.
		if _, err := tx.ExecContext(ctx, `INSERT INTO sync_dedup (item_type, dedup_key, canonical_json, first_seen_at)
			VALUES (?, ?, ?, ?) ON CONFLICT (item_type, dedup_key) DO NOTHING`,
			item.ItemType, dedupKey, string(payloadBytes), now); err != nil {
			return contracts.SyncAck{}, err
		}
		ack.AcceptedOutboxIDs = append(ack.AcceptedOutboxIDs, item.OutboxID)
	}

	hashes, err := computeAnswerHashes(ctx, tx)
	if err != nil {
		return contracts.SyncAck{}, err
	}
	ack.AnswerHashes = hashes
	if err := s.V.Validate("sync-ack", ack); err != nil {
		return contracts.SyncAck{}, fmt.Errorf("internal sync-ack failed schema: %w", err)
	}

	ackJSON, err := json.Marshal(ack)
	if err != nil {
		return contracts.SyncAck{}, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO sync_batches (sync_id, edge_device_id, exam_session_id, committed_at, ack_json)
		VALUES (?, ?, ?, ?, ?)`, batch.SyncID, batch.EdgeDeviceID, batch.ExamSessionID, now, string(ackJSON)); err != nil {
		return contracts.SyncAck{}, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO sync_batch_requests (sync_id, request_hash) VALUES (?, ?)`,
		batch.SyncID, requestHash); err != nil {
		return contracts.SyncAck{}, err
	}
	if err := tx.Commit(); err != nil {
		return contracts.SyncAck{}, err
	}
	return ack, nil
}

func batchRequestHash(batch contracts.SyncBatch) (string, error) {
	b, err := canonicalBytes(struct {
		EdgeDeviceID  string               `json:"edge_device_id"`
		ExamSessionID string               `json:"exam_session_id"`
		Items         []contracts.SyncItem `json:"items"`
	}{batch.EdgeDeviceID, batch.ExamSessionID, batch.Items})
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}

func canonicalBytes(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

func nonEmptyKey(key, fallback string) string {
	if key != "" {
		return key
	}
	return fallback
}

func peekSchemaVersion(payload []byte) int64 {
	dec := json.NewDecoder(bytes.NewReader(payload))
	dec.UseNumber()
	var m map[string]any
	if err := dec.Decode(&m); err != nil {
		return -1
	}
	switch n := m["schema_version"].(type) {
	case json.Number:
		i, err := n.Int64()
		if err != nil {
			return -1
		}
		return i
	case float64:
		return int64(n)
	default:
		return -1
	}
}

func stripReceivedAt(raw string) string {
	var m map[string]any
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		return raw
	}
	delete(m, "received_at")
	b, err := canonicalBytes(m)
	if err != nil {
		return raw
	}
	return string(b)
}

// applyItem validates and applies one item against its domain table. The
// returned reason is "", "invalid_payload", "content_conflict" or
// "unknown_schema_version"; per-item conflicts never return a Go error that
// would roll back sibling items. dedupKey is derived from validated content.
func (s *Server) applyItem(ctx context.Context, tx *sql.Tx, item contracts.SyncItem, payload []byte, batchSessionID, now string) (string, string, error) {
	switch item.ItemType {
	case "answer_operation":
		var op contracts.AnswerOperation
		if err := s.V.DecodeJSON("answer-operation", payload, &op); err != nil {
			return "invalid_payload", item.DedupKey, nil
		}
		dedupKey := fmt.Sprintf("%s/%d/%d", op.SittingID, op.Epoch, op.Seq)
		var existing contracts.AnswerOperation
		err := tx.QueryRowContext(ctx, `SELECT sitting_id, epoch, seq, question_id, value, client_time
			FROM answer_ops WHERE sitting_id = ? AND epoch = ? AND seq = ?`,
			op.SittingID, op.Epoch, op.Seq).Scan(
			&existing.SittingID, &existing.Epoch, &existing.Seq, &existing.QuestionID, &existing.Value, &existing.ClientTime)
		if err == nil {
			if existing == op {
				return "", dedupKey, nil
			}
			return "content_conflict", dedupKey, nil
		}
		if err != sql.ErrNoRows {
			return "", dedupKey, err
		}
		cj, err := canonicalBytes(op)
		if err != nil {
			return "", dedupKey, err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO answer_ops
			(sitting_id, epoch, seq, question_id, value, client_time, canonical_json, committed_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			op.SittingID, op.Epoch, op.Seq, op.QuestionID, op.Value, op.ClientTime, string(cj), now)
		return "", dedupKey, err

	case "event_envelope":
		dedupKey := item.DedupKey
		if peekSchemaVersion(payload) != 1 {
			// Keep unknown versions verbatim in quarantine; never coerce or drop them.
			return "unknown_schema_version", dedupKey, nil
		}
		var ev contracts.EventEnvelope
		if err := s.V.DecodeJSON("event-envelope", payload, &ev); err != nil {
			return "invalid_payload", item.DedupKey, nil
		}
		dedupKey = "event:" + ev.EventID
		if ev.ExamSessionID != batchSessionID {
			return "invalid_payload", dedupKey, nil
		}
		var existing string
		err := tx.QueryRowContext(ctx, `SELECT canonical_json FROM events WHERE event_id = ?`, ev.EventID).Scan(&existing)
		if err == nil {
			// received_at is server-owned on both sides; compare canonical event
			// content with received_at removed on both sides.
			if stripReceivedAt(existing) == stripReceivedAt(string(ev.CanonicalEventBytes())) {
				return "", dedupKey, nil
			}
			return "content_conflict", dedupKey, nil
		}
		if err != sql.ErrNoRows {
			return "", dedupKey, err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO events (event_id, sitting_id, canonical_json, received_at)
			VALUES (?, ?, ?, ?)`, ev.EventID, ev.SittingID, string(ev.CanonicalEventBytes()), now)
		return "", dedupKey, err

	case "receipt":
		var r contracts.Receipt
		if err := s.V.DecodeJSON("receipt", payload, &r); err != nil {
			return "invalid_payload", item.DedupKey, nil
		}
		rRev := r.Revision
		if rRev == 0 {
			rRev = 1
		}
		dedupKey := "receipt:" + r.SubmissionID
		if rRev != 1 {
			dedupKey = "receipt:" + r.SubmissionID + ":" + strconv.FormatInt(rRev, 10)
		}
		var existing contracts.Receipt
		err := tx.QueryRowContext(ctx, `SELECT submission_id, sitting_id, epoch, final_seq, answer_hash, status, submitted_at
			FROM submissions WHERE sitting_id = ?`, r.SittingID).Scan(
			&existing.SubmissionID, &existing.SittingID, &existing.Epoch, &existing.FinalSeq,
			&existing.AnswerHash, &existing.Status, &existing.SubmittedAt)
		if err == nil {
			var exRev int64
			if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(revision), 1) FROM submission_revisions WHERE submission_id = ?`,
				existing.SubmissionID).Scan(&exRev); err != nil {
				return "", dedupKey, err
			}
			if existing.SubmissionID != r.SubmissionID || existing.SittingID != r.SittingID ||
				existing.Epoch != r.Epoch || existing.SubmittedAt != r.SubmittedAt {
				return "content_conflict", dedupKey, nil
			}
			sameTuple := r.FinalSeq == existing.FinalSeq && r.AnswerHash == existing.AnswerHash && r.Status == existing.Status
			if rRev == exRev {
				if sameTuple {
					return "", dedupKey, nil
				}
				return "content_conflict", dedupKey, nil
			}
			if rRev < exRev {
				return "", dedupKey, nil
			}
			if _, err := tx.ExecContext(ctx, `UPDATE submissions SET final_seq = ?, answer_hash = ?, status = ? WHERE sitting_id = ?`,
				r.FinalSeq, r.AnswerHash, r.Status, r.SittingID); err != nil {
				return "", dedupKey, err
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO submission_revisions
				(submission_id, revision, sitting_id, epoch, final_seq, answer_hash, status, submitted_at, cause, actor_id, reason, created_at)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?, 'central_sync', 'central-sync', '', ?)
				ON CONFLICT (submission_id, revision) DO NOTHING`,
				r.SubmissionID, rRev, r.SittingID, r.Epoch, r.FinalSeq, r.AnswerHash, r.Status, r.SubmittedAt, now); err != nil {
				return "", dedupKey, err
			}
			return "", dedupKey, nil
		}
		if err != sql.ErrNoRows {
			return "", dedupKey, err
		}
		var otherSitting string
		err = tx.QueryRowContext(ctx, `SELECT sitting_id FROM submissions WHERE submission_id = ?`, r.SubmissionID).Scan(&otherSitting)
		if err == nil {
			return "content_conflict", dedupKey, nil
		}
		if err != sql.ErrNoRows {
			return "", dedupKey, err
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO submissions
			(submission_id, sitting_id, epoch, final_seq, answer_hash, status, submitted_at)
			VALUES (?, ?, ?, ?, ?, ?, ?)`,
			r.SubmissionID, r.SittingID, r.Epoch, r.FinalSeq, r.AnswerHash, r.Status, r.SubmittedAt); err != nil {
			return "", dedupKey, err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO submission_revisions
			(submission_id, revision, sitting_id, epoch, final_seq, answer_hash, status, submitted_at, cause, actor_id, reason, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, 'central_sync', 'central-sync', '', ?)
			ON CONFLICT (submission_id, revision) DO NOTHING`,
			r.SubmissionID, rRev, r.SittingID, r.Epoch, r.FinalSeq, r.AnswerHash, r.Status, r.SubmittedAt, now)
		if err != nil {
			return "", dedupKey, err
		}
		return "", dedupKey, nil

	case "quarantine_record":
		var q contracts.QuarantineRecord
		if err := s.V.DecodeJSON("quarantine-record", payload, &q); err != nil {
			return "invalid_payload", item.DedupKey, nil
		}
		dedupKey := "quarantine:" + q.QuarantineID
		rawKey, err := canonicalBytes(q.RawPayload)
		if err != nil {
			return "invalid_payload", dedupKey, nil
		}
		var exSitting, exReason, exType, exRawKey, exDisposition string
		err = tx.QueryRowContext(ctx, `SELECT sitting_id, reason, record_type, raw_key, disposition FROM quarantine WHERE quarantine_id = ?`,
			q.QuarantineID).Scan(&exSitting, &exReason, &exType, &exRawKey, &exDisposition)
		if err == nil {
			if !(exSitting == q.SittingID && exReason == q.Reason && exType == q.RecordType && exRawKey == string(rawKey)) {
				return "content_conflict", dedupKey, nil
			}
			switch {
			case exDisposition == q.Disposition:
				return "", dedupKey, nil
			case exDisposition == "PENDING_REVIEW" && (q.Disposition == "ACCEPTED" || q.Disposition == "REJECTED"):
				storedPayload, err := canonicalBytes(q)
				if err != nil {
					return "", dedupKey, err
				}
				if _, err := tx.ExecContext(ctx, `UPDATE quarantine SET disposition = ?, raw_json = ? WHERE quarantine_id = ?`,
					q.Disposition, string(storedPayload), q.QuarantineID); err != nil {
					return "", dedupKey, err
				}
				return "", dedupKey, nil
			case (exDisposition == "ACCEPTED" || exDisposition == "REJECTED") && q.Disposition == "PENDING_REVIEW":
				return "", dedupKey, nil
			default:
				return "content_conflict", dedupKey, nil
			}
		}
		if err != sql.ErrNoRows {
			return "", dedupKey, err
		}
		storedPayload, err := canonicalBytes(q)
		if err != nil {
			return "", dedupKey, err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO quarantine
			(quarantine_id, sitting_id, reason, record_type, raw_key, raw_json, quarantined_at, disposition)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT (sitting_id, reason, record_type, raw_key) DO NOTHING`,
			q.QuarantineID, q.SittingID, q.Reason, q.RecordType, string(rawKey), string(storedPayload), q.QuarantinedAt, q.Disposition)
		return "", dedupKey, err

	case "transfer":
		// S-07: v1 transfer sync items must carry real staff_id and reason and must
		// never carry a device_credential (plaintext credentials never sync).
		// Old v1 payloads lacking staff_id/reason or carrying device_credential are
		// explicitly rejected as invalid_payload conflicts (never coerced to stub).
		var tr contracts.TransferResponse
		if err := s.V.DecodeJSON("transfer-response", payload, &tr); err != nil {
			return "invalid_payload", item.DedupKey, nil
		}
		if tr.DeviceCredential != nil || strings.TrimSpace(tr.StaffID) == "" || strings.TrimSpace(tr.Reason) == "" {
			return "invalid_payload", item.DedupKey, nil
		}
		dedupKey := "transfer:" + tr.TransferID
		var exSitting, exToken, exTime, exStaff, exReason string
		var exEpoch, exHigh int64
		err := tx.QueryRowContext(ctx, `SELECT sitting_id, new_epoch, new_client_token, highest_committed_seq, transferred_at, staff_id, reason
			FROM transfers WHERE transfer_id = ?`, tr.TransferID).Scan(&exSitting, &exEpoch, &exToken, &exHigh, &exTime, &exStaff, &exReason)
		if err == nil {
			if exSitting == tr.SittingID && exEpoch == tr.Epoch && exToken == tr.ClientToken &&
				exHigh == tr.HighestCommittedSeq && exTime == tr.TransferredAt &&
				exStaff == tr.StaffID && exReason == tr.Reason {
				return "", dedupKey, nil
			}
			return "content_conflict", dedupKey, nil
		}
		if err != sql.ErrNoRows {
			return "", dedupKey, err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO transfers
			(transfer_id, sitting_id, staff_id, reason, new_epoch, new_client_token, highest_committed_seq, transferred_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			tr.TransferID, tr.SittingID, tr.StaffID, tr.Reason, tr.Epoch, tr.ClientToken, tr.HighestCommittedSeq, tr.TransferredAt)
		return "", dedupKey, err

	default:
		return "invalid_payload", item.DedupKey, nil
	}
}

func (s *Server) centralQuarantineTx(ctx context.Context, tx *sql.Tx, item contracts.SyncItem, reason, now string) error {
	sittingID := uuid.Nil.String()
	if rawID, ok := item.Payload["sitting_id"].(string); ok {
		if parsed, err := uuid.Parse(rawID); err == nil {
			sittingID = parsed.String()
		}
	}
	recordType := item.ItemType
	if recordType == "receipt" {
		recordType = "submission"
	}
	// Plaintext device credentials must never persist on central, even inside
	// quarantine raw_payload / raw_key for rejected transfer items. Copy so the
	// caller's item.Payload map is never mutated.
	rawMap := make(map[string]any, len(item.Payload))
	for k, v := range item.Payload {
		if k == "device_credential" {
			continue
		}
		rawMap[k] = v
	}
	rec := contracts.QuarantineRecord{
		QuarantineID:  uuid.NewString(),
		SittingID:     sittingID,
		Reason:        reason,
		RecordType:    recordType,
		RawPayload:    rawMap,
		QuarantinedAt: now,
		Disposition:   "PENDING_REVIEW",
	}
	if err := s.V.Validate("quarantine-record", rec); err != nil {
		return fmt.Errorf("central quarantine record failed schema: %w", err)
	}
	rawKey, err := canonicalBytes(rawMap)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO quarantine
		(quarantine_id, sitting_id, reason, record_type, raw_key, raw_json, quarantined_at, disposition)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (sitting_id, reason, record_type, raw_key) DO NOTHING`,
		rec.QuarantineID, rec.SittingID, rec.Reason, rec.RecordType, string(rawKey), string(raw), rec.QuarantinedAt, rec.Disposition)
	return err
}

func computeAnswerHashes(ctx context.Context, tx *sql.Tx) (map[string]string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT sitting_id FROM answer_ops UNION SELECT sitting_id FROM submissions`)
	if err != nil {
		return nil, err
	}
	var sittings []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		sittings = append(sittings, id)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()

	hashes := map[string]string{}
	for _, id := range sittings {
		opRows, err := tx.QueryContext(ctx, `SELECT sitting_id, epoch, seq, question_id, value, client_time
			FROM answer_ops WHERE sitting_id = ?`, id)
		if err != nil {
			return nil, err
		}
		var ops []contracts.AnswerOperation
		for opRows.Next() {
			var op contracts.AnswerOperation
			if err := opRows.Scan(&op.SittingID, &op.Epoch, &op.Seq, &op.QuestionID, &op.Value, &op.ClientTime); err != nil {
				opRows.Close()
				return nil, err
			}
			ops = append(ops, op)
		}
		if err := opRows.Err(); err != nil {
			opRows.Close()
			return nil, err
		}
		opRows.Close()
		hash, _, err := contracts.CanonicalAnswerHash(id, ops)
		if err != nil {
			return nil, err
		}
		hashes[id] = hash
	}
	return hashes, nil
}

func (s *Server) inspect(w http.ResponseWriter, r *http.Request) {
	actor := ""
	var institutionID any
	if s.checkAuth(r) {
		actor = "central-bearer"
	} else {
		token := r.Header.Get("X-Staff-Token")
		headerID := strings.TrimSpace(r.Header.Get("X-Staff-ID"))
		ids := make([]string, 0, len(s.StaffCredentials))
		for id := range s.StaffCredentials {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		var matchedID, matchedInst string
		found := false
		for _, id := range ids {
			acct := s.StaffCredentials[id]
			if secretEqualStr(token, acct.Secret) {
				found = true
				matchedID = id
				matchedInst = acct.InstitutionID
			}
		}
		if found && (headerID == "" || headerID == matchedID) {
			actor = matchedID
			if matchedInst != "" {
				institutionID = matchedInst
			}
		} else if s.DevMode && s.AuthToken == "" {
			actor = "dev-inspect"
		} else {
			writeError(w, http.StatusForbidden, "unauthorized")
			return
		}
	}
	id := r.PathValue("id")
	var ops, events, quarantine, submissions int
	_ = s.DB.QueryRowContext(r.Context(), `SELECT COUNT(*) FROM answer_ops WHERE sitting_id = ?`, id).Scan(&ops)
	_ = s.DB.QueryRowContext(r.Context(), `SELECT COUNT(*) FROM events WHERE sitting_id = ?`, id).Scan(&events)
	_ = s.DB.QueryRowContext(r.Context(), `SELECT COUNT(*) FROM quarantine WHERE sitting_id = ?`, id).Scan(&quarantine)
	_ = s.DB.QueryRowContext(r.Context(), `SELECT COUNT(*) FROM submissions WHERE sitting_id = ?`, id).Scan(&submissions)
	if _, err := s.DB.ExecContext(r.Context(), `INSERT INTO audit_log
		(audit_id, actor, action, target, institution_id, created_at) VALUES (?, ?, ?, ?, ?, ?)`,
		uuid.NewString(), actor, "inspect_sitting", id, institutionID, s.Now()); err != nil {
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	writeJSON(w, http.StatusOK, map[string]int{
		"answer_ops": ops, "events": events, "quarantine": quarantine, "submissions": submissions,
	})
}

func readBody(r *http.Request) []byte {
	b, _ := io.ReadAll(io.LimitReader(r.Body, 4<<20))
	return b
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}
