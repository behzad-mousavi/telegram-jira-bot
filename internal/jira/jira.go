package jira

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"mime/multipart"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/behzad-mousavi/telegram-jira-bot/configs"
	"github.com/behzad-mousavi/telegram-jira-bot/internal/format"
)

// Jira creates issues on a self-hosted Jira Server / Data Center (REST v2),
// authenticated with a Personal Access Token (bearer).
type Jira struct {
	client *http.Client
	cfg    configs.Config

	mu          sync.Mutex
	issueTypes  map[string]string // lowercase name -> real name, for the project
	subtaskType string            // project's subtask issue type name, if discovered
}

func NewJira(cfg configs.Config) *Jira {
	return &Jira{client: &http.Client{Timeout: 30 * time.Second}, cfg: cfg}
}

// kindToType maps the classifier's kind to the Jira issue type names we
// prefer, in order. The first one the project actually offers is used.
var kindToType = map[string][]string{
	"bug":     {"Bug", "Bug Report", "Fault"},
	"feature": {"Story", "Feature", "New Feature", "Improvement", "Task"},
	"chore":   {"Task", "Chore", "Sub-task"},
	"task":    {"Task", "To Do"},
}

// fallbackType is used when no preference matches (or on lookup failure).
func (j *Jira) fallbackType() string {
	return format.OrDefault(j.cfg.Jira.IssueType, "Task")
}

// issueTypeFor picks the issue type for a detected task: the first of the
// kind's preferred names that exists in the project, else the fallback.
// For generic "task" items, configured jira.issue_type takes precedence.
// The project's type list is fetched once and cached.
func (j *Jira) issueTypeFor(kind string) string {
	available, _, err := j.projectIssueTypes()
	if err != nil {
		log.Printf("jira issue types unavailable, falling back to %q: %v", j.fallbackType(), err)
		return j.fallbackType()
	}
	if kind == "" || kind == "task" {
		if want := strings.TrimSpace(j.cfg.Jira.IssueType); want != "" {
			if real, ok := available[strings.ToLower(want)]; ok {
				return real
			}
		}
	}
	for _, want := range kindToType[kind] {
		if real, ok := available[strings.ToLower(want)]; ok {
			return real
		}
	}
	// No preference matched — take the project's configured fallback if valid,
	// else the first type alphabetically.
	if want := strings.TrimSpace(j.cfg.Jira.IssueType); want != "" {
		if real, ok := available[strings.ToLower(want)]; ok {
			return real
		}
	}
	names := make([]string, 0, len(available))
	for _, real := range available {
		names = append(names, real)
	}
	sort.Strings(names)
	if len(names) > 0 {
		return names[0]
	}
	return j.fallbackType()
}

// subtaskIssueType resolves the project's sub-task issue type name, falling
// back to "Sub-task" when createmeta is unavailable or doesn't expose one.
func (j *Jira) subtaskIssueType() string {
	available, sub, err := j.projectIssueTypes()
	if err != nil {
		return "Sub-task"
	}
	if sub != "" {
		return sub
	}
	for _, want := range []string{"sub-task", "subtask", "sub task"} {
		if real, ok := available[want]; ok {
			return real
		}
	}
	return "Sub-task"
}

// projectIssueTypes returns the project's creatable issue types as a
// lowercase-name -> real-name map and its subtask type name (if any).
// Cached after the first successful fetch.
func (j *Jira) projectIssueTypes() (map[string]string, string, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.issueTypes != nil {
		return j.issueTypes, j.subtaskType, nil
	}

	raw, err := j.get("/rest/api/2/issue/createmeta/" + url.PathEscape(j.cfg.Jira.ProjectKey) + "/issuetypes")
	if err != nil {
		return nil, "", err
	}
	var meta struct {
		IssueTypes []struct {
			Name    string `json:"name"`
			Subtask bool   `json:"subtask"`
		} `json:"issueTypes"`
	}
	if err := json.Unmarshal(raw, &meta); err != nil {
		return nil, "", fmt.Errorf("parse createmeta: %w", err)
	}
	types := make(map[string]string, len(meta.IssueTypes))
	var sub string
	for _, t := range meta.IssueTypes {
		types[strings.ToLower(t.Name)] = t.Name
		if t.Subtask && sub == "" {
			sub = t.Name
		}
	}
	if len(types) == 0 {
		return nil, "", fmt.Errorf("project %s exposes no issue types", j.cfg.Jira.ProjectKey)
	}
	j.issueTypes = types
	j.subtaskType = sub
	return types, sub, nil
}

