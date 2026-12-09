package modelprobe_test

import (
	"context"
	jsonv2 "encoding/json/v2"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/loomagent/loom"
	"github.com/loomagent/loom/modelprobe"
)

var errUnsupported = errors.New("unsupported parameter")

type fakeBuilder struct {
	name         string
	capabilities []loom.ModelCapabilities
	handler      func(loom.ModelCapabilities, loom.ChatRequest) (*loom.ChatResponse, error)
}

func (b *fakeBuilder) Build(_ context.Context, capabilities loom.ModelCapabilities) (loom.ChatModel, error) {
	b.capabilities = append(b.capabilities, capabilities)
	return &fakeModel{name: b.name, capabilities: capabilities, handler: b.handler}, nil
}

type fakeModel struct {
	name         string
	capabilities loom.ModelCapabilities
	handler      func(loom.ModelCapabilities, loom.ChatRequest) (*loom.ChatResponse, error)
}

func (m *fakeModel) Name() string {
	if m.name != "" {
		return m.name
	}
	return "fake/model"
}
func (m *fakeModel) Capabilities() loom.ModelCapabilities { return m.capabilities }
func (m *fakeModel) Chat(_ context.Context, request loom.ChatRequest) (*loom.ChatResponse, error) {
	return m.handler(m.capabilities, request)
}
func (m *fakeModel) Stream(context.Context, loom.ChatRequest) (loom.Stream, error) {
	return nil, io.EOF
}

func TestProbeBuildsSyntheticModelsAndDerivesCapabilities(t *testing.T) {
	t.Parallel()

	builder := &fakeBuilder{handler: syntheticCapabilityHandler(t), name: "", capabilities: nil}
	report, err := modelprobe.Probe(t.Context(), builder, modelprobe.Options{DeclaredCapabilities: &loom.ModelCapabilities{Reasoning: loom.ReasoningSupportToggleable, ReasoningEfforts: []loom.ReasoningEffort{"low", "medium", "high", "max"}, StructuredOutput: "", ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}, ErrorClassifier: classifyErrUnsupported, TargetRef: nil, PerCallTimeout: 0, DeclarationSource: "", DeclarationSourceURLs: nil, ReasoningEfforts: nil})
	if err != nil {
		t.Fatal(err)
	}
	if len(builder.capabilities) != 2 || builder.capabilities[0].Reasoning != loom.ReasoningSupportNone ||
		builder.capabilities[1].Reasoning != "" || builder.capabilities[1].StructuredOutput != "" ||
		len(builder.capabilities[1].ReasoningEfforts) != 0 {
		t.Fatalf("builder capabilities = %+v", builder.capabilities)
	}
	if report.SchemaVersion != 2 || report.Model != "fake/model" {
		t.Fatalf("report identity = %+v", report)
	}
	if report.Observed.Reasoning != loom.ReasoningSupportToggleable || !report.Coverage.ReasoningSupport {
		t.Fatalf("reasoning = %q coverage=%+v", report.Observed.Reasoning, report.Coverage)
	}
	wantEfforts := []loom.ReasoningEffort{loom.ReasoningEffortLow, loom.ReasoningEffortHigh, loom.ReasoningEffortMax}
	if !report.Coverage.AcceptedReasoningEfforts || !slices.Equal(report.Observed.AcceptedReasoningEfforts, wantEfforts) {
		t.Fatalf("efforts = %v coverage=%+v", report.Observed.AcceptedReasoningEfforts, report.Coverage)
	}
	if report.Observed.StructuredOutput != loom.StructuredOutputJSONSchema || !report.Coverage.StructuredOutput {
		t.Fatalf("structured output = %q coverage=%+v", report.Observed.StructuredOutput, report.Coverage)
	}
}

