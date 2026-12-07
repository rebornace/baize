package bootstrap

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	mockticket "github.com/rebornace/baize/examples/mock-ticket"
	"github.com/rebornace/baize/internal/analysis"
	"github.com/rebornace/baize/internal/api"
	"github.com/rebornace/baize/internal/applog"
	"github.com/rebornace/baize/internal/artifact"
	"github.com/rebornace/baize/internal/authcred"
	"github.com/rebornace/baize/internal/blob"
	_ "github.com/rebornace/baize/internal/blob/file"
	_ "github.com/rebornace/baize/internal/blob/memory"
	"github.com/rebornace/baize/internal/capfill"
	"github.com/rebornace/baize/internal/channel"
	"github.com/rebornace/baize/internal/channelmedia"
	// Built-in channel: the generic out-of-process webhook channel registers
	// its Descriptor via init() so wireChannels discovers it generically.
	// Additional in-tree channels add their own blank import in
	// cmd/baize/main.go without touching bootstrap.
	_ "github.com/rebornace/baize/internal/channel/webhook"
	"github.com/rebornace/baize/internal/config"
	"github.com/rebornace/baize/internal/connector"
	"github.com/rebornace/baize/internal/connector/httpplugin"
	"github.com/rebornace/baize/internal/controlplane"
	"github.com/rebornace/baize/internal/conversation"
	"github.com/rebornace/baize/internal/decide"
	"github.com/rebornace/baize/internal/eventbus"
	"github.com/rebornace/baize/internal/hitllink"
	"github.com/rebornace/baize/internal/identity"
	"github.com/rebornace/baize/internal/inbox"
	"github.com/rebornace/baize/internal/llm"
	"github.com/rebornace/baize/internal/mcpexport"
	"github.com/rebornace/baize/internal/memory"
	"github.com/rebornace/baize/internal/metricsx"
	"github.com/rebornace/baize/internal/middleware"
	"github.com/rebornace/baize/internal/otelx"
	// 内置默认 middleware 驱动（memory）随 bootstrap 一起注册：它是零配置
	// 默认驱动，且 bootstrap 包自身的测试/StartForTest 集成测试不经 main。
	// 后续 redis 等驱动同样以 blank import 方式注册（任务 9）。
	_ "github.com/rebornace/baize/internal/middleware/memory"
	"github.com/rebornace/baize/internal/plugincallback"
	"github.com/rebornace/baize/internal/run"
	"github.com/rebornace/baize/internal/runtimecfg"
	"github.com/rebornace/baize/internal/schedule"
	"github.com/rebornace/baize/internal/settingscrypto"
	"github.com/rebornace/baize/internal/skill"
	"github.com/rebornace/baize/internal/skill/loginmanage"
	"github.com/rebornace/baize/internal/store"
	"github.com/rebornace/baize/internal/systemoneenable"
	"github.com/rebornace/baize/internal/tool"
	"github.com/rebornace/baize/internal/toolindex"
	"github.com/rebornace/baize/internal/toolretrieval"
	"github.com/rebornace/baize/internal/webhook"
	"github.com/rebornace/baize/internal/workspace"
)

// Serve starts the Runtime and blocks on the API server.
func Serve(cfg config.Config, configPath string) error {
	srv, closer, err := newAPIServer(cfg, configPath)
	if err != nil {
		return err
	}
	listen := cfg.Listen
	if listen == "" {
		listen = ":8080"
	}
	runtimeBase := localHTTPBase(listen)
	logUIHint(cfg, runtimeBase)
	applog.L().Info("listening", slog.String("component", "bootstrap"), slog.String("addr", listen))
	httpSrv := &http.Server{
		Addr:              listen,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       60 * time.Second,
		IdleTimeout:       120 * time.Second,
		// WriteTimeout stays 0: /v0/runs/{id}/stream is SSE and must stay open.
	}
	srv.Shutdown = httpSrv.Shutdown
	srv.RestartProcess = Reexec
	reloadCtx, stopReload := context.WithCancel(context.Background())
	defer stopReload()
	watchConfigReloadSignal(reloadCtx, srv.ReloadConfig)
	sigCtx, stopSig := newShutdownSignalContext()
	defer stopSig()
	shutdownOnSignal(sigCtx, httpSrv)
	err = httpSrv.ListenAndServe()
	_ = closer.Close()
	return normalizeShutdownErr(err)
}

// shutdownOnSignal wires SIGINT/SIGTERM (docker stop / systemctl stop / Ctrl-C)
// to a graceful HTTP server shutdown. Without this Go's default action exits
// the process immediately: ListenAndServe never returns, so the closer (which
// stops supervised adapter children gracefully) never runs and adapters are
// orphaned/killed hard. The signal context is cross-platform; production
// passes a signal.NotifyContext bound to os.Interrupt/SIGTERM, and tests pass
// a plain cancelable context to exercise the cancel->Shutdown path
// deterministically (including on Windows, where delivering SIGTERM to a
// process group is awkward). When ctx is cancelled the HTTP server is shut
// down with a bounded grace window; ListenAndServe then returns
// ErrServerClosed and the caller runs its closer (channel Stop -> adapter
// terminate).
func shutdownOnSignal(ctx context.Context, srv *http.Server) {
	go func() {
		<-ctx.Done()
		log.Printf("baize received shutdown signal; draining HTTP server gracefully")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := srv.Shutdown(shutdownCtx); err != nil {
			log.Printf("baize graceful shutdown: %v", err)
		}
	}()
}

// newShutdownSignalContext returns a context cancelled on SIGINT/SIGTERM (or
// Ctrl-C). Callers must invoke the returned stop func to release the signal
// registration (typically deferred).
func newShutdownSignalContext() (context.Context, context.CancelFunc) {
	return signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
}

// normalizeShutdownErr maps an intentional, signal-driven shutdown
// (ErrServerClosed from ListenAndServe after srv.Shutdown) to a clean nil exit.
func normalizeShutdownErr(err error) error {
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

// StartForTest starts mock-ticket and Runtime on ephemeral ports for integration tests.
// cfg.Connector.BaseURL is overwritten with the actual ticket URL.
func StartForTest(t testing.TB, cfg config.Config) (runtimeURL, ticketURL string, shutdown func()) {
	t.Helper()
	// Inbox / credential persistence requires BAIZE_SETTINGS_KEY (F-KV). Integration
	// suites often seed secrets via YAML; provide a disposable test key when unset.
	if os.Getenv("BAIZE_SETTINGS_KEY") == "" {
		t.Setenv("BAIZE_SETTINGS_KEY", "baize-test-settings-key-32bytes!!")
	}

	ticketLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen mock-ticket: %v", err)
	}
	ticketURL = "http://" + ticketLn.Addr().String()
	ticketSrv := &http.Server{Handler: mockticket.NewHandler()}
	go func() { _ = ticketSrv.Serve(ticketLn) }()

	if err := waitHealthy(ticketURL+"/healthz", 5*time.Second); err != nil {
		_ = ticketSrv.Close()
		t.Fatalf("mock-ticket health check failed: %v", err)
	}

	cfg.Connector.BaseURL = ticketURL
	if cfg.Run.MaxSteps <= 0 {
		cfg.Run.MaxSteps = 16
	}

	apiSrv, storeClose, err := newAPIServer(cfg, "")
	if err != nil {
		_ = ticketSrv.Close()
		t.Fatalf("new api server: %v", err)
	}

	runtimeLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		_ = storeClose.Close()
		_ = ticketSrv.Close()
		t.Fatalf("listen runtime: %v", err)
	}
	runtimeURL = "http://" + runtimeLn.Addr().String()
	httpSrv := &http.Server{
		Handler:           apiSrv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       60 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	go func() { _ = httpSrv.Serve(runtimeLn) }()

	if err := waitHealthy(runtimeURL+"/healthz", 5*time.Second); err != nil {
		_ = httpSrv.Close()
		_ = storeClose.Close()
		_ = ticketSrv.Close()
		t.Fatalf("runtime health check failed: %v", err)
	}

	shutdown = func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = httpSrv.Shutdown(ctx)
		_ = ticketSrv.Shutdown(ctx)
		_ = storeClose.Close()
	}
	return runtimeURL, ticketURL, shutdown
}

// applyPendingSQLiteRestore swaps in a staged SQLite database on startup. The
// running database is never modified; the previous file is kept as a backup.
func applyPendingSQLiteRestore(driver, sqlitePath string) error {
	if driver != "sqlite" || sqlitePath == "" {
		return nil
	}
	marker := sqlitePath + ".restore-pending"
	if _, err := os.Stat(marker); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	staged := sqlitePath + ".restore"
	if _, err := os.Stat(staged); err != nil {
		_ = os.Remove(marker)
		return err
	}
	if _, err := os.Stat(sqlitePath); err == nil {
		backup := sqlitePath + ".pre-restore-" + time.Now().UTC().Format("20060102-150405")
		if err := os.Rename(sqlitePath, backup); err != nil {
			return err
		}
		log.Printf("restore: previous database kept at %s", backup)
	}
	_ = os.Remove(sqlitePath + "-wal")
	_ = os.Remove(sqlitePath + "-shm")
	if err := os.Rename(staged, sqlitePath); err != nil {
		return err
	}
	_ = os.Remove(marker)
	log.Printf("restore: staged SQLite database applied from %s", staged)
	return nil
}

