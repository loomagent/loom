package loom

import (
	"context"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

const maxToolNameLength = 64

var toolNamePattern = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)

// ValidateToolName reports whether name is portable across supported model
// providers. Tool names contain 1 to 64 characters, start with a lowercase
// ASCII letter, and continue with lowercase ASCII letters, digits, or
// underscores. Validation is exact: surrounding whitespace is not trimmed.
func ValidateToolName(name string) error {
	if name == "" {
		return fmt.Errorf("name is required")
	}
	if !toolNamePattern.MatchString(name) {
		return fmt.Errorf("name must start with a lowercase ASCII letter and contain only lowercase ASCII letters, digits, or underscores")
	}
	if len(name) > maxToolNameLength {
		return fmt.Errorf("name exceeds %d characters", maxToolNameLength)
	}
	return nil
}

// PhaseEndToolDescription is the shared model-facing instruction for ending tool use.
const PhaseEndToolDescription = "End the tool-using phase. Call this tool alone when no more tools are needed. After it succeeds, write the complete final answer from the accumulated context."

// ToolInfo is a tool's metadata, which the model uses to decide when and how to
// call it.
//
// Name must be unique within a tool set. Description should say clearly when and why
// to use the tool, with a worked example where one helps; it is the single biggest
// influence on how accurately a model calls the tool.
//
// Parameters is a JSON Schema, draft 2020-12 or draft-07. nil means no arguments; an
// empty *Schema{} accepts any JSON.
type ToolInfo struct {
	Name        string
	Description string
	Parameters  *Schema
	// Billable marks a paid third-party tool. Only billable tools count against
	// tool-call and tool-round budgets, may carry per-tool limits, and are enabled
	// per mode by explicit opt-in. Tools without it are free: unlimited by count,
	// never billed against business budgets, and always registered and available,
	// while still bound by physical safety limits such as MaxSteps, execution
	// deadlines, and consecutive-refusal bounds.
	Billable bool
	// EndsToolPhase marks a tool whose successful execution ends the tool phase: every later
	// request carries no tools, so that call's content is the final answer by construction. A
	// batch that calls it must call nothing else, and it is never withheld by a tool budget —
	// the phase could not end otherwise.
	EndsToolPhase bool
}

// DefaultMaxToolOutputBytes is the size above which a successful tool result is
// replaced by a truncation notice, unless the tool sets its own limit with
// [WithMaxOutputBytes]. A single oversized result would otherwise fill the
// model's context window on its own.
const DefaultMaxToolOutputBytes = 48 << 10

// truncatedPreviewBytes bounds the head of the original output that a truncation
// notice carries, so the model can still tell what kind of result it was.
const truncatedPreviewBytes = 1 << 10

// ErrToolTimeout matches, through [errors.Is], every [ToolTimeoutError].
var ErrToolTimeout = errors.New("loom: tool call timed out")

// ToolTimeoutError reports that one tool call ran past the tool's own per-call
// timeout and was stopped. Only that call ends: [ExecuteToolCalls] and
// [RunToolByName] record it as a tool result with ItemError.Code "tool_timeout",
// so the model reads the error text and carries on.
//
// It is deliberately not a cancellation: it does not match
// [context.DeadlineExceeded] and [IsCancelError] reports false, because the turn
// itself is still running.
type ToolTimeoutError struct {
	// Tool is the name of the tool whose call timed out.
	Tool string
	// Timeout is the tool's per-call limit, as declared at construction.
	Timeout time.Duration
}

// Error returns the model-facing text: what happened and what the model can do next.
func (e *ToolTimeoutError) Error() string {
	return fmt.Sprintf("tool %q did not finish within its per-call limit of %s and was stopped. "+
		"Try again with different arguments, use another tool, or continue with the information you already have.", e.Tool, e.Timeout)
}

// Is reports whether target is [ErrToolTimeout].
func (*ToolTimeoutError) Is(target error) bool { return target == ErrToolTimeout }

// InvokeFunc runs one tool call. argumentsJSON is the argument JSON the model
// produced; it may be invalid, and the function validates it. The returned string
// is the tool result fed back to the model.
//
// ctx carries the tool's per-call timeout, and the function must return promptly
// once ctx is done: loom never abandons a running call on a separate goroutine.
type InvokeFunc func(ctx context.Context, argumentsJSON string) (string, error)

