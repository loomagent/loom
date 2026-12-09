// Verify strict structured responses, contract constraints, retries, and provider fallback.
package loom_test

import (
	"context"
	jsonv2 "encoding/json/v2"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/loomagent/loom"
)

type fakeStructuredModel struct {
	capabilities loom.ModelCapabilities
	responses    []string
	requests     []loom.ChatRequest
}

func (m *fakeStructuredModel) Name() string { return "fake/model" }

func (m *fakeStructuredModel) Capabilities() loom.ModelCapabilities { return m.capabilities }

func (m *fakeStructuredModel) Chat(_ context.Context, req loom.ChatRequest) (*loom.ChatResponse, error) {
	m.requests = append(m.requests, req)
	if len(m.responses) == 0 {
		return nil, errors.New("no response")
	}
	content := m.responses[0]
	m.responses = m.responses[1:]
	return &loom.ChatResponse{Content: content, FinishReason: loom.FinishReasonStop, ReasoningContent: "", ReasoningDetails: nil, ToolCalls: nil, Usage: loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, Model: ""}, nil
}

func (m *fakeStructuredModel) Stream(context.Context, loom.ChatRequest) (loom.Stream, error) {
	return nil, io.EOF
}

// reviewContract mirrors what used to be a struct with json/jsonschema tags:
// the same declared contract used for tool arguments, now constraining model
// output.
func reviewContract() (*loom.ArgsContract, *loom.BoolArg, *loom.StringArg) {
	done := loom.Bool("overall_done").Required().Desc("whether the review is complete")
	notes := loom.String("notes").Required().Desc("review notes")
	return loom.MustArgsContract("structured_review_fixture", done, notes), done, notes
}

// One call per invocation. What to do about an invalid response — how many more times to ask, and
// what to send with it — is the caller's policy, so the failure comes back instead of being
// retried here with feedback Loom wrote.
func TestChatStructuredArgsReportsInvalidOutputWithoutRetrying(t *testing.T) {
	t.Parallel()

	contract, _, _ := reviewContract()
	invalid := `{"overall_done":"no","notes":"bad type"}`
	model := &fakeStructuredModel{
		capabilities: loom.ModelCapabilities{StructuredOutput: loom.StructuredOutputJSONSchema, Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false},
		responses:    []string{invalid, `{"overall_done":true,"notes":"ok"}`},
		requests:     nil,
	}
	_, resp, err := loom.ChatStructuredArgs(
		t.Context(),
		"test.structured",
		model,
		loom.ChatRequest{Messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("review")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}}, Tools: nil, ToolChoice: nil, Temperature: nil, TopP: nil, MaxTokens: nil, Stop: nil, Reasoning: loom.Reasoning{Mode: "", Effort: ""}, ResponseFormat: "", StructuredOutput: nil},
		contract,
		loom.WithStructuredName("review-result"),
		loom.WithStructuredDescription("review decision"),
	)
	var outputErr *loom.StructuredOutputError
	if !errors.As(err, &outputErr) {
		t.Fatalf("error = %v, want a StructuredOutputError", err)
	}
	if outputErr.Content != invalid || resp == nil || resp.Content != invalid {
		t.Fatalf("the invalid response must come back with the error: resp=%+v err=%+v", resp, outputErr)
	}
	if len(model.requests) != 1 {
		t.Fatalf("requests = %d, want 1: the second response must stay unused", len(model.requests))
	}
	first := model.requests[0]
	if first.StructuredOutput == nil || first.StructuredOutput.Mode != loom.StructuredOutputJSONSchema ||
		first.StructuredOutput.Name != "review-result" || first.StructuredOutput.Description != "review decision" {
		t.Fatalf("structured output = %+v", first.StructuredOutput)
	}
	if first.ResponseFormat != loom.ResponseFormatDefault {
		t.Fatalf("response format = %s", first.ResponseFormat)
	}
	if len(first.Messages) != 1 || loom.TextOf(first.Messages[0].Parts) != "review" {
		t.Fatalf("messages = %+v, want the caller's", first.Messages)
	}
}

