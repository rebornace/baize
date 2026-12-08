package store

import (
	"context"
	"database/sql"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/go-sql-driver/mysql"
)

// DialectMySQL selects MySQL placeholder and DDL behavior for SQLStore.
const DialectMySQL SQLDialect = "mysql"

// mysqlMigrationLockName serializes schema migrations across replicas.
const mysqlMigrationLockName = "baize_mysql_migrations"

// mysqlSchema is the current MySQL schema. It mirrors postgresSchema with
// MySQL types: TEXT keys used by indexes become VARCHAR, timestamps compared
// lexicographically stay VARCHAR, and lease_until is a real DATETIME.
const mysqlSchema = `
CREATE TABLE IF NOT EXISTS runs (
  id VARCHAR(191) PRIMARY KEY,
  agent_id TEXT,
  input LONGTEXT,
  status VARCHAR(64),
  output LONGTEXT,
  error MEDIUMTEXT,
  created_at VARCHAR(64),
  hitl_json LONGTEXT,
  conversation_id VARCHAR(191),
  identity_id VARCHAR(191),
  passthrough_json LONGTEXT,
  webhook_json LONGTEXT,
  model_profile_id VARCHAR(191),
  lease_until DATETIME(6) NULL,
  thinking_level VARCHAR(32),
  parent_run_id VARCHAR(191),
  depth INT NOT NULL DEFAULT 0,
  group_id VARCHAR(191),
  spawn_mode VARCHAR(32),
  origin VARCHAR(64)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE IF NOT EXISTS events (
  id BIGINT NOT NULL AUTO_INCREMENT PRIMARY KEY,
  run_id VARCHAR(191),
  type VARCHAR(191),
  timestamp VARCHAR(64),
  data_json LONGTEXT
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE IF NOT EXISTS connectors (
  id VARCHAR(191) PRIMARY KEY,
  type VARCHAR(64),
  spec LONGTEXT,
  base_url TEXT,
  require_approval_json TEXT,
  require_login_json TEXT,
  auth_json MEDIUMTEXT,
  mcp_json MEDIUMTEXT,
  execution_callback_url TEXT,
  import_format VARCHAR(64),
  catalog_revision BIGINT NOT NULL DEFAULT 0,
  tls_json MEDIUMTEXT
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE IF NOT EXISTS connector_catalog_revisions (
  connector_id VARCHAR(191) NOT NULL,
  revision BIGINT NOT NULL,
  at VARCHAR(64) NOT NULL,
  diff_json MEDIUMTEXT NOT NULL,
  tool_hashes_json MEDIUMTEXT,
  PRIMARY KEY (connector_id, revision)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE IF NOT EXISTS mcp_export_invocations (
  id VARCHAR(191) PRIMARY KEY,
  at VARCHAR(64) NOT NULL,
  key_id VARCHAR(191) NOT NULL,
  identity_id VARCHAR(191) NOT NULL,
  tool_name VARCHAR(512) NOT NULL,
  connector_id VARCHAR(191),
  contract_hash VARCHAR(191),
  catalog_revision BIGINT NOT NULL DEFAULT 0,
  is_error INT NOT NULL DEFAULT 0,
  KEY idx_mcp_export_invocations_at (at)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE IF NOT EXISTS tools (
  name VARCHAR(255) PRIMARY KEY,
  connector_id VARCHAR(191),
  source VARCHAR(64),
  enabled INT,
  title TEXT,
  description MEDIUMTEXT,
  description_custom INT,
  method VARCHAR(16),
  path TEXT,
  input_schema_json LONGTEXT,
  require_login INT,
  require_approval INT,
  operation_id VARCHAR(255),
  export_mode VARCHAR(32),
  annotations_json MEDIUMTEXT
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE IF NOT EXISTS settings (
  ` + "`key`" + ` VARCHAR(191) PRIMARY KEY,
  value_json LONGTEXT NOT NULL
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE IF NOT EXISTS inbox_deliveries (
  channel_id VARCHAR(191) NOT NULL,
  idempotency_key VARCHAR(191) NOT NULL,
  delivery_id VARCHAR(191) NOT NULL,
  run_id VARCHAR(191) NOT NULL,
  body_hash VARCHAR(191) NOT NULL,
  created_at VARCHAR(64) NOT NULL,
  UNIQUE KEY uq_inbox_deliveries (channel_id, idempotency_key)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE IF NOT EXISTS inbox_threads (
  channel_id VARCHAR(191) NOT NULL,
  external_id VARCHAR(191) NOT NULL,
  conversation_id VARCHAR(191) NOT NULL,
  UNIQUE KEY uq_inbox_threads (channel_id, external_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE IF NOT EXISTS webhook_outbox (
  id VARCHAR(191) PRIMARY KEY,
  delivery_key VARCHAR(191) NOT NULL UNIQUE,
  run_id VARCHAR(191) NOT NULL,
  kind VARCHAR(64) NOT NULL,
  event_index INT NOT NULL,
  payload_json MEDIUMTEXT NOT NULL,
  target_url TEXT NOT NULL,
  headers_json TEXT,
  attempt INT NOT NULL DEFAULT 0,
  max_attempts INT NOT NULL DEFAULT 5,
  status VARCHAR(32) NOT NULL,
  last_error TEXT,
  next_retry_at VARCHAR(64) NOT NULL,
  created_at VARCHAR(64) NOT NULL,
  updated_at VARCHAR(64) NOT NULL,
  KEY idx_webhook_outbox_pending (status, next_retry_at)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE IF NOT EXISTS webhook_inbound_jobs (
  id VARCHAR(191) PRIMARY KEY,
  dedupe_key VARCHAR(191) NOT NULL UNIQUE,
  channel VARCHAR(64) NOT NULL,
  body MEDIUMTEXT NOT NULL,
  status VARCHAR(32) NOT NULL,
  attempt INT NOT NULL DEFAULT 0,
  max_attempts INT NOT NULL DEFAULT 5,
  last_error TEXT,
  next_attempt_at VARCHAR(64) NOT NULL,
  claimed_by VARCHAR(191) NOT NULL DEFAULT '',
  claim_expires_at VARCHAR(64) NOT NULL DEFAULT '',
  created_at VARCHAR(64) NOT NULL,
  updated_at VARCHAR(64) NOT NULL,
  KEY idx_webhook_inbound_due (status, next_attempt_at)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE IF NOT EXISTS channel_outbox (
  id VARCHAR(191) PRIMARY KEY,
  delivery_key VARCHAR(191) NOT NULL UNIQUE,
  channel VARCHAR(64) NOT NULL,
  kind VARCHAR(64) NOT NULL,
  peer_id VARCHAR(191),
  conversation_id VARCHAR(191),
  account VARCHAR(191),
  run_id VARCHAR(191),
  payload_json MEDIUMTEXT NOT NULL,
  blob_keys_json TEXT,
  target_url TEXT NOT NULL,
  attempt INT NOT NULL DEFAULT 0,
  max_attempts INT NOT NULL DEFAULT 5,
  status VARCHAR(32) NOT NULL,
  last_error TEXT,
  next_retry_at VARCHAR(64) NOT NULL,
  created_at VARCHAR(64) NOT NULL,
  updated_at VARCHAR(64) NOT NULL,
  KEY idx_channel_outbox_pending (status, next_retry_at),
  KEY idx_channel_outbox_channel_status (channel, status)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE IF NOT EXISTS audit_events (
  id VARCHAR(191) PRIMARY KEY,
  operator_id VARCHAR(191) NOT NULL DEFAULT '',
  role VARCHAR(64) NOT NULL DEFAULT '',
  method VARCHAR(16) NOT NULL,
  action VARCHAR(191) NOT NULL,
  target TEXT NOT NULL,
  status INT NOT NULL DEFAULT 0,
  remote_addr VARCHAR(64) NOT NULL DEFAULT '',
  created_at VARCHAR(64) NOT NULL,
  KEY idx_audit_events_created (created_at),
  KEY idx_audit_events_operator (operator_id, created_at)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE IF NOT EXISTS channel_pending (
  conversation_id VARCHAR(191) NOT NULL,
  batch_id VARCHAR(191) NOT NULL,
  source VARCHAR(64) NOT NULL DEFAULT '',
  account VARCHAR(191) NOT NULL DEFAULT '',
  peer_id VARCHAR(191) NOT NULL DEFAULT '',
  body LONGTEXT NOT NULL,
  attachments_json MEDIUMTEXT NOT NULL DEFAULT ('[]'),
  truncated INT NOT NULL DEFAULT 0,
  updated_at VARCHAR(64) NOT NULL,
  PRIMARY KEY (conversation_id, batch_id),
  KEY idx_channel_pending_source (source, updated_at)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE IF NOT EXISTS mcp_export_identities (
  id VARCHAR(191) PRIMARY KEY,
  name VARCHAR(191) NOT NULL,
  scheme VARCHAR(64),
  headers_json TEXT,
  created_at VARCHAR(64) NOT NULL,
  updated_at VARCHAR(64) NOT NULL
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE IF NOT EXISTS mcp_export_keys (
  id VARCHAR(191) PRIMARY KEY,
  name VARCHAR(191) NOT NULL,
  identity_id VARCHAR(191) NOT NULL,
  key_hash VARCHAR(191) NOT NULL UNIQUE,
  prefix VARCHAR(64) NOT NULL,
  allowed_tools_json TEXT NOT NULL DEFAULT ('[]'),
  identity_slots_json TEXT NOT NULL DEFAULT ('[]'),
  revoked_at VARCHAR(64),
  created_at VARCHAR(64) NOT NULL,
  KEY idx_mcp_export_keys_identity (identity_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE IF NOT EXISTS model_profiles (
  id VARCHAR(191) PRIMARY KEY,
  name VARCHAR(191) NOT NULL UNIQUE,
  provider VARCHAR(64),
  base_url TEXT,
  model VARCHAR(191),
  api_key TEXT,
  api_key_env VARCHAR(191),
  disable_thinking TINYINT(1),
  thinking_level VARCHAR(32) NOT NULL DEFAULT 'medium',
  thinking_dialect VARCHAR(32) NOT NULL DEFAULT 'auto',
  supports_vision TINYINT(1),
  supports_pdf TINYINT(1),
  context_tokens BIGINT NOT NULL DEFAULT 128000,
  auto_tier VARCHAR(32) NOT NULL DEFAULT 'standard',
  fallback_profile_ids TEXT NOT NULL DEFAULT ('[]'),
  created_at VARCHAR(64),
  updated_at VARCHAR(64)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE IF NOT EXISTS eval_cases (
  id VARCHAR(191) PRIMARY KEY,
  source_run_id VARCHAR(191),
  status VARCHAR(64) NOT NULL,
  protocol VARCHAR(64),
  input LONGTEXT,
  required_reads_json TEXT,
  consequential_json TEXT,
  expect_conseq_any_json TEXT,
  chain_json TEXT,
  forbid_tools_json TEXT,
  arg_contains_json TEXT,
  expect_state_json TEXT,
  state_snapshot_json TEXT,
  events_json LONGTEXT NOT NULL,
  run_status_at_ingest VARCHAR(64),
  last_score_pass INT,
  last_score_codes_json TEXT,
  last_score_notes TEXT,
  last_scored_at VARCHAR(64),
  human_agree INT,
  human_note TEXT,
  calibrated_at VARCHAR(64),
  created_at VARCHAR(64) NOT NULL,
  updated_at VARCHAR(64) NOT NULL,
  KEY idx_eval_cases_source (source_run_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE IF NOT EXISTS eval_scores (
  id VARCHAR(191) PRIMARY KEY,
  case_id VARCHAR(191) NOT NULL,
  scored_at VARCHAR(64) NOT NULL,
  pass INT NOT NULL,
  codes_json TEXT,
  notes TEXT,
  KEY idx_eval_scores_case (case_id, scored_at)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE IF NOT EXISTS run_costs (
  run_id VARCHAR(191) PRIMARY KEY,
  day VARCHAR(16) NOT NULL,
  cost_usd DOUBLE NOT NULL DEFAULT 0,
  priced INT NOT NULL DEFAULT 0,
  updated_at VARCHAR(64) NOT NULL,
  KEY idx_run_costs_day (day)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE IF NOT EXISTS cost_days (
  day VARCHAR(16) PRIMARY KEY,
  cost_usd DOUBLE NOT NULL DEFAULT 0,
  runs INT NOT NULL DEFAULT 0,
  finalized INT NOT NULL DEFAULT 0,
  updated_at VARCHAR(64) NOT NULL
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE IF NOT EXISTS conversation_attachments (
  conversation_id VARCHAR(191) NOT NULL,
  object VARCHAR(512) NOT NULL,
  filename TEXT NOT NULL,
  media_type VARCHAR(191) NOT NULL DEFAULT '',
  size_bytes BIGINT NOT NULL DEFAULT 0,
  workspace_path TEXT NOT NULL DEFAULT (''),
  created_at VARCHAR(64) NOT NULL,
  PRIMARY KEY (conversation_id, object),
  KEY idx_conversation_attachments_created (created_at)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE IF NOT EXISTS messages (
  id VARCHAR(191) PRIMARY KEY,
  conversation_id VARCHAR(191) NOT NULL,
  role VARCHAR(32) NOT NULL,
  content LONGTEXT NOT NULL,
  thinking MEDIUMTEXT,
  thinking_redacted TINYINT(1) NOT NULL DEFAULT 0,
  run_id VARCHAR(191),
  created_at VARCHAR(64) NOT NULL,
  reply_to_id VARCHAR(191),
  pinned_skills TEXT NOT NULL DEFAULT ('[]'),
  KEY idx_messages_conv_created (conversation_id, created_at)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE IF NOT EXISTS conversation_meta (
  id VARCHAR(191) PRIMARY KEY,
  owner_id VARCHAR(191) NOT NULL,
  source VARCHAR(64) NOT NULL,
  title TEXT,
  channel_peer TEXT,
  workspace_id VARCHAR(191) NOT NULL DEFAULT '',
  archived_at VARCHAR(64),
  tags_json TEXT NOT NULL DEFAULT ('[]'),
  updated_at VARCHAR(64) NOT NULL
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE IF NOT EXISTS conversation_summaries (
  conversation_id VARCHAR(191) PRIMARY KEY,
  summary LONGTEXT NOT NULL,
  covers_through_message_id VARCHAR(191) NOT NULL,
  covers_through_order INT NOT NULL,
  updated_at VARCHAR(64) NOT NULL
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE IF NOT EXISTS conversation_projections (
  conversation_id VARCHAR(191) PRIMARY KEY,
  pins TEXT NOT NULL DEFAULT ('[]'),
  summary LONGTEXT NOT NULL DEFAULT (''),
  dropped TEXT NOT NULL DEFAULT ('[]'),
  revision INT NOT NULL DEFAULT 0,
  updated_at VARCHAR(64) NOT NULL
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE IF NOT EXISTS conversation_goals (
  conversation_id VARCHAR(191) PRIMARY KEY,
  frames TEXT NOT NULL DEFAULT ('[]'),
  revision INT NOT NULL DEFAULT 0,
  updated_at VARCHAR(64) NOT NULL
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE IF NOT EXISTS chat_workspaces (
  id VARCHAR(191) PRIMARY KEY,
  name VARCHAR(191) NOT NULL,
  created_at VARCHAR(64) NOT NULL
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE IF NOT EXISTS identities (
  id VARCHAR(191) PRIMARY KEY,
  conversation_id VARCHAR(191) NOT NULL,
  label TEXT,
  scheme VARCHAR(64),
  subject VARCHAR(255),
  source VARCHAR(64),
  is_default INT NOT NULL DEFAULT 0,
  headers_json TEXT,
  claims_json MEDIUMTEXT,
  last_used_at VARCHAR(64),
  created_at VARCHAR(64) NOT NULL,
  updated_at VARCHAR(64) NOT NULL,
  KEY idx_identities_conv (conversation_id),
  UNIQUE KEY uq_identities_conv_scheme_subject (conversation_id, scheme, subject)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE IF NOT EXISTS artifacts (
  id VARCHAR(191) PRIMARY KEY,
  run_id VARCHAR(191) NOT NULL,
  created_at BIGINT NOT NULL
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE IF NOT EXISTS conversation_schedules (
  id VARCHAR(191) PRIMARY KEY,
  owner_id VARCHAR(191) NOT NULL,
  conversation_id VARCHAR(191) NOT NULL,
  instruction LONGTEXT NOT NULL,
  kind VARCHAR(32) NOT NULL,
  timezone VARCHAR(64) NOT NULL DEFAULT '',
  fire_at VARCHAR(64) NOT NULL DEFAULT '',
  time_of_day VARCHAR(16) NOT NULL DEFAULT '',
  weekday INT NOT NULL DEFAULT 0,
  status VARCHAR(32) NOT NULL,
  next_run_at VARCHAR(64) NOT NULL,
  running_run_id VARCHAR(191) NOT NULL DEFAULT '',
  claim_expires_at VARCHAR(64) NOT NULL DEFAULT '',
  last_error TEXT NOT NULL DEFAULT (''),
  max_retries INT NOT NULL DEFAULT 0,
  retry_count INT NOT NULL DEFAULT 0,
  revision INT NOT NULL DEFAULT 0
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE IF NOT EXISTS account_memory (
  id VARCHAR(191) PRIMARY KEY,
  owner_id VARCHAR(191) NOT NULL,
  ` + "`key`" + ` VARCHAR(191) NOT NULL DEFAULT '',
  text LONGTEXT NOT NULL,
  source VARCHAR(64) NOT NULL,
  created_at VARCHAR(64) NOT NULL,
  updated_at VARCHAR(64) NOT NULL,
  key_active VARCHAR(191) GENERATED ALWAYS AS (IF(` + "`key`" + ` = '', NULL, ` + "`key`" + `)) STORED,
  UNIQUE KEY account_memory_owner_key (owner_id, key_active)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE IF NOT EXISTS skill_usage (
  skill_id VARCHAR(191) PRIMARY KEY,
  activate_count BIGINT NOT NULL DEFAULT 0,
  last_activated_at VARCHAR(64),
  installed_at VARCHAR(64) NOT NULL
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;
`

