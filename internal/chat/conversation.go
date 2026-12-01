package chat

import (
	"html"
	"log"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/behzad-mousavi/telegram-jira-bot/configs"
	"github.com/behzad-mousavi/telegram-jira-bot/internal/telegram"
)

// The task review flow: mention the bot with text (or press ➕ and type it)
// → AI drafts a title/description → the user confirms or edits each field,
// picks an assignee from the configured roster, picks a priority → the
// regular Create/Discard card. The AI is a recommender only; every value is
// user-confirmed before it reaches Jira.

const (
	menuText          = "🤖 What should I do?"
	taskTextPrompt    = "📝 Describe the task in one sentence — I'll draft a title and description from it:"
	manualTaskPrompt  = "📝 Describe the task (attach photos/files if needed) — next you'll enter the title, description, and details:"
	cancelledMsg      = "Cancelled ❌"
	expiredMsg        = "Expired ⌛"
	cancelHint        = "\n(send /cancel to abort)"
	askCreateMsg      = "Should I create a task from what you described?"
	titleRecMsg       = "📝 Suggested title:"
	titleEditMsg      = "📝 Type the new title:"
	descRecMsg        = "📝 Suggested description:"
	descEditMsg       = "📝 Type the new description:"
	kindMsg           = "🏷️ Type:"
	assigneeMsg       = "👤 Assignee:"
	priorityMsg       = "⚡ Priority:"
	subtaskPrompt     = "📝 Type the sub-task title:"
	subtaskDescPrompt = "📝 Type the sub-task description:"
	subtaskErrorMsg   = "⚠️ Error creating sub-task: "
	commentPrompt     = "💬 Type the comment:"
	commentErrorMsg   = "⚠️ Error adding comment: "
	busyMsg           = "⏳ A task is already in progress — finish it or send /cancel first."

	wizardExpiry = 5 * time.Minute
)

// isCommand matches a Telegram command in any of its group-chat forms:
// "/cancel", "/cancel@botname", with surrounding whitespace. A command
// never counts as wizard input (a title or description).
func isCommand(text, cmd string) bool {
	t := strings.TrimSpace(text)
	return t == cmd || strings.HasPrefix(t, cmd+"@")
}

// convKey identifies one review: a user can run one per chat.
type convKey struct{ chatID, userID int64 }

// wizardStep is what the flow is waiting for. Both button-driven and
// text-driven transitions have explicit states so double-taps and stale
// keyboards are rejected cleanly and idle wizards never swallow chat.
type wizardStep int

const (
	stepAwaitText      wizardStep = iota // menu/newtask path: waiting for the task text
	stepAskCreate                        // waiting on wiz:yes / wiz:no
	stepTitleConfirm                     // waiting on wiz:tok / wiz:tedit
	stepTitleEdit                        // waiting for a typed title replacement
	stepDescConfirm                      // waiting on wiz:dok / wiz:dedit
	stepDescEdit                         // waiting for a typed description replacement
	stepKind                             // waiting on wiz:kind:*
	stepAssignee                         // waiting on wiz:assign:*
	stepPriority                         // waiting on wiz:prio:*
	stepSubtaskTitle                     // private inbox: waiting for a sub-task title
	stepSubtaskDesc                      // private inbox: waiting for a sub-task description
	stepSubtaskConfirm                   // private inbox: waiting on psub:yes / psub:no
	stepCommentBody                      // private inbox: waiting for a comment body
)

func (s wizardStep) awaitsText() bool {
	return s == stepAwaitText || s == stepTitleEdit || s == stepDescEdit
}

