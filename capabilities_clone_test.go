package loom_test

import (
	"reflect"
	"testing"

	"github.com/loomagent/loom"
)

func TestModelCapabilitiesClonePreservesDeclaration(t *testing.T) {
	t.Parallel()

	for _, test := range []struct {
		name string
		caps loom.ModelCapabilities
	}{
		{"unknown", loom.ModelCapabilities{StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}},
		{"explicit empty efforts", loom.ModelCapabilities{ReasoningEfforts: []loom.ReasoningEffort{}, StructuredOutput: "", Reasoning: "", ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}},
		{"complete declaration", loom.ModelCapabilities{
			Reasoning: loom.ReasoningSupportToggleable, ReasoningEfforts: []loom.ReasoningEffort{"high", "low"},
			ReasoningEffortsUnconfirmed: true, OfficialDefaultReasoningEffort: "high",
			StructuredOutput: loom.StructuredOutputJSONSchema, MaxContextTokens: 131072, MaxOutputTokens: 8192,
			Vision: false,
		}},
		{"diagnostic omit", loom.ReasoningProbeCapabilities(true)},
		{"diagnostic passthrough", loom.ReasoningProbeCapabilities(false)},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			cloned := test.caps.Clone()
			if !reflect.DeepEqual(test.caps, cloned) {
				t.Fatalf("clone changed declaration: got %+v, want %+v", cloned, test.caps)
			}
			if len(cloned.ReasoningEfforts) > 0 {
				cloned.ReasoningEfforts[0] = "max"
				if test.caps.ReasoningEfforts[0] != "high" {
					t.Fatal("clone mutation changed the original declaration")
				}
				test.caps.ReasoningEfforts[1] = "xhigh"
				if cloned.ReasoningEfforts[1] != "low" {
					t.Fatal("original mutation changed the clone")
				}
			}
		})
	}
}

func TestModelCapabilitiesClonePreservesUndeclaredEffortChecks(t *testing.T) {
	t.Parallel()

	for _, test := range []struct {
		name    string
		efforts []loom.ReasoningEffort
		wantErr bool
	}{
		{"nil passes through", nil, false},
		{"empty rejects unlisted effort", []loom.ReasoningEffort{}, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			caps := loom.ModelCapabilities{ReasoningEfforts: test.efforts, StructuredOutput: "", Reasoning: "", ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}.Clone()
			_, err := loom.ResolveReasoning(caps, loom.Reasoning{Mode: loom.ReasoningModeEnabled, Effort: "custom"})
			if (err != nil) != test.wantErr {
				t.Fatalf("nil/empty effort semantics changed: %v", err)
			}
		})
	}
}
