# telegram-jira-bot (Go)

Two Telegram surfaces into a **self-hosted Jira (Server / Data Center)**:

- **Group chat** — mention the bot with a task description, reply to an
  existing message with `@bot`, or press its ➕ menu button; an interactive
  review wizard collects title, description, kind, assignee, and priority
  before filing the Jira issue. By default (`llm.provider: none`) it is
  **100% user-driven** with no LLM API key required; if an LLM is configured,
  it pre-drafts title/description and marks suggested picks with ⭐. Photos
  and documents attached to the message (or quoted reply) are uploaded to Jira.
- **Private inbox** — `/tasks` lists your unresolved Jira issues (change status,
  add a sub-task, or add a comment); `/newtask` runs the task creation wizard
  directly in DM.

```
Telegram group                          Telegram private chat
  "@bot fix the login bug"                 /tasks → select a task
  (or reply to a msg with @bot)                  │
        │                                        ▼
        ▼                                  action card
  Review wizard                            🔄 change status (In Progress/QA/Done)
  (title → desc → kind → assignee          ➕ add sub-task (title → desc → confirm)
   → priority; ⭐ marks optional AI picks) 💬 add comment
        │                                  (/newtask starts a new task in DM)
        ▼
  "🆕 Task detected"
  [✅ Create] [❌ Discard]
```

The only third-party dependency is `gopkg.in/yaml.v3` (vendored) — Telegram,
the LLM endpoint, and Jira are all plain `net/http` + `encoding/json`, so
every line of the integration is visible and builds work offline.

## Layout

```
cmd/app/          entrypoint: long-poll loop + graceful shutdown (SIGINT/SIGTERM)
cmd/config/       sanitized YAML shape reference (CONFIG_PATH=./cmd/config)
cmd/config.local/ your local config, gitignored (CONFIG_PATH=./cmd/config.local)
configs/          Config type, YAML + env loading, defaults, validation
internal/
  chat/           wizard + private-inbox flows, message/callback handlers,
                  pending-task store, atomic JSON state persistence, rendering
  classifier/     structured-output calls to Anthropic-compatible, OpenAI-compatible, or disabled ("none")
    prompts.go    system prompts + JSON schemas — **tune quality here**
  telegram/       hand-written Bot API client (long-poll, send, edit, answer, files)
  jira/           issue/sub-task/comment/attachment create, search, transitions (REST v2)
  format/         pure string helpers (rune-safe truncation, orDefault)
vendor/           gopkg.in/yaml.v3
```

## Reading the code

Start here, in this order:

| File | What's inside |
|---|---|
| `cmd/app/main.go` | Poll loop, offset tracking, graceful shutdown (`SIGINT`/`SIGTERM`), state save |
| `internal/chat/handlers.go` | Message/edited-message/callback routing, reply context, attachments, private inbox |
| `internal/chat/conversation.go` | The review wizard + private prompt state machine |
| `internal/chat/persist.go` | Atomic JSON state persistence (`update_offset`, `next_task_id`, tasks) |
| `internal/chat/render.go` | All keyboards (`⭐` recommendations) and card texts |
| `configs/init.go` | YAML + env loading, defaults, validation |
| `internal/classifier/classifier.go` | The LLM calls (Anthropic, OpenAI-compatible, or disabled) + roster/kind/priority normalization |
| `internal/classifier/prompts.go` | System prompts + JSON schemas |
| `internal/telegram/telegram.go` | Bot API client (context-aware long-polling + file downloads) |
| `internal/jira/jira.go` | Jira REST v2 client |

### The concurrency & state model

- **Single poll goroutine** (`main`): long-polls `getUpdates` with a
  signal-cancelled context (`SIGINT`/`SIGTERM`), and handles messages, edited
  messages, and button presses one at a time.
- Because updates are processed sequentially, double-clicks on ✅ Create can't
  create duplicate issues — the second click sees the task already handled.
