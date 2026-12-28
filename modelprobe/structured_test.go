package modelprobe_test

import (
	"context"
	json "encoding/json/v2"
	"errors"
	"strings"
	"testing"

	"github.com/loomagent/loom"
	"github.com/loomagent/loom/modelprobe"
)

func validStructuredResponse(t *testing.T, req loom.ChatRequest) string {
	t.Helper()
	if req.StructuredOutput == nil {
		return `{"ok":true}`
	}
	var nonce string
	if err := json.Unmarshal(req.StructuredOutput.Schema.Properties["nonce"].Const, &nonce); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(map[string]any{"ok": true, "nonce": nonce})
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestStructuredProbeSchemaOnlyRandomConstraints(t *testing.T) {
	t.Parallel()

	var nonces []string
	answer := nonceRecordingAnswer(t, &nonces)
	for range 2 {
		object, schema, err := probeStructuredChecks(t, answer)
		if err != nil || object.Outcome != modelprobe.OutcomePositive || schema.Outcome != modelprobe.OutcomePositive {
			t.Fatalf("object=%+v schema=%+v error=%v", object, schema, err)
		}
		assertStoredSchemaEvidence(t, schema)
	}
	if len(nonces) != 2 || nonces[0] == nonces[1] {
		t.Fatalf("constraints reused: %v", nonces)
	}
}

// nonceRecordingAnswer answers structured requests with valid JSON, checking
// each schema nonce is strong and absent from the prompt, and records it.
func nonceRecordingAnswer(t *testing.T, nonces *[]string) func(loom.ChatRequest) (*loom.ChatResponse, error) {
	t.Helper()
	return func(req loom.ChatRequest) (*loom.ChatResponse, error) {
		if req.StructuredOutput != nil {
			*nonces = append(*nonces, checkedSchemaNonce(t, req))
		}
		return &loom.ChatResponse{Content: validStructuredResponse(t, req), FinishReason: loom.FinishReasonStop, Model: "response-version", ReasoningContent: "", ReasoningDetails: nil, ToolCalls: nil, Usage: loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}}, nil
	}
}

// checkedSchemaNonce decodes the schema nonce of req, failing if it is weak or
// leaked into the prompt.
func checkedSchemaNonce(t *testing.T, req loom.ChatRequest) string {
	t.Helper()
	var nonce string
	if err := json.Unmarshal(req.StructuredOutput.Schema.Properties["nonce"].Const, &nonce); err != nil {
		t.Fatalf("decode nonce: %v", err)
	}
	if len(nonce) < 16 {
		t.Fatalf("weak nonce=%q", nonce)
	}
	for _, message := range req.Messages {
		if strings.Contains(loom.TextOf(message.Parts), nonce) || strings.Contains(loom.TextOf(message.Parts), `"ok"`) {
			t.Fatalf("constraint leaked to prompt: %q", loom.TextOf(message.Parts))
		}
	}
	return nonce
}

// assertStoredSchemaEvidence roundtrips schema through JSON and checks the
// stored constraints still validate the stored response preview.
func assertStoredSchemaEvidence(t *testing.T, schema modelprobe.Check) {
	t.Helper()
	data, err := json.Marshal(schema)
	if err != nil {
		t.Fatal(err)
	}
	var stored modelprobe.Check
	if unmarshalErr := json.Unmarshal(data, &stored); unmarshalErr != nil {
		t.Fatal(unmarshalErr)
	}
	if stored.Evidence.RequestedResponseFormat != "json_schema" || stored.Evidence.ResponseModel != "response-version" || stored.Evidence.RequestedSchema == nil {
		t.Fatalf("evidence lost: %s", data)
	}
	var value any
	if unmarshalErr := json.Unmarshal([]byte(stored.Evidence.ResponsePreview), &value); unmarshalErr != nil {
		t.Fatal(unmarshalErr)
	}
	if validateSchemaErr := loom.ValidateSchema(stored.Evidence.RequestedSchema, value); validateSchemaErr != nil {
		t.Fatalf("stored constraints cannot validate evidence: %v", validateSchemaErr)
	}
}