// get performs one authenticated GET and returns the raw body.
func (j *Jira) get(path string) ([]byte, error) {
	req, err := http.NewRequest("GET", j.cfg.Jira.BaseURL+path, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+j.cfg.Jira.AccessToken)

	resp, err := j.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("jira HTTP %d: %s", resp.StatusCode, format.TruncRunes(string(raw), 300))
	}
	return raw, nil
}

// post performs one authenticated POST and returns the raw body. 201 is
// the success code for issue creation; 200 for everything else.
func (j *Jira) post(path string, body []byte) ([]byte, error) {
	req, err := http.NewRequest("POST", j.cfg.Jira.BaseURL+path, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+j.cfg.Jira.AccessToken)

	resp, err := j.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
		return nil, fmt.Errorf("jira HTTP %d: %s", resp.StatusCode, format.TruncRunes(string(raw), 300))
	}
	return raw, nil
}

// Transition is one workflow step available on an issue.
type Transition struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// Issue is the slim view of one issue the task list and detail card need.
type Issue struct {
	Key    string
	Title  string
	Status string
}

// SearchAssigneeIssues returns one page of the assignee's unresolved issues
// in the project, newest-updated first, plus the total match count for
// paging. startAt is the zero-based offset; max the page size.
func (j *Jira) SearchAssigneeIssues(assignee, projectKey string, startAt, max int) ([]Issue, int, error) {
	jql := fmt.Sprintf("assignee = %q AND project = %q AND resolution = Unresolved ORDER BY updated DESC", assignee, projectKey)
	path := "/rest/api/2/search?jql=" + url.QueryEscape(jql) +
		fmt.Sprintf("&startAt=%d&maxResults=%d&fields=summary,status", startAt, max)
	raw, err := j.get(path)
	if err != nil {
		return nil, 0, err
	}
	var parsed struct {
		Total  int `json:"total"`
		Issues []struct {
			Key    string `json:"key"`
			Fields struct {
				Summary string `json:"summary"`
				Status  struct {
					Name string `json:"name"`
				} `json:"status"`
			} `json:"fields"`
		} `json:"issues"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, 0, fmt.Errorf("parse search: %w", err)
	}
	issues := make([]Issue, 0, len(parsed.Issues))
	for _, it := range parsed.Issues {
		issues = append(issues, Issue{Key: it.Key, Title: it.Fields.Summary, Status: it.Fields.Status.Name})
	}
	return issues, parsed.Total, nil
}

// Issue fetches one issue's summary and status for the detail card.
func (j *Jira) Issue(key string) (Issue, error) {
	raw, err := j.get("/rest/api/2/issue/" + url.PathEscape(key) + "?fields=summary,status")
	if err != nil {
		return Issue{}, err
	}
	var parsed struct {
		Key    string `json:"key"`
		Fields struct {
			Summary string `json:"summary"`
			Status  struct {
				Name string `json:"name"`
			} `json:"status"`
		} `json:"fields"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return Issue{}, fmt.Errorf("parse issue: %w", err)
	}
	return Issue{Key: parsed.Key, Title: parsed.Fields.Summary, Status: parsed.Fields.Status.Name}, nil
}

// BrowseURL returns the web URL for an issue key.
func (j *Jira) BrowseURL(key string) string {
	return j.cfg.Jira.BaseURL + "/browse/" + url.PathEscape(key)
}

// Transitions lists the workflow transitions currently available on an
// issue (depends on its present status).
func (j *Jira) Transitions(issueKey string) ([]Transition, error) {
	raw, err := j.get("/rest/api/2/issue/" + url.PathEscape(issueKey) + "/transitions")
	if err != nil {
		return nil, err
	}
	var parsed struct {
		Transitions []Transition `json:"transitions"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, fmt.Errorf("parse transitions: %w", err)
	}
	return parsed.Transitions, nil
}

// TransitionIssue moves an issue through one workflow step.
func (j *Jira) TransitionIssue(issueKey, transitionID string) error {
	body, err := json.Marshal(map[string]any{
		"transition": map[string]string{"id": transitionID},
	})
	if err != nil {
		return err
	}
	req, err := http.NewRequest("POST", j.cfg.Jira.BaseURL+"/rest/api/2/issue/"+url.PathEscape(issueKey)+"/transitions", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+j.cfg.Jira.AccessToken)

	resp, err := j.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusNoContent {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		return fmt.Errorf("jira HTTP %d: %s", resp.StatusCode, format.TruncRunes(string(raw), 300))
	}
	return nil
}

// IssueStatus returns the issue's current status name (e.g. "In Progress").
func (j *Jira) IssueStatus(issueKey string) (string, error) {
	raw, err := j.get("/rest/api/2/issue/" + url.PathEscape(issueKey) + "?fields=status")
	if err != nil {
		return "", err
	}
	var parsed struct {
		Fields struct {
			Status struct {
				Name string `json:"name"`
			} `json:"status"`
		} `json:"fields"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return "", fmt.Errorf("parse issue status: %w", err)
	}
	if parsed.Fields.Status.Name == "" {
		return "", fmt.Errorf("issue %s has no status", issueKey)
	}
	return parsed.Fields.Status.Name, nil
}

