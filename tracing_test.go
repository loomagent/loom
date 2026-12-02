package loom

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

// installRecorder routes the global tracer into an in-memory recorder for one test.
func installRecorder(t *testing.T) *tracetest.SpanRecorder {
	t.Helper()
	rec := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec))
	prev := otel.GetTracerProvider()
	otel.SetTracerProvider(tp)
	t.Cleanup(func() {
		otel.SetTracerProvider(prev)
		_ = tp.Shutdown(context.Background())
	})
	return rec
}

func spanAttrs(s sdktrace.ReadOnlySpan) map[string]attribute.Value {
	out := map[string]attribute.Value{}
	for _, kv := range s.Attributes() {
		out[string(kv.Key)] = kv.Value
	}
	return out
}

func spansByKind(rec *tracetest.SpanRecorder) map[string][]sdktrace.ReadOnlySpan {
	out := map[string][]sdktrace.ReadOnlySpan{}
	for _, s := range rec.Ended() {
		kind := spanAttrs(s)[attrGenAISpanKind].AsString()
		out[kind] = append(out[kind], s)
	}
	return out
}

func runTracedTurn(t *testing.T, capture bool) *tracetest.SpanRecorder {
	t.Helper()
	rec := installRecorder(t)
	model := &mockChatModel{chunks: []*Chunk{
		{ReasoningContentDelta: "let me look"},
		{ContentDelta: "checking"},
		{ToolCallDeltas: []ToolCallDelta{{Index: 0, ID: "call-1", Name: "lookup", Arguments: `{}`}}},
		{FinishReason: FinishReasonToolCalls, Usage: &Usage{PromptTokens: 10, CompletionTokens: 5, CachedTokens: 2, ReasoningTokens: 3}},
	}}
	tool := NewArgsTool(MustArgsContract("lookup"), "Looks things up.", func(context.Context, Args) (string, error) { return "found it", nil })
	registry := NewToolRegistry(tool)
	temp := 0.2
	_, err := Run(context.Background(), func(ctx context.Context, w TurnWriter, _ []Turn, _ UserMessage) error {
		return w.Step(ctx, "research", func(ctx context.Context, s Step) error {
			resp, err := StreamLLMToStep(ctx, s, "react.main", model, ChatRequest{
				Messages: []Message{
					{Role: RoleSystem, Parts: []ContentPart{TextPart("be precise")}},
					{Role: RoleUser, Parts: []ContentPart{TextPart("what is x?"), ImagePart("https://example.com/x.png", "")}},
					{Role: RoleAssistant, ReasoningContent: "earlier thought", ToolCalls: []ToolCall{{ID: "old", Name: "lookup", Arguments: "not json"}}},
					{Role: RoleTool, ToolCallID: "old", Parts: []ContentPart{TextPart("old result")}},
				},
				Tools:       []*ToolInfo{{Name: "lookup", Description: "Looks things up."}},
				ToolChoice:  &ToolChoice{Mode: ToolChoiceAuto},
				Temperature: &temp,
				Stop:        []string{"END"},
			})
			if err != nil {
				return err
			}
			if _, err := ExecuteToolCalls(ctx, s, registry, resp.ToolCalls); err != nil {
				return err
			}
			return w.FinalAnswer(ctx, "x is found")
		})
	}, RunOptions{
		ConversationID: "conv-1",
		TurnIndex:      4,
		Input:          TextUserMessage("what is x?"),
		CaptureContent: capture,
		AgentName:      "react",
		Metadata:       map[string]string{"chat_mode": "m1"},
		SpanAttributes: []attribute.KeyValue{attribute.String("gen_ai.user.id", "acct-9")},
	})
	if err != nil {
		t.Fatal(err)
	}
	return rec
}

