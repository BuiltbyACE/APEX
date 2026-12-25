// Package central implements the stub central receiver used by the
// edge-to-central outbox milestone. It stores the full operation stream, events,
// receipts and quarantined records with idempotent deduplication, and computes
// canonical answer hashes from its own committed data before acknowledging.
package central

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"

	"github.com/google/uuid"

	"apex/backend/internal/contracts"
	"apex/backend/internal/domain"
	"apex/backend/internal/store"
)

type Server struct {
	DB        *store.DB
	V         *contracts.Validator
	AuthToken string
	Now       func() string
}

func New(db *store.DB, v *contracts.Validator, authToken string) *Server {
	return &Server{DB: db, V: v, AuthToken: authToken, Now: contracts.UTCNow}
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

func (s *Server) checkAuth(r *http.Request) bool {
	if s.AuthToken == "" {
		return false
	}
	h := r.Header.Get("Authorization")
	return h == "Bearer "+s.AuthToken
}

func (s *Server) sync(w http.ResponseWriter, r *http.Request) {
	if !s.checkAuth(r) {
		writeError(w, domain.HTTPStatus(domain.NewForbidden("unauthorized")), "unauthorized")
		return
	}
	var batch contracts.SyncBatch
	if err := s.V.DecodeJSON("sync-batch", readBody(r), &batch); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	ack, err := s.Apply(r.Context(), batch)
	if err != nil {
		writeError(w, domain.HTTPStatus(err), err.Error())
		return
	}
	writeJSON(w, http.StatusOK, ack)
}

// Apply commits all items and the ack record in one transaction.
func (s *Server) Apply(ctx context.Context, batch contracts.SyncBatch) (contracts.SyncAck, error) {
	now := s.Now()
	if err := s.V.Validate("sync-batch", batch); err != nil {
		return contracts.SyncAck{}, domain.NewInvalidInput(err.Error())
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return contracts.SyncAck{}, err
	}
	defer tx.Rollback()

	var cached string
	err = tx.QueryRowContext(ctx, `SELECT ack_json FROM sync_batches WHERE sync_id = ?`, batch.SyncID).Scan(&cached)
	if err == nil {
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
	for _, item := range batch.Items {
		payloadBytes, err := json.Marshal(item.Payload)
		if err != nil {
			return contracts.SyncAck{}, err
		}
		canonicalPayload := string(payloadBytes)
		dedupType := item.ItemType
		dedupKey := item.DedupKey

		var existing string
		err = tx.QueryRowContext(ctx, `SELECT canonical_json FROM sync_dedup WHERE item_type = ? AND dedup_key = ?`,
			dedupType, dedupKey).Scan(&existing)
		if err == nil {
			if existing == canonicalPayload {
				ack.AcceptedOutboxIDs = append(ack.AcceptedOutboxIDs, item.OutboxID)
				continue
			}
			ack.Conflicts = append(ack.Conflicts, contracts.SyncConflict{
				OutboxID: item.OutboxID, DedupKey: dedupKey, Reason: "content_conflict",
			})
			if err := centralQuarantineTx(ctx, tx, item, "content_conflict", now); err != nil {
				return contracts.SyncAck{}, err
			}
			continue
		}
		if err != sql.ErrNoRows {
			return contracts.SyncAck{}, err
		}

		reason, err := s.applyItem(ctx, tx, item, payloadBytes, now)
		if err != nil {
			return contracts.SyncAck{}, err
		}
		if reason != "" {
			ack.Conflicts = append(ack.Conflicts, contracts.SyncConflict{
				OutboxID: item.OutboxID, DedupKey: dedupKey, Reason: reason,
			})
			if err := centralQuarantineTx(ctx, tx, item, reason, now); err != nil {
				return contracts.SyncAck{}, err
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO sync_dedup (item_type, dedup_key, canonical_json, first_seen_at)
				VALUES (?, ?, ?, ?)`, dedupType, dedupKey, canonicalPayload, now); err != nil {
				return contracts.SyncAck{}, err
			}
			continue
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO sync_dedup (item_type, dedup_key, canonical_json, first_seen_at)
			VALUES (?, ?, ?, ?)`, dedupType, dedupKey, canonicalPayload, now); err != nil {
			return contracts.SyncAck{}, err
		}
		ack.AcceptedOutboxIDs = append(ack.AcceptedOutboxIDs, item.OutboxID)
	}

	hashes, err := computeAnswerHashes(ctx, tx)
	if err != nil {
		return contracts.SyncAck{}, err
	}
	ack.AnswerHashes = hashes

	ackJSON, err := json.Marshal(ack)
	if err != nil {
		return contracts.SyncAck{}, err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO sync_batches (sync_id, edge_device_id, exam_session_id, committed_at, ack_json)
		VALUES (?, ?, ?, ?, ?)`, batch.SyncID, batch.EdgeDeviceID, batch.ExamSessionID, now, string(ackJSON))
	if err != nil {
		return contracts.SyncAck{}, err
	}
	if err := tx.Commit(); err != nil {
		return contracts.SyncAck{}, err
	}
	return ack, nil
}

func (s *Server) applyItem(ctx context.Context, tx *sql.Tx, item contracts.SyncItem, payload []byte, now string) (string, error) {
	switch item.ItemType {
	case "answer_operation":
		var op contracts.AnswerOperation
		if err := s.V.DecodeJSON("answer-operation", payload, &op); err != nil {
			return "", domain.NewInvalidInput(err.Error())
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO answer_ops
			(sitting_id, epoch, seq, question_id, value, client_time, canonical_json, committed_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			op.SittingID, op.Epoch, op.Seq, op.QuestionID, op.Value, op.ClientTime, string(payload), now)
		if err != nil {
			return "", err
		}
	case "event_envelope":
		var ev contracts.EventEnvelope
		if err := s.V.DecodeJSON("event-envelope", payload, &ev); err != nil {
			return "", domain.NewInvalidInput(err.Error())
		}
		if ev.SchemaVersion != 1 {
			return "unknown_schema_version", nil
		}
		canon := string(ev.CanonicalEventBytes())
		_, err := tx.ExecContext(ctx, `INSERT INTO events (event_id, sitting_id, canonical_json, received_at)
			VALUES (?, ?, ?, ?)`, ev.EventID, ev.SittingID, canon, now)
		if err != nil {
			return "", err
		}
	case "receipt":
		var r contracts.Receipt
		if err := s.V.DecodeJSON("receipt", payload, &r); err != nil {
			return "", domain.NewInvalidInput(err.Error())
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO submissions
			(submission_id, sitting_id, epoch, final_seq, answer_hash, status, submitted_at)
			VALUES (?, ?, ?, ?, ?, ?, ?)`,
			r.SubmissionID, r.SittingID, r.Epoch, r.FinalSeq, r.AnswerHash, r.Status, r.SubmittedAt)
		if err != nil {
			return "", err
		}
	case "quarantine_record":
		var q contracts.QuarantineRecord
		if err := s.V.DecodeJSON("quarantine-record", payload, &q); err != nil {
			return "", domain.NewInvalidInput(err.Error())
		}
		rawKey, err := json.Marshal(q.RawPayload)
		if err != nil {
			return "", err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO quarantine
			(quarantine_id, sitting_id, reason, record_type, raw_key, raw_json, quarantined_at, disposition)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT (sitting_id, reason, record_type, raw_key) DO NOTHING`,
			q.QuarantineID, q.SittingID, q.Reason, q.RecordType, string(rawKey), string(payload), q.QuarantinedAt, q.Disposition)
		if err != nil {
			return "", err
		}
	case "transfer":
		var tr contracts.TransferResponse
		if err := s.V.DecodeJSON("transfer-response", payload, &tr); err != nil {
			return "", domain.NewInvalidInput(err.Error())
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO transfers
			(transfer_id, sitting_id, staff_id, reason, new_epoch, new_client_token, highest_committed_seq, transferred_at)
			VALUES (?, ?, 'stub', 'stub', ?, ?, ?, ?)`,
			tr.TransferID, tr.SittingID, tr.Epoch, tr.ClientToken, tr.HighestCommittedSeq, tr.TransferredAt)
		if err != nil {
			return "", err
		}
	default:
		return "", domain.NewInvalidInput("unknown outbox item_type " + item.ItemType)
	}
	return "", nil
}

func centralQuarantineTx(ctx context.Context, tx *sql.Tx, item contracts.SyncItem, reason, now string) error {
	rec := contracts.QuarantineRecord{
		QuarantineID:  uuid.NewString(),
		SittingID:     fmt.Sprint(item.Payload["sitting_id"]),
		Reason:        "content_conflict",
		RecordType:    item.ItemType,
		RawPayload:    item.Payload,
		QuarantinedAt: now,
		Disposition:   "PENDING_REVIEW",
	}
	if reason == "unknown_schema_version" {
		rec.Reason = "unknown_schema_version"
	}
	rawKey, err := json.Marshal(item.Payload)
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
	rows, err := tx.QueryContext(ctx, `SELECT sitting_id FROM submissions`)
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
	if !s.checkAuth(r) {
		writeError(w, http.StatusForbidden, "unauthorized")
		return
	}
	id := r.PathValue("id")
	var ops, events, quarantine, submissions int
	_ = s.DB.QueryRowContext(r.Context(), `SELECT COUNT(*) FROM answer_ops WHERE sitting_id = ?`, id).Scan(&ops)
	_ = s.DB.QueryRowContext(r.Context(), `SELECT COUNT(*) FROM events WHERE sitting_id = ?`, id).Scan(&events)
	_ = s.DB.QueryRowContext(r.Context(), `SELECT COUNT(*) FROM quarantine WHERE sitting_id = ?`, id).Scan(&quarantine)
	_ = s.DB.QueryRowContext(r.Context(), `SELECT COUNT(*) FROM submissions WHERE sitting_id = ?`, id).Scan(&submissions)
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
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

