package chat

import (
	"fmt"
	"html"
	"log"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/behzad-mousavi/telegram-jira-bot/configs"
	"github.com/behzad-mousavi/telegram-jira-bot/internal/classifier"
	"github.com/behzad-mousavi/telegram-jira-bot/internal/format"
	"github.com/behzad-mousavi/telegram-jira-bot/internal/jira"
	"github.com/behzad-mousavi/telegram-jira-bot/internal/telegram"
)

// Bot wires the poll loop's handlers to their collaborators.
type Bot struct {
	tg           *telegram.Telegram
	clf          *classifier.Classifier
	jira         *jira.Jira
	tasks        *taskStore
	cs           *chatState
	convs        *conversationStore
	cfg          configs.Config
	username     string // our @username without the '@' ("" if the bot has none)
	botUserID    int64
	statePath    string
	updateOffset atomic.Int64
	saveMu       sync.Mutex
}

// NewBot assembles the handler layer. It also asks Telegram who we are —
// mention detection needs our username, and a broken token should fail
// loudly at startup rather than on the first mention.
func NewBot(tg *telegram.Telegram, clf *classifier.Classifier, j *jira.Jira, cfg configs.Config) *Bot {
	me, err := tg.GetMe()
	if err != nil {
		log.Fatalf("telegram getMe: %v", err)
	}
	// Publish the command menu ("type /" list). Non-fatal: a stale menu
	// from an older bot version is cosmetic, not an outage.
	if err := tg.SetCommands(map[string]string{
		"tasks":   "Your open tasks",
		"newtask": "Create a new task",
	}); err != nil {
		log.Printf("telegram setMyCommands: %v", err)
	}
	bot := &Bot{
		tg:        tg,
		clf:       clf,
		jira:      j,
		tasks:     newTaskStore(),
		cs:        newChatState(),
		convs:     newConversationStore(),
		cfg:       cfg,
		username:  strings.TrimPrefix(me.UserName, "@"),
		botUserID: me.ID,
		statePath: cfg.StateFile,
	}
	bot.loadState()
	return bot
}

// HandleMessage filters one incoming update and dispatches commands, mentions,
// or active wizard/prompt inputs.
func (b *Bot) HandleMessage(msg *telegram.Message) {
	if isCommand(msg.Text, "/ping") {
		_ = b.tg.SendMessage(msg.Chat.ID, msg.ThreadID, "pong", nil)
		return
	}
	// /start replies with the user's numeric Telegram ID (needed for the
	// roster's telegram_id field) and the private-inbox entry keyboard.
	if isCommand(msg.Text, "/start") && msg.Chat.Type == "private" && msg.From != nil {
		_ = b.tg.SendMessage(msg.Chat.ID, 0, fmt.Sprintf(
			"Hi! This bot can send you tasks.\n\nYour Telegram ID: <code>%d</code>\n"+
				"Send it to an admin so it can be added to the config.", msg.From.ID), startKeyboard())
		return
	}
	// The private task inbox: /tasks lists the user's unresolved Jira issues,
	// /newtask runs the group review wizard here, and a live sub-task or
	// comment prompt consumes its user's next message.
	if msg.Chat.Type == "private" {
		if msg.From == nil {
			return
		}
		if isCommand(msg.Text, "/tasks") {
			b.sendMyTasks(msg.From.ID, 0, 0, 0)
			return
		}
		if isCommand(msg.Text, "/newtask") {
			b.beginPrivateTask(msg.Chat.ID, msg.From.ID)
			return
		}
		if b.handlePromptInput(msg.From.ID, msg) {
			return
		}
		// A task review running in this private chat consumes its user's
		// messages too (task text, title/description edits, /cancel).
		if b.handleWizardInput(msg.Chat.ID, msg.From.ID, msg) {
			return
		}
		return // private chats have no other purpose yet
	}
	if msg.From != nil && msg.From.IsBot {
		return // ignore other bots
	}
	if allowed := configs.AllowedChats(); len(allowed) > 0 && !allowed[msg.Chat.ID] {
		return
	}
	// A running wizard gets first refusal on its user's messages (including
	// /cancel, so this sits before the command filter below).
	if msg.From != nil && b.handleWizardInput(msg.Chat.ID, msg.From.ID, msg) {
		return
	}
	if strings.HasPrefix(msg.Text, "/") {
		return // other commands are none of our business
	}
	if b.cs.noteSeen(msg.Chat.ID) {
		log.Printf("observed chat_id=%d title=%q", msg.Chat.ID, msg.Chat.Title)
	}

	// A bare mention of us opens the operation menu (or starts a review when
	// replying to a quoted message); a mention leading other text starts the
	// AI review flow. Media messages carry their text in Caption.
	if b.mentioned(msg) {
		if rCtx, rAtts, ok := replyContext(msg); ok && msg.From != nil {
			atts := mergeAttachments(attachmentsOf(msg), rAtts)
			if rCtx != "" {
				b.startReview(msg.Chat.ID, msg.ThreadID, msg.From.ID, msg.Chat.Title, authorOf(msg), rCtx, msg.MessageID, atts)
			} else {
				b.beginReviewFromMenuWithAttachments(msg.Chat.ID, msg.ThreadID, msg.From.ID, msg.Chat.Title, authorOf(msg), atts)
			}
			return
		}
		_ = b.tg.SendMessage(msg.Chat.ID, msg.ThreadID, menuText, menuKeyboard())
		return
	}
	if taskText, ok := b.mentionWithText(msg); ok {
		if msg.From != nil {
			var rAtts []Attachment
			if rCtx, ra, hasReply := replyContext(msg); hasReply {
				rAtts = ra
				if rCtx != "" {
					taskText = rCtx + "\n\nRequest from " + authorOf(msg) + ":\n" + taskText
				}
			}
			atts := mergeAttachments(attachmentsOf(msg), rAtts)
			b.startReview(msg.Chat.ID, msg.ThreadID, msg.From.ID, msg.Chat.Title, authorOf(msg), taskText, msg.MessageID, atts)
		}
		return
	}
}

