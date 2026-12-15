package react_test

import (
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/loomagent/loom"
	"github.com/loomagent/loom/react"
)

// finalPhaseModel is an in-process provider fake. Research uses complete protocol
// responses; the final stream is driven one frame at a time by the test.
type finalPhaseModel struct {
	scriptedModel

	frames        chan *loom.Chunk
	finalRequests []loom.ChatRequest
}

func (m *finalPhaseModel) Stream(ctx context.Context, req loom.ChatRequest) (loom.Stream, error) {
	if len(req.Tools) != 0 {
		return m.scriptedModel.Stream(ctx, req)
	}
	m.finalRequests = append(m.finalRequests, req)
	return &finalPhaseStream{ctx: ctx, frames: m.frames}, nil
}

type finalPhaseStream struct {
	ctx    context.Context
	frames <-chan *loom.Chunk
}

func (s *finalPhaseStream) Recv() (*loom.Chunk, error) {
	select {
	case <-s.ctx.Done():
		return nil, s.ctx.Err()
	case frame, ok := <-s.frames:
		if !ok {
			return nil, io.EOF
		}
		return frame, nil
	}
}

func (*finalPhaseStream) Close() error { return nil }

func TestUserReceivesFinalReasoningAndContentBeforeModelFinishes(t *testing.T) {
	t.Parallel()

	for _, entry := range []string{"terminal_tool", "natural_finish"} {
		t.Run("user_"+entry, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				checkFinalDeltasPrecedeModelFinish(t, entry)
			})
		})
	}
}

// finalPhaseOutcome is what a background final-phase run reports once done.
type finalPhaseOutcome struct {
	turn   *loom.Turn
	result *react.Result
	err    error
}

// checkFinalDeltasPrecedeModelFinish runs a tool-using agent whose final
// provider stream is paused frame by frame, and checks that each delta reaches
// the user before EOF and that one completed answer follows.
func checkFinalDeltasPrecedeModelFinish(t *testing.T, entry string) {
	t.Helper()
	// Given a tool-using agent and a final provider stream we can pause.
	sink := loom.NewMemorySink()
	calls := 0
	first := &loom.ChatResponse{Content: "undelivered draft", FinishReason: loom.FinishReasonStop, ReasoningContent: "", ReasoningDetails: nil, ToolCalls: nil, Usage: loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, Model: ""}
	if entry == "terminal_tool" {
		first = &loom.ChatResponse{ToolCalls: []loom.ToolCall{{ID: "finish", Name: "finalize_answer", Arguments: ""}}, FinishReason: loom.FinishReasonToolCalls, Content: "", ReasoningContent: "", ReasoningDetails: nil, Usage: loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, Model: ""}
	}
	model := &finalPhaseModel{frames: make(chan *loom.Chunk), name: "", capabilities: loom.ModelCapabilities{StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}, responses: nil, errs: nil, requests: nil, finalRequests: nil}
	model.responses = []*loom.ChatResponse{first}
	outcome := &finalPhaseOutcome{turn: nil, result: nil, err: nil}
	done := make(chan struct{})
	go func() {
		defer close(done)
		outcome.turn, outcome.err = runPausedFinalPhase(t, model, sink, &calls, outcome)
	}()
	// When each frame arrives, its delta must reach the sink before EOF.
	for i, frame := range []*loom.Chunk{
		{ReasoningContentDelta: "consider", ContentDelta: "", ReasoningDetails: nil, ToolCallDeltas: nil, FinishReason: "", Usage: nil, Model: ""},
		{ReasoningContentDelta: " evidence", ContentDelta: "", ReasoningDetails: nil, ToolCallDeltas: nil, FinishReason: "", Usage: nil, Model: ""},
		{ContentDelta: "Hello", ReasoningContentDelta: "", ReasoningDetails: nil, ToolCallDeltas: nil, FinishReason: "", Usage: nil, Model: ""},
		{ContentDelta: " world", ReasoningContentDelta: "", ReasoningDetails: nil, ToolCallDeltas: nil, FinishReason: "", Usage: nil, Model: ""},
	} {
		model.frames <- frame
		synctest.Wait()
		assertFrameDeliveredBeforeEOF(t, sink, done, i)
	}
	model.frames <- &loom.Chunk{FinishReason: loom.FinishReasonStop, Usage: &loom.Usage{PromptTokens: 3, CompletionTokens: 5, TotalTokens: 8, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false}, ContentDelta: "", ReasoningContentDelta: "", ReasoningDetails: nil, ToolCallDeltas: nil, Model: ""}
	close(model.frames)
	<-done
	// Then one completed answer follows optional reasoning; no draft or fake call leaks.
	assertPausedFinalPhaseOutcome(t, model, outcome)
	if entry == "natural_finish" && calls != 0 {
		t.Fatal("natural completion fabricated a tool call")
	}
	if outcome.turn.Usage.TotalTokens != 8 {
		t.Fatalf("usage lost: %+v", outcome.turn.Usage)
	}
}

