package main

import (
	"log"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/behzad-mousavi/telegram-jira-bot/configs"
	"github.com/behzad-mousavi/telegram-jira-bot/internal/chat"
	"github.com/behzad-mousavi/telegram-jira-bot/internal/classifier"
	"github.com/behzad-mousavi/telegram-jira-bot/internal/format"
	"github.com/behzad-mousavi/telegram-jira-bot/internal/jira"
	"github.com/behzad-mousavi/telegram-jira-bot/internal/telegram"
)

func main() {
	log.SetFlags(log.LstdFlags)
	configs.Init(envOrDefault("CONFIG_PATH", "/app/config"))

	cfg := configs.AppConf()
	tg := telegram.New(cfg.Telegram.Token, cfg.Telegram.Proxy)
	clf := classifier.NewClassifier(cfg)
	jr := jira.NewJira(cfg)
	bot := chat.NewBot(tg, clf, jr, cfg)

	// Fresh start: skip anything that queued up while the bot was offline.
	if last, err := tg.LatestUpdateID(); err == nil && last > 0 {
		skipAfter.Store(last + 1)
	}

	// Flusher goroutine: once a second, classify every chat that went quiet.
	go func() {
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for range ticker.C {
			for _, chatID := range bot.DueChats() {
				bot.FlushChat(chatID)
			}
		}
	}()

	log.Printf("starting (chats=%s, project=%s, model=%s, proxy=%s)",
		chatIDsLabel(configs.AllowedChats()), cfg.Jira.ProjectKey, cfg.LLM.Model,
		format.OrDefault(cfg.Telegram.Proxy, "none"))

	// Main goroutine: long-poll Telegram and dispatch updates one at a time.
	// Handling callbacks sequentially also makes double-clicks harmless —
	// the second click sees the task already handled.
	for {
		updates, err := tg.PollUpdates(cursor())
		if err != nil {
			log.Printf("poll: %v", err)
			time.Sleep(3 * time.Second)
			continue
		}
		for _, u := range updates {
			advance(u.UpdateID + 1)
			switch {
			case u.Message != nil:
				bot.HandleMessage(u.Message)
			case u.EditedMessage != nil:
				bot.HandleEditedMessage(u.EditedMessage)
			case u.CallbackQuery != nil:
				bot.HandleCallback(u.CallbackQuery)
			}
		}
	}
}

// envOrDefault reads CONFIG_PATH — the single environment variable the bot
// consults; everything else comes from the YAML config file.
// cursor/skipAfter/advance track the long-poll offset in memory only.
// There is no persistence: after a restart the poll resumes from the newest
// update, skipping anything that queued while the bot was down.
var (
	skipAfter atomic.Int64
)

func cursor() int64 { return skipAfter.Load() }

func advance(id int64) { skipAfter.Store(id) }

func envOrDefault(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func chatIDsLabel(ids map[int64]bool) string {
	if len(ids) == 0 {
		return "all"
	}
	parts := make([]string, 0, len(ids))
	for id := range ids {
		parts = append(parts, strconv.FormatInt(id, 10))
	}
	sort.Strings(parts)
	return strings.Join(parts, ",")
}
