package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/rebornace/baize/internal/agent"
	"github.com/rebornace/baize/internal/artifact"
	"github.com/rebornace/baize/internal/blob"
	"github.com/rebornace/baize/internal/channel"
	"github.com/rebornace/baize/internal/config"
	"github.com/rebornace/baize/internal/connector/httpplugin"
	"github.com/rebornace/baize/internal/connector/mcpoauth"
	"github.com/rebornace/baize/internal/controlplane"
	"github.com/rebornace/baize/internal/conversation"
	"github.com/rebornace/baize/internal/convlock"
	"github.com/rebornace/baize/internal/eventbus"
	"github.com/rebornace/baize/internal/hostedlogin"
	"github.com/rebornace/baize/internal/identity"
	"github.com/rebornace/baize/internal/inbox"
	"github.com/rebornace/baize/internal/llm"
	"github.com/rebornace/baize/internal/memory"
	"github.com/rebornace/baize/internal/middleware"
	"github.com/rebornace/baize/internal/otelx"
	"github.com/rebornace/baize/internal/plugincallback"
	"github.com/rebornace/baize/internal/run"
	"github.com/rebornace/baize/internal/runtimecfg"
	"github.com/rebornace/baize/internal/schedule"
	"github.com/rebornace/baize/internal/skill"
	"github.com/rebornace/baize/internal/store"
	"github.com/rebornace/baize/internal/systemoneenable"
	"github.com/rebornace/baize/internal/tool"
	"github.com/rebornace/baize/internal/toolretrieval"
	"github.com/rebornace/baize/internal/ui"
	"github.com/rebornace/baize/internal/webhook"
)

// Runner executes and resumes runs (implemented by run.Engine).
type Runner interface {
	Execute(ctx context.Context, runID string, ag agent.Def, input string) error
	ContinueFromHITL(ctx context.Context, runID string, d run.Decision) error
}

// RunWithOptions is implemented by runners that accept per-run overrides
// (skills override + multimodal user parts). When the runner does not
// implement it, the server falls back to plain Execute (no skills override,
// no image parts). run.Engine implements this; test fakes need not.
type RunWithOptions interface {
	ExecuteWithOpts(ctx context.Context, runID string, ag agent.Def, input string, opts run.RunOptions) error
}

// RunCanceller is implemented by run.Engine for cooperative cancel.
type RunCanceller interface {
	Cancel(runID string) error
}

// UploadSaver persists chat attachments into the per-conversation file
// workspace. SaveUpload stores extracted text; SaveUploadBytes stores image
// bytes. Both return the workspace-relative logical path. Failures are
// non-fatal: callers log and continue (the turn still proceeds inline).
type UploadSaver interface {
	SaveUpload(ctx context.Context, conversationID, filename, text string) (string, error)
	SaveUploadBytes(ctx context.Context, conversationID, filename string, data []byte, mime string) (string, error)
	// DeleteUpload removes the workspace copy of an uploaded attachment by its
	// original filename; a missing file is a no-op success.
	DeleteUpload(ctx context.Context, conversationID, filename string) error
}

// ChannelMediaOpener serves a previously persisted inbound channel attachment
// (an inline image or a downloadable file). found=false (with nil error) means
// the object does not exist; it is distinct from a backend failure. Implemented
// by internal/channelmedia.Store.
type ChannelMediaOpener interface {
	OpenMedia(ctx context.Context, conversationID, object string) (data []byte, mime string, found bool, err error)
	// DeleteMedia removes a stored attachment; a missing object is a no-op.
	DeleteMedia(ctx context.Context, conversationID, object string) error
}

// ChatMediaSaver persists chat-uploaded attachments (images and files) to a
// blob-backed namespace and returns browser-reachable relative URLs, so a
// web-uploaded image renders inline and a document downloads from the user
// bubble — the same mechanism inbound IM channels use. Implemented by
// internal/channelmedia.Store.
type ChatMediaSaver interface {
	SaveInboundImage(ctx context.Context, conversationID, filename, mime string, data []byte) (url string, object string, err error)
	SaveInboundFile(ctx context.Context, conversationID, filename, mime string, data []byte) (url string, object string, err error)
}

