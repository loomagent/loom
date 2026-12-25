package react_test

import (
	"context"
	"errors"
	"maps"
	"reflect"
	"testing"
	"time"

	"github.com/loomagent/loom"
	"github.com/loomagent/loom/react"
)

func runReservationTest(ctx context.Context, t *testing.T, cfg react.Config) (*loom.Turn, error) {
	t.Helper()
	cfg.Messages = []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("test task")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}}
	return loom.Run(ctx, func(ctx context.Context, w loom.TurnWriter, _ []loom.Turn, _ loom.UserMessage) error {
		result, err := react.Run(ctx, w, cfg)
		if err != nil {
			return err
		}
		return w.FinalAnswer(ctx, result.FinalContent)
	}, loom.RunOptions{ConversationID: t.Name(), Sinks: nil, History: nil, Input: loom.UserMessage{Parts: nil, Source: "", Purpose: ""}, TurnIndex: 0, Metadata: nil, OnSinkErr: nil, StrictSink: false, CaptureContent: false, AgentName: "", SpanAttributes: nil})
}

type reservationScopeKey struct{}

func TestToolBatchReservationPrecedesExecutionAndPreservesModelOrder(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(context.WithValue(t.Context(), reservationScopeKey{}, "scope"), time.Minute)
	defer cancel()
	deadline, _ := ctx.Deadline()
	var executed []string
	var batches []react.ToolReservationBatch
	tool := func(name string, options ...loom.ToolOption) *loom.Tool {
		return loom.NewArgsTool(loom.MustArgsContract(name), name, time.Minute, func(context.Context, loom.Args) (string, error) {
			if len(batches) == 0 {
				t.Fatal("tool ran before reservation")
			}
			executed = append(executed, name)
			return "ok", nil
		}, options...)
	}
	model := &scriptedModel{responses: []*loom.ChatResponse{
		{ToolCalls: []loom.ToolCall{{ID: "a", Name: "business", Arguments: ""}, {ID: "b", Name: "business", Arguments: ""}, {ID: "c", Name: "helper", Arguments: ""}, {ID: "d", Name: "hidden", Arguments: ""}}, FinishReason: loom.FinishReasonToolCalls, Content: "", ReasoningContent: "", ReasoningDetails: nil, Usage: loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, Model: ""},
		{ToolCalls: []loom.ToolCall{{ID: "e", Name: "helper", Arguments: ""}}, FinishReason: loom.FinishReasonToolCalls, Content: "", ReasoningContent: "", ReasoningDetails: nil, Usage: loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, Model: ""},
		{ToolCalls: []loom.ToolCall{{ID: "f", Name: "finish", Arguments: ""}}, FinishReason: loom.FinishReasonToolCalls, Content: "", ReasoningContent: "", ReasoningDetails: nil, Usage: loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, Model: ""},
		{Content: "answer", FinishReason: loom.FinishReasonStop, ReasoningContent: "", ReasoningDetails: nil, ToolCalls: nil, Usage: loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, Model: ""},
	}, name: "", capabilities: loom.ModelCapabilities{StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}, errs: nil, requests: nil}
	cfg := react.Config{Model: model, Tools: loom.NewToolRegistry(tool("business", loom.WithBillable()), tool("helper"), tool("hidden"), tool("finish", loom.WithEndsToolPhase())),
		Reasoning: loom.Reasoning{Mode: loom.ReasoningModeDisabled, Effort: ""}, MaxToolCalls: 1, MaxToolRounds: 1,
		StepPolicies: []react.StepPolicy{hideToolStepPolicy("hidden")},
		ReserveTools: recordReservationBatches(t, deadline, &batches), Messages: nil, SensitiveFallback: nil, MaxSteps: 0, ToolCallLimits: nil, MaxConsecutiveRefusals: 0, MaxConsecutiveRepeatedCalls: 0, SoftLandingPrompt: "", ToolPhaseEndedPrompt: "", SoftLandingReserve: 0, DeadlineSoftLandingPrompt: "", Purpose: "", CallModel: nil, PrepareModelCallContext: nil, ExecuteTools: nil, MaxTokens: nil, AfterToolsPolicies: nil, FinishPolicies: nil, TransformToolResults: nil, StableToolPrefix: false, PrefixToolCallPrompt: "", MaxPrefixToolCallRetries: 0, EmptyAnswerPrompt: ""}
	turn, err := runReservationTest(ctx, t, cfg)
	if err != nil || turn.Status != loom.TurnStatusCompleted {
		t.Fatalf("turn=%+v err=%v", turn, err)
	}
	assertReservationBatchesInModelOrder(t, executed, batches)
	if len(model.requests[len(model.requests)-1].Tools) != 0 {
		t.Fatal("terminal reservation reopened tools")
	}
}

