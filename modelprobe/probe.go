package modelprobe

import (
	"context"
	"crypto/rand"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/loomagent/loom"
	"github.com/loomagent/loom/providers/zhipuai"
)

const (
	defaultPerCallTimeout = 90 * time.Second
	maxPreviewRunes       = 240
)

// Probe runs a behavioral capability audit. Builder is called twice: once
// with reasoning declared unsupported so a disabled request omits the provider
// parameter, and once with undeclared capabilities so explicit parameters pass
// through without local capability gating.
// Options are snapshotted before either Builder call; subsequent host edits do
// not change the declaration, candidates, or source URLs used by this audit.
func Probe(ctx context.Context, builder Builder, options Options) (report Report, runErr error) { //nolint:nonamedreturns // the deferred FinishedAt stamp writes the returned report, and the result names are part of the documented signature
	if builder == nil {
		return Report{}, errors.New("modelprobe: Builder is required")
	}
	if err := ctx.Err(); err != nil {
		return Report{}, err
	}
	startedAt := time.Now().UTC()
	options, timeout := snapshotOptions(options)

	omitModel, rawModel, err := buildProbeModels(ctx, builder, options)
	if err != nil {
		return Report{}, err
	}

	coverage := effortCoverage(options)
	efforts := coverage.Candidates
	if validateEffortsErr := validateEfforts(efforts); validateEffortsErr != nil {
		return Report{}, validateEffortsErr
	}
	report = Report{TargetRef: options.TargetRef, StartedAt: startedAt, SchemaVersion: 2, Model: rawModel.Name(), Checks: []Check{}, EffortCoverage: coverage, FinishedAt: time.Time{}, Observed: ObservedCapabilities{ReasoningObservedEfforts: nil, Reasoning: "", AcceptedReasoningEfforts: nil, StructuredOutput: ""}, Coverage: Coverage{ReasoningSupport: false, AcceptedReasoningEfforts: false, StructuredOutput: false}}

	defer func() { report.FinishedAt = time.Now().UTC() }()

	if reasoningErr := probeReasoningSupport(ctx, &report, omitModel, rawModel, timeout, options.ErrorClassifier); reasoningErr != nil {
		return report, reasoningErr
	}
	disableCheck, enableCheck := report.Checks[1], report.Checks[2]

	// Effort requests are independent experiments: enabled-without-effort may
	// fail even when explicitly selected efforts work.
	if effortErr := probeEfforts(ctx, &report, rawModel, efforts, timeout, options.ErrorClassifier); effortErr != nil {
		return report, effortErr
	}
	finalizeEffortCoverage(&report)

	structuredModel := omitModel
	structuredReasoning := loom.Reasoning{Mode: loom.ReasoningModeDisabled, Effort: ""}
	if disableCheck.Outcome == OutcomePositive {
		structuredModel = rawModel
	} else if enableCheck.Outcome == OutcomePositive {
		structuredModel = rawModel
		structuredReasoning.Mode = loom.ReasoningModeEnabled
	}
	if structuredErr := probeStructuredSupport(ctx, &report, structuredModel, timeout, structuredReasoning, options.ErrorClassifier); structuredErr != nil {
		return report, structuredErr
	}
	if errErr := ctx.Err(); errErr != nil {
		finalizeEffortCoverage(&report)
		return report, errErr
	}
	return report, nil
}

// snapshotOptions copies every host-owned value in options, so later host
// edits cannot change this audit, and resolves the per-call timeout.
func snapshotOptions(options Options) (Options, time.Duration) {
	if options.TargetRef != nil {
		options.TargetRef = new(*options.TargetRef)
	}
	if options.DeclaredCapabilities != nil {
		declared := options.DeclaredCapabilities.Clone()
		options.DeclaredCapabilities = &declared
	}
	options.ReasoningEfforts = slices.Clone(options.ReasoningEfforts)
	options.DeclarationSourceURLs = slices.Clone(options.DeclarationSourceURLs)
	timeout := options.PerCallTimeout
	if timeout <= 0 {
		timeout = defaultPerCallTimeout
	}
	return options, timeout
}

