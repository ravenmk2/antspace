package dingapps

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/iotest"
	"time"
)

func TestSendOutcomes(t *testing.T) {
	for _, tc := range []struct {
		name             string
		http             int
		response, status string
	}{
		{"accepted", 200, `{"processQueryKey":"receipt"}`, "accepted"},
		{"business rate limit", 400, `{"code":"too.many.group"}`, "retry"},
		{"limited", 429, "", "retry"},
		{"per-user rate limit", 200, `{"flowControlledStaffIdList":["user"]}`, "retry"},
		{"recipient rejected", 200, `{"invalidStaffIdList":["user"]}`, "failed"},
		{"missing receipt", 200, "{}", "unknown"},
		{"unconfirmed", 502, "", "unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/v1.0/robot/oToMessages/batchSend" || r.Header.Get("x-acs-dingtalk-access-token") != "token" {
					t.Error("unexpected direct send")
				}
				w.WriteHeader(tc.http)
				_, _ = io.WriteString(w, tc.response)
			}))
			defer api.Close()
			transport := NewTransport()
			transport.Base = api.URL
			status, _ := transport.send(t.Context(), credential{Robot: "bot"}, "token", "direct", "user", outgoing{Kind: "answer", Body: "**text**"})
			if status != tc.status {
				t.Fatalf("got %q, want %q", status, tc.status)
			}
		})
	}
}

func TestSendReplyFormat(t *testing.T) {
	const formatted = "进展\r\n  - 已完成部署\n"
	const plain = "部署完成\n版本号 1.2.3"
	markdown := map[string]string{"title": "助手回复", "text": formatted}
	notice := map[string]string{"content": formatted}
	text := map[string]string{"content": plain}
	for _, tc := range []struct {
		chat, kind, body, key string
		param                 map[string]string
	}{
		{"direct", "answer", formatted, "sampleMarkdown", markdown},
		{"group", "answer", formatted, "sampleMarkdown", markdown},
		{"direct", "answer", plain, "sampleText", text},
		{"group", "answer", plain, "sampleText", text},
		{"direct", "notice", formatted, "sampleText", notice},
		{"group", "notice", formatted, "sampleText", notice},
	} {
		t.Run(tc.chat+"/"+tc.kind+"/"+tc.key, func(t *testing.T) {
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var message struct{ MsgKey, MsgParam string }
				if err := json.NewDecoder(r.Body).Decode(&message); err != nil {
					t.Error(err)
					return
				}
				var param map[string]string
				if err := json.Unmarshal([]byte(message.MsgParam), &param); err != nil || message.MsgKey != tc.key || !maps.Equal(param, tc.param) {
					t.Errorf("got %q %q, want %q %v (decode error %v)", message.MsgKey, message.MsgParam, tc.key, tc.param, err)
				}
				_, _ = io.WriteString(w, `{"processQueryKey":"receipt"}`)
			}))
			defer api.Close()
			transport := NewTransport()
			transport.Base = api.URL
			status, detail := transport.send(t.Context(), credential{Robot: "bot"}, "token", tc.chat, "target", outgoing{Kind: tc.kind, Body: tc.body})
			if status != "accepted" {
				t.Fatalf("send = %q, %q", status, detail)
			}
		})
	}
}

func TestHasMarkdown(t *testing.T) {
	for _, body := range []string{
		"  #123", "正文\n\t>引用", "- 一项", "* 一项", "+ 一项", "12. 一项",
		"**未闭合", "含有*斜体*", "_斜体_", "__加粗__", "见 `main`", "[文档](", "![图](media)",
		"```go", "~~~go", "正文\r\n---\r\n", "|名称|状态|", "名称 | 状态",
	} {
		if !hasMarkdown(body) {
			t.Errorf("missed Markdown marker in %q", body)
		}
	}
	for _, body := range []string{
		"", "部署完成\n版本号 1.2.3", "https://example.org/a_b", "release_notes.txt",
		"2 * 3", "请查看工单 #123", "2026-12-05",
	} {
		if hasMarkdown(body) {
			t.Errorf("unexpected Markdown marker in %q", body)
		}
	}
}

func TestRichTextCommand(t *testing.T) {
	var msg message
	if e := json.Unmarshal([]byte(`{"conversationType":"2","chatbotUserId":"bot","atUsers":[{"dingtalkId":"bot"}],"msgtype":"richText","content":{"richText":[{"text":"@机器人"},{"text":" /new　查 "},{"type":"picture","downloadCode":"one"},{"text":"订单 "},{"type":"picture","pictureDownloadCode":"two"}]}}`), &msg); e != nil {
		t.Fatal(e)
	}
	body, pics, ok := msg.content()
	cmd := parseCommand(body, len(pics) > 0)
	if !ok || !cmd.ResetSession || cmd.Name != "new" || cmd.Input != "查 订单" || len(pics) != 2 || pics[0] != "one" || pics[1] != "two" {
		t.Fatal(cmd, pics)
	}
}

