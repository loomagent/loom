package deepseek_test

import (
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"

	"github.com/loomagent/loom"
	"github.com/loomagent/loom/providers/deepseek"
)

type usagePresenceCase struct {
	name, usage string
	known       bool
	tokens      uint64
}

func TestUsagePresenceOnWire(t *testing.T) {
	t.Parallel()
	cases := []usagePresenceCase{
		{"missing usage", "", false, 0},
		{"null usage", `,"usage":null`, false, 0},
		{"missing details", `,"usage":{"total_tokens":12}`, false, 0},
		{"null details", `,"usage":{"completion_tokens_details":null}`, false, 0},
		{"missing count", `,"usage":{"completion_tokens_details":{}}`, false, 0},
		{"null count", `,"usage":{"completion_tokens_details":{"reasoning_tokens":null}}`, false, 0},
		{"zero", `,"usage":{"prompt_tokens":5,"completion_tokens":7,"total_tokens":12,"prompt_cache_hit_tokens":2,"completion_tokens_details":{"reasoning_tokens":0}}`, true, 0},
		{"positive", `,"usage":{"completion_tokens_details":{"reasoning_tokens":595}}`, true, 595},
	}
	for _, stream := range []bool{false, true} {
		for _, tc := range cases {
			t.Run(fmt.Sprintf("%s/stream=%v", tc.name, stream), func(t *testing.T) {
				t.Parallel()
				synctest.Test(t, func(t *testing.T) {
					server := httptest.NewTestServer(t, usagePresenceHandler(t, stream, tc.usage))
					m, err := deepseek.New(deepseek.Config{APIKey: "test", BaseURL: "https://example.com", HTTPClient: server.Client(), ModelName: "deepseek-future", Retry: &loom.RetryConfig{Mode: loom.RetryModeDisabled, MaxRetries: 0, RateLimitMaxElapsed: 0, InitialBackoff: 0, MaxBackoff: 0, PerCallTimeout: 0, AttemptLimiter: nil, AttemptMeta: loom.AttemptMeta{ModelInfo: loom.ModelInfo{Ref: loom.ModelRef{InstanceID: "", SnapshotID: ""}, Provider: "", RequestModel: ""}, QuotaKey: "", QuotaLabel: "", Model: ""}}, Ref: loom.ModelRef{InstanceID: "", SnapshotID: ""}, RequestHeaders: nil, Capabilities: nil})
					if err != nil {
						t.Fatal(err)
					}
					req := loom.ChatRequest{Messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("hello")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}}, Reasoning: loom.Reasoning{Mode: loom.ReasoningModeDisabled, Effort: ""}, Tools: nil, ToolChoice: nil, Temperature: nil, TopP: nil, MaxTokens: nil, Stop: nil, ResponseFormat: "", StructuredOutput: nil}
					var got loom.Usage
					if stream {
						got = streamedUsage(t, m, req)
					} else {
						got = chatUsage(t, m, req)
					}
					assertUsagePresence(t, tc, got)
				})
			})
		}
	}
}

// usagePresenceHandler checks the request contract and answers with the case's usage on the
// unary or streamed wire shape.
func usagePresenceHandler(t *testing.T, stream bool, usage string) http.Handler {
	t.Helper()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !usagePresenceRequestOK(t, r) {
			return
		}
		if stream {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = fmt.Fprint(w, "data: {\"model\":\"deepseek-future\",\"choices\":[{\"delta\":{\"content\":\"answer\"},\"finish_reason\":\"stop\"}]}\n\n")
			_, _ = fmt.Fprintf(w, "data: {\"choices\":[]%s}\n\n", usage)
			// Explicit missing telemetry after a known frame must not inherit it.
			_, _ = fmt.Fprint(w, "data: {\"choices\":[],\"usage\":{}}\n\ndata: [DONE]\n\n")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"model":"deepseek-future","choices":[{"message":{"content":"answer"},"finish_reason":"stop"}]%s}`, usage)
	})
}

// usagePresenceRequestOK reports the request contract violations and whether the body decoded.
func usagePresenceRequestOK(t *testing.T, r *http.Request) bool {
	t.Helper()
	if r.URL.Path != "/chat/completions" || r.Header.Get("Authorization") != "Bearer test" {
		t.Errorf("request contract: %s", r.URL.Path)
	}
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		t.Error(err)
		return false
	}
	var body map[string]any
	if unmarshalErr := jsonv2.Unmarshal(raw, &body); unmarshalErr != nil {
		t.Error(unmarshalErr)
		return false
	}
	if body["thinking"].(map[string]any)["type"] != "disabled" {
		t.Error("reasoning switch changed")
	}
	return true
}

func streamedUsage(t *testing.T, m loom.ChatModel, req loom.ChatRequest) loom.Usage {
	t.Helper()
	var got loom.Usage
	s, streamErr := m.Stream(t.Context(), req)
	if streamErr != nil {
		t.Fatal(streamErr)
	}
	defer func() { _ = s.Close() }()
	first, streamErr := s.Recv()
	if streamErr != nil || first.ContentDelta != "answer" || first.Usage != nil {
		t.Fatalf("first=%+v err=%v", first, streamErr)
	}
	chunk, streamErr := s.Recv()
	if streamErr != nil {
		t.Fatal(streamErr)
	}
	if chunk.Usage != nil {
		got = *chunk.Usage
	}
	last, streamErr := s.Recv()
	if streamErr != nil || last.Usage == nil || last.Usage.ReasoningTokensKnown {
		t.Fatalf("leaked presence: %+v %v", last, streamErr)
	}
	if _, recvErr := s.Recv(); !errors.Is(recvErr, io.EOF) {
		t.Fatalf("end=%v", recvErr)
	}
	return got
}

func chatUsage(t *testing.T, m loom.ChatModel, req loom.ChatRequest) loom.Usage {
	t.Helper()
	out, chatErr := m.Chat(t.Context(), req)
	if chatErr != nil {
		t.Fatal(chatErr)
	}
	if out.Content != "answer" {
		t.Fatal(out.Content)
	}
	return out.Usage
}

func assertUsagePresence(t *testing.T, tc usagePresenceCase, got loom.Usage) {
	t.Helper()
	if got.ReasoningTokensKnown != tc.known || got.ReasoningTokens != tc.tokens {
		t.Fatalf("got=%+v want known=%v tokens=%d", got, tc.known, tc.tokens)
	}
	if tc.name == "zero" && (got.PromptTokens != 5 || got.CompletionTokens != 7 || got.TotalTokens != 12 || got.CachedTokens != 2) {
		t.Fatalf("usage fields lost: %+v", got)
	}
}
