package loom_test

import (
	"context"
	"encoding/json/jsontext"
	"errors"
	"io"
	"slices"
	"testing"
	"testing/synctest"

	"github.com/loomagent/loom"
)

type finalStreamModel struct {
	frames     []*loom.Chunk
	err        error
	streamErr  error
	beforeRecv func(int)
	caps       loom.ModelCapabilities
}

func (*finalStreamModel) Name() string                           { return "test/final" }
func (m *finalStreamModel) Capabilities() loom.ModelCapabilities { return m.caps }
func (*finalStreamModel) Chat(context.Context, loom.ChatRequest) (*loom.ChatResponse, error) {
	return nil, errors.New("streaming required")
}
func (m *finalStreamModel) Stream(context.Context, loom.ChatRequest) (loom.Stream, error) {
	if m.streamErr != nil {
		return nil, m.streamErr
	}
	return &finalFrameStream{model: m, index: 0}, nil
}

type finalFrameStream struct {
	model *finalStreamModel
	index int
}

func (s *finalFrameStream) Recv() (*loom.Chunk, error) {
	if s.model.beforeRecv != nil {
		s.model.beforeRecv(s.index)
	}
	if s.index == len(s.model.frames) {
		if s.model.err != nil {
			return nil, s.model.err
		}
		return nil, io.EOF
	}
	frame := s.model.frames[s.index]
	s.index++
	return frame, nil
}
func (*finalFrameStream) Close() error { return nil }

func TestUserFinalResponseStreamsOptionalReasoningAndContent(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name          string
		frames        []*loom.Chunk
		wantReasoning string
		wantKinds     []loom.ItemKind
		wantChunks    []string
	}{
		{"without_reasoning", []*loom.Chunk{{ContentDelta: "hello", ReasoningContentDelta: "", ReasoningDetails: nil, ToolCallDeltas: nil, FinishReason: "", Usage: nil, Model: ""}, {ContentDelta: " world", ReasoningContentDelta: "", ReasoningDetails: nil, ToolCallDeltas: nil, FinishReason: "", Usage: nil, Model: ""}}, "", []loom.ItemKind{loom.ItemKindFinalAnswer}, []string{"hello", " world"}},
		{"with_reasoning", []*loom.Chunk{{ReasoningContentDelta: "think", ContentDelta: "", ReasoningDetails: nil, ToolCallDeltas: nil, FinishReason: "", Usage: nil, Model: ""}, {ReasoningContentDelta: " carefully", ContentDelta: "", ReasoningDetails: nil, ToolCallDeltas: nil, FinishReason: "", Usage: nil, Model: ""}, {ContentDelta: "hello", ReasoningContentDelta: "", ReasoningDetails: nil, ToolCallDeltas: nil, FinishReason: "", Usage: nil, Model: ""}, {ContentDelta: " world", ReasoningContentDelta: "", ReasoningDetails: nil, ToolCallDeltas: nil, FinishReason: "", Usage: nil, Model: ""}}, "think carefully", []loom.ItemKind{loom.ItemKindReasoning, loom.ItemKindFinalAnswer}, []string{"think", " carefully", "hello", " world"}},
		{"mixed_frame", []*loom.Chunk{{ReasoningContentDelta: "think", ContentDelta: "hello", ReasoningDetails: nil, ToolCallDeltas: nil, FinishReason: "", Usage: nil, Model: ""}, {ContentDelta: " world", ReasoningContentDelta: "", ReasoningDetails: nil, ToolCallDeltas: nil, FinishReason: "", Usage: nil, Model: ""}}, "think", []loom.ItemKind{loom.ItemKindReasoning, loom.ItemKindFinalAnswer}, []string{"think", "hello", " world"}},
		{"interleaved", []*loom.Chunk{{ContentDelta: "hello", ReasoningContentDelta: "", ReasoningDetails: nil, ToolCallDeltas: nil, FinishReason: "", Usage: nil, Model: ""}, {ReasoningContentDelta: "think", ContentDelta: "", ReasoningDetails: nil, ToolCallDeltas: nil, FinishReason: "", Usage: nil, Model: ""}, {ContentDelta: " world", ReasoningContentDelta: "", ReasoningDetails: nil, ToolCallDeltas: nil, FinishReason: "", Usage: nil, Model: ""}}, "think", []loom.ItemKind{loom.ItemKindFinalAnswer, loom.ItemKindReasoning}, []string{"hello", "think", " world"}},
	} {
		t.Run("user_"+tc.name, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				// Given provider frames with optional reasoning, including a mixed frame.
				sink := loom.NewMemorySink()
				frames := append(slices.Clone(tc.frames), &loom.Chunk{FinishReason: loom.FinishReasonStop, Model: "test/final", ReasoningDetails: jsontext.Value(`[{"type":"reasoning","data":"opaque"}]`), Usage: &loom.Usage{PromptTokens: 2, CompletionTokens: 3, TotalTokens: 5, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false}, ContentDelta: "", ReasoningContentDelta: "", ToolCallDeltas: nil})
				model := &finalStreamModel{frames: frames, err: nil, streamErr: nil, beforeRecv: nil, caps: loom.ModelCapabilities{StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}}
				model.beforeRecv = func(next int) {
					// Then all preceding nonempty deltas are visible before another frame is read.
					assertDeltasDelivered(t, sink, frames[:next])
				}
				var response *loom.ChatResponse
				// When the user requests the final response through the real Turn writer.
				turn, err := loom.Run(t.Context(), func(ctx context.Context, w loom.TurnWriter, _ []loom.Turn, _ loom.UserMessage) error {
					var err error
					response, err = loom.StreamLLMToFinalAnswer(ctx, w, "final", model, loom.ChatRequest{Messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("task")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}}, Reasoning: loom.Reasoning{Mode: loom.ReasoningModeEnabled, Effort: ""}, Tools: nil, ToolChoice: nil, Temperature: nil, TopP: nil, MaxTokens: nil, Stop: nil, ResponseFormat: "", StructuredOutput: nil})
					return err
				}, loom.RunOptions{ConversationID: tc.name, Sinks: []loom.Sink{sink}, StrictSink: true, History: nil, Input: loom.UserMessage{Parts: nil, Source: "", Purpose: ""}, TurnIndex: 0, Metadata: nil, OnSinkErr: nil, CaptureContent: false, AgentName: "", SpanAttributes: nil})
				assertFinalResponseCommitted(t, turn, err, response, tc.wantReasoning, tc.wantKinds, sink)
			})
		})
	}
}

