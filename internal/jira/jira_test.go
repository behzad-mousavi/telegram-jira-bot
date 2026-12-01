package jira

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/behzad-mousavi/telegram-jira-bot/configs"
)

func TestCreateIssueHonorsConfiguredIssueTypeAndSubtaskDiscovery(t *testing.T) {
	var createdTypes []string
	var createdPriority string
	var lastJQL string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/rest/api/2/issue/createmeta/"):
			_, _ = w.Write([]byte(`{
				"issueTypes": [
					{"name": "Story", "subtask": false},
					{"name": "Task", "subtask": false},
					{"name": "Unteraufgabe", "subtask": true}
				]
			}`))
		case r.URL.Path == "/rest/api/2/issue":
			var body struct {
				Fields struct {
					IssueType struct {
						Name string `json:"name"`
					} `json:"issuetype"`
					Priority struct {
						Name string `json:"name"`
					} `json:"priority"`
				} `json:"fields"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Fatalf("decode create issue: %v", err)
			}
			createdTypes = append(createdTypes, body.Fields.IssueType.Name)
			if body.Fields.Priority.Name != "" {
				createdPriority = body.Fields.Priority.Name
			}
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"key": "PROJ-42"}`))
		case r.URL.Path == "/rest/api/2/search":
			lastJQL = r.URL.Query().Get("jql")
			_, _ = w.Write([]byte(`{"total": 0, "issues": []}`))
		default:
			t.Fatalf("unexpected request: %s", r.URL.String())
		}
	}))
	defer srv.Close()

	var cfg configs.Config
	cfg.Jira.BaseURL = srv.URL
	cfg.Jira.AccessToken = "pat"
	cfg.Jira.ProjectKey = "OR"
	cfg.Jira.IssueType = "Story"
	cfg.Jira.MapPriority = true

	j := NewJira(cfg)

	if _, _, err := j.CreateIssue("Title", "Desc", "task", "alice", "High"); err != nil {
		t.Fatalf("CreateIssue error: %v", err)
	}
	if _, _, err := j.CreateSubtask("OR-1", "Sub", ""); err != nil {
		t.Fatalf("CreateSubtask error: %v", err)
	}
	if _, _, err := j.SearchAssigneeIssues("alice", "OR", 0, 10); err != nil {
		t.Fatalf("SearchAssigneeIssues error: %v", err)
	}

	if len(createdTypes) != 2 || createdTypes[0] != "Story" || createdTypes[1] != "Unteraufgabe" {
		t.Fatalf("created issue types = %v, want [Story Unteraufgabe]", createdTypes)
	}
	if createdPriority != "High" {
		t.Fatalf("created priority = %q, want High", createdPriority)
	}
	if !strings.Contains(lastJQL, `project = "OR"`) {
		t.Fatalf("expected quoted project key in JQL, got %q", lastJQL)
	}
}
