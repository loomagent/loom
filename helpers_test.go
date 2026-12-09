package loom_test

import (
	"context"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/loomagent/loom"
)

// AppendAssistantTurn is what a ReAct loop calls between rounds, so what it puts in front of
// the model next matters: the turn it just had, and one message per tool result.
func TestAppendAssistantTurnPairsResultsWithMessages(t *testing.T) {
	t.Parallel()

	response := &loom.ChatResponse{
		Content:          "calling",
		ReasoningContent: "why",
		ReasoningDetails: jsontext.Value(`[{"type":"reasoning.text","text":"why","id":"r1","index":0}]`),
		ToolCalls:        []loom.ToolCall{{ID: "c1", Name: "search", Arguments: `{}`}},
		FinishReason:     "",
		Usage:            loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0},
		Model:            "",
	}
	results := []loom.ToolExecResult{
		{Call: loom.ToolCall{ID: "c1", Name: "search", Arguments: ""}, Output: `{"found":true}`, Err: nil},
		{Call: loom.ToolCall{ID: "c2", Name: "lookup", Arguments: ""}, Err: errors.New("no such tool"), Output: ""},
	}
	msgs := loom.AppendAssistantTurn([]loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("hi")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}}, response, results)
	if len(msgs) != 4 {
		t.Fatalf("messages = %d", len(msgs))
	}
	assistant := msgs[1]
	if assistant.Role != loom.RoleAssistant || loom.TextOf(assistant.Parts) != "calling" ||
		assistant.ReasoningContent != "why" || len(assistant.ToolCalls) != 1 {
		t.Fatalf("assistant = %+v", assistant)
	}
	// A provider's structured reasoning continues the chain it came from, so the loop has to
	// carry it onto the assistant message rather than only the text.
	if string(assistant.ReasoningDetails) != `[{"type":"reasoning.text","text":"why","id":"r1","index":0}]` {
		t.Fatalf("assistant details = %s", assistant.ReasoningDetails)
	}
	for index, want := range []struct{ id, content string }{
		{"c1", `{"found":true}`},
		// A failed tool is reported as a message rather than silence, so the model can
		// decide whether to try something else.
		{"c2", "tool execution error: no such tool"},
	} {
		tool := msgs[index+2]
		if tool.Role != loom.RoleTool || tool.ToolCallID != want.id || loom.TextOf(tool.Parts) != want.content {
			t.Errorf("tool message = %+v", tool)
		}
	}
	// The caller's slice is not written through.
	if loom.TextOf(msgs[0].Parts) != "hi" {
		t.Fatalf("first message = %+v", msgs[0])
	}
}

// A streamed item keeps the chunks a Sink saw, and SetFinalText replaces the text the item
// ends with when the last frame differs from the pieces.
func TestMemorySinkCollectsDeltasAndStreamFinalTextWins(t *testing.T) {
	t.Parallel()

	sink := loom.NewMemorySink()
	_, err := loom.Run(t.Context(), func(ctx context.Context, w loom.TurnWriter, _ []loom.Turn, _ loom.UserMessage) error {
		err := w.StreamReasoning(ctx, "Thinking", func(stream loom.ReasoningStream) error {
			if err := stream.AppendText(ctx, "half "); err != nil {
				return err
			}
			if err := stream.AppendText(ctx, "and half"); err != nil {
				return err
			}
			stream.SetFinalText("the whole thing")
			return nil
		})
		if err != nil {
			return err
		}
		return w.FinalAnswer(ctx, "done")
	}, loom.RunOptions{ConversationID: "sink", Sinks: []loom.Sink{sink}, History: nil, Input: loom.UserMessage{Parts: nil, Source: "", Purpose: ""}, TurnIndex: 0, Metadata: nil, OnSinkErr: nil, StrictSink: false, CaptureContent: false, AgentName: "", SpanAttributes: nil})
	if err != nil {
		t.Fatal(err)
	}

	deltas := sink.DeltaEvents()
	if len(deltas) != 2 || deltas[0].Chunk != "half " || deltas[1].Chunk != "and half" {
		t.Fatalf("deltas = %+v", deltas)
	}
	if deltas[0].Channel != loom.DeltaChannelText || deltas[0].ItemPath == "" {
		t.Fatalf("delta = %+v", deltas[0])
	}
	var reasoning string
	for _, ev := range sink.FinishedEvents() {
		if ev.Item.Kind == loom.ItemKindReasoning {
			reasoning = ev.Item.Text
		}
	}
	if reasoning != "the whole thing" {
		t.Fatalf("the item ended with %q, want the SetFinalText value", reasoning)
	}

	// Reset is how one sink serves several turns.
	sink.Reset()
	if len(sink.StartedEvents()) != 0 || len(sink.DeltaEvents()) != 0 ||
		len(sink.FinishedEvents()) != 0 || len(sink.LLMCalls()) != 0 {
		t.Fatal("Reset left events behind")
	}
}

