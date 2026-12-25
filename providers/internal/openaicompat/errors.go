package openaicompat

import (
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"strings"

	"github.com/openai/openai-go/v4/packages/ssestream"
)

// IsContextWindowMessage reports whether a provider 400/413 error message
// explicitly describes a context-window or prompt-token-length overflow.
// Providers should always check their own HTTP status / business code first
// and use this only as secondary confirmation for generic 400 invalid-request
// codes.
func IsContextWindowMessage(message string) bool {
	if strings.TrimSpace(message) == "" {
		return false
	}
	lower := strings.ToLower(message)
	for _, needle := range []string{
		"context_length_exceeded",
		"context length exceeded",
		"maximum context length",
		"maximum context window",
		"context window exceeded",
		"context_window_exceeded",
		"prompt is too long",
		"input is too long",
		"request input length",
		"exceeds the model's maximum context",
		"exceeds the maximum context",
		"reduce the length of the messages",
		"too many tokens",
		"token limit exceeded",
		"最大上下文长度",
		"上下文长度上限",
		"上下文窗口上限",
		"上下文超长",
		"prompt 过长",
		"prompt过长",
	} {
		if strings.Contains(lower, needle) {
			return true
		}
	}
	return false
}

// StreamErrorBody extracts structured evidence without parsing the SDK's error
// text. The caller retains err as the cause, including the unmodified SSE event.
func StreamErrorBody(err error) jsontext.Value {
	event, ok := errors.AsType[*ssestream.StreamError](err)
	if !ok {
		return nil
	}
	var envelope struct {
		Error jsontext.Value `json:"error"`
	}
	if jsonv2.Unmarshal(event.Event.Data, &envelope) != nil {
		return nil
	}
	return envelope.Error
}
