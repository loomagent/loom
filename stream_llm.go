package loom

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"go.opentelemetry.io/otel/trace"
)

// StreamLLMToStep bridges a streaming LLM response to Writer output:
//   - a reasoning_content chunk is emitted to a reasoning item as it arrives
//   - a content chunk accumulates into the returned ChatResponse.Content rather than
//     writing an item, leaving product code to write the final answer or skip it
//   - tool_call chunks are assembled into complete ToolCalls by Index
//
// Reasoning opens lazily:
//   - a model that returns no reasoning_content gets no reasoning item and no empty
//     item
//   - a model that reasons opens the StreamReasoning closure on the first chunk, and
//     flushes whatever accumulated before it
//
// The returned ChatResponse carries Content, ReasoningContent, ToolCalls, Usage,
// FinishReason, and Model. ReasoningContent holds the whole reasoning text, because
// DeepSeek's thinking mode requires the previous assistant message's
// reasoning_content to be passed back unchanged across a multi-turn tool-calling
// loop; otherwise the API reports "The reasoning_content in the thinking mode must be
// passed back to the API". That same reasoning also lands in an item through
// ReasoningStream, so product code only needs to take resp.ReasoningContent into the
// next round for protocol compliance, not to write another item.
//
// A typical ReAct loop in product code:
//
//	for {
//	    resp, err := loom.StreamLLMToStep(ctx, w, "react.main", model, req)
//	    if err != nil { return err }
//	    if len(resp.ToolCalls) == 0 {
//	        return w.FinalAnswer(ctx, resp.Content)
//	    }
//	    results, _ := loom.ExecuteToolCalls(ctx, w, registry, resp.ToolCalls)
//	    // append to msgs for the next round
//	}
func StreamLLMToStep(
	ctx context.Context,
	w Writer,
	purpose string,
	model ChatModel,
	req ChatRequest,
) (*ChatResponse, error) {
	if err := ValidateChatRequest(req); err != nil {
		return nil, LocalRequestError(err)
	}
	ctx = WithCallScope(ctx, purpose)
	info := DescribeModel(model)
	ctx = modelObserverContext(ctx, model)
	ctx = prepareInvocation(ctx, info, true)
	// OTel: start the LLM span, following the GenAI semantic conventions.
	// captureContent, which comes through turnState, decides whether the prompt and the
	// completion are written to span attributes.
	captureContent := false
	if sa, ok := w.(scopeAccessor); ok {
		captureContent = sa.underlyingScope().state.captureContent
	}
	llmCtx, llmSpan := startLLMSpan(ctx, model, req, purpose, captureContent)
	// Every way out of the call ends the span exactly once: a return goes through the
	// finalizeLLMSpan below, and a panic is recorded as the span's error before it
	// continues to the caller.
	finalized := false
	defer func() {
		if finalized {
			return
		}
		recovered := recover()
		finalizeLLMSpan(llmSpan, nil, captureContent, fmt.Errorf("loom: StreamLLMToStep panicked: %v", recovered))
		panic(recovered)
	}()
	resp, err := streamStep(llmCtx, w, purpose, model, req, info, llmSpan)
	finalized = true
	// OTel: fill the response attributes (usage, model, finish_reason, completion) and
	// end the span, or record the error.
	finalizeLLMSpan(llmSpan, resp, captureContent, err)
	return resp, err
}

