package openrouter_test

import (
	"context"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"

	"github.com/loomagent/loom"
	"github.com/loomagent/loom/providers/openrouter"
)

// recordingLimiter is the AttemptLimiter seam a host plugs in: it sees how each physical
// attempt ended, which is where the provider's error classification becomes observable.
type recordingLimiter struct {
	mu      sync.Mutex
	results []loom.AttemptResult
}

func (l *recordingLimiter) Acquire(context.Context, loom.AttemptMeta) (loom.AttemptPermit, error) {
	return recordingPermit{limiter: l}, nil
}

func (l *recordingLimiter) first(t *testing.T) loom.AttemptResult {
	t.Helper()
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.results) == 0 {
		t.Fatal("no attempt finished")
	}
	return l.results[0]
}

type recordingPermit struct{ limiter *recordingLimiter }

func (p recordingPermit) Finish(result loom.AttemptResult) {
	p.limiter.mu.Lock()
	defer p.limiter.mu.Unlock()
	p.limiter.results = append(p.limiter.results, result)
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) { return f(request) }

func userRequest() loom.ChatRequest {
	return loom.ChatRequest{
		Messages:         []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("hi")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}},
		Reasoning:        loom.Reasoning{Mode: loom.ReasoningModeDisabled, Effort: ""},
		Tools:            nil,
		ToolChoice:       nil,
		Temperature:      nil,
		TopP:             nil,
		MaxTokens:        nil,
		Stop:             nil,
		ResponseFormat:   "",
		StructuredOutput: nil,
	}
}

// firstAttempt sends one chat through client with retries disabled and returns how its
// first physical attempt was classified.
func firstAttempt(t *testing.T, client *http.Client) loom.AttemptResult {
	t.Helper()
	limiter := &recordingLimiter{mu: sync.Mutex{}, results: nil}
	model, err := openrouter.New(openrouter.Config{
		APIKey: "test", BaseURL: "https://example.com/api/v1", HTTPClient: client, ModelName: "x-ai/grok-4.3",
		Retry:          &loom.RetryConfig{Mode: loom.RetryModeDisabled, AttemptLimiter: limiter, MaxRetries: 0, RateLimitMaxElapsed: 0, InitialBackoff: 0, MaxBackoff: 0, PerCallTimeout: 0, AttemptMeta: loom.AttemptMeta{ModelInfo: loom.ModelInfo{Ref: loom.ModelRef{InstanceID: "", SnapshotID: ""}, Provider: "", RequestModel: ""}, QuotaKey: "", QuotaLabel: "", Model: ""}},
		Ref:            loom.ModelRef{InstanceID: "", SnapshotID: ""},
		RequestHeaders: nil,
		Capabilities:   nil,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, chatErr := model.Chat(t.Context(), userRequest()); chatErr == nil {
		t.Fatal("a failing endpoint must fail the call")
	}
	return limiter.first(t)
}

// failWith answers every request with status and an error document.
func failWith(t *testing.T, status int) *http.Client {
	t.Helper()
	server := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(`{"error":{"message":"failed","code":` + strconv.Itoa(status) + `}}`))
	}))
	return server.Client()
}

// The classification decides whether a turn retries or gives up.
func TestClassifyError(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		status int
		want   loom.ErrorClass
	}{
		{name: "rate limit", status: http.StatusTooManyRequests, want: loom.ErrorClassRateLimit},
		{name: "bad request", status: http.StatusBadRequest, want: loom.ErrorClassPermanent},
		{name: "unauthorized", status: http.StatusUnauthorized, want: loom.ErrorClassPermanent},
		{name: "payment required", status: http.StatusPaymentRequired, want: loom.ErrorClassPermanent},
		{name: "forbidden", status: http.StatusForbidden, want: loom.ErrorClassPermanent},
		{name: "missing model", status: http.StatusNotFound, want: loom.ErrorClassPermanent},
		{name: "other client error", status: http.StatusTeapot, want: loom.ErrorClassPermanent},
		{name: "server error", status: http.StatusInternalServerError, want: loom.ErrorClassTransient},
		{name: "unavailable", status: http.StatusServiceUnavailable, want: loom.ErrorClassTransient},
	}
	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				if got := firstAttempt(t, failWith(t, testCase.status)); got.ErrorClass != testCase.want {
					t.Fatalf("status %d classified %s, want %s (%v)", testCase.status, got.ErrorClass, testCase.want, got.Err)
				}
			})
		})
	}
	t.Run("network", func(t *testing.T) {
		t.Parallel()

		failing := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return nil, errors.New("connection reset")
		})}
		if got := firstAttempt(t, failing); got.ErrorClass != loom.ErrorClassTransient {
			t.Fatalf("network failure classified %s, want transient", got.ErrorClass)
		}
	})
}

