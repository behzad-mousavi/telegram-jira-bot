package configs

import "testing"

func TestParseConfigDefaultsAndTrim(t *testing.T) {
	t.Setenv("LLM_PROVIDER", "")
	t.Setenv("ANTHROPIC_API_KEY", "")
	t.Setenv("ANTHROPIC_BASE_URL", "")
	t.Setenv("ANTHROPIC_MODEL", "")
	t.Setenv("OPENAI_API_KEY", "")
	t.Setenv("OPENAI_BASE_URL", "")
	t.Setenv("OPENAI_MODEL", "")
	t.Setenv("STATE_FILE", "")

	// Minimal config with no llm section defaults to completely user-driven ("none").
	yamlMinimal := []byte(`
telegram:
  token: "tg-tok"
jira:
  base_url: "https://jira.example.com/jira/"
  access_token: "pat"
  project_key: "PROJ"
`)
	cfgMin, missingMin, err := parseConfig(yamlMinimal)
	if err != nil {
		t.Fatalf("parseConfig minimal error: %v", err)
	}
	if len(missingMin) != 0 {
		t.Fatalf("unexpected missing keys for minimal config: %v", missingMin)
	}
	if cfgMin.LLM.Provider != "none" || cfgMin.LLM.BaseURL != "" || cfgMin.LLM.Model != "" {
		t.Errorf("minimal config LLM = %+v, want provider=none and empty base_url/model", cfgMin.LLM)
	}
	if cfgMin.Jira.BaseURL != "https://jira.example.com/jira" {
		t.Errorf("Jira.BaseURL = %q, want trailing slash trimmed", cfgMin.Jira.BaseURL)
	}
	if cfgMin.Jira.IssueType != "Task" {
		t.Errorf("Jira.IssueType = %q, want Task", cfgMin.Jira.IssueType)
	}
	if cfgMin.StateFile != "state.json" {
		t.Errorf("StateFile = %q, want state.json", cfgMin.StateFile)
	}
	if cfgMin.Jira.MapPriority {
		t.Errorf("Jira.MapPriority = true, want false by default")
	}

	// Setting an OpenAI-style api_key without provider infers "openai".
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
	if cfg.LLM.Provider != "openai" {
		t.Errorf("LLM.Provider = %q, want openai", cfg.LLM.Provider)
	}
	if cfg.LLM.BaseURL != "https://api.openai.com/v1" {
		t.Errorf("LLM.BaseURL = %q, want https://api.openai.com/v1", cfg.LLM.BaseURL)
	}
	if cfg.LLM.Model != "gpt-4o-mini" {
		t.Errorf("LLM.Model = %q, want gpt-4o-mini", cfg.LLM.Model)
	}
}