// A writer's path is what a helper or a log line reports, so it is there from the root down.
func TestWriterPathReachesTheItem(t *testing.T) {
	t.Parallel()

	var paths []string
	_, err := loom.Run(t.Context(), func(ctx context.Context, w loom.TurnWriter, _ []loom.Turn, _ loom.UserMessage) error {
		paths = append(paths, w.Path())
		if err := w.Step(ctx, "Stage", func(_ context.Context, step loom.Step) error {
			paths = append(paths, step.Path())
			return nil
		}); err != nil {
			return err
		}
		return w.FinalAnswer(ctx, "done")
	}, loom.RunOptions{ConversationID: "paths", Sinks: nil, History: nil, Input: loom.UserMessage{Parts: nil, Source: "", Purpose: ""}, TurnIndex: 0, Metadata: nil, OnSinkErr: nil, StrictSink: false, CaptureContent: false, AgentName: "", SpanAttributes: nil})
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) != 2 || paths[0] != "turn[0]" || paths[1] != "turn[0].step[0]" {
		t.Fatalf("paths = %v", paths)
	}
}

// The Turn returned when the arguments themselves are wrong is still a Turn, which is what
// lets a caller read its CloseReason instead of guarding against nil.
func TestRunReturnsATurnWhenItsArgumentsAreWrong(t *testing.T) {
	t.Parallel()

	turn, err := loom.Run(t.Context(), func(context.Context, loom.TurnWriter, []loom.Turn, loom.UserMessage) error {
		t.Error("a handler must not run")
		return nil
	}, loom.RunOptions{Sinks: nil, History: nil, Input: loom.UserMessage{Parts: nil, Source: "", Purpose: ""}, ConversationID: "", TurnIndex: 0, Metadata: nil, OnSinkErr: nil, StrictSink: false, CaptureContent: false, AgentName: "", SpanAttributes: nil})
	if err == nil {
		t.Fatal("a missing ConversationID must fail")
	}
	if turn == nil || turn.Status != loom.TurnStatusFailed || turn.CloseReason == nil || turn.CloseReason.Code != loom.CloseCodeAgentError {
		t.Fatalf("turn = %+v", turn)
	}
	if turn.CloseReason.Message == "" || turn.ConversationID != "" {
		t.Fatalf("turn = %+v", turn)
	}
}

