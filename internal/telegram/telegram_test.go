package telegram

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestEntitySpanUTF16(t *testing.T) {
	// "🚀 " is 2 UTF-16 code units for the rocket + 1 for space = offset 3.
	text := "🚀 @MyBot سلام"
	e := Entity{Type: "mention", Offset: 3, Length: 6}

	start, end, ok := EntitySpan(text, e)
	if !ok {
		t.Fatalf("EntitySpan returned ok=false")
	}
	if got := text[start:end]; got != "@MyBot" {
		t.Fatalf("text[start:end] = %q, want @MyBot", got)
	}
	if got := EntityText(text, e); got != "@MyBot" {
		t.Fatalf("EntityText = %q, want @MyBot", got)
	}

	if _, _, ok := EntitySpan(text, Entity{Offset: -1, Length: 2}); ok {
		t.Errorf("expected ok=false for negative offset")
	}
	if _, _, ok := EntitySpan(text, Entity{Offset: 1, Length: 2}); ok {
		t.Errorf("expected ok=false for offset inside surrogate pair")
	}
}

func TestAnswerCallbackTruncatesTo200Chars(t *testing.T) {
	var gotText string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Text string `json:"text"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatalf("decode body: %v", err)
		}
		gotText = body.Text
		_, _ = w.Write([]byte(`{"ok":true,"result":true}`))
	}))
	defer srv.Close()

	tg := NewWithBaseURL("tok", srv.URL)
	longErr := "Jira error: " + strings.Repeat("x", 350)
	if err := tg.AnswerCallback("cb1", longErr, true); err != nil {
		t.Fatalf("AnswerCallback error: %v", err)
	}
	if n := utf8.RuneCountInString(gotText); n > 200 {
		t.Fatalf("AnswerCallback sent %d runes, want <= 200", n)
	}
}
