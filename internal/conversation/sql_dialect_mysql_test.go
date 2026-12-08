package conversation

import (
	"strings"
	"testing"

	"github.com/rebornace/baize/internal/store"
)

func TestMySQLQueryRewritesWorkspaceConflict(t *testing.T) {
	s := &SQLiteStore{dialect: store.DialectMySQL}
	in := `INSERT INTO chat_workspaces (id, name, created_at) VALUES (?, ?, ?)
		 ON CONFLICT(id) DO NOTHING`
	got := s.q(in)
	if strings.Contains(strings.ToUpper(got), "ON CONFLICT") {
		t.Fatalf("MySQL q left ON CONFLICT: %q", got)
	}
	if !strings.Contains(strings.ToUpper(got), "ON DUPLICATE KEY UPDATE") {
		t.Fatalf("MySQL q missing ON DUPLICATE KEY UPDATE: %q", got)
	}
}

func TestPostgresQueryStillRebinds(t *testing.T) {
	s := &SQLiteStore{dialect: store.DialectPostgres}
	got := s.q(`SELECT id FROM chat_workspaces WHERE id = ?`)
	if !strings.Contains(got, "$1") {
		t.Fatalf("postgres q should rebind ?: %q", got)
	}
}
