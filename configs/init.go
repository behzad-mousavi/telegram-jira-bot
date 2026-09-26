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
	if err := yaml.Unmarshal(data, &c); err != nil {
		log.Fatalf("parse config %s/configs.yaml: %v", path, err)
	}

	// --- env fallbacks (docker-compose may inject these) ---
	if c.LLM.APIKey == "" {
		c.LLM.APIKey = os.Getenv("ANTHROPIC_API_KEY")
	}
	if c.LLM.BaseURL == "" {
		c.LLM.BaseURL = strings.TrimRight(os.Getenv("ANTHROPIC_BASE_URL"), "/")
	}

	// --- defaults ---
	if c.LLM.Model == "" {
		c.LLM.Model = envOrDefault("ANTHROPIC_MODEL", "claude-opus-4-8")
	}
	if c.Jira.IssueType == "" {
		c.Jira.IssueType = "Task"
	}
	if c.Telegram.Debounce == 0 {
		c.Telegram.Debounce = 15
	}
	if c.Telegram.MaxBatch == 0 {
		c.Telegram.MaxBatch = 20
	}
	if c.Telegram.ContextMsgs == 0 {
		c.Telegram.ContextMsgs = 10
	}
	// --- validation ---
	var missing []string
	if c.Telegram.Token == "" {
		missing = append(missing, "telegram.token")
	}
	if c.LLM.APIKey == "" {
		missing = append(missing, "llm.api_key")
	}
	if c.Jira.BaseURL == "" {
		missing = append(missing, "jira.base_url")
	}
	if c.Jira.ProjectKey == "" {
		missing = append(missing, "jira.project_key")
	}
	if c.Jira.AccessToken == "" {
		missing = append(missing, "jira.access_token")
	}
	if len(missing) > 0 {
		fmt.Fprintf(os.Stderr, "missing required configuration: %s\n", strings.Join(missing, ", "))
		os.Exit(1)
	}
}

// envOrDefault returns the env var when set, else the fallback.
func envOrDefault(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
