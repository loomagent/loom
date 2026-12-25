package loom

import (
	"context"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
)

// ErrToolCallInFinalAnswer reports a tool call in a response that must contain
// only reasoning and answer text. The call is never executed.
var ErrToolCallInFinalAnswer = errors.New("loom: the model called a tool in the final answer")

// ErrEmptyFinalAnswer reports a normally terminated response with no answer text.
var ErrEmptyFinalAnswer = errors.New("loom: the model returned an empty final answer")

// StreamLLMToFinalAnswer streams optional reasoning and answer text to separate
// items. Each nonempty delta reaches the Writer before the next frame is read.
// Reasoning opens only when present; the final_answer opens at its first content
// delta. A successful return commits the Turn, so the caller must not subsequently
// call FinalAnswer. The request must contain no tools.
//
// Normal stop, nonempty content, and successful stream consumption are required
// before committing. On error the partial items remain available, but the answer
// is not committed. Use RunOptions.StrictSink for mandatory persistence.
// This helper does not retry a partially delivered answer.
//
// Tools may stay attached with ToolChoice auto (or nil) only to keep the prompt
// prefix identical to the earlier tool rounds, so providers that render tool
// definitions into the prompt can reuse their prompt cache. Such tools are never
// executed. A tool call before any answer text returns ErrToolCallInFinalAnswer
// with nothing committed and any reasoning item completed, so the caller can ask
// again; once answer text has started, tool call deltas are discarded and a
// tool_calls finish counts as a normal stop. A request without tools keeps the
// strict contract: any tool call fails the answer.
func StreamLLMToFinalAnswer(ctx context.Context, w TurnWriter, purpose string, model ChatModel, req ChatRequest) (response *ChatResponse, retErr error) { //nolint:nonamedreturns // the deferred span reads both results, and the result names are part of the documented signature
	captureContent, err := checkFinalAnswerCall(ctx, w, model, req)
	if err != nil {
		return nil, err
	}
	ctx = WithCallScope(ctx, purpose)
	info := DescribeModel(model)
	ctx = modelObserverContext(ctx, model)
	ctx = prepareInvocation(ctx, info, true)
	ctx, span := startLLMSpan(ctx, model, req, purpose, captureContent)
	defer func() { finalizeLLMSpan(span, response, captureContent, retErr) }()
	llmStarted := time.Now()
	stream, err := ObserveStream(ctx, info, func(callCtx context.Context) (Stream, error) { return model.Stream(callCtx, req) }, WithObservedRequest(req))
	stream = traceStream(stream, span, llmStarted)
	if err != nil {
		return nil, err
	}
	defer func() { _ = stream.Close() }()
	response = &ChatResponse{Content: "", ReasoningContent: "", ReasoningDetails: nil, ToolCalls: nil, FinishReason: "", Usage: Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, Model: ""}
	f := &finalAnswerStreamer{
		w:              w,
		stream:         stream,
		purpose:        purpose,
		info:           info,
		response:       response,
		content:        strings.Builder{},
		reasoning:      strings.Builder{},
		details:        nil,
		usage:          nil,
		usageReported:  false,
		pending:        nil,
		firstContent:   "",
		answer:         nil,
		prefixTools:    len(req.Tools) > 0,
		toolCalled:     false,
		reasoningGuard: reasoningLoopGuard{lastCheckedLen: 0},
		argsGuard:      runawayToolArgsGuard{byIndex: nil},
		dsmlFilter:     dsmlFinalStreamFilter{hold: "", inBlock: false, blockBuf: strings.Builder{}, blockLeadingWS: "", blockOpenLen: 0, blockConfirmed: false, strippedOrphans: false, strippedBlocks: false},
		dsmlFlushed:    false,
	}
	// Settle usage before the final answer commits. The deferred call also covers
	// failures while opening or consuming a stream, without counting usage twice.
	defer f.settle(ctx)

	if consumeErr := f.consume(ctx, nil); consumeErr != nil {
		return response, consumeErr
	}
	if f.toolCalled {
		return response, f.drain()
	}
	if f.firstContent == "" {
		if tail := f.flushDSML(ctx); tail != "" {
			f.content.WriteString(tail)
			f.firstContent = tail
		}
	}
	if f.firstContent == "" {
		return response, f.finish(ctx)
	}
	err = w.StreamFinalAnswer(ctx, func(fs FinalAnswerStream) error { return f.deliver(ctx, fs) })
	if err == nil {
		err = finalStreamWriteError(ctx, w)
	}
	return response, err
}