func newAPIServer(cfg config.Config, configPath string) (*api.Server, io.Closer, error) {
	// newLLM validates the YAML llm section at startup and provides the
	// provider for the mock/demo path. Real deployments replace it with the
	// hot-reloadable Switch once the store (and its model profiles) is open.
	baseProvider, err := newLLM(cfg)
	if err != nil {
		return nil, nil, err
	}

	// Resolve sidecar callback wiring (Phase 2). An empty secret triggers an
	// ephemeral key so single-process dev still works; an explicit secret is
	// required for multi-process deployments where the API and the sidecar
	// invoke path must share the key.
	callbackSecret, secretEphemeral := resolveCallbackSecret(cfg.Runtime.CallbackHMACSecret)
	if secretEphemeral {
		log.Printf("runtime.callback_hmac_secret empty: generated ephemeral secret (not valid across restarts)")
	}
	callbackTTL := time.Duration(cfg.Runtime.CallbackTokenTTLSec) * time.Second
	if callbackTTL <= 0 {
		callbackTTL = time.Duration(config.DefaultCallbackTokenTTLSec) * time.Second
	}
	callbackPublicBase := strings.TrimSpace(cfg.Runtime.PublicBaseURL)
	callbackSigner := httpplugin.CallbackSigner(plugincallback.Issue)
	callbackLimiter := plugincallback.NewLimiter(plugincallback.DefaultBudget, plugincallback.DefaultWindow)
	callbackCfg := connector.CallbackConfig{
		Signer:     callbackSigner,
		Secret:     callbackSecret,
		PublicBase: callbackPublicBase,
		TTL:        callbackTTL,
	}

	if err := applyPendingSQLiteRestore(cfg.Store.Driver, cfg.Store.SQLitePath); err != nil {
		return nil, nil, fmt.Errorf("apply pending restore: %w", err)
	}
	st, err := store.OpenWithOptions(cfg.Store.Driver, store.OpenOptions{
		SQLitePath: cfg.Store.SQLitePath,
		DSN:        cfg.Store.DSN,
	})
	if err != nil {
		return nil, nil, fmt.Errorf("open store: %w", err)
	}
	closer := &storeAndMCPCloser{inner: storeCloser(st)}

	if err := store.MigrateStore(st); err != nil {
		_ = closer.Close()
		return nil, nil, fmt.Errorf("settings secrets: %w", err)
	}
	if err := mcpexport.MigrateAllowlists(st); err != nil {
		_ = closer.Close()
		return nil, nil, fmt.Errorf("mcp export allowlist migration: %w", err)
	}

	// Resolve the active LLM provider. The mock/demo path (provider unset or
	// "mock", matching newLLM) keeps the YAML-built provider and neither seeds
	// profiles nor builds a Switch. Real deployments seed a default profile
	// from the YAML llm section on first boot and route through the Switch,
	// which resolves providers from stored profiles and hot-reloads on edit.
	provider := baseProvider
	var profileSrc *llm.StoreProfileSource
	switch strings.ToLower(cfg.LLM.Provider) {
	case "mock":
		// explicit demo/test path: keep the mock provider.
	default:
		// No provider or openai_compatible: route through stored model profiles
		// so models added in the console work without a restart. An empty llm
		// section seeds nothing.
		if strings.TrimSpace(cfg.LLM.Model) != "" {
			if err := seedModelProfile(st, cfg); err != nil {
				_ = closer.Close()
				return nil, nil, err
			}
		}
		profileSrc = &llm.StoreProfileSource{Store: st}
		sw := llm.NewSwitch(profileSrc)
		if cfg.LLM.APIMaxRetries != nil {
			sw.SetOpenAIMaxRetries(*cfg.LLM.APIMaxRetries)
		}
		c, h, idle, maxReq := llmTimeoutsFromConfig(cfg)
		sw.SetOpenAITimeouts(c, h, idle, maxReq)
		provider = sw
	}

	reg := tool.NewRegistry()

	// blob.Store is assembled before skill catalog and connector registration so
	// Catalog can List/Get skills/user/… and Apply can load connectors/<id>/… keys.
	// Artifact/workspace/channel-media still wait for sqlBackend below.
	blobStore, err := ensureBlobStore(context.Background(), cfg)
	if err != nil {
		_ = closer.Close()
		return nil, nil, fmt.Errorf("open blob store: %w", err)
	}

	skillCat, err := skill.LoadCatalog(cfg.SkillBuiltinDirs(), cfg.Skills.UserDir, blobStore)
	if err != nil {
		_ = closer.Close()
		return nil, nil, fmt.Errorf("load skill catalog: %w", err)
	}

	st.UpsertAgent(store.Agent{
		ID:          cfg.Agent.ID,
		System:      cfg.Agent.System,
		Skills:      append([]string(nil), cfg.Agent.Skills...),
		ToolBinding: cfg.Agent.ToolBinding,
	})

	messages, identities, err := openConversationAndIdentities(st, cfg)
	if err != nil {
		_ = closer.Close()
		return nil, nil, fmt.Errorf("open conversation/identity stores: %w", err)
	}
	mem, err := openMemory(st, cfg)
	if err != nil {
		_ = closer.Close()
		return nil, nil, fmt.Errorf("open memory store: %w", err)
	}
	var metaStore conversation.MetaStore
	if m, ok := messages.(conversation.MetaStore); ok {
		metaStore = m
	}
	for _, tm := range memory.Tools(mem, metaStore) {
		reg.RegisterSpecApproved(tm.Spec, tm.Invoker, false)
	}
	schedStore, err := openSchedule(st, cfg)
	if err != nil {
		_ = closer.Close()
		return nil, nil, fmt.Errorf("open schedule store: %w", err)
	}
	tm := schedule.CreateToolMeta(schedStore, scheduleMetaReader(metaStore), nil)
	reg.RegisterSpecApproved(tm.Spec, tm.Invoker, true)
	_ = reg.RegisterArgsPrecheck(schedule.CreateName, schedule.ValidateCreateArgs)
	ftm := schedule.FollowupToolMeta(schedStore, scheduleMetaReader(metaStore), nil)
	reg.RegisterSpecApproved(ftm.Spec, ftm.Invoker, true)
	_ = reg.RegisterArgsPrecheck(schedule.FollowupName, schedule.ValidateFollowupArgs)
	skillUsage, err := openSkillUsage(st, cfg)
	if err != nil {
		_ = closer.Close()
		return nil, nil, fmt.Errorf("open skill usage store: %w", err)
	}
	if skillCat != nil {
		skillCat.Usage = skillUsage
		skill.SeedUsageInstalled(skillCat, skillUsage, time.Now().UTC())
		if n := skill.CurateArchives(skillCat, skillUsage, cfg.SkillArchiveAfterDays(), time.Now().UTC()); len(n) > 0 {
			log.Printf("skill curator: archived %d idle user skill(s): %v", len(n), n)
		}
		ptm := skill.ProposeToolMeta(skillCat)
		reg.RegisterSpecApproved(ptm.Spec, ptm.Invoker, true)
		_ = reg.RegisterArgsPrecheck(skill.ProposeName, skill.ValidateProposeArgs)
		utm := skill.UnarchiveToolMeta(skillCat)
		reg.RegisterSpecApproved(utm.Spec, utm.Invoker, true)
		_ = reg.RegisterArgsPrecheck(skill.UnarchiveName, skill.ValidateUnarchiveArgs)
	}
	pptm := capfill.ProposePluginToolMeta(st)
	reg.RegisterSpecApproved(pptm.Spec, pptm.Invoker, true)
	_ = reg.RegisterArgsPrecheck(capfill.ProposeName, capfill.ProposePluginArgsPrecheck(st))

	if err := registerConnector(st, reg, cfg, identities, blobStore, callbackCfg); err != nil {
		_ = closer.Close()
		return nil, nil, err
	}
	loadStoredConnectors(st, reg, cfg, identities, blobStore, callbackCfg)
	if err := loginmanage.SyncAll(st, blobStore); err != nil {
		log.Printf("loginmanage: SyncAll: %v", err)
	} else if err := skillCat.Reload(); err != nil {
		log.Printf("loginmanage: reload skills after SyncAll: %v", err)
	}
	if n := len(st.ListConnectors()); n > 0 {
		ids := make([]string, 0, n)
		for _, c := range st.ListConnectors() {
			ids = append(ids, c.ID)
		}
		log.Printf("persisted connectors restored from store: %v", ids)
	}

	// Artifact store needs the underlying SQL backend; eventbus.Notify wraps st
	// and would break a direct type assertion below.
	var sqlBackend store.SQLBackend
	if sb, ok := st.(store.SQLBackend); ok {
		sqlBackend = sb
	}

	hub := eventbus.NewHub()
	st = eventbus.Notify(st, hub)
	if profileSrc != nil {
		profileSrc.Store = st
	}

	webhookCfg, err := loadEventsWebhook(st, cfg)
	if err != nil {
		_ = closer.Close()
		return nil, nil, fmt.Errorf("load events webhook: %w", err)
	}
	dispatcher := webhook.NewDispatcher(st, webhookCfg)
	dispatcher.Attach(hub)
	webhookWorkerCtx, webhookWorkerCancel := context.WithCancel(context.Background())
	go dispatcher.StartWorker(webhookWorkerCtx)
	closer.stops = append(closer.stops, webhookWorkerCancel)

	inboxReg := inbox.NewRegistry()
	if err := seedInboxChannels(cfg, st, inboxReg); err != nil {
		_ = closer.Close()
		return nil, nil, fmt.Errorf("seed inbox channels: %w", err)
	}

	// Context compaction folds older history into a rolling summary before a
	// run when the prompt approaches the model context limit. On the
	// mock/demo path StoreProfileSource resolves no profile, so MaybeCompact
	// self-disables (returns false, nil) — no extra guard needed.
	var compactor *run.Compactor
	// Build the compactor whenever deps exist; the on/off switch is the hot
	// knob (baseline = cfg.CompactEnabled()), evaluated per-run in MaybeCompact.
	if messages != nil && provider != nil {
		if profileSrc == nil {
			profileSrc = &llm.StoreProfileSource{Store: st}
		}
		compactor = &run.Compactor{
			Messages:      messages,
			LLM:           provider,
			Profiles:      profileSrc,
			Threshold:     cfg.Conversation.CompactThreshold,
			ReserveTokens: cfg.Conversation.CompactReserveOutput,
			KeepRecent:    cfg.Conversation.CompactRecentMessages,
		}
	}

	// Decision layer. Order: System One (Ollama tev1 / compatible cloud or self-host)
	// when decide_systemone_base_url is set, then a dedicated chat profile
	// (RemoteMulti), then deterministic Rules. System One and the chat remote
	// stay inert until configured; the whole feature remains behind the hot
	// decide knobs (default off).
	//
	// decideSettingsHolder is assigned once the runtime holder is built below.
	// Getters read knobs live from it, so a runtime PATCH applies without
	// re-wiring.
	var decideSettingsHolder *runtimecfg.Holder
	liveKnobs := func() runtimecfg.Knobs {
		if decideSettingsHolder != nil {
			return decideSettingsHolder.Knobs()
		}
		return runtimecfg.Knobs{}
	}
	decisionProvider := decideProfileProvider{
		next: provider,
		profileID: func() string {
			return liveKnobs().DecideProfileID
		},
	}
	decider := decide.NewChain(
		newSystemOneLive(liveKnobs),
		decide.NewRemoteMulti(decisionProvider),
		decide.NewRules(),
	)

	engine := &run.Engine{
		Store:                   st,
		LLM:                     provider,
		Tools:                   reg,
		MaxSteps:                cfg.Run.MaxSteps,
		MaxDuration:             time.Duration(cfg.Run.MaxDurationSec) * time.Second,
		MaxTotalTokens:          cfg.Run.MaxTotalTokens,
		ToolTimeout:             time.Duration(cfg.Run.ToolTimeoutSec) * time.Second,
		ParallelToolLimit:       cfg.Run.ParallelToolLimit,
		LaseGateEnabled:         cfg.Run.LaseGateEnabled,
		LaseConfidenceThreshold: cfg.Run.LaseConfidenceThreshold,
		HITLApprovalTTL:         cfg.HITLApprovalTTL(),
		Messages:                messages,
		MaxMessages:             cfg.Conversation.MaxMessages,
		Compactor:               compactor,
		Identities:              identities,
		Skills:                  skillCat,
		Memory:                  mem,
		Decider:                 decider,
	}
	engine.SetConnectorGroups(cfg.ConnectorGroups)
	if groups, _, gerr := loadConnectorGroupsOverlay(st, cfg.ConnectorGroups); gerr == nil {
		engine.SetConnectorGroups(groups)
	}
	if em := strings.TrimSpace(cfg.LLM.EmbeddingModel); em != "" {
		env := cfg.LLM.APIKeyEnv
		if env == "" {
			env = "BAIZE_API_KEY"
		}
		engine.SetToolEmbedder(toolindex.NewOpenAIEmbedder(cfg.LLM.BaseURL, os.Getenv(env), em))
	}
	toolRet := toolretrieval.NewManager(st, engine.SetToolEmbedder)
	// YAML embedding_model wins when set; otherwise restore UI-persisted Ollama preference.
	if strings.TrimSpace(cfg.LLM.EmbeddingModel) == "" {
		toolRet.Restore(context.Background())
	}
	if meta, ok := messages.(conversation.MetaStore); ok {
		engine.Meta = meta
	}
	for _, tm := range engine.ContextTools() {
		reg.RegisterSpecApproved(tm.Spec, tm.Invoker, false)
	}
	for _, tm := range engine.GoalTools() {
		reg.RegisterSpecApproved(tm.Spec, tm.Invoker, false)
	}
	for _, tm := range engine.ProbeTools() {
		reg.RegisterSpecApproved(tm.Spec, tm.Invoker, false)
	}
	for _, tm := range engine.SpawnTools() {
		reg.RegisterSpecApproved(tm.Spec, tm.Invoker, false)
	}
	srv := api.NewServer(st, reg, engine)
	if sw, ok := provider.(*llm.Switch); ok {
		// Fallback models must honor model budgets just like Auto/manual routing.
		sw.SetFallbackBlocked(srv.OverBudgetModelIDs)
	}
	cfgCopy := cfg
	srv.Config = &cfgCopy
	srv.ConfigPath = configPath
	srv.Hub = hub
	logFmt := cfg.Runtime.LogFormat
	if v := strings.TrimSpace(os.Getenv("BAIZE_LOG_FORMAT")); v != "" {
		logFmt = v
	}
	applog.Init(logFmt)
	mx := metricsx.New()
	mx.AttachHub(hub)
	srv.MetricsHandler = mx.Handler()
	registerOpsMetrics(mx, srv)
	srv.MCPExportMetrics = mx.RecordExportCall
	srv.Webhook = dispatcher
	srv.Inbox = inboxReg
	srv.InboxLimiter = inbox.NewRateLimiter(inbox.DefaultRateLimit, inbox.DefaultRateWindow)
	srv.MCPExportEnabled = cfg.MCPExportEnabled()
	srv.SkillCatalog = skillCat
	srv.Identities = identities
	srv.Messages = messages
	srv.Memory = mem
	srv.Schedules = schedStore
	srv.DefaultAgentID = cfg.Agent.ID
	srv.LLM = provider
	srv.ToolRetrieval = toolRet
	otelCtl := otelx.NewController()
	otelCtl.AttachHub(hub)
	srv.Otel = otelCtl
	srv.MCPExportTrace = otelCtl.RecordExportCall
	closer.stops = append(closer.stops, func() {
		_ = otelCtl.Shutdown(context.Background())
	})
	sysOneRet := systemoneenable.NewManager(st, func(c systemoneenable.Config) {
		if decideSettingsHolder == nil {
			return
		}
		base, key, model := c.BaseURL, c.APIKey, c.Model
		_ = decideSettingsHolder.ApplyKnobs(context.Background(), st, runtimecfg.KnobsPatch{
			DecideSystemOneBaseURL: &base,
			DecideSystemOneAPIKey:  &key,
			DecideSystemOneModel:   &model,
		})
	})
	srv.SystemOneEnable = sysOneRet
	srv.CallbackSecret = callbackSecret
	srv.CallbackLimiter = callbackLimiter
	srv.CallbackSigner = callbackSigner
	srv.CallbackPublicBase = callbackPublicBase
	srv.CallbackTTL = callbackTTL
	srv.CORSAllowOrigins = parseCORSOrigins(os.Getenv("BAIZE_CORS_ORIGINS"))

	// Artifact, workspace, and channel-media still require SQL metadata and
	// stay behind sqlBackend; they reuse the blobStore opened above.
	var channelMedia *channelmedia.Store
	if sqlBackend != nil {
		artStore, err := artifact.NewStore(blobStore, sqlBackend)
		if err != nil {
			_ = closer.Close()
			return nil, nil, fmt.Errorf("open artifact store: %w", err)
		}
		reg.RegisterSpec(analysis.ToolSpec(), analysis.Invoker(artStore))
		srv.Artifacts = artStore

		// Inbound channel images (e.g. WeChat) persist to the same blob store
		// under "channel-media/" so they render inline in the web UI, and are
		// served back by the API with the owning conversation's ACL.
		channelMedia = channelmedia.New(blobStore)
		srv.ChannelMedia = channelMedia
		// Web-uploaded chat attachments persist to the same channel-media
		// namespace so they render inline / download from the user bubble.
		srv.ChatMedia = channelMedia

		// Per-conversation file workspace reuses the same blob.Store
		// (artifacts use the "artifacts/" prefix; workspace uses
		// "workspaces/"). Register the 5 built-in file tools (no approval
		// gate) and wire both the API (attachment persistence) and the
		// engine (cold-resume image rebuild).
		ws := workspace.New(blobStore, workspace.WithVision(func() bool {
			return provider != nil && provider.SupportsVision()
		}))
		for _, tm := range workspace.Tools(ws) {
			reg.RegisterSpecApproved(tm.Spec, tm.Invoker, false)
		}
		srv.Workspace = ws
		engine.Workspace = ws
		engine.ImagePartResolver = func(convID, wsPath string) (llm.ContentPart, bool) {
			return ws.ResolveImagePart(context.Background(), convID, wsPath)
		}
	}
	srv.AuthMode = authcred.NormalizeMode(cfg.Connector.Auth.Mode)
	srv.AuthWhitelist = cfg.Connector.Auth.Passthrough.Headers

	op, err := controlplane.ResolveSecret(cfg.ControlPlane.OperatorToken)
	if err != nil {
		_ = closer.Close()
		return nil, nil, fmt.Errorf("control_plane.operator_token: %w", err)
	}
	adm, err := controlplane.ResolveSecret(cfg.ControlPlane.AdminToken)
	if err != nil {
		_ = closer.Close()
		return nil, nil, fmt.Errorf("control_plane.admin_token: %w", err)
	}
	viewer, err := controlplane.ResolveSecret(cfg.ControlPlane.ViewerToken)
	if err != nil {
		_ = closer.Close()
		return nil, nil, fmt.Errorf("control_plane.viewer_token: %w", err)
	}
	var operators []controlplane.Operator
	for _, entry := range cfg.ControlPlane.Operators {
		token, err := controlplane.ResolveSecret(entry.Token)
		if err != nil {
			_ = closer.Close()
			return nil, nil, fmt.Errorf("control_plane.operators[%s]: %w", entry.ID, err)
		}
		if token == "" {
			continue
		}
		operators = append(operators, controlplane.Operator{ID: entry.ID, Token: token})
	}
	srv.OperatorToken = op
	srv.AdminToken = adm
	srv.ViewerToken = viewer
	srv.ViewerWorkspace = strings.TrimSpace(cfg.ControlPlane.ViewerWorkspace)
	srv.Operators = operators

	// Hot-reloadable runtime settings: build from config baseline + persisted KV
	// overrides, inject into engine/compactor/server, and start a TTL refresh so
	// cross-replica PATCHes converge. nil holder never happens here (always
	// built), but consumers still nil-guard for tests.
	runtimeHolder := buildRuntimeHolder(cfg, st, op, adm, operators)
	decideSettingsHolder = runtimeHolder
	engine.Settings = runtimeHolder
	srv.Settings = runtimeHolder
	sysOneRet.Restore(context.Background())
	// DP-4: adapt the decide layer to llm.TierAdvisor. The advisor reads the
	// hot decide knobs live, so this single wiring survives settings changes.
	srv.TierAdvisor = &routeTierAdvisor{settings: runtimeHolder, decider: decider}
	// Prefer effective (YAML + KV) over the YAML-only value captured earlier.
	srv.CallbackPublicBase = runtimeHolder.PublicBaseURL()
	engine.HITLLinkURL = newHITLLinkURLFunc(callbackSecret, runtimeHolder.PublicBaseURL, cfg.HITLApprovalTTL(), st)
	obs := runtimeHolder.Observability()
	applog.Init(obs.LogFormat)
	if err := otelCtl.Apply(context.Background(), otelx.Config{
		Endpoint:    obs.OtelOTLPEndpoint,
		ServiceName: obs.OtelServiceName,
	}); err != nil {
		otelx.LogStartError(err)
	}
	if compactor != nil {
		compactor.Settings = runtimeHolder
	}
	refreshCtx, refreshCancel := context.WithCancel(context.Background())
	closer.stops = append(closer.stops, refreshCancel)

	rt := &storeRuntime{
		hub:         hub,
		closer:      closer,
		srv:         srv,
		engine:      engine,
		compactor:   compactor,
		dispatcher:  dispatcher,
		profiles:    profileSrc,
		reg:         reg,
		inboxReg:    inboxReg,
		holder:      runtimeHolder,
		callbackCfg: callbackCfg,
		blobs:       blobStore,
		configPath:  configPath,
		cfg:         srv.Config,
		raw:         closer.inner,
		effective: config.StoreOverlay{
			Driver:     cfg.Store.Driver,
			SQLitePath: cfg.Store.SQLitePath,
			DSN:        cfg.Store.DSN,
		},
	}
	rt.setWrapped(st)
	if settled, rerr := engine.ReconcileHITL(time.Now()); rerr != nil {
		log.Printf("hitl reconcile: %v", rerr)
	} else if settled > 0 {
		log.Printf("hitl reconcile: settled %d waiting run(s)", settled)
	}
	srv.HotSwapStore = rt.HotSwap
	srv.ReloadConfig = rt.ReloadLayeredConfig
	srv.ApplyConnectorGroups = engine.SetConnectorGroups
	srv.EffectiveStoreDriver = func() string { return rt.EffectiveStore().Driver }
	srv.StoreConfigMismatch = rt.StoreConfigMismatch
	engine.DispatchJob = func(job middleware.Job) {
		srv.Dispatch(context.Background(), job)
	}
	engine.OnChildTerminal = func(parentRunID string, receipt run.GroupRunReceipt) {
		raw, _ := json.Marshal(receipt)
		srv.Dispatch(context.Background(), middleware.Job{
			RunID:            parentRunID,
			Kind:             middleware.KindChildReceipt,
			ChildReceiptJSON: string(raw),
		})
	}

	go runtimeHolder.StartRefreshFunc(refreshCtx, rt.current, runtimeRefreshInterval)

	if dir := dataDir(cfg); dir != "" {
		srv.DataDir = dir
	}
	srv.Blobs = blobStore
	// Long-lived context for channel inbound loops; cancelled first on
	// shutdown (per-channel Stop closures run after and drain their loops).
	runCtx, runCancel := context.WithCancel(context.Background())
	closer.stops = append(closer.stops, runCancel)
	if _, err := wireChannels(channelDeps{
		srv:            srv,
		getStore:       rt.current,
		messages:       messages,
		engine:         engine,
		provider:       provider,
		defaultAgentID: srv.DefaultAgentID,
		channelMedia:   channelMedia,
		blobs:          blobStore,
		runCtx:         runCtx,
		closer:         closer,
		cfg:            cfg,
	}); err != nil {
		_ = closer.Close()
		return nil, nil, fmt.Errorf("wire channels: %w", err)
	}

	// 装配 middleware 驱动（队列/事件总线/限流）。此后三个入队点（HTTP
	// Dispatch、run_start、渠道 AfterCreateRun）走驱动队列 + worker 池竞争
	// 消费，不再走 nil 队列的本地 goroutine；崩溃调和器周期性把租约过期的
	// 孤儿 run 重新入队。memory 为默认驱动；redis 驱动在任务 9 接入。
	// driver 名在此再归一一次：config.Normalize 已保证默认 memory，但测试
	// 可能直接构造 config.Config 而不经过 Normalize。
	driver := strings.ToLower(strings.TrimSpace(cfg.Middleware.Driver))
	if driver == "" {
		driver = "memory"
	}
	mw, err := middleware.Open(context.Background(), driver, middleware.Options{
		WorkerConcurrency: cfg.Middleware.WorkerConcurrency,
		LeaseTTL:          time.Duration(cfg.Middleware.LeaseTTLSec) * time.Second,
		ReconcileInterval: time.Duration(cfg.Middleware.ReconcileIntervalSec) * time.Second,
		Redis: middleware.RedisOptions{
			Addr:          cfg.Middleware.Redis.Addr,
			DB:            cfg.Middleware.Redis.DB,
			Username:      cfg.Middleware.Redis.Username,
			Password:      redisPasswordFromEnv(cfg.Middleware.Redis.PasswordEnv),
			Stream:        cfg.Middleware.Redis.Stream,
			ConsumerGroup: cfg.Middleware.Redis.ConsumerGroup,
			EventsChannel: cfg.Middleware.Redis.EventsChannel,
		},
	})
	if err != nil {
		_ = closer.Close()
		return nil, nil, fmt.Errorf("open middleware driver %q: %w", driver, err)
	}
	srv.Queue = mw.Queue
	srv.LeaseTTL = time.Duration(cfg.Middleware.LeaseTTLSec) * time.Second

	// redis 驱动下用分布式 BudgetLimiter 覆盖 inbox/callback 入站限流；
	// memory 驱动不设 Gate，继续走进程内 InboxLimiter/CallbackLimiter。
	// 内存默认限流器仍保留（gate 优先），既有测试可依赖字段非 nil。
	if driver == "redis" {
		if bl, ok := mw.Limiter.(middleware.BudgetLimiter); ok {
			srv.InboxGate = func(channelID string) bool {
				return bl.AllowBudget("baize:rl:inbox:"+channelID, inbox.DefaultRateLimit, inbox.DefaultRateWindow)
			}
			srv.CallbackGate = func(runID string) bool {
				return bl.AllowBudget("baize:rl:cb:"+runID, plugincallback.DefaultBudget, plugincallback.DefaultWindow)
			}
		}
	}

	// 跨副本发布：本地 AppendEvent 经 Notify → Hub.Publish 后，再经 Bus
	// 发出 RunEventNudge。跳过 external.nudge，避免 BridgeToHub 回环。
	// memory bus 的 PublishRunEvent 只写本地 channel，语义无接受。
	hub.OnEvent(func(runID string, ev eventbus.IndexedEvent) {
		if ev.Event.Type == "external.nudge" {
			return
		}
		if err := mw.Bus.PublishRunEvent(context.Background(), runID, int64(ev.Index)); err != nil {
			log.Printf("middleware: publish run event nudge: %v", err)
		}
	})
	if driver == "redis" {
		hub.OnPendingChange(func() {
			if err := mw.Bus.PublishRunEvent(context.Background(), eventbus.PendingNudgeRunID, 0); err != nil {
				log.Printf("middleware: publish pending nudge: %v", err)
			}
		})
	}

	// 事件总线桥接：redis 驱动（任务 9）实现 BridgeToHub/Start，把跨副本
	// nudge 注入本地 Hub 并启动 Pub/Sub 订阅；memory 驱动的 bus 不实现该
	// 接口，类型断言失败即安全跳过（SSE/webhook 直接走进程内 Hub）。
	type hubBridge interface {
		BridgeToHub(hub *eventbus.Hub)
		Start(ctx context.Context)
	}
	mwCtx, mwCancel := context.WithCancel(context.Background())
	if b, ok := mw.Bus.(hubBridge); ok {
		b.BridgeToHub(hub)
		b.Start(mwCtx)
	}
	stopWorkers := mw.StartWorkers(mwCtx, srv)
	stopReconciler := mw.StartReconciler(mwCtx, reconcileStoreProxy{rt: rt}, time.Duration(cfg.Middleware.ReconcileIntervalSec)*time.Second)
	// closer.stops 逆序执行：本闭包最后追加、最先运行——先取消总线订阅并
	// 停 worker/调和器（等待在飞 job 收尾），再关队列；随后才轮到 IM 渠道、
	// webhook worker 与 store 的关闭，保证关停期间不再有新 job 入队/执行。
	closer.stops = append(closer.stops, func() {
		mwCancel()
		stopWorkers()
		stopReconciler()
		_ = mw.Close()
	})

	scanCtx, scanCancel := context.WithCancel(context.Background())
	closer.stops = append(closer.stops, scanCancel)
	go runScheduleScanner(scanCtx, rt, srv)
	go runHITLSweeper(scanCtx, engine)
	go srv.StartAttachmentRetention(scanCtx, 6*time.Hour)
	go srv.StartRunRetention(scanCtx, 6*time.Hour)
	go srv.StartMessageRetention(scanCtx, 6*time.Hour)
	go srv.StartArchiveRetention(scanCtx, 6*time.Hour)
	go srv.StartCostFinalizer(scanCtx, 5*time.Minute)
	go srv.StartBudgetAlerts(scanCtx, 5*time.Minute)
	go srv.StartOpsAlerts(scanCtx, 5*time.Minute)
	go srv.StartReplicaHeartbeat(scanCtx, 15*time.Second)
	go srv.StartEvalGateSchedule(scanCtx, 10*time.Minute)

	return srv, closer, nil
}

