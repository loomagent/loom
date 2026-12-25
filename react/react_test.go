package react_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"reflect"
	"testing"
	"time"

	"github.com/loomagent/loom"
	"github.com/loomagent/loom/react"
)

type scriptedModel struct {
	name         string
	capabilities loom.ModelCapabilities
	responses    []*loom.ChatResponse
	errs         []error
	requests     []loom.ChatRequest
}

type modelContextKey struct{}

type contextCheckingModel struct {
	loom.ChatModel

	t     *testing.T
	calls []react.ModelCallInfo
}

func (m *contextCheckingModel) Stream(ctx context.Context, req loom.ChatRequest) (loom.Stream, error) {
	info, ok := ctx.Value(modelContextKey{}).(react.ModelCallInfo)
	if !ok {
		m.t.Fatal("provider did not receive the prepared call context")
	}
	if info.IsFinalStep && len(req.Tools) != 0 {
		m.t.Fatal("final context tagged before tools were removed")
	}
	m.calls = append(m.calls, info)
	return m.ChatModel.Stream(ctx, req)
}

type modelCallContextCase struct {
	name     string
	reason   string
	buffered bool
	custom   bool
}

func TestModelCallContextCoversDeliveryWithoutLeakingToPolicies(t *testing.T) {
	t.Parallel()
	for _, tc := range []modelCallContextCase{
		{name: "terminal", reason: "terminal_tool", buffered: false, custom: false},
		{name: "natural finish", reason: "natural_finish", buffered: false, custom: false},
		{name: "step limit", reason: "step_limit", buffered: false, custom: false},
		{name: "policy changes phase", reason: "policy", buffered: false, custom: false},
		{name: "no tools", reason: "no_tools", buffered: false, custom: false},
		{name: "custom research caller", reason: "terminal_tool", custom: true, buffered: false},
		{name: "buffered", buffered: true, reason: "", custom: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			checkModelCallContext(t, tc)
		})
	}
}

func checkModelCallContext(t *testing.T, tc modelCallContextCase) {
	t.Helper()
	first := &loom.ChatResponse{ToolCalls: []loom.ToolCall{{ID: "finish", Name: "finalize_answer", Arguments: `{}`}}, FinishReason: loom.FinishReasonToolCalls, Content: "", ReasoningContent: "", ReasoningDetails: nil, Usage: loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, Model: ""}
	if tc.reason == "natural_finish" || tc.buffered {
		first = &loom.ChatResponse{Content: "draft", FinishReason: loom.FinishReasonStop, ReasoningContent: "", ReasoningDetails: nil, ToolCalls: nil, Usage: loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, Model: ""}
	}
	responses := []*loom.ChatResponse{first, {Content: "answer", FinishReason: loom.FinishReasonStop, ReasoningContent: "", ReasoningDetails: nil, ToolCalls: nil, Usage: loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, Model: ""}}
	if tc.reason == "policy" || tc.reason == "no_tools" {
		responses = responses[1:]
	}
	model := &contextCheckingModel{t: t, ChatModel: &scriptedModel{responses: responses, name: "", capabilities: loom.ModelCapabilities{StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}, errs: nil, requests: nil}, calls: nil}
	calls := 0
	cfg := modelCallContextConfig(t, tc, model, &calls)
	_, err := loom.Run(t.Context(), func(ctx context.Context, w loom.TurnWriter, _ []loom.Turn, _ loom.UserMessage) error {
		if tc.buffered {
			result, err := react.Run(ctx, w, cfg)
			if err != nil {
				return err
			}
			return w.FinalAnswer(ctx, result.FinalContent)
		}
		_, err := react.RunToFinalAnswer(ctx, w, cfg)
		return err
	}, loom.RunOptions{ConversationID: tc.name, Sinks: nil, History: nil, Input: loom.UserMessage{Parts: nil, Source: "", Purpose: ""}, TurnIndex: 0, Metadata: nil, OnSinkErr: nil, StrictSink: false, CaptureContent: false, AgentName: "", SpanAttributes: nil})
	if err != nil {
		t.Fatal(err)
	}
	last := model.calls[len(model.calls)-1]
	if last.IsFinalStep == tc.buffered || last.FinalizationReason != tc.reason {
		t.Fatalf("final call metadata = %+v", last)
	}
	for i, call := range model.calls {
		if call.Step != uint64(i) || call.Purpose != fmt.Sprintf("test.step_%d", i+1) {
			t.Fatalf("call %d = %+v", i, call)
		}
	}
}

