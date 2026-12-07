package store

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/rebornace/baize/internal/dbutil"
	_ "modernc.org/sqlite"
)

// SQLDialect selects placeholder and DDL behavior for SQLStore.
type SQLDialect string

const (
	DialectSQLite   SQLDialect = "sqlite"
	DialectPostgres SQLDialect = "postgres"
)

// SQLite is a backward-compatible alias for SQLStore.
type SQLite = SQLStore

const sqliteSchema = `
CREATE TABLE IF NOT EXISTS runs (
  id TEXT PRIMARY KEY, agent_id TEXT, input TEXT, status TEXT,
  output TEXT, error TEXT, created_at TEXT, hitl_json TEXT,
  conversation_id TEXT, identity_id TEXT,
  lease_until TIMESTAMP,
  origin TEXT
);
CREATE TABLE IF NOT EXISTS events (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  run_id TEXT, type TEXT, timestamp TEXT, data_json TEXT
);
CREATE TABLE IF NOT EXISTS connectors (
  id TEXT PRIMARY KEY,
  type TEXT,
  spec TEXT,
  base_url TEXT,
  require_approval_json TEXT,
  require_login_json TEXT,
  auth_json TEXT,
  mcp_json TEXT,
  execution_callback_url TEXT,
  catalog_revision INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS connector_catalog_revisions (
  connector_id TEXT NOT NULL,
  revision INTEGER NOT NULL,
  at TEXT NOT NULL,
  diff_json TEXT NOT NULL,
  tool_hashes_json TEXT,
  PRIMARY KEY (connector_id, revision)
);
CREATE TABLE IF NOT EXISTS mcp_export_invocations (
  id TEXT PRIMARY KEY,
  at TEXT NOT NULL,
  key_id TEXT NOT NULL,
  identity_id TEXT NOT NULL,
  tool_name TEXT NOT NULL,
  connector_id TEXT,
  contract_hash TEXT,
  catalog_revision INTEGER NOT NULL DEFAULT 0,
  is_error INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_mcp_export_invocations_at ON mcp_export_invocations(at);
CREATE TABLE IF NOT EXISTS tools (
  name TEXT PRIMARY KEY,
  connector_id TEXT,
  source TEXT,
  enabled INTEGER,
  title TEXT,
  description TEXT,
  description_custom INTEGER,
  method TEXT,
  path TEXT,
  input_schema_json TEXT,
  require_login INTEGER,
  require_approval INTEGER,
  operation_id TEXT,
  export_mode TEXT,
  annotations_json TEXT
);
CREATE TABLE IF NOT EXISTS settings (
  key TEXT PRIMARY KEY,
  value_json TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS inbox_deliveries (
  channel_id TEXT NOT NULL,
  idempotency_key TEXT NOT NULL,
  delivery_id TEXT NOT NULL,
  run_id TEXT NOT NULL,
  body_hash TEXT NOT NULL,
  created_at TEXT NOT NULL,
  UNIQUE(channel_id, idempotency_key)
);
CREATE TABLE IF NOT EXISTS inbox_threads (
  channel_id TEXT NOT NULL,
  external_id TEXT NOT NULL,
  conversation_id TEXT NOT NULL,
  UNIQUE(channel_id, external_id)
);
CREATE TABLE IF NOT EXISTS webhook_outbox (
  id TEXT PRIMARY KEY,
  delivery_key TEXT NOT NULL UNIQUE,
  run_id TEXT NOT NULL,
  kind TEXT NOT NULL,
  event_index INTEGER NOT NULL,
  payload_json TEXT NOT NULL,
  target_url TEXT NOT NULL,
  headers_json TEXT,
  attempt INTEGER NOT NULL DEFAULT 0,
  max_attempts INTEGER NOT NULL DEFAULT 5,
  status TEXT NOT NULL,
  last_error TEXT,
  next_retry_at TEXT NOT NULL,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_webhook_outbox_pending ON webhook_outbox(status, next_retry_at);
CREATE TABLE IF NOT EXISTS webhook_inbound_jobs (
  id TEXT PRIMARY KEY,
  dedupe_key TEXT NOT NULL UNIQUE,
  channel TEXT NOT NULL,
  body TEXT NOT NULL,
  status TEXT NOT NULL,
  attempt INTEGER NOT NULL DEFAULT 0,
  max_attempts INTEGER NOT NULL DEFAULT 5,
  last_error TEXT,
  next_attempt_at TEXT NOT NULL,
  claimed_by TEXT NOT NULL DEFAULT '',
  claim_expires_at TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_webhook_inbound_due ON webhook_inbound_jobs(status, next_attempt_at);
CREATE TABLE IF NOT EXISTS channel_outbox (
  id TEXT PRIMARY KEY,
  delivery_key TEXT NOT NULL UNIQUE,
  channel TEXT NOT NULL,
  kind TEXT NOT NULL,
  peer_id TEXT,
  conversation_id TEXT,
  account TEXT,
  run_id TEXT,
  payload_json TEXT NOT NULL,
  blob_keys_json TEXT,
  target_url TEXT NOT NULL,
  attempt INTEGER NOT NULL DEFAULT 0,
  max_attempts INTEGER NOT NULL DEFAULT 5,
  status TEXT NOT NULL,
  last_error TEXT,
  next_retry_at TEXT NOT NULL,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_channel_outbox_pending ON channel_outbox(status, next_retry_at);
CREATE INDEX IF NOT EXISTS idx_channel_outbox_channel_status ON channel_outbox(channel, status);
CREATE TABLE IF NOT EXISTS audit_events (
  id TEXT PRIMARY KEY,
  operator_id TEXT NOT NULL DEFAULT '',
  role TEXT NOT NULL DEFAULT '',
  method TEXT NOT NULL,
  action TEXT NOT NULL,
  target TEXT NOT NULL,
  status INTEGER NOT NULL DEFAULT 0,
  remote_addr TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_audit_events_created ON audit_events(created_at);
CREATE INDEX IF NOT EXISTS idx_audit_events_operator ON audit_events(operator_id, created_at);
CREATE TABLE IF NOT EXISTS channel_pending (
  conversation_id TEXT NOT NULL,
  batch_id TEXT NOT NULL,
  source TEXT NOT NULL DEFAULT '',
  account TEXT NOT NULL DEFAULT '',
  peer_id TEXT NOT NULL DEFAULT '',
  body TEXT NOT NULL,
  attachments_json TEXT NOT NULL DEFAULT '[]',
  truncated INTEGER NOT NULL DEFAULT 0,
  updated_at TEXT NOT NULL,
  PRIMARY KEY (conversation_id, batch_id)
);
CREATE INDEX IF NOT EXISTS idx_channel_pending_source ON channel_pending(source, updated_at);
CREATE TABLE IF NOT EXISTS mcp_export_identities (
  id TEXT PRIMARY KEY,
  name TEXT NOT NULL,
  scheme TEXT,
  headers_json TEXT,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS mcp_export_keys (
  id TEXT PRIMARY KEY,
  name TEXT NOT NULL,
  identity_id TEXT NOT NULL,
  key_hash TEXT NOT NULL UNIQUE,
  prefix TEXT NOT NULL,
  allowed_tools_json TEXT NOT NULL DEFAULT '[]',
  identity_slots_json TEXT NOT NULL DEFAULT '[]',
  revoked_at TEXT,
  created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_mcp_export_keys_identity ON mcp_export_keys(identity_id);
CREATE TABLE IF NOT EXISTS model_profiles (
  id TEXT PRIMARY KEY,
  name TEXT NOT NULL UNIQUE,
  provider TEXT,
  base_url TEXT,
  model TEXT,
  api_key TEXT,
  api_key_env TEXT,
  disable_thinking INTEGER,
  thinking_level TEXT NOT NULL DEFAULT 'medium',
  thinking_dialect TEXT NOT NULL DEFAULT 'auto',
  supports_vision INTEGER,
  supports_pdf INTEGER,
  context_tokens INTEGER NOT NULL DEFAULT 128000,
  auto_tier TEXT NOT NULL DEFAULT 'standard',
  fallback_profile_ids TEXT NOT NULL DEFAULT '[]',
  created_at TEXT,
  updated_at TEXT
);
CREATE TABLE IF NOT EXISTS eval_cases (
  id TEXT PRIMARY KEY,
  source_run_id TEXT,
  status TEXT NOT NULL,
  protocol TEXT,
  input TEXT,
  required_reads_json TEXT,
  consequential_json TEXT,
  expect_conseq_any_json TEXT,
  chain_json TEXT,
  forbid_tools_json TEXT,
  arg_contains_json TEXT,
  expect_state_json TEXT,
  state_snapshot_json TEXT,
  events_json TEXT NOT NULL,
  run_status_at_ingest TEXT,
  last_score_pass INTEGER,
  last_score_codes_json TEXT,
  last_score_notes TEXT,
  last_scored_at TEXT,
  human_agree INTEGER,
  human_note TEXT,
  calibrated_at TEXT,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_eval_cases_source ON eval_cases(source_run_id);
CREATE TABLE IF NOT EXISTS eval_scores (
  id TEXT PRIMARY KEY,
  case_id TEXT NOT NULL,
  scored_at TEXT NOT NULL,
  pass INTEGER NOT NULL,
  codes_json TEXT,
  notes TEXT
);
CREATE INDEX IF NOT EXISTS idx_eval_scores_case ON eval_scores(case_id, scored_at);
CREATE TABLE IF NOT EXISTS run_costs (
  run_id TEXT PRIMARY KEY,
  day TEXT NOT NULL,
  cost_usd REAL NOT NULL DEFAULT 0,
  priced INTEGER NOT NULL DEFAULT 0,
  updated_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_run_costs_day ON run_costs(day);
CREATE TABLE IF NOT EXISTS cost_days (
  day TEXT PRIMARY KEY,
  cost_usd REAL NOT NULL DEFAULT 0,
  runs INTEGER NOT NULL DEFAULT 0,
  finalized INTEGER NOT NULL DEFAULT 0,
  updated_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS conversation_attachments (
  conversation_id TEXT NOT NULL,
  object TEXT NOT NULL,
  filename TEXT NOT NULL,
  media_type TEXT NOT NULL DEFAULT '',
  size_bytes INTEGER NOT NULL DEFAULT 0,
  workspace_path TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  PRIMARY KEY (conversation_id, object)
);
CREATE INDEX IF NOT EXISTS idx_conversation_attachments_created ON conversation_attachments(created_at);
`

