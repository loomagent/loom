package react_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/loomagent/loom"
	"github.com/loomagent/loom/react"
)

// lookupTool is a billable research tool the loop can call, standing in for a
// paid third-party one.
func lookupTool() *loom.Tool {
	return loom.NewArgsTool(loom.MustArgsContract("lookup"), "lookup", time.Minute, func(context.Context, loom.Args) (string, error) {
		return "ok", nil
	}, loom.WithBillable())
}

// runInTurn executes react.Run inside a real Turn, which is what a caller does and what
// gives the loop a Writer to write through.
func runInTurn(t *testing.T, cfg react.Config) (*react.Result, error) {
	t.Helper()
	var result *react.Result
	_, err := loom.Run(t.Context(), func(ctx context.Context, w loom.TurnWriter, _ []loom.Turn, _ loom.UserMessage) error {
		var runErr error
		result, runErr = react.Run(ctx, w, cfg)
		if runErr != nil {
			return runErr
		}
		return w.FinalAnswer(ctx, result.FinalContent)
	}, loom.RunOptions{ConversationID: "react-policy", Input: loom.TextUserMessage("go"), Sinks: nil, History: nil, TurnIndex: 0, Metadata: nil, OnSinkErr: nil, StrictSink: false, CaptureContent: false, AgentName: "", SpanAttributes: nil})
	return result, err
}

func TestRunRequiresItsInputs(t *testing.T) {
	t.Parallel()

	model := &scriptedModel{responses: []*loom.ChatResponse{{Content: "ok", FinishReason: loom.FinishReasonStop, ReasoningContent: "", ReasoningDetails: nil, ToolCalls: nil, Usage: loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, Model: ""}}, name: "", capabilities: loom.ModelCapabilities{StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}, errs: nil, requests: nil}
	if _, err := react.Run(t.Context(), nil, react.Config{Messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("test task")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}}, Model: model, Tools: loom.NewToolRegistry(), SensitiveFallback: nil, Reasoning: loom.Reasoning{Mode: "", Effort: ""}, MaxSteps: 0, MaxToolRounds: 0, MaxToolCalls: 0, ToolCallLimits: nil, MaxConsecutiveRefusals: 0, MaxConsecutiveRepeatedCalls: 0, SoftLandingPrompt: "", ToolPhaseEndedPrompt: "", SoftLandingReserve: 0, DeadlineSoftLandingPrompt: "", Purpose: "", CallModel: nil, PrepareModelCallContext: nil, ReserveTools: nil, ExecuteTools: nil, MaxTokens: nil, StepPolicies: nil, AfterToolsPolicies: nil, FinishPolicies: nil, TransformToolResults: nil, StableToolPrefix: false, PrefixToolCallPrompt: "", MaxPrefixToolCallRetries: 0, EmptyAnswerPrompt: ""}); err == nil ||
		!strings.Contains(err.Error(), "Writer is required") {
		t.Fatalf("nil writer error = %v", err)
	}
	if _, err := react.Run(t.Context(), nil, react.Config{Tools: loom.NewToolRegistry(), Model: nil, Messages: nil, SensitiveFallback: nil, Reasoning: loom.Reasoning{Mode: "", Effort: ""}, MaxSteps: 0, MaxToolRounds: 0, MaxToolCalls: 0, ToolCallLimits: nil, MaxConsecutiveRefusals: 0, MaxConsecutiveRepeatedCalls: 0, SoftLandingPrompt: "", ToolPhaseEndedPrompt: "", SoftLandingReserve: 0, DeadlineSoftLandingPrompt: "", Purpose: "", CallModel: nil, PrepareModelCallContext: nil, ReserveTools: nil, ExecuteTools: nil, MaxTokens: nil, StepPolicies: nil, AfterToolsPolicies: nil, FinishPolicies: nil, TransformToolResults: nil, StableToolPrefix: false, PrefixToolCallPrompt: "", MaxPrefixToolCallRetries: 0, EmptyAnswerPrompt: ""}); err == nil ||
		!strings.Contains(err.Error(), "Model is required") {
		t.Fatalf("nil model error = %v", err)
	}
	if _, err := react.Run(t.Context(), nil, react.Config{Messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("test task")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}}, Model: model, Tools: nil, SensitiveFallback: nil, Reasoning: loom.Reasoning{Mode: "", Effort: ""}, MaxSteps: 0, MaxToolRounds: 0, MaxToolCalls: 0, ToolCallLimits: nil, MaxConsecutiveRefusals: 0, MaxConsecutiveRepeatedCalls: 0, SoftLandingPrompt: "", ToolPhaseEndedPrompt: "", SoftLandingReserve: 0, DeadlineSoftLandingPrompt: "", Purpose: "", CallModel: nil, PrepareModelCallContext: nil, ReserveTools: nil, ExecuteTools: nil, MaxTokens: nil, StepPolicies: nil, AfterToolsPolicies: nil, FinishPolicies: nil, TransformToolResults: nil, StableToolPrefix: false, PrefixToolCallPrompt: "", MaxPrefixToolCallRetries: 0, EmptyAnswerPrompt: ""}); err == nil ||
		!strings.Contains(err.Error(), "Tools is required") {
		t.Fatalf("nil tools error = %v", err)
	}
}