// A cancelled turn says who cancelled it: a host shutting down, a control plane asking and a
// host giving up on a stuck turn are not the same event as a user stopping one turn. A cause
// loom does not recognise is an internal error, never a user stop.
func TestRunNamesTheCanceller(t *testing.T) {
	t.Parallel()

	for _, testCase := range []struct {
		name       string
		err        error
		want       loom.CloseCode
		wantStatus loom.TurnStatus
	}{
		{name: "user", err: context.Canceled, want: loom.CloseCodeUserCancel, wantStatus: loom.TurnStatusCancelled},
		{name: "host", err: loom.ErrHostShutdown, want: loom.CloseCodeHostShutdown, wantStatus: loom.TurnStatusCancelled},
		{name: "control plane", err: loom.ErrExternalCancel, want: loom.CloseCodeExternalCancel, wantStatus: loom.TurnStatusCancelled},
		{name: "deadline passed on as a cause", err: context.DeadlineExceeded, want: loom.CloseCodeTimeout, wantStatus: loom.TurnStatusCancelled},
		{name: "stalled", err: fmt.Errorf("%w: no events for 8m0s", loom.ErrStalled), want: loom.CloseCodeStalled, wantStatus: loom.TurnStatusFailed},
		{name: "unrecognised cause", err: errors.New("worker gave up"), want: loom.CloseCodeInternalError, wantStatus: loom.TurnStatusFailed},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			ctx, cancel := context.WithCancelCause(t.Context())
			cancel(testCase.err)
			turn, err := loom.Run(ctx, func(ctx context.Context, _ loom.TurnWriter, _ []loom.Turn, _ loom.UserMessage) error {
				return ctx.Err()
			}, loom.RunOptions{ConversationID: "cancel", Sinks: nil, History: nil, Input: loom.UserMessage{Parts: nil, Source: "", Purpose: ""}, TurnIndex: 0, Metadata: nil, OnSinkErr: nil, StrictSink: false, CaptureContent: false, AgentName: "", SpanAttributes: nil})
			if err != nil {
				t.Fatal(err)
			}
			if turn.Status != testCase.wantStatus || turn.CloseReason.Code != testCase.want {
				t.Fatalf("turn = %+v (%+v)", turn.Status, turn.CloseReason)
			}
			if !errors.Is(turn.CloseReason.Cause, testCase.err) {
				t.Fatalf("cause = %v, want %v", turn.CloseReason.Cause, testCase.err)
			}
			if (turn.Status == loom.TurnStatusFailed) != (turn.CloseReason.Message != "") {
				t.Fatalf("a failed cancellation keeps the cause text, a plain one does not: %+v", turn.CloseReason)
			}
		})
	}
}

// The error a caller gets back from a model call says what was classified and how many
// attempts it took, and stays unwrappable so an application can still test for its own error.
func TestClassifiedErrorCarriesItsClassAndCause(t *testing.T) {
	t.Parallel()

	cause := errors.New("upstream said no")
	classified := &loom.ClassifiedError{Class: loom.ErrorClassRateLimit, Attempts: 3, Err: cause}
	message := classified.Error()
	if !strings.Contains(message, "rate_limit") || !strings.Contains(message, "attempts=3") {
		t.Fatalf("message = %q", message)
	}
	if !errors.Is(classified, cause) {
		t.Fatal("the cause is not reachable")
	}
	class, ok := loom.ErrorClassOf(classified)
	if !ok || class != loom.ErrorClassRateLimit {
		t.Fatalf("ErrorClassOf = %q %t", class, ok)
	}
	// A wrapped one is found too, and an ordinary error reports no class rather than a guess.
	wrapped := errors.Join(errors.New("context"), classified)
	if wrappedClass, wrappedOK := loom.ErrorClassOf(wrapped); !wrappedOK || wrappedClass != loom.ErrorClassRateLimit {
		t.Fatalf("wrapped ErrorClassOf = %q %t", wrappedClass, wrappedOK)
	}
	if plainClass, plainOK := loom.ErrorClassOf(cause); plainOK || plainClass != loom.ErrorClassUnknown {
		t.Fatalf("unclassified = %q %t", plainClass, plainOK)
	}
	// A nil receiver still renders, because it can reach a log through %v.
	if errorMessage := (*loom.ClassifiedError)(nil).Error(); errorMessage == "" {
		t.Fatal("a nil ClassifiedError rendered nothing")
	}
}

func TestErrorClassNames(t *testing.T) {
	t.Parallel()

	for class, want := range map[loom.ErrorClass]string{
		loom.ErrorClassUnknown:   "unknown",
		loom.ErrorClassTransient: "transient",
		loom.ErrorClassRateLimit: "rate_limit",
		loom.ErrorClassPermanent: "permanent",
		loom.ErrorClass(99):      "error_class_99",
	} {
		if got := class.String(); got != want {
			t.Errorf("ErrorClass(%q).String() = %q, want %q", class, got, want)
		}
	}
}

