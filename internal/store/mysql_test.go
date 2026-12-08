package store_test

import (
	"os"
	"testing"
	"time"

	"github.com/rebornace/baize/internal/store"
)

func openMySQLTestStore(t *testing.T) *store.SQLStore {
	t.Helper()
	dsn := os.Getenv("BAIZE_TEST_MYSQL_DSN")
	if dsn == "" {
		t.Skip("BAIZE_TEST_MYSQL_DSN not set")
	}
	st, err := store.OpenMySQL(dsn)
	if err != nil {
		t.Fatalf("open mysql: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func TestMySQLSmoke(t *testing.T) {
	st := openMySQLTestStore(t)
	now := time.Now().UTC()
	suffix := now.Format("150405.000000000")

	// Settings (KEY is a reserved word in MySQL).
	if err := st.UpsertSetting("smoke:"+suffix, []byte(`{"a":1}`)); err != nil {
		t.Fatalf("upsert setting: %v", err)
	}
	if err := st.UpsertSetting("smoke:"+suffix, []byte(`{"a":2}`)); err != nil {
		t.Fatalf("upsert setting again: %v", err)
	}
	raw, ok, err := st.GetSetting("smoke:" + suffix)
	if err != nil || !ok || string(raw) != `{"a":2}` {
		t.Fatalf("get setting: %q ok=%v err=%v", raw, ok, err)
	}
	list, err := st.ListSettingsByPrefix("smoke:" + suffix[:5])
	if err != nil || len(list) == 0 {
		t.Fatalf("list settings: %v %v", list, err)
	}

	// Runs + events.
	run, err := st.CreateRun(store.CreateRunInput{AgentID: "a", Input: "hi " + suffix})
	if err != nil {
		t.Fatalf("create run: %v", err)
	}
	if err := st.AppendEvent(run.ID, store.Event{Type: "run.started", Timestamp: now}); err != nil {
		t.Fatalf("append event: %v", err)
	}
	events, err := st.ListEvents(run.ID)
	if err != nil || len(events) != 1 {
		t.Fatalf("list events: %v %v", events, err)
	}

	// Model profiles (bool columns).
	mp, err := st.UpsertModelProfile(store.ModelProfile{
		Name: "model-" + suffix, Provider: "openai",
		BaseURL: "https://example.com", Model: "m", DisableThinking: true,
		SupportsVision: true, SupportsPDF: false,
	})
	if err != nil {
		t.Fatalf("upsert model profile: %v", err)
	}
	gotMP, err := st.GetModelProfile(mp.ID)
	if err != nil {
		t.Fatalf("get model profile: %v", err)
	}
	if !gotMP.DisableThinking || !gotMP.SupportsVision || gotMP.SupportsPDF {
		t.Fatalf("model profile bools: %+v", gotMP)
	}

	// Channel pending upsert.
	conv := "conv_" + suffix
	if err := st.UpsertChannelPending(store.ChannelPending{
		ConversationID: conv, BatchID: "b1", Text: "hello", UpdatedAt: now,
	}); err != nil {
		t.Fatalf("upsert pending: %v", err)
	}
	if err := st.UpsertChannelPending(store.ChannelPending{
		ConversationID: conv, BatchID: "b1", Text: "hello2", UpdatedAt: now,
	}); err != nil {
		t.Fatalf("upsert pending again: %v", err)
	}
	pending, err := st.ListChannelPending("")
	if err != nil {
		t.Fatalf("list pending: %v", err)
	}
	found := false
	for _, p := range pending {
		if p.ConversationID == conv && p.BatchID == "b1" {
			found = p.Text == "hello2"
		}
	}
	if !found {
		t.Fatalf("pending upsert missing or stale: %+v", pending)
	}

	// Attachments upsert.
	for _, name := range []string{"a.txt", "b.txt"} {
		if err := st.AddConversationAttachment(store.ConversationAttachment{
			ConversationID: conv, Object: "obj/file.txt", Filename: name,
			MediaType: "text/plain", SizeBytes: 3, CreatedAt: now,
		}); err != nil {
			t.Fatalf("add attachment: %v", err)
		}
	}
	att, ok, err := st.GetConversationAttachment(conv, "obj/file.txt")
	if err != nil || !ok || att.Filename != "b.txt" {
		t.Fatalf("attachment upsert: %+v ok=%v err=%v", att, ok, err)
	}

	// Run cost upsert.
	if err := st.PutRunCost(store.RunCost{RunID: run.ID, Day: "2026-11-27", CostUSD: 0.1, Priced: true}); err != nil {
		t.Fatalf("put run cost: %v", err)
	}
	if err := st.PutRunCost(store.RunCost{RunID: run.ID, Day: "2026-11-27", CostUSD: 0.2, Priced: true}); err != nil {
		t.Fatalf("put run cost again: %v", err)
	}
	cost, ok, err := st.GetRunCost(run.ID)
	if err != nil || !ok || cost.CostUSD != 0.2 {
		t.Fatalf("run cost upsert: %+v ok=%v err=%v", cost, ok, err)
	}

	// Webhook inbound dedupe + claim.
	job := store.WebhookInboundJob{
		ID: "job_" + suffix, DedupeKey: "dedupe-" + suffix, Channel: "webhook",
		Body: []byte(`{}`), Status: store.WebhookInboundPending,
		NextAttemptAt: now.Add(-time.Minute),
	}
	inserted, _, err := st.PutWebhookInboundJobIfAbsent(job)
	if err != nil || !inserted {
		t.Fatalf("put inbound: inserted=%v err=%v", inserted, err)
	}
	inserted, existing, err := st.PutWebhookInboundJobIfAbsent(job)
	if err != nil || inserted || existing != job.ID {
		t.Fatalf("put inbound dup: inserted=%v existing=%q err=%v", inserted, existing, err)
	}
	claimed, ok, err := st.ClaimWebhookInboundJob(now, "worker-1", time.Minute)
	if err != nil || !ok || claimed.ClaimedBy != "worker-1" || claimed.ClaimExpiresAt.Before(now) {
		t.Fatalf("claim inbound: now=%s got=%+v ok=%v err=%v", now.Format(time.RFC3339Nano), claimed, ok, err)
	}

	// Connectors (upsert with excluded.*).
	st.UpsertConnector(store.Connector{ID: "conn_" + suffix, Type: "http", BaseURL: "https://example.com"})
	st.UpsertConnector(store.Connector{ID: "conn_" + suffix, Type: "http", BaseURL: "https://example.com/v2"})
	conn, err := st.GetConnector("conn_" + suffix)
	if err != nil || conn.BaseURL != "https://example.com/v2" {
		t.Fatalf("connector upsert: %+v err=%v", conn, err)
	}

	// Catalog revisions (composite primary key upsert).
	rev := store.ConnectorCatalogRevision{ConnectorID: conn.ID, Revision: 1, At: now, DiffJSON: []byte(`{"added":[]}`)}
	if err := st.PutCatalogRevision(rev); err != nil {
		t.Fatalf("put catalog revision: %v", err)
	}
	rev.DiffJSON = []byte(`{"added":["x"]}`)
	if err := st.PutCatalogRevision(rev); err != nil {
		t.Fatalf("put catalog revision again: %v", err)
	}
	revs, err := st.ListCatalogRevisions(conn.ID, 10)
	if err != nil || len(revs) != 1 || string(revs[0].DiffJSON) != `{"added":["x"]}` {
		t.Fatalf("catalog revisions: %+v err=%v", revs, err)
	}

	// Cost day upsert.
	if err := st.PutCostDay(store.CostDay{Day: "2026-11-27", CostUSD: 1, Runs: 1}); err != nil {
		t.Fatalf("put cost day: %v", err)
	}
	if err := st.PutCostDay(store.CostDay{Day: "2026-11-27", CostUSD: 2, Runs: 2}); err != nil {
		t.Fatalf("put cost day again: %v", err)
	}
	days, err := st.ListCostDays("2026-11-27", "2026-11-27")
	if err != nil || len(days) != 1 || days[0].CostUSD != 2 {
		t.Fatalf("cost days: %+v err=%v", days, err)
	}

	// MCP export identity upsert.
	mcpID := store.MCPExportIdentity{ID: "mid_" + suffix, Name: "n1"}
	if err := st.UpsertMCPExportIdentity(mcpID); err != nil {
		t.Fatalf("upsert mcp identity: %v", err)
	}
	mcpID.Name = "n2"
	if err := st.UpsertMCPExportIdentity(mcpID); err != nil {
		t.Fatalf("upsert mcp identity again: %v", err)
	}
	gotMCP, err := st.GetMCPExportIdentity(mcpID.ID)
	if err != nil || gotMCP.Name != "n2" {
		t.Fatalf("mcp identity upsert: %+v err=%v", gotMCP, err)
	}

	// Eval case upsert.
	ec := store.EvalCase{
		ID: "ec_" + suffix, Status: "confirmed", EventsJSON: []byte(`[]`),
		Input: "first", CreatedAt: now, UpdatedAt: now,
	}
	if err := st.UpsertEvalCase(ec); err != nil {
		t.Fatalf("upsert eval case: %v", err)
	}
	ec.Input = "second"
	if err := st.UpsertEvalCase(ec); err != nil {
		t.Fatalf("upsert eval case again: %v", err)
	}
	gotEC, err := st.GetEvalCase(ec.ID)
	if err != nil || gotEC.Input != "second" {
		t.Fatalf("eval case upsert: %+v err=%v", gotEC, err)
	}
}
