package config

import (
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/rebornace/baize/internal/inbox"
	"github.com/rebornace/baize/internal/store"
	"gopkg.in/yaml.v3"
)

// ConnectorGroup bundles related connector ids for DP-2a eligibility expansion.
type ConnectorGroup struct {
	ID         string   `yaml:"id"`
	Connectors []string `yaml:"connectors"`
}

type Config struct {
	Listen string `yaml:"listen"`
	Store  struct {
		Driver     string `yaml:"driver"`
		SQLitePath string `yaml:"sqlite_path"`
		DSN        string `yaml:"dsn"`
	} `yaml:"store"`
	UI struct {
		Enabled bool `yaml:"enabled"`
	} `yaml:"ui"`
	LLM struct {
		Provider        string `yaml:"provider"`
		BaseURL         string `yaml:"base_url"`
		Model           string `yaml:"model"`
		APIKeyEnv       string `yaml:"api_key_env"`      // 默认 BAIZE_API_KEY
		DisableThinking bool   `yaml:"disable_thinking"` // DeepSeek V4：关闭 thinking 省 token
		ThinkingLevel   string `yaml:"thinking_level"`
		ThinkingDialect string `yaml:"thinking_dialect"`
		// SupportsVision declares whether the backing model accepts image parts.
		// Defaults to false; enable for vision-capable OpenAI-compatible models.
		SupportsVision bool `yaml:"supports_vision"`
		// EmbeddingModel is an OpenAI-compatible embedding model id used by
		// DP-2a Tool-RAG dense retrieval (same base_url / api key as chat).
		// Empty ⇒ lexical BM25 fallback only.
		EmbeddingModel string `yaml:"embedding_model"`
		// APIMaxRetries is retries after the first LLM HTTP attempt for
		// network / 429 / 5xx. nil → default 3; explicit 0 disables retries.
		APIMaxRetries *int `yaml:"api_max_retries"`
		// ConnectTimeoutSec bounds TCP dial + TLS handshake (default 10).
		ConnectTimeoutSec *int `yaml:"connect_timeout_sec"`
		// ResponseHeaderTimeoutSec bounds time to first response header (default 60).
		ResponseHeaderTimeoutSec *int `yaml:"response_header_timeout_sec"`
		// StreamIdleTimeoutSec bounds silence between SSE chunks (default 120).
		StreamIdleTimeoutSec *int `yaml:"stream_idle_timeout_sec"`
		// MaxRequestTimeoutSec bounds non-stream Chat (default 120).
		MaxRequestTimeoutSec *int `yaml:"max_request_timeout_sec"`
	} `yaml:"llm"`
	Skills struct {
		BuiltinDir  string   `yaml:"builtin_dir"`
		BuiltinDirs []string `yaml:"builtin_dirs"`
		UserDir     string   `yaml:"user_dir"`
		// ArchiveAfterDays archives idle user skills (default 30). 0 disables.
		ArchiveAfterDays *int `yaml:"archive_after_days"`
	} `yaml:"skills"`
	// ConnectorGroups names related connectors for DP-2a routing floor:
	// when any member is forced/picked, siblings in the same group stay eligible.
	// Does not spawn sub-runs. Empty = no group expansion.
	ConnectorGroups []ConnectorGroup `yaml:"connector_groups"`
	Agent           struct {
		ID          string   `yaml:"id"`
		System      string   `yaml:"system"`
		Skills      []string `yaml:"skills"`
		ToolBinding string   `yaml:"tool_binding"` // empty/floor | exclusive
	} `yaml:"agent"`
	Connector struct {
		ID                      string   `yaml:"id"`
		Type                    string   `yaml:"type"`
		Spec                    string   `yaml:"spec"`
		BaseURL                 string   `yaml:"base_url"`
		ExecutionCallbackURL    string   `yaml:"execution_callback_url"`
		RequireApproval         []string `yaml:"require_approval"`
		RequireApprovalMutating bool     `yaml:"require_approval_mutating"`
		RequireLogin            []string `yaml:"require_login"`
		Auth                    struct {
			Mode   string `yaml:"mode"`
			Static struct {
				Headers map[string]string `yaml:"headers"`
			} `yaml:"static"`
			Passthrough struct {
				Headers []string `yaml:"headers"`
			} `yaml:"passthrough"`
			VaultRef struct {
				Headers map[string]string `yaml:"headers"`
			} `yaml:"vault_ref"`
			Capture struct {
				ToolNameGlob   string   `yaml:"tool_name_glob"`
				TokenJSONPaths []string `yaml:"token_json_paths"`
				LabelJSONPaths []string `yaml:"label_json_paths"`
				HeaderTemplate string   `yaml:"header_template"`
				DefaultScheme  string   `yaml:"default_scheme"` // 空则注册时若仅一个 security scheme 则填入
			} `yaml:"capture"`
			LoginSignals store.LoginSignalsAuth `yaml:"login_signals"`
		} `yaml:"auth"`
		TLS store.ConnectorTLS `yaml:"tls"`
	} `yaml:"connector"`
	Run struct {
		MaxSteps int `yaml:"max_steps"`
		// ToolTimeoutSec is per-tool HTTP/invoke deadline (default 60).
		ToolTimeoutSec int `yaml:"tool_timeout_sec"`
		// ParallelToolLimit caps concurrent safe tool invokes per turn (default 8).
		ParallelToolLimit int `yaml:"parallel_tool_limit"`
		// MaxDurationSec bounds one active run segment in wall-clock seconds.
		// Human waits are excluded; 0 disables the budget.
		MaxDurationSec int `yaml:"max_duration_sec"`
		// MaxTotalTokens bounds the total reported tokens for a whole run,
		// including resumes after HITL. 0 disables the budget.
		MaxTotalTokens int `yaml:"max_total_tokens"`
		// LaseGateEnabled requires spawn_group_run to carry an advisory LASE
		// decision. Default off.
		LaseGateEnabled bool `yaml:"lase_gate"`
		// LaseConfidenceThreshold is the leader confidence at/above which a
		// non-conflicting task is handled directly instead of spawning a child.
		LaseConfidenceThreshold float64 `yaml:"lase_confidence_threshold"`
	} `yaml:"run"`
	HITL struct {
		// ApprovalTTLSec bounds how long a run may wait for approval/login.
		// nil → 24h; explicit 0 disables automatic expiry.
		ApprovalTTLSec *int `yaml:"approval_ttl_sec"`
	} `yaml:"hitl"`
	Conversation struct {
		MaxMessages       int   `yaml:"max_messages"`
		PersistIdentities *bool `yaml:"persist_identities"`
		// Context compaction (rolling summary). CompactEnabled defaults to
		// true (use *bool to distinguish unset from explicit false). Threshold
		// is the fraction of the model context that may be used before older
		// history is folded into a rolling summary (out-of-range => 0.8);
		// ReserveOutput reserves headroom for the answer; RecentMessages is the
		// number of newest messages always kept verbatim.
		CompactEnabled        *bool   `yaml:"compact_enabled"`
		CompactThreshold      float64 `yaml:"compact_threshold"`
		CompactReserveOutput  int     `yaml:"compact_reserve_output"`
		CompactRecentMessages int     `yaml:"compact_recent_messages"`
	} `yaml:"conversation"`
	Middleware struct {
		Driver               string `yaml:"driver"` // memory（默认） | redis
		WorkerConcurrency    int    `yaml:"worker_concurrency"`
		LeaseTTLSec          int    `yaml:"lease_ttl_sec"`
		ReconcileIntervalSec int    `yaml:"reconcile_interval_sec"`
		Redis                struct {
			Addr          string `yaml:"addr"`
			DB            int    `yaml:"db"`
			Username      string `yaml:"username"`
			PasswordEnv   string `yaml:"password_env"`
			Stream        string `yaml:"stream"`
			ConsumerGroup string `yaml:"consumer_group"`
			EventsChannel string `yaml:"events_channel"`
		} `yaml:"redis"`
	} `yaml:"middleware"`
	Storage struct {
		// Driver: file | s3 | memory. Empty means unset; bootstrap
		// ensureBlobStore defaults empty to memory (no disk).
		Driver string `yaml:"driver"`
		File   struct {
			RootDir string `yaml:"root_dir"` // 空则用 dataDir
		} `yaml:"file"`
		S3 struct {
			Endpoint         string `yaml:"endpoint"`
			Region           string `yaml:"region"`
			Bucket           string `yaml:"bucket"`
			Prefix           string `yaml:"prefix"`
			AccessKeyEnv     string `yaml:"access_key_env"`
			SecretKeyEnv     string `yaml:"secret_key_env"`
			UseSSL           *bool  `yaml:"use_ssl"`
			PathStyle        bool   `yaml:"path_style"`
			AutoCreateBucket bool   `yaml:"auto_create_bucket"`
		} `yaml:"s3"`
	} `yaml:"storage"`
	ControlPlane struct {
		OperatorToken   string          `yaml:"operator_token"`   // 空=未配；env:VAR 或 file:/path 或明文
		AdminToken      string          `yaml:"admin_token"`      // 空=未配；同上
		ViewerToken     string          `yaml:"viewer_token"`     // 只读角色；同上
		ViewerWorkspace string          `yaml:"viewer_workspace"` // 可选：只读账号限定到该工作区
		Operators       []OperatorEntry `yaml:"operators"`
		// AllowUnauthenticated permits an open console on a public bind.
		AllowUnauthenticated bool `yaml:"allow_unauthenticated"`
	} `yaml:"control_plane"`
	Events struct {
		Webhook struct {
			URL     string            `yaml:"url"`
			Headers map[string]string `yaml:"headers"`
		} `yaml:"webhook"`
	} `yaml:"events"`
	// Runtime governs sidecar callback_urls injection (Phase 2).
	// PublicBaseURL: base address advertised to sidecars; empty => do not inject
	//   callback URLs (avoid handing an unreachable address to a remote sidecar).
	// CallbackHMACSecret: HMAC key for short-lived callback tokens; empty =>
	//   bootstrap generates an ephemeral secret and logs "ephemeral".
	// CallbackTokenTTLSec: token lifetime; <=0 falls back to DefaultCallbackTokenTTLSec.
	Runtime   RuntimeConfig   `yaml:"runtime"`
	Inbox     InboxConfig     `yaml:"inbox"`
	MCPExport MCPExportConfig `yaml:"mcp_export"`
	// Channels declaratively enables/configures registered channels. Empty
	// (section omitted) means bootstrap wires every registered channel
	// (back-compat with the pre-registry default deployment).
	Channels []ChannelConfig `yaml:"channels"`
}