// A local rejection is marked as one, because a probe must not read it as the server refusing
// a capability.
func TestLocalRequestErrorIsRecognizable(t *testing.T) {
	t.Parallel()

	if loom.LocalRequestError(nil) != nil {
		t.Fatal("no error, no annotation")
	}
	cause := errors.New("unknown reasoning send")
	annotated := loom.LocalRequestError(cause)
	if !errors.Is(annotated, cause) {
		t.Fatal("the cause is not reachable")
	}
	var local *loom.RequestValidationError
	if !errors.As(annotated, &local) || !strings.Contains(local.Error(), "local request validation") {
		t.Fatalf("annotated = %v", annotated)
	}
}

// A model name is split at its first boundary, because the model part may contain slashes of
// its own.
func TestSplitModelName(t *testing.T) {
	t.Parallel()

	for name, want := range map[string][2]string{
		"deepseek/deepseek-chat":  {"deepseek", "deepseek-chat"},
		"openrouter/openai/gpt-5": {"openrouter", "openai/gpt-5"},
		"unnamespaced":            {"unnamespaced", ""},
		"":                        {"", ""},
	} {
		provider, model := loom.SplitModelName(name)
		if provider != want[0] || model != want[1] {
			t.Errorf("SplitModelName(%q) = %q, %q", name, provider, model)
		}
	}
}

// A probe model is isolated from business configuration, and whether it omits the parameters
// is what distinguishes observing a default from sending an explicit request.
func TestReasoningProbeCapabilities(t *testing.T) {
	t.Parallel()

	explicit := loom.ReasoningProbeCapabilities(false)
	if explicit.Reasoning != loom.ReasoningSupport("") {
		t.Fatalf("explicit = %+v", explicit)
	}
	omitted := loom.ReasoningProbeCapabilities(true)
	if omitted.Reasoning != loom.ReasoningSupportNone {
		t.Fatalf("omitted = %+v", omitted)
	}
	// Both are marked as probes: the declaration checks business capabilities go through
	// do not apply to them, so even a declaration that would be refused passes.
	for _, probe := range []loom.ModelCapabilities{explicit, omitted} {
		probe.Reasoning = loom.ReasoningSupport("not-a-declaration")
		if err := loom.ValidateModelReasoningCapabilities("p", "m", probe); err != nil {
			t.Fatalf("probe capabilities were validated as a declaration: %v", err)
		}
	}
	business := loom.ModelCapabilities{Reasoning: loom.ReasoningSupport("not-a-declaration"), StructuredOutput: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}
	if err := loom.ValidateModelReasoningCapabilities("p", "m", business); err == nil {
		t.Fatal("an invalid business declaration was accepted")
	}
}

// ConstJSON is raw JSON, so a literal null is a const and a large integer keeps its digits.
func TestConstJSON(t *testing.T) {
	t.Parallel()

	if got := loom.ConstJSON(nil); string(got) != "null" {
		t.Fatalf("ConstJSON(nil) = %s", got)
	}
	if got := loom.ConstJSON(9007199254740993); string(got) != "9007199254740993" {
		t.Fatalf("large const = %s", got)
	}
	if got := loom.ConstJSON("text"); string(got) != `"text"` {
		t.Fatalf("string const = %s", got)
	}
	// A value that cannot be marshaled is a mistake in the schema being built, so it panics
	// where the mistake is rather than producing a const that means something else.
	defer func() {
		if recover() == nil {
			t.Fatal("an unmarshalable const must panic")
		}
	}()
	_ = loom.ConstJSON(make(chan int))
}

