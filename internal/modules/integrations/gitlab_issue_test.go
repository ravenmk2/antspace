package integrations

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"
)

const issueTestPath = "/gitlab/api/v4/projects/97/issues"
const issueFixture = `{"project_id":97,"iid":42,"title":"Report","description":"Details","state":"opened","labels":["bug"],"web_url":"https://gitlab.example/team/project/-/issues/42","author":{"username":"sam","name":"Sam","email":"private@example.com"},"assignees":[],"created_at":"2026-01-01","updated_at":"2026-01-02","closed_at":null,"user_notes_count":3}`
const noteFixture = `{"project_id":97,"noteable_type":"Issue","noteable_iid":42,"id":17,"body":"Saved text","author":{"username":"sam","name":"Sam"},"system":false,"internal":true,"created_at":"2026-01-02","updated_at":"2026-01-02"}` //nolint:misspell // GitLab's wire spelling.

func TestGitLabIssueReads(t *testing.T) {
	target := GitLabIssueTarget{IID: 42}
	server := gitLabTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("unexpected %s", r.Method)
		}
		var response string
		var query url.Values
		switch r.URL.EscapedPath() {
		case "/gitlab/api/v4/projects/team%2Fproject":
			response = `{"id":97,"path_with_namespace":"team/project"}`
		case issueTestPath:
			query = url.Values{"scope": {"all"}, "state": {"opened"}, "labels": {"bug,team::backend"}, "search": {"a+b"}, "page": {"1"}, "per_page": {"20"}}
			w.Header().Set("X-Next-Page", "2")
			response = "[" + issueFixture + "]"
		case issueTestPath + "/42":
			response = issueFixture
		case issueTestPath + "/42/notes":
			query = url.Values{"activity_filter": {"only_comments"}, "order_by": {"updated_at"}, "sort": {"asc"}, "page": {"2"}, "per_page": {"5"}}
			response = "[" + noteFixture + "]"
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		if r.URL.Query().Encode() != query.Encode() {
			t.Errorf("query %s, want %s", r.URL.RawQuery, query.Encode())
		}
		_, _ = io.WriteString(w, response)
	})
	g := gitLabTestTarget(t, server, GitLabIssues, "team/project")
	list, err := g.ListIssues(t.Context(), GitLabIssueQuery{State: "opened", Search: "a+b", Labels: []string{"bug", "team::backend"}})
	if err != nil || len(list.Items) != 1 || list.Items[0].IID != 42 || list.NextPage == nil || *list.NextPage != 2 {
		t.Fatalf("issues %+v: %v", list, err)
	}
	detail, err := g.GetIssue(t.Context(), target)
	if err != nil || detail.Description != "Details" || detail.Author.Username != "sam" || detail.UserNotesCount != 3 || detail.Assignees == nil || detail.ClosedAt != nil {
		t.Fatalf("issue %+v: %v", detail, err)
	}
	notes, err := g.ListIssueNotes(t.Context(), GitLabIssueNoteQuery{GitLabIssueTarget: target, gitLabPagination: gitLabPagination{Page: 2, Size: 5}, ActivityFilter: "only_comments", OrderBy: "updated_at", Sort: "asc"})
	if err != nil || len(notes.Items) != 1 || notes.Items[0].ID != 17 || !notes.Items[0].Internal || notes.NextPage != nil {
		t.Fatalf("notes %+v: %v", notes, err)
	}
}

