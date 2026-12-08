package conversation

import (
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/rebornace/baize/internal/dbutil"
	"github.com/rebornace/baize/internal/schedule"
	"github.com/rebornace/baize/internal/store"
)

func openSQLStore(db *sql.DB, dialect store.SQLDialect) (*SQLiteStore, error) {
	if db == nil {
		return nil, sql.ErrConnDone
	}
	switch dialect {
	case store.DialectSQLite, "":
		if _, err := db.Exec(sqliteMessagesSchema); err != nil {
			return nil, err
		}
		if err := migrateMessagesThinkingColumns(db, store.DialectSQLite); err != nil {
			return nil, err
		}
		if err := migrateMessagesPinnedSkillsColumn(db, store.DialectSQLite); err != nil {
			return nil, err
		}
		if err := migrateMessagesReplyToColumn(db, store.DialectSQLite); err != nil {
			return nil, err
		}
		if err := migrateConversationProjections(db); err != nil {
			return nil, err
		}
		if err := migrateConversationGoals(db); err != nil {
			return nil, err
		}
		if err := schedule.MigrateConversationSchedules(db); err != nil {
			return nil, err
		}
		if err := migrateChatWorkspaces(db, store.DialectSQLite); err != nil {
			return nil, err
		}
		if err := migrateConversationArchive(db, store.DialectSQLite); err != nil {
			return nil, err
		}
		if err := migrateConversationTags(db, store.DialectSQLite); err != nil {
			return nil, err
		}
		if err := ensureMessagesFTS(db); err != nil {
			return nil, err
		}
	case store.DialectPostgres:
		// messages table is created by store.OpenPostgres; ensure meta for shared DB.
		const pgMeta = `
CREATE TABLE IF NOT EXISTS conversation_meta (
  id TEXT PRIMARY KEY,
  owner_id TEXT NOT NULL,
  source TEXT NOT NULL,
  title TEXT,
  channel_peer TEXT,
  updated_at TEXT NOT NULL,
  archived_at TEXT,
  tags_json TEXT NOT NULL DEFAULT '[]'
);`
		if _, err := db.Exec(pgMeta); err != nil {
			return nil, err
		}
		const pgSummaries = `
CREATE TABLE IF NOT EXISTS conversation_summaries (
  conversation_id TEXT PRIMARY KEY,
  summary TEXT NOT NULL,
  covers_through_message_id TEXT NOT NULL,
  covers_through_order INTEGER NOT NULL,
  updated_at TEXT NOT NULL
);`
		if _, err := db.Exec(pgSummaries); err != nil {
			return nil, err
		}
		if err := migrateMessagesThinkingColumns(db, store.DialectPostgres); err != nil {
			return nil, err
		}
		if err := migrateMessagesPinnedSkillsColumn(db, store.DialectPostgres); err != nil {
			return nil, err
		}
		if err := migrateMessagesReplyToColumn(db, store.DialectPostgres); err != nil {
			return nil, err
		}
		if err := migrateConversationProjections(db); err != nil {
			return nil, err
		}
		if err := migrateConversationGoals(db); err != nil {
			return nil, err
		}
		if err := schedule.MigrateConversationSchedules(db); err != nil {
			return nil, err
		}
		if err := migrateChatWorkspaces(db, store.DialectPostgres); err != nil {
			return nil, err
		}
		if err := migrateConversationArchive(db, store.DialectPostgres); err != nil {
			return nil, err
		}
		if err := migrateConversationTags(db, store.DialectPostgres); err != nil {
			return nil, err
		}
	case store.DialectMySQL:
		// Tables come from store.OpenMySQL; seed the default workspace row.
		now := time.Now().UTC().Format(time.RFC3339Nano)
		if _, err := db.Exec(`INSERT IGNORE INTO chat_workspaces (id, name, created_at) VALUES (?, ?, ?)`,
			DefaultWorkspaceID, DefaultWorkspaceName, now); err != nil {
			return nil, fmt.Errorf("default workspace: %w", err)
		}
	}
	return &SQLiteStore{db: db, dialect: dialect}, nil
}

// migrateMessagesThinkingColumns adds thinking / thinking_redacted for DBs created
// before those columns existed. SQLite lacks IF NOT EXISTS on ADD COLUMN.
func migrateMessagesThinkingColumns(db *sql.DB, dialect store.SQLDialect) error {
	if dialect == store.DialectPostgres {
		if _, err := db.Exec(`ALTER TABLE messages ADD COLUMN IF NOT EXISTS thinking TEXT`); err != nil {
			return fmt.Errorf("migrate messages thinking: %w", err)
		}
		if _, err := db.Exec(`ALTER TABLE messages ADD COLUMN IF NOT EXISTS thinking_redacted BOOLEAN NOT NULL DEFAULT false`); err != nil {
			return fmt.Errorf("migrate messages thinking_redacted: %w", err)
		}
		return nil
	}
	for _, q := range []string{
		`ALTER TABLE messages ADD COLUMN thinking TEXT`,
		`ALTER TABLE messages ADD COLUMN thinking_redacted INTEGER NOT NULL DEFAULT 0`,
	} {
		if _, err := db.Exec(q); err != nil && !isDuplicateColumnErr(err) {
			return err
		}
	}
	return nil
}