// wizard is one in-flight review. In-memory only — restarting the bot
// drops it, by design.
type wizard struct {
	chatID        int64
	userID        int64
	threadID      int64 // forum topic the review runs in; 0 = not a topic
	chatTitle     string
	author        string // display name of the user running the review
	step          wizardStep
	srcMsgID      int64        // message that started this review; 0 for menu-started
	attachments   []Attachment // photos/documents attached to trigger or quoted messages
	subtaskParent string       // Jira key the private-inbox prompt targets (sub-task/comment)
	subtaskTitle  string       // sub-task draft title
	subtaskDesc   string       // sub-task draft description (both set once the confirm card is up)
	taskText      string       // the original free-form message
	title         string       // current (recommended or edited) title
	desc          string       // current description
	kind          string       // chosen kind ("task" | "bug" | "feature" | "chore")
	recKind       string       // AI-recommended kind
	recAssignee   string       // AI-recommended roster handle
	recPriority   string       // AI-recommended priority
	assignee      string       // chosen roster handle, "" = unassigned
	updated       time.Time
}

// conversationStore holds the active reviews, guarded by a mutex like
// chatState. Lookups treat expired reviews as absent (lazy expiry) and
// return copies so callers never mutate map entries outside the lock.
type conversationStore struct {
	mu     sync.Mutex
	active map[convKey]*wizard
}

// htmlEscape is a local alias to keep the prompt rendering line short.
func htmlEscape(s string) string { return html.EscapeString(s) }

func newConversationStore() *conversationStore {
	return &conversationStore{active: map[convKey]*wizard{}}
}

// start registers a new review for the key; false when one is already
// running there (the caller then tells the user to finish or /cancel it).
func (c *conversationStore) start(k convKey, chatTitle, author string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	for key, existing := range c.active {
		if now.Sub(existing.updated) >= wizardExpiry {
			delete(c.active, key)
		}
	}
	if w := c.active[k]; w != nil {
		return false
	}
	c.active[k] = &wizard{
		chatID:    k.chatID,
		userID:    k.userID,
		chatTitle: chatTitle,
		author:    author,
		kind:      "task",
		step:      stepAwaitText,
		updated:   now,
	}
	return true
}

// sendTo posts to the review's chat — the topic it started in, if it did.
// Kept as a method so every wizard message routes through one place.
func (b *Bot) sendTo(w *wizard, text string, kb *telegram.InlineKeyboard) {
	_ = b.tg.SendMessage(w.chatID, w.threadID, text, kb)
}

// sendForceReplyTo is sendTo's ForceReply twin (the wizard's typed-input
// prompts).
func (b *Bot) sendForceReplyTo(w *wizard, text string, fr telegram.ForceReply) {
	_ = b.tg.SendMessageForceReply(w.chatID, w.threadID, text, fr)
}

// sendToChecked is sendTo with the error surfaced — used where a send
// failure is worth logging (the confirmation card is the wizard's payoff).
func (b *Bot) sendToChecked(w *wizard, text string, kb *telegram.InlineKeyboard) error {
	return b.tg.SendMessage(w.chatID, w.threadID, text, kb)
}

// get returns a copy of the live review for the key, or nil when none is
// running or it has expired (expired entries are dropped here — lazy cleanup).
func (c *conversationStore) get(k convKey) *wizard {
	c.mu.Lock()
	defer c.mu.Unlock()
	w := c.active[k]
	if w == nil {
		return nil
	}
	if time.Since(w.updated) >= wizardExpiry {
		delete(c.active, k)
		return nil
	}
	cp := *w
	cp.attachments = append([]Attachment(nil), w.attachments...)
	return &cp
}

// save persists a modified wizard copy back into the store.
func (c *conversationStore) save(w *wizard) {
	c.mu.Lock()
	defer c.mu.Unlock()
	k := convKey{w.chatID, w.userID}
	if _, ok := c.active[k]; !ok {
		return
	}
	cp := *w
	cp.attachments = append([]Attachment(nil), w.attachments...)
	cp.updated = time.Now()
	c.active[k] = &cp
}

// remove drops a finished or cancelled review.
func (c *conversationStore) remove(k convKey) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.active, k)
}

// roster returns the configured assignee entries — the keyboard and the
// wiz:assign:<i> indexes must agree on this order. Array order from the
// YAML is already stable, so buttons appear in config order.
func (b *Bot) roster() []configs.Assignee {
	return b.cfg.Jira.Assignees
}

