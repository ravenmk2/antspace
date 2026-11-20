package modeladapters

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/ravenmk2/antspace/internal/diagnostic"
	"github.com/ravenmk2/antspace/internal/modelcore"
)

// Config contains execution-only connection material. Never persist or log it.
type Config struct {
	Provider       modelcore.ProviderType
	Protocol       modelcore.Protocol
	BaseURL        string
	APIKey         string
	CustomCAPEM    string
	ConnectTimeout time.Duration
	RequestTimeout time.Duration
}

type Client struct {
	config   Config
	http     *http.Client
	endpoint string
}

// RemoteError deliberately excludes URL, headers, body and provider exception text.
type RemoteError struct {
	Status          int
	Kind            string
	Network         string
	Delay           time.Duration
	ImageFile       bool
	ContextOverflow bool
}

func (e *RemoteError) Diagnostic() *diagnostic.Detail {
	return diagnostic.Copy(&diagnostic.Detail{Source: "model", Stage: "request", HTTPStatus: e.Status, Network: e.Network})
}

func (e *RemoteError) RetryDelay() time.Duration { return e.Delay }

// Keep only the bounded retry instruction, never response headers or bodies.
func retryAfter(value string, now time.Time) time.Duration {
	if seconds, err := strconv.ParseUint(strings.TrimSpace(value), 10, 32); err == nil {
		return time.Duration(min(seconds, 86400)) * time.Second
	}
	if date, err := http.ParseTime(value); err == nil && date.After(now) {
		return min(date.Sub(now), 24*time.Hour)
	}
	return 0
}

func (e *RemoteError) Error() string {
	if e.Status == 0 {
		if e.Kind == "timeout" {
			return "model transport timed out"
		}
		return "model transport failed"
	}
	return fmt.Sprintf("model endpoint returned HTTP %d", e.Status)
}

func (e *RemoteError) Unwrap() error {
	if e.ContextOverflow {
		return modelcore.ErrContextWindowExceeded
	}
	if e.ImageFile {
		return modelcore.ErrImageFileRejected
	}
	switch {
	case e.Status == http.StatusTooManyRequests:
		return modelcore.ErrRateLimited
	case e.Status == http.StatusUnauthorized || e.Status == http.StatusForbidden:
		return modelcore.ErrAuthenticationFailed
	case e.Status >= 500 && e.Status <= 599:
		return modelcore.ErrRemoteService
	case e.Status >= 300 && e.Status <= 499:
		// Redirects are rejected locally rather than forwarding credentials.
		return modelcore.ErrRequestRejected
	case e.Status == 0 && e.Kind == "timeout":
		return modelcore.ErrTransportTimeout
	case e.Status == 0:
		return modelcore.ErrTransport
	}
	return nil
}

func transportError(err error) error {
	var timeout net.Error
	if errors.As(err, &timeout) && timeout.Timeout() {
		return &RemoteError{Kind: "timeout", Network: diagnostic.NetworkClass(err)}
	}
	return &RemoteError{Kind: "transport", Network: diagnostic.NetworkClass(err)}
}

// NewClient clones an injected client before enforcing redirect rejection. An
// injected transport owns its TLS configuration; production callers normally pass nil.
func NewClient(config Config, client *http.Client) (*Client, error) {
	if !NewRegistry().Supports(config.Provider, config.Protocol) {
		return nil, modelcore.ErrUnsupported
	}
	u, err := url.Parse(config.BaseURL)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") || u.User != nil || u.RawQuery != "" || u.Fragment != "" || len(config.BaseURL) > 2048 {
		return nil, fmt.Errorf("%w: base URL", modelcore.ErrInvalidRequest)
	}
	if len(config.APIKey) > 8192 || strings.ContainsAny(config.APIKey, "\r\n\x00") || (config.APIKey == "" && config.Provider != modelcore.Ollama) {
		return nil, fmt.Errorf("%w: authentication", modelcore.ErrInvalidRequest)
	}
	if config.ConnectTimeout == 0 {
		config.ConnectTimeout = 10 * time.Second
	}
	if config.RequestTimeout == 0 {
		config.RequestTimeout = 120 * time.Second
	}
	if config.ConnectTimeout < time.Second || config.ConnectTimeout > 30*time.Second || config.RequestTimeout < time.Second || config.RequestTimeout > 600*time.Second {
		return nil, fmt.Errorf("%w: timeout", modelcore.ErrInvalidRequest)
	}
	if client == nil {
		transport := http.DefaultTransport.(*http.Transport).Clone()
		transport.DialContext = (&net.Dialer{Timeout: config.ConnectTimeout, KeepAlive: 30 * time.Second}).DialContext
		transport.TLSHandshakeTimeout = config.ConnectTimeout
		if config.CustomCAPEM != "" {
			if len(config.CustomCAPEM) > 16<<10 {
				return nil, fmt.Errorf("%w: CA", modelcore.ErrInvalidRequest)
			}
			roots, rootErr := x509.SystemCertPool()
			if rootErr != nil {
				roots = x509.NewCertPool()
			}
			if !roots.AppendCertsFromPEM([]byte(config.CustomCAPEM)) {
				return nil, fmt.Errorf("%w: CA", modelcore.ErrInvalidRequest)
			}
			transport.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots}
		}
		client = &http.Client{Transport: transport}
	} else if config.CustomCAPEM != "" {
		return nil, fmt.Errorf("%w: injected transport with CA", modelcore.ErrInvalidRequest)
	}
	copyClient := *client
	copyClient.Timeout = config.RequestTimeout
	copyClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	u.Path = endpointPath(config.Provider, config.Protocol, u.Path)
	u.RawPath = ""
	return &Client{config: config, http: &copyClient, endpoint: u.String()}, nil
}

