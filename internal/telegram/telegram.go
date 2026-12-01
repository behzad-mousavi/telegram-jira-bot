package telegram

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"sort"
	"time"
	"unicode/utf16"

	"github.com/behzad-mousavi/telegram-jira-bot/internal/format"
)

// Telegram is a deliberately thin Bot API client: long-poll getUpdates plus
// the three methods the bot needs. Hand-written so every request is visible.

type User struct {
	ID        int64  `json:"id"`
	IsBot     bool   `json:"is_bot"`
	FirstName string `json:"first_name"`
	LastName  string `json:"last_name"`
	UserName  string `json:"username"`
}

type Chat struct {
	ID    int64  `json:"id"`
	Type  string `json:"type"` // "group" | "supergroup" | "private" | ...
	Title string `json:"title"`
}

// Entity is one message entity (@mention, hashtag, ...). Offset and Length
// are in UTF-16 code units — Telegram's indexing — not bytes or runes.
type Entity struct {
	Type   string `json:"type"` // "mention" | "text_mention" | ...
	Offset int    `json:"offset"`
	Length int    `json:"length"`
	User   *User  `json:"user"` // text_mention only
}

// Document represents a general file attached to a message.
type Document struct {
	FileID   string `json:"file_id"`
	FileName string `json:"file_name"`
	MimeType string `json:"mime_type"`
	FileSize int64  `json:"file_size"`
}

type Message struct {
	MessageID       int64       `json:"message_id"`
	From            *User       `json:"from"`        // nil for anonymous/admin messages
	SenderChat      Chat        `json:"sender_chat"` // set for anonymous-admin messages
	Chat            Chat        `json:"chat"`
	Text            string      `json:"text"` // empty for media messages
	Caption         string      `json:"caption"`
	Entities        []Entity    `json:"entities"`          // entities of Text
	CaptionEntities []Entity    `json:"caption_entities"`  // entities of Caption
	Photo           []PhotoSize `json:"photo"`             // sizes of one attached photo, ascending
	Document        *Document   `json:"document"`          // attached file (logs, PDFs, screenshots)
	ReplyToMessage  *Message    `json:"reply_to_message"`  // quoted parent message, if any
	ThreadID        int64       `json:"message_thread_id"` // forum topic; 0 outside topics
	EditDate        int64       `json:"edit_date"`         // nonzero when this is an edited_message
}

// PhotoSize is one size variant of an attached photo. FileID is what getFile
// resolves; the largest size is the one worth attaching to Jira.
type PhotoSize struct {
	FileID string `json:"file_id"`
	Width  int    `json:"width"`
	Height int    `json:"height"`
}

type CallbackQuery struct {
	ID      string   `json:"id"`
	From    User     `json:"from"`
	Data    string   `json:"data"` // "create:<id>" | "discard:<id>"
	Message *Message `json:"message"`
}

type Update struct {
	UpdateID      int64          `json:"update_id"`
	Message       *Message       `json:"message"`
	EditedMessage *Message       `json:"edited_message"`
	CallbackQuery *CallbackQuery `json:"callback_query"`
}

type InlineButton struct {
	Text         string `json:"text"`
	CallbackData string `json:"callback_data"`
}

type InlineKeyboard struct {
	InlineKeyboard [][]InlineButton `json:"inline_keyboard"`
}

// ForceReply switches the user's client into reply mode, quoting the bot's
// message above the input. Used for wizard edits: the quoted text holds the
// current value so the user can copy-edit instead of retyping.
type ForceReply struct {
	ForceReply            bool   `json:"force_reply"`
	InputFieldPlaceholder string `json:"input_field_placeholder,omitempty"`
}

type Telegram struct {
	token   string
	baseURL string
	api     *http.Client // regular calls
	poll    *http.Client // long polling (needs a longer timeout)
}

