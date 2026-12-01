package classifier

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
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

// Classifier talks to any Anthropic-compatible Messages API, any
// OpenAI-compatible Chat Completions API, or stays disabled ("none").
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

// Enabled reports whether AI drafting/classification is configured.
func (c *Classifier) Enabled() bool {
	return c != nil && c.cfg.LLM.Provider != "" && c.cfg.LLM.Provider != "none"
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
	if !c.Enabled() {
		return Extracted{}, nil
	}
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

	text0, err := c.complete(extractSystemPrompt, extractSchemaJSON, userMsg.String(), 1024)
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

func (c *Classifier) complete(systemPrompt, schemaJSON, userMsg string, maxTokens int) (string, error) {
	if c.cfg.LLM.Provider == "anthropic" {
		return c.completeAnthropic(systemPrompt, schemaJSON, userMsg, maxTokens)
	}
	return c.completeOpenAI(systemPrompt, schemaJSON, userMsg, maxTokens)
}

func (c *Classifier) completeAnthropic(systemPrompt, schemaJSON, userMsg string, maxTokens int) (string, error) {
	payload := map[string]any{
		"model":      c.cfg.LLM.Model,
		"max_tokens": maxTokens,
		"system": []any{
			map[string]any{
				"type":          "text",
				"text":          systemPrompt,
				"cache_control": map[string]string{"type": "ephemeral"},
			},
		},
		"output_config": map[string]any{
			"format": map[string]any{"type": "json_schema", "schema": json.RawMessage(schemaJSON)},
		},
		"messages": []any{
			map[string]any{"role": "user", "content": userMsg},
		},
	}
	raw, status, err := c.doJSON(c.cfg.LLM.BaseURL+"/v1/messages", payload, map[string]string{
		"x-api-key":         c.cfg.LLM.APIKey,
		"anthropic-version": "2023-06-01",
	})
	if err != nil {
		return "", err
	}
	if status != http.StatusOK {
		return "", fmt.Errorf("LLM HTTP %d: %s", status, format.TruncRunes(string(raw), 300))
	}
	return firstTextBlock(raw)
}

func (c *Classifier) completeOpenAI(systemPrompt, schemaJSON, userMsg string, maxTokens int) (string, error) {
	sys := systemPrompt + "\n\nRespond ONLY with a valid JSON object matching this JSON schema:\n" + schemaJSON
	endpoint := openAIChatURL(c.cfg.LLM.BaseURL)
	headers := map[string]string{}
	if c.cfg.LLM.APIKey != "" {
		headers["Authorization"] = "Bearer " + c.cfg.LLM.APIKey
	}

	buildPayload := func(useCompletionTokens, withResponseFormat bool) map[string]any {
		p := map[string]any{
			"model": c.cfg.LLM.Model,
			"messages": []any{
				map[string]any{"role": "system", "content": sys},
				map[string]any{"role": "user", "content": userMsg},
			},
		}
		if useCompletionTokens {
			p["max_completion_tokens"] = maxTokens
		} else {
			p["max_tokens"] = maxTokens
		}
		if withResponseFormat {
			p["response_format"] = map[string]string{"type": "json_object"}
		}
		return p
	}

	useCompletionTokens, withResponseFormat := false, true
	var raw []byte
	var status int
	for attempt := 0; attempt < 3; attempt++ {
		var err error
		raw, status, err = c.doJSON(endpoint, buildPayload(useCompletionTokens, withResponseFormat), headers)
		if err != nil {
			return "", err
		}
		if status != http.StatusBadRequest {
			break
		}
		lower := strings.ToLower(string(raw))
		retried := false
		if withResponseFormat && strings.Contains(lower, "response_format") {
			withResponseFormat = false
			retried = true
		}
		if !useCompletionTokens && strings.Contains(lower, "max_tokens") {
			useCompletionTokens = true
			retried = true
		}
		if !retried {
			break
		}
	}
	if status != http.StatusOK {
		return "", fmt.Errorf("LLM HTTP %d: %s", status, format.TruncRunes(string(raw), 300))
	}
	return firstChoiceContent(raw)
}

func openAIChatURL(baseURL string) string {
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if strings.HasSuffix(base, "/chat/completions") {
		return base
	}
	if u, err := url.Parse(base); err == nil && (u.Path == "" || u.Path == "/") {
		return base + "/v1/chat/completions"
	}
	return base + "/chat/completions"
}

func (c *Classifier) doJSON(endpoint string, payload map[string]any, headers map[string]string) ([]byte, int, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, 0, err
	}
	req, err := http.NewRequest("POST", endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()

	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	return raw, resp.StatusCode, nil
}

// firstTextBlock pulls the first non-empty text block out of an Anthropic
// Messages API response body.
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

// firstChoiceContent pulls the assistant message text out of an OpenAI
// Chat Completions API response body.
func firstChoiceContent(raw []byte) (string, error) {
	var parsed struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return "", err
	}
	for _, ch := range parsed.Choices {
		if ch.Message.Content != "" {
			return ch.Message.Content, nil
		}
	}
	reason := ""
	if len(parsed.Choices) > 0 {
		reason = parsed.Choices[0].FinishReason
	}
	return "", fmt.Errorf("empty OpenAI LLM response (finish_reason=%s)", reason)
}

// Classify sends one batch of messages (plus rolling context) and returns
// the actionable tasks found in it.
func (c *Classifier) Classify(chatTitle string, contextMsgs, newMsgs []telegram.Msg) ([]Task, error) {
	if !c.Enabled() {
		return nil, nil
	}
	text, err := c.complete(systemPrompt, tasksSchemaJSON, renderReviewPrompt(chatTitle, contextMsgs, newMsgs), 4096)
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
