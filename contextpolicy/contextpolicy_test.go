package contextpolicy_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/loomagent/loom"
	"github.com/loomagent/loom/contextpolicy"
	"github.com/loomagent/loom/react"
)

func TestChain(t *testing.T) {
	t.Parallel()

	appendMessage := func(content string) contextpolicy.Policy {
		return contextpolicy.Func(func(_ context.Context, input contextpolicy.Input) (contextpolicy.Result, error) {
			return contextpolicy.Result{
				Messages:  append(input.Messages, loom.Message{Role: loom.RoleSystem, Parts: []loom.ContentPart{loom.TextPart(content)}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}),
				Decisions: []contextpolicy.Decision{{Policy: content, Action: "append", Reason: ""}},
			}, nil
		})
	}
	result, err := (contextpolicy.Chain{appendMessage("one"), appendMessage("two")}).Build(t.Context(), contextpolicy.Input{Step: 0, Messages: nil, History: nil, User: loom.UserMessage{Parts: nil, Source: "", Purpose: ""}, Metadata: nil})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Messages) != 2 || loom.TextOf(result.Messages[1].Parts) != "two" || len(result.Decisions) != 2 {
		t.Fatalf("result = %+v", result)
	}
}

func TestHistoryAppendsUserMessage(t *testing.T) {
	t.Parallel()

	result, err := contextpolicy.History(t.Context(), contextpolicy.Input{User: loom.TextUserMessage("hello"), Step: 0, Messages: nil, History: nil, Metadata: nil})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Messages) != 1 {
		t.Fatalf("messages = %+v", result.Messages)
	}
	if got := result.Messages[0]; got.Role != loom.RoleUser || loom.TextOf(got.Parts) != "hello" {
		t.Fatalf("message = %+v", got)
	}
}

// A history turn that never completed cannot be handed to the model as context.
func TestHistoryRejectsUnfinishedTurn(t *testing.T) {
	t.Parallel()

	_, err := contextpolicy.History(t.Context(), contextpolicy.Input{History: []loom.Turn{{Index: 3, Status: loom.TurnStatusInProgress, Path: "", ConversationID: "", Items: nil, CloseReason: nil, Usage: loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, Metadata: nil, CreatedAt: time.Time{}, UpdatedAt: time.Time{}}}, Step: 0, Messages: nil, User: loom.UserMessage{Parts: nil, Source: "", Purpose: ""}, Metadata: nil})
	if err == nil {
		t.Fatal("in-progress history turn accepted")
	}
}

