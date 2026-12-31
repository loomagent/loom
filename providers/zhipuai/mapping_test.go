package zhipuai_test

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/loomagent/loom"
	"github.com/loomagent/loom/providers/zhipuai"
)

func TestNewRejectsEmptyCredentials(t *testing.T) {
	t.Parallel()

	if _, err := zhipuai.New(zhipuai.Config{ModelName: "glm-5.3", Ref: loom.ModelRef{InstanceID: "", SnapshotID: ""}, APIKey: "", BaseURL: "", Retry: nil, HTTPClient: nil, RequestHeaders: nil, Capabilities: nil}); err == nil || !strings.Contains(err.Error(), "APIKey") {
		t.Fatalf("error = %v", err)
	}
	if _, err := zhipuai.New(zhipuai.Config{APIKey: "k", Ref: loom.ModelRef{InstanceID: "", SnapshotID: ""}, ModelName: "", BaseURL: "", Retry: nil, HTTPClient: nil, RequestHeaders: nil, Capabilities: nil}); err == nil || !strings.Contains(err.Error(), "ModelName") {
		t.Fatalf("error = %v", err)
	}
}

func TestModelIdentity(t *testing.T) {
	t.Parallel()

	caps := loom.ModelCapabilities{StructuredOutput: loom.StructuredOutputJSONObject, Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}
	model, err := zhipuai.New(zhipuai.Config{APIKey: "k", ModelName: "glm-5.3", Capabilities: &caps, Ref: loom.ModelRef{InstanceID: "", SnapshotID: ""}, BaseURL: "", Retry: nil, HTTPClient: nil, RequestHeaders: nil})
	if err != nil {
		t.Fatal(err)
	}
	if got := model.Name(); got != "zhipuai/glm-5.3" {
		t.Fatalf("Name() = %q", got)
	}
	if model.Capabilities().StructuredOutput != loom.StructuredOutputJSONObject {
		t.Fatalf("Capabilities() = %+v", model.Capabilities())
	}
}

