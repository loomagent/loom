package loom_test

import (
	"context"
	"errors"
	"io"
	"testing"

	"github.com/loomagent/loom"
)

type fakeCallModel struct {
	name         string
	responses    []*loom.ChatResponse
	errs         []error
	requests     []loom.ChatRequest
	capabilities loom.ModelCapabilities
}

func (m *fakeCallModel) Name() string {
	return m.name
}

func (m *fakeCallModel) Capabilities() loom.ModelCapabilities {
	return m.capabilities
}

func (m *fakeCallModel) Chat(_ context.Context, req loom.ChatRequest) (*loom.ChatResponse, error) {
	m.requests = append(m.requests, req)
	var resp *loom.ChatResponse
	var err error
	if len(m.responses) > 0 {
		resp = m.responses[0]
		m.responses = m.responses[1:]
	}
	if len(m.errs) > 0 {
		err = m.errs[0]
		m.errs = m.errs[1:]
	}
	return resp, err
}

func (m *fakeCallModel) Stream(context.Context, loom.ChatRequest) (loom.Stream, error) {
	return nil, io.EOF
}

func TestCallModel_FailoverOnError(t *testing.T) {
	t.Parallel()

	primaryErr := errors.New("primary failed")
	primary := &fakeCallModel{name: "primary/model", errs: []error{primaryErr}, responses: nil, requests: nil, capabilities: loom.ModelCapabilities{StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}}
	fallback := &fakeCallModel{name: "fallback/model", responses: []*loom.ChatResponse{{Content: "ok", Model: "fallback-model", ReasoningContent: "", ReasoningDetails: nil, ToolCalls: nil, FinishReason: "", Usage: loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}}}, errs: nil, requests: nil, capabilities: loom.ModelCapabilities{StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}}

	resp, err := loom.CallModel(
		t.Context(),
		"test.failover",
		primary,
		loom.ChatRequest{Messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("hello")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}}, Tools: nil, ToolChoice: nil, Temperature: nil, TopP: nil, MaxTokens: nil, Stop: nil, Reasoning: loom.Reasoning{Mode: "", Effort: ""}, ResponseFormat: "", StructuredOutput: nil},
		loom.WithModelFailover(loom.FailoverConfig{
			GetFailoverModel: func(_ context.Context, attempt loom.FailoverAttempt) (loom.ChatModel, error) {
				if attempt.Attempt != 1 {
					t.Fatalf("attempt = %d, want 1", attempt.Attempt)
				}
				if attempt.Model != primary {
					t.Fatalf("attempt model mismatch")
				}
				if !errors.Is(attempt.Error, primaryErr) {
					t.Fatalf("attempt error = %v", attempt.Error)
				}
				return fallback, nil
			},
			ShouldFailover: nil,
		}),
	)
	if err != nil {
		t.Fatalf("CallModel() error = %v", err)
	}
	if resp == nil || resp.Content != "ok" {
		t.Fatalf("resp = %#v", resp)
	}
	if len(primary.requests) != 1 || len(fallback.requests) != 1 {
		t.Fatalf("requests primary=%d fallback=%d", len(primary.requests), len(fallback.requests))
	}
}

func TestCallModel_FailoverOnFinishReason(t *testing.T) {
	t.Parallel()

	primary := &fakeCallModel{
		name:         "primary/model",
		responses:    []*loom.ChatResponse{{Content: "blocked", FinishReason: loom.FinishReasonContentFilter, ReasoningContent: "", ReasoningDetails: nil, ToolCalls: nil, Usage: loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, Model: ""}},
		errs:         nil,
		requests:     nil,
		capabilities: loom.ModelCapabilities{StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false},
	}
	fallback := &fakeCallModel{name: "fallback/model", responses: []*loom.ChatResponse{{Content: "ok", FinishReason: loom.FinishReasonStop, ReasoningContent: "", ReasoningDetails: nil, ToolCalls: nil, Usage: loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, Model: ""}}, errs: nil, requests: nil, capabilities: loom.ModelCapabilities{StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}}

	resp, err := loom.CallModel(
		t.Context(),
		"test.failover",
		primary,
		loom.ChatRequest{Messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("hello")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}}, Tools: nil, ToolChoice: nil, Temperature: nil, TopP: nil, MaxTokens: nil, Stop: nil, Reasoning: loom.Reasoning{Mode: "", Effort: ""}, ResponseFormat: "", StructuredOutput: nil},
		loom.WithModelFailover(loom.FailoverConfig{
			ShouldFailover: loom.ShouldFailoverOnErrorOrFinishReason(loom.FinishReasonContentFilter),
			GetFailoverModel: func(context.Context, loom.FailoverAttempt) (loom.ChatModel, error) {
				return fallback, nil
			},
		}),
	)
	if err != nil {
		t.Fatalf("CallModel() error = %v", err)
	}
	if resp == nil || resp.Content != "ok" {
		t.Fatalf("resp = %#v", resp)
	}
}

