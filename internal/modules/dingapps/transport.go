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

type apiFailure struct{ Status int }

func (e apiFailure) Error() string { return fmt.Sprintf("dingtalk HTTP %d", e.Status) }
func (t *Transport) post(ctx context.Context, path, token string, body, out any) error {
	b, e := json.Marshal(body)
	if e != nil {
		return e
	}
	r, e := http.NewRequestWithContext(ctx, "POST", t.Base+path, bytes.NewReader(b))
	if e != nil {
		return e
	}
	r.Header.Set("Content-Type", "application/json")
	if token != "" {
		r.Header.Set("x-acs-dingtalk-access-token", token)
	}
	resp, e := t.HTTP.Do(r)
	if e != nil {
		return e
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode/100 != 2 {
		return apiFailure{resp.StatusCode}
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(out)
}

type credential struct{ Client, Secret, Robot string }

func (t *Transport) token(ctx context.Context, c credential) (string, error) {
	var v struct{ AccessToken string }
	e := t.post(ctx, "/v1.0/oauth2/accessToken", "", map[string]string{"appKey": c.Client, "appSecret": c.Secret}, &v)
	if e == nil && v.AccessToken == "" {
		e = errors.New("empty access token")
	}
	return v.AccessToken, e
}
func (t *Transport) send(ctx context.Context, c credential, token, chat, target, body string) (string, string) {
	p := "/v1.0/robot/groupMessages/send"
	msg, _ := json.Marshal(map[string]string{"content": body})
	data := map[string]any{"msgKey": "sampleText", "msgParam": string(msg), "robotCode": c.Robot}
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
	e := t.post(ctx, p, token, data, &v)
	var f apiFailure
	switch {
	case errors.As(e, &f) && f.Status == 429:
		return "retry", "RATE_LIMITED"
	case errors.As(e, &f) && f.Status >= 400 && f.Status < 500:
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
func (t *Transport) download(ctx context.Context, c credential, code string) (io.ReadCloser, error) {
	token, e := t.token(ctx, c)
	if e != nil {
		return nil, e
	}
	var v struct{ DownloadUrl string }
	if e = t.post(ctx, "/v1.0/robot/messageFiles/download", token, map[string]string{"robotCode": c.Robot, "downloadCode": code}, &v); e != nil {
		return nil, e
	}
	u, e := url.Parse(v.DownloadUrl)
	if e != nil || u.Scheme != "https" || u.Host == "" {
		return nil, errors.New("invalid download response")
	}
	r, e := http.NewRequestWithContext(ctx, "GET", u.String(), nil)
	if e != nil {
		return nil, e
	}
	res, e := t.HTTP.Do(r)
	if e != nil {
		return nil, e
	}
	if res.StatusCode != 200 {
		_ = res.Body.Close()
		return nil, apiFailure{res.StatusCode}
	}
	return res.Body, nil
}

type part struct{ Text, Type, PictureDownloadCode, DownloadCode string }
type message struct {
	MsgID             string `json:"msgId"`
	MsgType           string `json:"msgtype"`
	RobotCode         string `json:"robotCode"`
	ConversationID    string `json:"conversationId"`
	ConversationType  string `json:"conversationType"`
	ConversationTitle string `json:"conversationTitle"`
	SenderStaffID     string `json:"senderStaffId"`
	SenderCorpID      string `json:"senderCorpId"`
	ChatbotCorpID     string `json:"chatbotCorpId"`
	ChatbotUserID     string `json:"chatbotUserId"`
	AtUsers           []struct {
		DingtalkID string `json:"dingtalkId"`
	} `json:"atUsers"`
	Text    struct{ Content string } `json:"text"`
	Content struct {
		PictureDownloadCode, DownloadCode string
		RichText                          []part
	} `json:"content"`
}

func (m message) content() (string, []string, bool) {
	pics := []string{}
	var body strings.Builder
	// DingTalk may include a leading text segment for the group mention.
	// Remove it only when the callback identifies the bot as the sole mentioned user.
	addressed := m.ConversationType == "2" && m.ChatbotUserID != "" && len(m.AtUsers) == 1 && m.AtUsers[0].DingtalkID == m.ChatbotUserID
	switch m.MsgType {
	case "text":
		body.WriteString(m.Text.Content)
	case "picture":
		pics = append(pics, firstCode(m.Content.DownloadCode, m.Content.PictureDownloadCode))
	case "richText":
		for n, p := range m.Content.RichText {
			if n == 0 && addressed && len(m.Content.RichText) > 1 && strings.HasPrefix(strings.TrimSpace(p.Text), "@") && !strings.ContainsFunc(strings.TrimSpace(p.Text), unicode.IsSpace) {
				continue
			}
			if p.Type == "picture" {
				pics = append(pics, firstCode(p.DownloadCode, p.PictureDownloadCode))
			} else {
				body.WriteString(p.Text)
			}
		}
	default:
		return "", nil, false
	}
	for _, p := range pics {
		if p == "" || len(p) > 8192 {
			return "", nil, false
		}
	}
	text := strings.TrimSpace(body.String())
	if addressed && strings.HasPrefix(text, "@") {
		if split := strings.IndexFunc(text, unicode.IsSpace); split >= 0 && strings.HasPrefix(strings.TrimSpace(text[split:]), "/") {
			text = strings.TrimSpace(text[split:])
		}
	}
	return text, pics, len(pics) <= 10 && body.Len() <= 32<<10 && (len(text) > 0 || len(pics) > 0)
}
func firstCode(code, alt string) string {
	if code != "" {
		return code
	}
	return alt
}

func (t *Transport) stream(ctx context.Context, c credential, online func() error, receive func(message) error) error {
	var gw struct{ Endpoint, Ticket string }
	if e := t.post(ctx, "/v1.0/gateway/connections/open", "", map[string]any{"clientId": c.Client, "clientSecret": c.Secret, "subscriptions": []map[string]string{{"type": "CALLBACK", "topic": topic}}, "ua": "AntSpace"}, &gw); e != nil {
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
