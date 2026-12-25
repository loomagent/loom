// Package react provides a provider-neutral ReAct loop for Loom agents.
package react

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"strings"
	"time"

	"github.com/loomagent/loom"
)

// Config controls a ReAct run.
type Config struct {
	Model    loom.ChatModel
	Tools    *loom.ToolRegistry
	Messages []loom.Message
	// SensitiveFallback retries the same model request once when the primary
	// model reports a sensitive-content rejection.
	SensitiveFallback *SensitiveFallbackConfig

	// Reasoning is sent on every model call of the run, the streamed final
	// delivery included: providers may render history differently per reasoning
	// mode, so switching it for the final round would break the prompt cache.
	// Its zero value defaults to enabled.
	Reasoning loom.Reasoning
	// MaxSteps is the number of tool-capable model rounds. When reached, Run
	// performs one final tool-free soft-landing call. Zero means unlimited.
	MaxSteps uint64
	// MaxToolRounds limits batches that reserve at least one billable tool.
	// Free-only, terminal and entirely refused batches do not consume rounds.
	// Exhaustion withdraws billable tools from the plan, leaving free helpers and
	// terminals available; StableToolPrefix decides whether they stay on the wire.
	// Zero means unlimited. Use MaxSteps independently to bound all model rounds.
	MaxToolRounds uint64
	// MaxToolCalls limits billable tool reservations across the run.
	MaxToolCalls uint64
	// ToolCallLimits applies per-tool limits. Missing and zero values are unlimited.
	ToolCallLimits map[string]uint64
	// MaxConsecutiveRefusals bounds batches that are refused without executing anything: a batch
	// that bundles the terminal tool with others, or one whose calls are all over budget. A run
	// that keeps being refused makes no progress, and MaxSteps=0 means unlimited, so the
	// framework bounds the loop it introduced itself; zero uses
	// defaultMaxConsecutiveRefusals, and there is deliberately no way to switch it off.
	MaxConsecutiveRefusals uint64
	// MaxConsecutiveRepeatedCalls bounds consecutive executed tool calls with
	// identical tool name, canonicalized arguments, and identical output/error
	// digest. Zero uses [DefaultMaxConsecutiveRepeatedCalls]; negative disables
	// the guard (for hosts that own custom tool-phase boundaries).
	MaxConsecutiveRepeatedCalls int
	// SoftLandingPrompt is appended as a system message before the final call.
	SoftLandingPrompt string
	// ToolPhaseEndedPrompt is appended as a system message once the tool phase has ended, so the
	// model knows its next reply is the answer. Empty uses a default sentence.
	ToolPhaseEndedPrompt string
	// SoftLandingReserve forces the final tool-free call when the context
	// deadline is this close. Zero disables deadline-based soft landing.
	SoftLandingReserve time.Duration
	// DeadlineSoftLandingPrompt overrides SoftLandingPrompt only when the
	// deadline reserve triggers. Empty reuses SoftLandingPrompt.
	DeadlineSoftLandingPrompt string
	// Purpose prefixes model call span names and errors.
	Purpose string

	// StableToolPrefix sends the whole registry, in registry order, with every
	// request of the run, including the final round. Providers that render tool
	// definitions into the prompt then see one unchanged prefix for the whole run
	// and keep hitting their prompt cache, instead of recomputing everything when
	// a budget withdraws a tool or the final round drops them all.
	//
	// What the model may call is still the plan: a call to a tool outside it is
	// refused at execution with its budget reason, and a round whose plan has no
	// tools (the final round in particular) carries them with ToolChoice auto
	// only for the prefix. Such a round never executes a tool: when the model
	// calls one before writing any answer, the call is discarded and the round
	// is asked again with PrefixToolCallPrompt appended, up to
	// MaxPrefixToolCallRetries times, before one last request without tools. A
	// streamed final answer that has already started is kept, and calls after
	// it are discarded. A model that keeps calling withdrawn tools until
	// MaxConsecutiveRefusals ends the tool phase with reason tool_budget
	// instead of failing the run.
	StableToolPrefix bool
	// PrefixToolCallPrompt is appended as a system message when a tool-free
	// round under StableToolPrefix called a tool. Empty uses a default sentence.
	PrefixToolCallPrompt string
	// MaxPrefixToolCallRetries bounds the retries of a tool-free round that
	// called a tool under StableToolPrefix. Zero uses
	// defaultMaxPrefixToolCallRetries.
	MaxPrefixToolCallRetries uint64
	// EmptyAnswerPrompt is appended as a system message when a streamed final
	// round ended normally without any answer text, typically with the whole
	// reply in the reasoning. The round is then asked once more, otherwise
	// unchanged; no answer item was opened, so nothing has to be retracted.
	// Empty uses a default sentence.
	EmptyAnswerPrompt string

	// CallModel replaces research/buffered calls only. Final streamed delivery
	// always uses StreamLLMToFinalAnswer, without host retries or fallback; the
	// only repeat is the StableToolPrefix retry of a discarded tool call.
	CallModel ModelCaller
	// PrepareModelCallContext runs after policies have determined the final phase,
	// immediately before either the custom caller or streamed final delivery. It
	// must return a child of ctx. The returned context belongs only to that call;
	// policies and tool execution continue with the original run context.
	PrepareModelCallContext ModelCallContextPreparer
	// ReserveTools admits one immutable snapshot of the accepted tool batch,
	// after runtime budget checks and before any accepted tool is executed.
	// Hosts can atomically persist reservations here. An error stops the run
	// without executing the batch. Nil keeps in-memory reservation behavior.
	ReserveTools ToolBatchReserver
	// ExecuteTools schedules already reserved calls against the visible registry.
	ExecuteTools ToolExecutor
	// MaxTokens is applied to every request, including final delivery.
	MaxTokens *int

	StepPolicies       []StepPolicy
	AfterToolsPolicies []AfterToolsPolicy
	FinishPolicies     []FinishPolicy
	// TransformToolResults may compact or redact results before they are sent
	// back to the model. The original results remain visible to policies.
	TransformToolResults func([]loom.ToolExecResult) []loom.ToolExecResult
}

// ModelCaller performs one non-delivery model call, including host fallback if
// configured. State.Step is zero-based. Returning nil without an error is invalid.
type ModelCaller func(context.Context, loom.Writer, State, string, loom.ChatModel, loom.ChatRequest) (*loom.ChatResponse, error)

// ModelCallInfo describes the settled ReAct plan. Step is zero-based; it counts
// ReAct iterations, not provider retries or fallback invocations.
type ModelCallInfo struct {
	Step               uint64
	Purpose            string
	IsFinalStep        bool
	FinalizationReason string
}

// ModelCallContextPreparer attaches host-owned metadata or rejects admission.
// It runs once per ReAct iteration, including tool-free final delivery.
type ModelCallContextPreparer func(context.Context, ModelCallInfo) (context.Context, error)