func endpointPath(provider modelcore.ProviderType, protocol modelcore.Protocol, path string) string {
	path = strings.TrimRight(path, "/")
	if protocol == modelcore.AnthropicMessages {
		if (provider == modelcore.DeepSeek || provider == modelcore.MiniMax) && (path == "" || path == "/v1") {
			path = "/anthropic"
		}
		if !strings.HasSuffix(path, "/v1") {
			path += "/v1"
		}
		return path + "/messages"
	}
	if path == "" {
		switch provider {
		case modelcore.DeepSeek:
		case modelcore.GLM:
			path = "/api/paas/v4"
		default:
			path = "/v1"
		}
	}
	return path + "/chat/completions"
}

func (c *Client) Generate(ctx context.Context, input modelcore.Request, emit modelcore.Emit) (modelcore.Response, error) {
	if input.Protocol != c.config.Protocol {
		return modelcore.Response{}, modelcore.ErrUnsupported
	}
	usesFiles := false
	for _, message := range input.Messages {
		for _, part := range message.Images {
			if part.FileID != "" {
				if part.FileScope != c.ImageFileScope() || part.FileStyle != c.ImageFileStyle() {
					return modelcore.Response{}, modelcore.ErrImageFileRejected
				}
				usesFiles = true
			}
		}
	}
	body, prefix, err := encodeBoundRequest(c.config.Provider, input)
	if err != nil {
		return modelcore.Response{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(body))
	if err != nil {
		return modelcore.Response{}, modelcore.ErrInvalidRequest
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	if c.config.Protocol == modelcore.AnthropicMessages {
		req.Header.Set("x-api-key", c.config.APIKey)
		req.Header.Set("anthropic-version", "2023-06-01")
		if usesFiles && c.config.Provider == modelcore.DeepSeek {
			req.Header.Set("anthropic-beta", "files-api-2025-04-14")
		}
	} else if c.config.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.config.APIKey)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return modelcore.Response{}, ctx.Err()
		}
		return modelcore.Response{}, transportError(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		remote := &RemoteError{Status: resp.StatusCode, Delay: retryAfter(resp.Header.Get("Retry-After"), time.Now())}
		if resp.StatusCode == 400 || resp.StatusCode == 413 || resp.StatusCode == 422 || resp.StatusCode == 404 {
			body, readErr := io.ReadAll(io.LimitReader(resp.Body, (16<<10)+1))
			if readErr == nil && len(body) <= 16<<10 {
				remote.ContextOverflow = resp.StatusCode != 404 && contextOverflow(body)
				if usesFiles && !remote.ContextOverflow {
					copyResponse := *resp
					copyResponse.Body = io.NopCloser(bytes.NewReader(body))
					remote.ImageFile = rejectedImageFile(&copyResponse, input)
				}
			}
		}
		return modelcore.Response{}, remote
	}
	if !strings.HasPrefix(strings.ToLower(resp.Header.Get("Content-Type")), "text/event-stream") {
		return modelcore.Response{}, modelcore.ErrUnsupported
	}
	if emit == nil {
		emit = func(modelcore.Delta) error { return nil }
	}
	var response modelcore.Response
	if input.Protocol == modelcore.ChatCompletions {
		response, err = decodeChat(ctx, resp.Body, emit)
	} else {
		response, err = decodeMessages(ctx, resp.Body, emit)
		if err == nil {
			response.Message.PrefixDigest = prefix
		}
	}
	if err == nil {
		err = validateStructuredReply(input.Parameters["response_format"], response.Message)
	}
	return response, err
}

type DiscoveredModel struct {
	RemoteModelID string  `json:"model_id"`
	DisplayName   *string `json:"display_name"`
}
type Discovery struct {
	Models    []DiscoveredModel `json:"models"`
	Truncated bool              `json:"truncated"`
}

func (c *Client) Discover(ctx context.Context) (Discovery, error) {
	if c.config.Protocol != modelcore.ChatCompletions || c.config.Provider == modelcore.MiniMax || c.config.Provider == modelcore.GLM {
		return Discovery{}, modelcore.ErrUnsupported
	}
	endpoint := strings.TrimSuffix(c.endpoint, "/chat/completions") + "/models"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return Discovery{}, modelcore.ErrInvalidRequest
	}
	if c.config.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.config.APIKey)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return Discovery{}, ctx.Err()
		}
		return Discovery{}, transportError(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return Discovery{}, &RemoteError{Status: resp.StatusCode}
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, (1<<20)+1))
	if err != nil || len(data) > 1<<20 {
		return Discovery{}, modelcore.ErrInvalidResponse
	}
	var envelope struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if json.Unmarshal(data, &envelope) != nil || envelope.Data == nil {
		return Discovery{}, modelcore.ErrInvalidResponse
	}
	result := Discovery{Models: make([]DiscoveredModel, 0, len(envelope.Data))}
	seen := make(map[string]bool)
	for _, entry := range envelope.Data {
		if entry.ID == "" || len(entry.ID) > 255 || strings.ContainsAny(entry.ID, "\r\n\x00") {
			return Discovery{}, modelcore.ErrInvalidResponse
		}
		if seen[entry.ID] {
			continue
		}
		seen[entry.ID] = true
		if len(result.Models) == 1000 {
			result.Truncated = true
			break
		}
		result.Models = append(result.Models, DiscoveredModel{RemoteModelID: entry.ID})
	}
	return result, nil
}
