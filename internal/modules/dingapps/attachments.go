package dingapps

import (
	"bytes"
	"encoding/json"
	"fmt"
	"mime"
	"net/http"
	"path"
	"strings"
	"time"
	"unicode"

	"github.com/ravenmk2/antspace/internal/agentcore"
)

func (m message) inputContext(chat string) []agentcore.ContextField {
	fields := []agentcore.ContextField{{Label: "Channel", Value: "DingTalk"}, {Label: "Conversation type", Value: chat}}
	add := func(key, value string) {
		if value != "" {
			fields = append(fields, agentcore.ContextField{Label: key, Value: value})
		}
	}
	if chat == "group" {
		add("Group name", clipName(m.ConversationTitle))
	}
	add("Sender name", clipName(m.SenderNick))
	add("Sender staff ID", m.SenderStaffID)
	if ms, err := m.CreateAt.Int64(); err == nil && ms > 0 && ms < 253402300800000 {
		add("Message time", time.UnixMilli(ms).UTC().Format(time.RFC3339Nano))
	}
	add("Message type", m.MsgType)
	if m.MsgType == "audio" && strings.TrimSpace(m.Content.Recognition) != "" {
		add("Input text source", "speech recognition")
	}
	return fields
}

func clipName(s string) string {
	if len(s) <= 255 {
		return s
	}
	r := []rune(s)
	return string(r[:min(len(r), 255)])
}

type attachmentMeta struct {
	Kind      string `json:"kind"`
	Filename  string `json:"filename,omitempty"`
	VideoType string `json:"video_type,omitempty"`
	Mode      string `json:"delivery_mode"`
}

func (m message) attachmentMeta(imageMode string) attachmentMeta {
	meta := attachmentMeta{Kind: m.MsgType, Mode: "workspace_upload"}
	switch m.MsgType {
	case "richText", "picture":
		meta.Kind = "picture"
		meta.Mode = imageMode
	case "file":
		name := strings.TrimSpace(m.Content.FileName)
		if len(name) <= 255 && !strings.HasPrefix(name, ".") && !strings.ContainsAny(name, `/\:`) && strings.IndexFunc(name, unicode.IsControl) < 0 {
			meta.Filename = name
		}
	case "video":
		switch t := strings.ToLower(m.Content.VideoType); t {
		case "mp4", "mov", "webm", "mkv", "avi", "3gp":
			meta.VideoType = t
		}
	}
	return meta
}

func (p *attachmentPart) resolveMeta(legacyMode string) error {
	if len(p.RawMeta) == 0 {
		p.meta = attachmentMeta{Kind: "picture", Mode: legacyMode}
		return nil
	}
	return json.Unmarshal(p.RawMeta, &p.meta)
}

func (p attachmentPart) filename(inbox uint64, head []byte, header string) string {
	base := fmt.Sprintf("dingtalk-%d-%d", inbox, p.Ordinal+1)
	switch p.meta.Kind {
	case "file":
		if p.meta.Filename != "" && path.Base(p.meta.Filename) == p.meta.Filename {
			return p.meta.Filename
		}
		return base + ".file"
	case "picture":
		ext := map[string]string{"image/png": ".png", "image/jpeg": ".jpg", "image/webp": ".webp"}[http.DetectContentType(head)]
		if ext == "" {
			return ""
		}
		return base + ext
	case "audio", "video":
		ext := mediaExtension(head, header)
		if ext == "" && p.meta.VideoType != "" {
			ext = "." + p.meta.VideoType
		}
		if ext == "" {
			ext = ".file"
		}
		return base + ext
	default:
		return ""
	}
}

func mediaExtension(head []byte, header string) string {
	switch {
	case bytes.HasPrefix(head, []byte("#!AMR-WB")):
		return ".awb"
	case bytes.HasPrefix(head, []byte("#!AMR")):
		return ".amr"
	case bytes.HasPrefix(head, []byte("fLaC")):
		return ".flac"
	case len(head) >= 2 && head[0] == 0xff && head[1]&0xf6 == 0xf0:
		return ".aac"
	}
	declared, _, _ := mime.ParseMediaType(header)
	for _, typ := range []string{http.DetectContentType(head), declared} {
		switch typ {
		case "audio/amr":
			return ".amr"
		case "audio/aac":
			return ".aac"
		case "audio/mpeg":
			return ".mp3"
		case "audio/mp4", "audio/x-m4a":
			return ".m4a"
		case "audio/ogg", "application/ogg":
			return ".ogg"
		case "audio/wav", "audio/wave", "audio/x-wav":
			return ".wav"
		case "video/mp4":
			return ".mp4"
		case "audio/webm", "video/webm":
			return ".webm"
		case "video/quicktime":
			return ".mov"
		case "video/avi", "video/x-msvideo":
			return ".avi"
		}
	}
	return ""
}
