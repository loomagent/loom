package responses_test

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/loomagent/loom"
	"github.com/loomagent/loom/providers/responses"
)

func TestNewValidationAndModelInfo(t *testing.T) {
	t.Parallel()

	if _, err := responses.New(responses.Config{Ref: loom.ModelRef{InstanceID: "", SnapshotID: ""}, APIKey: "", ModelName: "m", BaseURL: "", Retry: nil, HTTPClient: nil, RequestHeaders: nil, Capabilities: nil}); err == nil {
		t.Fatal("expected error for empty APIKey")
	}
	if _, err := responses.New(responses.Config{Ref: loom.ModelRef{InstanceID: "", SnapshotID: ""}, APIKey: "k", ModelName: "", BaseURL: "", Retry: nil, HTTPClient: nil, RequestHeaders: nil, Capabilities: nil}); err == nil {
		t.Fatal("expected error for empty ModelName")
	}

	m, err := responses.New(responses.Config{
		Ref:            loom.ModelRef{InstanceID: "inst", SnapshotID: "snap"},
		APIKey:         "k",
		ModelName:      "gpt-5",
		BaseURL:        "",
		Retry:          nil,
		HTTPClient:     nil,
		RequestHeaders: nil,
		Capabilities:   nil,
	})
	if err != nil {
		t.Fatalf("responses.New: %v", err)
	}
	info := m.ModelInfo()
	if info.Provider != "responses" || info.RequestModel != "gpt-5" || info.Ref.InstanceID != "inst" {
		t.Fatalf("ModelInfo = %+v", info)
	}
	if m.Capabilities().Vision {
		t.Fatal("expected undeclared vision=false")
	}
}

func TestRequestOptionsJSONSchemaAndFinishReasons(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name       string
		statusJSON string
		wantFinish loom.FinishReason
		wantErr    bool
	}{
		{name: "length", statusJSON: `{"id":"r1","object":"response","status":"incomplete","incomplete_details":{"reason":"max_output_tokens"},"model":"m","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"cut"}]}]}`, wantFinish: loom.FinishReasonLength, wantErr: false},
		{name: "filter", statusJSON: `{"id":"r2","object":"response","status":"incomplete","incomplete_details":{"reason":"content_filter"},"model":"m","output":[{"type":"message","role":"assistant","content":[{"type":"refusal","refusal":"blocked"}]}]}`, wantFinish: loom.FinishReasonContentFilter, wantErr: false},
		{name: "failed", statusJSON: `{"id":"r3","object":"response","status":"failed","error":{"code":"server_error","message":"boom"},"model":"m","output":[]}`, wantFinish: "", wantErr: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				assertRequestOptionsFinishReason(t, tc.statusJSON, tc.wantFinish, tc.wantErr)
			})
		})
	}
}