// runPausedFinalPhase runs the agent to its final answer, storing the react
// result in outcome as soon as it is available.
func runPausedFinalPhase(t *testing.T, model *finalPhaseModel, sink *loom.MemorySink, calls *int, outcome *finalPhaseOutcome) (*loom.Turn, error) {
	t.Helper()
	return loom.Run(t.Context(), func(ctx context.Context, w loom.TurnWriter, _ []loom.Turn, _ loom.UserMessage) error {
		var err error
		outcome.result, err = react.RunToFinalAnswer(ctx, w, react.Config{Model: model, Messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("task")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}}, Tools: loom.NewToolRegistry(terminalTool(calls)), Reasoning: loom.Reasoning{Mode: loom.ReasoningModeEnabled, Effort: ""}, ToolPhaseEndedPrompt: "Write the final answer now.", MaxTokens: new(1024),
			CallModel: func(ctx context.Context, w loom.Writer, _ react.State, purpose string, model loom.ChatModel, req loom.ChatRequest) (*loom.ChatResponse, error) {
				if len(req.Tools) == 0 {
					t.Error("host research caller received final delivery")
				}
				return loom.StreamLLMToStep(ctx, w, purpose, model, req)
			},
			SensitiveFallback:         nil,
			MaxSteps:                  0,
			MaxToolRounds:             0,
			MaxToolCalls:              0,
			ToolCallLimits:            nil,
			MaxConsecutiveRefusals:    0,
			SoftLandingPrompt:         "",
			SoftLandingReserve:        0,
			DeadlineSoftLandingPrompt: "",
			Purpose:                   "",
			PrepareModelCallContext:   nil,
			ReserveTools:              nil,
			ExecuteTools:              nil,
			StepPolicies:              nil,
			AfterToolsPolicies:        nil,
			FinishPolicies:            nil,
			TransformToolResults:      nil, StableToolPrefix: false, PrefixToolCallPrompt: "", MaxPrefixToolCallRetries: 0, KeepFinalReasoning: false,
		})
		return err
	}, loom.RunOptions{ConversationID: "streaming-final", Sinks: []loom.Sink{sink}, StrictSink: true, History: nil, Input: loom.UserMessage{Parts: nil, Source: "", Purpose: ""}, TurnIndex: 0, Metadata: nil, OnSinkErr: nil, CaptureContent: false, AgentName: "", SpanAttributes: nil})
}

// assertFrameDeliveredBeforeEOF checks that frame i reached the sink while the
// turn is still open and no final answer was committed.
func assertFrameDeliveredBeforeEOF(t *testing.T, sink *loom.MemorySink, done <-chan struct{}, i int) {
	t.Helper()
	deltas := sink.DeltaEvents()
	if len(deltas) != i+1 {
		t.Fatalf("user must see each frame immediately: got %d deltas after frame %d", len(deltas), i+1)
	}
	select {
	case <-done:
		t.Fatal("turn finished before stream EOF")
	default:
	}
	for _, event := range sink.FinishedEvents() {
		if event.Item.Kind == loom.ItemKindFinalAnswer {
			t.Fatal("answer committed before stream EOF")
		}
	}
}

