package loom_test

import (
	"context"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/iotest"
	"testing/synctest"
	"time"
	"unicode/utf8"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"

	"github.com/loomagent/loom"
)

// The span kinds and attribute keys Loom's spans carry: the contract a trace backend reads.
const (
	spanKindAgent = "AGENT"
	spanKindStep  = "STEP"
	spanKindLLM   = "LLM"
	spanKindTool  = "TOOL"

	attrGenAISpanKind           = "gen_ai.span.kind"
	attrGenAIConversationID     = "gen_ai.conversation.id"
	attrGenAISessionID          = "gen_ai.session.id"
	attrGenAIAgentName          = "gen_ai.agent.name"
	attrGenAIRequestTemperature = "gen_ai.request.temperature"
	attrGenAIRequestToolChoice  = "gen_ai.request.tool_choice"
	attrGenAITimeToFirstTok     = "gen_ai.response.time_to_first_token"
	attrGenAIUsageTotalTok      = "gen_ai.usage.total_tokens"
	attrGenAIUsageCacheReadTok  = "gen_ai.usage.cache_read.input_tokens"
	attrGenAIInputMessages      = "gen_ai.input.messages"
	attrGenAIOutputMessages     = "gen_ai.output.messages"
	attrGenAIToolDefinitions    = "gen_ai.tool.definitions"
	attrGenAIToolDesc           = "gen_ai.tool.description"
	attrGenAIToolArgs           = "gen_ai.tool.call.arguments"
	attrGenAIToolResult         = "gen_ai.tool.call.result"
	attrGenAIToolFinished       = "gen_ai.tool.call.status"
	attrErrorType               = "error.type"
	attrErrorMessage            = "error.message"
	attrLoomTurnIndex           = "loom.turn.index"
	attrLoomLLMPurpose          = "loom.llm.purpose"
	attrLoomCloseStatus         = "loom.close.status"
	attrLoomCancelled           = "loom.cancelled"
)

// otelMessage and otelPart decode the gen_ai.input.messages and gen_ai.output.messages
// JSON a span carries.
type otelMessage struct {
	Role  string     `json:"role"`
	Parts []otelPart `json:"parts"`
}

type otelPart struct {
	Type      string         `json:"type"`
	Content   string         `json:"content"`
	Name      string         `json:"name"`
	Arguments jsontext.Value `json:"arguments"`
	Response  string         `json:"response"`
}

