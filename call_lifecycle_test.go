package loom_test

import (
	"context"
	json "encoding/json/v2"
	"errors"
	"io"
	"reflect"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/loomagent/loom"
)

func TestLifecycleSelectedRequestEvidenceNeverSerializesContent(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"chat", "research stream", "final stream", "direct observe"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			request := loom.ChatRequest{Messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("private-request-marker")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}}, Reasoning: loom.Reasoning{Mode: loom.ReasoningModeDisabled, Effort: ""}, MaxTokens: new(123), Tools: nil, ToolChoice: nil, Temperature: nil, TopP: nil, Stop: nil, ResponseFormat: "", StructuredOutput: nil}
			starts := 0
			ctx := loom.WithLifecycleObserver(t.Context(), selectedRequestObserver(t, request, &starts))
			err := runSelectedRequestCase(ctx, name, request)
			if err != nil || starts != 1 {
				t.Fatalf("starts=%d err=%v", starts, err)
			}
		})
	}
}

// selectedRequestObserver counts call starts, checks that each start carries
// the selected request, and fails if serialized events leak request content.
func selectedRequestObserver(t *testing.T, request loom.ChatRequest, starts *int) loom.LifecycleObserverFunc {
	t.Helper()
	return func(_ context.Context, event loom.LifecycleEvent) error {
		if event.Kind == "call_started" {
			*starts++
			if event.Request == nil || !reflect.DeepEqual(*event.Request, request) {
				t.Fatalf("selected request evidence=%+v", event.Request)
			}
		}
		data, err := json.Marshal(event)
		if err != nil {
			return err
		}
		if strings.Contains(string(data), "private-request-marker") || strings.Contains(string(data), "Messages") {
			t.Fatal("transient input leaked into serialized lifecycle")
		}
		return nil
	}
}

// runSelectedRequestCase sends request through the entry point named by name.
func runSelectedRequestCase(ctx context.Context, name string, request loom.ChatRequest) error {
	switch name {
	case "chat":
		_, err := loom.CallModel(ctx, "test", &fakeCallModel{responses: []*loom.ChatResponse{{Content: "answer", ReasoningContent: "", ReasoningDetails: nil, ToolCalls: nil, FinishReason: "", Usage: loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, Model: ""}}, name: "", errs: nil, requests: nil, capabilities: loom.ModelCapabilities{StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}}, request)
		return err
	case "direct observe":
		_, err := loom.ObserveChat(ctx, loom.ModelInfo{Ref: loom.ModelRef{InstanceID: "", SnapshotID: ""}, Provider: "", RequestModel: ""}, func(context.Context) (*loom.ChatResponse, error) { return &loom.ChatResponse{}, nil }, loom.WithObservedRequest(request))
		return err
	default:
		_, err := loom.Run(ctx, func(ctx context.Context, w loom.TurnWriter, _ []loom.Turn, _ loom.UserMessage) error {
			model := &mockChatModel{chunks: []*loom.Chunk{{ContentDelta: "answer", FinishReason: loom.FinishReasonStop, ReasoningContentDelta: "", ReasoningDetails: nil, ToolCallDeltas: nil, Usage: nil, Model: ""}}}
			if name == "final stream" {
				_, streamLLMToFinalAnswerErr := loom.StreamLLMToFinalAnswer(ctx, w, "final", model, request)
				return streamLLMToFinalAnswerErr
			}
			response, streamLLMToStepErr := loom.StreamLLMToStep(ctx, w, "research", model, request)
			if streamLLMToStepErr != nil {
				return streamLLMToStepErr
			}
			return w.FinalAnswer(ctx, response.Content)
		}, loom.RunOptions{ConversationID: name, Sinks: nil, History: nil, Input: loom.UserMessage{Parts: nil, Source: "", Purpose: ""}, TurnIndex: 0, Metadata: nil, OnSinkErr: nil, StrictSink: false, CaptureContent: false, AgentName: "", SpanAttributes: nil})
		return err
	}
}

type lifecycleLog struct {
	mu       sync.Mutex
	events   []loom.LifecycleEvent
	failKind string
	failure  error
}

func (l *lifecycleLog) Record(_ context.Context, e loom.LifecycleEvent) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if e.Kind == l.failKind {
		return l.failure
	}
	l.events = append(l.events, e)
	return nil
}
func TestLifecycleAuditFailuresStopCallsAndRetries(t *testing.T) {
	t.Parallel()

	for _, kind := range []string{"call_started", "attempt_started", "attempt_finished", "call_finished"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()

			log := &lifecycleLog{failKind: kind, failure: errors.New("storage unavailable"), mu: sync.Mutex{}, events: nil}
			ctx := loom.WithLifecycleObserver(t.Context(), log)
			requests := 0
			err := observeAuditedRetries(ctx, t, kind, &requests)
			var persistence *loom.ObservationError
			if !errors.As(err, &persistence) || !errors.Is(err, log.failure) {
				t.Fatalf("mandatory write failure lost: %v", err)
			}
			want := 1
			if kind == "call_started" || kind == "attempt_started" {
				want = 0
			}
			if requests != want {
				t.Fatalf("storage failure allowed requests=%d want %d", requests, want)
			}
		})
	}
}

