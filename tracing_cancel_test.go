package loom_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"go.opentelemetry.io/otel/codes"

	"github.com/loomagent/loom"
)

//nolint:paralleltest // installs the process-wide OpenTelemetry TracerProvider the spans are read from
func TestCancelledModelCallToolAndStepAreNotErrors(t *testing.T) {
	rec := installRecorder(t)
	ctx, cancel := context.WithCancel(t.Context())
	tool := loom.NewArgsTool(loom.MustArgsContract("slow"), "Slow.", time.Minute, func(ctx context.Context, _ loom.Args) (string, error) {
		cancel()
		return "", fmt.Errorf("search: %w", ctx.Err())
	})
	_, _ = loom.Run(ctx, func(ctx context.Context, w loom.TurnWriter, _ []loom.Turn, _ loom.UserMessage) error {
		return w.Step(ctx, "s", func(ctx context.Context, s loom.Step) error {
			_, err := loom.ExecuteToolCalls(ctx, s, loom.NewToolRegistry(tool), []loom.ToolCall{{ID: "c", Name: "slow", Arguments: "{}"}})
			return err
		})
	}, loom.RunOptions{ConversationID: "conv", CaptureContent: true, Sinks: nil, History: nil, Input: loom.UserMessage{Parts: nil, Source: "", Purpose: ""}, TurnIndex: 0, Metadata: nil, OnSinkErr: nil, StrictSink: false, AgentName: "", SpanAttributes: nil})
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
