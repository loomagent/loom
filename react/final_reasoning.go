// final_reasoning.go derives the lowest legal reasoning configuration for final delivery.
//
//nolint:revive,godoclint // a file comment that go doc already shows as package documentation; kept so the docs stay unchanged
package react

import (
	"fmt"

	"github.com/loomagent/loom"
)

// finalReasoningEffortRank orders only the provider-native efforts that Loom
// knows how to compare. Custom efforts remain usable when the model declares
// exactly one value; Loom does not guess an order for multiple custom values.
func finalReasoningEffortRank(effort loom.ReasoningEffort) (int, bool) {
	switch effort {
	case loom.ReasoningEffortMinimal:
		return 0, true
	case loom.ReasoningEffortLow:
		return 1, true
	case loom.ReasoningEffortMedium:
		return 2, true
	case loom.ReasoningEffortHigh:
		return 3, true
	case loom.ReasoningEffortXHigh:
		return 4, true
	case loom.ReasoningEffortMax:
		return 5, true
	case loom.ReasoningEffortDefault:
		return 0, false
	default:
		return 0, false
	}
}

// minimizeFinalReasoning chooses the least expensive legal reasoning setting
// for a user-visible final answer. Models without declared capabilities keep the
// explicitly configured value so direct Loom users are not affected.
func minimizeFinalReasoning(caps loom.ModelCapabilities, configured loom.Reasoning) (loom.Reasoning, error) {
	switch caps.Reasoning.Canonical() { //nolint:exhaustive // Canonical never returns the deprecated toggleable aliases
	case "":
		return configured, nil
	case loom.ReasoningSupportNone, loom.ReasoningSupportToggleable:
		return loom.Reasoning{Mode: loom.ReasoningModeDisabled, Effort: ""}, nil
	case loom.ReasoningSupportAlwaysOn:
		if len(caps.ReasoningEfforts) == 0 {
			return loom.Reasoning{Mode: loom.ReasoningModeEnabled, Effort: ""}, nil
		}
		if effort, ok := lowestKnownReasoningEffort(caps.ReasoningEfforts); ok {
			return loom.Reasoning{Mode: loom.ReasoningModeEnabled, Effort: effort}, nil
		}
		if len(caps.ReasoningEfforts) == 1 {
			return loom.Reasoning{Mode: loom.ReasoningModeEnabled, Effort: caps.ReasoningEfforts[0]}, nil
		}
		return loom.Reasoning{}, fmt.Errorf("cannot determine the lowest effort from %v", caps.ReasoningEfforts)
	default:
		return loom.Reasoning{}, fmt.Errorf("unknown reasoning support %q", caps.Reasoning)
	}
}

// lowestKnownReasoningEffort returns the minimum effort Loom can order without
// relying on provider declaration order.
func lowestKnownReasoningEffort(efforts []loom.ReasoningEffort) (loom.ReasoningEffort, bool) {
	var lowest loom.ReasoningEffort
	lowestRank := 0
	for _, effort := range efforts {
		rank, known := finalReasoningEffortRank(effort)
		if !known {
			continue
		}
		if lowest == "" || rank < lowestRank {
			lowest = effort
			lowestRank = rank
		}
	}
	return lowest, lowest != ""
}
