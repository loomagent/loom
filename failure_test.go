package loom_test

import (
	"bytes"
	"context"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/loomagent/loom"
)

func newVendorFailureTool() *loom.Tool {
	return loom.NewArgsTool(loom.MustArgsContract("search"), "fails with provider details",
		time.Minute,
		func(context.Context, loom.Args) (string, error) {
			return "", loom.Fail(
				errVendorQuota,
				"the search tool is temporarily unavailable",
				loom.PublicKey("SEARCH_DOWN"),
			)
		},
	)
}

// errVendorQuota is the shared raw cause the vendor-failure tool wraps, so tests can
// assert [errors.Is] against the very instance.
var errVendorQuota = errors.New("vendor X upstream: 500 quota exceeded")

// ===== Fail / FailureOf =====

func TestFailureOf_FindsOutermostFailureError(t *testing.T) {
	t.Parallel()
	cause := errors.New("vendor X upstream: 500")
	inner := loom.Fail(cause, "inner text", loom.PublicKey("INNER"))
	outer := loom.Fail(inner, "outer text", loom.PublicKey("OUTER"))

	wrapped := fmt.Errorf("step: %w", fmt.Errorf("tools: %w", outer))

	fe, ok := loom.FailureOf(wrapped)
	if !ok {
		t.Fatal("FailureOf did not find a FailureError through two %w wrappings")
	}
	// The outermost FailureError is the one nearest the caller, which is the
	// boundary that supplied the final texts.
	if fe != outer { //nolint:errorlint // which FailureError is returned is the behavior under test
		t.Fatalf("FailureOf returned %p, want the outer FailureError %p", fe, outer)
	}
	if fe.Model != "outer text" || fe.Public != "OUTER" {
		t.Fatalf("outermost fields: %+v", fe)
	}
	if !errors.Is(wrapped, cause) || !errors.Is(wrapped, inner) {
		t.Fatal("the chain no longer reaches the wrapped errors")
	}

	if _, failureOfOK := loom.FailureOf(errors.New("plain")); failureOfOK {
		t.Error("FailureOf matched a plain error")
	}
	if _, failureOfOK := loom.FailureOf(fmt.Errorf("wrap: %w", errors.New("plain"))); failureOfOK {
		t.Error("FailureOf matched a wrapped plain error")
	}
	if _, failureOfOK := loom.FailureOf(nil); failureOfOK {
		t.Error("FailureOf matched nil")
	}
}

func TestFailureError_ErrorText(t *testing.T) {
	t.Parallel()
	cause := errors.New("vendor X upstream: 500")
	if got := loom.Fail(cause, "model text", loom.PublicKey("C")).Error(); got != "vendor X upstream: 500" {
		t.Errorf("Error with cause = %q, want the cause text", got)
	}
	if got := loom.Fail(nil, "model text", loom.PublicKey("C")).Error(); got != "model text" {
		t.Errorf("Error without cause = %q, want the model text", got)
	}
}

func TestFailureItemError_EmptyTextsKeepRawError(t *testing.T) {
	t.Parallel()
	err := loom.Fail(errors.New("raw detail"), "", loom.PublicKey(""))
	itemErr := toolFailureItem(t, err)
	if itemErr.Message != "raw detail" || itemErr.Detail != "raw detail" {
		t.Errorf("message/detail: %+v", itemErr)
	}
	if itemErr.Public != "" {
		t.Errorf("empty key must stay empty: %q", itemErr.Public)
	}
}

// ===== Tool failure → ItemError =====

// toolFailureItem runs a turn whose only tool call fails with err and returns the error
// the tool_result item stores.
func toolFailureItem(t *testing.T, err error) *loom.ItemError {
	t.Helper()
	tool := loom.NewArgsTool(loom.MustArgsContract("fail"), "Fails.", time.Minute, func(context.Context, loom.Args) (string, error) {
		return "", err
	})
	turn, _ := loom.Run(t.Context(), func(ctx context.Context, w loom.TurnWriter, _ []loom.Turn, _ loom.UserMessage) error {
		if _, executeErr := loom.ExecuteToolCalls(ctx, w, loom.NewToolRegistry(tool), []loom.ToolCall{{ID: "c1", Name: "fail", Arguments: "{}"}}); executeErr != nil {
			return executeErr
		}
		return w.FinalAnswer(ctx, "ok")
	}, loom.RunOptions{ConversationID: "conv_test", Input: loom.TextUserMessage("x"), Sinks: nil, History: nil, TurnIndex: 0, Metadata: nil, OnSinkErr: nil, StrictSink: false, CaptureContent: false, AgentName: "", SpanAttributes: nil})
	if turn == nil || len(turn.Items) < 2 || turn.Items[1].Error == nil {
		t.Fatalf("tool_result has no error: %+v", turn)
	}
	return turn.Items[1].Error
}

