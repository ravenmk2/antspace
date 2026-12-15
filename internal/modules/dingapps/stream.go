// Adapted from github.com/open-dingtalk/dingtalk-stream-sdk-go v0.9.2-beta.1,
// client/client.go. See LICENSE.dingtalk-stream-sdk-go.
// The public Start method launches unordered handlers and exposes no connection
// lifecycle callbacks. Keep the SDK's connection loop here with synchronous
// dispatch and lease-scoped status reporting. Recheck these hooks on SDK upgrades.
package dingapps

import (
	"context"
	"encoding/json"
	"math/rand/v2"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/gorilla/websocket"
	"github.com/open-dingtalk/dingtalk-stream-sdk-go/client"
	"github.com/open-dingtalk/dingtalk-stream-sdk-go/logger"
	"github.com/open-dingtalk/dingtalk-stream-sdk-go/payload"
	"github.com/open-dingtalk/dingtalk-stream-sdk-go/utils"
)

type streamClient struct {
	*client.StreamClient
	transport *Transport
	status    func(string, string) error
}

// The SDK lazily initializes its global no-op logger without synchronization.
// Do it before any bot starts. Never enable wire logs (credentials and tickets).
func init() { _ = logger.GetLogger() }

func (t *Transport) newStream(c credential, status func(string, string) error, receive func(context.Context, message) error) *streamClient {
	sdk := client.NewStreamClient(client.WithOpenApiHost(t.Base), client.WithAppCredential(client.NewAppCredentialConfig(c.Client, c.Secret)))
	sdk.RegisterCallbackRouter(payload.BotMessageCallbackTopic, func(ctx context.Context, f *payload.DataFrame) (*payload.DataFrameResponse, error) {
		var m message
		if err := json.Unmarshal([]byte(f.Data), &m); err != nil {
			return payload.NewDataFrameResponse(http.StatusBadRequest), nil
		}
		if err := receive(ctx, m); err != nil {
			return payload.NewDataFrameResponse(http.StatusInternalServerError), nil
		}
		return payload.NewSuccessDataFrameResponse(), nil
	})
	return &streamClient{StreamClient: sdk, transport: t, status: status}
}

// Run only one connection per lease. Reconnect after the previous reader and
// any transaction it admitted have finished, including on shutdown.
func (cli *streamClient) run(ctx context.Context) {
	defer cli.Close()
	const maxBackoff = 60 * time.Second
	const minBackoff = 3 * time.Second
	backoff := time.Duration(0)
	for ctx.Err() == nil {
		code, online := cli.start(ctx)
		if ctx.Err() != nil {
			return
		}
		_ = cli.status("reconnecting", code)
		// Retry the first loss of an established connection immediately.
		// A failed handshake or repeated short-lived connections must back off.
		if !online.IsZero() && time.Since(online) >= cli.transport.keepAlive {
			backoff = 0
		}
		if backoff == 0 {
			backoff = minBackoff
			if !online.IsZero() {
				continue
			}
		}
		jitter := rand.N(backoff / 5)
		if !pause(ctx, backoff+jitter) {
			return
		}
		backoff = min(maxBackoff, backoff*2)
	}
}

func (cli *streamClient) start(ctx context.Context) (string, time.Time) {
	endpoint, err := cli.GetConnectionEndpoint(ctx)
	if err != nil {
		return "STREAM_OPEN_FAILED", time.Time{}
	}
	u, err := url.Parse(endpoint.Endpoint)
	if err != nil || u.Host == "" || u.User != nil {
		return "STREAM_INVALID_ENDPOINT", time.Time{}
	}
	localTest := u.Scheme == "ws" && u.Hostname() == "127.0.0.1" && strings.HasPrefix(cli.transport.Base, "http://127.0.0.1:")
	if u.Scheme != "wss" && !localTest {
		return "STREAM_INVALID_ENDPOINT", time.Time{}
	}
	q := u.Query()
	q.Set("ticket", endpoint.Ticket)
	u.RawQuery = q.Encode()
	conn, resp, err := cli.transport.Dialer.DialContext(ctx, u.String(), nil)
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	if err != nil {
		return "STREAM_CONNECT_FAILED", time.Time{}
	}
	defer func() { _ = conn.Close() }()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	conn.SetReadLimit(2 << 20)
	if cli.status("online", "") != nil {
		return "STREAM_STATUS_FAILED", time.Time{}
	}
	online := time.Now()
	return cli.processConnection(ctx, conn, cli.transport.keepAlive), online
}