// installRecorder routes the global tracer into an in-memory recorder for one test.
func installRecorder(t *testing.T) *tracetest.SpanRecorder {
	t.Helper()
	rec := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec))
	prev := otel.GetTracerProvider()
	otel.SetTracerProvider(tp)
	t.Cleanup(func() {
		otel.SetTracerProvider(prev)
		_ = tp.Shutdown(t.Context())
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
	model := &mockChatModel{chunks: []*loom.Chunk{
		{ReasoningContentDelta: "let me look", ContentDelta: "", ReasoningDetails: nil, ToolCallDeltas: nil, FinishReason: "", Usage: nil, Model: ""},
		{ContentDelta: "checking", ReasoningContentDelta: "", ReasoningDetails: nil, ToolCallDeltas: nil, FinishReason: "", Usage: nil, Model: ""},
		{ToolCallDeltas: []loom.ToolCallDelta{{Index: 0, ID: "call-1", Name: "lookup", Arguments: `{}`}}, ContentDelta: "", ReasoningContentDelta: "", ReasoningDetails: nil, FinishReason: "", Usage: nil, Model: ""},
		{FinishReason: loom.FinishReasonToolCalls, Usage: &loom.Usage{PromptTokens: 10, CompletionTokens: 5, CachedTokens: 2, ReasoningTokens: 3, ReasoningTokensKnown: false, TotalTokens: 0}, ContentDelta: "", ReasoningContentDelta: "", ReasoningDetails: nil, ToolCallDeltas: nil, Model: ""},
	}}
	tool := loom.NewArgsTool(loom.MustArgsContract("lookup"), "Looks things up.", time.Minute, func(context.Context, loom.Args) (string, error) { return "found it", nil })
	registry := loom.NewToolRegistry(tool)
	temp := 0.2
	_, err := loom.Run(t.Context(), func(ctx context.Context, w loom.TurnWriter, _ []loom.Turn, _ loom.UserMessage) error {
		return w.Step(ctx, "research", func(ctx context.Context, s loom.Step) error {
			resp, err := loom.StreamLLMToStep(ctx, s, "react.main", model, loom.ChatRequest{
				Messages: []loom.Message{
					{Role: loom.RoleSystem, Parts: []loom.ContentPart{loom.TextPart("be precise")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""},
					{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("what is x?"), loom.ImagePart("https://example.com/x.png", "")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""},
					{Role: loom.RoleAssistant, ReasoningContent: "earlier thought", ToolCalls: []loom.ToolCall{{ID: "old", Name: "lookup", Arguments: "not json"}}, Parts: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""},
					{Role: loom.RoleTool, ToolCallID: "old", Parts: []loom.ContentPart{loom.TextPart("old result")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: ""},
				},
				Tools:            []loom.ToolInfo{{Name: "lookup", Description: "Looks things up.", Parameters: nil, Billable: false, EndsToolPhase: false}},
				ToolChoice:       &loom.ToolChoice{Mode: loom.ToolChoiceAuto, Name: ""},
				Temperature:      &temp,
				Stop:             []string{"END"},
				TopP:             nil,
				MaxTokens:        nil,
				Reasoning:        loom.Reasoning{Mode: "", Effort: ""},
				ResponseFormat:   "",
				StructuredOutput: nil,
			})
			if err != nil {
				return err
			}
			if _, executeToolCallsErr := loom.ExecuteToolCalls(ctx, s, registry, resp.ToolCalls); executeToolCallsErr != nil {
				return executeToolCallsErr
			}
			return w.FinalAnswer(ctx, "x is found")
		})
	}, loom.RunOptions{
		ConversationID: "conv-1",
		TurnIndex:      4,
		Input:          loom.TextUserMessage("what is x?"),
		CaptureContent: capture,
		AgentName:      "react",
		Metadata:       map[string]string{"chat_mode": "m1"},
		SpanAttributes: []attribute.KeyValue{attribute.String("gen_ai.user.id", "acct-9")},
		Sinks:          nil,
		History:        nil,
		OnSinkErr:      nil,
		StrictSink:     false,
	})
	if err != nil {
		t.Fatal(err)
	}
	return rec
}

//nolint:paralleltest // installs the process-wide OpenTelemetry TracerProvider the spans are read from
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

	assertAgentSpanAttrs(t, agent)
	assertLLMSpanAttrs(t, llm)
	assertToolSpanAttrs(t, tool)
}

// assertAgentSpanAttrs checks the agent span's name, metadata, close status and captured content.
func assertAgentSpanAttrs(t *testing.T, agent sdktrace.ReadOnlySpan) {
	t.Helper()
	a := spanAttrs(agent)
	if a[attrGenAIAgentName].AsString() != "react" || a["loom.metadata.chat_mode"].AsString() != "m1" || a[attrLoomCloseStatus].AsString() != string(loom.TurnStatusCompleted) {
		t.Fatalf("agent attrs: %v", a)
	}
	if !strings.Contains(a[attrGenAIInputMessages].AsString(), "what is x?") || !strings.Contains(a[attrGenAIOutputMessages].AsString(), "x is found") {
		t.Fatalf("agent content: %v", a)
	}
}

// assertLLMSpanAttrs checks the llm span's input and output messages and its request and usage attributes.
func assertLLMSpanAttrs(t *testing.T, llm sdktrace.ReadOnlySpan) {
	t.Helper()
	l := spanAttrs(llm)
	var input []otelMessage
	if err := jsonv2.Unmarshal([]byte(l[attrGenAIInputMessages].AsString()), &input); err != nil {
		t.Fatal(err)
	}
	if len(input) != 4 || input[0].Role != "system" || input[1].Parts[1].Type != "uri" || input[2].Parts[0].Type != "reasoning" ||
		input[2].Parts[1].Type != "tool_call" || string(input[2].Parts[1].Arguments) != `"not json"` || input[3].Parts[0].Type != "tool_call_response" || input[3].Parts[0].Response != "old result" {
		t.Fatalf("input messages: %+v", input)
	}
	var output []otelMessage
	if err := jsonv2.Unmarshal([]byte(l[attrGenAIOutputMessages].AsString()), &output); err != nil {
		t.Fatal(err)
	}
	if len(output) != 1 || output[0].Parts[0].Type != "reasoning" || output[0].Parts[1].Content != "checking" || output[0].Parts[2].Name != "lookup" || string(output[0].Parts[2].Arguments) != `{}` {
		t.Fatalf("output messages: %+v", output)
	}
	if !strings.Contains(l[attrGenAIToolDefinitions].AsString(), "Looks things up.") || l[attrGenAIRequestToolChoice].AsString() != "auto" ||
		l[attrGenAIRequestTemperature].AsFloat64() != 0.2 || l[attrGenAIUsageTotalTok].AsInt64() != 15 || l[attrGenAIUsageCacheReadTok].AsInt64() != 2 ||
		l[attrGenAITimeToFirstTok].AsInt64() <= 0 || l[attrLoomLLMPurpose].AsString() != "react.main" {
		t.Fatalf("llm attrs: %v", l)
	}
}

// assertToolSpanAttrs checks the tool span's arguments, result, description and outcome.
func assertToolSpanAttrs(t *testing.T, tool sdktrace.ReadOnlySpan) {
	t.Helper()
	tl := spanAttrs(tool)
	if tl[attrGenAIToolArgs].AsString() != `{}` || tl[attrGenAIToolResult].AsString() != "found it" || tl[attrGenAIToolDesc].AsString() != "Looks things up." || tl[attrGenAIToolFinished].AsString() != "ok" {
		t.Fatalf("tool attrs: %v", tl)
	}
}

//nolint:paralleltest // installs the process-wide OpenTelemetry TracerProvider the spans are read from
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

//nolint:paralleltest // installs the process-wide OpenTelemetry TracerProvider the spans are read from
func TestTraceRecordsFailures(t *testing.T) {
	rec := installRecorder(t)
	boom := errors.New("tool exploded")
	tool := loom.NewArgsTool(loom.MustArgsContract("explode"), "Explodes.", time.Minute, func(context.Context, loom.Args) (string, error) { return "partial", boom })
	_, _ = loom.Run(t.Context(), func(ctx context.Context, w loom.TurnWriter, _ []loom.Turn, _ loom.UserMessage) error {
		return w.Step(ctx, "", func(ctx context.Context, s loom.Step) error {
			_, _ = loom.ExecuteToolCalls(ctx, s, loom.NewToolRegistry(tool), []loom.ToolCall{{ID: "c", Name: "explode", Arguments: "{}"}, {ID: "d", Name: "missing", Arguments: ""}})
			return errors.New("step failed")
		})
	}, loom.RunOptions{ConversationID: "conv-err", CaptureContent: true, Sinks: nil, History: nil, Input: loom.UserMessage{Parts: nil, Source: "", Purpose: ""}, TurnIndex: 0, Metadata: nil, OnSinkErr: nil, StrictSink: false, AgentName: "", SpanAttributes: nil})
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
	if agent[attrLoomCloseStatus].AsString() != string(loom.TurnStatusFailed) || agent[attrErrorType].AsString() == "" {
		t.Fatalf("agent: %v", agent)
	}
}

func TestWithSpanAttributesAppends(t *testing.T) {
	t.Parallel()

	ctx := loom.WithSpanAttributes(t.Context())
	if len(loom.SpanAttributesFrom(ctx)) != 0 {
		t.Fatal("empty WithSpanAttributes added attributes")
	}
	ctx = loom.WithSpanAttributes(ctx, attribute.String("a", "1"))
	ctx = loom.WithSpanAttributes(ctx, attribute.String("b", "2"))
	if got := loom.SpanAttributesFrom(ctx); len(got) != 2 || got[1].Value.AsString() != "2" {
		t.Fatalf("attrs: %v", got)
	}
	if loom.SpanAttributesFrom(nil) != nil { //nolint:staticcheck // a nil ctx must not panic
		t.Fatal("nil ctx")
	}
}

//nolint:paralleltest // installs the process-wide OpenTelemetry TracerProvider the spans are read from
func TestTracingTransportOpensClientSpansAndMasksAPIKeysOnly(t *testing.T) {
	rec := installRecorder(t)
	var gotTraceparent string
	srv := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotTraceparent = r.Header.Get("Traceparent")
		w.Header().Set("X-Request-ID", "req-123")
		w.Header().Set("Set-Cookie", "session=abcdefghijklmnopqrstuvwxyz")
		w.WriteHeader(http.StatusTeapot)
	}))
	client := loom.TracingHTTPClient(srv.Client())
	if loom.TracingTransport(client.Transport) != client.Transport {
		t.Fatal("double wrapping")
	}
	ctx, parent := otel.Tracer("loom-test").Start(t.Context(), "call")
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL+"/v1/chat?model=m", nil)
	req.Header.Set("Authorization", "Bearer sk-1234567890abcdef")
	req.Header.Set("X-Api-Key", "short")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Session-Token", "tok-abcdefghijkl")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	parent.End()

	if gotTraceparent != "" {
		t.Fatalf("trace context leaked upstream: %q", gotTraceparent)
	}
	ended := rec.Ended()
	if len(ended) != 2 {
		t.Fatalf("want the CLIENT span and its parent, got %d spans", len(ended))
	}
	httpSpan := ended[0]
	if httpSpan.SpanKind() != trace.SpanKindClient || httpSpan.Parent().SpanID() != parent.SpanContext().SpanID() || httpSpan.Name() != http.MethodPost {
		t.Fatalf("http span: kind=%v name=%q", httpSpan.SpanKind(), httpSpan.Name())
	}
	var all strings.Builder
	for _, kv := range httpSpan.Attributes() {
		all.WriteString(string(kv.Key) + "=" + kv.Value.String() + "\n")
	}
	for _, leak := range []string{"Bearer sk-1234567890abcdef", "short\""} {
		if strings.Contains(all.String(), leak) {
			t.Fatalf("api key leaked (%s):\n%s", leak, all.String())
		}
	}
	for _, want := range []string{"Bearer sk-1***cdef(len=19)", "***(len=5)", "application/json", "req-123", "model=m",
		"session=abcdefghijklmnopqrstuvwxyz", "tok-abcdefghijkl", "http.response.status_code=418", "http.request.method=POST"} {
		if !strings.Contains(all.String(), want) {
			t.Fatalf("missing %q in:\n%s", want, all.String())
		}
	}

	// Without a recording span the transport is a pass-through.
	if _, getErr := client.Get(srv.URL); getErr != nil {
		t.Fatal(getErr)
	}
	if len(rec.Ended()) != 2 {
		t.Fatal("a request outside any span opened one")
	}
	// Transport errors end the CLIENT span with an error status.
	ctx, parent = otel.Tracer("loom-test").Start(t.Context(), "broken")
	req, _ = http.NewRequestWithContext(ctx, http.MethodGet, "http://upstream.invalid/", nil)
	refusing := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, errors.New("connection refused")
	})}
	if _, doErr := loom.TracingHTTPClient(refusing).Do(req); doErr == nil {
		t.Fatal("expected a connection error")
	}
	parent.End()
	if got := rec.Ended()[2]; got.SpanKind() != trace.SpanKindClient || got.Status().Code != codes.Error {
		t.Fatalf("transport error not recorded: %v %v", got.SpanKind(), got.Status())
	}
}

