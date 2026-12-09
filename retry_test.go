package loom_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/loomagent/loom"
)

// mockClassifier is the classifier these tests use.
type mockClassifier struct {
	classify func(error) loom.ErrorClass
}

func (m mockClassifier) ClassifyError(err error) loom.ErrorClass {
	return m.classify(err)
}

// fastConfig keeps the tests quick by not waiting for real backoff.
func fastConfig(maxRetries int) *loom.RetryConfig {
	return &loom.RetryConfig{
		MaxRetries:          maxRetries,
		InitialBackoff:      time.Millisecond,
		MaxBackoff:          time.Millisecond,
		PerCallTimeout:      time.Second,
		Mode:                "",
		RateLimitMaxElapsed: 0,
		AttemptLimiter:      nil,
		AttemptMeta:         loom.AttemptMeta{ModelInfo: loom.ModelInfo{Ref: loom.ModelRef{InstanceID: "", SnapshotID: ""}, Provider: "", RequestModel: ""}, QuotaKey: "", QuotaLabel: "", Model: ""},
	}
}

func TestChatWithRetry_SuccessFirstAttempt(t *testing.T) {
	t.Parallel()

	attempts := 0
	c := mockClassifier{classify: func(error) loom.ErrorClass { return loom.ErrorClassUnknown }}
	resp, err := loom.ChatWithRetry(t.Context(), c, fastConfig(2), func(context.Context) (*loom.ChatResponse, error) {
		attempts++
		return &loom.ChatResponse{Content: "ok", ReasoningContent: "", ReasoningDetails: nil, ToolCalls: nil, FinishReason: "", Usage: loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, Model: ""}, nil
	})
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if attempts != 1 {
		t.Errorf("attempts = %d, want 1", attempts)
	}
	if resp.Content != "ok" {
		t.Errorf("content = %q", resp.Content)
	}
}

func TestChatWithRetry_TransientThenSuccess(t *testing.T) {
	t.Parallel()

	attempts := 0
	transient := errors.New("transient")
	c := mockClassifier{classify: func(error) loom.ErrorClass { return loom.ErrorClassTransient }}
	resp, err := loom.ChatWithRetry(t.Context(), c, fastConfig(3), func(context.Context) (*loom.ChatResponse, error) {
		attempts++
		if attempts < 3 {
			return nil, transient
		}
		return &loom.ChatResponse{Content: "ok", ReasoningContent: "", ReasoningDetails: nil, ToolCalls: nil, FinishReason: "", Usage: loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, Model: ""}, nil
	})
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if attempts != 3 {
		t.Errorf("attempts = %d, want 3", attempts)
	}
	if resp.Content != "ok" {
		t.Errorf("content = %q", resp.Content)
	}
}

func TestChatWithRetry_TransientExhausted(t *testing.T) {
	t.Parallel()

	attempts := 0
	sentinel := errors.New("never recovers")
	c := mockClassifier{classify: func(error) loom.ErrorClass { return loom.ErrorClassTransient }}
	_, err := loom.ChatWithRetry(t.Context(), c, fastConfig(2), func(context.Context) (*loom.ChatResponse, error) {
		attempts++
		return nil, sentinel
	})
	if err == nil {
		t.Fatal("want error, got nil")
	}
	if !errors.Is(err, sentinel) {
		t.Errorf("err chain missing sentinel: %v", err)
	}
	// MaxRetries=2 means exhausted after the third attempt, since nonRateLimitAttempts > 2,
	// so there are three attempts in total
	if attempts != 3 {
		t.Errorf("attempts = %d, want 3 (1 initial + 2 retries)", attempts)
	}
}

func TestChatWithRetry_PermanentImmediateGiveUp(t *testing.T) {
	t.Parallel()

	attempts := 0
	sentinel := errors.New("auth failed")
	c := mockClassifier{classify: func(error) loom.ErrorClass { return loom.ErrorClassPermanent }}
	_, err := loom.ChatWithRetry(t.Context(), c, fastConfig(5), func(context.Context) (*loom.ChatResponse, error) {
		attempts++
		return nil, sentinel
	})
	if !errors.Is(err, sentinel) {
		t.Fatalf("err = %v, want sentinel", err)
	}
	if attempts != 1 {
		t.Errorf("attempts = %d, want 1 (permanent should give up immediately)", attempts)
	}
}

