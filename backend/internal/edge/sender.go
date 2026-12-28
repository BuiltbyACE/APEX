package edge

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/google/uuid"

	"apex/backend/internal/contracts"
	"apex/backend/internal/domain"
	"apex/backend/internal/store"
)

// Sender delivers outbox items over an authenticated connection. It never
// deletes edge rows; delivery only marks delivered_at and records central's
// computed answer hashes.
type Sender struct {
	DB      *store.DB
	V       *contracts.Validator
	Service *domain.Service
	Config  Config
	HTTP    *http.Client
}

func NewSender(db *store.DB, v *contracts.Validator, svc *domain.Service, cfg Config) *Sender {
	if cfg.BatchSize <= 0 {
		cfg.BatchSize = 100
	}
	return &Sender{
		DB: db, V: v, Service: svc, Config: cfg,
		HTTP: &http.Client{Timeout: 10 * time.Second},
	}
}

func (s *Sender) SendOnce(ctx context.Context) (int, error) {
	if s.Config.CentralURL == "" {
		return 0, fmt.Errorf("central URL not configured")
	}
	// One sync batch carries items from a single exam_session_id: pick the oldest
	// pending session and send up to BatchSize items from that session only.
	var sessionID string
	err := s.DB.QueryRowContext(ctx, `SELECT exam_session_id FROM outbox
		WHERE delivered_at IS NULL ORDER BY created_at, outbox_id LIMIT 1`).Scan(&sessionID)
	if err == sql.ErrNoRows {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	rows, err := s.Service.PendingOutboxForSession(ctx, sessionID, s.Config.BatchSize)
	if err != nil {
		return 0, err
	}
	if len(rows) == 0 {
		return 0, nil
	}
	items := make([]contracts.SyncItem, 0, len(rows))
	sentIDs := make(map[string]bool, len(rows))
	for _, r := range rows {
		items = append(items, contracts.SyncItem{
			OutboxID:  r.OutboxID,
			ItemType:  r.ItemType,
			DedupKey:  r.DedupKey,
			Payload:   r.Payload,
		})
		sentIDs[r.OutboxID] = true
	}
	batch := contracts.SyncBatch{
		SyncID:        uuid.NewString(),
		EdgeDeviceID:  s.Config.EdgeDeviceID,
		ExamSessionID: sessionID,
		SentAt:        contracts.UTCNow(),
		Items:         items,
	}
	if err := s.V.Validate("sync-batch", batch); err != nil {
		return 0, err
	}
	body, err := json.Marshal(batch)
	if err != nil {
		return 0, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.Config.CentralURL+"/api/v1/edge/sync", bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+s.Config.CentralToken)
	resp, err := s.HTTP.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	respBody, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return 0, err
	}
	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("central sync returned %d: %s", resp.StatusCode, string(respBody))
	}
	var ack contracts.SyncAck
	if err := s.V.DecodeJSON("sync-ack", respBody, &ack); err != nil {
		return 0, err
	}
	if ack.SyncID != batch.SyncID {
		return 0, fmt.Errorf("central ack sync_id mismatch")
	}
	covered := map[string]bool{}
	checkCovered := func(id string) error {
		if !sentIDs[id] {
			return fmt.Errorf("central ack references unsent outbox item %s", id)
		}
		if covered[id] {
			return fmt.Errorf("central ack reports outbox item %s more than once", id)
		}
		covered[id] = true
		return nil
	}
	for _, id := range ack.AcceptedOutboxIDs {
		if err := checkCovered(id); err != nil {
			return 0, err
		}
	}
	for _, c := range ack.Conflicts {
		if err := checkCovered(c.OutboxID); err != nil {
			return 0, err
		}
	}
	for _, item := range items {
		if !covered[item.OutboxID] {
			return 0, fmt.Errorf("central ack missing outbox item %s", item.OutboxID)
		}
	}
	if err := s.Service.RecordSyncAck(ctx, ack); err != nil {
		return 0, err
	}
	return len(items), nil
}