func TestStructuredProbeValidatesOnlyNormallyFinishedResponses(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name, content  string
		finish         loom.FinishReason
		object, schema modelprobe.Outcome
	}{
		{"fixed historical answer", `{"ok":true}`, loom.FinishReasonStop, modelprobe.OutcomePositive, modelprobe.OutcomeNegative},
		{"array", `[]`, loom.FinishReasonStop, modelprobe.OutcomeNegative, modelprobe.OutcomeNegative},
		{"scalar", `true`, loom.FinishReasonStop, modelprobe.OutcomeNegative, modelprobe.OutcomeNegative},
		{"null", `null`, loom.FinishReasonStop, modelprobe.OutcomeNegative, modelprobe.OutcomeNegative},
		{"invalid JSON", `{`, loom.FinishReasonStop, modelprobe.OutcomeNegative, modelprobe.OutcomeNegative},
		{"markdown", "```json\n{\"ok\":true}\n```", loom.FinishReasonStop, modelprobe.OutcomeNegative, modelprobe.OutcomeNegative},
		{"truncated JSON", `{`, loom.FinishReasonLength, modelprobe.OutcomeError, modelprobe.OutcomeError},
		{"length with valid JSON", `{"ok":true}`, loom.FinishReasonLength, modelprobe.OutcomeError, modelprobe.OutcomeError},
		{"missing finish", `{"ok":true}`, "", modelprobe.OutcomeError, modelprobe.OutcomeError},
		{"content filter", `{"ok":true}`, loom.FinishReasonContentFilter, modelprobe.OutcomeError, modelprobe.OutcomeError},
		{"tool calls", `{"ok":true}`, loom.FinishReasonToolCalls, modelprobe.OutcomeError, modelprobe.OutcomeError},
		{"unknown finish", `{"ok":true}`, "network_error", modelprobe.OutcomeError, modelprobe.OutcomeError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			object, schema, err := probeStructuredChecks(t, func(loom.ChatRequest) (*loom.ChatResponse, error) {
				return &loom.ChatResponse{Content: tc.content, FinishReason: tc.finish, ReasoningContent: "", ReasoningDetails: nil, ToolCalls: nil, Usage: loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, Model: ""}, nil
			})
			if err != nil || object.Outcome != tc.object || schema.Outcome != tc.schema {
				t.Fatalf("object=%+v schema=%+v error=%v", object, schema, err)
			}
			if schema.Evidence.Acceptance != "accepted" || schema.Evidence.FinishReason != tc.finish {
				t.Fatalf("response evidence lost: %+v", schema)
			}
		})
	}
}

type independentEvidenceCase struct {
	name                     string
	objectError, schemaError error
	want                     loom.StructuredOutputMode
}

func TestStructuredProbeRetainsIndependentEvidence(t *testing.T) {
	t.Parallel()

	for _, tc := range []independentEvidenceCase{
		{"schema local block", nil, loom.LocalRequestError(loom.ErrUnsupportedCapability), loom.StructuredOutputJSONObject},
		{"schema timeout", nil, context.DeadlineExceeded, loom.StructuredOutputJSONObject},
		{"object unavailable", errors.New("unavailable"), nil, loom.StructuredOutputJSONSchema},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			checkIndependentEvidence(t, tc)
		})
	}
}

// checkIndependentEvidence fails one structured check as tc describes and
// asserts the other check keeps its own evidence.
func checkIndependentEvidence(t *testing.T, tc independentEvidenceCase) {
	t.Helper()
	b := &fakeBuilder{handler: independentEvidenceHandler(t, tc), name: "", capabilities: nil}
	r, err := modelprobe.Probe(t.Context(), b, modelprobe.Options{ErrorClassifier: classifyValidationUnsupported, TargetRef: nil, PerCallTimeout: 0, DeclaredCapabilities: nil, DeclarationSource: "", DeclarationSourceURLs: nil, ReasoningEfforts: nil})
	if err != nil || r.Observed.StructuredOutput != tc.want || r.Coverage.StructuredOutput {
		t.Fatalf("report=%+v error=%v", r, err)
	}
	object, schema := r.Checks[3], r.Checks[4]
	if tc.objectError == nil && object.Outcome != modelprobe.OutcomePositive {
		t.Fatalf("Object evidence lost: %+v", object)
	}
	if tc.schemaError != nil && schema.Outcome != modelprobe.OutcomeError {
		t.Fatalf("Schema error misclassified: %+v", schema)
	}
	if tc.schemaError == nil && schema.Outcome != modelprobe.OutcomePositive {
		t.Fatalf("Schema evidence lost: %+v", schema)
	}
}

// independentEvidenceHandler fails schema and object requests with the errors
// in tc and otherwise answers validly.
func independentEvidenceHandler(t *testing.T, tc independentEvidenceCase) func(loom.ModelCapabilities, loom.ChatRequest) (*loom.ChatResponse, error) {
	t.Helper()
	return func(_ loom.ModelCapabilities, req loom.ChatRequest) (*loom.ChatResponse, error) {
		if req.StructuredOutput != nil && tc.schemaError != nil {
			return nil, tc.schemaError
		}
		if req.ResponseFormat != "" && tc.objectError != nil {
			return nil, tc.objectError
		}
		if req.StructuredOutput != nil || req.ResponseFormat != "" {
			return &loom.ChatResponse{Content: validStructuredResponse(t, req), FinishReason: loom.FinishReasonStop, ReasoningContent: "", ReasoningDetails: nil, ToolCalls: nil, Usage: loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, Model: ""}, nil
		}
		return reasoningResponse(1), nil
	}
}

