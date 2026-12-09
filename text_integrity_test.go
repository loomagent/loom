package loom_test

import (
	"context"
	json "encoding/json/v2"
	"errors"
	"io"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"unicode/utf8"

	"github.com/loomagent/loom"
)

type integrityLog struct {
	mu     sync.Mutex
	events []loom.TextIntegrityObservation
}

func (l *integrityLog) observe(_ context.Context, event loom.TextIntegrityObservation) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.events = append(l.events, event)
}
func (l *integrityLog) snapshot() []loom.TextIntegrityObservation {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]loom.TextIntegrityObservation(nil), l.events...)
}

type integrityFixtureStream struct {
	chunks           []*loom.Chunk
	index            int
	endErr, closeErr error
	closes           int
}

func (s *integrityFixtureStream) Recv() (*loom.Chunk, error) {
	if s.index < len(s.chunks) {
		v := s.chunks[s.index]
		s.index++
		return v, nil
	}
	if s.endErr != nil {
		return nil, s.endErr
	}
	return nil, io.EOF
}
func (s *integrityFixtureStream) Close() error { s.closes++; return s.closeErr }

func TestTextIntegrityAllModelFieldsAreReadOnly(t *testing.T) {
	t.Parallel()
	log := &integrityLog{mu: sync.Mutex{}, events: nil}
	ctx := loom.WithTextIntegrityObserver(t.Context(), log.observe)
	response := &loom.ChatResponse{Content: `{"answer":"\ufffd"}`, ReasoningContent: "思考出现�", ReasoningDetails: []byte(`{"text":"损坏�"}`), ToolCalls: []loom.ToolCall{{ID: "call�", Name: "lookup�", Arguments: `{"city":"\ufffd"}`}}, Model: "reported-model", Usage: loom.Usage{TotalTokens: 9, PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false}, FinishReason: ""}
	before, err := json.Marshal(response)
	if err != nil {
		t.Fatal(err)
	}
	info := loom.ModelInfo{Provider: "test", RequestModel: "requested-model", Ref: loom.ModelRef{InstanceID: "db-model", SnapshotID: ""}}
	got, err := loom.ObserveChat(ctx, info, func(context.Context) (*loom.ChatResponse, error) { return response, nil })
	after, marshalErr := json.Marshal(response)
	if err != nil || marshalErr != nil || got != response || string(before) != string(after) {
		t.Fatalf("observer changed response: %v %v", err, marshalErr)
	}
	events := log.snapshot()
	if len(events) != 6 {
		t.Fatalf("want all six fields, got %+v", events)
	}
	fields := map[string]bool{}
	for _, event := range events {
		fields[event.Field] = true
		if event.Invocation.ModelInfo != info || event.Invocation.CallID == "" || event.ReportedModel != "reported-model" || event.Partial || event.Source != "model" {
			t.Fatalf("lost identity: %+v", event)
		}
	}
	for _, field := range []string{"content.answer", "reasoning_content", "reasoning_details.text", "tool_calls[0].id", "tool_calls[0].name", "tool_calls[0].arguments.city"} {
		if !fields[field] {
			t.Errorf("missing %s", field)
		}
	}
}

// observeContent hands text to the observer as a model's content and returns what it
// found: as a complete response, or as a stream cut off by an error when partial.
func observeContent(t *testing.T, text string, partial bool) []loom.TextIntegrityObservation {
	t.Helper()
	log := &integrityLog{mu: sync.Mutex{}, events: nil}
	ctx := loom.WithTextIntegrityObserver(t.Context(), log.observe)
	if !partial {
		if _, err := loom.ObserveChat(ctx, loom.ModelInfo{Ref: loom.ModelRef{InstanceID: "", SnapshotID: ""}, Provider: "", RequestModel: ""}, func(context.Context) (*loom.ChatResponse, error) {
			return &loom.ChatResponse{Content: text, ReasoningContent: "", ReasoningDetails: nil, ToolCalls: nil, FinishReason: "", Usage: loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, Model: ""}, nil
		}); err != nil {
			t.Fatal(err)
		}
		return log.snapshot()
	}
	raw := &integrityFixtureStream{chunks: []*loom.Chunk{{ContentDelta: text, ReasoningContentDelta: "", ReasoningDetails: nil, ToolCallDeltas: nil, FinishReason: "", Usage: nil, Model: ""}}, endErr: errors.New("cut off"), index: 0, closeErr: nil, closes: 0}
	stream, err := loom.ObserveStream(ctx, loom.ModelInfo{Ref: loom.ModelRef{InstanceID: "", SnapshotID: ""}, Provider: "", RequestModel: ""}, func(context.Context) (loom.Stream, error) { return raw, nil })
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, recvErr := stream.Recv(); recvErr != nil {
			break
		}
	}
	_ = stream.Close()
	events := log.snapshot()
	for _, event := range events {
		if !event.Partial {
			t.Fatalf("a cut-off stream reported a complete finding: %+v", event)
		}
	}
	return events
}