// ToolExecutor executes each input call once and returns one result per call in
// the same order. The registry contains only this step's visible tools. Budget
// reservation and terminal isolation happen before this extension runs. Each
// tool's per-call limit is enforced by [loom.Tool.Invoke], so an executor that
// invokes tools itself is bound by it just as [loom.ExecuteToolCalls] is.
type ToolExecutor func(context.Context, loom.Writer, State, *loom.ToolRegistry, []loom.ToolCall) ([]loom.ToolExecResult, error)

// SensitiveFallbackConfig configures a provider-neutral fallback for content
// filtering. Configured IDs are compared exactly only to avoid retrying an
// administrator-configured identical route; model display names are not used
// to infer route identity.
type SensitiveFallbackConfig struct {
	Model           loom.ChatModel
	PrimaryModelID  string
	FallbackModelID string
}

// State is the observable state supplied to policies.
type State struct {
	Step      uint64
	Messages  []loom.Message
	ToolInfos []loom.ToolInfo
	// ToolRoundsUsed counts batches with at least one billable reservation.
	ToolRoundsUsed uint64
	ToolCallsUsed  uint64
	ToolUses       map[string]uint64
	// ToolPhaseEnded reports that a terminal tool has succeeded: no tool is available from the
	// next call on, and its content is the final answer.
	ToolPhaseEnded bool
}

// StepPlan describes the next model call and may be modified by StepPolicy.
type StepPlan struct {
	Messages    []loom.Message
	Tools       []loom.ToolInfo
	ToolChoice  *loom.ToolChoice
	IsFinalStep bool
}

// StepPolicy runs before every model call.
type StepPolicy interface {
	PrepareStep(ctx context.Context, state State, plan *StepPlan) error
}

// StepPolicyFunc adapts a function to StepPolicy.
type StepPolicyFunc func(context.Context, State, *StepPlan) error

func (f StepPolicyFunc) PrepareStep(ctx context.Context, state State, plan *StepPlan) error {
	return f(ctx, state, plan)
}

// AfterToolsPolicy runs after a model round's tools have completed.
type AfterToolsPolicy interface {
	AfterTools(ctx context.Context, w loom.Writer, state State, results []loom.ToolExecResult) (AfterToolsDecision, error)
}

// AfterToolsPolicyFunc adapts a function to AfterToolsPolicy.
type AfterToolsPolicyFunc func(context.Context, loom.Writer, State, []loom.ToolExecResult) (AfterToolsDecision, error)

func (f AfterToolsPolicyFunc) AfterTools(ctx context.Context, w loom.Writer, state State, results []loom.ToolExecResult) (AfterToolsDecision, error) {
	return f(ctx, w, state, results)
}

// AfterToolsDecision may replace the accumulated messages or stop the loop.
type AfterToolsDecision struct {
	Messages     []loom.Message
	Stop         bool
	FinalContent string
}

// FinishPolicy runs when a model attempts to finish without tool calls.
type FinishPolicy interface {
	BeforeFinish(ctx context.Context, state State, response *loom.ChatResponse) (FinishDecision, error)
}

// FinishPolicyFunc adapts a function to FinishPolicy.
type FinishPolicyFunc func(context.Context, State, *loom.ChatResponse) (FinishDecision, error)

func (f FinishPolicyFunc) BeforeFinish(ctx context.Context, state State, response *loom.ChatResponse) (FinishDecision, error) {
	return f(ctx, state, response)
}

// FinishDecision may reject a finish and continue with an additional system
// instruction.
type FinishDecision struct {
	Continue    bool
	Instruction string
}

// Result describes the completed loop.
type Result struct {
	FinalContent string
	// FinalAnswerCommitted is true only when RunToFinalAnswer has streamed and
	// committed the answer. The caller must not write it a second time.
	FinalAnswerCommitted bool
	// FinalizationReason identifies how the streaming final phase was entered.
	// Values are terminal_tool, natural_finish, tool_budget,
	// repeated_tool_calls, step_limit, deadline, no_tools, and policy. It is
	// empty for a buffered natural finish.
	FinalizationReason string
	Messages           []loom.Message
	SoftLanded         bool
	Steps              uint64
	// ToolPhaseEnded reports that the run ended in the final, tool-free phase.
	ToolPhaseEnded bool
	// EndedByTool names the terminal tool that ended the phase. It is empty for
	// natural finishes, policy stops, and budget boundaries.
	EndedByTool string
	// FinalTools are the tool definitions carried by the request that produced
	// FinalContent. A later call that continues from Messages with the same
	// tools reuses the prompt prefix. It is empty when that request had none.
	FinalTools []loom.ToolInfo
	// PrefixToolCallRetries counts the final-round requests asked again because
	// the model called a prefix-only tool under StableToolPrefix.
	PrefixToolCallRetries uint64
	// EmptyAnswerRetries counts the final rounds asked again because they
	// ended without any answer text; see Config.EmptyAnswerPrompt.
	EmptyAnswerRetries uint64
}

// RefusedBatchesError reports that consecutive batches were refused without executing anything, so
// the run stopped instead of asking a model again that was making no progress. The refusals were
// written as tool results before this error was returned, so the conversation stays intact for
// whatever the caller does next.
type RefusedBatchesError struct {
	Refusals uint64
	Reason   string
}

func (e *RefusedBatchesError) Error() string {
	return fmt.Sprintf("react: %d consecutive batches were refused without executing anything (last refusal: %s)", e.Refusals, e.Reason)
}

// defaultMaxConsecutiveRefusals is the bound a run uses when the caller sets none.
const defaultMaxConsecutiveRefusals = 3

// reasonToolBudget is the FinalizationReason of a run whose research budget ended the tool phase.
const reasonToolBudget = "tool_budget"

// defaultMaxPrefixToolCallRetries is the bound a run uses when the caller sets none.
const defaultMaxPrefixToolCallRetries = 2

// defaultPrefixToolCallPrompt answers a tool call in a round whose tools are only a prompt prefix.
const defaultPrefixToolCallPrompt = "No tool can be called in this round; that tool call was not executed. Do not call any tool. Write the answer now from the information already gathered."

// ErrToolCallInFinalPhase reports a model that asked for a tool in a round that has none. The
// final phase removes tools precisely so the answer cannot be interleaved with one, so the call
// is not executed: the caller decides whether to ask for the answer again.
var ErrToolCallInFinalPhase = loom.ErrToolCallInFinalAnswer

// Run executes a ReAct loop, streaming model output and tool events through w.
// It does not call Writer.FinalAnswer; the caller owns the surrounding Turn's
// completion semantics.
func Run(ctx context.Context, w loom.Writer, cfg Config) (*Result, error) {
	return run(ctx, w, nil, cfg)
}

