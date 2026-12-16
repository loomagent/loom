package react_test

import (
	"errors"
	"testing"

	"github.com/loomagent/loom"
)

func reasoningOnlyResponse() *loom.ChatResponse {
	return &loom.ChatResponse{Content: "", ReasoningContent: "# Report\nthe whole answer, written as reasoning", FinishReason: loom.FinishReasonStop, ReasoningDetails: nil, ToolCalls: nil, Usage: zeroUsage(), Model: ""}
}

func itemKinds(turn *loom.Turn) []loom.ItemKind {
	kinds := make([]loom.ItemKind, 0, len(turn.Items))
	for _, item := range turn.Items {
		kinds = append(kinds, item.Kind)
	}
	return kinds
}

func countKind(kinds []loom.ItemKind, kind loom.ItemKind) int {
	n := 0
	for _, k := range kinds {
		if k == kind {
			n++
		}
	}
	return n
}

// A final round whose reply went entirely into the reasoning keeps that
// reasoning as reasoning, and the round is asked once more with the same
// request plus a reminder; the user receives exactly one answer.
func TestUserFinalRoundWithoutAnswerTextIsAskedOnceMore(t *testing.T) {
	t.Parallel()
	terminalCalls := 0
	model := stableModel(callResponse("c1", "finalize_answer"), reasoningOnlyResponse(), answerResponse())
	cfg := stableConfig(model, loom.NewToolRegistry(terminalTool(&terminalCalls)))
	cfg.Reasoning = loom.Reasoning{Mode: loom.ReasoningModeEnabled, Effort: loom.ReasoningEffortHigh}
	cfg.EmptyAnswerPrompt = "write it as the answer"
	turn, result, err := runStableToFinalAnswer(t, cfg)
	if err != nil || result.FinalContent != "the answer" || result.EmptyAnswerRetries != 1 || result.PrefixToolCallRetries != 0 {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	if len(model.requests) != 3 {
		t.Fatalf("requests = %d, want 3", len(model.requests))
	}
	first, retry := model.requests[1], model.requests[2]
	if retry.Reasoning != first.Reasoning || len(retry.Tools) != len(first.Tools) {
		t.Fatalf("retry changed the request: reasoning %+v -> %+v, tools %d -> %d", first.Reasoning, retry.Reasoning, len(first.Tools), len(retry.Tools))
	}
	if got := lastSystemText(retry.Messages); got != "write it as the answer" || len(retry.Messages) != len(first.Messages)+1 {
		t.Fatalf("retry messages end with %q (%d vs %d)", got, len(retry.Messages), len(first.Messages))
	}
	kinds := itemKinds(turn)
	if turn.Status != loom.TurnStatusCompleted || countKind(kinds, loom.ItemKindFinalAnswer) != 1 || kinds[len(kinds)-2] != loom.ItemKindReasoning || kinds[len(kinds)-1] != loom.ItemKindFinalAnswer {
		t.Fatalf("turn=%s items=%v", turn.Status, kinds)
	}
}

// The round is asked again once only: a second reply without answer text
// fails the answer instead of looping.
func TestUserFinalRoundWithoutAnswerTextTwiceFails(t *testing.T) {
	t.Parallel()
	terminalCalls := 0
	model := stableModel(callResponse("c1", "finalize_answer"), reasoningOnlyResponse(), reasoningOnlyResponse())
	cfg := stableConfig(model, loom.NewToolRegistry(terminalTool(&terminalCalls)))
	turn, _, err := runStableToFinalAnswer(t, cfg)
	if !errors.Is(err, loom.ErrEmptyFinalAnswer) || turn.Status != loom.TurnStatusFailed || len(model.requests) != 3 {
		t.Fatalf("turn=%s requests=%d err=%v", turn.Status, len(model.requests), err)
	}
}

// Whitespace already opened an answer item: it is not asked again, since a
// second answer would follow a public one.
func TestUserWhitespaceAnswerIsNotAskedAgain(t *testing.T) {
	t.Parallel()
	terminalCalls := 0
	whitespace := answerResponse()
	whitespace.Content = "\n"
	model := stableModel(callResponse("c1", "finalize_answer"), whitespace, answerResponse())
	cfg := stableConfig(model, loom.NewToolRegistry(terminalTool(&terminalCalls)))
	turn, _, err := runStableToFinalAnswer(t, cfg)
	if !errors.Is(err, loom.ErrEmptyFinalAnswer) || turn.Status != loom.TurnStatusFailed || len(model.requests) != 2 {
		t.Fatalf("turn=%s requests=%d err=%v", turn.Status, len(model.requests), err)
	}
}

// The empty-answer retry does not use up the prefix tool-call retries: a
// retried round that then calls a prefix-only tool is still asked again.
func TestUserEmptyAnswerRetryKeepsThePrefixToolCallRetries(t *testing.T) {
	t.Parallel()
	terminalCalls := 0
	model := stableModel(callResponse("c1", "finalize_answer"), reasoningOnlyResponse(), callResponse("c2", "finalize_answer"), answerResponse())
	cfg := stableConfig(model, loom.NewToolRegistry(terminalTool(&terminalCalls)))
	cfg.MaxPrefixToolCallRetries = 1
	_, result, err := runStableToFinalAnswer(t, cfg)
	if err != nil || result.EmptyAnswerRetries != 1 || result.PrefixToolCallRetries != 1 || len(model.requests) != 4 {
		t.Fatalf("result=%+v requests=%d err=%v", result, len(model.requests), err)
	}
	if len(model.requests[3].Tools) == 0 {
		t.Fatal("the prefix retry fell back to a tool-free request although one retry was left")
	}
}

// A tool round that stops with its reply in the reasoning and no answer text
// has no draft to deliver: the run enters the final round for the answer.
func TestUserEmptyNaturalFinishEntersTheFinalRound(t *testing.T) {
	t.Parallel()
	terminalCalls := 0
	model := stableModel(reasoningOnlyResponse(), answerResponse())
	cfg := stableConfig(model, loom.NewToolRegistry(terminalTool(&terminalCalls)))
	turn, result, err := runStableToFinalAnswer(t, cfg)
	if err != nil || result.FinalContent != "the answer" || result.FinalizationReason != "natural_finish" || turn.Status != loom.TurnStatusCompleted {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	if len(model.requests) != 2 || len(model.requests[1].Messages) != len(model.requests[0].Messages)+1 {
		t.Fatalf("final request should only add the phase-end instruction: %d requests", len(model.requests))
	}
}
