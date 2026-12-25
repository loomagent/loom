package react_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/loomagent/loom"
	"github.com/loomagent/loom/react"
)

func emptyUsage() loom.Usage {
	return loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}
}

// A host scheduler that runs tools itself, concurrently and without going through
// ExecuteToolCalls, is still bound by every tool's per-call limit, because the
// limit lives in Tool.Invoke.
func TestUserHostSchedulerIsBoundByEachToolsLimit(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		// Given a stuck tool with a 20s limit and a healthy one.
		stuck := loom.NewTool("stuck", "Never answers.", nil, 20*time.Second, func(ctx context.Context, _ string) (string, error) {
			<-ctx.Done()
			return "", ctx.Err()
		})
		quick := loom.NewTool("quick", "Answers at once.", nil, time.Minute, func(context.Context, string) (string, error) {
			return `"evidence"`, nil
		})
		model := &scriptedModel{responses: []*loom.ChatResponse{
			{ToolCalls: []loom.ToolCall{{ID: "a", Name: "stuck", Arguments: "{}"}, {ID: "b", Name: "quick", Arguments: "{}"}}, FinishReason: loom.FinishReasonToolCalls, Content: "", ReasoningContent: "", ReasoningDetails: nil, Usage: emptyUsage(), Model: ""},
			{Content: "answer", FinishReason: loom.FinishReasonStop, ReasoningContent: "", ReasoningDetails: nil, ToolCalls: nil, Usage: emptyUsage(), Model: ""},
		}, name: "", capabilities: loom.ModelCapabilities{StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}, errs: nil, requests: nil}

		// When a host scheduler invokes the calls directly, in parallel.
		started := time.Now()
		var result *react.Result
		_, err := loom.Run(t.Context(), func(ctx context.Context, w loom.TurnWriter, _ []loom.Turn, _ loom.UserMessage) error {
			var runErr error
			result, runErr = react.Run(ctx, w, react.Config{
				Messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("task")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}},
				Model:    model, Tools: loom.NewToolRegistry(stuck, quick), ExecuteTools: invokeDirectly,
				Reasoning: loom.Reasoning{Mode: loom.ReasoningModeDisabled, Effort: ""}, SensitiveFallback: nil, MaxSteps: 0, MaxToolRounds: 0, MaxToolCalls: 0, ToolCallLimits: nil, MaxConsecutiveRefusals: 0, MaxConsecutiveRepeatedCalls: 0,
				SoftLandingPrompt: "", ToolPhaseEndedPrompt: "", SoftLandingReserve: 0, DeadlineSoftLandingPrompt: "", Purpose: "", CallModel: nil, PrepareModelCallContext: nil,
				ReserveTools: nil, MaxTokens: nil, StepPolicies: nil, AfterToolsPolicies: nil, FinishPolicies: nil, TransformToolResults: nil, StableToolPrefix: false, PrefixToolCallPrompt: "", MaxPrefixToolCallRetries: 0, EmptyAnswerPrompt: "",
			})
			if runErr != nil {
				return runErr
			}
			return w.FinalAnswer(ctx, result.FinalContent)
		}, loom.RunOptions{ConversationID: "host-timeout", Sinks: nil, History: nil, Input: loom.UserMessage{Parts: nil, Source: "", Purpose: ""}, TurnIndex: 0, Metadata: nil, OnSinkErr: nil, StrictSink: false, CaptureContent: false, AgentName: "", SpanAttributes: nil})

		// Then the batch ends at the stuck tool's limit, the model reads the timeout
		// next to the healthy result, and the run finishes normally.
		if err != nil || result == nil || result.FinalContent != "answer" {
			t.Fatalf("result = %+v, err = %v", result, err)
		}
		if elapsed := time.Since(started); elapsed != 20*time.Second {
			t.Fatalf("run took %s, want the stuck tool's 20s limit", elapsed)
		}
		assertTimeoutReachedModel(t, model.requests[1].Messages)
	})
}

// invokeDirectly is a host scheduler that calls Tool.Invoke itself, concurrently,
// without ExecuteToolCalls.
func invokeDirectly(ctx context.Context, _ loom.Writer, _ react.State, registry *loom.ToolRegistry, calls []loom.ToolCall) ([]loom.ToolExecResult, error) {
	results := make([]loom.ToolExecResult, len(calls))
	var wg sync.WaitGroup
	for i, call := range calls {
		tool, ok := registry.Lookup(call.Name)
		if !ok {
			return nil, errors.New("tool not visible")
		}
		wg.Go(func() {
			output, err := tool.Invoke(ctx, call.Arguments)
			if err != nil {
				output = err.Error()
			}
			results[i] = loom.ToolExecResult{Call: call, Output: output, Err: err}
		})
	}
	wg.Wait()
	return results, nil
}

// assertTimeoutReachedModel checks that the model's next request carries the
// stuck call's timeout and the healthy call's result.
func assertTimeoutReachedModel(t *testing.T, messages []loom.Message) {
	t.Helper()
	var sawTimeout, sawEvidence bool
	for _, message := range messages {
		if message.Role != loom.RoleTool {
			continue
		}
		text := loom.TextOf(message.Parts)
		sawTimeout = sawTimeout || message.ToolCallID == "a" && strings.Contains(text, `tool "stuck" did not finish within its per-call limit of 20s`)
		sawEvidence = sawEvidence || message.ToolCallID == "b" && text == `"evidence"`
	}
	if !sawTimeout || !sawEvidence {
		t.Fatalf("second request = %+v", messages)
	}
}