// startReview drafts a task from taskText and asks whether to create it.
// The LLM call is best-effort: on failure the flow continues with empty
// recommendations and the user types both fields. attachments ride along to
// the created Jira issue.
func (b *Bot) startReview(chatID, threadID, userID int64, chatTitle, author, taskText string, srcMsgID int64, attachments []Attachment) {
	k := convKey{chatID, userID}
	if !b.convs.start(k, chatTitle, author) {
		_ = b.tg.SendMessage(chatID, threadID, busyMsg, nil)
		return
	}
	w := b.convs.get(k)
	w.threadID = threadID
	w.taskText = taskText
	w.srcMsgID = srcMsgID
	w.attachments = append([]Attachment(nil), attachments...)
	w.step = stepAskCreate
	b.convs.save(w)
	rec, err := b.clf.ExtractTask(taskText, b.roster())
	if err != nil {
		log.Printf("extract task for chat %d failed, continuing without recommendation: %v", chatID, err)
	}
	w.title = rec.Title
	w.desc = rec.Description
	w.recKind = rec.Kind
	if rec.Kind != "" {
		w.kind = rec.Kind
	} else {
		w.kind = "task"
	}
	w.recAssignee = rec.Assignee
	w.recPriority = rec.Priority
	b.convs.save(w)
	b.sendTo(w, askCreateMsg, yesNoKeyboard())
}

// restartFromEdit re-runs the review when the user edits the mention
// message that started it — the edit is treated as fresh intent, so any
// in-flight drafts from the old text are dropped. Only the wizard started
// by that same message may be replaced; an unrelated or menu-started
// review is busy. Re-edits that land identical text are ignored.
func (b *Bot) restartFromEdit(chatID, threadID, userID int64, chatTitle, author, taskText string, srcMsgID int64, attachments []Attachment) {
	k := convKey{chatID, userID}
	if w := b.convs.get(k); w != nil {
		if w.srcMsgID != srcMsgID {
			_ = b.tg.SendMessage(chatID, threadID, busyMsg, nil)
			return
		}
		if w.taskText == taskText {
			return // no-op re-edit — nothing new to review
		}
		b.convs.remove(k)
	}
	b.startReview(chatID, threadID, userID, chatTitle, author, taskText, srcMsgID, attachments)
}

// beginReviewFromMenu opens the task-text prompt for the user who pressed
// the ➕ menu button. Called from HandleCallback's "wiz:new_task" branch.
func (b *Bot) beginReviewFromMenu(chatID, threadID, userID int64, chatTitle, author string) {
	b.beginReviewFromMenuWithAttachments(chatID, threadID, userID, chatTitle, author, nil)
}

func (b *Bot) initialTaskPrompt() string {
	if b.clf.Enabled() {
		return taskTextPrompt
	}
	return manualTaskPrompt
}

func (b *Bot) beginReviewFromMenuWithAttachments(chatID, threadID, userID int64, chatTitle, author string, attachments []Attachment) {
	k := convKey{chatID, userID}
	if !b.convs.start(k, chatTitle, author) {
		_ = b.tg.SendMessage(chatID, threadID, busyMsg, nil)
		return
	}
	w := b.convs.get(k)
	w.threadID = threadID
	w.attachments = append([]Attachment(nil), attachments...)
	b.convs.save(w)
	b.sendTo(w, b.initialTaskPrompt()+cancelHint, nil)
}

// beginPrivatePrompt asks for a sub-task title or comment body for
// parentKey, per step. It runs in the private inbox, where chatID ==
// userID. Any earlier private prompt for the same user is replaced — there
// is nothing to lose by retargeting it.
func (b *Bot) beginPrivatePrompt(userID int64, step wizardStep, parentKey string) {
	if b.assigneeByTelegramID(userID) == nil {
		_ = b.tg.SendMessage(userID, 0, notRegisteredMsg, nil)
		return
	}
	k := convKey{userID, userID}
	if w := b.convs.get(k); w != nil && isPrivateStep(w.step) {
		b.convs.remove(k)
	}
	if !b.convs.start(k, "", "") {
		_ = b.tg.SendMessage(userID, 0, busyMsg, nil)
		return
	}
	w := b.convs.get(k)
	w.step = step
	w.subtaskParent = parentKey
	b.convs.save(w)
	prompt, placeholder := subtaskPrompt, "Sub-task title"
	if step == stepCommentBody {
		prompt, placeholder = commentPrompt, "Comment text"
	}
	_ = b.tg.SendMessageForceReply(userID, 0, prompt+cancelHint,
		telegram.ForceReply{ForceReply: true, InputFieldPlaceholder: placeholder})
}