func TestStopCommand(t *testing.T) {
	for _, name := range []string{"/stop", "/停止"} {
		got := parseCommand(name+"　\n", false)
		if got != (commandAction{Name: "stop", English: name == "/stop"}) {
			t.Fatal(got)
		}
		for _, bad := range []commandAction{parseCommand(name, true), parseCommand(name+" extra", false)} {
			if bad.Name != "stop" || !strings.HasPrefix(bad.Notice, "⚠️ ") || bad.Input != "" {
				t.Fatal(bad)
			}
		}
	}
}

func TestUnregisteredSlashMessages(t *testing.T) {
	for _, text := range []string{"/", "/tmp", "/api/v1", "/new/config.yaml", "/newer hello", "/stop/config", "/stop-service", "/停止运行", "/新会话记录　内容", "/path with spaces\n  第二行  \n"} {
		if got := parseCommand(text, false); got != (commandAction{Input: text}) {
			t.Errorf("parseCommand(%q) = %+v", text, got)
		}
	}
}

func TestImageDownloadDiagnostics(t *testing.T) {
	const secret = "private-signature"
	cdn := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, "http://example.invalid/?private="+secret, http.StatusFound)
			return
		}
		w.Header().Set("x-oss-request-id", "oss-123")
		w.Header().Set("Content-Type", "application/xml;secret="+secret)
		http.Error(w, secret, http.StatusForbidden)
	}))
	defer cdn.Close()

	for _, tc := range []struct {
		name, stage string
		status      int
	}{
		{"token", "IMAGE_TOKEN_FAILED", 401},
		{"exchange", "IMAGE_LINK_EXCHANGE_FAILED", 400},
		{"invalid", "IMAGE_URL_INVALID", 0},
		{"scheme", "IMAGE_URL_SCHEME_REJECTED", 0},
		{"redirect", "IMAGE_REDIRECT_REJECTED", 302},
		{"cdn", "IMAGE_DOWNLOAD_HTTP_FAILED", 403},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/v1.0/oauth2/accessToken" && tc.name != "token" {
					_, _ = io.WriteString(w, `{"accessToken":"private-token"}`)
					return
				}
				switch tc.name {
				case "token", "exchange":
					w.Header().Set("x-acs-request-id", "request-123")
					w.WriteHeader(tc.status)
					_ = json.NewEncoder(w).Encode(map[string]string{"code": "invalidParameter.robotCode.auth", "message": secret})
				default:
					link := strings.Replace(cdn.URL, "https:", "http:", 1) + "/" + tc.name + "?Signature=" + secret
					if tc.name == "invalid" {
						link = "://" + secret
					}
					if tc.name == "scheme" {
						link = "ftp://example.invalid/?Signature=" + secret
					}
					_ = json.NewEncoder(w).Encode(map[string]string{"downloadUrl": link})
				}
			}))
			defer api.Close()
			tr := NewTransport()
			tr.Base = api.URL
			tr.HTTP.Transport = cdn.Client().Transport
			var d attachmentTrace
			_, err := tr.download(t.Context(), credential{Secret: "private-credential"}, "private-code", &d)
			if err == nil || d.stage != tc.stage {
				t.Fatalf("stage %s", d.stage)
			}
			var out bytes.Buffer
			d.warn(slog.New(slog.NewJSONHandler(&out, nil)), bot{ID: 4}, incoming{ID: 5, Mode: "workspace_upload"}, attachmentPart{ID: 6, Code: "private-code"}, time.Now(), err)
			var entry map[string]any
			if err := json.Unmarshal(out.Bytes(), &entry); err != nil {
				t.Fatal(err)
			}
			if strings.Contains(out.String(), "private") || entry["error_code"] != tc.stage || entry["part_id"] != float64(6) {
				t.Fatalf("unsafe or incorrect log for %s", tc.name)
			}
			apiStatus, downloadStatus := http.StatusOK, tc.status
			if tc.name == "exchange" || tc.name == "token" {
				apiStatus, downloadStatus = tc.status, 0
			}
			if entry["api_http_status"] != float64(apiStatus) || entry["download_http_status"] != float64(downloadStatus) {
				t.Fatal("lost HTTP status")
			}
			if (tc.name == "exchange" || tc.name == "token") && (entry["provider_code"] != "invalidParameter.robotCode.auth" || entry["api_request_id"] != "request-123") {
				t.Fatal("missing provider facts")
			}
			if tc.name == "cdn" && (entry["https_upgraded"] != true || entry["download_request_id"] != "oss-123") {
				t.Fatal("missing download facts")
			}
		})
	}
}

func TestImageReadDiagnostics(t *testing.T) {
	r := &attachmentBodyReader{Reader: io.MultiReader(strings.NewReader("1234"), iotest.ErrReader(io.ErrUnexpectedEOF))}
	if _, err := io.ReadAll(r); !errors.Is(err, io.ErrUnexpectedEOF) || r.failure.Load() == nil || !errors.Is(*r.failure.Load(), io.ErrUnexpectedEOF) {
		t.Fatal("lost image read failure")
	}
	if mediaTypeForLog("image/png; token=private") != "image/png" || mediaTypeForLog("application/private") != "other" || boundedID("code/with?secret") != "" {
		t.Fatal("unbounded diagnostics")
	}
}