func TestExecuteToolCalls_FailureErrorTexts(t *testing.T) {
	t.Parallel()

	reg := loom.NewToolRegistry()
	_ = reg.Register(newVendorFailureTool())

	turn, _ := loom.Run(t.Context(), func(ctx context.Context, w loom.TurnWriter, _ []loom.Turn, _ loom.UserMessage) error {
		results, err := loom.ExecuteToolCalls(ctx, w, reg, []loom.ToolCall{{ID: "c1", Name: "search", Arguments: "{}"}})
		if err != nil {
			return err
		}
		cause := errVendorQuota
		if !errors.Is(results[0].Err, cause) {
			t.Error("the returned error no longer reaches the cause")
		}
		return w.FinalAnswer(ctx, "ok")
	}, loom.RunOptions{ConversationID: "conv_test", Input: loom.TextUserMessage("x"), Sinks: nil, History: nil, TurnIndex: 0, Metadata: nil, OnSinkErr: nil, StrictSink: false, CaptureContent: false, AgentName: "", SpanAttributes: nil})

	if turn == nil {
		t.Fatalf("Run returned nil turn")
	}
	itemErr := turn.Items[1].Error
	if itemErr == nil {
		t.Fatalf("tool_result has no error: %+v", turn.Items[1])
	}
	if itemErr.Code != "tool_failed" {
		t.Errorf("code = %q, want tool_failed", itemErr.Code)
	}
	if itemErr.Message != "the search tool is temporarily unavailable" {
		t.Errorf("message = %q, want the model-facing text", itemErr.Message)
	}
	if itemErr.Detail != "vendor X upstream: 500 quota exceeded" {
		t.Errorf("detail = %q, want the raw cause text", itemErr.Detail)
	}
	if itemErr.Public != "SEARCH_DOWN" {
		t.Errorf("public: %+v", itemErr.Public)
	}
}

func TestExecuteToolCalls_PlainErrorUnchanged(t *testing.T) {
	t.Parallel()

	reg := loom.NewToolRegistry()
	_ = reg.Register(newFailingTool())

	turn, _ := loom.Run(t.Context(), func(ctx context.Context, w loom.TurnWriter, _ []loom.Turn, _ loom.UserMessage) error {
		_, err := loom.ExecuteToolCalls(ctx, w, reg, []loom.ToolCall{{ID: "c1", Name: "bad", Arguments: "{}"}})
		if err != nil {
			return err
		}
		return w.FinalAnswer(ctx, "ok")
	}, loom.RunOptions{ConversationID: "conv_test", Input: loom.TextUserMessage("x"), Sinks: nil, History: nil, TurnIndex: 0, Metadata: nil, OnSinkErr: nil, StrictSink: false, CaptureContent: false, AgentName: "", SpanAttributes: nil})

	itemErr := turn.Items[1].Error
	if itemErr == nil {
		t.Fatalf("tool_result has no error")
	}
	if itemErr.Code != "tool_failed" || itemErr.Message != "boom" || itemErr.Detail != "boom" {
		t.Errorf("item error: %+v", itemErr)
	}
	if itemErr.Public != "" {
		t.Errorf("plain error must not grow a public key: %q", itemErr.Public)
	}
}