func TestChatWithRetry_RateLimitDoesNotConsumeTransientRetryCount(t *testing.T) {
	t.Parallel()

	attempts := 0
	rl := errors.New("429")
	c := mockClassifier{classify: func(err error) loom.ErrorClass {
		if errors.Is(err, rl) {
			return loom.ErrorClassRateLimit
		}
		return loom.ErrorClassUnknown
	}}
	// MaxRetries=1, but RateLimit does not count, so the tenth attempt succeeds within the
	// elapsed budget.
	_, err := loom.ChatWithRetry(t.Context(), c, fastConfig(1), func(context.Context) (*loom.ChatResponse, error) {
		attempts++
		if attempts < 10 {
			return nil, rl
		}
		return &loom.ChatResponse{Content: "finally", ReasoningContent: "", ReasoningDetails: nil, ToolCalls: nil, FinishReason: "", Usage: loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, Model: ""}, nil
	})
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if attempts != 10 {
		t.Errorf("attempts = %d, want 10 (RateLimit should not count toward MaxRetries)", attempts)
	}
}

func TestChatWithRetry_RateLimitCancelledByCtx(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		attempts := 0
		rl := errors.New("429")
		c := mockClassifier{classify: func(error) loom.ErrorClass { return loom.ErrorClassRateLimit }}
		ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
		defer cancel()
		_, err := loom.ChatWithRetry(ctx, c, fastConfig(1), func(context.Context) (*loom.ChatResponse, error) {
			attempts++
			return nil, rl
		})
		if err == nil {
			t.Fatal("want error from ctx timeout, got nil")
		}
		if attempts < 2 {
			t.Errorf("attempts = %d, want >=2 (some retries before ctx timeout)", attempts)
		}
	})
}

func TestChatWithRetry_RateLimitElapsedBudget(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		attempts := 0
		rl := errors.New("429")
		c := mockClassifier{classify: func(error) loom.ErrorClass { return loom.ErrorClassRateLimit }}
		cfg := fastConfig(1)
		cfg.RateLimitMaxElapsed = 3 * time.Millisecond
		_, err := loom.ChatWithRetry(t.Context(), c, cfg, func(context.Context) (*loom.ChatResponse, error) {
			attempts++
			return nil, rl
		})
		if err == nil || !errors.Is(err, rl) {
			t.Fatalf("err = %v, want exhausted rate-limit error", err)
		}
		if attempts < 2 {
			t.Fatalf("attempts = %d, want retries before elapsed budget", attempts)
		}
	})
}

