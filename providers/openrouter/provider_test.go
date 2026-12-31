package openrouter_test

import (
	json "encoding/json/v2"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/loomagent/loom"
)

func TestClassifierTreats503AsTransient(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		got := firstAttempt(t, failWith(t, http.StatusServiceUnavailable))
		if got.ErrorClass != loom.ErrorClassTransient {
			t.Fatalf("503 class = %s, want transient", got.ErrorClass)
		}
		if !got.ServiceUnavailable {
			t.Fatal("503 must open the shared service-unavailable circuit")
		}
	})
}

// TestBuildRequestReasoningModeRequired is the provider-level backstop for the
// required-Mode contract: a caller that forgets Reasoning.Mode fails while the
// request is being built, and nothing is sent.
func TestBuildRequestReasoningModeRequired(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		m, recorder := recordingModel(t, nil)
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
		if recorder.count() != 0 {
			t.Fatal("a rejected request reached the endpoint")
		}
		if err == nil {
			t.Fatal("a missing Reasoning.Mode must fail")
		}
		if !strings.Contains(err.Error(), "is required") {
			t.Fatalf("error %q does not say the mode is required", err.Error())
		}
	})
}

func TestBuildRequestRejectsUnknownMessageRole(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		m, recorder := recordingModel(t, nil)
		_, err := m.Chat(t.Context(), loom.ChatRequest{
			Messages:         []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("task")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}, {Role: loom.Role("invalid"), Parts: []loom.ContentPart{loom.TextPart("hi")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}},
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
		if recorder.count() != 0 {
			t.Fatal("a rejected request reached the endpoint")
		}
		if err == nil || !strings.Contains(err.Error(), `unknown role "invalid"`) {
			t.Fatalf("expected an unknown-role error, got %v", err)
		}
	})
}

// TestBuildRequestReasoningModeExplicit checks that an explicit enabled or disabled maps
// onto OpenRouter's single reasoning object, injected through the request ExtraFields.
func TestBuildRequestReasoningModeExplicit(t *testing.T) {
	t.Parallel()
	synctest.Test(t, testBuildRequestReasoningModeExplicit)
}

func testBuildRequestReasoningModeExplicit(t *testing.T) {
	t.Helper()

	m, recorder := recordingModel(t, nil)
	tests := []struct {
		mode        loom.ReasoningMode
		effort      loom.ReasoningEffort
		wantEnabled bool
		wantEffort  string
	}{
		{mode: loom.ReasoningModeEnabled, wantEnabled: true, effort: "", wantEffort: ""},
		{mode: loom.ReasoningModeEnabled, effort: loom.ReasoningEffortHigh, wantEnabled: true, wantEffort: "high"},
		{mode: loom.ReasoningModeDisabled, wantEnabled: false, effort: "", wantEffort: ""},
	}
	for _, tt := range tests {
		_, err := m.Chat(t.Context(), loom.ChatRequest{
			Messages:         []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("hi")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}},
			Reasoning:        loom.Reasoning{Mode: tt.mode, Effort: tt.effort},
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
			t.Fatalf("mode=%s Chat: %v", tt.mode, err)
		}
		encoded, err := json.Marshal(recorder.last(t))
		if err != nil {
			t.Fatalf("mode=%s marshal request: %v", tt.mode, err)
		}
		var body map[string]any
		if unmarshalErr := json.Unmarshal(encoded, &body); unmarshalErr != nil {
			t.Fatalf("mode=%s unmarshal request: %v", tt.mode, unmarshalErr)
		}
		reasoning, ok := body["reasoning"].(map[string]any)
		if !ok {
			t.Fatalf("mode=%s expected a reasoning object in the request, got %s", tt.mode, encoded)
		}
		if reasoning["enabled"] != tt.wantEnabled {
			t.Fatalf("mode=%s reasoning.enabled = %v, want %v", tt.mode, reasoning["enabled"], tt.wantEnabled)
		}
		if tt.wantEffort != "" && reasoning["effort"] != tt.wantEffort {
			t.Fatalf("mode=%s reasoning.effort = %v, want %v", tt.mode, reasoning["effort"], tt.wantEffort)
		}
	}
}

func TestNativeGatewayEffortsAndDisabled(t *testing.T) {
	t.Parallel()
	synctest.Test(t, testNativeGatewayEffortsAndDisabled)
}

func testNativeGatewayEffortsAndDisabled(t *testing.T) {
	t.Helper()

	for _, effort := range []loom.ReasoningEffort{"minimal", "xhigh", "max"} {
		caps := loom.ModelCapabilities{Reasoning: loom.ReasoningSupportToggleable, ReasoningEfforts: []loom.ReasoningEffort{effort}, StructuredOutput: "", ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}
		m, recorder := recordingModel(t, &caps)
		body, err := m.ReasoningRequestParameters(loom.Reasoning{Mode: loom.ReasoningModeEnabled, Effort: effort})
		if err != nil {
			t.Fatal(err)
		}
		r := body["reasoning"].(map[string]any)
		if r["enabled"] != true || r["effort"] != string(effort) {
			t.Fatalf("changed effort semantics: %+v", body)
		}
		body, err = m.ReasoningRequestParameters(loom.Reasoning{Mode: loom.ReasoningModeDisabled, Effort: ""})
		if err != nil {
			t.Fatal(err)
		}
		r = body["reasoning"].(map[string]any)
		if r["enabled"] != false || r["effort"] != nil {
			t.Fatalf("disable: %+v", body)
		}
		req := userRequest()
		req.Reasoning = loom.Reasoning{Mode: loom.ReasoningModeEnabled, Effort: "unknown"}
		if _, chatErr := m.Chat(t.Context(), req); chatErr == nil {
			t.Fatal("undeclared effort accepted")
		}
		if recorder.count() != 0 {
			t.Fatal("a rejected request reached the endpoint")
		}
	}
}