// ToolMiddleware wraps a tool's invocation. It receives the next InvokeFunc in the
// chain and returns the one to call instead. A middleware may run code around next,
// rewrite its arguments, result, or error, or short-circuit without calling next at
// all, for example to answer a repeated call from a cache.
//
// Middleware runs inside the per-call timeout: the ctx it receives already carries
// the deadline, so a middleware that blocks is bounded by the same limit as the
// tool. Results it returns are truncated like any other.
//
// The function itself runs when a tool is built — by [NewTool], [NewArgsTool], or
// [Tool.With] — not on every call, so state it allocates is per Tool and shared by
// that Tool's concurrent calls.
type ToolMiddleware func(next InvokeFunc) InvokeFunc

// Tool is one callable tool: its model-facing metadata, its per-call timeout, and
// its invocation.
//
// A Tool is built only with [NewTool] or [NewArgsTool], both of which require a
// positive timeout, so every tool loom runs has a per-call limit by construction.
// A Tool is immutable and safe for concurrent use; [Tool.With] returns a decorated
// copy. The zero Tool is not usable: it cannot be registered and its Invoke fails.
//
// A typical react loop:
//  1. expose the tool metadata, [ToolRegistry.InfoList], to the model through
//     ChatRequest.Tools
//  2. the model returns ChatResponse.ToolCalls, or Chunk.ToolCallDeltas to assemble
//  3. run them with [ExecuteToolCalls], which finds each Tool with
//     [ToolRegistry.Lookup] and calls [Tool.Invoke]
//  4. append the results to the history for the next round with
//     [AppendAssistantTurn]
//
// The react package runs this loop; loom itself only supplies the atomic pieces.
type Tool struct {
	name       string
	parameters *Schema
	timeout    time.Duration
	invoke     InvokeFunc
	// chain is invoke wrapped in the configured middleware, built once per Tool.
	chain InvokeFunc
	cfg   toolConfig
}

// toolConfig is the part of a Tool that options may change. Name and timeout live
// outside it, so no option, including one a caller writes, can touch them.
type toolConfig struct {
	description    string
	middleware     []ToolMiddleware
	maxOutputBytes int
	billable       bool
	endsToolPhase  bool
}

// NewTool builds a tool over a raw-JSON handler. Prefer [NewArgsTool], which
// validates the arguments against a declared contract before the handler runs;
// NewTool is for hosts that bring their own argument contract.
//
// name must satisfy [ValidateToolName]. params is the argument JSON Schema; nil
// means no arguments. It is copied, so later changes to params do not reach the
// tool. timeout is the per-call limit, enforced by [Tool.Invoke]; see there for
// its exact semantics.
//
// NewTool panics when name is invalid, timeout is not positive, invoke is nil, or
// the options mark a phase-ending tool billable, so a configuration mistake
// surfaces at startup.
func NewTool(name, description string, params *Schema, timeout time.Duration, invoke InvokeFunc, opts ...ToolOption) *Tool {
	if err := ValidateToolName(name); err != nil {
		panic(fmt.Sprintf("loom: NewTool: invalid tool name %q: %v", name, err))
	}
	if timeout <= 0 {
		panic(fmt.Sprintf("loom: NewTool: tool %q must declare a positive per-call timeout, got %s", name, timeout))
	}
	if invoke == nil {
		panic(fmt.Sprintf("loom: NewTool: tool %q invoke function is nil", name))
	}
	t := &Tool{
		name:       name,
		parameters: cloneSchema(params),
		timeout:    timeout,
		invoke:     invoke,
		chain:      invoke,
		cfg: toolConfig{
			description:    description,
			middleware:     nil,
			maxOutputBytes: DefaultMaxToolOutputBytes,
			billable:       false,
			endsToolPhase:  false,
		},
	}
	t.apply(opts)
	return t
}

// apply applies opts to t, validates the result, and rebuilds the middleware chain.
func (t *Tool) apply(opts []ToolOption) {
	for _, opt := range opts {
		if opt != nil {
			opt(&t.cfg)
		}
	}
	// The phase must always be endable, so a phase-ending tool can never be
	// billable: a budget could otherwise withhold the only exit.
	if t.cfg.endsToolPhase && t.cfg.billable {
		panic(fmt.Sprintf("loom: phase-ending tool %q cannot be billable", t.name))
	}
	// Each middleware wraps the tool as it was before it was added, so the one
	// added last is outermost, exactly as if each WithMiddleware were its own With.
	chain := t.invoke
	for _, mw := range t.cfg.middleware {
		chain = mw(chain)
		if chain == nil {
			panic(fmt.Sprintf("loom: middleware of tool %q returned a nil InvokeFunc", t.name))
		}
	}
	t.chain = chain
}

