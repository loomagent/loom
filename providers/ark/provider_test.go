package ark_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"github.com/loomagent/loom"
	"github.com/loomagent/loom/providers/ark"
)

func TestRequestHeadersAreSnapshottedAndSent(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		const headerName = "X-Ark-Policy"
		const headerValue = "reviewed-policy"
		server := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if got := r.Header.Get(headerName); got != headerValue {
				t.Errorf("%s = %q, want %q", headerName, got, headerValue)
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"response","model":"ep-test","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{}}`))
		}))
		client := server.Client()

		headers := map[string]string{headerName: headerValue}
		model, err := ark.New(ark.Config{
			APIKey: "test-key", ModelName: "ep-test", BaseURL: server.URL, HTTPClient: client,
			Retry:          &loom.RetryConfig{Mode: loom.RetryModeDisabled, MaxRetries: 0, RateLimitMaxElapsed: 0, InitialBackoff: 0, MaxBackoff: 0, PerCallTimeout: 0, AttemptLimiter: nil, AttemptMeta: loom.AttemptMeta{ModelInfo: loom.ModelInfo{Ref: loom.ModelRef{InstanceID: "", SnapshotID: ""}, Provider: "", RequestModel: ""}, QuotaKey: "", QuotaLabel: "", Model: ""}},
			RequestHeaders: headers,
			Ref:            loom.ModelRef{InstanceID: "", SnapshotID: ""},
			Capabilities:   nil,
		})
		if err != nil {
			t.Fatal(err)
		}
		headers[headerName] = "mutated-after-construction"
		response, err := model.Chat(t.Context(), userRequest())
		if err != nil {
			t.Fatal(err)
		}
		if response.Content != "ok" {
			t.Fatalf("content = %q, want ok", response.Content)
		}
	})
}

// TestBuildRequestReasoningModeRequired is the provider-level backstop for the
// required-Mode contract: a caller that forgets Reasoning.Mode fails while the
// request is being built, and nothing is sent.
func TestBuildRequestReasoningModeRequired(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		m, recorder := wireModel(t, okReply)
		_, err := m.Chat(t.Context(), loom.ChatRequest{
			Messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("hi")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}},
			// Reasoning is deliberately omitted
			Tools:            nil,
			ToolChoice:       nil,
			Temperature:      nil,
			TopP:             nil,
			MaxTokens:        nil,
			Stop:             nil,
			Reasoning:        loom.Reasoning{Mode: "", Effort: ""},
			ResponseFormat:   "",
			StructuredOutput: nil,
		})
		if err == nil {
			t.Fatal("a missing Reasoning.Mode must fail")
		}
		if !strings.Contains(err.Error(), "is required") {
			t.Fatalf("error %q does not say the mode is required", err.Error())
		}
		if recorder.count() != 0 {
			t.Fatalf("a rejected request reached the endpoint %d times", recorder.count())
		}
	})
}

// TestBuildRequestReasoningModeExplicit checks that an explicit enabled or disabled maps
// onto the request-level thinking field.
func TestBuildRequestReasoningModeExplicit(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		tests := []struct {
			mode loom.ReasoningMode
			want string
		}{
			{loom.ReasoningModeEnabled, "enabled"},
			{loom.ReasoningModeDisabled, "disabled"},
		}
		for _, tt := range tests {
			m, recorder := wireModel(t, okReply)
			req := userRequest()
			req.Reasoning = loom.Reasoning{Mode: tt.mode, Effort: ""}
			if _, err := m.Chat(t.Context(), req); err != nil {
				t.Fatalf("mode=%s Chat: %v", tt.mode, err)
			}
			thinking, ok := recorder.last(t)["thinking"].(map[string]any)
			if !ok {
				t.Fatalf("mode=%s expected an explicit thinking field, got %#v", tt.mode, recorder.last(t)["thinking"])
			}
			if thinking["type"] != tt.want {
				t.Fatalf("mode=%s thinking.type = %v, want %q", tt.mode, thinking["type"], tt.want)
			}
		}
	})
}