// ChannelConfig declaratively enables/configures a registered channel.
type ChannelConfig struct {
	Name    string            `yaml:"name"`    // instance name; defaults to type. Required unique for multiple instances of one type.
	Type    string            `yaml:"type"`    // channel type key, e.g. "webhook"/"weixin"
	Enabled bool              `yaml:"enabled"` // wired only when true in declarative mode
	Config  map[string]string `yaml:"config"`  // opaque overrides (source, secret, outbound_url...)
}

// MCPExportConfig toggles the Streamable HTTP MCP export surface.
type MCPExportConfig struct {
	// Enabled defaults to true when omitted (*bool distinguishes unset vs false).
	Enabled *bool `yaml:"enabled"`
}

// InboxConfig holds bootstrap defaults for inbound webhook channels.
type InboxConfig struct {
	Channels []inbox.Channel `yaml:"channels"`
}

// OperatorEntry is a named control-plane operator (id + token ref).
type OperatorEntry struct {
	ID    string `yaml:"id"`
	Token string `yaml:"token"`
}

// RuntimeConfig holds sidecar callback configuration (Phase 2) and optional OTel.
type RuntimeConfig struct {
	PublicBaseURL       string `yaml:"public_base_url"`
	CallbackHMACSecret  string `yaml:"callback_hmac_secret"`
	CallbackTokenTTLSec int    `yaml:"callback_token_ttl_sec"`
	// OtelOTLPEndpoint: OTLP HTTP traces endpoint (e.g. http://localhost:4318).
	// Empty disables OpenTelemetry export.
	OtelOTLPEndpoint string `yaml:"otel_otlp_endpoint"`
	// OtelServiceName defaults to "baize" when endpoint is set and this is empty.
	OtelServiceName string `yaml:"otel_service_name"`
	LogFormat       string `yaml:"log_format"`
}