// A step policy sees the turn so far and can rewrite what is about to be sent.
func TestStepPolicyRewritesTheStep(t *testing.T) {
	t.Parallel()

	model := &scriptedModel{responses: []*loom.ChatResponse{{Content: "answer", FinishReason: loom.FinishReasonStop, ReasoningContent: "", ReasoningDetails: nil, ToolCalls: nil, Usage: loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, Model: ""}}, name: "", capabilities: loom.ModelCapabilities{StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}, errs: nil, requests: nil}
	seen := 0
	result, err := runInTurn(t, react.Config{Messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("test task")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}},
		Model: model,
		Tools: loom.NewToolRegistry(),
		StepPolicies: []react.StepPolicy{react.StepPolicyFunc(func(_ context.Context, state react.State, plan *react.StepPlan) error {
			seen++
			if state.Step != 0 || state.ToolCallsUsed != 0 || len(state.Messages) != len(plan.Messages) {
				t.Errorf("state = %+v", state)
			}
			plan.Messages = append(plan.Messages, loom.Message{Role: loom.RoleSystem, Parts: []loom.ContentPart{loom.TextPart("policy instruction")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""})
			plan.Tools = nil
			plan.ToolChoice = &loom.ToolChoice{Mode: loom.ToolChoiceNone, Name: ""}
			return nil
		})},
		SensitiveFallback:      nil,
		Reasoning:              loom.Reasoning{Mode: "", Effort: ""},
		MaxSteps:               0,
		MaxToolRounds:          0,
		MaxToolCalls:           0,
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
		ExecuteTools:              nil,
		MaxTokens:                 nil,
		AfterToolsPolicies:        nil,
		FinishPolicies:            nil,
		TransformToolResults:      nil, StableToolPrefix: false, PrefixToolCallPrompt: "", MaxPrefixToolCallRetries: 0, EmptyAnswerPrompt: "",
	})
	if err != nil {
		t.Fatal(err)
	}
	if seen != 1 || result.FinalContent != "answer" {
		t.Fatalf("seen=%d result=%+v", seen, result)
	}
	request := model.requests[0]
	if len(request.Messages) != 2 || loom.TextOf(request.Messages[1].Parts) != "policy instruction" {
		t.Fatalf("policy messages not sent: %+v", request.Messages)
	}
	if len(request.Tools) != 0 || request.ToolChoice == nil || request.ToolChoice.Mode != loom.ToolChoiceNone {
		t.Fatalf("policy tools not sent: %v %+v", request.Tools, request.ToolChoice)
	}
}

