package modelprobe_test

import (
	"context"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/openai/openai-go/v4"

	"github.com/loomagent/loom"
	"github.com/loomagent/loom/modelprobe"
	"github.com/loomagent/loom/providers/deepseek"
)

func TestDeepSeekSchemaUpgradeBeyondDeclaredCapabilities(t *testing.T) {
	t.Parallel()

	for _, behavior := range []string{"reject", "support", "ignore", "unavailable"} {
		t.Run(behavior, func(t *testing.T) {
			t.Parallel()
			checkDeepSeekSchemaUpgrade(t, behavior)
		})
	}
}

// checkDeepSeekSchemaUpgrade probes a fake DeepSeek endpoint whose json_schema
// handling follows behavior and asserts the observed structured output.
func checkDeepSeekSchemaUpgrade(t *testing.T, behavior string) {
	t.Helper()
	var schemaCalls atomic.Int32
	server := httptest.NewTestServer(t, deepSeekUpgradeHandler(t, behavior, &schemaCalls))
	defer server.Close()
	builder := modelprobe.BuilderFunc(func(_ context.Context, caps loom.ModelCapabilities) (loom.ChatModel, error) {
		return deepseek.New(deepseek.Config{APIKey: "test", BaseURL: "https://example.com", HTTPClient: server.Client(), ModelName: "deepseek-flash", Capabilities: &caps, Retry: &loom.RetryConfig{Mode: loom.RetryModeDisabled, MaxRetries: 0, RateLimitMaxElapsed: 0, InitialBackoff: 0, MaxBackoff: 0, PerCallTimeout: 0, AttemptLimiter: nil, AttemptMeta: loom.AttemptMeta{ModelInfo: loom.ModelInfo{Ref: loom.ModelRef{InstanceID: "", SnapshotID: ""}, Provider: "", RequestModel: ""}, QuotaKey: "", QuotaLabel: "", Model: ""}}, Ref: loom.ModelRef{InstanceID: "", SnapshotID: ""}, RequestHeaders: nil})
	})
	declared := loom.ModelCapabilities{StructuredOutput: loom.StructuredOutputJSONObject, Reasoning: loom.ReasoningSupportToggleable, ReasoningEfforts: []loom.ReasoningEffort{loom.ReasoningEffortHigh}, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}
	report, err := modelprobe.Probe(t.Context(), builder, modelprobe.Options{
		DeclaredCapabilities:  &declared,
		ErrorClassifier:       classifyDeepSeekResponseFormatError,
		TargetRef:             nil,
		PerCallTimeout:        0,
		DeclarationSource:     "",
		DeclarationSourceURLs: nil,
		ReasoningEfforts:      nil,
	})
	if err != nil {
		t.Fatal(err)
	}
	if schemaCalls.Load() != 1 {
		t.Fatalf("schema probe calls=%d", schemaCalls.Load())
	}
	want, wantOutcome := loom.StructuredOutputJSONObject, modelprobe.OutcomeNegative
	switch behavior {
	case "support":
		want, wantOutcome = loom.StructuredOutputJSONSchema, modelprobe.OutcomePositive
	case "unavailable":
		want, wantOutcome = loom.StructuredOutputJSONObject, modelprobe.OutcomeError
	}
	if report.Observed.StructuredOutput != want || report.Coverage.StructuredOutput != (behavior != "unavailable") {
		t.Fatalf("observed=%+v coverage=%+v", report.Observed, report.Coverage)
	}
	if structuredUpgradeReported(declared, report) != (behavior == "support") {
		t.Fatalf("upgrade diff=%+v", modelprobe.Compare(declared, report))
	}
	for _, check := range report.Checks {
		if check.Name == modelprobe.CheckStructuredJSONSchema && check.Outcome != wantOutcome {
			t.Fatalf("schema check=%+v", check)
		}
		if check.Name == modelprobe.CheckReasoningDisable && check.Outcome != modelprobe.OutcomePositive {
			t.Fatalf("explicit zero telemetry lost: %+v", check)
		}
	}
}

// classifyDeepSeekResponseFormatError treats HTTP 400 response_format errors
// as unsupported and everything else as inconclusive.
func classifyDeepSeekResponseFormatError(err error) modelprobe.ErrorDisposition {
	var apiErr *openai.Error
	if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusBadRequest && strings.Contains(apiErr.Message, "response_format") {
		return modelprobe.ErrorUnsupported
	}
	return modelprobe.ErrorInconclusive
}

// deepSeekUpgradeHandler fakes the DeepSeek chat endpoint, answering
// json_schema requests per behavior and reporting reasoning telemetry unless
// thinking is disabled.
func deepSeekUpgradeHandler(t *testing.T, behavior string, schemaCalls *atomic.Int32) http.HandlerFunc {
	t.Helper()
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		var req struct {
			Thinking *struct {
				Type string `json:"type"`
			} `json:"thinking"`
			ResponseFormat *struct {
				Type       string         `json:"type"`
				JSONSchema jsontext.Value `json:"json_schema"`
			} `json:"response_format"`
		}
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		if unmarshalErr := jsonv2.Unmarshal(raw, &req); unmarshalErr != nil {
			t.Error(unmarshalErr)
			return
		}
		content := `{"ok":true}`
		if req.ResponseFormat != nil && req.ResponseFormat.Type == "json_schema" {
			schemaCalls.Add(1)
			var done bool
			content, done = deepSeekSchemaContent(t, w, behavior, req.ResponseFormat.JSONSchema)
			if done {
				return
			}
		}
		reasoning, tokens := "baseline", 3
		if req.Thinking != nil && req.Thinking.Type == "disabled" {
			reasoning, tokens = "", 0
		}
		data, err := jsonv2.Marshal(map[string]any{
			"model":   "deepseek-flash",
			"choices": []any{map[string]any{"finish_reason": "stop", "message": map[string]any{"content": content, "reasoning_content": reasoning}}},
			"usage":   map[string]any{"completion_tokens_details": map[string]any{"reasoning_tokens": tokens}},
		})
		if err != nil {
			t.Error(err)
			return
		}
		_, _ = w.Write(data)
	}
}

// deepSeekSchemaContent returns the content answering a json_schema request
// per behavior. done reports that the response has already been written (or
// abandoned) and the handler must return.
func deepSeekSchemaContent(t *testing.T, w http.ResponseWriter, behavior string, jsonSchema jsontext.Value) (string, bool) {
	t.Helper()
	if len(jsonSchema) == 0 {
		t.Error("schema missing on wire")
	}
	switch behavior {
	case "reject":
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprint(w, `{"error":{"message":"This response_format type is unavailable now"}}`)
		return "", true
	case "unavailable":
		w.WriteHeader(http.StatusServiceUnavailable)
		fmt.Fprint(w, `{"error":{"message":"temporarily unavailable"}}`)
		return "", true
	case "ignore":
		return `{"wrong":"schema ignored"}`, false
	case "support":
		var format struct {
			Schema struct {
				Properties map[string]struct {
					Const any `json:"const"`
				} `json:"properties"`
			} `json:"schema"`
		}
		if unmarshalErr := jsonv2.Unmarshal(jsonSchema, &format); unmarshalErr != nil {
			t.Error(unmarshalErr)
			return "", true
		}
		data, marshalErr := jsonv2.Marshal(map[string]any{"ok": true, "nonce": format.Schema.Properties["nonce"].Const})
		if marshalErr != nil {
			t.Error(marshalErr)
			return "", true
		}
		return string(data), false
	}
	return `{"ok":true}`, false
}