// beginPrivateTask starts the review wizard in the user's private chat —
// the same flow a group runs via mention, entered here through /newtask or
// the ➕ button. The wizard key is {chatID, userID}, which in a private chat
// collapses to the user — the group code paths work unchanged.
func (b *Bot) beginPrivateTask(chatID, userID int64) {
	entry := b.assigneeByTelegramID(userID)
	if entry == nil {
		_ = b.tg.SendMessage(chatID, 0, notRegisteredMsg, nil)
		return
	}
	k := convKey{chatID, userID}
	// A pending sub-task/comment prompt is replaced (nothing to lose); a
	// running task review is busy — finish it or /cancel first.
	if w := b.convs.get(k); w != nil && isPrivateStep(w.step) {
		b.convs.remove(k)
	}
	if !b.convs.start(k, "Private chat", entry.Display()) {
		_ = b.tg.SendMessage(chatID, 0, busyMsg, nil)
		return
	}
	_ = b.tg.SendMessageForceReply(chatID, 0, b.initialTaskPrompt()+cancelHint,
		telegram.ForceReply{ForceReply: true, InputFieldPlaceholder: "Describe the task"})
}

// isPrivateStep reports whether the wizard step belongs to the private
// inbox prompts (sub-task title/description/confirm, comment body).
func isPrivateStep(s wizardStep) bool {
	return s == stepSubtaskTitle || s == stepSubtaskDesc || s == stepSubtaskConfirm || s == stepCommentBody
}

// handlePromptInput offers one private message to a live sub-task or
// comment prompt. It reports whether the prompt consumed the message. On
// a Jira failure the prompt stays alive so the user can retry.
func (b *Bot) handlePromptInput(userID int64, msg *telegram.Message) bool {
	k := convKey{userID, userID}
	w := b.convs.get(k)
	if w == nil || !isPrivateStep(w.step) {
		return false
	}
	text, _ := textAndEntities(msg)
	if isCommand(text, "/cancel") {
		b.convs.remove(k)
		_ = b.tg.SendMessage(userID, 0, cancelledMsg, nil)
		return true
	}
	if w.step == stepSubtaskConfirm {
		return false
	}
	text = strings.TrimSpace(text)
	if text == "" {
		return true // empty/sticker/etc — keep waiting for real input
	}
	switch w.step {
	case stepCommentBody:
		if err := b.jira.AddComment(w.subtaskParent, commentBody(b.assigneeByTelegramID(userID), userID, text)); err != nil {
			log.Printf("comment on %s for user %d failed: %v", w.subtaskParent, userID, err)
			_ = b.tg.SendMessage(userID, 0, commentErrorMsg+htmlEscape(err.Error()), nil)
			return true
		}
		b.convs.remove(k)
		_ = b.tg.SendMessage(userID, 0, "✅ Comment added to <b>"+htmlEscape(w.subtaskParent)+"</b>.", nil)
	case stepSubtaskTitle:
		w.subtaskTitle = text
		w.step = stepSubtaskDesc
		b.convs.save(w)
		_ = b.tg.SendMessageForceReply(userID, 0, subtaskDescPrompt+cancelHint,
			telegram.ForceReply{ForceReply: true, InputFieldPlaceholder: "Sub-task description"})
	case stepSubtaskDesc:
		// Same confirm-before-create pattern as task creation: the draft
		// lives in the wizard and the buttons decide its fate.
		w.subtaskDesc = text
		w.step = stepSubtaskConfirm // waiting on the confirm buttons now
		b.convs.save(w)
		_ = b.tg.SendMessage(userID, 0,
			"Create this sub-task? (on <b>"+htmlEscape(w.subtaskParent)+"</b>)\n\n"+
				"📝 <b>"+htmlEscape(w.subtaskTitle)+"</b>\n"+
				htmlEscape(w.subtaskDesc),
			subtaskConfirmKeyboard())
	}
	return true
}