func TestUserFinalStreamFailuresCannotCommit(t *testing.T) {
	t.Parallel()

	broken := errors.New("provider disconnected")
	for _, tc := range []struct {
		name    string
		frames  []*loom.Chunk
		recvErr error
		want    error
	}{
		{"empty", []*loom.Chunk{{FinishReason: loom.FinishReasonStop, ContentDelta: "", ReasoningContentDelta: "", ReasoningDetails: nil, ToolCallDeltas: nil, Usage: nil, Model: ""}}, nil, loom.ErrEmptyFinalAnswer},
		{"reasoning_only", []*loom.Chunk{{ReasoningContentDelta: "think", FinishReason: loom.FinishReasonStop, ContentDelta: "", ReasoningDetails: nil, ToolCallDeltas: nil, Usage: nil, Model: ""}}, nil, loom.ErrEmptyFinalAnswer},
		{"whitespace", []*loom.Chunk{{ContentDelta: " ", FinishReason: loom.FinishReasonStop, ReasoningContentDelta: "", ReasoningDetails: nil, ToolCallDeltas: nil, Usage: nil, Model: ""}}, nil, loom.ErrEmptyFinalAnswer},
		{"truncated", []*loom.Chunk{{ContentDelta: "partial", FinishReason: loom.FinishReasonLength, ReasoningContentDelta: "", ReasoningDetails: nil, ToolCallDeltas: nil, Usage: nil, Model: ""}}, nil, loom.ErrOutputTruncated},
		{"filtered", []*loom.Chunk{{ContentDelta: "partial", FinishReason: loom.FinishReasonContentFilter, ReasoningContentDelta: "", ReasoningDetails: nil, ToolCallDeltas: nil, Usage: nil, Model: ""}}, nil, loom.ErrContentFilter},
		{"tool_finish", []*loom.Chunk{{ContentDelta: "partial", FinishReason: loom.FinishReasonToolCalls, ReasoningContentDelta: "", ReasoningDetails: nil, ToolCallDeltas: nil, Usage: nil, Model: ""}}, nil, loom.ErrToolCallInFinalAnswer},
		{"tool_delta", []*loom.Chunk{{ContentDelta: "partial", ReasoningContentDelta: "", ReasoningDetails: nil, ToolCallDeltas: nil, FinishReason: "", Usage: nil, Model: ""}, {ToolCallDeltas: []loom.ToolCallDelta{{Name: "unexpected", Index: 0, ID: "", Arguments: ""}}, ContentDelta: "", ReasoningContentDelta: "", ReasoningDetails: nil, FinishReason: "", Usage: nil, Model: ""}}, nil, loom.ErrToolCallInFinalAnswer},
		{"missing_stop", []*loom.Chunk{{ContentDelta: "partial", ReasoningContentDelta: "", ReasoningDetails: nil, ToolCallDeltas: nil, FinishReason: "", Usage: nil, Model: ""}}, nil, nil},
		{"unknown_stop", []*loom.Chunk{{ContentDelta: "partial", FinishReason: "unknown", ReasoningContentDelta: "", ReasoningDetails: nil, ToolCallDeltas: nil, Usage: nil, Model: ""}}, nil, nil},
		{"broken_reasoning", []*loom.Chunk{{ReasoningContentDelta: "partial", ContentDelta: "", ReasoningDetails: nil, ToolCallDeltas: nil, FinishReason: "", Usage: nil, Model: ""}}, broken, broken},
		{"broken_answer", []*loom.Chunk{{ContentDelta: "partial", Usage: &loom.Usage{CompletionTokens: 2, PromptTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, ReasoningContentDelta: "", ReasoningDetails: nil, ToolCallDeltas: nil, FinishReason: "", Model: ""}}, broken, broken},
		{"nil_frames", []*loom.Chunk{nil}, broken, broken},
	} {
		t.Run("user_"+tc.name, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				// Given an interrupted or invalid provider response, when it is consumed,
				// then no successful final answer is committed, while partial text is retained.
				model := &finalStreamModel{frames: tc.frames, err: tc.recvErr, streamErr: nil, beforeRecv: nil, caps: loom.ModelCapabilities{StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}}
				turn, err := loom.Run(t.Context(), func(ctx context.Context, w loom.TurnWriter, _ []loom.Turn, _ loom.UserMessage) error {
					_, err := loom.StreamLLMToFinalAnswer(ctx, w, "final", model, loom.ChatRequest{Messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("task")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}}, Reasoning: loom.Reasoning{Mode: loom.ReasoningModeDisabled, Effort: ""}, Tools: nil, ToolChoice: nil, Temperature: nil, TopP: nil, MaxTokens: nil, Stop: nil, ResponseFormat: "", StructuredOutput: nil})
					return err
				}, loom.RunOptions{ConversationID: tc.name, Sinks: nil, History: nil, Input: loom.UserMessage{Parts: nil, Source: "", Purpose: ""}, TurnIndex: 0, Metadata: nil, OnSinkErr: nil, StrictSink: false, CaptureContent: false, AgentName: "", SpanAttributes: nil})
				assertFinalAnswerNotCommitted(t, tc.name, tc.want, turn, err)
			})
		})
	}
}

