package modelprobe_test

import (
	"testing"
	"time"

	"github.com/loomagent/loom"
	"github.com/loomagent/loom/modelprobe"
)

func TestCompareConfirmedFields(t *testing.T) {
	t.Parallel()

	report := modelprobe.Report{
		Observed: modelprobe.ObservedCapabilities{
			Reasoning:                loom.ReasoningSupportToggleableDefaultOff, //nolint:staticcheck // a legacy observation must still compare as toggleable
			AcceptedReasoningEfforts: []loom.ReasoningEffort{loom.ReasoningEffortHigh, loom.ReasoningEffortLow},
			StructuredOutput:         loom.StructuredOutputJSONSchema,
			ReasoningObservedEfforts: nil,
		},
		Coverage:       modelprobe.Coverage{ReasoningSupport: true, AcceptedReasoningEfforts: true, StructuredOutput: true},
		TargetRef:      nil,
		StartedAt:      time.Time{},
		FinishedAt:     time.Time{},
		EffortCoverage: nil,
		SchemaVersion:  0,
		Model:          "",
		Checks:         nil,
	}
	declared := loom.ModelCapabilities{
		Reasoning:                      loom.ReasoningSupportAlwaysOn,
		ReasoningEfforts:               []loom.ReasoningEffort{loom.ReasoningEffortLow, loom.ReasoningEffortHigh},
		StructuredOutput:               loom.StructuredOutputJSONObject,
		ReasoningEffortsUnconfirmed:    false,
		OfficialDefaultReasoningEffort: "",
		MaxOutputTokens:                0,
		MaxContextTokens:               0,
		Vision:                         false,
	}
	got := modelprobe.Compare(declared, report)
	if len(got) != 2 || got[0].Field != "reasoning_support" || got[1].Field != "structured_output" {
		t.Fatalf("mismatches = %+v", got)
	}
}

func TestCompareDoesNotUpgradeHistoricalEffortCoverage(t *testing.T) {
	t.Parallel()

	r := modelprobe.Report{SchemaVersion: 1, Coverage: modelprobe.Coverage{AcceptedReasoningEfforts: true, ReasoningSupport: false, StructuredOutput: false}, Observed: modelprobe.ObservedCapabilities{AcceptedReasoningEfforts: []loom.ReasoningEffort{"low", "medium", "high", "max"}, ReasoningObservedEfforts: nil, Reasoning: "", StructuredOutput: ""}, TargetRef: nil, StartedAt: time.Time{}, FinishedAt: time.Time{}, EffortCoverage: nil, Model: "", Checks: nil}
	declared := loom.ModelCapabilities{ReasoningEfforts: []loom.ReasoningEffort{"minimal", "xhigh"}, StructuredOutput: "", Reasoning: "", ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}
	if got := modelprobe.Compare(declared, r); len(got) != 0 {
		t.Fatalf("legacy complete assumption: %+v", got)
	}
}
