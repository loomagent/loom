package loom_test

import (
	"testing"

	"github.com/loomagent/loom"
)

func TestExactManualReasoningDeclaration(t *testing.T) {
	t.Parallel()

	caps := loom.ModelCapabilities{Reasoning: loom.ReasoningSupportToggleable, ReasoningEfforts: []loom.ReasoningEffort{"low", "high", "max", "Exact-Level"}, StructuredOutput: "", ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}
	for _, provider := range []string{"ark", "deepseek", "openrouter", "zhipuai"} {
		for _, effort := range caps.ReasoningEfforts {
			got, err := loom.ResolveModelReasoning(provider, "any-model", caps, loom.Reasoning{Mode: loom.ReasoningModeEnabled, Effort: effort})
			if err != nil || got.Effort != effort {
				t.Fatalf("%s %s: %+v %v", provider, effort, got, err)
			}
		}
		for _, r := range []loom.Reasoning{{Mode: loom.ReasoningModeEnabled, Effort: "medium"}, {Mode: loom.ReasoningModeEnabled, Effort: "exact-level"}, {Mode: loom.ReasoningModeEnabled, Effort: ""}, {Mode: loom.ReasoningModeDisabled, Effort: "high"}, {Effort: "high", Mode: ""}} {
			if _, err := loom.ResolveModelReasoning(provider, "any-model", caps, r); err == nil {
				t.Fatalf("accepted undeclared request %+v", r)
			}
		}
	}
	caps.ReasoningEffortsUnconfirmed = true
	if _, err := loom.ResolveReasoning(caps, loom.Reasoning{Mode: loom.ReasoningModeEnabled, Effort: "high"}); err == nil {
		t.Fatal("unconfirmed declaration enabled reasoning")
	}
	if _, err := loom.ResolveReasoning(caps, loom.Reasoning{Mode: loom.ReasoningModeDisabled, Effort: ""}); err != nil {
		t.Fatal(err)
	}
}
func TestDeclarationValidationDoesNotInferModelCapabilities(t *testing.T) {
	t.Parallel()

	for _, efforts := range [][]loom.ReasoningEffort{{"high", "high"}, {""}, {" high"}, {"a/b"}} {
		if err := loom.ValidateModelReasoningCapabilities("ark", "model", loom.ModelCapabilities{Reasoning: loom.ReasoningSupportToggleable, ReasoningEfforts: efforts, StructuredOutput: "", ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}); err == nil {
			t.Fatalf("accepted %v", efforts)
		}
	}
	if err := loom.ValidateModelReasoningCapabilities("ark", "doubao-seed-evolving", loom.ModelCapabilities{Reasoning: loom.ReasoningSupportToggleable, ReasoningEfforts: []loom.ReasoningEffort{"Custom"}, StructuredOutput: "", ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}); err != nil {
		t.Fatal(err)
	}
	if err := loom.ValidateModelReasoningCapabilities("ark", "model", loom.ModelCapabilities{Reasoning: loom.ReasoningSupportNone, ReasoningEfforts: []loom.ReasoningEffort{"high"}, StructuredOutput: "", ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}); err == nil {
		t.Fatal("non-reasoning model has efforts")
	}
}

func TestOfficialDefaultIsMetadataNotAnImplicitRequestChoice(t *testing.T) {
	t.Parallel()

	caps := loom.ModelCapabilities{Reasoning: loom.ReasoningSupportToggleable, ReasoningEfforts: []loom.ReasoningEffort{"minimal", "high"}, OfficialDefaultReasoningEffort: "high", StructuredOutput: "", ReasoningEffortsUnconfirmed: false, MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}
	if _, err := loom.ResolveModelReasoning("ark", "manual-model", caps, loom.Reasoning{Mode: loom.ReasoningModeEnabled, Effort: ""}); err == nil {
		t.Fatal("official default silently filled missing task effort")
	}
	resolved, err := loom.ResolveModelReasoning("ark", "manual-model", caps, loom.Reasoning{Mode: loom.ReasoningModeEnabled, Effort: "minimal"})
	if err != nil || resolved.Effort != "minimal" {
		t.Fatalf("explicit choice replaced: %+v %v", resolved, err)
	}
	caps.OfficialDefaultReasoningEffort = "medium"
	if validateModelReasoningCapabilitiesErr := loom.ValidateModelReasoningCapabilities("ark", "manual-model", caps); validateModelReasoningCapabilitiesErr == nil {
		t.Fatal("undeclared official default accepted")
	}
}
