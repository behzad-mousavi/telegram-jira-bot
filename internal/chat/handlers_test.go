package chat

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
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
	Method      string
	ChatID      int64
	MsgID       int64
	Text        string
	CBText      string
	CBAlert     bool
	ReplyMarkup *telegram.InlineKeyboard
}

func newTestBot(t *testing.T, jiraHandler http.HandlerFunc, llmHandler http.HandlerFunc) (*Bot, *[]recordedCall, *sync.Mutex) {
	t.Helper()
	return newTestBotWithConfig(t, nil, jiraHandler, llmHandler)
}

func newTestBotWithConfig(t *testing.T, customizeCfg func(*configs.Config), jiraHandler http.HandlerFunc, llmHandler http.HandlerFunc) (*Bot, *[]recordedCall, *sync.Mutex) {
	t.Helper()
	var mu sync.Mutex
	var calls []recordedCall

	tgSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/file/bot") {
			_, _ = w.Write([]byte("payload:" + r.URL.Path))
			return
		}
		method := strings.TrimPrefix(r.URL.Path, "/bot/")
		var payload struct {
			ChatID      int64                    `json:"chat_id"`
			MessageID   int64                    `json:"message_id"`
			Text        string                   `json:"text"`
			ShowAlert   bool                     `json:"show_alert"`
			FileID      string                   `json:"file_id"`
			ReplyMarkup *telegram.InlineKeyboard `json:"reply_markup"`
		}
		_ = json.NewDecoder(r.Body).Decode(&payload)
		mu.Lock()
		calls = append(calls, recordedCall{
			Method:      method,
			ChatID:      payload.ChatID,
			MsgID:       payload.MessageID,
			Text:        payload.Text,
			CBText:      payload.Text,
			CBAlert:     payload.ShowAlert,
			ReplyMarkup: payload.ReplyMarkup,
		})
		mu.Unlock()
		switch method {
		case "getMe":
			_, _ = w.Write([]byte(`{"ok":true,"result":{"id":999,"is_bot":true,"username":"TestBot"}}`))
		case "getFile":
			_, _ = w.Write([]byte(`{"ok":true,"result":{"file_path":"files/` + payload.FileID + `"}}`))
		default:
			_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":1}}`))
		}
	}))
	t.Cleanup(tgSrv.Close)

	if llmHandler == nil {
		llmHandler = func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(`{"content":[{"type":"text","text":"{\"title\":\"Fix bug\",\"description\":\"Details\",\"kind\":\"task\",\"priority\":\"Medium\",\"assignee\":\"\"}"}],"stop_reason":"end_turn"}`))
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
	cfg.LLM.Provider = "anthropic"
	cfg.LLM.APIKey = "k"
	cfg.LLM.BaseURL = llmSrv.URL
	cfg.LLM.Model = "m"
	cfg.Jira.BaseURL = jiraSrv.URL
	cfg.Jira.AccessToken = "pat"
	cfg.Jira.ProjectKey = "PROJ"
	cfg.Jira.IssueType = "Task"
	cfg.Jira.Assignees = []configs.Assignee{{Name: "alice", Label: "Alice", TelegramID: 42}}
	if customizeCfg != nil {
		customizeCfg(&cfg)
	}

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
	if w.taskText != "fix dashboard layout" || len(w.attachments) != 1 || w.attachments[0].FileID != "large" || w.step != stepAskCreate {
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
		pt := s.NewManualTask(1, "c", "t", "d", "task", "", "Medium", "a", "x", nil)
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

func TestReplyToMessageBareAndWithInstructions(t *testing.T) {
	var llmMu sync.Mutex
	var prompts []string
	bot, calls, mu := newTestBot(t, nil, func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []struct {
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if len(req.Messages) > 0 {
			llmMu.Lock()
			prompts = append(prompts, req.Messages[0].Content)
			llmMu.Unlock()
		}
		_, _ = w.Write([]byte(`{"content":[{"type":"text","text":"{\"title\":\"Quoted bug\",\"description\":\"Details\",\"kind\":\"bug\",\"priority\":\"High\",\"assignee\":\"alice\"}"}],"stop_reason":"end_turn"}`))
	})

	alice := &telegram.User{ID: 42, FirstName: "Alice"}
	bob := &telegram.User{ID: 77, UserName: "bob"}
	chat := telegram.Chat{ID: -100, Type: "supergroup", Title: "Devs"}

	// 1. Bare @bot replying to another message with text + document starts review directly.
	bot.HandleMessage(&telegram.Message{
		MessageID: 20,
		From:      alice,
		Chat:      chat,
		Text:      "@testbot",
		Entities:  []telegram.Entity{{Type: "mention", Offset: 0, Length: 8}},
		ReplyToMessage: &telegram.Message{
			MessageID: 19,
			From:      bob,
			Chat:      chat,
			Text:      "Payment webhook returns 500",
			Document:  &telegram.Document{FileID: "doc1", FileName: "webhook.log", FileSize: 1234},
		},
	})

	w := bot.convs.get(convKey{chat.ID, alice.ID})
	if w == nil || w.step != stepAskCreate {
		t.Fatalf("expected bare @bot reply to start review, got %+v", w)
	}
	if !strings.Contains(w.taskText, "Quoted message from @bob:\nPayment webhook returns 500") {
		t.Errorf("unexpected taskText: %q", w.taskText)
	}
	if len(w.attachments) != 1 || w.attachments[0].FileID != "doc1" || w.attachments[0].FileName != "webhook.log" {
		t.Errorf("unexpected attachments: %+v", w.attachments)
	}
	bot.convs.remove(convKey{chat.ID, alice.ID})

	// 2. Reply with @bot <instructions> combines quoted message, instructions, and attachments from both.
	bot.HandleMessage(&telegram.Message{
		MessageID: 21,
		From:      alice,
		Chat:      chat,
		Caption:   "@testbot please investigate ASAP",
		CaptionEntities: []telegram.Entity{
			{Type: "mention", Offset: 0, Length: 8},
		},
		Photo: []telegram.PhotoSize{{FileID: "photo1", Width: 640, Height: 480}},
		ReplyToMessage: &telegram.Message{
			MessageID: 19,
			From:      bob,
			Chat:      chat,
			Caption:   "Checkout stack trace",
			Document:  &telegram.Document{FileID: "doc2", FileName: "trace.txt"},
		},
	})

	w2 := bot.convs.get(convKey{chat.ID, alice.ID})
	if w2 == nil || len(w2.attachments) != 2 {
		t.Fatalf("expected 2 merged attachments, got %+v", w2)
	}
	if !strings.Contains(w2.taskText, "Checkout stack trace") || !strings.Contains(w2.taskText, "please investigate ASAP") {
		t.Errorf("expected both quoted text and instructions in taskText, got %q", w2.taskText)
	}
	bot.convs.remove(convKey{chat.ID, alice.ID})

	// 3. Bare @bot replying to an empty service message (e.g., forum_topic_created) opens menu.
	mu.Lock()
	*calls = nil
	mu.Unlock()
	bot.HandleMessage(&telegram.Message{
		MessageID:      22,
		From:           alice,
		Chat:           chat,
		ThreadID:       55,
		Text:           "@testbot",
		Entities:       []telegram.Entity{{Type: "mention", Offset: 0, Length: 8}},
		ReplyToMessage: &telegram.Message{MessageID: 55, Chat: chat},
	})
	mu.Lock()
	var sawMenu bool
	for _, c := range *calls {
		if c.Method == "sendMessage" && c.Text == menuText {
			sawMenu = true
		}
	}
	mu.Unlock()
	if !sawMenu {
		t.Errorf("expected bare @bot on empty forum header reply to open menu")
	}
}

func TestWizardKindStepRecommendationsAndDocumentUpload(t *testing.T) {
	var jiraMu sync.Mutex
	var createdIssue map[string]any
	var uploadedFiles []string

	bot, calls, mu := newTestBotWithConfig(t,
		func(cfg *configs.Config) {
			cfg.Jira.MapPriority = true
		},
		func(w http.ResponseWriter, r *http.Request) {
			switch {
			case strings.HasSuffix(r.URL.Path, "/rest/api/2/issue"):
				_ = json.NewDecoder(r.Body).Decode(&createdIssue)
				_, _ = w.Write([]byte(`{"key":"PROJ-42"}`))
			case strings.Contains(r.URL.Path, "/attachments"):
				mr, err := r.MultipartReader()
				if err == nil {
					for {
						part, err := mr.NextPart()
						if err == io.EOF {
							break
						}
						if err != nil {
							break
						}
						jiraMu.Lock()
						uploadedFiles = append(uploadedFiles, part.FileName())
						jiraMu.Unlock()
						_, _ = io.ReadAll(part)
					}
				}
				_, _ = w.Write([]byte(`[{"id":"1"}]`))
			default:
				_, _ = w.Write([]byte(`{"total":0,"issues":[]}`))
			}
		},
		func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(`{"content":[{"type":"text","text":"{\"title\":\"Crash on upload\",\"description\":\"Fails with 500\",\"kind\":\"bug\",\"priority\":\"Highest\",\"assignee\":\"alice\"}"}],"stop_reason":"end_turn"}`))
		},
	)

	user := telegram.User{ID: 42, FirstName: "Alice"}
	chat := telegram.Chat{ID: -100, Type: "supergroup", Title: "Devs"}

	bot.HandleMessage(&telegram.Message{
		MessageID:       10,
		From:            &user,
		Chat:            chat,
		Caption:         "@testbot crash when uploading log",
		CaptionEntities: []telegram.Entity{{Type: "mention", Offset: 0, Length: 8}},
		Photo:           []telegram.PhotoSize{{FileID: "p1", Width: 500, Height: 500}},
		Document:        &telegram.Document{FileID: "d1", FileName: "crash.log", FileSize: 512},
	})

	cb := func(data string) {
		bot.HandleCallback(&telegram.CallbackQuery{
			ID:      "cb-" + data,
			From:    user,
			Data:    data,
			Message: &telegram.Message{MessageID: 99, Chat: chat},
		})
	}

	cb("wiz:yes")
	cb("wiz:tok")
	cb("wiz:dok") // should present kindKeyboard with ⭐ 🐛 Bug
	cb("wiz:kind:bug")
	cb("wiz:assign:0")
	cb("wiz:prio:highest")

	// Verify AI recommendation stars were shown on kind, assignee, and priority keyboards.
	mu.Lock()
	var sawKindStar, sawAssignStar, sawPrioStar bool
	var confirmCall string
	for _, c := range *calls {
		if c.Method == "sendMessage" && c.ReplyMarkup != nil {
			for _, row := range c.ReplyMarkup.InlineKeyboard {
				for _, btn := range row {
					if btn.CallbackData == "wiz:kind:bug" && strings.HasPrefix(btn.Text, "⭐ ") {
						sawKindStar = true
					}
					if btn.CallbackData == "wiz:assign:0" && strings.HasPrefix(btn.Text, "⭐ ") {
						sawAssignStar = true
					}
					if btn.CallbackData == "wiz:prio:highest" && strings.HasPrefix(btn.Text, "⭐ ") {
						sawPrioStar = true
					}
				}
			}
		}
		if c.Method == "sendMessage" && strings.Contains(c.Text, "Task detected") {
			confirmCall = c.Text
		}
	}
	mu.Unlock()

	if !sawKindStar || !sawAssignStar || !sawPrioStar {
		t.Errorf("expected ⭐ markers on kind=%v assignee=%v priority=%v", sawKindStar, sawAssignStar, sawPrioStar)
	}
	if !strings.Contains(confirmCall, "🏷️ bug") || !strings.Contains(confirmCall, "2 attachments") {
		t.Errorf("unexpected confirmation card text: %q", confirmCall)
	}

	// Click Create on the confirmation card (task ID 1).
	cb("create:1")

	jiraMu.Lock()
	defer jiraMu.Unlock()
	fields, _ := createdIssue["fields"].(map[string]any)
	if fields == nil {
		t.Fatalf("expected Jira create payload fields, got %+v", createdIssue)
	}
	if prio, _ := fields["priority"].(map[string]any); prio == nil || prio["name"] != "Highest" {
		t.Errorf("expected priority Highest in Jira payload, got %+v", fields["priority"])
	}
	if len(uploadedFiles) != 2 || uploadedFiles[0] != "photo.jpg" || uploadedFiles[1] != "crash.log" {
		t.Errorf("uploadedFiles = %v, want [photo.jpg crash.log]", uploadedFiles)
	}
}