// commentBody renders the Jira comment text with the author's roster name
// so the comment is attributable in Jira itself.
func commentBody(entry *configs.Assignee, userID int64, text string) string {
	author := "telegram user " + strconv.FormatInt(userID, 10)
	if entry != nil {
		author = entry.Display()
	}
	return "*From:* " + author + "\n\n" + text
}

// handleSubtaskConfirmCallback routes the sub-task draft's Create/Discard
// buttons ("psub:"). The draft wizard is keyed by the presser, so only the
// user who typed it can confirm it.
func (b *Bot) handleSubtaskConfirmCallback(q *telegram.CallbackQuery) {
	k := convKey{q.From.ID, q.From.ID}
	w := b.convs.get(k)
	if w == nil || w.subtaskParent == "" || w.step != stepSubtaskConfirm {
		_ = b.tg.AnswerCallback(q.ID, expiredMsg, false)
		return
	}
	switch q.Data {
	case "psub:yes":
		key, url, err := b.jira.CreateSubtask(w.subtaskParent, w.subtaskTitle, w.subtaskDesc)
		if err != nil {
			log.Printf("create subtask under %s for user %d failed: %v", w.subtaskParent, q.From.ID, err)
			_ = b.tg.AnswerCallback(q.ID, "Jira error: "+err.Error(), true)
			return // stays up — the button can be pressed again
		}
		b.convs.remove(k)
		if q.Message != nil {
			_ = b.tg.EditMessageText(q.Message.Chat.ID, q.Message.MessageID,
				"✅ Created <a href='"+htmlEscape(url)+"'>"+htmlEscape(key)+"</a>: <b>"+
					htmlEscape(w.subtaskTitle)+"</b>", nil)
		}
		_ = b.tg.AnswerCallback(q.ID, "Created "+key, false)
	case "psub:no":
		b.convs.remove(k)
		if q.Message != nil {
			_ = b.tg.EditMessageText(q.Message.Chat.ID, q.Message.MessageID,
				"🗑️ Discarded: <b>"+htmlEscape(w.subtaskTitle)+"</b>", nil)
		}
		_ = b.tg.AnswerCallback(q.ID, "Discarded.", false)
	default:
		_ = b.tg.AnswerCallback(q.ID, "", false)
	}
}

// handleWizardInput offers one message to the running review for that
// (chat, user). It reports whether the review consumed the message.
func (b *Bot) handleWizardInput(chatID, userID int64, msg *telegram.Message) bool {
	k := convKey{chatID, userID}
	w := b.convs.get(k)
	if w == nil {
		return false
	}
	text, _ := textAndEntities(msg)
	if isCommand(text, "/cancel") {
		threadID := w.threadID
		b.convs.remove(k)
		_ = b.tg.SendMessage(chatID, threadID, cancelledMsg, nil)
		return true
	}
	if !w.step.awaitsText() {
		return false
	}
	text = strings.TrimSpace(text)
	if text == "" {
		return true // empty/sticker/etc — keep waiting for real input
	}

	switch w.step {
	case stepAwaitText:
		atts := mergeAttachments(w.attachments, attachmentsOf(msg))
		b.convs.remove(k) // startReview re-registers below
		b.startReview(chatID, w.threadID, userID, w.chatTitle, w.author, text, 0, atts)
	case stepTitleEdit:
		w.title = text
		b.sendDescStep(w)
	case stepDescEdit:
		w.desc = text
		w.step = stepKind
		b.convs.save(w)
		b.sendTo(w, kindMsg, kindKeyboard(w.recKind))
	}
	return true
}

