package loom_test

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"

	"github.com/loomagent/loom"
)

func Test_user_final_stream_requires_user_history_with_custom_model(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name     string
		messages []loom.Message
		valid    bool
	}{
		{name: "empty", messages: nil, valid: false},
		{name: "system only", messages: []loom.Message{{Role: loom.RoleSystem, Parts: []loom.ContentPart{loom.TextPart("rules")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}}, valid: false},
		{name: "assistant only", messages: []loom.Message{{Role: loom.RoleAssistant, Parts: []loom.ContentPart{loom.TextPart("answer")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}}, valid: false},
		{name: "tool only", messages: []loom.Message{{Role: loom.RoleTool, ToolCallID: "call-1", Parts: []loom.ContentPart{loom.TextPart("result")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: ""}}, valid: false},
		{name: "user task", messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("task")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}}, valid: true},
		{name: "assistant continuation", messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("task")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}, {Role: loom.RoleAssistant, Parts: []loom.ContentPart{loom.TextPart("draft")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}}, valid: true},
		{name: "tool continuation", messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("task")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}, {Role: loom.RoleAssistant, ToolCalls: []loom.ToolCall{{ID: "call-1", Name: "lookup", Arguments: "{}"}}, Parts: nil, ReasoningContent: "", ReasoningDetails: nil, Name: "", ToolCallID: ""}, {Role: loom.RoleTool, ToolCallID: "call-1", Parts: []loom.ContentPart{loom.TextPart("result")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: ""}}, valid: true},
	} {
		t.Run("user "+tc.name, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				// Given a custom model that accepts any input and returns a billable answer.
				model := &finalStreamModel{frames: []*loom.Chunk{{ContentDelta: "ok", FinishReason: loom.FinishReasonStop, Usage: &loom.Usage{TotalTokens: 2, PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false}, ReasoningContentDelta: "", ReasoningDetails: nil, ToolCallDeltas: nil, Model: ""}}, err: nil, streamErr: nil, beforeRecv: nil, caps: loom.ModelCapabilities{StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}}
				sink := loom.NewMemorySink()
				var response *loom.ChatResponse
				// When the host uses the public final-answer entry point through a real Turn.
				turn, err := loom.Run(t.Context(), func(ctx context.Context, w loom.TurnWriter, _ []loom.Turn, _ loom.UserMessage) error {
					var streamErr error
					response, streamErr = loom.StreamLLMToFinalAnswer(ctx, w, "final", model, loom.ChatRequest{Messages: tc.messages, Reasoning: loom.Reasoning{Mode: loom.ReasoningModeDisabled, Effort: ""}, Tools: nil, ToolChoice: nil, Temperature: nil, TopP: nil, MaxTokens: nil, Stop: nil, ResponseFormat: "", StructuredOutput: nil})
					return streamErr
				}, loom.RunOptions{ConversationID: tc.name, Sinks: []loom.Sink{sink}, StrictSink: true, History: nil, Input: loom.UserMessage{Parts: nil, Source: "", Purpose: ""}, TurnIndex: 0, Metadata: nil, OnSinkErr: nil, CaptureContent: false, AgentName: "", SpanAttributes: nil})
				// Then valid user history completes; missing-user input fails locally without output or usage.
				assertUserHistoryOutcome(t, tc.valid, response, turn, err, sink)
			})
		})
	}
}