// API keys are masked to their scheme, a few characters at each end and their length; a
// value too short or shaped unlike a scheme and token is masked whole. Only the headers
// providers put their keys in are masked.
func TestMaskSecretAndRedactURL(t *testing.T) {
	t.Parallel()

	cases := map[string]string{
		"Bearer abcdefghij": "Bearer abcd***ghij(len=10)",
		"abc":               "***(len=3)",
		"a=b c":             "***(len=5)",
	}
	for in, want := range cases {
		got := loom.HeadersJSON(http.Header{"Authorization": {in}, "X-Api-Key": {in}, "X-Session-Token": {in}})
		var decoded map[string][]string
		if err := jsonv2.Unmarshal([]byte(got), &decoded); err != nil {
			t.Fatal(err)
		}
		if decoded["Authorization"][0] != want || decoded["X-Api-Key"][0] != want || decoded["X-Session-Token"][0] != in {
			t.Fatalf("HeadersJSON with %q = %s, want the key headers masked to %q", in, got, want)
		}
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestTracingHTTPClientMovesTimeoutOntoTheRequest(t *testing.T) {
	t.Parallel()

	var seen *http.Request
	base := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		seen = r
		if r.URL.Path == "/fail" {
			return nil, errors.New("down")
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("ok")), Request: r}, nil
	})
	client := loom.TracingHTTPClient(&http.Client{Transport: base, Timeout: time.Minute})
	if client.Timeout != 0 {
		t.Fatal("Client.Timeout must move onto the request")
	}
	if loom.TracingHTTPClient(client).Transport != client.Transport || loom.TracingTransport(client.Transport) != client.Transport {
		t.Fatal("double wrapping")
	}
	resp, err := client.Get("http://upstream.test/ok")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := seen.Context().Deadline(); !ok {
		t.Fatal("request carries no deadline")
	}
	if _, readAllErr := io.ReadAll(resp.Body); readAllErr != nil || seen.Context().Err() != nil {
		t.Fatalf("draining the body must not cancel: %v %v", readAllErr, seen.Context().Err())
	}
	_ = resp.Body.Close()
	if seen.Context().Err() == nil {
		t.Fatal("closing the body must release the deadline")
	}
	if _, getErr := client.Get("http://upstream.test/fail"); getErr == nil || seen.Context().Err() == nil {
		t.Fatal("a failed request must release the deadline")
	}

	// A read error releases the deadline too.
	broken := loom.TracingHTTPClient(&http.Client{Timeout: time.Minute, Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		seen = r
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(iotest.ErrReader(errors.New("reset"))), Request: r}, nil
	})})
	resp, err = broken.Get("http://upstream.test/")
	if err != nil {
		t.Fatal(err)
	}
	if _, readAllErr := io.ReadAll(resp.Body); readAllErr == nil || seen.Context().Err() == nil {
		t.Fatal("a read error must release the deadline")
	}
}