func TestCallModel_NoFailoverReturnsOriginalResponse(t *testing.T) {
	t.Parallel()

	model := &fakeCallModel{
		name:         "primary/model",
		responses:    []*loom.ChatResponse{{Content: "blocked", FinishReason: loom.FinishReasonContentFilter, ReasoningContent: "", ReasoningDetails: nil, ToolCalls: nil, Usage: loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, Model: ""}},
		errs:         nil,
		requests:     nil,
		capabilities: loom.ModelCapabilities{StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false},
	}
	resp, err := loom.CallModel(t.Context(), "test", model, loom.ChatRequest{Messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("test task")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}}, Tools: nil, ToolChoice: nil, Temperature: nil, TopP: nil, MaxTokens: nil, Stop: nil, Reasoning: loom.Reasoning{Mode: "", Effort: ""}, ResponseFormat: "", StructuredOutput: nil})
	if err != nil {
		t.Fatalf("CallModel() error = %v", err)
	}
	if resp == nil || resp.Content != "blocked" {
		t.Fatalf("resp = %#v", resp)
	}
}

func TestCallModel_UsageAccumulatesAtBoundTurnAndStep(t *testing.T) {
	t.Parallel()

	sink := loom.NewMemorySink()
	rootModel := &fakeCallModel{name: "provider/root", responses: []*loom.ChatResponse{{
		Content: "root", Model: "actual/root", Usage: loom.Usage{PromptTokens: 11, CompletionTokens: 3, CachedTokens: 4, TotalTokens: 14, ReasoningTokens: 0, ReasoningTokensKnown: false},
		ReasoningContent: "",
		ReasoningDetails: nil,
		ToolCalls:        nil,
		FinishReason:     "",
	}}, errs: nil, requests: nil, capabilities: loom.ModelCapabilities{StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}}
	stepModel := &fakeCallModel{name: "provider/step", responses: []*loom.ChatResponse{{
		Content: "step", Usage: loom.Usage{PromptTokens: 17, CompletionTokens: 5, ReasoningTokens: 2, TotalTokens: 22, CachedTokens: 0, ReasoningTokensKnown: false},
		ReasoningContent: "",
		ReasoningDetails: nil,
		ToolCalls:        nil,
		FinishReason:     "",
		Model:            "",
	}}, errs: nil, requests: nil, capabilities: loom.ModelCapabilities{StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}}
	turn, err := loom.Run(t.Context(), func(ctx context.Context, w loom.TurnWriter, _ []loom.Turn, _ loom.UserMessage) error {
		if _, err := loom.CallModel(ctx, "sync.root", rootModel, loom.ChatRequest{Messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("test task")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}}, Tools: nil, ToolChoice: nil, Temperature: nil, TopP: nil, MaxTokens: nil, Stop: nil, Reasoning: loom.Reasoning{Mode: "", Effort: ""}, ResponseFormat: "", StructuredOutput: nil}); err != nil {
			return err
		}
		if err := w.Step(ctx, "structured", func(stepCtx context.Context, _ loom.Step) error {
			_, err := loom.CallModel(stepCtx, "sync.step", stepModel, loom.ChatRequest{Messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("test task")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}}, Tools: nil, ToolChoice: nil, Temperature: nil, TopP: nil, MaxTokens: nil, Stop: nil, Reasoning: loom.Reasoning{Mode: "", Effort: ""}, ResponseFormat: "", StructuredOutput: nil})
			return err
		}); err != nil {
			return err
		}
		return w.FinalAnswer(ctx, "done")
	}, loom.RunOptions{ConversationID: "conv_sync_usage", Sinks: []loom.Sink{sink}, Input: loom.TextUserMessage("x"), History: nil, TurnIndex: 0, Metadata: nil, OnSinkErr: nil, StrictSink: false, CaptureContent: false, AgentName: "", SpanAttributes: nil})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if got := turn.Usage; got.PromptTokens != 28 || got.CompletionTokens != 8 || got.CachedTokens != 4 || got.ReasoningTokens != 2 || got.TotalTokens != 36 {
		t.Fatalf("turn usage=%+v", got)
	}
	if len(turn.Items) < 1 || turn.Items[0].Kind != loom.ItemKindStep || turn.Items[0].Usage.PromptTokens != 17 || turn.Items[0].Usage.CompletionTokens != 5 {
		t.Fatalf("step usage not attributed: %+v", turn.Items)
	}
	calls := sink.LLMCalls()
	if len(calls) != 2 {
		t.Fatalf("llm calls=%d, want 2: %+v", len(calls), calls)
	}
	if calls[0].Model != "actual/root" || calls[0].StepPath != "" || calls[1].Model != "provider/step" || calls[1].StepPath == "" {
		t.Fatalf("unexpected usage attribution: %+v", calls)
	}
}