// buildProbeModels builds the omit-parameter and passthrough models and checks
// that both are bound to the same target.
func buildProbeModels(ctx context.Context, builder Builder, options Options) (loom.ChatModel, loom.ChatModel, error) {
	omitModel, err := builder.Build(ctx, loom.ReasoningProbeCapabilities(true))
	if err != nil {
		return nil, nil, fmt.Errorf("modelprobe: build omit-parameter model: %w", err)
	}
	if omitModel == nil {
		return nil, nil, errors.New("modelprobe: Builder returned a nil omit-parameter model")
	}
	rawModel, err := builder.Build(ctx, loom.ReasoningProbeCapabilities(false))
	if err != nil {
		return nil, nil, fmt.Errorf("modelprobe: build passthrough model: %w", err)
	}
	if rawModel == nil {
		return nil, nil, errors.New("modelprobe: Builder returned a nil passthrough model")
	}
	if omitModel.Name() != rawModel.Name() {
		return nil, nil, fmt.Errorf("modelprobe: Builder returned different models %q and %q", omitModel.Name(), rawModel.Name())
	}

	omitRef, rawRef := loom.DescribeModel(omitModel).Ref, loom.DescribeModel(rawModel).Ref
	if omitRef != (loom.ModelRef{InstanceID: "", SnapshotID: ""}) && rawRef != (loom.ModelRef{InstanceID: "", SnapshotID: ""}) && omitRef != rawRef {
		return nil, nil, errors.New("modelprobe: Builder returned different model bindings")
	}
	for _, model := range []loom.ChatModel{omitModel, rawModel} {
		ref := loom.DescribeModel(model).Ref
		if options.TargetRef != nil && ref != (loom.ModelRef{InstanceID: "", SnapshotID: ""}) && ref != *options.TargetRef {
			return nil, nil, errors.New("modelprobe: Builder model binding does not match TargetRef")
		}
	}
	return omitModel, rawModel, nil
}

// probeReasoningSupport appends the default, disable and enable checks to
// report and derives the reasoning support when all three are conclusive.
func probeReasoningSupport(ctx context.Context, report *Report, omitModel, rawModel loom.ChatModel, timeout time.Duration, classify ErrorClassifier) error {
	for _, experiment := range []struct {
		model    loom.ChatModel
		name     string
		mode     loom.ReasoningMode
		positive bool
	}{
		{omitModel, CheckReasoningDefault, loom.ReasoningModeDisabled, true},
		{rawModel, CheckReasoningDisable, loom.ReasoningModeDisabled, false},
		{rawModel, CheckReasoningEnable, loom.ReasoningModeEnabled, true},
	} {
		if errErr := ctx.Err(); errErr != nil {
			finalizeEffortCoverage(report)
			return errErr
		}
		report.Checks = append(report.Checks, probeReasoning(ctx, experiment.model, timeout, experiment.name, loom.Reasoning{Mode: experiment.mode, Effort: ""}, experiment.positive, classify))
	}
	defaultCheck, disableCheck, enableCheck := report.Checks[0], report.Checks[1], report.Checks[2]

	if allConclusive(defaultCheck, disableCheck, enableCheck) {
		report.Coverage.ReasoningSupport = true
		report.Observed.Reasoning = DeriveReasoningSupport(
			defaultCheck.Outcome == OutcomePositive,
			enableCheck.Outcome == OutcomePositive,
			disableCheck.Outcome == OutcomePositive,
		)
	}
	return nil
}

// probeEfforts runs one enabled-reasoning check per candidate effort and
// records which efforts were tested, accepted, observed and unresolved.
func probeEfforts(ctx context.Context, report *Report, rawModel loom.ChatModel, efforts []loom.ReasoningEffort, timeout time.Duration, classify ErrorClassifier) error {
	coverage := report.EffortCoverage
	for _, effort := range efforts {
		if errErr := ctx.Err(); errErr != nil {
			finalizeEffortCoverage(report)
			return errErr
		}
		check := probeReasoning(ctx, rawModel, timeout, "reasoning.effort."+string(effort), loom.Reasoning{
			Mode: loom.ReasoningModeEnabled, Effort: effort,
		}, true, classify)
		check.Effort = effort
		report.Checks = append(report.Checks, check)
		coverage.Tested = append(coverage.Tested, effort)
		if check.Evidence.Acceptance == acceptanceAccepted {
			report.Observed.AcceptedReasoningEfforts = append(report.Observed.AcceptedReasoningEfforts, effort)
		}
		if check.Outcome == OutcomePositive {
			report.Observed.ReasoningObservedEfforts = append(report.Observed.ReasoningObservedEfforts, effort)
		}
		if check.Evidence.Acceptance != acceptanceAccepted && check.Evidence.Acceptance != "rejected" {
			coverage.Unresolved = append(coverage.Unresolved, effort)
		}
	}
	return nil
}