func TestPersistenceRoundTripAndLegacyMigration(t *testing.T) {
	statePath := filepath.Join(t.TempDir(), "state.json")

	bot1, _, _ := newTestBotWithConfig(t, func(cfg *configs.Config) {
		cfg.StateFile = statePath
	}, nil, nil)

	bot1.SetUpdateOffset(555)
	pt := bot1.tasks.NewManualTask(-100, "Devs", "Persist me", "Body", "feature", "alice", "High", "@alice", "persist me", []Attachment{
		{FileID: "doc9", FileName: "spec.pdf"},
	})
	if err := bot1.SaveState(); err != nil {
		t.Fatalf("SaveState failed: %v", err)
	}

	// Reload into a fresh bot instance pointing at the same file.
	bot2, _, _ := newTestBotWithConfig(t, func(cfg *configs.Config) {
		cfg.StateFile = statePath
	}, nil, nil)

	if bot2.UpdateOffset() != 555 {
		t.Errorf("UpdateOffset = %d, want 555", bot2.UpdateOffset())
	}
	got := bot2.tasks.Get(pt.ID)
	if got == nil || got.Title != "Persist me" || got.Kind != "feature" || len(got.Attachments) != 1 || got.Attachments[0].FileName != "spec.pdf" {
		t.Fatalf("restored task mismatch: %+v", got)
	}
	// NextTaskID should advance past restored ID.
	ptNext := bot2.tasks.NewManualTask(-100, "Devs", "Next", "Body", "task", "", "Low", "@alice", "next", nil)
	if ptNext.ID <= pt.ID {
		t.Errorf("expected next task ID > %d, got %d", pt.ID, ptNext.ID)
	}

	// Verify legacy photo_file_id migrates to Attachments on load.
	legacyJSON := `{"update_offset":700,"next_task_id":5,"tasks":[{"id":4,"chat_id":-1,"chat_title":"C","title":"Legacy","description":"D","priority":"Medium","kind":"task","confidence":1,"photo_file_id":"old_photo","status":"pending"}]}`
	if err := os.WriteFile(statePath, []byte(legacyJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	bot3, _, _ := newTestBotWithConfig(t, func(cfg *configs.Config) {
		cfg.StateFile = statePath
	}, nil, nil)
	legacyTask := bot3.tasks.Get(4)
	if legacyTask == nil || len(legacyTask.Attachments) != 1 || legacyTask.Attachments[0].FileID != "old_photo" || legacyTask.Attachments[0].FileName != "photo.jpg" {
		t.Fatalf("expected legacy photo_file_id to migrate to Attachments, got %+v", legacyTask)
	}
}

func TestWizardWithoutAIProviderNone(t *testing.T) {
	llmCalled := false
	bot, calls, mu := newTestBotWithConfig(t,
		func(cfg *configs.Config) {
			cfg.LLM.Provider = "none"
		},
		nil,
		func(w http.ResponseWriter, r *http.Request) {
			llmCalled = true
			w.WriteHeader(http.StatusInternalServerError)
		},
	)

	user := telegram.User{ID: 42, FirstName: "Alice"}
	chat := telegram.Chat{ID: -100, Type: "supergroup", Title: "Devs"}

	bot.HandleMessage(&telegram.Message{
		MessageID: 1,
		From:      &user,
		Chat:      chat,
		Text:      "@testbot deploy script broken",
		Entities:  []telegram.Entity{{Type: "mention", Offset: 0, Length: 8}},
	})
	if llmCalled {
		t.Fatalf("expected no LLM HTTP call when llm.provider=none")
	}

	// Confirming Yes skips title recommendation and asks user to type title directly.
	bot.HandleCallback(&telegram.CallbackQuery{
		ID:      "q1",
		From:    user,
		Data:    "wiz:yes",
		Message: &telegram.Message{MessageID: 2, Chat: chat},
	})
	// Type title -> asks user to type description directly.
	bot.HandleMessage(&telegram.Message{
		MessageID: 3,
		From:      &user,
		Chat:      chat,
		Text:      "Fix deploy script",
	})
	// Type description -> shows kindKeyboard without any ⭐ stars.
	bot.HandleMessage(&telegram.Message{
		MessageID: 4,
		From:      &user,
		Chat:      chat,
		Text:      "Script exits 1 on missing env var",
	})

	mu.Lock()
	var askedTitle, askedDesc, sawKindNoStar bool
	for _, c := range *calls {
		if c.Method == "sendMessage" && strings.Contains(c.Text, "Type the task title") {
			askedTitle = true
		}
		if c.Method == "sendMessage" && strings.Contains(c.Text, descEditMsg) {
			askedDesc = true
		}
		if c.Method == "sendMessage" && c.Text == kindMsg && c.ReplyMarkup != nil {
			sawKindNoStar = true
			for _, row := range c.ReplyMarkup.InlineKeyboard {
				for _, btn := range row {
					if strings.HasPrefix(btn.Text, "⭐ ") {
						sawKindNoStar = false
					}
				}
			}
		}
	}
	*calls = nil
	mu.Unlock()
	if !askedTitle || !askedDesc || !sawKindNoStar {
		t.Errorf("unexpected manual flow flags: askedTitle=%v askedDesc=%v sawKindNoStar=%v", askedTitle, askedDesc, sawKindNoStar)
	}

	// Starting from the menu in no-AI mode uses manualTaskPrompt (no false AI drafting promise).
	bot.convs.remove(convKey{chat.ID, user.ID})
	bot.HandleCallback(&telegram.CallbackQuery{
		ID:      "q2",
		From:    user,
		Data:    "wiz:new_task",
		Message: &telegram.Message{MessageID: 5, Chat: chat},
	})
	mu.Lock()
	var sawManualPrompt bool
	for _, c := range *calls {
		if c.Method == "sendMessage" && strings.Contains(c.Text, manualTaskPrompt) {
			sawManualPrompt = true
		}
	}
	mu.Unlock()
	if !sawManualPrompt {
		t.Errorf("expected menu prompt in no-AI mode to contain manualTaskPrompt")
	}
}