func TestStepPolicyErrorStopsTheLoop(t *testing.T) {
	t.Parallel()

	_, err := runInTurn(t, react.Config{Messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("test task")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}},
		Model: &scriptedModel{responses: []*loom.ChatResponse{{Content: "x", FinishReason: loom.FinishReasonStop, ReasoningContent: "", ReasoningDetails: nil, ToolCalls: nil, Usage: loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, Model: ""}}, name: "", capabilities: loom.ModelCapabilities{StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}, errs: nil, requests: nil},
		Tools: loom.NewToolRegistry(),
		StepPolicies: []react.StepPolicy{react.StepPolicyFunc(func(context.Context, react.State, *react.StepPlan) error {
			return errors.New("policy said no")
		})},
		SensitiveFallback:      nil,
		Reasoning:              loom.Reasoning{Mode: "", Effort: ""},
		MaxSteps:               0,
		MaxToolRounds:          0,
		MaxToolCalls:           0,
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
		ExecuteTools:              nil,
		MaxTokens:                 nil,
		AfterToolsPolicies:        nil,
		FinishPolicies:            nil,
		TransformToolResults:      nil, StableToolPrefix: false, PrefixToolCallPrompt: "", MaxPrefixToolCallRetries: 0, EmptyAnswerPrompt: "",
	})
	if err == nil || !strings.Contains(err.Error(), "step 1 policy: policy said no") {
		t.Fatalf("error = %v", err)
	}
}

// A finish policy may reject a finish once and continue with an instruction, and a failure
// in the policy itself stops the loop.
func TestFinishPolicyErrorStopsTheLoop(t *testing.T) {
	t.Parallel()

	_, err := runInTurn(t, react.Config{Messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("test task")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}},
		Model: &scriptedModel{responses: []*loom.ChatResponse{{Content: "x", FinishReason: loom.FinishReasonStop, ReasoningContent: "", ReasoningDetails: nil, ToolCalls: nil, Usage: loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, Model: ""}}, name: "", capabilities: loom.ModelCapabilities{StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}, errs: nil, requests: nil},
		Tools: loom.NewToolRegistry(),
		FinishPolicies: []react.FinishPolicy{react.FinishPolicyFunc(func(context.Context, react.State, *loom.ChatResponse) (react.FinishDecision, error) {
			return react.FinishDecision{}, errors.New("reviewer unavailable")
		})},
		SensitiveFallback:      nil,
		Reasoning:              loom.Reasoning{Mode: "", Effort: ""},
		MaxSteps:               0,
		MaxToolRounds:          0,
		MaxToolCalls:           0,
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
		ExecuteTools:              nil,
		MaxTokens:                 nil,
		StepPolicies:              nil,
		AfterToolsPolicies:        nil,
		TransformToolResults:      nil, StableToolPrefix: false, PrefixToolCallPrompt: "", MaxPrefixToolCallRetries: 0, EmptyAnswerPrompt: "",
	})
	if err == nil || !strings.Contains(err.Error(), "finish policy: reviewer unavailable") {
		t.Fatalf("error = %v", err)
	}
}

