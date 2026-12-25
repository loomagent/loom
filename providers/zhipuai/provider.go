// Package zhipuai implements the domestic Zhipu AI pay-as-you-go Chat API.
// Model capabilities are supplied by the caller; they are not inferred from model names.
package zhipuai

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/openai/openai-go/v4"
	"github.com/openai/openai-go/v4/packages/param"
	"github.com/openai/openai-go/v4/shared"

	"github.com/loomagent/loom"
	"github.com/loomagent/loom/providers/internal/openaicompat"
)

// DefaultBaseURL is the Zhipu AI API endpoint.
const DefaultBaseURL = "https://open.bigmodel.cn/api/paas/v4"

// Config holds the Zhipu AI provider's construction parameters.
type Config struct {
	// Ref is an optional host-owned instance/snapshot reference; never sent on the wire.
	Ref loom.ModelRef
	// APIKey is required.
	APIKey string
	// ModelName is required: the Zhipu AI model identifier, such as "glm-5.3".
	ModelName string
	// BaseURL may be empty, in which case DefaultBaseURL is used.
	BaseURL string

	// Retry controls the retry policy; nil means loom.DefaultRetryConfig().
	Retry *loom.RetryConfig
	// HTTPClient is optional, and replaces the client every request goes through. Use it
	// for a proxy, custom timeouts, or a test server's in-memory client.
	HTTPClient *http.Client
	// RequestHeaders adds extra headers to every Chat/Stream attempt. New
	// validates and snapshots them using loom.SnapshotRequestHeaders.
	RequestHeaders map[string]string

	// Capabilities is what the caller or modelfactory fills in from the model's real
	// configuration. nil leaves it undeclared, so capability checks pass requests through.
	Capabilities *loom.ModelCapabilities
}

// Model is one Zhipu AI model instance, implementing loom.ChatModel.
type Model struct {
	ref          loom.ModelRef
	client       openai.Client
	name         string
	retryCfg     *loom.RetryConfig
	capabilities loom.ModelCapabilities
}

var _ loom.ChatModel = (*Model)(nil)

// New builds a Model.
func New(cfg Config) (*Model, error) {
	if strings.TrimSpace(cfg.APIKey) == "" {
		return nil, fmt.Errorf("loom/zhipuai: APIKey must not be empty")
	}
	if strings.TrimSpace(cfg.ModelName) == "" {
		return nil, fmt.Errorf("loom/zhipuai: ModelName must not be empty")
	}

	baseURL := DefaultBaseURL
	if cfg.BaseURL != "" {
		baseURL = cfg.BaseURL
	}

	retryCfg := cfg.Retry
	if retryCfg == nil {
		retryCfg = loom.DefaultRetryConfig()
	}
	capturedRetry := *retryCfg
	capturedRetry.AttemptMeta.ModelInfo = loom.ModelInfo{Ref: cfg.Ref, Provider: "zhipuai", RequestModel: cfg.ModelName}
	retryCfg = &capturedRetry
	// Capabilities come from the caller or modelfactory; no model default is hardcoded
	// here. Building the model without them leaves every capability undeclared, so each
	// check passes requests through.
	capabilities := loom.ModelCapabilities{StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}
	if cfg.Capabilities != nil {
		capabilities = cfg.Capabilities.Clone()
	}
	client, err := openaicompat.Client(cfg.APIKey, baseURL, cfg.HTTPClient, cfg.RequestHeaders)
	if err != nil {
		return nil, fmt.Errorf("loom/zhipuai: %w", err)
	}
	return &Model{
		ref:          cfg.Ref,
		client:       client,
		name:         cfg.ModelName,
		retryCfg:     retryCfg,
		capabilities: capabilities,
	}, nil
}

// Name returns an identifier of the form "zhipuai/<model>".
func (m *Model) Name() string {
	return "zhipuai/" + m.name
}

// ModelInfo returns the configured target, independently of response model aliases.
func (m *Model) ModelInfo() loom.ModelInfo {
	return loom.ModelInfo{Ref: m.ref, Provider: "zhipuai", RequestModel: m.name}
}

// Capabilities returns the model capabilities declared at initialization.
func (m *Model) Capabilities() loom.ModelCapabilities {
	return m.capabilities.Clone()
}

// Chat implements loom.ChatModel.Chat with automatic retries.
func (m *Model) Chat(ctx context.Context, req loom.ChatRequest) (*loom.ChatResponse, error) {
	orReq, err := m.buildRequest(req)
	if err != nil {
		return nil, err
	}
	return loom.ChatWithRetry(ctx, classifier{}, m.retryCfg, func(callCtx context.Context) (*loom.ChatResponse, error) {
		return m.chatRaw(callCtx, orReq)
	})
}