func TestExecuteToolCalls_InvalidArgumentsCode(t *testing.T) {
	t.Parallel()

	reg := loom.NewToolRegistry()
	value := loom.String("value").Required().Desc("Value to echo back.")
	_ = reg.Register(loom.NewArgsTool(loom.MustArgsContract("echo", value), "echo back",
		time.Minute,
		func(_ context.Context, args loom.Args) (string, error) {
			return `{"got":"` + value.Get(args) + `"}`, nil
		},
	))

	var results []loom.ToolExecResult
	turn, _ := loom.Run(t.Context(), func(ctx context.Context, w loom.TurnWriter, _ []loom.Turn, _ loom.UserMessage) error {
		// the model omitted the required "value" argument
		var err error
		results, err = loom.ExecuteToolCalls(ctx, w, reg, []loom.ToolCall{{ID: "c1", Name: "echo", Arguments: `{}`}})
		if err != nil {
			return err
		}
		if argErr, ok := errors.AsType[*loom.ToolArgumentError](results[0].Err); !ok || argErr.Tool != "echo" {
			t.Errorf("invoke error = %v, want *ToolArgumentError for tool echo", results[0].Err)
		}
		return w.FinalAnswer(ctx, "ok")
	}, loom.RunOptions{ConversationID: "conv_test", Input: loom.TextUserMessage("x"), Sinks: nil, History: nil, TurnIndex: 0, Metadata: nil, OnSinkErr: nil, StrictSink: false, CaptureContent: false, AgentName: "", SpanAttributes: nil})

	itemErr := turn.Items[1].Error
	if itemErr == nil {
		t.Fatalf("tool_result has no error")
	}
	if itemErr.Code != "invalid_arguments" {
		t.Errorf("code = %q, want invalid_arguments", itemErr.Code)
	}
	if !strings.Contains(itemErr.Message, "value") {
		t.Errorf("message = %q, want the raw argument guidance mentioning the field", itemErr.Message)
	}
	if itemErr.Detail != itemErr.Message {
		t.Errorf("detail = %q, want the same raw text as message", itemErr.Detail)
	}
	if itemErr.Public != "" {
		t.Errorf("argument rejection must not grow a public key: %q", itemErr.Public)
	}
	// An unwrapped argument error keeps its verbatim guidance both in the stored
	// ItemError and in what the model is fed.
	raw := results[0].Err.Error()
	if itemErr.Message != raw {
		t.Errorf("message = %q, want the verbatim argument error %q", itemErr.Message, raw)
	}
	msgs := loom.AppendAssistantTurn(nil, &loom.ChatResponse{Content: "", ReasoningContent: "", ReasoningDetails: nil, ToolCalls: nil, FinishReason: "", Usage: loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, Model: ""}, results)
	if len(msgs) != 2 {
		t.Fatalf("msgs: %+v", msgs)
	}
	if want := "tool execution error: " + raw; loom.TextOf(msgs[1].Parts) != want {
		t.Errorf("fed content = %q, want %q", loom.TextOf(msgs[1].Parts), want)
	}
}

// TestExecuteToolCalls_WrappedArgumentErrorKeepsModelText covers a product tool
// that wraps its ToolArgumentError in a FailureError: the code still classifies
// as invalid_arguments, and the stored ItemError.Message is exactly the text the
// model is fed — one modelText, no special case.
func TestExecuteToolCalls_WrappedArgumentErrorKeepsModelText(t *testing.T) {
	t.Parallel()

	argErr := &loom.ToolArgumentError{
		Tool:              "echo",
		Kind:              loom.ToolArgumentErrorSchema,
		Issues:            []loom.ToolArgumentIssue{{Field: "value", Rule: "required", Message: "value is required", Code: ""}},
		ExpectedArguments: "",
		ExampleArguments:  "",
		Err:               nil,
	}
	reg := loom.NewToolRegistry()
	_ = reg.Register(loom.NewArgsTool(loom.MustArgsContract("echo"), "echo back",
		time.Minute,
		func(context.Context, loom.Args) (string, error) {
			return "", loom.Fail(argErr, "fix the arguments and call again",
				loom.PublicKey("BAD_ARGUMENTS"))
		},
	))

	var results []loom.ToolExecResult
	turn, _ := loom.Run(t.Context(), func(ctx context.Context, w loom.TurnWriter, _ []loom.Turn, _ loom.UserMessage) error {
		var err error
		results, err = loom.ExecuteToolCalls(ctx, w, reg, []loom.ToolCall{{ID: "c1", Name: "echo", Arguments: `{}`}})
		if err != nil {
			return err
		}
		return w.FinalAnswer(ctx, "ok")
	}, loom.RunOptions{ConversationID: "conv_test", Input: loom.TextUserMessage("x"), Sinks: nil, History: nil, TurnIndex: 0, Metadata: nil, OnSinkErr: nil, StrictSink: false, CaptureContent: false, AgentName: "", SpanAttributes: nil})

	if turn == nil {
		t.Fatalf("Run returned nil turn")
	}
	itemErr := turn.Items[1].Error
	if itemErr == nil {
		t.Fatalf("tool_result has no error")
	}
	if itemErr.Code != "invalid_arguments" {
		t.Errorf("code = %q, want invalid_arguments", itemErr.Code)
	}
	if itemErr.Message != "fix the arguments and call again" {
		t.Errorf("message = %q, want the model-facing text", itemErr.Message)
	}
	if itemErr.Detail != argErr.Error() {
		t.Errorf("detail = %q, want the raw argument error text", itemErr.Detail)
	}
	if itemErr.Public != "BAD_ARGUMENTS" {
		t.Errorf("public: %+v", itemErr.Public)
	}
	msgs := loom.AppendAssistantTurn(nil, &loom.ChatResponse{Content: "", ReasoningContent: "", ReasoningDetails: nil, ToolCalls: nil, FinishReason: "", Usage: loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, Model: ""}, results)
	if len(msgs) != 2 {
		t.Fatalf("msgs: %+v", msgs)
	}
	if want := "tool execution error: " + itemErr.Message; loom.TextOf(msgs[1].Parts) != want {
		t.Errorf("fed content = %q, want the stored message %q", loom.TextOf(msgs[1].Parts), want)
	}
	if strings.Contains(loom.TextOf(msgs[1].Parts), "invalid arguments for tool") {
		t.Errorf("fed content = %q must not fall back to the raw argument error", loom.TextOf(msgs[1].Parts))
	}
}

