package chat

import (
	"fmt"
	"html"
	"strconv"
	"strings"

	"github.com/behzad-mousavi/telegram-jira-bot/configs"
	"github.com/behzad-mousavi/telegram-jira-bot/internal/format"
	"github.com/behzad-mousavi/telegram-jira-bot/internal/jira"
	"github.com/behzad-mousavi/telegram-jira-bot/internal/telegram"
)

// confirmation builds the "Task detected" message shown in the chat
// (Telegram HTML — everything user-supplied is escaped).
func confirmation(t *PendingTask) string {
	who := "unknown"
	if len(t.Sources) > 0 {
		who = t.Sources[0].Author
	}
	assignee := "—"
	if t.Assignee != "" {
		assignee = t.Assignee
	}
	kind := format.OrDefault(t.Kind, "task")
	extra := ""
	if len(t.Attachments) == 1 {
		extra = "\n📎 " + html.EscapeString(t.Attachments[0].FileName)
	} else if len(t.Attachments) > 1 {
		extra = fmt.Sprintf("\n📎 %d attachments", len(t.Attachments))
	}
	return "🆕 <b>Task detected</b>\n\n" +
		"<b>" + html.EscapeString(t.Title) + "</b>\n" +
		html.EscapeString(format.TruncRunes(t.Description, 600)) + "\n\n" +
		"🏷️ " + html.EscapeString(kind) + " · 👤 " + html.EscapeString(assignee) + extra + "\n" +
		"by " + html.EscapeString(who) +
		" · priority " + html.EscapeString(t.Priority) +
		" · confidence " + strconv.Itoa(int(t.Confidence*100)) + "%"
}

// keyboard builds the [Create] [Discard] buttons. The callback data
// carries the pending-task id — kept short because Telegram caps it at 64 bytes.
func keyboard(taskID int64, projectKey string) *telegram.InlineKeyboard {
	return &telegram.InlineKeyboard{InlineKeyboard: [][]telegram.InlineButton{{
		{Text: "✅ Create in " + projectKey, CallbackData: fmt.Sprintf("create:%d", taskID)},
		{Text: "❌ Discard", CallbackData: fmt.Sprintf("discard:%d", taskID)},
	}}}
}

// menuKeyboard builds the operation list shown when the bot is mentioned.
// callback data "wiz:new_task" is routed by HandleCallback's wizard branch.
func menuKeyboard() *telegram.InlineKeyboard {
	return &telegram.InlineKeyboard{InlineKeyboard: [][]telegram.InlineButton{{
		{Text: "➕ New task", CallbackData: "wiz:new_task"},
	}}}
}

// startKeyboard gives the one-time private-chat /start welcome its entry
// points: create a task or open the inbox.
func startKeyboard() *telegram.InlineKeyboard {
	return &telegram.InlineKeyboard{InlineKeyboard: [][]telegram.InlineButton{
		{{Text: "➕ New task", CallbackData: "mt:new"}},
		{{Text: "📋 My tasks", CallbackData: "mt:list:0"}},
	}}
}

// myTasksText renders one page of the user's unresolved issues.
func myTasksText(issues []jira.Issue, page, total int, browseURL func(key string) string) string {
	var b strings.Builder
	from := page*10 + 1
	to := page*10 + len(issues)
	fmt.Fprintf(&b, "📋 Your tasks (%d–%d of %d):\n\n", from, to, total)
	for _, iss := range issues {
		fmt.Fprintf(&b, "<a href='%s'>%s</a> · %s\n",
			html.EscapeString(browseURL(iss.Key)), html.EscapeString(iss.Key),
			html.EscapeString(format.TruncRunes(iss.Title, 60)))
	}
	return b.String()
}

// newTaskButton is the private-inbox "create a task" row, shared by the
// list view and the empty-list message.
func newTaskButton() []telegram.InlineButton {
	return []telegram.InlineButton{{Text: "➕ New task", CallbackData: "mt:new"}}
}

