package classifier

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/behzad-mousavi/telegram-jira-bot/configs"
)

func TestExtractTaskSuggestionsAndNormalization(t *testing.T) {
	var seenUserMsg string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Fatalf("decode request: %v", err)
		}
		if len(req.Messages) > 0 {
			seenUserMsg = req.Messages[0].Content
		}
		_, _ = w.Write([]byte(`{"content":[{"type":"text","text":"{\"title\":\"Fix login 500\",\"description\":\"Users see 500 on SSO\",\"kind\":\"BUG\",\"priority\":\"high\",\"assignee\":\"@Alice Smith\"}"}],"stop_reason":"end_turn"}`))
	}))
	defer srv.Close()

	var cfg configs.Config
	cfg.LLM.Provider = "anthropic"
	cfg.LLM.BaseURL = srv.URL
	cfg.LLM.APIKey = "k"
	cfg.LLM.Model = "m"
	clf := NewClassifier(cfg)

	roster := []configs.Assignee{
		{Name: "alice.s", Label: "Alice Smith"},
		{Name: "bob", Label: "Bob"},
	}

	got, err := clf.ExtractTask("SSO login returns 500", roster)
	if err != nil {
		t.Fatalf("ExtractTask error: %v", err)
	}
	if !strings.Contains(seenUserMsg, "alice.s (Alice Smith)") {
		t.Errorf("expected roster entry in user prompt, got: %q", seenUserMsg)
	}
	if got.Kind != "bug" {
		t.Errorf("Kind = %q, want bug", got.Kind)
	}
	if got.Priority != "High" {
		t.Errorf("Priority = %q, want High", got.Priority)
	}
	if got.Assignee != "alice.s" {
		t.Errorf("Assignee = %q, want alice.s", got.Assignee)
	}
}

func TestExtractTaskInvalidValuesFallback(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"content":[{"type":"text","text":"{\"title\":\"Refactor\",\"description\":\"Clean up\",\"kind\":\"epic\",\"priority\":\"urgent\",\"assignee\":\"unknown_user\"}"}],"stop_reason":"end_turn"}`))
	}))
	defer srv.Close()

	var cfg configs.Config
	cfg.LLM.Provider = "anthropic"
	cfg.LLM.BaseURL = srv.URL
	cfg.LLM.APIKey = "k"
	cfg.LLM.Model = "m"
	clf := NewClassifier(cfg)

	got, err := clf.ExtractTask("clean up code", []configs.Assignee{{Name: "alice", Label: "Alice"}})
	if err != nil {
		t.Fatalf("ExtractTask error: %v", err)
	}
	if got.Kind != "task" {
		t.Errorf("Kind = %q, want default task", got.Kind)
	}
	if got.Priority != "" {
		t.Errorf("Priority = %q, want empty string for invalid value", got.Priority)
	}
	if got.Assignee != "" {
		t.Errorf("Assignee = %q, want empty string for unknown roster entry", got.Assignee)
	}
}

func TestOpenAICompatibleProviderAndRetry(t *testing.T) {
	var attempts int
	var seenAuth, seenPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts++
		seenAuth = r.Header.Get("Authorization")
		seenPath = r.URL.Path

		var req map[string]any
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Fatalf("decode req: %v", err)
		}
		if attempts == 1 {
			if _, ok := req["response_format"]; !ok {
				t.Fatalf("expected response_format on first attempt")
			}
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"response_format json_object and max_tokens are not supported; use max_completion_tokens"}}`))
			return
		}
		if _, ok := req["response_format"]; ok {
			t.Fatalf("did not expect response_format on retry")
		}
		if _, ok := req["max_tokens"]; ok {
			t.Fatalf("did not expect max_tokens on retry")
		}
		if _, ok := req["max_completion_tokens"]; !ok {
			t.Fatalf("expected max_completion_tokens on retry")
		}
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"` + "```json\\n" + `{\"title\":\"Optimize query\",\"description\":\"Add index\",\"kind\":\"chore\",\"priority\":\"Low\",\"assignee\":\"alice\"}` + "\\n```" + `"},"finish_reason":"stop"}]}`))
	}))
	defer srv.Close()

	var cfg configs.Config
	cfg.LLM.Provider = "openai"
	cfg.LLM.BaseURL = srv.URL + "/v1"
	cfg.LLM.APIKey = "secret-token"
	cfg.LLM.Model = "llama-3.3-70b-versatile"
	clf := NewClassifier(cfg)

	got, err := clf.ExtractTask("add index", []configs.Assignee{{Name: "alice", Label: "Alice"}})
	if err != nil {
		t.Fatalf("ExtractTask error: %v", err)
	}
	if attempts != 2 {
		t.Errorf("attempts = %d, want 2 (retry without response_format and with max_completion_tokens)", attempts)
	}
	if seenPath != "/v1/chat/completions" {
		t.Errorf("path = %q, want /v1/chat/completions", seenPath)
	}
	if seenAuth != "Bearer secret-token" {
		t.Errorf("Authorization = %q, want Bearer secret-token", seenAuth)
	}
	if got.Title != "Optimize query" || got.Kind != "chore" || got.Priority != "Low" || got.Assignee != "alice" {
		t.Errorf("unexpected extracted result: %+v", got)
	}
}

func TestOpenAIChatURL(t *testing.T) {
	cases := []struct {
		in, want string
	}{
		{"https://api.openai.com/v1", "https://api.openai.com/v1/chat/completions"},
		{"https://api.groq.com/openai/v1/", "https://api.groq.com/openai/v1/chat/completions"},
		{"https://generativelanguage.googleapis.com/v1beta/openai", "https://generativelanguage.googleapis.com/v1beta/openai/chat/completions"},
		{"http://localhost:11434", "http://localhost:11434/v1/chat/completions"},
		{"http://localhost:11434/v1", "http://localhost:11434/v1/chat/completions"},
		{"https://custom.example.com/v1/chat/completions", "https://custom.example.com/v1/chat/completions"},
	}
	for _, tc := range cases {
		if got := openAIChatURL(tc.in); got != tc.want {
			t.Errorf("openAIChatURL(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestDisabledProviderNone(t *testing.T) {
	for _, provider := range []string{"none", ""} {
		var cfg configs.Config
		cfg.LLM.Provider = provider
		cfg.LLM.BaseURL = "http://127.0.0.1:1" // unreachable if called
		clf := NewClassifier(cfg)

		if clf.Enabled() {
			t.Fatalf("expected Enabled() == false for provider=%q", provider)
		}
		ext, err := clf.ExtractTask("fix bug", nil)
		if err != nil || ext != (Extracted{}) {
			t.Fatalf("ExtractTask(provider=%q) = (%+v, %v), want empty + nil", provider, ext, err)
		}
		tasks, err := clf.Classify("Chat", nil, nil)
		if err != nil || tasks != nil {
			t.Fatalf("Classify(provider=%q) = (%+v, %v), want nil + nil", provider, tasks, err)
		}
	}
}