// modelCallContextConfig builds the agent config for a model-call-context
// case, tagging each provider call's context and checking policies never see it.
func modelCallContextConfig(t *testing.T, tc modelCallContextCase, model loom.ChatModel, calls *int) react.Config {
	t.Helper()
	cfg := react.Config{
		Model: model, Tools: loom.NewToolRegistry(terminalTool(calls)),
		Reasoning:            loom.Reasoning{Mode: loom.ReasoningModeDisabled, Effort: ""},
		Messages:             []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("task")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}},
		ToolPhaseEndedPrompt: "settled final instruction", Purpose: "test",
		PrepareModelCallContext: func(ctx context.Context, info react.ModelCallInfo) (context.Context, error) {
			return context.WithValue(ctx, modelContextKey{}, info), nil
		},
		StepPolicies: []react.StepPolicy{react.StepPolicyFunc(func(ctx context.Context, _ react.State, plan *react.StepPlan) error {
			if ctx.Value(modelContextKey{}) != nil {
				t.Fatal("request context leaked into a policy or later iteration")
			}
			if tc.reason == "policy" {
				plan.IsFinalStep = true
			}
			return nil
		})},
		SensitiveFallback:      nil,
		MaxSteps:               0,
		MaxToolRounds:          0,
		MaxToolCalls:           0,
		ToolCallLimits:         nil,
		MaxConsecutiveRefusals: 0, MaxConsecutiveRepeatedCalls: 0,
		SoftLandingPrompt:         "",
		SoftLandingReserve:        0,
		DeadlineSoftLandingPrompt: "",
		CallModel:                 nil,
		ReserveTools:              nil,
		ExecuteTools:              nil,
		MaxTokens:                 nil,
		AfterToolsPolicies:        nil,
		FinishPolicies:            nil,
		TransformToolResults:      nil, StableToolPrefix: false, PrefixToolCallPrompt: "", MaxPrefixToolCallRetries: 0, EmptyAnswerPrompt: "",
	}
	if tc.reason == "no_tools" {
		cfg.Tools = loom.NewToolRegistry()
	}
	if tc.reason == "step_limit" {
		cfg.MaxSteps = 1
		cfg.Tools = loom.NewToolRegistry(loom.NewArgsTool(loom.MustArgsContract("finalize_answer"), "lookup", time.Minute, func(context.Context, loom.Args) (string, error) { return "evidence", nil }))
	}
	if tc.custom {
		cfg.CallModel = func(ctx context.Context, w loom.Writer, _ react.State, purpose string, model loom.ChatModel, req loom.ChatRequest) (*loom.ChatResponse, error) {
			return loom.StreamLLMToStep(ctx, w, purpose, model, req)
		}
	}
	return cfg
}

func TestModelCallContextAdmissionFailurePreventsProviderCall(t *testing.T) {
	t.Parallel()
	denied := errors.New("admission denied")
	for _, tc := range []struct {
		name string
		err  error
	}{
		{name: "rejected", err: denied},
		{name: "nil context", err: nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			model := &scriptedModel{name: "", capabilities: loom.ModelCapabilities{StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}, responses: nil, errs: nil, requests: nil}
			_, err := loom.Run(t.Context(), func(ctx context.Context, w loom.TurnWriter, _ []loom.Turn, _ loom.UserMessage) error {
				_, err := react.RunToFinalAnswer(ctx, w, react.Config{
					Model: model, Messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("task")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}},
					Tools:                   loom.NewToolRegistry(),
					Reasoning:               loom.Reasoning{Mode: loom.ReasoningModeDisabled, Effort: ""},
					PrepareModelCallContext: func(context.Context, react.ModelCallInfo) (context.Context, error) { return nil, tc.err },
					SensitiveFallback:       nil,
					MaxSteps:                0,
					MaxToolRounds:           0,
					MaxToolCalls:            0,
					ToolCallLimits:          nil,
					MaxConsecutiveRefusals:  0, MaxConsecutiveRepeatedCalls: 0,
					SoftLandingPrompt:         "",
					ToolPhaseEndedPrompt:      "",
					SoftLandingReserve:        0,
					DeadlineSoftLandingPrompt: "",
					Purpose:                   "",
					CallModel:                 nil,
					ReserveTools:              nil,
					ExecuteTools:              nil,
					MaxTokens:                 nil,
					StepPolicies:              nil,
					AfterToolsPolicies:        nil,
					FinishPolicies:            nil,
					TransformToolResults:      nil, StableToolPrefix: false, PrefixToolCallPrompt: "", MaxPrefixToolCallRetries: 0, EmptyAnswerPrompt: "",
				})
				return err
			}, loom.RunOptions{ConversationID: tc.name, Sinks: nil, History: nil, Input: loom.UserMessage{Parts: nil, Source: "", Purpose: ""}, TurnIndex: 0, Metadata: nil, OnSinkErr: nil, StrictSink: false, CaptureContent: false, AgentName: "", SpanAttributes: nil})
			if err == nil || tc.err != nil && !errors.Is(err, tc.err) || len(model.requests) != 0 {
				t.Fatalf("error=%v provider calls=%d", err, len(model.requests))
			}
		})
	}
}

