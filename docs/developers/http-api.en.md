[中文](./http-api.md) | **English**

# Control-plane HTTP overview

Baize Runtime exposes a REST-style control plane under **`/v0`** (plus `GET /healthz`, **`GET /metrics`** (Prometheus text; Admin Bearer required), and optional static `/ui/`).

The **authoritative route table** is the `HandleFunc` / `Handle` registration in `internal/api/server.go`; channel inbound routes are registered dynamically by bootstrap / channel. There is **no** standalone OpenAPI file for the whole control plane.

## Auth

Optional control-plane tokens (YAML `control_plane.operator_token` / `admin_token`, or named `operators[]`):

- When the gate is on, it blocks Runtime `/v0` (empty gate = open for local development).
- **Viewer:** read-only across all conversations, messages, runs, cost reports and audit; cannot send messages or change settings.
- **Operator:** runs, human approval, conversation identity, etc.
- **Admin:** agents, connectors, tools, channels, and most settings writes; catalog writes (e.g. `PATCH /v0/tools/{name}`) need admin or `403`.
- With named operators, `/ui` conversations are isolated by `owner_id` (admin / viewer see all).

This is not downstream business IAM or multi-tenant SSO.

## Main resource groups

| Group | Example paths | Notes |
|-------|---------------|--------|
| Agents | `PUT/GET /v0/agents/{id}` | Agent definitions |
| Connectors | `PUT/GET/DELETE /v0/connectors/{id}`, `GET /v0/connectors`, `GET /v0/connectors/{id}/catalog-revisions` | OpenAPI / HTTP plugins / MCP, etc.; `PUT` may include `catalog_diff` / `catalog_revision`; non-empty diff with `events.webhook` also triggers async `type=catalog.diff`; revision history available. Optional body `tls`: `{cert_file,key_file,ca_file}` (local paths; `cert_file`/`key_file` must be a pair or `400`); omit `tls` to keep existing; `GET`/`LIST` echo stored paths and **never** return PEM bodies. Outbound mTLS: OpenAPI / HTTP plugins / MCP HTTP (stdio N/A). **Settings UI**: connector editor “Outbound TLS / mTLS” |
| Connector tools | `POST /v0/connectors/{id}/tools`, `DELETE .../tools/{name}` | Add / remove `extra` REST tools |
| Hosted login (connector) | `POST /v0/connectors/{id}/hosted-login/candidates`, `.../suggest`, `.../draft`, `.../test-session` | Rule candidates / AI hints / draft / test hosted session (admin; Settings → External login) |
| MCP OAuth | `POST .../mcp/oauth/start`, etc. | MCP connector OAuth |
| Tools | `GET /v0/tools`, `PATCH /v0/tools/{name}` | Tool catalog (incl. disabled rows) |
| Skills | `GET/POST /v0/skills`, `GET/DELETE /v0/skills/{id}`, `GET/PUT/DELETE /v0/skills/{id}/workflow`, `PUT .../workflow/raw`, `POST .../workflow/preview`, `POST .../workflow/clone` | Skill packs; user workflows editable, raw YAML, preview, per-step retry, timeout and continue-on-error, plus a whole-workflow active-time budget; built-in can be copied to a user override; saving validates tools and template references |
| Runs | `POST /v0/runs`, `GET /v0/runs/{id}`, `.../events`, `.../stream` (SSE), `.../resume`, `.../cancel`, `.../binding`, `.../plugin-callbacks` | Execution and trail; `POST` accepts `skills` / `input_args` (structured workflow input, ≤64 keys / 64 KiB) and `reply_to_id` (quote a message in the same conversation); `GET .../binding` is the turn dependency closure (Chat “View run binding”) |
| HITL approval link (public) | `GET/POST /v0/hitl/approvals/{token}` | Channel approval link; GET is read-only, POST approves/rejects, both use a short-lived HMAC token (`RoleNone`) and still go through `ContinueFromHITL` |
| Pending approvals | `GET /v0/hitl/pending`, `GET /v0/hitl/pending/stream` (SSE) | Cross-conversation `waiting_human` snapshot/push (event-bus nudge on HITL set/clear; 30s fallback re-read, conversation ACL filtered); the UI falls back to 15s polling when SSE disconnects; max 100 streams per process, 429 over limit, 5s write timeout for slow clients |
| Inbox | `POST /v0/inbox/{channel_id}` | Signed webhook inbox ingress |
| Channels inbound | `POST /v0/channels/{name}/inbound` | Declarative channel inbound (current example: WeChat adapter; channel types are extensible) |
| Conversations | list / delete, messages, identities, fork, rollback, etc.; `PUT .../{id}/pin`, `PUT .../{id}/archived`, `PUT .../{id}/read`, `PUT .../{id}/tags`, `POST .../read-all`, `POST .../batch/archived`; `POST /v0/conversations/{id}/hosted-login` | Conversations and identity; list accepts `?workspace_id=`, `?archived=only\|all` and `?tag=`; batch endpoints cap at 200 ids; `read` / `read-all` record the caller's last-read time; issue a conversation-scoped hosted login URL |
| Message search | `GET /v0/conversations/search?q=&limit=&role=&days=&conversation_id=` | Cross-conversation message search; optional `role` / `days` / `conversation_id`; ACL-filtered, returns title, snippet and role |
| Conversation export | `GET /v0/conversations/{id}/export?format=markdown\|json\|html&include_thinking=1` | Three formats (ACL); thinking is opt-in; attachments list filenames only, no internal media links |
| Cost & alerts | `GET /v0/settings/cost-summary\|cost-breakdown\|cost-series\|cost-export\|budget-alerts\|cost-anomalies\|alert-channels`; `PUT /v0/settings/cost-budget`, `/v0/settings/budget-alert-silence`, `/v0/settings/alert-channels`; `POST /v0/settings/alert-channels/test` | Cost summary, breakdown, trend and export; budget alerts, in-app history, cost anomalies, temporary silence and alert channels (Admin) |
| Channel inbound jobs | `GET /v0/settings/channels/inbound-jobs`, `POST .../{id}/retry` | Inspect/retry failed webhook inbound jobs (admin; message body omitted) |
| Workspaces | `GET/POST /v0/workspaces` | Web workspaces; logins shared within a workspace (Settings → Accounts) |
| Artifacts / media | `GET /v0/artifacts/{id}`, `GET /v0/channels/media/...` | Artifacts and channel media |
| Settings | `/v0/settings/*` | webhook, inbox, store, channels, runtime, credentials, models, memory, **mcp-export** (Expose capabilities), tool-retrieval, workspace-retention, retention/preview, retention/run, retention-interval, archive-retention, audit-retention, alert-channels, smtp, operator-limits, backups… |
| MCP export admin | `/v0/settings/mcp-export`, `.../identities`, `.../keys`, `.../invocations` | Export toggle, identities, Keys, invocation audit (contract fingerprints); Settings → Expose capabilities “Invocation audit” list |
| MCP export | `HANDLE /v0/mcp/export` (and trailing slash) | MCP server exporting a read-only tool-catalog subset to Agent clients such as Cursor |
| Hosted auth (public) | `GET/POST /v0/auth/hosted/{id}`, `POST .../method`, `GET .../oauth/callback` | Hosted login page / submit / switch method / OAuth callback (no `/ui` dependency) |
| Meta | `GET /v0/me`, `GET /v0/ui-config` | Current identity and UI config |
| Audit | `GET /v0/audit/events?limit=&action=&operator_id=&q=&from=&to=`; `GET /v0/audit/export` | Admin operation audit; keyword/operator/time filters; CSV export (up to 5000 rows), never request bodies |
| Health | `GET /healthz`, `GET /readyz` | `/healthz` means the process is alive; `/readyz` returns 503 when the store is unavailable so load balancers can drain the instance |
| Observability | `GET /metrics`, `GET /v0/settings/logs`; `GET/PATCH /v0/settings/runtime` `log_format` / `otel_*` | Prometheus text (Admin); recent process log ring buffer (Admin; `?limit=` default 200, max 1000). Settings → **Runtime metrics** shows both; OTel / `log_format` are hot-reloadable under Runtime → Observability (KV override, no YAML rewrite); metrics/log ring are not durable across restarts |

