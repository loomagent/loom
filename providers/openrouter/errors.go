package openrouter

import (
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"net/http"

	"github.com/openai/openai-go/v4"
	"github.com/openai/openai-go/v4/packages/ssestream"

	"github.com/loomagent/loom"
	"github.com/loomagent/loom/providers/internal/openaicompat"
)

// APIError separates the wire HTTP status from the error body's status. Once
// HTTP 200 is committed, Code carries the provider failure, even in unary calls.
// Cause preserves the original SDK error/event; metadata that can contain user
// input is deliberately excluded from Error(), so routine logs stay diagnostic.
type APIError struct {
	StatusCode   int
	Code         int
	ErrorType    string
	ProviderCode string
	Message      string
	RequestID    string
	Header       http.Header
	Cause        error
	moderation   bool
	providerRaw  string
	raw          jsontext.Value
}

func (e *APIError) Error() string {
	return fmt.Sprintf("openrouter: HTTP %d code=%d error_type=%s provider_code=%s request_id=%s: %s", e.StatusCode, e.Code, e.ErrorType, e.ProviderCode, e.RequestID, e.Message)
}
func (e *APIError) Unwrap() error { return e.Cause }

// RawJSON returns the original error object for opt-in diagnostics. It may
// contain moderation metadata with user input; Error() deliberately omits it.
func (e *APIError) RawJSON() string { return string(e.raw) }
func (e *APIError) Is(target error) bool {
	return target == loom.ErrSensitiveContentRisk && e.moderation
}

func checkFinish(reason string) error {
	if reason == "error" {
		return &APIError{StatusCode: http.StatusOK, Code: http.StatusBadGateway, ErrorType: "unmapped", Message: "inference ended with finish_reason=error", ProviderCode: "", RequestID: "", Header: nil, Cause: nil, moderation: false, providerRaw: "", raw: nil}
	}
	return nil
}

func normalizeError(err error) error {
	if err == nil {
		return nil
	}
	if apiErr, ok := errors.AsType[*APIError](err); ok {
		return wrapOpenRouterContextWindow(apiErr, err)
	}
	if sdk, ok := errors.AsType[*openai.Error](err); ok {
		out := decodeAPIError([]byte(sdk.RawJSON()), sdk.StatusCode, err)
		if out == nil {
			return err
		}
		if sdk.Response != nil {
			out.Header = sdk.Response.Header.Clone()
			out.RequestID = out.Header.Get("X-Generation-Id")
			if out.RequestID == "" {
				out.RequestID = out.Header.Get("X-Request-ID")
			}
		}
		return wrapOpenRouterContextWindow(out, out)
	}
	if raw := openaicompat.StreamErrorBody(err); len(raw) > 0 {
		if out := decodeStreamAPIError(raw, err); out != nil {
			return wrapOpenRouterContextWindow(out, out)
		}
	}
	return err
}

func wrapOpenRouterContextWindow(apiErr *APIError, cause error) error {
	if apiErr == nil || errors.Is(cause, loom.ErrContextWindowExceeded) {
		return cause
	}
	if apiErr.Code == http.StatusRequestEntityTooLarge || apiErr.StatusCode == http.StatusRequestEntityTooLarge {
		return loom.WrapContextWindowExceeded(cause, parseOpenRouterContextLimit(apiErr))
	}
	if apiErr.Code == http.StatusBadRequest {
		if apiErr.ErrorType == "context_length_exceeded" ||
			apiErr.ProviderCode == "context_length_exceeded" ||
			openaicompat.IsContextWindowMessage(apiErr.Message) ||
			openaicompat.IsContextWindowMessage(apiErr.providerRaw) {
			return loom.WrapContextWindowExceeded(cause, parseOpenRouterContextLimit(apiErr))
		}
	}
	return cause
}

