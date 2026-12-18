<!-- Overview, usage, and integration guidance for the Loom runtime. -->
**English** | [简体中文](README.zh-CN.md)

# Loom

Loom is a lightweight, event-driven agent runtime for Go. It turns an agent's
execution into a structured event stream that can be consumed by persistence,
realtime UI, logging, and observability backends.

Loom stays deliberately small: agent control flow remains ordinary Go code,
while models, tools, event sinks, and conversation history are replaceable
interfaces.

## Features

- Structured turns, nested steps, reasoning, tool calls, and final answers
- Streaming model and writer APIs
- Fan-out to multiple pluggable `Sink` implementations
- Provider-neutral `ChatModel` abstraction
- Image input beside text on a user message, through every built-in provider
- A reasoning turn's reasoning is carried back on the next call, text and, where a provider
  returns structured blocks, the blocks themselves unchanged and in order
- OpenTelemetry tracing with content capture disabled by default
- Optional, read-only [output text integrity diagnostics](docs/text-integrity.md)
- Built-in providers for Ark, DeepSeek, OpenRouter, and Zhipu AI

## Install

```bash
go get github.com/loomagent/loom
```

Loom currently requires Go 1.27 or newer.

## Quick start

Two runnable examples need no API key and no network:

```bash
go run ./examples/quickstart   # one turn, and what a Sink received from it
go run ./examples/react        # the ReAct loop calling a tool, against a scripted model
go run ./examples/structured   # a structured-output call, refused once and then satisfied
```

The tour below is the same shape as the first one.

```go
package main

import (
	"context"
	"fmt"
	"log"

	"github.com/loomagent/loom"
)

func main() {
	sink := loom.NewMemorySink()

	turn, err := loom.Run(context.Background(), func(
		ctx context.Context,
		w loom.TurnWriter,
		history []loom.Turn,
		input loom.UserMessage,
	) error {
		if err := w.WriteReasoning(ctx, "Plan", "Answer directly"); err != nil {
			return err
		}
		return w.FinalAnswer(ctx, "Hello, "+loom.TextOf(input.Parts))
	}, loom.RunOptions{
		ConversationID: "example",
		Input:          loom.TextUserMessage("Loom"),
		Sinks:          []loom.Sink{sink},
	})
	if err != nil {
		log.Fatal(err)
	}

	fmt.Println(turn.Status)
	fmt.Println(turn.Items[len(turn.Items)-1].Text)
}
```

## Tools

Tools are declared with `ArgsContract` and `NewArgsTool`. The whole contract —
the public tool name, each argument's type, description, required flag, and
constraints — is written once, and handlers read arguments through typed
handles, so no Go struct, no struct tags, and no string key at a read site are
involved.

Tool names are normally package constants. `ValidateToolName` and
`NewArgsContract` require 1–64 characters matching `^[a-z][a-z0-9_]{0,63}$`;
`ToolRegistry.Register` applies the same validation and rejects duplicate names.

