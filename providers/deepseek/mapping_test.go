package deepseek_test

import (
	"context"
	jsonv2 "encoding/json/v2"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/loomagent/loom"
	"github.com/loomagent/loom/providers/deepseek"
)

// testModel points a model at an in-memory test server. The API key is a placeholder: the
// fake server checks the header it receives, not the value.
func testModel(t *testing.T, handler http.HandlerFunc) *deepseek.Model {
	t.Helper()
	server := httptest.NewTestServer(t, handler)
	model, err := deepseek.New(deepseek.Config{
		APIKey:         "test",
		BaseURL:        "https://example.com",
		HTTPClient:     server.Client(),
		ModelName:      "deepseek-chat",
		Retry:          &loom.RetryConfig{Mode: loom.RetryModeDisabled, MaxRetries: 0, RateLimitMaxElapsed: 0, InitialBackoff: 0, MaxBackoff: 0, PerCallTimeout: 0, AttemptLimiter: nil, AttemptMeta: loom.AttemptMeta{ModelInfo: loom.ModelInfo{Ref: loom.ModelRef{InstanceID: "", SnapshotID: ""}, Provider: "", RequestModel: ""}, QuotaKey: "", QuotaLabel: "", Model: ""}},
		Ref:            loom.ModelRef{InstanceID: "", SnapshotID: ""},
		RequestHeaders: nil,
		Capabilities:   nil,
	})
	if err != nil {
		t.Fatal(err)
	}
	return model
}

func TestModelIdentity(t *testing.T) {
	t.Parallel()

	caps := loom.ModelCapabilities{StructuredOutput: loom.StructuredOutputJSONSchema, Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}
	model, err := deepseek.New(deepseek.Config{APIKey: "k", ModelName: deepseek.ModelV4Pro, Capabilities: &caps, Ref: loom.ModelRef{InstanceID: "", SnapshotID: ""}, BaseURL: "", Retry: nil, HTTPClient: nil, RequestHeaders: nil})
	if err != nil {
		t.Fatal(err)
	}
	if got := model.Name(); got != "deepseek/"+deepseek.ModelV4Pro {
		t.Fatalf("Name() = %q", got)
	}
	if model.Capabilities().StructuredOutput != loom.StructuredOutputJSONSchema {
		t.Fatalf("Capabilities() = %+v", model.Capabilities())
	}
	// An unnamed model falls back to the default alias rather than an empty name.
	if fallback, newErr := deepseek.New(deepseek.Config{APIKey: "k", Ref: loom.ModelRef{InstanceID: "", SnapshotID: ""}, ModelName: "", BaseURL: "", Retry: nil, HTTPClient: nil, RequestHeaders: nil, Capabilities: nil}); newErr != nil {
		t.Fatal(newErr)
	} else if fallback.Name() != "deepseek/"+deepseek.ModelV4Flash {
		t.Fatalf("default Name() = %q", fallback.Name())
	}
}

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

// firstAttempt sends one chat through client with retries disabled and returns how its
// first physical attempt was classified.
func firstAttempt(t *testing.T, client *http.Client) loom.AttemptResult {
	t.Helper()
	limiter := &recordingLimiter{mu: sync.Mutex{}, results: nil}
	model, err := deepseek.New(deepseek.Config{
		APIKey: "test", BaseURL: "https://example.com", HTTPClient: client, ModelName: "deepseek-chat",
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

// failWith answers every request with status and an error document, setting Retry-After
// when one is given.
func failWith(t *testing.T, status int, retryAfter func() string) *http.Client {
	t.Helper()
	server := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if retryAfter != nil {
			w.Header().Set("Retry-After", retryAfter())
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(`{"error":{"message":"failed","type":"invalid_request_error","code":"invalid_request_error"}}`))
	}))
	return server.Client()
}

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

