package loom

import (
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"fmt"
	"strings"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

// How OTel is embedded in the loom core:
//
// The span hierarchy, nested naturally through ctx:
//
//	invoke_agent                    the root span Run starts       gen_ai.span.kind=AGENT
//	├── react <label>               a child span a Step closure starts, itself nestable
//	│   │                                                          gen_ai.span.kind=STEP
//	│   ├── chat <model>            started by StreamLLMToStep, StreamFinalAnswer and
//	│   │                           CallModel                      gen_ai.span.kind=LLM
//	│   └── execute_tool <name>     started by runOneTool          gen_ai.span.kind=TOOL
//	└── ...
//
// Attribute names follow the OpenTelemetry GenAI semantic conventions together with the
// gen_ai.span.kind extension used by Alibaba Cloud's LLM trace model, so an OTLP backend
// that understands either recognises turns, steps, model calls and tool calls. Messages
// are encoded in the OTel role+parts shape; reasoning travels as its own part.
//
// The global tracer is otel.Tracer(tracerName). Without a configured TracerProvider it
// is the noop tracer, so product code pays nothing. There is deliberately no Tracer
// field on RunOptions; configuration goes through the OTel SDK's global singleton.
//
// Product code adds its own dimensions (user, tenant, versions, ...) through
// RunOptions.SpanAttributes or WithSpanAttributes; they are copied onto every span the
// turn starts, so any single span can be filtered on them.
//
// captureContent is a per-Run decision, and may involve PII:
//   - true writes every model call's complete input messages, its output (text,
//     reasoning, tool calls), tool definitions, tool arguments and tool results, and the
//     turn's input and final answer. Nothing is truncated.
//   - false keeps only metadata: model, tokens, finish reason, latency
//
// The semconv package is deliberately not imported: gen_ai.* is still moving, and
// binding to one version of semconv would be brittle.

// tracerName identifies this instrumentation library process-wide.
const tracerName = "github.com/loomagent/loom"

// OTel attribute keys.
const (
	// ===== GenAI general =====
	attrGenAISpanKind       = "gen_ai.span.kind"
	attrGenAIOperationName  = "gen_ai.operation.name"
	attrGenAIProviderName   = "gen_ai.provider.name"
	attrGenAIConversationID = "gen_ai.conversation.id"
	attrGenAISessionID      = "gen_ai.session.id"
	attrGenAIAgentName      = "gen_ai.agent.name"

	// ===== LLM request =====
	attrGenAIRequestModel       = "gen_ai.request.model"
	attrGenAIRequestMaxTokens   = "gen_ai.request.max_tokens"
	attrGenAIRequestTemperature = "gen_ai.request.temperature"
	attrGenAIRequestTopP        = "gen_ai.request.top_p"
	attrGenAIRequestStop        = "gen_ai.request.stop_sequences"
	attrGenAIRequestIsStream    = "gen_ai.request.is_stream"
	attrGenAIRequestToolChoice  = "gen_ai.request.tool_choice"
	attrGenAIOutputType         = "gen_ai.output.type"

	// ===== LLM response =====
	attrGenAIResponseModel  = "gen_ai.response.model"
	attrGenAIResponseFinish = "gen_ai.response.finish_reasons"
	attrGenAITimeToFirstTok = "gen_ai.response.time_to_first_token" // nanoseconds

	// ===== Usage =====
	attrGenAIUsageInputTok     = "gen_ai.usage.input_tokens"
	attrGenAIUsageOutputTok    = "gen_ai.usage.output_tokens"
	attrGenAIUsageTotalTok     = "gen_ai.usage.total_tokens"
	attrGenAIUsageCacheReadTok = "gen_ai.usage.cache_read.input_tokens"
	attrGenAIUsageReasonTok    = "gen_ai.usage.reasoning_tokens"

	// ===== Content, written only with captureContent=true =====
	attrGenAIInputMessages   = "gen_ai.input.messages"
	attrGenAIOutputMessages  = "gen_ai.output.messages"
	attrGenAIToolDefinitions = "gen_ai.tool.definitions"

	// ===== Tool =====
	attrGenAIToolName     = "gen_ai.tool.name"
	attrGenAIToolType     = "gen_ai.tool.type"
	attrGenAIToolDesc     = "gen_ai.tool.description"
	attrGenAIToolCallID   = "gen_ai.tool.call.id"
	attrGenAIToolArgs     = "gen_ai.tool.call.arguments"
	attrGenAIToolResult   = "gen_ai.tool.call.result"
	attrGenAIToolFinished = "gen_ai.tool.call.status" // "ok" / "failed"

	// ===== Errors =====
	attrErrorType    = "error.type"
	attrErrorMessage = "error.message"

	// ===== loom's own =====
	attrLoomTurnIndex        = "loom.turn.index"
	attrLoomTurnPath         = "loom.turn.path"
	attrLoomConversationID   = "loom.conversation.id"
	attrLoomStepPath         = "loom.step.path"
	attrLoomStepLabel        = "loom.step.label"
	attrLoomLLMPurpose       = "loom.llm.purpose"
	attrLoomLLMCallID        = "loom.llm.call_id"
	attrLoomLLMInvocationID  = "loom.llm.invocation_id"
	attrLoomModelInstanceID  = "loom.model.instance_id"
	attrLoomModelSnapshotID  = "loom.model.snapshot_id"
	attrLoomLLMOutcome       = "loom.llm.outcome"
	attrLoomLLMErrorClass    = "loom.llm.error_class"
	attrLoomLLMAttempts      = "loom.llm.attempts"
	attrLoomAttemptID        = "loom.attempt.id"
	attrLoomAttemptOutcome   = "loom.attempt.outcome"
	attrLoomAttemptErrClass  = "loom.attempt.error_class"
	eventLoomAttemptStarted  = "loom.attempt.started"
	eventLoomAttemptFinished = "loom.attempt.finished"
	attrLoomCloseStatus      = "loom.close.status"
	attrLoomCloseCode        = "loom.close.code"
)

// gen_ai.span.kind values.
const (
	spanKindAgent = "AGENT"
	spanKindStep  = "STEP"
	spanKindLLM   = "LLM"
	spanKindTool  = "TOOL"
)

// The GenAI operation.name values.
const (
	genAIOpInvokeAgent = "invoke_agent"
	genAIOpReact       = "react"
	genAIOpChat        = "chat"
	genAIOpExecuteTool = "execute_tool"
)

// genAISystem turns ChatModel.Name() into a provider and a model. A name such as
// "deepseek/deepseek-v4-flash" gives the part before the slash as provider and the part
// after as model. Without a slash the whole string is the provider and the model field
// stays empty; individual providers may decide otherwise.
func genAISystem(modelName string) (system, model string) {
	for i := 0; i < len(modelName); i++ {
		if modelName[i] == '/' {
			return modelName[:i], modelName[i+1:]
		}
	}
	return modelName, ""
}

// loomTracer returns the global tracer the loom core uses. Without a configured
// TracerProvider it is the noop tracer, so every Start and End costs nothing.
func loomTracer() trace.Tracer {
	return otel.Tracer(tracerName)
}

// ===== Inherited span attributes =====

type spanAttributesKey struct{}

// WithSpanAttributes returns a ctx whose loom spans, started from it or from any ctx
// derived from it, all carry attrs in addition to their own attributes. It appends to
// attributes an outer ctx already carries; a later value for the same key wins.
//
// Run applies RunOptions.SpanAttributes this way, so they reach the turn, every step,
// every model call and every tool call. Product code may call it again inside a
// handler to add dimensions it learns later.
func WithSpanAttributes(ctx context.Context, attrs ...attribute.KeyValue) context.Context {
	if len(attrs) == 0 {
		return ctx
	}
	prev := spanAttributesFrom(ctx)
	merged := make([]attribute.KeyValue, 0, len(prev)+len(attrs))
	merged = append(merged, prev...)
	merged = append(merged, attrs...)
	return context.WithValue(ctx, spanAttributesKey{}, merged)
}

// SpanAttributesFrom returns the attributes WithSpanAttributes attached to ctx, so
// product code starting its own spans can carry the same dimensions.
func SpanAttributesFrom(ctx context.Context) []attribute.KeyValue {
	return append([]attribute.KeyValue(nil), spanAttributesFrom(ctx)...)
}

func spanAttributesFrom(ctx context.Context) []attribute.KeyValue {
	if ctx == nil {
		return nil
	}
	attrs, _ := ctx.Value(spanAttributesKey{}).([]attribute.KeyValue)
	return attrs
}

func startSpan(ctx context.Context, name string, kind trace.SpanKind, attrs ...attribute.KeyValue) (context.Context, trace.Span) {
	inherited := spanAttributesFrom(ctx)
	all := make([]attribute.KeyValue, 0, len(inherited)+len(attrs))
	all = append(all, inherited...)
	all = append(all, attrs...)
	return loomTracer().Start(ctx, name, trace.WithSpanKind(kind), trace.WithAttributes(all...))
}

// ===== LLM span =====

// startLLMSpan starts a GenAI chat span. It returns a ctx carrying the span and the span
// itself, which the caller must End through finalizeLLMSpan. With captureContent the
// complete request is recorded: every message as the model receives it, the tool
// definitions and the tool choice.
func startLLMSpan(ctx context.Context, model ChatModel, req ChatRequest, purpose string, captureContent bool) (context.Context, trace.Span) {
	system, modelName := genAISystem(model.Name())
	// The span name follows the "{operation} {model}" shape the GenAI semconv suggests
	name := genAIOpChat
	if modelName != "" {
		name = genAIOpChat + " " + modelName
	} else if system != "" {
		name = genAIOpChat + " " + system
	}
	attrs := []attribute.KeyValue{
		attribute.String(attrGenAISpanKind, spanKindLLM),
		attribute.String(attrGenAIOperationName, genAIOpChat),
		attribute.String(attrGenAIProviderName, system),
		attribute.String(attrGenAIRequestModel, modelName),
		attribute.Bool(attrGenAIRequestIsStream, true),
	}
	if purpose != "" {
		attrs = append(attrs, attribute.String(attrLoomLLMPurpose, purpose))
	}
	if req.MaxTokens != nil {
		attrs = append(attrs, attribute.Int(attrGenAIRequestMaxTokens, *req.MaxTokens))
	}
	if req.Temperature != nil {
		attrs = append(attrs, attribute.Float64(attrGenAIRequestTemperature, *req.Temperature))
	}
	if req.TopP != nil {
		attrs = append(attrs, attribute.Float64(attrGenAIRequestTopP, *req.TopP))
	}
	if len(req.Stop) > 0 {
		attrs = append(attrs, attribute.StringSlice(attrGenAIRequestStop, req.Stop))
	}
	if req.ToolChoice != nil {
		choice := string(req.ToolChoice.Mode)
		if req.ToolChoice.Name != "" {
			choice += ":" + req.ToolChoice.Name
		}
		attrs = append(attrs, attribute.String(attrGenAIRequestToolChoice, choice))
	}
	if req.StructuredOutput != nil {
		attrs = append(attrs, attribute.String(attrGenAIOutputType, "json"))
	} else {
		attrs = append(attrs, attribute.String(attrGenAIOutputType, "text"))
	}
	if captureContent {
		if len(req.Messages) > 0 {
			attrs = append(attrs, attribute.String(attrGenAIInputMessages, marshalForSpan(otelMessages(req.Messages))))
		}
		if len(req.Tools) > 0 {
			attrs = append(attrs, attribute.String(attrGenAIToolDefinitions, marshalForSpan(otelToolDefinitions(req.Tools))))
		}
	}
	// The invocation exists before the span does: callModelOnce, StreamLLMToStep and
	// StreamFinalToStep all prepare it first. Writing its IDs here lets a host join the
	// span to its own lifecycle journal without another lookup.
	if inv := InvocationFromContext(ctx); inv.InvocationID != "" {
		attrs = append(attrs,
			attribute.String(attrLoomLLMCallID, inv.CallID),
			attribute.String(attrLoomLLMInvocationID, inv.InvocationID),
		)
		if ref := inv.ModelInfo.Ref; ref.InstanceID != "" || ref.SnapshotID != "" {
			attrs = append(attrs,
				attribute.String(attrLoomModelInstanceID, ref.InstanceID),
				attribute.String(attrLoomModelSnapshotID, ref.SnapshotID),
			)
		}
	}
	ctx, span := startSpan(ctx, name, trace.SpanKindClient, attrs...)
	return context.WithValue(ctx, llmSpanKey{}, span), span
}

// llmSpanKey marks the LLM span of the current model call, so lifecycle records
// annotate that span and never a parent that merely happens to be in ctx.
type llmSpanKey struct{}

// annotateLLMSpan mirrors a lifecycle event onto the LLM span: attempts become span
// events, the terminal record sets the outcome. It touches the span only; delivery
// to the observer is unaffected.
func annotateLLMSpan(ctx context.Context, event LifecycleEvent, attempts int) {
	span, _ := ctx.Value(llmSpanKey{}).(trace.Span)
	if span == nil || !span.IsRecording() {
		return
	}
	switch event.Kind {
	case "attempt_started":
		span.AddEvent(eventLoomAttemptStarted, trace.WithAttributes(attribute.String(attrLoomAttemptID, event.AttemptID)))
	case "attempt_finished":
		attrs := []attribute.KeyValue{
			attribute.String(attrLoomAttemptID, event.AttemptID),
			attribute.String(attrLoomAttemptOutcome, event.Outcome),
		}
		if event.Err != nil {
			attrs = append(attrs, attribute.String(attrLoomAttemptErrClass, event.ErrorClass.String()))
		}
		span.AddEvent(eventLoomAttemptFinished, trace.WithAttributes(attrs...))
	case "call_finished":
		attrs := []attribute.KeyValue{
			attribute.String(attrLoomLLMOutcome, event.Outcome),
			attribute.Int(attrLoomLLMAttempts, attempts),
		}
		if event.Err != nil {
			attrs = append(attrs, attribute.String(attrLoomLLMErrorClass, event.ErrorClass.String()))
		}
		span.SetAttributes(attrs...)
	}
}

// finalizeLLMSpan fills the response attributes and ends the span when the call
// returns. A non-nil err records the error and sets Status=Error; otherwise Status is
// Ok.
func finalizeLLMSpan(span trace.Span, resp *ChatResponse, captureContent bool, err error) {
	if resp != nil {
		attrs := []attribute.KeyValue{
			attribute.String(attrGenAIResponseModel, resp.Model),
		}
		attrs = append(attrs, usageAttributes(resp.Usage)...)
		if resp.FinishReason != "" {
			attrs = append(attrs, attribute.StringSlice(attrGenAIResponseFinish, []string{string(resp.FinishReason)}))
		}
		span.SetAttributes(attrs...)
		if captureContent {
			span.SetAttributes(attribute.String(attrGenAIOutputMessages, marshalForSpan([]otelMessage{otelOutputMessage(resp)})))
		}
	}
	if err != nil {
		recordSpanOutcome(span, err)
		span.End()
		return
	}
	span.SetStatus(codes.Ok, "")
	span.End()
}

func usageAttributes(u Usage) []attribute.KeyValue {
	attrs := []attribute.KeyValue{
		attribute.Int64(attrGenAIUsageInputTok, int64(u.PromptTokens)),
		attribute.Int64(attrGenAIUsageOutputTok, int64(u.CompletionTokens)),
		attribute.Int64(attrGenAIUsageCacheReadTok, int64(u.CachedTokens)),
		attribute.Int64(attrGenAIUsageReasonTok, int64(u.ReasoningTokens)),
	}
	total := u.TotalTokens
	if total == 0 {
		total = u.PromptTokens + u.CompletionTokens
	}
	return append(attrs, attribute.Int64(attrGenAIUsageTotalTok, int64(total)))
}

// traceStream wraps a model stream so the LLM span records the time to the first frame
// that carries anything: text, reasoning, tool calls or a finish reason.
func traceStream(stream Stream, span trace.Span, started time.Time) Stream {
	if stream == nil || !span.IsRecording() {
		return stream
	}
	return &tracedStream{Stream: stream, span: span, started: started}
}

type tracedStream struct {
	Stream
	span    trace.Span
	started time.Time
	seen    bool
}

func (s *tracedStream) Recv() (*Chunk, error) {
	chunk, err := s.Stream.Recv()
	if !s.seen && chunk != nil && (chunk.ContentDelta != "" || chunk.ReasoningContentDelta != "" || len(chunk.ToolCallDeltas) > 0 || chunk.FinishReason != "") {
		s.seen = true
		s.span.SetAttributes(attribute.Int64(attrGenAITimeToFirstTok, time.Since(s.started).Nanoseconds()))
	}
	return chunk, err
}

// ===== Tool span =====

// startToolSpan starts an execute_tool span for runOneTool, returning a ctx carrying
// the span and the span itself.
func startToolSpan(ctx context.Context, call ToolCall, info *ToolInfo, captureContent bool) (context.Context, trace.Span) {
	attrs := []attribute.KeyValue{
		attribute.String(attrGenAISpanKind, spanKindTool),
		attribute.String(attrGenAIOperationName, genAIOpExecuteTool),
		attribute.String(attrGenAIToolName, call.Name),
		attribute.String(attrGenAIToolType, "function"),
		attribute.String(attrGenAIToolCallID, call.ID),
	}
	if info != nil && info.Description != "" {
		attrs = append(attrs, attribute.String(attrGenAIToolDesc, info.Description))
	}
	if captureContent && call.Arguments != "" {
		attrs = append(attrs, attribute.String(attrGenAIToolArgs, call.Arguments))
	}
	return startSpan(ctx, genAIOpExecuteTool+" "+call.Name, trace.SpanKindInternal, attrs...)
}

// finalizeToolSpan closes a tool. A non-nil invokeErr sets Status=Error, records the
// error, and marks tool.call.status="failed", unless it is a cancellation, which marks
// "cancelled" and leaves the status Unset (see recordSpanOutcome); otherwise Status is Ok with
// tool.call.status="ok". With captureContent the output is recorded either way, since a
// failing tool may still have produced text the model sees.
func finalizeToolSpan(span trace.Span, output string, captureContent bool, invokeErr error) {
	if captureContent && output != "" {
		span.SetAttributes(attribute.String(attrGenAIToolResult, output))
	}
	if invokeErr != nil {
		if IsCancelError(invokeErr) {
			span.SetAttributes(attribute.String(attrGenAIToolFinished, "cancelled"))
		} else {
			span.SetAttributes(attribute.String(attrGenAIToolFinished, "failed"))
		}
		recordSpanOutcome(span, invokeErr)
		span.End()
		return
	}
	span.SetAttributes(attribute.String(attrGenAIToolFinished, "ok"))
	span.SetStatus(codes.Ok, "")
	span.End()
}

// ===== Turn span =====

// startTurnSpan starts the Turn root span for Run. The conversation id goes to
// gen_ai.conversation.id and gen_ai.session.id, which lets a backend aggregate the
// traces of one conversation; the turn's input goes to gen_ai.input.messages.
func startTurnSpan(ctx context.Context, st *turnState, input UserMessage) (context.Context, trace.Span) {
	name := genAIOpInvokeAgent
	if st.agentName != "" {
		name += " " + st.agentName
	}
	attrs := []attribute.KeyValue{
		attribute.String(attrGenAISpanKind, spanKindAgent),
		attribute.String(attrGenAIOperationName, genAIOpInvokeAgent),
		attribute.Int64(attrLoomTurnIndex, int64(st.turnIdx)),
		attribute.String(attrLoomTurnPath, st.turnPath),
		attribute.String(attrLoomConversationID, st.conversationID),
	}
	if st.agentName != "" {
		attrs = append(attrs, attribute.String(attrGenAIAgentName, st.agentName))
	}
	// Other metadata passes through: user_id, chat_mode_id, and whatever else product
	// code defines
	for k, v := range st.metadata {
		attrs = append(attrs, attribute.String("loom.metadata."+k, v))
	}
	if st.captureContent && len(input.Parts) > 0 {
		msg := otelMessage{Role: string(RoleUser), Parts: otelContentParts(input.Parts)}
		attrs = append(attrs, attribute.String(attrGenAIInputMessages, marshalForSpan([]otelMessage{msg})))
	}
	return startSpan(ctx, name, trace.SpanKindInternal, attrs...)
}

// turnIdentityAttributes are the conversation attributes every span of a turn carries.
func turnIdentityAttributes(st *turnState) []attribute.KeyValue {
	return []attribute.KeyValue{
		attribute.String(attrGenAIConversationID, st.conversationID),
		attribute.String(attrGenAISessionID, st.conversationID),
		attribute.Int64(attrLoomTurnIndex, int64(st.turnIdx)),
	}
}

// finalizeTurnSpan closes a Turn, turning CloseReason into the span Status. The caller
// holds st.mu.
func finalizeTurnSpan(span trace.Span, st *turnState) {
	// At close time totalUsage is the turn's total tokens; putting it on the root span
	// makes aggregation easy
	span.SetAttributes(usageAttributes(st.totalUsage)...)
	if st.captureContent {
		if text, ok := finalAnswerText(st.items); ok {
			msg := otelMessage{Role: string(RoleAssistant), Parts: []otelPart{{Type: "text", Content: text}}, FinishReason: "stop"}
			span.SetAttributes(attribute.String(attrGenAIOutputMessages, marshalForSpan([]otelMessage{msg})))
		}
	}
	if st.closeReason != nil {
		status := statusFromCloseReason(st.closeReason)
		span.SetAttributes(
			attribute.String(attrLoomCloseStatus, string(status)),
			attribute.String(attrLoomCloseCode, string(st.closeReason.Code)),
		)
		switch status {
		case TurnStatusQueued:
			recordSpanError(span, fmt.Errorf("a queued turn must not carry a close_reason"))
		case TurnStatusInProgress:
			recordSpanError(span, fmt.Errorf("an in_progress turn must not carry a close_reason"))
		case TurnStatusCompleted:
			span.SetStatus(codes.Ok, "")
		case TurnStatusFailed:
			if st.closeReason.Cause != nil {
				span.RecordError(st.closeReason.Cause)
			}
			span.SetAttributes(
				attribute.String(attrErrorType, string(st.closeReason.Code)),
				attribute.String(attrErrorMessage, st.closeReason.Message),
			)
			span.SetStatus(codes.Error, st.closeReason.Message)
		case TurnStatusCancelled:
			// Cancelled is not an error, whether the user asked or it timed out, so it
			// stays Unset
		default:
			recordSpanError(span, fmt.Errorf("unknown turn close status: %s", status))
		}
	}
	span.End()
}

// finalAnswerText returns the text of the last completed final_answer anywhere in the
// item tree.
func finalAnswerText(items []Item) (string, bool) {
	var text string
	var found bool
	var walk func([]Item)
	walk = func(list []Item) {
		for _, it := range list {
			if it.Kind == ItemKindFinalAnswer && it.Status == ItemStatusCompleted {
				text, found = it.Text, true
			}
			if len(it.Children) > 0 {
				walk(it.Children)
			}
		}
	}
	walk(items)
	return text, found
}

// ===== Step span =====

// startStepSpan starts a child step span for a Step closure.
func startStepSpan(ctx context.Context, path, label string) (context.Context, trace.Span) {
	name := genAIOpReact
	if label != "" {
		name = genAIOpReact + " " + label
	}
	return startSpan(ctx, name, trace.SpanKindInternal,
		attribute.String(attrGenAISpanKind, spanKindStep),
		attribute.String(attrGenAIOperationName, genAIOpReact),
		attribute.String(attrLoomStepPath, path),
		attribute.String(attrLoomStepLabel, label),
	)
}

// finalizeStepSpan is called when a Step closure returns.
func finalizeStepSpan(span trace.Span, fnErr error) {
	if fnErr != nil {
		recordSpanOutcome(span, fnErr)
	} else {
		span.SetStatus(codes.Ok, "")
	}
	span.End()
}

// attrLoomCancelled marks a model call, tool or step the turn's cancellation interrupted.
const attrLoomCancelled = "loom.cancelled"

// recordSpanOutcome records how a model call, tool or step ended with err. A
// cancellation (IsCancelError: the user stopped, the turn timed out, the host shut down
// or an external control plane cancelled it) is not an error of that operation: like the
// cancelled turn's AGENT span, the status stays Unset, loom.cancelled=true and a
// "cancelled" event keep the cause. Anything else is recorded as an error.
func recordSpanOutcome(span trace.Span, err error) {
	if IsCancelError(err) {
		span.SetAttributes(attribute.Bool(attrLoomCancelled, true))
		span.AddEvent("cancelled", trace.WithAttributes(attribute.String(attrErrorMessage, err.Error())))
		return
	}
	recordSpanError(span, err)
}

func recordSpanError(span trace.Span, err error) {
	span.RecordError(err)
	span.SetAttributes(
		attribute.String(attrErrorType, fmt.Sprintf("%T", err)),
		attribute.String(attrErrorMessage, err.Error()),
	)
	span.SetStatus(codes.Error, err.Error())
}

// ===== OTel message encoding =====

// otelPart is one part of an OTel GenAI message: text, reasoning, tool_call,
// tool_call_response or uri.
type otelPart struct {
	Type      string          `json:"type"`
	Content   string          `json:"content,omitempty"`
	ID        string          `json:"id,omitempty"`
	Name      string          `json:"name,omitempty"`
	Arguments json.RawMessage `json:"arguments,omitempty"`
	Response  string          `json:"response,omitempty"`
	Modality  string          `json:"modality,omitempty"`
	URI       string          `json:"uri,omitempty"`
}

type otelMessage struct {
	Role         string     `json:"role"`
	Parts        []otelPart `json:"parts"`
	Name         string     `json:"name,omitempty"`
	FinishReason string     `json:"finish_reason,omitempty"`
}

func otelMessages(msgs []Message) []otelMessage {
	out := make([]otelMessage, 0, len(msgs))
	for _, m := range msgs {
		out = append(out, otelInputMessage(m))
	}
	return out
}

func otelInputMessage(m Message) otelMessage {
	msg := otelMessage{Role: string(m.Role), Name: m.Name}
	if m.Role == RoleTool {
		msg.Parts = []otelPart{{Type: "tool_call_response", ID: m.ToolCallID, Response: TextOf(m.Parts)}}
		return msg
	}
	if m.ReasoningContent != "" {
		msg.Parts = append(msg.Parts, otelPart{Type: "reasoning", Content: m.ReasoningContent})
	}
	msg.Parts = append(msg.Parts, otelContentParts(m.Parts)...)
	msg.Parts = append(msg.Parts, otelToolCalls(m.ToolCalls)...)
	if msg.Parts == nil {
		msg.Parts = []otelPart{}
	}
	return msg
}

func otelOutputMessage(resp *ChatResponse) otelMessage {
	msg := otelMessage{Role: string(RoleAssistant), FinishReason: string(resp.FinishReason)}
	if resp.ReasoningContent != "" {
		msg.Parts = append(msg.Parts, otelPart{Type: "reasoning", Content: resp.ReasoningContent})
	}
	if resp.Content != "" {
		msg.Parts = append(msg.Parts, otelPart{Type: "text", Content: resp.Content})
	}
	msg.Parts = append(msg.Parts, otelToolCalls(resp.ToolCalls)...)
	if msg.Parts == nil {
		msg.Parts = []otelPart{}
	}
	return msg
}

func otelContentParts(parts []ContentPart) []otelPart {
	out := make([]otelPart, 0, len(parts))
	for _, p := range parts {
		switch p.Type {
		case ContentImage:
			out = append(out, otelPart{Type: "uri", Modality: "image", URI: p.ImageURL})
		default:
			if p.Text != "" {
				out = append(out, otelPart{Type: "text", Content: p.Text})
			}
		}
	}
	return out
}

func otelToolCalls(calls []ToolCall) []otelPart {
	out := make([]otelPart, 0, len(calls))
	for _, c := range calls {
		out = append(out, otelPart{Type: "tool_call", ID: c.ID, Name: c.Name, Arguments: rawJSONOrString(c.Arguments)})
	}
	return out
}

// rawJSONOrString keeps valid JSON arguments as structured JSON and wraps anything
// else, such as a truncated stream, as a JSON string so nothing is lost.
func rawJSONOrString(s string) json.RawMessage {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	if json.Valid([]byte(s)) {
		return json.RawMessage(s)
	}
	b, _ := json.Marshal(s)
	return b
}

type otelToolDefinition struct {
	Type        string `json:"type"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Parameters  any    `json:"parameters,omitempty"`
}

func otelToolDefinitions(tools []*ToolInfo) []otelToolDefinition {
	out := make([]otelToolDefinition, 0, len(tools))
	for _, t := range tools {
		if t == nil {
			continue
		}
		def := otelToolDefinition{Type: "function", Name: t.Name, Description: t.Description}
		if t.Parameters != nil {
			def.Parameters = t.Parameters
		}
		out = append(out, def)
	}
	return out
}

// marshalForSpan serializes a value into a JSON string, falling back to a placeholder on
// failure so a serialization error cannot spoil the span.
func marshalForSpan(v any) string {
	b, err := jsonv2.Marshal(v)
	if err != nil {
		return "<marshal error: " + err.Error() + ">"
	}
	return string(b)
}
