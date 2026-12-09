package loom_test

import (
	"context"
	"testing"

	"github.com/loomagent/loom"
)

func TestUserSeesPolicyFailureWithoutSuccessfulTurn(t *testing.T) {
	t.Parallel()

	// Given a host policy rejection, a visible reply must still be a failed turn.
	turn, err := loom.Run(t.Context(), func(ctx context.Context, w loom.TurnWriter, _ []loom.Turn, _ loom.UserMessage) error {
		return w.Fail(ctx, "Cannot complete this request.", loom.CloseCode("host_policy_rejected"))
	}, loom.RunOptions{ConversationID: "failure", Input: loom.TextUserMessage("request"), Sinks: nil, History: nil, TurnIndex: 0, Metadata: nil, OnSinkErr: nil, StrictSink: false, CaptureContent: false, AgentName: "", SpanAttributes: nil})
	if err != nil {
		t.Fatal(err)
	}
	if turn.Status != loom.TurnStatusFailed || turn.CloseReason.Code != "host_policy_rejected" {
		t.Fatalf("outcome=%+v", turn)
	}
	if len(turn.Items) != 1 || turn.Items[0].Text != "Cannot complete this request." {
		t.Fatalf("reply=%+v", turn.Items)
	}
}
