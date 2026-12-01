package chat

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/behzad-mousavi/telegram-jira-bot/configs"
	"github.com/behzad-mousavi/telegram-jira-bot/internal/classifier"
	"github.com/behzad-mousavi/telegram-jira-bot/internal/jira"
	"github.com/behzad-mousavi/telegram-jira-bot/internal/telegram"
)

type recordedCall struct {
	Method  string
	ChatID  int64
	MsgID   int64
	Text    string
	CBText  string
	CBAlert bool
}

func newTestBot(t *testing.T, jiraHandler http.HandlerFunc, llmHandler http.HandlerFunc) (*Bot, *[]recordedCall, *sync.Mutex) {
	t.Helper()
	var mu sync.Mutex
	var calls []recordedCall

	tgSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method := strings.TrimPrefix(r.URL.Path, "/bot/")
		var payload struct {
			ChatID    int64  `json:"chat_id"`
			MessageID int64  `json:"message_id"`
			Text      string `json:"text"`
			ShowAlert bool   `json:"show_alert"`
		}
		_ = json.NewDecoder(r.Body).Decode(&payload)
		mu.Lock()
		calls = append(calls, recordedCall{
			Method:  method,
			ChatID:  payload.ChatID,
			MsgID:   payload.MessageID,
			Text:    payload.Text,
			CBText:  payload.Text,
			CBAlert: payload.ShowAlert,
		})
		mu.Unlock()
		switch method {
		case "getMe":
			_, _ = w.Write([]byte(`{"ok":true,"result":{"id":999,"is_bot":true,"username":"TestBot"}}`))
		default:
			_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":1}}`))
		}
	}))
	t.Cleanup(tgSrv.Close)

	if llmHandler == nil {
		llmHandler = func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(`{"content":[{"type":"text","text":"{\"title\":\"Fix bug\",\"description\":\"Details\"}"}],"stop_reason":"end_turn"}`))
		}
	}
	llmSrv := httptest.NewServer(llmHandler)
	t.Cleanup(llmSrv.Close)

	if jiraHandler == nil {
		jiraHandler = func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(`{"total":0,"issues":[]}`))
		}
	}
	jiraSrv := httptest.NewServer(jiraHandler)
	t.Cleanup(jiraSrv.Close)

	var cfg configs.Config
	cfg.Telegram.Token = ""
	cfg.LLM.APIKey = "k"
	cfg.LLM.BaseURL = llmSrv.URL
	cfg.LLM.Model = "m"
	cfg.Jira.BaseURL = jiraSrv.URL
	cfg.Jira.AccessToken = "pat"
	cfg.Jira.ProjectKey = "PROJ"
	cfg.Jira.Assignees = []configs.Assignee{{Name: "alice", Label: "Alice", TelegramID: 42}}

	tg := telegram.NewWithBaseURL("", tgSrv.URL)
	bot := NewBot(tg, classifier.NewClassifier(cfg), jira.NewJira(cfg), cfg)
	// Clear startup getMe/setMyCommands calls from recorded slice.
	mu.Lock()
	calls = nil
	mu.Unlock()
	return bot, &calls, &mu
}

func TestMentionParsingEdgeCases(t *testing.T) {
	bot := &Bot{username: "TestBot", botUserID: 999}

	// Case-insensitive + multiple mentions should not duplicate text.
	msg := &telegram.Message{
		Text: "🚀 @testbot fix login and ping @TESTBOT",
		Entities: []telegram.Entity{
			{Type: "mention", Offset: 3, Length: 8},
			{Type: "mention", Offset: 31, Length: 8},
		},
	}
	got, ok := bot.mentionWithText(msg)
	if !ok || got != "🚀 fix login and ping" {
		t.Fatalf("mentionWithText = (%q, %v), want (%q, true)", got, ok, "🚀 fix login and ping")
	}

	// Bare mention works case-insensitively and with text_mention even without username.
	if !bot.mentioned(&telegram.Message{
		Text:     "  @testbot ",
		Entities: []telegram.Entity{{Type: "mention", Offset: 2, Length: 8}},
	}) {
		t.Errorf("expected bare lowercase mention to match")
	}

	noUserBot := &Bot{botUserID: 999}
	if !noUserBot.mentioned(&telegram.Message{
		Text:     "Bot",
		Entities: []telegram.Entity{{Type: "text_mention", Offset: 0, Length: 3, User: &telegram.User{ID: 999}}},
	}) {
		t.Errorf("expected bare text_mention to match even when bot username is empty")
	}
}