func TestIsServiceUnavailable(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		if !firstAttempt(t, failWith(t, http.StatusServiceUnavailable)).ServiceUnavailable {
			t.Fatal("503 must open the shared circuit")
		}
		if firstAttempt(t, failWith(t, http.StatusInternalServerError)).ServiceUnavailable {
			t.Fatal("only 503 opens the shared circuit")
		}
	})
	failing := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, errors.New("x")
	})}
	if firstAttempt(t, failing).ServiceUnavailable {
		t.Fatal("only 503 opens the shared circuit")
	}
}

// wireRecorder keeps every request body the fake endpoint received, decoded.
type wireRecorder struct {
	mu       sync.Mutex
	requests []map[string]any
}

func (r *wireRecorder) add(body map[string]any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.requests = append(r.requests, body)
}

// count reports how many requests reached the endpoint.
func (r *wireRecorder) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.requests)
}

// last returns the most recent request body, failing the test when none arrived.
func (r *wireRecorder) last(t *testing.T) map[string]any {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.requests) == 0 {
		t.Fatal("no request reached the endpoint")
	}
	return r.requests[len(r.requests)-1]
}

// recordingModel points a model at a fake endpoint that records each request and answers
// with a minimal completion.
func recordingModel(t *testing.T, capabilities *loom.ModelCapabilities) (*openrouter.Model, *wireRecorder) {
	t.Helper()
	recorder := &wireRecorder{mu: sync.Mutex{}, requests: nil}
	server := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := jsonv2.UnmarshalRead(r.Body, &body); err != nil {
			t.Errorf("decode request: %v", err)
		}
		recorder.add(body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"model":"x-ai/grok-4.3","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`))
	}))
	model, err := openrouter.New(openrouter.Config{
		APIKey: "k", BaseURL: "https://example.com/api/v1", HTTPClient: server.Client(), ModelName: "x-ai/grok-4.3",
		Retry: &loom.RetryConfig{Mode: loom.RetryModeDisabled, MaxRetries: 0, RateLimitMaxElapsed: 0, InitialBackoff: 0, MaxBackoff: 0, PerCallTimeout: 0, AttemptLimiter: nil, AttemptMeta: loom.AttemptMeta{ModelInfo: loom.ModelInfo{Ref: loom.ModelRef{InstanceID: "", SnapshotID: ""}, Provider: "", RequestModel: ""}, QuotaKey: "", QuotaLabel: "", Model: ""}}, Capabilities: capabilities,
		Ref:            loom.ModelRef{InstanceID: "", SnapshotID: ""},
		RequestHeaders: nil,
	})
	if err != nil {
		t.Fatal(err)
	}
	return model, recorder
}