// hideToolStepPolicy removes the named tool from every step plan.
func hideToolStepPolicy(name string) react.StepPolicy {
	return react.StepPolicyFunc(func(_ context.Context, _ react.State, plan *react.StepPlan) error {
		visible := plan.Tools[:0]
		for _, info := range plan.Tools {
			if info.Name != name {
				visible = append(visible, info)
			}
		}
		plan.Tools = visible
		return nil
	})
}

// recordReservationBatches checks each reservation's context and budget,
// retains a copy in batches, then mutates the supplied batch.
func recordReservationBatches(t *testing.T, deadline time.Time, batches *[]react.ToolReservationBatch) func(context.Context, react.ToolReservationBatch) error {
	t.Helper()
	return func(ctx context.Context, batch react.ToolReservationBatch) error {
		if got, ok := ctx.Deadline(); !ok || !got.Equal(deadline) || ctx.Value(reservationScopeKey{}) != "scope" {
			t.Fatal("reservation lost execution context")
		}
		if batch.ToolCallsUsed != 1 || batch.ToolRoundsUsed != 1 || batch.ToolUses["business"] != 1 {
			t.Fatalf("wrong post-reservation budget: %+v", batch)
		}
		if batch.Step != uint64(len(*batches)) {
			t.Fatalf("step=%d batches=%d", batch.Step, len(*batches))
		}
		// Retaining and changing the supplied value cannot rewrite runtime
		// counters, accepted call identities, or later snapshots.
		retained := batch
		retained.ToolUses = maps.Clone(batch.ToolUses)
		retained.Reservations = append([]react.ToolReservation(nil), batch.Reservations...)
		*batches = append(*batches, retained)
		batch.ToolUses["business"] = 999
		batch.Reservations[0].Name = "mutated"
		return nil
	}
}

func assertReservationBatchesInModelOrder(t *testing.T, executed []string, batches []react.ToolReservationBatch) {
	t.Helper()
	if !reflect.DeepEqual(executed, []string{"business", "helper", "helper", "finish"}) || len(batches) != 3 {
		t.Fatalf("executed=%v batches=%+v", executed, batches)
	}
	want := []react.ToolReservation{{Index: 0, CallID: "a", Name: "business", Billable: true, EndsToolPhase: false}, {Index: 2, CallID: "c", Name: "helper", Billable: false, EndsToolPhase: false}}
	if !reflect.DeepEqual(batches[0].Reservations, want) {
		t.Fatalf("accepted positions/classification=%+v", batches[0].Reservations)
	}
	if got := batches[2].Reservations; len(got) != 1 || !got[0].EndsToolPhase || got[0].Billable {
		t.Fatalf("phase-ending reservation classification=%+v", got)
	}
}