func TestUserReceivesLocalValidationWithCustomModel(t *testing.T) {
	t.Parallel()

	for _, entry := range []string{"chat", "rebuilt request", "stream"} {
		t.Run("user "+entry, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				// Given a custom model that would otherwise accept an empty context,
				model := &fakeCallModel{responses: []*loom.ChatResponse{{Content: "accepted", ReasoningContent: "", ReasoningDetails: nil, ToolCalls: nil, FinishReason: "", Usage: loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, Model: ""}}, name: "", errs: nil, requests: nil, capabilities: loom.ModelCapabilities{StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}}
				req := loom.ChatRequest{Messages: []loom.Message{{Role: loom.RoleSystem, Parts: []loom.ContentPart{loom.TextPart("rules")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}}, Tools: nil, ToolChoice: nil, Temperature: nil, TopP: nil, MaxTokens: nil, Stop: nil, Reasoning: loom.Reasoning{Mode: "", Effort: ""}, ResponseFormat: "", StructuredOutput: nil}
				var response *loom.ChatResponse
				var err error
				// When a caller submits or rebuilds a request with no user message,
				switch entry {
				case "chat":
					response, err = loom.CallModel(t.Context(), "test", model, req)
				case "rebuilt request":
					response, err = loom.CallModel(t.Context(), "test", model, loom.ChatRequest{Messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("task")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}}, Tools: nil, ToolChoice: nil, Temperature: nil, TopP: nil, MaxTokens: nil, Stop: nil, Reasoning: loom.Reasoning{Mode: "", Effort: ""}, ResponseFormat: "", StructuredOutput: nil}, loom.WithCallModelRequestForModel(func(loom.ChatModel) (loom.ChatRequest, error) { return req, nil }))
				case "stream":
					response, err = loom.StreamLLMToStep(t.Context(), nil, "test", model, req)
				default:
					t.Fatal("unknown entry point")
				}
				// Then even a model outside the built-in providers receives a local error.
				var local *loom.RequestValidationError
				if response != nil || !errors.Is(err, loom.ErrMissingUserMessage) || !errors.As(err, &local) {
					t.Fatalf("response=%+v error=%v", response, err)
				}
			})
		})
	}
}

func Test_user_structured_retry_cannot_replace_a_missing_user_task(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		// Given a retry callback capable of turning a missing task into a valid request.
		contract, _, _ := reviewContract()
		model := &fakeStructuredModel{responses: []string{`{"overall_done":true,"notes":"ok"}`}, capabilities: loom.ModelCapabilities{StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}, requests: nil}
		var retried bool
		// When a structured call begins with only system instructions.
		_, response, err := loom.ChatStructuredArgs(t.Context(), "test", model, loom.ChatRequest{Messages: []loom.Message{{Role: loom.RoleSystem, Parts: []loom.ContentPart{loom.TextPart("rules")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}}, Tools: nil, ToolChoice: nil, Temperature: nil, TopP: nil, MaxTokens: nil, Stop: nil, Reasoning: loom.Reasoning{Mode: "", Effort: ""}, ResponseFormat: "", StructuredOutput: nil}, contract,
			loom.WithStructuredAttempts(2), loom.WithStructuredNextRequest(func(_ context.Context, attempt loom.StructuredAttempt) (*loom.ChatRequest, error) {
				retried = true
				req := attempt.Request
				req.Messages = append(req.Messages, loom.Message{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("repair")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""})
				return &req, nil
			}))
		// Then input validation is terminal, before corrective feedback or model output.
		var local *loom.RequestValidationError
		if !errors.Is(err, loom.ErrMissingUserMessage) || !errors.As(err, &local) || response != nil || retried {
			t.Fatalf("missing task was admitted to retry: response=%+v retried=%t error=%v", response, retried, err)
		}
	})
}

// assertUserHistoryOutcome checks that valid user history completes and that missing-user input
// fails locally without output or usage.
func assertUserHistoryOutcome(t *testing.T, valid bool, response *loom.ChatResponse, turn *loom.Turn, err error, sink *loom.MemorySink) {
	t.Helper()
	if valid {
		if err != nil || response == nil || response.Content != "ok" || turn.Status != loom.TurnStatusCompleted {
			t.Fatalf("valid history: response=%+v turn=%+v error=%v", response, turn, err)
		}
		return
	}
	var local *loom.RequestValidationError
	if !errors.Is(err, loom.ErrMissingUserMessage) || !errors.As(err, &local) || response != nil || turn.Status != loom.TurnStatusFailed {
		t.Fatalf("missing user must fail locally: response=%+v turn=%+v error=%v", response, turn, err)
	}
	if len(sink.DeltaEvents()) != 0 || turn.Usage.TotalTokens != 0 {
		t.Fatalf("rejected input produced output or usage: deltas=%v usage=%+v", sink.DeltaEvents(), turn.Usage)
	}
}
