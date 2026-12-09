package loom_test

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/loomagent/loom"
)

// blockingModel waits for its ctx, which is how a per-attempt deadline is exercised.
type blockingModel struct{}

func (m *blockingModel) Name() string                         { return "test/blocking" }
func (m *blockingModel) Capabilities() loom.ModelCapabilities { return loom.ModelCapabilities{} }
func (m *blockingModel) Stream(context.Context, loom.ChatRequest) (loom.Stream, error) {
	return nil, io.EOF
}

func (m *blockingModel) Chat(ctx context.Context, _ loom.ChatRequest) (*loom.ChatResponse, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

// One attempt is the default, and its error stays exactly what that call produced.
func TestStructuredAttemptsStayUnwrappedByDefault(t *testing.T) {
	t.Parallel()
	contract, _, _ := reviewContract()
	model := &fakeStructuredModel{
		responses:    []string{`{"overall_done":"no","notes":"bad type"}`},
		capabilities: loom.ModelCapabilities{StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false},
		requests:     nil,
	}
	_, _, err := loom.ChatStructuredArgs(t.Context(), "test.one", model, loom.ChatRequest{Messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("test task")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}}, Tools: nil, ToolChoice: nil, Temperature: nil, TopP: nil, MaxTokens: nil, Stop: nil, Reasoning: loom.Reasoning{Mode: "", Effort: ""}, ResponseFormat: "", StructuredOutput: nil}, contract)
	if _, ok := errors.AsType[*loom.StructuredOutputError](err); !ok {
		t.Fatalf("err = %v, want a StructuredOutputError", err)
	}
	if _, ok := errors.AsType[*loom.StructuredAttemptsError](err); ok {
		t.Fatalf("a single attempt must not be wrapped: %v", err)
	}
	if len(model.requests) != 1 {
		t.Fatalf("requests = %d, want 1", len(model.requests))
	}
}

// Asking for more attempts without saying what the next request is fails before calling anything:
// the framework does not choose what the second request says.
func TestStructuredAttemptsRequireANextRequest(t *testing.T) {
	t.Parallel()
	contract, _, _ := reviewContract()
	model := &fakeStructuredModel{responses: []string{`{"overall_done":true,"notes":"ok"}`}, capabilities: loom.ModelCapabilities{StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}, requests: nil}
	_, _, err := loom.ChatStructuredArgs(t.Context(), "test.need-callback", model, loom.ChatRequest{Messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("test task")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}}, Tools: nil, ToolChoice: nil, Temperature: nil, TopP: nil, MaxTokens: nil, Stop: nil, Reasoning: loom.Reasoning{Mode: "", Effort: ""}, ResponseFormat: "", StructuredOutput: nil}, contract,
		loom.WithStructuredAttempts(2))
	if err == nil || !strings.Contains(err.Error(), "WithStructuredNextRequest is required") {
		t.Fatalf("err = %v", err)
	}
	if len(model.requests) != 0 {
		t.Fatalf("the call must not happen: %d requests", len(model.requests))
	}
}

