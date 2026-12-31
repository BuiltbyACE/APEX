// Package store opens and migrates the SQLite databases used by the edge and
// the stub central. Durability settings are verified on open: WAL plus
// synchronous=FULL means each committed transaction is flushed before the
// acknowledgement is sent. Hardware power-cut tests must still confirm that the
// underlying disk honours the flush (Q1).
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	_ "modernc.org/sqlite"
)

type DB struct {
	*sql.DB
	path string
}

func (d *DB) Path() string { return d.path }

// Open creates or opens a SQLite database with durability pragmas enforced.
func Open(path string) (*DB, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		return nil, err
	}
	dsn := "file:" + strings.ReplaceAll(filepath.ToSlash(abs), "?", "%3F") +
		"?_pragma=journal_mode(WAL)&_pragma=synchronous(FULL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(ON)"
	raw, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open sqlite %s: %w", abs, err)
	}
	// One connection serialises writes and avoids SQLITE_BUSY under reconnect storms.
	raw.SetMaxOpenConns(1)
	raw.SetMaxIdleConns(1)

	db := &DB{DB: raw, path: abs}
	if err := db.verifyPragmas(); err != nil {
		raw.Close()
		return nil, err
	}
	return db, nil
}

func (d *DB) verifyPragmas() error {
	var journal string
	if err := d.QueryRow("PRAGMA journal_mode").Scan(&journal); err != nil {
		return err
	}
	if !strings.EqualFold(journal, "wal") {
		return fmt.Errorf("journal_mode=%s, want wal", journal)
	}
	var syncLevel int
	if err := d.QueryRow("PRAGMA synchronous").Scan(&syncLevel); err != nil {
		return err
	}
	if syncLevel != 2 { // 2 = FULL
		return fmt.Errorf("synchronous=%d, want 2 (FULL)", syncLevel)
	}
	var fk int
	if err := d.QueryRow("PRAGMA foreign_keys").Scan(&fk); err != nil {
		return err
	}
	if fk != 1 {
		return fmt.Errorf("foreign_keys=%d, want 1", fk)
	}
	return nil
}

// Migrate executes idempotent DDL statements.
func (d *DB) Migrate(ctx context.Context, statements []string) error {
	for _, stmt := range statements {
		if _, err := d.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("migrate %q: %w", firstLine(stmt), err)
		}
	}
	return nil
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return strings.TrimSpace(s[:i])
	}
	return strings.TrimSpace(s)
}

const submissionRevisionsDDL = `CREATE TABLE IF NOT EXISTS submission_revisions (
		submission_id TEXT NOT NULL,
		revision INTEGER NOT NULL,
		sitting_id TEXT NOT NULL,
		epoch INTEGER NOT NULL,
		final_seq INTEGER NOT NULL,
		answer_hash TEXT NOT NULL,
		status TEXT NOT NULL,
		submitted_at TEXT NOT NULL,
		cause TEXT NOT NULL,
		actor_id TEXT NOT NULL,
		reason TEXT NOT NULL,
		created_at TEXT NOT NULL,
		PRIMARY KEY (submission_id, revision)
	)`

