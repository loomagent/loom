package react_test

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/loomagent/loom"
	"github.com/loomagent/loom/react"
)

func zeroUsage() loom.Usage {
	return loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}
}

func callResponse(id, name string) *loom.ChatResponse {
	return &loom.ChatResponse{ToolCalls: []loom.ToolCall{{ID: id, Name: name, Arguments: ""}}, FinishReason: loom.FinishReasonToolCalls, Content: "", ReasoningContent: "", ReasoningDetails: nil, Usage: zeroUsage(), Model: ""}
}

func answerResponse() *loom.ChatResponse {
	return &loom.ChatResponse{Content: "the answer", FinishReason: loom.FinishReasonStop, ReasoningContent: "", ReasoningDetails: nil, ToolCalls: nil, Usage: zeroUsage(), Model: ""}
}

func stableModel(responses ...*loom.ChatResponse) *scriptedModel {
	return &scriptedModel{responses: responses, name: "", capabilities: loom.ModelCapabilities{StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}, errs: nil, requests: nil}
}

func stableConfig(model loom.ChatModel, tools *loom.ToolRegistry) react.Config {
	return react.Config{Messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("test task")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}}, Model: model, Tools: tools, Reasoning: loom.Reasoning{Mode: loom.ReasoningModeDisabled, Effort: ""}, StableToolPrefix: true, PrefixToolCallPrompt: "", MaxPrefixToolCallRetries: 0, MaxToolCalls: 1, SensitiveFallback: nil, MaxSteps: 0, MaxToolRounds: 0, ToolCallLimits: nil, MaxConsecutiveRefusals: 0, SoftLandingPrompt: "", ToolPhaseEndedPrompt: "", SoftLandingReserve: 0, DeadlineSoftLandingPrompt: "", Purpose: "", CallModel: nil, PrepareModelCallContext: nil, ReserveTools: nil, ExecuteTools: nil, MaxTokens: nil, StepPolicies: nil, AfterToolsPolicies: nil, FinishPolicies: nil, TransformToolResults: nil, KeepFinalReasoning: false}
}

func runStableToFinalAnswer(t *testing.T, cfg react.Config) (*loom.Turn, *react.Result, error) {
	t.Helper()
	var result *react.Result
	var runErr error
	turn, err := loom.Run(t.Context(), func(ctx context.Context, w loom.TurnWriter, _ []loom.Turn, _ loom.UserMessage) error {
		result, runErr = react.RunToFinalAnswer(ctx, w, cfg)
		return runErr
	}, loom.RunOptions{ConversationID: "stable-prefix", Sinks: nil, History: nil, Input: loom.UserMessage{Parts: nil, Source: "", Purpose: ""}, TurnIndex: 0, Metadata: nil, OnSinkErr: nil, StrictSink: false, CaptureContent: false, AgentName: "", SpanAttributes: nil})
	if runErr != nil {
		return turn, result, runErr
	}
	return turn, result, err
}

func countingLookup(calls *int) *loom.Tool {
	return loom.NewArgsTool(loom.MustArgsContract("lookup"), "Look a term up.", time.Minute,
		func(context.Context, loom.Args) (string, error) { *calls++; return `{}`, nil }, loom.WithBillable())
}

func toolNames(tools []loom.ToolInfo) []string {
	names := make([]string, 0, len(tools))
	for _, tool := range tools {
		names = append(names, tool.Name)
	}
	return names
}

func lastSystemText(messages []loom.Message) string {
	for _, message := range slices.Backward(messages) {
		if message.Role == loom.RoleSystem {
			return loom.TextOf(message.Parts)
		}
	}
	return ""
}

// The user's run keeps one prompt prefix from the first research round to the
// streamed answer: an exhausted tool stays defined but is refused when called,
// and the final round carries the same tools without running any of them.
func TestUserStableToolPrefixKeepsEveryRequestOnOneToolList(t *testing.T) {
	t.Parallel()
	lookupCalls, terminalCalls := 0, 0
	model := stableModel(
		callResponse("c1", "lookup"),
		callResponse("c2", "lookup"),
		callResponse("c3", "finalize_answer"),
		callResponse("c4", "lookup"),
		answerResponse(),
	)
	turn, result, err := runStableToFinalAnswer(t, stableConfig(model, loom.NewToolRegistry(countingLookup(&lookupCalls), terminalTool(&terminalCalls))))
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if turn.Status != loom.TurnStatusCompleted || !result.FinalAnswerCommitted || result.FinalContent != "the answer" {
		t.Fatalf("turn=%v result=%+v", turn.Status, result)
	}
	if lookupCalls != 1 || terminalCalls != 1 {
		t.Fatalf("lookup=%d terminal=%d, want the exhausted call and the final-round call unexecuted", lookupCalls, terminalCalls)
	}
	if got := toolResultContent(model.requests[2].Messages, "c2"); !strings.Contains(got, "limit") {
		t.Fatalf("exhausted call result = %q", got)
	}
	want := []string{"lookup", "finalize_answer"}
	for i, request := range model.requests {
		if !slices.Equal(toolNames(request.Tools), want) {
			t.Fatalf("request %d tools = %v, want %v", i, toolNames(request.Tools), want)
		}
		if request.ToolChoice == nil || request.ToolChoice.Mode != loom.ToolChoiceAuto {
			t.Fatalf("request %d tool choice = %+v", i, request.ToolChoice)
		}
	}
	retry := model.requests[4]
	if !strings.Contains(lastSystemText(retry.Messages), "not executed") || len(retry.Messages) != len(model.requests[3].Messages)+1 {
		t.Fatalf("retry must append one reminder to the same messages, got %q", lastSystemText(retry.Messages))
	}
	if !slices.Equal(toolNames(result.FinalTools), want) {
		t.Fatalf("final tools = %v", toolNames(result.FinalTools))
	}
}

