package chat

import (
	"sync"
	"time"

	"github.com/behzad-mousavi/telegram-jira-bot/internal/classifier"
)

// SourceMsg records the chat message a detected task came from.
type SourceMsg struct {
	ID     int64
	Author string
	Text   string
}

// PendingTask is a detected task waiting on a Create/Discard button press.
// In-memory only — unconfirmed tasks do not survive a restart.
type PendingTask struct {
	ID          int64
	ChatID      int64
	ChatTitle   string
	Title       string
	Description string
	Priority    string
	Kind        string
	Assignee    string // Jira username, "" = unassigned
	Confidence  float64
	PhotoFileID string // photo attached to the trigger message; "" = none
	Sources     []SourceMsg
	CreatedAt   time.Time
	Status      string // "pending" | "created" | "discarded"
	JiraKey     string
}

// taskStore holds the tasks awaiting a button press, keyed by id.
type taskStore struct {
	mu      sync.Mutex
	nextID  int64
	pending map[int64]*PendingTask
}

func newTaskStore() *taskStore {
	return &taskStore{nextID: 1, pending: map[int64]*PendingTask{}}
}

// NewTask stores a detected task and returns it with its ID assigned.
func (s *taskStore) NewTask(chatID int64, chatTitle string, task classifier.Task, sources []SourceMsg) *PendingTask {
	s.mu.Lock()
	defer s.mu.Unlock()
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
		CreatedAt:   time.Now().UTC(),
		Status:      "pending",
	}
	s.pending[t.ID] = t
	s.nextID++
	return t
}

// NewManualTask stores a user-authored (review flow) task and returns it
// with its ID assigned. It shares the store and id sequence with detected
// tasks; the fields the LLM would normally fill get fixed, honest defaults.
func (s *taskStore) NewManualTask(chatID int64, chatTitle, title, description, assignee, priority, author, taskText, photoFileID string) *PendingTask {
	s.mu.Lock()
	defer s.mu.Unlock()
	t := &PendingTask{
		ID:          s.nextID,
		ChatID:      chatID,
		ChatTitle:   chatTitle,
		Title:       title,
		Description: description,
		Priority:    priority,
		Kind:        "task",
		Assignee:    assignee,
		Confidence:  1.0,
		PhotoFileID: photoFileID,
		Sources:     []SourceMsg{{Author: author, Text: taskText}},
		CreatedAt:   time.Now().UTC(),
		Status:      "pending",
	}
	s.pending[t.ID] = t
	s.nextID++
	return t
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
