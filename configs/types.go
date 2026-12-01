package configs

// Config holds every setting, read from a single YAML file (see cmd/config).
// The file is mounted read-only from the host configs dir in production —
// nothing is read from the environment except CONFIG_PATH.
type Config struct {
	StateFile string `yaml:"state_file"` // JSON state file for restart persistence ("off" disables)
	Telegram  struct {
		Token        string  `yaml:"token"`
		Proxy        string  `yaml:"proxy"` // HTTP(S) proxy for Telegram traffic only
		AllowedChats []int64 `yaml:"allowed_chats"`
		Debounce     float64 `yaml:"debounce_seconds"`
		MaxBatch     int     `yaml:"max_batch"`
		ContextMsgs  int     `yaml:"context_messages"`
	}
	LLM struct {
		Provider string `yaml:"provider"` // "none" (default) | "openai" | "anthropic"
		APIKey   string `yaml:"api_key"`
		BaseURL  string `yaml:"base_url"`
		Model    string `yaml:"model"`
	}
	Jira struct {
		BaseURL     string     `yaml:"base_url"`
		AccessToken string     `yaml:"access_token"` // Jira Personal Access Token (bearer auth)
		ProjectKey  string     `yaml:"project_key"`
		IssueType   string     `yaml:"issue_type"`
		MapPriority bool       `yaml:"map_priority"` // also send priority to Jira's priority field
		Assignees   []Assignee `yaml:"assignees"`    // assignee picker roster, in button order
	}
}

// Assignee is one roster entry for the assignee picker: Name is the Jira
// username sent to fields.assignee.name; Label is the Telegram button text
// and defaults to Name when empty. TelegramID (0 = unset) is the private
// chat to send status-change cards to — the user must have /started the
// bot for the DM to be deliverable.
type Assignee struct {
	Name       string `yaml:"name"`
	Label      string `yaml:"label"`
	TelegramID int64  `yaml:"telegram_id"`
}

// Display returns the name shown on buttons and confirmations.
func (a Assignee) Display() string {
	if a.Label != "" {
		return a.Label
	}
	return a.Name
}

// allowedChatSet converts the configured chat list to a lookup map.
func (c *Config) allowedChatSet() map[int64]bool {
	set := make(map[int64]bool, len(c.Telegram.AllowedChats))
	for _, id := range c.Telegram.AllowedChats {
		set[id] = true
	}
	return set
}
