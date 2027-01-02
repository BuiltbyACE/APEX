package domain

import (
	"context"
	"database/sql"
	"sort"
	"time"

	"apex/backend/internal/contracts"
)

// L-03 health projections are derived on read from server-owned timestamps and
// sync watermarks. Connection measures edge server-observed active-credential
// contact freshness only (not camera, kiosk lockdown or attentiveness proof);
// central_sync measures outbox delivery, watermarks, receipt revision and hash
// parity against central_hashes.

type SittingHealthReport struct {
	SittingID                string  `json:"sitting_id"`
	ExamSessionID            string  `json:"exam_session_id"`
	State                    string  `json:"state"`
	Connection               string  `json:"connection"`
	CentralSync              string  `json:"central_sync"`
	LastSeenAt               *string `json:"last_seen_at"`
	LastHeartbeatEventAt     *string `json:"last_heartbeat_event_at"`
	SecondsSinceLastSeen     *int64  `json:"seconds_since_last_seen"`
	PendingOutbox            int     `json:"pending_outbox"`
	LocalAnswerHash          string  `json:"local_answer_hash"`
	CentralAnswerHash        *string `json:"central_answer_hash"`
	ConfirmedReceiptRevision int64   `json:"confirmed_receipt_revision"`
	CurrentReceiptRevision   int64   `json:"current_receipt_revision"`
	ServerTime               string  `json:"server_time"`
}

type SessionStatusReport struct {
	ExamSessionID string               `json:"exam_session_id"`
	ServerTime    string               `json:"server_time"`
	Counts        SessionStatusCounts  `json:"counts"`
	Sittings      []SittingStatusEntry `json:"sittings"`
}

type SessionStatusCounts struct {
	ByState      map[string]int `json:"by_state"`
	ByConnection map[string]int `json:"by_connection"`
	BySync       map[string]int `json:"by_sync"`
}

type SittingStatusEntry struct {
	SittingID            string  `json:"sitting_id"`
	State                string  `json:"state"`
	Connection           string  `json:"connection"`
	CentralSync          string  `json:"central_sync"`
	LastSeenAt           *string `json:"last_seen_at"`
	PendingOutbox        int     `json:"pending_outbox"`
	ReceiptStatus        *string `json:"receipt_status"`
	DeadlineAt           *string `json:"deadline_at"`
	TimeRemainingSeconds *int64  `json:"time_remaining_seconds"`
}

type healthRow struct {
	lastSeenAt               *string
	lastHeartbeatEventAt     *string
	lastSeenSeq              int64
	lastOfflineSignalSeq     int64
	mutationSeq              int64
	lastSyncedMutationSeq    int64
	lastCleanSyncConflictID  int64
	confirmedReceiptRevision int64
}

func (s *Service) SetHealthThresholds(stale, offline time.Duration) error {
	if stale <= 0 || offline <= stale {
		return newError(CodeInvalidInput, "invalid health thresholds")
	}
	s.StaleAfter = stale
	s.OfflineAfter = offline
	return nil
}

func (s *Service) healthThresholds() (staleAfter, offlineAfter time.Duration) {
	staleAfter = s.StaleAfter
	if staleAfter <= 0 {
		staleAfter = 10 * time.Second
	}
	offlineAfter = s.OfflineAfter
	if offlineAfter <= staleAfter {
		offlineAfter = staleAfter + time.Second
		if offlineAfter < 30*time.Second {
			offlineAfter = 30 * time.Second
		}
	}
	return staleAfter, offlineAfter
}

func DeriveConnection(lastSeenAt *string, lastSeenSeq, lastOfflineSignalSeq int64, now string, staleAfter, offlineAfter time.Duration) (connection string, secondsSinceLastSeen *int64, err error) {
	nowT, err := time.Parse(time.RFC3339Nano, now)
	if err != nil {
		return "", nil, err
	}
	if staleAfter <= 0 {
		staleAfter = 10 * time.Second
	}
	if offlineAfter <= staleAfter {
		offlineAfter = staleAfter + time.Second
		if offlineAfter < 30*time.Second {
			offlineAfter = 30 * time.Second
		}
	}
	if lastSeenAt == nil || *lastSeenAt == "" {
		return "OFFLINE", nil, nil
	}
	t, err := time.Parse(time.RFC3339Nano, *lastSeenAt)
	if err != nil {
		return "", nil, err
	}
	age := nowT.Sub(t)
	if age < 0 {
		age = 0
	}
	secs := int64(age / time.Second)
	switch {
	case lastOfflineSignalSeq > 0 && lastOfflineSignalSeq >= lastSeenSeq:
		return "OFFLINE", &secs, nil
	case age <= staleAfter:
		return "ONLINE", &secs, nil
	case age <= offlineAfter:
		return "STALE", &secs, nil
	default:
		return "OFFLINE", &secs, nil
	}
}

