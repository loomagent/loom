[简体中文](DESIGN.md) | **English**

# Loom — Agent framework design document

> This document records loom's positioning, core concepts, and current structure. It
> describes the design **as implemented**; nothing that was never built appears here. The
> code is the authority on names and APIs.

---

## 1. Positioning and goals

### 1.1 What Loom is

- **The core abstraction layer of an agent framework**: wolowork is the first user; it can be extracted into a standalone module later.
- **How a product team writes an agent**: implement a function shaped like a connectrpc handler (`func(ctx, w TurnWriter, history, input) error`) and emit the event stream through a Writer.
- **Persistence / output push / log / otel** are all pluggable Sinks, freely combined on the product side.
- **Lightweight positioning**: no graph orchestration — plain hand-written code plus a unified event output. Similar in role to comparable LLM orchestration frameworks, but lighter.

### 1.2 What Loom is not

- **Not a graph orchestrator**: no `ToolsNode` / `ChatModelNode`-style node abstractions.
- **It does not define business concepts**: Conversation / Chat Mode / user systems and other business-side concepts travel through the metadata passthrough; loom does not interpret them.
- **Not an LLM SDK**: `loom.ChatModel` is the unified LLM abstraction, but concrete providers live in the `providers/` subpackages.
- **It does not force an agent pattern**: ReAct / code orchestration / multi-agent are all expressed under the same API.

---

## 2. Core concepts

### 2.1 Turn — one agent execution

- **Execution boundary**: from the user's question to the final answer (or failure/cancellation).
- **Complete data**: the agent's whole process — reasoning / tool_call / tool_result / step / final_answer.
- **Serializable**: used for full UI rendering and for the next round of conversation context.
- **Two angles**:
  - `loom.Run(ctx, handler, opts)` → returns the resulting `*Turn` data snapshot.
  - Inside the handler you get a `TurnWriter` handle, used for writing.

### 2.2 Item — any node inside a Turn

- Everything is an Item: user_message / reasoning / step / tool_call / tool_result / final_answer.
- **Nested tree**: Items nest through `Children []Item`; there are no ID references.
- **Self-describing path**: every Item has a path such as `turn[0].step[0].step[1].reasoning[2]`.

### 2.3 Step — a nested container

- Expresses **a code-orchestrated sub flow**: a phase / round / subtask / arbitrary scope.
- **Nests to any depth**: `step → step → step → ...`.
- Opened explicitly by the product code: `w.Step(ctx, "label", func(ctx context.Context, s Step) error { ... })`.
- Closes automatically when the closure ends.

### 2.4 Writer — the writing interface

- **The high-level API product code calls**: OOP style, writing through Step / TurnWriter objects.
- **Does not expose ItemRef**: nesting travels through Step objects, so product code never sees one.
- **Closure style**: Step and stream Writers both use closures, and the framework manages Close/Finish/Abort.

### 2.5 Sink — an event downstream

- **Pluggable interface**: Ent / WebSocket / Log / Otel / any product implementation.
- **Does not distinguish "persistence" from "output"**: both are event downstreams and the implementation interprets them freely.
- **Several Sinks go in one `[]Sink`**: the framework fans out to each of them, so product code writes no combinator of its own.

### 2.6 History and context

- The caller loads historical Turns and passes them in through `RunOptions.History`; loom does not care whether history comes from a database, a cache, or memory.
- The conversion that builds context lives in `HistoryToMessages` (see §7.1). The framework never reads or writes history behind your back.

---

## 3. Data model

### 3.1 The path system (entirely 0-based)

```
turn[0]                                      ← the 0th Turn (its index within the conversation)
turn[0].user_message[0]                      ← the user's question (singleton)
turn[0].step[0]                              ← the 0th step
turn[0].step[0].reasoning[0]                 ← the 0th reasoning inside that step
turn[0].step[0].tool_call[0]
turn[0].step[0].tool_result[0]
turn[0].step[0].step[0]                      ← a nested sub flow
turn[0].final_answer[0]                      ← the final answer; every attempt is its own item, so a failed candidate and the commit never share a path

turn[1].user_message[0]                      ← the next round in the same conversation
```

- **0-based**: consistent with Go arrays and the OpenAI Responses API.
- **Each Kind counts independently under its parent**: `step[0].reasoning[0]` coexists with `step[0].tool_call[0]`.
- **The conversation is not part of the path**: `Turn.ConversationID` carries it.

### 3.2 Item structure (one struct plus a Kind field)

```go
type Item struct {
    Kind   ItemKind
    Index  uint64       // the 0-based index of this Kind under the same parent
    Path   string       // "turn[0].step[1].reasoning[0]" (derived)
    Status ItemStatus

    // Kind-specific fields
    Text       string      // user_message / reasoning / final_answer
    Label      string      // step
    ToolName   string      // tool_call / tool_result
    ToolCallID string      // tool_call / tool_result
    Arguments  string      // tool_call
    Output     string      // tool_result
    Error      *ItemError  // a failed item

    // Message provenance (meaningful for a persisted user_message)
    MessageSource  MessageSource
    MessagePurpose MessagePurpose

    // Nesting (non-nil only when Kind=step)
    Children []Item

    // Token accumulation (meaningful for Kind=step)
    Usage Usage

    StartedAt time.Time
    UpdatedAt time.Time
}

type ItemKind string

const (
    ItemKindUserMessage ItemKind = "user_message"
    ItemKindReasoning   ItemKind = "reasoning"
    ItemKindStep        ItemKind = "step"
    ItemKindToolCall    ItemKind = "tool_call"
    ItemKindToolResult  ItemKind = "tool_result"
    ItemKindFinalAnswer ItemKind = "final_answer"
)

type ItemStatus string

const (
    ItemStatusInProgress ItemStatus = "in_progress"
    ItemStatusCompleted  ItemStatus = "completed"
    ItemStatusCancelled  ItemStatus = "cancelled"
    ItemStatusFailed     ItemStatus = "failed"
)

type ItemError struct {
    Code    string // an open enum the product may extend
    Message string // the FailureError's Model text when one was carried, otherwise the raw error text
    Public  PublicKey `json:",omitzero"` // the product's public outcome key, from FailureError.Public
    Detail  string    `json:"-"`         // the raw error text; never serialized
}
```