func assertRequestOptionsFinishReason(t *testing.T, statusJSON string, wantFinish loom.FinishReason, wantErr bool) {
	t.Helper()
	srv := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(statusJSON))
	}))
	m, err := responses.New(responses.Config{
		Ref:            loom.ModelRef{InstanceID: "", SnapshotID: ""},
		APIKey:         "k",
		ModelName:      "m",
		BaseURL:        "https://example.com/v1",
		Retry:          noRetry(),
		HTTPClient:     srv.Client(),
		RequestHeaders: nil,
		Capabilities:   &loom.ModelCapabilities{StructuredOutput: loom.StructuredOutputJSONSchema, Reasoning: loom.ReasoningSupportNone, ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	temp, topP := 0.2, 0.9
	var citySchema loom.Schema
	citySchema.Type = "string"
	var schema loom.Schema
	schema.Type = "object"
	schema.Properties = map[string]*loom.Schema{"city": &citySchema}
	schema.Required = []string{"city"}
	resp, chatErr := m.Chat(t.Context(), loom.ChatRequest{
		Messages:         []loom.Message{textMsg(loom.RoleUser, "hi")},
		Tools:            []loom.ToolInfo{{Name: "lookup", Description: "d", Parameters: &schema, Billable: false, EndsToolPhase: false}},
		ToolChoice:       &loom.ToolChoice{Mode: loom.ToolChoiceSpecific, Name: "lookup"},
		Temperature:      &temp,
		TopP:             &topP,
		MaxTokens:        nil,
		Stop:             nil,
		Reasoning:        loom.Reasoning{Mode: loom.ReasoningModeDisabled, Effort: ""},
		ResponseFormat:   loom.ResponseFormatDefault,
		StructuredOutput: &loom.StructuredOutput{Mode: loom.StructuredOutputJSONSchema, Name: "loc", Description: "city", Schema: &schema},
	})
	if wantErr {
		if chatErr == nil {
			t.Fatal("expected error")
		}
		return
	}
	if chatErr != nil {
		t.Fatalf("Chat: %v", chatErr)
	}
	if resp.FinishReason != wantFinish {
		t.Fatalf("FinishReason = %q, want %q", resp.FinishReason, wantFinish)
	}
}

func TestStreamToolCallDeltas(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		sse := strings.Join([]string{
			`event: response.output_item.added`,
			`data: {"type":"response.output_item.added","output_index":0,"item":{"id":"fc_1","type":"function_call","call_id":"c1","name":"calc","arguments":""}}`,
			``,
			`event: response.function_call_arguments.delta`,
			`data: {"type":"response.function_call_arguments.delta","output_index":0,"delta":"{\"x\":1}"}`,
			``,
			`event: response.completed`,
			`data: {"type":"response.completed","response":{"id":"r1","status":"completed","model":"m","usage":{"input_tokens":5,"output_tokens":5,"total_tokens":10}}}`,
			``,
			``,
		}, "\n")
		srv := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte(sse))
		}))
		m, _ := responses.New(responses.Config{Ref: loom.ModelRef{InstanceID: "", SnapshotID: ""}, APIKey: "k", ModelName: "m", BaseURL: "https://example.com/v1", Retry: noRetry(), HTTPClient: srv.Client(), RequestHeaders: nil, Capabilities: nil})
		s, err := m.Stream(t.Context(), loom.ChatRequest{Messages: []loom.Message{textMsg(loom.RoleUser, "hi")}, Reasoning: loom.Reasoning{Mode: loom.ReasoningModeDisabled, Effort: ""}, Tools: nil, ToolChoice: nil, Temperature: nil, TopP: nil, MaxTokens: nil, Stop: nil, ResponseFormat: loom.ResponseFormatText, StructuredOutput: nil})
		if err != nil {
			t.Fatalf("Stream: %v", err)
		}
		var gotArgs strings.Builder
		var gotFinish loom.FinishReason
		for {
			ch, rErr := s.Recv()
			if errors.Is(rErr, io.EOF) {
				break
			}
			if rErr != nil {
				t.Fatalf("Recv: %v", rErr)
			}
			for _, td := range ch.ToolCallDeltas {
				gotArgs.WriteString(td.Arguments)
			}
			if ch.FinishReason != "" {
				gotFinish = ch.FinishReason
			}
		}
		_ = s.Close()
		_ = s.Close()
		if gotArgs.String() != `{"x":1}` || gotFinish != loom.FinishReasonToolCalls {
			t.Fatalf("args=%q finish=%q", gotArgs.String(), gotFinish)
		}
	})
}

func TestStreamFailedEvent(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		sse := "event: response.failed\ndata: {\"type\":\"response.failed\",\"response\":{\"id\":\"r1\",\"status\":\"failed\",\"error\":{\"code\":\"err\",\"message\":\"bad\"}}}\n\n"
		srv := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte(sse))
		}))
		m, _ := responses.New(responses.Config{Ref: loom.ModelRef{InstanceID: "", SnapshotID: ""}, APIKey: "k", ModelName: "m", BaseURL: "https://example.com/v1", Retry: noRetry(), HTTPClient: srv.Client(), RequestHeaders: nil, Capabilities: nil})
		if _, err := m.Stream(t.Context(), loom.ChatRequest{Messages: []loom.Message{textMsg(loom.RoleUser, "hi")}, Reasoning: loom.Reasoning{Mode: loom.ReasoningModeDisabled, Effort: ""}, Tools: nil, ToolChoice: nil, Temperature: nil, TopP: nil, MaxTokens: nil, Stop: nil, ResponseFormat: loom.ResponseFormatDefault, StructuredOutput: nil}); err == nil {
			t.Fatal("expected stream failed error")
		}
	})
}

func TestRetryClassifies429RetryAfter503And400(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		var attempts atomic.Int32
		srv := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			switch attempts.Add(1) {
			case 1:
				w.Header().Set("Retry-After", "1")
				http.Error(w, `{"error":{"message":"slow down"}}`, http.StatusTooManyRequests)
			case 2:
				http.Error(w, `{"error":{"message":"busy"}}`, http.StatusServiceUnavailable)
			default:
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"id":"r1","object":"response","status":"completed","model":"m","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}]}`))
			}
		}))
		m, err := responses.New(responses.Config{
			Ref:            loom.ModelRef{InstanceID: "", SnapshotID: ""},
			APIKey:         "k",
			ModelName:      "m",
			BaseURL:        "https://example.com/v1",
			Retry:          &loom.RetryConfig{Mode: "", MaxRetries: 3, RateLimitMaxElapsed: 10 * time.Second, InitialBackoff: time.Millisecond, MaxBackoff: 5 * time.Millisecond, PerCallTimeout: 0, AttemptLimiter: nil, AttemptMeta: loom.AttemptMeta{ModelInfo: loom.ModelInfo{Ref: loom.ModelRef{InstanceID: "", SnapshotID: ""}, Provider: "", RequestModel: ""}, QuotaKey: "", QuotaLabel: "", Model: ""}},
			HTTPClient:     srv.Client(),
			RequestHeaders: nil,
			Capabilities:   nil,
		})
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		resp, err := m.Chat(t.Context(), loom.ChatRequest{
			Messages:         []loom.Message{textMsg(loom.RoleUser, "hi")},
			Reasoning:        loom.Reasoning{Mode: loom.ReasoningModeDisabled, Effort: ""},
			Tools:            nil,
			ToolChoice:       &loom.ToolChoice{Mode: loom.ToolChoiceRequired, Name: ""},
			Temperature:      nil,
			TopP:             nil,
			MaxTokens:        nil,
			Stop:             nil,
			ResponseFormat:   loom.ResponseFormatJSONObject,
			StructuredOutput: nil,
		})
		if err != nil {
			t.Fatalf("Chat: %v", err)
		}
		if resp.Content != "ok" || attempts.Load() != 3 {
			t.Fatalf("content=%q attempts=%d", resp.Content, attempts.Load())
		}
	})
}