// HandleEditedMessage reacts to a user editing a message that mentions us:
// the mention-with-text path restarts the review with the corrected text,
// and an edit down to a bare mention opens the menu — same behavior as a
// fresh message. Edits that no longer mention us trigger nothing. Wizard
// input routing is deliberately absent: a wizard reply is always a new
// message, never an edit.
func (b *Bot) HandleEditedMessage(msg *telegram.Message) {
	if msg.Chat.Type == "private" {
		return
	}
	if msg.From != nil && msg.From.IsBot {
		return
	}
	if allowed := configs.AllowedChats(); len(allowed) > 0 && !allowed[msg.Chat.ID] {
		return
	}
	if b.mentioned(msg) {
		if rCtx, rAtts, ok := replyContext(msg); ok && msg.From != nil && rCtx != "" {
			atts := mergeAttachments(attachmentsOf(msg), rAtts)
			b.restartFromEdit(msg.Chat.ID, msg.ThreadID, msg.From.ID, msg.Chat.Title, authorOf(msg), rCtx, msg.MessageID, atts)
			return
		}
		_ = b.tg.SendMessage(msg.Chat.ID, msg.ThreadID, menuText, menuKeyboard())
		return
	}
	if taskText, ok := b.mentionWithText(msg); ok {
		if msg.From != nil {
			var rAtts []Attachment
			if rCtx, ra, hasReply := replyContext(msg); hasReply {
				rAtts = ra
				if rCtx != "" {
					taskText = rCtx + "\n\nRequest from " + authorOf(msg) + ":\n" + taskText
				}
			}
			atts := mergeAttachments(attachmentsOf(msg), rAtts)
			b.restartFromEdit(msg.Chat.ID, msg.ThreadID, msg.From.ID, msg.Chat.Title, authorOf(msg), taskText, msg.MessageID, atts)
		}
		return
	}
}

const maxTelegramFileBytes = 20 << 20 // 20 MB Telegram Bot API download cap

// largestPhotoID returns the file_id of the largest photo size Telegram
// sent with the message (the array is ascending but not guaranteed ordered
// in every client edge case); "" when no photo is attached.
func largestPhotoID(msg *telegram.Message) string {
	best := ""
	var bestArea int
	for _, p := range msg.Photo {
		if area := p.Width * p.Height; area >= bestArea {
			bestArea = area
			best = p.FileID
		}
	}
	return best
}

