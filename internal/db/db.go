package db

import (
	"context"
	"database/sql"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

//go:embed schema.sql
var schemaDDL string

const (
	currentSchemaVersion = 41
	// CurrentSchemaVersion is the exact layout used by versioned evidence snapshots.
	CurrentSchemaVersion = currentSchemaVersion
	maxSchemaVersion     = 41
)

var (
	ErrSchemaVersionTooNew = errors.New("database schema version is newer than this binary supports — upgrade intercore")
	ErrNotMigrated         = errors.New("database not migrated — run 'ic init'")
)

// DB wraps a SQLite database connection for intercore.
type DB struct {
	db   *sql.DB
	path string
}

// Open opens or creates an intercore database at path.
func Open(path string, busyTimeout time.Duration) (*DB, error) {
	return open(path, busyTimeout, false, false)
}

// OpenExisting is Open for a database that must already exist and that the
// caller has not yet verified is the file it meant to open. SQLite is asked for
// read-write access without the create flag, so a vanished file is an error and
// nothing is created in its place. Nothing here changes the persistent journal
// mode: the caller runs EnableWAL once it has checked which file it holds.
func OpenExisting(path string, busyTimeout time.Duration) (*DB, error) {
	return open(path, busyTimeout, true, false)
}

// OpenReadOnly opens a database that must already exist with SQLite's
// read-only mode: the file is opened O_RDONLY, so nothing can create it, change
// its journal mode, run a checkpoint or write to it. A hot rollback journal that
// needs recovery makes the first read fail rather than being replayed. Like
// OpenExisting it leaves the schema-version check to the caller
// (CheckSchemaVersion).
func OpenReadOnly(path string, busyTimeout time.Duration) (*DB, error) {
	return open(path, busyTimeout, true, true)
}

// EnableWAL switches the database to write-ahead logging, which Open does on
// every open. It is a no-op on a database that is already in WAL mode.
func (d *DB) EnableWAL() error {
	_, err := d.db.Exec("PRAGMA journal_mode = WAL")
	return err
}

func open(path string, busyTimeout time.Duration, existing, readOnly bool) (*DB, error) {
	// Symlink check on parent directory
	dir := filepath.Dir(path)
	if info, err := os.Lstat(dir); err == nil && info.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("open: %s is a symlink (refusing to create DB)", dir)
	}

	if busyTimeout <= 0 {
		busyTimeout = 5 * time.Second
	}

	// foreign_keys is per connection. In the DSN it also reaches a connection the
	// pool opens after discarding a bad one; the explicit PRAGMAs below only reach
	// the first.
	// The path is percent-encoded into the URI rather than interpolated raw.
	//
	// A `file:` DSN is parsed as a URI, so an unescaped '#' in the path starts
	// the URI FRAGMENT and everything after it -- the rest of the path, the
	// filename, and every _pragma -- is discarded. SQLite then opens whatever
	// the truncated prefix names, silently, and reports no error.
	//
	// That is not hypothetical. `go test` names the subtest of an empty string
	// "#00" and puts that in t.TempDir(), so TestSpawn_ForwardsRequestedBackend
	// asked for
	//     $TMPDIR/TestSpawn_ForwardsRequestedBackend#004034479485/001/test.db
	// and opened
	//     $TMPDIR/TestSpawn_ForwardsRequestedBackend
	// -- one shared file in the temp ROOT, reused by every run of that test on
	// the machine. It accumulated 41 tables and reached user_version 40 under a
	// binary that supported it, and from then on every run against a 39-binary
	// failed with ErrSchemaVersionTooNew. The test was never touching its own
	// database; it was reading a stale one it had poisoned days earlier.
	//
	// The same truncation applies to any real database path containing '#' or
	// '?', where it would mean a user silently operating on the wrong database.
	// EscapedPath, not url.URL.String(): String() inserts "//" after the
	// scheme, which turns a RELATIVE path into a URI authority -- `ic init` in a
	// project dir opens "intercore.db" and would become file://intercore.db,
	// rejected as "invalid uri authority". This keeps the DSN shape and escapes
	// only the path.
	query := "_pragma=journal_mode%3DWAL&_pragma=busy_timeout%3D" + strconv.FormatInt(busyTimeout.Milliseconds(), 10) + "&_pragma=foreign_keys%3D1"
	if existing {
		query = "mode=rw&_pragma=busy_timeout%3D" + strconv.FormatInt(busyTimeout.Milliseconds(), 10) + "&_pragma=foreign_keys%3D1"
	}
	if readOnly {
		query = "mode=ro&_pragma=busy_timeout%3D" + strconv.FormatInt(busyTimeout.Milliseconds(), 10) + "&_pragma=foreign_keys%3D1"
	}
	dsn := "file:" + (&url.URL{Path: path}).EscapedPath() + "?" + query
	sqlDB, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open: %w", err)
	}

	// Single connection prevents WAL checkpoint TOCTOU
	sqlDB.SetMaxOpenConns(1)

	// Force connection init and set PRAGMAs explicitly
	// (DSN _pragma may not be applied reliably on all driver versions)
	if _, err := sqlDB.Exec(fmt.Sprintf("PRAGMA busy_timeout = %d", busyTimeout.Milliseconds())); err != nil {
		sqlDB.Close()
		return nil, fmt.Errorf("open: set busy_timeout: %w", err)
	}
	if !existing {
		if _, err := sqlDB.Exec("PRAGMA journal_mode = WAL"); err != nil {
			sqlDB.Close()
			return nil, fmt.Errorf("open: set WAL: %w", err)
		}
	}
	if _, err := sqlDB.Exec("PRAGMA foreign_keys = ON"); err != nil {
		sqlDB.Close()
		return nil, fmt.Errorf("open: set foreign_keys: %w", err)
	}

	// Centralized schema version check on every Open. An existing-file open
	// leaves it to CheckSchemaVersion: the caller has not yet verified that this
	// is the file it meant, and the first read of a file with a hot journal runs
	// that file's crash recovery.
	d := &DB{db: sqlDB, path: path}
	if !existing {
		if err := d.CheckSchemaVersion(); err != nil {
			sqlDB.Close()
			return nil, err
		}
	}
	return d, nil
}