- Shared stores (`chatState`, `taskStore`, `conversationStore`) are mutex-guarded.
  `taskStore` and the Telegram `update_offset` are atomically persisted to
  `state_file` (default `state.json`); in-flight wizards and private prompts are
  in-memory only.

## Behavior details

### Group review wizard

- **Mention triggers** — a bare `@bot` mention opens the operation menu;
  a mention leading (or trailing) text starts the review wizard with the
  remaining text.
- **Reply-to-message triggers** — replying to a message with bare `@bot` (or
  `@bot <instructions>`) pulls the quoted message's text, author, and
  attachments into the wizard directly (empty service messages such as forum
  topic headers are ignored).
- **Photo & document attachments** — photos and files (up to 20 MB per file,
  preserving original filenames) from the trigger message and quoted parent are
  attached to the Jira issue once created.
- **Edited messages count** — editing a mention message restarts the review
  with the corrected text. Only the review started by that same message is
  replaced; identical re-edits are ignored; an edit that removes the mention
  triggers nothing.
- **User-driven by default, AI optional** — with `llm.provider: none`
  (default), the user enters title and description directly and picks `kind`,
  `assignee`, and `priority` manually with no ⭐ markers. When an LLM is
  configured, it drafts `title`, `description`, `kind`
  (`task`/`bug`/`feature`/`chore`), roster `assignee`, and `priority`, marking
  its picks with `⭐`; every value is still user-confirmed before it reaches
  Jira.
- **5-minute expiry** — an idle wizard is dropped lazily on the next
  interaction; `/cancel` ends one immediately.

### Private inbox

- **`/tasks`** — lists the user's unresolved issues in the project (paged).
  Requires a `telegram_id` in the roster; `/start` shows the user their
  numeric id so an admin can register them.
- **`/newtask`** — runs the same task creation review wizard directly in DM
  (also accessible from the ➕ button in `/start` and `/tasks`).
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
selected by `CONFIG_PATH`. In production a host directory holding the real
values is mounted read-only over `cmd/config` (see `docker-compose.example.yml`).
Keys:

| Key | Default | Meaning |
|---|---|---|
| `state_file` | `"state.json"` | Atomic JSON state file (`"off"`, `"none"`, or `"-"` disables persistence) |
| `telegram.token` | — | Bot token from @BotFather |
| `telegram.proxy` | `""` | HTTP(S) proxy for Telegram traffic only |
| `telegram.allowed_chats` | `[]` | Whitelist of group ids; empty = all groups |
| `llm.provider` | `"none"` | `"none"` (default — no AI, 100% user-driven), `"openai"` (OpenAI-compatible Chat Completions), or `"anthropic"` (Anthropic Messages API) |
| `llm.api_key` | — | API key (not needed when `llm.provider: none` or when `llm.base_url` is localhost) |
| `llm.base_url` | provider default | `https://api.openai.com/v1` (`openai`) or `https://api.anthropic.com` (`anthropic`) |
| `llm.model` | provider default | `"gpt-4o-mini"` (`openai`) or `"claude-opus-4-8"` (`anthropic`) |
| `jira.access_token` | — | Personal Access Token (Jira 8.14+) — the only auth method |
| `jira.base_url` | — | e.g. `https://jira.example.com` (context path included) |
| `jira.project_key` | — | Target project |
| `jira.issue_type` | `"Task"` | Fallback Jira issue type when a `kind` match isn't found |
| `jira.map_priority` | `false` | Set `true` to also send `fields.priority.name` to Jira |
| `jira.assignees[]` | `[]` | Roster: `name` (Jira username), `label`, `telegram_id` — drives assignee buttons, AI suggestions, DM notifications, and private-inbox identity |

`CONFIG_PATH` selects the directory (defaults to `./cmd/config`; the file inside
must be named `configs.yaml`).

