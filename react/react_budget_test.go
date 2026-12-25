package react_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/loomagent/loom"
	"github.com/loomagent/loom/react"
)

func TestInternalToolsPreserveResearchBudgets(t *testing.T) {
	t.Parallel()
	for _, budget := range []string{"rounds", "total", "per_tool"} {
		t.Run(budget, func(t *testing.T) {
			t.Parallel()
			checkInternalToolBudget(t, budget)
		})
	}
}

// budgetResearchResponses scripts research rounds that mix billable lookups,
// free archive reads, and a terminal tool, then a final answer.
func budgetResearchResponses() []*loom.ChatResponse {
	sequence := 0
	calls := func(names ...string) *loom.ChatResponse {
		r := &loom.ChatResponse{FinishReason: loom.FinishReasonToolCalls, Usage: loom.Usage{PromptTokens: 2, TotalTokens: 2, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false}, Content: "", ReasoningContent: "", ReasoningDetails: nil, ToolCalls: nil, Model: ""}
		for _, name := range names {
			sequence++
			r.ToolCalls = append(r.ToolCalls, loom.ToolCall{ID: fmt.Sprintf("%s-%d", name, sequence), Name: name, Arguments: `{}`})
		}
		return r
	}
	return []*loom.ChatResponse{
		calls("lookup", "archive_read"), calls("archive_read"), calls("lookup", "lookup"),
		calls("lookup", "archive_read"), calls("finish"),
		{Content: "answer", FinishReason: loom.FinishReasonStop, Usage: loom.Usage{PromptTokens: 2, TotalTokens: 2, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false}, ReasoningContent: "", ReasoningDetails: nil, ToolCalls: nil, Model: ""},
	}
}

// applyResearchBudget sets the budget named by budget on cfg and returns how
// many billable lookups should run under it.
func applyResearchBudget(t *testing.T, budget string, cfg *react.Config) int {
	t.Helper()
	wantResearch := 2
	switch budget {
	case "rounds":
		cfg.MaxToolRounds = 2
		wantResearch = 3
	case "total":
		cfg.MaxToolCalls = 2
	case "per_tool":
		cfg.ToolCallLimits["lookup"] = 2
	default:
		t.Fatal(budget)
	}
	return wantResearch
}

func checkInternalToolBudget(t *testing.T, budget string) {
	t.Helper()
	model := &scriptedModel{responses: budgetResearchResponses(), name: "", capabilities: loom.ModelCapabilities{StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}, errs: nil, requests: nil}
	research, reads := 0, 0
	tools := loom.NewToolRegistry(
		loom.NewArgsTool(loom.MustArgsContract("lookup"), "lookup", time.Minute, func(context.Context, loom.Args) (string, error) { research++; return "evidence", nil }, loom.WithBillable()),
		// Billable classification follows cost, not capability: an
		// archive read is a networked yet free tool.
		loom.NewArgsTool(loom.MustArgsContract("archive_read"), "read", time.Minute, func(context.Context, loom.Args) (string, error) { reads++; return "saved evidence", nil }),
		loom.NewArgsTool(loom.MustArgsContract("finish"), "finish", time.Minute, func(context.Context, loom.Args) (string, error) { return "ok", nil }, loom.WithEndsToolPhase()),
	)
	cfg := react.Config{Messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("research")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}}, Model: model, Tools: tools, Reasoning: loom.Reasoning{Mode: loom.ReasoningModeDisabled, Effort: ""}, MaxSteps: 10, ToolCallLimits: map[string]uint64{}, SensitiveFallback: nil, MaxToolRounds: 0, MaxToolCalls: 0, MaxConsecutiveRefusals: 0, MaxConsecutiveRepeatedCalls: 0, SoftLandingPrompt: "", ToolPhaseEndedPrompt: "", SoftLandingReserve: 0, DeadlineSoftLandingPrompt: "", Purpose: "", CallModel: nil, PrepareModelCallContext: nil, ReserveTools: nil, ExecuteTools: nil, MaxTokens: nil, StepPolicies: nil, AfterToolsPolicies: nil, FinishPolicies: nil, TransformToolResults: nil, StableToolPrefix: false, PrefixToolCallPrompt: "", MaxPrefixToolCallRetries: 0, EmptyAnswerPrompt: ""}
	wantResearch := applyResearchBudget(t, budget, &cfg)
	var observed react.State
	cfg.AfterToolsPolicies = []react.AfterToolsPolicy{react.AfterToolsPolicyFunc(func(_ context.Context, _ loom.Writer, s react.State, _ []loom.ToolExecResult) (react.AfterToolsDecision, error) {
		observed = s
		return react.AfterToolsDecision{}, nil
	})}
	var result *react.Result
	turn, err := loom.Run(t.Context(), func(ctx context.Context, w loom.TurnWriter, _ []loom.Turn, _ loom.UserMessage) error {
		var e error
		result, e = react.RunToFinalAnswer(ctx, w, cfg)
		return e
	}, loom.RunOptions{ConversationID: "budget", Sinks: nil, History: nil, Input: loom.UserMessage{Parts: nil, Source: "", Purpose: ""}, TurnIndex: 0, Metadata: nil, OnSinkErr: nil, StrictSink: false, CaptureContent: false, AgentName: "", SpanAttributes: nil})
	if err != nil {
		t.Fatal(err)
	}
	if research != wantResearch || reads != 3 || observed.ToolRoundsUsed != 2 || observed.ToolCallsUsed != uint64(wantResearch) || observed.ToolUses["archive_read"] != 0 {
		t.Fatalf("research=%d reads=%d state=%+v", research, reads, observed)
	}
	if result == nil || !result.FinalAnswerCommitted || len(model.requests) != 6 || turn.Usage.PromptTokens != 12 {
		t.Fatalf("result=%+v requests=%d usage=%+v", result, len(model.requests), turn.Usage)
	}
	assertBudgetedRequests(t, model.requests)
}