### 3.3 The Turn snapshot

```go
type Turn struct {
    Index          uint64
    Path           string // "turn[0]"
    ConversationID string
    Items          []Item // the complete item tree, nested

    Status      TurnStatus
    CloseReason *CloseReason // nil = still running
    Usage       Usage
    Metadata    map[string]string

    CreatedAt time.Time
    UpdatedAt time.Time
}
```

### 3.4 TurnStatus / CloseReason

```go
type TurnStatus string

const (
    TurnStatusQueued     TurnStatus = "queued"
    TurnStatusInProgress TurnStatus = "in_progress"
    TurnStatusCompleted  TurnStatus = "completed"
    TurnStatusCancelled  TurnStatus = "cancelled"
    TurnStatusFailed     TurnStatus = "failed"
)

type CloseReason struct {
    Code    CloseCode // the specific reason (a closed enumeration)
    Message string    // always the raw error text
    Cause   error
    Public  PublicKey `json:",omitzero"` // the product's public outcome key, filled from FailureOf(Cause)
}

type CloseCode string

const (
    CloseCodeFinalAnswer     CloseCode = "final_answer"
    CloseCodeUserCancel      CloseCode = "user_cancel"
    CloseCodeTimeout         CloseCode = "timeout"
    CloseCodeHostShutdown    CloseCode = "host_shutdown"
    CloseCodeExternalCancel  CloseCode = "external_cancel"
    CloseCodeAgentError      CloseCode = "agent_error"
    CloseCodeContentFilter   CloseCode = "content_filter"
    CloseCodeOutputTruncated CloseCode = "output_truncated"
    CloseCodeNoFinal         CloseCode = "no_final_answer"
    CloseCodeStalled         CloseCode = "stalled"
    CloseCodeInternalError   CloseCode = "internal_error"
)
```

Callers that create a Turn row ahead of time, such as a dispatcher, use `queued`.
`loom.Run` starts at `in_progress` and ends in one of the terminal states.

### 3.5 Usage

```go
type Usage struct {
    PromptTokens         uint64
    CompletionTokens     uint64
    CachedTokens         uint64
    ReasoningTokens      uint64
    ReasoningTokensKnown bool // separates "explicitly zero" from "the provider did not report"
    TotalTokens          uint64
}
```

---

## 4. The Writer interface family

### 4.1 Three layers of interfaces

```go
// Writer: the general writing interface (implemented by both the Turn root and Step)
type Writer interface {
    Path() string

    // One-shot writes (immediately Completed)
    WriteReasoning(ctx context.Context, label, text string) error
    WriteToolCall(ctx context.Context, label string, call ToolCall) error
    WriteToolResult(ctx context.Context, label string, result ToolResult) error

    // Streaming writes (closures; the framework finishes or aborts them)
    StreamReasoning(ctx context.Context, label string, fn func(ReasoningStream) error) error

    // Nested sub flow (a closure; the framework closes it)
    Step(ctx context.Context, label string, fn func(ctx context.Context, s Step) error) error
}

// Step: a Writer that is also a nested container (no explicit Close — the closure end closes it)
type Step interface {
    Writer
}

// TurnWriter: a Writer plus what only the Turn root can do (FinalAnswer is written at the root only)
type TurnWriter interface {
    Writer
    FinalAnswer(ctx context.Context, text string) error
    StreamFinalAnswer(ctx context.Context, fn func(FinalAnswerStream) error) error
}
```

### 4.2 The streaming interfaces

The two interfaces have the same method set and one implementation satisfies both. They
are named separately only so a call site says which it means: reasoning, or the final
answer.

```go
type ReasoningStream interface {
    AppendText(ctx context.Context, chunk string) error
    SetFinalText(text string) // optional; overrides the accumulated value
}

type FinalAnswerStream interface {
    AppendText(ctx context.Context, chunk string) error
    SetFinalText(text string)
}
```

### 4.3 Strongly typed parameters

```go
type ToolCall struct {
    Name      string
    ID        string
    Arguments string
}

type ToolResult struct {
    CallID   string
    ToolName string
    Output   string
    Err      *ItemError // non-nil marks the result item Failed
}
```

---

## 5. Handler API and Run

### 5.1 The Handler signature

```go
type Handler func(
    ctx context.Context,
    w TurnWriter,
    history []Turn,
    input UserMessage,
) error

type UserMessage struct {
    Parts   []ContentPart // text and images, in order; TextUserMessage builds the text-only form
    Source  MessageSource
    Purpose MessagePurpose
}
```

### 5.2 The Run entry point

```go
func Run(ctx context.Context, h Handler, opts RunOptions) (*Turn, error)

type RunOptions struct {
    Sinks      []Sink
    History    []Turn
    Input      UserMessage

    ConversationID string            // required; Run checks it is non-empty
    TurnIndex      uint64            // 0 = len(History), computed automatically
    Metadata       map[string]string

    OnSinkErr      func(Sink, error) // nil by default, which swallows silently
    StrictSink     bool              // true = any sink failure fails the Turn at once
    CaptureContent bool              // whether each model call's full input/output/reasoning and tool args/results go to spans (untruncated)
    AgentName      string            // names the turn span "invoke_agent <name>" and gen_ai.agent.name
    SpanAttributes []attribute.KeyValue // copied onto every span of the turn (user, tenant, version, ...)
}
```