const scheduleScanInterval = 15 * time.Second

func runScheduleScanner(ctx context.Context, rt *storeRuntime, srv *api.Server) {
	if srv != nil && srv.Schedules != nil {
		if err := srv.Schedules.ClearStalePending(time.Now().UTC()); err != nil {
			log.Printf("schedule scan: clear stale pending: %v", err)
		}
	}
	ticker := time.NewTicker(scheduleScanInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			tickScheduleScan(rt, srv, now)
		}
	}
}

func tickScheduleScan(rt *storeRuntime, srv *api.Server, now time.Time) {
	if srv == nil || srv.Schedules == nil {
		return
	}
	var meta schedule.MetaReader
	if srv.Messages != nil {
		if m, ok := srv.Messages.(conversation.MetaStore); ok {
			meta = scheduleMetaReader(m)
		}
	}
	opener := api.NewScheduleRunOpener(srv)
	runStatus := func(runID string) (string, bool, error) {
		st := rt.current()
		if st == nil {
			return "", false, nil
		}
		runRec, err := st.GetRun(runID)
		if err != nil {
			return "", false, err
		}
		switch runRec.Status {
		case store.StatusSucceeded, store.StatusFailed, store.StatusCancelled, store.StatusRejected:
			return string(runRec.Status), true, nil
		default:
			return string(runRec.Status), false, nil
		}
	}
	if err := schedule.Scan(srv.Schedules, meta, opener, runStatus, now); err != nil {
		log.Printf("schedule scan: %v", err)
	}
}

