package ark_test

import (
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"testing"
	"testing/synctest"

	"github.com/loomagent/loom"
	"github.com/loomagent/loom/providers/ark"
)

// Every mapping below is a function with no error return: a wrong branch does not fail a
// call, it hands loom the wrong value. So each one is pinned here, case by case, on the
// wire: what the fake endpoint receives, and what a crafted response turns into.

// wireRecorder keeps every request body the fake endpoint received, decoded.
type wireRecorder struct {
	mu       sync.Mutex
	requests []map[string]any
}

func (r *wireRecorder) add(body map[string]any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.requests = append(r.requests, body)
}

// count reports how many requests reached the endpoint.
func (r *wireRecorder) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.requests)
}

// last returns the most recent request body, failing the test when none arrived.
func (r *wireRecorder) last(t *testing.T) map[string]any {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.requests) == 0 {
		t.Fatal("no request reached the endpoint")
	}
	return r.requests[len(r.requests)-1]
}

// wireModel points a model at a fake endpoint that records each request and answers
// with reply, written as JSON (or as SSE when the reply starts with "data:").
func wireModel(t *testing.T, reply string) (*ark.Model, *wireRecorder) {
	t.Helper()
	return wireModelWithCapabilities(t, reply, nil)
}

func wireModelWithCapabilities(t *testing.T, reply string, capabilities *loom.ModelCapabilities) (*ark.Model, *wireRecorder) {
	t.Helper()
	recorder := &wireRecorder{mu: sync.Mutex{}, requests: nil}
	server := testServer(t, func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read request: %v", err)
		}
		var body map[string]any
		if unmarshalErr := jsonv2.Unmarshal(raw, &body); unmarshalErr != nil {
			t.Errorf("decode request %s: %v", raw, unmarshalErr)
		}
		recorder.add(body)
		if strings.HasPrefix(reply, "data:") {
			w.Header().Set("Content-Type", "text/event-stream")
		} else {
			w.Header().Set("Content-Type", "application/json")
		}
		fmt.Fprint(w, reply)
	})
	m, err := ark.New(ark.Config{
		APIKey:         "test",
		ModelName:      "ep-test",
		BaseURL:        server.url,
		HTTPClient:     server.client,
		Retry:          &loom.RetryConfig{Mode: loom.RetryModeDisabled, MaxRetries: 0, RateLimitMaxElapsed: 0, InitialBackoff: 0, MaxBackoff: 0, PerCallTimeout: 0, AttemptLimiter: nil, AttemptMeta: loom.AttemptMeta{ModelInfo: loom.ModelInfo{Ref: loom.ModelRef{InstanceID: "", SnapshotID: ""}, Provider: "", RequestModel: ""}, QuotaKey: "", QuotaLabel: "", Model: ""}},
		Capabilities:   capabilities,
		Ref:            loom.ModelRef{InstanceID: "", SnapshotID: ""},
		RequestHeaders: nil,
	})
	if err != nil {
		t.Fatal(err)
	}
	return m, recorder
}

// okReply is a minimal successful completion.
const okReply = `{"model":"ep-test","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`

func userRequest() loom.ChatRequest {
	return loom.ChatRequest{
		Messages:         []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("hi")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}},
		Reasoning:        loom.Reasoning{Mode: loom.ReasoningModeDisabled, Effort: ""},
		Tools:            nil,
		ToolChoice:       nil,
		Temperature:      nil,
		TopP:             nil,
		MaxTokens:        nil,
		Stop:             nil,
		ResponseFormat:   "",
		StructuredOutput: nil,
	}
}

func TestTranslateFinishReason(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		for raw, want := range map[string]loom.FinishReason{
			"stop":           loom.FinishReasonStop,
			"length":         loom.FinishReasonLength,
			"content_filter": loom.FinishReasonContentFilter,
			"tool_calls":     loom.FinishReasonToolCalls,
			"function_call":  loom.FinishReasonToolCalls,
			"null":           "",
			"":               "",
			// An unrecognised value passes through rather than being dropped, so the caller
			// still sees what the provider said.
			"something_new": loom.FinishReason("something_new"),
		} {
			m, _ := wireModel(t, `{"model":"ep-test","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"`+raw+`"}]}`)
			resp, err := m.Chat(t.Context(), userRequest())
			if err != nil {
				t.Fatalf("finish reason %q: %v", raw, err)
			}
			if resp.FinishReason != want {
				t.Errorf("finish reason %q mapped to %q, want %q", raw, resp.FinishReason, want)
			}
		}
	})
}

