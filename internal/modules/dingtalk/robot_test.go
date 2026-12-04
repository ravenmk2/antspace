package dingtalk

import (
	"encoding/json"
	"net/url"
	"testing"
	"time"
)

func TestRobotResultDoesNotTreatHTTP200AsAcceptance(t *testing.T) {
	for _, v := range []struct {
		status     int
		body, want string
	}{{200, `{"errcode":0}`, "accepted"}, {200, `{"errcode":310000,"errmsg":"secret=must-not-escape"}`, "rejected"}, {500, `{"errcode":0}`, "rejected"}, {200, `{}`, "unknown"}, {200, `{"errcode":"0"}`, "unknown"}, {200, `bad`, "unknown"}} {
		d := robotResult(v.status, []byte(v.body))
		if d.Status != v.want {
			t.Fatalf("unexpected %s", d.Status)
		}
		if d.Reason == "secret=must-not-escape" {
			t.Fatal("raw response leaked")
		}
	}
}
func TestSignatureBindsSecretAndTimestamp(t *testing.T) {
	a := signature("SECtest", "1577262236757")
	if a == signature("SECother", "1577262236757") || a == signature("SECtest", "1577262236758") || a != signature("SECtest", "1577262236757") {
		t.Fatal("unstable or unbound signature")
	}
}

func TestWebhookURLWithOptionalSignature(t *testing.T) {
	const token = "token-for-test-12345"
	const secret = "SECabcdefghijklmnop"
	now := time.UnixMilli(1577262236757)
	unsigned := Authentication{Token: token}
	if got := webhookURL(unsigned, now); got != "https://oapi.dingtalk.com/robot/send?access_token="+token {
		t.Fatal("unsigned webhook should only include the token")
	}
	signed, err := url.Parse(webhookURL(Authentication{Token: token, Secret: secret}, now))
	if err != nil {
		t.Fatal(err)
	}
	query := signed.Query()
	if query.Get("access_token") != token || query.Get("timestamp") != "1577262236757" || query.Get("sign") != signature(secret, "1577262236757") {
		t.Fatal("signed webhook credentials do not match")
	}
}

func TestRobotPayloadPreservesUserContent(t *testing.T) {
	for _, format := range []string{"text", "markdown"} {
		input := TestInput{Format: format, Title: "标题", Body: "原始正文\n第二行"}
		raw, err := robotPayload(input)
		if err != nil {
			t.Fatal(err)
		}
		var payload map[string]json.RawMessage
		if err := json.Unmarshal(raw, &payload); err != nil {
			t.Fatal(err)
		}
		var message map[string]string
		if err := json.Unmarshal(payload[format], &message); err != nil {
			t.Fatal(err)
		}
		key := "content"
		if format == "markdown" {
			key = "text"
			if message["title"] != input.Title {
				t.Fatal("title changed")
			}
		}
		if message[key] != input.Body {
			t.Fatalf("body changed: %q", message[key])
		}
	}
}