// syntheticCapabilityHandler fakes a toggleable reasoning model that rejects
// the medium effort, ignores max, and honours structured output.
func syntheticCapabilityHandler(t *testing.T) func(loom.ModelCapabilities, loom.ChatRequest) (*loom.ChatResponse, error) {
	t.Helper()
	return func(capabilities loom.ModelCapabilities, request loom.ChatRequest) (*loom.ChatResponse, error) {
		if request.StructuredOutput != nil || request.ResponseFormat == loom.ResponseFormatJSONObject {
			return &loom.ChatResponse{Content: validStructuredResponse(t, request), FinishReason: loom.FinishReasonStop, ReasoningContent: "", ReasoningDetails: nil, ToolCalls: nil, Usage: loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, Model: ""}, nil
		}
		if capabilities.Reasoning == loom.ReasoningSupportNone {
			return reasoningResponse(5), nil
		}
		if request.Reasoning.Mode == loom.ReasoningModeDisabled {
			return reasoningResponse(0), nil
		}
		if request.Reasoning.Effort == loom.ReasoningEffortMedium {
			return nil, errUnsupported
		}
		if request.Reasoning.Effort == loom.ReasoningEffortMax {
			return reasoningResponse(0), nil
		}
		return reasoningResponse(7), nil
	}
}

// classifyErrUnsupported treats errUnsupported as unsupported and everything
// else as inconclusive.
func classifyErrUnsupported(err error) modelprobe.ErrorDisposition {
	if errors.Is(err, errUnsupported) {
		return modelprobe.ErrorUnsupported
	}
	return modelprobe.ErrorInconclusive
}

func TestProbeDoesNotTurnOperationalFailureIntoUnsupported(t *testing.T) {
	t.Parallel()

	builder := &fakeBuilder{handler: func(capabilities loom.ModelCapabilities, request loom.ChatRequest) (*loom.ChatResponse, error) {
		if request.StructuredOutput != nil || request.ResponseFormat != "" {
			return &loom.ChatResponse{Content: `{"ok":true}`, ReasoningContent: "", ReasoningDetails: nil, ToolCalls: nil, FinishReason: "", Usage: loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, Model: ""}, nil
		}
		if capabilities.Reasoning == loom.ReasoningSupportNone {
			return reasoningResponse(0), nil
		}
		if request.Reasoning.Mode == loom.ReasoningModeEnabled {
			return nil, errors.New("upstream unavailable")
		}
		return reasoningResponse(0), nil
	}, name: "", capabilities: nil}
	report, err := modelprobe.Probe(t.Context(), builder, modelprobe.Options{ReasoningEfforts: []loom.ReasoningEffort{}, TargetRef: nil, PerCallTimeout: 0, DeclaredCapabilities: nil, DeclarationSource: "", DeclarationSourceURLs: nil, ErrorClassifier: nil})
	if err != nil {
		t.Fatal(err)
	}
	if report.Coverage.ReasoningSupport || report.Observed.Reasoning != "" {
		t.Fatalf("operational error produced reasoning capability: %+v", report)
	}
	declared := loom.ModelCapabilities{Reasoning: loom.ReasoningSupportNone, StructuredOutput: loom.StructuredOutputJSONSchema, ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}
	if mismatches := modelprobe.Compare(declared, report); len(mismatches) != 0 {
		t.Fatalf("unknown mismatch: %+v", mismatches)
	}
}