func TestTextIntegrityDetectsSupportedEncodingProblems(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, text, kind string
		partial          bool
	}{
		{"replacement", "正常中文�", "replacement_character", false},
		{"invalid byte", "a\xffb", "invalid_utf8", false},
		{"truncated EOF", "a\xe4", "invalid_utf8", false},
		{"partial tail", "a\xe4", "", true},
		{"invalid interior partial", "a\xffb\xe4", "invalid_utf8", true},
		{"CP1252", "æ�Žè€�å¸ˆä¸�æ˜¯ä½ è€�å¸ˆ", "cp1252_mojibake", false},
		{"Latin1 controls", "æ\u009d\u008eè\u0080\u0081", "cp1252_mojibake", false},
		{"normal unicode", "«déjà» vu café 🇺🇸 李老师不是你老师", "", false},
		{"one CJK character", "äºº", "cp1252_mojibake", false},
		{"lossy CJK character", "ä¸\ufffd", "cp1252_mojibake", false}, // 不 = E4 B8 8D; 0x8D became U+FFFD
		{"one emoji", "ðŸ‘€", "cp1252_mojibake", false},
		{"one apostrophe in English", "Itâ€™s fine and weâ€™re here", "cp1252_mojibake", false},
		{"Latin-1 letter", "JosÃ©", "cp1252_mojibake", false},
		// Accented names followed by CP1252 punctuation in normal output (dev agent corpus).
		{"name in Chinese quotes", "打击“FETÖ”行动，另有法院以“FETÖ”成员罪判刑", "", false},
		{"name and en dash", "IED on Sévaré–Konna road; Sévaré–Konna axis", "", false},
		{"names in quotes", "Santos（绰号“Pará”）与“José”同日遇袭", "", false},
		{"accent before quote and ellipsis", "perché”… 意大利语引用", "", false},
		{"Nordic and German", "27 år gammel. Använd inte. Grüße aus Köln, daß", "", false},
		{"symbols", "¿Qué pasó? ¡Olé! °C ±5 ×10³ “quoted” — dash… •", "", false},
		{"one lone pair", "æœ solo", "", false},
		{"surrogate is not evidence", "Así\u00a0€5", "", false}, // í NBSP € = ED A0 80
		{"empty", "", "", false},
		{"JSON escaped", `{"value":"\ufffd"}`, "replacement_character", false},
		{"JSON key", `{"\ufffd":"ok","items":["ok",null,1]}`, "replacement_character", false},
		{"JSON scalar", "123", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			events := observeContent(t, tc.text, tc.partial)
			found := false
			for _, e := range events {
				if e.Kind == tc.kind {
					found = true
				}
				if utf8.RuneCountInString(e.Sample) > 64 {
					t.Fatalf("unbounded sample: %+v", e)
				}
			}
			if tc.kind == "" && len(events) != 0 || tc.kind != "" && !found {
				t.Fatalf("unexpected findings: %+v", events)
			}
		})
	}
}

func TestTextIntegritySamplesAreBoundedAndIncludeFailure(t *testing.T) {
	t.Parallel()
	text := strings.Repeat("前", 100) + "�" + strings.Repeat("后", 10000)
	events := observeContent(t, text, false)
	if len(events) != 1 {
		t.Fatalf("events = %+v", events)
	}
	if got := events[0].Sample; !strings.Contains(got, "�") || utf8.RuneCountInString(got) != 64 {
		t.Fatalf("sample=%q", got)
	}
}

