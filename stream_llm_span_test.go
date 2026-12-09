package loom_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/loomagent/loom"
)

// failingStream yields its frames and then fails every Recv with err, or panics with
// panicValue when that is set.
type failingStream struct {
	frames     []*loom.Chunk
	err        error
	panicValue any
}

func (s *failingStream) Recv() (*loom.Chunk, error) {
	if len(s.frames) > 0 {
		frame := s.frames[0]
		s.frames = s.frames[1:]
		return frame, nil
	}
	if s.panicValue != nil {
		panic(s.panicValue)
	}
	return nil, s.err
}

func (s *failingStream) Close() error { return nil }

// failingStreamModel fails to open with openErr, or opens a failingStream.
type failingStreamModel struct {
	openErr    error
	frames     []*loom.Chunk
	err        error
	panicValue any
}

func (m *failingStreamModel) Name() string { return "failing" }

func (m *failingStreamModel) Capabilities() loom.ModelCapabilities { return loom.ModelCapabilities{} }

func (m *failingStreamModel) Chat(context.Context, loom.ChatRequest) (*loom.ChatResponse, error) {
	return nil, errors.New("failingStreamModel only streams")
}

func (m *failingStreamModel) Stream(context.Context, loom.ChatRequest) (loom.Stream, error) {
	if m.openErr != nil {
		return nil, m.openErr
	}
	frames := append([]*loom.Chunk(nil), m.frames...)
	return &failingStream{frames: frames, err: m.err, panicValue: m.panicValue}, nil
}

func contentFrame(text string) *loom.Chunk {
	return &loom.Chunk{ContentDelta: text, ReasoningContentDelta: "", ReasoningDetails: nil, ToolCallDeltas: nil, FinishReason: "", Usage: nil, Model: ""}
}

func reasoningFrame(text string) *loom.Chunk {
	return &loom.Chunk{ReasoningContentDelta: text, ContentDelta: "", ReasoningDetails: nil, ToolCallDeltas: nil, FinishReason: "", Usage: nil, Model: ""}
}

func spanTestRequest() loom.ChatRequest {
	return loom.ChatRequest{
		Messages:         []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("hi")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}},
		Tools:            nil,
		ToolChoice:       nil,
		Temperature:      nil,
		TopP:             nil,
		MaxTokens:        nil,
		Stop:             nil,
		Reasoning:        loom.Reasoning{Mode: "", Effort: ""},
		ResponseFormat:   "",
		StructuredOutput: nil,
	}
}

func spanTestRunOptions() loom.RunOptions {
	return loom.RunOptions{ConversationID: "conv-span", CaptureContent: true, Sinks: nil, History: nil, Input: loom.UserMessage{Parts: nil, Source: "", Purpose: ""}, TurnIndex: 0, Metadata: nil, OnSinkErr: nil, StrictSink: false, AgentName: "", SpanAttributes: nil}
}

// streamOutcome is how one StreamLLMToStep call ended: the error it returned, or the
// value it panicked with.
type streamOutcome struct {
	err       error
	recovered any
}

// streamStepWithModel runs one StreamLLMToStep call inside a step and reports how it ended.
func streamStepWithModel(t *testing.T, model loom.ChatModel) streamOutcome {
	t.Helper()
	outcome := streamOutcome{err: nil, recovered: nil}
	_, _ = loom.Run(t.Context(), func(ctx context.Context, w loom.TurnWriter, _ []loom.Turn, _ loom.UserMessage) error {
		return w.Step(ctx, "s", func(ctx context.Context, s loom.Step) error {
			defer func() { outcome.recovered = recover() }()
			_, outcome.err = loom.StreamLLMToStep(ctx, s, "react.main", model, spanTestRequest())
			return outcome.err
		})
	}, spanTestRunOptions())
	return outcome
}

// endedLLMSpan returns the single LLM span the recorder saw, failing when it was started
// but never ended.
func endedLLMSpan(t *testing.T, rec *tracetest.SpanRecorder) sdktrace.ReadOnlySpan {
	t.Helper()
	started := 0
	for _, s := range rec.Started() {
		if spanAttrs(s)[attrGenAISpanKind].AsString() == spanKindLLM {
			started++
		}
	}
	ended := spansByKind(rec)[spanKindLLM]
	if started != 1 || len(ended) != 1 {
		t.Fatalf("LLM spans: %d started, %d ended", started, len(ended))
	}
	span := ended[0]
	if span.EndTime().Before(span.StartTime()) {
		t.Fatalf("LLM span ends at %v, before it starts at %v", span.EndTime(), span.StartTime())
	}
	return span
}