// An after-tools policy may replace what the next step sees and may stop the loop with an
// answer of its own.
func TestAfterToolsPolicyReplacesMessagesAndStops(t *testing.T) {
	t.Parallel()

	response := &loom.ChatResponse{
		FinishReason:     loom.FinishReasonToolCalls,
		ToolCalls:        []loom.ToolCall{{ID: "c1", Name: "lookup", Arguments: `{}`}},
		Content:          "",
		ReasoningContent: "",
		ReasoningDetails: nil,
		Usage:            loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0},
		Model:            "",
	}
	model := &scriptedModel{responses: []*loom.ChatResponse{response}, name: "", capabilities: loom.ModelCapabilities{StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}, errs: nil, requests: nil}
	registry := loom.NewToolRegistry(lookupTool())
	result, err := runInTurn(t, react.Config{Messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("test task")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}},
		Model: model,
		Tools: registry,
		AfterToolsPolicies: []react.AfterToolsPolicy{react.AfterToolsPolicyFunc(func(_ context.Context, _ loom.Writer, state react.State, results []loom.ToolExecResult) (react.AfterToolsDecision, error) {
			if len(results) != 1 || results[0].Call.ID != "c1" {
				t.Errorf("results = %+v", results)
			}
			return react.AfterToolsDecision{
				Messages:     append(state.Messages, loom.Message{Role: loom.RoleSystem, Parts: []loom.ContentPart{loom.TextPart("reviewed")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}),
				Stop:         true,
				FinalContent: "stopped by policy",
			}, nil
		})},
		SensitiveFallback:      nil,
		Reasoning:              loom.Reasoning{Mode: "", Effort: ""},
		MaxSteps:               0,
		MaxToolRounds:          0,
		MaxToolCalls:           0,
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
		ExecuteTools:              nil,
		MaxTokens:                 nil,
		StepPolicies:              nil,
		FinishPolicies:            nil,
		TransformToolResults:      nil, StableToolPrefix: false, PrefixToolCallPrompt: "", MaxPrefixToolCallRetries: 0, EmptyAnswerPrompt: "",
	})
	if err != nil {
		t.Fatal(err)
	}
	// A policy stop is not a soft landing: nothing was trimmed away to reach it.
	if result.SoftLanded {
		t.Fatalf("result = %+v", result)
	}
	if result.FinalContent != "stopped by policy" || result.Steps != 1 {
		t.Fatalf("result = %+v", result)
	}
	if len(result.Messages) == 0 || loom.TextOf(result.Messages[len(result.Messages)-1].Parts) != "reviewed" {
		t.Fatalf("policy messages not kept: %+v", result.Messages)
	}
}

func TestAfterToolsPolicyErrorStopsTheLoop(t *testing.T) {
	t.Parallel()

	response := &loom.ChatResponse{
		FinishReason:     loom.FinishReasonToolCalls,
		ToolCalls:        []loom.ToolCall{{ID: "c1", Name: "lookup", Arguments: `{}`}},
		Content:          "",
		ReasoningContent: "",
		ReasoningDetails: nil,
		Usage:            loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0},
		Model:            "",
	}
	_, err := runInTurn(t, react.Config{Messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("test task")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}},
		Model: &scriptedModel{responses: []*loom.ChatResponse{response}, name: "", capabilities: loom.ModelCapabilities{StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}, errs: nil, requests: nil},
		Tools: loom.NewToolRegistry(lookupTool()),
		AfterToolsPolicies: []react.AfterToolsPolicy{react.AfterToolsPolicyFunc(func(context.Context, loom.Writer, react.State, []loom.ToolExecResult) (react.AfterToolsDecision, error) {
			return react.AfterToolsDecision{}, errors.New("review failed")
		})},
		SensitiveFallback:      nil,
		Reasoning:              loom.Reasoning{Mode: "", Effort: ""},
		MaxSteps:               0,
		MaxToolRounds:          0,
		MaxToolCalls:           0,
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
		ExecuteTools:              nil,
		MaxTokens:                 nil,
		StepPolicies:              nil,
		FinishPolicies:            nil,
		TransformToolResults:      nil, StableToolPrefix: false, PrefixToolCallPrompt: "", MaxPrefixToolCallRetries: 0, EmptyAnswerPrompt: "",
	})
	if err == nil || !strings.Contains(err.Error(), "after-tools policy: review failed") {
		t.Fatalf("error = %v", err)
	}
}