// execMySQLSchema runs each statement separately: the MySQL driver does not
// allow multi-statement exec by default, and we do not want to enable it.
func execMySQLSchema(db *sql.DB, schema string) error {
	for _, stmt := range strings.Split(schema, ";") {
		var b strings.Builder
		for _, line := range strings.Split(stmt, "\n") {
			if strings.HasPrefix(strings.TrimSpace(line), "--") {
				continue
			}
			b.WriteString(line)
			b.WriteString("\n")
		}
		q := strings.TrimSpace(b.String())
		if q == "" {
			continue
		}
		if _, err := db.Exec(q); err != nil {
			return fmt.Errorf("mysql schema statement %q: %w", firstLine(q), err)
		}
	}
	return nil
}

var (
	mysqlConflictUpdate  = regexp.MustCompile(`(?is)ON\s+CONFLICT\s*\([^)]*\)\s+DO\s+UPDATE\s+SET`)
	mysqlConflictNothing = regexp.MustCompile(`(?is)ON\s+CONFLICT\s*\(([^)]*)\)\s+DO\s+NOTHING`)
	mysqlExcludedRef     = regexp.MustCompile(`(?i)\bexcluded\.([a-z0-9_]+)`)
)

// RewriteMySQLUpsert converts portable SQLite/Postgres upserts to MySQL's
// ON DUPLICATE KEY UPDATE form. Statements without ON CONFLICT pass through.
// Conversation and other SQL helpers that share ? placeholders must call this
// for DialectMySQL the same way SQLStore.q does.
func RewriteMySQLUpsert(query string) string {
	return mysqlRewriteUpsert(query)
}