// checkFinalAnswerCall validates the arguments and the Turn before a final
// answer call, and reports whether the Turn captures content.
func checkFinalAnswerCall(ctx context.Context, w TurnWriter, model ChatModel, req ChatRequest) (bool, error) {
	if w == nil || model == nil {
		return false, errors.New("loom.StreamLLMToFinalAnswer: writer and model are required")
	}
	if req.ToolChoice != nil && (req.ToolChoice.Mode == ToolChoiceRequired || req.ToolChoice.Mode == ToolChoiceSpecific) {
		return false, errors.New("loom.StreamLLMToFinalAnswer: request must not require a tool call")
	}
	if len(req.Tools) == 0 && req.ToolChoice != nil && req.ToolChoice.Mode != ToolChoiceNone {
		return false, errors.New("loom.StreamLLMToFinalAnswer: request must disable tools")
	}
	if err := ValidateChatRequest(req); err != nil {
		return false, LocalRequestError(err)
	}
	provider, modelName := SplitModelName(model.Name())
	if _, err := ResolveModelReasoning(provider, modelName, model.Capabilities(), req.Reasoning); err != nil {
		return false, err
	}
	if err := finalStreamWriteError(ctx, w); err != nil {
		return false, err
	}
	sa, ok := w.(scopeAccessor)
	if !ok {
		return false, nil
	}
	state := sa.underlyingScope().state
	state.mu.Lock()
	closed, inProgress := state.isClosed(), state.finalAnswerInProgress
	state.mu.Unlock()
	if closed {
		return false, ErrTurnClosed
	}
	if inProgress {
		return false, ErrFinalAnswerInProgress
	}
	return state.captureContent, nil
}

// finalAnswerStreamer carries one final answer call's stream and accumulated
// output across the reasoning and answer items.
type finalAnswerStreamer struct {
	w             TurnWriter
	stream        Stream
	purpose       string
	info          ModelInfo
	response      *ChatResponse
	content       strings.Builder
	reasoning     strings.Builder
	details       []jsontext.Value
	usage         *Usage
	usageReported bool
	// pending holds the first reasoning frame while the reasoning item opens.
	pending *Chunk
	// firstContent holds the first content frame while the answer item opens.
	firstContent string
	answer       FinalAnswerStream
	// prefixTools reports tools attached only for a stable prompt prefix.
	prefixTools bool
	// toolCalled reports a prefix-only tool call before any answer text; the
	// stream stops there and nothing is committed.
	toolCalled     bool
	reasoningGuard reasoningLoopGuard
	argsGuard      runawayToolArgsGuard
	dsmlFilter     dsmlFinalStreamFilter
	dsmlFlushed    bool
}

// settle copies the accumulated output into response and reports usage once.
func (f *finalAnswerStreamer) settle(ctx context.Context) {
	f.response.Content = f.content.String()
	f.response.ReasoningContent = f.reasoning.String()
	f.response.ReasoningDetails = joinJSONElements(f.details)
	if f.usage == nil {
		return
	}
	f.response.Usage = *f.usage
	if f.usageReported || !nonZeroUsage(*f.usage) {
		return
	}
	f.usageReported = true
	if sa, ok := f.w.(scopeAccessor); ok {
		scope := sa.underlyingScope()
		scope.state.emitLLMCalled(ctx, scope, f.response.Model, f.purpose, *f.usage, f.info, f.response.Model)
	}
}