// RunToFinalAnswer executes a ReAct loop and commits its final response through
// the TurnWriter. Both reasoning and content are streamed as they arrive.
// A successful terminal tool, an accepted natural finish, an after-tools stop,
// or a budget boundary enters a new tool-free model round. Natural finish text
// is retained only as a draft in model context; no tool call is fabricated.
// Choosing this entry point explicitly permits finalization without a terminal
// tool, so use Run when a terminal tool carries a mandatory business contract.
// Reasoning must be explicitly configured and is used unchanged by the final
// tool-free delivery call. Final stream errors propagate without automatically
// retrying or switching models after partial delivery.
func RunToFinalAnswer(ctx context.Context, w loom.TurnWriter, cfg Config) (*Result, error) {
	if w == nil {
		return nil, errors.New("react: TurnWriter is required")
	}
	if cfg.Reasoning.Mode == "" {
		return nil, errors.New("react: Reasoning must be explicitly configured")
	}
	return run(ctx, w, w, cfg)
}

func run(ctx context.Context, w loom.Writer, finalWriter loom.TurnWriter, cfg Config) (*Result, error) {
	r, err := newRunner(w, finalWriter, cfg)
	if err != nil {
		return nil, err
	}
	for step := uint64(0); ; step++ {
		if errErr := ctx.Err(); errErr != nil {
			return nil, errErr
		}
		result, done, stepErr := r.runStep(ctx, step)
		if stepErr != nil {
			return nil, stepErr
		}
		if done {
			return result, nil
		}
	}
}

// runner holds the configuration derived once per run and the state carried
// from one ReAct step to the next.
type runner struct {
	w             loom.Writer
	finalWriter   loom.TurnWriter
	cfg           Config
	purpose       string
	reasoning     loom.Reasoning
	allTools      []loom.ToolInfo
	freeTools     map[string]bool
	terminalTools map[string]bool
	maxRefusals   uint64
	repeatGuard   repeatCallGuard
	// A registry that still offers a phase-ending tool must not be force-finalized
	// by research exhaustion: the model is instructed to end the phase through that
	// tool on its own, and a tool-free soft landing would bypass it.
	hasPhaseEnd bool

	refusedInARow uint64
	// lastRequestTools are the tool definitions of the latest model request.
	lastRequestTools []loom.ToolInfo
	// prefixToolCallRetries and emptyAnswerRetries count the final-round
	// requests asked again, reported on Result.
	prefixToolCallRetries uint64
	emptyAnswerRetries    uint64
	toolPhaseEnded        bool
	endedByTool           string
	finalizationReason    string
	msgs                  []loom.Message
	uses                  map[string]uint64
	totalUses             uint64
	toolRounds            uint64
}

func newRunner(w loom.Writer, finalWriter loom.TurnWriter, cfg Config) (*runner, error) {
	if err := validateRunConfig(w, cfg); err != nil {
		return nil, err
	}
	purpose := strings.TrimSpace(cfg.Purpose)
	if purpose == "" {
		purpose = "react"
	}
	reasoning, err := resolveRunReasoning(cfg, finalWriter != nil)
	if err != nil {
		return nil, err
	}
	allTools, freeTools, terminalTools, err := runTools(cfg, purpose)
	if err != nil {
		return nil, err
	}
	maxRefusals := cfg.MaxConsecutiveRefusals
	if maxRefusals == 0 {
		maxRefusals = defaultMaxConsecutiveRefusals
	}
	return &runner{
		w:                     w,
		finalWriter:           finalWriter,
		cfg:                   cfg,
		purpose:               purpose,
		reasoning:             reasoning,
		allTools:              allTools,
		freeTools:             freeTools,
		terminalTools:         terminalTools,
		maxRefusals:           maxRefusals,
		repeatGuard:           newRepeatCallGuard(cfg.MaxConsecutiveRepeatedCalls),
		hasPhaseEnd:           len(terminalTools) > 0,
		refusedInARow:         0,
		lastRequestTools:      nil,
		prefixToolCallRetries: 0,
		emptyAnswerRetries:    0,
		toolPhaseEnded:        false,
		endedByTool:           "",
		finalizationReason:    "",
		msgs:                  append([]loom.Message(nil), cfg.Messages...),
		uses:                  make(map[string]uint64, len(cfg.ToolCallLimits)),
		totalUses:             0,
		toolRounds:            0,
	}, nil
}

func validateRunConfig(w loom.Writer, cfg Config) error {
	if cfg.Model == nil {
		return errors.New("react: Model is required")
	}
	if cfg.Tools == nil {
		return errors.New("react: Tools is required")
	}
	if w == nil {
		return errors.New("react: Writer is required")
	}
	if cfg.CallModel != nil && cfg.SensitiveFallback != nil {
		return errors.New("react: CallModel owns fallback; do not also configure SensitiveFallback")
	}
	return nil
}

// resolveRunReasoning validates the configured reasoning against the model
// before a streamed run starts and fills the enabled default.
func resolveRunReasoning(cfg Config, streamsFinal bool) (loom.Reasoning, error) {
	reasoning := cfg.Reasoning
	if streamsFinal {
		provider, modelName := loom.SplitModelName(cfg.Model.Name())
		if _, err := loom.ResolveModelReasoning(provider, modelName, cfg.Model.Capabilities(), reasoning); err != nil {
			return loom.Reasoning{}, err
		}
	}
	if reasoning.Mode == "" {
		reasoning.Mode = loom.ReasoningModeEnabled
	}
	return reasoning, nil
}

// runTools snapshots the registry metadata for one run and classifies free and
// terminal tools, rejecting limits that could never take effect.
func runTools(cfg Config, purpose string) ([]loom.ToolInfo, map[string]bool, map[string]bool, error) {
	// InfoList returns copies, so this run's snapshot can be decorated without
	// touching the shared registry.
	allTools := cfg.Tools.InfoList()
	for i := range allTools {
		if allTools[i].EndsToolPhase {
			allTools[i].Description = loom.PhaseEndToolDescription
		}
	}
	freeTools := make(map[string]bool)
	terminalTools := terminalToolNames(allTools)
	for name := range terminalTools {
		if _, set := cfg.ToolCallLimits[name]; set {
			return nil, nil, nil, fmt.Errorf("%s: phase-ending tool %q cannot have a tool limit", purpose, name)
		}
	}
	for _, info := range allTools {
		if info.Billable {
			continue
		}
		freeTools[info.Name] = true
		// A free tool ignores business budgets by design; a per-tool limit
		// on it would be silently ineffective, so the combination is invalid.
		if _, set := cfg.ToolCallLimits[info.Name]; set && !terminalTools[info.Name] {
			return nil, nil, nil, fmt.Errorf("%s: free tool %q cannot have a tool limit", purpose, info.Name)
		}
	}
	return allTools, freeTools, terminalTools, nil
}

