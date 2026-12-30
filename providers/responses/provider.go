// Package responses implements loom.ChatModel on top of the OpenAI Responses API
// (/v1/responses) through github.com/openai/openai-go/v4/responses.
//
// It works both directly against OpenAI-compatible Responses endpoints (OpenAI,
// DeepSeek, Volcengine Ark, OpenRouter, xAI) and through gateways such as magpie
// that translate Responses requests to Anthropic Messages, Gemini, or Chat APIs.
//
// Requests are strictly stateless (store=false); conversation history and prior
// reasoning items are carried explicitly in input on every turn.
package responses

import (
	"context"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"fmt"
	"maps"
	"net/http"
	"strings"

	"github.com/openai/openai-go/v4"
	"github.com/openai/openai-go/v4/packages/param"
	openairesponses "github.com/openai/openai-go/v4/responses"
	"github.com/openai/openai-go/v4/shared"

	"github.com/loomagent/loom"
	"github.com/loomagent/loom/providers/internal/openaicompat"
)

// DefaultBaseURL is the OpenAI Responses API endpoint.
const DefaultBaseURL = "https://api.openai.com/v1"

// Config holds the Responses provider's construction parameters.
type Config struct {
	// Ref is an optional host-owned instance/snapshot reference; never sent on the wire.
	Ref loom.ModelRef
	// APIKey is required.
	APIKey string
	// ModelName is required (for example "gpt-5.4" or a gateway-prefixed name
	// such as "volcengine/deepseek-v4-1-flash-261214").
	ModelName string
	// BaseURL may be empty, in which case DefaultBaseURL is used.
	BaseURL string

	// Retry controls the retry policy; nil means loom.DefaultRetryConfig().
	Retry *loom.RetryConfig
	// HTTPClient replaces the transport for proxies, custom timeouts, or tests.
	HTTPClient *http.Client
	// RequestHeaders adds extra headers to every attempt.
	RequestHeaders map[string]string
	// Capabilities is filled in by the caller or modelfactory; nil leaves
	// capabilities undeclared so capability checks pass requests through.
	Capabilities *loom.ModelCapabilities
}

// Model is one OpenAI Responses API model instance, implementing loom.ChatModel.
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
		return nil, fmt.Errorf("loom/responses: APIKey must not be empty")
	}
	if strings.TrimSpace(cfg.ModelName) == "" {
		return nil, fmt.Errorf("loom/responses: ModelName must not be empty")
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
	capturedRetry.AttemptMeta.ModelInfo = loom.ModelInfo{
		Ref:          cfg.Ref,
		Provider:     "responses",
		RequestModel: cfg.ModelName,
	}
	retryCfg = &capturedRetry

	var capabilities loom.ModelCapabilities
	if cfg.Capabilities != nil {
		capabilities = cfg.Capabilities.Clone()
	}

	client, err := openaicompat.Client(cfg.APIKey, baseURL, cfg.HTTPClient, cfg.RequestHeaders)
	if err != nil {
		return nil, fmt.Errorf("loom/responses: %w", err)
	}
	return &Model{
		ref:          cfg.Ref,
		client:       client,
		name:         cfg.ModelName,
		retryCfg:     retryCfg,
		capabilities: capabilities,
	}, nil
}

// Name returns an identifier of the form "responses/<model>".
func (m *Model) Name() string {
	return "responses/" + m.name
}

// ModelInfo returns the configured target, independently of response model aliases.
func (m *Model) ModelInfo() loom.ModelInfo {
	return loom.ModelInfo{Ref: m.ref, Provider: "responses", RequestModel: m.name}
}

// Capabilities returns the model capabilities declared at initialization.
func (m *Model) Capabilities() loom.ModelCapabilities {
	return m.capabilities.Clone()
}