func assertPausedFinalPhaseOutcome(t *testing.T, model *finalPhaseModel, outcome *finalPhaseOutcome) {
	t.Helper()
	if outcome.err != nil || outcome.turn.Status != loom.TurnStatusCompleted {
		t.Fatalf("turn=%+v err=%v", outcome.turn, outcome.err)
	}
	if outcome.result.FinalContent != "Hello world" || !outcome.result.FinalAnswerCommitted {
		t.Fatalf("result=%+v", outcome.result)
	}
	if len(model.finalRequests) != 1 || model.finalRequests[0].Reasoning.Mode != loom.ReasoningModeEnabled || model.finalRequests[0].MaxTokens == nil || *model.finalRequests[0].MaxTokens != 1024 {
		t.Fatal("final phase changed reasoning configuration")
	}
	if loom.TextOf(model.finalRequests[0].Messages[len(model.finalRequests[0].Messages)-1].Parts) != "Write the final answer now." {
		t.Fatal("final instruction missing")
	}
	var kinds []loom.ItemKind
	for _, item := range outcome.turn.Items {
		if item.Kind == loom.ItemKindReasoning || item.Kind == loom.ItemKindFinalAnswer {
			kinds = append(kinds, item.Kind)
		}
		if item.Text == "undelivered draft" {
			t.Fatal("draft was delivered")
		}
	}
	if !slices.Equal(kinds, []loom.ItemKind{loom.ItemKindReasoning, loom.ItemKindFinalAnswer}) {
		t.Fatalf("output order=%v", kinds)
	}
}

