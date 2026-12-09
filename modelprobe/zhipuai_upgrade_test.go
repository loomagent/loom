package modelprobe_test

import (
	"context"
	json "encoding/json/v2"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/loomagent/loom"
	"github.com/loomagent/loom/modelprobe"
	"github.com/loomagent/loom/providers/zhipuai"
)

type zhipuUpgradeCase struct {
	name          string
	status        int
	code, message string
	outcome       modelprobe.Outcome
}

type zhipuUpgradeRequest struct {
	Model    string `json:"model"`
	Messages []struct {
		Content string `json:"content"`
	} `json:"messages"`
	ResponseFormat *struct {
		Type       string `json:"type"`
		JSONSchema struct {
			Name   string       `json:"name"`
			Strict bool         `json:"strict"`
			Schema *loom.Schema `json:"schema"`
		} `json:"json_schema"`
	} `json:"response_format"`
}

func TestZhipuSchemaUpgradeBeyondDeclaredCapabilities(t *testing.T) {
	t.Parallel()

	for _, tc := range []zhipuUpgradeCase{
		{name: "support", outcome: modelprobe.OutcomePositive, status: 0, code: "", message: ""},
		{name: "ignore", outcome: modelprobe.OutcomeNegative, status: 0, code: "", message: ""},
		{name: "truncated", outcome: modelprobe.OutcomeError, status: 0, code: "", message: ""},
		{name: "abnormal finish", outcome: modelprobe.OutcomeError, status: 0, code: "", message: ""},
		{name: "reject", status: 400, code: "1210", message: "response_format json_schema is unsupported", outcome: modelprobe.OutcomeNegative},
		{name: "unavailable format", status: 400, code: "1210", message: "This response_format type is unavailable now", outcome: modelprobe.OutcomeNegative},
		{name: "invalid schema", status: 400, code: "1210", message: "response_format.json_schema.schema is invalid: missing required property", outcome: modelprobe.OutcomeError},
		{name: "unsupported schema keyword", status: 400, code: "1210", message: "response_format.json_schema.schema: unsupported keyword const", outcome: modelprobe.OutcomeError},
		{name: "unsupported schema constraint", status: 400, code: "1210", message: "response_format: unsupported schema constraint minimum", outcome: modelprobe.OutcomeError},
		{name: "ordinary parameter", status: 400, code: "1210", message: "temperature is unsupported", outcome: modelprobe.OutcomeError},
		{name: "model missing", status: 400, code: "1211", message: "model does not exist", outcome: modelprobe.OutcomeError},
		{name: "unauthorized", status: 401, code: "1000", message: "authentication failed", outcome: modelprobe.OutcomeError},
		{name: "forbidden", status: 403, code: "1003", message: "permission denied", outcome: modelprobe.OutcomeError},
		{name: "balance", status: 429, code: "1113", message: "insufficient balance", outcome: modelprobe.OutcomeError},
		{name: "rate limit", status: 429, code: "1302", message: "rate limited", outcome: modelprobe.OutcomeError},
		{name: "service unavailable", status: 503, code: "1200", message: "unavailable", outcome: modelprobe.OutcomeError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			checkZhipuSchemaUpgrade(t, tc)
		})
	}
}

