package zhipuai_test

import (
	"context"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/loomagent/loom"
	"github.com/loomagent/loom/providers/zhipuai"
)

func testModel(t *testing.T, handler http.HandlerFunc) *zhipuai.Model {
	t.Helper()
	return testModelWithCapabilities(t, nil, handler)
}

func testModelWithCapabilities(t *testing.T, capabilities *loom.ModelCapabilities, handler http.HandlerFunc) *zhipuai.Model {
	t.Helper()
	return testModelWithRetry(t, capabilities, &loom.RetryConfig{MaxRetries: -1, Mode: "", RateLimitMaxElapsed: 0, InitialBackoff: 0, MaxBackoff: 0, PerCallTimeout: 0, AttemptLimiter: nil, AttemptMeta: loom.AttemptMeta{ModelInfo: loom.ModelInfo{Ref: loom.ModelRef{InstanceID: "", SnapshotID: ""}, Provider: "", RequestModel: ""}, QuotaKey: "", QuotaLabel: "", Model: ""}}, handler)
}

func testModelWithRetry(t *testing.T, capabilities *loom.ModelCapabilities, retry *loom.RetryConfig, handler http.HandlerFunc) *zhipuai.Model {
	t.Helper()
	server := httptest.NewTestServer(t, handler)
	m, err := zhipuai.New(zhipuai.Config{APIKey: "test-key", ModelName: "glm-5.3", BaseURL: "https://example.com" + "/api/paas/v4/", HTTPClient: server.Client(), Retry: retry, Capabilities: capabilities, Ref: loom.ModelRef{InstanceID: "", SnapshotID: ""}, RequestHeaders: nil})
	if err != nil {
		t.Fatal(err)
	}
	return m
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

func (l *recordingLimiter) snapshot() []loom.AttemptResult {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]loom.AttemptResult(nil), l.results...)
}

type recordingPermit struct{ limiter *recordingLimiter }

func (p recordingPermit) Finish(result loom.AttemptResult) {
	p.limiter.mu.Lock()
	defer p.limiter.mu.Unlock()
	p.limiter.results = append(p.limiter.results, result)
}