func TestToolBatchReservationFailurePreventsAllAcceptedExecution(t *testing.T) {
	t.Parallel()

	for _, terminal := range []bool{false, true} {
		name := "business_and_internal"
		if terminal {
			name = "terminal"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			failure := errors.New("reservation transaction unavailable")
			executed, scheduled, reserved := 0, false, 0
			tool := func(name string, options ...loom.ToolOption) *loom.Tool {
				return loom.NewArgsTool(loom.MustArgsContract(name), name, time.Minute, func(context.Context, loom.Args) (string, error) { executed++; return "ok", nil }, options...)
			}
			calls := []loom.ToolCall{{ID: "a", Name: "business", Arguments: ""}, {ID: "b", Name: "helper", Arguments: ""}}
			if terminal {
				calls = []loom.ToolCall{{ID: "f", Name: "finish", Arguments: ""}}
			}
			cfg := react.Config{Model: &scriptedModel{responses: []*loom.ChatResponse{{ToolCalls: calls, FinishReason: loom.FinishReasonToolCalls, Content: "", ReasoningContent: "", ReasoningDetails: nil, Usage: loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, Model: ""}}, name: "", capabilities: loom.ModelCapabilities{StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}, errs: nil, requests: nil},
				Tools:     loom.NewToolRegistry(tool("business"), tool("helper"), tool("finish", loom.WithEndsToolPhase())),
				Reasoning: loom.Reasoning{Mode: loom.ReasoningModeDisabled, Effort: ""},
				ReserveTools: func(_ context.Context, batch react.ToolReservationBatch) error {
					reserved++
					if len(batch.Reservations) != len(calls) {
						t.Fatalf("partial reservation: %+v", batch)
					}
					return failure
				},
				ExecuteTools: func(context.Context, loom.Writer, react.State, *loom.ToolRegistry, []loom.ToolCall) ([]loom.ToolExecResult, error) {
					scheduled = true
					return nil, nil
				}, Messages: nil, SensitiveFallback: nil, MaxSteps: 0, MaxToolRounds: 0, MaxToolCalls: 0, ToolCallLimits: nil, MaxConsecutiveRefusals: 0, MaxConsecutiveRepeatedCalls: 0, SoftLandingPrompt: "", ToolPhaseEndedPrompt: "", SoftLandingReserve: 0, DeadlineSoftLandingPrompt: "", Purpose: "", CallModel: nil, PrepareModelCallContext: nil, MaxTokens: nil, StepPolicies: nil, AfterToolsPolicies: nil, FinishPolicies: nil, TransformToolResults: nil, StableToolPrefix: false, PrefixToolCallPrompt: "", MaxPrefixToolCallRetries: 0, EmptyAnswerPrompt: ""}
			turn, err := runReservationTest(t.Context(), t, cfg)
			if !errors.Is(err, failure) || turn.Status != loom.TurnStatusFailed || executed != 0 || scheduled || reserved != 1 {
				t.Fatalf("status=%s err=%v executed=%d scheduled=%v reserved=%d", turn.Status, err, executed, scheduled, reserved)
			}
		})
	}
}

func TestRefusedToolBatchesAreNotReserved(t *testing.T) {
	t.Parallel()

	for _, name := range []string{"unknown", "hidden", "mixed_terminal", "over_budget"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			used, reserved := 0, 0
			business := loom.NewArgsTool(loom.MustArgsContract("business"), "business", time.Minute, func(context.Context, loom.Args) (string, error) { used++; return "ok", nil }, loom.WithBillable())
			terminal := loom.NewArgsTool(loom.MustArgsContract("finish"), "finish", time.Minute, func(context.Context, loom.Args) (string, error) { t.Fatal("refused terminal ran"); return "", nil }, loom.WithEndsToolPhase())
			cfg := react.Config{Model: &scriptedModel{responses: refusedBatchResponses(name), name: "", capabilities: loom.ModelCapabilities{StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}, errs: nil, requests: nil}, Tools: loom.NewToolRegistry(business, terminal), MaxToolCalls: 1,
				Reasoning: loom.Reasoning{Mode: loom.ReasoningModeDisabled, Effort: ""}, ReserveTools: func(context.Context, react.ToolReservationBatch) error { reserved++; return nil }, Messages: nil, SensitiveFallback: nil, MaxSteps: 0, MaxToolRounds: 0, ToolCallLimits: nil, MaxConsecutiveRefusals: 0, MaxConsecutiveRepeatedCalls: 0, SoftLandingPrompt: "", ToolPhaseEndedPrompt: "", SoftLandingReserve: 0, DeadlineSoftLandingPrompt: "", Purpose: "", CallModel: nil, PrepareModelCallContext: nil, ExecuteTools: nil, MaxTokens: nil, StepPolicies: nil, AfterToolsPolicies: nil, FinishPolicies: nil, TransformToolResults: nil, StableToolPrefix: false, PrefixToolCallPrompt: "", MaxPrefixToolCallRetries: 0, EmptyAnswerPrompt: ""}
			if name == "hidden" {
				cfg.StepPolicies = []react.StepPolicy{onlyFinishStepPolicy()}
			}
			turn, err := runReservationTest(t.Context(), t, cfg)
			want := 0
			if name == "over_budget" {
				want = 1
			}
			if err != nil || turn.Status != loom.TurnStatusCompleted || reserved != want || used != want {
				t.Fatalf("status=%s err=%v used=%d reserved=%d", turn.Status, err, used, reserved)
			}
		})
	}
}