// runStep performs one ReAct iteration. It reports done with the result when
// the run is complete; otherwise the loop continues with the next step.
func (r *runner) runStep(ctx context.Context, step uint64) (*Result, bool, error) {
	state := snapshotState(step, r.msgs, r.allTools, r.totalUses, r.toolRounds, r.uses, r.toolPhaseEnded)
	plan, err := r.planStep(ctx, step, state)
	if err != nil {
		return nil, true, err
	}
	state.Messages = append([]loom.Message(nil), plan.Messages...)

	response, err := r.callModel(ctx, step, state, &plan)
	if err != nil {
		return nil, true, err
	}
	if plan.IsFinalStep {
		result, finalErr := r.finalResult(step, plan, response)
		return result, true, finalErr
	}
	if len(response.ToolCalls) == 0 {
		return r.handleFinish(ctx, step, state, plan, response)
	}
	return r.handleToolCalls(ctx, step, state, plan, response)
}

// planStep builds the plan for the next model call, applies step policies and
// settles whether the round is final.
func (r *runner) planStep(ctx context.Context, step uint64, state State) (StepPlan, error) {
	plan := StepPlan{
		Messages:    append([]loom.Message(nil), r.msgs...),
		Tools:       availableTools(r.allTools, r.cfg, r.totalUses, r.toolRounds, r.uses),
		ToolChoice:  nil,
		IsFinalStep: false,
	}
	finalPrompt := r.boundaryPrompt(ctx, step, &plan)
	if r.finalWriter == nil && finalPrompt != "" {
		plan.Messages = append(plan.Messages, systemMessage(finalPrompt))
	}
	finalPlanned := plan.IsFinalStep
	for _, policy := range r.cfg.StepPolicies {
		if policy != nil {
			if prepareStepErr := policy.PrepareStep(ctx, state, &plan); prepareStepErr != nil {
				return StepPlan{}, fmt.Errorf("%s: step %d policy: %w", r.purpose, step+1, prepareStepErr)
			}
		}
	}
	if plan.ToolChoice != nil && plan.ToolChoice.Mode == loom.ToolChoiceNone {
		plan.Tools = nil
	}
	if r.finalWriter != nil && len(plan.Tools) == 0 {
		plan.IsFinalStep = true
	}
	// Policies may transform context but cannot reopen a completed phase or
	// leave tools attached to a round they designate as final.
	if finalPlanned || plan.IsFinalStep {
		r.sealFinalPlan(&plan, finalPrompt)
	}
	if len(plan.Tools) == 0 && plan.ToolChoice == nil {
		plan.ToolChoice = &loom.ToolChoice{Mode: loom.ToolChoiceNone, Name: ""}
	}
	return plan, nil
}

// boundaryPrompt closes the tool phase on plan when the run has reached one of
// its boundaries, and returns the prompt that announces the final round.
func (r *runner) boundaryPrompt(ctx context.Context, step uint64, plan *StepPlan) string {
	loopLimitReached := r.cfg.MaxSteps > 0 && step >= r.cfg.MaxSteps
	deadlineNear := false
	if deadline, ok := ctx.Deadline(); ok && r.cfg.SoftLandingReserve > 0 {
		deadlineNear = time.Until(deadline) <= r.cfg.SoftLandingReserve
	}
	var finalPrompt string
	switch {
	case r.toolPhaseEnded || r.finalizationReason != "":
		// The tool phase is over: every later request carries no tools, so its content is
		// the answer by construction, and the phase cannot be reopened.
		closeToolPhase(plan)
		if r.finalizationReason == reasonRepeatedToolCalls || r.finalizationReason == reasonToolBudget {
			finalPrompt = r.softLandingPrompt(false)
		} else {
			finalPrompt = r.toolPhaseEndedPrompt()
		}
	case loopLimitReached || deadlineNear:
		r.finalizationReason = "step_limit"
		if deadlineNear {
			r.finalizationReason = "deadline"
		}
		closeToolPhase(plan)
		finalPrompt = r.softLandingPrompt(deadlineNear)
	}
	if r.finalWriter != nil && !plan.IsFinalStep && (len(r.allTools) == 0 || researchBudgetExhausted(r.allTools, plan.Tools) && !r.hasPhaseEnd) {
		finalPrompt = r.budgetBoundary(plan)
	}
	return finalPrompt
}

func (r *runner) softLandingPrompt(deadlineNear bool) string {
	prompt := r.cfg.SoftLandingPrompt
	if deadlineNear && strings.TrimSpace(r.cfg.DeadlineSoftLandingPrompt) != "" {
		prompt = r.cfg.DeadlineSoftLandingPrompt
	}
	if r.finalWriter != nil && strings.TrimSpace(prompt) == "" {
		prompt = defaultToolPhaseEndedPrompt
	}
	return strings.TrimSpace(prompt)
}

func (r *runner) budgetBoundary(plan *StepPlan) string {
	r.finalizationReason = reasonToolBudget
	if len(r.allTools) == 0 {
		r.finalizationReason = "no_tools"
	}
	closeToolPhase(plan)
	prompt := strings.TrimSpace(r.cfg.SoftLandingPrompt)
	if len(r.allTools) == 0 {
		prompt = strings.TrimSpace(r.cfg.ToolPhaseEndedPrompt)
	}
	if prompt == "" {
		prompt = defaultToolPhaseEndedPrompt
	}
	return prompt
}

func (r *runner) toolPhaseEndedPrompt() string {
	prompt := strings.TrimSpace(r.cfg.ToolPhaseEndedPrompt)
	if prompt == "" {
		prompt = defaultToolPhaseEndedPrompt
	}
	return prompt
}

func (r *runner) sealFinalPlan(plan *StepPlan, finalPrompt string) {
	closeToolPhase(plan)
	if r.finalizationReason == "" {
		r.finalizationReason = "policy"
	}
	if r.finalWriter == nil {
		return
	}
	if finalPrompt == "" {
		finalPrompt = r.toolPhaseEndedPrompt()
	}
	plan.Messages = append(plan.Messages, systemMessage(finalPrompt))
}

