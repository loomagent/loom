package openrouter_test

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/loomagent/loom"
	"github.com/loomagent/loom/providers/openrouter"
)

func testModel(t *testing.T, handler http.HandlerFunc) *openrouter.Model {
	t.Helper()
	server := httptest.NewTestServer(t, handler)
	m, err := openrouter.New(openrouter.Config{
		APIKey:         "test",
		BaseURL:        "https://example.com" + "/api/v1",
		ModelName:      "x-ai/grok-4.3",
		HTTPClient:     server.Client(),
		Retry:          &loom.RetryConfig{Mode: loom.RetryModeDisabled, MaxRetries: 0, RateLimitMaxElapsed: 0, InitialBackoff: 0, MaxBackoff: 0, PerCallTimeout: 0, AttemptLimiter: nil, AttemptMeta: loom.AttemptMeta{ModelInfo: loom.ModelInfo{Ref: loom.ModelRef{InstanceID: "", SnapshotID: ""}, Provider: "", RequestModel: ""}, QuotaKey: "", QuotaLabel: "", Model: ""}},
		Ref:            loom.ModelRef{InstanceID: "", SnapshotID: ""},
		RequestHeaders: nil,
		Capabilities:   nil,
	})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestNameAndCapabilities(t *testing.T) {
	t.Parallel()

	caps := loom.ModelCapabilities{StructuredOutput: loom.StructuredOutputJSONSchema, Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}
	m, err := openrouter.New(openrouter.Config{APIKey: "test", ModelName: "x-ai/grok-4.3", Capabilities: &caps, Ref: loom.ModelRef{InstanceID: "", SnapshotID: ""}, BaseURL: "", Retry: nil, HTTPClient: nil, RequestHeaders: nil})
	if err != nil {
		t.Fatal(err)
	}
	if got := m.Name(); got != "openrouter/x-ai/grok-4.3" {
		t.Fatalf("Name() = %q", got)
	}
	if m.Capabilities().StructuredOutput != loom.StructuredOutputJSONSchema {
		t.Fatalf("Capabilities() = %+v", m.Capabilities())
	}
}

// Chat maps a provider response into Loom's shape: content, the OpenRouter
// "reasoning" extra field, tool calls, the finish reason, and usage.
func TestChatMapsResponse(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		m := testModel(t, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/api/v1/chat/completions" || r.Header.Get("Authorization") != "Bearer test" {
				t.Errorf("request contract: %s", r.URL.Path)
			}
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{
			"model": "x-ai/grok-4.3",
			"choices": [{
				"message": {
					"content": "answer",
					"reasoning": "because",
					"tool_calls": [{"id": "c1", "type": "function", "function": {"name": "lookup", "arguments": "{\"q\":1}"}}]
				},
				"finish_reason": "tool_calls"
			}],
			"usage": {"prompt_tokens": 1, "completion_tokens": 2, "total_tokens": 3, "completion_tokens_details": {"reasoning_tokens": 4}}
		}`)
		})

		out, err := m.Chat(t.Context(), loom.ChatRequest{Messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("hi")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}}, Reasoning: loom.Reasoning{Mode: loom.ReasoningModeDisabled, Effort: ""}, Tools: nil, ToolChoice: nil, Temperature: nil, TopP: nil, MaxTokens: nil, Stop: nil, ResponseFormat: "", StructuredOutput: nil})
		if err != nil {
			t.Fatal(err)
		}
		if out.Content != "answer" || out.ReasoningContent != "because" {
			t.Fatalf("content/reasoning = %q/%q", out.Content, out.ReasoningContent)
		}
		if out.FinishReason != loom.FinishReasonToolCalls {
			t.Fatalf("finish reason = %q", out.FinishReason)
		}
		if len(out.ToolCalls) != 1 || out.ToolCalls[0].ID != "c1" || out.ToolCalls[0].Name != "lookup" || out.ToolCalls[0].Arguments != `{"q":1}` {
			t.Fatalf("tool calls = %+v", out.ToolCalls)
		}
		if out.Usage.TotalTokens != 3 || out.Usage.ReasoningTokens != 4 || !out.Usage.ReasoningTokensKnown {
			t.Fatalf("usage = %+v", out.Usage)
		}
	})
}

func TestChatRejectsEmptyChoices(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		m := testModel(t, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"model":"m","choices":[]}`)
		})
		if _, err := m.Chat(t.Context(), loom.ChatRequest{Messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("hi")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}}, Reasoning: loom.Reasoning{Mode: loom.ReasoningModeDisabled, Effort: ""}, Tools: nil, ToolChoice: nil, Temperature: nil, TopP: nil, MaxTokens: nil, Stop: nil, ResponseFormat: "", StructuredOutput: nil}); err == nil {
			t.Fatal("a response with no choices accepted")
		}
	})
}

func TestStreamMapsDeltas(t *testing.T) {
	t.Parallel()
	synctest.Test(t, testStreamMapsDeltas)
}