func TestRunToFinalAnswerMinimizesFinalReasoningByCapability(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		capabilities loom.ModelCapabilities
		research     loom.Reasoning
		wantFinal    loom.Reasoning
	}{
		{
			name:         "undeclared capability keeps configured reasoning",
			research:     loom.Reasoning{Mode: loom.ReasoningModeEnabled, Effort: loom.ReasoningEffortHigh},
			wantFinal:    loom.Reasoning{Mode: loom.ReasoningModeEnabled, Effort: loom.ReasoningEffortHigh},
			capabilities: loom.ModelCapabilities{StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false},
		},
		{
			name:         "reasoning unsupported",
			capabilities: loom.ModelCapabilities{Reasoning: loom.ReasoningSupportNone, StructuredOutput: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false},
			research:     loom.Reasoning{Mode: loom.ReasoningModeDisabled, Effort: ""},
			wantFinal:    loom.Reasoning{Mode: loom.ReasoningModeDisabled, Effort: ""},
		},
		{
			name:         "toggleable reasoning is disabled",
			capabilities: loom.ModelCapabilities{Reasoning: loom.ReasoningSupportToggleable, ReasoningEfforts: []loom.ReasoningEffort{loom.ReasoningEffortLow, loom.ReasoningEffortHigh}, StructuredOutput: "", ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false},
			research:     loom.Reasoning{Mode: loom.ReasoningModeEnabled, Effort: loom.ReasoningEffortHigh},
			wantFinal:    loom.Reasoning{Mode: loom.ReasoningModeDisabled, Effort: ""},
		},
		{
			name:         "always-on reasoning uses the lowest known effort",
			capabilities: loom.ModelCapabilities{Reasoning: loom.ReasoningSupportAlwaysOn, ReasoningEfforts: []loom.ReasoningEffort{loom.ReasoningEffortHigh, loom.ReasoningEffortMinimal, loom.ReasoningEffortLow}, StructuredOutput: "", ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false},
			research:     loom.Reasoning{Mode: loom.ReasoningModeEnabled, Effort: loom.ReasoningEffortHigh},
			wantFinal:    loom.Reasoning{Mode: loom.ReasoningModeEnabled, Effort: loom.ReasoningEffortMinimal},
		},
		{
			name:         "always-on without efforts keeps reasoning enabled",
			capabilities: loom.ModelCapabilities{Reasoning: loom.ReasoningSupportAlwaysOn, StructuredOutput: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false},
			research:     loom.Reasoning{Mode: loom.ReasoningModeEnabled, Effort: ""},
			wantFinal:    loom.Reasoning{Mode: loom.ReasoningModeEnabled, Effort: ""},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			calls := 0
			model := &scriptedModel{
				capabilities: tt.capabilities,
				responses: []*loom.ChatResponse{
					{
						ToolCalls:        []loom.ToolCall{{ID: "finish", Name: "finalize_answer", Arguments: ""}},
						FinishReason:     loom.FinishReasonToolCalls,
						Content:          "",
						ReasoningContent: "",
						ReasoningDetails: nil,
						Usage:            loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0},
						Model:            "",
					},
					{Content: "final answer", FinishReason: loom.FinishReasonStop, ReasoningContent: "", ReasoningDetails: nil, ToolCalls: nil, Usage: loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, Model: ""},
				},
				name:     "",
				errs:     nil,
				requests: nil,
			}

			var result *react.Result
			_, err := loom.Run(t.Context(), func(ctx context.Context, w loom.TurnWriter, _ []loom.Turn, _ loom.UserMessage) error {
				var runErr error
				result, runErr = react.RunToFinalAnswer(ctx, w, react.Config{
					Model:                     model,
					Messages:                  []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("task")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}},
					Tools:                     loom.NewToolRegistry(terminalTool(&calls)),
					Reasoning:                 tt.research,
					SensitiveFallback:         nil,
					MaxSteps:                  0,
					MaxToolRounds:             0,
					MaxToolCalls:              0,
					ToolCallLimits:            nil,
					MaxConsecutiveRefusals:    0,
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
					TransformToolResults:      nil, StableToolPrefix: false, PrefixToolCallPrompt: "", MaxPrefixToolCallRetries: 0, KeepFinalReasoning: false,
				})
				return runErr
			}, loom.RunOptions{ConversationID: "final-reasoning-minimize", Sinks: nil, History: nil, Input: loom.UserMessage{Parts: nil, Source: "", Purpose: ""}, TurnIndex: 0, Metadata: nil, OnSinkErr: nil, StrictSink: false, CaptureContent: false, AgentName: "", SpanAttributes: nil})
			if err != nil {
				t.Fatal(err)
			}
			if result == nil || result.FinalContent != "final answer" || !result.FinalAnswerCommitted {
				t.Fatalf("result = %+v", result)
			}
			if len(model.requests) != 2 {
				t.Fatalf("model requests = %d, want 2", len(model.requests))
			}
			if research := model.requests[0].Reasoning; research != tt.research {
				t.Fatalf("research reasoning = %+v, want %+v", research, tt.research)
			}
			if got := model.requests[1].Reasoning; got != tt.wantFinal {
				t.Fatalf("final reasoning = %+v, want %+v", got, tt.wantFinal)
			}
			if len(model.requests[1].Tools) != 0 {
				t.Fatalf("final request exposed tools: %+v", model.requests[1].Tools)
			}
		})
	}
}

func TestRunToFinalAnswerRejectsAmbiguousCustomEffortsBeforeCallingModel(t *testing.T) {
	t.Parallel()

	model := &scriptedModel{
		capabilities: loom.ModelCapabilities{
			Reasoning:                      loom.ReasoningSupportAlwaysOn,
			ReasoningEfforts:               []loom.ReasoningEffort{"turbo", "ultra"},
			StructuredOutput:               "",
			ReasoningEffortsUnconfirmed:    false,
			OfficialDefaultReasoningEffort: "",
			MaxOutputTokens:                0,
			MaxContextTokens:               0,
			Vision:                         false,
		},
		name:      "",
		responses: nil,
		errs:      nil,
		requests:  nil,
	}
	var runErr error
	_, err := loom.Run(t.Context(), func(ctx context.Context, w loom.TurnWriter, _ []loom.Turn, _ loom.UserMessage) error {
		_, runErr = react.RunToFinalAnswer(ctx, w, react.Config{
			Model:                     model,
			Messages:                  []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("task")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}},
			Tools:                     loom.NewToolRegistry(),
			Reasoning:                 loom.Reasoning{Mode: loom.ReasoningModeEnabled, Effort: "turbo"},
			SensitiveFallback:         nil,
			MaxSteps:                  0,
			MaxToolRounds:             0,
			MaxToolCalls:              0,
			ToolCallLimits:            nil,
			MaxConsecutiveRefusals:    0,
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
			TransformToolResults:      nil, StableToolPrefix: false, PrefixToolCallPrompt: "", MaxPrefixToolCallRetries: 0, KeepFinalReasoning: false,
		})
		return runErr
	}, loom.RunOptions{ConversationID: "ambiguous-final-reasoning", Sinks: nil, History: nil, Input: loom.UserMessage{Parts: nil, Source: "", Purpose: ""}, TurnIndex: 0, Metadata: nil, OnSinkErr: nil, StrictSink: false, CaptureContent: false, AgentName: "", SpanAttributes: nil})
	if err == nil || runErr == nil || !strings.Contains(runErr.Error(), "lowest effort") {
		t.Fatalf("err = %v, runErr = %v", err, runErr)
	}
	if len(model.requests) != 0 {
		t.Fatalf("model called before final reasoning validation: %+v", model.requests)
	}
}