// assertDeltasDelivered checks that the sink has seen exactly the nonempty reasoning and content
// deltas of frames, in order.
func assertDeltasDelivered(t *testing.T, sink *loom.MemorySink, frames []*loom.Chunk) {
	t.Helper()
	var want []string
	for _, frame := range frames {
		if frame.ReasoningContentDelta != "" {
			want = append(want, frame.ReasoningContentDelta)
		}
		if frame.ContentDelta != "" {
			want = append(want, frame.ContentDelta)
		}
	}
	var got []string
	for _, event := range sink.DeltaEvents() {
		got = append(got, event.Chunk)
	}
	if !slices.Equal(got, want) {
		t.Errorf("deltas delayed: got=%v want=%v", got, want)
	}
}

// assertFinalResponseCommitted checks that the streamed final answer completed the turn with the
// expected content, reasoning, items and usage.
func assertFinalResponseCommitted(t *testing.T, turn *loom.Turn, err error, response *loom.ChatResponse, wantReasoning string, wantKinds []loom.ItemKind, sink *loom.MemorySink) {
	t.Helper()
	if err != nil || turn.Status != loom.TurnStatusCompleted {
		t.Fatalf("turn=%+v err=%v", turn, err)
	}
	if response.Content != "hello world" || response.ReasoningContent != wantReasoning || string(response.ReasoningDetails) != `[{"type":"reasoning","data":"opaque"}]` {
		t.Fatalf("response=%+v", response)
	}
	var kinds []loom.ItemKind
	for _, item := range turn.Items {
		kinds = append(kinds, item.Kind)
	}
	if !slices.Equal(kinds, wantKinds) {
		t.Fatalf("items=%v", kinds)
	}
	if turn.Usage.TotalTokens != 5 || len(sink.LLMCalls()) != 1 {
		t.Fatalf("usage=%+v calls=%v", turn.Usage, sink.LLMCalls())
	}
}

