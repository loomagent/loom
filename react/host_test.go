package react_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/loomagent/loom"
	"github.com/loomagent/loom/react"
)

func TestUserHostSchedulerCannotExecuteHiddenOrOverBudgetTools(t *testing.T) {
	t.Parallel()

	// Given a visible lookup, a hidden tool and only one research reservation.
	used := 0
	tool := loom.NewArgsTool(loom.MustArgsContract("lookup"), "lookup", time.Minute, func(context.Context, loom.Args) (string, error) { used++; return "evidence", nil }, loom.WithBillable())
	hidden := loom.NewArgsTool(loom.MustArgsContract("hidden"), "hidden", time.Minute, func(context.Context, loom.Args) (string, error) { t.Error("hidden tool ran"); return "", nil })
	m := &scriptedModel{responses: []*loom.ChatResponse{
		{ToolCalls: []loom.ToolCall{{ID: "a", Name: "lookup", Arguments: ""}, {ID: "b", Name: "lookup", Arguments: ""}, {ID: "c", Name: "hidden", Arguments: ""}}, FinishReason: loom.FinishReasonToolCalls, Content: "", ReasoningContent: "", ReasoningDetails: nil, Usage: loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, Model: ""},
		{Content: "answer", FinishReason: loom.FinishReasonStop, ReasoningContent: "", ReasoningDetails: nil, ToolCalls: nil, Usage: loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, Model: ""},
	}, name: "", capabilities: loom.ModelCapabilities{StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}, errs: nil, requests: nil}
	var result *react.Result
	_, err := loom.Run(t.Context(), func(ctx context.Context, w loom.TurnWriter, _ []loom.Turn, _ loom.UserMessage) error {
		var err error
		// When a host scheduler executes through the public runtime.
		result, err = react.Run(ctx, w, react.Config{Messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("test task")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}}, Model: m, Tools: loom.NewToolRegistry(tool, hidden), Reasoning: loom.Reasoning{Mode: loom.ReasoningModeDisabled, Effort: ""}, MaxToolCalls: 1,
			StepPolicies: []react.StepPolicy{react.StepPolicyFunc(func(_ context.Context, s react.State, p *react.StepPlan) error {
				p.Tools = []loom.ToolInfo{s.ToolInfos[0]}
				return nil
			})},
			ExecuteTools: func(ctx context.Context, w loom.Writer, _ react.State, r *loom.ToolRegistry, calls []loom.ToolCall) ([]loom.ToolExecResult, error) {
				return loom.ExecuteToolCalls(ctx, w, r, calls)
			},
			SensitiveFallback:      nil,
			MaxSteps:               0,
			MaxToolRounds:          0,
			ToolCallLimits:         nil,
			MaxConsecutiveRefusals: 0, MaxConsecutiveRepeatedCalls: 0,
			SoftLandingPrompt:         "",
			ToolPhaseEndedPrompt:      "",
			SoftLandingReserve:        0,
			DeadlineSoftLandingPrompt: "",
			Purpose:                   "",
			CallModel:                 nil,
			PrepareModelCallContext:   nil,
			ReserveTools:              nil,
			MaxTokens:                 nil,
			AfterToolsPolicies:        nil,
			FinishPolicies:            nil,
			TransformToolResults:      nil, StableToolPrefix: false, PrefixToolCallPrompt: "", MaxPrefixToolCallRetries: 0, EmptyAnswerPrompt: "",
		})
		if err != nil {
			return err
		}
		return w.FinalAnswer(ctx, result.FinalContent)
	}, loom.RunOptions{ConversationID: "host-budget", Sinks: nil, History: nil, Input: loom.UserMessage{Parts: nil, Source: "", Purpose: ""}, TurnIndex: 0, Metadata: nil, OnSinkErr: nil, StrictSink: false, CaptureContent: false, AgentName: "", SpanAttributes: nil})
	// Then one side effect happens and every requested call has a paired result.
	if err != nil || used != 1 || result == nil {
		t.Fatalf("used=%d result=%+v err=%v", used, result, err)
	}
	ids := map[string]bool{}
	for _, msg := range result.Messages {
		if msg.Role == loom.RoleTool {
			ids[msg.ToolCallID] = true
		}
	}
	if len(ids) != 3 {
		t.Fatalf("missing results: %v", ids)
	}
}