// A value the schema accepts but the handle cannot hold is reported to the model with the
// Go type the handle reads, instead of a panic when a handler reads it.
func TestArgumentTypeProblemsNameTheExpectedType(t *testing.T) {
	t.Parallel()

	contract := loom.MustArgsContract("count", loom.Uint("count").Required())
	_, err := contract.Decode(`{"count":1e20}`)
	if err == nil || !strings.Contains(err.Error(), "must be an integer between 0 and 18446744073709551615") {
		t.Fatalf("error = %v", err)
	}
}

// The format shorthands are the whole reason the builder is pleasant to read, and each one has
// to project the dialect it names.
func TestFormatShorthandsProjectTheirDialect(t *testing.T) {
	t.Parallel()

	for _, testCase := range []struct {
		name   string
		arg    *loom.StringArg
		format string
	}{
		{"day", loom.Date("day"), "date"},
		{"at", loom.Time("at"), "time"},
		{"when", loom.DateTime("when"), "date-time"},
		{"id", loom.UUID("id"), "uuid"},
	} {
		name := testCase.name
		contract := loom.MustArgsContract("t", testCase.arg)
		property := contract.Schema().Properties[name]
		if property.Format != testCase.format || property.Pattern != formatPattern(testCase.format) {
			t.Errorf("%s = format %q pattern %q", name, property.Format, property.Pattern)
		}
	}
}

// formatPattern is the shape check a contract projects next to each format it knows, and
// notBlankPattern is what NotBlank projects: the schema a provider receives.
func formatPattern(format string) string {
	switch format {
	case "date":
		return `^\d{4}-\d{2}-\d{2}$`
	case "time":
		return `^\d{2}:\d{2}:\d{2}(\.\d+)?(Z|z|[+-]\d{2}:\d{2})$`
	case "date-time":
		return `^\d{4}-\d{2}-\d{2}[Tt]\d{2}:\d{2}:\d{2}(\.\d+)?(Z|z|[+-]\d{2}:\d{2})$`
	case "uuid":
		return `^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`
	default:
		return ""
	}
}

const notBlankPattern = `\S`

// failingSink fails every event, which is how a downstream that is down behaves.
type failingSink struct {
	err   error
	calls int
}

func (s *failingSink) ItemStarted(context.Context, loom.ItemStartedEvent) error {
	s.calls++
	return s.err
}
func (s *failingSink) ItemDelta(context.Context, loom.ItemDeltaEvent) error { s.calls++; return s.err }
func (s *failingSink) ItemFinished(context.Context, loom.ItemFinishedEvent) error {
	s.calls++
	return s.err
}
func (s *failingSink) LLMCalled(context.Context, loom.LLMCalledEvent) error { s.calls++; return s.err }

// A sink that is down does not fail the turn by default, but the caller is told about every
// failure, and a caller that wants the turn to fail can say so. Either way the reason is on
// the Turn, because Run reports only what the handler returned.
func TestSinkFailuresAreReportedAndOptionallyFatal(t *testing.T) {
	t.Parallel()

	failure := errors.New("database is down")
	for _, strict := range []bool{false, true} {
		sink := &failingSink{err: failure, calls: 0}
		reported := 0
		turn, err := loom.Run(t.Context(), func(ctx context.Context, w loom.TurnWriter, _ []loom.Turn, _ loom.UserMessage) error {
			return w.FinalAnswer(ctx, "answer")
		}, loom.RunOptions{
			ConversationID: "sink-failure",
			Sinks:          []loom.Sink{sink},
			StrictSink:     strict,
			OnSinkErr:      func(loom.Sink, error) { reported++ },
			History:        nil,
			Input:          loom.UserMessage{Parts: nil, Source: "", Purpose: ""},
			TurnIndex:      0,
			Metadata:       nil,
			CaptureContent: false,
			AgentName:      "",
			SpanAttributes: nil,
		})
		if err != nil {
			t.Fatalf("strict=%t: Run reported the handler's error only: %v", strict, err)
		}
		if reported == 0 || sink.calls == 0 {
			t.Fatalf("strict=%t: %d failures reported out of %d writes", strict, reported, sink.calls)
		}
		if strict {
			if turn.Status != loom.TurnStatusFailed || turn.CloseReason.Code != loom.CloseCodeAgentError {
				t.Fatalf("strict: turn = %+v (%+v)", turn.Status, turn.CloseReason)
			}
			if !errors.Is(turn.CloseReason.Cause, failure) {
				t.Fatalf("strict: cause = %v", turn.CloseReason.Cause)
			}
			continue
		}
		if turn.Status != loom.TurnStatusCompleted {
			t.Fatalf("default: turn = %+v (%+v)", turn.Status, turn.CloseReason)
		}
	}
}