// chatRaw is one synchronous call with no retry.
func (m *Model) chatRaw(ctx context.Context, orReq openai.ChatCompletionNewParams) (*loom.ChatResponse, error) {
	out, err := m.client.Chat.Completions.New(ctx, orReq)
	if err != nil {
		return nil, fmt.Errorf("loom/zhipuai: chat: %w", normalizeError(err))
	}
	response, err := wire().Response(out)
	if err != nil {
		return nil, fmt.Errorf("loom/zhipuai: chat: %w", err)
	}
	return response, nil
}

// Stream implements loom.ChatModel.Stream with automatic retries, up to the first-frame
// liveness probe.
// Zhipu returns usage without OpenAI stream_options. Tool deltas require tool_stream.
func (m *Model) Stream(ctx context.Context, req loom.ChatRequest) (loom.Stream, error) {
	orReq, err := m.buildRequest(req)
	if err != nil {
		return nil, err
	}
	if len(orReq.Tools) > 0 {
		extra, translateReasoningFromRequestErr := translateReasoningFromRequest(m.capabilities, req.Reasoning)
		if translateReasoningFromRequestErr != nil {
			return nil, translateReasoningFromRequestErr
		}
		extra["tool_stream"] = true
		orReq.SetExtraFields(extra)
	}
	return loom.StreamWithRetry(ctx, classifier{}, m.retryCfg, func(streamCtx context.Context) (loom.Stream, error) {
		return wire().Stream(m.client.Chat.Completions.NewStreaming(streamCtx, orReq)), nil
	})
}

// wire is what this provider does differently when a response is read back: this endpoint
// uses its own finish reasons, refuses some of them outright, and reports its own error type,
// which the classifier reads.
func wire() openaicompat.Provider {
	return openaicompat.Provider{
		FinishReason:          translateFinishReason,
		CheckFinish:           finishError,
		NormalizeError:        normalizeError,
		ReasoningField:        openaicompat.ReasoningContentField,
		Reasoning:             nil,
		ReasoningDetailsField: "",
	}
}

// buildRequest translates a loom.ChatRequest into the go-openai request structure.
func (m *Model) buildRequest(req loom.ChatRequest) (_ openai.ChatCompletionNewParams, err error) {
	defer func() { err = loom.LocalRequestError(err) }()
	if validateChatRequestErr := loom.ValidateChatRequest(req); validateChatRequestErr != nil {
		return openai.ChatCompletionNewParams{}, validateChatRequestErr
	}
	messages, err := wire().Messages(req.Messages)
	if err != nil {
		return openai.ChatCompletionNewParams{}, fmt.Errorf("loom/zhipuai: translate messages: %w", err)
	}
	var out openai.ChatCompletionNewParams
	out.Model = m.name
	out.Messages = messages
	if req.Temperature != nil {
		out.Temperature = param.NewOpt(*req.Temperature)
	}
	if req.TopP != nil {
		out.TopP = param.NewOpt(*req.TopP)
	}
	if req.MaxTokens != nil {
		out.MaxTokens = param.NewOpt(int64(*req.MaxTokens))
	}
	if len(req.Stop) > 4 {
		return out, fmt.Errorf("%w: zhipuai supports at most 4 stop strings", loom.ErrUnsupportedCapability)
	}
	if len(req.Stop) > 0 {
		out.Stop.OfStringArray = req.Stop
	}

	if checkRequestAgainstCapabilitiesErr := loom.CheckRequestAgainstCapabilities(m.capabilities, req); checkRequestAgainstCapabilitiesErr != nil {
		return openai.ChatCompletionNewParams{}, fmt.Errorf("loom/zhipuai: %w", checkRequestAgainstCapabilitiesErr)
	}
	resolved, err := loom.ResolveModelReasoning("zhipuai", m.name, m.capabilities, req.Reasoning)
	if err != nil {
		return openai.ChatCompletionNewParams{}, fmt.Errorf("loom/zhipuai: %w", err)
	}
	reasoning, err := translateReasoning(resolved)
	if err != nil {
		return openai.ChatCompletionNewParams{}, err
	}
	if reasoning != nil {
		out.SetExtraFields(reasoning)
	}

	if responseFormatErr := applyResponseFormat(&out, req); responseFormatErr != nil {
		return out, responseFormatErr
	}

	tools, err := openaicompat.Tools(req.Tools)
	if err != nil {
		return openai.ChatCompletionNewParams{}, fmt.Errorf("loom/zhipuai: translate tools: %w", err)
	}
	out.Tools = tools
	if req.ToolChoice != nil {
		if req.ToolChoice.Mode != loom.ToolChoiceAuto {
			return out, fmt.Errorf("%w: zhipuai tool_choice only supports auto", loom.ErrUnsupportedCapability)
		}
		out.ToolChoice = openai.ChatCompletionToolChoiceOptionUnionParam{OfAuto: param.NewOpt("auto"), OfAllowedTools: nil, OfFunctionToolChoice: nil, OfCustomToolChoice: nil}
	}
	return out, nil
}