type Server struct {
	Store     store.Store
	Registry  *tool.Registry
	Artifacts artifact.Store // optional; nil = artifact routes unavailable
	// ChannelMedia optionally serves inbound channel images (e.g. WeChat) for
	// inline display. nil = the media route returns 404.
	ChannelMedia ChannelMediaOpener
	// ChatMedia optionally persists web-uploaded chat attachments (images and
	// files) so they render inline / download from the user bubble. nil = web
	// uploads stay model-only (no durable preview/download).
	ChatMedia ChatMediaSaver
	// Workspace optionally persists chat attachments to the per-conversation
	// file workspace. nil = attachments are not persisted (in-turn only).
	Workspace    UploadSaver
	Runner       Runner
	SkillCatalog *skill.Catalog
	Identities   identity.Store
	// HostedSessions backs public /v0/auth/hosted/{id} login pages. nil = routes 503.
	HostedSessions hostedlogin.Sessions
	// HostedWaiter wakes MCP tools/call waiters after hosted login succeeds.
	HostedWaiter hostedlogin.Waiter
	// HostedLoginLimiter rate-limits public hosted login by IP + session. nil = lazy default.
	HostedLoginLimiter *hostedlogin.RateLimiter
	hostedLoginOnce    sync.Once
	// HostedLoginAudit records session issue / submit outcomes without secrets. nil = LogAuditor.
	HostedLoginAudit hostedlogin.Auditor
	// Messages stores conversation history (optional).
	Messages             conversation.Store // optional; nil = no message persistence
	attachmentBackfilled sync.Map
	// skillsConvGen tracks the Catalog.Generation last aligned for each
	// conversation (skills reload / auto-dirty). Process-local; after restart
	// missing keys are treated as 0 so the first run realigns.
	skillsConvGen   map[string]uint64
	skillsConvGenMu sync.Mutex
	// skillEvalRunBusy guards POST /v0/skills/{id}/eval/run (one run per skill).
	skillEvalRunBusy sync.Map
	// skillEvalRunPollTimeout overrides skillEvalRunPollTimeout when > 0 (tests).
	skillEvalRunPollTimeout time.Duration
	// Memory is the account-scoped fact store (P6 settings CRUD). nil = routes unavailable.
	Memory memory.Store
	// Schedules is the account-scoped conversation schedule store. nil = routes unavailable.
	Schedules      schedule.Store
	Hub            *eventbus.Hub // optional; nil = SSE replay only (no live fan-out)
	DefaultAgentID string
	// Queue optionally dispatches runs to competing workers. nil = in-process
	// goroutine execution (legacy single-instance behavior).
	Queue middleware.JobQueue
	// RunStarts serializes "check active run -> create run" per conversation.
	// Bootstrap shares one instance with every channel Runtime.
	RunStarts     *convlock.Guard
	runStartsOnce sync.Once
	// LeaseTTL is the worker lease duration for executed runs (default 60s).
	LeaseTTL time.Duration
	// AuthMode is the active connector's normalized auth mode. Only "passthrough"
	// changes POST /runs and POST /runs/{id}/resume behavior to pick headers.
	AuthMode string
	// AuthWhitelist is the passthrough header whitelist. nil → default
	// ["Authorization"]; len==0 → no headers. Only used when AuthMode=="passthrough".
	AuthWhitelist []string
	// OperatorToken / AdminToken configure the control-plane gate. When both
	// are empty the gate is off and all routes behave as before. When at least
	// one is set, /v0 routes require a Bearer token whose role meets MinRole.
	OperatorToken string
	AdminToken    string
	ViewerToken   string
	// ViewerWorkspace optionally limits the viewer role to one workspace.
	ViewerWorkspace string
	Operators       []controlplane.Operator
	// Settings optionally supplies hot-reloadable engine knobs and control-plane
	// credentials. nil = use the static OperatorToken/AdminToken/Operators
	// fields above (legacy behavior; existing tests leave it nil).
	Settings *runtimecfg.Holder
	// Otel is the hot-swappable OTLP traces controller (nil = no export wiring).
	Otel *otelx.Controller
	// TierAdvisor optionally arbitrates light/power (DP-4) when Auto routing
	// lands on the standard tier. nil = pure heuristic routing (existing tests).
	TierAdvisor      llm.TierAdvisor
	Webhook          *webhook.Dispatcher // optional; nil = no outbound webhook delivery
	Inbox            *inbox.Registry     // optional; nil = inbox routes unavailable
	InboxLimiter     *inbox.RateLimiter  // optional; nil => lazy default via inboxLimiter()
	inboxLimiterOnce sync.Once
	// InboxGate 可选；非 nil 时 inbox 入站限流走它（key=channelID）。nil 时回退 InboxLimiter。
	InboxGate func(channelID string) bool
	// MCPExportEnabled gates /v0/mcp/export (default true when set by bootstrap).
	MCPExportEnabled bool
	// MCPExportTrace optionally records MCP export tool completions for OTel
	// (never secrets).
	MCPExportTrace func(toolName, exportKeyID, identityID, contractHash string, catalogRevision int64, isError bool)
	// MCPExportMetrics optionally records MCP export invocations for Prometheus.
	MCPExportMetrics func(connectorID string, isError bool)
	DataDir          string // parent dir for sqlite / legacy paths; not used for connector specs
	Blobs            blob.Store
	ConfigPath       string
	Config           *config.Config
	Shutdown         func(context.Context) error
	RestartProcess   func() error
	// HotSwapStore optionally opens a new store in-process (F-HOT). nil = PUT
	// without restart only writes overlay.
	HotSwapStore func(config.StoreOverlay) error
	// ReloadConfig re-reads layered YAML into runtimecfg baseline (SIGHUP /
	// POST /v0/settings/reload). nil = reload endpoint unavailable.
	ReloadConfig func() error
	// ApplyConnectorGroups hot-applies DP-2a connector groups (nil = no-op).
	ApplyConnectorGroups func([]config.ConnectorGroup)
	// EffectiveStoreDriver / StoreConfigMismatch feed GET /settings/store.
	EffectiveStoreDriver func() string
	StoreConfigMismatch  func() bool
	// LLM is the active provider, used to report supports_vision via ui-config
	// and to gate image attachments before a run is created. nil = no vision
	// (image attachments are rejected with vision_unsupported).
	LLM llm.Provider
	// CallbackSecret is the HMAC key used to verify sidecar plugin callback
	// tokens. Set by bootstrap; empty => handlePluginCallback rejects every
	// request with 401 (no token can verify).
	CallbackSecret []byte
	// CallbackLimiter caps per-run callback throughput. nil => no limiting
	// (bootstrap always sets one).
	CallbackLimiter *plugincallback.Limiter
	// CallbackGate 可选；非 nil 时 sidecar callback 限流走它（key=runID）。nil 时回退 CallbackLimiter。
	CallbackGate func(runID string) bool
	// CallbackSigner / CallbackPublicBase / CallbackTTL configure
	// callback_urls.event injection into sidecar invoke context. When any
	// piece is missing the URL is omitted (fail-open). Set by bootstrap.
	// CallbackPublicBase is also kept in sync with Settings.PublicBaseURL()
	// after PATCH /v0/settings/runtime (see publicBaseURL).
	CallbackSigner     httpplugin.CallbackSigner
	CallbackPublicBase string
	// CORSAllowOrigins: see writeCORS / corsAllows. Empty = CORS off.
	CORSAllowOrigins []string
	CallbackTTL      time.Duration

	// ToolRetrieval optionally manages one-click Ollama + embedding enablement
	// for DP-2a dense Tool-RAG. nil = status reports standard mode only.
	ToolRetrieval *toolretrieval.Manager

	// SystemOneEnable optionally manages one-click Ollama tev1 / API enablement
	// for the System One decision backend. nil = status reports off only.
	SystemOneEnable *systemoneenable.Manager

	// MetricsHandler serves GET /metrics (Prometheus). nil = route not registered.
	MetricsHandler http.Handler

	// PendingStreamLimit caps concurrent /v0/hitl/pending/stream connections.
	// <=0 uses defaultPendingStreamLimit.
	PendingStreamLimit int
	pendingStreamOnce  sync.Once
	pendingStreamSlots chan struct{}
	pendingStreamLive  atomic.Int64
	pendingStreamDrop  atomic.Int64
	pendingStreamSlow  atomic.Int64

	// OAuthSessions holds in-flight MCP OAuth PKCE state (single-process).
	OAuthSessions *mcpoauth.SessionStore

	// Outbound is the channel used to deliver mirrored UI/API user turns and
	// succeeded assistant replies to channel peers. It is normally a
	// *channel.Router that dispatches by conversation meta.Source (tests may
	// pass a concrete channel.Channel). nil = no mirroring.
	Outbound       channel.Channel
	OutboundExtras func(conversationID string) map[string]string

	// channels is the per-channel runtime handle table, keyed by channel name
	// (e.g. "weixin"). The generic management plane looks handles up by name
	// and type-asserts channel.ManagedChannel. Guarded by channelsMu; only map
	// reads/writes happen under the lock (never network/long operations).
	channelsMu sync.RWMutex
	channels   map[string]*ChannelHandle

	mux *http.ServeMux
}

func NewServer(st store.Store, reg *tool.Registry, runner Runner) *Server {
	s := &Server{
		Store:            st,
		Registry:         reg,
		Runner:           runner,
		Identities:       identity.NewMemoryStore(),
		HostedSessions:   hostedlogin.NewMemorySessions(0),
		HostedWaiter:     hostedlogin.NewMemoryWaiter(),
		HostedLoginAudit: hostedlogin.LogAuditor{},
		MCPExportEnabled: true,
		OAuthSessions:    mcpoauth.NewSessionStore(),
		RunStarts:        convlock.New(),
		mux:              http.NewServeMux(),
	}
	s.routes()
	return s
}