Every tool declares a per-call limit: `NewArgsTool` and the raw-JSON `NewTool`
take it as a required argument and panic on a non-positive one. `loom.Tool` is a
struct with only private fields, so a constructor is the only way to get one, and
the limit is enforced by `Tool.Invoke` itself — every path that runs a tool,
including a host scheduler that calls `Invoke` directly, is bound by it. See
[Per-call limits](#per-call-limits).

A contract binds the schema, the compiled validator, and the error contract
once, and is immutable and safe for concurrent calls; compiling once avoids
rebuilding the schema for every invocation. Arguments are kept as raw JSON until
a handle reads them, so integers preserve their full 64-bit range instead of
being rounded through float64.

Errors expose `ToolArgumentError` metadata and render a bounded, compact
non-JSON `expected arguments` contract for model self-correction without dumping
the full schema. A validated `example arguments` JSON object is included when
the declared examples form a complete call.

A tool contract also covers the other direction of the interaction — the object
a model returns as structured output. [Tool contracts](#tool-contracts) declares
both with the same typed handles.

### Per-call limits

A stuck tool ends only its own call. Each `Invoke` runs under
`context.WithTimeout` with the tool's limit; when that limit, and only that
limit, expires, the call returns a `*loom.ToolTimeoutError`
(`errors.Is(err, loom.ErrToolTimeout)`), which `ExecuteToolCalls` and
`RunToolByName` record as a tool result with `ItemError.Code` `"tool_timeout"`.
Its text tells the model to retry with different arguments, use another tool, or
continue with what it has, and the turn carries on. When the caller's own ctx
ends first, the tool's result and error come back unchanged, so a cancelled turn
is never reported as a slow tool. The tool span records the limit in
`loom.tool.timeout_ms` and is marked Error with `gen_ai.tool.call.status`
`"timeout"`.

The limit works through ctx: a tool must honor ctx and return once it is done.
loom deliberately never leaves a timed-out call running on another goroutine,
because it would keep producing side effects after its turn has ended.

A successful result longer than `loom.DefaultMaxToolOutputBytes` (48 KiB; change
it per tool with `loom.WithMaxOutputBytes`) is replaced by
`{"truncated":true,"bytes":N,"limit":L,"preview":"..."}`, whose preview is the
first 1 KiB cut back to a whole UTF-8 character. The notice holds no text to
localize; rewrite it with `react.Config.TransformToolResults` if needed. Output
that accompanies an error is never truncated.

`Tool.With` returns a decorated copy — `WithDescription`, `WithBillable`,
`WithMiddleware`, `WithMaxOutputBytes` — with the same name and limit. Middleware
runs inside the limit and may short-circuit; each one wraps the tool as it was,
so the last added is outermost and a host decorating a tool it was handed always
sees that tool's finished result:

```go
guarded := tool.With(
	loom.WithDescription("Search the web. Prefer the cached results for repeated queries."),
	loom.WithMiddleware(func(next loom.InvokeFunc) loom.InvokeFunc {
		return func(ctx context.Context, argumentsJSON string) (string, error) {
			if out, ok := cache.Get(argumentsJSON); ok {
				return out, nil
			}
			return next(ctx, argumentsJSON)
		}
	}),
)
```

A host that cancels stuck turns with `loom.ErrStalled` must use a stall window
longer than `registry.MaxTimeout()`, or a slow call is still within its own limit
when the whole turn is stopped.

## Tool contracts

A tool contract is one declaration of typed handles, and the same declaration
serves both directions of a model interaction: the arguments the model sends to
a tool, and the object the model returns as structured output. Both are read
through the same handles and enforced by the same schema.

### Arguments — what the model sends to a tool

Each argument is a typed handle; the handle is both the declaration and the way
the handler reads the value:

```go
query := loom.String("query").Required().MinLen(1).Desc("Google search query.")
resultType := loom.Enum("type", "search", "news").Desc("Result type; defaults to search.")
dateFrom := loom.Date("date_from").Desc(`Optional lower bound, e.g. "2026-08-17".`)
dateTo := loom.Date("date_to").Desc(`Optional upper bound, e.g. "2026-08-18".`)
limit := loom.Uint("limit").Max(20).Desc("Maximum results to return.")

// A whole-call rule closes over the handle it points at, so the diagnostic names
// the field without a string literal.
validateDateRange := func(_ context.Context, from, to string) error {
	if from != "" && to != "" && from > to {
		return loom.InvalidOn(dateTo, "date_to must not precede date_from")
	}
	return nil
}

contract := loom.MustArgsContract("web_search",
	query, resultType, dateFrom, dateTo, limit,
	loom.Cross(dateFrom, dateTo).Using(validateDateRange),
)

tool := loom.NewArgsTool(contract, "Run a Google search.", 30*time.Second,
	func(ctx context.Context, args loom.Args) (string, error) {
		return search(ctx, query.Get(args), resultType.Get(args), int(limit.Get(args)))
	},
)
```

`Get` returns the argument with the type fixed at declaration, so a read site
has no string key and no type assertion. An optional argument the model omitted
reads back as its zero value, and `Present` distinguishes "omitted" from
"present but empty". Integers are unsigned (`Uint`), so counting arguments
cannot be negative and the schema rejects negatives too. `Date`, `Time`,
`DateTime`, and `UUID` project both a `format` and a matching shape `pattern`,
so providers that ignore `format` still constrain the value. `NotBlank` is the
standard schema idiom for "not empty or whitespace", so it reaches the model in the
schema rather than only in a failure message. It constrains content, not presence:
an omitted optional argument still passes, and `Required` stays the way to ask for
presence. When an argument would need more than one `pattern` — a format's shape and
an explicit pattern, or a format and `NotBlank` — the extra ones become `allOf`
branches, so both are enforced instead of one replacing the other. Unknown arguments
are rejected by default.

Field checks take a `FieldValidator[T]`; whole-call checks are declared with
`Cross`, which takes the typed handles it reads:

```go
loom.Cross(dateFrom, dateTo).Using(validateDateRange)
```

The handles make the rule's dependencies part of the contract: every handle is
checked against the declared arguments when the contract is built, the rule is
skipped when none of its arguments are present, and the check receives typed
values rather than `Args`. Give the rule a name: an inline literal works, but a
named function is testable and identifiable in stack traces.

Point an error at a field with the handle, not a string. A rule defined
alongside its handles closes over them and calls `InvalidOn(dateTo, ...)`. A
package-level rule that cannot close over a handle uses
`InvalidAt("date_to", ...)` instead; that name is checked against the declared
arguments, and one that does not match is treated as an internal error rather
than a model-facing correction request. Validators report model-facing problems
with `Invalid`, `InvalidAt`, or `InvalidOn`; any other error is treated as an
internal failure, and `errors.Join` may report several problems from one
validator.

Validation runs in two layers. JSON Schema runs first and enforces type,
presence, enumeration, and the declared range and format constraints; when it
rejects the call, declared validators do not run, because they assume a
well-shaped value. Once the schema passes, every validator runs and its problems
are collected, so the model receives all business-rule violations in a single
turn instead of one per retry. Validators must therefore be cheap, side-effect
free, and safe to run even when another validator has already failed.

### Responses — what the model returns as structured output

`ChatStructuredArgs` uses the same `ArgsContract` as tool arguments — the same
`String` / `Uint` / `Enum` declarations, the same schema, the same typed handles
— only here the contract constrains what the model returns instead of what the
model sends. The provider receives that schema through native `json_schema`, or
through a `json_object` request when that is all the model declares. Loom never
writes the schema, or anything else the caller did not write, into the prompt: a
model that declares no structured-output support fails rather than being asked
anyway, and a capability left undeclared sends the request exactly as written. In
`json_object` mode the prompt has to ask for JSON itself, and to show the shape. That is
the OpenAI-compatible convention rather than one vendor's quirk, and providers enforce it:
DeepSeek [documents](https://api-docs.deepseek.com/guides/json_mode) that the system or
user prompt must contain the word `json` and an example of the expected JSON, and the live
suite shows DeepSeek and Ark both rejecting the request without it — `400 Prompt must
contain the word 'json' in some form to use 'response_format' of type 'json_object'` — as
a permanent failure Loom does not retry. Two more points from that guide shape this path: `max_tokens`
has to leave room for the whole object, because a truncated response is reported as
an invalid one, and the API may occasionally return empty content, which is reported
the same way. Two methods carry the shape for such a request: `contract.Example()`
returns an example the contract assembled from the declared `Example` values and
validated, and `contract.JSONObjectPrompt()` returns the whole instruction —

```text
Answer with JSON of exactly this shape:
{"confidence":0.6,"notes":"fast but damaged","verdict":"mixed"}

Fields: confidence=<number, required, 0..1>; notes=<string, required, min length 1, max length 80>; verdict=<string, required, one of ["positive","negative","mixed"]>
```

Loom still never places either in a request: the caller asks and decides. That is why a
task description joins them without anything being rewritten —

```go
messages := []loom.Message{
    {Role: loom.RoleSystem, Parts: []loom.ContentPart{loom.TextPart(contract.JSONObjectPrompt())}},
    {Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("Judge the overall sentiment of this delivery review.")}},
}
```

— and why it is worth keeping the format rules in one place. The task description
should say what to decide, what to weigh, and which business rules apply; the shape comes
from the contract. Three live runs against a `json_object` model show why. With the
instruction in its own message, the first attempt satisfied the contract. A task that also
demanded a one-line explanation had that demand silently dropped: `response_format:
json_object` already forces a single JSON value, so the task lost without producing any
error to notice it by. And a prompt that never showed the shape at all got an object the
model invented (`sentiment`, `text`, `details`), which the contract rejected — that is the
failure the instruction above prevents. Content requirements travel fine either way:
asking for Chinese produced Chinese field values and still passed. A model with native
`json_schema` support needs none of this, because the endpoint enforces the shape instead.

The response is always validated against the same contract locally, so what the
provider was told and what is enforced cannot drift:

```go
summary := loom.String("summary").Required().MinLen(1).MaxLen(200).Desc("Summary of the result.")
contract := loom.MustArgsContract("summary_result", summary)

args, response, err := loom.ChatStructuredArgs(ctx, "summary", model, request, contract)
summary.Get(args)
```

Every response must be one complete JSON value that satisfies the contract,
whichever way the model was constrained — `json_schema`, a `json_object` request,
or not at all because the capability is undeclared. Markdown fences, surrounding
prose, multiple JSON values, unknown
arguments, and constraint violations are rejected; JSON whitespace is accepted.
No strict-mode option is required. Use `WithStructuredValidator` for business
rules that a schema cannot express.

An invalid response — invalid JSON, a constraint violation, or a failed business
rule — comes back as `*StructuredOutputError` carrying the response, alongside the
same `*ChatResponse` the call produced. Loom asks once: how many more times to try,
and what to send with the next request, is the caller's policy, and a ReAct turn
answers it by putting the error into the conversation beside everything else it
knows.

### Retrying a structured call

A retry needs the caller for a reason: the useful part is *what to send the second
time* — the rejected output, why it was rejected, and whatever context the caller
holds. In `json_object` mode the first prompt must already ask for JSON and show the
shape, since the provider can refuse the request otherwise; the retry is where the
schema and the contract's example usually get added.

For a bounded retry inside one call, the framework owns the loop and the caller owns
the decision:

```go
args, _, err := loom.ChatStructuredArgs(ctx, "summary", model, request, contract,
    loom.WithStructuredAttempts(2),
    loom.WithStructuredAttemptTimeout(2*time.Minute),
    loom.WithStructuredNextRequest(func(_ context.Context, attempt loom.StructuredAttempt) (*loom.ChatRequest, error) {
        next := attempt.Request                                  // the request that just failed
        next.Messages = append(next.Messages,
            loom.Message{Role: loom.RoleAssistant, Parts: []loom.ContentPart{loom.TextPart(attempt.Response.Content)}},
            loom.Message{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("Return one JSON value matching:\n" + schemaJSON)}})
        return &next, nil                                        // nil stops and reports the failure
    }))
```

Asking for more than one attempt requires that callback, because the framework does not
choose what the second request says; one attempt is the default and behaves exactly as a
single call. One attempt covers the whole model call — failover across models and the
provider's transport retries included — and the validation after it, so a per-attempt
timeout bounds all of that rather than one physical request: an attempt that exceeds it
fails with `ErrAttemptTimeout`. The callback is not called when the caller's ctx has ended
or when the attempts are spent, and it is told the attempt number, the request, the
response, why it failed, and the contract.

Errors stay distinguishable: with one attempt the error is exactly what the call produced;
with several, a `*StructuredAttemptsError` records how many were spent and unwraps to the
last failure, while a callback that itself fails returns a `*StructuredNextRequestError`
carrying that error and the model failure separately.

A retry that belongs to a wider conversation — one that needs the rest of the history, a
different model, or a human decision — stays outside the call, and then the loop is a few
lines:

```go
schemaJSON, _ := jsonv2.Marshal(contract.Schema())
messages := base
for attempt := 1; ; attempt++ {
    args, _, err := loom.ChatStructuredArgs(ctx, "summary", model,
        loom.ChatRequest{Messages: messages}, contract)
    if err == nil {
        break
    }
    var invalid *loom.StructuredOutputError
    if !errors.As(err, &invalid) || attempt == 3 || ctx.Err() != nil {
        return err // a request-level failure, which the provider already retried
    }
    messages = append(messages,
        loom.Message{Role: loom.RoleAssistant, Parts: []loom.ContentPart{loom.TextPart(invalid.Content)}},
        loom.Message{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart(fmt.Sprintf(
            "Your previous output was rejected: %v\nReturn one JSON value matching:\n%s",
            err, schemaJSON))}})
}
```

Reaching a `*StructuredOutputError` means the model answered and the answer was
unusable; any other error came from the request itself, where the provider's retry
schedule already did its work. Only the caller can tell those apart, and only the
caller decides whether the next attempt repeats the request, adds the schema, or
gives up.

### The schema both directions share

Both directions build on one schema model. `loom.Schema` carries exactly the
keywords the declared-argument builder emits, and decoding rejects any other
keyword, so a schema cannot advertise a constraint the validator silently
ignores. A keyword value the specification defines as an integer has to be written as
one: `minLength: 2.0` is refused, although an *instance* of `2.0` is an integer and
is read as one. `internal/toolcontract` records all three categories of test-suite
cases Loom skips — unmodeled keywords, keyword spellings, unimplemented constructs — with
their counts asserted, so changing one has to update the record.

Some constraints are enforced through a projected `pattern` rather than the
keyword itself: `Date`, `Time`, `DateTime`, and `UUID` set `format` *and* a
matching shape pattern, and a `format` with no pattern is refused when the
contract is built. An `integer` is matched by value rather than by spelling, so `1.0` and
`5e0` are integers; the read goes through exact rational arithmetic, so a literal too large
for a `float64` still arrives exactly, and one out of `uint64` range is a model-facing type
problem rather than a panic on read.

`format` itself stays the specification's annotation, and `ValidateSchema` asserts no format,
because the specification does not. What the contract adds is the part a shape cannot express:
`Date` refuses a day the calendar does not have, `Time` and `DateTime` refuse a clock's
impossible components and a leap second claimed anywhere but 23:59:60 UTC, and the shape pattern
already decides `UUID`. Those are the specification's own cases, vendored under
`testdata/format` and run by `TestFormatCases`. `Time` is RFC 3339 full-time, so it requires an
offset.

`loom.ValidateSchema(schema, value)` runs the same check a contract runs, for a
value produced elsewhere, and `loom.ConstJSON(v)` renders a value as the raw JSON
a `const` holds.

## Packages

- `github.com/loomagent/loom`: runtime, events, writers, sinks, tools, and model abstractions
- `github.com/loomagent/loom/handlerregistry`: concurrent, explicit handler registration
- `github.com/loomagent/loom/modelfactory`: storage-independent model construction and configuration loading
- `github.com/loomagent/loom/modelprobe`: behavioral model capability probing and declaration comparison
- `github.com/loomagent/loom/contextpolicy`: composable context construction and audit decisions
- `github.com/loomagent/loom/react`: provider-neutral ReAct runtime and policy interfaces
- `github.com/loomagent/loom/react/review`: generic ReAct quality gate
- `github.com/loomagent/loom/prompttemplate`: explicit prompt placeholder validation and rendering
- `github.com/loomagent/loom/sourceregistry`: storage-neutral source deduplication and stable citation IDs
- `github.com/loomagent/loom/sourceregistry/sourceregistrytest`: reusable Store conformance suite
- `github.com/loomagent/loom/providers/ark`: Volcengine Ark provider
- `github.com/loomagent/loom/providers/deepseek`: DeepSeek provider
- `github.com/loomagent/loom/providers/openrouter`: OpenRouter provider
- `github.com/loomagent/loom/providers/serper`: Serper web-search provider
- `github.com/loomagent/loom/providers/unifuncs`: Unifuncs document-reader provider
- `github.com/loomagent/loom/tools/web/sourcedate`: provider-neutral publication-date extraction
- `github.com/loomagent/loom/tools/web`: provider-neutral search and reader contracts
- `github.com/loomagent/loom/calc`: zero-dependency exact rational arithmetic, unit conversion, and calendar date math core
- `github.com/loomagent/loom/tools/calc`: Loom tool suite (`calc_eval`, `calc_convert`, `calc_date`) backed by `calc`
- `github.com/loomagent/loom/tools/gettime`: fixed Beijing-time tool

The architecture and the decisions behind it are documented in
[DESIGN.en.md](DESIGN.en.md), also available in [Chinese](DESIGN.md).

## Model factory

Every `ChatRequest.Messages` must contain at least one `RoleUser` message.
Keep task input in that message and trusted instructions in `RoleSystem`.
A history ending in an assistant or tool message is valid if it includes an
earlier user message. Missing user messages return `ErrMissingUserMessage`
wrapped in `RequestValidationError` before HTTP requests or model failover;
Loom does not invent a task or convert another role to user. Structured calls
also reject missing tasks before corrective retries or next-request callbacks.

[Call lifecycle observers](docs/call-lifecycle.md) add explicit call/invocation/attempt identities and preserve mandatory persistence failures across retries, failover and streams. Hosts own snapshot storage, execution fencing and retention.

Optional `ModelInfo` and host-owned `ModelRef` keep the configured request target separate from provider-reported model aliases. See [model identity and snapshot references](docs/model-identity.md) for event, attempt, probe and persistence boundaries.

`modelfactory` selects providers explicitly and does not infer them from a URL.
It accepts plain Go configuration and has no database or ORM dependency:

```go
model, err := modelfactory.Build(modelfactory.Config{
	Provider: modelfactory.ProviderOpenRouter,
	APIKey:   os.Getenv("OPENROUTER_API_KEY"),
	Model:    "openai/gpt-5",
})
```

`Config.AttemptLimiter` paces **each physical attempt** the retry schedule makes, which is the
one thing a host cannot do from outside: Loom owns the retry loop, so a `ChatModel` wrapper can
pace logical calls but not one attempt of a retry. The framework ships **no implementation** —
how many requests a credential may have in flight, and how that changes as a provider pushes
back, is deployment policy. `QuotaKey` names the credential the window is shared by (pass a
fingerprint, not the secret); `QuotaLabel` is a low-cardinality name for whatever the limiter
reports.

Applications that select models by ID can implement
`modelfactory.ConfigLoader` and use `modelfactory.Factory`. A loader may read
from a file, environment variables, a secrets manager, or a database without
coupling Loom to that storage system.

### Extra request headers

All built-in chat providers (Ark, DeepSeek, OpenRouter and Zhipu AI) and
`modelfactory.Config` accept the same optional `RequestHeaders map[string]string`:

```go
model, err := modelfactory.Build(modelfactory.Config{
	Provider: selectedProvider,
	APIKey:   os.Getenv("MODEL_API_KEY"),
	Model:    os.Getenv("MODEL_NAME"),
	RequestHeaders: map[string]string{
		"X-Application": "my-application",
	},
})
```

`Build`, loader-backed `Factory.Build` and direct provider constructors validate
and snapshot these headers. HTTP, SSE and their retries use the same snapshot;
later map changes do not affect a constructed model. Shared HTTP clients remain
unchanged. Case-insensitive duplicate names with different values, invalid HTTP
names/values, and SDK-owned authentication or framing/format headers fail locally
with `loom.ErrInvalidRequestHeaders` (also `modelfactory.ErrInvalidConfig` through
the factory). Use `APIKey` for authentication. Errors omit header values.

Account requirements belong in the application's shared loader or constructor,
selected explicitly by provider, endpoint and credential. For example, applications
whose Ark accounts require `x-ark-moderation-scene: skip-ark-moderation` set that
entry there, so business models and capability-probe builders inherit it. Other
providers need no such entry; Loom applies no private account policy by default.
Keep application boundary checks to prevent bypassing this shared construction
path. Extra headers cannot detect a requirement the application never declared,
or control separate SDK clients/APIs outside Loom's Chat/Stream interface.

### Image input

A message carries its content as parts, text and images in order. An image
goes on the user message, next to the text that talks about it:

```go
model, err := modelfactory.Build(modelfactory.Config{
    Provider:     modelfactory.ProviderOpenRouter,
    APIKey:       os.Getenv("OPENROUTER_API_KEY"),
    Model:        os.Getenv("MODEL_NAME"),
    Capabilities: &loom.ModelCapabilities{Vision: true},
})
response, err := model.Chat(ctx, loom.ChatRequest{
    Messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{
        loom.TextPart("What is in this image?"),
        loom.ImagePart("https://example.com/cat.png", "low"),
    }}},
})
```

`ImagePart`'s second argument is the endpoint's `detail` setting, sent as
given: Loom keeps no list of accepted values, because each provider defines its
own. An empty string sends no `detail`, and the provider applies its default.
`loom.TextOf(parts)` is a message's text alone, for a handler or a check that
does not read the images; `loom.TextUserMessage(text)` builds the input a
text-only turn needs.

`Vision` is the one capability that fails closed. A model built without
`Vision: true` refuses an image in a `RequestValidationError` before anything is
sent. So does an image on a system, assistant, or tool message: those travel as
text, and the model would answer without ever seeing the image. All four
built-in providers send an image the same way, as a content-parts array on the
user message.

An image belongs to the turn it is given in. A user message in the history is
text (`Item.Text`), so a later turn that replays it does not send the image
again. With content capture on, an inline image is written to the span with the
rest of the prompt.

## Model capability snapshots

Built-in providers own a copy of the capabilities supplied at construction.
`Capabilities()` returns an independent copy, so later edits to the input or a
returned effort slice do not change the model's declaration. Use
`ModelCapabilities.Clone()` when retaining a declaration in a custom model.
Cloning preserves effort order, unknown values, and nil versus empty efforts;
it does not infer capabilities or select defaults.

`modelprobe.Probe` snapshots its declared capabilities, candidate efforts and
source URLs before invoking the builder. Hosts may reload their configuration
from a builder callback without changing that audit's inputs. As with provider
construction, callers must not mutate the inputs concurrently with the initial
copy. These snapshots describe local configuration; they do not pin the remote
model behind a provider alias.

## Model capability probing

`modelprobe` observes real API behavior instead of trusting configuration. It
tests default and explicit reasoning behavior, accepted reasoning-effort values,
and native JSON object and JSON Schema output. Reports distinguish positive,
negative, and operationally inconclusive checks, carry a versioned JSON schema,
and can be compared with declared `loom.ModelCapabilities` without a database:

```go
base := modelfactory.Config{
	Provider: modelfactory.ProviderOpenRouter,
	APIKey:   os.Getenv("OPENROUTER_API_KEY"),
	Model:    "openai/gpt-5",
}

report, err := modelprobe.Probe(ctx, modelprobe.BuilderFunc(
	func(_ context.Context, capabilities loom.ModelCapabilities) (loom.ChatModel, error) {
		cfg := base
		cfg.Capabilities = &capabilities
		return modelfactory.Build(cfg)
	},
), modelprobe.Options{
    DeclaredCapabilities: &loom.ModelCapabilities{
        Reasoning: loom.ReasoningSupportAlwaysOn,
        ReasoningEfforts: []loom.ReasoningEffort{"minimal", "low", "medium", "high"},
    },
    DeclarationSource: "reviewed OpenRouter catalog snapshot",
    DeclarationSourceURLs: []string{"https://openrouter.ai/api/v1/models"},
})
```

By default, request errors remain inconclusive and never silently become an
"unsupported" capability. Applications may provide an `ErrorClassifier` when
their provider exposes a reliable unsupported-parameter error classification.
Adapter-local validation errors remain inconclusive even with that classifier.

Object and Schema are independent checks. Schema probes include a fresh random
constraint only in the supplied schema and validate the complete response after
a normal `stop`; truncated or abnormally terminated output is inconclusive.
Reports retain the requested schema and response model for auditing. A passing
sample demonstrates that request and output, not enforcement of every JSON Schema
keyword. `Observed.StructuredOutput` retains the strongest observed success even
when the other check is inconclusive; `Coverage.StructuredOutput` requires both
checks to be conclusive. Inspect individual checks before interpreting the summary.
If `Probe` returns an error after starting, retain its partial report: completed
checks are preserved, and cancellation prevents further experiments.

Probe candidates come only from the administrator's `Options.DeclaredCapabilities`.
`Options.ReasoningEfforts` can explicitly restrict diagnostic candidates; an empty
slice skips them. There is no built-in model catalogue or alias map. Reports record
configured candidates, tested/untested/unresolved efforts, actual wire parameters,
request acceptance, and returned reasoning evidence separately. `Complete` and
`CandidateCoverageComplete` mean the configured candidates were tested. They do
not certify native semantics. Historical reports keep their recorded facts.

`ReasoningEffort` is an open provider-native string type. Administrators must enter
the exact supported values for their provider and model version. Business choices
come exclusively from `ModelCapabilities.ReasoningEfforts`; the Go constants are
convenience values, not a global whitelist. Values are case-sensitive, never
normalized, aliased, ranked, or converted to token budgets. Adapters transmit the
selected value unchanged, including values introduced after an SDK release.

Use `ValidateModelReasoningCapabilities` at save time and `ResolveModelReasoning`
at request time. Every request requires an explicit reasoning switch. Enabled
reasoning requires an explicitly selected effort when the model declares efforts;
disabled reasoning rejects any effort. A confirmed model with no adjustable
strengths uses only the explicit switch. Imported model records that have not been
reviewed must set `ReasoningEffortsUnconfirmed: true`; they cannot enable reasoning.
`OfficialDefaultReasoningEffort` records the reviewed official default. It must
belong to the declared effort list when supplied. It never fills a missing task
choice or changes an existing selection.
Only isolated `ReasoningProbeCapabilities` models intentionally omit controls to
observe provider defaults. Probe results never change business declarations.

## Prompt templates

`prompttemplate` validates that required placeholders occur exactly once before
rendering them. Built-in placeholders cover user input, assistant answers, and
conversation context; callers may also use arbitrary placeholder strings.

## Source dates

`tools/web/sourcedate` conservatively extracts publication dates from the top
of Markdown documents. It recognizes labelled and standalone English, ISO, and
Chinese date formats while rejecting implausibly old or future dates. Results
include the original text, parsed UTC date, evidence source, and confidence.

The package only parses document content. Search-provider metadata and source
registry policies intentionally remain outside this package.

## Source registry

`sourceregistry` assigns stable `SRC-N` references within a conversation or
other namespace. It normalizes URLs, deduplicates within and across batches,
allocates new references consecutively in first-seen order, preserves metadata
provenance, and upgrades full-content availability monotonically:

```go
store := sourceregistry.NewMemoryStore()
registry, err := sourceregistry.New("conversation-123", store)
if err != nil {
	return err
}

refs, err := registry.EnsureBatch(ctx, []sourceregistry.Input{
	{URL: "https://example.com/report", Origin: "web_search", Title: "Report"},
	{URL: "https://example.com/report#results", Origin: "web_reader", HasContent: true},
})
```

The two observations above share one sequence and content path. `Created` is
true only on the first input, so it can be counted without double-counting.
Applications can replace `MemoryStore` with a transactional database Store.
The Store contract requires per-namespace linearizability, unique URL and
sequence keys, contiguous allocation, ordered results, and all-or-nothing batch
commits. A custom URL normalizer can implement product-specific rules such as
tracking-parameter removal.

Database adapters can run the same conformance suite used by `MemoryStore`:

```go
func TestStoreContract(t *testing.T) {
	sourceregistrytest.TestStore(t, func(t *testing.T) sourceregistry.Store {
		return newTestStore(t)
	})
}
```

The suite checks empty batches, ordered contiguous allocation, metadata merging,
namespace isolation, returned-value aliasing, canceled transactions, and
linearizable concurrent registration of both distinct and identical sources.

## ReAct runtime

`react.Run` handles streaming model calls, tool execution, per-tool and total
budgets, finish reasons, and a final tool-free soft landing. Applications can
extend it without forking the loop through three small policy interfaces:

- `StepPolicy` adjusts context, visible tools, and tool choice before a call.
- `AfterToolsPolicy` reviews results, changes context, or stops the loop.
- `FinishPolicy` accepts or rejects a model's attempt to finish.

`contextpolicy.ReactStepPolicy` adapts composable context builders to the loop.
`react/review.Policy` supplies a stateful quality gate while leaving the actual
reviewer, criteria, and instructions to the application.

Set `cfg.ReserveTools` when accepted calls must be recorded before execution.
The callback receives one batch in model order, its original call positions,
trusted helper/terminal classification, and business counters after reservation.
Persist the whole batch in one transaction before returning success. A callback
error stops the run before the batch reaches the tool scheduler. Rejected calls
never enter the batch; accepted helpers and terminal calls do, without consuming
business quotas. Snapshot mutations cannot change runtime state or call identity.

Bind the batch's zero-based `Step` and each call's `Index` to an application-owned
execution scope; a model's call ID alone is not a durable identity. Reservation
is distinct from execution and completion. This hook does not restore budgets
after a restart, retry failed persistence, or replace execution lifecycle events.

### Stream the final reasoning and answer

Use `react.RunToFinalAnswer(ctx, turnWriter, cfg)` for a user-facing turn. It uses
the same loop as `Run`, then calls the model with **no tools** and streams both
optional reasoning and content to the configured sinks. Set `cfg.Reasoning`
explicitly, including an effort when the model declares selectable efforts; the
final phase preserves that configuration. Do not call `FinalAnswer` afterwards:
a successful return has already committed it (`Result.FinalAnswerCommitted`).

The final phase starts after a successful terminal tool, an accepted natural
finish, an after-tools stop, or a research budget boundary. A natural answer is
kept as an **undelivered draft** in model context, then regenerated in the final
round; this costs another model call but makes its first content delta streamable.
A natural finish without any answer text (typically a reply written into the
reasoning) leaves no draft and goes straight to the final round.
No terminal tool call is fabricated. `Result.FinalizationReason` identifies the
transition, and `EndedByTool` is set only for an actual successful terminal tool.
Choose this entry point only when natural finalization is allowed; keep `Run`
when a terminal tool implements a mandatory business contract or when the loop
is a nested step whose answer the caller must inspect before committing.

`loom.StreamLLMToFinalAnswer` is also available for a direct tool-free model call.
It opens a reasoning item only when reasoning arrives, and opens the final answer
on its first content delta. Both channels reach `Sink.ItemDelta` before reading
the next model frame. Neither the full reasoning nor the full answer is buffered
before delivery. The complete texts remain available in the returned response.

`Config.StableToolPrefix` sends the whole registry, in registry order, with every
request of a run, the final round included. Providers that render tool
definitions into the prompt then see one prefix for the whole run, so neither a
budget withdrawing a tool nor the final round dropping them breaks the prompt
cache at the tool definitions. The plan still decides what may run: a call to a
tool outside it is refused at execution with its budget reason, and a round whose
plan has no tools (the final round in particular) carries them with
`tool_choice=auto` only for the prefix and never executes one. A call made before
any answer text is discarded and the round is asked again with
`PrefixToolCallPrompt` appended, up to `MaxPrefixToolCallRetries` times, before a
last request without tools; once a streamed answer has started, later calls are
discarded and the answer commits. A model that keeps calling withdrawn tools
until `MaxConsecutiveRefusals` ends the tool phase with reason `tool_budget`
instead of failing the run. `Result.FinalTools` names the tools of the
request that produced the answer, so a follow-up call on `Messages` can reuse the
same prefix. The final round sends the same `Config.Reasoning` as the tool
rounds: providers that render history per reasoning mode would otherwise break
the cache at the final round even when messages and tools are identical.
If reasoning resumes after content, it is streamed as another reasoning item.

A streamed final round that ends normally without a single answer delta,
typically because the model wrote its whole reply into the reasoning, is asked
once more: the reasoning stays delivered as reasoning, the request is repeated
unchanged with `EmptyAnswerPrompt` appended, and only that second reply can
become the answer. No answer item was opened, so nothing is retracted and the
Turn still carries one answer. Content that is only whitespace has already
opened an answer item and fails as before, as does a second empty reply.
`Result.EmptyAnswerRetries` and `Result.PrefixToolCallRetries` count these
re-asks.

Use `RunOptions.StrictSink: true` when persistence is mandatory. Truncation,
content filtering, cancellation, stream failures, empty answers, missing normal
stop, and unexpected tool calls cannot commit a successful final answer. Partial
items are retained with their status. Once final streaming begins, the loop does
not automatically replay or switch models; configured sensitive-content fallback
applies to the research phase. See the credential-free `examples/react` program.

### Structured output inside a ReAct loop

Two shapes are idiomatic, and neither needs a retry loop written by hand:

- **A terminal tool carries the contract.** Declare the tool the loop must call to
  finish and put the contract on its arguments. A call whose arguments do not
  satisfy it comes back to the model as a tool result naming what was expected
  (`expected arguments: …`), and the loop continues with that in context — the
  schema was already in `tools[].function.parameters`, so nothing had to be said
  twice.
- **A `FinishPolicy` accepts or rejects the finish.** `react/review.Policy` is the
  worked example: when its reviewer is not satisfied it returns
  `react.FinishDecision{Continue: true, Instruction: …}`, which turns "the model
  wants to stop" into one more round carrying feedback. A contract check is the
  same shape:

```go
func (p answerContract) BeforeFinish(_ context.Context, _ react.State, resp *loom.ChatResponse) (react.FinishDecision, error) {
    if _, err := p.contract.Decode(resp.Content); err == nil {
        return react.FinishDecision{}, nil // the answer satisfies the contract
    }
    return react.FinishDecision{Continue: true, Instruction: "Answer with the required JSON object."}, nil
}
```

Both keep the feedback in the conversation, where the caller can see it, instead of
in a request the framework rewrote.

### Ending the tool phase

A tool can be marked as ending the tool phase, which is how a run reaches a round whose
content is the answer by construction rather than by inference:

```go
finalize := loom.NewArgsTool(loom.MustArgsContract("finalize_answer"),
    "End the tool-using phase, on its own, when no more tools are needed.", time.Second,
    func(context.Context, loom.Args) (string, error) { return `{"ok":true}`, nil },
    loom.WithEndsToolPhase())
```

Once that call **succeeds**, every later request carries no tools, so the answer cannot be
interleaved with a tool call; the phase is irreversible, and the Turn commits **at most one** final
answer — a stream that fails is a candidate, not a committed answer, and only the committed one
reaches the history.
A failed call comes back as a tool result and the phase stays open. The name belongs to the
caller: the framework has no phase enum, so `start_report` and `finalize_answer` are the same
mechanism with different names. A marked tool is never withheld by a tool budget, because the
phase could not end otherwise, and `Config.ToolPhaseEndedPrompt` overrides the sentence that
tells the model what changed.

A batch that contains the marked tool must contain **exactly one call**. When it is mixed,
nothing in the batch executes, every call still gets an error result naming what to do next,
and the phase stays open:

```
finalize_answer must be called on its own, and this batch also called lookup. Every call in this
batch was skipped and the tool phase is still open. Re-send the normal calls you still need first,
then call finalize_answer alone once you need no tool. Do not treat anything in this batch as done.
```

Refusing the whole batch is what makes "nothing happened" true: rejecting only the terminal call
would let a side-effecting tool in the same batch run, be read as part of a failed batch, and run
again. A tool call in the final phase is not executed either: `react.ErrToolCallInFinalPhase` comes
back and the caller decides whether to ask for the answer again.

A run whose batches keep executing nothing is stopped rather than asked forever:
`Config.MaxConsecutiveRefusals` (default 3, deliberately not switchable off) counts consecutive
batches that ran no tool — mixed-batch refusals and budget refusals alike — resets on any real
execution, and at the limit returns a `*react.RefusedBatchesError` after writing every call's error
result.

## Web tools

The `tools/web` package defines normalized `WebSearcher` and `WebReader` interfaces
plus Loom tool wrappers. Provider implementations own network access, caching,
authentication, and retries. The public tool layer does not assign citation
IDs, persist documents, or depend on a search vendor.

Serper and Unifuncs are available as optional provider implementations. Their
clients directly satisfy the provider-neutral interfaces:

```go
searchTool, err := web.NewSearchTool(
	serper.New(os.Getenv("SERPER_API_KEY")),
	web.SearchToolOptions{},
)
if err != nil {
	return err
}

readerTool, err := web.NewReaderTool(
	unifuncs.New(os.Getenv("UNIFUNCS_API_KEY")),
	web.ReaderToolOptions{},
)
if err != nil {
	return err
}
```

The Unifuncs provider includes request throttling, bounded retries for transient
failures, `Retry-After` handling, and publication-date extraction. The Serper
provider preserves vendor date and result-position fields as result metadata.

`SearchToolOptions.Timeout` and `ReaderToolOptions.Timeout` set the tools'
per-call limits. Zero uses `web.DefaultSearchTimeout` (45s: Serper makes one
attempt bounded by its 30s HTTP timeout) and `web.DefaultReaderTimeout` (6
minutes: Unifuncs at its defaults makes up to 4 attempts of 60s with at most 30s
between them, plus room for its request spacing). Set a tighter limit when the
client is configured with fewer retries.

## Built-in utility tools

`tools/calc` provides three zero-dependency tools backed by `github.com/loomagent/loom/calc`:
`calc_eval` (exact rational arithmetic), `calc_convert` (exact unit conversion),
and `calc_date` (calendar and timezone-aware date math); evaluation stops as soon
as its ctx ends. `tools/gettime` intentionally returns a fixed Asia/Shanghai local
time alongside UTC; models cannot override the timezone through tool arguments.
Both default to a 10s per-call limit (`DefaultTimeout`), overridable with
`calc.NewAll(calc.WithTimeout(d))` and `gettime.New(gettime.WithTimeout(d))`.

## Project status

Loom is under active development. Until the first stable release, APIs may
change between minor versions. Production users should pin an exact version.

## Development

```bash
gofmt -l .
go vet ./...
go test -race ./...
golangci-lint run ./...
```

CI runs all of the above. `golangci-lint` carries the lint rules the project's
testing principles call for: `depguard` (tests use `encoding/json/v2`),
`forbidigo` (tests advance time with `synctest`, never `time.Sleep`),
`usetesting`, `thelper`, `tparallel`, `modernize`, and `unused`/`unparam`/
`unconvert` so unread declarations, parameters, and conversions cannot accumulate.

### Documentation languages

The README is kept in both languages: this file is English and
[README.zh-CN.md](README.zh-CN.md) is the Chinese edition. The same applies to
the design document: [DESIGN.en.md](DESIGN.en.md) is English and
[DESIGN.md](DESIGN.md) is the Chinese original. Each file starts with a link to
its other language, and both editions are updated in the same change, so a
reader never lands on a stale translation.

The test step also writes a coverage profile that `scripts/check-coverage.sh`
checks against a floor. The floor is a ratchet against regressions, not the
branch-coverage target: `go test -cover` counts only each package's own tests, so
the total understates packages whose API other packages exercise.

### Live provider tests

`livetest/` runs Loom against real provider endpoints. Copy `live.env.example`
somewhere outside the repository, fill in an endpoint, a key, and one or more
models per provider, then point the suite at it:

```bash
LOOM_LIVE_ENV=~/live.env go test ./livetest/
```

That path is the only switch: there is no default location, so `go test ./...`
never reaches a provider, never spends a credential, and CI needs none.

A block names a provider and lists its models, so one credential covers as many
models as you want to watch:

```ini
LOOM_LIVE_PROVIDERS=deepseek,openrouter
LOOM_LIVE_DEEPSEEK_URL=https://api.deepseek.com/v1
LOOM_LIVE_DEEPSEEK_KEY=...
LOOM_LIVE_DEEPSEEK_MODELS=<model>[,<model>...]
```

Every model runs three flows: a streamed tool-calling turn whose arguments are
decoded against the tool's own contract, that assistant turn carried back into a
second request, and a structured-output call. That last one follows the capability the
block declares: `json_object` by default, where the composition above carries the shape
and the contract has to be satisfied within one retry, or `json_schema`, where the
endpoint gets the schema in `response_format` and the run asserts it accepts it — a
declared capability that the model does not have fails here rather than in production. Those are
what the suite asserts; what varies by model, such as how much reasoning came back,
whether it arrived as structured blocks, or how many attempts that structured call
needed, is logged instead. Each provider is a
subtest and each model a subtest of that, so `-run TestLiveProviders/openrouter`
selects one provider and `-run TestLiveProviders/<provider>/<model>` one model.

`livetest/env_test.go` covers the file's parsing and every error it reports. It
also fails when this README or `live.env.example` names a model: the example ships
the shape of the configuration and leaves the choice to the operator, because
which models a credential may call is theirs.

In this repository the keys live in Actions secrets and the endpoints and model
lists in Actions variables, and `.github/workflows/live.yml` runs the suite on
demand: never on a push or a pull request, because a manual or scheduled run uses
the default branch's copy of the workflow, so a branch cannot run modified
workflow code with the repository's credentials.

`internal/toolcontract` validates its subset against the official
[JSON Schema Test Suite](https://github.com/json-schema-org/JSON-Schema-Test-Suite):
the draft2020-12 files for the supported keywords are vendored under
`internal/toolcontract/testdata/jsonschema`, and cases whose schema does not
decode into Loom's model are skipped. `TestJSONSchemaSuiteSubset` fails when a
documented deviation is fixed without updating the table, so that table stays
current. To refresh the fixtures, take the files from the upstream commit
recorded in the directory's README.

## Zhipu AI (domestic pay-as-you-go API)

Use `modelfactory.ProviderZhipuAI` (`zhipuai`) or `providers/zhipuai.New`.
The default endpoint is `https://open.bigmodel.cn/api/paas/v4`; this integration
covers the domestic Chat Completions API, not Z.AI or Coding Plan.

```go
model, err := modelfactory.Build(modelfactory.Config{
    Provider: modelfactory.ProviderZhipuAI,
    APIKey: os.Getenv("ZHIPU_API_KEY"),
    Model: "glm-5.3",
    Capabilities: &loom.ModelCapabilities{
        Reasoning: loom.ReasoningSupportAlwaysOn,
        ReasoningEfforts: []loom.ReasoningEffort{
            loom.ReasoningEffortLow, loom.ReasoningEffortHigh, loom.ReasoningEffortMax,
        },
        StructuredOutput: loom.StructuredOutputJSONObject,
    },
})
if err != nil {
    return err
}
response, err := model.Chat(ctx, loom.ChatRequest{
    Messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("Explain your answer briefly.")}}},
    Reasoning: loom.Reasoning{Mode: loom.ReasoningModeEnabled, Effort: loom.ReasoningEffortLow},
})
// Handle err and consume response.
```

Capabilities in this example are caller supplied; a nil declaration forwards explicit
controls for probing instead of hardcoding behavior based on a model name.
The adapter transports JSON Object and complete JSON Schema requests in both
Chat and Stream, including schema name, description, constraints, and `strict:true`.
Explicit business capability declarations still gate requests; probes bypass
those gates to observe the endpoint's current behavior. Schema requests are never
downgraded or replaced with prompt instructions. Forced tool selection returns
`loom.ErrUnsupportedCapability`.
It preserves `reasoning_content` across tool calls and enables `tool_stream`
for streaming tool requests. Missing reasoning-token telemetry is not evidence
that thinking is disabled (`Usage.ReasoningTokensKnown` distinguishes missing
telemetry from an explicit zero).

SDK retries are disabled so Loom owns retry budgets. `zhipuai.APIError` retains
HTTP status and business code; balance errors such as 1113 fail immediately,
1302 uses bounded rate-limit backoff, and 1305 uses finite transient retries.
See [Zhipu API documentation](https://docs.bigmodel.cn/cn/api/introduction) and
[GLM-5.3](https://docs.bigmodel.cn/cn/guide/models/text/glm-5.3).

Reasoning capabilities use three states: `none`, `always_on`, and `toggleable`.
Legacy `toggleable_default_on/off` values remain accepted and normalize through
`ReasoningSupport.Canonical()`. Application requests explicitly select reasoning;
when declared effort levels exist, enabling reasoning also requires an explicit
supported effort. Probe reports retain the server-default observation separately.

## License

MIT — see [LICENSE](LICENSE). Copyright (c) 2026 The Loom Authors.

Two directories hold files written elsewhere, both under the MIT license of the
[JSON Schema Test Suite](https://github.com/json-schema-org/JSON-Schema-Test-Suite), with their
source commit recorded in the README beside them: `internal/toolcontract/testdata/jsonschema` and
`testdata/format`. Everything else in this repository is original; the failover configuration
follows the shape Eino uses for the same problem, with no code taken from it.

### Host-owned contracts and policy failures

`ExternalSchema(rawJSON)` preserves a host-validated JSON Schema for provider
transport, including keywords outside Loom's declared-argument subset. It does
not validate model inputs or outputs: the host must do that. `ValidateSchema`
rejects external schemas rather than silently ignoring their constraints.

`WithCallModelRequestForModel` rebuilds each request for the selected model,
including failover, when the host owns response-format policy.
`TurnWriter.Fail(ctx, text, code)` commits a visible failure reply while keeping
the turn failed; a custom failure code and its database mapping belong to the host.