// built reports whether t came from NewTool or NewArgsTool.
func (t *Tool) built() bool {
	return t != nil && t.chain != nil
}

// errToolNotBuilt is returned for a Tool that did not come from a constructor.
var errToolNotBuilt = errors.New("loom: tool was not built with NewTool or NewArgsTool")

// Name returns the tool's name, which [Tool.With] never changes.
func (t *Tool) Name() string { return t.name }

// Info returns the tool's model-facing metadata. The result is a copy: Parameters
// is deep-copied, so callers may modify it freely.
func (t *Tool) Info() ToolInfo {
	return ToolInfo{
		Name:          t.name,
		Description:   t.cfg.description,
		Parameters:    cloneSchema(t.parameters),
		Billable:      t.cfg.billable,
		EndsToolPhase: t.cfg.endsToolPhase,
	}
}

// Timeout returns the tool's per-call limit, which [Tool.With] never changes.
func (t *Tool) Timeout() time.Duration { return t.timeout }

// Invoke runs one call of the tool.
//
// argumentsJSON is the argument JSON the model produced. The result is the tool
// output fed back to the model. Invoke does not turn an error into a result; the
// agent layer does, as [ExecuteToolCalls] does with ItemError.
//
// Every call runs under [context.WithTimeout] with the tool's timeout, and so does
// its middleware. When that limit, and only that limit, expires — ctx itself is
// still live and the call's own context reports [context.DeadlineExceeded] —
// Invoke returns a [*ToolTimeoutError] and discards the output. When ctx itself
// ends, the handler's output and error are returned unchanged, so a cancelled turn
// is never mistaken for a slow tool.
//
// The limit takes effect through ctx: a handler must honor ctx and return once it
// is done. loom deliberately does not run the handler on a separate goroutine and
// return without it, because an abandoned call would keep running its side
// effects after the turn that started it has ended.
//
// A successful output longer than the tool's output limit
// ([DefaultMaxToolOutputBytes] unless set with [WithMaxOutputBytes]) is replaced by
// a JSON notice:
//
//	{"truncated":true,"bytes":N,"limit":L,"preview":"..."}
//
// where bytes is the original length, limit the tool's output limit, and preview
// the original output's first 1 KiB, or limit bytes if smaller, cut back to a
// whole UTF-8 character (with invalid UTF-8 sequences replaced by U+FFFD and
// re-bounded to the preview limit). The notice holds no natural-language text to
// localize; a host can rewrite it with react's TransformToolResults. The output
// that accompanies an error is never truncated.
func (t *Tool) Invoke(ctx context.Context, argumentsJSON string) (string, error) {
	if !t.built() {
		return "", errToolNotBuilt
	}
	callCtx, cancel := context.WithTimeout(ctx, t.timeout)
	defer cancel()
	output, err := t.chain(callCtx, argumentsJSON)
	if ctx.Err() == nil && errors.Is(callCtx.Err(), context.DeadlineExceeded) {
		return "", &ToolTimeoutError{Tool: t.name, Timeout: t.timeout}
	}
	if err == nil && len(output) > t.cfg.maxOutputBytes {
		output = truncationNotice(output, t.cfg.maxOutputBytes)
	}
	return output, err
}

// With returns a copy of t with opts applied on top of its current options; t
// itself is unchanged. The name and the timeout cannot be changed: they are the
// tool's identity and its contract with whoever bounds the turn. With panics on
// a Tool not built by NewTool or NewArgsTool, and on the same option mistakes as
// NewTool.
func (t *Tool) With(opts ...ToolOption) *Tool {
	if !t.built() {
		panic(errToolNotBuilt.Error())
	}
	copied := *t
	// Clip so an appended middleware never lands in t's backing array.
	copied.cfg.middleware = slices.Clip(t.cfg.middleware)
	copied.apply(opts)
	return &copied
}

// truncatedToolOutput is the notice that replaces an oversized tool result.
type truncatedToolOutput struct {
	Truncated bool   `json:"truncated"`
	Bytes     int    `json:"bytes"`
	Limit     int    `json:"limit"`
	Preview   string `json:"preview"`
}

