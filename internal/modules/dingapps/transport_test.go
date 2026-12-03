package dingapps

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestSendOutcomes(t *testing.T) {
	for _, tc := range []struct {
		name             string
		http             int
		response, status string
	}{
		{"accepted", 200, `{"processQueryKey":"receipt"}`, "accepted"},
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
			status, _ := transport.send(t.Context(), credential{Robot: "bot"}, "token", "direct", "user", "text")
			if status != tc.status {
				t.Fatalf("got %q, want %q", status, tc.status)
			}
		})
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
	if cmd := parseCommand("/newer hello", false); cmd.Name != "unknown" {
		t.Fatal(cmd)
	}
}