// assertFinalAnswerNotCommitted checks that a failed final stream fails the turn without
// committing a final answer, while partial usage is retained.
func assertFinalAnswerNotCommitted(t *testing.T, name string, want error, turn *loom.Turn, err error) {
	t.Helper()
	if err == nil || (want != nil && !errors.Is(err, want)) || turn.Status != loom.TurnStatusFailed {
		t.Fatalf("turn=%+v err=%v", turn, err)
	}
	for _, item := range turn.Items {
		if item.Kind == loom.ItemKindFinalAnswer && item.Status == loom.ItemStatusCompleted {
			t.Fatal("invalid answer committed")
		}
	}
	if name == "broken_answer" && turn.Usage.CompletionTokens != 2 {
		t.Fatal("partial usage lost")
	}
}

type finalFailSink struct {
	*loom.MemorySink

	at  string
	err error
}

func (s *finalFailSink) ItemStarted(ctx context.Context, e loom.ItemStartedEvent) error {
	if s.at == "start" {
		return s.err
	}
	return s.MemorySink.ItemStarted(ctx, e)
}
func (s *finalFailSink) ItemDelta(ctx context.Context, e loom.ItemDeltaEvent) error {
	if s.at == "delta" {
		return s.err
	}
	return s.MemorySink.ItemDelta(ctx, e)
}
func (s *finalFailSink) ItemFinished(ctx context.Context, e loom.ItemFinishedEvent) error {
	if s.at == "finish" {
		return s.err
	}
	return s.MemorySink.ItemFinished(ctx, e)
}
func (s *finalFailSink) LLMCalled(ctx context.Context, e loom.LLMCalledEvent) error {
	if s.at == "usage" {
		return s.err
	}
	return s.MemorySink.LLMCalled(ctx, e)
}

func TestUserPersistenceFailureDoesNotReportSuccessfulAnswer(t *testing.T) {
	t.Parallel()

	for _, at := range []string{"start", "delta", "finish", "usage"} {
		t.Run("user_"+at, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				// Given a mandatory sink that cannot persist an event, when streaming,
				// then the turn fails with the sink error rather than claiming delivery.
				failed := errors.New("storage unavailable")
				sink := &finalFailSink{MemorySink: loom.NewMemorySink(), at: at, err: failed}
				model := &finalStreamModel{frames: []*loom.Chunk{{ContentDelta: "answer", FinishReason: loom.FinishReasonStop, Usage: &loom.Usage{CompletionTokens: 1, PromptTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, ReasoningContentDelta: "", ReasoningDetails: nil, ToolCallDeltas: nil, Model: ""}}, err: nil, streamErr: nil, beforeRecv: nil, caps: loom.ModelCapabilities{StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}}
				turn, err := loom.Run(t.Context(), func(ctx context.Context, w loom.TurnWriter, _ []loom.Turn, _ loom.UserMessage) error {
					_, err := loom.StreamLLMToFinalAnswer(ctx, w, "final", model, loom.ChatRequest{Messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("task")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}}, Reasoning: loom.Reasoning{Mode: loom.ReasoningModeDisabled, Effort: ""}, Tools: nil, ToolChoice: nil, Temperature: nil, TopP: nil, MaxTokens: nil, Stop: nil, ResponseFormat: "", StructuredOutput: nil})
					return err
				}, loom.RunOptions{ConversationID: at, Sinks: []loom.Sink{sink}, StrictSink: true, History: nil, Input: loom.UserMessage{Parts: nil, Source: "", Purpose: ""}, TurnIndex: 0, Metadata: nil, OnSinkErr: nil, CaptureContent: false, AgentName: "", SpanAttributes: nil})
				if !errors.Is(err, failed) || turn.Status != loom.TurnStatusFailed || !errors.Is(turn.CloseReason.Cause, failed) {
					t.Fatalf("turn=%+v err=%v", turn, err)
				}
			})
		})
	}
}