func TestGitLabIssueWrites(t *testing.T) {
	target := GitLabIssueTarget{IID: 42}
	for _, tc := range []struct {
		name, method, path string
		want               map[string]any
		run                func(*GitLabClient) (any, error)
	}{
		{"create", "POST", "", map[string]any{"title": "Report", "labels": "bug,new label"}, func(g *GitLabClient) (any, error) {
			return g.CreateIssue(t.Context(), GitLabIssueFields{Title: new("Report"), Labels: []string{"bug", "new label"}})
		}},
		{"clear and close", "PUT", "/42", map[string]any{"labels": "", "description": "", "state_event": "close"}, func(g *GitLabClient) (any, error) {
			return g.UpdateIssue(t.Context(), GitLabIssueUpdate{GitLabIssueTarget: target, GitLabIssueFields: GitLabIssueFields{Labels: []string{}, Description: new("")}, StateEvent: "close"})
		}},
		{"edit labels", "PUT", "/42", map[string]any{"add_labels": "new,verified", "remove_labels": "pending"}, func(g *GitLabClient) (any, error) {
			return g.UpdateIssue(t.Context(), GitLabIssueUpdate{GitLabIssueTarget: target, AddLabels: []string{"new", "verified"}, RemoveLabels: []string{"pending"}})
		}},
		{"internal note", "POST", "/42/notes", map[string]any{"body": "Saved text\r\n", "internal": true}, func(g *GitLabClient) (any, error) {
			return g.CreateIssueNote(t.Context(), GitLabIssueNoteCreate{GitLabIssueTarget: target, Body: "Saved text\r\n", Internal: true})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := gitLabTestClient(t, GitLabIssues, func(w http.ResponseWriter, r *http.Request) {
				var body map[string]any
				if r.Method != tc.method || r.URL.Path != issueTestPath+tc.path || json.NewDecoder(r.Body).Decode(&body) != nil || !reflect.DeepEqual(body, tc.want) {
					t.Errorf("unexpected %s %s: %#v", r.Method, r.URL.Path, body)
				}
				if r.Method == http.MethodPost {
					w.WriteHeader(http.StatusCreated)
				}
				if tc.path == "/42/notes" {
					_, _ = io.WriteString(w, noteFixture)
				} else {
					_, _ = io.WriteString(w, issueFixture)
				}
			})
			result, err := tc.run(g)
			if err != nil {
				t.Fatal(err)
			}
			switch row := result.(type) {
			case GitLabIssue:
				if row.Description != "Details" || row.UserNotesCount != 3 {
					t.Fatal(row)
				}
			case GitLabIssueNote:
				if row.Body != "Saved text" || !row.Internal {
					t.Fatal(row)
				}
			default:
				t.Fatalf("unexpected result %T", row)
			}
		})
	}
}

func TestGitLabIssueValidationAndUncertainWrites(t *testing.T) {
	g := gitLabTestClient(t, GitLabIssues, func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("invalid input reached GitLab: %s", r.URL.Path)
	})
	ctx := t.Context()
	target := GitLabIssueTarget{IID: 42}
	for _, in := range []GitLabIssueFields{{Title: new(" \t")}, {Title: new("Title"), Description: new("details\r /close")}, {Title: new("Title"), Labels: []string{"a,b"}}} {
		if _, err := g.CreateIssue(ctx, in); err == nil {
			t.Fatal("accepted invalid create")
		}
	}
	if _, err := g.UpdateIssue(ctx, GitLabIssueUpdate{GitLabIssueTarget: target}); err == nil {
		t.Fatal("accepted empty update")
	}
	for _, body := range []string{" \n", "comment\n/label ~bug"} {
		if _, err := g.CreateIssueNote(ctx, GitLabIssueNoteCreate{GitLabIssueTarget: target, Body: body}); err == nil {
			t.Fatal("accepted invalid note")
		}
	}
	for _, tc := range []struct {
		name           string
		status         int
		response, code string
		unknown        bool
	}{
		{"wrong issue", 201, strings.Replace(noteFixture, `"noteable_iid":42`, `"noteable_iid":99`, 1), "OUTCOME_UNKNOWN", true}, //nolint:misspell // GitLab's wire spelling.
		{"different visibility", 201, noteFixture, "OUTCOME_UNKNOWN", true},
		{"lost response", 502, "", "OUTCOME_UNKNOWN", true},
		{"forbidden", 403, "", "ACCESS_DENIED", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := gitLabTestClient(t, GitLabIssues, func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.response)
			})
			_, err := client.CreateIssueNote(t.Context(), GitLabIssueNoteCreate{GitLabIssueTarget: target, Body: "comment"})
			var failure *GitLabFailure
			if !errors.As(err, &failure) || failure.Code != "GITLAB_ISSUE_"+tc.code || failure.Unknown != tc.unknown {
				t.Fatalf("unexpected error %v", err)
			}
		})
	}
}