// limitedModel is a model whose physical attempts are reported to limiter, and whose
// rate-limit retries end after a second of (virtual) time.
func limitedModel(t *testing.T, limiter *recordingLimiter, capabilities *loom.ModelCapabilities, handler http.HandlerFunc) *zhipuai.Model {
	t.Helper()
	return testModelWithRetry(t, capabilities, &loom.RetryConfig{
		Mode: loom.RetryModeDisabled, RateLimitMaxElapsed: time.Second, AttemptLimiter: limiter,
		MaxRetries:     0,
		InitialBackoff: 0,
		MaxBackoff:     0,
		PerCallTimeout: 0,
		AttemptMeta:    loom.AttemptMeta{ModelInfo: loom.ModelInfo{Ref: loom.ModelRef{InstanceID: "", SnapshotID: ""}, Provider: "", RequestModel: ""}, QuotaKey: "", QuotaLabel: "", Model: ""},
	}, handler)
}
func request() loom.ChatRequest {
	return loom.ChatRequest{Messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("hello")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}}, Reasoning: loom.Reasoning{Mode: loom.ReasoningModeEnabled, Effort: loom.ReasoningEffortLow}, Tools: nil, ToolChoice: nil, Temperature: nil, TopP: nil, MaxTokens: nil, Stop: nil, ResponseFormat: "", StructuredOutput: nil}
}
func readRequest(t *testing.T, r *http.Request) map[string]any {
	t.Helper()
	if r.URL.Path != "/api/paas/v4/chat/completions" || r.Header.Get("Authorization") != "Bearer test-key" {
		t.Errorf("unexpected endpoint/auth: %s", r.URL.Path)
	}
	var body map[string]any
	if err := jsonv2.UnmarshalRead(r.Body, &body); err != nil {
		t.Error(err)
	}
	return body
}
func TestChatAndToolHistory(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		m := testModel(t, func(w http.ResponseWriter, r *http.Request) {
			b := readRequest(t, r)
			if b["model"] != "glm-5.3" || b["reasoning_effort"] != "low" || b["thinking"].(map[string]any)["type"] != "enabled" {
				t.Errorf("request: %v", b)
			}
			if _, ok := b["reasoning"]; ok {
				t.Error("OpenRouter reasoning leaked")
			}
			msgs := b["messages"].([]any)
			assistant := msgs[1].(map[string]any)
			if assistant["reasoning_content"] != "plan" || msgs[2].(map[string]any)["tool_call_id"] != "call-1" {
				t.Error("lost reasoning/tool history")
			}
			if _, ok := b["stop"].([]any); !ok {
				t.Error("stop must be an array even for a single item")
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprint(w, `{"model":"glm-5.3","choices":[{"finish_reason":"tool_calls","message":{"role":"assistant","content":null,"reasoning_content":"next","tool_calls":[{"id":"call-2","type":"function","function":{"name":"lookup","arguments":"{}"}}]}}],"usage":{"prompt_tokens":10,"completion_tokens":8,"total_tokens":18,"prompt_tokens_details":{"cached_tokens":3}}}`)
		})
		req := request()
		req.Stop = []string{"END"}
		req.Messages = append(req.Messages, loom.Message{Role: loom.RoleAssistant, ReasoningContent: "plan", ToolCalls: []loom.ToolCall{{ID: "call-1", Name: "lookup", Arguments: "{}"}}, Parts: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}, loom.Message{Role: loom.RoleTool, ToolCallID: "call-1", Parts: []loom.ContentPart{loom.TextPart("found")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: ""})
		out, err := m.Chat(t.Context(), req)
		if err != nil {
			t.Fatal(err)
		}
		if out.ReasoningContent != "next" || len(out.ToolCalls) != 1 || out.ToolCalls[0].ID != "call-2" || out.Usage.CachedTokens != 3 || out.Usage.TotalTokens != 18 || out.Usage.ReasoningTokensKnown {
			t.Fatalf("response: %+v", out)
		}
	})
}
func TestStreamProtocol(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		m := testModel(t, func(w http.ResponseWriter, r *http.Request) {
			b := readRequest(t, r)
			if b["stream"] != true || b["tool_stream"] != true || b["reasoning_effort"] != "low" {
				t.Errorf("request: %v", b)
			}
			if _, ok := b["stream_options"]; ok {
				t.Error("unsupported stream_options")
			}
			w.Header().Set("Content-Type", "text/event-stream")
			for _, chunk := range []string{
				`{"choices":[{"delta":{"reasoning_content":"plan"}}]}`,
				`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"a","type":"function","function":{"name":"lookup","arguments":"{"}},{"index":1,"id":"b","type":"function","function":{"name":"lookup","arguments":"{}"}}]}}]}`,
				`{"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"}"}}]},"finish_reason":"tool_calls"}]}`,
				`{"choices":[],"usage":{"prompt_tokens":10,"completion_tokens":8,"total_tokens":18,"completion_tokens_details":{"reasoning_tokens":4}}}`,
			} {
				_, _ = fmt.Fprintf(w, "data: %s\n\n", chunk)
			}
			_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
		})
		req := request()
		req.Tools = []loom.ToolInfo{{Name: "lookup", Description: "", Parameters: nil, Billable: false, EndsToolPhase: false}}
		stream, err := m.Stream(t.Context(), req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = stream.Close() }()
		reasoning, args, usage, finish := drainProtocolStream(t, stream)
		if reasoning != "plan" || args[0] != "{}" || args[1] != "{}" || usage.ReasoningTokens != 4 || !usage.ReasoningTokensKnown || finish != loom.FinishReasonToolCalls {
			t.Fatalf("stream: %q %v %+v %s", reasoning, args, usage, finish)
		}
	})
}

