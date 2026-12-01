package configs

import (
	"fmt"
	"log"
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
// ANTHROPIC_API_KEY / ANTHROPIC_BASE_URL / ANTHROPIC_MODEL (docker-compose
// injects them).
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

	// --- env fallbacks (docker-compose may inject these) ---
	if cfg.StateFile == "" {
		cfg.StateFile = os.Getenv("STATE_FILE")
	}
	if cfg.LLM.APIKey == "" {
		cfg.LLM.APIKey = os.Getenv("ANTHROPIC_API_KEY")
	}
	if cfg.LLM.BaseURL == "" {
		cfg.LLM.BaseURL = os.Getenv("ANTHROPIC_BASE_URL")
	}

	// --- defaults ---
	cfg.StateFile = strings.TrimSpace(cfg.StateFile)
	switch strings.ToLower(cfg.StateFile) {
	case "":
		cfg.StateFile = "state.json"
	case "off", "none", "-":
		cfg.StateFile = ""
	}
	cfg.LLM.BaseURL = strings.TrimRight(strings.TrimSpace(cfg.LLM.BaseURL), "/")
	if cfg.LLM.BaseURL == "" {
		cfg.LLM.BaseURL = "https://api.anthropic.com"
	}
	cfg.Jira.BaseURL = strings.TrimRight(strings.TrimSpace(cfg.Jira.BaseURL), "/")

	if cfg.LLM.Model == "" {
		cfg.LLM.Model = envOrDefault("ANTHROPIC_MODEL", "claude-opus-4-8")
	}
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
	if cfg.LLM.APIKey == "" {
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

// envOrDefault returns the env var when set, else the fallback.
func envOrDefault(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