func TestTranslateToolChoice(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		send := func(t *testing.T, choice *loom.ToolChoice) map[string]any {
			t.Helper()
			m, recorder := wireModel(t, okReply)
			req := userRequest()
			req.Tools = []loom.ToolInfo{{Name: "lookup", Description: "Look up.", Parameters: nil, Billable: false, EndsToolPhase: false}}
			req.ToolChoice = choice
			if _, err := m.Chat(t.Context(), req); err != nil {
				t.Fatal(err)
			}
			return recorder.last(t)
		}
		if body := send(t, nil); body["tool_choice"] != nil {
			t.Fatalf("nil tool choice sent %v", body["tool_choice"])
		}
		for _, tc := range []struct {
			mode loom.ToolChoiceMode
			want string
		}{
			{mode: loom.ToolChoiceAuto, want: "auto"},
			{mode: loom.ToolChoiceNone, want: "none"},
			{mode: loom.ToolChoiceRequired, want: "required"},
		} {
			if got := send(t, &loom.ToolChoice{Mode: tc.mode, Name: ""})["tool_choice"]; got != tc.want {
				t.Errorf("mode %q sent %v, want %q", tc.mode, got, tc.want)
			}
		}
		specific := send(t, &loom.ToolChoice{Mode: loom.ToolChoiceSpecific, Name: "lookup"})["tool_choice"]
		named, ok := specific.(map[string]any)
		if !ok {
			t.Fatalf("specific choice = %#v", specific)
		}
		function, ok := named["function"].(map[string]any)
		if named["type"] != "function" || !ok || function["name"] != "lookup" {
			t.Fatalf("specific choice = %#v", specific)
		}
		// An unknown mode is not sent at all, so the server default applies.
		if got := send(t, &loom.ToolChoice{Mode: loom.ToolChoiceMode("unknown"), Name: ""})["tool_choice"]; got != nil {
			t.Errorf("unknown mode sent %v", got)
		}
	})
}

func TestTranslateRole(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		m, recorder := wireModel(t, okReply)
		req := userRequest()
		req.Messages = []loom.Message{
			{Role: loom.RoleSystem, Parts: []loom.ContentPart{loom.TextPart("rules")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""},
			{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("hi")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""},
			{Role: loom.RoleAssistant, ToolCalls: []loom.ToolCall{{ID: "c1", Name: "lookup", Arguments: "{}"}}, Parts: nil, ReasoningContent: "", ReasoningDetails: nil, Name: "", ToolCallID: ""},
			{Role: loom.RoleTool, Parts: []loom.ContentPart{loom.TextPart("result")}, ToolCallID: "c1", ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: ""},
			{Role: loom.Role("custom"), Parts: []loom.ContentPart{loom.TextPart("other")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""},
		}
		if _, err := m.Chat(t.Context(), req); err != nil {
			t.Fatal(err)
		}
		messages, _ := recorder.last(t)["messages"].([]any)
		var roles []string
		for _, message := range messages {
			object, _ := message.(map[string]any)
			role, _ := object["role"].(string)
			roles = append(roles, role)
		}
		if want := []string{"system", "user", "assistant", "tool", "custom"}; !reflect.DeepEqual(roles, want) {
			t.Fatalf("roles = %v, want %v", roles, want)
		}
	})
}