// runStarts returns the per-conversation start guard, creating one lazily for
// Servers built as struct literals in tests.
func (s *Server) runStarts() *convlock.Guard {
	s.runStartsOnce.Do(func() {
		if s.RunStarts == nil {
			s.RunStarts = convlock.New()
		}
	})
	return s.RunStarts
}

// inboxLimiter returns the configured limiter, lazily creating a default once
// when InboxLimiter was left nil (bootstrap normally sets one).
func (s *Server) inboxLimiter() *inbox.RateLimiter {
	s.inboxLimiterOnce.Do(func() {
		if s.InboxLimiter == nil {
			s.InboxLimiter = inbox.NewRateLimiter(inbox.DefaultRateLimit, inbox.DefaultRateWindow)
		}
	})
	return s.InboxLimiter
}

func (s *Server) hostedLoginLimiter() *hostedlogin.RateLimiter {
	s.hostedLoginOnce.Do(func() {
		if s.HostedLoginLimiter == nil {
			s.HostedLoginLimiter = hostedlogin.NewRateLimiter(hostedlogin.DefaultRateLimit, hostedlogin.DefaultRateWindow)
		}
	})
	return s.HostedLoginLimiter
}

func (s *Server) hostedAudit() hostedlogin.Auditor {
	if s.HostedLoginAudit != nil {
		return s.HostedLoginAudit
	}
	return hostedlogin.LogAuditor{}
}

// publicBaseURL returns the advertised Runtime root for OAuth redirects and
// plugin callback_urls. Prefer the hot-reloadable Settings holder when wired;
// fall back to CallbackPublicBase when the holder has no effective URL yet
// (tests, or mid-config before the first runtime patch lands).
func (s *Server) publicBaseURL() string {
	if s.Settings != nil {
		if u := strings.TrimSpace(s.Settings.PublicBaseURL()); u != "" {
			return u
		}
	}
	return strings.TrimSpace(s.CallbackPublicBase)
}

func (s *Server) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.writeCORS(w, r) {
			return // preflight handled
		}
		r2, ok := s.authorize(w, r)
		if !ok {
			return
		}
		if strings.HasPrefix(r2.URL.Path, "/v0/") && !s.allowOperatorRequest(r2.Context()) {
			w.Header().Set("Retry-After", "60")
			writeError(w, http.StatusTooManyRequests, "rate_limited", "operator request limit exceeded")
			return
		}
		if !s.shouldAuditRequest(r2) {
			s.mux.ServeHTTP(w, r2)
			return
		}
		rec := &auditStatusWriter{ResponseWriter: w}
		s.mux.ServeHTTP(rec, r2)
		status := rec.status
		if status == 0 {
			status = http.StatusOK
		}
		s.recordAudit(r2, status)
	})
}

// CORSAllowOrigins lists browser/Capacitor Origins allowed to call the API
// cross-origin (bundled mobile www). Empty disables CORS. Use "*" to reflect
// any Origin (development only). Set via BAIZE_CORS_ORIGINS (comma-separated).
// Prefer loading remote /ui same-origin when possible so SSE needs no CORS.
func (s *Server) corsAllows(origin string) bool {
	origin = strings.TrimSpace(origin)
	if origin == "" || len(s.CORSAllowOrigins) == 0 {
		return false
	}
	for _, allowed := range s.CORSAllowOrigins {
		allowed = strings.TrimSpace(allowed)
		if allowed == "*" || allowed == origin {
			return true
		}
	}
	return false
}

// writeCORS sets ACAO headers when Origin is allowed. Returns true if the
// request was an OPTIONS preflight that is fully handled.
func (s *Server) writeCORS(w http.ResponseWriter, r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if !s.corsAllows(origin) {
		return false
	}
	w.Header().Set("Access-Control-Allow-Origin", origin)
	w.Header().Set("Vary", "Origin")
	w.Header().Set("Access-Control-Allow-Credentials", "true")
	w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type, Accept")
	w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE, OPTIONS")
	w.Header().Set("Access-Control-Expose-Headers", "Content-Type")
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return true
	}
	return false
}

// authorize enforces the control-plane gate. It returns the (possibly
// context-enriched) request and true to proceed, or writes an error response
// and returns false to short-circuit. When the gate is off it is a no-op.
func (s *Server) authorize(w http.ResponseWriter, r *http.Request) (*http.Request, bool) {
	path := r.URL.Path
	if path == "/healthz" || path == "/readyz" || strings.HasPrefix(path, "/ui/") || path == "/ui" {
		return r, true
	}
	tok := s.gateTokens()
	if !tok.Enabled() {
		return r, true
	}
	min := controlplane.MinRole(r.Method, r.URL.Path)
	if min == controlplane.RoleNone {
		return r, true
	}
	principal, ok := controlplane.AuthenticatePrincipal(r.Header.Get("Authorization"), tok)
	if !ok {
		writeError(w, http.StatusUnauthorized, "unauthorized", "需要控制面口令")
		return nil, false
	}
	if !principal.Role.AtLeast(min) {
		if principal.Role != controlplane.RoleViewer || !controlplane.ViewerAllowedRead(r.Method, r.URL.Path) {
			writeError(w, http.StatusForbidden, "forbidden", "需要管理员口令")
			return nil, false
		}
	}
	// A workspace-scoped viewer only sees that workspace's conversations; global
	// cost and audit reports would leak other workspaces.
	if principal.Role == controlplane.RoleViewer && s.viewerWorkspace() != "" &&
		controlplane.ViewerAllowedRead(r.Method, r.URL.Path) {
		writeError(w, http.StatusForbidden, "forbidden", "该只读账号仅限指定工作区")
		return nil, false
	}
	// 控制面口令只用于过门禁。门开着且鉴权成功后，从交给 mux 的 request 上
	// 删掉 Authorization，避免 passthrough 把它 PickHeaders 进 Run 的
	// passthrough_json（SQLite），进而被机器路径打到下游 API。门关着时
	// authorize 在上面已提前 return，不会执行到这里，故不影响现有 passthrough。
	r.Header.Del("Authorization")
	ctx := controlplane.WithRole(r.Context(), principal.Role)
	if principal.OperatorID != "" {
		ctx = controlplane.WithOperatorID(ctx, principal.OperatorID)
	}
	return r.WithContext(ctx), true
}

func (s *Server) gateTokens() controlplane.Tokens {
	if s.Settings != nil {
		c := s.Settings.Credentials()
		return controlplane.Tokens{
			Operator:  c.OperatorToken,
			Admin:     c.AdminToken,
			Viewer:    s.ViewerToken,
			Operators: c.Operators,
		}
	}
	return controlplane.Tokens{
		Operator:  s.OperatorToken,
		Admin:     s.AdminToken,
		Viewer:    s.ViewerToken,
		Operators: s.Operators,
	}
}

// GateTokensForTest exposes the effective gate tokens for tests.
func (s *Server) GateTokensForTest() controlplane.Tokens { return s.gateTokens() }

func (s *Server) metaStore() conversation.MetaStore {
	if ms, ok := s.Messages.(conversation.MetaStore); ok {
		return ms
	}
	return nil
}