func TestIdleWizardDoesNotSwallowGroupMentionsAndGuardsDoubleTap(t *testing.T) {
	bot, calls, mu := newTestBot(t, nil, nil)

	user := &telegram.User{ID: 42, FirstName: "Alice"}
	chat := telegram.Chat{ID: -100, Type: "supergroup", Title: "Devs"}

	// Start wizard via mention.
	bot.HandleMessage(&telegram.Message{
		MessageID: 10,
		From:      user,
		Chat:      chat,
		Text:      "@testbot fix login",
		Entities:  []telegram.Entity{{Type: "mention", Offset: 0, Length: 8}},
	})

	// While waiting on Yes/No (stepAskCreate), ordinary messages shouldn't be swallowed,
	// and a second @bot mention should report busyMsg instead of disappearing.
	bot.HandleMessage(&telegram.Message{
		MessageID: 11,
		From:      user,
		Chat:      chat,
		Text:      "@testbot another task",
		Entities:  []telegram.Entity{{Type: "mention", Offset: 0, Length: 8}},
	})

	mu.Lock()
	var sawBusy bool
	for _, c := range *calls {
		if c.Method == "sendMessage" && c.Text == busyMsg {
			sawBusy = true
		}
	}
	*calls = nil
	mu.Unlock()
	if !sawBusy {
		t.Fatalf("expected second @bot mention while wizard is waiting on buttons to reply with busyMsg")
	}

	// Double-tapping wiz:yes should only emit the title prompt once.
	q := &telegram.CallbackQuery{
		ID:   "q1",
		From: *user,
		Data: "wiz:yes",
		Message: &telegram.Message{
			MessageID: 12,
			Chat:      chat,
		},
	}
	bot.HandleCallback(q)
	bot.HandleCallback(q)

	mu.Lock()
	titlePrompts := 0
	for _, c := range *calls {
		if c.Method == "sendMessage" && strings.Contains(c.Text, titleRecMsg) {
			titlePrompts++
		}
	}
	mu.Unlock()
	if titlePrompts != 1 {
		t.Fatalf("expected 1 title prompt after double-tap wiz:yes, got %d", titlePrompts)
	}
}

func TestMenuAwaitTextAcceptsPhotoCaption(t *testing.T) {
	bot, _, _ := newTestBot(t, nil, nil)
	user := &telegram.User{ID: 42, FirstName: "Alice"}
	chat := telegram.Chat{ID: -100, Type: "supergroup", Title: "Devs"}

	bot.HandleCallback(&telegram.CallbackQuery{
		ID:      "q1",
		From:    *user,
		Data:    "wiz:new_task",
		Message: &telegram.Message{MessageID: 5, Chat: chat},
	})

	// Reply with a photo + caption (Text is empty).
	bot.HandleMessage(&telegram.Message{
		MessageID: 6,
		From:      user,
		Chat:      chat,
		Caption:   "fix dashboard layout",
		Photo: []telegram.PhotoSize{
			{FileID: "small", Width: 100, Height: 100},
			{FileID: "large", Width: 800, Height: 600},
		},
	})

	w := bot.convs.get(convKey{chat.ID, user.ID})
	if w == nil {
		t.Fatalf("expected wizard to advance after captioned photo input")
	}
	if w.taskText != "fix dashboard layout" || w.photoFileID != "large" || w.step != stepAskCreate {
		t.Fatalf("unexpected wizard state: %+v", w)
	}
}

func TestSendMyTasksEmptyEditsExistingMessageAndRosterGatesCallbacks(t *testing.T) {
	bot, calls, mu := newTestBot(t, nil, nil)

	// Registered user paging to an empty result edits existing message.
	bot.HandleCallback(&telegram.CallbackQuery{
		ID:      "q1",
		From:    telegram.User{ID: 42},
		Data:    "mt:list:0",
		Message: &telegram.Message{MessageID: 77, Chat: telegram.Chat{ID: 42, Type: "private"}},
	})

	// Unregistered user trying mt:sel or st: gets rejected.
	bot.HandleCallback(&telegram.CallbackQuery{
		ID:   "q2",
		From: telegram.User{ID: 777},
		Data: "mt:sel:PROJ-1",
	})

	mu.Lock()
	defer mu.Unlock()
	var editedEmpty, rejectedUnreg bool
	for _, c := range *calls {
		if c.Method == "editMessageText" && c.MsgID == 77 && strings.Contains(c.Text, "no open tasks") {
			editedEmpty = true
		}
		if c.Method == "answerCallbackQuery" && c.CBText == notRegisteredMsg && c.CBAlert {
			rejectedUnreg = true
		}
	}
	if !editedEmpty {
		t.Errorf("expected empty /tasks callback to edit message 77")
	}
	if !rejectedUnreg {
		t.Errorf("expected unregistered user callback to be rejected with alert")
	}
}

func TestTaskStorePruning(t *testing.T) {
	s := newTaskStore()
	old := time.Now().UTC().Add(-25 * time.Hour)
	for i := 0; i < maxPendingTasks+20; i++ {
		pt := s.NewManualTask(1, "c", "t", "d", "", "Medium", "a", "x", "")
		if i < 50 {
			s.SetStatus(pt.ID, "created", "PROJ-1")
			s.mu.Lock()
			s.pending[pt.ID].CreatedAt = old
			s.mu.Unlock()
		}
	}
	if len(s.pending) > maxPendingTasks {
		t.Fatalf("expected taskStore size <= %d, got %d", maxPendingTasks, len(s.pending))
	}
}
