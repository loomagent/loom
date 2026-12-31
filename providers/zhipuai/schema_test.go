package zhipuai_test

import (
	json "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"github.com/loomagent/loom"
	"github.com/loomagent/loom/providers/zhipuai"
)

func schemaRequest(t *testing.T) loom.ChatRequest {
	t.Helper()
	var schema loom.Schema
	if err := json.Unmarshal([]byte(`{"type":"object","properties":{"answer":{"type":"integer","minimum":3,"maximum":9},"tags":{"type":"array","items":{"type":"string","enum":["a","b"]},"minItems":1}},"required":["answer","tags"],"additionalProperties":false}`), &schema); err != nil {
		t.Fatal(err)
	}
	req := request()
	req.StructuredOutput = &loom.StructuredOutput{Mode: loom.StructuredOutputJSONSchema, Name: "nested_answer", Description: "A constrained answer", Schema: &schema}
	return req
}

func TestJSONSchemaTransport(t *testing.T) {
	t.Parallel()

	for _, stream := range []bool{false, true} {
		for _, declared := range []loom.StructuredOutputMode{"", loom.StructuredOutputJSONSchema} {
			t.Run(fmt.Sprintf("stream=%t/declared=%s", stream, declared), func(t *testing.T) {
				t.Parallel()

				synctest.Test(t, func(t *testing.T) {
					req := schemaRequest(t)
					// Streaming tool setup reassigns provider extras; it must preserve
					// the schema and explicit reasoning controls as well.
					req.Tools = []loom.ToolInfo{{Name: "lookup", Description: "", Parameters: nil, Billable: false, EndsToolPhase: false}}
					wantSchema := schemaAsJSONValue(t, req.StructuredOutput.Schema)
					var calls atomic.Int32
					m := testModelWithCapabilities(t, &loom.ModelCapabilities{StructuredOutput: declared, Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}, schemaTransportHandler(t, &calls, wantSchema, stream))
					var content string
					if stream {
						content = streamSchemaContent(t, m, req)
					} else {
						content = chatSchemaContent(t, m, req)
					}
					if content != `{"answer":7,"tags":["a"]}` || calls.Load() != 1 {
						t.Fatalf("content=%s calls=%d", content, calls.Load())
					}
				})
			})
		}
	}
}

// schemaAsJSONValue round-trips schema through JSON into the generic value a
// decoded request body holds.
func schemaAsJSONValue(t *testing.T, schema *loom.Schema) any {
	t.Helper()
	wantBytes, err := json.Marshal(schema)
	if err != nil {
		t.Fatal(err)
	}
	var wantSchema any
	if unmarshalErr := json.Unmarshal(wantBytes, &wantSchema); unmarshalErr != nil {
		t.Fatal(unmarshalErr)
	}
	return wantSchema
}