func (m *scriptedModel) Name() string {
	if m.name != "" {
		return m.name
	}
	return "test/model"
}
func (m *scriptedModel) Capabilities() loom.ModelCapabilities {
	return m.capabilities
}
func (m *scriptedModel) Chat(context.Context, loom.ChatRequest) (*loom.ChatResponse, error) {
	return nil, errors.New("unexpected Chat call")
}
func (m *scriptedModel) Stream(_ context.Context, req loom.ChatRequest) (loom.Stream, error) {
	m.requests = append(m.requests, req)
	if len(m.errs) > 0 {
		err := m.errs[0]
		m.errs = m.errs[1:]
		return nil, err
	}
	if len(m.responses) == 0 {
		return nil, errors.New("no scripted response")
	}
	response := m.responses[0]
	m.responses = m.responses[1:]
	chunk := &loom.Chunk{
		ContentDelta:          response.Content,
		ReasoningContentDelta: response.ReasoningContent,
		FinishReason:          response.FinishReason,
		Usage:                 &response.Usage,
		Model:                 response.Model,
		ReasoningDetails:      nil,
		ToolCallDeltas:        nil,
	}
	for i, call := range response.ToolCalls {
		chunk.ToolCallDeltas = append(chunk.ToolCallDeltas, loom.ToolCallDelta{Index: i, ID: call.ID, Name: call.Name, Arguments: call.Arguments})
	}
	return &sliceStream{chunks: []*loom.Chunk{chunk}}, nil
}

func TestRunSensitiveFallbackRetriesRejectedRequest(t *testing.T) {
	t.Parallel()

	primary := &scriptedModel{name: "primary", errs: []error{fmt.Errorf("provider rejected: %w", loom.ErrSensitiveContentRisk)}, capabilities: loom.ModelCapabilities{StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}, responses: nil, requests: nil}
	fallback := &scriptedModel{name: "fallback", responses: []*loom.ChatResponse{{Content: "safe answer", FinishReason: loom.FinishReasonStop, ReasoningContent: "", ReasoningDetails: nil, ToolCalls: nil, Usage: loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, Model: ""}}, capabilities: loom.ModelCapabilities{StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}, errs: nil, requests: nil}

	var result *react.Result
	_, err := loom.Run(t.Context(), func(ctx context.Context, w loom.TurnWriter, _ []loom.Turn, _ loom.UserMessage) error {
		var runErr error
		result, runErr = react.Run(ctx, w, react.Config{Messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("test task")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}},
			Model: primary,
			Tools: loom.NewToolRegistry(),
			SensitiveFallback: &react.SensitiveFallbackConfig{
				Model: fallback, PrimaryModelID: "primary-route", FallbackModelID: "fallback-route",
			},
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
			FinishPolicies:            nil,
			TransformToolResults:      nil, StableToolPrefix: false, PrefixToolCallPrompt: "", MaxPrefixToolCallRetries: 0, EmptyAnswerPrompt: "",
		})
		if runErr != nil {
			return runErr
		}
		return w.FinalAnswer(ctx, result.FinalContent)
	}, loom.RunOptions{ConversationID: "sensitive-error", Sinks: nil, History: nil, Input: loom.UserMessage{Parts: nil, Source: "", Purpose: ""}, TurnIndex: 0, Metadata: nil, OnSinkErr: nil, StrictSink: false, CaptureContent: false, AgentName: "", SpanAttributes: nil})
	if err != nil {
		t.Fatal(err)
	}
	if result.FinalContent != "safe answer" || len(primary.requests) != 1 || len(fallback.requests) != 1 {
		t.Fatalf("result=%+v primary calls=%d fallback calls=%d", result, len(primary.requests), len(fallback.requests))
	}
	if !reflect.DeepEqual(fallback.requests[0], primary.requests[0]) {
		t.Fatalf("fallback did not retry the same request: primary=%+v fallback=%+v", primary.requests[0], fallback.requests[0])
	}
}

