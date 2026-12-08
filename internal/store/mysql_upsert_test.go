package store

import "testing"

func TestMySQLRewriteUpsert(t *testing.T) {
	cases := []struct{ in, want string }{
		{
			`INSERT INTO settings (key, value_json) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value_json = excluded.value_json`,
			`INSERT INTO settings (key, value_json) VALUES (?, ?) ON DUPLICATE KEY UPDATE value_json = VALUES(value_json)`,
		},
		{
			`INSERT INTO webhook_inbound_jobs (id, dedupe_key) VALUES (?, ?) ON CONFLICT (dedupe_key) DO NOTHING`,
			`INSERT INTO webhook_inbound_jobs (id, dedupe_key) VALUES (?, ?) ON DUPLICATE KEY UPDATE dedupe_key = dedupe_key`,
		},
		{
			// conversation.EnsureDefaultWorkspace — must not reach MySQL as ON CONFLICT.
			`INSERT INTO chat_workspaces (id, name, created_at) VALUES (?, ?, ?)
		 ON CONFLICT(id) DO NOTHING`,
			`INSERT INTO chat_workspaces (id, name, created_at) VALUES (?, ?, ?)
		 ON DUPLICATE KEY UPDATE id = id`,
		},
		{
			`INSERT INTO connector_catalog_revisions (connector_id, revision, at) VALUES (?, ?, ?) ON CONFLICT(connector_id, revision) DO UPDATE SET at=excluded.at`,
			`INSERT INTO connector_catalog_revisions (connector_id, revision, at) VALUES (?, ?, ?) ON DUPLICATE KEY UPDATE at=VALUES(at)`,
		},
		{
			`SELECT 1 FROM runs WHERE id = ?`,
			`SELECT 1 FROM runs WHERE id = ?`,
		},
	}
	for _, c := range cases {
		if got := mysqlRewriteUpsert(c.in); got != c.want {
			t.Fatalf("mysqlRewriteUpsert(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}