// Chat implements loom.ChatModel.Chat with automatic retries.
func (m *Model) Chat(ctx context.Context, req loom.ChatRequest) (*loom.ChatResponse, error) {
	params, err := m.buildRequest(req)
	if err != nil {
		return nil, err
	}
	return loom.ChatWithRetry(ctx, classifier{}, m.retryCfg, func(callCtx context.Context) (*loom.ChatResponse, error) {
		out, callErr := m.client.Responses.New(callCtx, params)
		if callErr != nil {
			return nil, fmt.Errorf("loom/responses: chat: %w", callErr)
		}
		resp, parseErr := translateResponse(out)
		if parseErr != nil {
			return nil, fmt.Errorf("loom/responses: chat: %w", parseErr)
		}
		return resp, nil
	})
}

// Stream implements loom.ChatModel.Stream with automatic retries up to first-frame liveness.
func (m *Model) Stream(ctx context.Context, req loom.ChatRequest) (loom.Stream, error) {
	params, err := m.buildRequest(req)
	if err != nil {
		return nil, err
	}
	return loom.StreamWithRetry(ctx, classifier{}, m.retryCfg, func(streamCtx context.Context) (loom.Stream, error) {
		raw := m.client.Responses.NewStreaming(streamCtx, params)
		return newResponsesStream(raw), nil
	})
}

func (m *Model) buildRequest(req loom.ChatRequest) (_ openairesponses.ResponseNewParams, err error) {
	defer func() { err = loom.LocalRequestError(err) }()
	if validateErr := loom.ValidateChatRequest(req); validateErr != nil {
		return openairesponses.ResponseNewParams{}, validateErr
	}
	if capErr := loom.CheckRequestAgainstCapabilities(m.capabilities, req); capErr != nil {
		return openairesponses.ResponseNewParams{}, fmt.Errorf("loom/responses: %w", capErr)
	}
	resolved, err := loom.ResolveModelReasoning("responses", m.name, m.capabilities, req.Reasoning)
	if err != nil {
		return openairesponses.ResponseNewParams{}, fmt.Errorf("loom/responses: %w", err)
	}

	input, err := translateInput(req.Messages)
	if err != nil {
		return openairesponses.ResponseNewParams{}, fmt.Errorf("loom/responses: translate messages: %w", err)
	}

	var out openairesponses.ResponseNewParams
	out.Model = m.name
	out.Store = param.NewOpt(false)
	out.Input.OfInputItemList = input

	if req.Temperature != nil {
		out.Temperature = param.NewOpt(*req.Temperature)
	}
	if req.TopP != nil {
		out.TopP = param.NewOpt(*req.TopP)
	}
	if req.MaxTokens != nil {
		out.MaxOutputTokens = param.NewOpt(int64(*req.MaxTokens))
	}

	if err = applyReasoning(&out, resolved); err != nil {
		return openairesponses.ResponseNewParams{}, err
	}
	if err = applyTextFormat(&out, req); err != nil {
		return openairesponses.ResponseNewParams{}, err
	}

	tools, err := translateTools(req.Tools)
	if err != nil {
		return openairesponses.ResponseNewParams{}, fmt.Errorf("loom/responses: translate tools: %w", err)
	}
	out.Tools = tools
	if req.ToolChoice != nil {
		out.ToolChoice = translateToolChoice(req.ToolChoice)
	}
	return out, nil
}

func applyReasoning(out *openairesponses.ResponseNewParams, resolved loom.ResolvedReasoning) error {
	switch resolved.Send {
	case loom.ReasoningSendDisabled:
		out.Reasoning.Effort = shared.ReasoningEffortNone
	case loom.ReasoningSendEnabled:
		if resolved.Effort != "" {
			out.Reasoning.Effort = shared.ReasoningEffort(resolved.Effort)
		} else {
			out.Reasoning.Summary = shared.ReasoningSummaryAuto
		}
	case loom.ReasoningSendOmit:
		// Omit reasoning parameters completely.
	default:
		return fmt.Errorf("loom/responses: unknown reasoning send %q", resolved.Send)
	}
	return nil
}