func TestChatWithRetryAttemptPermitCoversOnlyPhysicalAttempt(t *testing.T) {
	t.Parallel()

	limiter := &recordingAttemptLimiter{mu: sync.Mutex{}, active: 0, maxActive: 0, acquires: 0, finishes: 0, results: nil}
	cfg := fastConfig(2)
	cfg.AttemptLimiter = limiter
	cfg.AttemptMeta = loom.AttemptMeta{QuotaKey: "key", QuotaLabel: "provider", Model: "model", ModelInfo: loom.ModelInfo{Ref: loom.ModelRef{InstanceID: "", SnapshotID: ""}, Provider: "", RequestModel: ""}}
	attempts := 0
	c := mockClassifier{classify: func(error) loom.ErrorClass { return loom.ErrorClassTransient }}
	_, err := loom.ChatWithRetry(t.Context(), c, cfg, func(context.Context) (*loom.ChatResponse, error) {
		attempts++
		if attempts == 1 {
			return nil, errors.New("temporary")
		}
		return &loom.ChatResponse{Content: "ok", ReasoningContent: "", ReasoningDetails: nil, ToolCalls: nil, FinishReason: "", Usage: loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, Model: ""}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	limiter.mu.Lock()
	defer limiter.mu.Unlock()
	if limiter.active != 0 || limiter.maxActive != 1 || limiter.acquires != 2 || limiter.finishes != 2 {
		t.Fatalf("limiter state = %+v", limiter)
	}
}

func TestChatWithRetryPassesServiceUnavailableSignalToLimiter(t *testing.T) {
	t.Parallel()

	limiter := &recordingAttemptLimiter{mu: sync.Mutex{}, active: 0, maxActive: 0, acquires: 0, finishes: 0, results: nil}
	cfg := fastConfig(1)
	cfg.Mode = loom.RetryModeDisabled
	cfg.AttemptLimiter = limiter
	cfg.AttemptMeta = loom.AttemptMeta{QuotaKey: "key", QuotaLabel: "provider", Model: "model", ModelInfo: loom.ModelInfo{Ref: loom.ModelRef{InstanceID: "", SnapshotID: ""}, Provider: "", RequestModel: ""}}
	sentinel := errors.New("503")
	_, err := loom.ChatWithRetry(t.Context(), unavailableClassifier{}, cfg, func(context.Context) (*loom.ChatResponse, error) {
		return nil, sentinel
	})
	if !errors.Is(err, sentinel) {
		t.Fatalf("err = %v, want sentinel", err)
	}
	limiter.mu.Lock()
	defer limiter.mu.Unlock()
	if len(limiter.results) != 1 || !limiter.results[0].ServiceUnavailable || limiter.results[0].ErrorClass != loom.ErrorClassTransient {
		t.Fatalf("attempt results = %+v", limiter.results)
	}
}

func TestStreamWithRetryHoldsPermitUntilEOFAndCloseIsIdempotent(t *testing.T) {
	t.Parallel()

	limiter := &recordingAttemptLimiter{mu: sync.Mutex{}, active: 0, maxActive: 0, acquires: 0, finishes: 0, results: nil}
	cfg := fastConfig(1)
	cfg.AttemptLimiter = limiter
	cfg.AttemptMeta = loom.AttemptMeta{QuotaKey: "key", QuotaLabel: "provider", Model: "model", ModelInfo: loom.ModelInfo{Ref: loom.ModelRef{InstanceID: "", SnapshotID: ""}, Provider: "", RequestModel: ""}}
	c := mockClassifier{classify: func(error) loom.ErrorClass { return loom.ErrorClassTransient }}
	stream, err := loom.StreamWithRetry(t.Context(), c, cfg, func(context.Context) (loom.Stream, error) {
		return &fakeStream{chunks: []*loom.Chunk{{ContentDelta: "hello", ReasoningContentDelta: "", ReasoningDetails: nil, ToolCallDeltas: nil, FinishReason: "", Usage: nil, Model: ""}}, idx: 0, firstErr: nil, midErrAt: 0, midErr: nil, closed: false}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if limiter.currentActive() != 1 {
		t.Fatalf("active after StreamWithRetry = %d, want 1", limiter.currentActive())
	}
	chunk, err := stream.Recv()
	if err != nil || chunk.ContentDelta != "hello" || limiter.currentActive() != 1 {
		t.Fatalf("first Recv = (%+v,%v), active=%d", chunk, err, limiter.currentActive())
	}
	if _, recvErr := stream.Recv(); !errors.Is(recvErr, io.EOF) {
		t.Fatalf("second Recv err = %v, want EOF", recvErr)
	}
	if limiter.currentActive() != 0 {
		t.Fatalf("active after EOF = %d, want 0", limiter.currentActive())
	}
	if closeErr := stream.Close(); closeErr != nil {
		t.Fatal(closeErr)
	}
	limiter.mu.Lock()
	defer limiter.mu.Unlock()
	if limiter.finishes != 1 || limiter.active != 0 {
		t.Fatalf("finish state after EOF+Close = %+v", limiter)
	}
}

func TestChatWithRetry_AttemptTimeoutRetriesWhileParentAlive(t *testing.T) {
	t.Parallel()

	attempts := 0
	c := mockClassifier{classify: func(error) loom.ErrorClass { return loom.ErrorClassPermanent }}
	cfg := &loom.RetryConfig{
		Mode:                loom.RetryModeUntilContext,
		InitialBackoff:      time.Millisecond,
		MaxBackoff:          time.Millisecond,
		PerCallTimeout:      5 * time.Millisecond,
		MaxRetries:          0,
		RateLimitMaxElapsed: 0,
		AttemptLimiter:      nil,
		AttemptMeta:         loom.AttemptMeta{ModelInfo: loom.ModelInfo{Ref: loom.ModelRef{InstanceID: "", SnapshotID: ""}, Provider: "", RequestModel: ""}, QuotaKey: "", QuotaLabel: "", Model: ""},
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()

	resp, err := loom.ChatWithRetry(ctx, c, cfg, func(callCtx context.Context) (*loom.ChatResponse, error) {
		attempts++
		if attempts == 1 {
			<-callCtx.Done()
			return nil, fmt.Errorf("decode response: %w", callCtx.Err())
		}
		return &loom.ChatResponse{Content: "ok", ReasoningContent: "", ReasoningDetails: nil, ToolCalls: nil, FinishReason: "", Usage: loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, Model: ""}, nil
	})
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if attempts != 2 {
		t.Fatalf("attempts = %d, want 2", attempts)
	}
	if resp.Content != "ok" {
		t.Fatalf("content = %q, want ok", resp.Content)
	}
}

func TestChatWithRetry_UntilContextIgnoresFiniteRetryCount(t *testing.T) {
	t.Parallel()

	attempts := 0
	transient := errors.New("temporary upstream failure")
	c := mockClassifier{classify: func(error) loom.ErrorClass { return loom.ErrorClassTransient }}
	cfg := fastConfig(1)
	cfg.Mode = loom.RetryModeUntilContext

	_, err := loom.ChatWithRetry(t.Context(), c, cfg, func(context.Context) (*loom.ChatResponse, error) {
		attempts++
		if attempts < 6 {
			return nil, transient
		}
		return &loom.ChatResponse{Content: "recovered", ReasoningContent: "", ReasoningDetails: nil, ToolCalls: nil, FinishReason: "", Usage: loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, Model: ""}, nil
	})
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if attempts != 6 {
		t.Fatalf("attempts = %d, want 6", attempts)
	}
}

func TestChatWithRetry_ParentDeadlineStopsAttemptRetry(t *testing.T) {
	t.Parallel()

	attempts := 0
	c := mockClassifier{classify: func(error) loom.ErrorClass { return loom.ErrorClassTransient }}
	cfg := &loom.RetryConfig{
		Mode:                loom.RetryModeUntilContext,
		InitialBackoff:      time.Millisecond,
		MaxBackoff:          time.Millisecond,
		PerCallTimeout:      5 * time.Millisecond,
		MaxRetries:          0,
		RateLimitMaxElapsed: 0,
		AttemptLimiter:      nil,
		AttemptMeta:         loom.AttemptMeta{ModelInfo: loom.ModelInfo{Ref: loom.ModelRef{InstanceID: "", SnapshotID: ""}, Provider: "", RequestModel: ""}, QuotaKey: "", QuotaLabel: "", Model: ""},
	}
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 25*time.Millisecond)
		defer cancel()

		_, err := loom.ChatWithRetry(ctx, c, cfg, func(callCtx context.Context) (*loom.ChatResponse, error) {
			attempts++
			<-callCtx.Done()
			return nil, callCtx.Err()
		})
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("err = %v, want parent DeadlineExceeded", err)
		}
		if attempts < 2 {
			t.Fatalf("attempts = %d, want retries before parent deadline", attempts)
		}
	})
}

func TestChatWithRetry_DisabledAttemptsOnce(t *testing.T) {
	t.Parallel()

	attempts := 0
	transient := errors.New("temporary")
	c := mockClassifier{classify: func(error) loom.ErrorClass { return loom.ErrorClassTransient }}
	cfg := fastConfig(5)
	cfg.Mode = loom.RetryModeDisabled

	_, err := loom.ChatWithRetry(t.Context(), c, cfg, func(context.Context) (*loom.ChatResponse, error) {
		attempts++
		return nil, transient
	})
	if !errors.Is(err, transient) {
		t.Fatalf("err = %v, want transient", err)
	}
	if attempts != 1 {
		t.Fatalf("attempts = %d, want 1", attempts)
	}
	class, ok := loom.ErrorClassOf(err)
	if !ok || class != loom.ErrorClassTransient {
		t.Fatalf("ErrorClassOf = (%v, %v), want transient,true", class, ok)
	}
}

func TestChatWithRetry_AttemptTimeoutReturnsTypedTransientWhenFiniteExhausted(t *testing.T) {
	t.Parallel()

	c := mockClassifier{classify: func(error) loom.ErrorClass { return loom.ErrorClassPermanent }}
	cfg := fastConfig(1)
	cfg.PerCallTimeout = time.Millisecond

	_, err := loom.ChatWithRetry(t.Context(), c, cfg, func(callCtx context.Context) (*loom.ChatResponse, error) {
		<-callCtx.Done()
		return nil, callCtx.Err()
	})
	if !errors.Is(err, loom.ErrAttemptTimeout) {
		t.Fatalf("err = %v, want ErrAttemptTimeout", err)
	}
	class, ok := loom.ErrorClassOf(err)
	if !ok || class != loom.ErrorClassTransient {
		t.Fatalf("ErrorClassOf = (%v, %v), want transient,true", class, ok)
	}
}

func TestStreamWithRetry_PrefetchSuccess(t *testing.T) {
	t.Parallel()

	attempts := 0
	c := mockClassifier{classify: func(error) loom.ErrorClass { return loom.ErrorClassUnknown }}
	stream, err := loom.StreamWithRetry(t.Context(), c, fastConfig(2), func(context.Context) (loom.Stream, error) {
		attempts++
		return &fakeStream{chunks: []*loom.Chunk{{ContentDelta: "hello", ReasoningContentDelta: "", ReasoningDetails: nil, ToolCallDeltas: nil, FinishReason: "", Usage: nil, Model: ""}, {ContentDelta: "world", ReasoningContentDelta: "", ReasoningDetails: nil, ToolCallDeltas: nil, FinishReason: "", Usage: nil, Model: ""}}, idx: 0, firstErr: nil, midErrAt: 0, midErr: nil, closed: false}, nil
	})
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if attempts != 1 {
		t.Errorf("attempts = %d, want 1", attempts)
	}
	// Check that the prefetched first frame arrives
	c1, _ := stream.Recv()
	if c1 == nil || c1.ContentDelta != "hello" {
		t.Errorf("first chunk = %+v, want hello", c1)
	}
	c2, _ := stream.Recv()
	if c2 == nil || c2.ContentDelta != "world" {
		t.Errorf("second chunk = %+v, want world", c2)
	}
	_, err = stream.Recv()
	if !errors.Is(err, io.EOF) {
		t.Errorf("third recv err = %v, want EOF", err)
	}
}

func TestStreamWithRetry_TransientThenSuccess(t *testing.T) {
	t.Parallel()

	attempts := 0
	transient := errors.New("transient")
	c := mockClassifier{classify: func(error) loom.ErrorClass { return loom.ErrorClassTransient }}
	stream, err := loom.StreamWithRetry(t.Context(), c, fastConfig(3), func(context.Context) (loom.Stream, error) {
		attempts++
		if attempts < 3 {
			return nil, transient
		}
		return &fakeStream{chunks: []*loom.Chunk{{ContentDelta: "ok", ReasoningContentDelta: "", ReasoningDetails: nil, ToolCallDeltas: nil, FinishReason: "", Usage: nil, Model: ""}}, idx: 0, firstErr: nil, midErrAt: 0, midErr: nil, closed: false}, nil
	})
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if attempts != 3 {
		t.Errorf("attempts = %d, want 3", attempts)
	}
	first, _ := stream.Recv()
	if first == nil {
		t.Fatalf("first Recv returned nil chunk")
	}
	if first.ContentDelta != "ok" {
		t.Errorf("first = %+v", first)
	}
}

func TestStreamWithRetry_FirstFrameFailRetries(t *testing.T) {
	t.Parallel()

	attempts := 0
	transient := errors.New("first frame fail")
	c := mockClassifier{classify: func(error) loom.ErrorClass { return loom.ErrorClassTransient }}
	stream, err := loom.StreamWithRetry(t.Context(), c, fastConfig(3), func(context.Context) (loom.Stream, error) {
		attempts++
		if attempts < 3 {
			// The stream was created, but the first frame failed
			return &fakeStream{firstErr: transient, chunks: nil, idx: 0, midErrAt: 0, midErr: nil, closed: false}, nil
		}
		return &fakeStream{chunks: []*loom.Chunk{{ContentDelta: "good", ReasoningContentDelta: "", ReasoningDetails: nil, ToolCallDeltas: nil, FinishReason: "", Usage: nil, Model: ""}}, idx: 0, firstErr: nil, midErrAt: 0, midErr: nil, closed: false}, nil
	})
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if attempts != 3 {
		t.Errorf("attempts = %d, want 3", attempts)
	}
	first, _ := stream.Recv()
	if first == nil {
		t.Fatalf("first Recv returned nil chunk")
	}
	if first.ContentDelta != "good" {
		t.Errorf("first = %+v", first)
	}
}

func TestStreamWithRetry_MidStreamFailNotRetried(t *testing.T) {
	t.Parallel()

	attempts := 0
	transient := errors.New("mid-stream fail")
	c := mockClassifier{classify: func(error) loom.ErrorClass { return loom.ErrorClassTransient }}
	stream, err := loom.StreamWithRetry(t.Context(), c, fastConfig(3), func(context.Context) (loom.Stream, error) {
		attempts++
		return &fakeStream{
			chunks:   []*loom.Chunk{{ContentDelta: "first", ReasoningContentDelta: "", ReasoningDetails: nil, ToolCallDeltas: nil, FinishReason: "", Usage: nil, Model: ""}},
			midErrAt: 1, // after the first frame, Recv returns transient and stops retrying
			midErr:   transient,
			idx:      0,
			firstErr: nil,
			closed:   false,
		}, nil
	})
	if err != nil {
		t.Fatalf("initial stream err = %v", err)
	}
	if attempts != 1 {
		t.Errorf("initial attempts = %d, want 1", attempts)
	}
	first, _ := stream.Recv()
	if first == nil {
		t.Fatalf("first Recv returned nil chunk")
	}
	if first.ContentDelta != "first" {
		t.Errorf("first = %+v", first)
	}
	// The second Recv should pass the transient error through without retrying
	_, err = stream.Recv()
	if !errors.Is(err, transient) {
		t.Errorf("mid-stream err = %v, want transient (no retry)", err)
	}
}

// fakeStream is a simple Stream that can inject firstErr and midErrAt.
type fakeStream struct {
	chunks   []*loom.Chunk
	idx      int
	firstErr error // when non-nil, the first Recv returns it directly
	midErrAt int   // after midErrAt frames, the next Recv returns midErr
	midErr   error
	closed   bool
}

func (s *fakeStream) Recv() (*loom.Chunk, error) {
	if s.firstErr != nil && s.idx == 0 {
		return nil, s.firstErr
	}
	if s.midErr != nil && s.idx >= s.midErrAt {
		return nil, s.midErr
	}
	if s.idx >= len(s.chunks) {
		return nil, io.EOF
	}
	c := s.chunks[s.idx]
	s.idx++
	return c, nil
}

func (s *fakeStream) Close() error {
	s.closed = true
	return nil
}

type recordingAttemptLimiter struct {
	mu        sync.Mutex
	active    int
	maxActive int
	acquires  int
	finishes  int
	results   []loom.AttemptResult
}

func (l *recordingAttemptLimiter) Acquire(context.Context, loom.AttemptMeta) (loom.AttemptPermit, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.active++
	l.acquires++
	l.maxActive = max(l.maxActive, l.active)
	return &recordingAttemptPermit{limiter: l, once: sync.Once{}}, nil
}

func (l *recordingAttemptLimiter) currentActive() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.active
}

type recordingAttemptPermit struct {
	once    sync.Once
	limiter *recordingAttemptLimiter
}

func (p *recordingAttemptPermit) Finish(result loom.AttemptResult) {
	p.once.Do(func() {
		p.limiter.mu.Lock()
		defer p.limiter.mu.Unlock()
		p.limiter.active--
		p.limiter.finishes++
		p.limiter.results = append(p.limiter.results, result)
	})
}

type unavailableClassifier struct{}

func (unavailableClassifier) ClassifyError(error) loom.ErrorClass { return loom.ErrorClassTransient }
func (unavailableClassifier) IsServiceUnavailable(error) bool     { return true }
