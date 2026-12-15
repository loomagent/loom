package loom_test

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"

	"github.com/loomagent/loom"
)

func noCaps() loom.ModelCapabilities {
	return loom.ModelCapabilities{StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}
}

func frame(content, reasoning string, calls []loom.ToolCallDelta, finish loom.FinishReason, usage *loom.Usage) *loom.Chunk {
	return &loom.Chunk{ContentDelta: content, ReasoningContentDelta: reasoning, ReasoningDetails: nil, ToolCallDeltas: calls, FinishReason: finish, Usage: usage, Model: ""}
}

func prefixToolRequest(choice *loom.ToolChoice) loom.ChatRequest {
	tool := loom.ToolInfo{Name: "lookup", Description: "Look a term up.", Parameters: nil, Billable: true, EndsToolPhase: false}
	return loom.ChatRequest{Messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("task")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}}, Reasoning: loom.Reasoning{Mode: loom.ReasoningModeEnabled, Effort: ""}, Tools: []loom.ToolInfo{tool}, ToolChoice: choice, Temperature: nil, TopP: nil, MaxTokens: nil, Stop: nil, ResponseFormat: "", StructuredOutput: nil}
}

func runPrefixToolFinal(t *testing.T, frames []*loom.Chunk, req loom.ChatRequest) (*loom.Turn, *loom.ChatResponse, error) {
	t.Helper()
	model := &finalStreamModel{frames: frames, err: nil, streamErr: nil, beforeRecv: nil, caps: noCaps()}
	var response *loom.ChatResponse
	var streamErr error
	turn, _ := loom.Run(t.Context(), func(ctx context.Context, w loom.TurnWriter, _ []loom.Turn, _ loom.UserMessage) error {
		response, streamErr = loom.StreamLLMToFinalAnswer(ctx, w, "final", model, req)
		return streamErr
	}, loom.RunOptions{ConversationID: "prefix-tools", Sinks: nil, History: nil, Input: loom.UserMessage{Parts: nil, Source: "", Purpose: ""}, TurnIndex: 0, Metadata: nil, OnSinkErr: nil, StrictSink: false, CaptureContent: false, AgentName: "", SpanAttributes: nil})
	return turn, response, streamErr
}

// Tools kept only for a stable prompt prefix never run: a call before any answer
// text stops the attempt with nothing committed and its reasoning completed, so the
// caller can ask again, and its usage is still reported.
func TestUserPrefixOnlyToolCallBeforeAnswerCommitsNothing(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		usage := &loom.Usage{PromptTokens: 7, CompletionTokens: 3, CachedTokens: 5, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 10}
		frames := []*loom.Chunk{
			frame("", "think", nil, "", nil),
			frame("", "", []loom.ToolCallDelta{{Index: 0, ID: "c1", Name: "lookup", Arguments: ""}}, "", nil),
			frame("", "", []loom.ToolCallDelta{{Index: 0, ID: "", Name: "", Arguments: "{}"}}, loom.FinishReasonToolCalls, usage),
		}
		turn, response, err := runPrefixToolFinal(t, frames, prefixToolRequest(nil))
		if !errors.Is(err, loom.ErrToolCallInFinalAnswer) || turn.Status != loom.TurnStatusFailed {
			t.Fatalf("err=%v turn=%+v", err, turn)
		}
		if response == nil || response.Usage.CachedTokens != 5 || turn.Usage.TotalTokens != 10 {
			t.Fatalf("usage lost: response=%+v turn usage=%+v", response, turn.Usage)
		}
		for _, item := range turn.Items {
			if item.Kind == loom.ItemKindFinalAnswer {
				t.Fatalf("an answer item opened: %+v", item)
			}
			if item.Kind == loom.ItemKindReasoning && item.Status != loom.ItemStatusCompleted {
				t.Fatalf("reasoning item status = %v", item.Status)
			}
		}
	})
}

// Once the answer is being delivered, a trailing prefix-only tool call is discarded
// and the delivered answer commits.
func TestUserPrefixOnlyToolCallAfterAnswerKeepsTheAnswer(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		frames := []*loom.Chunk{
			frame("hello", "", nil, "", nil),
			frame(" world", "", nil, "", nil),
			frame("", "", []loom.ToolCallDelta{{Index: 0, ID: "c1", Name: "lookup", Arguments: "{}"}}, loom.FinishReasonToolCalls, nil),
		}
		turn, response, err := runPrefixToolFinal(t, frames, prefixToolRequest(&loom.ToolChoice{Mode: loom.ToolChoiceAuto, Name: ""}))
		if err != nil || turn.Status != loom.TurnStatusCompleted {
			t.Fatalf("err=%v turn=%+v", err, turn)
		}
		if response.Content != "hello world" || response.FinishReason != loom.FinishReasonStop || len(response.ToolCalls) != 0 {
			t.Fatalf("response=%+v", response)
		}
	})
}

// A final answer cannot be asked to call a tool.
func TestFinalAnswerRejectsForcedToolChoice(t *testing.T) {
	t.Parallel()
	for _, choice := range []*loom.ToolChoice{{Mode: loom.ToolChoiceRequired, Name: ""}, {Mode: loom.ToolChoiceSpecific, Name: "lookup"}} {
		_, _, err := runPrefixToolFinal(t, nil, prefixToolRequest(choice))
		if err == nil || errors.Is(err, loom.ErrToolCallInFinalAnswer) {
			t.Fatalf("choice %v: err=%v", choice.Mode, err)
		}
	}
}