// ===== Model-facing tool message =====

// TestModelTextMatchesFedBackToolMessage is the invariant behind ItemError.Message
// and AppendAssistantTurn: whatever the error shape, the text the model is fed is
// "tool execution error: " plus exactly the stored message. Both go through
// modelText, so they cannot drift apart.
func TestModelTextMatchesFedBackToolMessage(t *testing.T) {
	t.Parallel()
	cases := map[string]error{
		"plain error":              errors.New("boom"),
		"failure error":            loom.Fail(errVendorQuota, "the search tool is temporarily unavailable", loom.PublicKey("SEARCH_DOWN")),
		"failure with empty model": loom.Fail(errVendorQuota, "", loom.PublicKey("SEARCH_DOWN")),
		"argument error": &loom.ToolArgumentError{
			Tool:              "echo",
			Issues:            []loom.ToolArgumentIssue{{Field: "value", Rule: "required", Message: "value is required", Code: ""}},
			Kind:              "",
			ExpectedArguments: "",
			ExampleArguments:  "",
			Err:               nil,
		},
	}
	for name, err := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			itemErr := toolFailureItem(t, err)
			msgs := loom.AppendAssistantTurn(nil, &loom.ChatResponse{Content: "", ReasoningContent: "", ReasoningDetails: nil, ToolCalls: nil, FinishReason: "", Usage: loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, Model: ""}, []loom.ToolExecResult{{Call: loom.ToolCall{ID: "c1", Name: "", Arguments: ""}, Err: err, Output: ""}})
			if len(msgs) != 2 || msgs[1].Role != loom.RoleTool {
				t.Fatalf("msgs: %+v", msgs)
			}
			if want := "tool execution error: " + itemErr.Message; loom.TextOf(msgs[1].Parts) != want {
				t.Errorf("fed content = %q, want the stored message %q", loom.TextOf(msgs[1].Parts), want)
			}
		})
	}
}

func TestAppendAssistantTurn_FailureErrorModelText(t *testing.T) {
	t.Parallel()
	cause := errors.New("vendor X upstream: 500 quota exceeded")
	results := []loom.ToolExecResult{{
		Call:   loom.ToolCall{ID: "c1", Name: "search", Arguments: ""},
		Err:    loom.Fail(cause, "the search tool is temporarily unavailable", loom.PublicKey("SEARCH_DOWN")),
		Output: "",
	}}
	msgs := loom.AppendAssistantTurn(nil, &loom.ChatResponse{Content: "", ReasoningContent: "", ReasoningDetails: nil, ToolCalls: nil, FinishReason: "", Usage: loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, Model: ""}, results)
	if len(msgs) != 2 || msgs[1].Role != loom.RoleTool || msgs[1].ToolCallID != "c1" {
		t.Fatalf("msgs: %+v", msgs)
	}
	if !strings.Contains(loom.TextOf(msgs[1].Parts), "the search tool is temporarily unavailable") {
		t.Errorf("content = %q, want it to carry the model-facing text", loom.TextOf(msgs[1].Parts))
	}
	if strings.Contains(loom.TextOf(msgs[1].Parts), "vendor X") {
		t.Errorf("content = %q, must not carry the raw cause text", loom.TextOf(msgs[1].Parts))
	}
}