// observeAuditedRetries runs a retried, observed chat whose attempts fail
// with a provider error when kind is "attempt_finished", counting requests.
func observeAuditedRetries(ctx context.Context, t *testing.T, kind string, requests *int) error {
	t.Helper()
	_, err := loom.ObserveChat(ctx, loom.ModelInfo{Ref: loom.ModelRef{InstanceID: "", SnapshotID: ""}, Provider: "", RequestModel: ""}, func(ctx context.Context) (*loom.ChatResponse, error) {
		return loom.ChatWithRetry(ctx, mockClassifier{classify: func(error) loom.ErrorClass { return loom.ErrorClassTransient }}, &loom.RetryConfig{MaxRetries: 2, InitialBackoff: time.Nanosecond, MaxBackoff: time.Nanosecond, Mode: "", RateLimitMaxElapsed: 0, PerCallTimeout: 0, AttemptLimiter: nil, AttemptMeta: loom.AttemptMeta{ModelInfo: loom.ModelInfo{Ref: loom.ModelRef{InstanceID: "", SnapshotID: ""}, Provider: "", RequestModel: ""}, QuotaKey: "", QuotaLabel: "", Model: ""}}, func(ctx context.Context) (*loom.ChatResponse, error) {
			*requests++
			if loom.AttemptIDFromContext(ctx) == "" {
				t.Fatal("missing attempt identity")
			}
			if kind == "attempt_finished" {
				return nil, errors.New("provider down")
			}
			return &loom.ChatResponse{Content: "ok", ReasoningContent: "", ReasoningDetails: nil, ToolCalls: nil, FinishReason: "", Usage: loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, Model: ""}, nil
		})
	})
	return err
}