func parseOpenRouterContextLimit(apiErr *APIError) uint64 {
	if limit := loom.ParseContextWindowLimit(apiErr.Message); limit > 0 {
		return limit
	}
	return loom.ParseContextWindowLimit(apiErr.providerRaw)
}

// decodeStreamAPIError decodes an error body that arrived inside a stream,
// taking the request ID from the event envelope.
func decodeStreamAPIError(raw []byte, err error) *APIError {
	out := decodeAPIError(raw, http.StatusOK, err)
	if out == nil {
		return nil
	}
	if event, ok := errors.AsType[*ssestream.StreamError](err); ok {
		var envelope struct {
			ID string `json:"id"`
		}
		if jsonv2.Unmarshal(event.Event.Data, &envelope) == nil {
			out.RequestID = envelope.ID
		}
	}
	return out
}

func decodeAPIError(raw []byte, status int, cause error) *APIError {
	var body struct {
		Code     int    `json:"code"`
		Message  string `json:"message"`
		Metadata struct {
			ErrorType    string         `json:"error_type"`
			ProviderCode string         `json:"provider_code"`
			Reasons      []string       `json:"reasons"`
			FlaggedInput string         `json:"flagged_input"`
			ProviderName string         `json:"provider_name"`
			ModelSlug    string         `json:"model_slug"`
			Raw          jsontext.Value `json:"raw"`
		} `json:"metadata"`
	}
	if jsonv2.Unmarshal(raw, &body) != nil {
		return nil //nolint:nilerr // a body that does not decode as an error envelope is not an API error
	}
	if body.Code == 0 && status >= 400 && status <= 599 && body.Message != "" {
		body.Code = status
	}
	if body.Code < 400 || body.Code > 599 {
		return nil
	}
	meta := body.Metadata
	// A numeric 403 alone is ambiguous (permissions, budget, guardrails).
	// Typed non-policy evidence takes precedence over legacy moderation fields.
	risk := false
	if body.Code == 403 && (status == 200 || status == 403) {
		switch meta.ErrorType {
		case "content_policy_violation", "refusal":
			risk = true
		case "":
			risk = len(meta.Reasons) > 0 && meta.FlaggedInput != "" && meta.ProviderName != "" && meta.ModelSlug != ""
		}
	}
	providerRaw := ""
	if len(meta.Raw) > 0 && string(meta.Raw) != "null" {
		if err := jsonv2.Unmarshal(meta.Raw, &providerRaw); err != nil {
			providerRaw = string(meta.Raw)
		}
	}
	return &APIError{StatusCode: status, Code: body.Code, ErrorType: meta.ErrorType, ProviderCode: meta.ProviderCode, Message: body.Message, Cause: cause, moderation: risk, providerRaw: providerRaw, raw: append(jsontext.Value(nil), raw...), RequestID: "", Header: nil}
}

// completionError covers top-level HTTP-200 errors and choice-local failures
// accompanying partial unary output. Neither may become a successful answer.
func completionError(out *openai.ChatCompletion) error {
	if out == nil {
		return nil
	}
	var body struct {
		ID      string         `json:"id"`
		Error   jsontext.Value `json:"error"`
		Choices []struct {
			Error jsontext.Value `json:"error"`
		} `json:"choices"`
	}
	if jsonv2.Unmarshal([]byte(out.RawJSON()), &body) != nil {
		return nil //nolint:nilerr // a completion whose raw JSON does not decode carries no error to report
	}
	decode := func(raw jsontext.Value) error {
		if len(raw) == 0 || string(raw) == "null" {
			return nil
		}
		if err := decodeAPIError(raw, http.StatusOK, nil); err != nil {
			err.RequestID = body.ID
			return wrapOpenRouterContextWindow(err, err)
		}
		return errors.New("openrouter: malformed completion error")
	}
	if err := decode(body.Error); err != nil {
		return err
	}
	for _, choice := range body.Choices {
		if err := decode(choice.Error); err != nil {
			return err
		}
	}
	return nil
}
