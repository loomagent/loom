package review_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/loomagent/loom"
	"github.com/loomagent/loom/react"
	"github.com/loomagent/loom/react/review"
)

type recordingWriter struct{ label, reasoning string }

func (*recordingWriter) Path() string { return "test" }
func (w *recordingWriter) WriteReasoning(_ context.Context, label, text string) error {
	w.label = label
	w.reasoning = text
	return nil
}
func (*recordingWriter) WriteToolCall(context.Context, string, loom.ToolCall) error     { return nil }
func (*recordingWriter) WriteToolResult(context.Context, string, loom.ToolResult) error { return nil }
func (*recordingWriter) Step(context.Context, string, func(context.Context, loom.Step) error) error {
	return nil
}
func (*recordingWriter) StreamReasoning(context.Context, string, func(loom.ReasoningStream) error) error {
	return nil
}

func TestPolicyRequiresMoreWork(t *testing.T) {
	t.Parallel()

	policy, err := review.New(review.Config{
		Reviewer: review.ReviewerFunc(func(context.Context, review.Request) (review.Assessment, error) {
			return review.Assessment{Summary: "more evidence needed", Instruction: "search another source", Sufficient: false}, nil
		}),
		RequireReviewBeforeFinish: true,
		EveryToolRounds:           0,
		StopWhenSufficient:        false,
		ContinueInstruction:       "",
		ReasoningLabel:            "",
	})
	if err != nil {
		t.Fatal(err)
	}
	w := &recordingWriter{label: "", reasoning: ""}
	decision, err := policy.AfterTools(t.Context(), w, react.State{Step: 0, Messages: nil, ToolInfos: nil, ToolRoundsUsed: 0, ToolCallsUsed: 0, ToolUses: nil, ToolPhaseEnded: false}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if w.reasoning != "more evidence needed" || len(decision.Messages) != 1 {
		t.Fatalf("reasoning=%q decision=%+v", w.reasoning, decision)
	}
	finish, err := policy.BeforeFinish(t.Context(), react.State{Step: 0, Messages: nil, ToolInfos: nil, ToolRoundsUsed: 0, ToolCallsUsed: 0, ToolUses: nil, ToolPhaseEnded: false}, &loom.ChatResponse{Content: "", ReasoningContent: "", ReasoningDetails: nil, ToolCalls: nil, FinishReason: "", Usage: loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, Model: ""})
	if err != nil || !finish.Continue {
		t.Fatalf("finish=%+v err=%v", finish, err)
	}
}

type failingWriter struct{ recordingWriter }

func (*failingWriter) WriteReasoning(context.Context, string, string) error {
	return errors.New("sink down")
}

func TestNewRequiresAReviewerAndFillsDefaults(t *testing.T) {
	t.Parallel()

	if _, err := review.New(review.Config{Reviewer: nil, EveryToolRounds: 0, StopWhenSufficient: false, RequireReviewBeforeFinish: false, ContinueInstruction: "", ReasoningLabel: ""}); err == nil || !strings.Contains(err.Error(), "Reviewer is required") {
		t.Fatalf("error = %v", err)
	}
	reviews := 0
	policy, err := review.New(review.Config{Reviewer: review.ReviewerFunc(func(context.Context, review.Request) (review.Assessment, error) {
		reviews++
		return review.Assessment{Summary: "checked", Sufficient: false, Instruction: ""}, nil
	}), EveryToolRounds: 0, StopWhenSufficient: false, RequireReviewBeforeFinish: false, ContinueInstruction: "", ReasoningLabel: ""})
	if err != nil {
		t.Fatal(err)
	}
	// EveryToolRounds defaults to one: every round is reviewed. ReasoningLabel
	// defaults to "reviewer".
	for round := 1; round <= 2; round++ {
		w := &recordingWriter{label: "", reasoning: ""}
		if _, afterToolsErr := policy.AfterTools(t.Context(), w, react.State{Step: 0, Messages: nil, ToolInfos: nil, ToolRoundsUsed: 0, ToolCallsUsed: 0, ToolUses: nil, ToolPhaseEnded: false}, nil); afterToolsErr != nil {
			t.Fatal(afterToolsErr)
		}
		if w.label != "reviewer" || w.reasoning != "checked" {
			t.Fatalf("round %d reasoning = %+v", round, w)
		}
	}
	if reviews != 2 {
		t.Fatalf("reviews = %d, want one per round", reviews)
	}
}

// The reviewer's summary is written for the user to read, and a sink that cannot take it
// is a failure rather than something to shrug off.
func TestAfterToolsReportsReviewerAndWriterFailures(t *testing.T) {
	t.Parallel()

	reviewerErr := errors.New("reviewer unavailable")
	policy, err := review.New(review.Config{Reviewer: review.ReviewerFunc(func(context.Context, review.Request) (review.Assessment, error) {
		return review.Assessment{}, reviewerErr
	}), EveryToolRounds: 0, StopWhenSufficient: false, RequireReviewBeforeFinish: false, ContinueInstruction: "", ReasoningLabel: ""})
	if err != nil {
		t.Fatal(err)
	}
	if _, afterToolsErr := policy.AfterTools(t.Context(), &recordingWriter{label: "", reasoning: ""}, react.State{Step: 0, Messages: nil, ToolInfos: nil, ToolRoundsUsed: 0, ToolCallsUsed: 0, ToolUses: nil, ToolPhaseEnded: false}, nil); !errors.Is(afterToolsErr, reviewerErr) {
		t.Fatalf("reviewer error = %v", afterToolsErr)
	}

	policy, err = review.New(review.Config{Reviewer: review.ReviewerFunc(func(context.Context, review.Request) (review.Assessment, error) {
		return review.Assessment{Summary: "looks fine", Sufficient: false, Instruction: ""}, nil
	}), EveryToolRounds: 0, StopWhenSufficient: false, RequireReviewBeforeFinish: false, ContinueInstruction: "", ReasoningLabel: ""})
	if err != nil {
		t.Fatal(err)
	}
	if _, afterToolsErr := policy.AfterTools(t.Context(), &failingWriter{label: "", reasoning: ""}, react.State{Step: 0, Messages: nil, ToolInfos: nil, ToolRoundsUsed: 0, ToolCallsUsed: 0, ToolUses: nil, ToolPhaseEnded: false}, nil); afterToolsErr == nil ||
		!strings.Contains(afterToolsErr.Error(), "sink down") {
		t.Fatalf("writer error = %v", afterToolsErr)
	}
}

// A review that runs on a schedule skips the rounds between, and still counts them.
func TestAfterToolsSkipsRoundsBetween(t *testing.T) {
	t.Parallel()

	reviews := 0
	policy, err := review.New(review.Config{
		Reviewer: review.ReviewerFunc(func(context.Context, review.Request) (review.Assessment, error) {
			reviews++
			return review.Assessment{}, nil
		}),
		EveryToolRounds:           2,
		StopWhenSufficient:        false,
		RequireReviewBeforeFinish: false,
		ContinueInstruction:       "",
		ReasoningLabel:            "",
	})
	if err != nil {
		t.Fatal(err)
	}
	for round := 1; round <= 4; round++ {
		if _, afterToolsErr := policy.AfterTools(t.Context(), &recordingWriter{label: "", reasoning: ""}, react.State{Step: 0, Messages: nil, ToolInfos: nil, ToolRoundsUsed: 0, ToolCallsUsed: 0, ToolUses: nil, ToolPhaseEnded: false}, nil); afterToolsErr != nil {
			t.Fatal(afterToolsErr)
		}
	}
	if reviews != 2 {
		t.Fatalf("reviews = %d, want every second round", reviews)
	}
}

// A sufficient assessment stops the run when asked, and an insufficient one continues with
// the instruction the configuration supplies when the reviewer gave none.
func TestAfterToolsStopsOnSufficiencyAndContinuesWithTheConfiguredInstruction(t *testing.T) {
	t.Parallel()

	policy, err := review.New(review.Config{
		Reviewer: review.ReviewerFunc(func(context.Context, review.Request) (review.Assessment, error) {
			return review.Assessment{Sufficient: true, Summary: "enough", Instruction: ""}, nil
		}),
		StopWhenSufficient:        true,
		ContinueInstruction:       "made by the configuration",
		EveryToolRounds:           0,
		RequireReviewBeforeFinish: false,
		ReasoningLabel:            "",
	})
	if err != nil {
		t.Fatal(err)
	}
	decision, err := policy.AfterTools(t.Context(), &recordingWriter{label: "", reasoning: ""}, react.State{Messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("q")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}}, Step: 0, ToolInfos: nil, ToolRoundsUsed: 0, ToolCallsUsed: 0, ToolUses: nil, ToolPhaseEnded: false}, nil)
	if err != nil || !decision.Stop || decision.FinalContent != "enough" {
		t.Fatalf("decision = %+v err = %v", decision, err)
	}

	policy, err = review.New(review.Config{
		Reviewer: review.ReviewerFunc(func(context.Context, review.Request) (review.Assessment, error) {
			return review.Assessment{Sufficient: false, Summary: "not yet", Instruction: ""}, nil
		}),
		ContinueInstruction:       "made by the configuration",
		EveryToolRounds:           0,
		StopWhenSufficient:        false,
		RequireReviewBeforeFinish: false,
		ReasoningLabel:            "",
	})
	if err != nil {
		t.Fatal(err)
	}
	decision, err = policy.AfterTools(t.Context(), &recordingWriter{label: "", reasoning: ""}, react.State{Messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("q")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}}, Step: 0, ToolInfos: nil, ToolRoundsUsed: 0, ToolCallsUsed: 0, ToolUses: nil, ToolPhaseEnded: false}, nil)
	if err != nil || decision.Stop || len(decision.Messages) != 2 {
		t.Fatalf("decision = %+v err = %v", decision, err)
	}
	if loom.TextOf(decision.Messages[1].Parts) != "made by the configuration" {
		t.Fatalf("instruction = %+v", decision.Messages)
	}

	// Without either instruction there is nothing to say, so the loop simply continues.
	policy, err = review.New(review.Config{Reviewer: review.ReviewerFunc(func(context.Context, review.Request) (review.Assessment, error) {
		return review.Assessment{Sufficient: false, Summary: "", Instruction: ""}, nil
	}), EveryToolRounds: 0, StopWhenSufficient: false, RequireReviewBeforeFinish: false, ContinueInstruction: "", ReasoningLabel: ""})
	if err != nil {
		t.Fatal(err)
	}
	decision, err = policy.AfterTools(t.Context(), &recordingWriter{label: "", reasoning: ""}, react.State{Step: 0, Messages: nil, ToolInfos: nil, ToolRoundsUsed: 0, ToolCallsUsed: 0, ToolUses: nil, ToolPhaseEnded: false}, nil)
	if err != nil || decision.Stop || decision.Messages != nil {
		t.Fatalf("decision = %+v err = %v", decision, err)
	}
}