var EdgeMigrations = []string{
	`CREATE TABLE IF NOT EXISTS sittings (
		sitting_id TEXT PRIMARY KEY,
		sitting_code TEXT UNIQUE,
		exam_session_id TEXT NOT NULL,
		institution_id TEXT NOT NULL,
		state TEXT NOT NULL,
		client_token TEXT NOT NULL,
		active_epoch INTEGER NOT NULL DEFAULT 1,
		ack_seq INTEGER NOT NULL DEFAULT 0,
		highest_committed_seq INTEGER NOT NULL DEFAULT 0,
		deadline_at TEXT,
		created_at TEXT NOT NULL,
		updated_at TEXT NOT NULL
	)`,
	`CREATE TABLE IF NOT EXISTS answer_ops (
		sitting_id TEXT NOT NULL,
		epoch INTEGER NOT NULL,
		seq INTEGER NOT NULL,
		question_id TEXT NOT NULL,
		value TEXT NOT NULL,
		client_time TEXT NOT NULL,
		canonical_json TEXT NOT NULL,
		committed_at TEXT NOT NULL,
		PRIMARY KEY (sitting_id, epoch, seq),
		FOREIGN KEY (sitting_id) REFERENCES sittings(sitting_id)
	)`,
	`CREATE INDEX IF NOT EXISTS idx_answer_ops_sitting_seq ON answer_ops(sitting_id, seq)`,
	`CREATE TABLE IF NOT EXISTS submissions (
		submission_id TEXT PRIMARY KEY,
		sitting_id TEXT NOT NULL UNIQUE,
		epoch INTEGER NOT NULL,
		final_seq INTEGER NOT NULL,
		answer_hash TEXT NOT NULL,
		status TEXT NOT NULL,
		submitted_at TEXT NOT NULL,
		FOREIGN KEY (sitting_id) REFERENCES sittings(sitting_id)
	)`,
	`CREATE TABLE IF NOT EXISTS events (
		event_id TEXT PRIMARY KEY,
		sitting_id TEXT NOT NULL,
		canonical_json TEXT NOT NULL,
		received_at TEXT NOT NULL
	)`,
	`CREATE TABLE IF NOT EXISTS quarantine (
		quarantine_id TEXT PRIMARY KEY,
		sitting_id TEXT NOT NULL,
		reason TEXT NOT NULL,
		record_type TEXT NOT NULL,
		raw_key TEXT NOT NULL,
		raw_json TEXT NOT NULL,
		quarantined_at TEXT NOT NULL,
		disposition TEXT NOT NULL,
		UNIQUE (sitting_id, reason, record_type, raw_key)
	)`,
	`CREATE TABLE IF NOT EXISTS transfers (
		transfer_id TEXT PRIMARY KEY,
		sitting_id TEXT NOT NULL,
		staff_id TEXT NOT NULL,
		reason TEXT NOT NULL,
		new_epoch INTEGER NOT NULL,
		new_client_token TEXT NOT NULL,
		highest_committed_seq INTEGER NOT NULL,
		transferred_at TEXT NOT NULL
	)`,
	`CREATE TABLE IF NOT EXISTS outbox (
		outbox_id TEXT PRIMARY KEY,
		exam_session_id TEXT NOT NULL,
		item_type TEXT NOT NULL,
		dedup_key TEXT NOT NULL,
		payload_json TEXT NOT NULL,
		created_at TEXT NOT NULL,
		delivered_at TEXT,
		attempts INTEGER NOT NULL DEFAULT 0
	)`,
	`CREATE INDEX IF NOT EXISTS idx_outbox_pending ON outbox(delivered_at, created_at)`,
	`CREATE TABLE IF NOT EXISTS central_hashes (
		sitting_id TEXT PRIMARY KEY,
		answer_hash TEXT NOT NULL,
		confirmed_at TEXT NOT NULL
	)`,
	`CREATE TABLE IF NOT EXISTS session_closures (
		exam_session_id TEXT PRIMARY KEY,
		confirmed_hashes TEXT NOT NULL,
		closed_at TEXT NOT NULL
	)`,
	`CREATE TABLE IF NOT EXISTS device_credentials (
		credential_hash TEXT PRIMARY KEY,
		sitting_id TEXT NOT NULL,
		epoch INTEGER NOT NULL,
		issued_at TEXT NOT NULL,
		revoked_at TEXT
	)`,
	`CREATE INDEX IF NOT EXISTS idx_device_credentials_sitting ON device_credentials(sitting_id, epoch)`,
	`CREATE TABLE IF NOT EXISTS staff_audit (
		audit_id TEXT PRIMARY KEY,
		actor TEXT NOT NULL,
		role TEXT NOT NULL,
		action TEXT NOT NULL,
		target TEXT NOT NULL,
		reason TEXT NOT NULL,
		created_at TEXT NOT NULL
	)`,
	`CREATE TABLE IF NOT EXISTS outbox_index (
		outbox_id TEXT PRIMARY KEY,
		exam_session_id TEXT NOT NULL,
		sitting_id TEXT NOT NULL,
		item_type TEXT NOT NULL,
		dedup_key TEXT NOT NULL,
		created_at TEXT NOT NULL
	)`,
	`CREATE INDEX IF NOT EXISTS idx_outbox_index_sitting ON outbox_index(sitting_id, outbox_id)`,
	`CREATE TABLE IF NOT EXISTS sitting_state_meta (
		sitting_id TEXT PRIMARY KEY,
		exam_session_id TEXT NOT NULL,
		entered_at TEXT NOT NULL,
		auto_finalize_at TEXT
	)`,
	`CREATE TABLE IF NOT EXISTS sitting_health (
		sitting_id TEXT PRIMARY KEY,
		exam_session_id TEXT NOT NULL,
		last_seen_at TEXT,
		last_heartbeat_event_at TEXT,
		offline_signal_at TEXT,
		last_seen_seq INTEGER NOT NULL DEFAULT 0,
		last_offline_signal_seq INTEGER NOT NULL DEFAULT 0,
		last_mutation_at TEXT,
		mutation_seq INTEGER NOT NULL DEFAULT 0,
		last_synced_mutation_seq INTEGER NOT NULL DEFAULT 0,
		last_clean_sync_at TEXT,
		last_clean_sync_conflict_id INTEGER NOT NULL DEFAULT 0,
		confirmed_receipt_revision INTEGER NOT NULL DEFAULT 0,
		updated_at TEXT NOT NULL
	)`,
	`CREATE TABLE IF NOT EXISTS sync_conflicts (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		conflict_id TEXT NOT NULL UNIQUE,
		outbox_id TEXT NOT NULL,
		sitting_id TEXT NOT NULL,
		item_type TEXT NOT NULL,
		dedup_key TEXT NOT NULL,
		reason TEXT NOT NULL,
		recorded_at TEXT NOT NULL
	)`,
	`CREATE TABLE IF NOT EXISTS retention_holds (
		exam_session_id TEXT PRIMARY KEY,
		reason TEXT NOT NULL,
		set_by TEXT NOT NULL,
		set_at TEXT NOT NULL
	)`,
	`CREATE TABLE IF NOT EXISTS session_assessment_class (
		exam_session_id TEXT PRIMARY KEY,
		assessment_class TEXT NOT NULL CHECK (assessment_class IN ('MOCK', 'LIVE')),
		created_at TEXT NOT NULL
	)`,
	`CREATE TABLE IF NOT EXISTS sitting_transitions (
		transition_id TEXT PRIMARY KEY,
		sitting_id TEXT NOT NULL,
		exam_session_id TEXT NOT NULL,
		from_state TEXT NOT NULL,
		to_state TEXT NOT NULL,
		actor_type TEXT NOT NULL,
		actor_id TEXT NOT NULL,
		reason TEXT NOT NULL,
		created_at TEXT NOT NULL
	)`,
	`CREATE INDEX IF NOT EXISTS idx_sitting_transitions_sitting ON sitting_transitions(sitting_id, created_at)`,
	`CREATE TABLE IF NOT EXISTS time_grants (
		grant_id TEXT PRIMARY KEY,
		sitting_id TEXT NOT NULL,
		exam_session_id TEXT NOT NULL,
		staff_id TEXT NOT NULL,
		role TEXT NOT NULL,
		extend_seconds INTEGER NOT NULL,
		old_deadline_at TEXT,
		new_deadline_at TEXT NOT NULL,
		reason TEXT NOT NULL,
		created_at TEXT NOT NULL
	)`,
	`CREATE TABLE IF NOT EXISTS review_decisions (
		decision_id TEXT PRIMARY KEY,
		quarantine_id TEXT NOT NULL UNIQUE,
		sitting_id TEXT NOT NULL,
		exam_session_id TEXT NOT NULL,
		actor_id TEXT NOT NULL,
		role TEXT NOT NULL,
		decision TEXT NOT NULL,
		reason TEXT NOT NULL,
		promoted_epoch INTEGER,
		promoted_seq INTEGER,
		created_at TEXT NOT NULL
	)`,
	`CREATE TABLE IF NOT EXISTS retention_runs (
		run_id TEXT PRIMARY KEY,
		policy_id TEXT NOT NULL,
		policy_version INTEGER NOT NULL,
		policy_json TEXT NOT NULL,
		dry_run INTEGER NOT NULL,
		actor TEXT NOT NULL,
		role TEXT NOT NULL,
		reason TEXT NOT NULL,
		started_at TEXT NOT NULL,
		completed_at TEXT NOT NULL,
		report_json TEXT NOT NULL
	)`,
	submissionRevisionsDDL,
}

