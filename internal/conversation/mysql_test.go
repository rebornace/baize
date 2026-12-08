package conversation_test

import (
	"os"
	"testing"

	"github.com/rebornace/baize/internal/conversation"
	"github.com/rebornace/baize/internal/store"
)

func openMySQLConversation(t *testing.T) *conversation.SQLiteStore {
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
	if _, err := db.Exec(`DELETE FROM messages`); err != nil {
		t.Fatal(err)
	}
	s, err := conversation.OpenSQL(db, store.DialectMySQL)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestMySQLSearchAndSearchAll(t *testing.T) {
	s := openMySQLConversation(t)
	if _, err := s.Append("c1", conversation.Message{Role: conversation.RoleUser, Content: "Hello Ticket"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Append("c2", conversation.Message{Role: conversation.RoleUser, Content: "ticket again"}); err != nil {
		t.Fatal(err)
	}

	all, err := s.SearchAll("TICKET", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 2 {
		t.Fatalf("search all (case-insensitive): %+v", all)
	}

	one, err := s.Search("c1", "ticket", 8)
	if err != nil || len(one) != 1 || one[0].ConversationID != "c1" {
		t.Fatalf("search: %+v err=%v", one, err)
	}

	filtered, err := s.SearchAllFiltered(conversation.SearchFilter{Query: "ticket", ConversationID: "c2"})
	if err != nil || len(filtered) != 1 || filtered[0].ConversationID != "c2" {
		t.Fatalf("search filtered: %+v err=%v", filtered, err)
	}
}