// probeStructuredSupport appends the structured output checks to report and
// derives the strongest observed structured output mode.
func probeStructuredSupport(ctx context.Context, report *Report, model loom.ChatModel, timeout time.Duration, reasoning loom.Reasoning, classify ErrorClassifier) error {
	objectCheck, schemaCheck, err := probeStructuredOutput(ctx, model, timeout, reasoning, classify)
	for _, check := range []Check{objectCheck, schemaCheck} {
		if check.Name != "" {
			report.Checks = append(report.Checks, check)
		}
	}
	// Keep the strongest observed success even when the other mode is unknown.
	// Coverage requires both independent experiments; Schema cannot prove Object.
	report.Coverage.StructuredOutput = allConclusive(objectCheck, schemaCheck)
	if report.Coverage.StructuredOutput || objectCheck.Outcome == OutcomePositive || schemaCheck.Outcome == OutcomePositive {
		report.Observed.StructuredOutput = DeriveStructuredOutput(
			objectCheck.Outcome == OutcomePositive,
			schemaCheck.Outcome == OutcomePositive,
		)
	}
	return err
}

func probeReasoning(ctx context.Context, model loom.ChatModel, timeout time.Duration, name string, reasoning loom.Reasoning, positiveWhenReasoning bool, classify ErrorClassifier) Check {
	started := time.Now()
	callCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	evidence := requestEvidence(model, reasoning)
	response, err := model.Chat(callCtx, loom.ChatRequest{
		Messages:         []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("Three boxes are labeled apples, oranges, and mixed; every label is wrong. Explain how drawing one fruit from one box identifies all three boxes.")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}},
		Reasoning:        reasoning,
		Tools:            nil,
		ToolChoice:       nil,
		Temperature:      nil,
		TopP:             nil,
		MaxTokens:        nil,
		Stop:             nil,
		ResponseFormat:   "",
		StructuredOutput: nil,
	})
	check := Check{Name: name, DurationMS: time.Since(started).Milliseconds(), Evidence: evidence, Outcome: "", Effort: ""}
	if err != nil {
		check.Outcome = outcomeForCheckError(name, err, classify)
		check.Evidence.Error = err.Error()
		check.Evidence.Acceptance = errorAcceptance(err, check.Outcome)
		return check
	}
	if response == nil {
		check.Outcome = OutcomeError
		check.Evidence.Error = "model returned a nil response"
		return check
	}
	check.Evidence.Acceptance = acceptanceAccepted
	check.Evidence.ReasoningTokensKnown = response.Usage.ReasoningTokensKnown
	check.Evidence.ReasoningTokens = response.Usage.ReasoningTokens
	check.Evidence.ReasoningContent = strings.TrimSpace(response.ReasoningContent) != ""
	check.Evidence.FinishReason = response.FinishReason
	check.Evidence.ResponseModel = response.Model
	check.Evidence.ResponsePreview = preview(response.Content)
	reasoningObserved := check.Evidence.ReasoningTokens > 0 || check.Evidence.ReasoningContent
	// Preserve the stricter GLM audit: a zero-token response from this
	// always-on provider is not sufficient evidence of switch-off semantics.
	if strings.HasPrefix(model.Name(), "zhipuai/") && (response.FinishReason != loom.FinishReasonStop || !reasoningObserved) {
		check.Outcome = OutcomeError
		check.Evidence.Error = "insufficient evidence: no positive reasoning signal or response did not finish normally"
		return check
	}
	if !reasoningObserved && (!response.Usage.ReasoningTokensKnown || response.FinishReason != loom.FinishReasonStop) {
		check.Outcome = OutcomeError
		check.Evidence.Error = "insufficient evidence: reasoning telemetry absent or response incomplete"
		return check
	}

	if reasoningObserved == positiveWhenReasoning {
		check.Outcome = OutcomePositive
	} else {
		check.Outcome = OutcomeNegative
	}
	return check
}

