package chat

import (
	"encoding/json"
	"log"
	"os"
	"path/filepath"
)

type persistedState struct {
	UpdateOffset int64         `json:"update_offset"`
	NextTaskID   int64         `json:"next_task_id"`
	Tasks        []PendingTask `json:"tasks,omitempty"`
}

// UpdateOffset returns the persisted Telegram getUpdates offset (0 if unset).
func (b *Bot) UpdateOffset() int64 {
	return b.updateOffset.Load()
}

// SetUpdateOffset records the next Telegram update_id to poll.
func (b *Bot) SetUpdateOffset(id int64) {
	b.updateOffset.Store(id)
}

func (b *Bot) loadState() {
	if b.statePath == "" {
		return
	}
	data, err := os.ReadFile(b.statePath)
	if err != nil {
		if !os.IsNotExist(err) {
			log.Printf("load state %s: %v", b.statePath, err)
		}
		return
	}
	var st persistedState
	if err := json.Unmarshal(data, &st); err != nil {
		log.Printf("parse state %s: %v", b.statePath, err)
		return
	}
	b.tasks.restore(st.NextTaskID, st.Tasks)
	if st.UpdateOffset > 0 {
		b.updateOffset.Store(st.UpdateOffset)
	}
	log.Printf("restored state from %s (tasks=%d, offset=%d)", b.statePath, len(st.Tasks), st.UpdateOffset)
}

// SaveState atomically writes pending tasks and the Telegram update offset to
// cfg.StateFile (no-op when state persistence is disabled).
func (b *Bot) SaveState() error {
	if b.statePath == "" {
		return nil
	}
	b.saveMu.Lock()
	defer b.saveMu.Unlock()

	nextID, tasks := b.tasks.snapshot()
	st := persistedState{
		UpdateOffset: b.updateOffset.Load(),
		NextTaskID:   nextID,
		Tasks:        tasks,
	}
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	if dir := filepath.Dir(b.statePath); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	tmp := b.statePath + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, b.statePath)
}

func (b *Bot) persistQuietly() {
	if err := b.SaveState(); err != nil {
		log.Printf("save state %s: %v", b.statePath, err)
	}
}
