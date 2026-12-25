package react_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/loomagent/loom"
	"github.com/loomagent/loom/react"
)

// documentedDefaultRefusals is the bound a run uses when Config.MaxConsecutiveRefusals
// is zero.
const documentedDefaultRefusals = 3

// A model that keeps bundling the terminal tool with others is making no progress, so the run stops
// with a clear error instead of asking again until an unlimited MaxSteps runs out.
func TestConsecutiveRefusedBatchesAreBounded(t *testing.T) {
	t.Parallel()
	terminalCalls, lookupCalls := 0, 0
	lookup := loom.NewArgsTool(loom.MustArgsContract("lookup"), "Look a term up.",
		time.Minute,
		func(context.Context, loom.Args) (string, error) { lookupCalls++; return `{}`, nil })
	mixed := &loom.ChatResponse{
		ToolCalls:        []loom.ToolCall{{ID: "c1", Name: "lookup", Arguments: ""}, {ID: "c2", Name: "finalize_answer", Arguments: ""}},
		FinishReason:     loom.FinishReasonToolCalls,
		Content:          "",
		ReasoningContent: "",
		ReasoningDetails: nil,
		Usage:            loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0},
		Model:            "",
	}
	model := &scriptedModel{responses: []*loom.ChatResponse{mixed, mixed, mixed, mixed}, name: "", capabilities: loom.ModelCapabilities{StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}, errs: nil, requests: nil}
	cfg := react.Config{Messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("test task")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}}, Model: model, Tools: loom.NewToolRegistry(lookup, terminalTool(&terminalCalls)), SensitiveFallback: nil, Reasoning: loom.Reasoning{Mode: "", Effort: ""}, MaxSteps: 0, MaxToolRounds: 0, MaxToolCalls: 0, ToolCallLimits: nil, MaxConsecutiveRefusals: 0, MaxConsecutiveRepeatedCalls: 0, SoftLandingPrompt: "", ToolPhaseEndedPrompt: "", SoftLandingReserve: 0, DeadlineSoftLandingPrompt: "", Purpose: "", CallModel: nil, PrepareModelCallContext: nil, ReserveTools: nil, ExecuteTools: nil, MaxTokens: nil, StepPolicies: nil, AfterToolsPolicies: nil, FinishPolicies: nil, TransformToolResults: nil, StableToolPrefix: false, PrefixToolCallPrompt: "", MaxPrefixToolCallRetries: 0, EmptyAnswerPrompt: ""}
	result, err := runTerminalCase(t, cfg, "refusal-bound")
	refused, ok := errors.AsType[*react.RefusedBatchesError](err)
	if !ok {
		t.Fatalf("err = %v, want a RefusedBatchesError", err)
	}
	if refused.Refusals != documentedDefaultRefusals || refused.Reason != "terminal_tool_not_alone" {
		t.Fatalf("refusal = %+v", refused)
	}
	if result != nil {
		t.Fatalf("a stopped run must not report a result: %+v", result)
	}
	if lookupCalls != 0 || terminalCalls != 0 {
		t.Fatalf("nothing may run: lookup=%d terminal=%d", lookupCalls, terminalCalls)
	}
	if len(model.requests) != int(documentedDefaultRefusals) {
		t.Fatalf("requests = %d, want %d: the run must stop before asking again", len(model.requests), documentedDefaultRefusals)
	}
	// The refusals were written as tool results before the run stopped.
	if content := toolResultContent(model.requests[1].Messages, "c1"); content == "" {
		t.Fatal("the refusal must be recorded in the conversation")
	}
}