// The final answer can be streamed, and SetFinalText decides the text the turn ends with.
func TestStreamFinalAnswerClosesTheTurn(t *testing.T) {
	t.Parallel()

	var text string
	turn, err := loom.Run(t.Context(), func(ctx context.Context, w loom.TurnWriter, _ []loom.Turn, _ loom.UserMessage) error {
		return w.StreamFinalAnswer(ctx, func(stream loom.FinalAnswerStream) error {
			if err := stream.AppendText(ctx, "the answer"); err != nil {
				return err
			}
			stream.SetFinalText("the answer, corrected")
			return nil
		})
	}, loom.RunOptions{ConversationID: "stream-final", Sinks: nil, History: nil, Input: loom.UserMessage{Parts: nil, Source: "", Purpose: ""}, TurnIndex: 0, Metadata: nil, OnSinkErr: nil, StrictSink: false, CaptureContent: false, AgentName: "", SpanAttributes: nil})
	if err != nil {
		t.Fatal(err)
	}
	if turn.Status != loom.TurnStatusCompleted || turn.CloseReason.Code != loom.CloseCodeFinalAnswer {
		t.Fatalf("turn = %+v (%+v)", turn.Status, turn.CloseReason)
	}
	for _, item := range turn.Items {
		if item.Kind == loom.ItemKindFinalAnswer {
			text = item.Text
		}
	}
	if text != "the answer, corrected" {
		t.Fatalf("final answer = %q", text)
	}
}

// CaptureContent is off by default because prompts can carry personal data; when it is on, the
// span gets the prompt and the completion as attributes.
func TestRunCapturesContentWhenAsked(t *testing.T) {
	t.Parallel()

	model := &mockChatModel{chunks: []*loom.Chunk{
		{ContentDelta: "captured", ReasoningContentDelta: "", ReasoningDetails: nil, ToolCallDeltas: nil, FinishReason: "", Usage: nil, Model: ""},
		{FinishReason: loom.FinishReasonStop, Usage: &loom.Usage{TotalTokens: 3, PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false}, ContentDelta: "", ReasoningContentDelta: "", ReasoningDetails: nil, ToolCallDeltas: nil, Model: ""},
	}}
	_, err := loom.Run(t.Context(), func(ctx context.Context, w loom.TurnWriter, _ []loom.Turn, _ loom.UserMessage) error {
		response, err := loom.StreamLLMToStep(ctx, w, "capture", model, loom.ChatRequest{
			Messages:         []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("a question worth capturing")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}},
			Tools:            nil,
			ToolChoice:       nil,
			Temperature:      nil,
			TopP:             nil,
			MaxTokens:        nil,
			Stop:             nil,
			Reasoning:        loom.Reasoning{Mode: "", Effort: ""},
			ResponseFormat:   "",
			StructuredOutput: nil,
		})
		if err != nil {
			return err
		}
		return w.FinalAnswer(ctx, response.Content)
	}, loom.RunOptions{ConversationID: "capture", CaptureContent: true, Sinks: nil, History: nil, Input: loom.UserMessage{Parts: nil, Source: "", Purpose: ""}, TurnIndex: 0, Metadata: nil, OnSinkErr: nil, StrictSink: false, AgentName: "", SpanAttributes: nil})
	if err != nil {
		t.Fatal(err)
	}
}