func TestTranslateTools(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		m, recorder := wireModel(t, okReply)
		req := userRequest()
		req.Tools = []loom.ToolInfo{
			{
				Name:          "search",
				Description:   "Search.",
				Parameters:    &loom.Schema{Type: "object", Properties: map[string]*loom.Schema{"q": {Type: "string", ID: "", Schema: "", Properties: nil, PropertyOrder: nil, Required: nil, AdditionalProperties: nil, Items: nil, AllOf: nil, Enum: nil, Const: nil, Format: "", Pattern: "", Minimum: nil, Maximum: nil, ExclusiveMinimum: nil, ExclusiveMaximum: nil, MinLength: nil, MaxLength: nil, MinItems: nil, MaxItems: nil, UniqueItems: false, Description: "", Examples: nil}}, ID: "", Schema: "", PropertyOrder: nil, Required: nil, AdditionalProperties: nil, Items: nil, AllOf: nil, Enum: nil, Const: nil, Format: "", Pattern: "", Minimum: nil, Maximum: nil, ExclusiveMinimum: nil, ExclusiveMaximum: nil, MinLength: nil, MaxLength: nil, MinItems: nil, MaxItems: nil, UniqueItems: false, Description: "", Examples: nil},
				Billable:      false,
				EndsToolPhase: false,
			},
			{Name: "plain", Description: "No parameters.", Parameters: nil, Billable: false, EndsToolPhase: false},
		}
		if _, err := m.Chat(t.Context(), req); err != nil {
			t.Fatal(err)
		}
		tools, _ := recorder.last(t)["tools"].([]any)
		if len(tools) != 2 {
			t.Fatalf("tools = %#v, want 2", tools)
		}
		search, _ := tools[0].(map[string]any)
		function, _ := search["function"].(map[string]any)
		if search["type"] != "function" || function["name"] != "search" {
			t.Fatalf("tool = %#v", tools[0])
		}
		parameters, _ := function["parameters"].(map[string]any)
		properties, _ := parameters["properties"].(map[string]any)
		if _, ok := properties["q"]; !ok {
			t.Fatalf("parameter schema was dropped: %#v", function["parameters"])
		}
		plain, _ := tools[1].(map[string]any)
		plainFunction, _ := plain["function"].(map[string]any)
		if parameters, ok := plainFunction["parameters"]; ok && parameters != nil {
			t.Fatalf("a tool without parameters carries %#v", parameters)
		}
	})
}

// A schema that cannot be serialized must fail the request. Advertising the tool without
// its parameters would let the model call it with unconstrained arguments, and nothing
// downstream would notice.
func TestTranslateToolsRejectsUnserializableSchema(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		m, recorder := wireModel(t, okReply)
		req := userRequest()
		req.Tools = []loom.ToolInfo{{
			Name:          "broken",
			Description:   "",
			Parameters:    &loom.Schema{Enum: []any{make(chan int)}, ID: "", Schema: "", Type: "", Properties: nil, PropertyOrder: nil, Required: nil, AdditionalProperties: nil, Items: nil, AllOf: nil, Const: nil, Format: "", Pattern: "", Minimum: nil, Maximum: nil, ExclusiveMinimum: nil, ExclusiveMaximum: nil, MinLength: nil, MaxLength: nil, MinItems: nil, MaxItems: nil, UniqueItems: false, Description: "", Examples: nil},
			Billable:      false,
			EndsToolPhase: false,
		}}
		_, err := m.Chat(t.Context(), req)
		if err == nil {
			t.Fatal("an unserializable schema must fail")
		}
		if !strings.Contains(err.Error(), "broken") {
			t.Fatalf("error does not name the tool: %v", err)
		}
		if recorder.count() != 0 {
			t.Fatalf("a failed request reached the endpoint %d times", recorder.count())
		}
	})
}

func TestTranslateToolCalls(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		m, _ := wireModel(t, `{"model":"ep-test","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`)
		resp, err := m.Chat(t.Context(), userRequest())
		if err != nil {
			t.Fatal(err)
		}
		if resp.ToolCalls != nil {
			t.Fatalf("no calls mapped to %+v", resp.ToolCalls)
		}

		m, _ = wireModel(t, `{"model":"ep-test","choices":[{"index":0,"message":{"role":"assistant","content":"",
		"tool_calls":[null,{"id":"c1","type":"function","function":{"name":"search","arguments":"{\"q\":\"x\"}"}}]},
		"finish_reason":"tool_calls"}]}`)
		resp, err = m.Chat(t.Context(), userRequest())
		if err != nil {
			t.Fatal(err)
		}
		if len(resp.ToolCalls) != 1 {
			t.Fatalf("calls = %+v, want only the real one", resp.ToolCalls)
		}
		if got := resp.ToolCalls[0]; got.ID != "c1" || got.Name != "search" || got.Arguments != `{"q":"x"}` {
			t.Fatalf("call = %+v", got)
		}
	})
}

func TestTranslateToolCallDeltas(t *testing.T) {
	t.Parallel()
	synctest.Test(t, testTranslateToolCallDeltas)
}