// attachmentsOf collects photos and documents attached to msg.
func attachmentsOf(msg *telegram.Message) []Attachment {
	if msg == nil {
		return nil
	}
	var atts []Attachment
	if id := largestPhotoID(msg); id != "" {
		atts = append(atts, Attachment{FileID: id, FileName: "photo.jpg"})
	}
	if msg.Document != nil && msg.Document.FileID != "" {
		if msg.Document.FileSize == 0 || msg.Document.FileSize <= maxTelegramFileBytes {
			atts = append(atts, Attachment{
				FileID:   msg.Document.FileID,
				FileName: format.OrDefault(msg.Document.FileName, "attachment"),
			})
		} else {
			log.Printf("skipping document %q (%d bytes > %d cap)", msg.Document.FileName, msg.Document.FileSize, maxTelegramFileBytes)
		}
	}
	return atts
}

func mergeAttachments(groups ...[]Attachment) []Attachment {
	var out []Attachment
	seen := make(map[string]bool)
	for _, g := range groups {
		for _, a := range g {
			if a.FileID == "" || seen[a.FileID] {
				continue
			}
			seen[a.FileID] = true
			out = append(out, a)
		}
	}
	return out
}

// replyContext extracts quoted message text and attachments when msg is a
// reply to a content-bearing message (ignoring empty forum-topic headers).
func replyContext(msg *telegram.Message) (string, []Attachment, bool) {
	if msg == nil || msg.ReplyToMessage == nil {
		return "", nil, false
	}
	r := msg.ReplyToMessage
	text, _ := textAndEntities(r)
	text = strings.TrimSpace(text)
	atts := attachmentsOf(r)
	if text == "" && len(atts) == 0 {
		return "", nil, false
	}
	var formatted string
	if text != "" {
		formatted = "Quoted message from " + authorOf(r) + ":\n" + text
	}
	return formatted, atts, true
}

// textAndEntities resolves where a message carries its text: photos and
// other media put it in the caption, plain messages in text. The entity
// offsets always match the returned string.
func textAndEntities(msg *telegram.Message) (string, []telegram.Entity) {
	if msg.Text != "" {
		return msg.Text, msg.Entities
	}
	return msg.Caption, msg.CaptionEntities
}

// mentionWithText reports whether msg mentions this bot anywhere and
// carries other text — "fix the login bug @bot" triggers the same as
// "@bot fix the login bug". Every mention entity of ours is cut out; the
// remaining text is the task text. Returns false for messages that are
// nothing but the mention (menu's job).
func (b *Bot) mentionWithText(msg *telegram.Message) (string, bool) {
	text, entities := textAndEntities(msg)
	if len(entities) == 0 {
		return "", false
	}
	type span struct{ start, end int }
	var spans []span
	for _, e := range entities {
		start, end, ok := telegram.EntitySpan(text, e)
		if !ok {
			continue
		}
		ours := (e.Type == "mention" && b.username != "" && strings.EqualFold(text[start:end], "@"+b.username)) ||
			(e.Type == "text_mention" && e.User != nil && e.User.ID == b.botUserID)
		if ours {
			spans = append(spans, span{start, end})
		}
	}
	if len(spans) == 0 {
		return "", false
	}
	sort.Slice(spans, func(i, j int) bool { return spans[i].start < spans[j].start })
	var out strings.Builder
	pos := 0
	for _, sp := range spans {
		if sp.start > pos {
			out.WriteString(text[pos:sp.start])
			out.WriteByte(' ')
		}
		if sp.end > pos {
			pos = sp.end
		}
	}
	if pos < len(text) {
		out.WriteString(text[pos:])
	}
	rest := strings.Join(strings.Fields(out.String()), " ") // collapse gaps the cuts left
	if rest == "" {
		return "", false // bare mention — menu's job
	}
	return rest, true
}

// mentioned reports whether msg is a bare mention of this bot: a mention
// entity covering the whole text (surrounding whitespace tolerated), as
// either @username or a text_mention of our user id. Mid-sentence mentions
// deliberately do not trigger the menu — those are just conversation.
func (b *Bot) mentioned(msg *telegram.Message) bool {
	text, entities := textAndEntities(msg)
	if len(entities) == 0 {
		return false
	}
	trimmed := strings.TrimSpace(text)
	for _, e := range entities {
		ent := telegram.EntityText(text, e)
		if ent == "" {
			continue
		}
		if e.Type == "mention" && b.username != "" && strings.EqualFold(ent, "@"+b.username) {
			return strings.TrimSpace(ent) == trimmed
		}
		if e.Type == "text_mention" && e.User != nil && e.User.ID == b.botUserID {
			return strings.TrimSpace(ent) == trimmed
		}
	}
	return false
}

