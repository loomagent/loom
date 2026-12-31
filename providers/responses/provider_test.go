package responses_test

import (
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/loomagent/loom"
	"github.com/loomagent/loom/modelfactory"
	"github.com/loomagent/loom/providers/responses"
)

func noRetry() *loom.RetryConfig {
	return &loom.RetryConfig{
		Mode:                loom.RetryModeDisabled,
		MaxRetries:          -1,
		RateLimitMaxElapsed: 0,
		InitialBackoff:      0,
		MaxBackoff:          0,
		PerCallTimeout:      0,
		AttemptLimiter:      nil,
		AttemptMeta: loom.AttemptMeta{
			ModelInfo:  loom.ModelInfo{Ref: loom.ModelRef{InstanceID: "", SnapshotID: ""}, Provider: "", RequestModel: ""},
			QuotaKey:   "",
			QuotaLabel: "",
			Model:      "",
		},
	}
}

func textMsg(role loom.Role, text string) loom.Message {
	return loom.Message{
		Role:             role,
		Parts:            []loom.ContentPart{loom.TextPart(text)},
		ReasoningContent: "",
		ToolCalls:        nil,
		ReasoningDetails: nil,
		Name:             "",
		ToolCallID:       "",
	}
}

func newTestFactoryModel(t *testing.T, srv *httptest.Server) loom.ChatModel {
	t.Helper()
	caps := &loom.ModelCapabilities{
		StructuredOutput:               loom.StructuredOutputJSONSchema,
		Reasoning:                      loom.ReasoningSupportToggleable,
		ReasoningEfforts:               []loom.ReasoningEffort{loom.ReasoningEffortLow, loom.ReasoningEffortHigh},
		ReasoningEffortsUnconfirmed:    false,
		OfficialDefaultReasoningEffort: loom.ReasoningEffortHigh,
		MaxOutputTokens:                8192,
		MaxContextTokens:               128000,
		Vision:                         true,
	}
	model, err := modelfactory.Build(modelfactory.Config{
		Ref:            loom.ModelRef{InstanceID: "hub:volcengine", SnapshotID: "snap1"},
		Provider:       modelfactory.ProviderResponses,
		APIKey:         "sk-magpie-test",
		Model:          "volcengine/deepseek-v4-1-flash-261214",
		BaseURL:        "https://example.com/v1",
		Retry:          noRetry(),
		Capabilities:   caps,
		HTTPClient:     srv.Client(),
		RequestHeaders: nil,
		AttemptLimiter: nil,
		QuotaKey:       "",
		QuotaLabel:     "",
	})
	if err != nil {
		t.Fatalf("modelfactory.Build: %v", err)
	}
	return model
}

func assertCapturedReasoning(t *testing.T, captured map[string]any, wantEffort string) {
	t.Helper()
	if storeVal, ok := captured["store"].(bool); !ok || storeVal {
		t.Fatalf("store = %#v, want false", captured["store"])
	}
	if rMap, ok := captured["reasoning"].(map[string]any); !ok || rMap["effort"] != wantEffort {
		t.Fatalf("reasoning = %#v, want effort=%s", captured["reasoning"], wantEffort)
	}
}

func assertInputHasTypes(t *testing.T, captured map[string]any, wantTypes ...string) {
	t.Helper()
	inputSlice, ok := captured["input"].([]any)
	if !ok {
		t.Fatalf("input = %#v, want array", captured["input"])
	}
	seen := map[string]bool{}
	for _, rawItem := range inputSlice {
		if m, isMap := rawItem.(map[string]any); isMap {
			if typ, hasType := m["type"].(string); hasType {
				seen[typ] = true
			}
		}
	}
	for _, want := range wantTypes {
		if !seen[want] {
			t.Fatalf("missing input item type %q (seen: %v)", want, seen)
		}
	}
}

func assertTurn1Response(t *testing.T, resp *loom.ChatResponse) {
	t.Helper()
	if resp.FinishReason != loom.FinishReasonToolCalls {
		t.Fatalf("FinishReason = %q, want tool_calls", resp.FinishReason)
	}
	if resp.ReasoningContent != "step 1" {
		t.Fatalf("ReasoningContent = %q", resp.ReasoningContent)
	}
	if len(resp.ToolCalls) != 1 || resp.ToolCalls[0].ID != "call_1" || resp.ToolCalls[0].Name != "get_weather" {
		t.Fatalf("ToolCalls = %+v", resp.ToolCalls)
	}
	if resp.Usage.PromptTokens != 120 || resp.Usage.CachedTokens != 40 || resp.Usage.ReasoningTokens != 12 || !resp.Usage.ReasoningTokensKnown {
		t.Fatalf("Usage = %+v", resp.Usage)
	}
	if len(resp.ReasoningDetails) == 0 {
		t.Fatal("expected non-empty ReasoningDetails for multi-turn replay")
	}
}