// checkZhipuSchemaUpgrade probes a fake Zhipu endpoint behaving as tc
// describes and asserts the resulting schema evidence and comparison.
func checkZhipuSchemaUpgrade(t *testing.T, tc zhipuUpgradeCase) {
	t.Helper()
	var schemaCalls, objectCalls atomic.Int32
	server := httptest.NewTestServer(t, zhipuUpgradeHandler(t, tc, &schemaCalls, &objectCalls))
	defer server.Close()
	declared := loom.ModelCapabilities{StructuredOutput: loom.StructuredOutputJSONObject, Reasoning: loom.ReasoningSupportAlwaysOn, ReasoningEfforts: []loom.ReasoningEffort{"low"}, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}
	builder := modelprobe.BuilderFunc(func(_ context.Context, caps loom.ModelCapabilities) (loom.ChatModel, error) {
		if caps.StructuredOutput != "" {
			t.Fatalf("business structured gate leaked into probe: %+v", caps)
		}
		return newZhipuTestModel(server, caps)
	})
	report, err := modelprobe.Probe(t.Context(), builder, modelprobe.Options{DeclaredCapabilities: &declared, TargetRef: nil, PerCallTimeout: 0, DeclarationSource: "", DeclarationSourceURLs: nil, ReasoningEfforts: nil, ErrorClassifier: nil})
	if err != nil {
		t.Fatal(err)
	}
	if declared.StructuredOutput != loom.StructuredOutputJSONObject || objectCalls.Load() != 1 || schemaCalls.Load() != 1 {
		t.Fatalf("declaration=%+v object=%d schema=%d", declared, objectCalls.Load(), schemaCalls.Load())
	}
	object, schema := report.Checks[len(report.Checks)-2], report.Checks[len(report.Checks)-1]
	if object.Outcome != modelprobe.OutcomePositive || schema.Outcome != tc.outcome {
		t.Fatalf("object=%+v schema=%+v", object, schema)
	}
	want := loom.StructuredOutputJSONObject
	if tc.outcome == modelprobe.OutcomePositive {
		want = loom.StructuredOutputJSONSchema
	}
	if report.Observed.StructuredOutput != want || report.Coverage.StructuredOutput != (tc.outcome != modelprobe.OutcomeError) {
		t.Fatalf("report=%+v", report)
	}
	if tc.status != 0 && schema.Evidence.Acceptance == "local_rejected" {
		t.Fatalf("server rejection reported as local: %+v", schema)
	}
	if tc.name == "support" && schema.Evidence.ResponseModel != "glm-response-version" {
		t.Fatalf("response model lost: %+v", schema)
	}
	if structuredUpgradeReported(declared, report) != (tc.name == "support") {
		t.Fatalf("unexpected capability comparison: %+v", modelprobe.Compare(declared, report))
	}
}

// structuredUpgradeReported reports whether the last structured_output
// mismatch between declared and report is a json_object to json_schema upgrade.
func structuredUpgradeReported(declared loom.ModelCapabilities, report modelprobe.Report) bool {
	upgrade := false
	for _, mismatch := range modelprobe.Compare(declared, report) {
		if mismatch.Field == "structured_output" {
			upgrade = mismatch.Declared == "json_object" && mismatch.Observed == "json_schema"
		}
	}
	return upgrade
}

// newZhipuTestModel builds a retry-free Zhipu client that talks to server.
func newZhipuTestModel(server *httptest.Server, caps loom.ModelCapabilities) (loom.ChatModel, error) {
	return zhipuai.New(zhipuai.Config{APIKey: "test", ModelName: "glm-5.3", BaseURL: "https://example.com", HTTPClient: server.Client(), Capabilities: &caps, Retry: &loom.RetryConfig{Mode: loom.RetryModeDisabled, MaxRetries: 0, RateLimitMaxElapsed: 0, InitialBackoff: 0, MaxBackoff: 0, PerCallTimeout: 0, AttemptLimiter: nil, AttemptMeta: loom.AttemptMeta{ModelInfo: loom.ModelInfo{Ref: loom.ModelRef{InstanceID: "", SnapshotID: ""}, Provider: "", RequestModel: ""}, QuotaKey: "", QuotaLabel: "", Model: ""}}, Ref: loom.ModelRef{InstanceID: "", SnapshotID: ""}, RequestHeaders: nil})
}