Minimal `Run` state machine: `queued` → `running` → (optional `waiting_human` ↔ `running`) → `succeeded` | `failed` | `cancelled`.

A conversation allows one active Run at a time (`queued` / `running` / `waiting_human`). While busy, `POST /v0/runs` returns `409 conversation_busy`; `POST /v0/inbox/{channel_id}` returns 409 with `Retry-After`, and the same `idempotency_key` may be retried once the conversation is idle. The guard is process-local; see “Known limits” in Architecture for multi-replica behavior.

Inbox-created conversations belong to the machine identity `local-dev` and are isolated from UI conversations; passing a `conversation_id` that points at a human conversation is still refused.

The memory list `GET /v0/settings/memory` accepts `limit` / `offset` / `q` (case-insensitive key or text substring) / `source` (`explicit` / `auto` / `all`); filtering runs within the owner scope and paginates after ordering.

## Matching & decisions (tool prefilter + decision model)

Settings → Matching & decisions covers both enhanced matching and the decision model. These endpoints require **admin** (reads also need an authenticated role when the gate is on).

### Tool matching (enhanced / standard)

| Path | Role |
|------|------|
| `GET /v0/settings/tool-retrieval` | Mode / phase, whether Ollama is installed/running, whether the embed model is present, paths, download progress |
| `POST /v0/settings/tool-retrieval/enable` | Empty body or `{"provider":"local"}`: async local Ollama install + pull embed model; `{"provider":"api","base_url","model","api_key?"}`: cloud / self-hosted embeddings |
| `POST /v0/settings/tool-retrieval/disable` | Back to standard matching (does not delete local files) |
| `POST /v0/settings/tool-retrieval/cleanup` | Disable enhanced matching, remove embed model and installer cache; optional body `{"remove_ollama":true}` also uninstalls Ollama |
| `PUT /v0/settings/tool-retrieval/paths` | Body `{"models_dir":"..."}` sets a custom models dir (empty string clears); may restart local Ollama with `OLLAMA_MODELS` |

