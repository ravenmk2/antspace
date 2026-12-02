package integrations

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func gitLabTestClient(t *testing.T, resource GitLabResource, handler http.HandlerFunc) *GitLabClient {
	t.Helper()
	return gitLabTestTarget(t, gitLabTestServer(t, handler), resource, "97")
}

func gitLabTestServer(t *testing.T, handler http.HandlerFunc) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("PRIVATE-TOKEN") != "fixture" || r.Header.Get("Accept") != "application/json" {
			t.Error("missing GitLab headers")
		}
		handler(w, r)
	}))
	t.Cleanup(server.Close)
	return server
}

func gitLabTestTarget(t *testing.T, server *httptest.Server, resource GitLabResource, repo string) *GitLabClient {
	t.Helper()
	g := &GitLabClient{resource: resource, client: server.Client(), endpoint: server.URL + "/gitlab/api/v4/projects", token: "fixture"}
	if err := g.selectProject(t.Context(), repo); err != nil {
		t.Fatal(err)
	}
	return g
}

func requireRefFailure(t *testing.T, err error, code string, unknown bool) {
	t.Helper()
	var failure *GitLabFailure
	if !errors.As(err, &failure) || failure.Code != "GITLAB_REF_"+code || failure.Unknown != unknown {
		t.Fatalf("expected %s, unknown=%v; got %v", code, unknown, err)
	}
}

func TestGitLabProjectSelector(t *testing.T) {
	for _, repo := range []string{"", "0", "01", "18446744073709551616", "service", "group/", "/group/service", "group//service", "group/../service", "group%2Fservice", "https://host/group/service", "group/service?x", " group/service"} {
		g := &GitLabClient{resource: GitLabTags}
		requireRefFailure(t, g.selectProject(t.Context(), repo), "INVALID_ARGUMENTS", false)
	}
	for _, tc := range []struct {
		name, body, code string
		status           int
	}{
		{"id preserved", `{"id":9223372036854775800,"path_with_namespace":"group/subgroup/service"}`, "", 200},
		{"invalid id", `{"id":0,"path_with_namespace":"group/subgroup/service"}`, "INVALID_RESPONSE", 200},
		{"wrong project", `{"id":97,"path_with_namespace":"other/service"}`, "INVALID_RESPONSE", 200},
		{"invisible", "", "NOT_FOUND", 404},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := gitLabTestServer(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.EscapedPath() != "/gitlab/api/v4/projects/group%2Fsubgroup%2Fservice" {
					t.Errorf("unexpected resolution request: %s %s", r.Method, r.URL)
				}
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			})
			base := server.URL + "/gitlab/api/v4/projects"
			g := &GitLabClient{resource: GitLabTags, client: server.Client(), endpoint: base, token: "fixture"}
			err := g.selectProject(t.Context(), "group/subgroup/service")
			if tc.code != "" {
				requireRefFailure(t, err, tc.code, false)
				return
			}
			if err != nil || g.projectID != "9223372036854775800" || g.endpoint != base+"/9223372036854775800/repository/tags" {
				t.Fatal(g.endpoint, err)
			}
		})
	}
}

