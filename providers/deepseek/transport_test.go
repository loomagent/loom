package deepseek_test

import (
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/openai/openai-go/v4"

	"github.com/loomagent/loom"
	"github.com/loomagent/loom/providers/deepseek"
)

func TestSchemaRequestReachesUnknownModel(t *testing.T) {
	t.Parallel()

	for _, streaming := range []bool{false, true} {
		t.Run(strconv.FormatBool(streaming), func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				calls := 0
				server := httptest.NewTestServer(t, schemaRequestHandler(t, streaming, &calls))
				caps := loom.ReasoningProbeCapabilities(false)
				m, err := deepseek.New(deepseek.Config{APIKey: "test", BaseURL: "https://example.com" + "/v1", HTTPClient: server.Client(), ModelName: "deepseek-future", Capabilities: &caps, Retry: &loom.RetryConfig{Mode: loom.RetryModeDisabled, MaxRetries: 0, RateLimitMaxElapsed: 0, InitialBackoff: 0, MaxBackoff: 0, PerCallTimeout: 0, AttemptLimiter: nil, AttemptMeta: loom.AttemptMeta{ModelInfo: loom.ModelInfo{Ref: loom.ModelRef{InstanceID: "", SnapshotID: ""}, Provider: "", RequestModel: ""}, QuotaKey: "", QuotaLabel: "", Model: ""}}, Ref: loom.ModelRef{InstanceID: "", SnapshotID: ""}, RequestHeaders: nil})
				if err != nil {
					t.Fatal(err)
				}
				req := loom.ChatRequest{Messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("Use the response schema.")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}}, Reasoning: loom.Reasoning{Mode: loom.ReasoningModeEnabled, Effort: "future-effort"}, StructuredOutput: &loom.StructuredOutput{Mode: loom.StructuredOutputJSONSchema, Name: "future_contract", Schema: &loom.Schema{Type: "object", ID: "", Schema: "", Properties: nil, PropertyOrder: nil, Required: nil, AdditionalProperties: nil, Items: nil, AllOf: nil, Enum: nil, Const: nil, Format: "", Pattern: "", Minimum: nil, Maximum: nil, ExclusiveMinimum: nil, ExclusiveMaximum: nil, MinLength: nil, MaxLength: nil, MinItems: nil, MaxItems: nil, UniqueItems: false, Description: "", Examples: nil}, Description: ""}, Tools: nil, ToolChoice: nil, Temperature: nil, TopP: nil, MaxTokens: nil, Stop: nil, ResponseFormat: ""}
				if streaming {
					assertSchemaStream(t, m, req)
				} else {
					assertSchemaChat(t, m, req)
				}
				if calls != 1 {
					t.Fatalf("upstream calls=%d", calls)
				}
			})
		})
	}
}