// refusedBatchResponses scripts the model turns for a refused-batch case.
func refusedBatchResponses(name string) []*loom.ChatResponse {
	calls := []loom.ToolCall{{ID: "a", Name: "missing", Arguments: ""}}
	if name != "unknown" {
		calls[0].Name = "business"
	}
	if name == "mixed_terminal" {
		calls = append(calls, loom.ToolCall{ID: "b", Name: "finish", Arguments: ""})
	}
	responses := []*loom.ChatResponse{{ToolCalls: calls, FinishReason: loom.FinishReasonToolCalls, Content: "", ReasoningContent: "", ReasoningDetails: nil, Usage: loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, Model: ""}, {Content: "answer", FinishReason: loom.FinishReasonStop, ReasoningContent: "", ReasoningDetails: nil, ToolCalls: nil, Usage: loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, Model: ""}}
	if name == "over_budget" {
		responses = append([]*loom.ChatResponse{{ToolCalls: []loom.ToolCall{{ID: "first", Name: "business", Arguments: ""}}, FinishReason: loom.FinishReasonToolCalls, Content: "", ReasoningContent: "", ReasoningDetails: nil, Usage: loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, Model: ""}}, responses...)
	}
	return responses
}

// onlyFinishStepPolicy narrows each step plan to the finish tool.
func onlyFinishStepPolicy() react.StepPolicy {
	return react.StepPolicyFunc(func(_ context.Context, _ react.State, plan *react.StepPlan) error {
		for _, info := range plan.Tools {
			if info.Name == "finish" {
				plan.Tools = []loom.ToolInfo{info}
				break
			}
		}
		return nil
	})
}