// DefaultCallbackTokenTTLSec is the default callback token lifetime (1 hour),
// matching the v0 design spec §3.3.
const DefaultCallbackTokenTTLSec = 3600

// Load reads and unmarshals a YAML config file.
func Load(path string) (Config, error) {
	cfg, err := loadFile(path)
	if err != nil {
		return Config{}, err
	}
	applyDefaults(&cfg)
	return cfg, nil
}

func loadFile(path string) (Config, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return Config{}, fmt.Errorf("read config: %w", err)
	}
	m, err := unmarshalYAMLMap(raw)
	if err != nil {
		return Config{}, fmt.Errorf("parse config: %w", err)
	}
	return configFromMap(m)
}

// LoadLayered reads base then deep-merges each existing overlay file (later
// wins). It is used by the store hot-swap reload path to recompute config
// over a persisted store overlay — NOT for multi-file startup (baize loads a
// single config file; see Load). Returns the merged config and the list of
// files actually applied.
func LoadLayered(basePath string, overlayPaths ...string) (Config, []string, error) {
	baseRaw, err := os.ReadFile(basePath)
	if err != nil {
		return Config{}, nil, fmt.Errorf("read config %s: %w", basePath, err)
	}
	merged, err := unmarshalYAMLMap(baseRaw)
	if err != nil {
		return Config{}, nil, fmt.Errorf("parse config %s: %w", basePath, err)
	}
	applied := []string{basePath}
	for _, path := range overlayPaths {
		path = strings.TrimSpace(path)
		if path == "" {
			continue
		}
		if _, err := os.Stat(path); err != nil {
			continue
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return Config{}, nil, fmt.Errorf("read config %s: %w", path, err)
		}
		overlay, err := unmarshalYAMLMap(raw)
		if err != nil {
			return Config{}, nil, fmt.Errorf("parse config %s: %w", path, err)
		}
		deepMergeMap(merged, overlay)
		applied = append(applied, path)
	}
	cfg, err := configFromMap(merged)
	if err != nil {
		return Config{}, nil, err
	}
	applyDefaults(&cfg)
	return cfg, applied, nil
}