// The classification decides whether a turn retries or gives up, which is the difference
// between a transient hiccup and burning a budget on an error that cannot change.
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
				if got := firstAttempt(t, failWith(t, testCase.status, nil)); got.ErrorClass != testCase.want {
					t.Fatalf("status %d classified %s, want %s", testCase.status, got.ErrorClass, testCase.want)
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

// Retry-After is the endpoint's own answer to "when may I come back", so both forms the
// header allows are read, and anything else means "no instruction".
func TestRetryAfter(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		retryAfter func() string
		want       time.Duration
	}{
		{name: "no header", retryAfter: nil, want: 0},
		{name: "seconds", retryAfter: func() string { return "7" }, want: 7 * time.Second},
		{name: "zero seconds", retryAfter: func() string { return "0" }, want: 0},
		{name: "negative seconds", retryAfter: func() string { return "-5" }, want: 0},
		{name: "http date", retryAfter: func() string { return time.Now().Add(10 * time.Second).UTC().Format(http.TimeFormat) }, want: 10 * time.Second},
		{name: "junk", retryAfter: func() string { return "soon" }, want: 0},
	}
	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				if got := firstAttempt(t, failWith(t, http.StatusTooManyRequests, testCase.retryAfter)); got.RetryAfter != testCase.want {
					t.Fatalf("RetryAfter = %s, want %s", got.RetryAfter, testCase.want)
				}
			})
		})
	}
	t.Run("not an HTTP error", func(t *testing.T) {
		t.Parallel()

		failing := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return nil, errors.New("network")
		})}
		if got := firstAttempt(t, failing); got.RetryAfter != 0 {
			t.Fatalf("RetryAfter = %s, want none", got.RetryAfter)
		}
	})
}

func TestIsServiceUnavailable(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		if !firstAttempt(t, failWith(t, http.StatusServiceUnavailable, nil)).ServiceUnavailable {
			t.Fatal("503 must open the shared circuit")
		}
		if firstAttempt(t, failWith(t, http.StatusInternalServerError, nil)).ServiceUnavailable {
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

// An unrecognised finish reason passes through instead of being dropped, so a caller still
// sees what the provider said.
func TestTranslateFinishReason(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		for raw, want := range map[string]loom.FinishReason{
			"stop":                         loom.FinishReasonStop,
			"length":                       loom.FinishReasonLength,
			"content_filter":               loom.FinishReasonContentFilter,
			"tool_calls":                   loom.FinishReasonToolCalls,
			"function_call":                loom.FinishReasonToolCalls,
			"insufficient_system_resource": loom.FinishReasonError,
			"":                             "",
			"something_new":                loom.FinishReason("something_new"),
		} {
			model := testModel(t, func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"model":"deepseek-chat","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"` + raw + `"}]}`))
			})
			response, err := model.Chat(t.Context(), userRequest())
			if err != nil {
				t.Fatalf("finish reason %q: %v", raw, err)
			}
			if response.FinishReason != want {
				t.Errorf("finish reason %q mapped to %q, want %q", raw, response.FinishReason, want)
			}
		}
	})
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
func recordingModel(t *testing.T, modelName string) (*deepseek.Model, *wireRecorder) {
	t.Helper()
	recorder := &wireRecorder{mu: sync.Mutex{}, requests: nil}
	server := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := jsonv2.UnmarshalRead(r.Body, &body); err != nil {
			t.Errorf("decode request: %v", err)
		}
		recorder.add(body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"model":"` + modelName + `","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`))
	}))
	model, err := deepseek.New(deepseek.Config{
		APIKey: "k", BaseURL: "https://example.com", HTTPClient: server.Client(), ModelName: modelName,
		Retry:          &loom.RetryConfig{Mode: loom.RetryModeDisabled, MaxRetries: 0, RateLimitMaxElapsed: 0, InitialBackoff: 0, MaxBackoff: 0, PerCallTimeout: 0, AttemptLimiter: nil, AttemptMeta: loom.AttemptMeta{ModelInfo: loom.ModelInfo{Ref: loom.ModelRef{InstanceID: "", SnapshotID: ""}, Provider: "", RequestModel: ""}, QuotaKey: "", QuotaLabel: "", Model: ""}},
		Ref:            loom.ModelRef{InstanceID: "", SnapshotID: ""},
		RequestHeaders: nil,
		Capabilities:   nil,
	})
	if err != nil {
		t.Fatal(err)
	}
	return model, recorder
}