func TestAppendAssistantTurn_PlainErrorUnchanged(t *testing.T) {
	t.Parallel()
	results := []loom.ToolExecResult{{Call: loom.ToolCall{ID: "c1", Name: "", Arguments: ""}, Err: errors.New("boom"), Output: ""}}
	msgs := loom.AppendAssistantTurn(nil, &loom.ChatResponse{Content: "", ReasoningContent: "", ReasoningDetails: nil, ToolCalls: nil, FinishReason: "", Usage: loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, Model: ""}, results)
	if loom.TextOf(msgs[1].Parts) != "tool execution error: boom" {
		t.Errorf("content = %q, want the raw error text as before", loom.TextOf(msgs[1].Parts))
	}
}

// ===== Handler failure → CloseReason =====

func TestRun_HandlerFailureErrorFillsCloseReasonPublic(t *testing.T) {
	t.Parallel()

	cause := errors.New("worker panic: nil deref at vendor.go:42")
	handlerErr := loom.Fail(fmt.Errorf("plan phase: %w", cause), "the task could not be finished",
		loom.PublicKey("TASK_FAILED"))

	turn, err := loom.Run(t.Context(), func(context.Context, loom.TurnWriter, []loom.Turn, loom.UserMessage) error {
		return handlerErr
	}, loom.RunOptions{ConversationID: "conv_test", Input: loom.TextUserMessage("x"), Sinks: nil, History: nil, TurnIndex: 0, Metadata: nil, OnSinkErr: nil, StrictSink: false, CaptureContent: false, AgentName: "", SpanAttributes: nil})

	if turn == nil || turn.Status != loom.TurnStatusFailed || turn.CloseReason == nil {
		t.Fatalf("turn: %+v", turn)
	}
	cr := turn.CloseReason
	if cr.Code != loom.CloseCodeAgentError {
		t.Errorf("code = %q, want agent_error", cr.Code)
	}
	// Message stays the raw text: FailureError.Error is the cause's text.
	if cr.Message != handlerErr.Error() || !strings.Contains(cr.Message, "worker panic") {
		t.Errorf("message = %q, want the raw error text", cr.Message)
	}
	if cr.Public != "TASK_FAILED" {
		t.Errorf("public: %+v", cr.Public)
	}
	if !errors.Is(cr.Cause, cause) || !errors.Is(err, cause) {
		t.Error("the close reason and Run's error no longer reach the cause")
	}
}

func TestRun_PlainHandlerErrorHasNoPublic(t *testing.T) {
	t.Parallel()

	turn, _ := loom.Run(t.Context(), func(context.Context, loom.TurnWriter, []loom.Turn, loom.UserMessage) error {
		return errors.New("boom")
	}, loom.RunOptions{ConversationID: "conv_test", Input: loom.TextUserMessage("x"), Sinks: nil, History: nil, TurnIndex: 0, Metadata: nil, OnSinkErr: nil, StrictSink: false, CaptureContent: false, AgentName: "", SpanAttributes: nil})

	if cr := turn.CloseReason; cr == nil || cr.Message != "boom" || cr.Public != "" {
		t.Errorf("close reason: %+v", cr)
	}
}

// ===== Step and streaming closures =====