Spans follow the OTel GenAI conventions plus Alibaba Cloud's `gen_ai.span.kind`:
`invoke_agent` (AGENT) → `react <label>` (STEP) → `chat <model>` (LLM) / `execute_tool <name>` (TOOL);
every span carries `gen_ai.conversation.id`, `gen_ai.session.id` and `loom.turn.index`. The built-in
providers' HTTP clients go through `TracingTransport` (OTel's `otelhttp`), which opens one CLIENT
child span per request, retries included, with the OTel HTTP conventions; loom adds the request and
response headers, masking only the API-key headers `Authorization` and `X-Api-Key` to their first and
last four characters plus length. No `traceparent` is sent upstream.

There is no Tracer field: OTel goes through the SDK's global TracerProvider, which is the
noop tracer until you configure one.

### 5.3 Deriving CloseReason

```
Priority:
  1. a sinkErr, which only strict mode records       → {Failed, agent_error}
     (it outranks the seal: the write that failed may be the one that persisted the answer)
  2. closeReason already set (sealed by FinalAnswer) → keep it
  3. ctx.DeadlineExceeded                           → {Cancelled, timeout}
  4. ctx.Canceled with a context.Cause              → {Cancelled, user_cancel |
   |                                                    timeout | host_shutdown | external_cancel}
   |                                                  ErrStalled → {Failed, stalled}
   |                                                  an unrecognised cause → {Failed, internal_error}
  5. handlerErr != nil:
       a cancellation error                       → {Cancelled, ...}
       ErrContentFilter                           → {Failed, content_filter}
       ErrOutputTruncated                         → {Failed, output_truncated}
       anything else                              → {Failed, agent_error}
  6. handlerErr == nil and no FinalAnswer           → {Failed, no_final_answer}
```

### 5.4 Built-in sentinel errors

```go
var (
    ErrUnsupportedCapability = errors.New("loom: provider does not support this request")
    ErrTurnClosed            = errors.New("loom: turn closed")
    ErrHostShutdown          = errors.New("loom: host shutdown")
    ErrExternalCancel        = errors.New("loom: external cancel")
    ErrStalled               = errors.New("loom: turn stalled")
    ErrContentFilter         = errors.New("loom: content filter")
    ErrSensitiveContentRisk  = errors.New("loom: sensitive content risk")
    ErrOutputTruncated       = errors.New("loom: output truncated")
)
```

`ErrContentFilter` means the model already returned `finish_reason=content_filter`.
`ErrSensitiveContentRisk` means the provider refused the call while the request was being
established, usually with an HTTP 400, so the call site has no `ChatResponse`. Providers
map their own official error types onto the latter, and policies above them must not match
a provider's private wording.

### 5.5 The three parts of one failure (FailureError)

In a multi-tenant product one failure often needs three parts: the raw error for
operators (with provider names, endpoints, and other internals), a provider-free
explanation for the model (tool results can become public, and the model echoes
what it sees), and whatever the product shows its eventual reader. loom only
carries the mechanism; it knows no product copy and does no string sanitizing or
keyword matching.

The public part carries a **key**, never copy: a `PublicKey` names an entry in the
product's own vocabulary (a message-catalog entry, an error code, and so on), and
loom carries it verbatim without rendering, interpreting, or validating it. No
persisted turn, item, or event ever holds ready-made public text; the product
renders the key at its own edge against its current catalog, so changing the copy
never requires migrating stored history. An empty key means the product declared
nothing, and readers fall back on ItemError.Code or CloseReason.Code.

```go
type PublicKey string // the product's public outcome key; zero means none declared

type FailureError struct {
    Model  string    // the model-facing text, free of provider internals
    Public PublicKey // the public outcome key, rendered by the product at its edge
    Cause  error     // the raw error, for operators
}

func Fail(cause error, model string, public PublicKey) error
func FailureOf(err error) (*FailureError, bool) // errors.As semantics, outermost wins
```

- `FailureError.Error()` returns `Cause.Error()` (Model when Cause is nil), so logs and
  existing error reporting keep seeing the raw text; `Unwrap()` keeps the
  `errors.Is/As` chain intact.
- On a tool failure, `ItemError.Detail` holds the raw text; `Message` and the tool
  message fed back to the model both go through `modelText` (unexported): the text
  is FailureError.Model when it is non-empty and otherwise stays the raw text (as
  before), so the stored Message is always exactly what the model saw;
  `ItemError.Public` comes from FailureError.Public. `Detail` is tagged `json:"-"`,
  so no serialization ever carries it out.
- The tool message fed back to the model (`AppendAssistantTurn`) uses
  `"tool execution error: " + modelText(err)`, matching `ItemError.Message`.
- When the handler returns an error or a strict-mode sink fails, `CloseReason.Public`
  is filled from `FailureOf(Cause)`; `CloseReason.Message` stays the raw text,
  unchanged.
- A tool-argument validation failure (`ToolArgumentError`) gets ItemError.Code
  `invalid_arguments` (previously `tool_failed`), with the model-facing guidance text
  as the message: the model must see that guidance verbatim, and the product is
  responsible for never wrapping a `ToolArgumentError` in a FailureError.
- Without a FailureError the behaviour is exactly what it was, apart from Detail being
  filled and the argument-error code becoming invalid_arguments.

### 5.6 Closure failure semantics

| Closure returns | Step / Stream behaviour |
|---|---|
| `nil` | Step Close(Completed) / Stream Finish(the accumulated value or SetFinalText) |
| a cancellation error | Step Close(Cancelled), and the error still propagates |
| any other non-nil error | Step Close(Failed, with Error filled in), and the error propagates |

---

## 6. The Sink family

### 6.1 The Sink interface and its events