// What the endpoint receives, branch by branch: the roles, the stop sequences, the tool
// choice, and the response format.
func TestBuildRequestBranches(t *testing.T) {
	t.Parallel()

	reasoning := loom.Reasoning{Mode: loom.ReasoningModeDisabled, Effort: ""}

	t.Run("roles", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			assertBuildRoles(t, reasoning)
		})
	})

	t.Run("stop sequences", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			assertBuildStopSequences(t, reasoning)
		})
	})

	t.Run("tool choice", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			assertBuildToolChoice(t, reasoning)
		})
	})

	t.Run("response format", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			assertBuildResponseFormat(t, reasoning)
		})
	})

	t.Run("rejected modes", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			assertBuildRejectedModes(t, reasoning)
		})
	})

	t.Run("unknown role is refused", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			assertBuildRefusesUnknownRole(t, reasoning)
		})
	})

	t.Run("optional fields", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			assertBuildOptionalFields(t, reasoning)
		})
	})
}

// buildRequestBody sends req and returns the body the endpoint received. Each request gets
// its own endpoint, so the parallel subtests never share one.
func buildRequestBody(t *testing.T, req loom.ChatRequest) map[string]any {
	t.Helper()
	model, recorder := recordingModel(t, "deepseek-chat")
	if _, err := model.Chat(t.Context(), req); err != nil {
		t.Fatal(err)
	}
	return recorder.last(t)
}

// rejectRequest sends a request that must fail before anything reaches the endpoint.
func rejectRequest(t *testing.T, req loom.ChatRequest) error {
	t.Helper()
	model, recorder := recordingModel(t, "deepseek-chat")
	_, err := model.Chat(t.Context(), req)
	if sent := recorder.count(); sent != 0 {
		t.Fatalf("a rejected request reached the endpoint %d times", sent)
	}
	return err
}

func assertBuildRoles(t *testing.T, reasoning loom.Reasoning) {
	t.Helper()
	body := buildRequestBody(t, loom.ChatRequest{Messages: []loom.Message{
		{Role: loom.RoleSystem, Parts: []loom.ContentPart{loom.TextPart("rules")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""},
		{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("hi")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""},
		{Role: loom.RoleAssistant, Parts: []loom.ContentPart{loom.TextPart("calling")}, Name: "assistant", ToolCalls: []loom.ToolCall{{ID: "c1", Name: "search", Arguments: `{}`}}, ReasoningContent: "", ReasoningDetails: nil, ToolCallID: ""},
		{Role: loom.RoleTool, Parts: []loom.ContentPart{loom.TextPart("result")}, ToolCallID: "c1", ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: ""},
	}, Reasoning: reasoning, Tools: nil, ToolChoice: nil, Temperature: nil, TopP: nil, MaxTokens: nil, Stop: nil, ResponseFormat: "", StructuredOutput: nil})
	messages := body["messages"].([]any)
	if len(messages) != 4 {
		t.Fatalf("messages = %d", len(messages))
	}
	for index, want := range []string{"system", "user", "assistant", "tool"} {
		if got := messages[index].(map[string]any)["role"]; got != want {
			t.Errorf("message %d role = %v, want %q", index, got, want)
		}
	}
	assistant := messages[2].(map[string]any)
	if assistant["name"] != "assistant" || len(assistant["tool_calls"].([]any)) != 1 {
		t.Errorf("assistant = %#v", assistant)
	}
	if tool := messages[3].(map[string]any); tool["tool_call_id"] != "c1" || tool["content"] != "result" {
		t.Errorf("tool = %#v", tool)
	}
}

func assertBuildStopSequences(t *testing.T, reasoning loom.Reasoning) {
	t.Helper()
	if body := buildRequestBody(t, loom.ChatRequest{Messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("x")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}}, Reasoning: reasoning, Tools: nil, ToolChoice: nil, Temperature: nil, TopP: nil, MaxTokens: nil, Stop: nil, ResponseFormat: "", StructuredOutput: nil}); body["stop"] != nil {
		t.Errorf("no stop sequences sent %v", body["stop"])
	}
	one := buildRequestBody(t, loom.ChatRequest{Messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("x")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}}, Stop: []string{"END"}, Reasoning: reasoning, Tools: nil, ToolChoice: nil, Temperature: nil, TopP: nil, MaxTokens: nil, ResponseFormat: "", StructuredOutput: nil})
	if one["stop"] != "END" {
		t.Errorf("one stop sequence sent %#v", one["stop"])
	}
	many := buildRequestBody(t, loom.ChatRequest{Messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("x")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}}, Stop: []string{"A", "B"}, Reasoning: reasoning, Tools: nil, ToolChoice: nil, Temperature: nil, TopP: nil, MaxTokens: nil, ResponseFormat: "", StructuredOutput: nil})
	if stops, ok := many["stop"].([]any); !ok || len(stops) != 2 {
		t.Errorf("two stop sequences sent %#v", many["stop"])
	}
}