func TestTextIntegrityStreamJoinsEachChannelBeforeInspection(t *testing.T) {
	t.Parallel()
	log := &integrityLog{mu: sync.Mutex{}, events: nil}
	ctx := loom.WithTextIntegrityObserver(t.Context(), log.observe)
	chunks := []*loom.Chunk{
		{ContentDelta: "\xe4", ReasoningContentDelta: "正常", ToolCallDeltas: []loom.ToolCallDelta{{Index: 2, ID: "call", Name: "lookup", Arguments: `{"value":"\u`}}, ReasoningDetails: nil, FinishReason: "", Usage: nil, Model: ""},
		nil,
		{ContentDelta: "\xbd\xa0", ReasoningDetails: []byte(`{"text":"thinking�"}`), ToolCallDeltas: []loom.ToolCallDelta{{Index: 2, Arguments: `fffd"}`, ID: "", Name: ""}}, ReasoningContentDelta: "", FinishReason: "", Usage: nil, Model: ""},
		{ContentDelta: "好", ReasoningContentDelta: "思考", ReasoningDetails: []byte(`{"text":"thinking�"}`), Model: "actual", ToolCallDeltas: nil, FinishReason: "", Usage: nil},
	}
	raw := &integrityFixtureStream{chunks: chunks, index: 0, endErr: nil, closeErr: nil, closes: 0}
	stream, err := loom.ObserveStream(ctx, loom.ModelInfo{Provider: "fixture", Ref: loom.ModelRef{InstanceID: "", SnapshotID: ""}, RequestModel: ""}, func(context.Context) (loom.Stream, error) { return raw, nil })
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range chunks {
		got, recvErr := stream.Recv()
		if recvErr != nil || got != want {
			t.Fatal("chunk identity changed")
		}
		if len(log.snapshot()) != 0 {
			t.Fatal("diagnostics ran before assembly")
		}
	}
	if _, endErr := stream.Recv(); endErr != io.EOF { //nolint:errorlint // the error must come back unwrapped, so identity is what is checked
		t.Fatalf("EOF changed: %v", endErr)
	}
	if closeErr := stream.Close(); closeErr != nil {
		t.Fatal(closeErr)
	}
	events := log.snapshot()
	if len(events) != 2 {
		t.Fatalf("want tool argument + reasoning detail, got %+v", events)
	}
	for _, e := range events {
		if e.Kind != "replacement_character" || e.Partial || e.ReportedModel != "actual" {
			t.Fatalf("spurious UTF8 finding: %+v", e)
		}
	}
}

func TestTextIntegrityStreamErrorsAndCloseKeepTheirIdentity(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// endErr is the error the raw stream ends with, given the test's sentinel.
		endErr func(sentinel error) error
		// recv reports whether the end of the stream is received before Close.
		recv bool
		// findings is the number of integrity findings expected after closing twice.
		findings int
	}{
		{name: "close", endErr: func(error) error { return nil }, recv: false, findings: 1},
		{name: "recv error", endErr: func(sentinel error) error { return sentinel }, recv: true, findings: 1},
		{name: "wrapped EOF", endErr: func(error) error { return errors.Join(io.EOF) }, recv: true, findings: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			log := &integrityLog{mu: sync.Mutex{}, events: nil}
			ctx := loom.WithTextIntegrityObserver(t.Context(), log.observe)
			sentinel := errors.New("original error")
			raw := &integrityFixtureStream{chunks: []*loom.Chunk{{ContentDelta: "损坏�\xe4", ReasoningContentDelta: "", ReasoningDetails: nil, ToolCallDeltas: nil, FinishReason: "", Usage: nil, Model: ""}}, closeErr: sentinel, index: 0, endErr: tc.endErr(sentinel), closes: 0}
			stream, err := loom.ObserveStream(ctx, loom.ModelInfo{Ref: loom.ModelRef{InstanceID: "", SnapshotID: ""}, Provider: "", RequestModel: ""}, func(context.Context) (loom.Stream, error) { return raw, nil })
			if err != nil {
				t.Fatal(err)
			}
			_, _ = stream.Recv()
			if tc.recv {
				_, err = stream.Recv()
				if err != raw.endErr { //nolint:errorlint // the error must come back unwrapped, so identity is what is checked
					t.Fatalf("receive error changed: %v", err)
				}
			}
			if err = stream.Close(); err != sentinel { //nolint:errorlint // the error must come back unwrapped, so identity is what is checked
				t.Fatalf("close error changed: %v", err)
			}
			_ = stream.Close()
			if events := log.snapshot(); len(events) != tc.findings {
				t.Fatalf("wrong partial handling or duplicate close findings: %+v", events)
			}
		})
	}
}