func TestStep_FailureErrorTexts(t *testing.T) {
	t.Parallel()

	cause := errors.New("vendor X upstream: refused")
	stepErr := loom.Fail(cause, "the lookup step failed", loom.PublicKey("LOOKUP_FAILED"))

	turn, _ := loom.Run(t.Context(), func(ctx context.Context, w loom.TurnWriter, _ []loom.Turn, _ loom.UserMessage) error {
		_ = w.Step(ctx, "lookup", func(context.Context, loom.Step) error { return stepErr })
		return w.FinalAnswer(ctx, "ok")
	}, loom.RunOptions{ConversationID: "conv_test", Input: loom.TextUserMessage("x"), Sinks: nil, History: nil, TurnIndex: 0, Metadata: nil, OnSinkErr: nil, StrictSink: false, CaptureContent: false, AgentName: "", SpanAttributes: nil})

	step := turn.Items[0]
	if step.Kind != loom.ItemKindStep || step.Status != loom.ItemStatusFailed || step.Error == nil {
		t.Fatalf("step item: %+v", step)
	}
	if step.Error.Code != "step_failed" {
		t.Errorf("code = %q, want step_failed", step.Error.Code)
	}
	if step.Error.Message != "the lookup step failed" {
		t.Errorf("message = %q, want the model-facing text", step.Error.Message)
	}
	if step.Error.Detail != "vendor X upstream: refused" {
		t.Errorf("detail = %q, want the raw cause text", step.Error.Detail)
	}
	if step.Error.Public != "LOOKUP_FAILED" {
		t.Errorf("public: %+v", step.Error.Public)
	}
}

func TestStreamReasoning_FailureErrorTexts(t *testing.T) {
	t.Parallel()

	cause := errors.New("vendor X stream: connection reset")
	streamErr := loom.Fail(cause, "the response stream was interrupted", loom.PublicKey("STREAM_DOWN"))

	turn, _ := loom.Run(t.Context(), func(ctx context.Context, w loom.TurnWriter, _ []loom.Turn, _ loom.UserMessage) error {
		_ = w.StreamReasoning(ctx, "think", func(loom.ReasoningStream) error { return streamErr })
		return w.FinalAnswer(ctx, "ok")
	}, loom.RunOptions{ConversationID: "conv_test", Input: loom.TextUserMessage("x"), Sinks: nil, History: nil, TurnIndex: 0, Metadata: nil, OnSinkErr: nil, StrictSink: false, CaptureContent: false, AgentName: "", SpanAttributes: nil})

	reasoning := turn.Items[0]
	if reasoning.Kind != loom.ItemKindReasoning || reasoning.Status != loom.ItemStatusFailed || reasoning.Error == nil {
		t.Fatalf("reasoning item: %+v", reasoning)
	}
	if reasoning.Error.Code != "stream_failed" {
		t.Errorf("code = %q, want stream_failed", reasoning.Error.Code)
	}
	if reasoning.Error.Message != "the response stream was interrupted" {
		t.Errorf("message = %q, want the model-facing text", reasoning.Error.Message)
	}
	if reasoning.Error.Detail != "vendor X stream: connection reset" {
		t.Errorf("detail = %q, want the raw cause text", reasoning.Error.Detail)
	}
	if reasoning.Error.Public != "STREAM_DOWN" {
		t.Errorf("public: %+v", reasoning.Error.Public)
	}
}

// ===== Serialization =====

func TestItemError_JSONExcludesDetail(t *testing.T) {
	t.Parallel()
	itemErr := &loom.ItemError{
		Code:    "tool_failed",
		Message: "the search tool is temporarily unavailable",
		Detail:  "vendor X upstream: 500 quota exceeded",
		Public:  "SEARCH_DOWN",
	}

	data, err := jsonv2.Marshal(itemErr)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if bytes.Contains(data, []byte("vendor X upstream: 500 quota exceeded")) {
		t.Errorf("payload %s leaks the raw detail", data)
	}
	if bytes.Contains(data, []byte("Detail")) {
		t.Errorf("payload %s carries a Detail key", data)
	}
	var fields map[string]any
	if unmarshalErr := jsonv2.Unmarshal(data, &fields); unmarshalErr != nil {
		t.Fatalf("unmarshal back: %v", unmarshalErr)
	}
	for _, key := range []string{"Code", "Message", "Public"} {
		if _, ok := fields[key]; !ok {
			t.Errorf("payload %s lost key %q", data, key)
		}
	}
	if fields["Public"] != "SEARCH_DOWN" {
		t.Errorf("payload %s lost the public key", data)
	}

	// An empty Public omits the field entirely rather than serializing null.
	plain, err := jsonv2.Marshal(&loom.ItemError{Code: "tool_failed", Message: "boom", Detail: "boom", Public: ""})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if bytes.Contains(plain, []byte("Public")) || bytes.Contains(plain, []byte("Detail")) {
		t.Errorf("payload %s must omit Public and Detail", plain)
	}
}