```go
type Sink interface {
    ItemStarted(ctx context.Context, ev ItemStartedEvent) error
    ItemDelta(ctx context.Context, ev ItemDeltaEvent) error
    ItemFinished(ctx context.Context, ev ItemFinishedEvent) error
    LLMCalled(ctx context.Context, ev LLMCalledEvent) error
}

type ItemStartedEvent struct {
    TurnIndex uint64
    TurnPath  string
    Item      Item // the complete Item, in its initial state
    Time      time.Time
}

type ItemDeltaEvent struct {
    TurnIndex uint64
    TurnPath  string
    ItemPath  string
    Channel   DeltaChannel // Text / Arguments / Output
    Chunk     string
    Time      time.Time
}

type ItemFinishedEvent struct {
    TurnIndex uint64
    TurnPath  string
    Item      Item // the complete Item in its final state
    Time      time.Time
}

type LLMCalledEvent struct {
    TurnIndex uint64
    TurnPath  string
    StepPath  string // which step it hangs under; empty = the turn root
    Model     string
    Purpose   string
    Usage     Usage
    Time      time.Time
}
```

### 6.2 The Sinks that ship with the framework

```go
// For tests and debugging: collects every event in memory, with per-kind queries and Reset
loom.NewMemorySink() *MemorySink
```

Persistence, frontend push, and metrics are product implementations of `Sink`.

### 6.3 Sink error handling

- Swallow by default: on failure it calls `RunOptions.OnSinkErr(sink, err)` and the main flow continues.
- `StrictSink=true`: any sink failure marks the turn failed at once.
- A failed `AppendText` streaming chunk is always swallowed: losing a delta in the middle does not affect the accumulated value being persisted at the end.

---

## 7. Helpers

### 7.1 History → LLM messages

```go
func HistoryToMessages(history []Turn, input UserMessage) ([]Message, error)
func AppendAssistantTurn(msgs []Message, resp *ChatResponse, results []ToolExecResult) []Message
```

`HistoryToMessages` turns the nested Turn list plus this round's input into
`[]loom.Message` for the model:
- `user_message` → `Role=user`
- `reasoning` → accumulated into the `ReasoningContent` of the first assistant message that follows
- `tool_call` / `tool_result` → paired into `Role=assistant` (carrying ToolCalls) + `Role=tool`
- a history Turn that did not end cleanly returns an error rather than producing dubious context

### 7.2 Running tools

```go
func ExecuteToolCalls(ctx context.Context, w Writer, registry *ToolRegistry, calls []ToolCall) ([]ToolExecResult, error)
func RunToolByName(ctx context.Context, w Writer, label string, registry *ToolRegistry, name string, args any) (string, error)
```

- `ExecuteToolCalls` walks the ToolCalls a model returned: write the tool_call, invoke, write the tool_result. One failure does not stop the rest; `ToolExecResult.Err` records it.
- `RunToolByName` is the code-orchestration case: args is any Go value, which loom marshals, and loom assigns the call ID (`call_0`, `call_1`, ...).

A tool is the struct `*loom.Tool`, whose fields are all private, so the only way to get one is a
constructor; the constructors take the per-call limit as a required positional argument, so leaving
it out does not compile, and `timeout<=0` panics:

```go
type InvokeFunc func(ctx context.Context, argumentsJSON string) (string, error)
type ToolMiddleware func(next InvokeFunc) InvokeFunc

func NewTool(name, description string, params *Schema, timeout time.Duration, invoke InvokeFunc, opts ...ToolOption) *Tool
func NewArgsTool(contract *ArgsContract, description string, timeout time.Duration, fn func(context.Context, Args) (string, error), opts ...ToolOption) *Tool

func (t *Tool) Name() string
func (t *Tool) Info() ToolInfo          // a copy; Parameters is deep-copied
func (t *Tool) Timeout() time.Duration
func (t *Tool) Invoke(ctx context.Context, argumentsJSON string) (string, error)
func (t *Tool) With(opts ...ToolOption) *Tool // a decorated copy; name and limit unchanged

WithBillable() / WithEndsToolPhase() / WithDescription(string) / WithMiddleware(ToolMiddleware) / WithMaxOutputBytes(int)

func (r *ToolRegistry) InfoList() []ToolInfo
func (r *ToolRegistry) MaxTimeout() time.Duration
```

- **The limit is enforced inside `Invoke`**, so every path is bound by it: `ExecuteToolCalls`,
  `RunToolByName`, a react host's `ExecuteTools` scheduler, or a direct call. Each call runs under
  `context.WithTimeout`; only when the tool's own limit expires (the outer ctx is still live and the
  inner one reports DeadlineExceeded) does it return a `*ToolTimeoutError`
  (`errors.Is(err, ErrToolTimeout)`). When the outer ctx ends, the tool's own result and error come
  back unchanged. A `ToolTimeoutError` is not a cancellation: it does not match
  `context.DeadlineExceeded`, `IsCancelError` reports false, and the tool span is an Error with
  `gen_ai.tool.call.status=timeout` and the limit in `loom.tool.timeout_ms`.
- `runOneTool` records a timeout as `ItemError{Code: "tool_timeout"}`, whose Message tells the model
  it can change arguments, use another tool, or continue with what it has; the turn goes on.
- **No abandoned goroutines**: the limit works through ctx, and a tool must honor it. loom never
  leaves a timed-out call running on a separate goroutine, which would keep producing side effects
  after the turn that started it has ended.
- **Middleware** runs inside the timed-out ctx; it may short-circuit, and a middleware that blocks
  is bound by the same limit. Each middleware wraps the tool as it was before it was added, so the
  last added is outermost: `t.With(a).With(b)` runs b around a around the handler. A host decorating
  a tool built elsewhere thus sees that tool's finished result, and its own short-circuit errors are
  not rewritten by the tool's inner middleware.