// OpenRouter takes one request-level reasoning object, so the resolved decision has to
// become exactly that.
func TestTranslateReasoning(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		send := func(t *testing.T, capabilities *loom.ModelCapabilities, reasoning loom.Reasoning) map[string]any {
			t.Helper()
			model, recorder := recordingModel(t, capabilities)
			req := userRequest()
			req.Reasoning = reasoning
			if _, err := model.Chat(t.Context(), req); err != nil {
				t.Fatal(err)
			}
			return recorder.last(t)
		}
		// A model that declares no reasoning is sent no reasoning object at all.
		none := loom.ModelCapabilities{Reasoning: loom.ReasoningSupportNone, StructuredOutput: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}
		if body := send(t, &none, loom.Reasoning{Mode: loom.ReasoningModeDisabled, Effort: ""}); body["reasoning"] != nil {
			t.Fatalf("omit = %#v", body["reasoning"])
		}
		disabled, _ := send(t, nil, loom.Reasoning{Mode: loom.ReasoningModeDisabled, Effort: ""})["reasoning"].(map[string]any)
		if disabled["enabled"] != false {
			t.Fatalf("disabled = %#v", disabled)
		}
		if _, present := disabled["effort"]; present {
			t.Fatalf("a disabled call sent an effort: %#v", disabled)
		}
		enabled, _ := send(t, nil, loom.Reasoning{Mode: loom.ReasoningModeEnabled, Effort: "high"})["reasoning"].(map[string]any)
		if enabled["enabled"] != true || enabled["effort"] != "high" {
			t.Fatalf("enabled = %#v", enabled)
		}
		bare, _ := send(t, nil, loom.Reasoning{Mode: loom.ReasoningModeEnabled, Effort: ""})["reasoning"].(map[string]any)
		if bare["enabled"] != true {
			t.Fatalf("enabled without an effort = %#v", bare)
		}
		if _, present := bare["effort"]; present {
			t.Fatalf("an effort appeared from nowhere: %#v", bare)
		}
	})
}

// What the endpoint receives, branch by branch.
func TestBuildRequestBranches(t *testing.T) {
	t.Parallel()

	reasoning := loom.Reasoning{Mode: loom.ReasoningModeDisabled, Effort: ""}

	t.Run("roles", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			branchRoles(t, reasoning)
		})
	})

	t.Run("unknown role is refused", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			branchUnknownRole(t, reasoning)
		})
	})

	t.Run("stop sequences", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			branchStopSequences(t, reasoning)
		})
	})

	t.Run("tool choice", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			branchToolChoice(t, reasoning)
		})
	})

	t.Run("structured output", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			branchStructuredOutput(t, reasoning)
		})
	})

	t.Run("reasoning travels as an extra field", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			branchReasoningExtra(t)
		})
	})
}

// buildBranchRequest sends req to its own recording endpoint, so parallel subtests never share one.
func buildBranchRequest(t *testing.T, req loom.ChatRequest) map[string]any {
	t.Helper()
	model, recorder := recordingModel(t, nil)
	if _, err := model.Chat(t.Context(), req); err != nil {
		t.Fatal(err)
	}
	return recorder.last(t)
}

func branchRoles(t *testing.T, reasoning loom.Reasoning) {
	t.Helper()
	body := buildBranchRequest(t, loom.ChatRequest{Messages: []loom.Message{
		{Role: loom.RoleSystem, Parts: []loom.ContentPart{loom.TextPart("rules")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""},
		{Role: loom.RoleAssistant, Parts: []loom.ContentPart{loom.TextPart("calling")}, ToolCalls: []loom.ToolCall{{ID: "c1", Name: "search", Arguments: `{}`}}, ReasoningContent: "", ReasoningDetails: nil, Name: "", ToolCallID: ""},
		{Role: loom.RoleTool, Parts: []loom.ContentPart{loom.TextPart("result")}, ToolCallID: "c1", ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: ""},
		{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("hi")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""},
	}, Reasoning: reasoning, Tools: nil, ToolChoice: nil, Temperature: nil, TopP: nil, MaxTokens: nil, Stop: nil, ResponseFormat: "", StructuredOutput: nil})
	messages := body["messages"].([]any)
	for index, want := range []string{"system", "assistant", "tool", "user"} {
		if got := messages[index].(map[string]any)["role"]; got != want {
			t.Errorf("message %d role = %v, want %q", index, got, want)
		}
	}
	assistant := messages[1].(map[string]any)
	if len(assistant["tool_calls"].([]any)) != 1 {
		t.Errorf("assistant = %#v", assistant)
	}
	if tool := messages[2].(map[string]any); tool["tool_call_id"] != "c1" {
		t.Errorf("tool = %#v", tool)
	}
}

func branchUnknownRole(t *testing.T, reasoning loom.Reasoning) {
	t.Helper()
	model, recorder := recordingModel(t, nil)
	_, err := model.Chat(t.Context(), loom.ChatRequest{
		Messages:         []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("task")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}, {Role: loom.Role("assistent"), Parts: []loom.ContentPart{loom.TextPart("typo")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}},
		Reasoning:        reasoning,
		Tools:            nil,
		ToolChoice:       nil,
		Temperature:      nil,
		TopP:             nil,
		MaxTokens:        nil,
		Stop:             nil,
		ResponseFormat:   "",
		StructuredOutput: nil,
	})
	if recorder.count() != 0 {
		t.Fatal("a rejected request reached the endpoint")
	}
	if err == nil || !strings.Contains(err.Error(), `unknown role "assistent"`) {
		t.Fatalf("error = %v", err)
	}
}