// schemaTransportHandler checks the forwarded schema and reasoning controls,
// then answers with the same JSON content as a stream or a single response.
func schemaTransportHandler(t *testing.T, calls *atomic.Int32, wantSchema any, stream bool) http.HandlerFunc {
	t.Helper()
	return func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		body := readRequest(t, r)
		want := map[string]any{"type": "json_schema", "json_schema": map[string]any{"name": "nested_answer", "description": "A constrained answer", "strict": true, "schema": wantSchema}}
		if !reflect.DeepEqual(body["response_format"], want) {
			t.Errorf("response_format=%#v want=%#v", body["response_format"], want)
		}
		if body["reasoning_effort"] != "low" || !reflect.DeepEqual(body["thinking"], map[string]any{"type": "enabled"}) {
			t.Errorf("reasoning lost: %v", body)
		}
		if !stream {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"model":"glm-response-version","choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"{\"answer\":7,\"tags\":[\"a\"]}"}}]}`)
			return
		}
		if body["stream"] != true || body["tool_stream"] != true {
			t.Errorf("stream flags: %v", body)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"model\":\"glm-response-version\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"{\\\"answer\\\":7,\"}}]}\n\n")
		fmt.Fprint(w, "data: {\"model\":\"glm-response-version\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"\\\"tags\\\":[\\\"a\\\"]}\"},\"finish_reason\":\"stop\"}]}\n\n")
		fmt.Fprint(w, "data: {\"choices\":[],\"usage\":{\"total_tokens\":12}}\n\ndata: [DONE]\n\n")
	}
}

// streamSchemaContent streams req to EOF, checks the stop finish and usage,
// and returns the concatenated content.
func streamSchemaContent(t *testing.T, m *zhipuai.Model, req loom.ChatRequest) string {
	t.Helper()
	s, streamErr := m.Stream(t.Context(), req)
	if streamErr != nil {
		t.Fatal(streamErr)
	}
	defer s.Close()
	var content strings.Builder
	var finish loom.FinishReason
	var tokens uint64
	for {
		chunk, recvErr := s.Recv()
		if errors.Is(recvErr, io.EOF) {
			break
		}
		if recvErr != nil {
			t.Fatal(recvErr)
		}
		content.WriteString(chunk.ContentDelta)
		if chunk.FinishReason != "" {
			finish = chunk.FinishReason
		}
		if chunk.Usage != nil {
			tokens = chunk.Usage.TotalTokens
		}
	}
	if finish != loom.FinishReasonStop || tokens != 12 {
		t.Fatalf("finish=%s tokens=%d", finish, tokens)
	}
	return content.String()
}

// chatSchemaContent sends req as a single chat call, checks the response
// metadata, and returns its content.
func chatSchemaContent(t *testing.T, m *zhipuai.Model, req loom.ChatRequest) string {
	t.Helper()
	response, chatErr := m.Chat(t.Context(), req)
	if chatErr != nil {
		t.Fatal(chatErr)
	}
	if response.Model != "glm-response-version" || response.FinishReason != loom.FinishReasonStop {
		t.Fatalf("response=%+v", response)
	}
	return response.Content
}

func TestJSONSchemaLocalValidationAndBusinessGates(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		caps   loom.ModelCapabilities
		mutate func(*loom.ChatRequest)
	}{
		{name: "object declaration", caps: loom.ModelCapabilities{StructuredOutput: loom.StructuredOutputJSONObject, Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}, mutate: nil},
		{name: "none declaration", caps: loom.ModelCapabilities{StructuredOutput: loom.StructuredOutputNone, Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}, mutate: nil},
		{name: "missing schema", mutate: func(r *loom.ChatRequest) { r.StructuredOutput.Schema = nil }, caps: loom.ModelCapabilities{StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}},
		{name: "unknown mode", mutate: func(r *loom.ChatRequest) { r.StructuredOutput.Mode = "invalid" }, caps: loom.ModelCapabilities{StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}},
		{name: "capability-only mode", mutate: func(r *loom.ChatRequest) { r.StructuredOutput.Mode = loom.StructuredOutputNone }, caps: loom.ModelCapabilities{StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}},
		{name: "unknown reasoning", mutate: func(r *loom.ChatRequest) { r.Reasoning.Mode = "invalid" }, caps: loom.ModelCapabilities{StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}},
		{name: "missing business effort", caps: loom.ModelCapabilities{Reasoning: loom.ReasoningSupportToggleable, ReasoningEfforts: []loom.ReasoningEffort{"low"}, StructuredOutput: "", ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}, mutate: func(r *loom.ChatRequest) { r.Reasoning.Effort = "" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				assertJSONSchemaLocalRejection(t, &tc.caps, tc.mutate)
			})
		})
	}
}

func assertJSONSchemaLocalRejection(t *testing.T, caps *loom.ModelCapabilities, mutate func(*loom.ChatRequest)) {
	t.Helper()
	var calls atomic.Int32
	m := testModelWithCapabilities(t, caps, func(http.ResponseWriter, *http.Request) { calls.Add(1) })
	req := schemaRequest(t)
	if mutate != nil {
		mutate(&req)
	}
	for _, stream := range []bool{false, true} {
		var err error
		if stream {
			_, err = m.Stream(t.Context(), req)
		} else {
			_, err = m.Chat(t.Context(), req)
		}
		if _, ok := errors.AsType[*loom.RequestValidationError](err); !ok {
			t.Fatalf("stream=%t expected typed local validation error, got %v", stream, err)
		}
	}
	if calls.Load() != 0 {
		t.Fatalf("invalid requests sent: %d", calls.Load())
	}
}

func TestJSONSchemaUpstreamRejectionIsNotLocal(t *testing.T) {
	t.Parallel()

	for _, stream := range []bool{false, true} {
		t.Run(strconv.FormatBool(stream), func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				var calls atomic.Int32
				m := testModel(t, func(w http.ResponseWriter, r *http.Request) {
					calls.Add(1)
					readRequest(t, r)
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusBadRequest)
					fmt.Fprint(w, `{"error":{"code":"1210","message":"response_format json_schema is unsupported"}}`)
				})
				var err error
				if stream {
					_, err = m.Stream(t.Context(), schemaRequest(t))
				} else {
					_, err = m.Chat(t.Context(), schemaRequest(t))
				}
				var api *zhipuai.APIError
				var local *loom.RequestValidationError
				if !errors.As(err, &api) || errors.As(err, &local) || api.StatusCode != http.StatusBadRequest || api.Code != "1210" || calls.Load() != 1 {
					t.Fatalf("calls=%d error=%v", calls.Load(), err)
				}
			})
		})
	}
}
func TestJSONSchemaCapabilityRejectionClassification(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name          string
		status        int
		code, message string
		rejected      bool
	}{
		{"explicit rejection", 400, "1210", "response_format json_schema is unsupported", true},
		{"format unavailable", 400, "1210", "This response_format type is unavailable now", true},
		{"invalid schema", 400, "1210", "response_format.json_schema.schema is invalid: missing required property", false},
		{"unsupported schema keyword", 400, "1210", "response_format.json_schema.schema: unsupported keyword const", false},
		{"keyword without nested path", 400, "1210", "response_format: unsupported keyword const", false},
		{"constraint rejection", 400, "1210", "response_format: unsupported schema constraint minimum", false},
		{"nested schema type", 400, "1210", "response_format.json_schema.schema.properties.answer: type is unsupported", false},
		{"bracket schema path", 400, "1210", "response_format['json_schema']['schema']: only supports objects", false},
		{"pointer schema path", 400, "1210", "/response_format/json_schema/schema/properties/answer: unsupported type", false},
		{"localized keyword", 400, "1210", "响应格式不支持关键字 const", false},
		{"localized constraint", 400, "1210", "输出格式不支持约束 minimum", false},
		{"localized format rejection", 400, "1210", "输出格式不支持 json_schema", true},
		{"unrelated parameter", 400, "1210", "temperature is unsupported", false},
		{"unknown code", 400, "9999", "response_format is unsupported", false},
		{"auth", 401, "1000", "authentication failed", false},
		{"balance", 429, "1113", "insufficient balance", false},
		{"rate limit", 429, "1302", "rate limited", false},
		{"availability", 503, "1200", "response_format service unavailable", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			err := &zhipuai.APIError{StatusCode: tc.status, Code: tc.code, Message: tc.message, RequestID: "", Header: nil, Cause: nil}
			if got := err.RejectsCapability("response_format"); got != tc.rejected {
				t.Fatalf("RejectsCapability=%t want=%t error=%v", got, tc.rejected, err)
			}
		})
	}
}