func TestChatSerializationAndMultiTurnReplay(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		var captured map[string]any
		var capturedAuth string
		srv := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/v1/responses" {
				http.Error(w, "unexpected path: "+r.URL.Path, http.StatusNotFound)
				return
			}
			capturedAuth = r.Header.Get("Authorization")
			body, _ := io.ReadAll(r.Body)
			_ = jsonv2.Unmarshal(body, &captured)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
			"id":"resp_1","object":"response","status":"completed",
			"model":"volcengine/deepseek-v4-1-flash-261214",
			"output":[
				{"id":"rs_1","type":"reasoning","content":[{"type":"reasoning_text","text":"step 1"}],"summary":[],"encrypted_content":"enc_abc"},
				{"id":"fc_1","type":"function_call","call_id":"call_1","name":"get_weather","arguments":"{\"city\":\"Hangzhou\"}"}
			],
			"usage":{"input_tokens":120,"input_tokens_details":{"cached_tokens":40},"output_tokens":35,"output_tokens_details":{"reasoning_tokens":12},"total_tokens":155}
		}`))
		}))

		model := newTestFactoryModel(t, srv)
		if got := model.Name(); got != "responses/volcengine/deepseek-v4-1-flash-261214" {
			t.Fatalf("Name() = %q", got)
		}

		maxTok := 512
		userWithImg := textMsg(loom.RoleUser, "weather?")
		userWithImg.Parts = append(userWithImg.Parts, loom.ImagePart("https://example.com/a.png", "low"))
		resp, err := model.Chat(t.Context(), loom.ChatRequest{
			Messages:         []loom.Message{textMsg(loom.RoleSystem, "be concise"), userWithImg},
			Tools:            []loom.ToolInfo{{Name: "get_weather", Description: "weather lookup", Parameters: nil, Billable: false, EndsToolPhase: false}},
			ToolChoice:       &loom.ToolChoice{Mode: loom.ToolChoiceAuto, Name: ""},
			MaxTokens:        &maxTok,
			Reasoning:        loom.Reasoning{Mode: loom.ReasoningModeEnabled, Effort: loom.ReasoningEffortHigh},
			StructuredOutput: &loom.StructuredOutput{Mode: loom.StructuredOutputJSONObject, Name: "", Description: "", Schema: nil},
			Temperature:      nil,
			TopP:             nil,
			Stop:             nil,
			ResponseFormat:   loom.ResponseFormatDefault,
		})
		if err != nil {
			t.Fatalf("Chat: %v", err)
		}
		if capturedAuth != "Bearer sk-magpie-test" {
			t.Fatalf("auth = %q", capturedAuth)
		}
		assertCapturedReasoning(t, captured, "high")
		assertTurn1Response(t, resp)

		toolMsg := textMsg(loom.RoleTool, `{"temp":18}`)
		toolMsg.ToolCallID = "call_1"
		assistantReplay := loom.Message{
			Role:             loom.RoleAssistant,
			Parts:            nil,
			ReasoningContent: resp.ReasoningContent,
			ToolCalls:        resp.ToolCalls,
			ReasoningDetails: resp.ReasoningDetails,
			Name:             "",
			ToolCallID:       "",
		}
		_, err = model.Chat(t.Context(), loom.ChatRequest{
			Messages:         []loom.Message{textMsg(loom.RoleUser, "weather?"), assistantReplay, toolMsg},
			Reasoning:        loom.Reasoning{Mode: loom.ReasoningModeDisabled, Effort: loom.ReasoningEffortDefault},
			Tools:            nil,
			ToolChoice:       nil,
			Temperature:      nil,
			TopP:             nil,
			MaxTokens:        nil,
			Stop:             nil,
			ResponseFormat:   loom.ResponseFormatDefault,
			StructuredOutput: nil,
		})
		if err != nil {
			t.Fatalf("Turn 2 Chat: %v", err)
		}
		assertCapturedReasoning(t, captured, "none")
		assertInputHasTypes(t, captured, "reasoning", "function_call", "function_call_output")
	})
}

type streamSummary struct {
	content   string
	reasoning string
	details   []jsontext.Value
	usage     *loom.Usage
	finish    loom.FinishReason
}

func drainStream(t *testing.T, s loom.Stream) streamSummary {
	t.Helper()
	var content, reasoning strings.Builder
	var out streamSummary
	for {
		ch, recvErr := s.Recv()
		if errors.Is(recvErr, io.EOF) {
			out.content = content.String()
			out.reasoning = reasoning.String()
			return out
		}
		if recvErr != nil {
			t.Fatalf("Recv: %v", recvErr)
		}
		content.WriteString(ch.ContentDelta)
		reasoning.WriteString(ch.ReasoningContentDelta)
		if len(ch.ReasoningDetails) > 0 {
			var elems []jsontext.Value
			if uErr := jsonv2.Unmarshal(ch.ReasoningDetails, &elems); uErr == nil {
				out.details = append(out.details, elems...)
			}
		}
		if ch.Usage != nil {
			out.usage = ch.Usage
		}
		if ch.FinishReason != "" {
			out.finish = ch.FinishReason
		}
	}
}

func TestStreamHandlesBothReasoningDeltaVariantsAndDetails(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		ssePayload := strings.Join([]string{
			`event: response.created`,
			`data: {"type":"response.created","response":{"id":"resp_s1","status":"in_progress"}}`,
			``,
			`event: response.reasoning_text.delta`,
			`data: {"type":"response.reasoning_text.delta","delta":"think-raw "}`,
			``,
			`event: response.reasoning_summary_text.delta`,
			`data: {"type":"response.reasoning_summary_text.delta","delta":"think-sum"}`,
			``,
			`event: response.output_item.done`,
			`data: {"type":"response.output_item.done","output_index":0,"item":{"id":"rs_s1","type":"reasoning","summary":[{"type":"summary_text","text":"think-sum"}],"encrypted_content":"enc_xyz"}}`,
			``,
			`event: response.output_text.delta`,
			`data: {"type":"response.output_text.delta","delta":"Hello "}`,
			``,
			`event: response.output_text.delta`,
			`data: {"type":"response.output_text.delta","delta":"world"}`,
			``,
			`event: response.completed`,
			`data: {"type":"response.completed","response":{"id":"resp_s1","status":"completed","model":"zhipu/glm-5.3-flash","usage":{"input_tokens":50,"input_tokens_details":{"cached_tokens":10},"output_tokens":20,"output_tokens_details":{"reasoning_tokens":8},"total_tokens":70}}}`,
			``,
			``,
		}, "\n")

		srv := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte(ssePayload))
		}))

		model, err := responses.New(responses.Config{
			Ref:            loom.ModelRef{InstanceID: "", SnapshotID: ""},
			APIKey:         "sk-stream-test",
			ModelName:      "zhipu/glm-5.3-flash",
			BaseURL:        "https://example.com/v1",
			Retry:          noRetry(),
			HTTPClient:     srv.Client(),
			RequestHeaders: nil,
			Capabilities:   nil,
		})
		if err != nil {
			t.Fatalf("responses.New: %v", err)
		}

		stream, err := model.Stream(t.Context(), loom.ChatRequest{
			Messages:         []loom.Message{textMsg(loom.RoleUser, "hi")},
			Reasoning:        loom.Reasoning{Mode: loom.ReasoningModeEnabled, Effort: loom.ReasoningEffortLow},
			Tools:            nil,
			ToolChoice:       nil,
			Temperature:      nil,
			TopP:             nil,
			MaxTokens:        nil,
			Stop:             nil,
			ResponseFormat:   loom.ResponseFormatDefault,
			StructuredOutput: nil,
		})
		if err != nil {
			t.Fatalf("Stream: %v", err)
		}
		defer stream.Close()

		got := drainStream(t, stream)
		if got.content != "Hello world" || got.reasoning != "think-raw think-sum" || len(got.details) != 1 || got.finish != loom.FinishReasonStop {
			t.Fatalf("stream summary mismatch: %+v", got)
		}
		if got.usage == nil || got.usage.PromptTokens != 50 || got.usage.CachedTokens != 10 || got.usage.ReasoningTokens != 8 {
			t.Fatalf("usage = %+v", got.usage)
		}
	})
}
