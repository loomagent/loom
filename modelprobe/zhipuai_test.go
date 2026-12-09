package modelprobe_test

import (
	"testing"
	"time"

	"github.com/loomagent/loom"
	"github.com/loomagent/loom/modelprobe"
	"github.com/loomagent/loom/providers/zhipuai"
)

func TestZhipuProbeDoesNotInferDisabledFromMissingTelemetry(t *testing.T) {
	t.Parallel()

	for _, known := range []bool{false, true} {
		builder := &fakeBuilder{name: "zhipuai/glm-5.3", handler: func(loom.ModelCapabilities, loom.ChatRequest) (*loom.ChatResponse, error) {
			return &loom.ChatResponse{Content: "answer", FinishReason: loom.FinishReasonStop, Usage: loom.Usage{ReasoningTokensKnown: known, PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, TotalTokens: 0}, ReasoningContent: "", ReasoningDetails: nil, ToolCalls: nil, Model: ""}, nil
		}, capabilities: nil}
		report, err := modelprobe.Probe(t.Context(), builder, modelprobe.Options{ReasoningEfforts: []loom.ReasoningEffort{}, TargetRef: nil, PerCallTimeout: 0, DeclaredCapabilities: nil, DeclarationSource: "", DeclarationSourceURLs: nil, ErrorClassifier: nil})
		if err != nil {
			t.Fatal(err)
		}
		check := checkNamed(t, report, modelprobe.CheckReasoningDisable)
		if check.Outcome != modelprobe.OutcomeError {
			t.Fatalf("known=%t: %+v", known, check)
		}
	}
}
func TestZhipuProbeRejectsOnlyTestedCapability(t *testing.T) {
	t.Parallel()

	unsupported := func(error) modelprobe.ErrorDisposition { return modelprobe.ErrorUnsupported }
	for _, test := range []struct {
		name string
		err  *zhipuai.APIError
		want modelprobe.Outcome
	}{
		{modelprobe.CheckReasoningDisable, &zhipuai.APIError{StatusCode: 400, Code: "1210", Message: "thinking is unsupported", RequestID: "", Header: nil, Cause: nil}, modelprobe.OutcomeNegative},
		{modelprobe.CheckReasoningDefault, &zhipuai.APIError{StatusCode: 400, Code: "1210", Message: "thinking is unsupported", RequestID: "", Header: nil, Cause: nil}, modelprobe.OutcomeError},
		{modelprobe.CheckReasoningDisable, &zhipuai.APIError{StatusCode: 429, Code: "1113", Message: "insufficient balance", RequestID: "", Header: nil, Cause: nil}, modelprobe.OutcomeError},
		{modelprobe.CheckReasoningDisable, &zhipuai.APIError{StatusCode: 400, Code: "1210", Message: "temperature is unsupported", RequestID: "", Header: nil, Cause: nil}, modelprobe.OutcomeError},
	} {
		// Every reasoning request fails with the error; the check under test reports
		// how the probe read it.
		builder := &fakeBuilder{name: "zhipuai/glm-5.3", handler: func(_ loom.ModelCapabilities, request loom.ChatRequest) (*loom.ChatResponse, error) {
			if request.StructuredOutput != nil || request.ResponseFormat != "" {
				return &loom.ChatResponse{Content: `{"ok":true}`, FinishReason: loom.FinishReasonStop, ReasoningContent: "", ReasoningDetails: nil, ToolCalls: nil, Usage: loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, Model: ""}, nil
			}
			return nil, test.err
		}, capabilities: nil}
		report, err := modelprobe.Probe(t.Context(), builder, modelprobe.Options{ReasoningEfforts: []loom.ReasoningEffort{}, ErrorClassifier: unsupported, TargetRef: nil, PerCallTimeout: 0, DeclaredCapabilities: nil, DeclarationSource: "", DeclarationSourceURLs: nil})
		if err != nil {
			t.Fatal(err)
		}
		if got := checkNamed(t, report, test.name).Outcome; got != test.want {
			t.Fatalf("%+v: %s", test, got)
		}
	}
}
func TestCompareLegacyToggleable(t *testing.T) {
	t.Parallel()

	report := modelprobe.Report{Coverage: modelprobe.Coverage{ReasoningSupport: true, AcceptedReasoningEfforts: false, StructuredOutput: false}, Observed: modelprobe.ObservedCapabilities{Reasoning: loom.ReasoningSupportToggleable, ReasoningObservedEfforts: nil, AcceptedReasoningEfforts: nil, StructuredOutput: ""}, TargetRef: nil, StartedAt: time.Time{}, FinishedAt: time.Time{}, EffortCoverage: nil, SchemaVersion: 0, Model: "", Checks: nil}
	for _, legacy := range []loom.ReasoningSupport{loom.ReasoningSupportToggleableDefaultOn, loom.ReasoningSupportToggleableDefaultOff} { //nolint:staticcheck // the case under test: deprecated values kept for backwards compatibility
		if got := modelprobe.Compare(loom.ModelCapabilities{Reasoning: legacy, StructuredOutput: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}, report); len(got) != 0 {
			t.Fatalf("%s: %+v", legacy, got)
		}
	}
}