// applyResponseFormat sets the response format the structured output or the
// plain response format asks for.
func applyResponseFormat(out *openai.ChatCompletionNewParams, req loom.ChatRequest) error {
	if req.StructuredOutput == nil {
		switch req.ResponseFormat {
		case loom.ResponseFormatJSONObject:
			out.ResponseFormat.OfJSONObject = &shared.ResponseFormatJSONObjectParam{Type: ""}
		case loom.ResponseFormatText:
			out.ResponseFormat.OfText = &shared.ResponseFormatTextParam{Type: ""}
		case loom.ResponseFormatDefault:
			// send nothing
		default:
			return fmt.Errorf("unknown response format %q", req.ResponseFormat)
		}
		return nil
	}
	switch req.StructuredOutput.Mode {
	case loom.StructuredOutputJSONSchema:
		if req.StructuredOutput.Schema == nil {
			return fmt.Errorf("loom/zhipuai: json_schema structured output has no schema")
		}
		out.ResponseFormat.OfJSONSchema = &shared.ResponseFormatJSONSchemaParam{
			JSONSchema: shared.ResponseFormatJSONSchemaJSONSchemaParam{
				Name:        loom.NormalizeStructuredOutputName(req.StructuredOutput.Name),
				Description: param.NewOpt(req.StructuredOutput.Description),
				Schema:      req.StructuredOutput.Schema,
				Strict:      param.NewOpt(true),
			},
			Type: "",
		}
	case loom.StructuredOutputJSONObject:
		out.ResponseFormat.OfJSONObject = &shared.ResponseFormatJSONObjectParam{Type: ""}
	case loom.StructuredOutputUnsupported:
		// send nothing
	case loom.StructuredOutputNone:
		// The request side forbids none, which is reserved for capability declarations;
		// CheckRequestAgainstCapabilities already rejects it earlier
		return fmt.Errorf("loom/zhipuai: StructuredOutput.Mode may not be %q", req.StructuredOutput.Mode)
	default:
		return fmt.Errorf("loom/zhipuai: unknown structured output mode %q", req.StructuredOutput.Mode)
	}
	return nil
}

// translateReasoning preserves explicit controls even for undeclared capabilities.
// This lets validation observe whether the service rejects or ignores a parameter.
func translateReasoning(resolved loom.ResolvedReasoning) (map[string]any, error) {
	extra := map[string]any{}
	switch resolved.Send {
	case loom.ReasoningSendOmit:
	case loom.ReasoningSendEnabled:
		extra["thinking"] = map[string]any{"type": "enabled"}
	case loom.ReasoningSendDisabled:
		extra["thinking"] = map[string]any{"type": "disabled"}
	default:
		return nil, fmt.Errorf("unknown reasoning send %q", resolved.Send)
	}
	if resolved.Effort != "" {
		extra["reasoning_effort"] = string(resolved.Effort)
	}
	return extra, nil
}

func translateReasoningFromRequest(caps loom.ModelCapabilities, r loom.Reasoning) (map[string]any, error) {
	resolved, err := loom.ResolveReasoning(caps, r)
	if err != nil {
		return nil, err
	}
	return translateReasoning(resolved)
}

func translateFinishReason(fr string) loom.FinishReason {
	switch fr {
	case "stop":
		return loom.FinishReasonStop
	case "length":
		return loom.FinishReasonLength
	case "tool_calls", "function_call":
		return loom.FinishReasonToolCalls
	case "content_filter":
		return loom.FinishReasonContentFilter
	case "":
		return ""
	default:
		return loom.FinishReasonError
	}
}

// finishError rejects provider failures even when HTTP itself succeeded.
func finishError(reason string) error {
	switch reason {
	case "stop", "length", "tool_calls":
		return nil
	case "sensitive", "content_filter":
		return loom.ErrSensitiveContentRisk
	case "network_error":
		return errors.New("loom/zhipuai: inference network_error")
	case codeModelContextWindowExceeded:
		return loom.WrapContextWindowExceeded(&APIError{Code: reason, Message: "model context window exceeded", StatusCode: 0, RequestID: "", Header: nil, Cause: nil}, 0)
	default:
		return &APIError{Code: "invalid_finish_reason", Message: fmt.Sprintf("unexpected finish_reason %q", reason), StatusCode: 0, RequestID: "", Header: nil, Cause: nil}
	}
}