// zhipuUpgradeHandler fakes the Zhipu chat endpoint, answering json_schema
// requests according to tc and counting structured requests per format.
func zhipuUpgradeHandler(t *testing.T, tc zhipuUpgradeCase, schemaCalls, objectCalls *atomic.Int32) http.HandlerFunc {
	t.Helper()
	return func(w http.ResponseWriter, r *http.Request) {
		var req zhipuUpgradeRequest
		if err := json.UnmarshalRead(r.Body, &req); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if r.URL.Path != "/chat/completions" || req.Model != "glm-5.3" {
			t.Errorf("path=%s model=%s", r.URL.Path, req.Model)
		}
		content, finish := `{"ok":true}`, "stop"
		if req.ResponseFormat != nil {
			switch req.ResponseFormat.Type {
			case "json_object":
				objectCalls.Add(1)
			case "json_schema":
				schemaCalls.Add(1)
				var done bool
				content, finish, done = zhipuSchemaAnswer(t, w, tc, req)
				if done {
					return
				}
			default:
				t.Errorf("unexpected response_format=%s", req.ResponseFormat.Type)
			}
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"model":"glm-response-version","choices":[{"index":0,"finish_reason":%q,"message":{"role":"assistant","content":%q,"reasoning_content":"observed reasoning"}}],"usage":{"completion_tokens_details":{"reasoning_tokens":4}}}`, finish, content)
	}
}

// zhipuSchemaAnswer validates a json_schema request and returns the content
// and finish reason to answer with. done reports that the response has
// already been written (or abandoned) and the handler must return.
func zhipuSchemaAnswer(t *testing.T, w http.ResponseWriter, tc zhipuUpgradeCase, req zhipuUpgradeRequest) (string, string, bool) {
	t.Helper()
	nonce, ok := zhipuWireNonce(t, req)
	if !ok {
		w.WriteHeader(http.StatusBadRequest)
		return "", "", true
	}
	if tc.status != 0 {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(tc.status)
		fmt.Fprintf(w, `{"error":{"code":%q,"message":%q}}`, tc.code, tc.message)
		return "", "", true
	}
	content, finish := `{"ok":true}`, "stop"
	switch tc.name {
	case "support":
		data, err := json.Marshal(map[string]any{"ok": true, "nonce": nonce})
		if err != nil {
			t.Error(err)
			return "", "", true
		}
		content = string(data)
	case "truncated":
		content, finish = `{`, "length"
	case "abnormal finish":
		finish = "network_error"
	}
	return content, finish, false
}

// zhipuWireNonce checks the json_schema request carries a complete strict
// schema with a randomized nonce constraint that is absent from the prompt,
// and returns that nonce. ok is false when the request is unusable.
func zhipuWireNonce(t *testing.T, req zhipuUpgradeRequest) (string, bool) {
	t.Helper()
	format := req.ResponseFormat.JSONSchema
	if format.Schema == nil || !format.Strict || format.Name != "loom_model_probe" {
		t.Error("incomplete schema on wire")
		return "", false
	}
	property, ok := format.Schema.Properties["nonce"]
	if !ok || property.Const == nil {
		t.Error("missing randomized constraint")
		return "", false
	}
	var nonce string
	if err := json.Unmarshal(property.Const, &nonce); err != nil {
		t.Errorf("decode nonce: %v", err)
		return "", false
	}
	for _, message := range req.Messages {
		if strings.Contains(message.Content, nonce) {
			t.Error("constraint copied to prompt")
		}
	}
	return nonce, true
}

type zhipuUpstreamCase struct {
	name          string
	objectContent string
	objectStatus  int
	objectOutcome modelprobe.Outcome
	observed      loom.StructuredOutputMode
}

func TestZhipuUpstreamFailurePreservesPriorStructuredEvidence(t *testing.T) {
	t.Parallel()

	for _, tc := range []zhipuUpstreamCase{
		{"prior success", `{"ok":true}`, 200, modelprobe.OutcomePositive, loom.StructuredOutputJSONObject},
		{"prior confirmed failure", `[]`, 200, modelprobe.OutcomeNegative, loom.StructuredOutputUnsupported},
		{"both unavailable", "", 503, modelprobe.OutcomeError, loom.StructuredOutputUnsupported},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			checkZhipuUpstreamFailure(t, tc)
		})
	}
}

// checkZhipuUpstreamFailure probes a Zhipu endpoint whose json_schema call
// fails upstream and asserts earlier structured evidence survives a JSON
// roundtrip without inferring a capability profile.
func checkZhipuUpstreamFailure(t *testing.T, tc zhipuUpstreamCase) {
	t.Helper()
	var objectCalls, schemaCalls atomic.Int32
	server := httptest.NewTestServer(t, zhipuUpstreamHandler(t, tc, &objectCalls, &schemaCalls))
	defer server.Close()
	builder := modelprobe.BuilderFunc(func(_ context.Context, caps loom.ModelCapabilities) (loom.ChatModel, error) {
		return newZhipuTestModel(server, caps)
	})
	declared := loom.ModelCapabilities{StructuredOutput: loom.StructuredOutputJSONSchema, Reasoning: loom.ReasoningSupportAlwaysOn, ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}
	// Upstream errors belong to their checks. Probe can finish the audit
	// with inconclusive checks without returning a context/run error.
	report, err := modelprobe.Probe(t.Context(), builder, modelprobe.Options{DeclaredCapabilities: &declared, ErrorClassifier: func(error) modelprobe.ErrorDisposition { return modelprobe.ErrorUnsupported }, TargetRef: nil, PerCallTimeout: 0, DeclarationSource: "", DeclarationSourceURLs: nil, ReasoningEfforts: nil})
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Checks) != 5 || objectCalls.Load() != 1 || schemaCalls.Load() != 1 {
		t.Fatalf("report=%+v object=%d schema=%d", report, objectCalls.Load(), schemaCalls.Load())
	}
	// Serialization must preserve earlier positive/negative evidence as
	// well as the later HTTP failure, with no fabricated complete profile.
	data, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	var stored modelprobe.Report
	if unmarshalErr := json.Unmarshal(data, &stored); unmarshalErr != nil {
		t.Fatal(unmarshalErr)
	}
	object, schema := stored.Checks[3], stored.Checks[4]
	if object.Outcome != tc.objectOutcome || schema.Outcome != modelprobe.OutcomeError || schema.Evidence.Acceptance != "unknown" || !strings.Contains(schema.Evidence.Error, "HTTP 503") {
		t.Fatalf("object=%+v schema=%+v", object, schema)
	}
	if stored.Observed.StructuredOutput != tc.observed || stored.Coverage.StructuredOutput || stored.Observed.StructuredOutput == loom.StructuredOutputNone {
		t.Fatalf("unavailable checks inferred a capability profile: %+v", stored)
	}
	if len(modelprobe.Compare(declared, stored)) != 0 {
		t.Fatalf("incomplete profile generated downgrade: %+v", modelprobe.Compare(declared, stored))
	}
	if tc.objectStatus == 200 && (object.Evidence.Acceptance != "accepted" || object.Evidence.ResponsePreview != tc.objectContent || object.Evidence.FinishReason != loom.FinishReasonStop) {
		t.Fatalf("prior evidence lost: %+v", object)
	}
}

// zhipuUpstreamHandler fakes the Zhipu chat endpoint: json_object requests are
// answered per tc and json_schema requests always fail with HTTP 503.
func zhipuUpstreamHandler(t *testing.T, tc zhipuUpstreamCase, objectCalls, schemaCalls *atomic.Int32) http.HandlerFunc {
	t.Helper()
	return func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ResponseFormat struct {
				Type string `json:"type"`
			} `json:"response_format"`
		}
		if err := json.UnmarshalRead(r.Body, &req); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		content, status := "reasoned answer", 200
		switch req.ResponseFormat.Type {
		case "json_object":
			objectCalls.Add(1)
			content, status = tc.objectContent, tc.objectStatus
		case "json_schema":
			schemaCalls.Add(1)
			status = 503
		case "":
		default:
			t.Errorf("unexpected response format %s", req.ResponseFormat.Type)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if status == 503 {
			w.WriteHeader(status)
			fmt.Fprint(w, `{"error":{"code":"1200","message":"temporarily unavailable"}}`)
			return
		}
		fmt.Fprintf(w, `{"model":"glm-response-version","choices":[{"finish_reason":"stop","message":{"role":"assistant","content":%q,"reasoning_content":"observed reasoning"}}]}`, content)
	}
}