// The rules belong in the structured-output field, never in the conversation: a prompt the caller
// did not write is a hidden request. This covers every capability, including the undeclared one.
func TestChatStructuredArgsDoesNotTouchThePrompt(t *testing.T) {
	t.Parallel()

	contract, done, notes := reviewContract()
	caller := []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("review")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}}
	for _, mode := range []loom.StructuredOutputMode{loom.StructuredOutputJSONSchema, loom.StructuredOutputJSONObject, loom.StructuredOutputUnsupported} {
		t.Run(string(mode), func(t *testing.T) {
			t.Parallel()

			model := &fakeStructuredModel{
				capabilities: loom.ModelCapabilities{StructuredOutput: mode, Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false},
				responses:    []string{`{"overall_done":false,"notes":"need more"}`},
				requests:     nil,
			}
			got, _, err := loom.ChatStructuredArgs(
				t.Context(),
				"test.structured",
				model,
				loom.ChatRequest{Messages: caller, Tools: nil, ToolChoice: nil, Temperature: nil, TopP: nil, MaxTokens: nil, Stop: nil, Reasoning: loom.Reasoning{Mode: "", Effort: ""}, ResponseFormat: "", StructuredOutput: nil},
				contract,
			)
			if err != nil {
				t.Fatalf("ChatStructuredArgs() error = %v", err)
			}
			if done.Get(got) || notes.Get(got) != "need more" {
				t.Fatalf("got = %#v", got)
			}
			if len(model.requests) != 1 {
				t.Fatalf("requests = %d, want 1", len(model.requests))
			}
			sent, err := jsonv2.Marshal(model.requests[0].Messages)
			if err != nil {
				t.Fatal(err)
			}
			want, err := jsonv2.Marshal(caller)
			if err != nil {
				t.Fatal(err)
			}
			if string(sent) != string(want) {
				t.Fatalf("messages = %s, want exactly the caller's %s", sent, want)
			}
		})
	}
}

// A model that declares it cannot produce structured output is a contradiction with this call,
// and saying so is better than calling it and hoping the conversation compensates.
func TestChatStructuredArgsRejectsAModelWithoutStructuredOutput(t *testing.T) {
	t.Parallel()

	contract, _, _ := reviewContract()
	model := &fakeStructuredModel{
		capabilities: loom.ModelCapabilities{StructuredOutput: loom.StructuredOutputNone, Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false},
		responses:    []string{`{"overall_done":true,"notes":"ok"}`},
		requests:     nil,
	}
	_, _, err := loom.ChatStructuredArgs(
		t.Context(),
		"test.structured_none",
		model,
		loom.ChatRequest{Messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("review")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}}, Tools: nil, ToolChoice: nil, Temperature: nil, TopP: nil, MaxTokens: nil, Stop: nil, Reasoning: loom.Reasoning{Mode: "", Effort: ""}, ResponseFormat: "", StructuredOutput: nil},
		contract,
	)
	if err == nil || !strings.Contains(err.Error(), "structured_output") {
		t.Fatalf("error = %v, want a complaint about the declared structured output", err)
	}
	if len(model.requests) != 0 {
		t.Fatalf("requests = %d, want none: the call must not go out", len(model.requests))
	}
}