// SQLStore is a SQL-backed Store shared by sqlite and postgres drivers.
type SQLStore struct {
	db         *sql.DB
	dialect    SQLDialect
	mu         sync.RWMutex
	runCreate  sync.Mutex
	agents     map[string]Agent
	connectors map[string]Connector
	tools      map[string]Tool
}

func (s *SQLStore) q(query string) string {
	if s.dialect == DialectPostgres {
		return dbutil.RebindPostgres(query)
	}
	if s.dialect == DialectMySQL {
		return mysqlRewriteUpsert(query)
	}
	return query
}

func (s *SQLStore) exec(query string, args ...any) (sql.Result, error) {
	return s.db.Exec(s.q(query), args...)
}

func (s *SQLStore) query(query string, args ...any) (*sql.Rows, error) {
	return s.db.Query(s.q(query), args...)
}

func (s *SQLStore) queryRow(query string, args ...any) *sql.Row {
	return s.db.QueryRow(s.q(query), args...)
}

// sqliteTimeLayout is a fixed-width (9 fractional digits) RFC3339 layout. SQLite
// compares TEXT timestamps byte-wise, so variable-length fractions (RFC3339Nano
// trims trailing zeros) invert order within the same whole second: e.g.
// ".25Z" < ".2Z" even though 0.250s > 0.200s. Fixed width keeps lexicographic
// order identical to chronological order and still parses back to time.Time.
const sqliteTimeLayout = "2006-01-02T15:04:05.000000000Z07:00"