// consume reads frames until EOF or until the first content frame while no
// answer item is open. The first reasoning frame opens a reasoning item and
// continues consuming inside it.
func (f *finalAnswerStreamer) consume(ctx context.Context, rs ReasoningStream) error {
	for {
		if writeErr := finalStreamWriteError(ctx, f.w); writeErr != nil {
			return writeErr
		}
		chunk, eof, recvErr := f.nextChunk()
		if eof {
			return finalStreamWriteError(ctx, f.w)
		}
		if recvErr != nil {
			return recvErr
		}
		if chunk == nil {
			continue
		}
		if chunk.ReasoningContentDelta != "" && rs == nil {
			f.pending = chunk
			return f.w.StreamReasoning(ctx, "", func(inner ReasoningStream) error { return f.consume(ctx, inner) })
		}
		stop, applyErr := f.apply(ctx, rs, chunk)
		if applyErr != nil {
			return applyErr
		}
		if stop {
			return nil
		}
	}
}

// nextChunk returns the held frame, or the next frame from the stream and
// whether the stream has ended.
func (f *finalAnswerStreamer) nextChunk() (*Chunk, bool, error) {
	chunk := f.pending
	f.pending = nil
	if chunk != nil {
		return chunk, false, nil
	}
	chunk, err := f.stream.Recv()
	if errors.Is(err, io.EOF) {
		return nil, true, nil
	}
	if err != nil {
		return nil, false, err
	}
	return chunk, false, nil
}

func (f *finalAnswerStreamer) applyToolCallDeltas(deltas []ToolCallDelta) (bool, error) {
	if !f.prefixTools {
		return false, ErrToolCallInFinalAnswer
	}
	if f.answer == nil {
		// Stop before any answer opens; the reasoning item, if any, completes.
		f.toolCalled = true
		return true, nil
	}
	// The answer is already being delivered: the call is discarded, not executed,
	// but runaway arguments still trip the guard so a degenerate stream terminates.
	for _, d := range deltas {
		if guardErr := f.argsGuard.checkDelta(d.Index, d.Arguments); guardErr != nil {
			return false, guardErr
		}
	}
	return false, nil
}

// apply records one frame and writes its deltas. It reports stop when the
// first content frame must wait for the answer item to open.
func (f *finalAnswerStreamer) apply(ctx context.Context, rs ReasoningStream, chunk *Chunk) (bool, error) {
	if chunk.Usage != nil {
		f.usage = chunk.Usage
	}
	if chunk.FinishReason != "" {
		f.response.FinishReason = chunk.FinishReason
	}
	if chunk.Model != "" {
		f.response.Model = chunk.Model
	}
	if len(chunk.ToolCallDeltas) > 0 {
		return f.applyToolCallDeltas(chunk.ToolCallDeltas)
	}
	if len(chunk.ReasoningDetails) > 0 {
		var elements []jsontext.Value
		if unmarshalErr := jsonv2.Unmarshal(chunk.ReasoningDetails, &elements); unmarshalErr == nil {
			f.details = append(f.details, elements...)
		}
	}
	if chunk.ReasoningContentDelta != "" {
		f.reasoning.WriteString(chunk.ReasoningContentDelta)
		if guardErr := f.reasoningGuard.check(f.reasoning.String()); guardErr != nil {
			return false, guardErr
		}
		if appendTextErr := rs.AppendText(ctx, chunk.ReasoningContentDelta); appendTextErr != nil {
			return false, appendTextErr
		}
	}
	if chunk.ContentDelta == "" {
		return false, nil
	}
	clean := f.dsmlFilter.Feed(chunk.ContentDelta)
	if clean == "" {
		return false, nil
	}
	f.content.WriteString(clean)
	if f.answer == nil {
		// Close the initial reasoning item before opening the answer.
		// Only this single content frame is held, never the whole answer.
		f.firstContent = clean
		return true, nil
	}
	if appendTextErr := f.answer.AppendText(ctx, clean); appendTextErr != nil {
		return false, appendTextErr
	}
	return false, nil
}