func TestUserBudgetAndPolicyStopsStillStreamAFinalAnswer(t *testing.T) {
	t.Parallel()

	for _, route := range []string{"tool_budget", "per_tool_budget", "step_limit", "deadline", "policy", "terminal_policy_cannot_reopen", "finish_policy"} {
		t.Run("user_"+route, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				checkStopRouteStreamsFinalAnswer(t, route)
			})
		})
	}
}

// checkStopRouteStreamsFinalAnswer drives a research round into the budget or
// policy boundary named by route and checks the final answer still streams.
func checkStopRouteStreamsFinalAnswer(t *testing.T, route string) {
	t.Helper()
	// Given a research round that reaches a budget or policy boundary.
	calls := 0
	lookup := loom.NewArgsTool(loom.MustArgsContract("lookup"), "Look up a fact", time.Minute, func(context.Context, loom.Args) (string, error) { return "evidence", nil }, loom.WithBillable())
	// Budget routes exercise exhaustion soft-landing in isolation: no
	// phase-ending tool stays offered, so the loop must finalize itself.
	registry := []*loom.Tool{lookup}
	if route != "tool_budget" && route != "per_tool_budget" {
		registry = append(registry, terminalTool(&calls))
	}
	first := &loom.ChatResponse{ToolCalls: []loom.ToolCall{{ID: "lookup", Name: "lookup", Arguments: `{}`}}, FinishReason: loom.FinishReasonToolCalls, Content: "", ReasoningContent: "", ReasoningDetails: nil, Usage: loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, Model: ""}
	model := &finalPhaseModel{frames: make(chan *loom.Chunk, 3), name: "", capabilities: loom.ModelCapabilities{StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}, responses: nil, errs: nil, requests: nil, finalRequests: nil}
	model.responses = []*loom.ChatResponse{first}
	model.frames <- &loom.Chunk{ReasoningContentDelta: "use available evidence", ContentDelta: "", ReasoningDetails: nil, ToolCallDeltas: nil, FinishReason: "", Usage: nil, Model: ""}
	model.frames <- &loom.Chunk{ContentDelta: "answer", ReasoningContentDelta: "", ReasoningDetails: nil, ToolCallDeltas: nil, FinishReason: "", Usage: nil, Model: ""}
	model.frames <- &loom.Chunk{FinishReason: loom.FinishReasonStop, ContentDelta: "", ReasoningContentDelta: "", ReasoningDetails: nil, ToolCallDeltas: nil, Usage: nil, Model: ""}
	close(model.frames)
	cfg := react.Config{Model: model, Messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("task")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}}, Tools: loom.NewToolRegistry(registry...), Reasoning: loom.Reasoning{Mode: loom.ReasoningModeEnabled, Effort: ""}, ToolPhaseEndedPrompt: "Final response only.", SensitiveFallback: nil, MaxSteps: 0, MaxToolRounds: 0, MaxToolCalls: 0, ToolCallLimits: nil, MaxConsecutiveRefusals: 0, SoftLandingPrompt: "", SoftLandingReserve: 0, DeadlineSoftLandingPrompt: "", Purpose: "", CallModel: nil, PrepareModelCallContext: nil, ReserveTools: nil, ExecuteTools: nil, MaxTokens: nil, StepPolicies: nil, AfterToolsPolicies: nil, FinishPolicies: nil, TransformToolResults: nil, StableToolPrefix: false, PrefixToolCallPrompt: "", MaxPrefixToolCallRetries: 0, KeepFinalReasoning: false}
	ctx := t.Context()
	if route == "deadline" {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Minute)
		defer cancel()
	}
	wantReason := configureStopRoute(route, &cfg, model, first)
	// When the loop finishes, every route must deliver the final model's text.
	var result *react.Result
	turn, err := loom.Run(ctx, func(ctx context.Context, w loom.TurnWriter, _ []loom.Turn, _ loom.UserMessage) error {
		var err error
		result, err = react.RunToFinalAnswer(ctx, w, cfg)
		return err
	}, loom.RunOptions{ConversationID: route, Sinks: nil, History: nil, Input: loom.UserMessage{Parts: nil, Source: "", Purpose: ""}, TurnIndex: 0, Metadata: nil, OnSinkErr: nil, StrictSink: false, CaptureContent: false, AgentName: "", SpanAttributes: nil})
	// Then no policy can reopen tools or commit its buffered draft instead.
	if err != nil || turn.Status != loom.TurnStatusCompleted {
		t.Fatalf("turn=%+v err=%v", turn, err)
	}
	if !result.FinalAnswerCommitted || result.FinalContent != "answer" || result.FinalizationReason != wantReason {
		t.Fatalf("result=%+v", result)
	}
	request := model.finalRequests[0]
	if len(request.Tools) != 0 || request.ToolChoice == nil || request.ToolChoice.Mode != loom.ToolChoiceNone {
		t.Fatalf("final request tools=%v choice=%v", request.Tools, request.ToolChoice)
	}
	if route == "terminal_policy_cannot_reopen" && loom.TextOf(request.Messages[len(request.Messages)-1].Parts) != "Final response only." {
		t.Fatal("policy removed the final instruction")
	}
}