func TestUserCancellationKeepsPartialAnswerUncommitted(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		// Given a response canceled after its first content delta, when the stream
		// ends, then cancellation remains the terminal state and the partial item is canceled.
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		model := &finalStreamModel{frames: []*loom.Chunk{{ContentDelta: "partial", ReasoningContentDelta: "", ReasoningDetails: nil, ToolCallDeltas: nil, FinishReason: "", Usage: nil, Model: ""}}, beforeRecv: func(index int) {
			if index == 1 {
				cancel()
			}
		}, err: nil, streamErr: nil, caps: loom.ModelCapabilities{StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}}
		turn, err := loom.Run(ctx, func(ctx context.Context, w loom.TurnWriter, _ []loom.Turn, _ loom.UserMessage) error {
			_, err := loom.StreamLLMToFinalAnswer(ctx, w, "final", model, loom.ChatRequest{Messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("task")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}}, Reasoning: loom.Reasoning{Mode: loom.ReasoningModeDisabled, Effort: ""}, Tools: nil, ToolChoice: nil, Temperature: nil, TopP: nil, MaxTokens: nil, Stop: nil, ResponseFormat: "", StructuredOutput: nil})
			return err
		}, loom.RunOptions{ConversationID: "canceled", Sinks: nil, History: nil, Input: loom.UserMessage{Parts: nil, Source: "", Purpose: ""}, TurnIndex: 0, Metadata: nil, OnSinkErr: nil, StrictSink: false, CaptureContent: false, AgentName: "", SpanAttributes: nil})
		if err != nil || turn.Status != loom.TurnStatusCancelled || turn.Items[0].Status != loom.ItemStatusCancelled || turn.Items[0].Text != "partial" {
			t.Fatalf("turn=%+v err=%v", turn, err)
		}
	})
}

func TestUserFinalRequestValidation(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		// Given a final request, unsupported configuration is rejected before any model stream.
		model := &finalStreamModel{streamErr: errors.New("stream unavailable"), frames: nil, err: nil, beforeRecv: nil, caps: loom.ModelCapabilities{StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}}
		_, err := loom.StreamLLMToFinalAnswer(t.Context(), nil, "final", model, loom.ChatRequest{Messages: nil, Tools: nil, ToolChoice: nil, Temperature: nil, TopP: nil, MaxTokens: nil, Stop: nil, Reasoning: loom.Reasoning{Mode: "", Effort: ""}, ResponseFormat: "", StructuredOutput: nil})
		if err == nil {
			t.Fatal("nil writer accepted")
		}
		_, _ = loom.Run(t.Context(), func(ctx context.Context, w loom.TurnWriter, _ []loom.Turn, _ loom.UserMessage) error {
			for _, req := range []loom.ChatRequest{
				{Messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("task")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}}, Tools: []*loom.ToolInfo{{Name: "lookup", Description: "", Parameters: nil, Billable: false, EndsToolPhase: false}}, ToolChoice: nil, Temperature: nil, TopP: nil, MaxTokens: nil, Stop: nil, Reasoning: loom.Reasoning{Mode: "", Effort: ""}, ResponseFormat: "", StructuredOutput: nil},
				{Messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("task")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}}, ToolChoice: &loom.ToolChoice{Mode: loom.ToolChoiceRequired, Name: ""}, Tools: nil, Temperature: nil, TopP: nil, MaxTokens: nil, Stop: nil, Reasoning: loom.Reasoning{Mode: "", Effort: ""}, ResponseFormat: "", StructuredOutput: nil},
				{Messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("task")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}}, Tools: nil, ToolChoice: nil, Temperature: nil, TopP: nil, MaxTokens: nil, Stop: nil, Reasoning: loom.Reasoning{Mode: "", Effort: ""}, ResponseFormat: "", StructuredOutput: nil},
			} {
				if _, streamLLMToFinalAnswerErr := loom.StreamLLMToFinalAnswer(ctx, w, "final", model, req); streamLLMToFinalAnswerErr == nil {
					t.Error("invalid request accepted")
				}
			}
			if _, streamLLMToFinalAnswerErr := loom.StreamLLMToFinalAnswer(ctx, w, "final", nil, loom.ChatRequest{Messages: nil, Tools: nil, ToolChoice: nil, Temperature: nil, TopP: nil, MaxTokens: nil, Stop: nil, Reasoning: loom.Reasoning{Mode: "", Effort: ""}, ResponseFormat: "", StructuredOutput: nil}); streamLLMToFinalAnswerErr == nil {
				t.Error("nil model accepted")
			}
			canceled, cancel := context.WithCancel(ctx)
			cancel()
			req := loom.ChatRequest{Messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("task")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}}, Reasoning: loom.Reasoning{Mode: loom.ReasoningModeDisabled, Effort: ""}, Tools: nil, ToolChoice: nil, Temperature: nil, TopP: nil, MaxTokens: nil, Stop: nil, ResponseFormat: "", StructuredOutput: nil}
			if _, streamLLMToFinalAnswerErr := loom.StreamLLMToFinalAnswer(canceled, w, "final", model, req); !errors.Is(streamLLMToFinalAnswerErr, context.Canceled) {
				t.Errorf("err=%v", streamLLMToFinalAnswerErr)
			}
			if _, streamLLMToFinalAnswerErr := loom.StreamLLMToFinalAnswer(ctx, w, "final", model, req); !errors.Is(streamLLMToFinalAnswerErr, model.streamErr) {
				t.Errorf("err=%v", streamLLMToFinalAnswerErr)
			}
			return nil
		}, loom.RunOptions{ConversationID: "validation", Sinks: nil, History: nil, Input: loom.UserMessage{Parts: nil, Source: "", Purpose: ""}, TurnIndex: 0, Metadata: nil, OnSinkErr: nil, StrictSink: false, CaptureContent: false, AgentName: "", SpanAttributes: nil})
	})
}