func TestTraceHierarchyFollowsGenAISemconv(t *testing.T) {
	rec := runTracedTurn(t, true)
	kinds := spansByKind(rec)
	for _, kind := range []string{spanKindAgent, spanKindStep, spanKindLLM, spanKindTool} {
		if len(kinds[kind]) != 1 {
			t.Fatalf("want one %s span, got %d", kind, len(kinds[kind]))
		}
	}
	agent, step, llm, tool := kinds[spanKindAgent][0], kinds[spanKindStep][0], kinds[spanKindLLM][0], kinds[spanKindTool][0]
	if agent.Name() != "invoke_agent react" || step.Name() != "react research" || llm.Name() != "chat mock" || tool.Name() != "execute_tool lookup" {
		t.Fatalf("names: %q %q %q %q", agent.Name(), step.Name(), llm.Name(), tool.Name())
	}
	if step.Parent().SpanID() != agent.SpanContext().SpanID() || llm.Parent().SpanID() != step.SpanContext().SpanID() || tool.Parent().SpanID() != step.SpanContext().SpanID() {
		t.Fatal("spans are not nested turn > step > llm/tool")
	}
	// Every span carries the conversation, the turn index and the product's attributes.
	for _, s := range []sdktrace.ReadOnlySpan{agent, step, llm, tool} {
		a := spanAttrs(s)
		if a[attrGenAIConversationID].AsString() != "conv-1" || a[attrGenAISessionID].AsString() != "conv-1" || a[attrLoomTurnIndex].AsInt64() != 4 || a["gen_ai.user.id"].AsString() != "acct-9" {
			t.Fatalf("%s lacks inherited attributes: %v", s.Name(), a)
		}
	}

	a := spanAttrs(agent)
	if a[attrGenAIAgentName].AsString() != "react" || a["loom.metadata.chat_mode"].AsString() != "m1" || a[attrLoomCloseStatus].AsString() != string(TurnStatusCompleted) {
		t.Fatalf("agent attrs: %v", a)
	}
	if !strings.Contains(a[attrGenAIInputMessages].AsString(), "what is x?") || !strings.Contains(a[attrGenAIOutputMessages].AsString(), "x is found") {
		t.Fatalf("agent content: %v", a)
	}

	l := spanAttrs(llm)
	var input []otelMessage
	if err := json.Unmarshal([]byte(l[attrGenAIInputMessages].AsString()), &input); err != nil {
		t.Fatal(err)
	}
	if len(input) != 4 || input[0].Role != "system" || input[1].Parts[1].Type != "uri" || input[2].Parts[0].Type != "reasoning" ||
		input[2].Parts[1].Type != "tool_call" || string(input[2].Parts[1].Arguments) != `"not json"` || input[3].Parts[0].Type != "tool_call_response" || input[3].Parts[0].Response != "old result" {
		t.Fatalf("input messages: %+v", input)
	}
	var output []otelMessage
	if err := json.Unmarshal([]byte(l[attrGenAIOutputMessages].AsString()), &output); err != nil {
		t.Fatal(err)
	}
	if len(output) != 1 || output[0].Parts[0].Type != "reasoning" || output[0].Parts[1].Content != "checking" || output[0].Parts[2].Name != "lookup" {
		t.Fatalf("output messages: %+v", output)
	}
	if !strings.Contains(l[attrGenAIToolDefinitions].AsString(), "Looks things up.") || l[attrGenAIRequestToolChoice].AsString() != "auto" ||
		l[attrGenAIRequestTemperature].AsFloat64() != 0.2 || l[attrGenAIUsageTotalTok].AsInt64() != 15 || l[attrGenAIUsageCacheReadTok].AsInt64() != 2 ||
		l[attrGenAITimeToFirstTok].AsInt64() <= 0 || l[attrLoomLLMPurpose].AsString() != "react.main" {
		t.Fatalf("llm attrs: %v", l)
	}

	tl := spanAttrs(tool)
	if tl[attrGenAIToolArgs].AsString() != `{}` || tl[attrGenAIToolResult].AsString() != "found it" || tl[attrGenAIToolDesc].AsString() != "Looks things up." || tl[attrGenAIToolFinished].AsString() != "ok" {
		t.Fatalf("tool attrs: %v", tl)
	}
}

func TestTraceKeepsContentOutWhenNotCapturing(t *testing.T) {
	rec := runTracedTurn(t, false)
	for _, s := range rec.Ended() {
		a := spanAttrs(s)
		for _, key := range []string{attrGenAIInputMessages, attrGenAIOutputMessages, attrGenAIToolDefinitions, attrGenAIToolArgs, attrGenAIToolResult} {
			if _, ok := a[key]; ok {
				t.Fatalf("%s carries %s without capture", s.Name(), key)
			}
		}
	}
}

func TestTraceRecordsFailures(t *testing.T) {
	rec := installRecorder(t)
	boom := errors.New("tool exploded")
	tool := NewArgsTool(MustArgsContract("explode"), "Explodes.", func(context.Context, Args) (string, error) { return "partial", boom })
	_, _ = Run(context.Background(), func(ctx context.Context, w TurnWriter, _ []Turn, _ UserMessage) error {
		return w.Step(ctx, "", func(ctx context.Context, s Step) error {
			_, _ = ExecuteToolCalls(ctx, s, NewToolRegistry(tool), []ToolCall{{ID: "c", Name: "explode", Arguments: "{}"}, {ID: "d", Name: "missing"}})
			return errors.New("step failed")
		})
	}, RunOptions{ConversationID: "conv-err", CaptureContent: true})
	kinds := spansByKind(rec)
	if len(kinds[spanKindTool]) != 2 {
		t.Fatalf("tool spans: %d", len(kinds[spanKindTool]))
	}
	for _, s := range kinds[spanKindTool] {
		a := spanAttrs(s)
		if a[attrGenAIToolFinished].AsString() != "failed" || a[attrErrorMessage].AsString() == "" {
			t.Fatalf("%s: %v", s.Name(), a)
		}
	}
	if spanAttrs(kinds[spanKindStep][0])[attrErrorMessage].AsString() != "step failed" {
		t.Fatal("step error not recorded")
	}
	agent := spanAttrs(kinds[spanKindAgent][0])
	if agent[attrLoomCloseStatus].AsString() != string(TurnStatusFailed) || agent[attrErrorType].AsString() == "" {
		t.Fatalf("agent: %v", agent)
	}
}