Environment fallbacks (`LLM_PROVIDER`, `OPENAI_API_KEY`, `OPENAI_BASE_URL`,
`OPENAI_MODEL`, `ANTHROPIC_API_KEY`, `ANTHROPIC_BASE_URL`, `ANTHROPIC_MODEL`,
`STATE_FILE`) are consulted when the corresponding YAML keys are unset (YAML
wins when both are set). If `llm.provider` is unset:

- **Default (`"none"`):** when no `llm.*` keys or `OPENAI_*`/`ANTHROPIC_*` env vars are set, AI is completely disabled and no LLM API key is required.
- **Auto-detected `"openai"`:** when `OPENAI_*` env vars or generic YAML fields (`llm.api_key` / `llm.base_url` / `llm.model`) are set.
- **Auto-detected `"anthropic"`:** when `ANTHROPIC_*` env vars, an `sk-ant-` key, or an `anthropic` `base_url` is set (without `OPENAI_*` env vars).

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

### 3. LLM (optional — default: `none`)

By default, AI is turned off so anyone can run the bot with just Telegram + Jira:

- **No AI (default, 100% user-driven):** omit `llm` or set `provider: none` in
  `configs.yaml` (see [cmd/config/configs.yaml](cmd/config/configs.yaml)). Users
  type the title and description and select kind/assignee/priority directly.
  ```yaml
  llm:
    provider: none
  ```
- **Enable OpenAI-compatible AI (`provider: openai`)** — works with OpenAI,
  Google Gemini (free tier), Groq (free tier), OpenRouter (`:free` models), or
  local Ollama (no API key required on `localhost`):
  ```yaml
  # Cloud OpenAI-compatible example (OpenAI / Gemini / Groq / OpenRouter)
  llm:
    provider: openai
    api_key: <your-api-key>
    base_url: https://generativelanguage.googleapis.com/v1beta/openai # or https://api.openai.com/v1 | https://api.groq.com/openai/v1
    model: gemini-2.5-flash                                          # or gpt-4o-mini | llama-3.3-70b-versatile

  # Free local Ollama example (no API key needed on localhost)
  # llm:
  #   provider: openai
  #   base_url: http://localhost:11434/v1
  #   model: llama3.1:8b
  ```
- **Enable Anthropic-compatible AI (`provider: anthropic`)** — works with
  Anthropic Claude or z.ai/GLM:
  ```yaml
  llm:
    provider: anthropic
    api_key: <your-api-key>
    base_url: https://api.anthropic.com # or https://api.z.ai/api/anthropic
    model: claude-opus-4-8            # or glm-5.2
  ```
- **Or configure via environment variables** (instead of YAML keys):
  ```sh
  LLM_PROVIDER=openai OPENAI_API_KEY=... OPENAI_BASE_URL=... OPENAI_MODEL=...
  # or:
  LLM_PROVIDER=anthropic ANTHROPIC_API_KEY=... ANTHROPIC_BASE_URL=... ANTHROPIC_MODEL=...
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
# or: go build -mod=vendor -o server ./cmd/app && ./server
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

Add real examples from your group (tasks *and* chit-chat) to `systemPrompt` /
`extractSystemPrompt` in `internal/classifier/prompts.go`. Other knobs:

- `llm.model` — stronger model = better drafts and `kind`/`assignee`/`priority` suggestions.
- `jira.map_priority: true` — populates Jira's `priority` field using the
  chosen priority name (`Highest`/`High`/`Medium`/`Low`); leave `false` if your
  project's Create screen hides the Priority field or uses custom priority names
  (priority is always included in the Jira description).
- The kind → issue-type mapping lives in `kindToType` in
  `internal/jira/jira.go` — adjust the preference order to your project's types.

## Known limitations

- Anyone in an allowed group can run the wizard and press its buttons
  (restrict by checking `q.From.ID` if needed — `HandleCallback` in
  `internal/chat/handlers.go`). The private inbox is roster-gated.
- In-flight review wizards and private sub-task/comment drafts live in memory
  only and are lost on restart (`update_offset` and posted Create/Discard task
  cards with their attachments are persisted when `state_file` is enabled).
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