func (s *Service) touchConnectionTx(ctx context.Context, tx *sql.Tx, sittingID, examSessionID, now string, offlineSignal, heartbeat bool) error {
	var hbAt, offAt any
	hbInt, offInt, offSeq := 0, 0, 0
	if heartbeat {
		hbAt = now
		hbInt = 1
	}
	if offlineSignal {
		offAt = now
		offInt = 1
		offSeq = 1
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO sitting_health
		(sitting_id, exam_session_id, last_seen_at, last_heartbeat_event_at, offline_signal_at, last_seen_seq, last_offline_signal_seq, updated_at)
		VALUES (?, ?, ?, ?, ?, 1, ?, ?)
		ON CONFLICT(sitting_id) DO UPDATE SET
			exam_session_id = excluded.exam_session_id,
			last_seen_at = excluded.last_seen_at,
			last_seen_seq = sitting_health.last_seen_seq + 1,
			updated_at = excluded.updated_at,
			last_heartbeat_event_at = CASE WHEN ? THEN excluded.last_heartbeat_event_at ELSE sitting_health.last_heartbeat_event_at END,
			offline_signal_at = CASE WHEN ? THEN excluded.offline_signal_at ELSE sitting_health.offline_signal_at END,
			last_offline_signal_seq = CASE WHEN ? THEN sitting_health.last_seen_seq + 1 ELSE sitting_health.last_offline_signal_seq END`,
		sittingID, examSessionID, now, hbAt, offAt, offSeq, now, hbInt, offInt, offInt)
	return err
}

func loadHealthRowTx(ctx context.Context, tx *sql.Tx, sittingID string) (healthRow, error) {
	var h healthRow
	var lastSeen, lastHB sql.NullString
	err := tx.QueryRowContext(ctx, `SELECT last_seen_at, last_heartbeat_event_at, last_seen_seq,
		last_offline_signal_seq, mutation_seq, last_synced_mutation_seq, last_clean_sync_conflict_id,
		confirmed_receipt_revision FROM sitting_health WHERE sitting_id = ?`, sittingID).Scan(
		&lastSeen, &lastHB, &h.lastSeenSeq, &h.lastOfflineSignalSeq, &h.mutationSeq,
		&h.lastSyncedMutationSeq, &h.lastCleanSyncConflictID, &h.confirmedReceiptRevision)
	if err == sql.ErrNoRows {
		return healthRow{}, nil
	}
	if err != nil {
		return healthRow{}, err
	}
	if lastSeen.Valid {
		v := lastSeen.String
		h.lastSeenAt = &v
	}
	if lastHB.Valid {
		v := lastHB.String
		h.lastHeartbeatEventAt = &v
	}
	return h, nil
}

func (s *Service) pendingOutboxCountTx(ctx context.Context, tx *sql.Tx, examSessionID, sittingID string) (int, error) {
	var pending int
	err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM outbox o
		LEFT JOIN outbox_index oi ON o.outbox_id = oi.outbox_id
		WHERE o.delivered_at IS NULL AND o.exam_session_id = ?
		AND (oi.sitting_id = ? OR oi.outbox_id IS NULL)`, examSessionID, sittingID).Scan(&pending)
	return pending, err
}

