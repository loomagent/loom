package loom

import (
	"context"
	"fmt"
	"testing"

	"go.opentelemetry.io/otel/codes"
)

func TestCancelledModelCallToolAndStepAreNotErrors(t *testing.T) {
	rec := installRecorder(t)
	ctx, cancel := context.WithCancel(context.Background())
	tool := NewArgsTool(MustArgsContract("slow"), "Slow.", func(ctx context.Context, _ Args) (string, error) {
		cancel()
		return "", fmt.Errorf("search: %w", ctx.Err())
	})
	_, _ = Run(ctx, func(ctx context.Context, w TurnWriter, _ []Turn, _ UserMessage) error {
		return w.Step(ctx, "s", func(ctx context.Context, s Step) error {
			_, err := ExecuteToolCalls(ctx, s, NewToolRegistry(tool), []ToolCall{{ID: "c", Name: "slow", Arguments: "{}"}})
			return err
		})
	}, RunOptions{ConversationID: "conv", CaptureContent: true})
	kinds := spansByKind(rec)
	for _, kind := range []string{spanKindTool, spanKindStep, spanKindAgent} {
		for _, s := range kinds[kind] {
			if s.Status().Code == codes.Error {
				t.Fatalf("%s span %q is an error after cancellation: %v", kind, s.Name(), s.Status())
			}
		}
	}
	tl := spanAttrs(kinds[spanKindTool][0])
	if tl[attrGenAIToolFinished].AsString() != "cancelled" || !tl[attrLoomCancelled].AsBool() {
		t.Fatalf("tool attrs: %v", tl)
	}
}