// truncationNotice builds the notice for output, which is longer than limit.
func truncationNotice(output string, limit int) string {
	notice := truncatedToolOutput{
		Truncated: true,
		Bytes:     len(output),
		Limit:     limit,
		Preview:   truncatePreview(output, min(truncatedPreviewBytes, limit)),
	}
	data, err := jsonv2.Marshal(notice)
	if err != nil {
		// Unreachable: notice holds only valid UTF-8 strings, ints, and a bool.
		return fmt.Sprintf(`{"truncated":true,"bytes":%d,"limit":%d,"preview":""}`, len(output), limit)
	}
	return string(data)
}

// truncatePreview returns a valid UTF-8 prefix of output whose byte length never exceeds
// maxBytes. Valid UTF-8 avoids splitting a multi-byte rune; invalid UTF-8 runs are
// normalized explicitly with U+FFFD and re-bounded to maxBytes on a rune boundary.
func truncatePreview(output string, maxBytes int) string {
	if maxBytes <= 0 {
		return ""
	}
	cut := min(maxBytes, len(output))
	if cut < len(output) {
		// Back off to the start of the rune the cut falls in. A valid UTF-8 rune is at
		// most utf8.UTFMax bytes, so this never drops more than one character.
		for back := 0; back < utf8.UTFMax-1 && cut > 0 && !utf8.RuneStart(output[cut]); back++ {
			cut--
		}
		// Only keep the backoff when it actually landed on a multi-byte rune straddling
		// maxBytes; stray invalid continuation bytes should not drop preceding valid text.
		if cut < maxBytes {
			r, size := utf8.DecodeRuneInString(output[cut:])
			if (r == utf8.RuneError && size == 1) || cut+size <= maxBytes {
				cut = maxBytes
			}
		}
	}
	preview := output[:cut]
	if utf8.ValidString(preview) {
		return preview
	}
	preview = strings.ToValidUTF8(preview, "\uFFFD")
	if len(preview) <= maxBytes {
		return preview
	}
	cut = maxBytes
	for cut > 0 && !utf8.RuneStart(preview[cut]) {
		cut--
	}
	return preview[:cut]
}

// ToolOption configures a tool at [NewTool], [NewArgsTool], or [Tool.With].
type ToolOption func(*toolConfig)

// WithEndsToolPhase marks a tool as ending the tool phase. The name is the caller's: the
// framework has no phase enum, and a caller that wants a different name writes a different tool.
func WithEndsToolPhase() ToolOption {
	return func(c *toolConfig) { c.endsToolPhase = true }
}

// WithBillable marks a paid third-party tool that consumes business tool budgets.
// Only the host registering the tool may grant this classification.
func WithBillable() ToolOption {
	return func(c *toolConfig) { c.billable = true }
}

// WithDescription replaces the model-facing description. There is deliberately no
// option to rename a tool: the name is its identity in budgets, limits, and history.
func WithDescription(description string) ToolOption {
	return func(c *toolConfig) { c.description = description }
}

// WithMiddleware wraps the tool's invocation in mw. It wraps the tool as it is at
// that point, middleware and all, so the middleware added last is the outermost
// and sees a call first: tool.With(WithMiddleware(a)).With(WithMiddleware(b)) runs
// b around a around the handler, and so does passing a then b in one call. A host
// decorating a tool it got from elsewhere thus always sees the tool's finished
// results and errors, and its own short-circuit results are not rewritten by the
// tool's inner middleware. See [ToolMiddleware] for what a middleware may do.
// WithMiddleware panics when mw is nil.
func WithMiddleware(mw ToolMiddleware) ToolOption {
	if mw == nil {
		panic("loom: WithMiddleware: middleware is nil")
	}
	return func(c *toolConfig) { c.middleware = append(c.middleware, mw) }
}

// WithMaxOutputBytes overrides [DefaultMaxToolOutputBytes] for one tool. It panics
// when n is not positive.
func WithMaxOutputBytes(n int) ToolOption {
	if n <= 0 {
		panic(fmt.Sprintf("loom: WithMaxOutputBytes: limit must be positive, got %d", n))
	}
	return func(c *toolConfig) { c.maxOutputBytes = n }
}

// ToolCall is one tool call the model requested, from a non-streaming response or
// assembled from a stream.
type ToolCall struct {
	// ID is the call identity the provider assigned, which pairs the tool result: it
	// becomes the ToolCallID of the role=tool message.
	ID string
	// Name is the tool being called.
	Name string
	// Arguments is the argument JSON the model produced, which is not guaranteed to
	// be valid.
	Arguments string
}