var CentralMigrations = []string{
	`CREATE TABLE IF NOT EXISTS answer_ops (
		sitting_id TEXT NOT NULL,
		epoch INTEGER NOT NULL,
		seq INTEGER NOT NULL,
		question_id TEXT NOT NULL,
		value TEXT NOT NULL,
		client_time TEXT NOT NULL,
		canonical_json TEXT NOT NULL,
		committed_at TEXT NOT NULL,
		PRIMARY KEY (sitting_id, epoch, seq)
	)`,
	`CREATE INDEX IF NOT EXISTS idx_central_answer_ops_sitting ON answer_ops(sitting_id, seq)`,
	`CREATE TABLE IF NOT EXISTS events (
		event_id TEXT PRIMARY KEY,
		sitting_id TEXT NOT NULL,
		canonical_json TEXT NOT NULL,
		received_at TEXT NOT NULL
	)`,
	`CREATE TABLE IF NOT EXISTS submissions (
		submission_id TEXT PRIMARY KEY,
		sitting_id TEXT NOT NULL UNIQUE,
		epoch INTEGER NOT NULL,
		final_seq INTEGER NOT NULL,
		answer_hash TEXT NOT NULL,
		status TEXT NOT NULL,
		submitted_at TEXT NOT NULL
	)`,
	`CREATE TABLE IF NOT EXISTS quarantine (
		quarantine_id TEXT PRIMARY KEY,
		sitting_id TEXT NOT NULL,
		reason TEXT NOT NULL,
		record_type TEXT NOT NULL,
		raw_key TEXT NOT NULL,
		raw_json TEXT NOT NULL,
		quarantined_at TEXT NOT NULL,
		disposition TEXT NOT NULL,
		UNIQUE (sitting_id, reason, record_type, raw_key)
	)`,
	`CREATE TABLE IF NOT EXISTS transfers (
		transfer_id TEXT PRIMARY KEY,
		sitting_id TEXT NOT NULL,
		staff_id TEXT NOT NULL,
		reason TEXT NOT NULL,
		new_epoch INTEGER NOT NULL,
		new_client_token TEXT NOT NULL,
		highest_committed_seq INTEGER NOT NULL,
		transferred_at TEXT NOT NULL
	)`,
	`CREATE TABLE IF NOT EXISTS sync_dedup (
		item_type TEXT NOT NULL,
		dedup_key TEXT NOT NULL,
		canonical_json TEXT NOT NULL,
		first_seen_at TEXT NOT NULL,
		PRIMARY KEY (item_type, dedup_key)
	)`,
	`CREATE TABLE IF NOT EXISTS sync_batches (
		sync_id TEXT PRIMARY KEY,
		edge_device_id TEXT NOT NULL,
		exam_session_id TEXT NOT NULL,
		committed_at TEXT NOT NULL,
		ack_json TEXT NOT NULL
	)`,
	`CREATE TABLE IF NOT EXISTS sync_batch_requests (
		sync_id TEXT PRIMARY KEY,
		request_hash TEXT NOT NULL
	)`,
	`CREATE TABLE IF NOT EXISTS edge_devices (
		edge_device_id TEXT PRIMARY KEY,
		secret_hash TEXT NOT NULL,
		created_at TEXT NOT NULL,
		revoked_at TEXT
	)`,
	`CREATE TABLE IF NOT EXISTS audit_log (
		audit_id TEXT PRIMARY KEY,
		actor TEXT NOT NULL,
		action TEXT NOT NULL,
		target TEXT NOT NULL,
		institution_id TEXT,
		created_at TEXT NOT NULL
	)`,
	submissionRevisionsDDL,
}

var ErrNotFound = errors.New("not found")