// formatSQLiteTime renders t as a fixed-width RFC3339 string for TEXT/TIMESTAMP
// columns compared lexicographically on SQLite.
func formatSQLiteTime(t time.Time) string {
	return t.UTC().Format(sqliteTimeLayout)
}

// timeArg binds a timestamp for the active dialect. Postgres columns are real
// TIMESTAMPTZ (native time.Time); SQLite stores them as fixed-width RFC3339 text.
func (s *SQLStore) timeArg(t time.Time) any {
	if s.dialect == DialectPostgres || s.dialect == DialectMySQL {
		return t
	}
	return formatSQLiteTime(t)
}

// OpenSQLite opens (or creates) a SQLite database at path.
// Parent directories are created automatically (e.g. ./data/baize.db).
func OpenSQLite(path string) (*SQLite, error) {
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, fmt.Errorf("create sqlite dir %q: %w", dir, err)
		}
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	// Serialize access: concurrent writers with modernc/sqlite otherwise hit
	// "database is locked", leaving runs stuck in running with zero events.
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	db.SetConnMaxLifetime(0)
	if _, err := db.Exec(`PRAGMA busy_timeout=5000`); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("pragma busy_timeout: %w", err)
	}
	if _, err := db.Exec(`PRAGMA journal_mode=WAL`); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("pragma journal_mode: %w", err)
	}
	if _, err := db.Exec(sqliteSchema); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("migrate schema: %w", err)
	}
	if err := migrateChannelPendingAttachments(db); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("migrate channel_pending attachments: %w", err)
	}
	if err := migrateWebhookInboundClaims(db); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("migrate webhook inbound claims: %w", err)
	}
	if err := migrateRunsColumns(db); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("migrate runs columns: %w", err)
	}
	if err := migrateToolsColumns(db); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("migrate tools columns: %w", err)
	}
	if err := migrateConnectorsColumns(db); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("migrate connectors columns: %w", err)
	}
	if err := migrateMCPExportKeys(db); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("migrate mcp export keys: %w", err)
	}
	if err := migrateMCPExportAllowlistColumn(db); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("migrate mcp export allowlist: %w", err)
	}
	if err := migrateMCPExportIdentitySlotsColumn(db); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("migrate mcp export identity slots: %w", err)
	}
	if err := migrateModelProfilesColumns(db); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("migrate model_profiles columns: %w", err)
	}
	if err := migrateEvalCasesTable(db); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("migrate eval_cases: %w", err)
	}
	s := &SQLStore{
		db:         db,
		dialect:    DialectSQLite,
		agents:     map[string]Agent{},
		connectors: map[string]Connector{},
		tools:      map[string]Tool{},
	}
	if err := s.loadConnectorsAndTools(); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("load connectors and tools: %w", err)
	}
	return s, nil
}