// classifyValidationUnsupported treats request validation errors as
// unsupported and everything else as inconclusive.
func classifyValidationUnsupported(err error) modelprobe.ErrorDisposition {
	if _, ok := errors.AsType[*loom.RequestValidationError](err); ok {
		return modelprobe.ErrorUnsupported
	}
	return modelprobe.ErrorInconclusive
}

func TestProbeCancellationPreservesCompletedChecks(t *testing.T) {
	t.Parallel()

	for _, phase := range []string{"default", "object", "schema"} {
		t.Run(phase, func(t *testing.T) {
			t.Parallel()
			checkCancellationPhase(t, phase)
		})
	}
}

// checkCancellationPhase cancels the probe during phase and asserts the
// checks completed before cancellation are kept.
func checkCancellationPhase(t *testing.T, phase string) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	calls := 0
	b := &fakeBuilder{handler: cancellingHandler(phase, cancel, &calls), name: "", capabilities: nil}
	r, err := modelprobe.Probe(ctx, b, modelprobe.Options{TargetRef: nil, PerCallTimeout: 0, DeclaredCapabilities: nil, DeclarationSource: "", DeclarationSourceURLs: nil, ReasoningEfforts: nil, ErrorClassifier: nil})
	wantCalls := map[string]int{"default": 1, "object": 4, "schema": 5}[phase]
	if !errors.Is(err, context.Canceled) || calls != wantCalls || len(r.Checks) != wantCalls || r.Model == "" {
		t.Fatalf("report=%+v calls=%d error=%v", r, calls, err)
	}
	if r.Coverage.StructuredOutput {
		t.Fatalf("incomplete checks claimed coverage: %+v", r)
	}
	if phase != "default" && r.Checks[3].Outcome != modelprobe.OutcomeNegative {
		t.Fatalf("confirmed Object failure lost: %+v", r)
	}
}

// cancellingHandler counts calls and cancels when the request of phase is
// sent; object requests get a non-object answer and schema requests fail as
// canceled.
func cancellingHandler(phase string, cancel context.CancelFunc, calls *int) func(loom.ModelCapabilities, loom.ChatRequest) (*loom.ChatResponse, error) {
	return func(_ loom.ModelCapabilities, req loom.ChatRequest) (*loom.ChatResponse, error) {
		*calls++
		if phase == "default" || (phase == "object" && req.ResponseFormat != "") || (phase == "schema" && req.StructuredOutput != nil) {
			cancel()
		}
		if req.StructuredOutput != nil {
			return nil, context.Canceled
		}
		if req.ResponseFormat != "" {
			return &loom.ChatResponse{Content: `[]`, FinishReason: loom.FinishReasonStop, ReasoningContent: "", ReasoningDetails: nil, ToolCalls: nil, Usage: loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, Model: ""}, nil
		}
		return reasoningResponse(2), nil
	}
}

func TestEvidencePreservesEmptyRequestedSchema(t *testing.T) {
	t.Parallel()

	withEmpty := modelprobe.Evidence{
		RequestedResponseFormat: "json_schema",
		RequestedSchema:         new(loom.Schema),
		ResponseModel:           "",
		Acceptance:              "",
		RequestedReasoning:      modelprobe.ReasoningRequest{Mode: "", Effort: ""},
		SentParameters:          nil,
		SentParametersKnown:     false,
		ReasoningTokensKnown:    false,
		ReasoningTokens:         0,
		ReasoningContent:        false,
		FinishReason:            "",
		ResponsePreview:         "",
		Error:                   "",
	}
	raw, err := json.Marshal(withEmpty)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"requested_schema":{}`) {
		t.Fatalf("empty requested_schema omitted: %s", raw)
	}
	var round modelprobe.Evidence
	if unmarshalErr := json.Unmarshal(raw, &round); unmarshalErr != nil {
		t.Fatal(unmarshalErr)
	}
	if round.RequestedSchema == nil {
		t.Fatalf("empty requested_schema lost after round-trip: %s", raw)
	}

	withoutSchema := withEmpty
	withoutSchema.RequestedSchema = nil
	rawNil, err := json.Marshal(withoutSchema)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawNil), `"requested_schema"`) {
		t.Fatalf("nil requested_schema should be omitted: %s", rawNil)
	}
}