// NewTelegram builds a client. proxy ("" = direct) applies to Telegram
// traffic only — Jira and the LLM endpoint keep direct connections.
func New(token, proxy string) *Telegram {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	if proxy != "" {
		proxyURL, err := url.Parse(proxy)
		if err != nil {
			log.Fatalf("invalid TELEGRAM_PROXY %q: %v", proxy, err)
		}
		transport.Proxy = http.ProxyURL(proxyURL)
	}
	return &Telegram{
		token:   token,
		baseURL: "https://api.telegram.org",
		api:     &http.Client{Timeout: 15 * time.Second, Transport: transport},
		poll:    &http.Client{Timeout: 70 * time.Second, Transport: transport},
	}
}

// NewWithBaseURL constructs a client targeting a custom Bot API base URL (for tests).
func NewWithBaseURL(token, baseURL string) *Telegram {
	return &Telegram{
		token:   token,
		baseURL: baseURL,
		api:     &http.Client{Timeout: 15 * time.Second},
		poll:    &http.Client{Timeout: 70 * time.Second},
	}
}

// call posts one Bot API method and unwraps {"ok":true,"result":...}.
func (t *Telegram) call(client *http.Client, method string, payload any) (json.RawMessage, error) {
	return t.callContext(context.Background(), client, method, payload)
}

