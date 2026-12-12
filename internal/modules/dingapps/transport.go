package dingapps

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/gorilla/websocket"
)

const topic = "/v1.0/im/bot/messages/get"

type Transport struct {
	Base   string
	HTTP   *http.Client
	Dialer *websocket.Dialer
}

func NewTransport() *Transport {
	return &Transport{Base: "https://api.dingtalk.com", HTTP: &http.Client{Timeout: 20 * time.Second, CheckRedirect: func(r *http.Request, via []*http.Request) error {
		if len(via) >= 10 || r.URL.Scheme != "https" || via[0].Method != http.MethodGet {
			return http.ErrUseLastResponse
		}
		return nil
	}}, Dialer: websocket.DefaultDialer}
}

type apiMetadata struct {
	Status    int
	Code      string
	RequestID string
}

// Only these bounded identifier fields from an API failure are diagnostic data.
var diagnosticID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

func boundedID(s string) string {
	if diagnosticID.MatchString(s) {
		return s
	}
	return ""
}

func (t *Transport) post(ctx context.Context, path, token string, body, out any) (apiMetadata, error) {
	var meta apiMetadata
	b, e := json.Marshal(body)
	if e != nil {
		return meta, e
	}
	r, e := http.NewRequestWithContext(ctx, "POST", t.Base+path, bytes.NewReader(b))
	if e != nil {
		return meta, e
	}
	r.Header.Set("Content-Type", "application/json")
	if token != "" {
		r.Header.Set("x-acs-dingtalk-access-token", token)
	}
	resp, e := t.HTTP.Do(r)
	if e != nil {
		return meta, e
	}
	defer func() { _ = resp.Body.Close() }()
	meta.Status = resp.StatusCode
	meta.RequestID = boundedID(resp.Header.Get("x-acs-request-id"))
	if resp.StatusCode/100 != 2 {
		var detail struct{ Code, RequestID string }
		if json.NewDecoder(io.LimitReader(resp.Body, 8<<10)).Decode(&detail) == nil {
			meta.Code = boundedID(detail.Code)
			if meta.RequestID == "" {
				meta.RequestID = boundedID(detail.RequestID)
			}
		}
		return meta, fmt.Errorf("DingTalk API returned HTTP %d", meta.Status)
	}
	return meta, json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(out)
}

type credential struct{ Client, Secret, Robot string }

func (t *Transport) token(ctx context.Context, c credential) (string, apiMetadata, error) {
	var v struct{ AccessToken string }
	meta, e := t.post(ctx, "/v1.0/oauth2/accessToken", "", map[string]string{"appKey": c.Client, "appSecret": c.Secret}, &v)
	if e == nil && v.AccessToken == "" {
		e = errors.New("empty access token")
	}
	return v.AccessToken, meta, e
}

var (
	markdownBlock    = regexp.MustCompile(`^(?:[#>]|[-+*][ \t]|[0-9]+[.)][ \t]|~{3}|-{3,}$)`)
	markdownEmphasis = regexp.MustCompile(`\*\*|__|\*[^*]+\*|_[^_]+_`)
	markdownTableRow = regexp.MustCompile(`\|.*\||[ \t]\|[ \t]`)
)

// A single recognizable marker is enough, even in incomplete Markdown.
func hasMarkdown(body string) bool {
	for line := range strings.SplitSeq(body, "\n") {
		line = strings.TrimSpace(line)
		if markdownBlock.MatchString(line) || strings.ContainsRune(line, '`') ||
			strings.Contains(line, "](") || markdownEmphasis.MatchString(line) || markdownTableRow.MatchString(line) {
			return true
		}
	}
	return false
}