// assertBudgetedRequests checks that the exhausted tool left the offered set,
// that the final request is tool-free, and that the over-budget call still
// received a response in history.
func assertBudgetedRequests(t *testing.T, requests []loom.ChatRequest) {
	t.Helper()
	last := requests[5]
	if len(last.Tools) != 0 || last.ToolChoice == nil || last.ToolChoice.Mode != loom.ToolChoiceNone {
		t.Fatalf("final request=%+v", last)
	}
	// The fourth request has no business tools, but reads and terminal remain.
	for _, info := range requests[3].Tools {
		if info.Name == "lookup" {
			t.Fatal("exhausted tool still exposed")
		}
	}
	found := false
	for _, msg := range last.Messages {
		if msg.Role == loom.RoleTool && msg.ToolCallID == "lookup-6" && loom.TextOf(msg.Parts) != "evidence" {
			found = true
		}
	}
	if !found {
		t.Fatal("over-budget response missing from history")
	}
}

func TestInternalToolsRemainBoundedByMaxSteps(t *testing.T) {
	t.Parallel()
	count := 0
	tool := loom.NewArgsTool(loom.MustArgsContract("read"), "read", time.Minute, func(context.Context, loom.Args) (string, error) { count++; return "evidence", nil })
	model := &scriptedModel{responses: []*loom.ChatResponse{
		{ToolCalls: []loom.ToolCall{{ID: "one", Name: "read", Arguments: `{}`}}, FinishReason: loom.FinishReasonToolCalls, Content: "", ReasoningContent: "", ReasoningDetails: nil, Usage: loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, Model: ""},
		{ToolCalls: []loom.ToolCall{{ID: "two", Name: "read", Arguments: `{}`}}, FinishReason: loom.FinishReasonToolCalls, Content: "", ReasoningContent: "", ReasoningDetails: nil, Usage: loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, Model: ""},
		{Content: "bounded answer", FinishReason: loom.FinishReasonStop, ReasoningContent: "", ReasoningDetails: nil, ToolCalls: nil, Usage: loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, Model: ""},
	}, name: "", capabilities: loom.ModelCapabilities{StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}, errs: nil, requests: nil}
	var result *react.Result
	_, err := loom.Run(t.Context(), func(ctx context.Context, w loom.TurnWriter, _ []loom.Turn, _ loom.UserMessage) error {
		var e error
		result, e = react.RunToFinalAnswer(ctx, w, react.Config{Messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("research")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}}, Model: model, Tools: loom.NewToolRegistry(tool), Reasoning: loom.Reasoning{Mode: loom.ReasoningModeDisabled, Effort: ""}, MaxSteps: 2, MaxToolRounds: 1, SensitiveFallback: nil, MaxToolCalls: 0, ToolCallLimits: nil, MaxConsecutiveRefusals: 0, MaxConsecutiveRepeatedCalls: 0, SoftLandingPrompt: "", ToolPhaseEndedPrompt: "", SoftLandingReserve: 0, DeadlineSoftLandingPrompt: "", Purpose: "", CallModel: nil, PrepareModelCallContext: nil, ReserveTools: nil, ExecuteTools: nil, MaxTokens: nil, StepPolicies: nil, AfterToolsPolicies: nil, FinishPolicies: nil, TransformToolResults: nil, StableToolPrefix: false, PrefixToolCallPrompt: "", MaxPrefixToolCallRetries: 0, EmptyAnswerPrompt: ""})
		return e
	}, loom.RunOptions{ConversationID: "bounded", Sinks: nil, History: nil, Input: loom.UserMessage{Parts: nil, Source: "", Purpose: ""}, TurnIndex: 0, Metadata: nil, OnSinkErr: nil, StrictSink: false, CaptureContent: false, AgentName: "", SpanAttributes: nil})
	if err != nil {
		t.Fatal(err)
	}
	if count != 2 || result.FinalizationReason != "step_limit" || !result.SoftLanded || len(model.requests[2].Tools) != 0 {
		t.Fatalf("calls=%d result=%+v", count, result)
	}
}