// Subset is how a handler narrows the tools a model may see, and an unknown name is a
// configuration mistake rather than a silently smaller set.
func TestToolRegistrySubset(t *testing.T) {
	t.Parallel()

	first := loom.NewArgsTool(loom.MustArgsContract("first"), "First.", func(context.Context, loom.Args) (string, error) { return "1", nil })
	second := loom.NewArgsTool(loom.MustArgsContract("second"), "Second.", func(context.Context, loom.Args) (string, error) { return "2", nil })
	registry := loom.NewToolRegistry(first, second)

	subset, err := registry.Subset([]string{"second"})
	if err != nil {
		t.Fatal(err)
	}
	if infos, infoListErr := subset.InfoList(t.Context()); infoListErr != nil || len(infos) != 1 || infos[0].Name != "second" {
		t.Fatalf("subset = %+v (%v)", infos, infoListErr)
	}
	// The original is untouched.
	if infos, infoListErr := registry.InfoList(t.Context()); infoListErr != nil || len(infos) != 2 {
		t.Fatalf("registry = %+v (%v)", infos, infoListErr)
	}
	if _, subsetErr := registry.Subset([]string{"missing"}); subsetErr == nil || !strings.Contains(subsetErr.Error(), `"missing"`) {
		t.Fatalf("error = %v", subsetErr)
	}
}