// migrateMessagesPinnedSkillsColumn stores the per-turn skill pin list on user
// messages so Chat history can show the same tags after reload.
func migrateMessagesPinnedSkillsColumn(db *sql.DB, dialect store.SQLDialect) error {
	if dialect == store.DialectPostgres {
		if _, err := db.Exec(`ALTER TABLE messages ADD COLUMN IF NOT EXISTS pinned_skills TEXT NOT NULL DEFAULT '[]'`); err != nil {
			return fmt.Errorf("migrate messages pinned_skills: %w", err)
		}
		return nil
	}
	if _, err := db.Exec(`ALTER TABLE messages ADD COLUMN pinned_skills TEXT NOT NULL DEFAULT '[]'`); err != nil && !isDuplicateColumnErr(err) {
		return err
	}
	return nil
}

// migrateMessagesReplyToColumn adds the message quote reference.
func migrateMessagesReplyToColumn(db *sql.DB, dialect store.SQLDialect) error {
	if dialect == store.DialectPostgres {
		if _, err := db.Exec(`ALTER TABLE messages ADD COLUMN IF NOT EXISTS reply_to_id TEXT`); err != nil {
			return fmt.Errorf("migrate messages reply_to_id: %w", err)
		}
		return nil
	}
	if _, err := db.Exec(`ALTER TABLE messages ADD COLUMN reply_to_id TEXT`); err != nil && !isDuplicateColumnErr(err) {
		return err
	}
	return nil
}

func migrateConversationProjections(db *sql.DB) error {
	_, err := db.Exec(`
CREATE TABLE IF NOT EXISTS conversation_projections (
  conversation_id TEXT PRIMARY KEY,
  pins TEXT NOT NULL DEFAULT '[]',
  summary TEXT NOT NULL DEFAULT '',
  dropped TEXT NOT NULL DEFAULT '[]',
  revision INTEGER NOT NULL DEFAULT 0,
  updated_at TEXT NOT NULL
);`)
	return err
}

func migrateConversationGoals(db *sql.DB) error {
	_, err := db.Exec(`
CREATE TABLE IF NOT EXISTS conversation_goals (
  conversation_id TEXT PRIMARY KEY,
  frames TEXT NOT NULL DEFAULT '[]',
  revision INTEGER NOT NULL DEFAULT 0,
  updated_at TEXT NOT NULL
);`)
	return err
}

func migrateChatWorkspaces(db *sql.DB, dialect store.SQLDialect) error {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if dialect == store.DialectPostgres {
		if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS chat_workspaces (
  id TEXT PRIMARY KEY,
  name TEXT NOT NULL,
  created_at TEXT NOT NULL
)`); err != nil {
			return fmt.Errorf("chat_workspaces: %w", err)
		}
		if _, err := db.Exec(`INSERT INTO chat_workspaces (id, name, created_at) VALUES ($1, $2, $3)
			ON CONFLICT (id) DO NOTHING`, DefaultWorkspaceID, DefaultWorkspaceName, now); err != nil {
			return fmt.Errorf("default workspace: %w", err)
		}
		if _, err := db.Exec(`ALTER TABLE conversation_meta ADD COLUMN IF NOT EXISTS workspace_id TEXT NOT NULL DEFAULT ''`); err != nil {
			return fmt.Errorf("meta workspace_id: %w", err)
		}
		if _, err := db.Exec(`UPDATE conversation_meta SET workspace_id = $1 WHERE (source = 'ui' OR source = '') AND (workspace_id = '' OR workspace_id IS NULL)`, DefaultWorkspaceID); err != nil {
			return fmt.Errorf("backfill ui workspace_id: %w", err)
		}
		return nil
	}
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS chat_workspaces (
  id TEXT PRIMARY KEY,
  name TEXT NOT NULL,
  created_at TEXT NOT NULL
)`); err != nil {
		return fmt.Errorf("chat_workspaces: %w", err)
	}
	if _, err := db.Exec(`INSERT OR IGNORE INTO chat_workspaces (id, name, created_at) VALUES (?, ?, ?)`,
		DefaultWorkspaceID, DefaultWorkspaceName, now); err != nil {
		return err
	}
	if _, err := db.Exec(`ALTER TABLE conversation_meta ADD COLUMN workspace_id TEXT NOT NULL DEFAULT ''`); err != nil && !isDuplicateColumnErr(err) {
		return err
	}
	if _, err := db.Exec(`UPDATE conversation_meta SET workspace_id = ? WHERE (source = 'ui' OR source = '') AND workspace_id = ''`, DefaultWorkspaceID); err != nil {
		return err
	}
	return nil
}