// assertSpanError checks that span is an error span recording want.
func assertSpanError(t *testing.T, span sdktrace.ReadOnlySpan, want string) {
	t.Helper()
	if span.Status().Code != codes.Error || !strings.Contains(span.Status().Description, want) {
		t.Fatalf("status: %+v, want an error carrying %q", span.Status(), want)
	}
	if got := spanAttrs(span)[attrErrorMessage].AsString(); !strings.Contains(got, want) {
		t.Fatalf("error.message: %q, want %q", got, want)
	}
	for _, event := range span.Events() {
		if event.Name == "exception" {
			return
		}
	}
	t.Fatalf("no exception event: %+v", span.Events())
}

//nolint:paralleltest // installs the process-wide OpenTelemetry TracerProvider the spans are read from
func TestStreamLLMToStepEndsTheSpanWhenTheFirstFrameFails(t *testing.T) {
	rec := installRecorder(t)
	boom := errors.New("connection reset before the first frame")
	outcome := streamStepWithModel(t, &failingStreamModel{openErr: nil, frames: nil, err: boom, panicValue: nil})
	if outcome.recovered != nil || !errors.Is(outcome.err, boom) {
		t.Fatalf("err: %v, panic: %v", outcome.err, outcome.recovered)
	}
	assertSpanError(t, endedLLMSpan(t, rec), boom.Error())
}

//nolint:paralleltest // installs the process-wide OpenTelemetry TracerProvider the spans are read from
func TestStreamLLMToStepEndsTheSpanWhenTheStreamFailsAfterContent(t *testing.T) {
	rec := installRecorder(t)
	boom := errors.New("stream cut after content")
	outcome := streamStepWithModel(t, &failingStreamModel{openErr: nil, frames: []*loom.Chunk{contentFrame("partial")}, err: boom, panicValue: nil})
	if outcome.recovered != nil || !errors.Is(outcome.err, boom) {
		t.Fatalf("err: %v, panic: %v", outcome.err, outcome.recovered)
	}
	assertSpanError(t, endedLLMSpan(t, rec), boom.Error())
}

//nolint:paralleltest // installs the process-wide OpenTelemetry TracerProvider the spans are read from
func TestStreamLLMToStepEndsTheSpanWhenTheStreamPanics(t *testing.T) {
	rec := installRecorder(t)
	outcome := streamStepWithModel(t, &failingStreamModel{openErr: nil, frames: []*loom.Chunk{contentFrame("partial")}, err: nil, panicValue: "decoder bug"})
	if outcome.recovered != "decoder bug" || outcome.err != nil {
		t.Fatalf("the panic must reach the caller unchanged: err %v, panic %v", outcome.err, outcome.recovered)
	}
	assertSpanError(t, endedLLMSpan(t, rec), "decoder bug")
}

//nolint:paralleltest // installs the process-wide OpenTelemetry TracerProvider the spans are read from
func TestStreamLLMToStepEndsTheSpanWhenTheStreamCannotOpen(t *testing.T) {
	rec := installRecorder(t)
	boom := errors.New("dial refused")
	outcome := streamStepWithModel(t, &failingStreamModel{openErr: boom, frames: nil, err: nil, panicValue: nil})
	if outcome.recovered != nil || !errors.Is(outcome.err, boom) {
		t.Fatalf("err: %v, panic: %v", outcome.err, outcome.recovered)
	}
	assertSpanError(t, endedLLMSpan(t, rec), boom.Error())
}

//nolint:paralleltest // installs the process-wide OpenTelemetry TracerProvider the spans are read from
func TestStreamLLMToStepEndsTheSpanWhenTheStreamFailsWhileReasoning(t *testing.T) {
	rec := installRecorder(t)
	boom := errors.New("stream cut while reasoning")
	outcome := streamStepWithModel(t, &failingStreamModel{openErr: nil, frames: []*loom.Chunk{reasoningFrame("thinking")}, err: boom, panicValue: nil})
	if outcome.recovered != nil || !errors.Is(outcome.err, boom) {
		t.Fatalf("err: %v, panic: %v", outcome.err, outcome.recovered)
	}
	assertSpanError(t, endedLLMSpan(t, rec), boom.Error())
}