- **Output truncation**: a successful output over the limit (`DefaultMaxToolOutputBytes`, 48 KiB,
  unless `WithMaxOutputBytes` sets another) is replaced by
  `{"truncated":true,"bytes":N,"limit":L,"preview":"..."}`, where preview is the first 1 KiB of the
  original (or the limit, if smaller) cut back to a whole UTF-8 character. It carries no text to
  localize; a host can rewrite it with `TransformToolResults`. Output that accompanies an error is
  never truncated.
- A host that declares turns stalled with `ErrStalled` must use a stall window longer than
  `registry.MaxTimeout()`, or a slow call is still within its limit when the whole turn is stopped.

### 7.3 StreamLLMToStep

```go
func StreamLLMToStep(ctx context.Context, w Writer, purpose string, model ChatModel, req ChatRequest) (*ChatResponse, error)
```

Bridges a streaming model response to the Writer:
- a `reasoning_content` chunk is written to a reasoning item as it arrives; the item opens on the first chunk, so no empty item appears
- `content` chunks accumulate into the returned `ChatResponse.Content`
- `tool_call` chunks are assembled into complete ToolCalls and returned without writing a tool_call item; §7.2 writes it just before invoking, which keeps tool_call and tool_result paired

### 7.4 Structured output

```go
func ChatStructuredArgs(ctx context.Context, purpose string, model ChatModel, req ChatRequest, contract *ArgsContract, opts ...StructuredOption) (Args, *ChatResponse, error)
```

The **same** `ArgsContract` that constrains tool arguments constrains what the model
returns: a provider with native `json_schema` support receives the same schema, one that
only supports `json_object` receives a JSON object request, a model that declares no
structured-output support fails, and the output is always validated locally against the
contract. The schema is never written into the prompt: a request that constrains the model by
rewriting the conversation is a hidden one. Loom asks once — an invalid response returns as a
`*StructuredOutputError` carrying it, and how many more times to ask, with what context, is the
caller's decision (a react turn feeds the error back beside the rest of the conversation).
**The attempt seam** (decision 33): `WithStructuredAttempts(n)` sets the budget,
`WithStructuredAttemptTimeout(d)` bounds each attempt, and `WithStructuredNextRequest(fn)` decides
what the next request says. Three boundaries are worth keeping: one attempt **is** one `CallModel`
— failover across models, the provider's transport retries, and the local validation after them —
so a per-attempt timeout bounds all of that rather than one physical request; `n > 1` **requires**
the callback, because what the second request says is not the framework's decision (that is the
policy decision 29 removed); and the callback is asked after any failure, including a request that
failed, which is how a product's `RetryOnError` is expressed without the framework owning such a
switch. Errors stay distinguishable: one attempt returns what its call produced, several wrap it in
a `*StructuredAttemptsError` that records the count and unwraps to the last failure, and a callback
that fails returns a `*StructuredNextRequestError` carrying its own error and the model failure
separately. Judging cost needs three numbers, not one: structured attempts, failover models, and
physical requests.

In `json_object` mode the prompt belongs to the caller, and the contract hands over material it
already validated: `contract.Example()` is an instance that satisfies the schema, and
`contract.JSONObjectPrompt()` is the whole instruction — ask for JSON, show the example, name the
fields. Loom never puts either of them into a request.

### 7.5 Synchronous calls and failover

```go
func CallModel(ctx context.Context, purpose string, model ChatModel, req ChatRequest, opts ...CallModelOption) (*ChatResponse, error)
```

The single entry point for synchronous model calls, responsible for tracing and per-call
failover. Providers still own transport retries. `ShouldFailover` and `GetFailoverModel`
decide whether to switch and which model to switch to.

---

### 7.6 The Responses API: evaluated, not adopted

**Decision**: no Responses API adapter. What it uniquely offers we already receive over chat
completions, and the part that is not portable is not worth binding to one provider.

**What was measured** (four providers, over raw HTTP and through `openai-go/v3`)

| provider | `/responses` | reasoning item | `message.phase` | tools | `text.format` | carrying history back |
|---|---|---|---|---|---|---|
| DeepSeek | ✓ `/v1/responses` | ✓ with `encrypted_content` | **✓ both `commentary` and `final_answer` observed** | ✓ | ✓ | ✓ |
| Ark | ✓ `/api/v3/responses` | ✓ `summary` + encrypted | ✗ | ✓ | ✓ | ✓ |
| Zhipu | ✓ `/api/v1/responses` | ✓ no summary, no encrypted | ✗ | ✓ | **✗ answers with Markdown** | **✗ 400: multi-turn needs `store` + `previous_response_id`** |
| OpenRouter (grok) | ✓ `/api/v1/responses` | ✓ `summary` + encrypted | ✗ | ✓ | ✓ | ✓ |

Only DeepSeek sets `phase`, and the SDK documents it as model-family behaviour ("For models like
`gpt-5.3-codex` and beyond") rather than a platform guarantee. It also labels the **message**, not
the text: a `final_answer` message can still carry commentary.

**Why not**

1. Its one uniquely useful ability, separating reasoning from message text structurally, is
   already carried over chat completions: `ReasoningContent` plus `ReasoningDetails`, whose raw
   JSON is exactly `summary` / `encrypted_content`.
2. The other, `phase`, is not portable — one provider, and model behaviour rather than a contract.
   A judgement resting on it is a judgement bound to a vendor.
3. It leans towards server-side turns (`store`, `previous_response_id`), the opposite of this
   design's "the caller holds history and the framework defines no Repository" (decision 20).
4. The migration is real work: an items-shaped protocol, an event stream ending with
   `response.completed` instead of `[DONE]`, and a per-provider divergence tax (Zhipu's Responses
   is partial).
5. Structured output gains nothing there and costs one more divergence (Zhipu ignores
   `text.format`).

**What this evaluation does not change**

A tool round's content can arrive alongside tool calls and already contain conclusions (measured:
one response holding `reasoning` + `content` + `tool_call`, where the content was the computed
result). The answer can therefore only come from a round in which tools have been removed, and chat
completions supports that fully: a terminal tool, physically removing the tools, and `tool_choice`.

