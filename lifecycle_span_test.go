package loom

import (
	"context"
	"errors"
	"io"
	"testing"
	"time"

	sdktrace "go.opentelemetry.io/otel/sdk/trace"
)

// retryingModel retries through ChatWithRetry so the attempt records reach the LLM span.
type retryingModel struct {
	name   string
	fails  int
	calls  int
	reply  *ChatResponse
	policy mockClassifier
}

func (m *retryingModel) Name() string { return m.name }
func (m *retryingModel) ModelInfo() ModelInfo {
	return ModelInfo{Ref: ModelRef{InstanceID: "inst-" + m.name, SnapshotID: "snap-" + m.name}}
}
func (m *retryingModel) Capabilities() ModelCapabilities { return ModelCapabilities{} }
func (m *retryingModel) Stream(context.Context, ChatRequest) (Stream, error) {
	return nil, io.EOF
}
func (m *retryingModel) Chat(ctx context.Context, _ ChatRequest) (*ChatResponse, error) {
	return ChatWithRetry(ctx, m.policy, &RetryConfig{MaxRetries: 1, InitialBackoff: time.Nanosecond, MaxBackoff: time.Nanosecond}, func(context.Context) (*ChatResponse, error) {
		m.calls++
		if m.calls <= m.fails {
			return nil, errors.New("provider failed")
		}
		return m.reply, nil
	})
}

func llmSpans(rec interface {
	Ended() []sdktrace.ReadOnlySpan
}) []sdktrace.ReadOnlySpan {
	var out []sdktrace.ReadOnlySpan
	for _, s := range rec.Ended() {
		if spanAttrs(s)[attrGenAISpanKind].AsString() == spanKindLLM {
			out = append(out, s)
		}
	}
	return out
}

func TestLLMSpanCarriesLifecycleIdentityAcrossRetryAndFailover(t *testing.T) {
	rec := installRecorder(t)
	log := &lifecycleLog{}
	ctx := WithLifecycleObserver(t.Context(), log)
	transient := mockClassifier{classify: func(error) ErrorClass { return ErrorClassTransient }}
	primary := &retryingModel{name: "p/primary", fails: 99, policy: transient}
	fallback := &retryingModel{name: "p/fallback", reply: &ChatResponse{Content: "ok", Model: "fallback"}, policy: transient}

	_, err := CallModel(ctx, "test.span", primary,
		ChatRequest{Messages: []Message{{Role: RoleUser, Parts: []ContentPart{TextPart("hi")}}}},
		WithModelFailover(FailoverConfig{GetFailoverModel: func(context.Context, FailoverAttempt) (ChatModel, error) { return fallback, nil }}))
	if err != nil {
		t.Fatal(err)
	}

	spans := llmSpans(rec)
	if len(spans) != 2 {
		t.Fatalf("LLM spans = %d, want 2 (one per invocation)", len(spans))
	}
	finished := map[string]LifecycleEvent{}
	for _, e := range log.events {
		if e.Kind == "call_finished" {
			finished[e.Invocation.InvocationID] = e
		}
	}
	var callID string
	for i, s := range spans {
		attrs := spanAttrs(s)
		inv := attrs[attrLoomLLMInvocationID].AsString()
		ev, ok := finished[inv]
		if !ok {
			t.Fatalf("span %d: invocation %q has no call_finished record", i, inv)
		}
		if got := attrs[attrLoomLLMCallID].AsString(); got != ev.Invocation.CallID {
			t.Fatalf("span %d call_id = %q, want %q", i, got, ev.Invocation.CallID)
		}
		if callID != "" && callID != attrs[attrLoomLLMCallID].AsString() {
			t.Fatal("failover must keep the call id")
		}
		callID = attrs[attrLoomLLMCallID].AsString()
		if attrs[attrLoomModelInstanceID].AsString() != ev.Invocation.ModelInfo.Ref.InstanceID || attrs[attrLoomModelSnapshotID].AsString() != ev.Invocation.ModelInfo.Ref.SnapshotID || attrs[attrLoomModelSnapshotID].AsString() == "" {
			t.Fatalf("span %d model ref does not match lifecycle record", i)
		}
		if got := attrs[attrLoomLLMOutcome].AsString(); got != ev.Outcome {
			t.Fatalf("span %d outcome = %q, want %q", i, got, ev.Outcome)
		}
		if got := attrs[attrLoomLLMAttempts].AsInt64(); got != 2 && i == 0 {
			t.Fatalf("primary attempts = %d, want 2", got)
		}
		started, done := 0, 0
		for _, e := range s.Events() {
			switch e.Name {
			case eventLoomAttemptStarted:
				started++
			case eventLoomAttemptFinished:
				done++
			}
		}
		if started == 0 || started != done {
			t.Fatalf("span %d attempt events started=%d finished=%d", i, started, done)
		}
	}
	first, second := spanAttrs(spans[0]), spanAttrs(spans[1])
	if first[attrLoomLLMInvocationID].AsString() == second[attrLoomLLMInvocationID].AsString() {
		t.Fatal("failover must allocate a new invocation id")
	}
	if first[attrLoomLLMOutcome].AsString() != "failed" || first[attrLoomLLMErrorClass].AsString() == "" {
		t.Fatalf("primary span should record failure and error class: %v", first)
	}
	if second[attrLoomLLMOutcome].AsString() != "completed" {
		t.Fatalf("fallback outcome = %q", second[attrLoomLLMOutcome].AsString())
	}
}

// A lifecycle record made without an LLM span in ctx must not touch an unrelated span.
func TestLifecycleAnnotatesOnlyLLMSpan(t *testing.T) {
	rec := installRecorder(t)
	log := &lifecycleLog{}
	ctx, parent := startSpan(WithLifecycleObserver(t.Context(), log), "parent", 0)
	_, err := ObserveChat(ctx, ModelInfo{Ref: ModelRef{InstanceID: "m", SnapshotID: "s"}}, func(context.Context) (*ChatResponse, error) {
		return &ChatResponse{Content: "ok"}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	parent.End()
	for _, s := range rec.Ended() {
		if _, ok := spanAttrs(s)[attrLoomLLMOutcome]; ok {
			t.Fatalf("span %q was annotated though it is not an LLM span", s.Name())
		}
	}
}