// callModel sends the planned request through final delivery, the host caller
// or the default streamed call, and validates the response. Under
// StableToolPrefix a tool-free plan is retried in place when the model calls a
// prefix-only tool, and a streamed final round without any answer text is asked
// once more; plan.Messages then also carries the appended reminders.
func (r *runner) callModel(ctx context.Context, step uint64, state State, plan *StepPlan) (*loom.ChatResponse, error) {
	stepPurpose := fmt.Sprintf("%s.step_%d", r.purpose, step+1)
	request, prefixOnly := r.planRequest(plan)
	callCtx, err := r.modelCallContext(ctx, step, stepPurpose, plan.IsFinalStep)
	if err != nil {
		return nil, err
	}
	slot := &effectiveMessagesSlot{messages: nil, set: false}
	callCtx = context.WithValue(callCtx, effectiveMessagesKey{}, slot)
	retries := r.cfg.MaxPrefixToolCallRetries
	if retries == 0 {
		retries = defaultMaxPrefixToolCallRetries
	}
	prefixAttempts := uint64(0)
	askedAgainForEmptyAnswer := false
	for {
		r.lastRequestTools = request.Tools
		response, callErr := r.callOnce(callCtx, state, stepPurpose, plan.IsFinalStep, request)
		if slot.set {
			request.Messages = slot.messages
			slot.set = false
		}
		if !askedAgainForEmptyAnswer && r.askAgainForEmptyAnswer(plan, callErr, response, &request) {
			askedAgainForEmptyAnswer = true
			continue
		}
		calledPrefixTool := prefixOnly && (errors.Is(callErr, loom.ErrToolCallInFinalAnswer) || callErr == nil && response != nil && len(response.ToolCalls) > 0)
		if !calledPrefixTool {
			plan.Messages = request.Messages
			if callErr != nil {
				return nil, fmt.Errorf("%s: step %d model: %w", r.purpose, step+1, callErr)
			}
			return r.validateResponse(step, response)
		}
		r.prefixToolCallRetries++
		if prefixAttempts >= retries {
			// The prefix keeps being mistaken for an invitation: give up the
			// cache for this round and send it without tools.
			prefixOnly = false
			request.Tools = nil
			request.ToolChoice = &loom.ToolChoice{Mode: loom.ToolChoiceNone, Name: ""}
			continue
		}
		prefixAttempts++
		request.Messages = append(append([]loom.Message(nil), request.Messages...), systemMessage(r.prefixToolCallPrompt()))
	}
}

// planRequest builds the model request for plan. Under StableToolPrefix it
// carries every tool, and reports whether those tools are only a prompt prefix
// because the plan offers none.
func (r *runner) planRequest(plan *StepPlan) (loom.ChatRequest, bool) {
	request := loom.ChatRequest{
		Messages:         plan.Messages,
		Tools:            plan.Tools,
		ToolChoice:       plan.ToolChoice,
		Reasoning:        r.reasoning,
		MaxTokens:        r.cfg.MaxTokens,
		Temperature:      nil,
		TopP:             nil,
		Stop:             nil,
		ResponseFormat:   "",
		StructuredOutput: nil,
	}
	if !r.cfg.StableToolPrefix || len(r.allTools) == 0 {
		return request, false
	}
	request.Tools = r.allTools
	if request.ToolChoice == nil || request.ToolChoice.Mode == loom.ToolChoiceNone {
		request.ToolChoice = &loom.ToolChoice{Mode: loom.ToolChoiceAuto, Name: ""}
	}
	return request, len(plan.Tools) == 0
}

// askAgainForEmptyAnswer prepares one more request when a streamed final
// round ended without any answer text, typically with the whole reply in the
// reasoning, which the user already received as reasoning. No answer item was
// opened, so the round is asked again, unchanged except for an appended
// reminder.
func (r *runner) askAgainForEmptyAnswer(plan *StepPlan, callErr error, response *loom.ChatResponse, request *loom.ChatRequest) bool {
	if !plan.IsFinalStep || r.finalWriter == nil || !noAnswerStarted(callErr, response) {
		return false
	}
	r.emptyAnswerRetries++
	request.Messages = append(append([]loom.Message(nil), request.Messages...), systemMessage(r.emptyAnswerPrompt()))
	return true
}

func (r *runner) emptyAnswerPrompt() string {
	if prompt := strings.TrimSpace(r.cfg.EmptyAnswerPrompt); prompt != "" {
		return prompt
	}
	return defaultEmptyAnswerPrompt
}

type effectiveMessagesKey struct{}

type effectiveMessagesSlot struct {
	messages []loom.Message
	set      bool
}

// SetEffectiveRequestMessages lets a [Config.CallModel] hook (such as P3
// context-window overflow recovery) report the compacted message slice that
// actually succeeded for the current model call. When set, the runner rebases
// the current step's plan.Messages onto it before handleFinish, handleToolCalls,
// or finalResult runs, so both tool-calling and no-tool finish paths retain the
// compacted history.
func SetEffectiveRequestMessages(ctx context.Context, messages []loom.Message) {
	if ctx == nil {
		return
	}
	if slot, ok := ctx.Value(effectiveMessagesKey{}).(*effectiveMessagesSlot); ok && slot != nil {
		slot.messages = append([]loom.Message(nil), messages...)
		slot.set = true
	}
}

func (r *runner) callOnce(ctx context.Context, state State, stepPurpose string, isFinalStep bool, request loom.ChatRequest) (*loom.ChatResponse, error) {
	switch {
	case isFinalStep && r.finalWriter != nil:
		return loom.StreamLLMToFinalAnswer(ctx, r.finalWriter, stepPurpose, r.cfg.Model, request)
	case r.cfg.CallModel != nil:
		return r.cfg.CallModel(ctx, r.w, state, stepPurpose, r.cfg.Model, request)
	default:
		return streamWithSensitiveFallback(ctx, r.w, stepPurpose, r.cfg.Model, request, r.cfg.SensitiveFallback)
	}
}

func (r *runner) validateResponse(step uint64, response *loom.ChatResponse) (*loom.ChatResponse, error) {
	if response == nil {
		return nil, fmt.Errorf("%s: model returned nil response", r.purpose)
	}
	if validateFinishReasonErr := validateFinishReason(response.FinishReason); validateFinishReasonErr != nil {
		return nil, fmt.Errorf("%s: step %d: %w", r.purpose, step+1, validateFinishReasonErr)
	}
	return response, nil
}

func (r *runner) prefixToolCallPrompt() string {
	if prompt := strings.TrimSpace(r.cfg.PrefixToolCallPrompt); prompt != "" {
		return prompt
	}
	return defaultPrefixToolCallPrompt
}

func (r *runner) modelCallContext(ctx context.Context, step uint64, stepPurpose string, isFinalStep bool) (context.Context, error) {
	if r.cfg.PrepareModelCallContext == nil {
		return ctx, nil
	}
	callCtx, err := r.cfg.PrepareModelCallContext(ctx, ModelCallInfo{
		Step: step, Purpose: stepPurpose, IsFinalStep: isFinalStep,
		FinalizationReason: r.finalizationReason,
	})
	if err != nil {
		return nil, fmt.Errorf("%s: step %d model context: %w", r.purpose, step+1, err)
	}
	if callCtx == nil {
		return nil, fmt.Errorf("%s: step %d model context is nil", r.purpose, step+1)
	}
	return callCtx, nil
}