func TestUserMalformedHostResultsFailWithoutDeliveringAnAnswer(t *testing.T) {
	t.Parallel()

	for _, kind := range []string{"missing", "identity"} {
		t.Run("user_"+kind, func(t *testing.T) {
			t.Parallel()

			// Given an adapter returning incomplete or mismatched tool results.
			tool := loom.NewArgsTool(loom.MustArgsContract("lookup"), "lookup", time.Minute, func(context.Context, loom.Args) (string, error) { return "ok", nil })
			m := &scriptedModel{responses: []*loom.ChatResponse{{ToolCalls: []loom.ToolCall{{ID: "a", Name: "lookup", Arguments: ""}}, FinishReason: loom.FinishReasonToolCalls, Content: "", ReasoningContent: "", ReasoningDetails: nil, Usage: loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, Model: ""}}, name: "", capabilities: loom.ModelCapabilities{StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}, errs: nil, requests: nil}
			turn, err := loom.Run(t.Context(), func(ctx context.Context, w loom.TurnWriter, _ []loom.Turn, _ loom.UserMessage) error {
				_, err := react.Run(ctx, w, react.Config{Messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("test task")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}}, Model: m, Tools: loom.NewToolRegistry(tool), Reasoning: loom.Reasoning{Mode: loom.ReasoningModeDisabled, Effort: ""}, ExecuteTools: func(context.Context, loom.Writer, react.State, *loom.ToolRegistry, []loom.ToolCall) ([]loom.ToolExecResult, error) {
					if kind == "missing" {
						return nil, nil
					}
					return []loom.ToolExecResult{{Call: loom.ToolCall{ID: "wrong", Name: "lookup", Arguments: ""}, Output: "", Err: nil}}, nil
				}, SensitiveFallback: nil, MaxSteps: 0, MaxToolRounds: 0, MaxToolCalls: 0, ToolCallLimits: nil, MaxConsecutiveRefusals: 0, MaxConsecutiveRepeatedCalls: 0, SoftLandingPrompt: "", ToolPhaseEndedPrompt: "", SoftLandingReserve: 0, DeadlineSoftLandingPrompt: "", Purpose: "", CallModel: nil, PrepareModelCallContext: nil, ReserveTools: nil, MaxTokens: nil, StepPolicies: nil, AfterToolsPolicies: nil, FinishPolicies: nil, TransformToolResults: nil, StableToolPrefix: false, PrefixToolCallPrompt: "", MaxPrefixToolCallRetries: 0, EmptyAnswerPrompt: ""})
				return err
			}, loom.RunOptions{ConversationID: "bad-host", Sinks: nil, History: nil, Input: loom.UserMessage{Parts: nil, Source: "", Purpose: ""}, TurnIndex: 0, Metadata: nil, OnSinkErr: nil, StrictSink: false, CaptureContent: false, AgentName: "", SpanAttributes: nil})
			// Then failure is typed and no answer is committed.
			if !errors.Is(err, react.ErrInvalidToolExecution) || turn.Status != loom.TurnStatusFailed {
				t.Fatalf("turn=%+v err=%v", turn, err)
			}
		})
	}
}