// myTasksKeyboard builds the create-task row, one select button per issue,
// and the paging rows.
func myTasksKeyboard(issues []jira.Issue, page, total int) *telegram.InlineKeyboard {
	rows := make([][]telegram.InlineButton, 0, len(issues)+3)
	rows = append(rows, newTaskButton())
	for _, iss := range issues {
		rows = append(rows, []telegram.InlineButton{{
			Text:         iss.Key + " · " + format.TruncRunes(iss.Title, 24),
			CallbackData: "mt:sel:" + iss.Key,
		}})
	}
	var nav []telegram.InlineButton
	if page > 0 {
		nav = append(nav, telegram.InlineButton{
			Text:         "⬆️ Previous",
			CallbackData: fmt.Sprintf("mt:list:%d", page-1),
		})
	}
	if (page+1)*10 < total {
		nav = append(nav, telegram.InlineButton{
			Text:         "More ⬇️",
			CallbackData: fmt.Sprintf("mt:list:%d", page+1),
		})
	}
	if len(nav) > 0 {
		rows = append(rows, nav)
	}
	return &telegram.InlineKeyboard{InlineKeyboard: rows}
}

// taskDetailText renders the selected-issue view above the status buttons.
func taskDetailText(iss jira.Issue, browseURL func(key string) string) string {
	return "📋 <a href='" + html.EscapeString(browseURL(iss.Key)) + "'>" +
		html.EscapeString(iss.Key) + "</a>: <b>" + html.EscapeString(iss.Title) + "</b>\n" +
		"Status: <b>" + html.EscapeString(iss.Status) + "</b>"
}

// yesNoKeyboard is the "create a task from this?" question.
func yesNoKeyboard() *telegram.InlineKeyboard {
	return &telegram.InlineKeyboard{InlineKeyboard: [][]telegram.InlineButton{{
		{Text: "✅ Yes", CallbackData: "wiz:yes"},
		{Text: "❌ No", CallbackData: "wiz:no"},
	}}}
}

// subtaskConfirmKeyboard is the private-inbox "create this sub-task?"
// question — the buttons mirror the Create/Discard card's semantics.
func subtaskConfirmKeyboard() *telegram.InlineKeyboard {
	return &telegram.InlineKeyboard{InlineKeyboard: [][]telegram.InlineButton{{
		{Text: "✅ Create sub-task", CallbackData: "psub:yes"},
		{Text: "❌ Discard", CallbackData: "psub:no"},
	}}}
}

// confirmEditKeyboard offers the recommended value ("ok") or typing a
// replacement ("edit"). prefix is "t" for title, "d" for description.
func confirmEditKeyboard(prefix string) *telegram.InlineKeyboard {
	return &telegram.InlineKeyboard{InlineKeyboard: [][]telegram.InlineButton{{
		{Text: "✅ Confirm", CallbackData: "wiz:" + prefix + "ok"},
		{Text: "✏️ Edit", CallbackData: "wiz:" + prefix + "edit"},
	}}}
}

// kindKeyboard lets the user pick the issue kind, marking the AI suggestion.
func kindKeyboard(recommended string) *telegram.InlineKeyboard {
	mark := func(kind, label string) string {
		if strings.EqualFold(kind, recommended) {
			return "⭐ " + label
		}
		return label
	}
	return &telegram.InlineKeyboard{InlineKeyboard: [][]telegram.InlineButton{
		{{Text: mark("task", "📋 Task"), CallbackData: "wiz:kind:task"},
			{Text: mark("bug", "🐛 Bug"), CallbackData: "wiz:kind:bug"}},
		{{Text: mark("feature", "✨ Feature"), CallbackData: "wiz:kind:feature"},
			{Text: mark("chore", "🔧 Chore"), CallbackData: "wiz:kind:chore"}},
	}}
}

// assigneeKeyboard lists the configured roster in config order (one button
// per row so long names stay readable) plus the unassigned option, marking
// the AI-suggested assignee if present.
func assigneeKeyboard(roster []configs.Assignee, recommended string) *telegram.InlineKeyboard {
	rows := make([][]telegram.InlineButton, 0, len(roster)+1)
	for i, a := range roster {
		prefix := "👤 "
		if recommended != "" && strings.EqualFold(a.Name, recommended) {
			prefix = "⭐ 👤 "
		}
		rows = append(rows, []telegram.InlineButton{
			{Text: prefix + a.Display(), CallbackData: fmt.Sprintf("wiz:assign:%d", i)},
		})
	}
	rows = append(rows, []telegram.InlineButton{
		{Text: "➖ Unassigned", CallbackData: "wiz:assign:-1"},
	})
	return &telegram.InlineKeyboard{InlineKeyboard: rows}
}