func TestGitLabRefLifecycle(t *testing.T) {
	const name = "release/1.0+#%"
	const escaped = "release%2F1.0+%23%25"
	const sha = "0123456789abcdef0123456789abcdef01234567"
	for _, tc := range []struct {
		label    string
		resource GitLabResource
		field    string
		message  *string
	}{
		{"branch", GitLabBranches, "branch", nil},
		{"lightweight tag", GitLabTags, "tag_name", nil},
		{"annotated tag", GitLabTags, "tag_name", new("Release notes")},
	} {
		t.Run(tc.label, func(t *testing.T) {
			var exists atomic.Bool
			path := "/gitlab/api/v4/projects/97" + string(tc.resource)
			row := map[string]any{"name": name, "commit": map[string]string{"id": sha}, "protected": false}
			if tc.resource == GitLabBranches {
				row["can_push"], row["default"] = true, false
			} else {
				row["target"], row["message"] = strings.Repeat("b", 40), tc.message
			}
			g := gitLabTestClient(t, tc.resource, func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.EscapedPath() {
				case path:
					switch r.Method {
					case http.MethodPost:
						var body map[string]string
						if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body[tc.field] != name || body["ref"] != sha {
							t.Errorf("incorrect create payload: %v, %v", body, err)
						}
						message, hasMessage := body["message"]
						if hasMessage != (tc.message != nil) || (tc.message != nil && message != *tc.message) {
							t.Errorf("incorrect annotation: %v", body)
						}
						if exists.Swap(true) {
							w.WriteHeader(http.StatusBadRequest)
							return
						}
						w.WriteHeader(http.StatusCreated)
						_ = json.NewEncoder(w).Encode(row)
					case http.MethodGet:
						q := r.URL.Query()
						if q.Get("per_page") != "20" || q.Get("search") != "^release/+" {
							t.Error(q)
						}
						switch q.Get("page") {
						case "1":
							w.Header().Set("X-Next-Page", "2")
							_ = json.NewEncoder(w).Encode([]any{row})
						case "2":
							_, _ = io.WriteString(w, "[]")
						default:
							t.Error(q)
						}
					default:
						t.Error(r.Method)
					}
				case path + "/" + escaped:
					if !exists.Load() {
						w.WriteHeader(http.StatusNotFound)
						return
					}
					switch r.Method {
					case http.MethodGet:
						_ = json.NewEncoder(w).Encode(row)
					case http.MethodDelete:
						if r.ContentLength != 0 || r.URL.RawQuery != "" {
							t.Error("unexpected delete arguments")
						}
						exists.Store(false)
						w.WriteHeader(http.StatusNoContent)
					default:
						t.Error(r.Method)
					}
				default:
					t.Errorf("unexpected path %s", r.URL.EscapedPath())
					http.NotFound(w, r)
				}
			})
			ctx := t.Context()
			in := GitLabRefCreate{Name: name, Ref: sha, Message: tc.message}
			target := GitLabRefName{Name: name}
			created, err := g.CreateRef(ctx, in)
			if err != nil || created.Name != name || created.CommitSHA != sha {
				t.Fatal(created, err)
			}
			_, err = g.CreateRef(ctx, in)
			requireRefFailure(t, err, "CONFLICT", false)
			got, err := g.GetRef(ctx, target)
			if err != nil || got.CommitSHA != sha {
				t.Fatal(got, err)
			}
			if tc.resource == GitLabBranches && (got.Default == nil || *got.Default || got.CanPush == nil || !*got.CanPush) {
				t.Fatal(got)
			}
			if (got.Message == nil) != (tc.message == nil) || (tc.message != nil && *got.Message != *tc.message) {
				t.Fatal(got.Message)
			}
			q := GitLabRefQuery{Search: "^release/+"}
			page, err := g.ListRefs(ctx, q)
			if err != nil || page.Page != 1 || page.Size != 20 || len(page.Items) != 1 || page.Items[0].CommitSHA != sha || page.Items[0].Message != nil || page.NextPage == nil || *page.NextPage != 2 {
				t.Fatal(page, err)
			}
			q.Page = *page.NextPage
			page, err = g.ListRefs(ctx, q)
			if err != nil || page.Items == nil || len(page.Items) != 0 || page.NextPage != nil {
				t.Fatal(page, err)
			}
			deleted, err := g.DeleteRef(ctx, target)
			if err != nil || deleted != target {
				t.Fatal(deleted, err)
			}
			_, err = g.GetRef(ctx, target)
			requireRefFailure(t, err, "NOT_FOUND", false)
		})
	}
}

func TestGitLabRefDeleteOutcome(t *testing.T) {
	for _, tc := range []struct {
		label   string
		status  int
		code    string
		unknown bool
	}{
		{"protected", 403, "ACCESS_DENIED", false},
		{"missing", 404, "NOT_FOUND", false},
		{"rate limit", 429, "RATE_LIMITED", false},
		{"unexpected success", 202, "OUTCOME_UNKNOWN", true},
		{"upstream failure", 502, "OUTCOME_UNKNOWN", true},
		{"connection lost", 0, "OUTCOME_UNKNOWN", true},
	} {
		t.Run(tc.label, func(t *testing.T) {
			var writes atomic.Int32
			g := gitLabTestClient(t, GitLabTags, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodDelete {
					t.Error(r.Method)
				}
				writes.Add(1)
				if tc.status == 0 {
					panic(http.ErrAbortHandler)
				}
				w.WriteHeader(tc.status)
			})
			_, err := g.DeleteRef(t.Context(), GitLabRefName{Name: "v1"})
			requireRefFailure(t, err, tc.code, tc.unknown)
			if writes.Load() != 1 {
				t.Fatal("unexpected delete count", writes.Load())
			}
		})
	}
}

func TestGitLabRefRejectsInvalidPathsBeforeDispatch(t *testing.T) {
	g := &GitLabClient{resource: GitLabBranches}
	for _, name := range []string{"", ".", "..", "feat/../../main", "/main", "feat//a", "a.lock", "with space"} {
		_, err := g.DeleteRef(t.Context(), GitLabRefName{Name: name})
		requireRefFailure(t, err, "INVALID_ARGUMENTS", false)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := g.DeleteRef(ctx, GitLabRefName{Name: "main"})
	requireRefFailure(t, err, "CANCELLED", false)
}