// An unrecognised finish reason is an error rather than a pass-through: this endpoint uses
// its own set, so a value Loom does not know is one it cannot interpret. A content filter
// is the endpoint's moderation, and fails the call as such.
func TestTranslateFinishReason(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		chat := func(t *testing.T, raw string) (*loom.ChatResponse, error) {
			t.Helper()
			m := testModel(t, func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = fmt.Fprint(w, `{"model":"glm-5.3","choices":[{"finish_reason":"`+raw+`","message":{"role":"assistant","content":"ok"}}]}`)
			})
			return m.Chat(t.Context(), request())
		}
		for raw, want := range map[string]loom.FinishReason{
			"stop":       loom.FinishReasonStop,
			"length":     loom.FinishReasonLength,
			"tool_calls": loom.FinishReasonToolCalls,
		} {
			out, err := chat(t, raw)
			if err != nil {
				t.Fatalf("finish reason %q: %v", raw, err)
			}
			if out.FinishReason != want {
				t.Errorf("finish reason %q mapped to %q, want %q", raw, out.FinishReason, want)
			}
		}
		if _, err := chat(t, "content_filter"); !errors.Is(err, loom.ErrSensitiveContentRisk) {
			t.Errorf("content_filter = %v, want ErrSensitiveContentRisk", err)
		}
		for _, raw := range []string{"function_call", "something_new"} {
			_, err := chat(t, raw)
			if apiErr, ok := errors.AsType[*zhipuai.APIError](err); !ok || apiErr.Code != "invalid_finish_reason" {
				t.Errorf("finish reason %q = %v, want invalid_finish_reason", raw, err)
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
func recordingModel(t *testing.T, capabilities *loom.ModelCapabilities) (*zhipuai.Model, *wireRecorder) {
	t.Helper()
	recorder := &wireRecorder{mu: sync.Mutex{}, requests: nil}
	m := testModelWithCapabilities(t, capabilities, func(w http.ResponseWriter, r *http.Request) {
		recorder.add(readRequest(t, r))
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"model":"glm-5.3","choices":[{"finish_reason":"stop","message":{"role":"assistant","content":"ok"}}]}`)
	})
	return m, recorder
}

func TestTranslateReasoning(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		send := func(t *testing.T, capabilities *loom.ModelCapabilities, reasoning loom.Reasoning) map[string]any {
			t.Helper()
			m, recorder := recordingModel(t, capabilities)
			req := request()
			req.Reasoning = reasoning
			if _, err := m.Chat(t.Context(), req); err != nil {
				t.Fatal(err)
			}
			return recorder.last(t)
		}
		// A model that declares no reasoning is sent neither the switch nor an effort.
		none := loom.ModelCapabilities{Reasoning: loom.ReasoningSupportNone, StructuredOutput: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}
		omitted := send(t, &none, loom.Reasoning{Mode: loom.ReasoningModeDisabled, Effort: ""})
		if _, present := omitted["thinking"]; present {
			t.Fatalf("omit = %#v", omitted)
		}
		if _, present := omitted["reasoning_effort"]; present {
			t.Fatalf("an omitted switch carried an effort: %#v", omitted)
		}
		disabled := send(t, nil, loom.Reasoning{Mode: loom.ReasoningModeDisabled, Effort: ""})
		if thinking, _ := disabled["thinking"].(map[string]any); thinking["type"] != "disabled" {
			t.Fatalf("disabled = %#v", disabled)
		}
		enabled := send(t, nil, loom.Reasoning{Mode: loom.ReasoningModeEnabled, Effort: "max"})
		if thinking, _ := enabled["thinking"].(map[string]any); thinking["type"] != "enabled" || enabled["reasoning_effort"] != "max" {
			t.Fatalf("enabled = %#v", enabled)
		}
	})
}

// The header is the endpoint's own answer to "when may I come back", and this one bounds
// what a hostile or mistaken value can ask for.
func TestRetryAfter(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		retryAfter func() string
		want       time.Duration
	}{
		{name: "absent", retryAfter: nil, want: 0},
		{name: "seconds", retryAfter: func() string { return "7" }, want: 7 * time.Second},
		{name: "zero", retryAfter: func() string { return "0" }, want: 0},
		{name: "negative", retryAfter: func() string { return "-5" }, want: 0},
		{name: "beyond a day is clamped", retryAfter: func() string { return "999999" }, want: 86400 * time.Second},
		{name: "http date", retryAfter: func() string { return time.Now().Add(10 * time.Second).UTC().Format(http.TimeFormat) }, want: 10 * time.Second},
		{name: "junk", retryAfter: func() string { return "soon" }, want: 0},
	}
	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				limiter := &recordingLimiter{mu: sync.Mutex{}, results: nil}
				m := limitedModel(t, limiter, nil, func(w http.ResponseWriter, _ *http.Request) {
					if testCase.retryAfter != nil {
						w.Header().Set("Retry-After", testCase.retryAfter())
					}
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusTooManyRequests)
					_, _ = fmt.Fprint(w, `{"error":{"code":"1302","message":"rate limited"}}`)
				})
				_, _ = m.Chat(t.Context(), request())
				results := limiter.snapshot()
				if len(results) == 0 {
					t.Fatal("no attempt finished")
				}
				if got := results[0].RetryAfter; got != testCase.want {
					t.Fatalf("RetryAfter = %s, want %s", got, testCase.want)
				}
			})
		})
	}
	t.Run("not an API error", func(t *testing.T) {
		t.Parallel()

		limiter := &recordingLimiter{mu: sync.Mutex{}, results: nil}
		failing := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return nil, errors.New("network")
		})}
		m, err := zhipuai.New(zhipuai.Config{
			APIKey: "test-key", ModelName: "glm-5.3", BaseURL: "https://example.com/api/paas/v4/", HTTPClient: failing,
			Retry:          &loom.RetryConfig{Mode: loom.RetryModeDisabled, AttemptLimiter: limiter, MaxRetries: 0, RateLimitMaxElapsed: 0, InitialBackoff: 0, MaxBackoff: 0, PerCallTimeout: 0, AttemptMeta: loom.AttemptMeta{ModelInfo: loom.ModelInfo{Ref: loom.ModelRef{InstanceID: "", SnapshotID: ""}, Provider: "", RequestModel: ""}, QuotaKey: "", QuotaLabel: "", Model: ""}},
			Ref:            loom.ModelRef{InstanceID: "", SnapshotID: ""},
			RequestHeaders: nil,
			Capabilities:   nil,
		})
		if err != nil {
			t.Fatal(err)
		}
		_, _ = m.Chat(t.Context(), request())
		results := limiter.snapshot()
		if len(results) == 0 || results[0].RetryAfter != 0 {
			t.Fatalf("network error = %+v", results)
		}
	})
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) { return f(request) }

// buildRequestBody sends req to its own endpoint, so parallel subtests never
// share one, and returns the body the endpoint received.
func buildRequestBody(t *testing.T, req loom.ChatRequest) map[string]any {
	t.Helper()
	model, recorder := recordingModel(t, nil)
	if _, err := model.Chat(t.Context(), req); err != nil {
		t.Fatal(err)
	}
	return recorder.last(t)
}

// rejectRequest sends a request that must fail before anything reaches the endpoint.
func rejectRequest(t *testing.T, req loom.ChatRequest) error {
	t.Helper()
	model, recorder := recordingModel(t, nil)
	_, err := model.Chat(t.Context(), req)
	if sent := recorder.count(); sent != 0 {
		t.Fatalf("a rejected request reached the endpoint %d times", sent)
	}
	return err
}

func assertRolesAndToolHistory(t *testing.T, body map[string]any) {
	t.Helper()
	messages := body["messages"].([]any)
	for index, want := range []string{"system", "assistant", "tool", "user"} {
		if got := messages[index].(map[string]any)["role"]; got != want {
			t.Errorf("message %d role = %v, want %q", index, got, want)
		}
	}
	// The reasoning belongs to the assistant turn it produced, because this endpoint
	// asks for it back on the next call.
	assistant := messages[1].(map[string]any)
	if assistant["reasoning_content"] != "why" || len(assistant["tool_calls"].([]any)) != 1 {
		t.Errorf("assistant = %#v", assistant)
	}
	if tool := messages[2].(map[string]any); tool["tool_call_id"] != "c1" {
		t.Errorf("tool = %#v", tool)
	}
}

func assertStopSequenceLimit(t *testing.T, reasoning loom.Reasoning) {
	t.Helper()
	atLimit := buildRequestBody(t, loom.ChatRequest{Messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("x")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}},
		Stop: []string{"A", "B", "C", "D"}, Reasoning: reasoning, Tools: nil, ToolChoice: nil, Temperature: nil, TopP: nil, MaxTokens: nil, ResponseFormat: "", StructuredOutput: nil})
	if stops, ok := atLimit["stop"].([]any); !ok || len(stops) != 4 {
		t.Errorf("four stop sequences sent %#v", atLimit["stop"])
	}
	// The endpoint takes at most four, so the fifth is refused rather than dropped.
	err := rejectRequest(t, loom.ChatRequest{Messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("x")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}},
		Stop: []string{"A", "B", "C", "D", "E"}, Reasoning: reasoning, Tools: nil, ToolChoice: nil, Temperature: nil, TopP: nil, MaxTokens: nil, ResponseFormat: "", StructuredOutput: nil})
	if !errors.Is(err, loom.ErrUnsupportedCapability) {
		t.Fatalf("error = %v, want ErrUnsupportedCapability", err)
	}
}

// What the endpoint receives, branch by branch.
func TestBuildRequestBranches(t *testing.T) {
	t.Parallel()

	reasoning := loom.Reasoning{Mode: loom.ReasoningModeDisabled, Effort: ""}

	t.Run("roles and tool history", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			body := buildRequestBody(t, loom.ChatRequest{Messages: []loom.Message{
				{Role: loom.RoleSystem, Parts: []loom.ContentPart{loom.TextPart("rules")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""},
				{Role: loom.RoleAssistant, Parts: []loom.ContentPart{loom.TextPart("calling")}, ReasoningContent: "why", ToolCalls: []loom.ToolCall{{ID: "c1", Name: "search", Arguments: `{}`}}, ReasoningDetails: nil, Name: "", ToolCallID: ""},
				{Role: loom.RoleTool, Parts: []loom.ContentPart{loom.TextPart("result")}, ToolCallID: "c1", ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: ""},
				{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("hi")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""},
			}, Reasoning: reasoning, Tools: nil, ToolChoice: nil, Temperature: nil, TopP: nil, MaxTokens: nil, Stop: nil, ResponseFormat: "", StructuredOutput: nil})
			assertRolesAndToolHistory(t, body)
		})
	})

	t.Run("unknown role is refused", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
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
		})
	})

	t.Run("stop sequence limit", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			assertStopSequenceLimit(t, reasoning)
		})
	})

	t.Run("structured output", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			body := buildRequestBody(t, loom.ChatRequest{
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
			})
			format := body["response_format"].(map[string]any)
			schema := format["json_schema"].(map[string]any)
			// The endpoint accepts only [a-zA-Z0-9_-] in a schema name.
			if format["type"] != "json_schema" || schema["name"] != "Result_Name" || schema["strict"] != true {
				t.Errorf("structured output = %#v", format)
			}
		})
	})

	t.Run("reasoning travels as an extra field", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			caps := loom.ModelCapabilities{Reasoning: loom.ReasoningSupportAlwaysOn, ReasoningEfforts: []loom.ReasoningEffort{"max"}, StructuredOutput: "", ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}
			model, recorder := recordingModel(t, &caps)
			_, err := model.Chat(t.Context(), loom.ChatRequest{
				Messages:         []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("x")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}},
				Reasoning:        loom.Reasoning{Mode: loom.ReasoningModeEnabled, Effort: "max"},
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
			if thinking, ok := body["thinking"].(map[string]any); !ok || thinking["type"] != "enabled" {
				t.Fatalf("thinking extra = %#v", body["thinking"])
			}
			if body["reasoning_effort"] != "max" {
				t.Fatalf("reasoning_effort = %#v", body["reasoning_effort"])
			}
		})
	})
}

// The probe reports what the adapter serializes, so it has to see the switch and the effort.
func TestReasoningRequestParameters(t *testing.T) {
	t.Parallel()

	caps := loom.ModelCapabilities{Reasoning: loom.ReasoningSupportToggleable, ReasoningEfforts: []loom.ReasoningEffort{"max"}, StructuredOutput: "", ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}
	model, err := zhipuai.New(zhipuai.Config{APIKey: "k", ModelName: "glm-5.3", Capabilities: &caps, Ref: loom.ModelRef{InstanceID: "", SnapshotID: ""}, BaseURL: "", Retry: nil, HTTPClient: nil, RequestHeaders: nil})
	if err != nil {
		t.Fatal(err)
	}
	params, err := model.ReasoningRequestParameters(loom.Reasoning{Mode: loom.ReasoningModeEnabled, Effort: "max"})
	if err != nil {
		t.Fatal(err)
	}
	if thinking, ok := params["thinking"].(map[string]any); !ok || thinking["type"] != "enabled" {
		t.Fatalf("thinking = %#v", params["thinking"])
	}
	if params["reasoning_effort"] != "max" {
		t.Fatalf("reasoning_effort = %#v", params["reasoning_effort"])
	}

	params, err = model.ReasoningRequestParameters(loom.Reasoning{Mode: loom.ReasoningModeDisabled, Effort: ""})
	if err != nil {
		t.Fatal(err)
	}
	if thinking, ok := params["thinking"].(map[string]any); !ok || thinking["type"] != "disabled" {
		t.Fatalf("disabled thinking = %#v", params["thinking"])
	}
	if _, present := params["reasoning_effort"]; present {
		t.Fatalf("a disabled call sent an effort: %#v", params)
	}
}