func mysqlRewriteUpsert(query string) string {
	if !strings.Contains(strings.ToUpper(query), "ON CONFLICT") {
		return query
	}
	query = mysqlConflictUpdate.ReplaceAllString(query, "ON DUPLICATE KEY UPDATE")
	query = mysqlConflictNothing.ReplaceAllStringFunc(query, func(m string) string {
		sub := mysqlConflictNothing.FindStringSubmatch(m)
		col := strings.TrimSpace(strings.Split(sub[1], ",")[0])
		return "ON DUPLICATE KEY UPDATE " + col + " = " + col
	})
	return mysqlExcludedRef.ReplaceAllString(query, "VALUES($1)")
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	if len(s) > 120 {
		s = s[:120] + "…"
	}
	return s
}

func lockMySQLMigrations(cfg *mysql.Config) (func(), error) {
	lockDB, err := sql.Open("mysql", cfg.FormatDSN())
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	conn, err := lockDB.Conn(ctx)
	if err != nil {
		_ = lockDB.Close()
		return nil, err
	}
	var got sql.NullInt64
	if err := conn.QueryRowContext(ctx, `SELECT GET_LOCK(?, 60)`, mysqlMigrationLockName).Scan(&got); err != nil {
		_ = conn.Close()
		_ = lockDB.Close()
		return nil, fmt.Errorf("mysql migration lock: %w", err)
	}
	if !got.Valid || got.Int64 != 1 {
		_ = conn.Close()
		_ = lockDB.Close()
		return nil, fmt.Errorf("mysql migration lock: timeout waiting for %s", mysqlMigrationLockName)
	}
	return func() {
		_, _ = conn.ExecContext(context.Background(), `SELECT RELEASE_LOCK(?)`, mysqlMigrationLockName)
		_ = conn.Close()
		_ = lockDB.Close()
	}, nil
}

func init() {
	RegisterDriver("mysql", func(opts OpenOptions) (Store, error) {
		return OpenMySQL(opts.DSN)
	})
}

// OpenMySQL opens a MySQL 8.0.13+ backed store at dsn. The DSN needs a
// database name; parseTime and UTC are set automatically.
func OpenMySQL(dsn string) (*SQLStore, error) {
	if strings.TrimSpace(dsn) == "" {
		return nil, fmt.Errorf("mysql dsn is required")
	}
	cfg, err := mysql.ParseDSN(dsn)
	if err != nil {
		return nil, fmt.Errorf("mysql dsn: %w", err)
	}
	cfg.ParseTime = true
	if cfg.Loc == nil {
		cfg.Loc = time.UTC
	}
	db, err := sql.Open("mysql", cfg.FormatDSN())
	if err != nil {
		return nil, err
	}
	if err := db.Ping(); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("mysql ping: %w", err)
	}
	unlock, err := lockMySQLMigrations(cfg)
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	defer unlock()
	if err := execMySQLSchema(db, mysqlSchema); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("migrate mysql schema: %w", err)
	}
	s := &SQLStore{
		db:         db,
		dialect:    DialectMySQL,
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