// redisPasswordFromEnv resolves the redis password from the named environment
// variable. An empty env name means no password.
func redisPasswordFromEnv(env string) string {
	if env == "" {
		return ""
	}
	return os.Getenv(env)
}

// parseCORSOrigins splits BAIZE_CORS_ORIGINS (comma-separated). Empty input → nil.
func parseCORSOrigins(raw string) []string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	var out []string
	for _, p := range strings.Split(raw, ",") {
		p = strings.TrimSpace(p)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

// ensureBlobStore always opens a blob.Store. When storage.driver is unset,
// defaults to memory so demo / in-process runs need no disk; yaml-configured
// file/s3 are honored. The file driver roots under dataDir when
// storage.file.root_dir is unset, preserving the historical <dataDir>/artifacts layout.
func ensureBlobStore(ctx context.Context, cfg config.Config) (blob.Store, error) {
	driver := strings.ToLower(strings.TrimSpace(cfg.Storage.Driver))
	if driver == "" {
		driver = "memory"
	}
	opts := blob.Options{
		File: blob.FileOptions{RootDir: cfg.Storage.File.RootDir},
		S3: blob.S3Options{
			Endpoint:   cfg.Storage.S3.Endpoint,
			Region:     cfg.Storage.S3.Region,
			Bucket:     cfg.Storage.S3.Bucket,
			Prefix:     cfg.Storage.S3.Prefix,
			AccessKey:  s3CredFromEnv(cfg.Storage.S3.AccessKeyEnv),
			SecretKey:  s3CredFromEnv(cfg.Storage.S3.SecretKeyEnv),
			UseSSL:     cfg.StorageUseSSL(),
			PathStyle:  cfg.Storage.S3.PathStyle,
			AutoCreate: cfg.Storage.S3.AutoCreateBucket,
		},
	}
	if driver == "file" && opts.File.RootDir == "" {
		opts.File.RootDir = dataDir(cfg)
		if opts.File.RootDir == "" {
			opts.File.RootDir = "./data"
		}
	}
	return blob.Open(ctx, driver, opts)
}

// s3CredFromEnv resolves an S3 credential from the named environment variable.
func s3CredFromEnv(env string) string {
	if env == "" {
		return ""
	}
	return os.Getenv(env)
}

// channelDeps carries the shared assembly dependencies into the generic
// channel wiring loop. Each Bootstrapper channel builds its own Runtime from
// these via channel.BuildDeps.
type channelDeps struct {
	srv            *api.Server
	getStore       func() store.Store
	messages       conversation.Store
	engine         *run.Engine
	provider       llm.Provider
	defaultAgentID string
	channelMedia   *channelmedia.Store
	blobs          blob.Store
	runCtx         context.Context
	closer         *storeAndMCPCloser
	cfg            config.Config
}

// wireChannels iterates every registered channel Descriptor, builds the
// channel, and assembles it: channels implementing channel.Bootstrapper build
// their own Runtime (from persisted per-channel settings), are added to the
// outbound router, and conditionally start their inbound loop. The router is
// wired as the single Outbound/OutboundExtras for both the api server and the
// run engine; non-Bootstrapper channels are registered for future use only.
//
// When cfg.Channels is empty (section omitted), every registered channel is
// auto-wired once by its type name — identical to the pre-declarative-config
// behavior — except Descriptor.DeclarativeOnly types (the webhook channel),
// which require per-instance opaque config and support multiple instances, so
// they are never auto-wired on the legacy path. With no in-process IM channel
// registered, the legacy path wires zero IM channels; IM accounts are declared
// explicitly via channels: (webhook instances). When cfg.Channels lists
// entries, each entry wires one named instance (the entry name, defaulting to
// the type); a type is wired only when its entry is enabled:true, while a
// built-in default not listed at all (Descriptor.EnabledByDefault) stays
// wired — this keeps partial declarative configs backward compatible. An
// explicit enabled:false always wins. Duplicate instance
// names, duplicate instance sources, or unknown channel types fail fast.
// Per-entry config.creds_dir overrides the descriptor DefaultCredsDir; other
// opaque config keys (including "name" and "source") are passed through.
func wireChannels(d channelDeps) (*channel.Router, error) {
	meta, ok := d.messages.(conversation.MetaStore)
	if !ok {
		return nil, fmt.Errorf("conversation store does not support meta")
	}
	declarative := len(d.cfg.Channels) > 0

	// resolveModel performs task-aware Auto routing for inbound channel
	// messages (which have no manual model picker). It is read live on every
	// inbound message so adding/editing a model in Settings takes effect
	// without restart. Returns the picked profile id ("" = Switch primary),
	// whether an image turn can reach a vision-capable model, and whether any
	// model is configured at all. The policy is shared with the interactive web
	// path via llm.ResolveModel.
	resolveModel := func(sig llm.TaskSignals) (id string, visionOK, hasModels bool) {
		var st store.Store
		if d.getStore != nil {
			st = d.getStore()
		}
		if st == nil {
			return "", false, false
		}
		list, err := st.ListModelProfiles()
		if err != nil || len(list) == 0 {
			return "", false, len(list) > 0
		}
		sel, ok := llm.ResolveModel(llm.AutoProfileID, sig, llm.RoutingProfilesFrom(list),
			llm.WithTierAdvisor(d.srv.TierAdvisor))
		return sel.ProfileID, ok, true
	}

	router := channel.NewRouter()
	var liveStore store.Store
	if d.getStore != nil {
		liveStore = d.getStore()
	}
	deps := channel.BuildDeps{
		Store:          liveStore,
		Meta:           meta,
		Messages:       d.messages,
		DefaultAgentID: d.defaultAgentID,
		Media:          d.channelMedia,
		IndexAttachment: func(ctx context.Context, convID, object, filename, mime string, size int64) {
			if d.getStore == nil {
				return
			}
			st := d.getStore()
			if st == nil {
				return
			}
			_ = st.AddConversationAttachment(store.ConversationAttachment{
				ConversationID: convID,
				Object:         object,
				Filename:       filename,
				MediaType:      mime,
				SizeBytes:      size,
				CreatedAt:      time.Now().UTC(),
			})
		},
		ResolveModel: resolveModel,
		// DP-0: expose the deterministic classifier so channel inbound records
		// the desired tier on model.routed.
		Classify: func(sig llm.TaskSignals) string {
			return llm.ClassifyTask(sig)
		},
		AfterCreateRun: func(ctx context.Context, runRec *store.Run, userParts []llm.ContentPart) error {
			d.srv.Dispatch(context.Background(), middleware.Job{
				RunID:     runRec.ID,
				Kind:      middleware.KindRun,
				AgentID:   runRec.AgentID,
				Input:     runRec.Input,
				UserParts: api.PartsToMiddleware(userParts),
			})
			return nil
		},
		ResumeHITL: func(ctx context.Context, runID string, approve bool, comment string) error {
			var parts []llm.ContentPart
			if runRec, err := d.srv.Store.GetRun(runID); err == nil && runRec != nil {
				parts = d.srv.HydrateRunUserParts(ctx, runID, runRec.ConversationID, runRec.Input)
			}
			return d.engine.ContinueFromHITL(ctx, runID, run.Decision{
				Approve:    approve,
				Comment:    comment,
				Role:       controlplane.RoleFrom(ctx),
				OperatorID: controlplane.OperatorIDFrom(ctx),
				UserParts:  parts,
			})
		},
		// api.Server implements channel.RouteRegistrar: channels such as the
		// webhook channel mount their own inbound HTTP routes during Bootstrap.
		Routes:  d.srv,
		DataDir: dataDir(d.cfg),
		Persist: liveStore,
		Blobs:   d.blobs,
	}

	// seenSource tracks the SourceSourced.Source() each successfully built
	// instance registered under. The source-keyed router silently overwrites
	// duplicate sources, so fail fast instead of hiding one instance.
	seenSource := map[string]string{}

	// assemble builds and wires one instance. instName is the api handle key
	// (descriptor type name for the legacy path; configured instance name for
	// declarative). overrides carries the instance's opaque config keys; chCfg
	// seeds "name" (per-instance name read by multi-instance factories such as
	// webhook) and the descriptor default creds dir.
	assemble := func(desc channel.Descriptor, instName string, overrides map[string]string) error {
		chCfg := channel.Config{"name": instName, "creds_dir": desc.DefaultCredsDir}
		for k, v := range overrides {
			chCfg[k] = v
		}
		ch, err := desc.Build(chCfg)
		if err != nil {
			return fmt.Errorf("open channel %s: %w", instName, err)
		}
		if ss, ok := ch.(channel.SourceSourced); ok {
			src := strings.TrimSpace(ss.Source())
			if src != "" {
				if prior, dup := seenSource[src]; dup {
					return fmt.Errorf("duplicate channel source %q (instances %q and %q)", src, prior, instName)
				}
				seenSource[src] = instName
			}
		}
		handle := &api.ChannelHandle{
			Name:     instName,
			Channel:  ch,
			CredsDir: chCfg["creds_dir"],
			RunCtx:   d.runCtx,
		}
		if bs, isBoot := ch.(channel.Bootstrapper); isBoot {
			rt, dir, start, err := bs.Bootstrap(deps)
			if err != nil {
				return fmt.Errorf("bootstrap channel %s: %w", instName, err)
			}
			handle.Runtime = rt
			if rt != nil && d.srv != nil {
				// One guard shared by UI/API and every channel runtime.
				rt.RunStarts = d.srv.RunStarts
			}
			if rt != nil && start {
				// Resume text batches queued before the restart. Disabled
				// channels keep their rows for the next successful start.
				rt.RestorePending(ch)
			}
			if dir != "" {
				handle.CredsDir = dir
			}
			router.Add(ch)
			router.BindRuntime(rt)

			// Shutdown: Stop closures run in reverse registration order.
			stopCh := ch
			d.closer.stops = append(d.closer.stops, func() {
				stopCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				_ = stopCh.Stop(stopCtx)
			})

			if start {
				if err := ch.Start(d.runCtx); err != nil {
					log.Printf("%s channel: start skipped: %v", instName, err)
				} else {
					log.Printf("%s channel: started (creds_dir=%s)", instName, handle.CredsDir)
				}
			}
		}
		d.srv.RegisterChannel(handle)
		return nil
	}

	if !declarative {
		// Legacy/back-compat: with no channels: section, auto-wire every
		// registered descriptor once by its type name. DeclarativeOnly types
		// (webhook) are skipped: they require per-instance opaque config and
		// support multiple instances, so there is no sensible single instance
		// to build here.
		for _, desc := range channel.Descriptors() {
			if desc.DeclarativeOnly {
				continue
			}
			if err := assemble(desc, desc.Name, nil); err != nil {
				return nil, err
			}
		}
	} else {
		seenName := map[string]bool{}
		listedType := map[string]bool{}
		for _, cc := range d.cfg.Channels {
			listedType[strings.TrimSpace(cc.Type)] = true
		}
		for _, cc := range d.cfg.Channels {
			typ := strings.TrimSpace(cc.Type)
			if typ == "" {
				continue
			}
			desc, ok := channel.Describe(typ)
			if !ok {
				return nil, fmt.Errorf("unknown channel type %q", typ)
			}
			instName := strings.TrimSpace(cc.Name)
			if instName == "" {
				instName = typ
			}
			if seenName[instName] {
				return nil, fmt.Errorf("duplicate channel instance name %q", instName)
			}
			seenName[instName] = true
			if !cc.Enabled {
				log.Printf("%s channel: disabled by config; skipped", instName)
				continue
			}
			if err := assemble(desc, instName, cc.Config); err != nil {
				return nil, err
			}
		}
		// Built-in defaults not explicitly listed stay wired (back-compat).
		for _, desc := range channel.Descriptors() {
			if desc.EnabledByDefault && !listedType[desc.Name] {
				if err := assemble(desc, desc.Name, nil); err != nil {
					return nil, err
				}
			}
		}
	}

	d.srv.Outbound = router
	d.srv.OutboundExtras = router.Extras
	d.engine.Meta = meta
	d.engine.Outbound = router
	d.engine.OutboundExtras = router.Extras
	return router, nil
}

func dataDir(cfg config.Config) string {
	switch strings.ToLower(cfg.Store.Driver) {
	case "sqlite":
		if strings.TrimSpace(cfg.Store.SQLitePath) != "" {
			return filepath.Dir(cfg.Store.SQLitePath)
		}
	case "postgres":
		return "./data"
	}
	return ""
}

// loadEventsWebhook returns the persisted events webhook config, seeding from
// YAML defaults when the settings KV is empty.
func loadEventsWebhook(st store.Store, cfg config.Config) (webhook.Config, error) {
	raw, ok, err := st.GetSetting(store.SettingKeyEventsWebhook)
	if err != nil {
		return webhook.Config{}, err
	}
	if ok && len(raw) > 0 {
		var out webhook.Config
		if err := json.Unmarshal(raw, &out); err != nil {
			return webhook.Config{}, err
		}
		return out, nil
	}
	def := webhook.Config{
		URL:     cfg.Events.Webhook.URL,
		Headers: cfg.Events.Webhook.Headers,
	}
	if def.Headers == nil {
		def.Headers = map[string]string{}
	}
	b, err := json.Marshal(def)
	if err != nil {
		return webhook.Config{}, err
	}
	if err := st.UpsertSetting(store.SettingKeyEventsWebhook, b); err != nil {
		return webhook.Config{}, err
	}
	return def, nil
}

// seedInboxChannels loads channel config from the settings KV when present,
// otherwise seeds from YAML and persists generated secrets to the store.
func seedInboxChannels(cfg config.Config, st store.Store, reg *inbox.Registry) error {
	key, _ := settingscrypto.KeyFromEnv()
	raw, ok, err := st.GetSetting(store.SettingKeyInboxChannels)
	if err != nil {
		return err
	}
	if ok && len(raw) > 0 {
		var channels []inbox.Channel
		if err := json.Unmarshal(raw, &channels); err != nil {
			return err
		}
		for i := range channels {
			plain, err := settingscrypto.Open(key, channels[i].Secret)
			if err != nil {
				return err
			}
			channels[i].Secret = plain
		}
		reg.Replace(channels)
		return nil
	}

	channels := append([]inbox.Channel(nil), cfg.Inbox.Channels...)
	for i := range channels {
		if strings.TrimSpace(channels[i].Secret) == "" {
			channels[i].Secret = inbox.GenerateSecret()
			log.Printf("warning: inbox channel %q had empty secret; generated and persisted to store", channels[i].ID)
		}
	}
	reg.Replace(channels)
	toStore := make([]inbox.Channel, len(channels))
	for i, c := range channels {
		toStore[i] = c
		secret := strings.TrimSpace(c.Secret)
		if secret == "" {
			continue
		}
		sealed, err := settingscrypto.Seal(key, secret)
		if err != nil {
			return err
		}
		toStore[i].Secret = sealed
	}
	b, err := json.Marshal(toStore)
	if err != nil {
		return err
	}
	return st.UpsertSetting(store.SettingKeyInboxChannels, b)
}

// openConversationAndIdentities builds the conversation message store and the
// identity store based on the configured driver.
//
//   - memory driver: both stores are in-memory (PersistIdentities is ignored).
//   - sqlite/postgres: messages and (by default) identities use the shared SQL DB.
func openConversationAndIdentities(st store.Store, cfg config.Config) (conversation.Store, identity.Store, error) {
	driver := strings.ToLower(cfg.Store.Driver)
	if driver == "" {
		driver = "memory"
	}

	if driver == "memory" {
		return conversation.NewMemoryStore(), identity.NewMemoryStore(), nil
	}

	sqlBackend, ok := st.(store.SQLBackend)
	if !ok {
		return conversation.NewMemoryStore(), identity.NewMemoryStore(), nil
	}
	db := sqlBackend.DB()
	dialect := sqlBackend.Dialect()

	msgs, err := conversation.OpenSQL(db, dialect)
	if err != nil {
		return nil, nil, err
	}

	persist := cfg.Conversation.PersistIdentities
	if persist != nil && !*persist {
		return msgs, identity.NewMemoryStore(), nil
	}
	identities, err := identity.OpenSQL(db, dialect)
	if err != nil {
		return nil, nil, err
	}
	return msgs, identities, nil
}

// openMemory opens the account-memory Store using the same persistence driver
// as the primary store. sqlite/postgres share the SQL DB (CREATE IF NOT EXISTS
// so hot-swap onto the same file/DSN keeps existing tables).
func openMemory(st store.Store, cfg config.Config) (memory.Store, error) {
	driver := strings.ToLower(cfg.Store.Driver)
	if driver == "" {
		driver = "memory"
	}
	if driver == "memory" {
		return memory.NewMemoryStore(), nil
	}
	sqlBackend, ok := st.(store.SQLBackend)
	if !ok {
		return memory.NewMemoryStore(), nil
	}
	return memory.Open(driver, sqlBackend.DB())
}

func openSkillUsage(st store.Store, cfg config.Config) (skill.UsageStore, error) {
	driver := strings.ToLower(cfg.Store.Driver)
	if driver == "" {
		driver = "memory"
	}
	if driver == "memory" {
		return skill.NewMemoryUsageStore(), nil
	}
	sqlBackend, ok := st.(store.SQLBackend)
	if !ok {
		return skill.NewMemoryUsageStore(), nil
	}
	return skill.OpenUsage(driver, sqlBackend.DB())
}

func openSchedule(st store.Store, cfg config.Config) (schedule.Store, error) {
	driver := strings.ToLower(cfg.Store.Driver)
	if driver == "" {
		driver = "memory"
	}
	if driver == "memory" {
		return schedule.NewMemoryStore(), nil
	}
	sqlBackend, ok := st.(store.SQLBackend)
	if !ok {
		return schedule.NewMemoryStore(), nil
	}
	return schedule.Open(driver, sqlBackend.DB())
}

type nopCloser struct{}

func (nopCloser) Close() error { return nil }

func storeCloser(st store.Store) io.Closer {
	if c, ok := st.(io.Closer); ok {
		return c
	}
	return nopCloser{}
}

type storeAndMCPCloser struct {
	inner io.Closer
	stops []func()
}

func (c *storeAndMCPCloser) Close() error {
	for i := len(c.stops) - 1; i >= 0; i-- {
		if c.stops[i] != nil {
			c.stops[i]()
		}
	}
	connector.CloseAllMCPSessions()
	if c.inner != nil {
		return c.inner.Close()
	}
	return nil
}

func registerConnector(st store.Store, reg *tool.Registry, cfg config.Config, identities identity.Store, blobs blob.Store, cb connector.CallbackConfig) error {
	if strings.TrimSpace(cfg.Connector.ID) == "" {
		return nil
	}
	// YAML 省略 require_login 时传 nil，让 MergeCatalog 保留行上已持久化的
	// per-tool require_login；仅当 YAML 显式给出名单（含空数组）时才传指针，
	// 否则重启会把设置页勾选的 require_login 冲掉。
	var requireLogin *[]string
	if cfg.Connector.RequireLogin != nil {
		login := cfg.Connector.RequireLogin
		requireLogin = &login
	}
	// 同 require_login：YAML 省略 require_approval 时传 nil，保留设置页勾选的
	// per-tool 审批位；仅当 YAML 显式给出名单（含空数组=全部取消）时才传指针。
	var requireApproval *[]string
	if cfg.Connector.RequireApproval != nil {
		approval := cfg.Connector.RequireApproval
		requireApproval = &approval
	}
	_, _, _, err := connector.Apply(connector.ApplyInput{
		Store:                   st,
		Registry:                reg,
		Identities:              identities,
		Blobs:                   blobs,
		ID:                      cfg.Connector.ID,
		Type:                    cfg.Connector.Type,
		Spec:                    cfg.Connector.Spec,
		BaseURL:                 cfg.Connector.BaseURL,
		ExecutionCallbackURL:    cfg.Connector.ExecutionCallbackURL,
		RequireApproval:         requireApproval,
		RequireApprovalMutating: cfg.Connector.RequireApprovalMutating,
		RequireLogin:            requireLogin,
		Auth: store.ConnectorAuth{
			Mode:        cfg.Connector.Auth.Mode,
			Static:      store.StaticAuth{Headers: cfg.Connector.Auth.Static.Headers},
			Passthrough: store.PassThruAuth{Headers: cfg.Connector.Auth.Passthrough.Headers},
			VaultRef:    store.VaultRefAuth{Headers: cfg.Connector.Auth.VaultRef.Headers},
			Capture: store.CaptureAuth{
				ToolNameGlob:   cfg.Connector.Auth.Capture.ToolNameGlob,
				TokenJSONPaths: cfg.Connector.Auth.Capture.TokenJSONPaths,
				LabelJSONPaths: cfg.Connector.Auth.Capture.LabelJSONPaths,
				HeaderTemplate: cfg.Connector.Auth.Capture.HeaderTemplate,
				DefaultScheme:  cfg.Connector.Auth.Capture.DefaultScheme,
			},
			LoginSignals: cfg.Connector.Auth.LoginSignals,
		},
		TLS:                cfg.Connector.TLS,
		CallbackSigner:     cb.Signer,
		CallbackSecret:     cb.Secret,
		CallbackPublicBase: cb.PublicBase,
		CallbackTTL:        cb.TTL,
	})
	return err
}

// loadStoredConnectors re-applies every connector persisted in the Store other
// than the YAML-configured one. Apply re-merges the persisted catalog (so
// disabled rows and extra rows survive a restart) and re-registers only the
// enabled rows. Errors are logged but do not abort startup so a single bad
// connector cannot brick the runtime; the YAML connector is skipped because it
// was just registered by registerConnector.
func loadStoredConnectors(st store.Store, reg *tool.Registry, cfg config.Config, identities identity.Store, blobs blob.Store, cb connector.CallbackConfig) {
	for _, c := range st.ListConnectors() {
		if c.ID == cfg.Connector.ID {
			continue
		}
		_, _, _, err := connector.Apply(connector.ApplyInput{
			Store:                st,
			Registry:             reg,
			Identities:           identities,
			Blobs:                blobs,
			ID:                   c.ID,
			Type:                 c.Type,
			Spec:                 c.Spec,
			BaseURL:              c.BaseURL,
			ExecutionCallbackURL: c.ExecutionCallbackURL,
			Auth:                 c.Auth,
			TLS:                  c.TLS,
			MCP:                  c.MCP,
			// 重放已持久化连接器时传 nil：保留 catalog 行上的 per-tool 审批位，
			// 不把 connector 行上聚合的名单当成"整表重写"（merged 行的审批位
			// 本来就从 store 行保留，不会丢数据）。
			RequireApproval:    nil,
			RequireLogin:       nil, // preserve persisted per-tool require_login
			CallbackSigner:     cb.Signer,
			CallbackSecret:     cb.Secret,
			CallbackPublicBase: cb.PublicBase,
			CallbackTTL:        cb.TTL,
		})
		if err != nil {
			log.Printf("loadStoredConnectors: %s: %v", c.ID, err)
		}
	}
}

// seedModelProfile ensures at least one profile exists, seeding a default from
// the YAML llm section on first boot. The API key is resolved from the
// environment (api_key_env) at call time and is never stored; the profile
// keeps api_key_env so the Switch can resolve the key per request.
func seedModelProfile(st store.Store, cfg config.Config) error {
	list, err := st.ListModelProfiles()
	if err != nil {
		return err
	}
	if len(list) > 0 {
		return nil
	}
	env := cfg.LLM.APIKeyEnv
	if env == "" {
		env = "BAIZE_API_KEY"
	}
	seedName := cfg.LLM.Model
	if seedName == "" {
		seedName = "配置模型"
	}
	if _, err := st.UpsertModelProfile(store.ModelProfile{
		Name:            seedName,
		Provider:        "openai_compatible",
		BaseURL:         cfg.LLM.BaseURL,
		Model:           cfg.LLM.Model,
		APIKeyEnv:       env,
		DisableThinking: cfg.LLM.DisableThinking,
		ThinkingLevel:   cfg.LLM.ThinkingLevel,
		ThinkingDialect: cfg.LLM.ThinkingDialect,
		SupportsVision:  cfg.LLM.SupportsVision,
		ContextTokens:   128000,
		AutoTier:        llm.InferTier(cfg.LLM.Model),
	}); err != nil {
		return fmt.Errorf("seed model profile: %w", err)
	}
	return nil
}

func llmTimeoutsFromConfig(cfg config.Config) (connect, header, idle, maxReq time.Duration) {
	sec := func(p *int, def int) time.Duration {
		if p == nil {
			return time.Duration(def) * time.Second
		}
		if *p <= 0 {
			return 0
		}
		return time.Duration(*p) * time.Second
	}
	return sec(cfg.LLM.ConnectTimeoutSec, 10),
		sec(cfg.LLM.ResponseHeaderTimeoutSec, 60),
		sec(cfg.LLM.StreamIdleTimeoutSec, 120),
		sec(cfg.LLM.MaxRequestTimeoutSec, 120)
}

func applyLLMTimeouts(p *llm.OpenAI, cfg config.Config) {
	c, h, idle, maxReq := llmTimeoutsFromConfig(cfg)
	rebuild := false
	if c > 0 {
		p.ConnectTimeout = c
		rebuild = true
	}
	if h > 0 {
		p.ResponseHeaderTimeout = h
		rebuild = true
	}
	if idle > 0 {
		p.StreamIdleTimeout = idle
	}
	if maxReq > 0 {
		p.MaxRequestTimeout = maxReq
	}
	if rebuild {
		p.RebuildHTTPClient()
	}
}

func newLLM(cfg config.Config) (llm.Provider, error) {
	switch strings.ToLower(cfg.LLM.Provider) {
	case "", "mock":
		m := llm.NewMock()
		m.VisionSupported = cfg.LLM.SupportsVision
		return m, nil
	case "openai_compatible":
		env := cfg.LLM.APIKeyEnv
		if env == "" {
			env = "BAIZE_API_KEY"
		}
		p := llm.NewOpenAI(cfg.LLM.BaseURL, os.Getenv(env), cfg.LLM.Model)
		p.DisableThinking = cfg.LLM.DisableThinking
		p.ThinkingLevel = cfg.LLM.ThinkingLevel
		p.ThinkingDialect = cfg.LLM.ThinkingDialect
		p.VisionSupported = cfg.LLM.SupportsVision
		if cfg.LLM.APIMaxRetries != nil {
			p.MaxRetries = *cfg.LLM.APIMaxRetries
		}
		applyLLMTimeouts(p, cfg)
		return p, nil
	default:
		return nil, fmt.Errorf("unknown llm.provider: %s", cfg.LLM.Provider)
	}
}

func waitHealthy(url string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	client := &http.Client{Timeout: 500 * time.Millisecond}
	var last error
	for time.Now().Before(deadline) {
		resp, err := client.Get(url)
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return nil
			}
			last = fmt.Errorf("status %d", resp.StatusCode)
		} else {
			last = err
		}
		time.Sleep(100 * time.Millisecond)
	}
	if last == nil {
		last = fmt.Errorf("timeout")
	}
	return last
}