// The finish reason is the model's own report of why it stopped, and each one means
// something different to the caller upstream.
func TestRunValidatesFinishReason(t *testing.T) {
	t.Parallel()

	run := func(t *testing.T, reason loom.FinishReason) error {
		t.Helper()
		model := &scriptedModel{responses: []*loom.ChatResponse{{Content: "the answer", FinishReason: reason, ReasoningContent: "", ReasoningDetails: nil, ToolCalls: nil, Usage: loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, Model: ""}}, name: "", capabilities: loom.ModelCapabilities{StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}, errs: nil, requests: nil}
		lookup := loom.NewArgsTool(loom.MustArgsContract("lookup"), "Look a term up.",
			time.Minute,
			func(context.Context, loom.Args) (string, error) { return `{}`, nil })
		cfg := react.Config{Messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("test task")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}}, Model: model, Tools: loom.NewToolRegistry(lookup), SensitiveFallback: nil, Reasoning: loom.Reasoning{Mode: "", Effort: ""}, MaxSteps: 0, MaxToolRounds: 0, MaxToolCalls: 0, ToolCallLimits: nil, MaxConsecutiveRefusals: 0, MaxConsecutiveRepeatedCalls: 0, SoftLandingPrompt: "", ToolPhaseEndedPrompt: "", SoftLandingReserve: 0, DeadlineSoftLandingPrompt: "", Purpose: "", CallModel: nil, PrepareModelCallContext: nil, ReserveTools: nil, ExecuteTools: nil, MaxTokens: nil, StepPolicies: nil, AfterToolsPolicies: nil, FinishPolicies: nil, TransformToolResults: nil, StableToolPrefix: false, PrefixToolCallPrompt: "", MaxPrefixToolCallRetries: 0, EmptyAnswerPrompt: ""}
		_, err := runTerminalCase(t, cfg, "finish-reason")
		return err
	}
	for _, reason := range []loom.FinishReason{"", loom.FinishReasonStop} {
		if err := run(t, reason); err != nil {
			t.Errorf("finish reason %q = %v, want success", reason, err)
		}
	}
	if err := run(t, loom.FinishReasonContentFilter); !errors.Is(err, loom.ErrContentFilter) {
		t.Errorf("content filter = %v", err)
	}
	if err := run(t, loom.FinishReasonLength); !errors.Is(err, loom.ErrOutputTruncated) {
		t.Errorf("length = %v", err)
	}
	if err := run(t, loom.FinishReasonError); err == nil || !strings.Contains(err.Error(), "error finish reason") {
		t.Errorf("error reason = %v", err)
	}
	// An unrecognised reason is reported as one rather than treated as a clean stop.
	if err := run(t, loom.FinishReason("other")); err == nil || !strings.Contains(err.Error(), "unknown finish reason") {
		t.Errorf("unknown reason = %v", err)
	}
}

// A total tool budget is a budget for the whole run, so the calls past it are refused
// rather than dropped, and the tools stop being offered.
func TestToolCallsBeyondTheTotalBudgetAreRefused(t *testing.T) {
	t.Parallel()

	model := &scriptedModel{responses: []*loom.ChatResponse{
		{
			FinishReason: loom.FinishReasonToolCalls,
			ToolCalls: []loom.ToolCall{
				{ID: "c1", Name: "lookup", Arguments: `{}`},
				{ID: "c2", Name: "lookup", Arguments: `{}`},
			},
			Content:          "",
			ReasoningContent: "",
			ReasoningDetails: nil,
			Usage:            loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0},
			Model:            "",
		},
		{Content: "done", FinishReason: loom.FinishReasonStop, ReasoningContent: "", ReasoningDetails: nil, ToolCalls: nil, Usage: loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, Model: ""},
	}, name: "", capabilities: loom.ModelCapabilities{StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}, errs: nil, requests: nil}
	result, err := runInTurn(t, react.Config{Messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("test task")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}},
		Model:                  model,
		Tools:                  loom.NewToolRegistry(lookupTool()),
		MaxToolCalls:           1,
		SensitiveFallback:      nil,
		Reasoning:              loom.Reasoning{Mode: "", Effort: ""},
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
		ExecuteTools:              nil,
		MaxTokens:                 nil,
		StepPolicies:              nil,
		AfterToolsPolicies:        nil,
		FinishPolicies:            nil,
		TransformToolResults:      nil, StableToolPrefix: false, PrefixToolCallPrompt: "", MaxPrefixToolCallRetries: 0, EmptyAnswerPrompt: "",
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.FinalContent != "done" {
		t.Fatalf("result = %+v", result)
	}
	// The second call was refused, so the first step's model turn saw the rejection as a
	// failed tool result rather than silence.
	second := model.requests[1]
	found := false
	for _, message := range second.Messages {
		if message.Role == loom.RoleTool && strings.Contains(loom.TextOf(message.Parts), "tool call limit 1 reached") {
			found = true
		}
	}
	if !found {
		t.Fatalf("the refusal was not reported to the model: %+v", second.Messages)
	}
	if len(second.Tools) != 0 {
		t.Fatalf("an exhausted budget still offered tools: %+v", second.Tools)
	}
}