// ToolCallDelta is one increment of a streamed tool call.
//
// A single ToolCall may arrive across several chunks. The first frame usually
// carries Index, ID, and Name plus the first piece of Arguments; later frames carry
// only Index and an Arguments increment to append. Index tells concurrent tool calls
// apart: increments sharing an Index belong to one ToolCall.
type ToolCallDelta struct {
	Index     int
	ID        string // set on the first frame only; later frames are empty
	Name      string // set on the first frame only; later frames are empty
	Arguments string // the increment this frame carries
}

// ToolChoiceMode is the tool-selection policy.
type ToolChoiceMode string

const (
	// ToolChoiceAuto lets the model decide, equivalent to a nil ChatRequest.ToolChoice.
	ToolChoiceAuto ToolChoiceMode = "auto"
	// ToolChoiceNone forbids the model from calling any tool.
	ToolChoiceNone ToolChoiceMode = "none"
	// ToolChoiceRequired makes the model call at least one tool.
	ToolChoiceRequired ToolChoiceMode = "required"
	// ToolChoiceSpecific makes the model call the tool named by ToolChoice.Name.
	ToolChoiceSpecific ToolChoiceMode = "specific"
)

// ToolChoice controls tool selection. It is passed through
// ChatRequest.ToolChoice; nil means the provider default, usually Auto.
type ToolChoice struct {
	Mode ToolChoiceMode
	// Name is used only with Mode=ToolChoiceSpecific, and names the tool that must be
	// called.
	Name string
}

// ToolRegistry manages a set of tools by name, and is usually where the
// ChatRequest.Tools list comes from. It also lets the agent find the Tool to run for
// each entry of ChatResponse.ToolCalls through Lookup. The zero ToolRegistry is an
// empty registry ready for Register.
type ToolRegistry struct {
	tools map[string]*Tool
	order []string
}

// NewToolRegistry builds a registry and registers the given tools. It panics on
// failure, so a configuration mistake surfaces at startup.
func NewToolRegistry(tools ...*Tool) *ToolRegistry {
	r := &ToolRegistry{tools: map[string]*Tool{}, order: nil}
	for _, t := range tools {
		if err := r.Register(t); err != nil {
			panic(fmt.Sprintf("loom: NewToolRegistry: %v", err))
		}
	}
	return r
}

// Subset selects tools by name and returns a new ToolRegistry, leaving the original
// untouched. An unregistered name is an error, so a configuration mistake surfaces
// at startup or before a call. A typical use declares the full set in the executor
// and lets the handler pick a subset by chat mode.
func (r *ToolRegistry) Subset(names []string) (*ToolRegistry, error) {
	out := NewToolRegistry()
	for _, name := range names {
		t, ok := r.Lookup(name)
		if !ok {
			return nil, fmt.Errorf("loom: tool %q is not in the registry", name)
		}
		if err := out.Register(t); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// Register adds one tool. A nil tool, a Tool not built by NewTool or NewArgsTool,
// and a duplicate name are errors.
func (r *ToolRegistry) Register(t *Tool) error {
	if t == nil {
		return errors.New("loom: tool must not be nil")
	}
	if !t.built() {
		return errToolNotBuilt
	}
	if r.tools == nil {
		r.tools = make(map[string]*Tool)
	}
	if _, exists := r.tools[t.name]; exists {
		return fmt.Errorf("loom: tool %q is already registered", t.name)
	}
	r.tools[t.name] = t
	r.order = append(r.order, t.name)
	return nil
}

// Lookup finds the tool with the given name.
func (r *ToolRegistry) Lookup(name string) (*Tool, bool) {
	t, ok := r.tools[name]
	return t, ok
}

// InfoList returns every tool's [Tool.Info] in registration order.
func (r *ToolRegistry) InfoList() []ToolInfo {
	out := make([]ToolInfo, 0, len(r.order))
	for _, name := range r.order {
		out = append(out, r.tools[name].Info())
	}
	return out
}

// MaxTimeout returns the longest per-call timeout among the registered tools, or
// zero for an empty registry. A host that cancels stuck turns with [ErrStalled]
// must use a stall window longer than this: otherwise a slow call is still within
// its own limit when the whole turn is declared stalled, and the model never gets
// the chance to continue after a [ToolTimeoutError].
func (r *ToolRegistry) MaxTimeout() time.Duration {
	var longest time.Duration
	for _, t := range r.tools {
		longest = max(longest, t.timeout)
	}
	return longest
}