func assertBuildToolChoice(t *testing.T, reasoning loom.Reasoning) {
	t.Helper()
	req := func(choice *loom.ToolChoice) loom.ChatRequest {
		return loom.ChatRequest{Messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("x")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}}, ToolChoice: choice, Reasoning: reasoning, Tools: nil, Temperature: nil, TopP: nil, MaxTokens: nil, Stop: nil, ResponseFormat: "", StructuredOutput: nil}
	}
	if body := buildRequestBody(t, req(nil)); body["tool_choice"] != nil {
		t.Errorf("no tool choice sent %v", body["tool_choice"])
	}
	for _, tc := range []struct {
		mode loom.ToolChoiceMode
		want string
	}{
		{mode: loom.ToolChoiceAuto, want: "auto"},
		{mode: loom.ToolChoiceNone, want: "none"},
		{mode: loom.ToolChoiceRequired, want: "required"},
	} {
		if body := buildRequestBody(t, req(&loom.ToolChoice{Mode: tc.mode, Name: ""})); body["tool_choice"] != tc.want {
			t.Errorf("mode %q sent %#v", tc.mode, body["tool_choice"])
		}
	}
	specific := buildRequestBody(t, req(&loom.ToolChoice{Mode: loom.ToolChoiceSpecific, Name: "lookup"}))
	choice := specific["tool_choice"].(map[string]any)
	if choice["type"] != "function" || choice["function"].(map[string]any)["name"] != "lookup" {
		t.Errorf("specific choice sent %#v", choice)
	}
	if body := buildRequestBody(t, req(&loom.ToolChoice{Mode: loom.ToolChoiceMode("unknown"), Name: ""})); body["tool_choice"] != nil {
		t.Errorf("unknown mode sent %#v", body["tool_choice"])
	}
}

func assertBuildResponseFormat(t *testing.T, reasoning loom.Reasoning) {
	t.Helper()
	base := func() loom.ChatRequest {
		return loom.ChatRequest{Messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("x")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}}, Reasoning: reasoning, Tools: nil, ToolChoice: nil, Temperature: nil, TopP: nil, MaxTokens: nil, Stop: nil, ResponseFormat: "", StructuredOutput: nil}
	}
	jsonObject := base()
	jsonObject.ResponseFormat = loom.ResponseFormatJSONObject
	if body := buildRequestBody(t, jsonObject); body["response_format"].(map[string]any)["type"] != "json_object" {
		t.Errorf("response format = %#v", body["response_format"])
	}

	structured := base()
	structured.StructuredOutput = &loom.StructuredOutput{
		Mode: loom.StructuredOutputJSONSchema, Name: "Result Name",
		Description: "what it is", Schema: &loom.Schema{Type: "object", ID: "", Schema: "", Properties: nil, PropertyOrder: nil, Required: nil, AdditionalProperties: nil, Items: nil, AllOf: nil, Enum: nil, Const: nil, Format: "", Pattern: "", Minimum: nil, Maximum: nil, ExclusiveMinimum: nil, ExclusiveMaximum: nil, MinLength: nil, MaxLength: nil, MinItems: nil, MaxItems: nil, UniqueItems: false, Description: "", Examples: nil},
	}
	body := buildRequestBody(t, structured)
	format := body["response_format"].(map[string]any)
	schema := format["json_schema"].(map[string]any)
	if format["type"] != "json_schema" || schema["name"] != "Result_Name" ||
		schema["description"] != "what it is" || schema["strict"] != true {
		t.Errorf("structured output = %#v", format)
	}

	object := base()
	object.StructuredOutput = &loom.StructuredOutput{Mode: loom.StructuredOutputJSONObject, Name: "", Description: "", Schema: nil}
	if buildBody := buildRequestBody(t, object); buildBody["response_format"].(map[string]any)["type"] != "json_object" {
		t.Errorf("structured json_object = %#v", buildBody["response_format"])
	}

	unsupported := base()
	unsupported.StructuredOutput = &loom.StructuredOutput{Mode: loom.StructuredOutputUnsupported, Name: "", Description: "", Schema: nil}
	if buildBody := buildRequestBody(t, unsupported); buildBody["response_format"] != nil {
		t.Errorf("unsupported sent %#v", buildBody["response_format"])
	}
}