func TestProbeSchemaRejectsNonDiscriminatingOutput(t *testing.T) {
	t.Parallel()

	object, schema, err := probeStructuredChecks(t, func(request loom.ChatRequest) (*loom.ChatResponse, error) {
		if request.StructuredOutput != nil {
			return &loom.ChatResponse{Content: `{"ok":false}`, FinishReason: loom.FinishReasonStop, ReasoningContent: "", ReasoningDetails: nil, ToolCalls: nil, Usage: loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, Model: ""}, nil
		}
		return &loom.ChatResponse{Content: `[]`, FinishReason: loom.FinishReasonStop, ReasoningContent: "", ReasoningDetails: nil, ToolCalls: nil, Usage: loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, Model: ""}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if object.Outcome != modelprobe.OutcomeNegative || schema.Outcome != modelprobe.OutcomeNegative {
		t.Fatalf("object=%+v schema=%+v", object, schema)
	}
}

func TestDeriveReasoningSupport(t *testing.T) {
	t.Parallel()

	tests := []struct {
		defaultOn, enable, disable bool
		want                       loom.ReasoningSupport
	}{
		{true, true, true, loom.ReasoningSupportToggleable},
		{false, true, true, loom.ReasoningSupportToggleable},
		{true, true, false, loom.ReasoningSupportAlwaysOn},
		{false, false, false, loom.ReasoningSupportNone},
	}
	for _, test := range tests {
		if got := modelprobe.DeriveReasoningSupport(test.defaultOn, test.enable, test.disable); got != test.want {
			t.Fatalf("derive(%v,%v,%v)=%q want %q", test.defaultOn, test.enable, test.disable, got, test.want)
		}
	}
}

func TestReportJSONUsesStableFieldNames(t *testing.T) {
	t.Parallel()

	report := modelprobe.Report{
		SchemaVersion: 1,
		Observed: modelprobe.ObservedCapabilities{
			Reasoning:                loom.ReasoningSupportAlwaysOn,
			AcceptedReasoningEfforts: []loom.ReasoningEffort{loom.ReasoningEffortHigh},
			StructuredOutput:         loom.StructuredOutputJSONSchema,
			ReasoningObservedEfforts: nil,
		},
		Checks:         []modelprobe.Check{},
		TargetRef:      nil,
		StartedAt:      time.Time{},
		FinishedAt:     time.Time{},
		EffortCoverage: nil,
		Model:          "",
		Coverage:       modelprobe.Coverage{ReasoningSupport: false, AcceptedReasoningEfforts: false, StructuredOutput: false},
	}
	data, err := jsonv2.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	for _, field := range []string{`"schema_version":1`, `"accepted_reasoning_efforts":["high"]`, `"structured_output":"json_schema"`, `"checks":[]`} {
		if !strings.Contains(text, field) {
			t.Fatalf("JSON %s missing %s", text, field)
		}
	}
	if strings.Contains(text, "ReasoningEfforts") {
		t.Fatalf("unstable Go field name in JSON: %s", text)
	}
}

// checkNamed returns the report's check called name.
func checkNamed(t *testing.T, report modelprobe.Report, name string) modelprobe.Check {
	t.Helper()
	for _, check := range report.Checks {
		if check.Name == name {
			return check
		}
	}
	t.Fatalf("report has no %s check: %+v", name, report.Checks)
	return modelprobe.Check{}
}

// probeStructuredChecks runs a whole probe whose reasoning requests always succeed and
// whose structured-output requests are answered by structured, and returns the two
// structured-output checks.
func probeStructuredChecks(t *testing.T, structured func(loom.ChatRequest) (*loom.ChatResponse, error)) (modelprobe.Check, modelprobe.Check, error) {
	t.Helper()
	builder := &fakeBuilder{handler: func(_ loom.ModelCapabilities, request loom.ChatRequest) (*loom.ChatResponse, error) {
		if request.StructuredOutput != nil || request.ResponseFormat != "" {
			return structured(request)
		}
		return reasoningResponse(1), nil
	}, name: "", capabilities: nil}
	report, err := modelprobe.Probe(t.Context(), builder, modelprobe.Options{ReasoningEfforts: []loom.ReasoningEffort{}, TargetRef: nil, PerCallTimeout: 0, DeclaredCapabilities: nil, DeclarationSource: "", DeclarationSourceURLs: nil, ErrorClassifier: nil})
	return checkNamed(t, report, modelprobe.CheckStructuredJSONObject), checkNamed(t, report, modelprobe.CheckStructuredJSONSchema), err
}

func reasoningResponse(tokens uint64) *loom.ChatResponse {
	return &loom.ChatResponse{Content: "2", Usage: loom.Usage{ReasoningTokens: tokens, ReasoningTokensKnown: true, PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, TotalTokens: 0}, FinishReason: loom.FinishReasonStop, ReasoningContent: "", ReasoningDetails: nil, ToolCalls: nil, Model: ""}
}

func TestProbeNoFixedFourDefaultOrNativeIndependenceClaim(t *testing.T) {
	t.Parallel()

	b := &fakeBuilder{handler: func(_ loom.ModelCapabilities, _ loom.ChatRequest) (*loom.ChatResponse, error) {
		return reasoningResponse(1), nil
	}, name: "", capabilities: nil}
	r, err := modelprobe.Probe(t.Context(), b, modelprobe.Options{TargetRef: nil, PerCallTimeout: 0, DeclaredCapabilities: nil, DeclarationSource: "", DeclarationSourceURLs: nil, ReasoningEfforts: nil, ErrorClassifier: nil})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Checks) != 5 || len(r.EffortCoverage.Candidates) != 0 || r.EffortCoverage.Complete || r.Coverage.AcceptedReasoningEfforts || r.EffortCoverage.NativeIndependenceProven {
		t.Fatalf("unearned coverage: %+v", r)
	}
}

func TestProbeConfiguredCoverageSubset(t *testing.T) {
	t.Parallel()

	b := &fakeBuilder{name: "ark/deepseek-v4-pro-ga-260813", handler: func(_ loom.ModelCapabilities, _ loom.ChatRequest) (*loom.ChatResponse, error) {
		return reasoningResponse(2), nil
	}, capabilities: nil}
	for _, tc := range []struct {
		efforts  []loom.ReasoningEffort
		complete bool
		missing  []loom.ReasoningEffort
	}{
		{nil, true, nil},
		{[]loom.ReasoningEffort{"high"}, false, []loom.ReasoningEffort{"low", "max"}},
		{[]loom.ReasoningEffort{}, false, []loom.ReasoningEffort{"low", "high", "max"}},
		{[]loom.ReasoningEffort{"low", "high", "max", "medium"}, true, nil},
	} {
		r, err := modelprobe.Probe(t.Context(), b, modelprobe.Options{ReasoningEfforts: tc.efforts, DeclaredCapabilities: &loom.ModelCapabilities{Reasoning: loom.ReasoningSupportToggleable, ReasoningEfforts: []loom.ReasoningEffort{"low", "high", "max"}, StructuredOutput: "", ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}, TargetRef: nil, PerCallTimeout: 0, DeclarationSource: "", DeclarationSourceURLs: nil, ErrorClassifier: nil})
		if err != nil {
			t.Fatal(err)
		}
		c := r.EffortCoverage
		if c.Complete != tc.complete || !slices.Equal(c.Untested, tc.missing) || c.NativeIndependenceProven {
			t.Fatalf("coverage=%+v", c)
		}
		if tc.efforts == nil && !slices.Equal(c.Candidates, []loom.ReasoningEffort{"low", "high", "max"}) {
			t.Fatalf("wrong candidates: %+v", c)
		}
	}
}

func TestProbeRequestsAcceptedWithoutNativeOrReasoningProof(t *testing.T) {
	t.Parallel()

	b := &fakeBuilder{handler: func(_ loom.ModelCapabilities, req loom.ChatRequest) (*loom.ChatResponse, error) {
		// Many APIs require explicit effort; a failed effort-less enable must not
		// prevent subsequent effort experiments.
		if req.Reasoning.Mode == loom.ReasoningModeEnabled && req.Reasoning.Effort == "" {
			return nil, errUnsupported
		}
		return &loom.ChatResponse{Content: "ok", FinishReason: loom.FinishReasonStop, ReasoningContent: "", ReasoningDetails: nil, ToolCalls: nil, Usage: loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, Model: ""}, nil
	}, name: "", capabilities: nil}
	r, err := modelprobe.Probe(t.Context(), b, modelprobe.Options{DeclaredCapabilities: &loom.ModelCapabilities{ReasoningEfforts: []loom.ReasoningEffort{"minimal", "xhigh"}, StructuredOutput: "", Reasoning: "", ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}, ErrorClassifier: func(error) modelprobe.ErrorDisposition { return modelprobe.ErrorUnsupported }, TargetRef: nil, PerCallTimeout: 0, DeclarationSource: "", DeclarationSourceURLs: nil, ReasoningEfforts: nil})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(r.Observed.AcceptedReasoningEfforts, []loom.ReasoningEffort{"minimal", "xhigh"}) || len(r.Observed.ReasoningObservedEfforts) != 0 || !r.EffortCoverage.CandidateCoverageComplete || !r.EffortCoverage.Complete || r.EffortCoverage.NativeIndependenceProven {
		t.Fatalf("report=%+v", r)
	}
	if r.Checks[1].Outcome != modelprobe.OutcomeError {
		t.Fatalf("missing telemetry claimed disable success: %+v", r.Checks[1])
	}
}

func TestProbeLocalRejectionCannotBecomeServerUnsupported(t *testing.T) {
	t.Parallel()

	b := &fakeBuilder{handler: func(_ loom.ModelCapabilities, req loom.ChatRequest) (*loom.ChatResponse, error) {
		if req.Reasoning.Effort != "" {
			return nil, loom.LocalRequestError(errUnsupported)
		}
		return reasoningResponse(1), nil
	}, name: "", capabilities: nil}
	r, err := modelprobe.Probe(t.Context(), b, modelprobe.Options{DeclaredCapabilities: &loom.ModelCapabilities{ReasoningEfforts: []loom.ReasoningEffort{"xhigh"}, StructuredOutput: "", Reasoning: "", ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}, ErrorClassifier: func(error) modelprobe.ErrorDisposition { return modelprobe.ErrorUnsupported }, TargetRef: nil, PerCallTimeout: 0, DeclarationSource: "", DeclarationSourceURLs: nil, ReasoningEfforts: nil})
	if err != nil {
		t.Fatal(err)
	}
	if r.EffortCoverage.Complete || r.Checks[3].Outcome != modelprobe.OutcomeError || r.Checks[3].Evidence.Acceptance != "local_rejected" || !slices.Equal(r.EffortCoverage.Unresolved, []loom.ReasoningEffort{"xhigh"}) {
		t.Fatalf("report=%+v", r)
	}
}

func TestProbeIgnoredDisableIsNotSuccess(t *testing.T) {
	t.Parallel()

	builder := &fakeBuilder{handler: func(_ loom.ModelCapabilities, _ loom.ChatRequest) (*loom.ChatResponse, error) {
		return reasoningResponse(5), nil
	}, name: "", capabilities: nil}
	report, err := modelprobe.Probe(t.Context(), builder, modelprobe.Options{ReasoningEfforts: []loom.ReasoningEffort{}, TargetRef: nil, PerCallTimeout: 0, DeclaredCapabilities: nil, DeclarationSource: "", DeclarationSourceURLs: nil, ErrorClassifier: nil})
	if err != nil {
		t.Fatal(err)
	}
	c := checkNamed(t, report, modelprobe.CheckReasoningDisable)
	if c.Outcome != modelprobe.OutcomeNegative || c.Evidence.Acceptance != "accepted" {
		t.Fatalf("disable=%+v", c)
	}
}

func TestProbeCancellationPreservesUncoveredEfforts(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	b := &fakeBuilder{name: "ark/deepseek-v4-pro-ga-260813", handler: func(_ loom.ModelCapabilities, req loom.ChatRequest) (*loom.ChatResponse, error) {
		if req.Reasoning.Effort == "low" {
			cancel()
		}
		return reasoningResponse(1), nil
	}, capabilities: nil}
	r, err := modelprobe.Probe(ctx, b, modelprobe.Options{DeclaredCapabilities: &loom.ModelCapabilities{Reasoning: loom.ReasoningSupportToggleable, ReasoningEfforts: []loom.ReasoningEffort{"low", "high", "max"}, StructuredOutput: "", ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}, TargetRef: nil, PerCallTimeout: 0, DeclarationSource: "", DeclarationSourceURLs: nil, ReasoningEfforts: nil, ErrorClassifier: nil})
	if !errors.Is(err, context.Canceled) || r.EffortCoverage.Complete || !slices.Equal(r.EffortCoverage.Untested, []loom.ReasoningEffort{"high", "max"}) {
		t.Fatalf("report=%+v error=%v", r, err)
	}
}

func TestModelAliasUsesSameManualCoverageRules(t *testing.T) {
	t.Parallel()

	b := &fakeBuilder{name: "ark/doubao-seed-evolving-latest-version", handler: func(_ loom.ModelCapabilities, _ loom.ChatRequest) (*loom.ChatResponse, error) {
		return reasoningResponse(1), nil
	}, capabilities: nil}
	caps := loom.ModelCapabilities{Reasoning: loom.ReasoningSupportToggleable, ReasoningEfforts: []loom.ReasoningEffort{"low", "medium", "high"}, StructuredOutput: "", ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}
	r, err := modelprobe.Probe(t.Context(), b, modelprobe.Options{DeclaredCapabilities: &caps, TargetRef: nil, PerCallTimeout: 0, DeclarationSource: "", DeclarationSourceURLs: nil, ReasoningEfforts: nil, ErrorClassifier: nil})
	if err != nil {
		t.Fatal(err)
	}
	c := r.EffortCoverage
	if !c.CandidateCoverageComplete || !c.Complete || c.Source != "model_declaration" || c.NativeIndependenceProven {
		t.Fatalf("inferred official alias semantics: %+v", c)
	}
}
