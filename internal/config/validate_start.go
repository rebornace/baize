package config

import (
	"fmt"
	"net"
	"net/url"
	"os"
	"strings"
)

// Validate checks the llm section when it is set and refuses an open console
// on a non-loopback listen address.
func Validate(cfg Config) error {
	if err := validateLLM(cfg); err != nil {
		return err
	}
	return validateConsoleExposure(cfg)
}

// validateLLM checks that a configured llm section is a complete
// OpenAI-compatible provider. An empty section is valid so the server can
// start and models are added in the console.
func validateLLM(cfg Config) error {
	prov := strings.ToLower(strings.TrimSpace(cfg.LLM.Provider))
	baseURL := strings.TrimSpace(cfg.LLM.BaseURL)
	model := strings.TrimSpace(cfg.LLM.Model)
	if prov == "" && baseURL == "" && model == "" {
		return nil
	}
	if prov == "" || prov == "mock" {
		return fmt.Errorf("a real LLM is required (llm.provider=openai_compatible); the mock provider is for tests")
	}
	if prov != "openai_compatible" {
		return fmt.Errorf("unsupported llm.provider %q (use openai_compatible)", cfg.LLM.Provider)
	}
	env := cfg.LLM.APIKeyEnv
	if env == "" {
		env = "BAIZE_API_KEY"
	}
	if strings.TrimSpace(os.Getenv(env)) == "" {
		return fmt.Errorf("%s is not set; export it (e.g. export BAIZE_API_KEY=sk-...) or set llm settings in the config", env)
	}
	if baseURL == "" {
		return fmt.Errorf("llm.base_url is required (set it in the config)")
	}
	if model == "" {
		return fmt.Errorf("llm.model is required (set it in the config)")
	}
	return nil
}

// validateConsoleExposure refuses to start an open console on a public
// address. Local binds stay open for development; remote binds need a
// control-plane token or an explicit allow_unauthenticated.
func validateConsoleExposure(cfg Config) error {
	if cfg.ControlPlane.AllowUnauthenticated {
		return nil
	}
	// A local bind is only local when the declared public URL is local too:
	// 127.0.0.1 behind a reverse proxy is still a public console.
	if isLoopbackListen(cfg.Listen) && isLocalPublicBase(cfg.Runtime.PublicBaseURL) {
		return nil
	}
	if controlPlaneTokenConfigured(cfg.ControlPlane.OperatorToken) ||
		controlPlaneTokenConfigured(cfg.ControlPlane.AdminToken) ||
		controlPlaneTokenConfigured(cfg.ControlPlane.ViewerToken) {
		return nil
	}
	for _, op := range cfg.ControlPlane.Operators {
		if controlPlaneTokenConfigured(op.Token) {
			return nil
		}
	}
	return fmt.Errorf("control_plane token is required when exposed on %q (public_base_url %q): set operator_token/admin_token/viewer_token (literal or env:VAR), or set control_plane.allow_unauthenticated: true for a local-only trial", cfg.Listen, cfg.Runtime.PublicBaseURL)
}

// isLoopbackListen reports whether listen is a local-only bind. An empty value
// is the loopback default; ":8080", "0.0.0.0:8080" and "[::]:8080" are public.
func isLoopbackListen(listen string) bool {
	listen = strings.TrimSpace(listen)
	if listen == "" {
		return true
	}
	host, _, err := net.SplitHostPort(listen)
	if err != nil {
		host = listen
	}
	return isLoopbackHost(host)
}

// isLoopbackHost reports whether host is a local-only name or address.
func isLoopbackHost(host string) bool {
	host = strings.TrimSpace(host)
	if host == "" || host == "0.0.0.0" || host == "::" {
		return false
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// isLocalPublicBase reports whether public_base_url is empty or points at a
// local host. A public URL marks the deployment as public even when the
// process binds 127.0.0.1 behind a reverse proxy.
func isLocalPublicBase(raw string) bool {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return true
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return true
	}
	return isLoopbackHost(u.Hostname())
}

// controlPlaneTokenConfigured treats env: refs as configured only when the
// variable resolves to a non-empty value; file: refs are resolved at bootstrap.
func controlPlaneTokenConfigured(ref string) bool {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return false
	}
	if name, ok := strings.CutPrefix(ref, "env:"); ok {
		return strings.TrimSpace(os.Getenv(strings.TrimSpace(name))) != ""
	}
	return true
}