func assertBuildRejectedModes(t *testing.T, reasoning loom.Reasoning) {
	t.Helper()
	none := loom.ChatRequest{Messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("x")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}}, Reasoning: reasoning,
		StructuredOutput: &loom.StructuredOutput{Mode: loom.StructuredOutputNone, Name: "", Description: "", Schema: nil}, Tools: nil, ToolChoice: nil, Temperature: nil, TopP: nil, MaxTokens: nil, Stop: nil, ResponseFormat: ""}
	if err := rejectRequest(t, none); err == nil || !strings.Contains(err.Error(), "may not be") {
		t.Errorf("error = %v", err)
	}
	unknown := loom.ChatRequest{Messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("x")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}}, Reasoning: reasoning,
		StructuredOutput: &loom.StructuredOutput{Mode: loom.StructuredOutputMode("other"), Name: "", Description: "", Schema: nil}, Tools: nil, ToolChoice: nil, Temperature: nil, TopP: nil, MaxTokens: nil, Stop: nil, ResponseFormat: ""}
	// The capability check rejects an unknown mode before the provider sees it, so the
	// provider's own branch stays defensive.
	if err := rejectRequest(t, unknown); err == nil || !strings.Contains(err.Error(), `unknown StructuredOutput.Mode "other"`) {
		t.Errorf("error = %v", err)
	}
	missingSchema := loom.ChatRequest{Messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("x")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}}, Reasoning: reasoning,
		StructuredOutput: &loom.StructuredOutput{Mode: loom.StructuredOutputJSONSchema, Name: "s", Description: "", Schema: nil}, Tools: nil, ToolChoice: nil, Temperature: nil, TopP: nil, MaxTokens: nil, Stop: nil, ResponseFormat: ""}
	if err := rejectRequest(t, missingSchema); err == nil || !strings.Contains(err.Error(), "has no schema") {
		t.Errorf("error = %v", err)
	}
}

func assertBuildRefusesUnknownRole(t *testing.T, reasoning loom.Reasoning) {
	t.Helper()
	err := rejectRequest(t, loom.ChatRequest{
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
	if err == nil || !strings.Contains(err.Error(), `unknown role "assistent"`) {
		t.Fatalf("error = %v", err)
	}
}

func assertBuildOptionalFields(t *testing.T, reasoning loom.Reasoning) {
	t.Helper()
	body := buildRequestBody(t, loom.ChatRequest{
		Messages:         []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("x")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}},
		Temperature:      func() *float64 { v := 0.5; return &v }(),
		TopP:             func() *float64 { v := 0.9; return &v }(),
		MaxTokens:        func() *int { v := 128; return &v }(),
		Reasoning:        reasoning,
		Tools:            nil,
		ToolChoice:       nil,
		Stop:             nil,
		ResponseFormat:   "",
		StructuredOutput: nil,
	})
	if body["temperature"] != 0.5 || body["top_p"] != 0.9 || body["max_tokens"] != float64(128) {
		t.Fatalf("optional fields = %#v", body)
	}
}

