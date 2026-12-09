package loom_test

import (
	"strings"
	"testing"

	"github.com/loomagent/loom"
)

// TestResolveReasoningMatrix covers the whole ResolveReasoning matrix: every
// combination of capability and request.
func TestResolveReasoningMatrix(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		caps    loom.ReasoningSupport
		mode    loom.ReasoningMode
		effort  loom.ReasoningEffort
		want    loom.ReasoningSend
		wantErr string // non-empty = an error whose message contains this substring
	}{
		// ===== Mode is required: every zero value fails =====
		{name: "undeclared Mode x none", caps: loom.ReasoningSupportNone, mode: "", wantErr: "is required", effort: "", want: ""},
		{name: "undeclared Mode x always_on", caps: loom.ReasoningSupportAlwaysOn, mode: "", wantErr: "is required", effort: "", want: ""},
		{name: "undeclared Mode x toggleable_on", caps: loom.ReasoningSupportToggleableDefaultOn, mode: "", wantErr: "is required", effort: "", want: ""},
		{name: "undeclared Mode x undeclared capability", caps: "", mode: "", wantErr: "is required", effort: "", want: ""},

		// ===== the Enabled row =====
		{name: "Enabled x none", caps: loom.ReasoningSupportNone, mode: loom.ReasoningModeEnabled, wantErr: "supports no reasoning", effort: "", want: ""},
		{name: "Enabled x always_on", caps: loom.ReasoningSupportAlwaysOn, mode: loom.ReasoningModeEnabled, want: loom.ReasoningSendEnabled, effort: "", wantErr: ""},
		{name: "Enabled x toggleable_on", caps: loom.ReasoningSupportToggleableDefaultOn, mode: loom.ReasoningModeEnabled, want: loom.ReasoningSendEnabled, effort: "", wantErr: ""},
		{name: "Enabled x toggleable_off", caps: loom.ReasoningSupportToggleableDefaultOff, mode: loom.ReasoningModeEnabled, want: loom.ReasoningSendEnabled, effort: "", wantErr: ""},
		{name: "Enabled x undeclared capability passes through", caps: "", mode: loom.ReasoningModeEnabled, want: loom.ReasoningSendEnabled, effort: "", wantErr: ""},

		// ===== the Disabled row =====
		{name: "Disabled x none sends nothing", caps: loom.ReasoningSupportNone, mode: loom.ReasoningModeDisabled, want: loom.ReasoningSendOmit, effort: "", wantErr: ""},
		{name: "Disabled x always_on", caps: loom.ReasoningSupportAlwaysOn, mode: loom.ReasoningModeDisabled, wantErr: "cannot turn reasoning off", effort: "", want: ""},
		{name: "Disabled x toggleable_on", caps: loom.ReasoningSupportToggleableDefaultOn, mode: loom.ReasoningModeDisabled, want: loom.ReasoningSendDisabled, effort: "", wantErr: ""},
		{name: "Disabled x toggleable_off", caps: loom.ReasoningSupportToggleableDefaultOff, mode: loom.ReasoningModeDisabled, want: loom.ReasoningSendDisabled, effort: "", wantErr: ""},
		{name: "Disabled x undeclared capability passes through", caps: "", mode: loom.ReasoningModeDisabled, want: loom.ReasoningSendDisabled, effort: "", wantErr: ""},

		// ===== invalid values =====
		{name: "unknown Mode", caps: "", mode: "auto", wantErr: "unknown Reasoning.Mode", effort: "", want: ""},
		{name: "unknown Effort", caps: "", mode: loom.ReasoningModeEnabled, effort: "bad effort", wantErr: "invalid Reasoning.Effort", want: ""},

		// ===== the Effort cross-check =====
		{name: "Disabled with an Effort contradicts itself", caps: loom.ReasoningSupportToggleableDefaultOn, mode: loom.ReasoningModeDisabled, effort: loom.ReasoningEffortHigh, wantErr: "contradicts", want: ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, err := loom.ResolveReasoning(
				loom.ModelCapabilities{Reasoning: tt.caps, StructuredOutput: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false},
				loom.Reasoning{Mode: tt.mode, Effort: tt.effort},
			)
			if tt.wantErr != "" {
				if err == nil {
					t.Fatalf("expected an error containing %q, got %+v", tt.wantErr, got)
				}
				if !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("error %q does not contain %q", err.Error(), tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("expected success, got %v", err)
			}
			if got.Send != tt.want {
				t.Fatalf("Send = %q, want %q", got.Send, tt.want)
			}
		})
	}
}