// sendTitleStep shows the recommended title — or, when there is none (LLM
// failed), asks for one directly instead of offering a meaningless Confirm.
func (b *Bot) sendTitleStep(w *wizard) {
	if w.title == "" {
		w.step = stepTitleEdit
		b.convs.save(w)
		b.sendForceReplyTo(w, "📝 Type the task title:"+cancelHint,
			telegram.ForceReply{ForceReply: true, InputFieldPlaceholder: "Task title"})
		return
	}
	w.step = stepTitleConfirm
	b.convs.save(w)
	b.sendTo(w, titleRecMsg+"\n<b>"+htmlEscape(w.title)+"</b>", confirmEditKeyboard("t"))
}

// sendDescStep shows the recommended description, same fallback rule.
func (b *Bot) sendDescStep(w *wizard) {
	if w.desc == "" {
		w.step = stepDescEdit
		b.convs.save(w)
		b.sendForceReplyTo(w, descEditMsg+cancelHint,
			telegram.ForceReply{ForceReply: true, InputFieldPlaceholder: "Task description"})
		return
	}
	w.step = stepDescConfirm
	b.convs.save(w)
	b.sendTo(w, descRecMsg+"\n"+htmlEscape(w.desc), confirmEditKeyboard("d"))
}

// handleWizardCallback routes every "wiz:" callback. It answers the query
// in every path (Telegram requires it) and reports whether the data was
// recognized.
func (b *Bot) handleWizardCallback(q *telegram.CallbackQuery) bool {
	if !strings.HasPrefix(q.Data, "wiz:") {
		return false
	}
	var chatID int64
	var msgID int64
	if q.Message != nil {
		chatID = q.Message.Chat.ID
		msgID = q.Message.MessageID
	}

	// The menu button works without a running review; everything else
	// belongs to one.
	if q.Data == "wiz:new_task" {
		_ = b.tg.AnswerCallback(q.ID, "", false)
		if q.Message == nil {
			return true
		}
		_ = b.tg.EditMessageText(chatID, msgID, menuText, nil) // retire the menu
		threadID := q.Message.ThreadID                         // menu opened inside a topic stays there
		b.beginReviewFromMenu(chatID, threadID, q.From.ID, q.Message.Chat.Title, authorOfUser(&q.From))
		return true
	}

	k := convKey{chatID, q.From.ID}
	w := b.convs.get(k)
	if w == nil {
		_ = b.tg.AnswerCallback(q.ID, expiredMsg, false)
		return true
	}
	retire := func(text string) {
		if q.Message != nil {
			_ = b.tg.EditMessageText(chatID, msgID, text, nil)
		}
	}

	switch q.Data {
	case "wiz:yes":
		if w.step != stepAskCreate {
			_ = b.tg.AnswerCallback(q.ID, "Already handled.", false)
			return true
		}
		_ = b.tg.AnswerCallback(q.ID, "", false)
		retire(askCreateMsg)
		b.sendTitleStep(w)
	case "wiz:no":
		if w.step != stepAskCreate {
			_ = b.tg.AnswerCallback(q.ID, "Already handled.", false)
			return true
		}
		_ = b.tg.AnswerCallback(q.ID, "", false)
		b.convs.remove(k)
		retire(cancelledMsg)
	case "wiz:tok":
		if w.step != stepTitleConfirm {
			_ = b.tg.AnswerCallback(q.ID, "Already handled.", false)
			return true
		}
		_ = b.tg.AnswerCallback(q.ID, "", false)
		retire(titleRecMsg + "\n" + htmlEscape(w.title))
		b.sendDescStep(w)
	case "wiz:tedit":
		if w.step != stepTitleConfirm {
			_ = b.tg.AnswerCallback(q.ID, "Already handled.", false)
			return true
		}
		_ = b.tg.AnswerCallback(q.ID, "", false)
		w.step = stepTitleEdit
		b.convs.save(w)
		retire(titleRecMsg)
		// ForceReply quotes this message (with the current value) above the
		// input so the user can copy-edit instead of retyping from scratch.
		b.sendForceReplyTo(w,
			titleEditMsg+"\n\n<b>"+htmlEscape(w.title)+"</b>"+cancelHint,
			telegram.ForceReply{ForceReply: true, InputFieldPlaceholder: "New title (or edit the quoted one)"})
	case "wiz:dok":
		if w.step != stepDescConfirm {
			_ = b.tg.AnswerCallback(q.ID, "Already handled.", false)
			return true
		}
		_ = b.tg.AnswerCallback(q.ID, "", false)
		w.step = stepKind
		b.convs.save(w)
		retire(descRecMsg + "\n" + htmlEscape(w.desc))
		b.sendTo(w, kindMsg, kindKeyboard(w.recKind))
	case "wiz:dedit":
		if w.step != stepDescConfirm {
			_ = b.tg.AnswerCallback(q.ID, "Already handled.", false)
			return true
		}
		_ = b.tg.AnswerCallback(q.ID, "", false)
		w.step = stepDescEdit
		b.convs.save(w)
		retire(descRecMsg)
		b.sendForceReplyTo(w,
			descEditMsg+"\n\n"+htmlEscape(w.desc)+cancelHint,
			telegram.ForceReply{ForceReply: true, InputFieldPlaceholder: "New description (or edit the quoted one)"})
	default:
		if kind, ok := strings.CutPrefix(q.Data, "wiz:kind:"); ok {
			if w.step != stepKind {
				_ = b.tg.AnswerCallback(q.ID, "Already handled.", false)
				return true
			}
			var label string
			switch kind {
			case "task":
				label = "📋 Task"
			case "bug":
				label = "🐛 Bug"
			case "feature":
				label = "✨ Feature"
			case "chore":
				label = "🔧 Chore"
			default:
				_ = b.tg.AnswerCallback(q.ID, "", false)
				return true
			}
			_ = b.tg.AnswerCallback(q.ID, "", false)
			w.kind = kind
			w.step = stepAssignee
			b.convs.save(w)
			retire(kindMsg + " " + label)
			b.sendTo(w, assigneeMsg, assigneeKeyboard(b.roster(), w.recAssignee))
			return true
		}
		if rest, ok := strings.CutPrefix(q.Data, "wiz:assign:"); ok {
			if w.step != stepAssignee {
				_ = b.tg.AnswerCallback(q.ID, "Already handled.", false)
				return true
			}
			idx, err := strconv.Atoi(rest)
			if err != nil {
				_ = b.tg.AnswerCallback(q.ID, "", false)
				return true
			}
			if idx >= 0 {
				roster := b.roster()
				if idx >= len(roster) {
					_ = b.tg.AnswerCallback(q.ID, "", false)
					return true // stale keyboard — roster shrank mid-flow
				}
				entry := roster[idx]
				w.assignee = entry.Name
				retire(assigneeMsg + " 👤 " + htmlEscape(entry.Display()))
			} else {
				w.assignee = "" // unassigned
				retire(assigneeMsg + " ➖ Unassigned")
			}
			_ = b.tg.AnswerCallback(q.ID, "", false)
			w.step = stepPriority
			b.convs.save(w)
			b.sendTo(w, priorityMsg, priorityKeyboard(w.recPriority))
			return true
		}
		if level, ok := strings.CutPrefix(q.Data, "wiz:prio:"); ok {
			if w.step != stepPriority {
				_ = b.tg.AnswerCallback(q.ID, "Already handled.", false)
				return true
			}
			switch level {
			case "highest", "high", "medium", "low":
			default:
				_ = b.tg.AnswerCallback(q.ID, "", false)
				return true
			}
			_ = b.tg.AnswerCallback(q.ID, "", false)
			prio := strings.ToUpper(level[:1]) + level[1:]
			retire(priorityMsg + " " + prio)
			b.convs.remove(k) // before posting so a failure can't double-fire
			t := b.tasks.NewManualTask(chatID, w.chatTitle, w.title, w.desc, w.kind, w.assignee, prio, w.author, w.taskText, w.attachments)
			b.persistQuietly()
			if err := b.sendToChecked(w, confirmation(t), keyboard(t.ID, b.cfg.Jira.ProjectKey)); err != nil {
				log.Printf("post review-flow confirmation for chat %d: %v", chatID, err)
			}
			return true
		}
		_ = b.tg.AnswerCallback(q.ID, "", false)
	}
	return true
}
