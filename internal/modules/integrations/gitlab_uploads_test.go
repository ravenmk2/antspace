package integrations

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

const fixtureUpload = "/uploads/0123456789abcdef0123456789abcdef/build%20log.zip"

func TestMarkdownUploadAPI(t *testing.T) {
	payload := []byte{0, 10, 255, 42}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("PRIVATE-TOKEN") != "fixture" {
			t.Error("missing token")
		}
		switch r.Method {
		case http.MethodPost:
			if r.URL.Path != "/gitlab/api/v4/projects/97/uploads" || r.ContentLength <= int64(len(payload)) {
				t.Error("unexpected multipart request")
			}
			file, header, err := r.FormFile("file")
			if err != nil {
				t.Error(err)
				return
			}
			defer func() { _ = file.Close() }()
			got, err := io.ReadAll(file)
			if err != nil || header.Filename != "build log.zip" || !bytes.Equal(got, payload) {
				t.Error("invalid upload contents")
			}
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]string{"url": fixtureUpload, "full_path": "/group/project" + fixtureUpload, "markdown": "[log](" + fixtureUpload + ")"})
		case http.MethodGet:
			switch r.URL.EscapedPath() {
			case "/gitlab/api/v4/projects/97" + fixtureUpload:
			case "/gitlab/api/v4/projects/97/uploads/8":
				w.Header().Set("Content-Disposition", "attachment; filename*=UTF-8''build%20log.zip")
			default:
				t.Errorf("unexpected download path %q", r.URL.EscapedPath())
			}
			_, _ = w.Write(payload)
		}
	}))
	defer server.Close()
	client := gitLabTestTarget(t, server, GitLabUploads, "97")
	up, err := client.PostUpload(t.Context(), "build log.zip", int64(len(payload)), bytes.NewReader(payload))
	if err != nil || up.UploadPath != fixtureUpload || up.UploadID != "" {
		t.Fatalf("14.5.0 upload: %+v %v", up, err)
	}
	for _, sel := range []GitLabUploadSelector{{UploadPath: up.UploadPath}, {UploadID: "8"}} {
		dl, err := client.GetUpload(t.Context(), sel)
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(dl)
		_ = dl.Close()
		if err != nil || dl.Name != "build log.zip" || !bytes.Equal(data, payload) {
			t.Fatal("download mismatch")
		}
	}
}

func TestMarkdownUploadFailures(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		if r.URL.Path == "/gitlab/api/v4/projects/97/uploads/1" {
			http.Redirect(w, r, "/users/sign_in", http.StatusFound)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer server.Close()
	client := gitLabTestTarget(t, server, GitLabUploads, "97")
	_, err := client.PostUpload(t.Context(), "empty", 0, bytes.NewReader(nil))
	var failure *GitLabFailure
	if !errors.As(err, &failure) || !failure.Unknown {
		t.Fatal("unconfirmed upload must not be retried", err)
	}
	for _, tc := range []struct {
		sel  GitLabUploadSelector
		code string
	}{
		{GitLabUploadSelector{UploadID: "1"}, "REDIRECT_REJECTED"},
		{GitLabUploadSelector{UploadID: "2"}, "NOT_FOUND"},
		{GitLabUploadSelector{UploadPath: fixtureUpload + "%2fetc"}, "INVALID_PATH"},
		{GitLabUploadSelector{UploadPath: "https://elsewhere.invalid/file"}, "INVALID_PATH"},
		{GitLabUploadSelector{UploadID: "1", UploadPath: fixtureUpload}, "INVALID_ARGUMENTS"},
	} {
		_, err := client.GetUpload(t.Context(), tc.sel)
		if !errors.As(err, &failure) || failure.Code != "GITLAB_UPLOAD_"+tc.code {
			t.Fatalf("%+v: %v", tc.sel, err)
		}
	}
}

func TestDownloadStorageRedirectDropsCredentials(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/stored/report.txt" {
			if r.Header.Get("PRIVATE-TOKEN") != "" {
				t.Error("token on storage request")
			}
			_, _ = w.Write([]byte("report"))
			return
		}
		http.Redirect(w, r, "/stored/report.txt", http.StatusFound)
	}))
	defer server.Close()
	client := gitLabTestTarget(t, server, GitLabUploads, "97")
	dl, err := client.GetUpload(t.Context(), GitLabUploadSelector{UploadID: "3"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = dl.Close() }()
	if dl.Name != "report.txt" {
		t.Fatal(dl.Name)
	}
}