func applyTextFormat(out *openairesponses.ResponseNewParams, req loom.ChatRequest) error {
	if req.StructuredOutput == nil {
		switch req.ResponseFormat {
		case loom.ResponseFormatJSONObject:
			var jf shared.ResponseFormatJSONObjectParam
			out.Text.Format.OfJSONObject = &jf
		case loom.ResponseFormatText:
			var tf shared.ResponseFormatTextParam
			out.Text.Format.OfText = &tf
		case loom.ResponseFormatDefault:
			// leave unset
		default:
			// unknown format sends nothing
		}
		return nil
	}
	switch req.StructuredOutput.Mode {
	case loom.StructuredOutputJSONObject:
		var jf shared.ResponseFormatJSONObjectParam
		out.Text.Format.OfJSONObject = &jf
	case loom.StructuredOutputJSONSchema:
		if req.StructuredOutput.Schema == nil {
			return fmt.Errorf("loom/responses: json_schema structured output has no schema")
		}
		schemaObj, err := loom.StructuredSchemaObject(req.StructuredOutput.Schema)
		if err != nil {
			return fmt.Errorf("loom/responses: marshal structured output schema: %w", err)
		}
		cfg := openairesponses.ResponseFormatTextConfigParamOfJSONSchema(
			loom.NormalizeStructuredOutputName(req.StructuredOutput.Name),
			schemaObj,
		)
		if req.StructuredOutput.Description != "" {
			cfg.OfJSONSchema.Description = param.NewOpt(req.StructuredOutput.Description)
		}
		cfg.OfJSONSchema.Strict = param.NewOpt(true)
		out.Text.Format = cfg
	case loom.StructuredOutputUnsupported:
		// send nothing
	case loom.StructuredOutputNone:
		return fmt.Errorf("loom/responses: StructuredOutput.Mode may not be %q", req.StructuredOutput.Mode)
	default:
		return fmt.Errorf("loom/responses: unknown structured output mode %q", req.StructuredOutput.Mode)
	}
	return nil
}

func translateInput(messages []loom.Message) (openairesponses.ResponseInputParam, error) {
	items := make(openairesponses.ResponseInputParam, 0, len(messages))
	for i, m := range messages {
		switch m.Role {
		case loom.RoleSystem:
			items = append(items, easyStringMessage(openairesponses.EasyInputMessageRoleSystem, loom.TextOf(m.Parts)))
		case loom.RoleUser:
			item, err := translateUserMessage(m.Parts)
			if err != nil {
				return nil, fmt.Errorf("message %d %w", i, err)
			}
			items = append(items, item)
		case loom.RoleAssistant:
			items = append(items, translateAssistantMessage(m)...)
		case loom.RoleTool:
			var fco openairesponses.ResponseInputItemFunctionCallOutputParam
			fco.CallID = param.NewOpt(m.ToolCallID)
			fco.Output.OfString = param.NewOpt(loom.TextOf(m.Parts))
			var item openairesponses.ResponseInputItemUnionParam
			item.OfFunctionCallOutput = &fco
			items = append(items, item)
		default:
			return nil, fmt.Errorf("message %d uses unknown role %q", i, m.Role)
		}
	}
	return items, nil
}

func easyStringMessage(role openairesponses.EasyInputMessageRole, text string) openairesponses.ResponseInputItemUnionParam {
	var msg openairesponses.EasyInputMessageParam
	msg.Role = role
	msg.Content.OfString = param.NewOpt(text)
	var item openairesponses.ResponseInputItemUnionParam
	item.OfMessage = &msg
	return item
}