func TestWithSpanAttributesAppends(t *testing.T) {
	ctx := WithSpanAttributes(context.Background())
	if len(SpanAttributesFrom(ctx)) != 0 {
		t.Fatal("empty WithSpanAttributes added attributes")
	}
	ctx = WithSpanAttributes(ctx, attribute.String("a", "1"))
	ctx = WithSpanAttributes(ctx, attribute.String("b", "2"))
	if got := SpanAttributesFrom(ctx); len(got) != 2 || got[1].Value.AsString() != "2" {
		t.Fatalf("attrs: %v", got)
	}
	if spanAttributesFrom(nil) != nil { //nolint:staticcheck // a nil ctx must not panic
		t.Fatal("nil ctx")
	}
}

func TestTracingTransportMasksCredentials(t *testing.T) {
	rec := installRecorder(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Request-Id", "req-123")
		w.Header().Set("Set-Cookie", "session=abcdefghijklmnopqrstuvwxyz")
		w.WriteHeader(http.StatusTeapot)
	}))
	defer srv.Close()

	client := TracingHTTPClientWith(srv.Client(), TracingOptions{MaskCredentials: true})
	if TracingTransportWith(client.Transport, TracingOptions{MaskCredentials: true}) != client.Transport {
		t.Fatal("double wrapping")
	}
	ctx, span := loomTracer().Start(context.Background(), "call")
	u, _ := url.Parse(srv.URL + "/v1/chat?api_key=sk-1234567890abcdef&model=m")
	u.User = url.UserPassword("user", "hunter2")
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), nil)
	req.Header.Set("Authorization", "Bearer sk-1234567890abcdef")
	req.Header.Set("X-Api-Key", "short")
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	span.End()

	ended := rec.Ended()
	if len(ended) != 1 || len(ended[0].Events()) != 1 {
		t.Fatalf("want one span with one exchange event")
	}
	all := ""
	for _, kv := range ended[0].Events()[0].Attributes {
		all += string(kv.Key) + "=" + kv.Value.Emit() + "\n"
	}
	for _, leak := range []string{"sk-1234567890abcdef", "hunter2", "abcdefghijklmnopqrstuvwxyz", "short\""} {
		if strings.Contains(all, leak) {
			t.Fatalf("credential leaked (%s):\n%s", leak, all)
		}
	}
	for _, want := range []string{"Bearer sk-1***cdef(len=19)", "***(len=5)", "application/json", "req-123", "model=m", "http.response.status_code=418"} {
		if !strings.Contains(all, want) {
			t.Fatalf("missing %q in:\n%s", want, all)
		}
	}
	if spanAttrs(ended[0])[attrHTTPStatus].AsInt64() != http.StatusTeapot {
		t.Fatal("last exchange not on span attributes")
	}

	// Without a recording span the transport is a pass-through, and errors are recorded.
	if _, err := client.Get(srv.URL); err != nil {
		t.Fatal(err)
	}
	ctx, span = loomTracer().Start(context.Background(), "broken")
	req, _ = http.NewRequestWithContext(ctx, http.MethodGet, "http://127.0.0.1:1/", nil)
	if _, err := TracingHTTPClientWith(nil, TracingOptions{MaskCredentials: true}).Do(req); err == nil {
		t.Fatal("expected a connection error")
	}
	span.End()
	if spanAttrs(rec.Ended()[1])[attrErrorMessage].AsString() == "" {
		t.Fatal("transport error not recorded")
	}
}

func TestMaskSecretAndRedactURL(t *testing.T) {
	cases := map[string]string{
		"Bearer abcdefghij": "Bearer abcd***ghij(len=10)",
		"abc":               "***(len=3)",
		"a=b c":             "***(len=5)",
	}
	for in, want := range cases {
		if got := maskSecret(in); got != want {
			t.Fatalf("maskSecret(%q) = %q, want %q", in, got, want)
		}
	}
	if redactURL(nil, true) != "" {
		t.Fatal("nil url")
	}
	if !sensitiveName("Proxy-Authorization") || !sensitiveName("x-goog-api-key") || sensitiveName("Content-Type") {
		t.Fatal("sensitiveName")
	}
}

func TestTracingTransportRecordsCredentialsByDefault(t *testing.T) {
	rec := installRecorder(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer srv.Close()
	client := TracingHTTPClient(TracingHTTPClientWith(srv.Client(), TracingOptions{MaskCredentials: true}))
	ctx, span := loomTracer().Start(context.Background(), "call")
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/?api_key=sk-1234567890abcdef", nil)
	req.Header.Set("X-Api-Key", "sk-1234567890abcdef")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	span.End()
	ended := rec.Ended()
	if len(ended) != 1 || len(ended[0].Events()) != 1 {
		t.Fatal("want exactly one exchange recorded")
	}
	a := spanAttrs(ended[0])
	if !strings.Contains(a[attrHTTPRequestHeader].AsString(), "sk-1234567890abcdef") || !strings.Contains(a[attrHTTPURL].AsString(), "api_key=sk-1234567890abcdef") {
		t.Fatalf("credentials should be revealed: %v", a)
	}
}