If the manager is not wired, `GET` still returns a standard-matching snapshot; writes may return `503 tool_retrieval_unavailable`. On CN Windows, installer download prefers the ModelScope sync.

### Decision model

HTTP prefix remains `/v0/settings/systemone*` (legacy path name).

| Path | Role |
|------|------|
| `GET /v0/settings/systemone` | Phase, local / API mode, model (default `tev1`), paths, download progress |
| `POST /v0/settings/systemone/enable` | Empty body or `{"provider":"local"}`: async local Ollama (≥0.35) install + pull `tev1`; `{"provider":"api","base_url","model?","api_key?"}`: probe then write `decide_systemone_*` |
| `POST /v0/settings/systemone/disable` | Clear decision-service knobs (does not delete local files) |
| `POST /v0/settings/systemone/cleanup` | Clean decision-related download cache; optional body `{"remove_ollama":true}` |

If unwired, writes may return `503 systemone_unavailable`. The **smart speed-up master switch** remains on `PATCH /v0/settings/runtime` (`decide_enabled` and sub-features).

## Model discovery and batch import

Model profiles can be created in bulk by fetching the catalog from an OpenAI-compatible endpoint. Both endpoints require **admin**:

| Path | Role |
|------|------|
| `POST /v0/settings/models/discover` | Query only, nothing persisted: GETs the upstream `/models` using `base_url` (+ optional `api_key` / `api_key_env` / `profile_id`) and returns the model list |
| `POST /v0/settings/models/batch` | Creates one profile per selected model, all sharing one `base_url` and credential; returns `created` and `skipped` (e.g. name collisions) detail |

When editing an existing profile you can omit `api_key` and pass `profile_id`; the server then reuses the stored key, and the plaintext key is never sent to the browser.

## Workspaces

| Path | Role |
|------|------|
| `GET /v0/workspaces` | List workspaces visible to the operator (includes default `default`) |
| `POST /v0/workspaces` | Create a workspace; later Web chats may send `workspace_id` |
| `GET /v0/conversations?workspace_id=` | List conversations in that workspace |
| `POST /v0/runs` field `workspace_id` | New chats land in that workspace (existing chats are not moved) |

Captured Web logins are shared per workspace (Settings → Accounts). A workspace may hold several captures; OpenAPI tools order candidates by credential class for the path, `LastUsed`, then default, and retry the next identity on auth failure (see [Architecture · Built-in OpenAPI connector](./architecture.en.md)). Channel and MCP-export identities (Settings → Expose capabilities) keep their own isolation keys. The hosted login page writes to the session target: conversation scope → workspace account pool; MCP scope → the matching export identity / `identity_slots`.

On auth failure, MCP export prefers URL elicitation; without elicitation support, the tool error immediately includes `hosted_login_url` (requires a reachable `runtime.public_base_url`). On Chat, `login_required` / nested probe auth failures bubble up into a login wait so a read-only probe does not swallow a 403 as “probe ok”.

Prefer the code registry and existing integration tests over assuming unlisted paths exist.