func translateUserMessage(parts []loom.ContentPart) (openairesponses.ResponseInputItemUnionParam, error) {
	hasNonText := false
	for _, p := range parts {
		if p.Type != loom.ContentText {
			hasNonText = true
			break
		}
	}
	if !hasNonText {
		return easyStringMessage(openairesponses.EasyInputMessageRoleUser, loom.TextOf(parts)), nil
	}

	list := make(openairesponses.ResponseInputMessageContentListParam, 0, len(parts))
	for _, p := range parts {
		switch p.Type {
		case loom.ContentText:
			list = append(list, openairesponses.ResponseInputContentParamOfInputText(p.Text))
		case loom.ContentImage:
			detail := openairesponses.ResponseInputImageDetailAuto
			if p.ImageDetail != "" {
				detail = openairesponses.ResponseInputImageDetail(p.ImageDetail)
			}
			img := openairesponses.ResponseInputContentParamOfInputImage(detail)
			img.OfInputImage.ImageURL = param.NewOpt(p.ImageURL)
			list = append(list, img)
		default:
			return openairesponses.ResponseInputItemUnionParam{}, fmt.Errorf("uses unknown content part type %q", p.Type)
		}
	}
	var msg openairesponses.EasyInputMessageParam
	msg.Role = openairesponses.EasyInputMessageRoleUser
	msg.Content.OfInputItemContentList = list
	var item openairesponses.ResponseInputItemUnionParam
	item.OfMessage = &msg
	return item, nil
}

func translateAssistantMessage(m loom.Message) openairesponses.ResponseInputParam {
	var out openairesponses.ResponseInputParam
	if len(m.ReasoningDetails) > 0 {
		var rawItems []jsontext.Value
		if err := jsonv2.Unmarshal(m.ReasoningDetails, &rawItems); err == nil {
			for _, raw := range rawItems {
				var rp openairesponses.ResponseReasoningItemParam
				if unmarshalErr := rp.UnmarshalJSON(raw); unmarshalErr == nil {
					var item openairesponses.ResponseInputItemUnionParam
					item.OfReasoning = &rp
					out = append(out, item)
				}
			}
		}
	}
	if text := loom.TextOf(m.Parts); text != "" {
		out = append(out, easyStringMessage(openairesponses.EasyInputMessageRoleAssistant, text))
	}
	for _, tc := range m.ToolCalls {
		out = append(out, openairesponses.ResponseInputItemParamOfFunctionCall(tc.Arguments, tc.ID, tc.Name))
	}
	return out
}

func translateTools(tools []loom.ToolInfo) ([]openairesponses.ToolUnionParam, error) {
	if len(tools) == 0 {
		return nil, nil
	}
	out := make([]openairesponses.ToolUnionParam, 0, len(tools))
	for _, t := range tools {
		params := map[string]any{"type": "object", "properties": map[string]any{}}
		if t.Parameters != nil {
			object, err := loom.StructuredSchemaObject(t.Parameters)
			if err != nil {
				return nil, fmt.Errorf("tool %q argument schema could not be marshaled: %w", t.Name, err)
			}
			maps.Copy(params, object)
		}
		var fn openairesponses.FunctionToolParam
		fn.Name = t.Name
		fn.Description = param.NewOpt(t.Description)
		fn.Parameters = params
		fn.Strict = param.NewOpt(false)
		var tool openairesponses.ToolUnionParam
		tool.OfFunction = &fn
		out = append(out, tool)
	}
	return out, nil
}

func translateToolChoice(tc *loom.ToolChoice) openairesponses.ResponseNewParamsToolChoiceUnion {
	var out openairesponses.ResponseNewParamsToolChoiceUnion
	switch tc.Mode {
	case loom.ToolChoiceAuto:
		out.OfToolChoiceMode = param.NewOpt(openairesponses.ToolChoiceOptionsAuto)
	case loom.ToolChoiceNone:
		out.OfToolChoiceMode = param.NewOpt(openairesponses.ToolChoiceOptionsNone)
	case loom.ToolChoiceRequired:
		out.OfToolChoiceMode = param.NewOpt(openairesponses.ToolChoiceOptionsRequired)
	case loom.ToolChoiceSpecific:
		var fn openairesponses.ToolChoiceFunctionParam
		fn.Name = tc.Name
		out.OfFunctionTool = &fn
	default:
		// leave unset
	}
	return out
}