func TestRunSensitiveFallbackRetriesContentFilterResponse(t *testing.T) {
	t.Parallel()

	primary := &scriptedModel{name: "primary", responses: []*loom.ChatResponse{{
		FinishReason:     loom.FinishReasonContentFilter,
		Usage:            loom.Usage{PromptTokens: 7, CompletionTokens: 1, TotalTokens: 8, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false},
		Content:          "",
		ReasoningContent: "",
		ReasoningDetails: nil,
		ToolCalls:        nil,
		Model:            "",
	}}, capabilities: loom.ModelCapabilities{StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}, errs: nil, requests: nil}
	fallback := &scriptedModel{name: "fallback", responses: []*loom.ChatResponse{{
		Content:          "safe answer",
		FinishReason:     loom.FinishReasonStop,
		Usage:            loom.Usage{PromptTokens: 9, CompletionTokens: 2, TotalTokens: 11, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false},
		ReasoningContent: "",
		ReasoningDetails: nil,
		ToolCalls:        nil,
		Model:            "",
	}}, capabilities: loom.ModelCapabilities{StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}, errs: nil, requests: nil}

	turn, err := loom.Run(t.Context(), func(ctx context.Context, w loom.TurnWriter, _ []loom.Turn, _ loom.UserMessage) error {
		result, runErr := react.Run(ctx, w, react.Config{Messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("test task")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}},
			Model: primary,
			Tools: loom.NewToolRegistry(),
			SensitiveFallback: &react.SensitiveFallbackConfig{
				Model: fallback, PrimaryModelID: "primary-route", FallbackModelID: "fallback-route",
			},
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
			FinishPolicies:            nil,
			TransformToolResults:      nil, StableToolPrefix: false, PrefixToolCallPrompt: "", MaxPrefixToolCallRetries: 0, EmptyAnswerPrompt: "",
		})
		if runErr != nil {
			return runErr
		}
		return w.FinalAnswer(ctx, result.FinalContent)
	}, loom.RunOptions{ConversationID: "content-filter", Sinks: nil, History: nil, Input: loom.UserMessage{Parts: nil, Source: "", Purpose: ""}, TurnIndex: 0, Metadata: nil, OnSinkErr: nil, StrictSink: false, CaptureContent: false, AgentName: "", SpanAttributes: nil})
	if err != nil {
		t.Fatal(err)
	}
	if len(primary.requests) != 1 || len(fallback.requests) != 1 {
		t.Fatalf("primary calls=%d fallback calls=%d", len(primary.requests), len(fallback.requests))
	}
	if turn.Usage.PromptTokens != 16 || turn.Usage.CompletionTokens != 3 || turn.Usage.TotalTokens != 19 {
		t.Fatalf("paid fallback usage lost: %+v", turn.Usage)
	}
}

