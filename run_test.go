package loom_test

import (
	"context"
	"errors"
	"testing"

	"github.com/loomagent/loom"
)

func TestRun_Completed(t *testing.T) {
	t.Parallel()

	sink := loom.NewMemorySink()
	turn, err := loom.Run(t.Context(), func(ctx context.Context, w loom.TurnWriter, _ []loom.Turn, input loom.UserMessage) error {
		return w.FinalAnswer(ctx, "answer: "+loom.TextOf(input.Parts))
	}, loom.RunOptions{
		ConversationID: "conv_test",
		Sinks:          []loom.Sink{sink},
		Input:          loom.TextUserMessage("hello"),
		History:        nil,
		TurnIndex:      0,
		Metadata:       nil,
		OnSinkErr:      nil,
		StrictSink:     false,
		CaptureContent: false,
		AgentName:      "",
		SpanAttributes: nil,
	})

	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if turn == nil {
		t.Fatalf("Run returned nil turn")
	}
	if turn.Status != loom.TurnStatusCompleted {
		t.Errorf("status = %v, want completed", turn.Status)
	}
	if turn.CloseReason == nil || turn.CloseReason.Code != loom.CloseCodeFinalAnswer {
		t.Errorf("close reason = %+v", turn.CloseReason)
	}
	// Run no longer writes a user_message, so only final_answer appears
	if len(turn.Items) != 1 {
		t.Fatalf("items count = %d, want 1", len(turn.Items))
	}
	if turn.Items[0].Kind != loom.ItemKindFinalAnswer || turn.Items[0].Text != "answer: hello" {
		t.Errorf("first item: %+v", turn.Items[0])
	}
	if turn.Items[0].Path != "turn[0].final_answer[0]" {
		t.Errorf("final_answer path: %q", turn.Items[0].Path)
	}
	// Sink: one Started and one Finished for final_answer, two frames
	if got := len(sink.StartedEvents()); got != 1 {
		t.Errorf("started events = %d, want 1", got)
	}
	if got := len(sink.FinishedEvents()); got != 1 {
		t.Errorf("finished events = %d, want 1", got)
	}
}

func TestRun_AgentError(t *testing.T) {
	t.Parallel()

	sink := loom.NewMemorySink()
	sentinel := errors.New("boom")
	turn, err := loom.Run(t.Context(), func(_ context.Context, _ loom.TurnWriter, _ []loom.Turn, _ loom.UserMessage) error {
		return sentinel
	}, loom.RunOptions{
		ConversationID: "conv_test",
		Sinks:          []loom.Sink{sink},
		Input:          loom.TextUserMessage("x"),
		History:        nil,
		TurnIndex:      0,
		Metadata:       nil,
		OnSinkErr:      nil,
		StrictSink:     false,
		CaptureContent: false,
		AgentName:      "",
		SpanAttributes: nil,
	})

	if !errors.Is(err, sentinel) {
		t.Errorf("err = %v, want sentinel", err)
	}
	if turn == nil {
		t.Fatalf("Run returned nil turn")
	}
	if turn.Status != loom.TurnStatusFailed {
		t.Errorf("status = %v, want failed", turn.Status)
	}
	if turn.CloseReason == nil || turn.CloseReason.Code != loom.CloseCodeAgentError {
		t.Errorf("close reason = %+v", turn.CloseReason)
	}
}

func TestRun_NoFinalAnswer(t *testing.T) {
	t.Parallel()

	sink := loom.NewMemorySink()
	turn, err := loom.Run(t.Context(), func(_ context.Context, _ loom.TurnWriter, _ []loom.Turn, _ loom.UserMessage) error {
		return nil // no FinalAnswer
	}, loom.RunOptions{
		ConversationID: "conv_test",
		Sinks:          []loom.Sink{sink},
		Input:          loom.TextUserMessage("x"),
		History:        nil,
		TurnIndex:      0,
		Metadata:       nil,
		OnSinkErr:      nil,
		StrictSink:     false,
		CaptureContent: false,
		AgentName:      "",
		SpanAttributes: nil,
	})

	if err != nil {
		t.Errorf("unexpected err: %v", err)
	}
	if turn == nil {
		t.Fatalf("Run returned nil turn")
	}
	if turn.Status != loom.TurnStatusFailed {
		t.Errorf("status = %v, want failed", turn.Status)
	}
	if turn.CloseReason == nil || turn.CloseReason.Code != loom.CloseCodeNoFinal {
		t.Errorf("close reason = %+v", turn.CloseReason)
	}
}

func TestRun_Cancelled(t *testing.T) {
	t.Parallel()

	sink := loom.NewMemorySink()
	turn, err := loom.Run(t.Context(), func(_ context.Context, _ loom.TurnWriter, _ []loom.Turn, _ loom.UserMessage) error {
		return context.Canceled
	}, loom.RunOptions{
		ConversationID: "conv_test",
		Sinks:          []loom.Sink{sink},
		Input:          loom.TextUserMessage("x"),
		History:        nil,
		TurnIndex:      0,
		Metadata:       nil,
		OnSinkErr:      nil,
		StrictSink:     false,
		CaptureContent: false,
		AgentName:      "",
		SpanAttributes: nil,
	})

	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if turn == nil {
		t.Fatalf("Run returned nil turn")
	}
	if turn.Status != loom.TurnStatusCancelled {
		t.Errorf("status = %v, want cancelled", turn.Status)
	}
	if turn.CloseReason == nil || turn.CloseReason.Code != loom.CloseCodeUserCancel {
		t.Errorf("close reason = %+v", turn.CloseReason)
	}
}