// migrateRunsColumns adds conversation_id / identity_id / passthrough_json to
// existing DBs. Duplicate-column errors from ALTER are ignored.
func migrateRunsColumns(db *sql.DB) error {
	for _, col := range []string{"conversation_id", "identity_id", "passthrough_json", "webhook_json", "model_profile_id", "thinking_level", "parent_run_id", "group_id", "spawn_mode", "origin"} {
		_, err := db.Exec(`ALTER TABLE runs ADD COLUMN ` + col + ` TEXT`)
		if err == nil || isDuplicateColumnErr(err) {
			continue
		}
		return err
	}
	if _, err := db.Exec(`ALTER TABLE runs ADD COLUMN lease_until TIMESTAMP`); err != nil && !isDuplicateColumnErr(err) {
		return err
	}
	if _, err := db.Exec(`ALTER TABLE runs ADD COLUMN depth INTEGER NOT NULL DEFAULT 0`); err != nil && !isDuplicateColumnErr(err) {
		return err
	}
	return nil
}

func migrateConnectorsColumns(db *sql.DB) error {
	for _, q := range []string{
		`ALTER TABLE connectors ADD COLUMN mcp_json TEXT`,
		`ALTER TABLE connectors ADD COLUMN execution_callback_url TEXT`,
		`ALTER TABLE connectors ADD COLUMN import_format TEXT`,
		`ALTER TABLE connectors ADD COLUMN catalog_revision INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE connectors ADD COLUMN tls_json TEXT`,
		`CREATE TABLE IF NOT EXISTS connector_catalog_revisions (
  connector_id TEXT NOT NULL,
  revision INTEGER NOT NULL,
  at TEXT NOT NULL,
  diff_json TEXT NOT NULL,
  tool_hashes_json TEXT,
  PRIMARY KEY (connector_id, revision)
)`,
		`CREATE TABLE IF NOT EXISTS mcp_export_invocations (
  id TEXT PRIMARY KEY,
  at TEXT NOT NULL,
  key_id TEXT NOT NULL,
  identity_id TEXT NOT NULL,
  tool_name TEXT NOT NULL,
  connector_id TEXT,
  contract_hash TEXT,
  catalog_revision INTEGER NOT NULL DEFAULT 0,
  is_error INTEGER NOT NULL DEFAULT 0
)`,
		`CREATE INDEX IF NOT EXISTS idx_mcp_export_invocations_at ON mcp_export_invocations(at)`,
	} {
		_, err := db.Exec(q)
		if err == nil || isDuplicateColumnErr(err) {
			continue
		}
		return err
	}
	return nil
}