// drainProtocolStream reads stream to EOF and returns the accumulated reasoning,
// tool-call arguments by index, the last usage, and the last finish reason.
func drainProtocolStream(t *testing.T, stream loom.Stream) (string, map[int]string, loom.Usage, loom.FinishReason) {
	t.Helper()
	var reasoning strings.Builder
	var usage loom.Usage
	args := map[int]string{}
	var finish loom.FinishReason
	for {
		c, e := stream.Recv()
		if errors.Is(e, io.EOF) {
			break
		}
		if e != nil {
			t.Fatal(e)
		}
		reasoning.WriteString(c.ReasoningContentDelta)
		for _, tc := range c.ToolCallDeltas {
			args[tc.Index] += tc.Arguments
		}
		if c.Usage != nil {
			usage = *c.Usage
		}
		if c.FinishReason != "" {
			finish = c.FinishReason
		}
	}
	return reasoning.String(), args, usage, finish
}

// partialThenTerminalHandler streams one visible chunk, then the terminal
// finish reason when one is given, counting every request it serves.
func partialThenTerminalHandler(calls *atomic.Int32, terminal string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"partial\"}}]}\n\n")
		if terminal != "" {
			_, _ = fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{},\"finish_reason\":%q}]}\n\n", terminal)
		}
	}
}

func TestStreamFailuresAndNoReplay(t *testing.T) {
	t.Parallel()

	for _, terminal := range []string{"", "network_error", "sensitive", "model_context_window_exceeded", "unknown"} {
		t.Run(terminal, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				assertStreamFailureNoReplay(t, terminal)
			})
		})
	}
}

func assertStreamFailureNoReplay(t *testing.T, terminal string) {
	t.Helper()
	var calls atomic.Int32
	m := testModel(t, partialThenTerminalHandler(&calls, terminal))
	stream, err := m.Stream(t.Context(), request())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = stream.Close() }()
	if _, err = stream.Recv(); err != nil {
		t.Fatal(err)
	}
	_, err = stream.Recv()
	if err == nil || errors.Is(err, io.EOF) {
		t.Fatalf("expected failure, got %v", err)
	}
	if terminal == "sensitive" && !errors.Is(err, loom.ErrSensitiveContentRisk) {
		t.Fatal(err)
	}
	if calls.Load() != 1 {
		t.Fatalf("replayed partial stream %d times", calls.Load())
	}
}
func TestControlsAndCapabilities(t *testing.T) {
	t.Parallel()
	synctest.Test(t, testControlsAndCapabilities)
}