// deliver writes the held first content frame and the rest of the stream to
// the answer item, then validates the answer before it commits.
func (f *finalAnswerStreamer) deliver(ctx context.Context, fs FinalAnswerStream) error {
	f.answer = fs
	if writeErr := finalStreamWriteError(ctx, f.w); writeErr != nil {
		return writeErr
	}
	if appendTextErr := fs.AppendText(ctx, f.firstContent); appendTextErr != nil {
		return appendTextErr
	}
	if !f.dsmlFlushed {
		if consumeErr := f.consume(ctx, nil); consumeErr != nil {
			return consumeErr
		}
		if tail := f.flushDSML(ctx); tail != "" {
			f.content.WriteString(tail)
			if appendTextErr := fs.AppendText(ctx, tail); appendTextErr != nil {
				return appendTextErr
			}
		}
	}
	return f.finish(ctx)
}

func (f *finalAnswerStreamer) flushDSML(ctx context.Context) string {
	if f.dsmlFlushed {
		return ""
	}
	f.dsmlFlushed = true
	tail := f.dsmlFilter.Flush()
	if f.dsmlFilter.strippedBlocks {
		emitLeakedMarkupEvent(ctx, "final_answer", "dsml_block_stripped", nil)
	}
	if f.dsmlFilter.strippedOrphans {
		emitLeakedMarkupEvent(ctx, "final_answer", "dsml_orphan_closer", nil)
	}
	return tail
}

// drain reads the rest of a response that called a prefix-only tool, so its
// usage is still reported, and returns ErrToolCallInFinalAnswer.
func (f *finalAnswerStreamer) drain() error {
	for {
		chunk, eof, err := f.nextChunk()
		if eof {
			return ErrToolCallInFinalAnswer
		}
		if err != nil {
			return err
		}
		if chunk == nil {
			continue
		}
		if chunk.Usage != nil {
			f.usage = chunk.Usage
		}
		if chunk.FinishReason != "" {
			f.response.FinishReason = chunk.FinishReason
		}
		if chunk.Model != "" {
			f.response.Model = chunk.Model
		}
	}
}

func (f *finalAnswerStreamer) finish(ctx context.Context) error {
	f.settle(ctx)
	if writeErr := finalStreamWriteError(ctx, f.w); writeErr != nil {
		return writeErr
	}
	if f.prefixTools && f.answer != nil && f.response.FinishReason == FinishReasonToolCalls {
		// Discarded prefix-only tool calls ended an answer that is already delivered.
		f.response.FinishReason = FinishReasonStop
	}
	return validateFinalAnswer(f.response)
}

func errFinalAnswerNotStopped(reason FinishReason) error {
	return fmt.Errorf("loom: final answer requires a normal stop, got %q", reason)
}

func validateFinalAnswer(response *ChatResponse) error {
	switch response.FinishReason {
	case FinishReasonStop:
	case FinishReasonContentFilter:
		return ErrContentFilter
	case FinishReasonLength:
		return ErrOutputTruncated
	case FinishReasonToolCalls:
		return ErrToolCallInFinalAnswer
	case FinishReasonError:
		return errFinalAnswerNotStopped(response.FinishReason)
	default:
		return errFinalAnswerNotStopped(response.FinishReason)
	}
	if strings.TrimSpace(response.Content) == "" {
		return ErrEmptyFinalAnswer
	}
	return nil
}

// Strict sinks record errors in turnState. Observe them while consuming the
// model, so a failed delta stops the stream and cannot commit a partial answer.
func finalStreamWriteError(ctx context.Context, w Writer) error {
	if sa, ok := w.(scopeAccessor); ok {
		state := sa.underlyingScope().state
		state.mu.Lock()
		err := state.sinkErr
		state.mu.Unlock()
		if err != nil {
			return err
		}
	}
	return ctx.Err()
}
