package dingapps

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestDirectAttachments(t *testing.T) {
	for _, tc := range []struct{ kind, filename, head, videoType, want string }{
		{"file", "报价单.xlsx", "binary", "", "报价单.xlsx"},
		{"file", "../escaped", "x", "", "dingtalk-7-1.file"},
		{"file", `..\escaped`, "x", "", "dingtalk-7-1.file"},
		{"file", ".profile", "x", "", "dingtalk-7-1.file"},
		{"audio", "", "#!AMR\n", "", "dingtalk-7-1.amr"},
		{"video", "", "bytes", "MP4", "dingtalk-7-1.mp4"},
		{"video", "", "bytes", "../out", "dingtalk-7-1.file"},
	} {
		m := message{MsgType: tc.kind, ConversationType: "1"}
		m.Content.FileName, m.Content.VideoType, m.Content.DownloadCode = tc.filename, tc.videoType, "private-code"
		if tc.kind == "audio" {
			m.Content.Recognition = " voice input "
		}
		text, codes, ok := m.content()
		if !ok || len(codes) != 1 || codes[0] != "private-code" || tc.kind == "audio" && text != "voice input" {
			t.Fatal(tc)
		}
		raw, err := json.Marshal(m.attachmentMeta("image_attachment"))
		p := attachmentPart{RawMeta: raw}
		if err != nil || strings.Contains(string(raw), "private-code") || p.resolveMeta("image_attachment") != nil || p.meta.Mode != "workspace_upload" || p.filename(7, []byte(tc.head), "") != tc.want {
			t.Fatal(tc, p.meta, err)
		}
		m.ConversationType = "2"
		if _, _, ok = m.content(); ok {
			t.Fatal("unexpected group download", tc)
		}
	}
	var old attachmentPart
	if err := old.resolveMeta("image_attachment"); err != nil || old.meta.Kind != "picture" || old.meta.Mode != "image_attachment" {
		t.Fatal(old.meta, err)
	}
}

func TestInputContextSnapshot(t *testing.T) {
	for _, ts := range []string{`1708327204136`, `"1708327204136"`} {
		var m message
		if err := json.Unmarshal([]byte(`{"msgtype":"audio","createAt":`+ts+`,"senderNick":"Alice","senderStaffId":"01","conversationTitle":"group-only","content":{"recognition":"Hello","downloadCode":"secret"}}`), &m); err != nil {
			t.Fatal(err)
		}
		b, err := json.Marshal(m.inputContext("direct"))
		s := string(b)
		if err != nil || !strings.Contains(s, "2024-02-19T") || !strings.Contains(s, "Alice") || !strings.Contains(s, "speech recognition") || strings.Contains(s, "group-only") || strings.Contains(s, "secret") {
			t.Fatal(s, err)
		}
	}
}