func (s *Server) principalFrom(ctx context.Context) controlplane.Principal {
	return controlplane.Principal{
		Role:       controlplane.RoleFrom(ctx),
		OperatorID: controlplane.OperatorIDFrom(ctx),
	}
}

var errConversationForbidden = errors.New("无权访问该会话")
var errWorkspaceNotFound = errors.New("工作区不存在")

// requireConversationAccess enforces owner checks when the gate is on.
// Missing meta is allowed for admin (legacy rows) and denied for operators.
// Store/DB errors surface as HTTP 500.
func (s *Server) requireConversationAccess(w http.ResponseWriter, r *http.Request, convID string) bool {
	if err := s.checkConversationAccess(r.Context(), convID); err != nil {
		if errors.Is(err, errConversationForbidden) {
			writeError(w, http.StatusForbidden, "forbidden", err.Error())
			return false
		}
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return false
	}
	return true
}

func (s *Server) checkConversationAccess(ctx context.Context, convID string) error {
	if !s.gateTokens().Enabled() || convID == "" {
		return nil
	}
	ms := s.metaStore()
	if ms == nil {
		return nil
	}
	p := s.principalFrom(ctx)
	meta, err := ms.GetMeta(convID)
	if errors.Is(err, conversation.ErrMetaNotFound) {
		if p.Role == controlplane.RoleAdmin || p.Role == controlplane.RoleViewer {
			if p.Role == controlplane.RoleViewer && s.viewerScoped(ctx) {
				return errConversationForbidden
			}
			return nil
		}
		// A fresh UI conversation exists in localStorage before its first run
		// creates meta. Allow read access only while it has no messages; legacy
		// meta-less rows with content stay forbidden.
		if s.Messages == nil || len(s.Messages.List(convID)) == 0 {
			return nil
		}
		return errConversationForbidden
	}
	if err != nil {
		return err
	}
	if p.Role == controlplane.RoleViewer && s.viewerScoped(ctx) &&
		conversation.NormalizeWorkspaceID(meta.WorkspaceID) != s.viewerWorkspace() {
		return errConversationForbidden
	}
	if !conversation.CanAccess(p, meta) {
		return errConversationForbidden
	}
	return nil
}

func (s *Server) prepareConversationMeta(ctx context.Context, convID, workspaceID string) error {
	if convID == "" {
		return nil
	}
	ms := s.metaStore()
	if ms == nil {
		return nil
	}
	meta, err := ms.GetMeta(convID)
	if err == nil {
		if !s.gateTokens().Enabled() {
			if !meta.ArchivedAt.IsZero() {
				return ms.UpdateMetaArchived(convID, false)
			}
			return nil
		}
		if !conversation.CanAccess(s.principalFrom(ctx), meta) {
			return errConversationForbidden
		}
		// New activity restores an archived conversation so it reappears in the
		// default list instead of silently accumulating hidden history.
		if !meta.ArchivedAt.IsZero() {
			return ms.UpdateMetaArchived(convID, false)
		}
		return nil
	}
	if !errors.Is(err, conversation.ErrMetaNotFound) {
		return err
	}
	owner := "local-dev"
	if s.gateTokens().Enabled() {
		if id := controlplane.OperatorIDFrom(ctx); id != "" {
			owner = id
		} else if controlplane.RoleFrom(ctx) == controlplane.RoleAdmin {
			owner = "admin"
		}
	}
	wsID := conversation.NormalizeWorkspaceID(workspaceID)
	if wst := s.workspaceStore(); wst != nil {
		if _, werr := wst.GetWorkspace(wsID); werr != nil {
			// Missing/stale workspace IDs (e.g. deleted lab, empty localStorage
			// leftover) must not block chat: ensure Default and fall back.
			if wsID != conversation.DefaultWorkspaceID {
				if _, derr := wst.GetWorkspace(conversation.DefaultWorkspaceID); derr != nil {
					return errWorkspaceNotFound
				}
				wsID = conversation.DefaultWorkspaceID
			} else {
				return errWorkspaceNotFound
			}
		}
	}
	return ms.EnsureMeta(conversation.Meta{
		ID:          convID,
		OwnerID:     owner,
		Source:      "ui",
		WorkspaceID: wsID,
		UpdatedAt:   time.Now().UTC(),
	})
}

func (s *Server) workspaceStore() conversation.WorkspaceStore {
	if s.Messages == nil {
		return nil
	}
	ws, _ := s.Messages.(conversation.WorkspaceStore)
	return ws
}

func (s *Server) workspaceIDForConv(convID string) string {
	if identity.IsolatedConversation(convID) {
		return ""
	}
	if ms := s.metaStore(); ms != nil {
		if m, err := ms.GetMeta(convID); err == nil && strings.TrimSpace(m.WorkspaceID) != "" {
			return m.WorkspaceID
		}
	}
	return conversation.DefaultWorkspaceID
}

func (s *Server) identityStoreKey(convID string) string {
	return identity.Key(convID, s.workspaceIDForConv(convID))
}