func TestChatStructuredArgs_FailoverRebuildsRequestForFallbackCapabilities(t *testing.T) {
	t.Parallel()

	contract, done, notes := reviewContract()
	primary := &fakeCallModel{
		name:         "ark/primary",
		capabilities: loom.ModelCapabilities{StructuredOutput: loom.StructuredOutputJSONSchema, Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false},
		responses: []*loom.ChatResponse{{
			Content:          `{"overall_done":false,"notes":"blocked"}`,
			FinishReason:     loom.FinishReasonContentFilter,
			ReasoningContent: "",
			ReasoningDetails: nil,
			ToolCalls:        nil,
			Usage:            loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0},
			Model:            "",
		}},
		errs:     nil,
		requests: nil,
	}
	fallback := &fakeCallModel{
		name:         "deepseek/fallback",
		capabilities: loom.ModelCapabilities{StructuredOutput: loom.StructuredOutputJSONObject, Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false},
		responses: []*loom.ChatResponse{{
			Content:          `{"overall_done":true,"notes":"ok"}`,
			FinishReason:     loom.FinishReasonStop,
			ReasoningContent: "",
			ReasoningDetails: nil,
			ToolCalls:        nil,
			Usage:            loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0},
			Model:            "",
		}},
		errs:     nil,
		requests: nil,
	}

	got, _, err := loom.ChatStructuredArgs(
		t.Context(),
		"test.structured_failover",
		primary,
		loom.ChatRequest{Messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("review")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}}, Tools: nil, ToolChoice: nil, Temperature: nil, TopP: nil, MaxTokens: nil, Stop: nil, Reasoning: loom.Reasoning{Mode: "", Effort: ""}, ResponseFormat: "", StructuredOutput: nil},
		contract,
		loom.WithStructuredCallOptions(loom.WithCallModelCaptureContent(false)),
		loom.WithStructuredFailover(loom.FailoverConfig{
			ShouldFailover: loom.ShouldFailoverOnErrorOrFinishReason(loom.FinishReasonContentFilter),
			GetFailoverModel: func(context.Context, loom.FailoverAttempt) (loom.ChatModel, error) {
				return fallback, nil
			},
		}),
	)
	if err != nil {
		t.Fatalf("ChatStructuredArgs() error = %v", err)
	}
	if !done.Get(got) || notes.Get(got) != "ok" {
		t.Fatalf("got = %#v", got)
	}
	if len(primary.requests) != 1 || len(fallback.requests) != 1 {
		t.Fatalf("requests primary=%d fallback=%d", len(primary.requests), len(fallback.requests))
	}
	if primary.requests[0].StructuredOutput == nil || primary.requests[0].StructuredOutput.Mode != loom.StructuredOutputJSONSchema {
		t.Fatalf("primary structured output = %#v", primary.requests[0].StructuredOutput)
	}
	if fallback.requests[0].StructuredOutput == nil || fallback.requests[0].StructuredOutput.Mode != loom.StructuredOutputJSONObject {
		t.Fatalf("fallback structured output = %#v", fallback.requests[0].StructuredOutput)
	}
	if fallback.requests[0].ResponseFormat != loom.ResponseFormatJSONObject {
		t.Fatalf("fallback response format = %s", fallback.requests[0].ResponseFormat)
	}
	if len(fallback.requests[0].Messages) != 1 || loom.TextOf(fallback.requests[0].Messages[0].Parts) != "review" {
		t.Fatalf("fallback must receive the caller's messages untouched: %#v", fallback.requests[0].Messages)
	}
}

func TestNormalizeStructuredOutputName(t *testing.T) {
	t.Parallel()

	got := loom.NormalizeStructuredOutputName("  review result / 中文  ")
	if got != "review_result" {
		t.Fatalf("got %q", got)
	}
}

func TestChatStructuredArgsProjectsContractConstraints(t *testing.T) {
	t.Parallel()

	notes := loom.String("notes").Required().MinLen(1).MaxLen(3)
	contract := loom.MustArgsContract("structured_notes", notes)
	for _, mode := range []loom.StructuredOutputMode{loom.StructuredOutputJSONSchema, loom.StructuredOutputJSONObject} {
		t.Run(string(mode), func(t *testing.T) {
			t.Parallel()

			// Provider constraints and local validation must use the same schema, so a value the
			// schema rejects is rejected here too, in both modes.
			tooLong := &fakeStructuredModel{
				capabilities: loom.ModelCapabilities{StructuredOutput: mode, Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false},
				responses:    []string{`{"notes":"too long"}`},
				requests:     nil,
			}
			if _, _, err := loom.ChatStructuredArgs(t.Context(), "test.tags", tooLong, loom.ChatRequest{Messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("test task")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}}, Tools: nil, ToolChoice: nil, Temperature: nil, TopP: nil, MaxTokens: nil, Stop: nil, Reasoning: loom.Reasoning{Mode: "", Effort: ""}, ResponseFormat: "", StructuredOutput: nil}, contract); err == nil {
				t.Fatal("a value that violates maxLength must be rejected")
			}
			if len(tooLong.requests) != 1 {
				t.Fatalf("requests = %d, want 1", len(tooLong.requests))
			}
			model := &fakeStructuredModel{
				capabilities: loom.ModelCapabilities{StructuredOutput: mode, Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false},
				responses:    []string{`{"notes":"ok"}`},
				requests:     nil,
			}
			got, _, err := loom.ChatStructuredArgs(t.Context(), "test.tags", model, loom.ChatRequest{Messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("test task")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}}, Tools: nil, ToolChoice: nil, Temperature: nil, TopP: nil, MaxTokens: nil, Stop: nil, Reasoning: loom.Reasoning{Mode: "", Effort: ""}, ResponseFormat: "", StructuredOutput: nil}, contract)
			if err != nil || notes.Get(got) != "ok" || len(model.requests) != 1 {
				t.Fatalf("contract validation: got=%v err=%v calls=%d", notes.Get(got), err, len(model.requests))
			}
			assertStructuredRequestProjectsContract(t, mode, model.requests[0])
		})
	}
}

