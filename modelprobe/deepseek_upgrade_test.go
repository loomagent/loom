package modelprobe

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
	"github.com/loomagent/loom/providers/deepseek"
)

func TestDeepSeekSchemaUpgradeBeyondDeclaredCapabilities(t *testing.T) {
	for _, behavior := range []string{"reject", "support", "ignore", "unavailable"} {
		t.Run(behavior, func(t *testing.T) {
			var schemaCalls atomic.Int32
			server := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
				if err := jsonv2.Unmarshal(raw, &req); err != nil {
					t.Error(err)
					return
				}
				content := `{"ok":true}`
				if req.ResponseFormat != nil && req.ResponseFormat.Type == "json_schema" {
					schemaCalls.Add(1)
					if len(req.ResponseFormat.JSONSchema) == 0 {
						t.Error("schema missing on wire")
					}
					switch behavior {
					case "reject":
						w.WriteHeader(400)
						fmt.Fprint(w, `{"error":{"message":"This response_format type is unavailable now"}}`)
						return
					case "unavailable":
						w.WriteHeader(503)
						fmt.Fprint(w, `{"error":{"message":"temporarily unavailable"}}`)
						return
					case "ignore":
						content = `{"wrong":"schema ignored"}`
					case "support":
						var format struct {
							Schema struct {
								Properties map[string]struct {
									Const any `json:"const"`
								} `json:"properties"`
							} `json:"schema"`
						}
						if err := jsonv2.Unmarshal(req.ResponseFormat.JSONSchema, &format); err != nil {
							t.Error(err)
							return
						}
						data, err := jsonv2.Marshal(map[string]any{"ok": true, "nonce": format.Schema.Properties["nonce"].Const})
						if err != nil {
							t.Error(err)
							return
						}
						content = string(data)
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
			}))
			defer server.Close()
			builder := BuilderFunc(func(_ context.Context, caps loom.ModelCapabilities) (loom.ChatModel, error) {
				return deepseek.New(deepseek.Config{APIKey: "test", BaseURL: "https://example.com", HTTPClient: server.Client(), ModelName: "deepseek-flash", Capabilities: &caps, Retry: &loom.RetryConfig{Mode: loom.RetryModeDisabled}})
			})
			declared := loom.ModelCapabilities{StructuredOutput: loom.StructuredOutputJSONObject, Reasoning: loom.ReasoningSupportToggleable, ReasoningEfforts: []loom.ReasoningEffort{loom.ReasoningEffortHigh}}
			report, err := Probe(t.Context(), builder, Options{
				DeclaredCapabilities: &declared,
				ErrorClassifier: func(err error) ErrorDisposition {
					var apiErr *openai.Error
					if errors.As(err, &apiErr) && apiErr.StatusCode == 400 && strings.Contains(apiErr.Message, "response_format") {
						return ErrorUnsupported
					}
					return ErrorInconclusive
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			if schemaCalls.Load() != 1 {
				t.Fatalf("schema probe calls=%d", schemaCalls.Load())
			}
			want, wantOutcome := loom.StructuredOutputJSONObject, OutcomeNegative
			switch behavior {
			case "support":
				want, wantOutcome = loom.StructuredOutputJSONSchema, OutcomePositive
			case "unavailable":
				want, wantOutcome = loom.StructuredOutputJSONObject, OutcomeError
			}
			if report.Observed.StructuredOutput != want || report.Coverage.StructuredOutput != (behavior != "unavailable") {
				t.Fatalf("observed=%+v coverage=%+v", report.Observed, report.Coverage)
			}
			foundDiff := false
			for _, d := range Compare(declared, report) {
				if d.Field == "structured_output" {
					foundDiff = d.Declared == "json_object" && d.Observed == "json_schema"
				}
			}
			if foundDiff != (behavior == "support") {
				t.Fatalf("upgrade diff=%+v", Compare(declared, report))
			}
			for _, check := range report.Checks {
				if check.Name == CheckStructuredJSONSchema && check.Outcome != wantOutcome {
					t.Fatalf("schema check=%+v", check)
				}
				if check.Name == CheckReasoningDisable && check.Outcome != OutcomePositive {
					t.Fatalf("explicit zero telemetry lost: %+v", check)
				}
			}
		})
	}
}