func unmarshalYAMLMap(raw []byte) (map[string]interface{}, error) {
	var m map[string]interface{}
	if err := yaml.Unmarshal(raw, &m); err != nil {
		return nil, err
	}
	if m == nil {
		m = map[string]interface{}{}
	}
	return m, nil
}

func configFromMap(m map[string]interface{}) (Config, error) {
	out, err := yaml.Marshal(m)
	if err != nil {
		return Config{}, fmt.Errorf("marshal merged config: %w", err)
	}
	var cfg Config
	if err := yaml.Unmarshal(out, &cfg); err != nil {
		return Config{}, fmt.Errorf("parse merged config: %w", err)
	}
	return cfg, nil
}

func deepMergeMap(dst, src map[string]interface{}) {
	for k, srcVal := range src {
		dstVal, ok := dst[k]
		if !ok {
			dst[k] = srcVal
			continue
		}
		dstMap, dstOk := dstVal.(map[string]interface{})
		srcMap, srcOk := srcVal.(map[string]interface{})
		if dstOk && srcOk {
			deepMergeMap(dstMap, srcMap)
			continue
		}
		dst[k] = srcVal
	}
}

func applyDefaults(cfg *Config) {
	if cfg.LLM.APIKeyEnv == "" {
		cfg.LLM.APIKeyEnv = "BAIZE_API_KEY"
	}
	if cfg.LLM.APIMaxRetries == nil {
		v := 3
		cfg.LLM.APIMaxRetries = &v
	}
	if cfg.LLM.ConnectTimeoutSec == nil {
		v := 10
		cfg.LLM.ConnectTimeoutSec = &v
	}
	if cfg.LLM.ResponseHeaderTimeoutSec == nil {
		v := 60
		cfg.LLM.ResponseHeaderTimeoutSec = &v
	}
	if cfg.LLM.StreamIdleTimeoutSec == nil {
		v := 120
		cfg.LLM.StreamIdleTimeoutSec = &v
	}
	if cfg.LLM.MaxRequestTimeoutSec == nil {
		v := 120
		cfg.LLM.MaxRequestTimeoutSec = &v
	}
	if cfg.Run.MaxSteps <= 0 {
		cfg.Run.MaxSteps = 16
	}
	if cfg.Run.ToolTimeoutSec <= 0 {
		cfg.Run.ToolTimeoutSec = 60
	}
	if cfg.Run.MaxDurationSec < 0 {
		cfg.Run.MaxDurationSec = 0
	}
	if cfg.Run.MaxTotalTokens < 0 {
		cfg.Run.MaxTotalTokens = 0
	}
	if cfg.Run.ParallelToolLimit <= 0 {
		cfg.Run.ParallelToolLimit = 8
	}
	if cfg.Run.LaseConfidenceThreshold <= 0 || cfg.Run.LaseConfidenceThreshold > 1 {
		cfg.Run.LaseConfidenceThreshold = 0.8
	}
	if cfg.Listen == "" {
		cfg.Listen = "127.0.0.1:8080"
	}
	if cfg.Connector.Type == "" {
		cfg.Connector.Type = "openapi"
	}
	// require_approval 默认不注入；样板 configs/demo.yaml 自行列出 create_ticket 等
	if cfg.Store.Driver == "sqlite" && cfg.Store.SQLitePath == "" {
		cfg.Store.SQLitePath = "./data/baize.db"
	}
	// conversation.max_messages 默认 40（<=0 或缺省均回填）。
	// PersistIdentities 用 *bool 区分「未设置」与「显式 false」：
	// nil → 默认 true（由 bootstrap 按 driver 解析）；显式 false → 关闭持久化。
	if cfg.Conversation.MaxMessages <= 0 {
		cfg.Conversation.MaxMessages = 40
	}
	if cfg.Conversation.CompactEnabled == nil {
		v := true
		cfg.Conversation.CompactEnabled = &v
	}
	if cfg.Conversation.CompactThreshold <= 0 || cfg.Conversation.CompactThreshold >= 1 {
		cfg.Conversation.CompactThreshold = 0.8
	}
	if cfg.Conversation.CompactReserveOutput <= 0 {
		cfg.Conversation.CompactReserveOutput = 8000
	}
	if cfg.Conversation.CompactRecentMessages <= 0 {
		cfg.Conversation.CompactRecentMessages = 8
	}
	if strings.TrimSpace(cfg.Middleware.Driver) == "" {
		cfg.Middleware.Driver = "memory"
	}
	if cfg.Middleware.WorkerConcurrency <= 0 {
		cfg.Middleware.WorkerConcurrency = 8
	}
	if cfg.Middleware.LeaseTTLSec <= 0 {
		cfg.Middleware.LeaseTTLSec = 60
	}
	if cfg.Middleware.ReconcileIntervalSec <= 0 {
		cfg.Middleware.ReconcileIntervalSec = 15
	}
	if cfg.Middleware.Redis.Stream == "" {
		cfg.Middleware.Redis.Stream = "baize:runs"
	}
	if cfg.Middleware.Redis.ConsumerGroup == "" {
		cfg.Middleware.Redis.ConsumerGroup = "baize-workers"
	}
	if cfg.Middleware.Redis.EventsChannel == "" {
		cfg.Middleware.Redis.EventsChannel = "baize:run-events"
	}
	// storage.driver: leave empty when unset so bootstrap can default to memory.
	if cfg.Storage.S3.Prefix == "" {
		cfg.Storage.S3.Prefix = "baize"
	}
	if cfg.Storage.S3.AccessKeyEnv == "" {
		cfg.Storage.S3.AccessKeyEnv = "S3_ACCESS_KEY"
	}
	if cfg.Storage.S3.SecretKeyEnv == "" {
		cfg.Storage.S3.SecretKeyEnv = "S3_SECRET_KEY"
	}
	if cfg.Storage.S3.UseSSL == nil {
		v := true
		cfg.Storage.S3.UseSSL = &v
	}
	if cfg.Skills.UserDir == "" {
		cfg.Skills.UserDir = "./data/skills"
	}
	if cfg.Runtime.CallbackTokenTTLSec <= 0 {
		cfg.Runtime.CallbackTokenTTLSec = DefaultCallbackTokenTTLSec
	}
	if cfg.MCPExport.Enabled == nil {
		v := true
		cfg.MCPExport.Enabled = &v
	}
	applyListenEnv(cfg)
}