func branchStopSequences(t *testing.T, reasoning loom.Reasoning) {
	t.Helper()
	one := buildBranchRequest(t, loom.ChatRequest{Messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("x")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}}, Stop: []string{"END"}, Reasoning: reasoning, Tools: nil, ToolChoice: nil, Temperature: nil, TopP: nil, MaxTokens: nil, ResponseFormat: "", StructuredOutput: nil})
	if one["stop"] != "END" {
		t.Errorf("one stop sequence sent %#v", one["stop"])
	}
	many := buildBranchRequest(t, loom.ChatRequest{Messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("x")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}}, Stop: []string{"A", "B"}, Reasoning: reasoning, Tools: nil, ToolChoice: nil, Temperature: nil, TopP: nil, MaxTokens: nil, ResponseFormat: "", StructuredOutput: nil})
	if stops, ok := many["stop"].([]any); !ok || len(stops) != 2 {
		t.Errorf("two stop sequences sent %#v", many["stop"])
	}
}

func branchToolChoice(t *testing.T, reasoning loom.Reasoning) {
	t.Helper()
	req := func(choice *loom.ToolChoice) loom.ChatRequest {
		return loom.ChatRequest{Messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("x")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}}, ToolChoice: choice, Reasoning: reasoning, Tools: nil, Temperature: nil, TopP: nil, MaxTokens: nil, Stop: nil, ResponseFormat: "", StructuredOutput: nil}
	}
	for _, tc := range []struct {
		mode loom.ToolChoiceMode
		want string
	}{
		{mode: loom.ToolChoiceAuto, want: "auto"},
		{mode: loom.ToolChoiceNone, want: "none"},
		{mode: loom.ToolChoiceRequired, want: "required"},
	} {
		if body := buildBranchRequest(t, req(&loom.ToolChoice{Mode: tc.mode, Name: ""})); body["tool_choice"] != tc.want {
			t.Errorf("mode %q sent %#v", tc.mode, body["tool_choice"])
		}
	}
	specific := buildBranchRequest(t, req(&loom.ToolChoice{Mode: loom.ToolChoiceSpecific, Name: "lookup"}))
	if specific["tool_choice"].(map[string]any)["function"].(map[string]any)["name"] != "lookup" {
		t.Errorf("specific choice sent %#v", specific["tool_choice"])
	}
}

func branchStructuredOutput(t *testing.T, reasoning loom.Reasoning) {
	t.Helper()
	req := loom.ChatRequest{
		Messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("x")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}},
		StructuredOutput: &loom.StructuredOutput{
			Mode: loom.StructuredOutputJSONSchema, Name: "Result Name",
			Schema:      &loom.Schema{Type: "object", ID: "", Schema: "", Properties: nil, PropertyOrder: nil, Required: nil, AdditionalProperties: nil, Items: nil, AllOf: nil, Enum: nil, Const: nil, Format: "", Pattern: "", Minimum: nil, Maximum: nil, ExclusiveMinimum: nil, ExclusiveMaximum: nil, MinLength: nil, MaxLength: nil, MinItems: nil, MaxItems: nil, UniqueItems: false, Description: "", Examples: nil},
			Description: "",
		},
		Reasoning:      reasoning,
		Tools:          nil,
		ToolChoice:     nil,
		Temperature:    nil,
		TopP:           nil,
		MaxTokens:      nil,
		Stop:           nil,
		ResponseFormat: "",
	}
	body := buildBranchRequest(t, req)
	format := body["response_format"].(map[string]any)
	schema := format["json_schema"].(map[string]any)
	// The endpoint accepts only [a-zA-Z0-9_-] in a schema name, so the caller's name is
	// normalized rather than sent as it stands.
	if format["type"] != "json_schema" || schema["name"] != "Result_Name" || schema["strict"] != true {
		t.Errorf("structured output = %#v", format)
	}
}