func testStreamMapsDeltas(t *testing.T) {
	t.Helper()

	m := testModel(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"he\",\"reasoning\":\"th\"}}]}\n\n")
		fmt.Fprint(w, "data: {\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"llo\",\"tool_calls\":[{\"index\":0,\"id\":\"c1\",\"function\":{\"name\":\"lookup\",\"arguments\":\"{}\"}}]},\"finish_reason\":\"tool_calls\"}]}\n\n")
		fmt.Fprint(w, "data: {\"model\":\"m\",\"choices\":[],\"usage\":{\"total_tokens\":9}}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	})

	stream, err := m.Stream(t.Context(), loom.ChatRequest{Messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("hi")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}}, Reasoning: loom.Reasoning{Mode: loom.ReasoningModeDisabled, Effort: ""}, Tools: nil, ToolChoice: nil, Temperature: nil, TopP: nil, MaxTokens: nil, Stop: nil, ResponseFormat: "", StructuredOutput: nil})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = stream.Close() }()

	var reasoning strings.Builder
	var content strings.Builder
	var calls []loom.ToolCallDelta
	var usage *loom.Usage
	var finish loom.FinishReason
	for {
		chunk, recvErr := stream.Recv()
		if errors.Is(recvErr, io.EOF) {
			break
		}
		if recvErr != nil {
			t.Fatal(recvErr)
		}
		content.WriteString(chunk.ContentDelta)
		reasoning.WriteString(chunk.ReasoningContentDelta)
		calls = append(calls, chunk.ToolCallDeltas...)
		if chunk.Usage != nil {
			usage = chunk.Usage
		}
		if chunk.FinishReason != "" {
			finish = chunk.FinishReason
		}
	}
	if content.String() != "hello" || reasoning.String() != "th" {
		t.Fatalf("content/reasoning = %q/%q", content.String(), reasoning.String())
	}
	if finish != loom.FinishReasonToolCalls {
		t.Fatalf("finish reason = %q", finish)
	}
	if len(calls) != 1 || calls[0].ID != "c1" || calls[0].Name != "lookup" || calls[0].Arguments != "{}" {
		t.Fatalf("tool call deltas = %+v", calls)
	}
	if usage == nil || usage.TotalTokens != 9 {
		t.Fatalf("usage = %+v", usage)
	}
}

func TestStreamSurfacesUpstreamError(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		m := testModel(t, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusServiceUnavailable)
			fmt.Fprint(w, `{"error":{"message":"temporarily unavailable"}}`)
		})
		stream, err := m.Stream(t.Context(), loom.ChatRequest{Messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("hi")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}}, Reasoning: loom.Reasoning{Mode: loom.ReasoningModeDisabled, Effort: ""}, Tools: nil, ToolChoice: nil, Temperature: nil, TopP: nil, MaxTokens: nil, Stop: nil, ResponseFormat: "", StructuredOutput: nil})
		if err == nil {
			if _, recvErr := stream.Recv(); recvErr == nil {
				t.Fatal("upstream error accepted")
			}
		}
	})
}

func TestTranslateFinishReason(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		for raw, want := range map[string]loom.FinishReason{
			"stop":           loom.FinishReasonStop,
			"length":         loom.FinishReasonLength,
			"tool_calls":     loom.FinishReasonToolCalls,
			"function_call":  loom.FinishReasonToolCalls,
			"content_filter": loom.FinishReasonContentFilter,
			"":               "",
			"something-else": loom.FinishReasonStop,
		} {
			m := testModel(t, func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprint(w, `{"model":"m","choices":[{"index":0,"message":{"role":"assistant","content":"a"},"finish_reason":"`+raw+`"}]}`)
			})
			out, err := m.Chat(t.Context(), userRequest())
			if err != nil {
				t.Fatalf("finish reason %q: %v", raw, err)
			}
			if out.FinishReason != want {
				t.Errorf("finish reason %q mapped to %q, want %q", raw, out.FinishReason, want)
			}
		}
	})
}

// The structured reasoning_content field wins over the generic reasoning one.
func TestChatPrefersReasoningContent(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		m := testModel(t, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"model":"m","choices":[{"message":{"content":"a","reasoning":"generic","reasoning_content":"structured"},"finish_reason":"stop"}]}`)
		})
		out, err := m.Chat(t.Context(), loom.ChatRequest{Messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("hi")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}}, Reasoning: loom.Reasoning{Mode: loom.ReasoningModeDisabled, Effort: ""}, Tools: nil, ToolChoice: nil, Temperature: nil, TopP: nil, MaxTokens: nil, Stop: nil, ResponseFormat: "", StructuredOutput: nil})
		if err != nil {
			t.Fatal(err)
		}
		if out.ReasoningContent != "structured" {
			t.Fatalf("reasoning = %q, want the structured field", out.ReasoningContent)
		}
	})
}

// A reasoning field that is not a string is ignored rather than fatal.
func TestChatIgnoresNonStringReasoning(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		m := testModel(t, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"model":"m","choices":[{"message":{"content":"a","reasoning":{"nested":1}},"finish_reason":"stop"}]}`)
		})
		out, err := m.Chat(t.Context(), loom.ChatRequest{Messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("hi")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}}, Reasoning: loom.Reasoning{Mode: loom.ReasoningModeDisabled, Effort: ""}, Tools: nil, ToolChoice: nil, Temperature: nil, TopP: nil, MaxTokens: nil, Stop: nil, ResponseFormat: "", StructuredOutput: nil})
		if err != nil {
			t.Fatal(err)
		}
		if out.ReasoningContent != "" {
			t.Fatalf("non-string reasoning produced %q", out.ReasoningContent)
		}
	})
}
