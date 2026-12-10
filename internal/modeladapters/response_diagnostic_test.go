package modeladapters

import (
	"errors"
	"strings"
	"testing"

	"github.com/ravenmk2/antspace/internal/diagnostic"
	"github.com/ravenmk2/antspace/internal/modelcore"
)

func TestChatResponseDiagnosticsKeepContractFailureWithoutPayload(t *testing.T) {
	for _, tc := range []struct{ name, body, code string }{
		{"frame", "data: private-malformed-body\n\n", "MODEL_STREAM_FRAME_INVALID"},
		{"remote error", "data: {\"error\":{\"message\":\"private-provider-error\"}}\n\n", "MODEL_STREAM_ERROR_FRAME"},
		{"tool type", strings.Replace(chatToolStream, `"type":"function"`, `"type":"private-tool-kind"`, 1), "MODEL_TOOL_TYPE_INVALID"},
		{"tool arguments", strings.Replace(chatToolStream, `\"OK\"}`, `\"private-malformed-argument\"`, 1), "MODEL_TOOL_ARGUMENTS_NOT_OBJECT"},
		{"finish", strings.Replace(chatToolStream, `"finish_reason":"tool_calls"`, `"finish_reason":"private-finish"`, 1), "MODEL_FINISH_REASON_INVALID"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := decodeChat(t.Context(), strings.NewReader(tc.body), func(modelcore.Delta) error { return nil })
			detail := diagnostic.From(err)
			if !errors.Is(err, modelcore.ErrInvalidResponse) || detail == nil || detail.Stage != "response_decode" || detail.Code != tc.code {
				t.Fatalf("err=%v diagnostic=%+v", err, detail)
			}
			if strings.Contains(err.Error(), "private-") {
				t.Fatal("provider data escaped into error")
			}
		})
	}
}

func TestMessagesMalformedArgumentsRequireCompleteStream(t *testing.T) {
	for _, arguments := range []string{`[]`, `\"x\"`, `{\"missing\":`} {
		stream := strings.Replace(messagesToolStream, `{\"value\":\"OK\"}`, arguments, 1)
		decode := func(body string) (modelcore.Response, error) {
			return decodeMessages(t.Context(), strings.NewReader(body), func(modelcore.Delta) error { return nil })
		}
		response, err := decode(stream)
		if !errors.Is(err, modelcore.ErrToolArguments) || response.Message.Role != "assistant" || len(response.Message.ToolCalls) != 1 || len(response.Message.Native) != 0 {
			t.Fatal("complete invalid declaration lost", err, response)
		}
		partial, _, _ := strings.Cut(stream, `data: {"type":"message_stop"}`)
		if _, err := decode(partial); !errors.Is(err, modelcore.ErrIncompleteStream) {
			t.Fatal("incomplete stream admitted for correction", err)
		}
	}
}