// streamStep runs one streamed call under the LLM span its caller started and ends, and
// returns the response or the first error. ctx already carries that span, so the
// reasoning and tool-call writes nest under it.
func streamStep(
	ctx context.Context,
	w Writer,
	purpose string,
	model ChatModel,
	req ChatRequest,
	info ModelInfo,
	llmSpan trace.Span,
) (*ChatResponse, error) {
	llmStarted := time.Now()
	stream, err := ObserveStream(ctx, info, func(callCtx context.Context) (Stream, error) { return model.Stream(callCtx, req) }, WithObservedRequest(req))
	stream = traceStream(stream, llmSpan, llmStarted)
	if err != nil {
		return nil, err
	}
	defer func() {
		_ = stream.Close()
	}()

	acc := &stepAccumulator{
		content:           strings.Builder{},
		bufferedReasoning: strings.Builder{},
		totalReasoning:    strings.Builder{},
		reasoningDetails:  nil,
		toolCalls:         map[int]*ToolCall{},
		toolCallsOrder:    nil,
		usage:             nil,
		finishReason:      "",
		modelID:           "",
		reasoningGuard:    reasoningLoopGuard{lastCheckedLen: 0},
		argsGuard:         runawayToolArgsGuard{byIndex: nil},
	}

	// Stage 1: consume the stream until the first reasoning chunk or EOF.
	reasoningSeen, err := acc.consumeUntilReasoning(ctx, stream)
	if err != nil {
		return nil, err
	}

	// Stage 2: open StreamReasoning only when there is reasoning.
	if reasoningSeen {
		rsErr := w.StreamReasoning(ctx, "", func(rs ReasoningStream) error { return acc.streamReasoning(ctx, rs, stream) })
		if rsErr != nil {
			return nil, rsErr
		}
	}

	// Stage 3: collect the accumulated tool calls and build the ChatResponse.
	resp := acc.response(w)
	sanitizeStepDSML(ctx, "step", resp, req.Tools, func() string { return resolveCallID(w) })

	// Stage 4: emit LLMCalled, so a sink can accumulate usage at the step and turn
	// level. Without a usage frame it is not emitted, which avoids polluting the
	// accumulated fields and an empty UPDATE. The turn root and any step use the same
	// logic: the scope accumulates along the index chain.
	if acc.usage != nil && nonZeroUsage(*acc.usage) {
		if sa, ok := w.(scopeAccessor); ok {
			scope := sa.underlyingScope()
			scope.state.emitLLMCalled(ctx, scope, acc.modelID, purpose, *acc.usage, info, acc.modelID)
		}
	}
	return resp, nil
}

// stepAccumulator collects one streamed step response.
type stepAccumulator struct {
	content           strings.Builder
	bufferedReasoning strings.Builder
	totalReasoning    strings.Builder  // the whole reasoning, for the protocol handoff in resp.ReasoningContent
	reasoningDetails  []jsontext.Value // the provider's structured blocks, in arrival order
	toolCalls         map[int]*ToolCall
	toolCallsOrder    []int
	usage             *Usage
	finishReason      FinishReason
	modelID           string
	reasoningGuard    reasoningLoopGuard
	argsGuard         runawayToolArgsGuard
}

// consume handles one chunk. With rs non-nil, reasoning is emitted live; otherwise
// it accumulates in the buffer. totalReasoning always accumulates, for the protocol
// handoff, independently of the rs and buffer branches.
func (a *stepAccumulator) consume(ctx context.Context, chunk *Chunk, rs ReasoningStream) error {
	// The provider builds its structured sequence by concatenating the frames in order, so
	// the elements are spliced as they arrive and never re-encoded: the endpoint asks for
	// the blocks back unchanged and in that order. A frame may carry blocks without any
	// reasoning text, which is why this is not inside the branch below.
	if len(chunk.ReasoningDetails) > 0 {
		var elements []jsontext.Value
		if unmarshalErr := jsonv2.Unmarshal(chunk.ReasoningDetails, &elements); unmarshalErr == nil {
			a.reasoningDetails = append(a.reasoningDetails, elements...)
		}
	}
	if chunk.ReasoningContentDelta != "" {
		a.totalReasoning.WriteString(chunk.ReasoningContentDelta)
		if guardErr := a.reasoningGuard.check(a.totalReasoning.String()); guardErr != nil {
			return guardErr
		}
		if rs == nil {
			a.bufferedReasoning.WriteString(chunk.ReasoningContentDelta)
		} else if appendTextErr := rs.AppendText(ctx, chunk.ReasoningContentDelta); appendTextErr != nil {
			return appendTextErr
		}
	}
	if chunk.ContentDelta != "" {
		a.content.WriteString(chunk.ContentDelta)
	}
	if argsErr := a.addToolCallDeltas(chunk.ToolCallDeltas); argsErr != nil {
		return argsErr
	}
	if chunk.FinishReason != "" {
		a.finishReason = chunk.FinishReason
	}
	if chunk.Usage != nil {
		a.usage = chunk.Usage
	}
	if chunk.Model != "" {
		a.modelID = chunk.Model
	}
	return nil
}

