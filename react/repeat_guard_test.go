package react_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/loomagent/loom"
	"github.com/loomagent/loom/react"
)

func TestRepeatCallGuardSoftLandsStreamingRun(t *testing.T) {
	t.Parallel()

	calls := 0
	argA := loom.String("a").Required().Desc("first")
	argB := loom.String("b").Required().Desc("second")
	lookup := loom.NewArgsTool(loom.MustArgsContract("lookup", argA, argB), "Look up a fact.", time.Minute,
		func(context.Context, loom.Args) (string, error) {
			calls++
			return `{"status":"empty"}`, nil
		})

	// Same tool, semantically identical JSON arguments (different key order) and identical output.
	step1 := &loom.ChatResponse{ToolCalls: []loom.ToolCall{{ID: "c1", Name: "lookup", Arguments: `{"a":"1","b":"2"}`}}, FinishReason: loom.FinishReasonToolCalls, Content: "", ReasoningContent: "", ReasoningDetails: nil, Usage: loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, Model: ""}
	step2 := &loom.ChatResponse{ToolCalls: []loom.ToolCall{{ID: "c2", Name: "lookup", Arguments: `{"b":"2", "a":"1"}`}}, FinishReason: loom.FinishReasonToolCalls, Content: "", ReasoningContent: "", ReasoningDetails: nil, Usage: loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, Model: ""}
	step3 := &loom.ChatResponse{ToolCalls: []loom.ToolCall{{ID: "c3", Name: "lookup", Arguments: `{"a":"1","b":"2"}`}}, FinishReason: loom.FinishReasonToolCalls, Content: "", ReasoningContent: "", ReasoningDetails: nil, Usage: loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, Model: ""}
	final := &loom.ChatResponse{Content: "soft landed answer", FinishReason: loom.FinishReasonStop, ReasoningContent: "", ReasoningDetails: nil, ToolCalls: nil, Usage: loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, Model: ""}

	model := &scriptedModel{responses: []*loom.ChatResponse{step1, step2, step3, final}, name: "test/repeat", capabilities: loom.ModelCapabilities{StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}, errs: nil, requests: nil}
	cfg := react.Config{
		Messages:                    []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("find")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}},
		Model:                       model,
		Tools:                       loom.NewToolRegistry(lookup),
		SensitiveFallback:           nil,
		Reasoning:                   loom.Reasoning{Mode: loom.ReasoningModeDisabled, Effort: ""},
		MaxSteps:                    0,
		MaxToolRounds:               0,
		MaxToolCalls:                0,
		ToolCallLimits:              nil,
		MaxConsecutiveRefusals:      0,
		MaxConsecutiveRepeatedCalls: 3,
		SoftLandingPrompt:           "",
		ToolPhaseEndedPrompt:        "",
		SoftLandingReserve:          0,
		DeadlineSoftLandingPrompt:   "",
		Purpose:                     "repeat-test",
		CallModel:                   nil,
		PrepareModelCallContext:     nil,
		ReserveTools:                nil,
		ExecuteTools:                nil,
		MaxTokens:                   nil,
		StepPolicies:                nil,
		AfterToolsPolicies:          nil,
		FinishPolicies:              nil,
		TransformToolResults:        nil,
		StableToolPrefix:            false,
		PrefixToolCallPrompt:        "",
		MaxPrefixToolCallRetries:    0,
		EmptyAnswerPrompt:           "",
	}

	var res *react.Result
	turn, err := loom.Run(t.Context(), func(ctx context.Context, w loom.TurnWriter, _ []loom.Turn, _ loom.UserMessage) error {
		var runErr error
		res, runErr = react.RunToFinalAnswer(ctx, w, cfg)
		return runErr
	}, loom.RunOptions{ConversationID: "repeat-soft-land", Sinks: nil, StrictSink: false, History: nil, Input: loom.UserMessage{Parts: nil, Source: "", Purpose: ""}, TurnIndex: 0, Metadata: nil, OnSinkErr: nil, CaptureContent: false, AgentName: "", SpanAttributes: nil})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if turn.Status != loom.TurnStatusCompleted {
		t.Fatalf("turn status = %s, want completed", turn.Status)
	}
	if calls != 3 {
		t.Fatalf("calls = %d, want 3", calls)
	}
	if res == nil || res.FinalizationReason != "repeated_tool_calls" || !res.SoftLanded || !res.FinalAnswerCommitted || res.FinalContent != "soft landed answer" {
		t.Fatalf("res = %+v", res)
	}
}