// The probe reports what the adapter serializes, so it has to see the reasoning switch and
// the effort the request carries.
func TestReasoningRequestParameters(t *testing.T) {
	t.Parallel()

	caps := loom.ModelCapabilities{Reasoning: loom.ReasoningSupportToggleable, ReasoningEfforts: []loom.ReasoningEffort{"high"}, StructuredOutput: "", ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}
	model, err := deepseek.New(deepseek.Config{APIKey: "k", ModelName: "deepseek-chat", Capabilities: &caps, Ref: loom.ModelRef{InstanceID: "", SnapshotID: ""}, BaseURL: "", Retry: nil, HTTPClient: nil, RequestHeaders: nil})
	if err != nil {
		t.Fatal(err)
	}
	params, err := model.ReasoningRequestParameters(loom.Reasoning{Mode: loom.ReasoningModeEnabled, Effort: "high"})
	if err != nil {
		t.Fatal(err)
	}
	thinking, ok := params["thinking"].(map[string]any)
	if !ok || thinking["type"] != "enabled" {
		t.Fatalf("thinking = %#v", params["thinking"])
	}
	if params["reasoning_effort"] != "high" {
		t.Fatalf("reasoning_effort = %#v", params["reasoning_effort"])
	}
	// Disabling sends the switch without an effort.
	params, err = model.ReasoningRequestParameters(loom.Reasoning{Mode: loom.ReasoningModeDisabled, Effort: ""})
	if err != nil {
		t.Fatal(err)
	}
	if disabled, assertOK := params["thinking"].(map[string]any); !assertOK || disabled["type"] != "disabled" {
		t.Fatalf("disabled thinking = %#v", params["thinking"])
	}
	if _, present := params["reasoning_effort"]; present {
		t.Fatalf("a disabled call sent an effort: %#v", params)
	}
}

// The reasoning output arrives as an extra field, and only a string is reasoning: a null or
// an object is not, and neither invents an error.
func TestChatReadsReasoningContentOnlyFromAString(t *testing.T) {
	t.Parallel()

	for _, testCase := range []struct {
		name    string
		payload string
		want    string
	}{
		{name: "string", payload: `"thinking out loud"`, want: "thinking out loud"},
		{name: "null", payload: `null`, want: ""},
		{name: "object", payload: `{"steps":[]}`, want: ""},
		{name: "absent", payload: ``, want: ""},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				reasoning := ""
				if testCase.payload != "" {
					reasoning = `,"reasoning_content":` + testCase.payload
				}
				model := testModel(t, func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write([]byte(`{"model":"deepseek-chat","choices":[{"message":{"content":"answer"` + reasoning + `},"finish_reason":"stop"}]}`))
				})
				response, err := model.Chat(t.Context(), loom.ChatRequest{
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
				})
				if err != nil {
					t.Fatal(err)
				}
				if response.ReasoningContent != testCase.want || response.Content != "answer" {
					t.Fatalf("response = %+v, want reasoning %q", response, testCase.want)
				}
			})
		})
	}
}

// The endpoint requires an assistant turn's reasoning back on the next call of a thinking
// tool loop; without it the API answers with "The reasoning_content in the thinking mode must
// be passed back to the API".
func TestBuildRequestCarriesReasoningBack(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		model, recorder := recordingModel(t, "deepseek-reasoner")
		_, err := model.Chat(t.Context(), loom.ChatRequest{
			Messages: []loom.Message{
				{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("hi")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""},
				{
					Role:             loom.RoleAssistant,
					Parts:            []loom.ContentPart{loom.TextPart("calling")},
					ReasoningContent: "the reasoning that must come back",
					ToolCalls:        []loom.ToolCall{{ID: "c1", Name: "lookup", Arguments: `{}`}},
					ReasoningDetails: nil,
					Name:             "",
					ToolCallID:       "",
				},
				{Role: loom.RoleTool, Parts: []loom.ContentPart{loom.TextPart("result")}, ToolCallID: "c1", ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: ""},
			},
			Reasoning:        loom.Reasoning{Mode: loom.ReasoningModeEnabled, Effort: ""},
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
		if assistant["reasoning_content"] != "the reasoning that must come back" {
			t.Fatalf("assistant message = %#v", assistant)
		}
	})
}