func TestFailedExecutionKeepsItsRecordedReservation(t *testing.T) {
	t.Parallel()

	reserved, used := 0, 0
	tool := loom.NewArgsTool(loom.MustArgsContract("business"), "business", time.Minute, func(context.Context, loom.Args) (string, error) {
		if reserved != 1 {
			t.Fatal("execution preceded reservation")
		}
		used++
		return "", errors.New("upstream failed")
	}, loom.WithBillable())
	model := &scriptedModel{responses: []*loom.ChatResponse{
		{ToolCalls: []loom.ToolCall{{ID: "a", Name: "business", Arguments: ""}}, FinishReason: loom.FinishReasonToolCalls, Content: "", ReasoningContent: "", ReasoningDetails: nil, Usage: loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, Model: ""},
		{Content: "cannot complete research", FinishReason: loom.FinishReasonStop, ReasoningContent: "", ReasoningDetails: nil, ToolCalls: nil, Usage: loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, Model: ""},
	}, name: "", capabilities: loom.ModelCapabilities{StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}, errs: nil, requests: nil}
	cfg := react.Config{Model: model, Tools: loom.NewToolRegistry(tool), MaxToolCalls: 1, Reasoning: loom.Reasoning{Mode: loom.ReasoningModeDisabled, Effort: ""},
		ReserveTools: func(_ context.Context, batch react.ToolReservationBatch) error {
			if batch.ToolCallsUsed != 1 || batch.ToolRoundsUsed != 1 || batch.ToolUses["business"] != 1 {
				t.Fatalf("reservation=%+v", batch)
			}
			reserved++
			return nil
		},
		AfterToolsPolicies: []react.AfterToolsPolicy{react.AfterToolsPolicyFunc(func(_ context.Context, _ loom.Writer, state react.State, results []loom.ToolExecResult) (react.AfterToolsDecision, error) {
			if state.ToolCallsUsed != 1 || state.ToolRoundsUsed != 1 || len(results) != 1 || results[0].Err == nil {
				t.Fatalf("failure refunded its reservation: state=%+v results=%+v", state, results)
			}
			return react.AfterToolsDecision{}, nil
		})}, Messages: nil, SensitiveFallback: nil, MaxSteps: 0, MaxToolRounds: 0, ToolCallLimits: nil, MaxConsecutiveRefusals: 0, MaxConsecutiveRepeatedCalls: 0, SoftLandingPrompt: "", ToolPhaseEndedPrompt: "", SoftLandingReserve: 0, DeadlineSoftLandingPrompt: "", Purpose: "", CallModel: nil, PrepareModelCallContext: nil, ExecuteTools: nil, MaxTokens: nil, StepPolicies: nil, FinishPolicies: nil, TransformToolResults: nil, StableToolPrefix: false, PrefixToolCallPrompt: "", MaxPrefixToolCallRetries: 0, EmptyAnswerPrompt: ""}
	turn, err := runReservationTest(t.Context(), t, cfg)
	if err != nil || turn.Status != loom.TurnStatusCompleted || used != 1 || reserved != 1 {
		t.Fatalf("status=%s err=%v used=%d reserved=%d", turn.Status, err, used, reserved)
	}
}

func TestToolBatchSkippedWhenCancelLandsDuringReservation(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	executed, scheduled := 0, false
	tool := loom.NewArgsTool(loom.MustArgsContract("business"), "business", time.Minute, func(context.Context, loom.Args) (string, error) {
		executed++
		return "ok", nil
	})
	cfg := react.Config{Model: &scriptedModel{responses: []*loom.ChatResponse{{ToolCalls: []loom.ToolCall{{ID: "a", Name: "business", Arguments: ""}}, FinishReason: loom.FinishReasonToolCalls, Content: "", ReasoningContent: "", ReasoningDetails: nil, Usage: loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, Model: ""}}, name: "", capabilities: loom.ModelCapabilities{StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}, errs: nil, requests: nil},
		Tools:     loom.NewToolRegistry(tool),
		Reasoning: loom.Reasoning{Mode: loom.ReasoningModeDisabled, Effort: ""},
		ReserveTools: func(context.Context, react.ToolReservationBatch) error {
			// The host transaction commits and the user cancels right after.
			cancel()
			return nil
		},
		ExecuteTools: func(context.Context, loom.Writer, react.State, *loom.ToolRegistry, []loom.ToolCall) ([]loom.ToolExecResult, error) {
			scheduled = true
			return nil, nil
		}, Messages: nil, SensitiveFallback: nil, MaxSteps: 0, MaxToolRounds: 0, MaxToolCalls: 0, ToolCallLimits: nil, MaxConsecutiveRefusals: 0, MaxConsecutiveRepeatedCalls: 0, SoftLandingPrompt: "", ToolPhaseEndedPrompt: "", SoftLandingReserve: 0, DeadlineSoftLandingPrompt: "", Purpose: "", CallModel: nil, PrepareModelCallContext: nil, MaxTokens: nil, StepPolicies: nil, AfterToolsPolicies: nil, FinishPolicies: nil, TransformToolResults: nil, StableToolPrefix: false, PrefixToolCallPrompt: "", MaxPrefixToolCallRetries: 0, EmptyAnswerPrompt: ""}
	turn, err := runReservationTest(ctx, t, cfg)
	// loom maps a plain user cancel to a cancelled turn without an API error.
	if err != nil || turn.Status != loom.TurnStatusCancelled || executed != 0 || scheduled {
		t.Fatalf("err=%v status=%s executed=%d scheduled=%v", err, turn.Status, executed, scheduled)
	}
}