func (r *runner) finalResult(step uint64, plan StepPlan, response *loom.ChatResponse) (*Result, error) {
	// A final phase has no tools to call: a tool call here is not executed, and the
	// caller decides whether to ask for the answer again.
	if len(response.ToolCalls) > 0 {
		return nil, fmt.Errorf("%s: step %d: %w", r.purpose, step+1, ErrToolCallInFinalPhase)
	}
	return &Result{
		FinalContent:         response.Content,
		FinalAnswerCommitted: r.finalWriter != nil,
		FinalizationReason:   r.finalizationReason,
		Messages:             appendResponse(plan.Messages, response),
		SoftLanded:           (r.finalWriter == nil && !r.toolPhaseEnded) || r.finalizationReason == "step_limit" || r.finalizationReason == "deadline" || r.finalizationReason == reasonToolBudget || r.finalizationReason == reasonRepeatedToolCalls,
		Steps:                step + 1,
		ToolPhaseEnded:       true,
		EndedByTool:          r.endedByTool,
		FinalTools:           r.lastRequestTools,

		PrefixToolCallRetries: r.prefixToolCallRetries,
		EmptyAnswerRetries:    r.emptyAnswerRetries,
	}, nil
}

// handleFinish runs finish policies for a response without tool calls and
// either continues the loop or completes the run.
func (r *runner) handleFinish(ctx context.Context, step uint64, state State, plan StepPlan, response *loom.ChatResponse) (*Result, bool, error) {
	continued, err := r.applyFinishPolicies(ctx, step, state, plan, response)
	if err != nil {
		return nil, true, err
	}
	if continued {
		return nil, false, nil
	}
	if r.finalWriter != nil {
		if response.FinishReason != loom.FinishReasonStop {
			return nil, true, fmt.Errorf("%s: natural finish requires a normal stop, got %q", r.purpose, response.FinishReason)
		}
		r.finalizationReason = "natural_finish"
		if strings.TrimSpace(response.Content) == "" {
			// Nothing to keep as a draft, typically a reply written entirely
			// into the reasoning: the final round asks for the answer.
			r.msgs = plan.Messages
			return nil, false, nil
		}
		r.msgs = appendResponse(plan.Messages, response)
		r.msgs = append(r.msgs, systemMessage("The preceding answer is an undelivered draft. The next response is the final answer for the user."))
		return nil, false, nil
	}
	return &Result{FinalContent: response.Content, Messages: appendResponse(plan.Messages, response), Steps: step + 1, FinalAnswerCommitted: false, FinalizationReason: "", SoftLanded: false, ToolPhaseEnded: false, EndedByTool: "", FinalTools: r.lastRequestTools, PrefixToolCallRetries: r.prefixToolCallRetries, EmptyAnswerRetries: r.emptyAnswerRetries}, true, nil
}

// applyFinishPolicies reports whether a finish policy rejected the finish, in
// which case the loop continues with the policy's instruction.
func (r *runner) applyFinishPolicies(ctx context.Context, step uint64, state State, plan StepPlan, response *loom.ChatResponse) (bool, error) {
	for _, policy := range r.cfg.FinishPolicies {
		if policy == nil {
			continue
		}
		decision, beforeFinishErr := policy.BeforeFinish(ctx, state, response)
		if beforeFinishErr != nil {
			return false, fmt.Errorf("%s: step %d finish policy: %w", r.purpose, step+1, beforeFinishErr)
		}
		if decision.Continue {
			r.msgs = appendResponse(plan.Messages, response)
			if instruction := strings.TrimSpace(decision.Instruction); instruction != "" {
				r.msgs = append(r.msgs, systemMessage(instruction))
			}
			return true, nil
		}
	}
	return false, nil
}

// handleToolCalls executes or refuses the requested batch, runs after-tools
// policies and bounds consecutive refused batches.
func (r *runner) handleToolCalls(ctx context.Context, step uint64, state State, plan StepPlan, response *loom.ChatResponse) (*Result, bool, error) {
	results, executedPositions, lastRefusal, err := r.runBatch(ctx, step, state, plan, response.ToolCalls)
	if err != nil {
		return nil, true, err
	}
	promptResults := results
	if r.cfg.TransformToolResults != nil {
		promptResults = r.cfg.TransformToolResults(append([]loom.ToolExecResult(nil), results...))
	}
	r.msgs = loom.AppendAssistantTurn(plan.Messages, response, promptResults)

	afterState := snapshotState(step, r.msgs, r.allTools, r.totalUses, r.toolRounds, r.uses, r.toolPhaseEnded)
	result, done, err := r.applyAfterToolsPolicies(ctx, step, afterState, results)
	if err != nil || done {
		return result, true, err
	}
	// A batch that ran nothing is not progress: the model may be asking for tools it cannot
	// have, or bundling the terminal tool with others, and the loop this framework added
	// would otherwise spin until MaxSteps, which is unlimited when the caller sets none.
	if r.finalWriter != nil && r.finalizationReason != "" {
		return nil, false, nil
	}
	if len(executedPositions) > 0 {
		r.refusedInARow = 0
		if r.repeatGuard.observe(results, executedPositions) {
			r.finalizationReason = reasonRepeatedToolCalls
		}
		return nil, false, nil
	}
	r.refusedInARow++
	if r.refusedInARow >= r.maxRefusals && r.cfg.StableToolPrefix && (lastRefusal == refusalBudgetExhausted || lastRefusal == refusalNotAvailable) {
		// Under StableToolPrefix the withdrawn tools stay defined, so a model that keeps
		// calling them is what a hidden tool used to prevent: end the tool phase as the
		// budget boundary would, instead of failing the run.
		r.finalizationReason = reasonToolBudget
		r.refusedInARow = 0
		return nil, false, nil
	}
	if r.refusedInARow >= r.maxRefusals {
		return nil, true, fmt.Errorf("%s: step %d: %w", r.purpose, step+1, &RefusedBatchesError{Refusals: r.refusedInARow, Reason: lastRefusal})
	}
	return nil, false, nil
}

// runBatch refuses a batch that mixes a terminal tool with other calls, and
// otherwise executes it within the run's budgets.
func (r *runner) runBatch(ctx context.Context, step uint64, state State, plan StepPlan, calls []loom.ToolCall) ([]loom.ToolExecResult, []int, string, error) {
	if reason := mixedTerminalBatch(calls, r.terminalTools); reason != "" {
		// Nothing in this batch runs; every call still gets a result, because the next
		// request is invalid without one per call id.
		results := make([]loom.ToolExecResult, 0, len(calls))
		for _, call := range calls {
			result, rejectToolCallErr := rejectToolCall(ctx, r.w, call, "terminal_tool_not_alone", reason)
			if rejectToolCallErr != nil {
				return nil, nil, "", fmt.Errorf("%s: step %d reject batch: %w", r.purpose, step+1, rejectToolCallErr)
			}
			results = append(results, result)
		}
		return results, nil, "terminal_tool_not_alone", nil
	}
	previousUses := r.totalUses
	results, executedPositions, lastRefusal, err := executeStepTools(ctx, r.w, state, r.cfg, plan.Tools, calls, &r.totalUses, r.uses, r.freeTools, r.terminalTools)
	if r.totalUses > previousUses {
		r.toolRounds++
	}
	if err != nil {
		return nil, nil, "", fmt.Errorf("%s: step %d tools: %w", r.purpose, step+1, err)
	}
	for _, result := range results {
		if result.Err == nil && r.terminalTools[result.Call.Name] {
			r.toolPhaseEnded = true
			r.endedByTool = result.Call.Name
			r.finalizationReason = "terminal_tool"
		}
	}
	return results, executedPositions, lastRefusal, nil
}