// assertStructuredRequestProjectsContract checks that req asks for mode and carries the contract's
// constraints: in the provider schema for json_schema, and with no schema or extra messages for json_object.
func assertStructuredRequestProjectsContract(t *testing.T, mode loom.StructuredOutputMode, req loom.ChatRequest) {
	t.Helper()
	if req.StructuredOutput == nil || req.StructuredOutput.Mode != mode {
		t.Fatalf("unexpected provider mode: %+v", req.StructuredOutput)
	}
	if mode == loom.StructuredOutputJSONSchema {
		property := req.StructuredOutput.Schema.Properties["notes"]
		if property.MinLength == nil || *property.MinLength != 1 || property.MaxLength == nil || *property.MaxLength != 3 {
			t.Fatalf("provider schema lost contract constraints: %+v", property)
		}
	} else if req.ResponseFormat != loom.ResponseFormatJSONObject || len(req.Messages) != 1 || req.Messages[0].Role != loom.RoleUser || loom.TextOf(req.Messages[0].Parts) != "test task" {
		t.Fatalf("json_object must send no schema and add no messages: format=%s messages=%+v", req.ResponseFormat, req.Messages)
	}
}

func TestChatStructuredArgsRejectsInvalidResponsesByDefault(t *testing.T) {
	t.Parallel()

	notes := loom.String("notes").Required()
	contract := loom.MustArgsContract("structured_strict", notes)
	for _, mode := range []loom.StructuredOutputMode{loom.StructuredOutputJSONSchema, loom.StructuredOutputJSONObject} {
		for _, tc := range []struct{ name, response string }{
			{"fenced", "```json\n{\"notes\":\"bad\"}\n```"},
			{"leading prose", `Here is the result: {"notes":"bad"}`},
			{"trailing prose", `{"notes":"bad"} End of result.`},
			{"multiple values", `{"notes":"bad"} {"notes":"bad"}`},
			{"duplicate field", `{"notes":"bad","notes":"ok"}`},
			{"null object", `null`},
			{"null field", `{"notes":null}`},
			{"truncated", `{"notes":`},
			{"empty", " "},
			{"wrong type", `{"notes":true}`},
			{"missing field", `{}`},
			{"extra field", `{"notes":"bad","extra":true}`},
		} {
			t.Run(string(mode)+"/"+tc.name, func(t *testing.T) {
				t.Parallel()

				model := &fakeStructuredModel{capabilities: loom.ModelCapabilities{StructuredOutput: mode, Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false},
					responses: []string{tc.response, " \n{\"notes\":\"ok\"}\t "}, requests: nil}
				got, resp, err := loom.ChatStructuredArgs(t.Context(), "test.strict", model, loom.ChatRequest{Messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("test task")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}}, Tools: nil, ToolChoice: nil, Temperature: nil, TopP: nil, MaxTokens: nil, Stop: nil, Reasoning: loom.Reasoning{Mode: "", Effort: ""}, ResponseFormat: "", StructuredOutput: nil}, contract)
				var outputErr *loom.StructuredOutputError
				if !errors.As(err, &outputErr) {
					t.Fatalf("err = %v, want a StructuredOutputError", err)
				}
				if resp == nil || resp.Content != tc.response || outputErr.Content != tc.response {
					t.Fatalf("the rejected response must come back: resp=%+v err=%+v", resp, outputErr)
				}
				if got.JSON() != nil {
					t.Fatalf("no arguments may be returned for a rejected response: %s", got.JSON())
				}
				if len(model.requests) != 1 {
					t.Fatalf("requests = %d, want 1", len(model.requests))
				}
			})
		}
	}
}

