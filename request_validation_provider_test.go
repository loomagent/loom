package loom_test

import (
	"context"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"github.com/loomagent/loom"
	"github.com/loomagent/loom/providers/ark"
	"github.com/loomagent/loom/providers/deepseek"
	"github.com/loomagent/loom/providers/openrouter"
	"github.com/loomagent/loom/providers/zhipuai"
)

func TestUserCannotSendChatWithoutUserMessage(t *testing.T) {
	t.Parallel()

	constructors := []struct {
		name     string
		newModel func(string, *http.Client) (loom.ChatModel, error)
	}{
		{"ark", func(u string, c *http.Client) (loom.ChatModel, error) {
			return ark.New(ark.Config{APIKey: "fake-only", ModelName: "fake-model", BaseURL: u, HTTPClient: c, Ref: loom.ModelRef{InstanceID: "", SnapshotID: ""}, Retry: nil, Capabilities: nil, RequestHeaders: nil})
		}},
		{"deepseek", func(u string, c *http.Client) (loom.ChatModel, error) {
			return deepseek.New(deepseek.Config{APIKey: "fake-only", ModelName: "fake-model", BaseURL: u, HTTPClient: c, Ref: loom.ModelRef{InstanceID: "", SnapshotID: ""}, Retry: nil, RequestHeaders: nil, Capabilities: nil})
		}},
		{"openrouter", func(u string, c *http.Client) (loom.ChatModel, error) {
			return openrouter.New(openrouter.Config{APIKey: "fake-only", ModelName: "fake-model", BaseURL: u, HTTPClient: c, Ref: loom.ModelRef{InstanceID: "", SnapshotID: ""}, Retry: nil, RequestHeaders: nil, Capabilities: nil})
		}},
		{"zhipuai", func(u string, c *http.Client) (loom.ChatModel, error) {
			return zhipuai.New(zhipuai.Config{APIKey: "fake-only", ModelName: "fake-model", BaseURL: u, HTTPClient: c, Ref: loom.ModelRef{InstanceID: "", SnapshotID: ""}, Retry: nil, RequestHeaders: nil, Capabilities: nil})
		}},
	}
	cases := []struct {
		name     string
		messages []loom.Message
		valid    bool
	}{
		{"empty context", nil, false},
		{"system only", []loom.Message{{Role: loom.RoleSystem, Parts: []loom.ContentPart{loom.TextPart("classify")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}}, false},
		{"two system messages", []loom.Message{{Role: loom.RoleSystem, Parts: []loom.ContentPart{loom.TextPart("classify")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}, {Role: loom.RoleSystem, Parts: []loom.ContentPart{loom.TextPart("JSON schema")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}}, false},
		{"assistant only", []loom.Message{{Role: loom.RoleAssistant, Parts: []loom.ContentPart{loom.TextPart("answer")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}}, false},
		{"tool only", []loom.Message{{Role: loom.RoleTool, ToolCallID: "call-1", Parts: []loom.ContentPart{loom.TextPart("result")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: ""}}, false},
		{"user task", []loom.Message{{Role: loom.RoleSystem, Parts: []loom.ContentPart{loom.TextPart("rules")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}, {Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("task")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}}, true},
		{"assistant continuation", []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("task")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}, {Role: loom.RoleAssistant, Parts: []loom.ContentPart{loom.TextPart("answer")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}}, true},
		{"tool continuation", []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("task")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}, {Role: loom.RoleAssistant, ToolCalls: []loom.ToolCall{{ID: "call-1", Name: "lookup", Arguments: "{}"}}, Parts: nil, ReasoningContent: "", ReasoningDetails: nil, Name: "", ToolCallID: ""}, {Role: loom.RoleTool, ToolCallID: "call-1", Parts: []loom.ContentPart{loom.TextPart("result")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: ""}}, true},
	}
	for _, provider := range constructors {
		for _, tc := range cases {
			for _, entry := range []string{"chat", "stream", "call model", "stream to step", "final stream"} {
				t.Run("user "+provider.name+" "+entry+" "+tc.name, func(t *testing.T) {
					t.Parallel()

					synctest.Test(t, func(t *testing.T) {
						checkMissingUserRequest(t, provider.newModel, entry, tc.messages, tc.valid)
					})
				})
			}
		}
	}
}

// checkMissingUserRequest sends messages through the provider entry point
// named by entry and checks that a history without a user message fails
// locally, while a valid history reaches the endpoint and answers normally.
func checkMissingUserRequest(t *testing.T, newModel func(string, *http.Client) (loom.ChatModel, error), entry string, messages []loom.Message, valid bool) {
	t.Helper()
	// Given an endpoint ledger, requests with no user must never reach it.
	var reached atomic.Bool
	server := newMissingUserServer(t, &reached)
	model, err := newModel("https://example.com", server.Client())
	if err != nil {
		t.Fatal(err)
	}
	req := loom.ChatRequest{Messages: messages, Reasoning: loom.Reasoning{Mode: loom.ReasoningModeDisabled, Effort: ""}, Tools: nil, ToolChoice: nil, Temperature: nil, TopP: nil, MaxTokens: nil, Stop: nil, ResponseFormat: "", StructuredOutput: nil}
	// When a caller uses a direct provider or public model entry point,
	// then it receives a recognizable local error, or the normal answer for valid history.
	content, err := sendThroughEntry(t, model, req, entry)
	if valid {
		if err != nil || content != "ok" || !reached.Load() {
			t.Fatalf("valid history: content=%q reached=%t error=%v", content, reached.Load(), err)
		}
		return
	}
	var local *loom.RequestValidationError
	if !errors.Is(err, loom.ErrMissingUserMessage) || !errors.As(err, &local) || reached.Load() {
		t.Fatalf("missing user must fail locally before a billable request: reached=%t error=%v", reached.Load(), err)
	}
}

// newMissingUserServer answers chat and stream requests normally and records
// whether any request reached it.
func newMissingUserServer(t *testing.T, reached *atomic.Bool) *httptest.Server {
	t.Helper()
	return httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached.Store(true)
		var body struct {
			Stream bool `json:"stream"`
		}
		if err := jsonv2.UnmarshalRead(r.Body, &body); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if body.Stream {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"model":"fake-model","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`)
	}))
}

// sendThroughEntry sends req through the named entry point and returns the
// answer content collected so far together with the entry point's error.
func sendThroughEntry(t *testing.T, model loom.ChatModel, req loom.ChatRequest, entry string) (string, error) {
	t.Helper()
	switch entry {
	case "chat":
		resp, err := model.Chat(t.Context(), req)
		return responseContent(resp), err
	case "call model":
		resp, err := loom.CallModel(t.Context(), "test", model, req, loom.WithModelFailover(loom.FailoverConfig{GetFailoverModel: func(_ context.Context, _ loom.FailoverAttempt) (loom.ChatModel, error) {
			t.Error("invalid input must not select another model")
			return nil, fmt.Errorf("unexpected failover")
		}, ShouldFailover: nil}))
		return responseContent(resp), err
	case "stream":
		return drainEntryStream(t.Context(), model, req)
	case "stream to step":
		var content strings.Builder
		_, err := loom.Run(t.Context(), func(ctx context.Context, w loom.TurnWriter, _ []loom.Turn, _ loom.UserMessage) error {
			resp, streamErr := loom.StreamLLMToStep(ctx, w, "test", model, req)
			if streamErr != nil {
				return streamErr
			}
			content.WriteString(resp.Content)
			return w.FinalAnswer(ctx, content.String())
		}, loom.RunOptions{ConversationID: "validation", Sinks: nil, History: nil, Input: loom.UserMessage{Parts: nil, Source: "", Purpose: ""}, TurnIndex: 0, Metadata: nil, OnSinkErr: nil, StrictSink: false, CaptureContent: false, AgentName: "", SpanAttributes: nil})
		return content.String(), err
	case "final stream":
		var content strings.Builder
		_, err := loom.Run(t.Context(), func(ctx context.Context, w loom.TurnWriter, _ []loom.Turn, _ loom.UserMessage) error {
			resp, streamErr := loom.StreamLLMToFinalAnswer(ctx, w, "test", model, req)
			if resp != nil {
				content.WriteString(resp.Content)
			}
			return streamErr
		}, loom.RunOptions{ConversationID: "validation", Sinks: nil, History: nil, Input: loom.UserMessage{Parts: nil, Source: "", Purpose: ""}, TurnIndex: 0, Metadata: nil, OnSinkErr: nil, StrictSink: false, CaptureContent: false, AgentName: "", SpanAttributes: nil})
		return content.String(), err
	default:
		t.Fatal("unknown entry point")
		return "", nil
	}
}

func responseContent(resp *loom.ChatResponse) string {
	if resp == nil {
		return ""
	}
	return resp.Content
}

// drainEntryStream opens a provider stream and reads it to EOF, returning the
// streamed content and the first non-EOF error.
func drainEntryStream(ctx context.Context, model loom.ChatModel, req loom.ChatRequest) (string, error) {
	var content strings.Builder
	stream, err := model.Stream(ctx, req)
	if stream == nil {
		return content.String(), err
	}
	defer func() { _ = stream.Close() }()
	for {
		var chunk *loom.Chunk
		chunk, err = stream.Recv()
		if errors.Is(err, io.EOF) {
			return content.String(), nil
		}
		if err != nil {
			return content.String(), err
		}
		content.WriteString(chunk.ContentDelta)
	}
}