// One real execution is progress, so the counter starts over.
func TestRefusalCounterResetsAfterExecution(t *testing.T) {
	t.Parallel()
	terminalCalls, lookupCalls := 0, 0
	lookup := loom.NewArgsTool(loom.MustArgsContract("lookup"), "Look a term up.",
		time.Minute,
		func(context.Context, loom.Args) (string, error) { lookupCalls++; return `{}`, nil })
	mixed := &loom.ChatResponse{
		ToolCalls:        []loom.ToolCall{{ID: "c1", Name: "lookup", Arguments: ""}, {ID: "c2", Name: "finalize_answer", Arguments: ""}},
		FinishReason:     loom.FinishReasonToolCalls,
		Content:          "",
		ReasoningContent: "",
		ReasoningDetails: nil,
		Usage:            loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0},
		Model:            "",
	}
	lookupOnly := &loom.ChatResponse{
		ToolCalls:        []loom.ToolCall{{ID: "c3", Name: "lookup", Arguments: ""}},
		FinishReason:     loom.FinishReasonToolCalls,
		Content:          "",
		ReasoningContent: "",
		ReasoningDetails: nil,
		Usage:            loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0},
		Model:            "",
	}
	model := &scriptedModel{responses: []*loom.ChatResponse{
		mixed, lookupOnly, mixed, lookupOnly,
		{ToolCalls: []loom.ToolCall{{ID: "c4", Name: "finalize_answer", Arguments: ""}}, FinishReason: loom.FinishReasonToolCalls, Content: "", ReasoningContent: "", ReasoningDetails: nil, Usage: loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, Model: ""},
		{Content: "the answer", FinishReason: loom.FinishReasonStop, ReasoningContent: "", ReasoningDetails: nil, ToolCalls: nil, Usage: loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, Model: ""},
	}, name: "", capabilities: loom.ModelCapabilities{StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}, errs: nil, requests: nil}
	cfg := react.Config{Messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("test task")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}}, Model: model, Tools: loom.NewToolRegistry(lookup, terminalTool(&terminalCalls)), SensitiveFallback: nil, Reasoning: loom.Reasoning{Mode: "", Effort: ""}, MaxSteps: 0, MaxToolRounds: 0, MaxToolCalls: 0, ToolCallLimits: nil, MaxConsecutiveRefusals: 0, MaxConsecutiveRepeatedCalls: 0, SoftLandingPrompt: "", ToolPhaseEndedPrompt: "", SoftLandingReserve: 0, DeadlineSoftLandingPrompt: "", Purpose: "", CallModel: nil, PrepareModelCallContext: nil, ReserveTools: nil, ExecuteTools: nil, MaxTokens: nil, StepPolicies: nil, AfterToolsPolicies: nil, FinishPolicies: nil, TransformToolResults: nil, StableToolPrefix: false, PrefixToolCallPrompt: "", MaxPrefixToolCallRetries: 0, EmptyAnswerPrompt: ""}
	result, err := runTerminalCase(t, cfg, "refusal-reset")
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if lookupCalls != 2 || terminalCalls != 1 {
		t.Fatalf("lookup=%d terminal=%d, want 2 and 1", lookupCalls, terminalCalls)
	}
	if result == nil || result.EndedByTool != "finalize_answer" || !result.ToolPhaseEnded {
		t.Fatalf("result = %+v", result)
	}
}

// Budget refusals count too: switching the reason does not make a spinning model progress.
func TestBudgetRefusalsAlsoCount(t *testing.T) {
	t.Parallel()
	terminalCalls, lookupCalls := 0, 0
	lookup := loom.NewArgsTool(loom.MustArgsContract("lookup"), "Look a term up.",
		time.Minute,
		func(context.Context, loom.Args) (string, error) { lookupCalls++; return `{}`, nil }, loom.WithBillable())
	lookupOnly := &loom.ChatResponse{
		ToolCalls:        []loom.ToolCall{{ID: "c1", Name: "lookup", Arguments: ""}},
		FinishReason:     loom.FinishReasonToolCalls,
		Content:          "",
		ReasoningContent: "",
		ReasoningDetails: nil,
		Usage:            loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0},
		Model:            "",
	}
	model := &scriptedModel{responses: []*loom.ChatResponse{lookupOnly, lookupOnly, lookupOnly, lookupOnly}, name: "", capabilities: loom.ModelCapabilities{StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}, errs: nil, requests: nil}
	cfg := react.Config{Messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("test task")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}}, Model: model, Tools: loom.NewToolRegistry(lookup, terminalTool(&terminalCalls)), MaxToolCalls: 1, SensitiveFallback: nil, Reasoning: loom.Reasoning{Mode: "", Effort: ""}, MaxSteps: 0, MaxToolRounds: 0, ToolCallLimits: nil, MaxConsecutiveRefusals: 0, MaxConsecutiveRepeatedCalls: 0, SoftLandingPrompt: "", ToolPhaseEndedPrompt: "", SoftLandingReserve: 0, DeadlineSoftLandingPrompt: "", Purpose: "", CallModel: nil, PrepareModelCallContext: nil, ReserveTools: nil, ExecuteTools: nil, MaxTokens: nil, StepPolicies: nil, AfterToolsPolicies: nil, FinishPolicies: nil, TransformToolResults: nil, StableToolPrefix: false, PrefixToolCallPrompt: "", MaxPrefixToolCallRetries: 0, EmptyAnswerPrompt: ""}
	_, err := runTerminalCase(t, cfg, "budget-refusal-bound")
	refused, ok := errors.AsType[*react.RefusedBatchesError](err)
	if !ok {
		t.Fatalf("err = %v, want a RefusedBatchesError", err)
	}
	if refused.Reason != "tool_budget_exhausted" {
		t.Fatalf("refusal = %+v", refused)
	}
	if lookupCalls != 1 {
		t.Fatalf("lookup ran %d times, want the one call the budget allowed", lookupCalls)
	}
}