func TestRunSensitiveFallbackSkipsSameConfiguredModelID(t *testing.T) {
	t.Parallel()

	primary := &scriptedModel{name: "primary", responses: []*loom.ChatResponse{{FinishReason: loom.FinishReasonContentFilter, Content: "", ReasoningContent: "", ReasoningDetails: nil, ToolCalls: nil, Usage: loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, Model: ""}}, capabilities: loom.ModelCapabilities{StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}, errs: nil, requests: nil}
	fallback := &scriptedModel{name: "fallback", responses: []*loom.ChatResponse{{Content: "must not run", FinishReason: loom.FinishReasonStop, ReasoningContent: "", ReasoningDetails: nil, ToolCalls: nil, Usage: loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, Model: ""}}, capabilities: loom.ModelCapabilities{StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}, errs: nil, requests: nil}

	_, err := loom.Run(t.Context(), func(ctx context.Context, w loom.TurnWriter, _ []loom.Turn, _ loom.UserMessage) error {
		_, runErr := react.Run(ctx, w, react.Config{Messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("test task")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}},
			Model: primary,
			Tools: loom.NewToolRegistry(),
			SensitiveFallback: &react.SensitiveFallbackConfig{
				Model: fallback, PrimaryModelID: "same-route", FallbackModelID: "same-route",
			},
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
			FinishPolicies:            nil,
			TransformToolResults:      nil, StableToolPrefix: false, PrefixToolCallPrompt: "", MaxPrefixToolCallRetries: 0, EmptyAnswerPrompt: "",
		})
		return runErr
	}, loom.RunOptions{ConversationID: "same-model", Sinks: nil, History: nil, Input: loom.UserMessage{Parts: nil, Source: "", Purpose: ""}, TurnIndex: 0, Metadata: nil, OnSinkErr: nil, StrictSink: false, CaptureContent: false, AgentName: "", SpanAttributes: nil})
	if !errors.Is(err, loom.ErrContentFilter) {
		t.Fatalf("error=%v, want ErrContentFilter", err)
	}
	if len(fallback.requests) != 0 {
		t.Fatalf("fallback calls=%d, want 0", len(fallback.requests))
	}
}

type sliceStream struct {
	chunks []*loom.Chunk
}

func (s *sliceStream) Recv() (*loom.Chunk, error) {
	if len(s.chunks) == 0 {
		return nil, io.EOF
	}
	chunk := s.chunks[0]
	s.chunks = s.chunks[1:]
	return chunk, nil
}
func (*sliceStream) Close() error { return nil }

func TestRunExecutesToolsAndFinishes(t *testing.T) {
	t.Parallel()

	model := &scriptedModel{responses: []*loom.ChatResponse{
		{ToolCalls: []loom.ToolCall{{ID: "call-1", Name: "echo", Arguments: `{"text":"hello"}`}}, FinishReason: loom.FinishReasonToolCalls, Content: "", ReasoningContent: "", ReasoningDetails: nil, Usage: loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, Model: ""},
		{Content: "done", FinishReason: loom.FinishReasonStop, ReasoningContent: "", ReasoningDetails: nil, ToolCalls: nil, Usage: loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, Model: ""},
	}, name: "", capabilities: loom.ModelCapabilities{StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}, errs: nil, requests: nil}
	text := loom.String("text").Required().Desc("Text to echo.")
	tools := loom.NewToolRegistry(loom.NewArgsTool(loom.MustArgsContract("echo", text), "echo", time.Minute, func(_ context.Context, args loom.Args) (string, error) {
		return `{"text":"` + text.Get(args) + `"}`, nil
	}))

	var result *react.Result
	turn, err := loom.Run(t.Context(), func(ctx context.Context, w loom.TurnWriter, _ []loom.Turn, _ loom.UserMessage) error {
		var runErr error
		result, runErr = react.Run(ctx, w, react.Config{Model: model, Tools: tools, Messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("go")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}}, SensitiveFallback: nil, Reasoning: loom.Reasoning{Mode: "", Effort: ""}, MaxSteps: 0, MaxToolRounds: 0, MaxToolCalls: 0, ToolCallLimits: nil, MaxConsecutiveRefusals: 0, MaxConsecutiveRepeatedCalls: 0, SoftLandingPrompt: "", ToolPhaseEndedPrompt: "", SoftLandingReserve: 0, DeadlineSoftLandingPrompt: "", Purpose: "", CallModel: nil, PrepareModelCallContext: nil, ReserveTools: nil, ExecuteTools: nil, MaxTokens: nil, StepPolicies: nil, AfterToolsPolicies: nil, FinishPolicies: nil, TransformToolResults: nil, StableToolPrefix: false, PrefixToolCallPrompt: "", MaxPrefixToolCallRetries: 0, EmptyAnswerPrompt: ""})
		if runErr != nil {
			return runErr
		}
		return w.FinalAnswer(ctx, result.FinalContent)
	}, loom.RunOptions{ConversationID: "test", Input: loom.TextUserMessage("go"), Sinks: nil, History: nil, TurnIndex: 0, Metadata: nil, OnSinkErr: nil, StrictSink: false, CaptureContent: false, AgentName: "", SpanAttributes: nil})
	if err != nil {
		t.Fatal(err)
	}
	if turn.Status != loom.TurnStatusCompleted || result.FinalContent != "done" || result.Steps != 2 {
		t.Fatalf("turn=%+v result=%+v", turn, result)
	}
	if len(result.Messages) != 4 || result.Messages[2].Role != loom.RoleTool {
		t.Fatalf("messages = %+v", result.Messages)
	}
}