// CheckSchemaVersion returns ErrSchemaVersionTooNew when the file's
// PRAGMA user_version is newer than this binary supports. A read error is
// ignored, as Open always has.
func (d *DB) CheckSchemaVersion() error {
	var version int
	if err := d.db.QueryRow("PRAGMA user_version").Scan(&version); err == nil {
		if version > maxSchemaVersion {
			return ErrSchemaVersionTooNew
		}
	}
	return nil
}

// SqlDB returns the underlying *sql.DB for use by store packages.
func (d *DB) SqlDB() *sql.DB {
	return d.db
}

// Close closes the database.
func (d *DB) Close() error {
	return d.db.Close()
}

// SchemaVersion returns the current PRAGMA user_version.
func (d *DB) SchemaVersion() (int, error) {
	var v int
	err := d.db.QueryRow("PRAGMA user_version").Scan(&v)
	return v, err
}

// Migrate applies the schema DDL if needed. When a migration will run on a
// non-empty database it first writes a verified VACUUM INTO backup
// (beside the database or in IC_BACKUP_DIR) and refuses to migrate if that
// backup or its verification fails.
func (d *DB) Migrate(ctx context.Context) error {
	// Cheap pre-check outside the lock: a current database needs no backup.
	// The version is re-read inside the transaction below.
	if v, err := d.SchemaVersion(); err == nil && v >= currentSchemaVersion {
		return nil
	} else if err == nil {
		if err := d.backupBeforeMigrate(ctx, v); err != nil {
			return err
		}
	}

	tx, err := d.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("migrate: begin: %w", err)
	}
	defer tx.Rollback()

	// Acquire exclusive lock by writing to a temp table.
	// A deferred transaction only acquires a shared lock on first read;
	// we need exclusive to prevent two concurrent migrations.
	if _, err := tx.ExecContext(ctx, "CREATE TABLE IF NOT EXISTS _migrate_lock (x INTEGER)"); err != nil {
		return fmt.Errorf("migrate: lock: %w", err)
	}

	// Read version INSIDE transaction to prevent TOCTOU
	var currentVersion int
	if err := tx.QueryRowContext(ctx, "PRAGMA user_version").Scan(&currentVersion); err != nil {
		return fmt.Errorf("migrate: read version: %w", err)
	}

	if currentVersion >= currentSchemaVersion {
		tx.Rollback() // explicit rollback — no work to commit
		return nil    // already migrated
	}

	// v5 → v6: add new columns for configurable phase chains, token tracking, artifact hashing, budget
	if currentVersion >= 5 && currentVersion < 6 {
		v6Stmts := []string{
			"ALTER TABLE runs ADD COLUMN phases TEXT",
			"ALTER TABLE runs ADD COLUMN token_budget INTEGER",
			"ALTER TABLE runs ADD COLUMN budget_warn_pct INTEGER DEFAULT 80",
			"ALTER TABLE dispatches ADD COLUMN cache_hits INTEGER",
			"ALTER TABLE run_artifacts ADD COLUMN content_hash TEXT",
			"ALTER TABLE run_artifacts ADD COLUMN dispatch_id TEXT",
		}
		for _, stmt := range v6Stmts {
			if _, err := tx.ExecContext(ctx, stmt); err != nil {
				// Column may already exist from a partial prior run — ignore "duplicate column" errors
				if !isDuplicateColumnError(err) {
					return fmt.Errorf("migrate v5→v6: %w", err)
				}
			}
		}
	}

	// v4–v7 → v8: add status column to run_artifacts
	// Guard: run_artifacts exists from v4+. For v0-v3, the DDL creates it with the column already.
	if currentVersion >= 4 && currentVersion < 8 {
		v8Stmts := []string{
			"ALTER TABLE run_artifacts ADD COLUMN status TEXT NOT NULL DEFAULT 'active'",
		}
		for _, stmt := range v8Stmts {
			if _, err := tx.ExecContext(ctx, stmt); err != nil {
				if !isDuplicateColumnError(err) {
					return fmt.Errorf("migrate v7→v8: %w", err)
				}
			}
		}
	}

	// v3–v9 → v10: portfolio orchestration columns
	// Guard: runs table exists from v3+. For v0-v2, the DDL creates it with the columns already.
	if currentVersion >= 3 && currentVersion < 10 {
		v10Stmts := []string{
			"ALTER TABLE runs ADD COLUMN parent_run_id TEXT",
			"ALTER TABLE runs ADD COLUMN max_dispatches INTEGER DEFAULT 0",
		}
		for _, stmt := range v10Stmts {
			if _, err := tx.ExecContext(ctx, stmt); err != nil {
				if !isDuplicateColumnError(err) {
					return fmt.Errorf("migrate v9→v10: %w", err)
				}
			}
		}
	}

	// v2–v10 → v11: TOCTOU conflict detection columns + merge_intents table
	// Guard: dispatches table exists from v2+. For v0-v1, the DDL creates it with the columns already.
	if currentVersion >= 2 && currentVersion < 11 {
		v11Stmts := []string{
			"ALTER TABLE dispatches ADD COLUMN base_repo_commit TEXT",
			"ALTER TABLE dispatches ADD COLUMN retry_count INTEGER NOT NULL DEFAULT 0",
			"ALTER TABLE dispatches ADD COLUMN conflict_type TEXT",
			"ALTER TABLE dispatches ADD COLUMN quarantine_reason TEXT",
		}
		for _, stmt := range v11Stmts {
			if _, err := tx.ExecContext(ctx, stmt); err != nil {
				if !isDuplicateColumnError(err) {
					return fmt.Errorf("migrate v10→v11: %w", err)
				}
			}
		}
	}

	// v11 → v12: cost-aware scheduling columns
	// Guard: runs exists from v3+, dispatches from v2+
	if currentVersion >= 3 && currentVersion < 12 {
		v12RunStmts := []string{
			"ALTER TABLE runs ADD COLUMN budget_enforce INTEGER DEFAULT 0",
			"ALTER TABLE runs ADD COLUMN max_agents INTEGER DEFAULT 0",
		}
		for _, stmt := range v12RunStmts {
			if _, err := tx.ExecContext(ctx, stmt); err != nil {
				if !isDuplicateColumnError(err) {
					return fmt.Errorf("migrate v11→v12: %w", err)
				}
			}
		}
	}
	if currentVersion >= 2 && currentVersion < 12 {
		v12DispatchStmts := []string{
			"ALTER TABLE dispatches ADD COLUMN spawn_depth INTEGER NOT NULL DEFAULT 0",
			"ALTER TABLE dispatches ADD COLUMN parent_dispatch_id TEXT NOT NULL DEFAULT ''",
		}
		for _, stmt := range v12DispatchStmts {
			if _, err := tx.ExecContext(ctx, stmt); err != nil {
				if !isDuplicateColumnError(err) {
					return fmt.Errorf("migrate v11→v12: %w", err)
				}
			}
		}
	}

	// v17 → v18: sandbox specification columns
	if currentVersion >= 2 && currentVersion < 18 {
		v18Stmts := []string{
			"ALTER TABLE dispatches ADD COLUMN sandbox_spec TEXT",
			"ALTER TABLE dispatches ADD COLUMN sandbox_effective TEXT",
		}
		for _, stmt := range v18Stmts {
			if _, err := tx.ExecContext(ctx, stmt); err != nil {
				if !isDuplicateColumnError(err) {
					return fmt.Errorf("migrate v17→v18: %w", err)
				}
			}
		}
	}

	// v3–v15 → v16: runtime-configurable gate rules
	if currentVersion >= 3 && currentVersion < 16 {
		v16Stmts := []string{
			"ALTER TABLE runs ADD COLUMN gate_rules TEXT",
		}
		for _, stmt := range v16Stmts {
			if _, err := tx.ExecContext(ctx, stmt); err != nil {
				if !isDuplicateColumnError(err) {
					return fmt.Errorf("migrate v15→v16: %w", err)
				}
			}
		}
	}

	// v19 → v20: coordination locks + events
	if currentVersion >= 19 && currentVersion < 20 {
		if _, err := tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS coordination_locks (
			id TEXT PRIMARY KEY,
			type TEXT NOT NULL CHECK(type IN ('file_reservation','named_lock','write_set')),
			owner TEXT NOT NULL,
			scope TEXT NOT NULL,
			pattern TEXT NOT NULL,
			exclusive INTEGER NOT NULL DEFAULT 1,
			reason TEXT,
			ttl_seconds INTEGER,
			created_at INTEGER NOT NULL,
			expires_at INTEGER,
			released_at INTEGER,
			dispatch_id TEXT,
			run_id TEXT)`); err != nil {
			return fmt.Errorf("v20 coordination_locks: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS coordination_events (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			lock_id TEXT NOT NULL,
			run_id TEXT,
			event_type TEXT NOT NULL,
			owner TEXT NOT NULL,
			pattern TEXT NOT NULL,
			scope TEXT NOT NULL,
			reason TEXT,
			created_at INTEGER NOT NULL DEFAULT (unixepoch()))`); err != nil {
			return fmt.Errorf("v20 coordination_events: %w", err)
		}
	}

	// v20 → v21: event envelope metadata columns (provenance/capability/trace)
	if currentVersion >= 3 && currentVersion < 21 {
		if _, err := tx.ExecContext(ctx, "ALTER TABLE phase_events ADD COLUMN envelope_json TEXT"); err != nil {
			if !isDuplicateColumnError(err) {
				return fmt.Errorf("migrate v20→v21 phase_events: %w", err)
			}
		}
	}
	if currentVersion >= 5 && currentVersion < 21 {
		if _, err := tx.ExecContext(ctx, "ALTER TABLE dispatch_events ADD COLUMN envelope_json TEXT"); err != nil {
			if !isDuplicateColumnError(err) {
				return fmt.Errorf("migrate v20→v21 dispatch_events: %w", err)
			}
		}
	}
	if currentVersion >= 19 && currentVersion < 21 {
		if _, err := tx.ExecContext(ctx, "ALTER TABLE coordination_events ADD COLUMN envelope_json TEXT"); err != nil {
			if !isDuplicateColumnError(err) {
				return fmt.Errorf("migrate v20→v21 coordination_events: %w", err)
			}
		}
	}

	// v21 → v22: replay input capture table for deterministic run replay
	if currentVersion >= 3 && currentVersion < 22 {
		if _, err := tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS run_replay_inputs (
			id           INTEGER PRIMARY KEY AUTOINCREMENT,
			run_id       TEXT NOT NULL REFERENCES runs(id),
			kind         TEXT NOT NULL,
			input_key    TEXT,
			payload      TEXT NOT NULL DEFAULT '{}',
			artifact_ref TEXT,
			event_source TEXT,
			event_id     INTEGER,
			created_at   INTEGER NOT NULL DEFAULT (unixepoch())
		)`); err != nil {
			return fmt.Errorf("migrate v21→v22 run_replay_inputs: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `CREATE INDEX IF NOT EXISTS idx_replay_inputs_run_created
			ON run_replay_inputs(run_id, created_at, id)`); err != nil {
			return fmt.Errorf("migrate v21→v22 idx_replay_inputs_run_created: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `CREATE INDEX IF NOT EXISTS idx_replay_inputs_run_kind
			ON run_replay_inputs(run_id, kind, created_at, id)`); err != nil {
			return fmt.Errorf("migrate v21→v22 idx_replay_inputs_run_kind: %w", err)
		}
	}

	// v22 → v23: add trace_id column to audit_log for trace correlation
	if currentVersion >= 15 && currentVersion < 23 {
		if _, err := tx.ExecContext(ctx, "ALTER TABLE audit_log ADD COLUMN trace_id TEXT NOT NULL DEFAULT ''"); err != nil {
			if !isDuplicateColumnError(err) {
				return fmt.Errorf("migrate v22→v23 audit_log trace_id: %w", err)
			}
		}
		if _, err := tx.ExecContext(ctx, "CREATE INDEX IF NOT EXISTS idx_audit_log_trace ON audit_log(trace_id) WHERE trace_id != ''"); err != nil {
			return fmt.Errorf("migrate v22→v23 idx_audit_log_trace: %w", err)
		}
	}

	// v23 → v24: review events (disagreement resolution pipeline)
	if currentVersion >= 20 && currentVersion < 24 {
		v24Stmts := []string{
			`CREATE TABLE IF NOT EXISTS review_events (
				id                INTEGER PRIMARY KEY AUTOINCREMENT,
				run_id            TEXT,
				finding_id        TEXT NOT NULL,
				agents_json       TEXT NOT NULL,
				resolution        TEXT NOT NULL,
				dismissal_reason  TEXT,
				chosen_severity   TEXT NOT NULL,
				impact            TEXT NOT NULL,
				session_id        TEXT,
				project_dir       TEXT,
				created_at        INTEGER NOT NULL DEFAULT (unixepoch())
			)`,
			`CREATE INDEX IF NOT EXISTS idx_review_events_finding ON review_events(finding_id)`,
			`CREATE INDEX IF NOT EXISTS idx_review_events_created ON review_events(created_at)`,
		}
		for _, stmt := range v24Stmts {
			if _, err := tx.ExecContext(ctx, stmt); err != nil {
				return fmt.Errorf("migrate v23→v24: %w", err)
			}
		}
	}

	// v27 → v28: add event_type column to review_events
	// Covers both existing v24+ DBs and fresh v20+ DBs where v24 inline migration just ran
	if currentVersion >= 20 && currentVersion < 28 {
		if _, err := tx.ExecContext(ctx, "ALTER TABLE review_events ADD COLUMN event_type TEXT NOT NULL DEFAULT 'disagreement_resolved'"); err != nil {
			if !isDuplicateColumnError(err) {
				return fmt.Errorf("migrate v27→v28 event_type: %w", err)
			}
		}
		if _, err := tx.ExecContext(ctx, "CREATE INDEX IF NOT EXISTS idx_review_events_type ON review_events(event_type)"); err != nil {
			return fmt.Errorf("migrate v27→v28 idx: %w", err)
		}
	}

	// v32 → v33: authz signing columns + cutover marker.
	// Covers existing v32 DBs (the authorizations table from v32 is missing
	// the signing columns; schema.sql's CREATE TABLE IF NOT EXISTS is a
	// no-op for existing tables). The ALTER TABLEs tolerate duplicate-column
	// errors for idempotency. Cutover marker uses a fixed ID + INSERT OR
	// IGNORE so re-running is a no-op.
	if currentVersion >= 32 && currentVersion < 33 {
		for _, stmt := range []string{
			"ALTER TABLE authorizations ADD COLUMN sig_version INTEGER NOT NULL DEFAULT 0",
			"ALTER TABLE authorizations ADD COLUMN signature   BLOB",
			"ALTER TABLE authorizations ADD COLUMN signed_at   INTEGER",
		} {
			if _, err := tx.ExecContext(ctx, stmt); err != nil {
				if !isDuplicateColumnError(err) {
					return fmt.Errorf("migrate v32→v33: %w", err)
				}
			}
		}
		if _, err := tx.ExecContext(ctx, "CREATE INDEX IF NOT EXISTS authz_unsigned ON authorizations(sig_version, signed_at) WHERE signature IS NULL AND sig_version >= 1"); err != nil {
			return fmt.Errorf("migrate v32→v33 index: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT OR IGNORE INTO authorizations (
				id, op_type, target, agent_id, mode, created_at, sig_version
			) VALUES (
				'migration-033-cutover-marker',
				'migration.signing-enabled',
				'authorizations',
				'system:migration-033',
				'auto',
				CAST(strftime('%s','now') AS INTEGER),
				1
			)`); err != nil {
			return fmt.Errorf("migrate v32→v33 marker: %w", err)
		}
	}

	// v33 → v34: authz_tokens table + indexes + cutover marker.
	// See docs/canon/authz-token-model.md for semantics.
	// See docs/canon/authz-token-payload.md for the sig_version=2 canonical payload.
	// CREATE TABLE IF NOT EXISTS is a no-op if the table already exists (fresh DB
	// via schema.sql path already has it). Cutover marker uses fixed ID + INSERT OR
	// IGNORE so re-running is a no-op.
	if currentVersion >= 33 && currentVersion < 34 {
		for _, stmt := range []string{
			`CREATE TABLE IF NOT EXISTS authz_tokens (
				id            TEXT PRIMARY KEY,
				op_type       TEXT NOT NULL,
				target        TEXT NOT NULL,
				agent_id      TEXT NOT NULL CHECK(length(trim(agent_id)) > 0),
				bead_id       TEXT,
				delegate_to   TEXT,
				expires_at    INTEGER NOT NULL,
				consumed_at   INTEGER,
				revoked_at    INTEGER,
				issued_by     TEXT NOT NULL,
				parent_token  TEXT REFERENCES authz_tokens(id) ON DELETE RESTRICT,
				root_token    TEXT,
				depth         INTEGER NOT NULL DEFAULT 0 CHECK (depth >= 0 AND depth <= 3),
				sig_version   INTEGER NOT NULL DEFAULT 2,
				signature     BLOB NOT NULL,
				created_at    INTEGER NOT NULL
			)`,
			`CREATE INDEX IF NOT EXISTS tokens_by_root    ON authz_tokens(root_token, consumed_at, revoked_at)`,
			`CREATE INDEX IF NOT EXISTS tokens_by_parent  ON authz_tokens(parent_token)`,
			`CREATE INDEX IF NOT EXISTS tokens_by_expiry  ON authz_tokens(expires_at) WHERE consumed_at IS NULL AND revoked_at IS NULL`,
			`CREATE INDEX IF NOT EXISTS tokens_by_agent   ON authz_tokens(agent_id, created_at DESC)`,
		} {
			if _, err := tx.ExecContext(ctx, stmt); err != nil {
				return fmt.Errorf("migrate v33→v34: %w", err)
			}
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT OR IGNORE INTO authorizations (
				id, op_type, target, agent_id, mode, created_at, sig_version
			) VALUES (
				'migration-034-tokens-enabled',
				'migration.tokens-enabled',
				'authz_tokens',
				'system:migration-034',
				'auto',
				CAST(strftime('%s','now') AS INTEGER),
				1
			)`); err != nil {
			return fmt.Errorf("migrate v33→v34 marker: %w", err)
		}
	}

	// v34 → v35: action_receipts table + INSERT-only triggers + cutover marker.
	// See docs/canon/signed-receipts-v1.md §Storage for the schema rationale.
	// v1 substrate is SQLite (amended from canon's original "Dolt" language);
	// v1.1 ports to Dolt for content-addressed row history. DELETE/UPDATE are
	// blocked by triggers because SQLite has no per-grant DELETE deny.
	if currentVersion >= 34 && currentVersion < 35 {
		for _, stmt := range []string{
			`CREATE TABLE IF NOT EXISTS action_receipts (
				receipt_id        TEXT PRIMARY KEY,
				timestamp         TEXT NOT NULL,
				agent_id          TEXT NOT NULL,
				model             TEXT NOT NULL,
				tool_calls_json   TEXT NOT NULL,
				parent_run_id     TEXT,
				content_hash      TEXT NOT NULL,
				schema_version    INTEGER NOT NULL,
				signature         TEXT NOT NULL,
				signature_alg     TEXT NOT NULL,
				key_id            TEXT NOT NULL,
				signed_at         TEXT NOT NULL,
				payload_canonical BLOB NOT NULL,
				inserted_at       INTEGER NOT NULL
			)`,
			`CREATE INDEX IF NOT EXISTS receipts_by_agent_time ON action_receipts(agent_id, timestamp)`,
			`CREATE INDEX IF NOT EXISTS receipts_by_parent ON action_receipts(parent_run_id) WHERE parent_run_id IS NOT NULL`,
			`CREATE TRIGGER IF NOT EXISTS action_receipts_no_delete
				BEFORE DELETE ON action_receipts
				BEGIN
					SELECT RAISE(ABORT, 'action_receipts is INSERT-only per docs/canon/signed-receipts-v1.md');
				END`,
			`CREATE TRIGGER IF NOT EXISTS action_receipts_no_update
				BEFORE UPDATE ON action_receipts
				BEGIN
					SELECT RAISE(ABORT, 'action_receipts is INSERT-only per docs/canon/signed-receipts-v1.md');
				END`,
		} {
			if _, err := tx.ExecContext(ctx, stmt); err != nil {
				return fmt.Errorf("migrate v34→v35: %w", err)
			}
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT OR IGNORE INTO authorizations (
				id, op_type, target, agent_id, mode, created_at, sig_version
			) VALUES (
				'migration-035-receipts-enabled',
				'migration.receipts-enabled',
				'action_receipts',
				'system:migration-035',
				'auto',
				CAST(strftime('%s','now') AS INTEGER),
				1
			)`); err != nil {
			return fmt.Errorf("migrate v34→v35 marker: %w", err)
		}
	}

	// v35 -> v36 is a no-data authorization legacy-anchor seal. The schema
	// version is the marker that callers must enforce; migration deliberately
	// does not create a project-specific manifest or mutate authorization rows.

	// v38 → v39: goal containment — runs gain goal_id. The goals table itself
	// arrives via the idempotent schema DDL below; only the column add needs
	// an explicit step on existing DBs.
	if currentVersion >= 3 && currentVersion < 39 {
		if _, err := tx.ExecContext(ctx, "ALTER TABLE runs ADD COLUMN goal_id TEXT"); err != nil {
			if !isDuplicateColumnError(err) {
				return fmt.Errorf("migrate v38→v39: %w", err)
			}
		}
	}

	// v40 → v41: scheduler runner state. The ALTER chunks add columns to an
	// existing scheduler_jobs; the schema DDL below creates the new tables and
	// indexes; the data chunks then normalize legacy rows.
	if currentVersion < 41 {
		if err := applyMigration041Alters(ctx, tx); err != nil {
			return err
		}
	}

	// Apply schema DDL
	if _, err := tx.ExecContext(ctx, schemaDDL); err != nil {
		return fmt.Errorf("migrate: apply schema: %w", err)
	}

	if currentVersion < 41 {
		if err := applyMigration041Data(ctx, tx); err != nil {
			return err
		}
	}

	// Set user_version inside same transaction
	if _, err := tx.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d", currentSchemaVersion)); err != nil {
		return fmt.Errorf("migrate: set version: %w", err)
	}

	return tx.Commit()
}