// Requiring a review before finishing makes an early finish continue, and a satisfied
// review lets it through.
func TestBeforeFinish(t *testing.T) {
	t.Parallel()

	assessments := []review.Assessment{{Sufficient: false, Summary: "", Instruction: ""}}
	policy, err := review.New(review.Config{
		Reviewer:                  review.ReviewerFunc(func(context.Context, review.Request) (review.Assessment, error) { return assessments[0], nil }),
		RequireReviewBeforeFinish: true,
		EveryToolRounds:           0,
		StopWhenSufficient:        false,
		ContinueInstruction:       "",
		ReasoningLabel:            "",
	})
	if err != nil {
		t.Fatal(err)
	}
	// No review has run yet, so a finish is refused with the default instruction.
	decision, err := policy.BeforeFinish(t.Context(), react.State{Step: 0, Messages: nil, ToolInfos: nil, ToolRoundsUsed: 0, ToolCallsUsed: 0, ToolUses: nil, ToolPhaseEnded: false}, &loom.ChatResponse{Content: "", ReasoningContent: "", ReasoningDetails: nil, ToolCalls: nil, FinishReason: "", Usage: loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, Model: ""})
	if err != nil || !decision.Continue || decision.Instruction == "" {
		t.Fatalf("decision = %+v err = %v", decision, err)
	}
	if _, afterToolsErr := policy.AfterTools(t.Context(), &recordingWriter{label: "", reasoning: ""}, react.State{Step: 0, Messages: nil, ToolInfos: nil, ToolRoundsUsed: 0, ToolCallsUsed: 0, ToolUses: nil, ToolPhaseEnded: false}, nil); afterToolsErr != nil {
		t.Fatal(afterToolsErr)
	}
	decision, err = policy.BeforeFinish(t.Context(), react.State{Step: 0, Messages: nil, ToolInfos: nil, ToolRoundsUsed: 0, ToolCallsUsed: 0, ToolUses: nil, ToolPhaseEnded: false}, &loom.ChatResponse{Content: "", ReasoningContent: "", ReasoningDetails: nil, ToolCalls: nil, FinishReason: "", Usage: loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, Model: ""})
	if err != nil || !decision.Continue {
		t.Fatalf("an insufficient review must still refuse the finish: %+v err = %v", decision, err)
	}

	assessments[0] = review.Assessment{Sufficient: true, Summary: "", Instruction: ""}
	if _, afterToolsErr := policy.AfterTools(t.Context(), &recordingWriter{label: "", reasoning: ""}, react.State{Step: 0, Messages: nil, ToolInfos: nil, ToolRoundsUsed: 0, ToolCallsUsed: 0, ToolUses: nil, ToolPhaseEnded: false}, nil); afterToolsErr != nil {
		t.Fatal(afterToolsErr)
	}
	decision, err = policy.BeforeFinish(t.Context(), react.State{Step: 0, Messages: nil, ToolInfos: nil, ToolRoundsUsed: 0, ToolCallsUsed: 0, ToolUses: nil, ToolPhaseEnded: false}, &loom.ChatResponse{Content: "", ReasoningContent: "", ReasoningDetails: nil, ToolCalls: nil, FinishReason: "", Usage: loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, Model: ""})
	if err != nil || decision.Continue {
		t.Fatalf("a sufficient review must let the finish through: %+v err = %v", decision, err)
	}
}

// Without the requirement, a review that was never asked for must not block a finish.
func TestBeforeFinishWithoutTheRequirement(t *testing.T) {
	t.Parallel()

	policy, err := review.New(review.Config{Reviewer: review.ReviewerFunc(func(context.Context, review.Request) (review.Assessment, error) {
		return review.Assessment{}, nil
	}), EveryToolRounds: 0, StopWhenSufficient: false, RequireReviewBeforeFinish: false, ContinueInstruction: "", ReasoningLabel: ""})
	if err != nil {
		t.Fatal(err)
	}
	if decision, beforeFinishErr := policy.BeforeFinish(t.Context(), react.State{Step: 0, Messages: nil, ToolInfos: nil, ToolRoundsUsed: 0, ToolCallsUsed: 0, ToolUses: nil, ToolPhaseEnded: false}, &loom.ChatResponse{Content: "", ReasoningContent: "", ReasoningDetails: nil, ToolCalls: nil, FinishReason: "", Usage: loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, Model: ""}); beforeFinishErr != nil || decision.Continue {
		t.Fatalf("decision = %+v err = %v", decision, beforeFinishErr)
	}
}