// applyListenEnv lets BAIZE_LISTEN override YAML listen after defaults
// (non-empty trimmed value only). Empty/whitespace keeps YAML/default.
func applyListenEnv(cfg *Config) {
	if v := strings.TrimSpace(os.Getenv("BAIZE_LISTEN")); v != "" {
		cfg.Listen = v
	}
}

// MCPExportEnabled reports whether MCP export is on (default true).
func (c Config) MCPExportEnabled() bool {
	if c.MCPExport.Enabled == nil {
		return true
	}
	return *c.MCPExport.Enabled
}

// CompactEnabled reports whether context compaction is on (default true).
func (c Config) CompactEnabled() bool {
	if c.Conversation.CompactEnabled == nil {
		return true
	}
	return *c.Conversation.CompactEnabled
}

// StorageUseSSL reports whether the S3 driver should use TLS (default true).
func (c Config) StorageUseSSL() bool {
	if c.Storage.S3.UseSSL == nil {
		return true
	}
	return *c.Storage.S3.UseSSL
}

// SkillArchiveAfterDays returns days of idle use before a user skill is
// archived. Default 30; explicit 0 disables the curator.
func (c *Config) SkillArchiveAfterDays() int {
	if c.Skills.ArchiveAfterDays != nil {
		return *c.Skills.ArchiveAfterDays
	}
	return 30
}

// SkillBuiltinDirs returns builtin skill scan roots. builtin_dirs wins over builtin_dir when set.
func (c *Config) SkillBuiltinDirs() []string {
	if len(c.Skills.BuiltinDirs) > 0 {
		out := make([]string, 0, len(c.Skills.BuiltinDirs))
		for _, d := range c.Skills.BuiltinDirs {
			d = strings.TrimSpace(d)
			if d != "" {
				out = append(out, d)
			}
		}
		return out
	}
	if d := strings.TrimSpace(c.Skills.BuiltinDir); d != "" {
		return []string{d}
	}
	return nil
}

// HITLApprovalTTL resolves the approval/login wait lifetime. Unset defaults
// to 24h; explicit 0 (or negative) disables automatic expiry.
func (c Config) HITLApprovalTTL() time.Duration {
	if c.HITL.ApprovalTTLSec == nil {
		return 24 * time.Hour
	}
	if *c.HITL.ApprovalTTLSec <= 0 {
		return 0
	}
	return time.Duration(*c.HITL.ApprovalTTLSec) * time.Second
}