func (s *Server) routes() {
	s.mux.Handle("/ui/", ui.Handler())
	s.mux.HandleFunc("GET /healthz", s.handleHealthz)
	s.mux.HandleFunc("GET /readyz", s.handleReadyz)
	s.mux.HandleFunc("GET /v0/audit/events", s.handleListAuditEvents)
	s.mux.HandleFunc("GET /v0/audit/export", s.handleExportAuditEvents)
	s.mux.HandleFunc("GET /v0/settings/audit-retention", s.handleGetAuditRetention)
	s.mux.HandleFunc("PUT /v0/settings/audit-retention", s.handlePutAuditRetention)
	s.mux.HandleFunc("GET /metrics", s.handleMetrics)
	s.mux.HandleFunc("GET /v0/settings/logs", s.handleGetRecentLogs)
	s.mux.HandleFunc("GET /v0/settings/eval/runs", s.handleGetEvalRuns)
	s.mux.HandleFunc("POST /v0/settings/eval/sample", s.handlePostEvalSample)
	s.mux.HandleFunc("GET /v0/settings/eval/runs/{id}/skill-draft", s.handleGetEvalRunSkillDraft)
	s.mux.HandleFunc("POST /v0/settings/eval/runs/{id}/skill-draft/polish", s.handlePostEvalRunSkillDraftPolish)
	s.mux.HandleFunc("POST /v0/settings/eval/runs/{id}/skill-draft/install", s.handlePostEvalRunSkillDraftInstall)
	s.mux.HandleFunc("POST /v0/settings/eval/cases", s.handlePostEvalCase)
	s.mux.HandleFunc("GET /v0/settings/eval/cases", s.handleListEvalCases)
	s.mux.HandleFunc("GET /v0/settings/eval/gate", s.handleGetEvalGate)
	s.mux.HandleFunc("PUT /v0/settings/eval/gate", s.handlePutEvalGate)
	s.mux.HandleFunc("POST /v0/settings/eval/gate/run", s.handleRunEvalGate)
	s.mux.HandleFunc("GET /v0/settings/eval/cases/{id}", s.handleGetEvalCase)
	s.mux.HandleFunc("PATCH /v0/settings/eval/cases/{id}", s.handlePatchEvalCase)
	s.mux.HandleFunc("POST /v0/settings/eval/cases/{id}/score", s.handlePostEvalCaseScore)
	s.mux.HandleFunc("GET /v0/settings/eval/cases/{id}/scores", s.handleListEvalScores)
	s.mux.HandleFunc("POST /v0/settings/eval/cases/{id}/check-state", s.handlePostEvalCaseCheckState)
	s.mux.HandleFunc("PATCH /v0/settings/eval/cases/{id}/calibration", s.handlePatchEvalCaseCalibration)
	s.mux.HandleFunc("GET /v0/settings/eval/calibration-summary", s.handleGetEvalCalibrationSummary)
	s.mux.HandleFunc("GET /v0/settings/eval/cases/{id}/export", s.handleGetEvalCaseExport)
	s.mux.HandleFunc("DELETE /v0/settings/eval/cases/{id}", s.handleDeleteEvalCase)
	s.mux.HandleFunc("GET /v0/auth/hosted/{id}", s.handleHostedLoginGet)
	s.mux.HandleFunc("POST /v0/auth/hosted/{id}", s.handleHostedLoginPost)
	s.mux.HandleFunc("POST /v0/auth/hosted/{id}/method", s.handleHostedLoginMethodPost)
	s.mux.HandleFunc("GET /v0/auth/hosted/{id}/oauth/callback", s.handleHostedLoginOAuthCallback)
	s.mux.HandleFunc("GET /v0/ui-config", s.handleUIConfig)
	s.mux.HandleFunc("GET /v0/me", s.handleMe)
	s.mux.HandleFunc("PUT /v0/agents/{id}", s.handlePutAgent)
	s.mux.HandleFunc("GET /v0/agents/{id}", s.handleGetAgent)
	s.mux.HandleFunc("PUT /v0/connectors/{id}", s.handlePutConnector)
	s.mux.HandleFunc("GET /v0/connectors", s.handleListConnectors)
	s.mux.HandleFunc("GET /v0/connectors/{id}", s.handleGetConnector)
	s.mux.HandleFunc("GET /v0/connectors/{id}/catalog-revisions", s.handleListCatalogRevisions)
	s.mux.HandleFunc("POST /v0/connectors/{id}/hosted-login/draft", s.handlePostConnectorHostedLoginDraft)
	s.mux.HandleFunc("POST /v0/connectors/{id}/hosted-login/candidates", s.handlePostConnectorHostedLoginCandidates)
	s.mux.HandleFunc("POST /v0/connectors/{id}/hosted-login/suggest", s.handlePostConnectorHostedLoginSuggest)
	s.mux.HandleFunc("POST /v0/connectors/{id}/hosted-login/test-session", s.handlePostConnectorHostedLoginTestSession)
	s.mux.HandleFunc("POST /v0/connectors/{id}/mcp/oauth/start", s.handleMCPOAuthStart)
	s.mux.HandleFunc("GET /v0/connectors/{id}/mcp/oauth/callback", s.handleMCPOAuthCallback)
	s.mux.HandleFunc("POST /v0/connectors/{id}/mcp/oauth/disconnect", s.handleMCPOAuthDisconnect)
	s.mux.HandleFunc("GET /v0/connectors/{id}/mcp/oauth/status", s.handleMCPOAuthStatus)
	s.mux.HandleFunc("GET /v0/tools", s.handleGetTools)
	s.mux.HandleFunc("PATCH /v0/tools/{name}", s.handlePatchTool)
	s.mux.HandleFunc("POST /v0/connectors/{id}/tools", s.handlePostConnectorTool)
	s.mux.HandleFunc("DELETE /v0/connectors/{id}/tools/{name}", s.handleDeleteConnectorTool)
	s.mux.HandleFunc("DELETE /v0/connectors/{id}", s.handleDeleteConnector)
	s.mux.HandleFunc("GET /v0/skills", s.handleListSkills)
	s.mux.HandleFunc("GET /v0/skills/{id}", s.handleGetSkill)
	s.mux.HandleFunc("GET /v0/skills/{id}/workflow", s.handleGetSkillWorkflow)
	s.mux.HandleFunc("PUT /v0/skills/{id}/workflow", s.handlePutSkillWorkflow)
	s.mux.HandleFunc("PUT /v0/skills/{id}/workflow/raw", s.handlePutSkillWorkflowRaw)
	s.mux.HandleFunc("POST /v0/skills/{id}/workflow/preview", s.handlePreviewSkillWorkflow)
	s.mux.HandleFunc("POST /v0/skills/{id}/workflow/clone", s.handleCloneSkillWorkflow)
	s.mux.HandleFunc("DELETE /v0/skills/{id}/workflow", s.handleDeleteSkillWorkflow)
	s.mux.HandleFunc("POST /v0/skills", s.handlePostSkill)
	s.mux.HandleFunc("DELETE /v0/skills/{id}", s.handleDeleteSkill)
	s.mux.HandleFunc("GET /v0/skills/{id}/eval", s.handleGetSkillEval)
	s.mux.HandleFunc("PUT /v0/skills/{id}/eval", s.handlePutSkillEval)
	s.mux.HandleFunc("DELETE /v0/skills/{id}/eval", s.handleDeleteSkillEval)
	s.mux.HandleFunc("POST /v0/skills/{id}/eval/run", s.handlePostSkillEvalRun)
	s.mux.HandleFunc("POST /v0/runs", s.handlePostRun)
	s.mux.HandleFunc("POST /v0/inbox/{channel_id}", s.handlePostInbox)
	s.mux.HandleFunc("GET /v0/hitl/pending", s.handleListPendingApprovals)
	s.mux.HandleFunc("GET /v0/hitl/pending/stream", s.handleStreamPendingApprovals)
	s.mux.HandleFunc("GET /v0/hitl/approvals/{token}", s.handleGetHITLLink)
	s.mux.HandleFunc("POST /v0/hitl/approvals/{token}", s.handlePostHITLLink)
	s.mux.HandleFunc("POST /v0/runs/{id}/resume", s.handlePostResume)
	s.mux.HandleFunc("POST /v0/runs/{id}/cancel", s.handlePostCancel)
	s.mux.HandleFunc("POST /v0/runs/{id}/plugin-callbacks", s.handlePluginCallback)
	s.mux.HandleFunc("GET /v0/runs/{id}/events", s.handleGetEvents)
	s.mux.HandleFunc("GET /v0/runs/{id}/stream", s.handleRunStream)
	s.mux.HandleFunc("GET /v0/runs/{id}", s.handleGetRun)
	s.mux.HandleFunc("GET /v0/runs/{id}/children", s.handleGetRunChildren)
	s.mux.HandleFunc("GET /v0/runs/{id}/binding", s.handleGetRunBinding)
	s.mux.HandleFunc("GET /v0/artifacts/{id}", s.handleGetArtifact)
	s.mux.HandleFunc("GET /v0/channels/media/{conv}/{object}", s.handleChannelMedia)
	s.mux.HandleFunc("DELETE /v0/channels/media/{conv}/{object}", s.handleDeleteChannelMedia)
	s.mux.HandleFunc("GET /v0/workspaces", s.handleListWorkspaces)
	s.mux.HandleFunc("POST /v0/workspaces", s.handleCreateWorkspace)
	s.mux.HandleFunc("GET /v0/conversations/{id}/identities", s.handleListIdentities)
	s.mux.HandleFunc("POST /v0/conversations/{id}/hosted-login", s.handlePostConversationHostedLogin)
	s.mux.HandleFunc("POST /v0/conversations/{id}/identities", s.handlePostIdentity)
	s.mux.HandleFunc("POST /v0/conversations/{id}/identities/{iid}/default", s.handleSetDefaultIdentity)
	s.mux.HandleFunc("DELETE /v0/conversations/{id}/identities/{iid}", s.handleDeleteIdentity)
	s.mux.HandleFunc("DELETE /v0/conversations/{id}/identities", s.handleClearIdentities)
	s.mux.HandleFunc("GET /v0/conversations", s.handleListConversations)
	s.mux.HandleFunc("GET /v0/conversations/search", s.handleSearchConversationMessages)
	s.mux.HandleFunc("GET /v0/conversations/{id}/export", s.handleExportConversation)
	s.mux.HandleFunc("DELETE /v0/conversations/{id}", s.handleDeleteConversation)
	s.mux.HandleFunc("PATCH /v0/conversations/{id}", s.handleRenameConversation)
	s.mux.HandleFunc("PUT /v0/conversations/{id}/pin", s.handleSetConversationPin)
	s.mux.HandleFunc("PUT /v0/conversations/{id}/archived", s.handleSetConversationArchived)
	s.mux.HandleFunc("PUT /v0/conversations/{id}/tags", s.handleSetConversationTags)
	s.mux.HandleFunc("PUT /v0/conversations/{id}/read", s.handleMarkConversationRead)
	s.mux.HandleFunc("POST /v0/conversations/read-all", s.handleMarkAllConversationsRead)
	s.mux.HandleFunc("PATCH /v0/conversations/{id}/workspace", s.handleMoveConversationWorkspace)
	s.mux.HandleFunc("POST /v0/conversations/batch/workspace", s.handleBatchMoveConversations)
	s.mux.HandleFunc("POST /v0/conversations/batch/delete", s.handleBatchDeleteConversations)
	s.mux.HandleFunc("POST /v0/conversations/batch/archived", s.handleBatchArchiveConversations)
	s.mux.HandleFunc("GET /v0/conversations/{id}/skill-draft", s.handleGetConversationSkillDraft)
	s.mux.HandleFunc("GET /v0/conversations/{id}/messages", s.handleListMessages)
	s.mux.HandleFunc("GET /v0/conversations/{id}/attachments", s.handleListConversationAttachments)
	s.mux.HandleFunc("POST /v0/conversations/{id}/attachments/delete", s.handleBulkDeleteConversationAttachments)
	s.mux.HandleFunc("GET /v0/conversations/{id}/attachment-retention", s.handleGetConversationAttachmentRetention)
	s.mux.HandleFunc("PUT /v0/conversations/{id}/attachment-retention", s.handlePutConversationAttachmentRetention)
	s.mux.HandleFunc("GET /v0/conversations/{id}/message-retention", s.handleGetConversationMessageRetention)
	s.mux.HandleFunc("PUT /v0/conversations/{id}/message-retention", s.handlePutConversationMessageRetention)
	s.mux.HandleFunc("GET /v0/conversations/{id}/run-retention", s.handleGetConversationRunRetention)
	s.mux.HandleFunc("PUT /v0/conversations/{id}/run-retention", s.handlePutConversationRunRetention)
	s.mux.HandleFunc("DELETE /v0/conversations/{id}/messages", s.handleClearMessages)
	s.mux.HandleFunc("POST /v0/conversations/{id}/messages/{message_id}/rollback", s.handleRollbackMessages)
	s.mux.HandleFunc("POST /v0/conversations/{id}/fork", s.handleForkConversation)
	s.mux.HandleFunc("GET /v0/conversations/{id}/goal", s.handleGetGoal)
	s.mux.HandleFunc("PUT /v0/conversations/{id}/goal", s.handlePutGoal)
	s.mux.HandleFunc("POST /v0/conversations/{id}/goal/push", s.handlePostGoalPush)
	s.mux.HandleFunc("POST /v0/conversations/{id}/goal/pop", s.handlePostGoalPop)
	s.mux.HandleFunc("POST /v0/conversations/{id}/goal/stop", s.handlePostGoalStop)
	s.mux.HandleFunc("POST /v0/conversations/{id}/goal/resume", s.handlePostGoalResume)
	s.mux.HandleFunc("PATCH /v0/conversations/{id}/goal/tip", s.handlePatchGoalTip)
	s.mux.HandleFunc("GET /v0/settings/events-webhook", s.handleGetEventsWebhook)
	s.mux.HandleFunc("PUT /v0/settings/events-webhook", s.handlePutEventsWebhook)
	s.mux.HandleFunc("POST /v0/settings/events-webhook/test", s.handlePostEventsWebhookTest)
	s.mux.HandleFunc("GET /v0/settings/events-webhook/deliveries", s.handleGetEventsWebhookDeliveries)
	s.mux.HandleFunc("POST /v0/settings/events-webhook/deliveries/{id}/retry", s.handlePostEventsWebhookDeliveryRetry)
	s.mux.HandleFunc("GET /v0/settings/inbox-channels", s.handleGetInboxChannels)
	s.mux.HandleFunc("PUT /v0/settings/inbox-channels", s.handlePutInboxChannels)
	s.mux.HandleFunc("GET /v0/settings/connector-groups", s.handleGetConnectorGroups)
	s.mux.HandleFunc("PUT /v0/settings/connector-groups", s.handlePutConnectorGroups)
	s.mux.HandleFunc("POST /v0/settings/inbox-channels/{id}/rotate-secret", s.handlePostInboxRotateSecret)
	s.mux.HandleFunc("POST /v0/settings/inbox-channels/{id}/test", s.handlePostInboxTest)
	s.mux.HandleFunc("GET /v0/settings/store", s.handleGetStoreSettings)
	s.mux.HandleFunc("PUT /v0/settings/store", s.handlePutStoreSettings)
	s.mux.HandleFunc("POST /v0/settings/store/restart", s.handlePostStoreRestart)
	s.mux.HandleFunc("POST /v0/settings/reload", s.handlePostSettingsReload)
	s.mux.HandleFunc("POST /v0/settings/channels/{name}/login/start", s.handleChannelLoginStart)
	s.mux.HandleFunc("GET /v0/settings/channels/{name}/login/status", s.handleChannelLoginStatus)
	s.mux.HandleFunc("POST /v0/settings/channels/{name}/logout", s.handleChannelLogout)
	s.mux.HandleFunc("POST /v0/settings/channels/{name}/process/start", s.handleChannelProcessStart)
	s.mux.HandleFunc("POST /v0/settings/channels/{name}/process/stop", s.handleChannelProcessStop)
	s.mux.HandleFunc("POST /v0/settings/channels/{name}/process/restart", s.handleChannelProcessRestart)
	s.mux.HandleFunc("GET /v0/settings/channels/inbound-jobs", s.handleListChannelInboundJobs)
	s.mux.HandleFunc("POST /v0/settings/channels/inbound-jobs/{id}/retry", s.handleRetryChannelInboundJob)
	s.mux.HandleFunc("GET /v0/settings/channels/{name}/outbound-deliveries", s.handleGetChannelOutboundDeliveries)
	s.mux.HandleFunc("POST /v0/settings/channels/{name}/outbound-deliveries/{id}/retry", s.handlePostChannelOutboundDeliveryRetry)
	s.mux.HandleFunc("GET /v0/settings/channels/{name}", s.handleGetChannelSettings)
	s.mux.HandleFunc("PUT /v0/settings/channels/{name}", s.handlePutChannelSettings)
	s.mux.HandleFunc("GET /v0/settings/runtime", s.handleGetRuntimeSettings)
	s.mux.HandleFunc("PATCH /v0/settings/runtime", s.handlePatchRuntimeSettings)
	s.mux.HandleFunc("GET /v0/settings/tool-retrieval", s.handleGetToolRetrieval)
	s.mux.HandleFunc("POST /v0/settings/tool-retrieval/enable", s.handlePostToolRetrievalEnable)
	s.mux.HandleFunc("POST /v0/settings/tool-retrieval/disable", s.handlePostToolRetrievalDisable)
	s.mux.HandleFunc("POST /v0/settings/tool-retrieval/cleanup", s.handlePostToolRetrievalCleanup)
	s.mux.HandleFunc("PUT /v0/settings/tool-retrieval/paths", s.handlePutToolRetrievalPaths)
	s.mux.HandleFunc("GET /v0/settings/systemone", s.handleGetSystemOne)
	s.mux.HandleFunc("POST /v0/settings/systemone/enable", s.handlePostSystemOneEnable)
	s.mux.HandleFunc("POST /v0/settings/systemone/disable", s.handlePostSystemOneDisable)
	s.mux.HandleFunc("POST /v0/settings/systemone/cleanup", s.handlePostSystemOneCleanup)
	s.mux.HandleFunc("GET /v0/settings/credentials", s.handleGetCredentials)
	s.mux.HandleFunc("PATCH /v0/settings/credentials", s.handlePatchCredentials)

	s.mux.Handle("/v0/mcp/export", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mcpExportHTTP().ServeHTTP(w, r)
	}))
	s.mux.Handle("/v0/mcp/export/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.StripPrefix("/v0/mcp/export", s.mcpExportHTTP()).ServeHTTP(w, r)
	}))
	s.mux.HandleFunc("GET /v0/settings/mcp-export", s.handleGetMCPExportSettings)
	s.mux.HandleFunc("GET /v0/settings/mcp-export/identities", s.handleListMCPExportIdentities)
	s.mux.HandleFunc("POST /v0/settings/mcp-export/identities", s.handlePostMCPExportIdentity)
	s.mux.HandleFunc("GET /v0/settings/mcp-export/identities/{id}", s.handleGetMCPExportIdentity)
	s.mux.HandleFunc("PATCH /v0/settings/mcp-export/identities/{id}", s.handlePatchMCPExportIdentity)
	s.mux.HandleFunc("DELETE /v0/settings/mcp-export/identities/{id}", s.handleDeleteMCPExportIdentity)
	s.mux.HandleFunc("GET /v0/settings/mcp-export/keys", s.handleListMCPExportKeys)
	s.mux.HandleFunc("POST /v0/settings/mcp-export/keys", s.handlePostMCPExportKey)
	s.mux.HandleFunc("PATCH /v0/settings/mcp-export/keys/{id}", s.handlePatchMCPExportKey)
	s.mux.HandleFunc("DELETE /v0/settings/mcp-export/keys/{id}", s.handleDeleteMCPExportKey)
	s.mux.HandleFunc("GET /v0/settings/mcp-export/invocations", s.handleListMCPExportInvocations)
	s.mux.HandleFunc("GET /v0/settings/models", s.handleListModelProfiles)
	s.mux.HandleFunc("POST /v0/settings/models", s.handlePostModelProfile)
	s.mux.HandleFunc("GET /v0/settings/model-prices", s.handleGetModelPrices)
	s.mux.HandleFunc("PUT /v0/settings/model-prices", s.handlePutModelPrices)
	s.mux.HandleFunc("GET /v0/settings/cost-summary", s.handleGetCostSummary)
	s.mux.HandleFunc("GET /v0/settings/cost-breakdown", s.handleGetCostBreakdown)
	s.mux.HandleFunc("GET /v0/settings/cost-series", s.handleGetCostSeries)
	s.mux.HandleFunc("GET /v0/settings/cost-export", s.handleGetCostExport)
	s.mux.HandleFunc("GET /v0/settings/ops-status", s.handleGetOpsStatus)
	s.mux.HandleFunc("GET /v0/settings/cost-status", s.handleGetCostStatus)
	s.mux.HandleFunc("GET /v0/settings/budget-alerts", s.handleGetBudgetAlerts)
	s.mux.HandleFunc("GET /v0/settings/budget-alert-silence", s.handleGetBudgetAlertSilence)
	s.mux.HandleFunc("PUT /v0/settings/budget-alert-silence", s.handlePutBudgetAlertSilence)
	s.mux.HandleFunc("GET /v0/settings/cost-anomalies", s.handleGetCostAnomalies)
	s.mux.HandleFunc("GET /v0/settings/alert-channels", s.handleGetAlertChannels)
	s.mux.HandleFunc("PUT /v0/settings/alert-channels", s.handlePutAlertChannels)
	s.mux.HandleFunc("POST /v0/settings/alert-channels/test", s.handleTestAlertChannel)
	s.mux.HandleFunc("GET /v0/settings/smtp", s.handleGetSMTP)
	s.mux.HandleFunc("PUT /v0/settings/smtp", s.handlePutSMTP)
	s.mux.HandleFunc("GET /v0/settings/operator-limits", s.handleGetOperatorLimits)
	s.mux.HandleFunc("PUT /v0/settings/operator-limits", s.handlePutOperatorLimits)
	s.mux.HandleFunc("GET /v0/settings/backups", s.handleListBackups)
	s.mux.HandleFunc("POST /v0/settings/backups", s.handleCreateBackup)
	s.mux.HandleFunc("GET /v0/settings/backups/{name}", s.handleDownloadBackup)
	s.mux.HandleFunc("POST /v0/settings/backups/restore", s.handleStageRestore)
	s.mux.HandleFunc("GET /v0/settings/workspace-retention", s.handleGetWorkspaceRetention)
	s.mux.HandleFunc("PUT /v0/settings/workspace-retention", s.handlePutWorkspaceRetention)
	s.mux.HandleFunc("GET /v0/settings/retention/preview", s.handleRetentionPreview)
	s.mux.HandleFunc("POST /v0/settings/retention/run", s.handleRunRetentionNow)
	s.mux.HandleFunc("GET /v0/settings/retention-interval", s.handleGetRetentionInterval)
	s.mux.HandleFunc("PUT /v0/settings/retention-interval", s.handlePutRetentionInterval)
	s.mux.HandleFunc("GET /v0/settings/archive-retention", s.handleGetArchiveRetention)
	s.mux.HandleFunc("PUT /v0/settings/archive-retention", s.handlePutArchiveRetention)
	s.mux.HandleFunc("GET /v0/settings/agent-cost-budgets", s.handleGetAgentCostBudgets)
	s.mux.HandleFunc("PUT /v0/settings/agent-cost-budgets", s.handlePutAgentCostBudget)
	s.mux.HandleFunc("GET /v0/settings/model-cost-budgets", s.handleGetModelCostBudgets)
	s.mux.HandleFunc("PUT /v0/settings/model-cost-budgets", s.handlePutModelCostBudget)
	s.mux.HandleFunc("GET /v0/settings/workspace-cost-budgets", s.handleGetWorkspaceCostBudgets)
	s.mux.HandleFunc("PUT /v0/settings/workspace-cost-budgets", s.handlePutWorkspaceCostBudget)
	s.mux.HandleFunc("GET /v0/conversations/{id}/cost-budget", s.handleGetConversationCostBudget)
	s.mux.HandleFunc("PUT /v0/conversations/{id}/cost-budget", s.handlePutConversationCostBudget)
	s.mux.HandleFunc("GET /v0/settings/run-overview", s.handleGetRunOverview)
	s.mux.HandleFunc("GET /v0/settings/attachment-retention", s.handleGetAttachmentRetention)
	s.mux.HandleFunc("PUT /v0/settings/attachment-retention", s.handlePutAttachmentRetention)
	s.mux.HandleFunc("GET /v0/settings/workspace-attachment-retention", s.handleGetWorkspaceAttachmentRetention)
	s.mux.HandleFunc("PUT /v0/settings/workspace-attachment-retention", s.handlePutWorkspaceAttachmentRetention)
	s.mux.HandleFunc("GET /v0/settings/run-retention", s.handleGetRunRetention)
	s.mux.HandleFunc("PUT /v0/settings/run-retention", s.handlePutRunRetention)
	s.mux.HandleFunc("GET /v0/settings/agent-run-retention", s.handleGetAgentRunRetention)
	s.mux.HandleFunc("PUT /v0/settings/agent-run-retention", s.handlePutAgentRunRetention)
	s.mux.HandleFunc("GET /v0/settings/message-retention", s.handleGetMessageRetention)
	s.mux.HandleFunc("PUT /v0/settings/message-retention", s.handlePutMessageRetention)
	s.mux.HandleFunc("PUT /v0/settings/cost-budget", s.handlePutCostBudget)
	s.mux.HandleFunc("POST /v0/settings/models/discover", s.handleDiscoverModels)
	s.mux.HandleFunc("POST /v0/settings/models/batch", s.handleBatchImportModels)
	s.mux.HandleFunc("PATCH /v0/settings/models/{id}", s.handlePatchModelProfile)
	s.mux.HandleFunc("DELETE /v0/settings/models/{id}", s.handleDeleteModelProfile)
	s.mux.HandleFunc("GET /v0/settings/memory", s.handleListMemory)
	s.mux.HandleFunc("POST /v0/settings/memory", s.handlePostMemory)
	s.mux.HandleFunc("PATCH /v0/settings/memory/{id}", s.handlePatchMemory)
	s.mux.HandleFunc("DELETE /v0/settings/memory/{id}", s.handleDeleteMemory)
	s.mux.HandleFunc("GET /v0/settings/schedules", s.handleListSchedules)
	s.mux.HandleFunc("POST /v0/settings/schedules", s.handlePostSchedule)
	s.mux.HandleFunc("POST /v0/settings/schedules/{id}/pause", s.handlePauseSchedule)
	s.mux.HandleFunc("POST /v0/settings/schedules/{id}/resume", s.handleResumeSchedule)
	s.mux.HandleFunc("POST /v0/settings/schedules/{id}/run", s.handleRunScheduleNow)
	s.mux.HandleFunc("DELETE /v0/settings/schedules/{id}", s.handleDeleteSchedule)
}