func testTranslateToolCallDeltas(t *testing.T) {
	t.Helper()

	m, _ := wireModel(t, "data: {\"model\":\"ep-test\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"a\"}}]}\n\n"+
		"data: {\"model\":\"ep-test\",\"choices\":[{\"index\":0,\"delta\":{\"tool_calls\":[null,"+
		"{\"id\":\"c1\",\"index\":2,\"function\":{\"name\":\"search\",\"arguments\":\"{\\\"q\\\":\"}},"+
		"{\"id\":\"c2\",\"function\":{\"arguments\":\"\\\"x\\\"}\"}}]}}]}\n\n"+
		"data: [DONE]\n\n")
	stream, err := m.Stream(t.Context(), userRequest())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = stream.Close() }()
	var chunks []*loom.Chunk
	for {
		chunk, recvErr := stream.Recv()
		if errors.Is(recvErr, io.EOF) {
			break
		}
		if recvErr != nil {
			t.Fatal(recvErr)
		}
		chunks = append(chunks, chunk)
	}
	if len(chunks) != 2 {
		t.Fatalf("chunks = %d", len(chunks))
	}
	if chunks[0].ToolCallDeltas != nil {
		t.Fatalf("a frame without calls carries %+v", chunks[0].ToolCallDeltas)
	}
	got := chunks[1].ToolCallDeltas
	if len(got) != 2 {
		t.Fatalf("deltas = %+v", got)
	}
	if got[0].Index != 2 || got[0].ID != "c1" || got[0].Name != "search" || got[0].Arguments != `{"q":` {
		t.Fatalf("delta = %+v", got[0])
	}
	// A frame without an index belongs to the call opened first.
	if got[1].Index != 0 || got[1].Arguments != `"x"}` {
		t.Fatalf("delta without index = %+v", got[1])
	}
}

func TestContentString(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name, content, want string
	}{
		{"absent", `null`, ""},
		{"string", `"plain"`, "plain"},
		{"part list", `[null,{"type":"text","text":"first "},{"type":"image_url","image_url":{"url":"http://x"}},{"type":"text","text":"second"}]`, "first second"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				m, _ := wireModel(t, `{"model":"ep-test","choices":[{"index":0,"message":{"role":"assistant","content":`+tc.content+`},"finish_reason":"stop"}]}`)
				resp, err := m.Chat(t.Context(), userRequest())
				if err != nil {
					t.Fatal(err)
				}
				if resp.Content != tc.want {
					t.Fatalf("content = %q, want %q", resp.Content, tc.want)
				}
			})
		})
	}
}

func TestApplyResponseFormat(t *testing.T) {
	t.Parallel()

	schema := &loom.Schema{Type: "object", ID: "", Schema: "", Properties: nil, PropertyOrder: nil, Required: nil, AdditionalProperties: nil, Items: nil, AllOf: nil, Enum: nil, Const: nil, Format: "", Pattern: "", Minimum: nil, Maximum: nil, ExclusiveMinimum: nil, ExclusiveMaximum: nil, MinLength: nil, MaxLength: nil, MinItems: nil, MaxItems: nil, UniqueItems: false, Description: "", Examples: nil}
	structured := func(mode loom.StructuredOutputMode, name string, schema *loom.Schema) *loom.StructuredOutput {
		return &loom.StructuredOutput{Mode: mode, Name: name, Description: "", Schema: schema}
	}
	tests := []struct {
		name       string
		structured *loom.StructuredOutput
		format     loom.ResponseFormat
		want       string
		wantErr    string
	}{
		{name: "json_schema", structured: structured(loom.StructuredOutputJSONSchema, "Result Name", schema), want: "json_schema", format: "", wantErr: ""},
		{name: "json_schema without a schema", structured: structured(loom.StructuredOutputJSONSchema, "r", nil), wantErr: "has no schema", format: "", want: ""},
		{name: "json_object", structured: structured(loom.StructuredOutputJSONObject, "", nil), want: "json_object", format: "", wantErr: ""},
		{name: "unsupported sends nothing", structured: structured(loom.StructuredOutputUnsupported, "", nil), format: "", want: "", wantErr: ""},
		{name: "none is rejected on the request side", structured: structured(loom.StructuredOutputNone, "", nil), wantErr: "none", format: "", want: ""},
		{name: "unknown mode", structured: structured(loom.StructuredOutputMode("other"), "", nil), wantErr: "other", format: "", want: ""},
		{name: "response format json_object", format: loom.ResponseFormatJSONObject, want: "json_object", structured: nil, wantErr: ""},
		{name: "response format text", format: loom.ResponseFormatText, want: "text", structured: nil, wantErr: ""},
		{name: "response format default", format: loom.ResponseFormatDefault, structured: nil, want: "", wantErr: ""},
		{name: "unknown response format", format: loom.ResponseFormat("other"), structured: nil, want: "", wantErr: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				m, recorder := wireModel(t, okReply)
				req := userRequest()
				req.StructuredOutput = tt.structured
				req.ResponseFormat = tt.format
				_, err := m.Chat(t.Context(), req)
				if tt.wantErr != "" {
					assertResponseFormatRejected(t, recorder, err, tt.wantErr)
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				assertResponseFormatSent(t, recorder, tt.want)
			})
		})
	}
}