func TestArkManuallyDeclaredEffortWireAndRejection(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		model   string
		effort  loom.ReasoningEffort
		wantErr bool
	}{
		{"doubao-seed-evolving", "medium", false},
		{"doubao-seed-evolving", "max", true},
		{"deepseek-v4-pro-ga-260813", "max", false},
		{"deepseek-v4-pro-ga-260813", "medium", true},
	} {
		efforts := []loom.ReasoningEffort{"low", "high", "max"}
		if tc.model == "doubao-seed-evolving" {
			efforts = []loom.ReasoningEffort{"low", "medium", "high", "minimal"}
		}
		caps := loom.ModelCapabilities{Reasoning: loom.ReasoningSupportToggleable, ReasoningEfforts: efforts, StructuredOutput: "", ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}
		m, err := ark.New(ark.Config{APIKey: "test", ModelName: tc.model, Capabilities: &caps, Ref: loom.ModelRef{InstanceID: "", SnapshotID: ""}, BaseURL: "", Retry: nil, RequestHeaders: nil, HTTPClient: nil})
		if err != nil {
			t.Fatal(err)
		}
		body, err := m.ReasoningRequestParameters(loom.Reasoning{Mode: loom.ReasoningModeEnabled, Effort: tc.effort})
		if tc.wantErr {
			if _, ok := errors.AsType[*loom.RequestValidationError](err); !ok {
				t.Fatalf("expected local alias error: %v", err)
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if body["reasoning_effort"] != string(tc.effort) || body["thinking"].(map[string]any)["type"] != "enabled" {
			t.Fatalf("body=%+v", body)
		}
		body, err = m.ReasoningRequestParameters(loom.Reasoning{Mode: loom.ReasoningModeDisabled, Effort: ""})
		if err != nil {
			t.Fatal(err)
		}
		if body["reasoning_effort"] != nil || body["thinking"].(map[string]any)["type"] != "disabled" {
			t.Fatalf("body=%+v", body)
		}
	}
}

func TestExplicitNoneDeclarationRejectsEnabledBeforeNetwork(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		var calls atomic.Int32
		server := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			calls.Add(1)
			w.WriteHeader(http.StatusInternalServerError)
		}))
		client := server.Client()
		caps := loom.ModelCapabilities{Reasoning: loom.ReasoningSupportNone, StructuredOutput: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}
		model, err := ark.New(ark.Config{APIKey: "test", ModelName: "doubao-seed-evolving", BaseURL: server.URL, HTTPClient: client, Capabilities: &caps, Ref: loom.ModelRef{InstanceID: "", SnapshotID: ""}, Retry: nil, RequestHeaders: nil})
		if err != nil {
			t.Fatal(err)
		}
		_, err = model.Chat(t.Context(), loom.ChatRequest{Messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("hello")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}}, Reasoning: loom.Reasoning{Mode: loom.ReasoningModeEnabled, Effort: ""}, Tools: nil, ToolChoice: nil, Temperature: nil, TopP: nil, MaxTokens: nil, Stop: nil, ResponseFormat: "", StructuredOutput: nil})
		if _, ok := errors.AsType[*loom.RequestValidationError](err); !ok {
			t.Fatalf("expected local contradiction, got %v", err)
		}
		if calls.Load() != 0 {
			t.Fatalf("invalid declaration sent %d HTTP requests", calls.Load())
		}
		probeCaps := loom.ReasoningProbeCapabilities(true)
		model, err = ark.New(ark.Config{APIKey: "test", ModelName: "doubao-seed-evolving", Capabilities: &probeCaps, Ref: loom.ModelRef{InstanceID: "", SnapshotID: ""}, BaseURL: "", Retry: nil, RequestHeaders: nil, HTTPClient: nil})
		if err != nil {
			t.Fatal(err)
		}
		params, err := model.ReasoningRequestParameters(loom.Reasoning{Mode: loom.ReasoningModeDisabled, Effort: ""})
		if err != nil || len(params) != 0 {
			t.Fatalf("isolated default probe must omit: params=%+v err=%v", params, err)
		}
	})
}

func TestModelNameAndCapabilities(t *testing.T) {
	t.Parallel()

	caps := loom.ModelCapabilities{StructuredOutput: loom.StructuredOutputJSONSchema, Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}
	m, err := ark.New(ark.Config{APIKey: "test", ModelName: "ep-2026", Capabilities: &caps, Ref: loom.ModelRef{InstanceID: "", SnapshotID: ""}, BaseURL: "", Retry: nil, RequestHeaders: nil, HTTPClient: nil})
	if err != nil {
		t.Fatal(err)
	}
	if got := m.Name(); got != "ark/ep-2026" {
		t.Fatalf("Name() = %q", got)
	}
	if m.Capabilities().StructuredOutput != loom.StructuredOutputJSONSchema {
		t.Fatalf("Capabilities() = %+v", m.Capabilities())
	}
}