// Health checks that the DB is readable, schema is current, and disk has space.
func (d *DB) Health(ctx context.Context) error {
	// Check DB is readable
	var result int
	if err := d.db.QueryRowContext(ctx, "SELECT 1").Scan(&result); err != nil {
		return fmt.Errorf("health: DB not readable: %w", err)
	}

	// Check schema version
	version, err := d.SchemaVersion()
	if err != nil {
		return fmt.Errorf("health: cannot read schema version: %w", err)
	}
	if version == 0 {
		return ErrNotMigrated
	}
	if version < currentSchemaVersion {
		return fmt.Errorf("health: schema version %d is older than current %d: %w", version, currentSchemaVersion, ErrNotMigrated)
	}
	if version > maxSchemaVersion {
		return ErrSchemaVersionTooNew
	}

	// Check disk space (>10MB free)
	dir := filepath.Dir(d.path)
	if err := checkDiskSpace(dir, 10*1024*1024); err != nil {
		return fmt.Errorf("health: %w", err)
	}

	return nil
}

// isDuplicateColumnError checks if an ALTER TABLE ADD COLUMN error is a "duplicate column name" error.
// This makes the v5→v6 migration idempotent: if a prior run added some columns before failing,
// the retry will skip those columns instead of failing permanently.
func isDuplicateColumnError(err error) bool {
	return err != nil && strings.Contains(err.Error(), "duplicate column name")
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	defer out.Close()

	if _, err := io.Copy(out, in); err != nil {
		return err
	}
	return out.Close()
}