// A writer that is down cannot be allowed to look like a refused tool call.
func TestRejectedToolCallReportsAWriterFailure(t *testing.T) {
	t.Parallel()

	// Two calls and a budget of one, so the second is refused and the refusal is written.
	response := &loom.ChatResponse{
		FinishReason: loom.FinishReasonToolCalls,
		ToolCalls: []loom.ToolCall{
			{ID: "c1", Name: "lookup", Arguments: `{}`},
			{ID: "c2", Name: "lookup", Arguments: `{}`},
		},
		Content:          "",
		ReasoningContent: "",
		ReasoningDetails: nil,
		Usage:            loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0},
		Model:            "",
	}
	for _, failing := range []failingWriter{{failToolCall: true, failToolResult: false}, {failToolResult: true, failToolCall: false}} {
		_, err := loom.Run(t.Context(), func(ctx context.Context, w loom.TurnWriter, _ []loom.Turn, _ loom.UserMessage) error {
			_, runErr := react.Run(ctx, failing.wrap(w), react.Config{Messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("test task")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}},
				Model:                  &scriptedModel{responses: []*loom.ChatResponse{response}, name: "", capabilities: loom.ModelCapabilities{StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}, errs: nil, requests: nil},
				Tools:                  loom.NewToolRegistry(lookupTool()),
				MaxToolCalls:           1,
				SensitiveFallback:      nil,
				Reasoning:              loom.Reasoning{Mode: "", Effort: ""},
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
				ExecuteTools:              nil,
				MaxTokens:                 nil,
				StepPolicies:              nil,
				AfterToolsPolicies:        nil,
				FinishPolicies:            nil,
				TransformToolResults:      nil, StableToolPrefix: false, PrefixToolCallPrompt: "", MaxPrefixToolCallRetries: 0, EmptyAnswerPrompt: "",
			})
			return runErr
		}, loom.RunOptions{ConversationID: "sink-down", Sinks: nil, History: nil, Input: loom.UserMessage{Parts: nil, Source: "", Purpose: ""}, TurnIndex: 0, Metadata: nil, OnSinkErr: nil, StrictSink: false, CaptureContent: false, AgentName: "", SpanAttributes: nil})
		if err == nil || !strings.Contains(err.Error(), "sink down") {
			t.Fatalf("writer failure = %v", err)
		}
	}
}

// failingWriter fails one write, which is how a Sink that is down behaves.
type failingWriter struct {
	failToolCall   bool
	failToolResult bool
}

func (f failingWriter) wrap(w loom.Writer) loom.Writer {
	return failingWrite{Writer: w, failToolCall: f.failToolCall, failToolResult: f.failToolResult}
}

type failingWrite struct {
	loom.Writer

	failToolCall   bool
	failToolResult bool
}

func (w failingWrite) WriteToolCall(ctx context.Context, label string, call loom.ToolCall) error {
	if w.failToolCall {
		return errors.New("sink down")
	}
	return w.Writer.WriteToolCall(ctx, label, call)
}

func (w failingWrite) WriteToolResult(ctx context.Context, label string, result loom.ToolResult) error {
	if w.failToolResult {
		return errors.New("sink down")
	}
	return w.Writer.WriteToolResult(ctx, label, result)
}