// The callback sees the attempt that failed and decides what the next one sends.
func TestStructuredNextRequestDrivesTheNextAttempt(t *testing.T) {
	t.Parallel()
	contract, done, notes := reviewContract()
	model := &fakeStructuredModel{responses: []string{
		`{"overall_done":"no","notes":"bad type"}`,
		`{"overall_done":true,"notes":"ok"}`,
	}, capabilities: loom.ModelCapabilities{StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}, requests: nil}
	var attempts int
	args, _, err := loom.ChatStructuredArgs(t.Context(), "test.next", model, loom.ChatRequest{
		Messages:         []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("review")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}},
		Tools:            nil,
		ToolChoice:       nil,
		Temperature:      nil,
		TopP:             nil,
		MaxTokens:        nil,
		Stop:             nil,
		Reasoning:        loom.Reasoning{Mode: "", Effort: ""},
		ResponseFormat:   "",
		StructuredOutput: nil,
	}, contract,
		loom.WithStructuredAttempts(2),
		loom.WithStructuredNextRequest(func(_ context.Context, attempt loom.StructuredAttempt) (*loom.ChatRequest, error) {
			attempts++
			if attempt.Number != 1 {
				t.Errorf("attempt number = %d, want 1", attempt.Number)
			}
			if attempt.Contract != contract {
				t.Error("the callback must see the contract")
			}
			outputErr, ok := errors.AsType[*loom.StructuredOutputError](attempt.Err)
			if !ok || !strings.Contains(outputErr.Content, "bad type") {
				t.Errorf("attempt error = %v", attempt.Err)
			}
			if attempt.Response == nil || !strings.Contains(attempt.Response.Content, "bad type") {
				t.Errorf("attempt response = %+v", attempt.Response)
			}
			if len(attempt.Request.Messages) != 1 {
				t.Fatalf("attempt request = %+v", attempt.Request)
			}
			// The request is a copy: mutating it must not reach the request that was sent.
			attempt.Request.Messages[0].Parts = []loom.ContentPart{loom.TextPart("mutated")}
			next := attempt.Request
			next.Messages = append(next.Messages,
				loom.Message{Role: loom.RoleAssistant, Parts: []loom.ContentPart{loom.TextPart(outputErr.Content)}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""},
				loom.Message{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("return one JSON value matching the contract")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""})
			return &next, nil
		}))
	if err != nil {
		t.Fatalf("ChatStructuredArgs: %v", err)
	}
	if attempts != 1 || !done.Get(args) || notes.Get(args) != "ok" {
		t.Fatalf("attempts = %d, args = %+v", attempts, args)
	}
	if len(model.requests) != 2 {
		t.Fatalf("requests = %d, want 2", len(model.requests))
	}
	if got := loom.TextOf(model.requests[0].Messages[0].Parts); got != "review" {
		t.Fatalf("the callback mutated the request that was sent: %q", got)
	}
	second := model.requests[1].Messages
	if len(second) != 3 || second[1].Role != loom.RoleAssistant || second[2].Role != loom.RoleUser {
		t.Fatalf("the second request must carry what the callback added: %+v", second)
	}
}

// Stopping from the callback reports the last failure and how many attempts were spent.
func TestStructuredNextRequestStopsTheCall(t *testing.T) {
	t.Parallel()
	contract, _, _ := reviewContract()
	model := &fakeStructuredModel{responses: []string{
		`{"overall_done":"no","notes":"bad type"}`,
		`{"overall_done":true,"notes":"ok"}`,
	}, capabilities: loom.ModelCapabilities{StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}, requests: nil}
	_, _, err := loom.ChatStructuredArgs(t.Context(), "test.stop", model, loom.ChatRequest{Messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("test task")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}}, Tools: nil, ToolChoice: nil, Temperature: nil, TopP: nil, MaxTokens: nil, Stop: nil, Reasoning: loom.Reasoning{Mode: "", Effort: ""}, ResponseFormat: "", StructuredOutput: nil}, contract,
		loom.WithStructuredAttempts(3),
		loom.WithStructuredNextRequest(func(context.Context, loom.StructuredAttempt) (*loom.ChatRequest, error) {
			return nil, nil //nolint:nilnil // a nil next request is the documented way to stop asking
		}))
	var attemptsErr *loom.StructuredAttemptsError
	if !errors.As(err, &attemptsErr) || attemptsErr.Attempts != 3 {
		t.Fatalf("err = %v, want a StructuredAttemptsError for 3 attempts", err)
	}
	if _, ok := errors.AsType[*loom.StructuredOutputError](err); !ok {
		t.Fatalf("the last failure must stay reachable: %v", err)
	}
	if len(model.requests) != 1 {
		t.Fatalf("requests = %d, want 1: the callback stopped the call", len(model.requests))
	}
}