// TestResolveReasoningEfforts covers the capability check on reasoning efforts.
func TestResolveReasoningEfforts(t *testing.T) {
	t.Parallel()

	capsWithEfforts := loom.ModelCapabilities{
		Reasoning:                      loom.ReasoningSupportToggleableDefaultOn,
		ReasoningEfforts:               []loom.ReasoningEffort{loom.ReasoningEffortHigh, loom.ReasoningEffortMax},
		StructuredOutput:               "",
		ReasoningEffortsUnconfirmed:    false,
		OfficialDefaultReasoningEffort: "",
		MaxOutputTokens:                0,
		MaxContextTokens:               0,
		Vision:                         false,
	}
	capsNoEfforts := loom.ModelCapabilities{
		Reasoning:                      loom.ReasoningSupportToggleableDefaultOn,
		StructuredOutput:               "",
		ReasoningEfforts:               nil,
		ReasoningEffortsUnconfirmed:    false,
		OfficialDefaultReasoningEffort: "",
		MaxOutputTokens:                0,
		MaxContextTokens:               0,
		Vision:                         false,
	}

	t.Run("an effort in the declared list", func(t *testing.T) {
		t.Parallel()

		got, err := loom.ResolveReasoning(capsWithEfforts, loom.Reasoning{Mode: loom.ReasoningModeEnabled, Effort: loom.ReasoningEffortHigh})
		if err != nil {
			t.Fatalf("expected success, got %v", err)
		}
		if got.Effort != loom.ReasoningEffortHigh {
			t.Fatalf("Effort = %q, want high", got.Effort)
		}
	})

	t.Run("an effort outside the list fails", func(t *testing.T) {
		t.Parallel()

		onlyHigh := loom.ModelCapabilities{
			Reasoning:                      loom.ReasoningSupportToggleableDefaultOn,
			ReasoningEfforts:               []loom.ReasoningEffort{loom.ReasoningEffortHigh},
			StructuredOutput:               "",
			ReasoningEffortsUnconfirmed:    false,
			OfficialDefaultReasoningEffort: "",
			MaxOutputTokens:                0,
			MaxContextTokens:               0,
			Vision:                         false,
		}
		_, err := loom.ResolveReasoning(onlyHigh, loom.Reasoning{Mode: loom.ReasoningModeEnabled, Effort: loom.ReasoningEffortMax})
		if err == nil || !strings.Contains(err.Error(), "does not support reasoning effort") {
			t.Fatalf("expected an out-of-range effort to fail, got %v", err)
		}
	})

	t.Run("doubao accepts low and medium", func(t *testing.T) {
		t.Parallel()
		checkDoubaoReasoningEfforts(t)
	})

	t.Run("a declared model without efforts rejects an invented one", func(t *testing.T) {
		t.Parallel()

		if _, err := loom.ResolveReasoning(capsNoEfforts, loom.Reasoning{Mode: loom.ReasoningModeEnabled, Effort: loom.ReasoningEffortMax}); err == nil {
			t.Fatal("must reject effort on a model declared without effort selection")
		}
	})

	t.Run("declared efforts must be selected explicitly", func(t *testing.T) {
		t.Parallel()

		if _, err := loom.ResolveReasoning(capsWithEfforts, loom.Reasoning{Mode: loom.ReasoningModeEnabled, Effort: ""}); err == nil {
			t.Fatal("missing effort must fail")
		}
	})
	t.Run("an undeclared probe capability may omit the effort", func(t *testing.T) {
		t.Parallel()

		if _, err := loom.ResolveReasoning(loom.ModelCapabilities{StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}, loom.Reasoning{Mode: loom.ReasoningModeEnabled, Effort: ""}); err != nil {
			t.Fatal(err)
		}
	})
}

// checkDoubaoReasoningEfforts checks that doubao's declared efforts resolve
// unchanged while deepseek's max stays out of range.
func checkDoubaoReasoningEfforts(t *testing.T) {
	t.Helper()
	doubao := loom.ModelCapabilities{
		Reasoning:                      loom.ReasoningSupportToggleableDefaultOn,
		ReasoningEfforts:               []loom.ReasoningEffort{loom.ReasoningEffortLow, loom.ReasoningEffortMedium, loom.ReasoningEffortHigh},
		StructuredOutput:               "",
		ReasoningEffortsUnconfirmed:    false,
		OfficialDefaultReasoningEffort: "",
		MaxOutputTokens:                0,
		MaxContextTokens:               0,
		Vision:                         false,
	}
	for _, effort := range []loom.ReasoningEffort{loom.ReasoningEffortLow, loom.ReasoningEffortMedium} {
		got, err := loom.ResolveReasoning(doubao, loom.Reasoning{Mode: loom.ReasoningModeEnabled, Effort: effort})
		if err != nil {
			t.Fatalf("effort=%s expected success, got %v", effort, err)
		}
		if got.Effort != effort {
			t.Fatalf("Effort = %q, want %q", got.Effort, effort)
		}
	}
	// max belongs to deepseek; it is outside doubao's declared list
	if _, err := loom.ResolveReasoning(doubao, loom.Reasoning{Mode: loom.ReasoningModeEnabled, Effort: loom.ReasoningEffortMax}); err == nil {
		t.Fatal("expected max to be out of range")
	}
}

func TestToggleableCanonicalCompatibility(t *testing.T) {
	t.Parallel()

	for _, support := range []loom.ReasoningSupport{loom.ReasoningSupportToggleable, loom.ReasoningSupportToggleableDefaultOn, loom.ReasoningSupportToggleableDefaultOff} {
		if support.Canonical() != loom.ReasoningSupportToggleable {
			t.Fatalf("canonical(%q)", support)
		}
		caps := loom.ModelCapabilities{Reasoning: support, ReasoningEfforts: []loom.ReasoningEffort{loom.ReasoningEffortLow}, StructuredOutput: "", ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}
		if _, err := loom.ResolveReasoning(caps, loom.Reasoning{Mode: loom.ReasoningModeEnabled, Effort: ""}); err == nil {
			t.Fatal("missing effort accepted")
		}
		if _, err := loom.ResolveReasoning(caps, loom.Reasoning{Mode: loom.ReasoningModeEnabled, Effort: loom.ReasoningEffortLow}); err != nil {
			t.Fatal(err)
		}
		if _, err := loom.ResolveReasoning(caps, loom.Reasoning{Mode: loom.ReasoningModeDisabled, Effort: ""}); err != nil {
			t.Fatal(err)
		}
	}
}