func TestTextIntegrityNestedAndConcurrentModelCalls(t *testing.T) {
	t.Parallel()
	log := &integrityLog{mu: sync.Mutex{}, events: nil}
	ctx := loom.WithTextIntegrityObserver(t.Context(), log.observe)
	info := loom.ModelInfo{Provider: "test", Ref: loom.ModelRef{InstanceID: "", SnapshotID: ""}, RequestModel: ""}
	var workers sync.WaitGroup
	for range 20 {
		workers.Go(func() {
			response, err := loom.ObserveChat(ctx, info, func(inner context.Context) (*loom.ChatResponse, error) {
				return loom.ObserveChat(inner, info, func(context.Context) (*loom.ChatResponse, error) {
					return &loom.ChatResponse{Content: "坏�", ReasoningContent: "", ReasoningDetails: nil, ToolCalls: nil, FinishReason: "", Usage: loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, Model: ""}, nil
				})
			})
			if err != nil || response.Content != "坏�" {
				t.Errorf("changed call result: %v", err)
			}
		})
	}
	workers.Wait()
	if n := len(log.snapshot()); n != 20 {
		t.Fatalf("nested observers duplicated records: %d", n)
	}
	log = &integrityLog{mu: sync.Mutex{}, events: nil}
	ctx = loom.WithTextIntegrityObserver(t.Context(), log.observe)
	raw := &integrityFixtureStream{chunks: []*loom.Chunk{{ContentDelta: "�", ReasoningContentDelta: "", ReasoningDetails: nil, ToolCallDeltas: nil, FinishReason: "", Usage: nil, Model: ""}}, index: 0, endErr: nil, closeErr: nil, closes: 0}
	stream, err := loom.ObserveStream(ctx, info, func(inner context.Context) (loom.Stream, error) {
		return loom.ObserveStream(inner, info, func(context.Context) (loom.Stream, error) { return raw, nil })
	})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = stream.Recv()
	_, _ = stream.Recv()
	_ = stream.Close()
	if len(log.snapshot()) != 1 {
		t.Fatal("nested streams reported twice")
	}
}

func TestTextIntegrityObserverPanicDoesNotChangeBusinessErrors(t *testing.T) {
	t.Parallel()
	ctx := loom.WithTextIntegrityObserver(t.Context(), func(context.Context, loom.TextIntegrityObservation) { panic("diagnostic failure") })
	sentinel := errors.New("original provider error")
	response := &loom.ChatResponse{Content: "坏�", ReasoningContent: "", ReasoningDetails: nil, ToolCalls: nil, FinishReason: "", Usage: loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, Model: ""}
	got, err := loom.ObserveChat(ctx, loom.ModelInfo{Ref: loom.ModelRef{InstanceID: "", SnapshotID: ""}, Provider: "", RequestModel: ""}, func(context.Context) (*loom.ChatResponse, error) { return response, sentinel })
	if got != response || err != sentinel { //nolint:errorlint // the error must come back unwrapped, so identity is what is checked
		t.Fatalf("observer changed result: %v", err)
	}
}

//nolint:paralleltest // exercises the process-wide observer SetTextIntegrityObserver installs
func TestTextIntegrityDefaultObserverAndExplicitDisable(t *testing.T) {
	log := &integrityLog{mu: sync.Mutex{}, events: nil}
	loom.SetTextIntegrityObserver(log.observe)
	t.Cleanup(func() { loom.SetTextIntegrityObserver(nil) })
	call := func(context.Context) (*loom.ChatResponse, error) {
		return &loom.ChatResponse{Content: "default�", ReasoningContent: "", ReasoningDetails: nil, ToolCalls: nil, FinishReason: "", Usage: loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, Model: ""}, nil
	}
	_, _ = loom.ObserveChat(t.Context(), loom.ModelInfo{Ref: loom.ModelRef{InstanceID: "", SnapshotID: ""}, Provider: "", RequestModel: ""}, call)
	_, _ = loom.ObserveChat(loom.WithTextIntegrityObserver(t.Context(), nil), loom.ModelInfo{Ref: loom.ModelRef{InstanceID: "", SnapshotID: ""}, Provider: "", RequestModel: ""}, call)
	if len(log.snapshot()) != 1 {
		t.Fatal("default/override contract broken")
	}
	loom.SetTextIntegrityObserver(nil)
	raw := &integrityFixtureStream{chunks: nil, index: 0, endErr: nil, closeErr: nil, closes: 0}
	stream, err := loom.ObserveStream(t.Context(), loom.ModelInfo{Ref: loom.ModelRef{InstanceID: "", SnapshotID: ""}, Provider: "", RequestModel: ""}, func(context.Context) (loom.Stream, error) { return raw, nil })
	if err != nil || stream != raw {
		t.Fatal("disabled observer wrapped stream")
	}
}