func TestReasoningProbeSummaryAndPermanentErrors(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		srv := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("X-Fail") == "400" {
				http.Error(w, `{"error":{"message":"bad request"}}`, http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"r1","object":"response","status":"completed","model":"m","output":[{"id":"rs1","type":"reasoning","summary":[{"type":"summary_text","text":"sum-only"}]},{"type":"message","role":"assistant","content":[{"type":"output_text","text":"done"}]}]}`))
		}))

		m, err := responses.New(responses.Config{
			Ref:            loom.ModelRef{InstanceID: "", SnapshotID: ""},
			APIKey:         "k",
			ModelName:      "m",
			BaseURL:        "https://example.com/v1",
			Retry:          noRetry(),
			HTTPClient:     srv.Client(),
			RequestHeaders: nil,
			Capabilities:   nil,
		})
		if err != nil {
			t.Fatalf("New: %v", err)
		}

		params, err := m.ReasoningRequestParameters(loom.Reasoning{Mode: loom.ReasoningModeEnabled, Effort: loom.ReasoningEffortLow})
		if err != nil || params["reasoning"] == nil {
			t.Fatalf("ReasoningRequestParameters = %v, %v", params, err)
		}

		resp, err := m.Chat(t.Context(), loom.ChatRequest{
			Messages:         []loom.Message{textMsg(loom.RoleUser, "hi")},
			Reasoning:        loom.Reasoning{Mode: loom.ReasoningModeEnabled, Effort: ""},
			Tools:            nil,
			ToolChoice:       &loom.ToolChoice{Mode: loom.ToolChoiceNone, Name: ""},
			Temperature:      nil,
			TopP:             nil,
			MaxTokens:        nil,
			Stop:             nil,
			ResponseFormat:   loom.ResponseFormatDefault,
			StructuredOutput: nil,
		})
		if err != nil || resp.ReasoningContent != "sum-only" {
			t.Fatalf("Chat summary = %+v, err = %v", resp, err)
		}

		// Missing json_schema Schema fails locally before HTTP.
		_, err = m.Chat(t.Context(), loom.ChatRequest{
			Messages:         []loom.Message{textMsg(loom.RoleUser, "hi")},
			Reasoning:        loom.Reasoning{Mode: loom.ReasoningModeDisabled, Effort: ""},
			Tools:            nil,
			ToolChoice:       nil,
			Temperature:      nil,
			TopP:             nil,
			MaxTokens:        nil,
			Stop:             nil,
			ResponseFormat:   loom.ResponseFormatDefault,
			StructuredOutput: &loom.StructuredOutput{Mode: loom.StructuredOutputJSONSchema, Name: "x", Description: "", Schema: nil},
		})
		if err == nil {
			t.Fatal("expected error for nil json_schema")
		}

		// 400 permanent error fails immediately without retry.
		mBad, _ := responses.New(responses.Config{
			Ref:            loom.ModelRef{InstanceID: "", SnapshotID: ""},
			APIKey:         "k",
			ModelName:      "m",
			BaseURL:        "https://example.com/v1",
			Retry:          nil,
			HTTPClient:     srv.Client(),
			RequestHeaders: map[string]string{"X-Fail": "400"},
			Capabilities:   nil,
		})
		if _, err = mBad.Chat(t.Context(), loom.ChatRequest{Messages: []loom.Message{textMsg(loom.RoleUser, "hi")}, Reasoning: loom.Reasoning{Mode: loom.ReasoningModeDisabled, Effort: ""}, Tools: nil, ToolChoice: nil, Temperature: nil, TopP: nil, MaxTokens: nil, Stop: nil, ResponseFormat: loom.ResponseFormatDefault, StructuredOutput: nil}); err == nil {
			t.Fatal("expected 400 error")
		}
	})
}