// FlushChat runs one batch through the classifier and posts a confirmation
// message for every task found.
func (b *Bot) FlushChat(chatID int64) {
	batch, context, title, ok := b.cs.beginFlush(chatID, b.cfg.Telegram.ContextMsgs)
	if !ok {
		return
	}
	tasks, err := b.clf.Classify(title, context, batch)
	if err != nil {
		attempt := b.cs.noteFailure(chatID)
		log.Printf("classification failed for chat %d (attempt %d): %v", chatID, attempt, err)
		if attempt >= 3 {
			b.cs.resetFailures(chatID)
			b.cs.endFlush(chatID, len(batch)) // give up on this batch
			_ = b.tg.SendMessage(chatID, 0, "⚠️ I couldn't analyze the last batch of messages and skipped them.", nil)
		} else {
			b.cs.endFlush(chatID, 0) // keep buffered; retried on the next tick
		}
		return
	}
	b.cs.resetFailures(chatID)
	b.cs.endFlush(chatID, len(batch))

	byID := make(map[int64]telegram.Msg, len(batch))
	for _, m := range batch {
		byID[m.ID] = m
	}
	for _, task := range tasks {
		var sources []SourceMsg
		for _, id := range task.MessageIDs {
			if m, ok := byID[id]; ok {
				sources = append(sources, SourceMsg{ID: m.ID, Author: m.Author, Text: m.Text})
			}
		}
		pt := b.tasks.NewTask(chatID, title, task, sources)
		if err := b.tg.SendMessage(chatID, 0, confirmation(pt), keyboard(pt.ID, b.cfg.Jira.ProjectKey)); err != nil {
			log.Printf("post confirmation for chat %d: %v", chatID, err)
		}
	}
	if len(tasks) > 0 {
		b.persistQuietly()
	}
}

// DueChats returns chats whose debounce window has elapsed.
func (b *Bot) DueChats() []int64 {
	return b.cs.dueChats(b.debounce())
}

func (b *Bot) debounce() time.Duration {
	return time.Duration(b.cfg.Telegram.Debounce * float64(time.Second))
}

// HandleCallback processes a Create/Discard button press, a review-flow
// ("wiz:") button, an assignee status ("st:") button, or a private task
// list ("mt:") button.
func (b *Bot) HandleCallback(q *telegram.CallbackQuery) {
	if strings.HasPrefix(q.Data, "wiz:") {
		b.handleWizardCallback(q)
		return
	}
	if strings.HasPrefix(q.Data, "st:") {
		b.handleStatusCallback(q)
		return
	}
	if strings.HasPrefix(q.Data, "psub:") {
		b.handleSubtaskConfirmCallback(q)
		return
	}
	if strings.HasPrefix(q.Data, "mt:") {
		b.handleMyTasksCallback(q)
		return
	}
	action, idStr, found := strings.Cut(q.Data, ":")
	id, err := strconv.ParseInt(idStr, 10, 64)
	if !found || err != nil || (action != "create" && action != "discard") {
		_ = b.tg.AnswerCallback(q.ID, "", false)
		return
	}
	task := b.tasks.Get(id)
	if task == nil || task.Status != "pending" {
		_ = b.tg.AnswerCallback(q.ID, "Already handled.", false)
		return
	}

	if action == "discard" {
		b.tasks.SetStatus(id, "discarded", "")
		b.persistQuietly()
		if q.Message != nil {
			_ = b.tg.EditMessageText(q.Message.Chat.ID, q.Message.MessageID,
				"🗑️ Discarded: <b>"+html.EscapeString(task.Title)+"</b>", nil)
		}
		_ = b.tg.AnswerCallback(q.ID, "Discarded.", false)
		return
	}

	key, url, err := b.jira.CreateIssue(task.Title, jiraDescription(task), task.Kind, task.Assignee, task.Priority)
	if err != nil {
		log.Printf("jira create failed: %v", err)
		_ = b.tg.AnswerCallback(q.ID, "Jira error: "+err.Error(), true)
		return // stays pending — the button can be pressed again
	}
	task.JiraKey = key
	b.tasks.SetStatus(id, "created", key)
	b.persistQuietly()
	if q.Message != nil {
		_ = b.tg.EditMessageText(q.Message.Chat.ID, q.Message.MessageID,
			"✅ Created <a href='"+html.EscapeString(url)+"'>"+html.EscapeString(key)+"</a>: <b>"+
				html.EscapeString(task.Title)+"</b>", nil)
	}
	_ = b.tg.AnswerCallback(q.ID, "Created "+key, false)
	b.notifyAssignee(task, url) // fire-and-forget; the create already succeeded

	// Attach any photos or documents that came with the review. Best-effort:
	// the issue exists now, and a failed download/upload just leaves it
	// without that file (the user still has it in the chat).
	for _, att := range task.Attachments {
		if att.FileID == "" {
			continue
		}
		data, err := b.tg.DownloadFile(att.FileID)
		if err != nil {
			log.Printf("download attachment %q for %s failed: %v", att.FileName, key, err)
			continue
		}
		if err := b.jira.AttachFile(key, format.OrDefault(att.FileName, "attachment"), data); err != nil {
			log.Printf("attach %q to %s failed: %v", att.FileName, key, err)
		}
	}
}