func (a *stepAccumulator) addToolCallDeltas(deltas []ToolCallDelta) error {
	for _, d := range deltas {
		cur, ok := a.toolCalls[d.Index]
		if !ok {
			cur = &ToolCall{ID: d.ID, Name: d.Name, Arguments: ""}
			a.toolCalls[d.Index] = cur
			a.toolCallsOrder = append(a.toolCallsOrder, d.Index)
		}
		if guardErr := a.argsGuard.checkDelta(d.Index, d.Arguments); guardErr != nil {
			return guardErr
		}
		cur.Arguments += d.Arguments
	}
	return nil
}

// consumeUntilReasoning buffers frames until the first reasoning frame or EOF,
// and reports whether reasoning was seen.
func (a *stepAccumulator) consumeUntilReasoning(ctx context.Context, stream Stream) (bool, error) {
	for {
		chunk, recvErr := stream.Recv()
		if errors.Is(recvErr, io.EOF) {
			return false, nil // no reasoning at all
		}
		if recvErr != nil {
			return false, recvErr
		}
		if chunk == nil {
			continue
		}
		if consumeErr := a.consume(ctx, chunk, nil); consumeErr != nil {
			return false, consumeErr
		}
		if chunk.ReasoningContentDelta != "" {
			return true, nil
		}
	}
}

// streamReasoning flushes the buffered reasoning to rs and consumes the rest of
// the stream with reasoning emitted live.
func (a *stepAccumulator) streamReasoning(ctx context.Context, rs ReasoningStream, stream Stream) error {
	// Flush what stage 1 accumulated, from the first reasoning chunk to here
	if buf := a.bufferedReasoning.String(); buf != "" {
		if appendTextErr := rs.AppendText(ctx, buf); appendTextErr != nil {
			return appendTextErr
		}
		a.bufferedReasoning.Reset()
	}
	// Keep consuming the rest of the stream
	for {
		chunk, recvErr := stream.Recv()
		if errors.Is(recvErr, io.EOF) {
			return nil
		}
		if recvErr != nil {
			return recvErr
		}
		if chunk == nil {
			continue
		}
		if consumeErr := a.consume(ctx, chunk, rs); consumeErr != nil {
			return consumeErr
		}
	}
}

// response builds the ChatResponse from the accumulated frames.
// Note that no tool_call item is written here. ExecuteToolCalls and runOneTool write
// it just before invoking, which keeps tool_call and tool_result paired and avoids
// a dangling item when product code decides to skip a call. When the model supplied
// no ID, one is assigned from the turn's internal counter.
func (a *stepAccumulator) response(w Writer) *ChatResponse {
	var calls []ToolCall
	for _, idx := range a.toolCallsOrder {
		c := a.toolCalls[idx]
		if c == nil {
			continue // unreachable: order and map are appended together
		}
		if c.ID == "" {
			c.ID = resolveCallID(w)
		}
		calls = append(calls, *c)
	}

	resp := &ChatResponse{
		Content:          a.content.String(),
		ReasoningContent: a.totalReasoning.String(),
		ReasoningDetails: joinJSONElements(a.reasoningDetails),
		ToolCalls:        calls,
		FinishReason:     a.finishReason,
		Model:            a.modelID,
		Usage:            Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0},
	}
	if a.usage != nil {
		resp.Usage = *a.usage
	}
	return resp
}

// joinJSONElements writes raw JSON values back out as one array, keeping their bytes and their
// order. A provider that returns structured reasoning wants exactly the blocks it sent, so
// re-encoding them through a Go value would be a change it did not ask for.
func joinJSONElements(elements []jsontext.Value) jsontext.Value {
	if len(elements) == 0 {
		return nil
	}
	var out bytes.Buffer
	out.WriteByte('[')
	for index, element := range elements {
		if index > 0 {
			out.WriteByte(',')
		}
		out.Write(element)
	}
	out.WriteByte(']')
	return out.Bytes()
}