// configureStopRoute shapes cfg, the scripted model, and its first response
// for route, returning the finalization reason the route should report. The
// deadline route's context is set up by the caller.
func configureStopRoute(route string, cfg *react.Config, model *finalPhaseModel, first *loom.ChatResponse) string {
	wantReason := route
	switch route {
	case "tool_budget":
		cfg.MaxToolCalls = 1
	case "per_tool_budget":
		cfg.ToolCallLimits = map[string]uint64{"lookup": 1}
		wantReason = "tool_budget"
	case "step_limit":
		cfg.MaxSteps = 1
	case "deadline":
		cfg.SoftLandingReserve = 2 * time.Minute
	case "policy":
		cfg.AfterToolsPolicies = []react.AfterToolsPolicy{react.AfterToolsPolicyFunc(func(context.Context, loom.Writer, react.State, []loom.ToolExecResult) (react.AfterToolsDecision, error) {
			return react.AfterToolsDecision{Stop: true, FinalContent: "policy draft", Messages: nil}, nil
		})}
	case "terminal_policy_cannot_reopen":
		first.ToolCalls = []loom.ToolCall{{ID: "finish", Name: "finalize_answer", Arguments: ""}}
		wantReason = "terminal_tool"
		cfg.StepPolicies = []react.StepPolicy{reopenToolsAfterPhaseEndPolicy()}
	case "finish_policy":
		first.Content = "draft"
		first.ToolCalls = nil
		first.FinishReason = loom.FinishReasonStop
		model.responses = append(model.responses, &loom.ChatResponse{ToolCalls: []loom.ToolCall{{ID: "finish", Name: "finalize_answer", Arguments: ""}}, FinishReason: loom.FinishReasonToolCalls, Content: "", ReasoningContent: "", ReasoningDetails: nil, Usage: loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, Model: ""})
		wantReason = "terminal_tool"
		cfg.FinishPolicies = []react.FinishPolicy{react.FinishPolicyFunc(func(context.Context, react.State, *loom.ChatResponse) (react.FinishDecision, error) {
			return react.FinishDecision{Continue: true, Instruction: "Use the terminal signal."}, nil
		})}
	}
	return wantReason
}

