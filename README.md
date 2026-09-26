# telegram-jira-bot (Go)

Two Telegram surfaces into a **self-hosted Jira (Server / Data Center)**:

- **Group chat** — mention the bot with a task description (or press its ➕
  menu button) and an AI review wizard drafts a title/description/assignee/
  priority for one-tap confirmation before the issue is filed.
- **Private inbox** — `/tasks` lists your unresolved Jira issues; selecting
  one opens an action card to change status, add a sub-task, or comment.

```
Telegram group                      Telegram private chat
  "@bot fix the login bug"             /tasks → select a task
        │                                     │
        ▼                                     ▼
  AI review wizard                     action card
  (title → desc → assignee              🔄 change status (In Progress/QA/Done)
   → priority, AI drafts,               ➕ add sub-task (title → desc → confirm)
   user confirms each)                  💬 add comment
        │                                     │
        ▼                                     ▼
  "🆕 Task detected"                    Jira issue updated
  [✅ Create] [❌ Discard]
```

The only third-party dependency is `gopkg.in/yaml.v3` (vendored) — Telegram,
the LLM endpoint, and Jira are all plain `net/http` + `encoding/json`, so
every line of the integration is visible and builds work offline.

## Layout

```
cmd/app/       entrypoint: poll loop + flusher goroutine
cmd/config/         sanitized YAML shape reference (CONFIG_PATH=./cmd/config)
cmd/config.local/   your local config, gitignored (CONFIG_PATH=./cmd/config.local)
configs/          Config type, YAML + env loading, validation
internal/
  chat/           wizard + private-inbox flows, message/callback handlers,
                  pending-task store, message rendering
  classifier/     one structured-output call to any Anthropic-compatible API
  prompts.go      system prompt + JSON schema — **tune detection quality here**
  telegram/       hand-written Bot API client (long-poll, send, edit, answer)
  jira/           issue/sub-task/comment create, search, transitions (REST v2)
  format/         pure string helpers (rune-safe truncation, orDefault)
vendor/           gopkg.in/yaml.v3
```

## Reading the code

Start here, in this order:

| File | What's inside |
|---|---|
| `cmd/app/main.go` | The whole flow: two goroutines (poll + flush) |
| `internal/chat/handlers.go` | Message/edited-message/callback routing, private inbox |
| `internal/chat/conversation.go` | The review wizard + private prompt state machine |
| `internal/chat/render.go` | All keyboards and card texts |
| `configs/init.go` | YAML + env loading, defaults, validation |
| `internal/classifier/classifier.go` | The LLM call (Anthropic or z.ai/GLM) |
| `internal/classifier/prompts.go` | System prompt + JSON schema |
| `internal/telegram/telegram.go` | Bot API client |
| `internal/jira/jira.go` | Jira REST v2 client |

### The concurrency model (all of it)

- **Poll goroutine** (`main`): long-polls `getUpdates`, handles messages,
  edited messages, and button presses.
- **Flusher goroutine**: ticks once a second and flushes any chat whose
  debounce window elapsed (legacy classification path).
- Everything shared lives in `chatState`, `taskStore`, and
  `conversationStore` (all mutex-guarded, in-memory only — no persisted
  state).

Updates are processed one at a time in the poll goroutine — so two people
clicking ✅ simultaneously can't create a duplicate issue; the second click
just sees the task already handled.

## Behavior details

### Group review wizard

- **Mention triggers** — a bare `@bot` mention opens the operation menu;
  a mention leading text starts the review wizard with the remaining text.
- **Edited messages count** — editing a mention message restarts the review
  with the corrected text. Only the review started by that same message is
  replaced; identical re-edits are ignored; an edit that removes the mention
  triggers nothing.
- **AI as recommender** — the LLM drafts title/description from the task
  text; every value is user-confirmed (or retyped) before it reaches Jira.
- **5-minute expiry** — an idle wizard is dropped lazily on the next
  interaction; `/cancel` ends one immediately.

### Private inbox

- **`/tasks`** — lists the user's unresolved issues in the project (paged).
  Requires a `telegram_id` in the roster; `/start` shows the user their
  numeric id so an admin can register them.
- **Action card** — selecting a task shows one row per action:
  change status, add sub-task, add comment, plus back-to-list.
- **Status changes** — offered transitions are matched case-insensitively
  against the Jira workflow (In Progress / QA / Done); after a transition
  the card returns to the action menu with the new status.
- **Sub-tasks** — title → description → a confirm card
  (Create/Discard) before creation; a Jira error keeps the card live for
  retry.
- **Comments** — one ForceReply prompt; the comment is prefixed with the
  author's roster name so it's attributable in Jira.
- **One prompt at a time** — a new sub-task/comment prompt replaces any
  pending one; unconfirmed drafts are lost if superseded or expired (5 min).

### Failure & retry semantics

- A failed LLM draft call continues the wizard with empty recommendations
  (the user types both fields).
- A failed Jira create/comment leaves the card/prompt active so it can be
  retried.

### Ignored

Other bots, unrecognized commands, private chatter with no pending prompt,
and edited messages that no longer mention the bot.

## Configuration

Everything — secrets included — lives in a single YAML file, `configs.yaml`,
selected by `CONFIG_PATH` (the only environment variable). In production a
host directory holding the real values is mounted read-only over
`cmd/config` (see docker-compose.example.yml). Keys:

| Key | Default | Meaning |
|---|---|---|
| `telegram.token` | — | Bot token from @BotFather |
| `telegram.proxy` | `""` | HTTP(S) proxy for Telegram traffic only |
| `telegram.allowed_chats` | `[]` | Whitelist of group ids; empty = all groups |
| `llm.api_key` | — | API key |
| `llm.base_url` | `""` | Any Anthropic-compatible endpoint, e.g. `https://api.z.ai/api/anthropic` |
| `llm.model` | `claude-opus-4-8` | Any Anthropic-compatible model id |
| `jira.access_token` | — | Personal Access Token (Jira 8.14+) — the only auth method |
| `jira.base_url` | — | e.g. `https://jira.example.com` (context path included) |
| `jira.project_key` | — | Target project |
| `jira.assignees[]` | `[]` | Roster: `name` (Jira username), `label`, `telegram_id` — drives assignee buttons, DM notifications, and private-inbox identity |

`CONFIG_PATH` selects the directory (defaults to `./cmd/config`; the file inside
must be named `configs.yaml`).

The `llm.*` keys can instead be injected via environment — `ANTHROPIC_API_KEY`,
`ANTHROPIC_BASE_URL`, `ANTHROPIC_MODEL` are consulted as fallbacks when the
YAML keys are unset (the YAML wins when both are set).

## Setup

### 1. Telegram bot

1. [@BotFather](https://t.me/BotFather) → `/newbot` → copy the token.
2. **Critical:** `/setprivacy` → your bot → **Disable** — otherwise the bot
   only receives commands, not group messages. (Making it group admin works too.)
3. Add the bot to your group.

### 2. Jira (Server / Data Center)

- **access_token** (8.14+): profile → *Personal Access Tokens* → create. The account
  needs *Create Issues* in the target project. Verify:
  `curl -H "Authorization: Bearer <TOKEN>" $JIRA_BASE_URL/rest/api/2/myself`
- Sub-tasks require a *Sub-task* issue type on the project's issue-type
  scheme (and sub-tasks enabled for the project).
- Context path (e.g. `https://host/jira`) belongs in `jira.base_url`.

### 3. LLM

Anthropic directly, or any compatible endpoint. For z.ai (GLM):

```yaml
llm:
  api_key: <z.ai key>
  base_url: https://api.z.ai/api/anthropic
  model: glm-5.2
```

### 4. Proxy (only if Telegram is blocked locally)

`telegram.proxy: http://127.0.0.1:20808` routes **Telegram traffic only** —
Jira and the LLM endpoint stay direct.

### 5. Configure & run

```sh
# create your local config from the committed shape reference
mkdir -p cmd/config.local
cp cmd/config/configs.yaml cmd/config.local/configs.yaml
# edit it: token, keys, jira project, model, roster

CONFIG_PATH=./cmd/config.local go run ./cmd/app
# or: go build -o server ./cmd/app && ./server
```

Docker — copy `docker-compose.example.yml` to `docker-compose.yml`, put your
real `configs.yaml` in a `configs/` directory next to it (gitignored), and run:

```sh
docker compose up -d
docker compose logs -f
```

### 6. Register users

Each teammate sends `/start` to the bot in private chat; the reply contains
their numeric Telegram ID. Add it as `telegram_id` under their entry in
`jira.assignees` — that single field unlocks the wizard's assignee buttons,
task-created DMs, and their private `/tasks` inbox.

## Tuning detection quality

Add real examples from your group (tasks *and* chit-chat) to `systemPrompt`
in `internal/classifier/prompts.go` — a handful of representative examples
beats any amount of prompt engineering. Other knobs:

- `llm.model` — stronger model = fewer false positives.
- Priority lands in the issue description, not the Jira Priority field (field
  setups vary). To map it: add `"priority": {"name": ...}` in `internal/jira/jira.go`.
- The kind → issue-type mapping lives in `kindToType` in
  `internal/jira/jira.go` — adjust the preference order to your project's types.

## Known limitations

- Anyone in an allowed group can run the wizard and press its buttons
  (restrict by checking `q.From.ID` if needed — `HandleCallback` in
  `internal/chat/handlers.go`). The private inbox is roster-gated.
- Nothing is persisted: a restart loses buffered-but-unclassified messages,
  tasks still awaiting a button, and any in-flight wizard or sub-task draft.
- Sub-tasks can't nest (Jira rejects a sub-task parent); the error surfaces
  on the confirm card.
- Jira descriptions and comments use wiki markup; raw `*`/`{` from chat
  could render oddly.

## Troubleshooting

| Symptom | Fix |
|---|---|
| Bot sees nothing in the group | BotFather `/setprivacy` → Disable |
| `/tasks` says the id isn't registered | Send `/start`, give the id to an admin, add `telegram_id` to the roster |
| Status buttons missing on a task | No workflow transition matched (In Progress/QA/Done, case-insensitive) from the issue's current status |
| Sub-task creation fails with a Jira error | Project needs a *Sub-task* issue type / sub-tasks enabled |
| `poll: ... Conflict: terminated by other getUpdates` | A second bot instance is running with the same token — kill it |
| `poll: ...connect timeout` | Set `telegram.proxy` |
| Jira 401/403 | access_token revoked or missing Create Issues permission |
| Jira 404 | Wrong `jira.base_url` (context path?) |
| `LLM HTTP 4xx` in logs | Check key / model name / base URL; the response body is included |
