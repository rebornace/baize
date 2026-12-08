package identity_test

import (
	"os"
	"testing"

	"github.com/rebornace/baize/internal/identity"
	"github.com/rebornace/baize/internal/store"
)

func TestMySQLIdentityUpsert(t *testing.T) {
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
	if _, err := db.Exec(`DELETE FROM identities`); err != nil {
		t.Fatal(err)
	}
	s, err := identity.OpenSQL(db, store.DialectMySQL)
	if err != nil {
		t.Fatal(err)
	}
	first, err := s.Upsert("conv_mysql", identity.Identity{
		Scheme: "oauth", Subject: "u1", Source: identity.SourceManual, Label: "u1",
	})
	if err != nil {
		t.Fatal(err)
	}
	second, err := s.Upsert("conv_mysql", identity.Identity{
		Scheme: "oauth", Subject: "u1", Source: identity.SourceManual, Label: "u1b",
	})
	if err != nil {
		t.Fatal(err)
	}
	if first != second {
		t.Fatalf("same scheme+subject should reuse id: %q vs %q", first, second)
	}
	list := s.List("conv_mysql")
	if len(list) != 1 || list[0].Label != "u1b" {
		t.Fatalf("list=%+v", list)
	}
	if err := s.SetDefault("conv_mysql", first); err != nil {
		t.Fatal(err)
	}
	got, err := s.Get("conv_mysql", first)
	if err != nil || !got.IsDefault {
		t.Fatalf("get=%+v err=%v", got, err)
	}
}