func TestReactStepPolicy(t *testing.T) {
	t.Parallel()

	// A nil policy leaves the plan alone.
	plan := &react.StepPlan{Messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("keep")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}}, Tools: nil, ToolChoice: nil, IsFinalStep: false}
	if err := (contextpolicy.ReactStepPolicy{Policy: nil, History: nil, User: loom.UserMessage{Parts: nil, Source: "", Purpose: ""}, Metadata: nil, FirstStepOnly: false, OnDecisions: nil}).PrepareStep(t.Context(), react.State{Step: 0, Messages: nil, ToolInfos: nil, ToolRoundsUsed: 0, ToolCallsUsed: 0, ToolUses: nil, ToolPhaseEnded: false}, plan); err != nil {
		t.Fatal(err)
	}
	if len(plan.Messages) != 1 || loom.TextOf(plan.Messages[0].Parts) != "keep" {
		t.Fatalf("plan changed by an absent policy: %+v", plan.Messages)
	}

	var decisions []contextpolicy.Decision
	metadata := map[string]string{"k": "v"}
	policy := contextpolicy.ReactStepPolicy{
		Policy: contextpolicy.Func(func(_ context.Context, input contextpolicy.Input) (contextpolicy.Result, error) {
			// The policy receives a copy, so this write must not reach the caller.
			input.Metadata["k"] = "mutated"
			return contextpolicy.Result{
				Messages:  append(input.Messages, loom.Message{Role: loom.RoleSystem, Parts: []loom.ContentPart{loom.TextPart("added")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}),
				Decisions: []contextpolicy.Decision{{Policy: "p", Action: "add", Reason: ""}},
			}, nil
		}),
		Metadata:      metadata,
		FirstStepOnly: true,
		OnDecisions:   func(reported []contextpolicy.Decision) { decisions = append(decisions, reported...) },
		History:       nil,
		User:          loom.UserMessage{Parts: nil, Source: "", Purpose: ""},
	}

	plan = &react.StepPlan{Messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("start")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}}, Tools: nil, ToolChoice: nil, IsFinalStep: false}
	if err := policy.PrepareStep(t.Context(), react.State{Step: 0, Messages: nil, ToolInfos: nil, ToolRoundsUsed: 0, ToolCallsUsed: 0, ToolUses: nil, ToolPhaseEnded: false}, plan); err != nil {
		t.Fatal(err)
	}
	if len(plan.Messages) != 2 || loom.TextOf(plan.Messages[1].Parts) != "added" {
		t.Fatalf("plan messages = %+v", plan.Messages)
	}
	if len(decisions) != 1 || decisions[0].Action != "add" {
		t.Fatalf("decisions = %+v", decisions)
	}
	if metadata["k"] != "v" {
		t.Fatalf("policy mutated caller metadata: %v", metadata)
	}

	// FirstStepOnly: later steps are skipped entirely.
	plan = &react.StepPlan{Messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("later")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}}, Tools: nil, ToolChoice: nil, IsFinalStep: false}
	if err := policy.PrepareStep(t.Context(), react.State{Step: 2, Messages: nil, ToolInfos: nil, ToolRoundsUsed: 0, ToolCallsUsed: 0, ToolUses: nil, ToolPhaseEnded: false}, plan); err != nil {
		t.Fatal(err)
	}
	if len(plan.Messages) != 1 || loom.TextOf(plan.Messages[0].Parts) != "later" {
		t.Fatalf("policy ran after the first step: %+v", plan.Messages)
	}
}

// A nil metadata map reaches the policy as nil rather than as an empty map.
func TestReactStepPolicyKeepsNilMetadata(t *testing.T) {
	t.Parallel()

	policy := contextpolicy.ReactStepPolicy{Policy: contextpolicy.Func(func(_ context.Context, input contextpolicy.Input) (contextpolicy.Result, error) {
		if input.Metadata != nil {
			t.Errorf("nil metadata became %v", input.Metadata)
		}
		return contextpolicy.Result{}, nil
	}), History: nil, User: loom.UserMessage{Parts: nil, Source: "", Purpose: ""}, Metadata: nil, FirstStepOnly: false, OnDecisions: nil}
	if err := policy.PrepareStep(t.Context(), react.State{Step: 0, Messages: nil, ToolInfos: nil, ToolRoundsUsed: 0, ToolCallsUsed: 0, ToolUses: nil, ToolPhaseEnded: false}, &react.StepPlan{Messages: nil, Tools: nil, ToolChoice: nil, IsFinalStep: false}); err != nil {
		t.Fatal(err)
	}
}

func TestReactStepPolicyPropagatesError(t *testing.T) {
	t.Parallel()

	wantErr := errors.New("policy failed")
	policy := contextpolicy.ReactStepPolicy{Policy: contextpolicy.Func(func(context.Context, contextpolicy.Input) (contextpolicy.Result, error) {
		return contextpolicy.Result{}, wantErr
	}), History: nil, User: loom.UserMessage{Parts: nil, Source: "", Purpose: ""}, Metadata: nil, FirstStepOnly: false, OnDecisions: nil}
	if err := policy.PrepareStep(t.Context(), react.State{Step: 0, Messages: nil, ToolInfos: nil, ToolRoundsUsed: 0, ToolCallsUsed: 0, ToolUses: nil, ToolPhaseEnded: false}, &react.StepPlan{Messages: nil, Tools: nil, ToolChoice: nil, IsFinalStep: false}); !errors.Is(err, wantErr) {
		t.Fatalf("error = %v, want %v", err, wantErr)
	}
}