func (cli *streamClient) processConnection(ctx context.Context, conn *websocket.Conn, keepAliveIdle time.Duration) string {
	loopCtx, cancelLoop := context.WithCancel(ctx)
	// Buffered + non-blocking send: late/extra pongs must never block ReadMessage.
	pongReceived := make(chan struct{}, 1)
	conn.SetPongHandler(func(string) error {
		select {
		case pongReceived <- struct{}{}:
		default:
		}
		return nil
	})

	readChan := make(chan []byte)
	done := make(chan struct{})
	defer func() {
		cancelLoop()
		_ = conn.Close()
		<-done
	}()
	go func() {
		defer close(done)
		defer close(readChan)
		for {
			messageType, message, err := conn.ReadMessage()
			if err != nil {
				return
			}
			if messageType == websocket.TextMessage {
				select {
				case readChan <- message:
				case <-loopCtx.Done():
					return
				}
			}
		}
	}()
	const pingWait = 5 * time.Second
	waitingForPong := false
	timer := time.NewTimer(keepAliveIdle)
	defer timer.Stop()
	for {
		select {
		case msg, ok := <-readChan:
			if !ok {
				return "STREAM_READ_FAILED"
			}
			if code := cli.dispatch(ctx, conn, msg); code != "" {
				return code
			}
		case <-pongReceived:
			if !waitingForPong {
				continue
			}
		case <-timer.C:
			if waitingForPong {
				return "STREAM_PONG_TIMEOUT"
			}
			if err := conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(pingWait)); err != nil {
				return "STREAM_PING_FAILED"
			}
			waitingForPong = true
			timer.Reset(pingWait)
			continue
		case <-ctx.Done():
			return ""
		}
		// Either a Pong or a data frame proves the connection is still alive.
		waitingForPong = false
		timer.Reset(keepAliveIdle)
	}
}

func (cli *streamClient) dispatch(ctx context.Context, conn *websocket.Conn, rawData []byte) string {
	dataFrame, err := payload.DecodeDataFrame(rawData)
	if err != nil || dataFrame == nil || dataFrame.Headers == nil {
		return "STREAM_INVALID_FRAME"
	}
	var dataAck *payload.DataFrameResponse
	frameHandler, err := cli.GetHandler(dataFrame.Type, dataFrame.GetTopic())
	disconnect := dataFrame.Type == utils.SubscriptionTypeKSystem && dataFrame.GetTopic() == "disconnect"
	switch {
	case err != nil || frameHandler == nil:
		dataAck = payload.NewDataFrameResponse(payload.DataFrameResponseStatusCodeKHandlerNotFound)
	case !disconnect:
		dataAck, err = frameHandler(ctx, dataFrame)
		if err != nil {
			dataAck = payload.NewDataFrameResponse(http.StatusInternalServerError)
		}
	}
	if dataAck == nil {
		dataAck = payload.NewSuccessDataFrameResponse()
	}

	if dataAck.GetHeader(payload.DataFrameHeaderKMessageId) == "" {
		dataAck.SetHeader(payload.DataFrameHeaderKMessageId, dataFrame.GetMessageId())
	}

	if dataAck.GetHeader(payload.DataFrameHeaderKContentType) == "" {
		dataAck.SetHeader(payload.DataFrameHeaderKContentType, payload.DataFrameContentTypeKJson)
	}

	if conn.SetWriteDeadline(time.Now().Add(5*time.Second)) != nil || conn.WriteJSON(dataAck) != nil {
		return "STREAM_ACK_FAILED"
	}
	// Acknowledge disconnect before closing the source connection.
	if disconnect {
		return "STREAM_DISCONNECTED"
	}
	return ""
}