func TestRun_CancelledStepItem(t *testing.T) {
	t.Parallel()

	sink := loom.NewMemorySink()
	turn, err := loom.Run(t.Context(), func(ctx context.Context, w loom.TurnWriter, _ []loom.Turn, _ loom.UserMessage) error {
		return w.Step(ctx, "running", func(_ context.Context, _ loom.Step) error {
			return context.Canceled
		})
	}, loom.RunOptions{
		ConversationID: "conv_test",
		Sinks:          []loom.Sink{sink},
		Input:          loom.TextUserMessage("x"),
		History:        nil,
		TurnIndex:      0,
		Metadata:       nil,
		OnSinkErr:      nil,
		StrictSink:     false,
		CaptureContent: false,
		AgentName:      "",
		SpanAttributes: nil,
	})

	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if turn == nil {
		t.Fatalf("Run returned nil turn")
	}
	if turn.Status != loom.TurnStatusCancelled {
		t.Errorf("status = %v, want cancelled", turn.Status)
	}
	if len(turn.Items) != 1 {
		t.Fatalf("items count = %d, want 1", len(turn.Items))
	}
	if turn.Items[0].Status != loom.ItemStatusCancelled || turn.Items[0].Error != nil {
		t.Errorf("step item = %+v, want cancelled without error", turn.Items[0])
	}
}

func TestRun_ContextCancelCauseHostShutdown(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancelCause(t.Context())
	turn, err := loom.Run(ctx, func(ctx context.Context, _ loom.TurnWriter, _ []loom.Turn, _ loom.UserMessage) error {
		cancel(loom.ErrHostShutdown)
		return ctx.Err()
	}, loom.RunOptions{
		ConversationID: "conv_test",
		Input:          loom.TextUserMessage("x"),
		Sinks:          nil,
		History:        nil,
		TurnIndex:      0,
		Metadata:       nil,
		OnSinkErr:      nil,
		StrictSink:     false,
		CaptureContent: false,
		AgentName:      "",
		SpanAttributes: nil,
	})
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if turn.CloseReason == nil || turn.CloseReason.Code != loom.CloseCodeHostShutdown {
		t.Fatalf("close reason = %+v, want host_shutdown", turn.CloseReason)
	}
}

func TestRun_ContextCancelCauseExternalCancel(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancelCause(t.Context())
	turn, err := loom.Run(ctx, func(ctx context.Context, _ loom.TurnWriter, _ []loom.Turn, _ loom.UserMessage) error {
		cancel(loom.ErrExternalCancel)
		return ctx.Err()
	}, loom.RunOptions{
		ConversationID: "conv_test",
		Input:          loom.TextUserMessage("x"),
		Sinks:          nil,
		History:        nil,
		TurnIndex:      0,
		Metadata:       nil,
		OnSinkErr:      nil,
		StrictSink:     false,
		CaptureContent: false,
		AgentName:      "",
		SpanAttributes: nil,
	})
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if turn.CloseReason == nil || turn.CloseReason.Code != loom.CloseCodeExternalCancel {
		t.Fatalf("close reason = %+v, want external_cancel", turn.CloseReason)
	}
}

func TestRun_StepNesting(t *testing.T) {
	t.Parallel()

	sink := loom.NewMemorySink()
	turn, err := loom.Run(t.Context(), func(ctx context.Context, w loom.TurnWriter, _ []loom.Turn, _ loom.UserMessage) error {
		err := w.Step(ctx, "research", func(ctx context.Context, s loom.Step) error {
			return s.Step(ctx, "round 1", func(ctx context.Context, round loom.Step) error {
				return round.WriteReasoning(ctx, "plan", "...")
			})
		})
		if err != nil {
			return err
		}
		return w.FinalAnswer(ctx, "done")
	}, loom.RunOptions{
		ConversationID: "conv_test",
		Sinks:          []loom.Sink{sink},
		Input:          loom.TextUserMessage("x"),
		History:        nil,
		TurnIndex:      0,
		Metadata:       nil,
		OnSinkErr:      nil,
		StrictSink:     false,
		CaptureContent: false,
		AgentName:      "",
		SpanAttributes: nil,
	})

	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if turn == nil {
		t.Fatalf("Run returned nil turn")
	}
	if turn.Status != loom.TurnStatusCompleted {
		t.Errorf("status = %v", turn.Status)
	}
	// Root items: step[0] ("research"), final_answer
	if len(turn.Items) != 2 {
		t.Fatalf("root items = %d, want 2", len(turn.Items))
	}
	stage := turn.Items[0]
	if stage.Kind != loom.ItemKindStep || stage.Label != "research" {
		t.Errorf("stage: %+v", stage)
	}
	if stage.Path != "turn[0].step[0]" {
		t.Errorf("stage path: %q", stage.Path)
	}
	if len(stage.Children) != 1 || stage.Children[0].Label != "round 1" {
		t.Errorf("round: %+v", stage.Children)
	}
	round := stage.Children[0]
	if round.Path != "turn[0].step[0].step[0]" {
		t.Errorf("round path: %q", round.Path)
	}
	if len(round.Children) != 1 || round.Children[0].Kind != loom.ItemKindReasoning {
		t.Errorf("round children: %+v", round.Children)
	}
	if round.Children[0].Path != "turn[0].step[0].step[0].reasoning[0]" {
		t.Errorf("reasoning path: %q", round.Children[0].Path)
	}
}