// priorityKeyboard is the last review step before the confirmation card,
// marking the AI-suggested priority if present.
func priorityKeyboard(recommended string) *telegram.InlineKeyboard {
	mark := func(level, label string) string {
		if strings.EqualFold(level, recommended) {
			return "⭐ " + label
		}
		return label
	}
	return &telegram.InlineKeyboard{InlineKeyboard: [][]telegram.InlineButton{
		{{Text: mark("highest", "🔴 Highest"), CallbackData: "wiz:prio:highest"},
			{Text: mark("high", "🟠 High"), CallbackData: "wiz:prio:high"}},
		{{Text: mark("medium", "🟡 Medium"), CallbackData: "wiz:prio:medium"},
			{Text: mark("low", "⚪️ Low"), CallbackData: "wiz:prio:low"}},
	}}
}

// statusCard is the informational DM sent to the assignee after their task
// is created in Jira — title and link only; status changes live in /tasks.
func statusCard(t *PendingTask, url string) string {
	return "📋 New task for you:\n" +
		"<b>" + html.EscapeString(t.Title) + "</b>\n" +
		"<a href='" + html.EscapeString(url) + "'>" + html.EscapeString(t.JiraKey) + "</a>" +
		" · " + html.EscapeString(t.Priority) + "\n\n" +
		"Send /tasks to change its status."
}

// statusStatusTarget pairs a status button's label with the transition id
// behind it. IDs come from the issue's available transitions; a missing
// transition (workflow doesn't offer it from the current status) simply
// drops that button.
type statusButton struct {
	Label        string
	TransitionID string
}

// statusKeyboard builds the status-transition view: one row per available
// transition plus a back-to-detail row. Callback data
// "st:<jiraKey>:<transitionId>" stays far under Telegram's 64-byte cap.
func statusKeyboard(jiraKey string, buttons []statusButton) *telegram.InlineKeyboard {
	rows := make([][]telegram.InlineButton, 0, len(buttons)+1)
	for _, btn := range buttons {
		if btn.TransitionID == "" {
			continue
		}
		rows = append(rows, []telegram.InlineButton{{
			Text:         btn.Label,
			CallbackData: "st:" + jiraKey + ":" + btn.TransitionID,
		}})
	}
	rows = append(rows, []telegram.InlineButton{{
		Text:         "🔙 Back to task",
		CallbackData: "mt:sel:" + jiraKey,
	}})
	return &telegram.InlineKeyboard{InlineKeyboard: rows}
}

// taskActionKeyboard builds the task detail card's action menu: one row per
// action, then the back-to-list row. The status row appears only when the
// issue has at least one usable transition (a closed issue has none).
func taskActionKeyboard(jiraKey string, transitions []jira.Transition) *telegram.InlineKeyboard {
	rows := make([][]telegram.InlineButton, 0, 4)
	if buttons := statusButtonsFor(transitions); !allButtonsEmpty(buttons) {
		rows = append(rows, []telegram.InlineButton{{
			Text:         "🔄 Change status",
			CallbackData: "mt:act:status:" + jiraKey,
		}})
	}
	rows = append(rows,
		[]telegram.InlineButton{{
			Text:         "➕ Add sub-task",
			CallbackData: "mt:act:sub:" + jiraKey,
		}},
		[]telegram.InlineButton{{
			Text:         "💬 Add comment",
			CallbackData: "mt:act:comment:" + jiraKey,
		}},
		[]telegram.InlineButton{{
			Text:         "🔙 Back to task list",
			CallbackData: "mt:list:0",
		}},
	)
	return &telegram.InlineKeyboard{InlineKeyboard: rows}
}

// jiraDescription renders the issue body in Jira wiki markup.
func jiraDescription(t *PendingTask) string {
	var b strings.Builder
	b.WriteString(t.Description)
	b.WriteString("\n\n----\n")
	fmt.Fprintf(&b, "*Source:* Telegram — %s\n", t.ChatTitle)
	fmt.Fprintf(&b, "*Detected as:* %s\n", t.Kind)
	fmt.Fprintf(&b, "*Priority (from chat):* %s\n", t.Priority)
	b.WriteString("*Original messages:*\n")
	for _, m := range t.Sources {
		fmt.Fprintf(&b, "** %s: %s\n", m.Author, m.Text)
	}
	return b.String()
}