func branchReasoningExtra(t *testing.T) {
	t.Helper()
	caps := loom.ModelCapabilities{Reasoning: loom.ReasoningSupportAlwaysOn, ReasoningEfforts: []loom.ReasoningEffort{"high"}, StructuredOutput: "", ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}
	model, recorder := recordingModel(t, &caps)
	_, err := model.Chat(t.Context(), loom.ChatRequest{
		Messages:         []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("x")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}},
		Reasoning:        loom.Reasoning{Mode: loom.ReasoningModeEnabled, Effort: "high"},
		Tools:            nil,
		ToolChoice:       nil,
		Temperature:      nil,
		TopP:             nil,
		MaxTokens:        nil,
		Stop:             nil,
		ResponseFormat:   "",
		StructuredOutput: nil,
	})
	if err != nil {
		t.Fatal(err)
	}
	body := recorder.last(t)
	object, ok := body["reasoning"].(map[string]any)
	if !ok || object["enabled"] != true || object["effort"] != "high" {
		t.Fatalf("reasoning extra = %#v", body["reasoning"])
	}
	// The switch is not a first-class field of the request the SDK knows about.
	if _, present := body["thinking"]; present {
		t.Fatalf("a DeepSeek field leaked into an OpenRouter request: %#v", body["thinking"])
	}
}

// A reasoning model that is not handed its own previous reasoning back cannot continue the
// chain it started, so an assistant turn carries it — in OpenRouter's field, which is the same
// one its responses use.
func TestBuildRequestCarriesReasoningBack(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		model, recorder := recordingModel(t, nil)
		_, err := model.Chat(t.Context(), loom.ChatRequest{
			Messages: []loom.Message{
				{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("hi")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""},
				{
					Role:             loom.RoleAssistant,
					Parts:            []loom.ContentPart{loom.TextPart("calling")},
					ReasoningContent: "the chain so far",
					ToolCalls:        []loom.ToolCall{{ID: "c1", Name: "lookup", Arguments: `{}`}},
					ReasoningDetails: nil,
					Name:             "",
					ToolCallID:       "",
				},
				{Role: loom.RoleTool, Parts: []loom.ContentPart{loom.TextPart("result")}, ToolCallID: "c1", ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: ""},
			},
			Reasoning:        loom.Reasoning{Mode: loom.ReasoningModeEnabled, Effort: "high"},
			Tools:            nil,
			ToolChoice:       nil,
			Temperature:      nil,
			TopP:             nil,
			MaxTokens:        nil,
			Stop:             nil,
			ResponseFormat:   "",
			StructuredOutput: nil,
		})
		if err != nil {
			t.Fatal(err)
		}
		body := recorder.last(t)
		assistant := body["messages"].([]any)[1].(map[string]any)
		if assistant["reasoning"] != "the chain so far" {
			t.Fatalf("assistant message = %#v", assistant)
		}
		// The other vendors' spelling is not this endpoint's.
		if _, present := assistant["reasoning_content"]; present {
			t.Fatalf("DeepSeek's field name leaked into an OpenRouter request: %#v", assistant)
		}
		// The request-level reasoning object is still there, and is a different thing: it asks
		// for reasoning, while the message field hands the previous reasoning back.
		if object, ok := body["reasoning"].(map[string]any); !ok || object["enabled"] != true {
			t.Fatalf("request-level reasoning = %#v", body["reasoning"])
		}
	})
}