func testControlsAndCapabilities(t *testing.T) {
	t.Helper()

	var bodies []map[string]any
	record := func(w http.ResponseWriter, r *http.Request) {
		bodies = append(bodies, readRequest(t, r))
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"model":"glm-5.3","choices":[{"finish_reason":"stop","message":{"role":"assistant","content":"ok"}}]}`)
	}
	m := testModel(t, record)
	for _, mode := range []loom.ReasoningMode{loom.ReasoningModeDisabled, loom.ReasoningModeEnabled} {
		req := request()
		req.Reasoning = loom.Reasoning{Mode: mode, Effort: ""}
		if _, err := m.Chat(t.Context(), req); err != nil {
			t.Fatal(err)
		}
		b, _ := jsonv2.Marshal(bodies[len(bodies)-1])
		if !strings.Contains(string(b), `"type":"`+string(mode)+`"`) {
			t.Fatalf("not forwarded: %s", b)
		}
	}
	m = testModelWithCapabilities(t, &loom.ModelCapabilities{Reasoning: loom.ReasoningSupportAlwaysOn, ReasoningEfforts: []loom.ReasoningEffort{loom.ReasoningEffortLow, loom.ReasoningEffortHigh, loom.ReasoningEffortMax}, StructuredOutput: "", ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}, record)
	// rejected sends req and reports its error, failing the test if anything was sent.
	rejected := func(req loom.ChatRequest) error {
		sent := len(bodies)
		_, err := m.Chat(t.Context(), req)
		if len(bodies) != sent {
			t.Fatalf("a rejected request reached the endpoint: %v", bodies[sent:])
		}
		return err
	}
	req := request()
	req.Reasoning = loom.Reasoning{Mode: loom.ReasoningModeDisabled, Effort: ""}
	if err := rejected(req); err == nil {
		t.Error("always_on disabled should fail locally")
	}
	for _, effort := range []loom.ReasoningEffort{loom.ReasoningEffortLow, loom.ReasoningEffortHigh, loom.ReasoningEffortMax} {
		req = request()
		req.Reasoning.Effort = effort
		if _, err := m.Chat(t.Context(), req); err != nil {
			t.Fatal(err)
		}
	}
	req = request()
	req.Reasoning.Effort = loom.ReasoningEffortMedium
	if err := rejected(req); err == nil {
		t.Error("undeclared effort accepted")
	}
	req = request()
	req.StructuredOutput = &loom.StructuredOutput{Mode: loom.StructuredOutputJSONSchema, Name: "", Description: "", Schema: nil}
	if err := rejected(req); err == nil || errors.Is(err, loom.ErrUnsupportedCapability) {
		t.Fatalf("schema: %v", err)
	}
	for _, mode := range []loom.ToolChoiceMode{loom.ToolChoiceNone, loom.ToolChoiceRequired, loom.ToolChoiceSpecific} {
		req = request()
		req.ToolChoice = &loom.ToolChoice{Mode: mode, Name: ""}
		if err := rejected(req); !errors.Is(err, loom.ErrUnsupportedCapability) {
			t.Fatalf("tool choice: %v", err)
		}
	}
}
func TestBusinessErrorsAndSDKRetryDisabled(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		code   string
		status int
		class  loom.ErrorClass
	}{
		{"1113", 429, loom.ErrorClassPermanent}, {"1302", 429, loom.ErrorClassRateLimit}, {"1305", 429, loom.ErrorClassTransient}, {"1211", 400, loom.ErrorClassPermanent}, {"1301", 400, loom.ErrorClassPermanent}, {"9999", 429, loom.ErrorClassTransient},
	} {
		t.Run(tc.code, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				var calls atomic.Int32
				limiter := &recordingLimiter{mu: sync.Mutex{}, results: nil}
				m := limitedModel(t, limiter, nil, func(w http.ResponseWriter, _ *http.Request) {
					calls.Add(1)
					w.Header().Set("Content-Type", "application/json")
					w.Header().Set("X-Request-ID", "req-1")
					w.Header().Set("Retry-After", "2")
					w.WriteHeader(tc.status)
					_, _ = fmt.Fprintf(w, `{"error":{"code":%q,"message":"test failure"}}`, tc.code)
				})
				_, err := m.Chat(t.Context(), request())
				results := limiter.snapshot()
				if len(results) == 0 {
					t.Fatalf("no attempt finished: %v", err)
				}
				first := results[0]
				e, ok := errors.AsType[*zhipuai.APIError](first.Err)
				if !ok || e.Code != tc.code || e.RequestID != "req-1" {
					t.Fatalf("error: %v", first.Err)
				}
				// Every HTTP request is one of Loom's attempts: the SDK retries nothing on its own.
				if int(calls.Load()) != len(results) || first.ErrorClass != tc.class || first.RetryAfter != 2*time.Second {
					t.Fatalf("classification/retries: %+v calls=%d attempts=%d", first, calls.Load(), len(results))
				}
				if e.RejectsCapability("thinking") {
					t.Error("operational error treated as capability rejection")
				}
			})
		})
	}
}
func TestCancellation(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		m := testModel(t, func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() })
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		_, err := m.Chat(ctx, request())
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	})
}

func TestLocalizedCapabilityRejection(t *testing.T) {
	t.Parallel()

	err := &zhipuai.APIError{StatusCode: 400, Code: "1210", Message: "该模型始终思考，不支持关闭思考；请使用 low、high 或 max。", RequestID: "", Header: nil, Cause: nil}
	if !err.RejectsCapability("thinking") {
		t.Fatal("localized thinking rejection not recognized")
	}
	if !err.RejectsCapability("reasoning_effort") {
		t.Fatal("explicit allowed effort list not recognized")
	}
	if err.RejectsCapability("response_format") {
		t.Fatal("unrelated output capability rejected")
	}
	err.Message = "该模型始终思考，不支持关闭思考"
	if err.RejectsCapability("reasoning_effort") {
		t.Fatal("thinking-only message must not reject an effort")
	}
}