// A truncated response is reported like any other invalid one: whether a longer budget is worth
// another call is the caller's decision.
func TestChatStructuredArgsReportsATruncatedResponse(t *testing.T) {
	t.Parallel()

	contract, _, _ := reviewContract()
	model := &fakeCallModel{
		name:         "fake/truncated",
		capabilities: loom.ModelCapabilities{StructuredOutput: loom.StructuredOutputJSONSchema, Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false},
		responses:    []*loom.ChatResponse{{Content: `{"overall_done":true,"notes":"cut`, FinishReason: loom.FinishReasonLength, ReasoningContent: "", ReasoningDetails: nil, ToolCalls: nil, Usage: loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, Model: ""}},
		errs:         nil,
		requests:     nil,
	}
	_, resp, err := loom.ChatStructuredArgs(t.Context(), "test.truncated", model, loom.ChatRequest{Messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("test task")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}}, Tools: nil, ToolChoice: nil, Temperature: nil, TopP: nil, MaxTokens: nil, Stop: nil, Reasoning: loom.Reasoning{Mode: "", Effort: ""}, ResponseFormat: "", StructuredOutput: nil}, contract)
	var outputErr *loom.StructuredOutputError
	if !errors.As(err, &outputErr) || !strings.Contains(err.Error(), string(loom.FinishReasonLength)) {
		t.Fatalf("err = %v, want a structured error naming %s", err, loom.FinishReasonLength)
	}
	if resp == nil || resp.FinishReason != loom.FinishReasonLength || len(model.requests) != 1 {
		t.Fatalf("resp=%+v requests=%d", resp, len(model.requests))
	}
}

// Schema checks must run before business rules, including for providers claiming native schema support.
func TestChatStructuredArgsValidatesSchemaBeforeBusinessRules(t *testing.T) {
	t.Parallel()

	contract, done, notes := reviewContract()
	validator := func(validations *int) loom.StructuredOption {
		return loom.WithStructuredValidator(func(value loom.Args) error {
			*validations++
			if done.Get(value) || notes.Get(value) != "ok" {
				t.Errorf("business validator received unexpected data")
			}
			return nil
		})
	}
	for _, mode := range []loom.StructuredOutputMode{loom.StructuredOutputJSONSchema, loom.StructuredOutputJSONObject} {
		t.Run(string(mode), func(t *testing.T) {
			t.Parallel()

			// A schema-invalid response never reaches the business rules.
			invalid := &fakeStructuredModel{capabilities: loom.ModelCapabilities{StructuredOutput: mode, Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false},
				responses: []string{`{"notes":"missing boolean"}`}, requests: nil}
			validations := 0
			if _, _, err := loom.ChatStructuredArgs(t.Context(), "test.validation_order", invalid, loom.ChatRequest{Messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("test task")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}}, Tools: nil, ToolChoice: nil, Temperature: nil, TopP: nil, MaxTokens: nil, Stop: nil, Reasoning: loom.Reasoning{Mode: "", Effort: ""}, ResponseFormat: "", StructuredOutput: nil}, contract, validator(&validations)); err == nil {
				t.Fatal("a schema-invalid response must be rejected")
			}
			if validations != 0 {
				t.Fatalf("business rules ran %d times on a schema-invalid response, want 0", validations)
			}
			// A schema-valid one does, exactly once.
			valid := &fakeStructuredModel{capabilities: loom.ModelCapabilities{StructuredOutput: mode, Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false},
				responses: []string{`{"overall_done":false,"notes":"ok"}`}, requests: nil}
			got, _, err := loom.ChatStructuredArgs(t.Context(), "test.validation_order", valid, loom.ChatRequest{Messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("test task")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}}, Tools: nil, ToolChoice: nil, Temperature: nil, TopP: nil, MaxTokens: nil, Stop: nil, Reasoning: loom.Reasoning{Mode: "", Effort: ""}, ResponseFormat: "", StructuredOutput: nil}, contract, validator(&validations))
			if err != nil || done.Get(got) || notes.Get(got) != "ok" || validations != 1 || len(valid.requests) != 1 {
				t.Fatalf("validation order: got=%v/%q err=%v validations=%d calls=%d", done.Get(got), notes.Get(got), err, validations, len(valid.requests))
			}
		})
	}
}