// The provider's own configuration is validated where it is built, not when a call fails.
func TestNewRejectsEmptyCredentials(t *testing.T) {
	t.Parallel()

	if _, err := openrouter.New(openrouter.Config{ModelName: "x-ai/grok-4.3", Ref: loom.ModelRef{InstanceID: "", SnapshotID: ""}, APIKey: "", BaseURL: "", Retry: nil, HTTPClient: nil, RequestHeaders: nil, Capabilities: nil}); err == nil || !strings.Contains(err.Error(), "APIKey") {
		t.Fatalf("error = %v", err)
	}
	if _, err := openrouter.New(openrouter.Config{APIKey: "k", Ref: loom.ModelRef{InstanceID: "", SnapshotID: ""}, ModelName: "", BaseURL: "", Retry: nil, HTTPClient: nil, RequestHeaders: nil, Capabilities: nil}); err == nil || !strings.Contains(err.Error(), "ModelName") {
		t.Fatalf("error = %v", err)
	}
	// A model built without capabilities declares nothing, so the checks pass requests through.
	model, err := openrouter.New(openrouter.Config{APIKey: "k", ModelName: "x-ai/grok-4.3", Ref: loom.ModelRef{InstanceID: "", SnapshotID: ""}, BaseURL: "", Retry: nil, HTTPClient: nil, RequestHeaders: nil, Capabilities: nil})
	if err != nil {
		t.Fatal(err)
	}
	if capabilities := model.Capabilities(); capabilities.StructuredOutput != "" || capabilities.Reasoning != "" {
		t.Fatalf("capabilities = %+v", capabilities)
	}
}

// An endpoint that is down fails both call shapes, and the error names the adapter so a caller
// can tell which provider it came from.
func TestChatAndStreamReportUpstreamFailures(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		model := testModel(t, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = fmt.Fprint(w, `{"error":{"message":"upstream is down"}}`)
		})
		request := loom.ChatRequest{
			Messages:         []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("hi")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}},
			Reasoning:        loom.Reasoning{Mode: loom.ReasoningModeDisabled, Effort: ""},
			Tools:            nil,
			ToolChoice:       nil,
			Temperature:      nil,
			TopP:             nil,
			MaxTokens:        nil,
			Stop:             nil,
			ResponseFormat:   "",
			StructuredOutput: nil,
		}
		if _, err := model.Chat(t.Context(), request); err == nil || !strings.Contains(err.Error(), "loom/openrouter: chat") {
			t.Fatalf("chat error = %v", err)
		}
		if _, err := model.Stream(t.Context(), request); err == nil {
			t.Fatal("stream must fail when the endpoint does")
		}
	})
}

// A request the adapter cannot translate never reaches the endpoint: a model typo is refused
// here rather than sent.
func TestChatRefusesALocallyInvalidRequest(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		calls := 0
		model := testModel(t, func(w http.ResponseWriter, _ *http.Request) {
			calls++
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprint(w, `{"model":"m","choices":[{"message":{"content":"ok"},"finish_reason":"stop"}]}`)
		})
		_, err := model.Chat(t.Context(), loom.ChatRequest{
			Messages:         []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("task")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}, {Role: loom.Role("assistent"), Parts: []loom.ContentPart{loom.TextPart("typo")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}},
			Reasoning:        loom.Reasoning{Mode: loom.ReasoningModeDisabled, Effort: ""},
			Tools:            nil,
			ToolChoice:       nil,
			Temperature:      nil,
			TopP:             nil,
			MaxTokens:        nil,
			Stop:             nil,
			ResponseFormat:   "",
			StructuredOutput: nil,
		})
		if err == nil || !strings.Contains(err.Error(), `unknown role "assistent"`) {
			t.Fatalf("error = %v", err)
		}
		if calls != 0 {
			t.Fatal("an untranslatable request reached the endpoint")
		}
		// The same request through Stream, which builds before it calls.
		if _, streamErr := model.Stream(t.Context(), loom.ChatRequest{
			Messages:         []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("task")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}, {Role: loom.Role("assistent"), Parts: []loom.ContentPart{loom.TextPart("typo")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}},
			Reasoning:        loom.Reasoning{Mode: loom.ReasoningModeDisabled, Effort: ""},
			Tools:            nil,
			ToolChoice:       nil,
			Temperature:      nil,
			TopP:             nil,
			MaxTokens:        nil,
			Stop:             nil,
			ResponseFormat:   "",
			StructuredOutput: nil,
		}); streamErr == nil {
			t.Fatal("stream must refuse an untranslatable request")
		}
		if calls != 0 {
			t.Fatal("an untranslatable request reached the endpoint")
		}
	})
}
