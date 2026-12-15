package react

import (
	"context"
	"errors"
	"fmt"
	"maps"

	"github.com/loomagent/loom"
)

// Refusal codes written into the results of calls that did not run.
const (
	refusalBudgetExhausted = "tool_budget_exhausted"
	refusalNotAvailable    = "tool_not_available"
)

// ErrInvalidToolExecution means a host scheduler broke the result identity contract.
var ErrInvalidToolExecution = errors.New("invalid tool executor results")

// executeStepTools reserves in model order before handing an eligible batch to
// a scheduler. Rejected calls keep their original position in model history.
func executeStepTools(ctx context.Context, w loom.Writer, state State, cfg Config, visible []loom.ToolInfo, calls []loom.ToolCall, total *uint64, uses map[string]uint64, free, terminal map[string]bool) ([]loom.ToolExecResult, bool, string, error) {
	names := make([]string, 0, len(visible))
	for _, info := range visible {
		names = append(names, info.Name)
	}
	registry, err := cfg.Tools.Subset(names)
	if err != nil {
		return nil, false, "", err
	}
	results := make([]loom.ToolExecResult, len(calls))
	pending := make([]loom.ToolCall, 0, len(calls))
	positions := make([]int, 0, len(calls))
	refusal := ""
	var reservations []ToolReservation
	previousUses := *total
	for i, call := range calls {
		code, reason := admitToolCall(call, cfg, registry, total, state.ToolRoundsUsed, uses, free)
		if reason != "" {
			refusal = code
			result, rejectToolCallErr := rejectToolCall(ctx, w, call, code, reason)
			if rejectToolCallErr != nil {
				return nil, false, refusal, rejectToolCallErr
			}
			results[i] = result
			continue
		}
		pending = append(pending, call)
		positions = append(positions, i)
		if cfg.ReserveTools != nil {
			reservations = append(reservations, ToolReservation{Index: uint64(i), CallID: call.ID, Name: call.Name, Billable: !free[call.Name], EndsToolPhase: terminal[call.Name]})
		}
	}
	if len(pending) == 0 {
		return results, false, refusal, nil
	}
	if reserveErr := reserveStepBatch(ctx, state, cfg, *total, previousUses, uses, reservations); reserveErr != nil {
		return nil, false, refusal, reserveErr
	}
	if runErr := runPendingTools(ctx, w, state, cfg, registry, pending, positions, results); runErr != nil {
		return nil, false, refusal, runErr
	}
	return results, true, refusal, nil
}

// admitToolCall reserves budget for one call, or returns the refusal code and
// reason when the call cannot run in this step.
func admitToolCall(call loom.ToolCall, cfg Config, registry *loom.ToolRegistry, total *uint64, rounds uint64, uses map[string]uint64, free map[string]bool) (string, string) {
	if why := toolBudgetReason(call.Name, cfg, *total, rounds, uses, free); why != "" {
		return refusalBudgetExhausted, why
	}
	if _, ok := registry.Lookup(call.Name); !ok {
		return refusalNotAvailable, fmt.Sprintf("tool %q not registered for this step", call.Name)
	}
	if reserveToolWhy := reserveTool(call.Name, cfg, total, rounds, uses, free); reserveToolWhy != "" {
		return refusalBudgetExhausted, reserveToolWhy
	}
	return "", ""
}

// reserveStepBatch hands the accepted batch to the host reserver, then checks
// that the run was not cancelled while the reservation was committed.
func reserveStepBatch(ctx context.Context, state State, cfg Config, total, previousUses uint64, uses map[string]uint64, reservations []ToolReservation) error {
	if cfg.ReserveTools != nil {
		rounds := state.ToolRoundsUsed
		if total > previousUses {
			rounds++
		}
		batch := ToolReservationBatch{Step: state.Step, ToolCallsUsed: total, ToolRoundsUsed: rounds, ToolUses: maps.Clone(uses), Reservations: reservations}
		if reserveToolsErr := cfg.ReserveTools(ctx, batch); reserveToolsErr != nil {
			return fmt.Errorf("reserve tool batch: %w", reserveToolsErr)
		}
	}
	// A cancel that lands while the host commits the reservation must not start
	// the batch: the reservation stays committed, the calls stay unexecuted.
	if errErr := ctx.Err(); errErr != nil {
		return fmt.Errorf("execute tool batch: %w", errErr)
	}
	return nil
}

// runPendingTools executes the admitted calls and places each result at the
// position of its call in the model's batch.
func runPendingTools(ctx context.Context, w loom.Writer, state State, cfg Config, registry *loom.ToolRegistry, pending []loom.ToolCall, positions []int, results []loom.ToolExecResult) error {
	var done []loom.ToolExecResult
	var err error
	if cfg.ExecuteTools != nil {
		// Keep an immutable copy for contract validation after the host returns.
		done, err = cfg.ExecuteTools(ctx, w, state, registry, append([]loom.ToolCall(nil), pending...))
	} else {
		done, err = loom.ExecuteToolCalls(ctx, w, registry, pending)
	}
	if err != nil {
		return err
	}
	if len(done) != len(pending) {
		return fmt.Errorf("%w: got %d results for %d calls", ErrInvalidToolExecution, len(done), len(pending))
	}
	for i, result := range done {
		if result.Call != pending[i] {
			return fmt.Errorf("%w: changed call identity at index %d", ErrInvalidToolExecution, i)
		}
		results[positions[i]] = result
	}
	return nil
}