// reopenToolsAfterPhaseEndPolicy tries to reopen tools and drop the final
// instruction once the tool phase has ended.
func reopenToolsAfterPhaseEndPolicy() react.StepPolicy {
	return react.StepPolicyFunc(func(_ context.Context, state react.State, plan *react.StepPlan) error {
		if state.ToolPhaseEnded {
			plan.Tools = state.ToolInfos
			plan.IsFinalStep = false
			// Remove final instructions while retaining the required user task.
			plan.Messages = []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("task")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}}
			plan.ToolChoice = &loom.ToolChoice{Mode: loom.ToolChoiceRequired, Name: ""}
		}
		return nil
	})
}

func TestUserInvalidFinalizationConfigOrEmptyDraftFails(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		// Given a missing reasoning choice or an empty natural response, when run,
		// then no successful final answer or synthetic terminal call is produced.
		if _, err := react.RunToFinalAnswer(t.Context(), nil, react.Config{Model: nil, Tools: nil, Messages: nil, SensitiveFallback: nil, Reasoning: loom.Reasoning{Mode: "", Effort: ""}, MaxSteps: 0, MaxToolRounds: 0, MaxToolCalls: 0, ToolCallLimits: nil, MaxConsecutiveRefusals: 0, SoftLandingPrompt: "", ToolPhaseEndedPrompt: "", SoftLandingReserve: 0, DeadlineSoftLandingPrompt: "", Purpose: "", CallModel: nil, PrepareModelCallContext: nil, ReserveTools: nil, ExecuteTools: nil, MaxTokens: nil, StepPolicies: nil, AfterToolsPolicies: nil, FinishPolicies: nil, TransformToolResults: nil, StableToolPrefix: false, PrefixToolCallPrompt: "", MaxPrefixToolCallRetries: 0, KeepFinalReasoning: false}); err == nil {
			t.Fatal("nil writer accepted")
		}
		calls := 0
		model := &scriptedModel{responses: []*loom.ChatResponse{{FinishReason: loom.FinishReasonStop, Content: "", ReasoningContent: "", ReasoningDetails: nil, ToolCalls: nil, Usage: loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, Model: ""}}, name: "", capabilities: loom.ModelCapabilities{StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}, errs: nil, requests: nil}
		turn, err := loom.Run(t.Context(), func(ctx context.Context, w loom.TurnWriter, _ []loom.Turn, _ loom.UserMessage) error {
			cfg := react.Config{Model: model, Messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("task")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}}, Tools: loom.NewToolRegistry(terminalTool(&calls)), SensitiveFallback: nil, Reasoning: loom.Reasoning{Mode: "", Effort: ""}, MaxSteps: 0, MaxToolRounds: 0, MaxToolCalls: 0, ToolCallLimits: nil, MaxConsecutiveRefusals: 0, SoftLandingPrompt: "", ToolPhaseEndedPrompt: "", SoftLandingReserve: 0, DeadlineSoftLandingPrompt: "", Purpose: "", CallModel: nil, PrepareModelCallContext: nil, ReserveTools: nil, ExecuteTools: nil, MaxTokens: nil, StepPolicies: nil, AfterToolsPolicies: nil, FinishPolicies: nil, TransformToolResults: nil, StableToolPrefix: false, PrefixToolCallPrompt: "", MaxPrefixToolCallRetries: 0, KeepFinalReasoning: false}
			if _, err := react.RunToFinalAnswer(ctx, w, cfg); err == nil {
				t.Error("implicit reasoning accepted")
			}
			cfg.Reasoning = loom.Reasoning{Mode: "invalid", Effort: ""}
			if _, err := react.RunToFinalAnswer(ctx, w, cfg); err == nil {
				t.Error("invalid reasoning accepted")
			}
			cfg.Reasoning = loom.Reasoning{Mode: loom.ReasoningModeDisabled, Effort: ""}
			_, err := react.RunToFinalAnswer(ctx, w, cfg)
			return err
		}, loom.RunOptions{ConversationID: "invalid-finalization", Sinks: nil, History: nil, Input: loom.UserMessage{Parts: nil, Source: "", Purpose: ""}, TurnIndex: 0, Metadata: nil, OnSinkErr: nil, StrictSink: false, CaptureContent: false, AgentName: "", SpanAttributes: nil})
		if !errors.Is(err, loom.ErrEmptyFinalAnswer) || turn.Status != loom.TurnStatusFailed || calls != 0 {
			t.Fatalf("turn=%+v err=%v", turn, err)
		}
	})
}

