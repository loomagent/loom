package loom_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/loomagent/loom"
)

func newEchoTool() *loom.Tool {
	value := loom.String("value").Required().Desc("Value to echo back.")
	return loom.NewArgsTool(loom.MustArgsContract("echo", value), "echo back",
		time.Minute,
		func(_ context.Context, args loom.Args) (string, error) {
			return `{"got":"` + value.Get(args) + `"}`, nil
		},
	)
}

func newFailingTool() *loom.Tool {
	return loom.NewArgsTool(loom.MustArgsContract("bad"), "always fail",
		time.Minute,
		func(context.Context, loom.Args) (string, error) {
			return "", errors.New("boom")
		},
	)
}

// ===== ExecuteToolCalls, the ReAct case =====

func TestExecuteToolCalls_Success(t *testing.T) {
	t.Parallel()

	reg := loom.NewToolRegistry()
	_ = reg.Register(newEchoTool())

	turn, _ := loom.Run(t.Context(), func(ctx context.Context, w loom.TurnWriter, _ []loom.Turn, _ loom.UserMessage) error {
		// the model returned two tool calls
		calls := []loom.ToolCall{
			{ID: "llm_c1", Name: "echo", Arguments: `{"value":"a"}`},
			{ID: "llm_c2", Name: "echo", Arguments: `{"value":"b"}`},
		}
		results, err := loom.ExecuteToolCalls(ctx, w, reg, calls)
		if err != nil {
			return err
		}
		if len(results) != 2 {
			t.Fatalf("results len = %d", len(results))
		}
		if results[0].Output != `{"got":"a"}` || results[1].Output != `{"got":"b"}` {
			t.Errorf("outputs: %+v", results)
		}
		return w.FinalAnswer(ctx, "ok")
	}, loom.RunOptions{ConversationID: "conv_test", Input: loom.TextUserMessage("x"), Sinks: nil, History: nil, TurnIndex: 0, Metadata: nil, OnSinkErr: nil, StrictSink: false, CaptureContent: false, AgentName: "", SpanAttributes: nil})

	if turn == nil {
		t.Fatalf("Run returned nil turn")
	}
	if turn.Status != loom.TurnStatusCompleted {
		t.Fatalf("status: %v", turn.Status)
	}
	// expected: tool_call(c1), tool_result(c1), tool_call(c2), tool_result(c2), final_answer
	if len(turn.Items) != 5 {
		t.Fatalf("items: %d", len(turn.Items))
	}
	if turn.Items[0].ToolCallID != "llm_c1" {
		t.Errorf("first tool_call ID: %s", turn.Items[0].ToolCallID)
	}
	if turn.Items[2].ToolCallID != "llm_c2" {
		t.Errorf("second tool_call ID: %s", turn.Items[2].ToolCallID)
	}
}

func TestExecuteToolCalls_ToolFails(t *testing.T) {
	t.Parallel()

	reg := loom.NewToolRegistry()
	_ = reg.Register(newFailingTool())

	turn, _ := loom.Run(t.Context(), func(ctx context.Context, w loom.TurnWriter, _ []loom.Turn, _ loom.UserMessage) error {
		calls := []loom.ToolCall{{ID: "c1", Name: "bad", Arguments: "{}"}}
		results, _ := loom.ExecuteToolCalls(ctx, w, reg, calls)
		if results[0].Err == nil {
			t.Error("expected err")
		}
		return w.FinalAnswer(ctx, "ok")
	}, loom.RunOptions{ConversationID: "conv_test", Input: loom.TextUserMessage("x"), Sinks: nil, History: nil, TurnIndex: 0, Metadata: nil, OnSinkErr: nil, StrictSink: false, CaptureContent: false, AgentName: "", SpanAttributes: nil})

	if turn == nil {
		t.Fatalf("Run returned nil turn")
	}
	tr := turn.Items[1]
	if tr.Status != loom.ItemStatusFailed || tr.Error == nil || tr.Error.Code != "tool_failed" {
		t.Errorf("tool_result: %+v", tr)
	}
}

// ===== RunToolByName, the code-orchestration case =====