type apiError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

type errorBody struct {
	Error apiError `json:"error"`
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, errorBody{Error: apiError{Code: code, Message: message}})
}

// nonNilStrings guarantees an empty gate list serializes as [] rather than
// null (SQLite omits empty lists, so a freshly cleared connector loads nil).
func nonNilStrings(in []string) []string {
	if in == nil {
		return []string{}
	}
	return in
}

func (s *Server) handleHealthz(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) handleMetrics(w http.ResponseWriter, r *http.Request) {
	if s.MetricsHandler == nil {
		http.NotFound(w, r)
		return
	}
	s.MetricsHandler.ServeHTTP(w, r)
}

type uiConfig struct {
	AgentID        string `json:"agent_id"`
	GateEnabled    bool   `json:"gate_enabled"`
	SupportsVision bool   `json:"supports_vision"`
}

func (s *Server) handleUIConfig(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, uiConfig{
		AgentID:        s.DefaultAgentID,
		GateEnabled:    s.gateTokens().Enabled(),
		SupportsVision: s.supportsVision(),
	})
}

// supportsVision reports whether the active LLM provider can accept image
// parts. When no provider is configured, vision is unavailable so image
// attachments are rejected up-front rather than silently dropped.
func (s *Server) supportsVision() bool {
	if s.LLM == nil {
		return false
	}
	return s.LLM.SupportsVision()
}

// routingProfiles returns the current model profiles in the compact form the
// llm router needs. Read live so adding/editing a model in Settings takes
// effect without a restart.
func (s *Server) routingProfiles() []llm.RoutingProfile {
	if s.Store == nil {
		return nil
	}
	list, err := s.Store.ListModelProfiles()
	if err != nil {
		return nil
	}
	return llm.RoutingProfilesFrom(list)
}

func (s *Server) handleMe(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"role":             string(controlplane.RoleFrom(r.Context())),
		"operator_id":      controlplane.OperatorIDFrom(r.Context()),
		"gate_enabled":     s.gateTokens().Enabled(),
		"viewer_workspace": s.viewerWorkspace(),
	})
}

// viewerWorkspace returns the configured data scope for the viewer role.
func (s *Server) viewerWorkspace() string {
	if s.ViewerWorkspace == "" {
		return ""
	}
	return conversation.NormalizeWorkspaceID(s.ViewerWorkspace)
}

func (s *Server) viewerScoped(ctx context.Context) bool {
	return controlplane.RoleFrom(ctx) == controlplane.RoleViewer && s.viewerWorkspace() != ""
}