func probeStructuredOutput(ctx context.Context, model loom.ChatModel, timeout time.Duration, reasoning loom.Reasoning, classify ErrorClassifier) (Check, Check, error) {
	if err := ctx.Err(); err != nil {
		return Check{}, Check{}, err
	}
	schema := probeSchema()
	object := probeStructured(ctx, model, timeout, CheckStructuredJSONObject, reasoning,
		loom.ChatRequest{ResponseFormat: loom.ResponseFormatJSONObject, Messages: nil, Tools: nil, ToolChoice: nil, Temperature: nil, TopP: nil, MaxTokens: nil, Stop: nil, Reasoning: loom.Reasoning{Mode: "", Effort: ""}, StructuredOutput: nil}, nil, classify)
	if err := ctx.Err(); err != nil {
		return object, Check{}, err
	}
	schemaCheck := probeStructured(ctx, model, timeout, CheckStructuredJSONSchema, reasoning,
		loom.ChatRequest{StructuredOutput: &loom.StructuredOutput{
			Mode: loom.StructuredOutputJSONSchema, Name: "loom_model_probe", Schema: schema,
			Description: "",
		}, Messages: nil, Tools: nil, ToolChoice: nil, Temperature: nil, TopP: nil, MaxTokens: nil, Stop: nil, Reasoning: loom.Reasoning{Mode: "", Effort: ""}, ResponseFormat: ""}, schema, classify)
	return object, schemaCheck, ctx.Err()
}

func probeStructured(ctx context.Context, model loom.ChatModel, timeout time.Duration, name string, reasoning loom.Reasoning, request loom.ChatRequest, schema *loom.Schema, classify ErrorClassifier) Check {
	started := time.Now()
	callCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	request.Messages = []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart(`Return exactly one JSON object with this shape: {"ok": true}`)}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}}
	if schema != nil {
		request.Messages[0].Parts = []loom.ContentPart{loom.TextPart("Return an object conforming to the supplied response schema.")}
	}
	request.Reasoning = reasoning
	evidence := requestEvidence(model, reasoning)
	evidence.RequestedResponseFormat = string(request.ResponseFormat)
	if request.StructuredOutput != nil {
		evidence.RequestedResponseFormat = string(request.StructuredOutput.Mode)
		evidence.RequestedSchema = request.StructuredOutput.Schema
	}
	response, err := model.Chat(callCtx, request)
	check := Check{Name: name, DurationMS: time.Since(started).Milliseconds(), Evidence: evidence, Outcome: "", Effort: ""}
	if err != nil {
		check.Outcome = outcomeForCheckError(name, err, classify)
		check.Evidence.Error = err.Error()
		check.Evidence.Acceptance = errorAcceptance(err, check.Outcome)
		return check
	}
	if response == nil {
		check.Outcome = OutcomeError
		check.Evidence.Error = "model returned a nil response"
		return check
	}
	check.Evidence.Acceptance = acceptanceAccepted
	check.Evidence.FinishReason = response.FinishReason
	check.Evidence.ResponseModel = response.Model
	check.Evidence.ResponsePreview = preview(response.Content)
	if response.FinishReason != loom.FinishReasonStop {
		check.Outcome = OutcomeError
		check.Evidence.Error = "insufficient evidence: structured response did not finish normally"
		return check
	}
	var value any
	if unmarshalErr := jsonv2.Unmarshal([]byte(strings.TrimSpace(response.Content)), &value); unmarshalErr != nil {
		check.Outcome = OutcomeNegative
		check.Evidence.Error = "response is not valid JSON: " + unmarshalErr.Error()
		return check
	}
	if _, ok := value.(map[string]any); !ok {
		check.Outcome = OutcomeNegative
		check.Evidence.Error = "response is valid JSON but not an object"
		return check
	}
	if schema != nil {
		if validateSchemaErr := loom.ValidateSchema(schema, value); validateSchemaErr != nil {
			check.Outcome = OutcomeNegative
			check.Evidence.Error = "response does not satisfy schema: " + validateSchemaErr.Error()
			return check
		}
	}
	check.Outcome = OutcomePositive
	return check
}

