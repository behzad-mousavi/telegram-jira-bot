package configs

import "testing"

func TestParseConfigDefaultsAndTrim(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "")
	t.Setenv("ANTHROPIC_BASE_URL", "")
	t.Setenv("ANTHROPIC_MODEL", "")

	yamlData := []byte(`
telegram:
  token: "tg-tok"
llm:
  api_key: "llm-key"
jira:
  base_url: "https://jira.example.com/jira/"
  access_token: "pat"
  project_key: "PROJ"
`)
	cfg, missing, err := parseConfig(yamlData)
	if err != nil {
		t.Fatalf("parseConfig error: %v", err)
	}
	if len(missing) != 0 {
		t.Fatalf("unexpected missing keys: %v", missing)
	}
	if cfg.LLM.BaseURL != "https://api.anthropic.com" {
		t.Errorf("LLM.BaseURL = %q, want https://api.anthropic.com", cfg.LLM.BaseURL)
	}
	if cfg.Jira.BaseURL != "https://jira.example.com/jira" {
		t.Errorf("Jira.BaseURL = %q, want trailing slash trimmed", cfg.Jira.BaseURL)
	}
	if cfg.LLM.Model != "claude-opus-4-8" {
		t.Errorf("LLM.Model = %q, want claude-opus-4-8", cfg.LLM.Model)
	}
	if cfg.Jira.IssueType != "Task" {
		t.Errorf("Jira.IssueType = %q, want Task", cfg.Jira.IssueType)
	}
}

func TestParseConfigEnvFallbackAndYAMLPrecedence(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "env-key")
	t.Setenv("ANTHROPIC_BASE_URL", "https://env.example.com/")
	t.Setenv("ANTHROPIC_MODEL", "env-model")

	yamlData := []byte(`
telegram:
  token: "tg-tok"
llm:
  base_url: "https://yaml.example.com/"
jira:
  base_url: "https://jira.example.com"
  access_token: "pat"
  project_key: "PROJ"
`)
	cfg, missing, err := parseConfig(yamlData)
	if err != nil {
		t.Fatalf("parseConfig error: %v", err)
	}
	if len(missing) != 0 {
		t.Fatalf("unexpected missing keys: %v", missing)
	}
	if cfg.LLM.APIKey != "env-key" {
		t.Errorf("LLM.APIKey = %q, want env-key", cfg.LLM.APIKey)
	}
	if cfg.LLM.BaseURL != "https://yaml.example.com" {
		t.Errorf("LLM.BaseURL = %q, want https://yaml.example.com (YAML wins + trimmed)", cfg.LLM.BaseURL)
	}
	if cfg.LLM.Model != "env-model" {
		t.Errorf("LLM.Model = %q, want env-model", cfg.LLM.Model)
	}
}

func TestParseConfigMissingRequired(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "")
	_, missing, err := parseConfig([]byte(`{}`))
	if err != nil {
		t.Fatalf("parseConfig error: %v", err)
	}
	if len(missing) != 5 {
		t.Fatalf("missing = %v, want 5 missing fields", missing)
	}
}