func TestRunToolByName_Success(t *testing.T) {
	t.Parallel()

	reg := loom.NewToolRegistry()
	query := loom.String("query").Required().Desc("Query text.")
	_ = reg.Register(loom.NewArgsTool(loom.MustArgsContract("query", query), "q",
		time.Minute,
		func(_ context.Context, args loom.Args) (string, error) {
			return `{"query":"` + query.Get(args) + `"}`, nil
		},
	))

	turn, _ := loom.Run(t.Context(), func(ctx context.Context, w loom.TurnWriter, _ []loom.Turn, _ loom.UserMessage) error {
		output, err := loom.RunToolByName(ctx, w, "query 1", reg, "query", map[string]any{"query": "ai"})
		if err != nil {
			return err
		}
		if output != `{"query":"ai"}` {
			t.Errorf("output: %s", output)
		}
		// call again to check that the call ID increments
		output2, _ := loom.RunToolByName(ctx, w, "query 2", reg, "query", map[string]any{"query": "ml"})
		if output2 != `{"query":"ml"}` {
			t.Errorf("output2: %s", output2)
		}
		return w.FinalAnswer(ctx, "ok")
	}, loom.RunOptions{ConversationID: "conv_test", Input: loom.TextUserMessage("x"), Sinks: nil, History: nil, TurnIndex: 0, Metadata: nil, OnSinkErr: nil, StrictSink: false, CaptureContent: false, AgentName: "", SpanAttributes: nil})

	if turn == nil {
		t.Fatalf("Run returned nil turn")
	}
	// turn[0].tool_call[0] call ID should be "call_0", the second "call_1"
	if turn.Items[0].ToolCallID != "call_0" {
		t.Errorf("first callID: %s", turn.Items[0].ToolCallID)
	}
	if turn.Items[2].ToolCallID != "call_1" {
		t.Errorf("second callID: %s", turn.Items[2].ToolCallID)
	}
}

func TestRunToolByName_NotFound(t *testing.T) {
	t.Parallel()

	reg := loom.NewToolRegistry()

	turn, _ := loom.Run(t.Context(), func(ctx context.Context, w loom.TurnWriter, _ []loom.Turn, _ loom.UserMessage) error {
		_, err := loom.RunToolByName(ctx, w, "x", reg, "missing", map[string]string{})
		if err == nil {
			t.Error("expected err")
		}
		return w.FinalAnswer(ctx, "ok")
	}, loom.RunOptions{ConversationID: "conv_test", Input: loom.TextUserMessage("x"), Sinks: nil, History: nil, TurnIndex: 0, Metadata: nil, OnSinkErr: nil, StrictSink: false, CaptureContent: false, AgentName: "", SpanAttributes: nil})

	if turn == nil {
		t.Fatalf("Run returned nil turn")
	}
	tr := turn.Items[1]
	if tr.Error == nil || tr.Error.Code != "tool_not_found" {
		t.Errorf("tool_result.Error: %+v", tr.Error)
	}
}

// The helpers validate what they need instead of panicking on a nil writer or registry, which is
// how the rest of the framework reports a missing dependency.
func TestToolHelpersRejectMissingDependencies(t *testing.T) {
	t.Parallel()
	if _, err := loom.ExecuteToolCalls(t.Context(), nil, loom.NewToolRegistry(), nil); err == nil {
		t.Error("ExecuteToolCalls accepted a nil writer")
	}
	if _, err := loom.RunToolByName(t.Context(), nil, "label", loom.NewToolRegistry(), "missing", nil); err == nil {
		t.Error("RunToolByName accepted a nil writer")
	}
	if _, err := loom.Run(t.Context(), func(ctx context.Context, w loom.TurnWriter, _ []loom.Turn, _ loom.UserMessage) error {
		if _, err := loom.ExecuteToolCalls(ctx, w, nil, nil); err == nil {
			t.Error("ExecuteToolCalls accepted a nil registry")
		}
		if _, err := loom.RunToolByName(ctx, w, "label", nil, "missing", nil); err == nil {
			t.Error("RunToolByName accepted a nil registry")
		}
		return nil
	}, loom.RunOptions{ConversationID: "tool-helper-dependencies", Sinks: nil, History: nil, Input: loom.UserMessage{Parts: nil, Source: "", Purpose: ""}, TurnIndex: 0, Metadata: nil, OnSinkErr: nil, StrictSink: false, CaptureContent: false, AgentName: "", SpanAttributes: nil}); err != nil {
		t.Fatalf("Run: %v", err)
	}
}