func probeSchema() *loom.Schema {
	// Only the response schema contains this per-experiment constraint. A fixed
	// answer or prompt-following without reading the schema cannot pass it, so
	// the schema is built per call rather than declared once as a contract.
	nonce := rand.Text()
	falsy := false
	return &loom.Schema{
		Type: "object",
		Properties: map[string]*loom.Schema{
			"ok":    {Type: "boolean", Description: "Whether the probe succeeded. Must be true.", Const: loom.ConstJSON(true), ID: "", Schema: "", Properties: nil, PropertyOrder: nil, Required: nil, AdditionalProperties: nil, Items: nil, AllOf: nil, Enum: nil, Format: "", Pattern: "", Minimum: nil, Maximum: nil, ExclusiveMinimum: nil, ExclusiveMaximum: nil, MinLength: nil, MaxLength: nil, MinItems: nil, MaxItems: nil, UniqueItems: false, Examples: nil},
			"nonce": {Type: "string", Const: loom.ConstJSON(nonce), ID: "", Schema: "", Properties: nil, PropertyOrder: nil, Required: nil, AdditionalProperties: nil, Items: nil, AllOf: nil, Enum: nil, Format: "", Pattern: "", Minimum: nil, Maximum: nil, ExclusiveMinimum: nil, ExclusiveMaximum: nil, MinLength: nil, MaxLength: nil, MinItems: nil, MaxItems: nil, UniqueItems: false, Description: "", Examples: nil},
		},
		Required:             []string{"ok", "nonce"},
		AdditionalProperties: &falsy,
		ID:                   "",
		Schema:               "",
		PropertyOrder:        nil,
		Items:                nil,
		AllOf:                nil,
		Enum:                 nil,
		Const:                nil,
		Format:               "",
		Pattern:              "",
		Minimum:              nil,
		Maximum:              nil,
		ExclusiveMinimum:     nil,
		ExclusiveMaximum:     nil,
		MinLength:            nil,
		MaxLength:            nil,
		MinItems:             nil,
		MaxItems:             nil,
		UniqueItems:          false,
		Description:          "",
		Examples:             nil,
	}
}

// DeriveReasoningSupport maps completed default, enable, and disable
// observations to Loom's three-state reasoning model.
func DeriveReasoningSupport(defaultOn, canEnable, canDisable bool) loom.ReasoningSupport {
	switch {
	case canEnable && canDisable:
		return loom.ReasoningSupportToggleable
	case canEnable && !canDisable:
		return loom.ReasoningSupportAlwaysOn
	case !canEnable && canDisable:
		if defaultOn {
			return loom.ReasoningSupportToggleable
		}
		return loom.ReasoningSupportNone
	default:
		if defaultOn {
			return loom.ReasoningSupportAlwaysOn
		}
		return loom.ReasoningSupportNone
	}
}

// DeriveStructuredOutput maps completed behavior checks to the strongest
// supported structured-output mode.
func DeriveStructuredOutput(object, schema bool) loom.StructuredOutputMode {
	if schema {
		return loom.StructuredOutputJSONSchema
	}
	if object {
		return loom.StructuredOutputJSONObject
	}
	return loom.StructuredOutputNone
}

func validateEfforts(efforts []loom.ReasoningEffort) error {
	seen := make(map[loom.ReasoningEffort]struct{})
	for _, effort := range efforts {
		if !loom.ValidReasoningEffort(effort) {
			return fmt.Errorf("modelprobe: invalid reasoning effort %q", effort)
		}

		if _, ok := seen[effort]; ok {
			return fmt.Errorf("modelprobe: duplicate reasoning effort %q", effort)
		}
		seen[effort] = struct{}{}
	}
	return nil
}

func allConclusive(checks ...Check) bool {
	for _, check := range checks {
		if check.Outcome != OutcomePositive && check.Outcome != OutcomeNegative {
			return false
		}
	}
	return true
}

func outcomeForError(err error, classify ErrorClassifier) Outcome {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return OutcomeError
	}
	if classify != nil && classify(err) == ErrorUnsupported {
		return OutcomeNegative
	}
	return OutcomeError
}

func preview(content string) string {
	content = strings.TrimSpace(content)
	runes := []rune(content)
	if len(runes) > maxPreviewRunes {
		return string(runes[:maxPreviewRunes])
	}
	return content
}