func migrateChannelPendingAttachments(db *sql.DB) error {
	_, err := db.Exec(`ALTER TABLE channel_pending ADD COLUMN attachments_json TEXT NOT NULL DEFAULT '[]'`)
	if err == nil || isDuplicateColumnErr(err) {
		return nil
	}
	return err
}

func migrateWebhookInboundClaims(db *sql.DB) error {
	for _, q := range []string{
		`ALTER TABLE webhook_inbound_jobs ADD COLUMN claimed_by TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE webhook_inbound_jobs ADD COLUMN claim_expires_at TEXT NOT NULL DEFAULT ''`,
	} {
		if _, err := db.Exec(q); err != nil && !isDuplicateColumnErr(err) {
			return err
		}
	}
	return nil
}

func migrateToolsColumns(db *sql.DB) error {
	alters := []string{
		`ALTER TABLE tools ADD COLUMN title TEXT`,
		`ALTER TABLE tools ADD COLUMN description_custom INTEGER`,
		`ALTER TABLE tools ADD COLUMN export_mode TEXT`,
		`ALTER TABLE tools ADD COLUMN annotations_json TEXT`,
	}
	for _, q := range alters {
		_, err := db.Exec(q)
		if err == nil || isDuplicateColumnErr(err) {
			continue
		}
		return err
	}
	return nil
}