// assertResponseFormatRejected checks that the request failed with wantErr before reaching the endpoint.
func assertResponseFormatRejected(t *testing.T, recorder *wireRecorder, err error, wantErr string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), wantErr) {
		t.Fatalf("error = %v, want one containing %q", err, wantErr)
	}
	if recorder.count() != 0 {
		t.Fatalf("a rejected request reached the endpoint %d times", recorder.count())
	}
}

// assertResponseFormatSent checks the response_format that went out on the wire; want "" means none.
func assertResponseFormatSent(t *testing.T, recorder *wireRecorder, want string) {
	t.Helper()
	format, sent := recorder.last(t)["response_format"].(map[string]any)
	if want == "" {
		if sent {
			t.Fatalf("response format = %+v", format)
		}
		return
	}
	if format["type"] != want {
		t.Fatalf("response format = %+v", format)
	}
	// The schema name goes out as the endpoint accepts it, and strict is not a switch.
	if want == "json_schema" {
		jsonSchema, _ := format["json_schema"].(map[string]any)
		if jsonSchema["name"] != "Result_Name" || jsonSchema["strict"] != true {
			t.Fatalf("json_schema = %+v", jsonSchema)
		}
	}
}

func TestTranslateMessages(t *testing.T) {
	t.Parallel()
	synctest.Test(t, testTranslateMessages)
}