func TestUserCannotStartAnotherFinalResponseAfterCommit(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		// Given an already committed answer, when another generation is requested,
		// then the writer refuses it before contacting the model.
		model := &finalStreamModel{streamErr: errors.New("model must not be contacted"), frames: nil, err: nil, beforeRecv: nil, caps: loom.ModelCapabilities{StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}}
		turn, err := loom.Run(t.Context(), func(ctx context.Context, w loom.TurnWriter, _ []loom.Turn, _ loom.UserMessage) error {
			req := loom.ChatRequest{Messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("task")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}}, Reasoning: loom.Reasoning{Mode: loom.ReasoningModeDisabled, Effort: ""}, Tools: nil, ToolChoice: nil, Temperature: nil, TopP: nil, MaxTokens: nil, Stop: nil, ResponseFormat: "", StructuredOutput: nil}
			return w.StreamFinalAnswer(ctx, func(fs loom.FinalAnswerStream) error {
				if _, err := loom.StreamLLMToFinalAnswer(ctx, w, "final", model, req); !errors.Is(err, loom.ErrFinalAnswerInProgress) {
					t.Errorf("err=%v", err)
				}
				return fs.AppendText(ctx, "committed")
			})
		}, loom.RunOptions{ConversationID: "busy-final", Sinks: nil, History: nil, Input: loom.UserMessage{Parts: nil, Source: "", Purpose: ""}, TurnIndex: 0, Metadata: nil, OnSinkErr: nil, StrictSink: false, CaptureContent: false, AgentName: "", SpanAttributes: nil})
		if err != nil || turn.Status != loom.TurnStatusCompleted {
			t.Fatalf("turn=%+v err=%v", turn, err)
		}
		_, err = loom.Run(t.Context(), func(ctx context.Context, w loom.TurnWriter, _ []loom.Turn, _ loom.UserMessage) error {
			if finalAnswerErr := w.FinalAnswer(ctx, "committed"); finalAnswerErr != nil {
				return finalAnswerErr
			}
			_, streamLLMToFinalAnswerErr := loom.StreamLLMToFinalAnswer(ctx, w, "final", model, loom.ChatRequest{Messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("task")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}}, Reasoning: loom.Reasoning{Mode: loom.ReasoningModeDisabled, Effort: ""}, Tools: nil, ToolChoice: nil, Temperature: nil, TopP: nil, MaxTokens: nil, Stop: nil, ResponseFormat: "", StructuredOutput: nil})
			if !errors.Is(streamLLMToFinalAnswerErr, loom.ErrTurnClosed) {
				t.Errorf("err=%v", streamLLMToFinalAnswerErr)
			}
			return nil
		}, loom.RunOptions{ConversationID: "sealed-final", Sinks: nil, History: nil, Input: loom.UserMessage{Parts: nil, Source: "", Purpose: ""}, TurnIndex: 0, Metadata: nil, OnSinkErr: nil, StrictSink: false, CaptureContent: false, AgentName: "", SpanAttributes: nil})
		if err != nil {
			t.Fatal(err)
		}
	})
}