func TestRunSoftLandingDisablesTools(t *testing.T) {
	t.Parallel()

	model := &scriptedModel{responses: []*loom.ChatResponse{
		{ToolCalls: []loom.ToolCall{{ID: "call-1", Name: "echo", Arguments: `{}`}}, FinishReason: loom.FinishReasonToolCalls, Content: "", ReasoningContent: "", ReasoningDetails: nil, Usage: loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, Model: ""},
		{Content: "landed", FinishReason: loom.FinishReasonStop, ReasoningContent: "", ReasoningDetails: nil, ToolCalls: nil, Usage: loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, Model: ""},
	}, name: "", capabilities: loom.ModelCapabilities{StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}, errs: nil, requests: nil}
	tools := loom.NewToolRegistry(loom.NewArgsTool(loom.MustArgsContract("echo"), "echo", time.Minute, func(context.Context, loom.Args) (string, error) { return "ok", nil }))

	var result *react.Result
	_, err := loom.Run(t.Context(), func(ctx context.Context, w loom.TurnWriter, _ []loom.Turn, _ loom.UserMessage) error {
		var runErr error
		result, runErr = react.Run(ctx, w, react.Config{Messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("test task")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}}, Model: model, Tools: tools, MaxSteps: 1, SoftLandingPrompt: "finish now", SensitiveFallback: nil, Reasoning: loom.Reasoning{Mode: "", Effort: ""}, MaxToolRounds: 0, MaxToolCalls: 0, ToolCallLimits: nil, MaxConsecutiveRefusals: 0, MaxConsecutiveRepeatedCalls: 0, ToolPhaseEndedPrompt: "", SoftLandingReserve: 0, DeadlineSoftLandingPrompt: "", Purpose: "", CallModel: nil, PrepareModelCallContext: nil, ReserveTools: nil, ExecuteTools: nil, MaxTokens: nil, StepPolicies: nil, AfterToolsPolicies: nil, FinishPolicies: nil, TransformToolResults: nil, StableToolPrefix: false, PrefixToolCallPrompt: "", MaxPrefixToolCallRetries: 0, EmptyAnswerPrompt: ""})
		if runErr != nil {
			return runErr
		}
		return w.FinalAnswer(ctx, result.FinalContent)
	}, loom.RunOptions{ConversationID: "test", Input: loom.TextUserMessage("go"), Sinks: nil, History: nil, TurnIndex: 0, Metadata: nil, OnSinkErr: nil, StrictSink: false, CaptureContent: false, AgentName: "", SpanAttributes: nil})
	if err != nil {
		t.Fatal(err)
	}
	if !result.SoftLanded || result.FinalContent != "landed" {
		t.Fatalf("result = %+v", result)
	}
	if len(model.requests) != 2 || len(model.requests[1].Tools) != 0 || model.requests[1].ToolChoice == nil || model.requests[1].ToolChoice.Mode != loom.ToolChoiceNone {
		t.Fatalf("final request = %+v", model.requests[1])
	}
}