func TestToolRoundLimitCannotBeReopenedByPolicy(t *testing.T) {
	t.Parallel()
	count := 0
	tool := loom.NewArgsTool(loom.MustArgsContract("lookup"), "lookup", time.Minute, func(context.Context, loom.Args) (string, error) {
		count++
		return "evidence", errors.New("failed lookup")
	}, loom.WithBillable())
	read := loom.NewArgsTool(loom.MustArgsContract("read"), "read", time.Minute, func(context.Context, loom.Args) (string, error) { return "saved", nil })
	model := &scriptedModel{responses: []*loom.ChatResponse{
		{ToolCalls: []loom.ToolCall{{ID: "one", Name: "lookup", Arguments: `{}`}}, FinishReason: loom.FinishReasonToolCalls, Content: "", ReasoningContent: "", ReasoningDetails: nil, Usage: loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, Model: ""},
		{ToolCalls: []loom.ToolCall{{ID: "two", Name: "lookup", Arguments: `{}`}}, FinishReason: loom.FinishReasonToolCalls, Content: "", ReasoningContent: "", ReasoningDetails: nil, Usage: loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, Model: ""},
		{Content: "answer", FinishReason: loom.FinishReasonStop, ReasoningContent: "", ReasoningDetails: nil, ToolCalls: nil, Usage: loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, Model: ""},
	}, name: "", capabilities: loom.ModelCapabilities{StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}, errs: nil, requests: nil}
	cfg := react.Config{Messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("research")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}}, Model: model, Tools: loom.NewToolRegistry(tool, read), MaxSteps: 4, MaxToolRounds: 1, StepPolicies: []react.StepPolicy{react.StepPolicyFunc(func(_ context.Context, s react.State, p *react.StepPlan) error { p.Tools = s.ToolInfos; return nil })}, SensitiveFallback: nil, Reasoning: loom.Reasoning{Mode: "", Effort: ""}, MaxToolCalls: 0, ToolCallLimits: nil, MaxConsecutiveRefusals: 0, MaxConsecutiveRepeatedCalls: 0, SoftLandingPrompt: "", ToolPhaseEndedPrompt: "", SoftLandingReserve: 0, DeadlineSoftLandingPrompt: "", Purpose: "", CallModel: nil, PrepareModelCallContext: nil, ReserveTools: nil, ExecuteTools: nil, MaxTokens: nil, AfterToolsPolicies: nil, FinishPolicies: nil, TransformToolResults: nil, StableToolPrefix: false, PrefixToolCallPrompt: "", MaxPrefixToolCallRetries: 0, EmptyAnswerPrompt: ""}
	_, err := loom.Run(t.Context(), func(ctx context.Context, w loom.TurnWriter, _ []loom.Turn, _ loom.UserMessage) error {
		result, e := react.Run(ctx, w, cfg)
		if e != nil {
			return e
		}
		return w.FinalAnswer(ctx, result.FinalContent)
	}, loom.RunOptions{ConversationID: "policy", Sinks: nil, History: nil, Input: loom.UserMessage{Parts: nil, Source: "", Purpose: ""}, TurnIndex: 0, Metadata: nil, OnSinkErr: nil, StrictSink: false, CaptureContent: false, AgentName: "", SpanAttributes: nil})
	if err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("failed business reservations/policy bypass: calls=%d", count)
	}
}