func TestLifecycleRetriesAndFailoverKeepDistinctIdentities(t *testing.T) {
	t.Parallel()

	log := &lifecycleLog{mu: sync.Mutex{}, events: nil, failKind: "", failure: nil}
	ctx := loom.WithLifecycleObserver(loom.WithCallScope(t.Context(), "research"), log)
	for _, ref := range []string{"primary", "fallback"} {
		count := 0
		_, err := loom.ObserveChat(ctx, loom.ModelInfo{Ref: loom.ModelRef{InstanceID: ref, SnapshotID: "snapshot-" + ref}, Provider: "", RequestModel: ""}, func(ctx context.Context) (*loom.ChatResponse, error) {
			return loom.ChatWithRetry(ctx, mockClassifier{classify: func(error) loom.ErrorClass { return loom.ErrorClassTransient }}, &loom.RetryConfig{MaxRetries: 1, InitialBackoff: time.Nanosecond, MaxBackoff: time.Nanosecond, Mode: "", RateLimitMaxElapsed: 0, PerCallTimeout: 0, AttemptLimiter: nil, AttemptMeta: loom.AttemptMeta{ModelInfo: loom.ModelInfo{Ref: loom.ModelRef{InstanceID: "", SnapshotID: ""}, Provider: "", RequestModel: ""}, QuotaKey: "", QuotaLabel: "", Model: ""}}, func(context.Context) (*loom.ChatResponse, error) {
				count++
				if count == 1 {
					return nil, errors.New("retry")
				}
				return &loom.ChatResponse{Content: "ok", Usage: loom.Usage{PromptTokens: 1, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, ReasoningContent: "", ReasoningDetails: nil, ToolCalls: nil, FinishReason: "", Model: ""}, nil
			})
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	calls, invocations, attempts := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, e := range log.events {
		calls[e.Invocation.CallID] = true
		invocations[e.Invocation.InvocationID] = true
		if e.AttemptID != "" {
			attempts[e.AttemptID] = true
		}
		if e.Invocation.Purpose != "research" {
			t.Fatal("purpose lost")
		}
	}
	if len(calls) != 1 || len(invocations) != 2 || len(attempts) != 4 || len(log.events) != 12 {
		t.Fatalf("identity split incorrect: calls=%d invocations=%d attempts=%d events=%d", len(calls), len(invocations), len(attempts), len(log.events))
	}
}
func TestLifecycleStreamsDistinguishEOFAndEarlyClose(t *testing.T) {
	t.Parallel()

	for _, early := range []bool{false, true} {
		for _, failEnd := range []bool{false, true} {
			t.Run(map[bool]string{false: "eof", true: "close"}[early]+map[bool]string{false: "/ok", true: "/write-failed"}[failEnd], func(t *testing.T) {
				t.Parallel()
				checkLifecycleStreamEnd(t, early, failEnd)
			})
		}
	}
}

// checkLifecycleStreamEnd ends an observed stream either by EOF or by an
// early Close, optionally failing the terminal record, and checks the result.
func checkLifecycleStreamEnd(t *testing.T, early, failEnd bool) {
	t.Helper()
	log := &lifecycleLog{mu: sync.Mutex{}, events: nil, failKind: "", failure: nil}
	if failEnd {
		log.failKind = "call_finished"
		log.failure = errors.New("disk down")
	}
	ctx := loom.WithLifecycleObserver(t.Context(), log)
	stream, err := loom.ObserveStream(ctx, loom.ModelInfo{Ref: loom.ModelRef{InstanceID: "", SnapshotID: ""}, Provider: "", RequestModel: ""}, func(context.Context) (loom.Stream, error) {
		return &mockStream{chunks: []*loom.Chunk{{ContentDelta: "ok", Model: "remote", Usage: &loom.Usage{PromptTokens: 7, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, ReasoningContentDelta: "", ReasoningDetails: nil, ToolCallDeltas: nil, FinishReason: ""}}, idx: 0}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, recvErr := stream.Recv(); recvErr != nil {
		t.Fatal(recvErr)
	}
	if early {
		err = stream.Close()
	} else {
		_, err = stream.Recv()
	}
	assertLifecycleStreamEndErr(t, err, early, failEnd)
	_ = stream.Close()
	_ = stream.Close()
	if !failEnd {
		assertLifecycleStreamTerminal(t, log, early)
	}
}

func assertLifecycleStreamEndErr(t *testing.T, err error, early, failEnd bool) {
	t.Helper()
	switch {
	case failEnd:
		var failure *loom.ObservationError
		if !errors.As(err, &failure) || errors.Is(err, io.EOF) {
			t.Fatalf("audit failure became EOF: %v", err)
		}
	case !early && !errors.Is(err, io.EOF):
		t.Fatalf("normal EOF changed: %v", err)
	case early && err != nil:
		t.Fatal(err)
	}
}

func assertLifecycleStreamTerminal(t *testing.T, log *lifecycleLog, early bool) {
	t.Helper()
	if len(log.events) != 2 {
		t.Fatalf("terminal event count=%d", len(log.events))
	}
	last := log.events[1]
	want := "completed"
	if early {
		want = "interrupted"
	}
	if last.Outcome != want || last.ProviderReportedModel != "remote" || last.Usage == nil || last.Usage.PromptTokens != 7 {
		t.Fatalf("stream evidence=%+v", last)
	}
}

func TestLifecyclePersistenceFailureDoesNotFailOver(t *testing.T) {
	t.Parallel()

	log := &lifecycleLog{failKind: "call_started", failure: errors.New("storage down"), mu: sync.Mutex{}, events: nil}
	model := &fakeCallModel{name: "fake", responses: []*loom.ChatResponse{{Content: "ok", ReasoningContent: "", ReasoningDetails: nil, ToolCalls: nil, FinishReason: "", Usage: loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, Model: ""}}, errs: nil, requests: nil, capabilities: loom.ModelCapabilities{StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}}
	failovers := 0
	_, err := loom.CallModel(loom.WithLifecycleObserver(t.Context(), log), "test", model, loom.ChatRequest{Messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("question")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}}, Tools: nil, ToolChoice: nil, Temperature: nil, TopP: nil, MaxTokens: nil, Stop: nil, Reasoning: loom.Reasoning{Mode: "", Effort: ""}, ResponseFormat: "", StructuredOutput: nil}, loom.WithModelFailover(loom.FailoverConfig{GetFailoverModel: func(context.Context, loom.FailoverAttempt) (loom.ChatModel, error) { failovers++; return model, nil }, ShouldFailover: nil}))
	var failure *loom.ObservationError
	if !errors.As(err, &failure) || failovers != 0 || len(model.requests) != 0 {
		t.Fatalf("audit outage failed over or sent request: err=%v fallback=%d requests=%d", err, failovers, len(model.requests))
	}
}

func TestLifecyclePersistenceFailureSkipsProviderBackoff(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		log := &lifecycleLog{failKind: "attempt_finished", failure: errors.New("audit down"), mu: sync.Mutex{}, events: nil}
		started := time.Now()
		_, err := loom.ObserveChat(loom.WithLifecycleObserver(t.Context(), log), loom.ModelInfo{Ref: loom.ModelRef{InstanceID: "", SnapshotID: ""}, Provider: "", RequestModel: ""}, func(ctx context.Context) (*loom.ChatResponse, error) {
			return loom.ChatWithRetry(ctx, mockClassifier{classify: func(error) loom.ErrorClass { return loom.ErrorClassTransient }}, &loom.RetryConfig{MaxRetries: 1, InitialBackoff: time.Hour, MaxBackoff: time.Hour, Mode: "", RateLimitMaxElapsed: 0, PerCallTimeout: 0, AttemptLimiter: nil, AttemptMeta: loom.AttemptMeta{ModelInfo: loom.ModelInfo{Ref: loom.ModelRef{InstanceID: "", SnapshotID: ""}, Provider: "", RequestModel: ""}, QuotaKey: "", QuotaLabel: "", Model: ""}}, func(context.Context) (*loom.ChatResponse, error) { return nil, errors.New("provider down") })
		})
		if class, known := loom.ErrorClassOf(err); !known || class != loom.ErrorClassPermanent {
			t.Fatalf("audit failure classified as retriable: %v", err)
		}
		if time.Since(started) != 0 {
			t.Fatal("audit failure waited through provider backoff")
		}
	})
}

func TestLifecycleFailureIsNotStructuredRepairInput(t *testing.T) {
	t.Parallel()

	log := &lifecycleLog{failKind: "call_finished", failure: errors.New("storage down"), mu: sync.Mutex{}, events: nil}
	model := &fakeStructuredModel{responses: []string{`{"overall_done":true,"notes":"ok"}`}, capabilities: loom.ModelCapabilities{StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}, requests: nil}
	contract, _, _ := reviewContract()
	callbacks := 0
	_, _, err := loom.ChatStructuredArgs(loom.WithLifecycleObserver(t.Context(), log), "structured", model, loom.ChatRequest{Messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("question")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}}, Tools: nil, ToolChoice: nil, Temperature: nil, TopP: nil, MaxTokens: nil, Stop: nil, Reasoning: loom.Reasoning{Mode: "", Effort: ""}, ResponseFormat: "", StructuredOutput: nil}, contract, loom.WithStructuredAttempts(3), loom.WithStructuredNextRequest(func(_ context.Context, a loom.StructuredAttempt) (*loom.ChatRequest, error) {
		callbacks++
		return new(a.Request), nil
	}))
	if _, ok := errors.AsType[*loom.ObservationError](err); !ok || callbacks != 0 || len(model.requests) != 1 {
		t.Fatalf("audit failure triggered structured repair: err=%v callbacks=%d requests=%d", err, callbacks, len(model.requests))
	}
}

func TestLifecycleConcurrentEndWaitsForTerminalRecord(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		entered := make(chan struct{})
		release := make(chan struct{})
		failure := errors.New("terminal record failed")
		var once sync.Once
		log := loom.LifecycleObserverFunc(func(_ context.Context, event loom.LifecycleEvent) error {
			if event.Kind != "call_finished" {
				return nil
			}
			once.Do(func() { close(entered) })
			<-release
			return failure
		})
		ctx := loom.WithLifecycleObserver(t.Context(), log)
		stream, err := loom.ObserveStream(ctx, loom.ModelInfo{Ref: loom.ModelRef{InstanceID: "", SnapshotID: ""}, Provider: "", RequestModel: ""}, func(context.Context) (loom.Stream, error) {
			return &mockStream{chunks: []*loom.Chunk{{ContentDelta: "ok", Model: "remote", ReasoningContentDelta: "", ReasoningDetails: nil, ToolCallDeltas: nil, FinishReason: "", Usage: nil}}, idx: 0}, nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, recvErr := stream.Recv(); recvErr != nil {
			t.Fatal(recvErr)
		}
		recvErr := make(chan error, 1)
		go func() {
			_, recvErr2 := stream.Recv() // EOF enters end() first and blocks inside the observer.
			recvErr <- recvErr2
		}()
		<-entered
		closeErr := make(chan error, 1)
		go func() { closeErr <- stream.Close() }()
		// 让气泡内所有协程跑到阻塞：等待实现的 Close 必须仍停在终态记录上，
		// 提前返回 nil 的旧实现在这里就已经完成并被捕获。
		synctest.Wait()
		select {
		case innerErr := <-closeErr:
			t.Fatalf("close finished before the terminal record: %v", innerErr)
		default:
		}
		close(release)
		if innerErr := <-recvErr; !errors.Is(innerErr, failure) {
			t.Fatalf("recv end lost terminal failure: %v", innerErr)
		}
		if innerErr := <-closeErr; !errors.Is(innerErr, failure) {
			t.Fatalf("concurrent close bypassed terminal record: %v", innerErr)
		}
	})
}