func TestTracingHTTPClientTimeoutStillFires(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		client := loom.TracingHTTPClient(&http.Client{Timeout: time.Second, Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			<-r.Context().Done()
			return nil, r.Context().Err()
		})})
		_, err := client.Get("http://upstream.test/")
		var netErr interface{ Timeout() bool }
		if !errors.As(err, &netErr) || !netErr.Timeout() {
			t.Fatalf("want a timeout error, got %v", err)
		}
	})
}

type idleCounter struct {
	http.RoundTripper

	closed int
}

func (c *idleCounter) CloseIdleConnections() { c.closed++ }

func TestTracingHTTPClientForwardsCloseIdleConnections(t *testing.T) {
	t.Parallel()

	base := &idleCounter{RoundTripper: http.DefaultTransport, closed: 0}
	loom.TracingHTTPClient(&http.Client{Transport: base}).CloseIdleConnections()
	loom.TracingHTTPClient(&http.Client{Transport: base, Timeout: time.Second}).CloseIdleConnections()
	if base.closed != 2 {
		t.Fatalf("CloseIdleConnections reached the base %d times, want 2", base.closed)
	}
}

func TestHeadersJSONMasksOnlyAPIKeyHeaders(t *testing.T) {
	t.Parallel()

	got := loom.HeadersJSON(http.Header{"authorization": {"Bearer sk-1234567890abcdef"}, "Cookie": {"session=abc"}})
	if got != `{"Authorization":["Bearer sk-1***cdef(len=19)"],"Cookie":["session=abc"]}` {
		t.Fatalf("HeadersJSON = %s", got)
	}
}