// schemaRequestHandler counts calls, checks that the schema request reached the wire intact,
// and answers with a schema-shaped reply on the unary or streamed wire shape.
func schemaRequestHandler(t *testing.T, streaming bool, calls *int) http.Handler {
	t.Helper()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*calls++
		if !schemaRequestOnWire(t, r) {
			return
		}
		if streaming {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = fmt.Fprint(w, "data: {\"model\":\"deepseek-future\",\"choices\":[{\"delta\":{\"content\":\"{\\\"ok\\\":true}\"},\"finish_reason\":\"stop\"}]}\n\n")
			_, _ = fmt.Fprint(w, "data: {\"choices\":[],\"usage\":{\"total_tokens\":12,\"completion_tokens_details\":{\"reasoning_tokens\":0}}}\n\ndata: [DONE]\n\n")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"model":"deepseek-future","choices":[{"message":{"content":"{\"ok\":true}"},"finish_reason":"stop"}],"usage":{"total_tokens":12,"completion_tokens_details":{"reasoning_tokens":0}}}`)
	})
}

// schemaRequestOnWire reports every contract violation in the request and whether its body decoded.
func schemaRequestOnWire(t *testing.T, r *http.Request) bool {
	t.Helper()
	if r.URL.Path != "/v1/chat/completions" || r.Header.Get("Authorization") != "Bearer test" {
		t.Errorf("unexpected endpoint/auth: %s", r.URL.Path)
	}
	var body map[string]any
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		t.Error(err)
		return false
	}
	if unmarshalErr := jsonv2.Unmarshal(raw, &body); unmarshalErr != nil {
		t.Error(unmarshalErr)
		return false
	}
	if body["model"] != "deepseek-future" || body["reasoning_effort"] != "future-effort" {
		t.Errorf("model/effort changed: %v", body)
	}
	format := body["response_format"].(map[string]any)
	schema := format["json_schema"].(map[string]any)
	if format["type"] != "json_schema" || schema["strict"] != true || schema["name"] != "future_contract" || schema["schema"].(map[string]any)["type"] != "object" {
		t.Errorf("schema lost on wire: %v", format)
	}
	if _, exists := body["logprobs"]; exists {
		t.Error("invented logprobs parameter")
	}
	return true
}

func assertSchemaStream(t *testing.T, m loom.ChatModel, req loom.ChatRequest) {
	t.Helper()
	stream, streamErr := m.Stream(t.Context(), req)
	if streamErr != nil {
		t.Fatal(streamErr)
	}
	defer func() { _ = stream.Close() }()
	var content strings.Builder
	var usage *loom.Usage
	for {
		chunk, recvErr := stream.Recv()
		if errors.Is(recvErr, io.EOF) {
			break
		}
		if recvErr != nil {
			t.Fatal(recvErr)
		}
		content.WriteString(chunk.ContentDelta)
		if chunk.Usage != nil {
			usage = chunk.Usage
		}
	}
	if content.String() != `{"ok":true}` || usage == nil || !usage.ReasoningTokensKnown || usage.ReasoningTokens != 0 || usage.TotalTokens != 12 {
		t.Fatalf("content=%s usage=%+v", content.String(), usage)
	}
}

func assertSchemaChat(t *testing.T, m loom.ChatModel, req loom.ChatRequest) {
	t.Helper()
	out, chatErr := m.Chat(t.Context(), req)
	if chatErr != nil {
		t.Fatal(chatErr)
	}
	if out.Content != `{"ok":true}` || !out.Usage.ReasoningTokensKnown || out.Usage.ReasoningTokens != 0 || out.Usage.TotalTokens != 12 {
		t.Fatalf("response=%+v", out)
	}
}

func TestSchemaUpstreamErrorAndDeclaredBusinessGuard(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		calls := 0
		server := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			calls++
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Retry-After", "7")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = fmt.Fprint(w, `{"error":{"message":"This response_format type is unavailable now"}}`)
		}))
		req := loom.ChatRequest{Messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("JSON")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}}, Reasoning: loom.Reasoning{Mode: loom.ReasoningModeDisabled, Effort: ""}, StructuredOutput: &loom.StructuredOutput{Mode: loom.StructuredOutputJSONSchema, Name: "probe", Schema: &loom.Schema{Type: "object", ID: "", Schema: "", Properties: nil, PropertyOrder: nil, Required: nil, AdditionalProperties: nil, Items: nil, AllOf: nil, Enum: nil, Const: nil, Format: "", Pattern: "", Minimum: nil, Maximum: nil, ExclusiveMinimum: nil, ExclusiveMaximum: nil, MinLength: nil, MaxLength: nil, MinItems: nil, MaxItems: nil, UniqueItems: false, Description: "", Examples: nil}, Description: ""}, Tools: nil, ToolChoice: nil, Temperature: nil, TopP: nil, MaxTokens: nil, Stop: nil, ResponseFormat: ""}
		client := server.Client()
		m, err := deepseek.New(deepseek.Config{APIKey: "test", BaseURL: "https://example.com", HTTPClient: client, ModelName: "deepseek-flash", Retry: &loom.RetryConfig{Mode: loom.RetryModeDisabled, MaxRetries: 0, RateLimitMaxElapsed: 0, InitialBackoff: 0, MaxBackoff: 0, PerCallTimeout: 0, AttemptLimiter: nil, AttemptMeta: loom.AttemptMeta{ModelInfo: loom.ModelInfo{Ref: loom.ModelRef{InstanceID: "", SnapshotID: ""}, Provider: "", RequestModel: ""}, QuotaKey: "", QuotaLabel: "", Model: ""}}, Ref: loom.ModelRef{InstanceID: "", SnapshotID: ""}, RequestHeaders: nil, Capabilities: nil})
		if err != nil {
			t.Fatal(err)
		}
		_, err = m.Chat(t.Context(), req)
		var apiErr *openai.Error
		if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusBadRequest || apiErr.Response == nil || apiErr.Response.Header.Get("Retry-After") != "7" || errors.Is(err, loom.ErrUnsupportedCapability) {
			t.Fatalf("upstream error lost: %v", err)
		}
		// The same endpoint behind a model whose declaration excludes json_schema: the
		// declaration is enforced locally and nothing is sent.
		declared := loom.ModelCapabilities{StructuredOutput: loom.StructuredOutputJSONObject, Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}
		m, err = deepseek.New(deepseek.Config{APIKey: "test", BaseURL: "https://example.com", HTTPClient: client, ModelName: "deepseek-flash", Retry: &loom.RetryConfig{Mode: loom.RetryModeDisabled, MaxRetries: 0, RateLimitMaxElapsed: 0, InitialBackoff: 0, MaxBackoff: 0, PerCallTimeout: 0, AttemptLimiter: nil, AttemptMeta: loom.AttemptMeta{ModelInfo: loom.ModelInfo{Ref: loom.ModelRef{InstanceID: "", SnapshotID: ""}, Provider: "", RequestModel: ""}, QuotaKey: "", QuotaLabel: "", Model: ""}}, Capabilities: &declared, Ref: loom.ModelRef{InstanceID: "", SnapshotID: ""}, RequestHeaders: nil})
		if err != nil {
			t.Fatal(err)
		}
		_, err = m.Chat(t.Context(), req)
		var local *loom.RequestValidationError
		if !errors.As(err, &local) || calls != 1 {
			t.Fatalf("business declaration bypassed: calls=%d err=%v", calls, err)
		}
	})
}
