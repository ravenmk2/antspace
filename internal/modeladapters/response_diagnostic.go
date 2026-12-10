package modeladapters

import (
	"github.com/ravenmk2/antspace/internal/diagnostic"
	"github.com/ravenmk2/antspace/internal/modelcore"
)

// Codes describe the failed contract, never provider-controlled values or bodies.
func invalidResponse(code string) error {
	return diagnostic.With(modelcore.ErrInvalidResponse, diagnostic.Detail{Source: "model", Stage: "response_decode", Code: code})
}

func invalidToolArguments() error {
	return diagnostic.With(modelcore.ErrToolArguments, diagnostic.Detail{Source: "model", Stage: "response_decode", Code: "MODEL_TOOL_ARGUMENTS_NOT_OBJECT"})
}