func TestRunSoftLandsBeforeDeadlineReserve(t *testing.T) {
	t.Parallel()

	model := &scriptedModel{responses: []*loom.ChatResponse{{Content: "landed", FinishReason: loom.FinishReasonStop, ReasoningContent: "", ReasoningDetails: nil, ToolCalls: nil, Usage: loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, Model: ""}}, name: "", capabilities: loom.ModelCapabilities{StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}, errs: nil, requests: nil}
	tools := loom.NewToolRegistry(loom.NewArgsTool(loom.MustArgsContract("echo"), "echo", time.Minute, func(context.Context, loom.Args) (string, error) { return "ok", nil }))
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()

	var result *react.Result
	_, err := loom.Run(ctx, func(ctx context.Context, w loom.TurnWriter, _ []loom.Turn, _ loom.UserMessage) error {
		var runErr error
		result, runErr = react.Run(ctx, w, react.Config{Messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("test task")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}},
			Model:                     model,
			Tools:                     tools,
			SoftLandingReserve:        2 * time.Minute,
			SoftLandingPrompt:         "loop limit",
			DeadlineSoftLandingPrompt: "deadline near",
			SensitiveFallback:         nil,
			Reasoning:                 loom.Reasoning{Mode: "", Effort: ""},
			MaxSteps:                  0,
			MaxToolRounds:             0,
			MaxToolCalls:              0,
			ToolCallLimits:            nil,
			MaxConsecutiveRefusals:    0, MaxConsecutiveRepeatedCalls: 0,
			ToolPhaseEndedPrompt:    "",
			Purpose:                 "",
			CallModel:               nil,
			PrepareModelCallContext: nil,
			ReserveTools:            nil,
			ExecuteTools:            nil,
			MaxTokens:               nil,
			StepPolicies:            nil,
			AfterToolsPolicies:      nil,
			FinishPolicies:          nil,
			TransformToolResults:    nil, StableToolPrefix: false, PrefixToolCallPrompt: "", MaxPrefixToolCallRetries: 0, EmptyAnswerPrompt: "",
		})
		if runErr != nil {
			return runErr
		}
		return w.FinalAnswer(ctx, result.FinalContent)
	}, loom.RunOptions{ConversationID: "deadline-reserve", Sinks: nil, History: nil, Input: loom.UserMessage{Parts: nil, Source: "", Purpose: ""}, TurnIndex: 0, Metadata: nil, OnSinkErr: nil, StrictSink: false, CaptureContent: false, AgentName: "", SpanAttributes: nil})
	if err != nil {
		t.Fatal(err)
	}
	if !result.SoftLanded || len(model.requests) != 1 || len(model.requests[0].Tools) != 0 {
		t.Fatalf("result=%+v request=%+v", result, model.requests)
	}
	messages := model.requests[0].Messages
	if len(messages) != 2 || loom.TextOf(messages[1].Parts) != "deadline near" {
		t.Fatalf("deadline prompt=%+v", messages)
	}
}

func TestRunFinishPolicyContinues(t *testing.T) {
	t.Parallel()

	model := &scriptedModel{responses: []*loom.ChatResponse{
		{Content: "too early", FinishReason: loom.FinishReasonStop, ReasoningContent: "", ReasoningDetails: nil, ToolCalls: nil, Usage: loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, Model: ""},
		{Content: "finished", FinishReason: loom.FinishReasonStop, ReasoningContent: "", ReasoningDetails: nil, ToolCalls: nil, Usage: loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, Model: ""},
	}, name: "", capabilities: loom.ModelCapabilities{StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}, errs: nil, requests: nil}
	called := false
	policy := react.FinishPolicyFunc(func(_ context.Context, _ react.State, _ *loom.ChatResponse) (react.FinishDecision, error) {
		if called {
			return react.FinishDecision{}, nil
		}
		called = true
		return react.FinishDecision{Continue: true, Instruction: "review again"}, nil
	})

	var result *react.Result
	_, err := loom.Run(t.Context(), func(ctx context.Context, w loom.TurnWriter, _ []loom.Turn, _ loom.UserMessage) error {
		var runErr error
		result, runErr = react.Run(ctx, w, react.Config{Messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("test task")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}}, Model: model, Tools: loom.NewToolRegistry(), FinishPolicies: []react.FinishPolicy{policy}, SensitiveFallback: nil, Reasoning: loom.Reasoning{Mode: "", Effort: ""}, MaxSteps: 0, MaxToolRounds: 0, MaxToolCalls: 0, ToolCallLimits: nil, MaxConsecutiveRefusals: 0, MaxConsecutiveRepeatedCalls: 0, SoftLandingPrompt: "", ToolPhaseEndedPrompt: "", SoftLandingReserve: 0, DeadlineSoftLandingPrompt: "", Purpose: "", CallModel: nil, PrepareModelCallContext: nil, ReserveTools: nil, ExecuteTools: nil, MaxTokens: nil, StepPolicies: nil, AfterToolsPolicies: nil, TransformToolResults: nil, StableToolPrefix: false, PrefixToolCallPrompt: "", MaxPrefixToolCallRetries: 0, EmptyAnswerPrompt: ""})
		if runErr != nil {
			return runErr
		}
		return w.FinalAnswer(ctx, result.FinalContent)
	}, loom.RunOptions{ConversationID: "test", Input: loom.TextUserMessage("go"), Sinks: nil, History: nil, TurnIndex: 0, Metadata: nil, OnSinkErr: nil, StrictSink: false, CaptureContent: false, AgentName: "", SpanAttributes: nil})
	if err != nil {
		t.Fatal(err)
	}
	if result.FinalContent != "finished" || result.Steps != 2 {
		t.Fatalf("result = %+v", result)
	}
	if len(model.requests) != 2 || len(model.requests[1].Messages) != 3 || loom.TextOf(model.requests[1].Messages[2].Parts) != "review again" {
		t.Fatalf("second request = %+v", model.requests[1])
	}
}