// notifyAssignee sends the assignee an informational DM — title and link
// only; status changes happen through /tasks. Delivery requires a
// telegram_id in the roster; there is deliberately no group fallback.
// Unassigned tasks notify nobody.
func (b *Bot) notifyAssignee(t *PendingTask, url string) {
	if t.Assignee == "" {
		return
	}
	entry := b.assigneeByName(t.Assignee)
	if entry == nil || entry.TelegramID == 0 {
		log.Printf("assignee %q has no telegram_id, skipping DM for %s", t.Assignee, t.JiraKey)
		return
	}
	if err := b.tg.SendMessage(entry.TelegramID, 0, statusCard(t, url), nil); err != nil {
		log.Printf("dm to %s failed: %v", entry.Name, err)
	}
}

// assigneeByName finds the roster entry for a Jira username.
func (b *Bot) assigneeByName(name string) *configs.Assignee {
	for i := range b.cfg.Jira.Assignees {
		if b.cfg.Jira.Assignees[i].Name == name {
			return &b.cfg.Jira.Assignees[i]
		}
	}
	return nil
}

// assigneeByTelegramID finds the roster entry whose telegram_id matches —
// the private-chat identity of a rostered user.
func (b *Bot) assigneeByTelegramID(uid int64) *configs.Assignee {
	for i := range b.cfg.Jira.Assignees {
		if b.cfg.Jira.Assignees[i].TelegramID == uid {
			return &b.cfg.Jira.Assignees[i]
		}
	}
	return nil
}

const notRegisteredMsg = "⚠️ Your Telegram ID isn't registered — contact an admin."

// sendMyTasks renders one page of the user's unresolved issues. msgID != 0
// means we're editing an existing list message (paging); 0 sends a fresh
// one.
func (b *Bot) sendMyTasks(userID int64, page int, chatID, msgID int64) {
	entry := b.assigneeByTelegramID(userID)
	if entry == nil {
		_ = b.tg.SendMessage(chatIDOf(chatID, userID), 0, notRegisteredMsg, nil)
		return
	}
	if page < 0 {
		page = 0
	}
	issues, total, err := b.jira.SearchAssigneeIssues(entry.Name, b.cfg.Jira.ProjectKey, page*10, 10)
	if err != nil {
		log.Printf("search issues for %s: %v", entry.Name, err)
		_ = b.tg.SendMessage(chatIDOf(chatID, userID), 0, "⚠️ Failed to fetch tasks from Jira.", nil)
		return
	}
	if total == 0 {
		text := "🎉 You have no open tasks."
		kb := &telegram.InlineKeyboard{InlineKeyboard: [][]telegram.InlineButton{newTaskButton()}}
		if msgID != 0 {
			_ = b.tg.EditMessageText(chatID, msgID, text, kb)
		} else {
			_ = b.tg.SendMessage(userID, 0, text, kb)
		}
		return
	}
	text := myTasksText(issues, page, total, b.jira.BrowseURL)
	kb := myTasksKeyboard(issues, page, total)
	if msgID != 0 {
		_ = b.tg.EditMessageText(chatID, msgID, text, kb)
	} else {
		_ = b.tg.SendMessage(userID, 0, text, kb)
	}
}