func TestParseConfigEnvFallbackAndYAMLPrecedence(t *testing.T) {
	t.Setenv("LLM_PROVIDER", "")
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
	t.Setenv("LLM_PROVIDER", "")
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

func TestParseConfigLLMProviders(t *testing.T) {
	t.Setenv("LLM_PROVIDER", "")
	t.Setenv("ANTHROPIC_API_KEY", "")
	t.Setenv("OPENAI_API_KEY", "")
	t.Setenv("OPENAI_BASE_URL", "")
	t.Setenv("OPENAI_MODEL", "")

	// 1. No-AI mode requires no llm.api_key.
	cfgNone, missing, err := parseConfig([]byte(`
telegram:
  token: "tg-tok"
llm:
  provider: none
jira:
  base_url: "https://jira.example.com"
  access_token: "pat"
  project_key: "PROJ"
`))
	if err != nil || len(missing) != 0 {
		t.Fatalf("none provider failed: missing=%v err=%v", missing, err)
	}
	if cfgNone.LLM.Provider != "none" || cfgNone.LLM.BaseURL != "" || cfgNone.LLM.Model != "" {
		t.Errorf("unexpected none config: %+v", cfgNone.LLM)
	}

	// 2. Local OpenAI-compatible (Ollama) needs no api_key.
	cfgLocal, missing, err := parseConfig([]byte(`
telegram:
  token: "tg-tok"
llm:
  provider: openai
  base_url: "http://localhost:11434/v1/"
  model: "llama3.1:8b"
jira:
  base_url: "https://jira.example.com"
  access_token: "pat"
  project_key: "PROJ"
`))
	if err != nil || len(missing) != 0 {
		t.Fatalf("local openai provider failed: missing=%v err=%v", missing, err)
	}
	if cfgLocal.LLM.Provider != "openai" || cfgLocal.LLM.BaseURL != "http://localhost:11434/v1" || cfgLocal.LLM.Model != "llama3.1:8b" {
		t.Errorf("unexpected local openai config: %+v", cfgLocal.LLM)
	}

	// 3. Remote OpenAI-compatible without key fails validation; OPENAI_* env auto-infers openai.
	_, missingRemote, err := parseConfig([]byte(`
telegram:
  token: "tg-tok"
llm:
  provider: openai
  base_url: "https://api.groq.com/openai/v1"
jira:
  base_url: "https://jira.example.com"
  access_token: "pat"
  project_key: "PROJ"
`))
	if err != nil || len(missingRemote) != 1 || missingRemote[0] != "llm.api_key" {
		t.Fatalf("expected missing llm.api_key for remote openai, got missing=%v err=%v", missingRemote, err)
	}

	t.Setenv("OPENAI_API_KEY", "gsk_123")
	t.Setenv("OPENAI_BASE_URL", "https://api.groq.com/openai/v1")
	t.Setenv("OPENAI_MODEL", "llama-3.3-70b-versatile")
	cfgEnv, missingEnv, err := parseConfig([]byte(`
telegram:
  token: "tg-tok"
jira:
  base_url: "https://jira.example.com"
  access_token: "pat"
  project_key: "PROJ"
`))
	if err != nil || len(missingEnv) != 0 {
		t.Fatalf("env openai inference failed: missing=%v err=%v", missingEnv, err)
	}
	if cfgEnv.LLM.Provider != "openai" || cfgEnv.LLM.APIKey != "gsk_123" || cfgEnv.LLM.Model != "llama-3.3-70b-versatile" {
		t.Errorf("unexpected inferred openai config: %+v", cfgEnv.LLM)
	}

	// 4. Anthropic key prefix (sk-ant-) infers anthropic even when provider is unset.
	t.Setenv("OPENAI_API_KEY", "")
	t.Setenv("OPENAI_BASE_URL", "")
	t.Setenv("OPENAI_MODEL", "")
	cfgAnt, missingAnt, err := parseConfig([]byte(`
telegram:
  token: "tg-tok"
llm:
  api_key: "sk-ant-test"
jira:
  base_url: "https://jira.example.com"
  access_token: "pat"
  project_key: "PROJ"
`))
	if err != nil || len(missingAnt) != 0 {
		t.Fatalf("anthropic inference failed: missing=%v err=%v", missingAnt, err)
	}
	if cfgAnt.LLM.Provider != "anthropic" || cfgAnt.LLM.BaseURL != "https://api.anthropic.com" {
		t.Errorf("unexpected inferred anthropic config: %+v", cfgAnt.LLM)
	}

	// 5. Unknown provider errors cleanly.
	if _, _, err := parseConfig([]byte("llm:\n  provider: bogus\n")); err == nil {
		t.Errorf("expected error for invalid llm.provider")
	}
}

func TestParseConfigMissingRequired(t *testing.T) {
	t.Setenv("LLM_PROVIDER", "")
	t.Setenv("ANTHROPIC_API_KEY", "")
	t.Setenv("ANTHROPIC_BASE_URL", "")
	t.Setenv("ANTHROPIC_MODEL", "")
	t.Setenv("OPENAI_API_KEY", "")
	t.Setenv("OPENAI_BASE_URL", "")
	t.Setenv("OPENAI_MODEL", "")
	_, missing, err := parseConfig([]byte(`{}`))
	if err != nil {
		t.Fatalf("parseConfig error: %v", err)
	}
	if len(missing) != 4 {
		t.Fatalf("missing = %v, want 4 missing fields when llm defaults to none", missing)
	}

	_, missingOpenAI, err := parseConfig([]byte("llm:\n  provider: openai\n"))
	if err != nil {
		t.Fatalf("parseConfig error: %v", err)
	}
	if len(missingOpenAI) != 5 {
		t.Fatalf("missing = %v, want 5 missing fields when llm.provider=openai", missingOpenAI)
	}
}