// migrateConversationArchive adds the archived_at marker used by soft-delete
// archive. Fresh schemas already include it; old databases get the column here.
func migrateConversationArchive(db *sql.DB, dialect store.SQLDialect) error {
	if dialect == store.DialectPostgres {
		if _, err := db.Exec(`ALTER TABLE conversation_meta ADD COLUMN IF NOT EXISTS archived_at TEXT`); err != nil {
			return fmt.Errorf("meta archived_at: %w", err)
		}
		return nil
	}
	if _, err := db.Exec(`ALTER TABLE conversation_meta ADD COLUMN archived_at TEXT`); err != nil && !isDuplicateColumnErr(err) {
		return fmt.Errorf("meta archived_at: %w", err)
	}
	return nil
}

// migrateConversationTags adds the JSON tag array used by conversation labels.
func migrateConversationTags(db *sql.DB, dialect store.SQLDialect) error {
	if dialect == store.DialectPostgres {
		if _, err := db.Exec(`ALTER TABLE conversation_meta ADD COLUMN IF NOT EXISTS tags_json TEXT NOT NULL DEFAULT '[]'`); err != nil {
			return fmt.Errorf("meta tags_json: %w", err)
		}
		return nil
	}
	if _, err := db.Exec(`ALTER TABLE conversation_meta ADD COLUMN tags_json TEXT NOT NULL DEFAULT '[]'`); err != nil && !isDuplicateColumnErr(err) {
		return fmt.Errorf("meta tags_json: %w", err)
	}
	return nil
}

func isDuplicateColumnErr(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "duplicate column") || strings.Contains(msg, "already exists")
}

func (s *SQLiteStore) q(query string) string {
	if s.dialect == store.DialectPostgres {
		return dbutil.RebindPostgres(query)
	}
	if s.dialect == store.DialectMySQL {
		return store.RewriteMySQLUpsert(query)
	}
	return query
}

func (s *SQLiteStore) exec(query string, args ...any) (sql.Result, error) {
	return s.db.Exec(s.q(query), args...)
}

func (s *SQLiteStore) query(query string, args ...any) (*sql.Rows, error) {
	return s.db.Query(s.q(query), args...)
}

func (s *SQLiteStore) queryRow(query string, args ...any) *sql.Row {
	return s.db.QueryRow(s.q(query), args...)
}

// ensureMessagesFTS creates the FTS5 virtual table + triggers when missing
// (schema string already includes them for fresh DBs) and backfills when the
// FTS index is empty but messages already exist.
func ensureMessagesFTS(db *sql.DB) error {
	const ddl = `
CREATE VIRTUAL TABLE IF NOT EXISTS messages_fts USING fts5(
  content, content='messages', content_rowid='rowid'
);
CREATE TRIGGER IF NOT EXISTS messages_ai AFTER INSERT ON messages BEGIN
  INSERT INTO messages_fts(rowid, content) VALUES (new.rowid, new.content);
END;
CREATE TRIGGER IF NOT EXISTS messages_ad AFTER DELETE ON messages BEGIN
  INSERT INTO messages_fts(messages_fts, rowid, content) VALUES ('delete', old.rowid, old.content);
END;
CREATE TRIGGER IF NOT EXISTS messages_au AFTER UPDATE ON messages BEGIN
  INSERT INTO messages_fts(messages_fts, rowid, content) VALUES ('delete', old.rowid, old.content);
  INSERT INTO messages_fts(rowid, content) VALUES (new.rowid, new.content);
END;`
	if _, err := db.Exec(ddl); err != nil {
		return fmt.Errorf("migrate messages_fts: %w", err)
	}
	var msgCount, ftsCount int
	if err := db.QueryRow(`SELECT COUNT(*) FROM messages`).Scan(&msgCount); err != nil {
		return err
	}
	if err := db.QueryRow(`SELECT COUNT(*) FROM messages_fts`).Scan(&ftsCount); err != nil {
		return err
	}
	if msgCount > 0 && ftsCount == 0 {
		if _, err := db.Exec(`INSERT INTO messages_fts(rowid, content) SELECT rowid, content FROM messages`); err != nil {
			return fmt.Errorf("backfill messages_fts: %w", err)
		}
	}
	return nil
}

// OpenSQL opens a message store on db for the given SQL dialect.
func OpenSQL(db *sql.DB, dialect store.SQLDialect) (*SQLiteStore, error) {
	if db == nil {
		return nil, fmt.Errorf("db is nil")
	}
	s, err := openSQLStore(db, dialect)
	if err != nil {
		return nil, fmt.Errorf("migrate messages schema: %w", err)
	}
	return s, nil
}