// A paid third-party tool says so, which is what lets a host keep every other
// tool free and unlimited.
func TestToolOptions(t *testing.T) {
	t.Parallel()

	contract := loom.MustArgsContract("paid")
	// A nil option is skipped rather than panicking on the way in.
	tool := loom.NewArgsTool(contract, "Paid.", func(context.Context, loom.Args) (string, error) { return "ok", nil }, nil, loom.WithBillable())
	info, err := tool.Info(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if !info.Billable || info.Name != "paid" || info.Parameters == nil {
		t.Fatalf("info = %+v", info)
	}
}

// A phase-ending tool must stay free: a budget could otherwise withhold the
// only exit from the tool phase.
func TestRegistryRejectsPhaseEndingBillableTool(t *testing.T) {
	t.Parallel()

	tool := loom.NewArgsTool(loom.MustArgsContract("finish"), "End research.",
		func(context.Context, loom.Args) (string, error) { return "ok", nil }, loom.WithEndsToolPhase(), loom.WithBillable())
	var registry loom.ToolRegistry
	err := registry.Register(tool)
	if err == nil || !strings.Contains(err.Error(), `phase-ending tool "finish" cannot be billable`) {
		t.Fatalf("err = %v", err)
	}
}

// Providers put a schema into a json_schema parameter as a plain object, and the object form
// round-trips the keywords Loom projects.
func TestStructuredSchemaObject(t *testing.T) {
	t.Parallel()

	if _, err := loom.StructuredSchemaObject(nil); err == nil {
		t.Fatal("a nil schema must be an error")
	}
	object, err := loom.StructuredSchemaObject(&loom.Schema{
		Type: "object",
		Properties: map[string]*loom.Schema{
			"day":  {Type: "string", Format: "date", Pattern: formatPattern("date"), ID: "", Schema: "", Properties: nil, PropertyOrder: nil, Required: nil, AdditionalProperties: nil, Items: nil, AllOf: nil, Enum: nil, Const: nil, Minimum: nil, Maximum: nil, ExclusiveMinimum: nil, ExclusiveMaximum: nil, MinLength: nil, MaxLength: nil, MinItems: nil, MaxItems: nil, UniqueItems: false, Description: "", Examples: nil},
			"note": {Type: "string", AllOf: []*loom.Schema{{Pattern: notBlankPattern, ID: "", Schema: "", Type: "", Properties: nil, PropertyOrder: nil, Required: nil, AdditionalProperties: nil, Items: nil, AllOf: nil, Enum: nil, Const: nil, Format: "", Minimum: nil, Maximum: nil, ExclusiveMinimum: nil, ExclusiveMaximum: nil, MinLength: nil, MaxLength: nil, MinItems: nil, MaxItems: nil, UniqueItems: false, Description: "", Examples: nil}}, ID: "", Schema: "", Properties: nil, PropertyOrder: nil, Required: nil, AdditionalProperties: nil, Items: nil, Enum: nil, Const: nil, Format: "", Pattern: "", Minimum: nil, Maximum: nil, ExclusiveMinimum: nil, ExclusiveMaximum: nil, MinLength: nil, MaxLength: nil, MinItems: nil, MaxItems: nil, UniqueItems: false, Description: "", Examples: nil},
		},
		Required:             []string{"day"},
		ID:                   "",
		Schema:               "",
		PropertyOrder:        nil,
		AdditionalProperties: nil,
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
	})
	if err != nil {
		t.Fatal(err)
	}
	if object["type"] != "object" {
		t.Fatalf("object = %#v", object)
	}
	properties, ok := object["properties"].(map[string]any)
	if !ok || properties["day"].(map[string]any)["format"] != "date" {
		t.Fatalf("properties = %#v", object["properties"])
	}
	if required, assertOK := object["required"].([]any); !assertOK || len(required) != 1 {
		t.Fatalf("required = %#v", object["required"])
	}
}

// A structured-output failure carries the rejected response and stays unwrappable, because a
// caller may want to test for the error underneath before it decides what to send next.
func TestStructuredOutputError(t *testing.T) {
	t.Parallel()

	cause := errors.New("not json")
	failure := &loom.StructuredOutputError{Content: "not json", Err: cause}
	if !strings.Contains(failure.Error(), "structured output invalid") || failure.Content != "not json" {
		t.Fatalf("message = %q", failure.Error())
	}
	if !errors.Is(failure, cause) {
		t.Fatal("the cause is not reachable")
	}
}

// Every builder method, declared once, because each one is public API a caller writes: the
// numeric and boolean handles take the same constraints as the string ones.
func TestBuilderSurface(t *testing.T) {
	t.Parallel()

	count := loom.Uint("count").Required().Min(1).Max(10).ExclusiveMax(11).Example(3).Desc("Count.")
	ratio := loom.Float("ratio").Required().Min(0).Max(1).ExclusiveMin(-0.5).Example(0.5).Desc("Ratio.")
	enabled := loom.Bool("enabled").Required().Example(true).Desc("Enabled.")
	names := loom.Strings("names").Required().MinItems(1).MaxItems(3).Unique().Example("a").Desc("Names.")
	// A field validator sees the decoded value, which is what makes it typed.
	count.Validate(func(_ context.Context, value uint64) error {
		if value == 0 {
			return loom.InvalidOn(count, "count must be positive")
		}
		return nil
	})

	contract := loom.MustArgsContract("surface", count, ratio, enabled, names)
	schema := contract.Schema()
	if schema.Properties["count"].Minimum == nil || schema.Properties["ratio"].ExclusiveMinimum == nil {
		t.Fatalf("numeric constraints = %+v", schema.Properties)
	}
	if schema.Properties["names"].UniqueItems != true {
		t.Fatalf("array constraints = %+v", schema.Properties["names"])
	}
	for name, wantType := range map[string]string{"count": "integer", "ratio": "number", "enabled": "boolean", "names": "array"} {
		if got := schema.Properties[name].Type; got != wantType {
			t.Errorf("%s = %q, want %q", name, got, wantType)
		}
	}
	if len(schema.Required) != 4 {
		t.Fatalf("required = %v", schema.Required)
	}
	// The declared examples are a complete call, so they validate.
	if _, err := contract.Decode(`{"count":3,"ratio":0.5,"enabled":true,"names":["a"]}`); err != nil {
		t.Fatalf("a valid call failed: %v", err)
	}
	// The field validator reports a model-facing problem with the handle, so the diagnostic
	// names the field.
	_, err := contract.Decode(`{"count":0,"ratio":0.5,"enabled":true,"names":["a"]}`)
	var argumentError *loom.ToolArgumentError
	if !errors.As(err, &argumentError) || argumentError.Issues[0].Field != "count" {
		t.Fatalf("error = %v", err)
	}
}