// applyAfterToolsPolicies runs after-tools policies in order. It reports done
// with the result when a policy stops a run that does not stream its answer.
func (r *runner) applyAfterToolsPolicies(ctx context.Context, step uint64, state State, results []loom.ToolExecResult) (*Result, bool, error) {
	for _, policy := range r.cfg.AfterToolsPolicies {
		if policy == nil {
			continue
		}
		decision, afterToolsErr := policy.AfterTools(ctx, r.w, state, results)
		if afterToolsErr != nil {
			return nil, true, fmt.Errorf("%s: step %d after-tools policy: %w", r.purpose, step+1, afterToolsErr)
		}
		if decision.Messages != nil {
			r.msgs = decision.Messages
			state.Messages = r.msgs
		}
		if !decision.Stop {
			continue
		}
		if r.finalWriter == nil {
			return &Result{FinalContent: decision.FinalContent, Messages: r.msgs, Steps: step + 1, FinalAnswerCommitted: false, FinalizationReason: "", SoftLanded: false, ToolPhaseEnded: false, EndedByTool: "", FinalTools: nil, PrefixToolCallRetries: r.prefixToolCallRetries, EmptyAnswerRetries: r.emptyAnswerRetries}, true, nil
		}
		if decision.FinalContent != "" {
			r.msgs = append(r.msgs, loom.Message{Role: loom.RoleAssistant, Parts: []loom.ContentPart{loom.TextPart(decision.FinalContent)}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""})
		}
		if r.finalizationReason == "" {
			r.finalizationReason = "policy"
		}
		return nil, false, nil
	}
	return nil, false, nil
}

// closeToolPhase makes plan a tool-free final round.
func closeToolPhase(plan *StepPlan) {
	plan.IsFinalStep = true
	plan.Tools = nil
	plan.ToolChoice = &loom.ToolChoice{Mode: loom.ToolChoiceNone, Name: ""}
}

func systemMessage(text string) loom.Message {
	return loom.Message{Role: loom.RoleSystem, Parts: []loom.ContentPart{loom.TextPart(text)}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}
}

// A signal-only registry still gets a tool-capable round. Only exhausted
// research tools trigger this boundary; terminal tools themselves are exempt.
func researchBudgetExhausted(all, available []loom.ToolInfo) bool {
	hadResearch := false
	for _, info := range all {
		if !info.EndsToolPhase {
			hadResearch = true
			break
		}
	}
	if !hadResearch {
		return false
	}
	for _, info := range available {
		if !info.EndsToolPhase {
			return false
		}
	}
	return true
}

func streamWithSensitiveFallback(
	ctx context.Context,
	w loom.Writer,
	purpose string,
	primary loom.ChatModel,
	request loom.ChatRequest,
	fallback *SensitiveFallbackConfig,
) (*loom.ChatResponse, error) {
	response, err := loom.StreamLLMToStep(ctx, w, purpose, primary, request)
	if err != nil {
		return fallbackAfterSensitiveError(ctx, w, purpose, primary, request, fallback, err)
	}
	if response == nil || response.FinishReason != loom.FinishReasonContentFilter || fallback == nil || fallback.Model == nil {
		return response, nil
	}
	if sameConfiguredModelID(fallback) {
		if noteErr := writeFallbackNote(ctx, w, fallback, primary, purpose, "content_filter", true); noteErr != nil {
			return nil, noteErr
		}
		return response, nil
	}
	if noteErr := writeFallbackNote(ctx, w, fallback, primary, purpose, "content_filter", false); noteErr != nil {
		return nil, noteErr
	}
	return loom.StreamLLMToStep(ctx, w, purpose+".sensitive_fallback", fallback.Model, request)
}

// fallbackAfterSensitiveError retries a failed primary call on the fallback
// model when the error is a sensitive-content rejection, and returns streamErr
// otherwise.
func fallbackAfterSensitiveError(
	ctx context.Context,
	w loom.Writer,
	purpose string,
	primary loom.ChatModel,
	request loom.ChatRequest,
	fallback *SensitiveFallbackConfig,
	streamErr error,
) (*loom.ChatResponse, error) {
	if !isSensitiveModelError(streamErr) || fallback == nil || fallback.Model == nil {
		return nil, streamErr
	}
	if sameConfiguredModelID(fallback) {
		if noteErr := writeFallbackNote(ctx, w, fallback, primary, purpose, sensitiveErrorClass(streamErr), true); noteErr != nil {
			return nil, noteErr
		}
		return nil, streamErr
	}
	if noteErr := writeFallbackNote(ctx, w, fallback, primary, purpose, sensitiveErrorClass(streamErr), false); noteErr != nil {
		return nil, noteErr
	}
	return loom.StreamLLMToStep(ctx, w, purpose+".sensitive_fallback", fallback.Model, request)
}

func isSensitiveModelError(err error) bool {
	return errors.Is(err, loom.ErrSensitiveContentRisk) || errors.Is(err, loom.ErrContentFilter)
}

func sensitiveErrorClass(err error) string {
	if errors.Is(err, loom.ErrSensitiveContentRisk) {
		return "sensitive_content_risk"
	}
	return "content_filter"
}

func sameConfiguredModelID(config *SensitiveFallbackConfig) bool {
	if config == nil {
		return false
	}
	primaryID := strings.TrimSpace(config.PrimaryModelID)
	fallbackID := strings.TrimSpace(config.FallbackModelID)
	return primaryID != "" && fallbackID != "" && primaryID == fallbackID
}

func writeFallbackNote(
	ctx context.Context,
	w loom.Writer,
	config *SensitiveFallbackConfig,
	primary loom.ChatModel,
	purpose string,
	errorClass string,
	skipped bool,
) error {
	decision := "retry"
	message := "Primary model triggered sensitive-content filtering; retrying the same request with the configured sensitive fallback model."
	if skipped {
		decision = "skip_same_model_id"
		message = "Primary model triggered sensitive-content filtering, but the configured fallback uses the same model ID; skipping an ineffective retry."
	}
	primaryName := ""
	if primary != nil {
		primaryName = primary.Name()
	}
	fallbackName := ""
	if config != nil && config.Model != nil {
		fallbackName = config.Model.Name()
	}
	note := fmt.Sprintf(
		"%s decision=%s error_class=%s primary_model_id=%s fallback_model_id=%s primary_model=%s fallback_model=%s purpose=%s",
		message,
		decision,
		errorClass,
		config.PrimaryModelID,
		config.FallbackModelID,
		primaryName,
		fallbackName,
		purpose,
	)
	if err := w.WriteReasoning(ctx, "sensitive_fallback", note); err != nil {
		return fmt.Errorf("react: write sensitive fallback decision: %w", err)
	}
	return nil
}