func (t *Transport) send(ctx context.Context, c credential, token, chat, target string, reply outgoing) (string, string) {
	p := "/v1.0/robot/groupMessages/send"
	key := "sampleText"
	param := map[string]string{"content": reply.Body}
	if reply.Kind == "answer" && hasMarkdown(reply.Body) {
		key = "sampleMarkdown"
		param = map[string]string{"title": "助手回复", "text": reply.Body}
	}
	msg, _ := json.Marshal(param)
	data := map[string]any{"msgKey": key, "msgParam": string(msg), "robotCode": c.Robot}
	if chat == "group" {
		data["openConversationId"] = target
	} else {
		p = "/v1.0/robot/oToMessages/batchSend"
		data["userIds"] = []string{target}
	}
	var v struct {
		ProcessQueryKey                               string
		InvalidStaffIdList, FlowControlledStaffIdList []string
	}
	meta, e := t.post(ctx, p, token, data, &v)
	switch {
	case e != nil && (meta.Status == 429 || meta.Code == "too.many.group" || meta.Code == "too.many.people" || meta.Code == "send.byToken.tooFast"):
		return "retry", "RATE_LIMITED"
	case e != nil && meta.Status >= 400 && meta.Status < 500:
		return "failed", "DINGTALK_REJECTED"
	case e != nil:
		return "unknown", "SEND_UNCONFIRMED"
	case len(v.InvalidStaffIdList) > 0:
		return "failed", "INVALID_RECIPIENT"
	case len(v.FlowControlledStaffIdList) > 0:
		return "retry", "RATE_LIMITED"
	case v.ProcessQueryKey == "":
		return "unknown", "RECEIPT_MISSING"
	}
	return "accepted", v.ProcessQueryKey
}
func (t *Transport) download(ctx context.Context, c credential, code string, trace *attachmentTrace) (*http.Response, error) {
	trace.stage = "IMAGE_TOKEN_FAILED"
	token, meta, err := t.token(ctx, c)
	trace.api = meta
	if err != nil {
		return nil, err
	}
	trace.stage = "IMAGE_LINK_EXCHANGE_FAILED"
	var link struct {
		DownloadURL string `json:"downloadUrl"`
	}
	if trace.api, err = t.post(ctx, "/v1.0/robot/messageFiles/download", token, map[string]string{"robotCode": c.Robot, "downloadCode": code}, &link); err != nil {
		return nil, err
	}

	trace.stage = "IMAGE_URL_INVALID"
	u, err := url.Parse(link.DownloadURL)
	if err != nil || u.Hostname() == "" || u.User != nil {
		return nil, errors.New("invalid image URL")
	}
	// Keep the signed request target intact: never decode, sort or re-encode its query.
	switch u.Scheme {
	case "http", "https":
		trace.scheme = u.Scheme
	default:
		trace.scheme = "other"
		trace.stage = "IMAGE_URL_SCHEME_REJECTED"
		return nil, errors.New("unsupported image URL scheme")
	}
	secureURL := "https" + link.DownloadURL[len(u.Scheme):]
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, secureURL, nil)
	if err != nil {
		return nil, err
	}
	trace.stage = "IMAGE_DOWNLOAD_FAILED"
	client := *t.HTTP
	client.Timeout = 2 * time.Minute
	res, err := client.Do(r)
	if err != nil {
		return nil, err
	}
	trace.status = res.StatusCode
	trace.requestID = boundedID(res.Header.Get("x-oss-request-id"))
	trace.declared = mediaTypeForLog(res.Header.Get("Content-Type"))
	if res.StatusCode != http.StatusOK {
		_ = res.Body.Close()
		trace.stage = "IMAGE_DOWNLOAD_HTTP_FAILED"
		if res.StatusCode/100 == 3 {
			trace.stage = "IMAGE_REDIRECT_REJECTED"
		}
		return nil, fmt.Errorf("image download returned HTTP %d", res.StatusCode)
	}
	return res, nil
}

type part struct{ Text, Type, PictureDownloadCode, DownloadCode string }
type message struct {
	SenderNick        string      `json:"senderNick"`
	CreateAt          json.Number `json:"createAt"`
	MsgID             string      `json:"msgId"`
	MsgType           string      `json:"msgtype"`
	RobotCode         string      `json:"robotCode"`
	ConversationID    string      `json:"conversationId"`
	ConversationType  string      `json:"conversationType"`
	ConversationTitle string      `json:"conversationTitle"`
	SenderStaffID     string      `json:"senderStaffId"`
	SenderCorpID      string      `json:"senderCorpId"`
	ChatbotCorpID     string      `json:"chatbotCorpId"`
	ChatbotUserID     string      `json:"chatbotUserId"`
	AtUsers           []struct {
		DingtalkID string `json:"dingtalkId"`
	} `json:"atUsers"`
	Text    struct{ Content string } `json:"text"`
	Content struct {
		PictureDownloadCode, DownloadCode string
		FileName, VideoType, Recognition  string
		RichText                          []part
	} `json:"content"`
}

