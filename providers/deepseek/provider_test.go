package deepseek_test

import (
	jsonv2 "encoding/json/v2"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/loomagent/loom"
)

func TestClassifierTreats503AsTransientAndReadsRetryAfter(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		serviceUnavailable := firstAttempt(t, failWith(t, http.StatusServiceUnavailable, nil))
		if serviceUnavailable.ErrorClass != loom.ErrorClassTransient {
			t.Fatalf("503 class = %s, want transient", serviceUnavailable.ErrorClass)
		}
		if !serviceUnavailable.ServiceUnavailable {
			t.Fatal("503 must open the shared service-unavailable circuit")
		}
		rateLimited := firstAttempt(t, failWith(t, http.StatusTooManyRequests, func() string { return "7" }))
		if rateLimited.ErrorClass != loom.ErrorClassRateLimit {
			t.Fatalf("429 class = %s, want rate_limit", rateLimited.ErrorClass)
		}
		if rateLimited.RetryAfter != 7*time.Second {
			t.Fatalf("RetryAfter = %s, want 7s", rateLimited.RetryAfter)
		}
	})
}

// TestBuildRequestReasoningModeRequired is the provider-level backstop for the
// required-Mode contract: a caller that forgets Reasoning.Mode fails while the
// request is being built, and nothing is sent.
func TestBuildRequestReasoningModeRequired(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		m, recorder := recordingModel(t, "deepseek-chat")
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

// TestBuildRequestReasoningModeExplicit checks that an explicit enabled or disabled puts
// DeepSeek's own thinking object in the request, injected through the SDK's extra fields.
func TestBuildRequestReasoningModeExplicit(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		m, recorder := recordingModel(t, "deepseek-chat")
		for _, mode := range []loom.ReasoningMode{loom.ReasoningModeEnabled, loom.ReasoningModeDisabled} {
			_, err := m.Chat(t.Context(), loom.ChatRequest{
				Messages:         []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("hi")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}},
				Reasoning:        loom.Reasoning{Mode: mode, Effort: ""},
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
				t.Fatalf("mode=%s Chat: %v", mode, err)
			}
			data, err := jsonv2.Marshal(recorder.last(t))
			if err != nil {
				t.Fatalf("mode=%s marshal: %v", mode, err)
			}
			var body struct {
				Thinking *struct {
					Type string `json:"type"`
				} `json:"thinking"`
			}
			if unmarshalErr := jsonv2.Unmarshal(data, &body); unmarshalErr != nil {
				t.Fatalf("mode=%s unmarshal: %v", mode, unmarshalErr)
			}
			if body.Thinking == nil {
				t.Fatalf("mode=%s expected an explicit thinking field, it is missing: %s", mode, data)
			}
			if body.Thinking.Type != string(mode) {
				t.Fatalf("mode=%s thinking.type = %q", mode, body.Thinking.Type)
			}
		}
	})
}
