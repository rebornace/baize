package config_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/rebornace/baize/internal/config"
)

func TestValidateRequiresAPIKey(t *testing.T) {
	cfg := config.Config{}
	cfg.LLM.Provider = "openai_compatible"
	cfg.LLM.BaseURL = "https://api.example.com"
	cfg.LLM.Model = "test-model"
	if err := config.Validate(cfg); err == nil {
		t.Fatal("expected error when API key unset")
	}
	os.Setenv("BAIZE_API_KEY", "sk-test")
	defer os.Unsetenv("BAIZE_API_KEY")
	if err := config.Validate(cfg); err != nil {
		t.Fatalf("unexpected: %v", err)
	}
}

func TestValidateAllowsEmptyLLM(t *testing.T) {
	if err := config.Validate(config.Config{}); err != nil {
		t.Fatalf("empty llm section should be valid: %v", err)
	}
}

func TestValidateRejectsPartialLLM(t *testing.T) {
	cfg := config.Config{}
	cfg.LLM.BaseURL = "https://api.example.com"
	if err := config.Validate(cfg); err == nil {
		t.Fatal("expected error for llm fields without a provider")
	}
}

func TestValidateRejectsMock(t *testing.T) {
	cfg := config.Config{}
	cfg.LLM.Provider = "mock"
	if err := config.Validate(cfg); err == nil {
		t.Fatal("expected error for mock provider on serve")
	}
}

func TestConfigYAMLProductionDefaults(t *testing.T) {
	cfg, err := config.Load(filepath.Join("..", "..", "configs", "config.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.LLM.Provider != "" {
		t.Fatalf("llm.provider=%q want empty (models are added in the console)", cfg.LLM.Provider)
	}
	if cfg.Connector.ID != "" {
		t.Fatalf("connector.id=%q want empty", cfg.Connector.ID)
	}
	if cfg.Agent.ID != "default-agent" {
		t.Fatalf("agent.id=%q", cfg.Agent.ID)
	}
	if !containsAll(cfg.Agent.Skills, "baize-help", "data-analytics") {
		t.Fatalf("agent.skills=%v want baize-help and data-analytics", cfg.Agent.Skills)
	}
	if cfg.Skills.BuiltinDir != "./skills" {
		t.Fatalf("skills.builtin_dir=%q want ./skills", cfg.Skills.BuiltinDir)
	}
	if len(cfg.SkillBuiltinDirs()) != 1 || cfg.SkillBuiltinDirs()[0] != "./skills" {
		t.Fatalf("SkillBuiltinDirs=%v want [./skills]", cfg.SkillBuiltinDirs())
	}
}

func TestDockerMinimalYAML(t *testing.T) {
	cfg, err := config.Load(filepath.Join("..", "..", "configs", "docker-minimal.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Connector.ID != "" {
		t.Fatalf("connector.id=%q want empty", cfg.Connector.ID)
	}
	if cfg.LLM.Provider != "openai_compatible" {
		t.Fatalf("llm.provider=%q", cfg.LLM.Provider)
	}
	if cfg.Skills.BuiltinDir != "/app/skills" {
		t.Fatalf("skills.builtin_dir=%q want /app/skills", cfg.Skills.BuiltinDir)
	}
	if !containsAll(cfg.Agent.Skills, "baize-help", "data-analytics") {
		t.Fatalf("agent.skills=%v want baize-help and data-analytics", cfg.Agent.Skills)
	}
}

func TestValidateRequiresTokenOnPublicListen(t *testing.T) {
	cfg := config.Config{}
	cfg.Listen = ":8080"
	if err := config.Validate(cfg); err == nil {
		t.Fatal("expected error for public listen without token")
	}
	cfg.ControlPlane.AdminToken = "secret"
	if err := config.Validate(cfg); err != nil {
		t.Fatalf("token should allow: %v", err)
	}
	cfg.ControlPlane.AdminToken = ""
	cfg.ControlPlane.AllowUnauthenticated = true
	if err := config.Validate(cfg); err != nil {
		t.Fatalf("allow_unauthenticated should allow: %v", err)
	}
	cfg.ControlPlane.AllowUnauthenticated = false
	cfg.Listen = "127.0.0.1:8080"
	if err := config.Validate(cfg); err != nil {
		t.Fatalf("loopback should allow: %v", err)
	}
}

func TestValidatePublicListenEnvToken(t *testing.T) {
	cfg := config.Config{}
	cfg.Listen = "0.0.0.0:8080"
	cfg.ControlPlane.AdminToken = "env:BAIZE_TEST_CP_TOKEN"
	t.Setenv("BAIZE_TEST_CP_TOKEN", "")
	if err := config.Validate(cfg); err == nil {
		t.Fatal("expected error when env token is empty")
	}
	t.Setenv("BAIZE_TEST_CP_TOKEN", "tok")
	if err := config.Validate(cfg); err != nil {
		t.Fatalf("resolved env token should allow: %v", err)
	}
}

func TestDefaultListenIsLoopback(t *testing.T) {
	path := filepath.Join(t.TempDir(), "empty.yaml")
	if err := os.WriteFile(path, []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Listen != "127.0.0.1:8080" {
		t.Fatalf("listen=%q want 127.0.0.1:8080", cfg.Listen)
	}
}

func TestValidateRequiresTokenWithPublicBaseURL(t *testing.T) {
	cfg := config.Config{}
	cfg.Listen = "127.0.0.1:8080"
	cfg.Runtime.PublicBaseURL = "https://agent.example.com"
	if err := config.Validate(cfg); err == nil {
		t.Fatal("expected error for public base url without token")
	}
	cfg.ControlPlane.OperatorToken = "secret"
	if err := config.Validate(cfg); err != nil {
		t.Fatalf("token should allow: %v", err)
	}
	cfg.ControlPlane.OperatorToken = ""
	cfg.Runtime.PublicBaseURL = "http://127.0.0.1:8080"
	if err := config.Validate(cfg); err != nil {
		t.Fatalf("local base url should allow: %v", err)
	}
}

func containsAll(have []string, need ...string) bool {
	set := map[string]bool{}
	for _, s := range have {
		set[s] = true
	}
	for _, s := range need {
		if !set[s] {
			return false
		}
	}
	return true
}