func TestTextIntegrityRuntimeItemsAndToolResultsAreUnchanged(t *testing.T) {
	t.Parallel()
	log := &integrityLog{mu: sync.Mutex{}, events: nil}
	ctx := loom.WithTextIntegrityObserver(t.Context(), log.observe)
	calls := []loom.ToolCall{{ID: "call", Name: "lookup", Arguments: `{"query":"\ufffd"}`}}
	turn, err := loom.Run(ctx, func(ctx context.Context, w loom.TurnWriter, _ []loom.Turn, _ loom.UserMessage) error {
		if err := w.WriteReasoning(ctx, "思考", "reasoning�"); err != nil {
			return err
		}
		if err := w.WriteToolCall(ctx, "lookup", calls[0]); err != nil {
			return err
		}
		if err := w.WriteToolResult(ctx, "lookup", loom.ToolResult{CallID: "call", ToolName: "lookup", Output: `{"result":"\ufffd"}`, Err: &loom.ItemError{Code: "error�", Message: "failure�", Public: "", Detail: ""}}); err != nil {
			return err
		}
		return w.FinalAnswer(ctx, "answer�")
	}, loom.RunOptions{ConversationID: "conversation", Sinks: nil, History: nil, Input: loom.UserMessage{Parts: nil, Source: "", Purpose: ""}, TurnIndex: 0, Metadata: nil, OnSinkErr: nil, StrictSink: false, CaptureContent: false, AgentName: "", SpanAttributes: nil})
	if err != nil {
		t.Fatal(err)
	}
	if turn.Items[0].Text != "reasoning�" || turn.Items[1].Arguments != calls[0].Arguments || turn.Items[2].Output != `{"result":"\ufffd"}` || turn.Items[3].Text != "answer�" {
		t.Fatal("observer modified items")
	}
	events := log.snapshot()
	sources := map[string]bool{}
	for _, e := range events {
		sources[e.Source] = true
		if e.ConversationID != "conversation" || e.ItemPath == "" {
			t.Fatalf("lost runtime origin: %+v", e)
		}
	}
	if len(events) != 6 || !reflect.DeepEqual(sources, map[string]bool{"runtime_item": true, "tool_result": true}) {
		t.Fatalf("missing item text: %+v", events)
	}
}

type integrityBlockingStream struct {
	calls   atomic.Int32
	started chan struct{}
	closed  chan struct{}
	once    sync.Once
}

func (s *integrityBlockingStream) Recv() (*loom.Chunk, error) {
	if s.calls.Add(1) == 1 {
		return &loom.Chunk{ContentDelta: "before close�", ReasoningContentDelta: "", ReasoningDetails: nil, ToolCallDeltas: nil, FinishReason: "", Usage: nil, Model: ""}, nil
	}
	close(s.started)
	<-s.closed
	return &loom.Chunk{ContentDelta: "late data�", ReasoningContentDelta: "", ReasoningDetails: nil, ToolCallDeltas: nil, FinishReason: "", Usage: nil, Model: ""}, io.ErrClosedPipe
}

func (s *integrityBlockingStream) Close() error {
	s.once.Do(func() { close(s.closed) })
	return nil
}

