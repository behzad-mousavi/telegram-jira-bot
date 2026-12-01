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