**When to revisit**

1. the main models become OpenAI-family and single-vendor, where `phase` and typed reasoning items
   are a stable gain;
2. a client or toolchain that only speaks Responses has to be supported (compatibility, not
   capability);
3. a provider stops exposing chat completions.

### 7.7 The terminal tool and the final phase

**The problem** (measured): a tool round's `content` can arrive alongside tool calls and already
contain conclusions, while "there is no tool call" carries two different meanings at once — the run
finished, or it did not do what the protocol required (a stall, a plan, a refusal, a call written as
markup). So **the answer can only come from a round whose tools have been removed**, and "when that
round happens" needs to be a checkable commit point.

**The design**

1. **A data marker, not a policy**: a tool carries `EndsToolPhase` (API: `WithEndsToolPhase()`). The
   name belongs to the caller; the framework introduces no phase enum.
2. **Only success ends the phase**: a failed execution returns its error to the model as a tool
   result, and the phase stays open.
3. **The guarantees**: once the marked tool succeeds, tools are physically removed; every later
   request carries none, so its `content` is the answer by construction; the phase is irreversible;
   the answer is committed at most once per Turn — a failed stream is a **candidate**, not a
   committed answer.
4. **A mixed batch is rejected whole**: if a response contains a **valid** terminal tool, the batch
   must be **exactly one call**. When it is mixed, **nothing in the batch executes**, every call gets
   an error result (the protocol requires a result per `call_id`, or the next request is invalid),
   and the phase stays open.

   Evidence (nine runs, ~30 calls; three models × three task shapes):

   | batch shape | count |
   |---|---|
   | normal tools only | 8 |
   | terminal tool alone ✓ | seen in 8 of 9 runs |
   | **mixed ✗** | **1** (grok: `[calculator, finalize_answer]`, the last computation bundled with the finish) |
   | terminal tool twice ✗ | 0 |
   | an answer written after tools were removed | 9 of 9 |

   The runs also show a model bundling its **last normal call** with the terminal one, and that
   rejecting only the terminal call lets a side-effecting tool in the same batch run twice (the model
   reads the batch as failed and re-sends it). A pre-check over the whole batch is the only rule that
   can promise nothing happened in it.

5. **The error must point somewhere useful**: "Every call in this batch was skipped and the tool
   phase is still open. Re-send the normal calls you still need first; once you need none, call
   `{terminal tool}` on its own. Do not treat anything in this batch as done." Telling the model to
   call the terminal tool next would invite it to drop the evidence it was about to gather.
6. **No recovery policy inside the framework**: a missed or premature call, retries, retraction, and
   switching models belong to the caller. The product added automatic recovery and then narrowed it
   away, which matches "the framework provides atomic interfaces and guarantees; the policy is the
   caller's".

**Implementation conditions** (from review)

- The pre-check must run **before any execution**, and before budget deduction, execution hooks, and
  concurrency scheduling.
- The rule is defined by **call count** (a batch containing a valid terminal tool has exactly one
  call), and the marker must come from the registry's tool definition rather than from the name the
  model output.
- **A repeated mixed batch must consume model rounds, tokens, and time.** It is not progress;
  otherwise consecutive rejections slip past the idle protection.
- **The error has to reach the model**: an internal error field is not enough, the tool result's
  content must carry the message.
- **Three events, kept apart**: the tool phase ending, a candidate answer being produced, and the
  Turn being sealed. Removing tools only guarantees that generation happens without tools; it does
  not make the content deliverable. A soft landing and a terminal tool enter the same phase but keep
  different close reasons.
- **"At most one commit" is guaranteed by an atomic commit.** Relying on `ErrTurnClosed` was not
  enough: before sealing there were two windows — two concurrent commits passing the check, and a
  failed streaming closure followed by a retry. The commit is now claimed and applied in one
  critical section: the one-shot path checks, appends, and seals under the same lock, so the answer
  and the seal become visible together, while the streaming path holds the claim while its closure
  runs and then decides **under the lock** between committing and failing-and-releasing, which is
  what keeps a retry possible.
- The commit therefore separates **candidate from commit**: a failed stream leaves a `failed` item
  as an audit record, and only the `completed` one reaches the LLM history (the history conversion
  filters by status; reading by `Kind` used to feed a rejected draft to the model).
- A second commit made while a claim is held returns its own error, `ErrFinalAnswerInProgress`,
  rather than `ErrTurnClosed`: the latter is treated as a cancellation by `IsCancelError`, which
  would report "another commit is in flight" as a cancel and disturb the close-reason derivation.
  After sealing, `ErrTurnClosed` is still the answer.
- A **panic** in the closure is treated as a failure: the item is marked failed and the claim
  released before the panic continues to the caller. The framework still does not recover panics;
  this only keeps the state consistent.
- Boundaries: there is a window between the terminal tool succeeding and the state being committed
  (does a restart re-run it?), so the terminal tool is best side-effect free or idempotent, and
  "nothing in the batch executed" only covers tools the framework runs, not provider-hosted ones.
- Choices made in the implementation: a marked tool is **exempt from tool budgets** (exempted in
  exactly two places, `availableTools` and `reserveTool`, because the phase could not end
  otherwise); a mixed batch is refused with a new error code, `terminal_tool_not_alone`, beside the
  existing `tool_budget_exhausted`, and the message travels back to the model inside the tool
  result; `Config.ToolPhaseEndedPrompt` overrides the sentence announcing the change.

**Delivery belongs to the caller.** The framework owns the irreversible phase, the execution
boundary, generation state, errors and usage, and the atomic final commit and seal; the caller owns
whole-text review, draft replacement, presentation, and which candidate is committed. That is what
separates **producing a candidate** from **committing the answer**: after the tool phase ends a
caller may generate or review drafts without tools as often as it likes and commit exactly one
canonical answer, and rewriting a draft does not reopen the tool phase. If the framework ever
streams a final answer itself, that must be an explicit choice: once the first delta is public, whole
-text replacement can no longer be promised without a retraction mechanism.