func TestGitLabIssueListDefaults(t *testing.T) {
	g := gitLabTestClient(t, GitLabIssues, func(w http.ResponseWriter, r *http.Request) {
		want := url.Values{"page": {"1"}, "per_page": {"20"}}
		if r.URL.Path == issueTestPath {
			want.Set("scope", "all")
		}
		if !reflect.DeepEqual(r.URL.Query(), want) {
			t.Errorf("unexpected defaults %s", r.URL.RawQuery)
		}
		_, _ = io.WriteString(w, "[]")
	})
	issues, err := g.ListIssues(t.Context(), GitLabIssueQuery{State: "all"})
	if err != nil || issues.Items == nil || len(issues.Items) != 0 {
		t.Fatalf("issues %+v: %v", issues, err)
	}
	notes, err := g.ListIssueNotes(t.Context(), GitLabIssueNoteQuery{GitLabIssueTarget: GitLabIssueTarget{IID: 42}})
	if err != nil || notes.Items == nil || len(notes.Items) != 0 {
		t.Fatalf("notes %+v: %v", notes, err)
	}
}

func TestGitLabIssueNotesWithoutProjectID(t *testing.T) {
	const note = `{"id":17,"noteable_iid":42,"noteable_id":450,"noteable_type":"Issue"}` //nolint:misspell // GitLab's wire spelling.
	target := GitLabIssueTarget{IID: 42}
	for _, tc := range []struct {
		name, project, parent string
		valid                 bool
	}{
		{"matched", "97", "450", true},
		{"wrong parent", "97", "451", false},
		{"wrong project", "98", "450", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lookups := 0
			g := gitLabTestClient(t, GitLabIssues, func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodGet && r.URL.Path == issueTestPath+"/42":
					lookups++
					_, _ = io.WriteString(w, strings.Replace(issueFixture, `"project_id":97`, `"project_id":`+tc.project+`,"id":`+tc.parent, 1))
				case r.URL.Path == issueTestPath+"/42/notes" && r.Method == http.MethodGet:
					_, _ = io.WriteString(w, "["+note+","+note+"]")
				case r.URL.Path == issueTestPath+"/42/notes" && r.Method == http.MethodPost:
					w.WriteHeader(http.StatusCreated)
					_, _ = io.WriteString(w, note)
				default:
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
				}
			})
			page, readErr := g.ListIssueNotes(t.Context(), GitLabIssueNoteQuery{GitLabIssueTarget: target})
			saved, writeErr := g.CreateIssueNote(t.Context(), GitLabIssueNoteCreate{GitLabIssueTarget: target, Body: "Progress"})
			if lookups != 2 {
				t.Fatalf("expected one parent lookup per operation, got %d", lookups)
			}
			if tc.valid {
				if readErr != nil || len(page.Items) != 2 || writeErr != nil || saved.ID != 17 {
					t.Fatalf("list: %v %v, create: %v %v", page, readErr, saved, writeErr)
				}
				return
			}
			var readFailure, writeFailure *GitLabFailure
			if !errors.As(readErr, &readFailure) || readFailure.Code != "GITLAB_ISSUE_INVALID_RESPONSE" ||
				!errors.As(writeErr, &writeFailure) || !writeFailure.Unknown {
				t.Fatalf("unexpected errors: list %v, create %v", readErr, writeErr)
			}
		})
	}
}