// A callback that fails is its own error, with the model failure kept apart.
func TestStructuredNextRequestFailureIsReportedSeparately(t *testing.T) {
	t.Parallel()
	contract, _, _ := reviewContract()
	model := &fakeStructuredModel{responses: []string{`{"overall_done":"no","notes":"bad type"}`}, capabilities: loom.ModelCapabilities{StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}, requests: nil}
	callbackErr := errors.New("the caller's own bug")
	_, _, err := loom.ChatStructuredArgs(t.Context(), "test.callback-error", model, loom.ChatRequest{Messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("test task")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}}, Tools: nil, ToolChoice: nil, Temperature: nil, TopP: nil, MaxTokens: nil, Stop: nil, Reasoning: loom.Reasoning{Mode: "", Effort: ""}, ResponseFormat: "", StructuredOutput: nil}, contract,
		loom.WithStructuredAttempts(2),
		loom.WithStructuredNextRequest(func(context.Context, loom.StructuredAttempt) (*loom.ChatRequest, error) {
			return nil, callbackErr
		}))
	callbackFailure, ok := errors.AsType[*loom.StructuredNextRequestError](err)
	if !ok {
		t.Fatalf("err = %v, want a StructuredNextRequestError", err)
	}
	if !errors.Is(err, callbackErr) {
		t.Fatalf("the callback error must stay reachable: %v", err)
	}
	if _, asTypeOK := errors.AsType[*loom.StructuredOutputError](callbackFailure.ModelErr); !asTypeOK {
		t.Fatalf("the model failure must be kept apart: %v", callbackFailure.ModelErr)
	}
}

// An attempt's own deadline is named as such, so a callback can tell it from a failed request.
func TestStructuredAttemptTimeoutIsItsOwnError(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		contract, _, _ := reviewContract()
		var seen error
		done := make(chan error, 1)
		go func() {
			_, _, err := loom.ChatStructuredArgs(t.Context(), "test.timeout", &blockingModel{}, loom.ChatRequest{Messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("test task")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}}, Tools: nil, ToolChoice: nil, Temperature: nil, TopP: nil, MaxTokens: nil, Stop: nil, Reasoning: loom.Reasoning{Mode: "", Effort: ""}, ResponseFormat: "", StructuredOutput: nil}, contract,
				loom.WithStructuredAttempts(2),
				loom.WithStructuredAttemptTimeout(time.Minute),
				loom.WithStructuredNextRequest(func(_ context.Context, attempt loom.StructuredAttempt) (*loom.ChatRequest, error) {
					seen = attempt.Err
					return nil, nil //nolint:nilnil // a nil next request is the documented way to stop asking
				}))
			done <- err
		}()
		synctest.Wait()
		synctest.Sleep(2 * time.Minute)
		err := <-done
		if !errors.Is(err, loom.ErrAttemptTimeout) {
			t.Fatalf("err = %v, want ErrAttemptTimeout", err)
		}
		if !errors.Is(seen, loom.ErrAttemptTimeout) {
			t.Fatalf("the callback saw %v, want the attempt timeout", seen)
		}
	})
}

// A caller's cancelled ctx ends the call without asking the callback to continue.
func TestStructuredAttemptsStopOnParentCancel(t *testing.T) {
	t.Parallel()
	contract, _, _ := reviewContract()
	model := &fakeStructuredModel{responses: []string{`{"overall_done":true,"notes":"ok"}`}, capabilities: loom.ModelCapabilities{StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}, requests: nil}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	called := false
	_, _, err := loom.ChatStructuredArgs(ctx, "test.parent-cancel", model, loom.ChatRequest{Messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("test task")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}}, Tools: nil, ToolChoice: nil, Temperature: nil, TopP: nil, MaxTokens: nil, Stop: nil, Reasoning: loom.Reasoning{Mode: "", Effort: ""}, ResponseFormat: "", StructuredOutput: nil}, contract,
		loom.WithStructuredAttempts(2),
		loom.WithStructuredNextRequest(func(context.Context, loom.StructuredAttempt) (*loom.ChatRequest, error) {
			called = true
			return nil, nil //nolint:nilnil // a nil next request is the documented way to stop asking
		}))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if called {
		t.Fatal("the callback must not be asked to continue a cancelled run")
	}
}
