package main

import (
	"context"
	"errors"
	"log"
	"os"
	"os/signal"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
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
	configs.Init(envOrDefault("CONFIG_PATH", "./cmd/config"))

	cfg := configs.AppConf()
	tg := telegram.New(cfg.Telegram.Token, cfg.Telegram.Proxy)
	clf := classifier.NewClassifier(cfg)
	jr := jira.NewJira(cfg)
	bot := chat.NewBot(tg, clf, jr, cfg)

	// Resume from persisted offset when available; on a clean start, skip
	// anything that queued up while the bot was offline.
	if off := bot.UpdateOffset(); off > 0 {
		skipAfter.Store(off)
	} else if last, err := tg.LatestUpdateID(); err == nil && last > 0 {
		skipAfter.Store(last + 1)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	llmLabel := "none"
	if cfg.LLM.Provider != "" && cfg.LLM.Provider != "none" {
		llmLabel = cfg.LLM.Provider + "/" + cfg.LLM.Model
	}
	log.Printf("starting (chats=%s, project=%s, llm=%s, proxy=%s, state=%s)",
		chatIDsLabel(configs.AllowedChats()), cfg.Jira.ProjectKey, llmLabel,
		format.OrDefault(cfg.Telegram.Proxy, "none"), format.OrDefault(cfg.StateFile, "off"))

	// Main goroutine: long-poll Telegram and dispatch updates one at a time.
	// Handling callbacks sequentially also makes double-clicks harmless —
	// the second click sees the task already handled.
	for {
		if ctx.Err() != nil {
			break
		}
		updates, err := tg.PollUpdates(ctx, cursor())
		if err != nil {
			if errors.Is(err, context.Canceled) || ctx.Err() != nil {
				break
			}
			log.Printf("poll: %v", err)
			select {
			case <-ctx.Done():
			case <-time.After(3 * time.Second):
			}
			continue
		}
		for _, u := range updates {
			next := u.UpdateID + 1
			advance(next)
			bot.SetUpdateOffset(next)
			switch {
			case u.Message != nil:
				bot.HandleMessage(u.Message)
			case u.EditedMessage != nil:
				bot.HandleEditedMessage(u.EditedMessage)
			case u.CallbackQuery != nil:
				bot.HandleCallback(u.CallbackQuery)
			}
		}
		if len(updates) > 0 {
			if err := bot.SaveState(); err != nil {
				log.Printf("save state: %v", err)
			}
		}
	}

	log.Printf("shutting down, saving state...")
	if err := bot.SaveState(); err != nil {
		log.Printf("save state on shutdown: %v", err)
	}
}

// envOrDefault reads CONFIG_PATH (and STATE_FILE via configs.Init).
// cursor/skipAfter/advance track the long-poll offset, mirrored to Bot's
// persisted state file when enabled.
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