func snapshotState(step uint64, messages []loom.Message, tools []loom.ToolInfo, total, rounds uint64, uses map[string]uint64, phaseEnded bool) State {
	useCopy := make(map[string]uint64, len(uses))
	maps.Copy(useCopy, uses)
	return State{Step: step, Messages: append([]loom.Message(nil), messages...), ToolInfos: append([]loom.ToolInfo(nil), tools...), ToolCallsUsed: total, ToolRoundsUsed: rounds, ToolUses: useCopy, ToolPhaseEnded: phaseEnded}
}

// terminalToolNames returns the tools marked as ending the tool phase. The marker comes from the
// registry, never from a name a model printed.
func terminalToolNames(tools []loom.ToolInfo) map[string]bool {
	names := make(map[string]bool)
	for _, info := range tools {
		if info.EndsToolPhase {
			names[info.Name] = true
		}
	}
	return names
}

// mixedTerminalBatch reports why a batch that contains a terminal tool together with anything else
// is refused, and returns an empty string when the batch may run. The rule is a call count: a batch
// containing a terminal tool has exactly one call. Refusing the whole batch, rather than only the
// terminal call, is what makes "nothing happened" true: a side-effecting tool in the same batch
// would otherwise run, be read by the model as part of a failed batch, and run again.
func mixedTerminalBatch(calls []loom.ToolCall, terminalTools map[string]bool) string {
	if len(calls) < 2 {
		return ""
	}
	var terminals, others []string
	for _, call := range calls {
		if terminalTools[call.Name] {
			terminals = append(terminals, call.Name)
			continue
		}
		others = append(others, call.Name)
	}
	if len(terminals) == 0 {
		return ""
	}
	const skipped = "Every call in this batch was skipped and the tool phase is still open."
	if len(terminals) > 1 {
		return fmt.Sprintf("%s were called in one batch. %s Call exactly one of them, on its own, once you need no tool.",
			strings.Join(terminals, " and "), skipped)
	}
	return fmt.Sprintf("%s must be called on its own, and this batch also called %s. %s Re-send the normal calls you still need first, then call %s alone once you need no tool. Do not treat anything in this batch as done.",
		terminals[0], strings.Join(others, ", "), skipped, terminals[0])
}

// defaultToolPhaseEndedPrompt says what changed once the tool phase ended: tools are gone, so the
// next reply can only be the answer.
const defaultToolPhaseEndedPrompt = "The tool phase is over: no tool is available any more. Write the final answer now."

func availableTools(all []loom.ToolInfo, cfg Config, total, rounds uint64, uses map[string]uint64) []loom.ToolInfo {
	outOfBudget := cfg.MaxToolCalls > 0 && total >= cfg.MaxToolCalls || cfg.MaxToolRounds > 0 && rounds >= cfg.MaxToolRounds
	out := make([]loom.ToolInfo, 0, len(all))
	for _, info := range all {
		// A free tool never competes with paid budgets, and a phase-ending tool
		// is the only way the phase can end, so no budget withholds either.
		if !info.Billable {
			out = append(out, info)
			continue
		}
		if outOfBudget {
			continue
		}
		if limit := cfg.ToolCallLimits[info.Name]; limit > 0 && uses[info.Name] >= limit {
			continue
		}
		out = append(out, info)
	}
	return out
}

func toolBudgetReason(name string, cfg Config, total, rounds uint64, uses map[string]uint64, free map[string]bool) string {
	if free[name] {
		return ""
	}
	if cfg.MaxToolRounds > 0 && rounds >= cfg.MaxToolRounds {
		return fmt.Sprintf("tool round limit %d reached", cfg.MaxToolRounds)
	}
	if cfg.MaxToolCalls > 0 && total >= cfg.MaxToolCalls {
		return fmt.Sprintf("total tool call limit %d reached", cfg.MaxToolCalls)
	}
	if limit := cfg.ToolCallLimits[name]; limit > 0 && uses[name] >= limit {
		return fmt.Sprintf("tool %q call limit %d reached", name, limit)
	}
	return ""
}

func reserveTool(name string, cfg Config, total *uint64, rounds uint64, uses map[string]uint64, free map[string]bool) string {
	if reason := toolBudgetReason(name, cfg, *total, rounds, uses, free); reason != "" {
		return reason
	}
	if !free[name] {
		*total++
		uses[name]++
	}
	return ""
}

func rejectToolCall(ctx context.Context, w loom.Writer, call loom.ToolCall, code, reason string) (loom.ToolExecResult, error) {
	err := fmt.Errorf("%s: %s", code, reason)
	if writeErr := w.WriteToolCall(ctx, call.Name, call); writeErr != nil {
		return loom.ToolExecResult{}, writeErr
	}
	if writeErr := w.WriteToolResult(ctx, call.Name, loom.ToolResult{CallID: call.ID, ToolName: call.Name, Err: &loom.ItemError{Code: code, Message: reason, Detail: reason, Public: ""}, Output: ""}); writeErr != nil {
		return loom.ToolExecResult{}, writeErr
	}
	return loom.ToolExecResult{Call: call, Err: err, Output: ""}, nil
}

func appendResponse(messages []loom.Message, response *loom.ChatResponse) []loom.Message {
	out := append([]loom.Message(nil), messages...)
	if response == nil {
		return out
	}
	return append(out, loom.Message{
		Role:             loom.RoleAssistant,
		Parts:            []loom.ContentPart{loom.TextPart(response.Content)},
		ReasoningContent: response.ReasoningContent,
		// A provider that returns structured reasoning wants the same blocks back on the turn
		// they belong to, which is why they travel with the message.
		ReasoningDetails: response.ReasoningDetails,
		ToolCalls:        response.ToolCalls,
		Name:             "",
		ToolCallID:       "",
	})
}

func validateFinishReason(reason loom.FinishReason) error {
	switch reason {
	case "", loom.FinishReasonStop, loom.FinishReasonToolCalls:
		return nil
	case loom.FinishReasonContentFilter:
		return loom.ErrContentFilter
	case loom.FinishReasonLength:
		return loom.ErrOutputTruncated
	case loom.FinishReasonError:
		return errors.New("model returned error finish reason")
	default:
		return fmt.Errorf("unknown finish reason %q", reason)
	}
}