func (s *Service) deriveSyncTx(ctx context.Context, tx *sql.Tx, st Sitting, localHash string, opsCount int, receipt *contracts.Receipt, h healthRow) (centralSync string, pendingOutbox int, err error) {
	pendingOutbox, err = s.pendingOutboxCountTx(ctx, tx, st.ExamSessionID, st.SittingID)
	if err != nil {
		return "", 0, err
	}
	var hasConflict int
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM sync_conflicts WHERE sitting_id = ? AND id > ?)`,
		st.SittingID, h.lastCleanSyncConflictID).Scan(&hasConflict); err != nil {
		return "", 0, err
	}
	if hasConflict > 0 {
		return "CONFLICT", pendingOutbox, nil
	}
	var centralHash sql.NullString
	err = tx.QueryRowContext(ctx, `SELECT answer_hash FROM central_hashes WHERE sitting_id = ?`, st.SittingID).Scan(&centralHash)
	if err != nil && err != sql.ErrNoRows {
		return "", 0, err
	}
	hashMismatch := (opsCount > 0 || receipt != nil) && (!centralHash.Valid || centralHash.String != localHash)
	if pendingOutbox > 0 || h.mutationSeq > h.lastSyncedMutationSeq ||
		(receipt != nil && h.confirmedReceiptRevision < receipt.Revision) || hashMismatch {
		return "PENDING", pendingOutbox, nil
	}
	return "SYNCED", pendingOutbox, nil
}

func (s *Service) GetSittingHealth(ctx context.Context, sittingID string, auth StaffAuth) (SittingHealthReport, error) {
	if err := s.verifyStaff(auth, "", RoleInvigilator, RoleOperator); err != nil {
		return SittingHealthReport{}, err
	}
	nowStr := s.Now()
	if _, err := time.Parse(time.RFC3339Nano, nowStr); err != nil {
		return SittingHealthReport{}, err
	}
	staleAfter, offlineAfter := s.healthThresholds()
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return SittingHealthReport{}, err
	}
	defer tx.Rollback()

	st, err := s.getSitting(ctx, tx, sittingID)
	if err != nil {
		return SittingHealthReport{}, err
	}
	if _, err := s.checkStaffSittingScopeTx(ctx, tx, auth, st, RoleInvigilator, RoleOperator); err != nil {
		return SittingHealthReport{}, err
	}
	h, err := loadHealthRowTx(ctx, tx, sittingID)
	if err != nil {
		return SittingHealthReport{}, err
	}
	ops, err := s.committedOps(ctx, tx, sittingID)
	if err != nil {
		return SittingHealthReport{}, err
	}
	localHash, _, err := contracts.CanonicalAnswerHash(sittingID, ops)
	if err != nil {
		return SittingHealthReport{}, err
	}
	receipt, err := s.getReceipt(ctx, tx, sittingID)
	if err != nil {
		return SittingHealthReport{}, err
	}
	var centralHashPtr *string
	var centralHash sql.NullString
	if err := tx.QueryRowContext(ctx, `SELECT answer_hash FROM central_hashes WHERE sitting_id = ?`, sittingID).Scan(&centralHash); err != nil {
		if err != sql.ErrNoRows {
			return SittingHealthReport{}, err
		}
	}
	if centralHash.Valid {
		v := centralHash.String
		centralHashPtr = &v
	}
	conn, secs, err := DeriveConnection(h.lastSeenAt, h.lastSeenSeq, h.lastOfflineSignalSeq, nowStr, staleAfter, offlineAfter)
	if err != nil {
		return SittingHealthReport{}, err
	}
	centralSync, pendingOutbox, err := s.deriveSyncTx(ctx, tx, st, localHash, len(ops), receipt, h)
	if err != nil {
		return SittingHealthReport{}, err
	}
	var curRev int64
	if receipt != nil {
		curRev = receipt.Revision
	}
	return SittingHealthReport{
		SittingID:                st.SittingID,
		ExamSessionID:            st.ExamSessionID,
		State:                    st.State,
		Connection:               conn,
		CentralSync:              centralSync,
		LastSeenAt:               h.lastSeenAt,
		LastHeartbeatEventAt:     h.lastHeartbeatEventAt,
		SecondsSinceLastSeen:     secs,
		PendingOutbox:            pendingOutbox,
		LocalAnswerHash:          localHash,
		CentralAnswerHash:        centralHashPtr,
		ConfirmedReceiptRevision: h.confirmedReceiptRevision,
		CurrentReceiptRevision:   curRev,
		ServerTime:               nowStr,
	}, nil
}

func (s *Service) GetExamSessionStatus(ctx context.Context, sessionID string, auth StaffAuth) (SessionStatusReport, error) {
	if err := s.verifyStaff(auth, "", RoleInvigilator, RoleOperator); err != nil {
		return SessionStatusReport{}, err
	}
	nowStr := s.Now()
	nowT, err := time.Parse(time.RFC3339Nano, nowStr)
	if err != nil {
		return SessionStatusReport{}, err
	}
	staleAfter, offlineAfter := s.healthThresholds()
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return SessionStatusReport{}, err
	}
	defer tx.Rollback()

	rows, err := tx.QueryContext(ctx, `SELECT sitting_id FROM sittings WHERE exam_session_id = ? ORDER BY sitting_id`, sessionID)
	if err != nil {
		return SessionStatusReport{}, err
	}
	sittingIDs := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return SessionStatusReport{}, err
		}
		sittingIDs = append(sittingIDs, id)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return SessionStatusReport{}, err
	}
	rows.Close()

	if len(sittingIDs) == 0 {
		var one int
		err := tx.QueryRowContext(ctx, `SELECT 1 FROM session_closures WHERE exam_session_id = ?`, sessionID).Scan(&one)
		if err == sql.ErrNoRows {
			return SessionStatusReport{}, newError(CodeNotFound, "exam session not found")
		}
		if err != nil {
			return SessionStatusReport{}, err
		}
	}
	if _, err := s.checkStaffSessionScopeTx(ctx, tx, auth, sessionID); err != nil {
		return SessionStatusReport{}, err
	}

	counts := SessionStatusCounts{
		ByState: map[string]int{
			"SCHEDULED": 0, "CHECKING": 0, "ACTIVE": 0, "SUSPENDED": 0,
			"SUBMITTED": 0, "TIME_EXPIRED": 0, "TERMINATED": 0, "CANCELLED": 0,
		},
		ByConnection: map[string]int{"ONLINE": 0, "STALE": 0, "OFFLINE": 0},
		BySync:       map[string]int{"SYNCED": 0, "PENDING": 0, "CONFLICT": 0},
	}
	entries := make([]SittingStatusEntry, 0, len(sittingIDs))
	for _, sittingID := range sittingIDs {
		st, err := s.getSitting(ctx, tx, sittingID)
		if err != nil {
			return SessionStatusReport{}, err
		}
		h, err := loadHealthRowTx(ctx, tx, sittingID)
		if err != nil {
			return SessionStatusReport{}, err
		}
		conn, _, err := DeriveConnection(h.lastSeenAt, h.lastSeenSeq, h.lastOfflineSignalSeq, nowStr, staleAfter, offlineAfter)
		if err != nil {
			return SessionStatusReport{}, err
		}
		ops, err := s.committedOps(ctx, tx, sittingID)
		if err != nil {
			return SessionStatusReport{}, err
		}
		localHash, _, err := contracts.CanonicalAnswerHash(sittingID, ops)
		if err != nil {
			return SessionStatusReport{}, err
		}
		receipt, err := s.getReceipt(ctx, tx, sittingID)
		if err != nil {
			return SessionStatusReport{}, err
		}
		centralSync, pendingOutbox, err := s.deriveSyncTx(ctx, tx, st, localHash, len(ops), receipt, h)
		if err != nil {
			return SessionStatusReport{}, err
		}
		var receiptStatus *string
		if receipt != nil {
			rs := receipt.Status
			receiptStatus = &rs
		}
		var deadlineAt *string
		var rem *int64
		if st.DeadlineAt != nil && *st.DeadlineAt != "" {
			dl, err := time.Parse(time.RFC3339Nano, *st.DeadlineAt)
			if err != nil {
				return SessionStatusReport{}, err
			}
			r := int64(dl.Sub(nowT) / time.Second)
			if r < 0 {
				r = 0
			}
			dStr := *st.DeadlineAt
			deadlineAt = &dStr
			rem = &r
		}
		entries = append(entries, SittingStatusEntry{
			SittingID:            st.SittingID,
			State:                st.State,
			Connection:           conn,
			CentralSync:          centralSync,
			LastSeenAt:           h.lastSeenAt,
			PendingOutbox:        pendingOutbox,
			ReceiptStatus:        receiptStatus,
			DeadlineAt:           deadlineAt,
			TimeRemainingSeconds: rem,
		})
		counts.ByState[st.State]++
		counts.ByConnection[conn]++
		counts.BySync[centralSync]++
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].SittingID < entries[j].SittingID })
	return SessionStatusReport{
		ExamSessionID: sessionID,
		ServerTime:    nowStr,
		Counts:        counts,
		Sittings:      entries,
	}, nil
}