//nolint:paralleltest // installs the process-wide OpenTelemetry TracerProvider the spans are read from
func TestTraceEncodesToolArgumentsAndEmptySchemasStrictly(t *testing.T) {
	rec := installRecorder(t)
	model := &mockChatModel{chunks: []*loom.Chunk{
		{ContentDelta: "done", ReasoningContentDelta: "", ReasoningDetails: nil, ToolCallDeltas: nil, FinishReason: loom.FinishReasonStop, Usage: nil, Model: ""},
	}}
	calls := []loom.ToolCall{
		{ID: "c-valid", Name: "fn", Arguments: `{"q":"a<b>&c"}`},
		{ID: "c-empty-obj", Name: "fn", Arguments: `{}`},
		{ID: "c-null", Name: "fn", Arguments: `null`},
		{ID: "c-blank", Name: "fn", Arguments: "   "},
		{ID: "c-dup", Name: "fn", Arguments: `{"a":1,"a":2}`},
		{ID: "c-invalid-utf8", Name: "fn", Arguments: "{\"a\":\"\xff\"}"},
		{ID: "c-truncated-utf8", Name: "fn", Arguments: "{\"q\":\"\xe4\xb8"},
		{ID: "c-html-js", Name: "fn", Arguments: "<script>&\u2028\u2029"},
	}
	_, err := loom.Run(t.Context(), func(ctx context.Context, w loom.TurnWriter, _ []loom.Turn, _ loom.UserMessage) error {
		return w.Step(ctx, "strict", func(ctx context.Context, s loom.Step) error {
			_, callErr := loom.StreamLLMToStep(ctx, s, "strict.test", model, loom.ChatRequest{
				Messages: []loom.Message{
					{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("run")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""},
					{Role: loom.RoleAssistant, ToolCalls: calls, Parts: nil, ReasoningContent: "", ReasoningDetails: nil, Name: "", ToolCallID: ""},
				},
				Tools: []loom.ToolInfo{
					{Name: "no_args", Description: "No args.", Parameters: nil, Billable: false, EndsToolPhase: false},
					{Name: "any_args", Description: "Any JSON.", Parameters: new(loom.Schema), Billable: false, EndsToolPhase: false},
				},
				ToolChoice:       nil,
				Temperature:      nil,
				TopP:             nil,
				MaxTokens:        nil,
				Stop:             nil,
				Reasoning:        loom.Reasoning{Mode: "", Effort: ""},
				ResponseFormat:   "",
				StructuredOutput: nil,
			})
			return callErr
		})
	}, loom.RunOptions{ConversationID: "conv-strict", CaptureContent: true, Sinks: nil, History: nil, Input: loom.UserMessage{Parts: nil, Source: "", Purpose: ""}, TurnIndex: 0, Metadata: nil, OnSinkErr: nil, StrictSink: false, AgentName: "", SpanAttributes: nil})
	if err != nil {
		t.Fatal(err)
	}

	llmSpan := spansByKind(rec)[spanKindLLM][0]
	attrs := spanAttrs(llmSpan)
	rawInput := attrs[attrGenAIInputMessages].AsString()
	if strings.HasPrefix(rawInput, "<marshal error:") {
		t.Fatalf("gen_ai.input.messages failed to marshal: %s", rawInput)
	}
	if strings.Contains(rawInput, `\u003c`) || strings.Contains(rawInput, `\u003e`) || strings.Contains(rawInput, `\u0026`) || strings.Contains(rawInput, `\u2028`) || strings.Contains(rawInput, `\u2029`) {
		t.Fatalf("gen_ai.input.messages used v1 HTML/JS escaping: %s", rawInput)
	}

	var msgs []otelMessage
	if unmarshalErr := jsonv2.Unmarshal([]byte(rawInput), &msgs); unmarshalErr != nil {
		t.Fatalf("unmarshal gen_ai.input.messages: %v\nraw: %s", unmarshalErr, rawInput)
	}
	if len(msgs) != 2 || len(msgs[1].Parts) != len(calls) {
		t.Fatalf("parts = %+v", msgs)
	}
	wantArgs := []string{
		`{"q":"a<b>&c"}`,
		`{}`,
		`null`,
		``,
		`"{\"a\":1,\"a\":2}"`,
		`"{\"a\":\"` + "\uFFFD" + `\"}"`,
		`"{\"q\":\"` + "\uFFFD" + `"`,
		`"<script>&` + "\u2028\u2029" + `"`,
	}
	for i, want := range wantArgs {
		if got := string(msgs[1].Parts[i].Arguments); got != want {
			t.Errorf("part[%d] (%s) arguments = %q, want %q", i, calls[i].ID, got, want)
		}
	}

	rawDefs := attrs[attrGenAIToolDefinitions].AsString()
	var defs []map[string]jsontext.Value
	if unmarshalErr := jsonv2.Unmarshal([]byte(rawDefs), &defs); unmarshalErr != nil {
		t.Fatalf("unmarshal gen_ai.tool.definitions: %v", unmarshalErr)
	}
	if len(defs) != 2 {
		t.Fatalf("defs = %s", rawDefs)
	}
	if _, hasParams := defs[0]["parameters"]; hasParams {
		t.Fatalf("nil schema emitted parameters: %s", rawDefs)
	}
	if got := string(defs[1]["parameters"]); got != "{}" {
		t.Fatalf("empty schema parameters = %q, want {}", got)
	}
}