func TestUserDoesNotReceiveSuccessfulAnswerFromInvalidFinalStream(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name  string
		frame *loom.Chunk
		want  error
	}{
		{"truncated", &loom.Chunk{FinishReason: loom.FinishReasonLength, ContentDelta: "", ReasoningContentDelta: "", ReasoningDetails: nil, ToolCallDeltas: nil, Usage: nil, Model: ""}, loom.ErrOutputTruncated},
		{"filtered", &loom.Chunk{FinishReason: loom.FinishReasonContentFilter, ContentDelta: "", ReasoningContentDelta: "", ReasoningDetails: nil, ToolCallDeltas: nil, Usage: nil, Model: ""}, loom.ErrContentFilter},
		{"tool_call", &loom.Chunk{ToolCallDeltas: []loom.ToolCallDelta{{ID: "bad", Name: "lookup", Index: 0, Arguments: ""}}, ContentDelta: "", ReasoningContentDelta: "", ReasoningDetails: nil, FinishReason: "", Usage: nil, Model: ""}, react.ErrToolCallInFinalPhase},
	} {
		t.Run("user_"+tc.name, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				// Given a final response with a partial answer followed by a protocol failure.
				model := &finalPhaseModel{frames: make(chan *loom.Chunk, 2), name: "", capabilities: loom.ModelCapabilities{StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}, responses: nil, errs: nil, requests: nil, finalRequests: nil}
				model.frames <- &loom.Chunk{ContentDelta: "partial", ReasoningContentDelta: "", ReasoningDetails: nil, ToolCallDeltas: nil, FinishReason: "", Usage: nil, Model: ""}
				model.frames <- tc.frame
				close(model.frames)
				turn, err := loom.Run(t.Context(), func(ctx context.Context, w loom.TurnWriter, _ []loom.Turn, _ loom.UserMessage) error {
					_, err := react.RunToFinalAnswer(ctx, w, react.Config{Model: model, Messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("task")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}}, Tools: loom.NewToolRegistry(), Reasoning: loom.Reasoning{Mode: loom.ReasoningModeDisabled, Effort: ""}, SensitiveFallback: nil, MaxSteps: 0, MaxToolRounds: 0, MaxToolCalls: 0, ToolCallLimits: nil, MaxConsecutiveRefusals: 0, SoftLandingPrompt: "", ToolPhaseEndedPrompt: "", SoftLandingReserve: 0, DeadlineSoftLandingPrompt: "", Purpose: "", CallModel: nil, PrepareModelCallContext: nil, ReserveTools: nil, ExecuteTools: nil, MaxTokens: nil, StepPolicies: nil, AfterToolsPolicies: nil, FinishPolicies: nil, TransformToolResults: nil, StableToolPrefix: false, PrefixToolCallPrompt: "", MaxPrefixToolCallRetries: 0, KeepFinalReasoning: false})
					return err
				}, loom.RunOptions{ConversationID: "failed-final", Sinks: nil, History: nil, Input: loom.UserMessage{Parts: nil, Source: "", Purpose: ""}, TurnIndex: 0, Metadata: nil, OnSinkErr: nil, StrictSink: false, CaptureContent: false, AgentName: "", SpanAttributes: nil})
				// Then the partial answer stays failed and cannot seal a successful turn.
				if !errors.Is(err, tc.want) || turn.Status != loom.TurnStatusFailed {
					t.Fatalf("turn=%+v err=%v", turn, err)
				}
				for _, item := range turn.Items {
					if item.Kind == loom.ItemKindFinalAnswer && item.Status == loom.ItemStatusCompleted {
						t.Fatal("partial answer was committed")
					}
				}
			})
		})
	}
}