func TestTextIntegrityCloseWhileReceivingReportsOnce(t *testing.T) {
	t.Parallel()
	log := &integrityLog{mu: sync.Mutex{}, events: nil}
	ctx := loom.WithTextIntegrityObserver(t.Context(), log.observe)
	raw := &integrityBlockingStream{started: make(chan struct{}), closed: make(chan struct{}), calls: atomic.Int32{}, once: sync.Once{}}
	stream, err := loom.ObserveStream(ctx, loom.ModelInfo{Ref: loom.ModelRef{InstanceID: "", SnapshotID: ""}, Provider: "", RequestModel: ""}, func(context.Context) (loom.Stream, error) { return raw, nil })
	if err != nil {
		t.Fatal(err)
	}
	_, _ = stream.Recv()
	received := make(chan error, 1)
	go func() { _, recvErr := stream.Recv(); received <- recvErr }()
	<-raw.started
	if closeErr := stream.Close(); closeErr != nil {
		t.Fatal(closeErr)
	}
	if receiveErr := <-received; receiveErr != io.ErrClosedPipe { //nolint:errorlint // the error must come back unwrapped, so identity is what is checked
		t.Fatalf("receive error changed: %v", receiveErr)
	}
	if events := log.snapshot(); len(events) != 1 || !events[0].Partial {
		t.Fatalf("concurrent close duplicated findings: %+v", events)
	}
}

func TestTextIntegrityCloseAfterFinishReasonIsComplete(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		chunks  []*loom.Chunk
		partial bool
	}{
		{"finish reason seen", []*loom.Chunk{{ContentDelta: "坏�", ReasoningContentDelta: "", ReasoningDetails: nil, ToolCallDeltas: nil, FinishReason: "", Usage: nil, Model: ""}, {FinishReason: loom.FinishReasonStop, ContentDelta: "", ReasoningContentDelta: "", ReasoningDetails: nil, ToolCallDeltas: nil, Usage: nil, Model: ""}}, false},
		{"no finish reason", []*loom.Chunk{{ContentDelta: "坏�", ReasoningContentDelta: "", ReasoningDetails: nil, ToolCallDeltas: nil, FinishReason: "", Usage: nil, Model: ""}}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			log := &integrityLog{mu: sync.Mutex{}, events: nil}
			ctx := loom.WithTextIntegrityObserver(t.Context(), log.observe)
			stream, err := loom.ObserveStream(ctx, loom.ModelInfo{Ref: loom.ModelRef{InstanceID: "", SnapshotID: ""}, Provider: "", RequestModel: ""}, func(context.Context) (loom.Stream, error) {
				return &integrityFixtureStream{chunks: tc.chunks, index: 0, endErr: nil, closeErr: nil, closes: 0}, nil
			})
			if err != nil {
				t.Fatal(err)
			}
			for range tc.chunks {
				if _, recvErr := stream.Recv(); recvErr != nil {
					t.Fatal(recvErr)
				}
			}
			if closeErr := stream.Close(); closeErr != nil {
				t.Fatal(closeErr)
			}
			events := log.snapshot()
			if len(events) != 1 || events[0].Partial != tc.partial {
				t.Fatalf("want one finding with partial=%v, got %+v", tc.partial, events)
			}
		})
	}
}

func TestTextIntegrityNilAndFailedModelResponses(t *testing.T) {
	t.Parallel()
	log := &integrityLog{mu: sync.Mutex{}, events: nil}
	ctx := loom.WithTextIntegrityObserver(t.Context(), log.observe)
	sentinel := errors.New("provider failure")
	response, err := loom.ObserveChat(ctx, loom.ModelInfo{Ref: loom.ModelRef{InstanceID: "", SnapshotID: ""}, Provider: "", RequestModel: ""}, func(context.Context) (*loom.ChatResponse, error) { return nil, sentinel })
	if response != nil || err != sentinel { //nolint:errorlint // the error must come back unwrapped, so identity is what is checked
		t.Fatal("nil response/error changed")
	}
	stream, err := loom.ObserveStream(ctx, loom.ModelInfo{Ref: loom.ModelRef{InstanceID: "", SnapshotID: ""}, Provider: "", RequestModel: ""}, func(context.Context) (loom.Stream, error) { return nil, sentinel })
	if stream != nil || err != sentinel { //nolint:errorlint // the error must come back unwrapped, so identity is what is checked
		t.Fatal("stream opening failure changed")
	}
	if len(log.snapshot()) != 0 {
		t.Fatal("empty failed response reported a finding")
	}
}