func TestRepeatCallGuardSoftLandsBufferedRunAndResetsOnDifferentOutput(t *testing.T) {
	t.Parallel()

	t.Run("soft_lands_buffered_run", func(t *testing.T) {
		t.Parallel()
		argQ := loom.String("q").Required().Desc("query")
		lookup := loom.NewArgsTool(loom.MustArgsContract("lookup", argQ), "Look up a fact.", time.Minute,
			func(context.Context, loom.Args) (string, error) { return `{"same":true}`, nil })
		call := &loom.ChatResponse{ToolCalls: []loom.ToolCall{{ID: "c1", Name: "lookup", Arguments: `{"q":"x"}`}}, FinishReason: loom.FinishReasonToolCalls, Content: "", ReasoningContent: "", ReasoningDetails: nil, Usage: loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, Model: ""}
		final := &loom.ChatResponse{Content: "buffered soft landed", FinishReason: loom.FinishReasonStop, ReasoningContent: "", ReasoningDetails: nil, ToolCalls: nil, Usage: loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, Model: ""}
		model := &scriptedModel{responses: []*loom.ChatResponse{call, call, call, final}, name: "test/repeat-buffered", capabilities: loom.ModelCapabilities{StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}, errs: nil, requests: nil}
		cfg := react.Config{
			Messages:                    []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("find")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}},
			Model:                       model,
			Tools:                       loom.NewToolRegistry(lookup),
			SensitiveFallback:           nil,
			Reasoning:                   loom.Reasoning{Mode: loom.ReasoningModeDisabled, Effort: ""},
			MaxSteps:                    0,
			MaxToolRounds:               0,
			MaxToolCalls:                0,
			ToolCallLimits:              nil,
			MaxConsecutiveRefusals:      0,
			MaxConsecutiveRepeatedCalls: 3,
			SoftLandingPrompt:           "",
			ToolPhaseEndedPrompt:        "",
			SoftLandingReserve:          0,
			DeadlineSoftLandingPrompt:   "",
			Purpose:                     "repeat-buffered",
			CallModel:                   nil,
			PrepareModelCallContext:     nil,
			ReserveTools:                nil,
			ExecuteTools:                nil,
			MaxTokens:                   nil,
			StepPolicies:                nil,
			AfterToolsPolicies:          nil,
			FinishPolicies:              nil,
			TransformToolResults:        nil,
			StableToolPrefix:            false,
			PrefixToolCallPrompt:        "",
			MaxPrefixToolCallRetries:    0,
			EmptyAnswerPrompt:           "",
		}
		res, err := runTerminalCase(t, cfg, "repeat-buffered")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if res == nil || res.FinalizationReason != "repeated_tool_calls" || !res.SoftLanded || !res.ToolPhaseEnded || res.FinalContent != "buffered soft landed" {
			t.Fatalf("res = %+v", res)
		}
	})

	t.Run("different_output_resets_streak", func(t *testing.T) {
		t.Parallel()
		n := 0
		argQ := loom.String("q").Required().Desc("query")
		lookup := loom.NewArgsTool(loom.MustArgsContract("lookup", argQ), "Poll progress.", time.Minute,
			func(context.Context, loom.Args) (string, error) {
				n++
				return fmt.Sprintf(`{"page":%d}`, n), nil
			})
		call := &loom.ChatResponse{ToolCalls: []loom.ToolCall{{ID: "c1", Name: "lookup", Arguments: `{"q":"x"}`}}, FinishReason: loom.FinishReasonToolCalls, Content: "", ReasoningContent: "", ReasoningDetails: nil, Usage: loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, Model: ""}
		done := &loom.ChatResponse{Content: "done", FinishReason: loom.FinishReasonStop, ReasoningContent: "", ReasoningDetails: nil, ToolCalls: nil, Usage: loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, Model: ""}
		model := &scriptedModel{responses: []*loom.ChatResponse{call, call, call, call, done}, name: "test/repeat-reset", capabilities: loom.ModelCapabilities{StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}, errs: nil, requests: nil}
		cfg := react.Config{
			Messages:                    []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("poll")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}},
			Model:                       model,
			Tools:                       loom.NewToolRegistry(lookup),
			SensitiveFallback:           nil,
			Reasoning:                   loom.Reasoning{Mode: loom.ReasoningModeDisabled, Effort: ""},
			MaxSteps:                    0,
			MaxToolRounds:               0,
			MaxToolCalls:                0,
			ToolCallLimits:              nil,
			MaxConsecutiveRefusals:      0,
			MaxConsecutiveRepeatedCalls: 3,
			SoftLandingPrompt:           "",
			ToolPhaseEndedPrompt:        "",
			SoftLandingReserve:          0,
			DeadlineSoftLandingPrompt:   "",
			Purpose:                     "repeat-reset",
			CallModel:                   nil,
			PrepareModelCallContext:     nil,
			ReserveTools:                nil,
			ExecuteTools:                nil,
			MaxTokens:                   nil,
			StepPolicies:                nil,
			AfterToolsPolicies:          nil,
			FinishPolicies:              nil,
			TransformToolResults:        nil,
			StableToolPrefix:            false,
			PrefixToolCallPrompt:        "",
			MaxPrefixToolCallRetries:    0,
			EmptyAnswerPrompt:           "",
		}
		res, err := runTerminalCase(t, cfg, "repeat-reset")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if res == nil || res.FinalContent != "done" || n != 4 {
			t.Fatalf("res=%+v n=%d", res, n)
		}
	})

	t.Run("set_effective_request_messages_applies_to_no_tool_finish", func(t *testing.T) {
		t.Parallel()
		compacted := []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("compacted history")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}}
		model := &scriptedModel{
			responses:    []*loom.ChatResponse{{Content: "draft answer", FinishReason: loom.FinishReasonStop, ReasoningContent: "", ReasoningDetails: nil, ToolCalls: nil, Usage: loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, Model: ""}},
			name:         "test/rebase",
			capabilities: loom.ModelCapabilities{StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false},
			errs:         nil,
			requests:     nil,
		}
		cfg := react.Config{
			Messages:                    []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("huge original history")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}},
			Model:                       model,
			Tools:                       loom.NewToolRegistry(),
			SensitiveFallback:           nil,
			Reasoning:                   loom.Reasoning{Mode: loom.ReasoningModeDisabled, Effort: ""},
			MaxSteps:                    0,
			MaxToolRounds:               0,
			MaxToolCalls:                0,
			ToolCallLimits:              nil,
			MaxConsecutiveRefusals:      0,
			MaxConsecutiveRepeatedCalls: -1,
			SoftLandingPrompt:           "",
			ToolPhaseEndedPrompt:        "",
			SoftLandingReserve:          0,
			DeadlineSoftLandingPrompt:   "",
			Purpose:                     "rebase-finish",
			CallModel: func(ctx context.Context, w loom.Writer, _ react.State, purpose string, m loom.ChatModel, req loom.ChatRequest) (*loom.ChatResponse, error) {
				react.SetEffectiveRequestMessages(ctx, compacted)
				req.Messages = compacted
				return loom.StreamLLMToStep(ctx, w, purpose, m, req)
			},
			PrepareModelCallContext:  nil,
			ReserveTools:             nil,
			ExecuteTools:             nil,
			MaxTokens:                nil,
			StepPolicies:             nil,
			AfterToolsPolicies:       nil,
			FinishPolicies:           nil,
			TransformToolResults:     nil,
			StableToolPrefix:         false,
			PrefixToolCallPrompt:     "",
			MaxPrefixToolCallRetries: 0,
			EmptyAnswerPrompt:        "",
		}
		res, err := runTerminalCase(t, cfg, "rebase-no-tool-finish")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if res == nil || len(res.Messages) < 1 || loom.TextOf(res.Messages[0].Parts) != "compacted history" {
			t.Fatalf("Result.Messages did not rebase onto compacted history: %+v", res)
		}
	})
}