**A final round without answer text is asked once more.** When a streamed final round ends
normally without a single answer delta (observed: Ark deepseek wrote the whole report into the
reasoning and left the answer empty), the reasoning has been delivered as reasoning but no answer
item was ever opened, so neither "commit at most once" nor "no retraction after the first public
delta" is touched. The request is repeated unchanged with one appended reminder, once; the
reasoning configuration stays as configured (changing it implicitly would also break the cache for
that request). Whitespace-only content has already opened an answer item and is excluded; a second
empty reply fails as an empty answer. A natural finish without answer text in a tool round likewise
leaves no draft and enters the final round. Hosts cannot replay the streamed final round, so this
belongs in the framework.

**More runs, and what they do not prove** (25 in total: three or four models across four task
shapes, only **one** of which carries a side-effecting tool): one mixed batch appeared, bundling the
read-only calculator with the terminal tool. Read it with its limits: 1/25 has a 95% interval of
about **0.1%–20%**, and the probe's system message *and* tool description both **explicitly require
the terminal tool to be called on its own**, so the true rate can only be higher. It is a point
estimate, not "about 4%, so this is safe". The side-effect evidence is weaker still: zero instances
in the one shape that has such a tool, times four models, which barely constrains a rare risk.

**Whole-batch rejection therefore stays the default as a protocol trade-off, not because it was shown
to be safer.** It gives the caller a clear, verifiable contract — "nothing in this batch executed" —
while whether rejecting only the terminal call would ever repeat a side effect needs measurement
rather than inference. Nor does rejecting the batch promise exactly-once side effects across a whole
task: a failed result write and a retry across batches still leave windows.

**"At most one extra round" is deleted.** A refusal occupies a round by itself, the normal calls then
have to be re-sent before the finish, and repeated refusals or spinning have **no round bound at
all** (the probe was simply cut off by its own cap of six).

**The framework now bounds the loop it introduced** (`Config.MaxConsecutiveRefusals`, default 3, zero
meaning the default, deliberately not switchable off): it counts *batches* that executed nothing —
both a mixed-batch refusal and budget refusals count, since changing the error code is not progress —
resets on any real execution, and at the limit it writes every call's error result first and then
returns a `*RefusedBatchesError` carrying the count and the last reason. The guard is needed because
`MaxSteps = 0` means unlimited, and `MaxToolCalls` counts only successfully reserved normal calls
while the marked tool is exempt, so neither is a reliable bound for a refusal loop. The caller's
round, time, and cost budgets remain theirs to set.

**What the compliance test does and does not show**: handing the model a *constructed* conversation in
which the batch had just been refused whole only shows whether it follows the text within six rounds.
Three of four models did and grok repeated one tool, so the wording shows promise; it says nothing
about natural frequency, recovery from a real refusal, or the relative cost of the two rules. That
constructed prefix even contradicted itself — its fabricated reasoning said it had looked the term
up while the tool results said nothing executed — which is another reason it is only a sign.

One measured constraint worth carrying: a fabricated or thinned-out assistant turn in a
thinking-mode provider is rejected with a 400 that demands its `reasoning_content` back. The
structured-reasoning carrier covers that path here; migrations and hand-built histories have to.

## 8. Package layout

```
github.com/loomagent/loom/
  doc.go                        package introduction

  # The declared-argument contract and the schema
  args.go args_arg.go           whole-call validation / typed handles (String/Uint/Enum/Date/...)
  args_contract.go              ArgsContract: build, compile, Decode
  args_error.go                 ToolArgumentError and the model-facing error
  argument_guidance.go          the expected / example arguments summary
  schema.go schema_model.go     the loom.Schema model
  schema_error.go               violation -> model-facing wording
  format_validation.go          format semantics (calendar / clock / leap second)
  structured_output.go          ChatStructuredArgs

  # The model abstraction and calling
  llm.go                        ChatModel / Message / ChatRequest/Response / Chunk / Stream
  reasoning_contract.go         the explicit reasoning switch and effort resolution
  call_model.go                 CallModel / per-call failover
  retry.go                      the shared retry schedule (Transient / RateLimit / Permanent)
  tracing.go                    OTel spans
  attempt_admission.go          the per-attempt admission seam (the policy belongs to the host)
  modelfactory/                 explicit model construction

  # Data model and execution
  turn.go item.go values.go     Turn / Item / UserMessage / ToolCall / ToolResult
  failure.go                    FailureError / Fail / FailureOf (the three texts of a failure)
  run.go                        Run / RunOptions / CloseReason derivation
  scope.go turn_root.go         the Writer core and the Turn root
  writer.go stream.go stream_impl.go  the Writer family and its streaming implementation
  sink.go sinks.go events.go    the Sink family and MemorySink
  usage_context.go              binding the usage scope

  # Tools and helpers
  tool.go                        Tool / ToolInfo / ToolRegistry / timeouts and truncation
  tools_run.go                   ExecuteToolCalls / RunToolByName
  messages.go                    HistoryToMessages / AppendAssistantTurn
  stream_llm.go                  StreamLLMToStep
  handlerregistry/              explicit handler registration
  calc/                          zero-dependency exact rational, unit, and calendar core
  tools/calc gettime web/...

  # Validation and conformance
  internal/schema/               the schema model itself
  internal/toolcontract/         the validator plus the official JSON Schema Test Suite subset
  testdata/format/               the suite's optional/format cases (date/time/date-time/uuid)

  # Surrounding frameworks
  modelprobe/                    behavioural model capability probing
  livetest/                      live-endpoint E2E driven by live.env
  contextpolicy/                 composable context-construction policies
  react/ react/review/           the provider-neutral ReAct runtime and quality gate
  prompttemplate/                placeholder validation and rendering
  sourceregistry/                source deduplication and stable references

  # Providers
  providers/ark deepseek openrouter zhipuai serper unifuncs
  providers/internal/openaicompat/  translation shared by the three OpenAI-wire providers
  providers/internal/probe/         probe serialization shared by four providers

  scripts/check-coverage.sh      the coverage floor
```