// TransitionIDFor finds the id of the transition named wantName
// (case-insensitive); "" when the workflow offers no such transition from
// the issue's current status.
func (j *Jira) TransitionIDFor(issueKey, wantName string) (string, error) {
	list, err := j.Transitions(issueKey)
	if err != nil {
		return "", err
	}
	for _, t := range list {
		if strings.EqualFold(t.Name, wantName) {
			return t.ID, nil
		}
	}
	return "", nil
}

// CreateIssue files one issue and returns its key and browse URL. An empty
// assignee leaves the issue unassigned.
func (j *Jira) CreateIssue(summary, description, kind, assignee, priority string) (key, url string, err error) {
	fields := map[string]any{
		"project":     map[string]string{"key": j.cfg.Jira.ProjectKey},
		"issuetype":   map[string]string{"name": j.issueTypeFor(kind)},
		"summary":     summary,
		"description": description,
	}
	if assignee != "" {
		fields["assignee"] = map[string]string{"name": assignee}
	}
	if j.cfg.Jira.MapPriority && priority != "" {
		fields["priority"] = map[string]string{"name": priority}
	}
	return j.createIssue(fields)
}

// CreateSubtask files one sub-task under parentKey and returns its key and
// browse URL. The parent must be a regular issue — Jira rejects nesting.
// The description is optional ("" omits the field).
func (j *Jira) CreateSubtask(parentKey, summary, description string) (key, url string, err error) {
	fields := map[string]any{
		"project":   map[string]string{"key": j.cfg.Jira.ProjectKey},
		"issuetype": map[string]string{"name": j.subtaskIssueType()},
		"parent":    map[string]string{"key": parentKey},
		"summary":   summary,
	}
	if description != "" {
		fields["description"] = description
	}
	return j.createIssue(fields)
}

// AddComment posts one comment on an issue.
func (j *Jira) AddComment(issueKey, body string) error {
	bodyJSON, err := json.Marshal(map[string]string{"body": body})
	if err != nil {
		return err
	}
	_, err = j.post("/rest/api/2/issue/"+url.PathEscape(issueKey)+"/comment", bodyJSON)
	return err
}

// AttachFile uploads one attachment to an issue (multipart/form-data, the
// only endpoint in the v2 API that wants it). filename carries the
// extension; content is the raw bytes.
func (j *Jira) AttachFile(issueKey, filename string, content []byte) error {
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	fw, err := w.CreateFormFile("file", filename)
	if err != nil {
		return err
	}
	if _, err := fw.Write(content); err != nil {
		return err
	}
	// X-Atlassian-Token: no-check is Jira's required CSRF bypass for
	// multipart posts — the historical value "nocheck" also works.
	if err := w.Close(); err != nil {
		return err
	}

	req, err := http.NewRequest("POST",
		j.cfg.Jira.BaseURL+"/rest/api/2/issue/"+url.PathEscape(issueKey)+"/attachments", &buf)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", w.FormDataContentType())
	req.Header.Set("X-Atlassian-Token", "no-check")
	req.Header.Set("Authorization", "Bearer "+j.cfg.Jira.AccessToken)

	resp, err := j.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
		return fmt.Errorf("jira HTTP %d: %s", resp.StatusCode, format.TruncRunes(string(raw), 300))
	}
	return nil
}

// createIssue posts the assembled fields map and unpacks the new key.
func (j *Jira) createIssue(fields map[string]any) (key, url string, err error) {
	body, err := json.Marshal(map[string]any{"fields": fields})
	if err != nil {
		return "", "", err
	}
	raw, err := j.post("/rest/api/2/issue", body)
	if err != nil {
		return "", "", err
	}
	var created struct {
		Key string `json:"key"`
	}
	if err := json.Unmarshal(raw, &created); err != nil {
		return "", "", err
	}
	if created.Key == "" {
		return "", "", fmt.Errorf("jira response missing issue key")
	}
	return created.Key, j.cfg.Jira.BaseURL + "/browse/" + created.Key, nil
}