func TestFreeToolLimitIsRejected(t *testing.T) {
	t.Parallel()
	tool := loom.NewArgsTool(loom.MustArgsContract("archive_read"), "read", time.Minute, func(context.Context, loom.Args) (string, error) { return "saved", nil })
	cfg := react.Config{Messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("research")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}}, Model: &scriptedModel{name: "", capabilities: loom.ModelCapabilities{StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}, responses: nil, errs: nil, requests: nil}, Tools: loom.NewToolRegistry(tool), Reasoning: loom.Reasoning{Mode: loom.ReasoningModeDisabled, Effort: ""}, ToolCallLimits: map[string]uint64{"archive_read": 1}, SensitiveFallback: nil, MaxSteps: 0, MaxToolRounds: 0, MaxToolCalls: 0, MaxConsecutiveRefusals: 0, MaxConsecutiveRepeatedCalls: 0, SoftLandingPrompt: "", ToolPhaseEndedPrompt: "", SoftLandingReserve: 0, DeadlineSoftLandingPrompt: "", Purpose: "", CallModel: nil, PrepareModelCallContext: nil, ReserveTools: nil, ExecuteTools: nil, MaxTokens: nil, StepPolicies: nil, AfterToolsPolicies: nil, FinishPolicies: nil, TransformToolResults: nil, StableToolPrefix: false, PrefixToolCallPrompt: "", MaxPrefixToolCallRetries: 0, EmptyAnswerPrompt: ""}
	_, err := loom.Run(t.Context(), func(ctx context.Context, w loom.TurnWriter, _ []loom.Turn, _ loom.UserMessage) error {
		_, e := react.Run(ctx, w, cfg)
		return e
	}, loom.RunOptions{ConversationID: "free-limit", Sinks: nil, History: nil, Input: loom.UserMessage{Parts: nil, Source: "", Purpose: ""}, TurnIndex: 0, Metadata: nil, OnSinkErr: nil, StrictSink: false, CaptureContent: false, AgentName: "", SpanAttributes: nil})
	if err == nil || !strings.Contains(err.Error(), `free tool "archive_read" cannot have a tool limit`) {
		t.Fatalf("config conflict accepted: %v", err)
	}
}

func TestPhaseEndingToolLimitIsRejected(t *testing.T) {
	t.Parallel()
	tool := loom.NewArgsTool(loom.MustArgsContract("finish"), "finish", time.Minute, func(context.Context, loom.Args) (string, error) { return "ok", nil }, loom.WithEndsToolPhase())
	cfg := react.Config{Messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("research")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}}, Model: &scriptedModel{name: "", capabilities: loom.ModelCapabilities{StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}, responses: nil, errs: nil, requests: nil}, Tools: loom.NewToolRegistry(tool), Reasoning: loom.Reasoning{Mode: loom.ReasoningModeDisabled, Effort: ""}, ToolCallLimits: map[string]uint64{"finish": 1}, SensitiveFallback: nil, MaxSteps: 0, MaxToolRounds: 0, MaxToolCalls: 0, MaxConsecutiveRefusals: 0, MaxConsecutiveRepeatedCalls: 0, SoftLandingPrompt: "", ToolPhaseEndedPrompt: "", SoftLandingReserve: 0, DeadlineSoftLandingPrompt: "", Purpose: "", CallModel: nil, PrepareModelCallContext: nil, ReserveTools: nil, ExecuteTools: nil, MaxTokens: nil, StepPolicies: nil, AfterToolsPolicies: nil, FinishPolicies: nil, TransformToolResults: nil, StableToolPrefix: false, PrefixToolCallPrompt: "", MaxPrefixToolCallRetries: 0, EmptyAnswerPrompt: ""}
	_, err := loom.Run(t.Context(), func(ctx context.Context, w loom.TurnWriter, _ []loom.Turn, _ loom.UserMessage) error {
		_, e := react.Run(ctx, w, cfg)
		return e
	}, loom.RunOptions{ConversationID: "phase-end-limit", Sinks: nil, History: nil, Input: loom.UserMessage{Parts: nil, Source: "", Purpose: ""}, TurnIndex: 0, Metadata: nil, OnSinkErr: nil, StrictSink: false, CaptureContent: false, AgentName: "", SpanAttributes: nil})
	if err == nil || !strings.Contains(err.Error(), `phase-ending tool "finish" cannot have a tool limit`) {
		t.Fatalf("config conflict accepted: %v", err)
	}
}
