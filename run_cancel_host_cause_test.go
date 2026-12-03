package loom

import (
	"context"
	"errors"
	"fmt"
	"testing"
)

func TestHandlerReturningAHostCancelCauseCancelsTheTurn(t *testing.T) {
	cases := map[error]CloseCode{
		ErrExternalCancel: CloseCodeExternalCancel,
		ErrHostShutdown:   CloseCodeHostShutdown,
		context.Canceled:  CloseCodeUserCancel,
		ErrStalled:        CloseCodeAgentError,
	}
	for cause, want := range cases {
		turn, _ := Run(context.Background(), func(ctx context.Context, w TurnWriter, _ []Turn, _ UserMessage) error {
			return fmt.Errorf("admit model call: %w", cause)
		}, RunOptions{ConversationID: "c", Input: TextUserMessage("q")})
		if turn.CloseReason == nil || turn.CloseReason.Code != want {
			t.Fatalf("%v: close reason %+v, want %s", cause, turn.CloseReason, want)
		}
		if status, _ := StatusFromCloseCode(want); turn.Status != status {
			t.Fatalf("%v: status %s, want %s", cause, turn.Status, status)
		}
	}
	if IsCancelError(errors.New("boom")) {
		t.Fatal("a plain error is not a cancellation")
	}
}