func translateResponse(resp *openairesponses.Response) (*loom.ChatResponse, error) {
	if resp == nil {
		return nil, fmt.Errorf("empty response")
	}
	if resp.Status == openairesponses.ResponseStatusFailed {
		return nil, fmt.Errorf("response failed: %s (%s)", resp.Error.Message, resp.Error.Code)
	}

	var content strings.Builder
	var reasoning strings.Builder
	var reasoningRaw []jsontext.Value
	var toolCalls []loom.ToolCall

	for _, item := range resp.Output {
		switch item.Type {
		case "reasoning":
			rItem := item.AsReasoning()
			appendReasoningText(&reasoning, rItem)
			if raw := strings.TrimSpace(item.RawJSON()); raw != "" {
				reasoningRaw = append(reasoningRaw, jsontext.Value(raw))
			}
		case "message":
			msg := item.AsMessage()
			for _, part := range msg.Content {
				switch part.Type {
				case "output_text":
					content.WriteString(part.AsOutputText().Text)
				case "refusal":
					content.WriteString(part.AsRefusal().Refusal)
				default:
					// ignore other non-text parts
				}
			}
		case "function_call":
			fc := item.AsFunctionCall()
			toolCalls = append(toolCalls, loom.ToolCall{
				ID:        fc.CallID,
				Name:      fc.Name,
				Arguments: fc.Arguments,
			})
		default:
			// ignore host-managed / non-loom item types
		}
	}

	var details jsontext.Value
	if len(reasoningRaw) > 0 {
		encoded, err := jsonv2.Marshal(reasoningRaw)
		if err == nil {
			details = jsontext.Value(encoded)
		}
	}

	return &loom.ChatResponse{
		Content:          content.String(),
		ReasoningContent: reasoning.String(),
		ReasoningDetails: details,
		ToolCalls:        toolCalls,
		FinishReason:     deriveFinishReason(resp, len(toolCalls) > 0),
		Usage:            translateUsage(resp.Usage),
		Model:            resp.Model,
	}, nil
}

func appendReasoningText(dst *strings.Builder, item openairesponses.ResponseReasoningItem) {
	if len(item.Content) > 0 {
		for _, c := range item.Content {
			dst.WriteString(c.Text)
		}
		return
	}
	for _, s := range item.Summary {
		dst.WriteString(s.Text)
	}
}

func deriveFinishReason(resp *openairesponses.Response, hasToolCalls bool) loom.FinishReason {
	if hasToolCalls {
		return loom.FinishReasonToolCalls
	}
	switch resp.Status {
	case openairesponses.ResponseStatusIncomplete:
		switch resp.IncompleteDetails.Reason {
		case "max_output_tokens":
			return loom.FinishReasonLength
		case "content_filter":
			return loom.FinishReasonContentFilter
		default:
			return loom.FinishReasonLength
		}
	case openairesponses.ResponseStatusFailed:
		return loom.FinishReasonError
	case openairesponses.ResponseStatusCompleted, openairesponses.ResponseStatusCancelled,
		openairesponses.ResponseStatusQueued, openairesponses.ResponseStatusInProgress:
		return loom.FinishReasonStop
	default:
		return loom.FinishReasonStop
	}
}

func translateUsage(u openairesponses.ResponseUsage) loom.Usage {
	return loom.Usage{
		PromptTokens:         nonNegativeUint64(u.InputTokens),
		CompletionTokens:     nonNegativeUint64(u.OutputTokens),
		CachedTokens:         nonNegativeUint64(u.InputTokensDetails.CachedTokens),
		ReasoningTokens:      nonNegativeUint64(u.OutputTokensDetails.ReasoningTokens),
		ReasoningTokensKnown: u.OutputTokensDetails.JSON.ReasoningTokens.Valid(),
		TotalTokens:          nonNegativeUint64(u.TotalTokens),
	}
}

func nonNegativeUint64(v int64) uint64 {
	if v <= 0 {
		return 0
	}
	return uint64(v)
}