func TestRunEnforcesPerToolLimitWithinOneResponse(t *testing.T) {
	t.Parallel()

	model := &scriptedModel{responses: []*loom.ChatResponse{
		{ToolCalls: []loom.ToolCall{
			{ID: "call-1", Name: "echo", Arguments: `{"n":1}`},
			{ID: "call-2", Name: "echo", Arguments: `{"n":2}`},
		}, FinishReason: loom.FinishReasonToolCalls, Content: "", ReasoningContent: "", ReasoningDetails: nil, Usage: loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, Model: ""},
		{Content: "done", FinishReason: loom.FinishReasonStop, ReasoningContent: "", ReasoningDetails: nil, ToolCalls: nil, Usage: loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, Model: ""},
	}, name: "", capabilities: loom.ModelCapabilities{StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}, errs: nil, requests: nil}
	invocations := 0
	tools := loom.NewToolRegistry(loom.NewArgsTool(loom.MustArgsContract("echo",
		loom.Uint("n").Required().Desc("Number to echo."),
	), "echo", time.Minute, func(context.Context, loom.Args) (string, error) {
		invocations++
		return "ok", nil
	}, loom.WithBillable()))

	_, err := loom.Run(t.Context(), func(ctx context.Context, w loom.TurnWriter, _ []loom.Turn, _ loom.UserMessage) error {
		result, runErr := react.Run(ctx, w, react.Config{Messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("test task")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}}, Model: model, Tools: tools, ToolCallLimits: map[string]uint64{"echo": 1}, SensitiveFallback: nil, Reasoning: loom.Reasoning{Mode: "", Effort: ""}, MaxSteps: 0, MaxToolRounds: 0, MaxToolCalls: 0, MaxConsecutiveRefusals: 0, MaxConsecutiveRepeatedCalls: 0, SoftLandingPrompt: "", ToolPhaseEndedPrompt: "", SoftLandingReserve: 0, DeadlineSoftLandingPrompt: "", Purpose: "", CallModel: nil, PrepareModelCallContext: nil, ReserveTools: nil, ExecuteTools: nil, MaxTokens: nil, StepPolicies: nil, AfterToolsPolicies: nil, FinishPolicies: nil, TransformToolResults: nil, StableToolPrefix: false, PrefixToolCallPrompt: "", MaxPrefixToolCallRetries: 0, EmptyAnswerPrompt: ""})
		if runErr != nil {
			return runErr
		}
		return w.FinalAnswer(ctx, result.FinalContent)
	}, loom.RunOptions{ConversationID: "test", Input: loom.TextUserMessage("go"), Sinks: nil, History: nil, TurnIndex: 0, Metadata: nil, OnSinkErr: nil, StrictSink: false, CaptureContent: false, AgentName: "", SpanAttributes: nil})
	if err != nil {
		t.Fatal(err)
	}
	if invocations != 1 {
		t.Fatalf("invocations = %d, want 1", invocations)
	}
	secondRequest := model.requests[1]
	if len(secondRequest.Messages) != 4 || secondRequest.Messages[3].Role != loom.RoleTool || loom.TextOf(secondRequest.Messages[3].Parts) == "" {
		t.Fatalf("second request messages = %+v", secondRequest.Messages)
	}
}