func TestCallModel_FailoverCountsEveryPaidResponse(t *testing.T) {
	t.Parallel()

	sink := loom.NewMemorySink()
	primary := &fakeCallModel{name: "primary", responses: []*loom.ChatResponse{{
		Content: "blocked", FinishReason: loom.FinishReasonContentFilter, Usage: loom.Usage{PromptTokens: 7, CompletionTokens: 1, TotalTokens: 8, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false},
		ReasoningContent: "",
		ReasoningDetails: nil,
		ToolCalls:        nil,
		Model:            "",
	}}, errs: nil, requests: nil, capabilities: loom.ModelCapabilities{StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}}
	fallback := &fakeCallModel{name: "fallback", responses: []*loom.ChatResponse{{
		Content: "ok", FinishReason: loom.FinishReasonStop, Usage: loom.Usage{PromptTokens: 9, CompletionTokens: 2, TotalTokens: 11, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false},
		ReasoningContent: "",
		ReasoningDetails: nil,
		ToolCalls:        nil,
		Model:            "",
	}}, errs: nil, requests: nil, capabilities: loom.ModelCapabilities{StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}}
	turn, err := loom.Run(t.Context(), func(ctx context.Context, w loom.TurnWriter, _ []loom.Turn, _ loom.UserMessage) error {
		_, err := loom.CallModel(ctx, "sync.failover", primary, loom.ChatRequest{Messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("test task")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}}, Tools: nil, ToolChoice: nil, Temperature: nil, TopP: nil, MaxTokens: nil, Stop: nil, Reasoning: loom.Reasoning{Mode: "", Effort: ""}, ResponseFormat: "", StructuredOutput: nil}, loom.WithModelFailover(loom.FailoverConfig{
			ShouldFailover:   loom.ShouldFailoverOnErrorOrFinishReason(loom.FinishReasonContentFilter),
			GetFailoverModel: func(context.Context, loom.FailoverAttempt) (loom.ChatModel, error) { return fallback, nil },
		}))
		if err != nil {
			return err
		}
		return w.FinalAnswer(ctx, "done")
	}, loom.RunOptions{ConversationID: "conv_sync_failover", Sinks: []loom.Sink{sink}, Input: loom.TextUserMessage("x"), History: nil, TurnIndex: 0, Metadata: nil, OnSinkErr: nil, StrictSink: false, CaptureContent: false, AgentName: "", SpanAttributes: nil})
	if err != nil {
		t.Fatal(err)
	}
	if turn.Usage.PromptTokens != 16 || turn.Usage.CompletionTokens != 3 || turn.Usage.TotalTokens != 19 || len(sink.LLMCalls()) != 2 {
		t.Fatalf("paid failover usage lost: turn=%+v calls=%+v", turn.Usage, sink.LLMCalls())
	}
}