func localHTTPBase(listen string) string {
	host, port, err := net.SplitHostPort(listen)
	if err != nil {
		// listen may be ":8080"
		if strings.HasPrefix(listen, ":") {
			return "http://127.0.0.1" + listen
		}
		return "http://" + listen
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	return "http://" + net.JoinHostPort(host, port)
}

// newHITLLinkURLFunc builds the engine's optional approval-link builder. It
// stays fail-open: no public base, non-approval waits, expired waits and token
// signing errors all return an empty URL, leaving the channel text unchanged.
func newHITLLinkURLFunc(secret []byte, publicBase func() string, ttl time.Duration, st store.Store) func(*store.Run, *store.HITLPayload) string {
	if ttl <= 0 {
		ttl = hitllink.DefaultTTL
	}
	return func(runRec *store.Run, payload *store.HITLPayload) string {
		if runRec == nil || payload == nil {
			return ""
		}
		if payload.Kind != "" && payload.Kind != store.HITLKindApproval {
			return ""
		}
		base := ""
		if publicBase != nil {
			base = strings.TrimSpace(publicBase())
		}
		if base == "" || len(secret) == 0 {
			return ""
		}
		wait := run.HITLWaitingSince(st, runRec)
		if wait.IsZero() {
			return ""
		}
		token, _, err := hitllink.Issue(secret, runRec.ID, wait, ttl, time.Now())
		if err != nil {
			return ""
		}
		return hitllink.FormatURL(base, token)
	}
}

// resolveCallbackSecret returns the configured HMAC secret, or a freshly
// generated 32-byte ephemeral secret when none is configured. The second
// return is true when the secret was ephemeral so the caller can log it.
// An ephemeral secret is only valid for the lifetime of this process; tokens
// issued before a restart are invalid afterwards, which is acceptable for
// local dev but not for multi-process deployments.
func resolveCallbackSecret(configured string) ([]byte, bool) {
	if s := strings.TrimSpace(configured); s != "" {
		return []byte(s), false
	}
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		// rand.Read should never fail on modern systems; fall back to a
		// time-seeded-ish key to keep startup alive (still ephemeral).
		log.Printf("crypto/rand failed (%v); using weak ephemeral secret", err)
		for i := range buf {
			buf[i] = byte(time.Now().UnixNano() >> uint(i%8))
		}
	}
	return buf, true
}

func logUIHint(cfg config.Config, runtimeBase string) {
	if cfg.UI.Enabled {
		log.Printf("open %s/ui", runtimeBase)
	}
}
