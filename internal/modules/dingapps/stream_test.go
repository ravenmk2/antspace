package dingapps

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/open-dingtalk/dingtalk-stream-sdk-go/payload"
)

func testStream(t *testing.T, idle time.Duration, receive func(context.Context, message) error) (func() *websocket.Conn, func(string), context.CancelFunc) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	sockets := make(chan *websocket.Conn, 2)
	statuses := make(chan string, 8)
	mux := http.NewServeMux()
	api := httptest.NewServer(mux)
	mux.HandleFunc("/v1.0/gateway/connections/open", func(w http.ResponseWriter, r *http.Request) {
		var req payload.ConnectionEndpointRequest
		if json.NewDecoder(r.Body).Decode(&req) != nil || req.ClientId != "test" || req.ClientSecret != "secret" {
			t.Error("invalid credentials")
		}
		found := false
		for _, sub := range req.Subscriptions {
			if sub.Type == "CALLBACK" && sub.Topic == "/v1.0/im/bot/messages/get" {
				found = true
			}
		}
		if !found {
			t.Error("missing bot subscription")
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"endpoint": "ws" + strings.TrimPrefix(api.URL, "http") + "/ws", "ticket": "a+b/c="})
	})
	mux.HandleFunc("/ws", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("ticket") != "a+b/c=" {
			t.Error("ticket was not preserved")
		}
		var u websocket.Upgrader
		conn, err := u.Upgrade(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		select {
		case sockets <- conn:
		case <-ctx.Done():
			_ = conn.Close()
		}
	})
	tr := NewTransport()
	tr.Base, tr.keepAlive = api.URL, idle
	stream := tr.newStream(credential{Client: "test", Secret: "secret"}, func(value, code string) error {
		select {
		case statuses <- value + code:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}, receive)
	done := make(chan struct{})
	go func() { defer close(done); stream.run(ctx) }()
	t.Cleanup(func() {
		cancel()
		<-done
		api.Close()
		close(sockets)
		for conn := range sockets {
			_ = conn.Close()
		}
	})
	expect := func(want string) {
		t.Helper()
		select {
		case got := <-statuses:
			if got != want {
				t.Fatalf("got %s, want %s", got, want)
			}
		case <-ctx.Done():
			t.Fatalf("missing %s", want)
		}
	}
	return func() *websocket.Conn {
		t.Helper()
		expect("online")
		select {
		case conn := <-sockets:
			t.Cleanup(func() { cancel(); _ = conn.Close() })
			deadline, _ := ctx.Deadline()
			if err := conn.SetReadDeadline(deadline); err != nil {
				t.Fatal(err)
			}
			return conn
		case <-ctx.Done():
			t.Fatal("missing socket")
			return nil
		}
	}, expect, cancel
}

func sendFrame(t *testing.T, conn *websocket.Conn, id, data string) {
	t.Helper()
	kind, topic := "CALLBACK", payload.BotMessageCallbackTopic
	if id == "ping" || id == "disconnect" {
		kind, topic = "SYSTEM", id
	}
	if err := conn.WriteJSON(payload.DataFrame{Type: kind, Headers: payload.DataFrameHeader{"topic": topic, "messageId": id}, Data: data}); err != nil {
		t.Fatal(err)
	}
}

func expectAck(t *testing.T, conn *websocket.Conn, id string, code int) {
	t.Helper()
	var ack payload.DataFrameResponse
	if err := conn.ReadJSON(&ack); err != nil {
		t.Fatal(err)
	}
	if ack.Headers["messageId"] != id || ack.Code != code || ack.Headers["contentType"] != "application/json" || (id == "ping" && ack.Data != "echo") || strings.Contains(ack.Message, "private") {
		t.Fatalf("unexpected ACK %+v", ack)
	}
}

func TestStreamOrdersCallbacksAndConfirmsTransactionResult(t *testing.T) {
	received := make(chan string, 3)
	release := make(chan struct{})
	next, expect, cancel := testStream(t, time.Minute, func(ctx context.Context, m message) error {
		received <- m.MsgID
		if m.MsgID == "first" {
			select {
			case <-release:
				return errors.New("private database error")
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		return nil
	})
	conn := next()
	sendFrame(t, conn, "1", `{"msgId":"first"}`)
	sendFrame(t, conn, "2", `{"msgId":"second"}`)
	select {
	case id := <-received:
		if id != "first" {
			t.Fatalf("callback out of order: %s", id)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("first callback missing")
	}
	close(release)
	expectAck(t, conn, "1", 500)
	expectAck(t, conn, "2", 200)
	if id := <-received; id != "second" {
		t.Fatalf("second callback: %s", id)
	}
	sendFrame(t, conn, "bad", "{")
	expectAck(t, conn, "bad", 400)
	sendFrame(t, conn, "ping", "echo")
	expectAck(t, conn, "ping", 200)
	sendFrame(t, conn, "disconnect", "{}")
	expectAck(t, conn, "disconnect", 200)
	expect("reconnectingSTREAM_DISCONNECTED")
	conn = next()
	sendFrame(t, conn, "3", `{"msgId":"third"}`)
	expectAck(t, conn, "3", 200)
	cancel()
	if _, _, err := conn.ReadMessage(); err == nil {
		t.Fatal("socket still receiving after lease cancellation")
	}
}

func TestStreamIdleHeartbeatAndMissingPong(t *testing.T) {
	next, expect, _ := testStream(t, 50*time.Millisecond, func(context.Context, message) error { return nil })
	conn := next()
	pings := 0
	conn.SetPingHandler(func(data string) error {
		pings++
		if pings > 2 {
			return nil
		}
		if err := conn.WriteControl(websocket.PongMessage, []byte(data), time.Now().Add(time.Second)); err != nil {
			return err
		}
		if pings == 2 {
			sendFrame(t, conn, "idle", `{"msgId":"idle"}`)
		}
		return nil
	})
	expectAck(t, conn, "idle", 200)
	if _, _, err := conn.ReadMessage(); err == nil || pings != 3 {
		t.Fatalf("expected closure on missed pong, pings=%d err=%v", pings, err)
	}
	expect("reconnectingSTREAM_PONG_TIMEOUT")
	conn = next()
	sendFrame(t, conn, "back", `{"msgId":"back"}`)
	expectAck(t, conn, "back", 200)
}