---

## 9. Design decisions

| # | Decision | Status |
|---|---|---|
| 1 | No cross-Turn references | done |
| 2 | Entirely 0-based | done |
| 3 | UserMessage is a singleton, stored as an Item with `[0]` | done |
| 4 | FinalAnswer is a singleton, stored as an Item with `[0]`, constrained by the state machine | done |
| 5 | One generic Item struct plus a Kind field; Writer parameters are strongly typed structs | done |
| 6 | The Writer API uses OOP handle objects, so agent code never sees an ItemRef | done |
| 7 | Timeouts travel through ctx only | done |
| 8 | CloseReason is `{Code, Message, Cause}`; Status expresses the broad class | done |
| 9 | Sub flow = nested Step; LLM-driven multi-agent is wrapped as a Tool by product code | done |
| 10 | Handler signature `(ctx, w TurnWriter, history, input)` | done |
| 11 | Three interface layers: Writer / Step / TurnWriter | done |
| 12 | The writer does not write the user_message; the caller persists it first and passes it in | done |
| 13 | Step and Stream\* are all closure style, with the framework managing Close/Finish/Abort | done |
| 14 | One-shot writes stay imperative | done |
| 15 | The streaming interfaces offer SetFinalText | done |
| 16 | `Write*` returns error instead of `*Item` | done |
| 17 | Item Status carries Failed and Cancelled | done |
| 18 | Sink failures are swallowed by default with OnSinkErr; strict mode is configurable | done |
| 19 | The three helpers: HistoryToMessages, tool execution, StreamLLMToStep | done, see §7 |
| 20 | History arrives through `RunOptions.History`; the framework defines no Repository | done |
| 21 | The framework ships only MemorySink; other sinks are product implementations | done |
| 22 | Tool arguments and structured output share one `ArgsContract` | done |
| 23 | Explicit reasoning: every call site declares the switch, and enabling it requires an explicit effort | done |
| 24 | The schema keyword set is closed; decoding rejects anything outside it | done |
| 25 | Tools are declared with typed handles rather than struct tags | done |
| 26 | `ValidateSchema` compiles its schema on every call; nothing caches it, because a schema is a plain value its caller may edit | done |
| 27 | The framework ships no throttling policy — windows, AIMD, circuit thresholds are deployment policy — only the per-attempt admission seam | done |
| 28 | A provider's structured reasoning round-trips as the raw blocks it sent, in order: Message, ChatResponse, and Chunk each carry it opaquely, and a stream is concatenated frame by frame as the vendor documents | done |
| 29 | the framework writes no prompt and performs no output retry: it asks once and hands back the response and the error; how many more attempts, and what they carry, is the caller's | landed |
| 30 | in `json_object` mode the prompt belongs to the caller; the contract only hands over what it validated at build time (`Example()` / `JSONObjectPrompt()`) | landed |
| 31 | an `integer` is judged by value (exact rational arithmetic); `format` is asserted in the contract while the schema keeps the specification's annotation semantics | landed |
| 32 | the subset suite's skips are counted in three categories: unmodeled keywords (18, a policy), keyword spellings (4, a policy), unimplemented constructs (14, a gap) | landed |
| 33 | structured output gains an attempt seam: the framework owns the count and each attempt's total deadline, the caller's callback says what the next request is, and `n>1` requires it | landed |
| 34 | one failure, three texts: the raw error goes to `ItemError.Detail` (`json:"-"`, never serialized), the model text to `Message`, and the public text to `Public`; `CloseReason` does the same, with Message always the raw text | landed |
| 35 | a message's content is parts, text and images in order; an image goes on a user message only, and only to a model that declared `Vision`, the one capability whose zero value refuses a request instead of passing it through | landed |
| 36 | every tool has a per-call limit, guaranteed by construction: `Tool` is a struct obtainable only from a constructor, the limit is a required argument, and the timeout and output truncation run inside `Tool.Invoke`; a timeout ends only that call (`tool_timeout`) and abandons no goroutine | landed |

Dropped: the Note family (reasoning plus a label already carries process information);
CloseDetector (external termination is a cancelled ctx with a cause); `Writer.RunTool`
(`RunToolByName` and `ExecuteToolCalls` cover it); `StreamToolCall` (the caller accumulates
the deltas).

---

## 10. Risks and open questions

### 10.1 Confirmed risks

- **Sink performance**: high-frequency deltas, one frame per token, can become a bottleneck with several sinks. The framework ships no buffering sink; product code implements one when it needs it.
- **Duplication across providers**: the three OpenAI-wire providers share their translation, but `Recv`, `Chat`, and `streamAdapter` are still maintained separately; sharing those needs a set of provider-level hooks whose benefit against their complexity is not yet demonstrated.
- **Ark's wire differences**: Ark uses the Volcengine SDK and does not share `openaicompat`, so its translation layer needs tests of its own (added).

### 10.2 Open questions

- **Images in the history**: a `UserMessage` carries text and image parts, but a stored `user_message` item holds text only, so an image reaches the model in the turn it was given and is not replayed by a later one; audio and file parts are not modelled.
- **Cross-Turn references**: a sub-agent referencing a tool result across the main turn would need a redesign; today product code wraps it as a Tool.
- **The visibility of rule-based constraints**: whole-call and field-level checks such as `NotBlank` do not appear in the expected-arguments summary, so a model learns about them only by failing. Making them visible would mean the builder carries prose aimed at the model.