func migrateEvalCasesTable(db *sql.DB) error {
	_, err := db.Exec(`CREATE TABLE IF NOT EXISTS eval_cases (
  id TEXT PRIMARY KEY,
  source_run_id TEXT,
  status TEXT NOT NULL,
  protocol TEXT,
  input TEXT,
  required_reads_json TEXT,
  consequential_json TEXT,
  expect_conseq_any_json TEXT,
  chain_json TEXT,
  forbid_tools_json TEXT,
  arg_contains_json TEXT,
  expect_state_json TEXT,
  state_snapshot_json TEXT,
  events_json TEXT NOT NULL,
  run_status_at_ingest TEXT,
  last_score_pass INTEGER,
  last_score_codes_json TEXT,
  last_score_notes TEXT,
  last_scored_at TEXT,
  human_agree INTEGER,
  human_note TEXT,
  calibrated_at TEXT,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL
)`)
	if err != nil {
		return err
	}
	_, err = db.Exec(`CREATE INDEX IF NOT EXISTS idx_eval_cases_source ON eval_cases(source_run_id)`)
	if err != nil {
		return err
	}
	for _, q := range []string{
		`ALTER TABLE eval_cases ADD COLUMN human_agree INTEGER`,
		`ALTER TABLE eval_cases ADD COLUMN human_note TEXT`,
		`ALTER TABLE eval_cases ADD COLUMN calibrated_at TEXT`,
		`ALTER TABLE eval_cases ADD COLUMN forbid_tools_json TEXT`,
		`ALTER TABLE eval_cases ADD COLUMN arg_contains_json TEXT`,
		`ALTER TABLE eval_cases ADD COLUMN expect_state_json TEXT`,
		`ALTER TABLE eval_cases ADD COLUMN state_snapshot_json TEXT`,
	} {
		_, err := db.Exec(q)
		if err == nil || isDuplicateColumnErr(err) {
			continue
		}
		return err
	}
	return nil
}

func migrateModelProfilesColumns(db *sql.DB) error {
	if _, err := db.Exec(`ALTER TABLE model_profiles ADD COLUMN supports_pdf INTEGER`); err != nil && !isDuplicateColumnErr(err) {
		return err
	}
	if _, err := db.Exec(`ALTER TABLE model_profiles ADD COLUMN context_tokens INTEGER NOT NULL DEFAULT 128000`); err != nil && !isDuplicateColumnErr(err) {
		return err
	}
	if _, err := db.Exec(`ALTER TABLE model_profiles ADD COLUMN auto_tier TEXT NOT NULL DEFAULT 'standard'`); err != nil && !isDuplicateColumnErr(err) {
		return err
	}
	if _, err := db.Exec(`ALTER TABLE model_profiles ADD COLUMN thinking_level TEXT NOT NULL DEFAULT 'medium'`); err != nil && !isDuplicateColumnErr(err) {
		return err
	}
	if _, err := db.Exec(`ALTER TABLE model_profiles ADD COLUMN thinking_dialect TEXT NOT NULL DEFAULT 'auto'`); err != nil && !isDuplicateColumnErr(err) {
		return err
	}
	if _, err := db.Exec(`ALTER TABLE model_profiles ADD COLUMN fallback_profile_ids TEXT NOT NULL DEFAULT '[]'`); err != nil && !isDuplicateColumnErr(err) {
		return err
	}
	// Backfill: legacy disable_thinking=1 → off; ALTER DEFAULT already set medium/auto.
	if _, err := db.Exec(`UPDATE model_profiles SET thinking_level='off' WHERE disable_thinking=1`); err != nil {
		return err
	}
	return nil
}

func isDuplicateColumnErr(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "duplicate column") ||
		strings.Contains(msg, "duplicate key name") ||
		strings.Contains(msg, "already exists")
}

// Close closes the underlying database.
func (s *SQLStore) Close() error {
	return s.db.Close()
}

// SQLBackend exposes the shared SQL database for sibling stores (conversation, identity, artifacts).
type SQLBackend interface {
	DB() *sql.DB
	Dialect() SQLDialect
}

// DB returns the underlying *sql.DB so sibling stores (conversation / identity)
// can share the same connection pool and pragmas configured by OpenSQLite.
// Callers must not Close the returned handle; close the SQLStore instead.
func (s *SQLStore) DB() *sql.DB {
	return s.db
}

func (s *SQLStore) Dialect() SQLDialect {
	return s.dialect
}
