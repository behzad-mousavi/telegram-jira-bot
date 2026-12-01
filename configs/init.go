package configs

import (
	"fmt"
	"log"
	"net/url"
	"os"
	"strings"

	"gopkg.in/yaml.v3"
)

var c Config

// AppConf returns the loaded configuration.
func AppConf() Config { return c }

// AllowedChats returns the whitelist as a set. Empty set = every group the
// bot is a member of.
func AllowedChats() map[int64]bool { return c.allowedChatSet() }

// Init reads the YAML config at path, applies defaults, and validates.
// Exits with a clear message when a required setting is missing — the bot
// cannot run half-configured. Environment variables consulted: CONFIG_PATH
// (where to find the file) and, as fallbacks when the YAML keys are unset,
// STATE_FILE, LLM_PROVIDER, ANTHROPIC_* / OPENAI_*.
func Init(path string) {
	data, err := os.ReadFile(path + "/configs.yaml")
	if err != nil {
		log.Fatalf("read config %s/configs.yaml: %v", path, err)
	}
	cfg, missing, err := parseConfig(data)
	if err != nil {
		log.Fatalf("parse config %s/configs.yaml: %v", path, err)
	}
	if len(missing) > 0 {
		fmt.Fprintf(os.Stderr, "missing required configuration: %s\n", strings.Join(missing, ", "))
		os.Exit(1)
	}
	c = cfg
}

func parseConfig(data []byte) (Config, []string, error) {
	var cfg Config
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		return Config{}, nil, err
	}

	// --- state_file env & default ---
	if cfg.StateFile == "" {
		cfg.StateFile = os.Getenv("STATE_FILE")
	}
	cfg.StateFile = strings.TrimSpace(cfg.StateFile)
	switch strings.ToLower(cfg.StateFile) {
	case "":
		cfg.StateFile = "state.json"
	case "off", "none", "-":
		cfg.StateFile = ""
	}

	// --- llm.provider resolution & env fallbacks ---
	if cfg.LLM.Provider == "" {
		cfg.LLM.Provider = os.Getenv("LLM_PROVIDER")
	}
	cfg.LLM.Provider = strings.ToLower(strings.TrimSpace(cfg.LLM.Provider))
	switch cfg.LLM.Provider {
	case "":
		hasOpenAIEnv := os.Getenv("OPENAI_API_KEY") != "" || os.Getenv("OPENAI_BASE_URL") != "" || os.Getenv("OPENAI_MODEL") != ""
		hasAnthropicHint := os.Getenv("ANTHROPIC_API_KEY") != "" || os.Getenv("ANTHROPIC_BASE_URL") != "" || os.Getenv("ANTHROPIC_MODEL") != "" ||
			strings.HasPrefix(cfg.LLM.APIKey, "sk-ant-") ||
			strings.Contains(strings.ToLower(cfg.LLM.BaseURL), "anthropic")
		hasAnyYAML := cfg.LLM.APIKey != "" || strings.TrimSpace(cfg.LLM.BaseURL) != "" || strings.TrimSpace(cfg.LLM.Model) != ""
		switch {
		case hasOpenAIEnv:
			cfg.LLM.Provider = "openai"
		case hasAnthropicHint:
			cfg.LLM.Provider = "anthropic"
		case hasAnyYAML:
			cfg.LLM.Provider = "openai"
		default:
			cfg.LLM.Provider = "none"
		}
	case "none", "off", "disabled", "no", "false":
		cfg.LLM.Provider = "none"
	case "anthropic", "claude":
		cfg.LLM.Provider = "anthropic"
	case "openai", "openai-compatible", "compatible":
		cfg.LLM.Provider = "openai"
	default:
		return Config{}, nil, fmt.Errorf("invalid llm.provider %q (expected none, openai, or anthropic)", cfg.LLM.Provider)
	}

	switch cfg.LLM.Provider {
	case "anthropic":
		if cfg.LLM.APIKey == "" {
			cfg.LLM.APIKey = os.Getenv("ANTHROPIC_API_KEY")
		}
		if cfg.LLM.BaseURL == "" {
			cfg.LLM.BaseURL = os.Getenv("ANTHROPIC_BASE_URL")
		}
		cfg.LLM.BaseURL = strings.TrimRight(strings.TrimSpace(cfg.LLM.BaseURL), "/")
		if cfg.LLM.BaseURL == "" {
			cfg.LLM.BaseURL = "https://api.anthropic.com"
		}
		if cfg.LLM.Model == "" {
			cfg.LLM.Model = envOrDefault("ANTHROPIC_MODEL", "claude-opus-4-8")
		}
	case "openai":
		if cfg.LLM.APIKey == "" {
			cfg.LLM.APIKey = os.Getenv("OPENAI_API_KEY")
		}
		if cfg.LLM.BaseURL == "" {
			cfg.LLM.BaseURL = os.Getenv("OPENAI_BASE_URL")
		}
		cfg.LLM.BaseURL = strings.TrimRight(strings.TrimSpace(cfg.LLM.BaseURL), "/")
		if cfg.LLM.BaseURL == "" {
			cfg.LLM.BaseURL = "https://api.openai.com/v1"
		}
		if cfg.LLM.Model == "" {
			cfg.LLM.Model = envOrDefault("OPENAI_MODEL", "gpt-4o-mini")
		}
	case "none":
		cfg.LLM.BaseURL = ""
		cfg.LLM.Model = ""
	}

	// --- jira & telegram defaults ---
	cfg.Jira.BaseURL = strings.TrimRight(strings.TrimSpace(cfg.Jira.BaseURL), "/")
	if cfg.Jira.IssueType == "" {
		cfg.Jira.IssueType = "Task"
	}
	if cfg.Telegram.Debounce == 0 {
		cfg.Telegram.Debounce = 15
	}
	if cfg.Telegram.MaxBatch == 0 {
		cfg.Telegram.MaxBatch = 20
	}
	if cfg.Telegram.ContextMsgs == 0 {
		cfg.Telegram.ContextMsgs = 10
	}

	// --- validation ---
	var missing []string
	if cfg.Telegram.Token == "" {
		missing = append(missing, "telegram.token")
	}
	if cfg.LLM.Provider == "anthropic" && cfg.LLM.APIKey == "" {
		missing = append(missing, "llm.api_key")
	} else if cfg.LLM.Provider == "openai" && cfg.LLM.APIKey == "" && !isLocalURL(cfg.LLM.BaseURL) {
		missing = append(missing, "llm.api_key")
	}
	if cfg.Jira.BaseURL == "" {
		missing = append(missing, "jira.base_url")
	}
	if cfg.Jira.ProjectKey == "" {
		missing = append(missing, "jira.project_key")
	}
	if cfg.Jira.AccessToken == "" {
		missing = append(missing, "jira.access_token")
	}
	return cfg, missing, nil
}

func isLocalURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	return host == "localhost" || host == "127.0.0.1" || host == "::1"
}

// envOrDefault returns the env var when set, else the fallback.
func envOrDefault(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