// sendTaskDetail shows one issue with its status buttons; edits the list
// message in place so the user can page back via /tasks later.
func (b *Bot) sendTaskDetail(userID int64, key string, chatID, msgID int64) {
	iss, err := b.jira.Issue(key)
	if err != nil {
		log.Printf("fetch issue %s: %v", key, err)
		if msgID != 0 {
			_ = b.tg.EditMessageText(chatID, msgID, "⚠️ Failed to fetch the task from Jira.", nil)
		} else {
			_ = b.tg.SendMessage(userID, 0, "⚠️ Failed to fetch the task from Jira.", nil)
		}
		return
	}
	transitions, _ := b.jira.Transitions(key)
	text := taskDetailText(iss, b.jira.BrowseURL)
	kb := taskActionKeyboard(key, transitions)
	if msgID != 0 {
		_ = b.tg.EditMessageText(chatID, msgID, text, kb)
	} else {
		_ = b.tg.SendMessage(userID, 0, text, kb)
	}
}

// sendStatusView re-renders the detail card as the status-transition view.
// Falls back to the action menu when no transition is available (closed
// issue) — an empty status keyboard would be a dead end.
func (b *Bot) sendStatusView(userID int64, key string, chatID, msgID int64) {
	iss, err := b.jira.Issue(key)
	if err != nil {
		log.Printf("fetch issue %s: %v", key, err)
		if msgID != 0 {
			_ = b.tg.EditMessageText(chatID, msgID, "⚠️ Failed to fetch the task from Jira.", nil)
		} else {
			_ = b.tg.SendMessage(userID, 0, "⚠️ Failed to fetch the task from Jira.", nil)
		}
		return
	}
	transitions, _ := b.jira.Transitions(key)
	buttons := statusButtonsFor(transitions)
	if allButtonsEmpty(buttons) {
		b.sendTaskDetail(userID, key, chatID, msgID)
		return
	}
	text := taskDetailText(iss, b.jira.BrowseURL) + "\n\nChoose a new status:"
	if msgID != 0 {
		_ = b.tg.EditMessageText(chatID, msgID, text, statusKeyboard(key, buttons))
	} else {
		_ = b.tg.SendMessage(userID, 0, text, statusKeyboard(key, buttons))
	}
}

// handleMyTasksCallback routes the private task list: paging (mt:list) and
// issue selection (mt:sel).
func (b *Bot) handleMyTasksCallback(q *telegram.CallbackQuery) {
	if b.assigneeByTelegramID(q.From.ID) == nil {
		_ = b.tg.AnswerCallback(q.ID, notRegisteredMsg, true)
		return
	}
	var chatID, msgID int64
	if q.Message != nil {
		chatID = q.Message.Chat.ID
		msgID = q.Message.MessageID
	}
	_, rest, _ := strings.Cut(q.Data, "mt:")
	if rest == "new" { // the only mt: callback without an argument
		_ = b.tg.AnswerCallback(q.ID, "", false)
		b.beginPrivateTask(q.From.ID, q.From.ID)
		return
	}
	action, arg, ok := strings.Cut(rest, ":")
	if !ok || arg == "" {
		_ = b.tg.AnswerCallback(q.ID, "", false)
		return
	}
	// The action-menu buttons carry one extra segment (mt:act:<action>:<key>).
	if action == "act" {
		if action, arg, ok = strings.Cut(arg, ":"); !ok || arg == "" {
			_ = b.tg.AnswerCallback(q.ID, "", false)
			return
		}
	}
	switch action {
	case "list":
		page, err := strconv.Atoi(arg)
		if err != nil || page < 0 {
			_ = b.tg.AnswerCallback(q.ID, "", false)
			return
		}
		_ = b.tg.AnswerCallback(q.ID, "", false)
		b.sendMyTasks(q.From.ID, page, chatID, msgID)
	case "sel":
		_ = b.tg.AnswerCallback(q.ID, "", false)
		b.sendTaskDetail(q.From.ID, arg, chatID, msgID)
	case "sub":
		_ = b.tg.AnswerCallback(q.ID, "", false)
		b.beginPrivatePrompt(q.From.ID, stepSubtaskTitle, arg)
	case "comment":
		_ = b.tg.AnswerCallback(q.ID, "", false)
		b.beginPrivatePrompt(q.From.ID, stepCommentBody, arg)
	case "status":
		_ = b.tg.AnswerCallback(q.ID, "", false)
		b.sendStatusView(q.From.ID, arg, chatID, msgID)
	default:
		_ = b.tg.AnswerCallback(q.ID, "", false)
	}
}

