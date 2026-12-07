package memory_test

import (
	"os"
	"testing"

	"github.com/rebornace/baize/internal/memory"
	"github.com/rebornace/baize/internal/store"
)

func openMySQLMemory(t *testing.T) memory.Store {
	t.Helper()
	dsn := os.Getenv("BAIZE_TEST_MYSQL_DSN")
	if dsn == "" {
		t.Skip("BAIZE_TEST_MYSQL_DSN not set")
	}
	main, err := store.OpenMySQL(dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = main.Close() })
	db := main.DB()
	if _, err := db.Exec(`DELETE FROM account_memory`); err != nil {
		t.Fatal(err)
	}
	s, err := memory.Open("mysql", db)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestMySQLMemoryUpsertSearchDelete(t *testing.T) {
	s := openMySQLMemory(t)
	first, err := s.Upsert(memory.Entry{OwnerID: "alice", Key: "pref", Text: "喜欢绿茶", Source: memory.SourceExplicit})
	if err != nil {
		t.Fatal(err)
	}
	second, err := s.Upsert(memory.Entry{OwnerID: "alice", Key: "pref", Text: "喜欢红茶", Source: memory.SourceExplicit})
	if err != nil {
		t.Fatal(err)
	}
	if second.ID != first.ID {
		t.Fatalf("same owner+key should reuse id: %q vs %q", first.ID, second.ID)
	}
	got, ok, err := s.GetByOwnerKey("alice", "pref")
	if err != nil || !ok || got.Text != "喜欢红茶" {
		t.Fatalf("get by owner key: %+v ok=%v err=%v", got, ok, err)
	}
	hits, err := s.Search("alice", "红茶", 8)
	if err != nil || len(hits) != 1 {
		t.Fatalf("search: %+v err=%v", hits, err)
	}
	list, err := s.List("alice", 10, 0)
	if err != nil || len(list) != 1 {
		t.Fatalf("list: %+v err=%v", list, err)
	}
	if n, err := s.Forget("alice", "pref", ""); err != nil || n != 1 {
		t.Fatalf("forget: n=%d err=%v", n, err)
	}
}
