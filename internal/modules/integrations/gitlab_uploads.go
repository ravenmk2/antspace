package integrations

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strings"
	"time"

	c "github.com/ravenmk2/antspace/internal/modules/collaboration"
	"github.com/ravenmk2/antspace/internal/platform/netguard"
)

type GitLabUploadedFile struct {
	UploadPath string `json:"upload_path"`
	FullPath   string `json:"full_path"`
	Markdown   string `json:"markdown"`
	UploadID   string `json:"upload_id,omitempty"`
}

type GitLabUploadSelector struct {
	UploadPath string `json:"upload_path,omitempty"`
	UploadID   string `json:"upload_id,omitempty"`
}

var gitLabUploadSecret = regexp.MustCompile(`^[0-9a-fA-F]{32}$`)

func validUploadName(name string) bool {
	return name != "" && name != "." && name != ".." && path.Base(name) == name &&
		!strings.Contains(name, "\\") && len(name) <= 255 && validRepoText(name, 255)
}

func uploadSuffix(raw string) (string, string, bool) {
	rest, ok := strings.CutPrefix(raw, "/uploads/")
	secret, encoded, found := strings.Cut(rest, "/")
	if !ok || !found || !gitLabUploadSecret.MatchString(secret) || strings.ContainsAny(encoded, "/?#") {
		return "", "", false
	}
	name, err := url.PathUnescape(encoded)
	if err != nil || !validUploadName(name) {
		return "", "", false
	}
	return "/" + secret + "/" + url.PathEscape(name), name, true
}

// Frame the file with a fixed multipart length so the transport streams its contents.
func (g *GitLabClient) PostUpload(ctx context.Context, filename string, size int64, source io.Reader) (GitLabUploadedFile, error) {
	var result GitLabUploadedFile
	if !validUploadName(filename) || size < 0 {
		return result, g.failure("INVALID_FILE", "无效的文件名称或大小。")
	}
	var framing bytes.Buffer
	form := multipart.NewWriter(&framing)
	if _, err := form.CreateFormFile("file", filename); err != nil {
		return result, err
	}
	prefix := framing.Len()
	if err := form.Close(); err != nil {
		return result, err
	}
	body := io.MultiReader(bytes.NewReader(framing.Bytes()[:prefix]), source, bytes.NewReader(framing.Bytes()[prefix:]))
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, g.endpoint, body)
	if err != nil {
		return result, err
	}
	req.ContentLength = int64(framing.Len()) + size
	req.Header.Set("Content-Type", form.FormDataContentType())
	req.Header.Set("Accept", "application/json")
	resp, err := g.transfer(req, http.StatusCreated)
	if err != nil {
		return result, err
	}
	defer func() { _ = resp.Body.Close() }()
	var upload struct {
		ID       json.Number `json:"id"`
		URL      string      `json:"url"`
		FullPath string      `json:"full_path"`
		Markdown string      `json:"markdown"`
	}
	const limit = 16 << 10
	payload, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil || len(payload) > limit || json.Unmarshal(payload, &upload) != nil {
		return result, g.unknown()
	}
	if _, _, ok := uploadSuffix(upload.URL); !ok || upload.Markdown == "" || upload.FullPath == "" {
		return result, g.unknown()
	}
	return GitLabUploadedFile{UploadPath: upload.URL, FullPath: upload.FullPath, Markdown: upload.Markdown, UploadID: upload.ID.String()}, nil
}

type GitLabDownload struct {
	io.ReadCloser
	Name string
	Size int64 // -1 for a response without Content-Length
}

func (g *GitLabClient) GetUpload(ctx context.Context, item GitLabUploadSelector) (*GitLabDownload, error) {
	var suffix, name string
	if item.UploadPath != "" && item.UploadID == "" {
		var ok bool
		if suffix, name, ok = uploadSuffix(item.UploadPath); !ok {
			return nil, g.failure("INVALID_PATH", "请提供项目内的 /uploads/<secret>/<filename> 路径。")
		}
	} else if _, err := c.ID(item.UploadID); err == nil && item.UploadPath == "" {
		suffix = "/" + item.UploadID
	} else {
		return nil, g.failure("INVALID_ARGUMENTS", "请指定有效的 upload_path 或 upload_id。")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, g.endpoint+suffix, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/octet-stream")
	req.Header.Set("Accept-Encoding", "identity")
	resp, err := g.transfer(req, http.StatusOK)
	if err != nil {
		return nil, err
	}
	_, params, _ := mime.ParseMediaType(resp.Header.Get("Content-Disposition"))
	if supplied := params["filename"]; supplied != "" {
		name = supplied
	} else if media, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type")); media == "text/html" {
		_ = resp.Body.Close()
		return nil, g.invalidResponse()
	} else if name == "" && resp.Request.URL.String() != req.URL.String() {
		name = path.Base(resp.Request.URL.Path)
	}
	if !validUploadName(name) {
		_ = resp.Body.Close()
		return nil, g.invalidResponse()
	}
	return &GitLabDownload{ReadCloser: resp.Body, Name: name, Size: resp.ContentLength}, nil
}

func (g *GitLabClient) transfer(req *http.Request, expected int) (*http.Response, error) {
	req.Header.Set("PRIVATE-TOKEN", g.token)
	client := *g.client
	client.Timeout = 2 * time.Minute
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	write := req.Method == http.MethodPost
	resp, err := client.Do(req)
	if err != nil {
		return nil, g.requestFailed(req.Context(), err, write)
	}
	if resp.StatusCode == expected {
		return resp, nil
	}
	_ = resp.Body.Close()
	if !write && (resp.StatusCode == http.StatusFound || resp.StatusCode == http.StatusTemporaryRedirect) {
		return g.downloadRedirect(req, resp)
	}
	switch resp.StatusCode {
	case http.StatusRequestEntityTooLarge:
		return nil, g.failure("TOO_LARGE", "文件超过 GitLab 附件大小限制。")
	case http.StatusNotFound:
		if !write {
			return nil, g.failure("NOT_FOUND", "附件不可见、不存在或 GitLab 版本不支持此下载接口。")
		}
	}
	return nil, g.statusError(resp.StatusCode, write)
}

// GitLab can deliver an official download via a signed object-store URL.
// Build a fresh request: the GitLab token belongs only to the API endpoint.
func (g *GitLabClient) downloadRedirect(original *http.Request, response *http.Response) (*http.Response, error) {
	target, err := response.Location()
	if err != nil || target.Scheme != "https" || target.User != nil || strings.HasSuffix(strings.TrimRight(target.Path, "/"), "/users/sign_in") {
		return nil, g.failure("REDIRECT_REJECTED", "GitLab 未返回可用的附件下载地址。")
	}
	req, err := http.NewRequestWithContext(original.Context(), http.MethodGet, target.String(), nil)
	if err != nil {
		return nil, g.invalidResponse()
	}
	req.Header.Set("Accept-Encoding", "identity")
	client := *g.client
	client.Timeout = 2 * time.Minute
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	if !strings.EqualFold(original.URL.Host, target.Host) {
		client.Transport = (netguard.Policy{}).Transport()
	}
	res, err := client.Do(req)
	if err != nil {
		return nil, g.failure("STORAGE_UNAVAILABLE", "无法访问 GitLab 返回的附件存储地址。")
	}
	if res.StatusCode != http.StatusOK {
		_ = res.Body.Close()
		return nil, g.statusError(res.StatusCode, false)
	}
	return res, nil
}
