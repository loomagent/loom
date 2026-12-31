package loom_test

import (
	json "encoding/json/v2"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"

	"github.com/loomagent/loom"
	"github.com/loomagent/loom/providers/ark"
	"github.com/loomagent/loom/providers/deepseek"
	"github.com/loomagent/loom/providers/openrouter"
	"github.com/loomagent/loom/providers/zhipuai"
)

func TestDeclaredNativeEffortsReachProviderUnchanged(t *testing.T) {
	t.Parallel()

	for _, provider := range []string{"ark", "deepseek", "openrouter", "zhipuai"} {
		t.Run(provider, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				calls := 0
				server := newExactEffortServer(t, provider, &calls)
				defer server.Close()
				caps := &loom.ModelCapabilities{Reasoning: loom.ReasoningSupportToggleable, ReasoningEfforts: []loom.ReasoningEffort{"Exact-Level"}, StructuredOutput: "", ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}
				model, err := newManualEffortModel(provider, server.Client(), caps)
				if err != nil {
					t.Fatal(err)
				}
				req := loom.ChatRequest{Messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("hi")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}}, Reasoning: loom.Reasoning{Mode: loom.ReasoningModeEnabled, Effort: "Exact-Level"}, Tools: nil, ToolChoice: nil, Temperature: nil, TopP: nil, MaxTokens: nil, Stop: nil, ResponseFormat: "", StructuredOutput: nil}
				if _, err = model.Chat(t.Context(), req); err != nil {
					t.Fatal(err)
				}
				req.Reasoning.Effort = "exact-level"
				if _, err = model.Chat(t.Context(), req); err == nil {
					t.Fatal("undeclared case variant accepted")
				}
				if calls != 1 {
					t.Fatalf("invalid request reached network: %d", calls)
				}
			})
		})
	}
}

// newExactEffortServer counts requests and checks that the provider's wire
// effort field carries the declared effort byte for byte.
func newExactEffortServer(t *testing.T, provider string, calls *int) *httptest.Server {
	t.Helper()
	return httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*calls++
		var body map[string]any
		if err := json.UnmarshalRead(r.Body, &body); err != nil {
			t.Error(err)
		}
		got := body["reasoning_effort"]
		if provider == "openrouter" {
			got = body["reasoning"].(map[string]any)["effort"]
		}
		if got != "Exact-Level" {
			t.Errorf("effort transformed: %v", body)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"response","model":"manual-model","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{}}`))
	}))
}

// newManualEffortModel builds the named provider's model with caller-declared
// capabilities.
func newManualEffortModel(provider string, client *http.Client, caps *loom.ModelCapabilities) (loom.ChatModel, error) {
	switch provider {
	case "ark":
		return ark.New(ark.Config{APIKey: "test", ModelName: "manual-model", BaseURL: "https://example.com", HTTPClient: client, Capabilities: caps, Ref: loom.ModelRef{InstanceID: "", SnapshotID: ""}, Retry: nil, RequestHeaders: nil})
	case "deepseek":
		return deepseek.New(deepseek.Config{APIKey: "test", ModelName: "manual-model", BaseURL: "https://example.com", HTTPClient: client, Capabilities: caps, Ref: loom.ModelRef{InstanceID: "", SnapshotID: ""}, Retry: nil, RequestHeaders: nil})
	case "openrouter":
		return openrouter.New(openrouter.Config{APIKey: "test", ModelName: "manual-model", BaseURL: "https://example.com", HTTPClient: client, Capabilities: caps, Ref: loom.ModelRef{InstanceID: "", SnapshotID: ""}, Retry: nil, RequestHeaders: nil})
	case "zhipuai":
		return zhipuai.New(zhipuai.Config{APIKey: "test", ModelName: "manual-model", BaseURL: "https://example.com", HTTPClient: client, Capabilities: caps, Ref: loom.ModelRef{InstanceID: "", SnapshotID: ""}, Retry: nil, RequestHeaders: nil})
	}
	return nil, fmt.Errorf("unknown provider %q", provider)
}