// chatIDOf picks the right target: an existing message's chat when paging,
// else the user's private chat.
func chatIDOf(chatID, userID int64) int64 {
	if chatID != 0 {
		return chatID
	}
	return userID
}

// handleStatusCallback applies a status button press to the Jira issue.
// The card carries only the issue key and transition id, so it keeps
// working across bot restarts.
func (b *Bot) handleStatusCallback(q *telegram.CallbackQuery) {
	if b.assigneeByTelegramID(q.From.ID) == nil {
		_ = b.tg.AnswerCallback(q.ID, notRegisteredMsg, true)
		return
	}
	_, rest, ok := strings.Cut(q.Data, "st:")
	if !ok {
		_ = b.tg.AnswerCallback(q.ID, "", false)
		return
	}
	key, tid, ok := strings.Cut(rest, ":")
	if !ok || key == "" || tid == "" {
		_ = b.tg.AnswerCallback(q.ID, "", false)
		return
	}
	if err := b.jira.TransitionIssue(key, tid); err != nil {
		log.Printf("transition %s on %s failed: %v", tid, key, err)
		_ = b.tg.AnswerCallback(q.ID, "Jira error: "+err.Error(), true)
		return // buttons stay live — the press can be retried
	}
	if q.Message != nil {
		// Land back on the action menu with the new status in the card
		// header — further actions stay one tap away.
		text := "✅ " + htmlEscape(key) + " — status updated"
		kb := (*telegram.InlineKeyboard)(nil)
		if iss, err := b.jira.Issue(key); err == nil {
			transitions, _ := b.jira.Transitions(key)
			text = taskDetailText(iss, b.jira.BrowseURL)
			kb = taskActionKeyboard(key, transitions)
		}
		_ = b.tg.EditMessageText(q.Message.Chat.ID, q.Message.MessageID, text, kb)
	}
	_ = b.tg.AnswerCallback(q.ID, "Updated "+key, false)
}

// allButtonsEmpty reports whether every button would be dropped (no
// transition matched), i.e. there is no keyboard to attach.
func allButtonsEmpty(buttons []statusButton) bool {
	for _, btn := range buttons {
		if btn.TransitionID != "" {
			return false
		}
	}
	return true
}

// statusButtonsFor maps an issue's available transitions to our status
// buttons (matched case-insensitively by workflow name; transitions we
// don't render are ignored).
func statusButtonsFor(transitions []jira.Transition) []statusButton {
	byName := func(want string) string {
		for _, tr := range transitions {
			if strings.EqualFold(tr.Name, want) {
				return tr.ID
			}
		}
		return ""
	}
	return []statusButton{
		{Label: "🚀 In Progress", TransitionID: byName("In Progress")},
		{Label: "🧪 QA", TransitionID: byName("QA")},
		{Label: "✅ Done", TransitionID: byName("Done")},
	}
}

func authorOf(m *telegram.Message) string {
	if m.From == nil {
		if m.SenderChat.Title != "" {
			return m.SenderChat.Title // anonymous group admin
		}
		return "anonymous"
	}
	return authorOfUser(m.From)
}

// authorOfUser renders a Telegram user as a display name — shared by the
// message path and the wizard (whose author is known from a button press).
func authorOfUser(u *telegram.User) string {
	if u.UserName != "" {
		return "@" + u.UserName
	}
	if name := strings.TrimSpace(u.FirstName + " " + u.LastName); name != "" {
		return name
	}
	return fmt.Sprintf("user%d", u.ID)
}
