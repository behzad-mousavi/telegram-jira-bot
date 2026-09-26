package chat

import (
	"sync"
	"time"

	"github.com/behzad-mousavi/telegram-jira-bot/internal/telegram"
)

// chatState is the per-chat bookkeeping shared between the poll goroutine
// (which appends messages) and the flusher goroutine (which classifies).
type chatState struct {
	mu           sync.Mutex
	buffers      map[int64][]telegram.Msg // messages waiting to be classified
	history      map[int64][]telegram.Msg // rolling context of already-reviewed messages
	titles       map[int64]string
	lastActivity map[int64]time.Time
	failures     map[int64]int
	flushing     map[int64]bool // prevents two concurrent flushes of one chat
	seen         map[int64]bool
}

func newChatState() *chatState {
	return &chatState{
		buffers:      map[int64][]telegram.Msg{},
		history:      map[int64][]telegram.Msg{},
		titles:       map[int64]string{},
		lastActivity: map[int64]time.Time{},
		failures:     map[int64]int{},
		flushing:     map[int64]bool{},
		seen:         map[int64]bool{},
	}
}

// add buffers a new message and returns the buffer length, so the caller can
// flush immediately when the batch is full. keep bounds the history length.
func (c *chatState) add(chatID int64, title string, m telegram.Msg, keep int) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.buffers[chatID] = append(c.buffers[chatID], m)
	h := append(c.history[chatID], m)
	if len(h) > keep {
		h = h[len(h)-keep:]
	}
	c.history[chatID] = h
	c.titles[chatID] = title
	c.lastActivity[chatID] = time.Now()
	return len(c.buffers[chatID])
}

// noteSeen reports whether this is the first message ever seen in the chat.
func (c *chatState) noteSeen(chatID int64) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.seen[chatID] {
		return false
	}
	c.seen[chatID] = true
	return true
}

// beginFlush atomically claims a chat for flushing and snapshots its batch
// plus the context that precedes it. ok is false when there is nothing to
// flush or a flush is already in flight.
func (c *chatState) beginFlush(chatID int64, contextLen int) (batch, context []telegram.Msg, title string, ok bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	buf := c.buffers[chatID]
	if len(buf) == 0 || c.flushing[chatID] {
		return nil, nil, "", false
	}
	c.flushing[chatID] = true
	batch = append([]telegram.Msg(nil), buf...)

	h := c.history[chatID]
	if len(batch) < len(h) {
		context = append([]telegram.Msg(nil), h[:len(h)-len(batch)]...)
	}
	if len(context) > contextLen {
		context = context[len(context)-contextLen:]
	}
	return batch, context, c.titles[chatID], true
}

// endFlush releases the claim. drop > 0 removes that many oldest buffered
// messages (the just-classified batch); drop == 0 keeps everything (retry).
func (c *chatState) endFlush(chatID int64, drop int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.flushing[chatID] = false
	if drop > 0 {
		b := c.buffers[chatID]
		if drop >= len(b) {
			b = nil
		} else {
			b = b[drop:]
		}
		c.buffers[chatID] = b
	}
}

func (c *chatState) noteFailure(chatID int64) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.failures[chatID]++
	return c.failures[chatID]
}

func (c *chatState) resetFailures(chatID int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.failures, chatID)
}

// dueChats returns chats whose debounce window has elapsed.
func (c *chatState) dueChats(debounce time.Duration) []int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []int64
	now := time.Now()
	for id, buf := range c.buffers {
		if len(buf) > 0 && !c.flushing[id] && now.Sub(c.lastActivity[id]) >= debounce {
			out = append(out, id)
		}
	}
	return out
}
