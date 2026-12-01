package chat

import (
	"sync"
	"time"

	"github.com/behzad-mousavi/telegram-jira-bot/internal/classifier"
	"github.com/behzad-mousavi/telegram-jira-bot/internal/format"
)

// SourceMsg records the chat message a detected task came from.
type SourceMsg struct {
	ID     int64  `json:"id,omitempty"`
	Author string `json:"author"`
	Text   string `json:"text"`
}

// Attachment is one Telegram file (photo or document) queued to attach to Jira.
type Attachment struct {
	FileID   string `json:"file_id"`
	FileName string `json:"file_name"`
}

// PendingTask is a detected task waiting on a Create/Discard button press.
// Persisted via Bot.SaveState when state_file is configured.
type PendingTask struct {
	ID          int64        `json:"id"`
	ChatID      int64        `json:"chat_id"`
	ChatTitle   string       `json:"chat_title"`
	Title       string       `json:"title"`
	Description string       `json:"description"`
	Priority    string       `json:"priority"`
	Kind        string       `json:"kind"`
	Assignee    string       `json:"assignee,omitempty"` // Jira username, "" = unassigned
	Confidence  float64      `json:"confidence"`
	PhotoFileID string       `json:"photo_file_id,omitempty"` // legacy field migrated to Attachments on load
	Attachments []Attachment `json:"attachments,omitempty"`
	Sources     []SourceMsg  `json:"sources,omitempty"`
	CreatedAt   time.Time    `json:"created_at"`
	Status      string       `json:"status"` // "pending" | "created" | "discarded"
	JiraKey     string       `json:"jira_key,omitempty"`
}

const (
	taskRetention   = 24 * time.Hour
	maxPendingTasks = 1000
)

// taskStore holds the tasks awaiting a button press, keyed by id.
type taskStore struct {
	mu      sync.Mutex
	nextID  int64
	pending map[int64]*PendingTask
}

func newTaskStore() *taskStore {
	return &taskStore{nextID: 1, pending: map[int64]*PendingTask{}}
}

// pruneLocked removes handled tasks past taskRetention, and if the store
// still exceeds maxPendingTasks, drops the oldest IDs first.
func (s *taskStore) pruneLocked(now time.Time) {
	for id, t := range s.pending {
		if t.Status != "pending" && now.Sub(t.CreatedAt) >= taskRetention {
			delete(s.pending, id)
		}
	}
	if len(s.pending) <= maxPendingTasks {
		return
	}
	// Evict oldest handled tasks first, then oldest pending tasks by ID.
	for _, onlyHandled := range []bool{true, false} {
		for len(s.pending) > maxPendingTasks {
			oldestID := int64(0)
			for id, t := range s.pending {
				if onlyHandled && t.Status == "pending" {
					continue
				}
				if oldestID == 0 || id < oldestID {
					oldestID = id
				}
			}
			if oldestID == 0 {
				break
			}
			delete(s.pending, oldestID)
		}
	}
}

// NewTask stores a detected task and returns it with its ID assigned.
func (s *taskStore) NewTask(chatID int64, chatTitle string, task classifier.Task, sources []SourceMsg) *PendingTask {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now().UTC()
	s.pruneLocked(now)
	t := &PendingTask{
		ID:          s.nextID,
		ChatID:      chatID,
		ChatTitle:   chatTitle,
		Title:       task.Title,
		Description: task.Description,
		Priority:    task.Priority,
		Kind:        task.Kind,
		Confidence:  task.Confidence,
		Sources:     sources,
		CreatedAt:   now,
		Status:      "pending",
	}
	s.pending[t.ID] = t
	s.nextID++
	cp := *t
	return &cp
}

// NewManualTask stores a user-authored (review flow) task and returns it
// with its ID assigned.
func (s *taskStore) NewManualTask(chatID int64, chatTitle, title, description, kind, assignee, priority, author, taskText string, attachments []Attachment) *PendingTask {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now().UTC()
	s.pruneLocked(now)
	atts := append([]Attachment(nil), attachments...)
	t := &PendingTask{
		ID:          s.nextID,
		ChatID:      chatID,
		ChatTitle:   chatTitle,
		Title:       title,
		Description: description,
		Priority:    priority,
		Kind:        format.OrDefault(kind, "task"),
		Assignee:    assignee,
		Confidence:  1.0,
		Attachments: atts,
		Sources:     []SourceMsg{{Author: author, Text: taskText}},
		CreatedAt:   now,
		Status:      "pending",
	}
	s.pending[t.ID] = t
	s.nextID++
	cp := *t
	return &cp
}

// Get returns a copy of a pending task, or nil if the id is unknown.
func (s *taskStore) Get(id int64) *PendingTask {
	s.mu.Lock()
	defer s.mu.Unlock()
	t := s.pending[id]
	if t == nil {
		return nil
	}
	cp := *t
	cp.Attachments = append([]Attachment(nil), t.Attachments...)
	cp.Sources = append([]SourceMsg(nil), t.Sources...)
	return &cp
}

// SetStatus records the outcome of a button press.
func (s *taskStore) SetStatus(id int64, status, jiraKey string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if t := s.pending[id]; t != nil {
		t.Status = status
		t.JiraKey = jiraKey
	}
}

func (s *taskStore) snapshot() (int64, []PendingTask) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneLocked(time.Now().UTC())
	out := make([]PendingTask, 0, len(s.pending))
	for _, t := range s.pending {
		cp := *t
		cp.Attachments = append([]Attachment(nil), t.Attachments...)
		cp.Sources = append([]SourceMsg(nil), t.Sources...)
		out = append(out, cp)
	}
	return s.nextID, out
}

func (s *taskStore) restore(nextID int64, tasks []PendingTask) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pending = make(map[int64]*PendingTask, len(tasks))
	var maxID int64
	for _, t := range tasks {
		cp := t
		if cp.PhotoFileID != "" && len(cp.Attachments) == 0 {
			cp.Attachments = []Attachment{{FileID: cp.PhotoFileID, FileName: "photo.jpg"}}
			cp.PhotoFileID = ""
		}
		cp.Attachments = append([]Attachment(nil), cp.Attachments...)
		cp.Sources = append([]SourceMsg(nil), cp.Sources...)
		s.pending[cp.ID] = &cp
		if cp.ID > maxID {
			maxID = cp.ID
		}
	}
	if nextID <= maxID {
		nextID = maxID + 1
	}
	if nextID < 1 {
		nextID = 1
	}
	s.nextID = nextID
}