// A provider rejection must identify the tested field; billing, authentication,
// availability and unrelated invalid parameters are inconclusive.
func outcomeForCheckError(name string, err error, classify ErrorClassifier) Outcome {
	if _, ok := errors.AsType[*loom.RequestValidationError](err); ok {
		return OutcomeError
	}
	if name == CheckReasoningDefault {
		return OutcomeError
	}
	if apiErr, ok := errors.AsType[*zhipuai.APIError](err); ok {
		field := "thinking"
		if strings.HasPrefix(name, "reasoning.effort.") {
			field = "reasoning_effort"
		}
		if strings.HasPrefix(name, "structured_output.") {
			field = "response_format"
		}
		if apiErr.RejectsCapability(field) {
			return OutcomeNegative
		}
		return OutcomeError
	}
	return outcomeForError(err, classify)
}

func effortCoverage(options Options) *EffortCoverage {
	c := &EffortCoverage{
		Source:                    "unknown",
		Limitations:               []string{"Request acceptance and returned reasoning do not prove independent native efforts."},
		CandidateCoverageComplete: false,
		UniverseKnown:             false,
		CandidateSource:           "",
		SourceURLs:                nil,
		Declared:                  nil,
		Candidates:                nil,
		Tested:                    nil,
		Untested:                  nil,
		Unresolved:                nil,
		Complete:                  false,
		NativeIndependenceProven:  false,
	}
	if options.DeclaredCapabilities != nil {
		c.UniverseKnown = options.DeclaredCapabilities.Reasoning != "" || options.DeclaredCapabilities.ReasoningEfforts != nil
		c.Source = "model_declaration"
		if options.DeclarationSource != "" {
			c.Source = options.DeclarationSource
		}
		c.SourceURLs = slices.Clone(options.DeclarationSourceURLs)
		c.Declared = slices.Clone(options.DeclaredCapabilities.ReasoningEfforts)
		c.Limitations = append(c.Limitations, "Only administrator-supplied efforts are tested; successful calls do not certify native semantics.")
	} else {
		c.Limitations = append(c.Limitations, "No explicit effort declaration; no effort candidates will be guessed.")
	}
	c.CandidateSource = c.Source
	c.Candidates = slices.Clone(c.Declared)
	if options.ReasoningEfforts != nil {
		c.CandidateSource = "explicit_candidates"
		c.Candidates = slices.Clone(options.ReasoningEfforts)
	}
	return c
}

func finalizeEffortCoverage(report *Report) {
	c := report.EffortCoverage
	if c == nil {
		return
	}
	c.Untested = nil
	for _, e := range append(slices.Clone(c.Declared), c.Candidates...) {
		if !slices.Contains(c.Tested, e) && !slices.Contains(c.Untested, e) {
			c.Untested = append(c.Untested, e)
		}
	}
	c.CandidateCoverageComplete = c.UniverseKnown && len(c.Untested) == 0 && len(c.Unresolved) == 0
	c.Complete = c.CandidateCoverageComplete
	report.Coverage.AcceptedReasoningEfforts = c.CandidateCoverageComplete
}

// Built-in adapters expose their serialized parameters. Custom models without
// this optional interface retain unknown wire evidence rather than a guess.
func requestEvidence(model loom.ChatModel, r loom.Reasoning) Evidence {
	e := Evidence{RequestedReasoning: ReasoningRequest{Mode: r.Mode, Effort: r.Effort}, Acceptance: acceptanceUnknown, RequestedResponseFormat: "", RequestedSchema: nil, ResponseModel: "", SentParameters: nil, SentParametersKnown: false, ReasoningTokensKnown: false, ReasoningTokens: 0, ReasoningContent: false, FinishReason: "", ResponsePreview: "", Error: ""}
	if inspector, ok := model.(interface {
		ReasoningRequestParameters(loom.Reasoning) (map[string]any, error)
	}); ok {
		if parameters, err := inspector.ReasoningRequestParameters(r); err == nil {
			e.SentParameters = parameters
			e.SentParametersKnown = true
		}
	}
	return e
}

// Request acceptance as Evidence records it.
const (
	acceptanceAccepted = "accepted"
	acceptanceUnknown  = "unknown"
)

func errorAcceptance(err error, outcome Outcome) string {
	if _, ok := errors.AsType[*loom.RequestValidationError](err); ok {
		return "local_rejected"
	}
	if outcome == OutcomeNegative {
		return "rejected"
	}
	return acceptanceUnknown
}
