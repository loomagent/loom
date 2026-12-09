package loom_test

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/loomagent/loom"
)

func TestHandlerReturningAHostCancelCauseCancelsTheTurn(t *testing.T) {
	t.Parallel()

	cases := map[error]loom.CloseCode{
		loom.ErrExternalCancel: loom.CloseCodeExternalCancel,
		loom.ErrHostShutdown:   loom.CloseCodeHostShutdown,
		context.Canceled:       loom.CloseCodeUserCancel,
		loom.ErrStalled:        loom.CloseCodeAgentError,
	}
	for cause, want := range cases {
		turn, _ := loom.Run(t.Context(), func(_ context.Context, _ loom.TurnWriter, _ []loom.Turn, _ loom.UserMessage) error {
			return fmt.Errorf("admit model call: %w", cause)
		}, loom.RunOptions{ConversationID: "c", Input: loom.TextUserMessage("q"), Sinks: nil, History: nil, TurnIndex: 0, Metadata: nil, OnSinkErr: nil, StrictSink: false, CaptureContent: false, AgentName: "", SpanAttributes: nil})
		if turn.CloseReason == nil || turn.CloseReason.Code != want {
			t.Fatalf("%v: close reason %+v, want %s", cause, turn.CloseReason, want)
		}
		if status, _ := loom.StatusFromCloseCode(want); turn.Status != status {
			t.Fatalf("%v: status %s, want %s", cause, turn.Status, status)
		}
	}
	if loom.IsCancelError(errors.New("boom")) {
		t.Fatal("a plain error is not a cancellation")
	}
}
