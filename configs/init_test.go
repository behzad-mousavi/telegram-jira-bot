package configs

import "testing"

func TestParseConfigDefaultsAndTrim(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "")
	t.Setenv("ANTHROPIC_BASE_URL", "")
	t.Setenv("ANTHROPIC_MODEL", "")
	t.Setenv("STATE_FILE", "")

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
	if cfg.StateFile != "state.json" {
		t.Errorf("StateFile = %q, want state.json", cfg.StateFile)
	}
	if cfg.Jira.MapPriority {
		t.Errorf("Jira.MapPriority = true, want false by default")
	}
}

func TestParseConfigEnvFallbackAndYAMLPrecedence(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "env-key")
	t.Setenv("ANTHROPIC_BASE_URL", "https://env.example.com/")
	t.Setenv("ANTHROPIC_MODEL", "env-model")
	t.Setenv("STATE_FILE", "/data/env-state.json")

	yamlData := []byte(`
telegram:
  token: "tg-tok"
llm:
  base_url: "https://yaml.example.com/"
jira:
  base_url: "https://jira.example.com"
  access_token: "pat"
  project_key: "PROJ"
  map_priority: true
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
	if cfg.StateFile != "/data/env-state.json" {
		t.Errorf("StateFile = %q, want /data/env-state.json", cfg.StateFile)
	}
	if !cfg.Jira.MapPriority {
		t.Errorf("Jira.MapPriority = false, want true")
	}
}

func TestParseConfigStateFileDisabled(t *testing.T) {
	for _, v := range []string{"off", "OFF", "none", "-"} {
		t.Setenv("STATE_FILE", v)
		cfg, _, err := parseConfig([]byte(`
telegram:
  token: "tg-tok"
llm:
  api_key: "llm-key"
jira:
  base_url: "https://jira.example.com"
  access_token: "pat"
  project_key: "PROJ"
`))
		if err != nil {
			t.Fatalf("parseConfig(%q) error: %v", v, err)
		}
		if cfg.StateFile != "" {
			t.Errorf("StateFile for %q = %q, want empty string", v, cfg.StateFile)
		}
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
