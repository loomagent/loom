package loom_test

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/loomagent/loom"
)

type cancellingSink struct {
	*loom.MemorySink

	cancel  context.CancelFunc
	failure error
}

func (s *cancellingSink) ItemDelta(ctx context.Context, _ loom.ItemDeltaEvent) error {
	s.cancel()
	if s.failure != nil {
		return s.failure
	}
	return fmt.Errorf("persistence cancelled: %w", ctx.Err())
}
func TestUserCancellationDuringPersistenceKeepsCancellationStatus(t *testing.T) {
	t.Parallel()

	for _, independentFailure := range []bool{false, true} {
		name := "user_cancels_during_database_write"
		if independentFailure {
			name = "user_still_sees_independent_storage_failure"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			// Given a stream whose persistence races with the user's cancellation.
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			sink := &cancellingSink{MemorySink: loom.NewMemorySink(), cancel: cancel, failure: nil}
			if independentFailure {
				sink.failure = errors.New("storage unavailable")
			}
			// When a streamed chunk reaches that sink.
			turn, err := loom.Run(ctx, func(ctx context.Context, w loom.TurnWriter, _ []loom.Turn, _ loom.UserMessage) error {
				return w.StreamReasoning(ctx, "", func(s loom.ReasoningStream) error { return s.AppendText(ctx, "partial") })
			}, loom.RunOptions{ConversationID: "cancel", StrictSink: true, Sinks: []loom.Sink{sink}, History: nil, Input: loom.UserMessage{Parts: nil, Source: "", Purpose: ""}, TurnIndex: 0, Metadata: nil, OnSinkErr: nil, CaptureContent: false, AgentName: "", SpanAttributes: nil})
			// Then cancellation is distinct from an independent persistence error.
			if independentFailure {
				if turn.Status != loom.TurnStatusFailed || !errors.Is(turn.CloseReason.Cause, sink.failure) {
					t.Fatalf("turn=%+v err=%v", turn, err)
				}
			} else if turn.Status != loom.TurnStatusCancelled || turn.CloseReason.Code != loom.CloseCodeUserCancel || err != nil {
				t.Fatalf("turn=%+v err=%v", turn, err)
			}
		})
	}
}

func TestUserCancellationDuringFinalPersistenceCannotComplete(t *testing.T) {
	t.Parallel()

	// Given a final stream interrupted while its chunk is persisted.
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	sink := &cancellingSink{MemorySink: loom.NewMemorySink(), cancel: cancel, failure: nil}
	// When final delivery encounters the cancelled write, it cannot commit success.
	turn, err := loom.Run(ctx, func(ctx context.Context, w loom.TurnWriter, _ []loom.Turn, _ loom.UserMessage) error {
		return w.StreamFinalAnswer(ctx, func(s loom.FinalAnswerStream) error { return s.AppendText(ctx, "partial") })
	}, loom.RunOptions{ConversationID: "cancel-final", StrictSink: true, Sinks: []loom.Sink{sink}, History: nil, Input: loom.UserMessage{Parts: nil, Source: "", Purpose: ""}, TurnIndex: 0, Metadata: nil, OnSinkErr: nil, CaptureContent: false, AgentName: "", SpanAttributes: nil})
	// Then the user sees cancellation, not successful or failed generation.
	if turn.Status != loom.TurnStatusCancelled || turn.CloseReason.Code != loom.CloseCodeUserCancel || err != nil {
		t.Fatalf("turn=%+v err=%v", turn, err)
	}
}
