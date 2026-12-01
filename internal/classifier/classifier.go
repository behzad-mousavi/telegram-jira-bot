package classifier

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/behzad-mousavi/telegram-jira-bot/configs"
	"github.com/behzad-mousavi/telegram-jira-bot/internal/format"
	"github.com/behzad-mousavi/telegram-jira-bot/internal/telegram"
)

// Task is one actionable item extracted from the chat.
type Task struct {
	MessageIDs  []int64 `json:"message_ids"`
	Title       string  `json:"title"`
	Description string  `json:"description"`
	Priority    string  `json:"priority"`
	Kind        string  `json:"kind"`
	Confidence  float64 `json:"confidence"`
}

// Classifier talks to any Anthropic-compatible Messages API — Anthropic
// itself, or z.ai's GLM endpoint via ANTHROPIC_BASE_URL.
type Classifier struct {
	client *http.Client
	cfg    configs.Config
}

func NewClassifier(cfg configs.Config) *Classifier {
	return &Classifier{
		client: &http.Client{Timeout: 60 * time.Second},
		cfg:    cfg,
	}
}

// Extracted is the AI draft for the mention-triggered review flow: a
// recommended title, description, kind, priority, and optional assignee.
type Extracted struct {
	Title       string `json:"title"`
	Description string `json:"description"`
	Kind        string `json:"kind"`
	Priority    string `json:"priority"`
	Assignee    string `json:"assignee"`
}

// ExtractTask drafts a task from one free-form message. Errors are the
// caller's to tolerate — the review flow falls back to manual input.
func (c *Classifier) ExtractTask(text string, roster []configs.Assignee) (Extracted, error) {
	var userMsg strings.Builder
	userMsg.WriteString(text)
	if len(roster) > 0 {
		userMsg.WriteString("\n\nTeam roster (use exact handle for \"assignee\", or \"\" if unclear):\n")
		for _, a := range roster {
			if a.Label != "" && a.Label != a.Name {
				fmt.Fprintf(&userMsg, "- %s (%s)\n", a.Name, a.Label)
			} else {
				fmt.Fprintf(&userMsg, "- %s\n", a.Name)
			}
		}
	}

	payload := map[string]any{
		"model":      c.cfg.LLM.Model,
		"max_tokens": 1024,
		"system": []any{
			map[string]any{
				"type":          "text",
				"text":          extractSystemPrompt,
				"cache_control": map[string]string{"type": "ephemeral"},
			},
		},
		"output_config": map[string]any{
			"format": map[string]any{"type": "json_schema", "schema": json.RawMessage(extractSchemaJSON)},
		},
		"messages": []any{
			map[string]any{"role": "user", "content": userMsg.String()},
		},
	}

	raw, err := c.post(payload)
	if err != nil {
		return Extracted{}, err
	}
	text0, err := firstTextBlock(raw)
	if err != nil {
		return Extracted{}, err
	}
	var out Extracted
	if err := json.Unmarshal([]byte(stripJSONFences(text0)), &out); err != nil {
		return Extracted{}, fmt.Errorf("parse extractor JSON: %w (text=%q)", err, format.TruncRunes(text0, 200))
	}
	out.Kind = normalizeKind(out.Kind)
	out.Priority = normalizePriority(out.Priority)
	out.Assignee = matchAssignee(out.Assignee, roster)
	return out, nil
}

func normalizeKind(k string) string {
	switch strings.ToLower(strings.TrimSpace(k)) {
	case "bug", "feature", "chore", "task":
		return strings.ToLower(strings.TrimSpace(k))
	default:
		return "task"
	}
}

func normalizePriority(p string) string {
	switch strings.ToLower(strings.TrimSpace(p)) {
	case "highest":
		return "Highest"
	case "high":
		return "High"
	case "medium":
		return "Medium"
	case "low":
		return "Low"
	default:
		return ""
	}
}

func matchAssignee(raw string, roster []configs.Assignee) string {
	q := strings.TrimSpace(strings.TrimPrefix(raw, "@"))
	if q == "" {
		return ""
	}
	for _, a := range roster {
		if strings.EqualFold(a.Name, q) || (a.Label != "" && strings.EqualFold(a.Label, q)) {
			return a.Name
		}
	}
	return ""
}

// post sends one Messages API request and returns the raw response body.
// Shared by Classify and ExtractTask.
func (c *Classifier) post(payload map[string]any) ([]byte, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequest("POST", c.cfg.LLM.BaseURL+"/v1/messages", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-api-key", c.cfg.LLM.APIKey)
	req.Header.Set("anthropic-version", "2023-06-01")

	resp, err := c.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("LLM HTTP %d: %s", resp.StatusCode, format.TruncRunes(string(raw), 300))
	}
	return raw, nil
}

// firstTextBlock pulls the first non-empty text block out of a Messages API
// response body.
func firstTextBlock(raw []byte) (string, error) {
	var parsed struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
		StopReason string `json:"stop_reason"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return "", err
	}
	for _, block := range parsed.Content {
		if block.Type == "text" && block.Text != "" {
			return block.Text, nil
		}
	}
	return "", fmt.Errorf("empty LLM response (stop_reason=%s)", parsed.StopReason)
}

// Classify sends one batch of messages (plus rolling context) and returns
// the actionable tasks found in it. The response format is enforced by the
// output schema, so the answer always parses.
func (c *Classifier) Classify(chatTitle string, contextMsgs, newMsgs []telegram.Msg) ([]Task, error) {
	payload := map[string]any{
		"model":      c.cfg.LLM.Model,
		"max_tokens": 4096,
		"system": []any{
			map[string]any{
				"type":          "text",
				"text":          systemPrompt,
				"cache_control": map[string]string{"type": "ephemeral"}, // system prompt is identical every call
			},
		},
		"output_config": map[string]any{
			"format": map[string]any{"type": "json_schema", "schema": json.RawMessage(tasksSchemaJSON)},
		},
		"messages": []any{
			map[string]any{"role": "user", "content": renderReviewPrompt(chatTitle, contextMsgs, newMsgs)},
		},
	}

	raw, err := c.post(payload)
	if err != nil {
		return nil, err
	}
	text, err := firstTextBlock(raw)
	if err != nil {
		return nil, err
	}

	var result struct {
		Tasks []Task `json:"tasks"`
	}
	if err := json.Unmarshal([]byte(stripJSONFences(text)), &result); err != nil {
		return nil, fmt.Errorf("parse classifier JSON: %w (text=%q)", err, format.TruncRunes(text, 200))
	}
	return result.Tasks, nil
}

// stripJSONFences removes markdown code fences some endpoints wrap around
// JSON despite the output schema (e.g. ```json {"tasks": ...} ```), plus any
// prose before/after the fenced block.
func stripJSONFences(s string) string {
	s = strings.TrimSpace(s)
	// fenced: ```json ... ``` (or bare ```)
	if i := strings.Index(s, "```"); i >= 0 {
		rest := s[i+3:]
		if strings.HasPrefix(rest, "json") || strings.HasPrefix(rest, "JSON") {
			rest = rest[4:]
		}
		if j := strings.Index(rest, "```"); j >= 0 {
			return strings.TrimSpace(rest[:j])
		}
		return strings.TrimSpace(rest)
	}
	// unfenced but with stray prose: take from the first { to the last }
	if i := strings.Index(s, "{"); i > 0 {
		if j := strings.LastIndex(s, "}"); j > i {
			return s[i : j+1]
		}
	}
	return s
}
