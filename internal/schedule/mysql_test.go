package schedule_test

import (
	"os"
	"testing"
	"time"

	_ "github.com/go-sql-driver/mysql"

	"github.com/rebornace/baize/internal/schedule"
	"github.com/rebornace/baize/internal/store"
)

func openMySQLSchedule(t *testing.T) schedule.Store {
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
	if _, err := db.Exec(`DELETE FROM conversation_schedules`); err != nil {
		t.Fatal(err)
	}
	s, err := schedule.OpenMySQL(db)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestMySQLClaimDue(t *testing.T) {
	s := openMySQLSchedule(t)
	now := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	it, err := s.Insert(schedule.Item{
		OwnerID: "mysql-owner", ConversationID: "c1", Instruction: "run",
		Kind: "once", Status: schedule.StatusActive, NextRunAt: now.Add(-time.Minute),
	})
	if err != nil {
		t.Fatal(err)
	}
	claimed, ok, err := s.ClaimDue(now)
	if err != nil || !ok {
		t.Fatalf("claim: %+v ok=%v err=%v", claimed, ok, err)
	}
	if claimed.ID != it.ID || claimed.RunningRunID != schedule.ClaimPending {
		t.Fatalf("claimed=%+v", claimed)
	}
	if claimed.ClaimExpiresAt.Before(now) {
		t.Fatalf("claim expiry not set: %+v", claimed)
	}
	if _, ok, err := s.ClaimDue(now); err != nil || ok {
		t.Fatalf("second claim: ok=%v err=%v", ok, err)
	}
}