func (t *Telegram) callContext(ctx context.Context, client *http.Client, method string, payload any) (json.RawMessage, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	base := t.baseURL
	if base == "" {
		base = "https://api.telegram.org"
	}
	req, err := http.NewRequestWithContext(ctx, "POST", base+"/bot"+t.token+"/"+method, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	var envelope struct {
		OK          bool            `json:"ok"`
		Description string          `json:"description"`
		Result      json.RawMessage `json:"result"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&envelope); err != nil {
		return nil, err
	}
	if !envelope.OK {
		return nil, fmt.Errorf("telegram %s: %s", method, envelope.Description)
	}
	return envelope.Result, nil
}

// GetMe returns the bot's own account — used to learn our @username and
// user id for mention detection.
func (t *Telegram) GetMe() (User, error) {
	raw, err := t.call(t.api, "getMe", nil)
	if err != nil {
		return User{}, err
	}
	var me User
	if err := json.Unmarshal(raw, &me); err != nil {
		return User{}, err
	}
	return me, nil
}

// SetCommands publishes the bot's command list — what Telegram shows in
// the "/" menu and the empty-input placeholder. Scope "": every chat type.
func (t *Telegram) SetCommands(commands map[string]string) error {
	list := make([]struct {
		Command     string `json:"command"`
		Description string `json:"description"`
	}, 0, len(commands))
	for cmd, desc := range commands {
		list = append(list, struct {
			Command     string `json:"command"`
			Description string `json:"description"`
		}{Command: cmd, Description: desc})
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Command < list[j].Command })
	_, err := t.call(t.api, "setMyCommands", map[string]any{"commands": list})
	return err
}

// EntitySpan converts an entity's UTF-16 offset and length into UTF-8 byte
// indices [start, end) into text. Returns ok=false if the span is invalid.
func EntitySpan(text string, e Entity) (start, end int, ok bool) {
	if e.Offset < 0 || e.Length <= 0 {
		return 0, 0, false
	}
	seen := 0 // UTF-16 code units consumed so far
	foundStart := false
	for i, r := range text {
		if !foundStart && seen == e.Offset {
			start = i
			foundStart = true
		}
		if foundStart && seen == e.Offset+e.Length {
			return start, i, true
		}
		seen += utf16.RuneLen(r) // returns 2 for astral runes, 1 otherwise
	}
	if !foundStart {
		return 0, 0, false // offset beyond text — malformed entity
	}
	return start, len(text), true // entity runs to the end of the text
}

// EntityText extracts the slice of text an entity covers, converting the
// entity's UTF-16 offsets to byte offsets for Go string slicing.
func EntityText(text string, e Entity) string {
	start, end, ok := EntitySpan(text, e)
	if !ok {
		return ""
	}
	return text[start:end]
}

// PollUpdates long-polls for updates after the given offset
// (Telegram blocks up to 50s waiting for new ones).
func (t *Telegram) PollUpdates(ctx context.Context, offset int64) ([]Update, error) {
	raw, err := t.callContext(ctx, t.poll, "getUpdates", map[string]any{
		"offset":          offset,
		"timeout":         50,
		"allowed_updates": []string{"message", "edited_message", "callback_query"},
	})
	if err != nil {
		return nil, err
	}
	var updates []Update
	if err := json.Unmarshal(raw, &updates); err != nil {
		return nil, err
	}
	return updates, nil
}

// LatestUpdateID returns the newest queued update id. Used once on first
// start to skip everything that arrived while the bot was offline.
func (t *Telegram) LatestUpdateID() (int64, error) {
	raw, err := t.call(t.poll, "getUpdates", map[string]any{"offset": -1, "limit": 1})
	if err != nil {
		return 0, err
	}
	var updates []Update
	if err := json.Unmarshal(raw, &updates); err != nil {
		return 0, err
	}
	if len(updates) == 0 {
		return 0, nil
	}
	return updates[0].UpdateID, nil
}

// SendMessage posts an HTML text message, optionally with an inline keyboard.
// threadID != 0 targets a forum topic (General is 0 — omitting the field is
// identical there).
func (t *Telegram) SendMessage(chatID, threadID int64, text string, kb *InlineKeyboard) error {
	payload := map[string]any{
		"chat_id":    chatID,
		"text":       text,
		"parse_mode": "HTML",
	}
	if threadID != 0 {
		payload["message_thread_id"] = threadID
	}
	if kb != nil {
		payload["reply_markup"] = kb
	}
	_, err := t.call(t.api, "sendMessage", payload)
	return err
}

// SendMessageForceReply posts an HTML text message that puts the user's
// client into reply mode with this message quoted above the input.
func (t *Telegram) SendMessageForceReply(chatID, threadID int64, text string, fr ForceReply) error {
	payload := map[string]any{
		"chat_id":      chatID,
		"text":         text,
		"parse_mode":   "HTML",
		"reply_markup": fr,
	}
	if threadID != 0 {
		payload["message_thread_id"] = threadID
	}
	_, err := t.call(t.api, "sendMessage", payload)
	return err
}

// EditMessageText rewrites a previously sent message. A non-nil kb attaches
// a fresh inline keyboard (nil removes any existing one).
func (t *Telegram) EditMessageText(chatID, messageID int64, text string, kb *InlineKeyboard) error {
	payload := map[string]any{
		"chat_id":    chatID,
		"message_id": messageID,
		"text":       text,
		"parse_mode": "HTML",
	}
	if kb != nil {
		payload["reply_markup"] = kb
	}
	_, err := t.call(t.api, "editMessageText", payload)
	return err
}

// AnswerCallback stops the button's loading spinner. showAlert pops up a
// dialog instead of a small toast. Telegram caps text at 200 characters.
func (t *Telegram) AnswerCallback(callbackID, text string, showAlert bool) error {
	payload := map[string]any{"callback_query_id": callbackID}
	if text != "" {
		payload["text"] = format.TruncRunes(text, 199)
		payload["show_alert"] = showAlert
	}
	_, err := t.call(t.api, "answerCallbackQuery", payload)
	return err
}

// DownloadFile resolves a file_id via getFile and fetches its bytes from
// Telegram's storage host. Used to pull an attached photo before handing it
// to Jira.
func (t *Telegram) DownloadFile(fileID string) ([]byte, error) {
	raw, err := t.call(t.api, "getFile", map[string]any{"file_id": fileID})
	if err != nil {
		return nil, err
	}
	var meta struct {
		FilePath string `json:"file_path"`
	}
	if err := json.Unmarshal(raw, &meta); err != nil {
		return nil, err
	}
	if meta.FilePath == "" {
		return nil, fmt.Errorf("telegram getFile: no file_path for %s", fileID)
	}
	base := t.baseURL
	if base == "" {
		base = "https://api.telegram.org"
	}
	resp, err := t.api.Get(base + "/file/bot" + t.token + "/" + meta.FilePath)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("telegram file download: HTTP %d", resp.StatusCode)
	}
	// 20 MB — Telegram caps bot downloads at 20 MB anyway.
	return io.ReadAll(io.LimitReader(resp.Body, 20<<20))
}