// A model that keeps calling tools in the final round gets one last request
// without tools, so the run still ends with an answer.
func TestUserStableToolPrefixFallsBackToToolFreeFinalRound(t *testing.T) {
	t.Parallel()
	terminalCalls := 0
	model := stableModel(
		callResponse("c1", "finalize_answer"),
		callResponse("c2", "finalize_answer"),
		callResponse("c3", "finalize_answer"),
		callResponse("c4", "finalize_answer"),
		answerResponse(),
	)
	_, result, err := runStableToFinalAnswer(t, stableConfig(model, loom.NewToolRegistry(terminalTool(&terminalCalls))))
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if terminalCalls != 1 || result.FinalContent != "the answer" || len(result.FinalTools) != 0 {
		t.Fatalf("terminal=%d result=%+v", terminalCalls, result)
	}
	last := model.requests[len(model.requests)-1]
	if len(model.requests) != 5 || len(last.Tools) != 0 || last.ToolChoice == nil || last.ToolChoice.Mode != loom.ToolChoiceNone {
		t.Fatalf("requests=%d last tools=%v choice=%+v", len(model.requests), toolNames(last.Tools), last.ToolChoice)
	}
}

// A buffered soft landing keeps the prefix too, and its final round runs no tool.
func TestBufferedStableToolPrefixSoftLandingRunsNoTool(t *testing.T) {
	t.Parallel()
	lookupCalls := 0
	model := stableModel(
		callResponse("c1", "lookup"),
		callResponse("c2", "lookup"),
		answerResponse(),
	)
	cfg := stableConfig(model, loom.NewToolRegistry(countingLookup(&lookupCalls)))
	cfg.MaxToolCalls = 0
	cfg.MaxSteps = 1
	cfg.PrefixToolCallPrompt = "custom reminder"
	result, err := runTerminalCase(t, cfg, "stable-buffered")
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if lookupCalls != 1 || result.FinalContent != "the answer" || !result.SoftLanded {
		t.Fatalf("lookup=%d result=%+v", lookupCalls, result)
	}
	for i, request := range model.requests {
		if !slices.Equal(toolNames(request.Tools), []string{"lookup"}) {
			t.Fatalf("request %d tools = %v", i, toolNames(request.Tools))
		}
	}
	if lastSystemText(model.requests[2].Messages) != "custom reminder" || lastSystemText(result.Messages) != "custom reminder" {
		t.Fatal("the reminder must reach the retried request and the result history")
	}
}

// A model that keeps calling an exhausted tool it can still see ends the tool
// phase as a budget boundary would, and the user still gets an answer.
func TestUserRepeatedCallsToWithdrawnToolEndTheToolPhase(t *testing.T) {
	t.Parallel()
	lookupCalls, terminalCalls := 0, 0
	model := stableModel(
		callResponse("c1", "lookup"),
		callResponse("c2", "lookup"),
		callResponse("c3", "lookup"),
		callResponse("c4", "lookup"),
		answerResponse(),
	)
	_, result, err := runStableToFinalAnswer(t, stableConfig(model, loom.NewToolRegistry(countingLookup(&lookupCalls), terminalTool(&terminalCalls))))
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if len(model.requests) != 5 || terminalCalls != 0 || lookupCalls != 1 || result.FinalizationReason != "tool_budget" || result.FinalContent != "the answer" || !result.SoftLanded {
		t.Fatalf("lookup=%d result=%+v", lookupCalls, result)
	}
}

// KeepFinalReasoning sends the final round with the configured reasoning, so a
// provider that renders history per reasoning mode keeps one prompt.
func TestUserKeepFinalReasoningSendsTheSameReasoning(t *testing.T) {
	t.Parallel()
	terminalCalls := 0
	model := stableModel(callResponse("c1", "finalize_answer"), answerResponse())
	model.capabilities = loom.ModelCapabilities{Reasoning: loom.ReasoningSupportToggleable, ReasoningEfforts: []loom.ReasoningEffort{loom.ReasoningEffortLow, loom.ReasoningEffortHigh}, StructuredOutput: "", ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}
	cfg := stableConfig(model, loom.NewToolRegistry(terminalTool(&terminalCalls)))
	cfg.Reasoning = loom.Reasoning{Mode: loom.ReasoningModeEnabled, Effort: loom.ReasoningEffortHigh}
	cfg.KeepFinalReasoning = true
	if _, result, err := runStableToFinalAnswer(t, cfg); err != nil || result.FinalContent != "the answer" {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	if len(model.requests) != 2 || model.requests[1].Reasoning != cfg.Reasoning {
		t.Fatalf("final reasoning = %+v, want %+v", model.requests[len(model.requests)-1].Reasoning, cfg.Reasoning)
	}
}