func TestUserHostCallFailuresNeverCommitSuccess(t *testing.T) {
	t.Parallel()

	for _, kind := range []string{"nil_response", "model_error", "executor_error", "invalid_visible_tool", "ambiguous_fallback"} {
		t.Run("user_"+kind, func(t *testing.T) {
			t.Parallel()

			// Given an invalid host configuration or a failed dependency.
			dependencyErr := errors.New("dependency unavailable")
			tool := loom.NewArgsTool(loom.MustArgsContract("lookup"), "lookup", time.Minute, func(context.Context, loom.Args) (string, error) { return "ok", nil })
			m := &scriptedModel{responses: []*loom.ChatResponse{{ToolCalls: []loom.ToolCall{{ID: "a", Name: "lookup", Arguments: ""}}, FinishReason: loom.FinishReasonToolCalls, Content: "", ReasoningContent: "", ReasoningDetails: nil, Usage: loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, Model: ""}}, name: "", capabilities: loom.ModelCapabilities{StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}, errs: nil, requests: nil}
			cfg := react.Config{Messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("test task")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}}, Model: m, Tools: loom.NewToolRegistry(tool), Reasoning: loom.Reasoning{Mode: loom.ReasoningModeDisabled, Effort: ""}, SensitiveFallback: nil, MaxSteps: 0, MaxToolRounds: 0, MaxToolCalls: 0, ToolCallLimits: nil, MaxConsecutiveRefusals: 0, MaxConsecutiveRepeatedCalls: 0, SoftLandingPrompt: "", ToolPhaseEndedPrompt: "", SoftLandingReserve: 0, DeadlineSoftLandingPrompt: "", Purpose: "", CallModel: nil, PrepareModelCallContext: nil, ReserveTools: nil, ExecuteTools: nil, MaxTokens: nil, StepPolicies: nil, AfterToolsPolicies: nil, FinishPolicies: nil, TransformToolResults: nil, StableToolPrefix: false, PrefixToolCallPrompt: "", MaxPrefixToolCallRetries: 0, EmptyAnswerPrompt: ""}
			switch kind {
			case "nil_response":
				cfg.CallModel = func(context.Context, loom.Writer, react.State, string, loom.ChatModel, loom.ChatRequest) (*loom.ChatResponse, error) {
					return nil, nil //nolint:nilnil // the case under test: a host model call that returns no response and no error
				}
			case "model_error":
				cfg.CallModel = func(context.Context, loom.Writer, react.State, string, loom.ChatModel, loom.ChatRequest) (*loom.ChatResponse, error) {
					return nil, dependencyErr
				}
			case "executor_error":
				cfg.ExecuteTools = func(context.Context, loom.Writer, react.State, *loom.ToolRegistry, []loom.ToolCall) ([]loom.ToolExecResult, error) {
					return nil, dependencyErr
				}
			case "invalid_visible_tool":
				cfg.StepPolicies = []react.StepPolicy{react.StepPolicyFunc(func(_ context.Context, _ react.State, p *react.StepPlan) error {
					p.Tools = []loom.ToolInfo{{Name: "missing", Description: "", Parameters: nil, Billable: false, EndsToolPhase: false}}
					return nil
				})}
			case "ambiguous_fallback":
				cfg.SensitiveFallback = &react.SensitiveFallbackConfig{Model: m, PrimaryModelID: "", FallbackModelID: ""}
				cfg.CallModel = func(context.Context, loom.Writer, react.State, string, loom.ChatModel, loom.ChatRequest) (*loom.ChatResponse, error) {
					return nil, errors.New("the host model call ran alongside a sensitive fallback")
				}
			}
			// When run through the public entry point, then the turn fails explicitly.
			turn, err := loom.Run(t.Context(), func(ctx context.Context, w loom.TurnWriter, _ []loom.Turn, _ loom.UserMessage) error {
				_, err := react.Run(ctx, w, cfg)
				return err
			}, loom.RunOptions{ConversationID: "failed-host", Sinks: nil, History: nil, Input: loom.UserMessage{Parts: nil, Source: "", Purpose: ""}, TurnIndex: 0, Metadata: nil, OnSinkErr: nil, StrictSink: false, CaptureContent: false, AgentName: "", SpanAttributes: nil})
			if err == nil || turn.Status != loom.TurnStatusFailed {
				t.Fatalf("turn=%+v err=%v", turn, err)
			}
			if (kind == "model_error" || kind == "executor_error") && !errors.Is(err, dependencyErr) {
				t.Fatalf("lost cause: %v", err)
			}
		})
	}
}