func testTranslateMessages(t *testing.T) {
	t.Helper()

	m, recorder := wireModel(t, okReply)
	req := userRequest()
	req.Messages = []loom.Message{
		{Role: loom.RoleSystem, Parts: []loom.ContentPart{loom.TextPart("rules")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""},
		{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("hi")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""},
		{
			Role:             loom.RoleAssistant,
			Parts:            []loom.ContentPart{loom.TextPart("calling")},
			ReasoningContent: "why",
			Name:             "assistant",
			ToolCalls:        []loom.ToolCall{{ID: "c1", Name: "search", Arguments: `{"q":"x"}`}},
			ReasoningDetails: nil,
			ToolCallID:       "",
		},
		{Role: loom.RoleAssistant, ToolCalls: []loom.ToolCall{{ID: "c2", Name: "lookup", Arguments: "{}"}}, Parts: nil, ReasoningContent: "", ReasoningDetails: nil, Name: "", ToolCallID: ""},
		{Role: loom.RoleTool, Parts: []loom.ContentPart{loom.TextPart("result")}, ToolCallID: "c1", ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: ""},
		{Role: loom.RoleTool, Parts: []loom.ContentPart{loom.TextPart("looked up")}, ToolCallID: "c2", ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: ""},
		{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("thanks")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""},
	}
	if _, err := m.Chat(t.Context(), req); err != nil {
		t.Fatal(err)
	}
	messages, _ := recorder.last(t)["messages"].([]any)
	if len(messages) != 7 {
		t.Fatalf("messages = %#v", messages)
	}
	message := func(i int) map[string]any {
		object, _ := messages[i].(map[string]any)
		return object
	}
	if message(0)["role"] != "system" || message(1)["role"] != "user" {
		t.Fatalf("roles = %v, %v", message(0)["role"], message(1)["role"])
	}
	assistant := message(2)
	if assistant["role"] != "assistant" || assistant["content"] != "calling" {
		t.Fatalf("assistant = %+v", assistant)
	}
	if assistant["reasoning_content"] != "why" || assistant["name"] != "assistant" {
		t.Fatalf("assistant evidence = %+v", assistant)
	}
	calls, _ := assistant["tool_calls"].([]any)
	call, _ := calls[0].(map[string]any)
	function, _ := call["function"].(map[string]any)
	if len(calls) != 1 || call["id"] != "c1" || call["type"] != "function" ||
		function["name"] != "search" || function["arguments"] != `{"q":"x"}` {
		t.Fatalf("assistant tool calls = %+v", assistant["tool_calls"])
	}
	// An assistant message that only calls tools carries no content at all, rather than an
	// empty string the model would read as an answer.
	toolOnly := message(3)
	if content, ok := toolOnly["content"]; ok && content != nil {
		t.Fatalf("tool-only assistant = %+v", toolOnly)
	}
	if assertCalls, _ := toolOnly["tool_calls"].([]any); len(assertCalls) != 1 {
		t.Fatalf("tool-only assistant = %+v", toolOnly)
	}
	if tool := message(4); tool["role"] != "tool" || tool["tool_call_id"] != "c1" || tool["content"] != "result" {
		t.Fatalf("tool message = %+v", tool)
	}
}

// A user message that carries an image goes out as the part list, in the order the caller gave
// the parts. Every other message, and a user message of text only, stays the plain string. An
// image's detail is sent only when the caller set one, so the endpoint keeps its default.
func TestTranslateMessagesMultimodal(t *testing.T) {
	t.Parallel()
	synctest.Test(t, testTranslateMessagesMultimodal)
}

func testTranslateMessagesMultimodal(t *testing.T) {
	t.Helper()

	const cat = "https://example.com/cat.png"
	m, recorder := wireModelWithCapabilities(t, okReply, &loom.ModelCapabilities{Vision: true, StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0})
	req := userRequest()
	req.Messages = []loom.Message{
		{Role: loom.RoleSystem, Parts: []loom.ContentPart{loom.TextPart("rules")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""},
		{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("What is in this image?"), loom.ImagePart(cat, "")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""},
		{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.ImagePart(cat, "high")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""},
		{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("plain")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""},
	}
	if _, err := m.Chat(t.Context(), req); err != nil {
		t.Fatal(err)
	}
	type wireMessage struct {
		Role    string         `json:"role"`
		Content jsontext.Value `json:"content"`
	}
	sent, err := jsonv2.Marshal(recorder.last(t)["messages"])
	if err != nil {
		t.Fatal(err)
	}
	// Role and content are what the translation decides; the SDK adds its own fields
	// around them.
	const want = `[{"role":"system","content":"rules"},` +
		`{"role":"user","content":[{"type":"text","text":"What is in this image?"},{"type":"image_url","image_url":{"url":"https://example.com/cat.png"}}]},` +
		`{"role":"user","content":[{"type":"image_url","image_url":{"url":"https://example.com/cat.png","detail":"high"}}]},` +
		`{"role":"user","content":"plain"}]`
	var gotWire, wantWire []wireMessage
	if unmarshalErr := jsonv2.Unmarshal(sent, &gotWire); unmarshalErr != nil {
		t.Fatal(unmarshalErr)
	}
	if unmarshalErr := jsonv2.Unmarshal([]byte(want), &wantWire); unmarshalErr != nil {
		t.Fatal(unmarshalErr)
	}
	for i := range gotWire {
		var canonical any
		if unmarshalErr := jsonv2.Unmarshal(gotWire[i].Content, &canonical); unmarshalErr != nil {
			t.Fatal(unmarshalErr)
		}
		var wantCanonical any
		if i < len(wantWire) {
			if unmarshalErr := jsonv2.Unmarshal(wantWire[i].Content, &wantCanonical); unmarshalErr != nil {
				t.Fatal(unmarshalErr)
			}
		}
		if i >= len(wantWire) || gotWire[i].Role != wantWire[i].Role || !reflect.DeepEqual(canonical, wantCanonical) {
			t.Fatalf("wire = %s, want %s", sent, want)
		}
	}
	if len(gotWire) != len(wantWire) {
		t.Fatalf("wire = %s, want %s", sent, want)
	}
}

// ReasoningTokensKnown separates "the provider reported zero" from "the provider did not
// report", which a probe report has to keep apart.
func TestTranslateUsage(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name      string
		usage     string
		reasoning uint64
		known     bool
	}{
		{"reported", `,"usage":{"prompt_tokens":1,"completion_tokens":2,"total_tokens":3,"completion_tokens_details":{"reasoning_tokens":4}}`, 4, true},
		{"not reported", `,"usage":{"prompt_tokens":1,"completion_tokens":2,"total_tokens":3}`, 0, false},
		{"no usage", ``, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				m, _ := wireModel(t, `{"model":"ep-test","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]`+tc.usage+`}`)
				resp, err := m.Chat(t.Context(), userRequest())
				if err != nil {
					t.Fatal(err)
				}
				if resp.Usage.ReasoningTokens != tc.reasoning || resp.Usage.ReasoningTokensKnown != tc.known {
					t.Fatalf("usage = %+v", resp.Usage)
				}
			})
		})
	}
}
