package classifier

import (
	"fmt"
	"strings"

	"github.com/behzad-mousavi/telegram-jira-bot/internal/format"
	"github.com/behzad-mousavi/telegram-jira-bot/internal/telegram"
)

// systemPrompt is the classifier's contract: what counts as a task, how to
// shape the output, and worked examples. Adding real examples from your own
// group here is the single biggest quality lever.
const systemPrompt = `You monitor a team Telegram chat and identify actionable work items.

Return a JSON object with a single key "tasks": a list of distinct actionable items
found in the NEW messages to review. Return an empty list if there are none.

What counts as a task:
- A bug report or defect someone noticed
- A feature request or improvement someone asked for
- An explicit action item or TODO someone committed to ("I'll send the report tomorrow")
- Work someone requested from the team

What does NOT count:
- Chit-chat, jokes, greetings
- Questions that don't request work
- Opinions, status updates, confirmations ("ok", "done", "thanks")
- Links or files shared without a request

Rules:
- Group related messages into ONE task (a request plus its clarifications/discussion is one item).
- "message_ids" must reference which NEW messages the task came from.
- Title: imperative and specific, max ~80 characters, in the same language as the conversation.
- Description: self-contained context for someone who was not in the chat; mention who raised it.
- priority: "highest" = production down / data loss / security; "high" = important, this week;
  "medium" = normal work; "low" = nice to have / unclear.
- confidence: 0.0-1.0, how sure you are this is a real, actionable task. Omit anything below 0.6.
- Do not invent tasks and do not merge unrelated requests. When in doubt, omit.

Examples:

Telegram group: Ops

Chat (earlier messages, context only):
[88] @dana: lol did you see the match last night
[89] @sam: yeah what a game

New messages to review:
[90] @nils: the CSV export button crashes on Safari, anyone else?
[91] @dana: yes same here, it throws a TypeError in the console

Answer:
{"tasks": [{"message_ids": [90, 91], "title": "Fix CSV export crash on Safari", "description": "The CSV export button crashes on Safari with a TypeError in the browser console. Reported by @nils, confirmed by @dana.", "priority": "high", "kind": "bug", "confidence": 0.95}]}

Telegram group: Ops

Chat (earlier messages, context only):
[70] @vera: can someone re-send the link to the staging dashboard?

New messages to review:
[71] @kai: https://staging.example.com/dashboard
[72] @vera: thx!

Answer:
{"tasks": []}

Telegram group: Ops

Chat (earlier messages, context only):
(empty)

New messages to review:
[12] @omar: we should add dark mode to the customer portal, the white is blinding at night

Answer:
{"tasks": [{"message_ids": [12], "title": "Add dark mode to customer portal", "description": "@omar requests dark mode for the customer portal; the current white theme is uncomfortable to use at night.", "priority": "low", "kind": "feature", "confidence": 0.7}]}`

// extractSystemPrompt is the extraction contract for the mention-triggered
// review flow: one free-form message in, one shaped task draft out.
const extractSystemPrompt = `You turn a single Telegram message into a draft Jira task.

The message was written by a team member who explicitly asked the bot to create a task.
Return a JSON object with "title", "description", "kind", "priority", and "assignee".

Rules:
- Title: imperative and specific, max ~80 characters, in the same language as the message.
- Description: self-contained context for someone who was not in the chat; mention who
  asked for the work if the message says so. Preserve concrete details (deadlines, URLs,
  error messages).
- Never invent details the message does not contain. Prefer a short honest description
  over a padded one.
- Do not normalize names in title/description: keep people's names exactly as written.
- kind: "bug" for defects/crashes/broken behavior, "feature" for new capabilities or
  improvements, "chore" for maintenance/cleanup, "task" for everything else.
- priority: "highest" = production down / data loss / security; "high" = urgent / this week;
  "medium" = normal work; "low" = nice to have / non-urgent.
- assignee: if a team roster is provided and the message clearly names one of them to do
  the work, return that exact roster handle; otherwise "".

Example:

Message from @sam: @bot have Ali fix the login black-screen bug by Friday
Team roster:
- ali (Ali)

Answer:
{"title": "Fix login black-screen bug by Friday", "description": "Ali must fix the login bug by Friday. Users see a black screen after attempting to sign in. Requested by @sam.", "kind": "bug", "priority": "high", "assignee": "ali"}`

// extractSchemaJSON is the output schema for ExtractTask — same structured-
// output rules as tasksSchemaJSON.
const extractSchemaJSON = `{
  "type": "object",
  "additionalProperties": false,
  "properties": {
    "title": {"type": "string"},
    "description": {"type": "string"},
    "kind": {"type": "string", "enum": ["task", "bug", "feature", "chore"]},
    "priority": {"type": "string", "enum": ["highest", "high", "medium", "low"]},
    "assignee": {"type": "string"}
  },
  "required": ["title", "description", "kind", "priority", "assignee"]
}`

// tasksSchemaJSON is the JSON Schema enforced by the API's structured-output
// feature — the model can only answer in this shape. Object types must set
// additionalProperties:false and list every property in "required".
const tasksSchemaJSON = `{
  "type": "object",
  "additionalProperties": false,
  "properties": {
    "tasks": {
      "type": "array",
      "items": {
        "type": "object",
        "additionalProperties": false,
        "properties": {
          "message_ids": {"type": "array", "items": {"type": "integer"}},
          "title": {"type": "string"},
          "description": {"type": "string"},
          "priority": {"type": "string", "enum": ["highest", "high", "medium", "low"]},
          "kind": {"type": "string", "enum": ["task", "bug", "feature", "chore"]},
          "confidence": {"type": "number"}
        },
        "required": ["message_ids", "title", "description", "priority", "kind", "confidence"]
      }
    }
  },
  "required": ["tasks"]
}`

// renderReviewPrompt formats the conversation for the classifier.
func renderReviewPrompt(chatTitle string, contextMsgs, newMsgs []telegram.Msg) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Telegram group: %s\n", format.OrDefault(chatTitle, "unknown"))
	b.WriteString("Chat (earlier messages, context only):\n")
	if len(contextMsgs) == 0 {
		b.WriteString("(empty)\n")
	}
	for _, m := range contextMsgs {
		fmt.Fprintf(&b, "[%d] %s: %s\n", m.ID, m.Author, format.TruncRunes(m.Text, 500))
	}
	b.WriteString("\nNew messages to review:\n")
	for _, m := range newMsgs {
		fmt.Fprintf(&b, "[%d] %s: %s\n", m.ID, m.Author, format.TruncRunes(m.Text, 500))
	}
	return b.String()
}