func (m message) content() (string, []string, bool) {
	codes := []string{}
	var body strings.Builder
	// DingTalk may include a leading text segment for the group mention.
	// Remove it only when the callback identifies the bot as the sole mentioned user.
	addressed := m.ConversationType == "2" && m.ChatbotUserID != "" && len(m.AtUsers) == 1 && m.AtUsers[0].DingtalkID == m.ChatbotUserID
	switch m.MsgType {
	case "text":
		body.WriteString(m.Text.Content)
	case "file", "audio", "video":
		if m.ConversationType != "1" {
			return "", nil, false
		}
		codes = append(codes, m.Content.DownloadCode)
		if m.MsgType == "audio" {
			body.WriteString(m.Content.Recognition)
		}
	case "picture":
		codes = append(codes, firstCode(m.Content.DownloadCode, m.Content.PictureDownloadCode))
	case "richText":
		for n, p := range m.Content.RichText {
			if n == 0 && addressed && len(m.Content.RichText) > 1 && strings.HasPrefix(strings.TrimSpace(p.Text), "@") && !strings.ContainsFunc(strings.TrimSpace(p.Text), unicode.IsSpace) {
				continue
			}
			if p.Type == "picture" {
				codes = append(codes, firstCode(p.DownloadCode, p.PictureDownloadCode))
			} else {
				body.WriteString(p.Text)
			}
		}
	default:
		return "", nil, false
	}
	for _, p := range codes {
		if p == "" || len(p) > 8192 {
			return "", nil, false
		}
	}
	text := strings.TrimLeftFunc(body.String(), unicode.IsSpace)
	if addressed && strings.HasPrefix(text, "@") {
		if split := strings.IndexFunc(text, unicode.IsSpace); split >= 0 {
			afterMention := strings.TrimLeftFunc(text[split:], unicode.IsSpace)
			if strings.HasPrefix(afterMention, "/") {
				text = afterMention
			}
		}
	}
	// A slash-prefixed message may be a literal path or multiline assistant input.
	if !strings.HasPrefix(text, "/") {
		text = strings.TrimRightFunc(text, unicode.IsSpace)
	}
	return text, codes, len(codes) <= 10 && body.Len() <= 32<<10 && (len(text) > 0 || len(codes) > 0)
}
func firstCode(code, alt string) string {
	if code != "" {
		return code
	}
	return alt
}

func (t *Transport) stream(ctx context.Context, c credential, online func() error, receive func(message) error) error {
	var gw struct{ Endpoint, Ticket string }
	if _, e := t.post(ctx, "/v1.0/gateway/connections/open", "", map[string]any{"clientId": c.Client, "clientSecret": c.Secret, "subscriptions": []map[string]string{{"type": "CALLBACK", "topic": topic}}, "ua": "AntSpace"}, &gw); e != nil {
		return e
	}
	u, e := url.Parse(gw.Endpoint)
	if e != nil || gw.Ticket == "" || u.Host == "" || (u.Scheme != "wss" && !strings.HasPrefix(t.Base, "http://127.0.0.1:")) {
		return errors.New("invalid stream endpoint")
	}
	q := u.Query()
	q.Set("ticket", gw.Ticket)
	u.RawQuery = q.Encode()
	conn, resp, e := t.Dialer.DialContext(ctx, u.String(), nil)
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	if e != nil {
		return e
	}
	defer func() { _ = conn.Close() }()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	conn.SetReadLimit(2 << 20)
	if e = online(); e != nil {
		return e
	}
	for {
		var f struct {
			Type, Data string
			Headers    map[string]string
		}
		if e = conn.SetReadDeadline(time.Now().Add(2 * time.Minute)); e != nil {
			return e
		}
		if e = conn.ReadJSON(&f); e != nil {
			return e
		}
		data := "{}"
		status := 200
		switch {
		case f.Type == "SYSTEM" && f.Headers["topic"] == "disconnect":
			return nil
		case f.Type == "SYSTEM" && f.Headers["topic"] == "ping":
			data = f.Data
		case f.Type == "CALLBACK" && f.Headers["topic"] == topic:
			var m message
			if json.Unmarshal([]byte(f.Data), &m) != nil {
				status = 400
			} else if receive(m) != nil {
				status = 500
			}
		default:
			continue
		}
		if e = conn.SetWriteDeadline(time.Now().Add(5 * time.Second)); e != nil {
			return e
		}
		if e = conn.WriteJSON(map[string]any{"code": status, "headers": map[string]string{"messageId": f.Headers["messageId"], "contentType": "application/json"}, "message": http.StatusText(status), "data": data}); e != nil {
			return e
		}
	}
}