//nolint:paralleltest // installs the process-wide OpenTelemetry TracerProvider the spans are read from
func TestTraceNormalizesInvalidUTF8InSpanStrings(t *testing.T) {
	rec := installRecorder(t)
	model := &mockChatModel{chunks: []*loom.Chunk{
		{ReasoningContentDelta: "think\xffmore", ContentDelta: "", ReasoningDetails: nil, ToolCallDeltas: nil, FinishReason: "", Usage: nil, Model: ""},
		{ContentDelta: "reply\xfeend", ReasoningContentDelta: "", ReasoningDetails: nil, ToolCallDeltas: nil, FinishReason: loom.FinishReasonStop, Usage: nil, Model: ""},
	}}
	tool := loom.NewTool("raw", "desc\xffbad", nil, time.Minute, func(context.Context, string) (string, error) {
		return "tool\xffout", nil
	})
	registry := loom.NewToolRegistry(tool)
	_, err := loom.Run(t.Context(), func(ctx context.Context, w loom.TurnWriter, _ []loom.Turn, _ loom.UserMessage) error {
		return w.Step(ctx, "utf8", func(ctx context.Context, s loom.Step) error {
			if _, callErr := loom.StreamLLMToStep(ctx, s, "utf8.test", model, loom.ChatRequest{
				Messages: []loom.Message{
					{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("ask\xffnow")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""},
					{Role: loom.RoleTool, ToolCallID: "call-1", Parts: []loom.ContentPart{loom.TextPart("prev\xe4\xb8")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: ""},
				},
				Tools:            []loom.ToolInfo{{Name: "raw", Description: "desc\xffbad", Parameters: nil, Billable: false, EndsToolPhase: false}},
				ToolChoice:       nil,
				Temperature:      nil,
				TopP:             nil,
				MaxTokens:        nil,
				Stop:             nil,
				Reasoning:        loom.Reasoning{Mode: "", Effort: ""},
				ResponseFormat:   "",
				StructuredOutput: nil,
			}); callErr != nil {
				return callErr
			}
			_, execErr := loom.ExecuteToolCalls(ctx, s, registry, []loom.ToolCall{{ID: "c1", Name: "raw", Arguments: "{\"x\":\"\xff\"}"}})
			return execErr
		})
	}, loom.RunOptions{ConversationID: "conv-utf8", CaptureContent: true, Sinks: nil, History: nil, Input: loom.UserMessage{Parts: nil, Source: "", Purpose: ""}, TurnIndex: 0, Metadata: nil, OnSinkErr: nil, StrictSink: false, AgentName: "", SpanAttributes: nil})
	if err != nil {
		t.Fatal(err)
	}

	llmAttrs := spanAttrs(spansByKind(rec)[spanKindLLM][0])
	for _, key := range []string{attrGenAIInputMessages, attrGenAIOutputMessages, attrGenAIToolDefinitions} {
		raw := llmAttrs[key].AsString()
		if strings.HasPrefix(raw, "<marshal error:") || !utf8.ValidString(raw) {
			t.Fatalf("%s degraded on invalid UTF-8: %q", key, raw)
		}
		var decoded any
		if unmarshalErr := jsonv2.Unmarshal([]byte(raw), &decoded); unmarshalErr != nil {
			t.Fatalf("%s is not valid JSON: %v\nraw: %s", key, unmarshalErr, raw)
		}
	}
	if !strings.Contains(llmAttrs[attrGenAIInputMessages].AsString(), "ask\uFFFDnow") || !strings.Contains(llmAttrs[attrGenAIInputMessages].AsString(), "prev\uFFFD") {
		t.Fatalf("input messages = %s", llmAttrs[attrGenAIInputMessages].AsString())
	}
	if !strings.Contains(llmAttrs[attrGenAIOutputMessages].AsString(), "think\uFFFDmore") || !strings.Contains(llmAttrs[attrGenAIOutputMessages].AsString(), "reply\uFFFDend") {
		t.Fatalf("output messages = %s", llmAttrs[attrGenAIOutputMessages].AsString())
	}
	if !strings.Contains(llmAttrs[attrGenAIToolDefinitions].AsString(), "desc\uFFFDbad") {
		t.Fatalf("tool definitions = %s", llmAttrs[attrGenAIToolDefinitions].AsString())
	}

	toolAttrs := spanAttrs(spansByKind(rec)[spanKindTool][0])
	if got := toolAttrs[attrGenAIToolArgs].AsString(); !utf8.ValidString(got) || got != "{\"x\":\"\uFFFD\"}" {
		t.Fatalf("tool args = %q", got)
	}
	if got := toolAttrs[attrGenAIToolResult].AsString(); !utf8.ValidString(got) || got != "tool\uFFFDout" {
		t.Fatalf("tool result = %q", got)
	}
}

func TestHeadersJSONNormalizesInvalidUTF8Values(t *testing.T) {
	t.Parallel()

	got := loom.HeadersJSON(http.Header{"X-Raw": {"ok\xfftail"}, "Cookie": {"session=abc"}})
	if got != `{"Cookie":["session=abc"],"X-Raw":["ok`+"\uFFFD"+`tail"]}` {
		t.Fatalf("HeadersJSON = %s", got)
	}
}
