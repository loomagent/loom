package loom_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"testing/synctest"

	"github.com/loomagent/loom"
)

func Test_user_sees_specific_failure_reason_through_wrapped_errors(t *testing.T) {
	t.Parallel()

	for _, scenario := range []struct {
		name  string
		cause error
		code  loom.CloseCode
	}{
		{"provider content rejection", loom.ErrSensitiveContentRisk, loom.CloseCodeContentFilter},
		{"output moderation", loom.ErrContentFilter, loom.CloseCodeContentFilter},
		{"truncated output", loom.ErrOutputTruncated, loom.CloseCodeOutputTruncated},
		{"ordinary error", errors.New("invalid messages"), loom.CloseCodeAgentError},
	} {
		t.Run("user "+scenario.name, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				// Given a provider-neutral failure wrapped by the execution layers.
				cause := fmt.Errorf("react step: %w", fmt.Errorf("model call: %w", scenario.cause))
				// When the user's turn fails without a committed final answer.
				turn, err := loom.Run(t.Context(), func(context.Context, loom.TurnWriter, []loom.Turn, loom.UserMessage) error {
					return cause
				}, loom.RunOptions{ConversationID: "fixture", Input: loom.TextUserMessage("user task"), Sinks: nil, History: nil, TurnIndex: 0, Metadata: nil, OnSinkErr: nil, StrictSink: false, CaptureContent: false, AgentName: "", SpanAttributes: nil})
				// Then the specific close code and original cause survive to the caller.
				if turn == nil || turn.Status != loom.TurnStatusFailed || turn.CloseReason == nil || turn.CloseReason.Code != scenario.code {
					t.Fatalf("turn=%+v want failed/%s", turn, scenario.code)
				}
				if !errors.Is(err, scenario.cause) || !errors.Is(turn.CloseReason.Cause, scenario.cause) {
					t.Fatal("original classified cause was lost")
				}
			})
		})
	}
}
