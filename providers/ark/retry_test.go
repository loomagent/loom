package ark_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"testing/synctest"

	"github.com/loomagent/loom"
	"github.com/loomagent/loom/providers/ark"
)

// recordingLimiter is the AttemptLimiter seam a host plugs in: it sees how each physical
// attempt ended, which is where the provider's error classification becomes observable.
type recordingLimiter struct {
	mu      sync.Mutex
	results []loom.AttemptResult
}

func (l *recordingLimiter) Acquire(context.Context, loom.AttemptMeta) (loom.AttemptPermit, error) {
	return recordingPermit{limiter: l}, nil
}

func (l *recordingLimiter) first(t *testing.T) loom.AttemptResult {
	t.Helper()
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.results) == 0 {
		t.Fatal("no attempt finished")
	}
	return l.results[0]
}

type recordingPermit struct{ limiter *recordingLimiter }

func (p recordingPermit) Finish(result loom.AttemptResult) {
	p.limiter.mu.Lock()
	defer p.limiter.mu.Unlock()
	p.limiter.results = append(p.limiter.results, result)
}

// fakeServer is an in-memory endpoint and the client that reaches it.
type fakeServer struct {
	url    string
	client *http.Client
}

func testServer(t *testing.T, handler http.HandlerFunc) fakeServer {
	t.Helper()
	server := httptest.NewTestServer(t, handler)
	// The URL is filled in once the client is first requested.
	client := server.Client()
	return fakeServer{url: server.URL, client: client}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) { return f(request) }

// classifyFirstAttempt sends one chat whose first attempt fails as fail describes and
// whose later attempts succeed, and returns how the first attempt was classified.
func classifyFirstAttempt(t *testing.T, fail func(w http.ResponseWriter)) loom.AttemptResult {
	t.Helper()
	var result loom.AttemptResult
	synctest.Test(t, func(t *testing.T) {
		limiter := &recordingLimiter{mu: sync.Mutex{}, results: nil}
		attempts := 0
		server := testServer(t, func(w http.ResponseWriter, _ *http.Request) {
			attempts++
			if attempts == 1 {
				fail(w)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, okReply)
		})
		m, err := ark.New(ark.Config{
			APIKey: "test", ModelName: "ep-test", BaseURL: server.url, HTTPClient: server.client,
			Retry:          &loom.RetryConfig{Mode: loom.RetryModeDisabled, AttemptLimiter: limiter, MaxRetries: 0, RateLimitMaxElapsed: 0, InitialBackoff: 0, MaxBackoff: 0, PerCallTimeout: 0, AttemptMeta: loom.AttemptMeta{ModelInfo: loom.ModelInfo{Ref: loom.ModelRef{InstanceID: "", SnapshotID: ""}, Provider: "", RequestModel: ""}, QuotaKey: "", QuotaLabel: "", Model: ""}},
			Ref:            loom.ModelRef{InstanceID: "", SnapshotID: ""},
			Capabilities:   nil,
			RequestHeaders: nil,
		})
		if err != nil {
			t.Fatal(err)
		}
		_, _ = m.Chat(t.Context(), userRequest())
		result = limiter.first(t)
	})
	return result
}

func TestClassifierAPIError(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		status int
		want   loom.ErrorClass
	}{
		{name: "bad request", status: http.StatusBadRequest, want: loom.ErrorClassPermanent},
		{name: "model not open", status: http.StatusNotFound, want: loom.ErrorClassPermanent},
		{name: "rate limit", status: http.StatusTooManyRequests, want: loom.ErrorClassRateLimit},
		{name: "service unavailable", status: http.StatusServiceUnavailable, want: loom.ErrorClassTransient},
		{name: "server error", status: http.StatusInternalServerError, want: loom.ErrorClassTransient},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got := classifyFirstAttempt(t, func(w http.ResponseWriter) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tt.status)
				fmt.Fprint(w, `{"error":{"code":"SomeError","message":"failed","type":"error"}}`)
			})
			if got.ErrorClass != tt.want {
				t.Fatalf("status %d classified %s, want %s", tt.status, got.ErrorClass, tt.want)
			}
			if tt.status == http.StatusServiceUnavailable && !got.ServiceUnavailable {
				t.Fatal("503 must open the shared service-unavailable circuit")
			}
		})
	}
}

func TestClassifierCoversEverySource(t *testing.T) {
	t.Parallel()

	api := func(status int) func(w http.ResponseWriter) {
		return func(w http.ResponseWriter) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			fmt.Fprint(w, `{"error":{"code":"SomeError","message":"failed","type":"error"}}`)
		}
	}
	// A body that is not an Ark error document surfaces as the SDK's request error.
	req := func(status int) func(w http.ResponseWriter) {
		return func(w http.ResponseWriter) {
			w.WriteHeader(status)
			fmt.Fprint(w, "upstream says no")
		}
	}
	tests := []struct {
		name               string
		fail               func(w http.ResponseWriter)
		want               loom.ErrorClass
		serviceUnavailable bool
	}{
		{name: "unauthorized", fail: api(http.StatusUnauthorized), want: loom.ErrorClassPermanent, serviceUnavailable: false},
		{name: "payment required", fail: api(http.StatusPaymentRequired), want: loom.ErrorClassPermanent, serviceUnavailable: false},
		{name: "forbidden", fail: api(http.StatusForbidden), want: loom.ErrorClassPermanent, serviceUnavailable: false},
		{name: "other client error", fail: api(http.StatusTeapot), want: loom.ErrorClassPermanent, serviceUnavailable: false},
		{name: "rate limit", fail: api(http.StatusTooManyRequests), want: loom.ErrorClassRateLimit, serviceUnavailable: false},
		{name: "unavailable", fail: api(http.StatusServiceUnavailable), want: loom.ErrorClassTransient, serviceUnavailable: true},
		{name: "request error unauthorized", fail: req(http.StatusUnauthorized), want: loom.ErrorClassPermanent, serviceUnavailable: false},
		{name: "request error unavailable", fail: req(http.StatusServiceUnavailable), want: loom.ErrorClassTransient, serviceUnavailable: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got := classifyFirstAttempt(t, tt.fail)
			if got.ErrorClass != tt.want {
				t.Fatalf("classified %s, want %s (%v)", got.ErrorClass, tt.want, got.Err)
			}
			if got.ServiceUnavailable != tt.serviceUnavailable {
				t.Fatalf("ServiceUnavailable = %t, want %t (%v)", got.ServiceUnavailable, tt.serviceUnavailable, got.Err)
			}
		})
	}
}

// A failure below HTTP, such as a reset connection, is transient.
func TestClassifierNetworkFailureIsTransient(t *testing.T) {
	t.Parallel()

	limiter := &recordingLimiter{mu: sync.Mutex{}, results: nil}
	failing := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, errors.New("connection reset")
	})}
	m, err := ark.New(ark.Config{
		APIKey: "test", ModelName: "ep-test", BaseURL: "http://ark.invalid/api/v3", HTTPClient: failing,
		Retry:          &loom.RetryConfig{Mode: loom.RetryModeDisabled, AttemptLimiter: limiter, MaxRetries: 0, RateLimitMaxElapsed: 0, InitialBackoff: 0, MaxBackoff: 0, PerCallTimeout: 0, AttemptMeta: loom.AttemptMeta{ModelInfo: loom.ModelInfo{Ref: loom.ModelRef{InstanceID: "", SnapshotID: ""}, Provider: "", RequestModel: ""}, QuotaKey: "", QuotaLabel: "", Model: ""}},
		Ref:            loom.ModelRef{InstanceID: "", SnapshotID: ""},
		Capabilities:   nil,
		RequestHeaders: nil,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, chatErr := m.Chat(t.Context(), userRequest()); chatErr == nil {
		t.Fatal("a failed transport must fail the call")
	}
	if got := limiter.first(t); got.ErrorClass != loom.ErrorClassTransient || got.ServiceUnavailable {
		t.Fatalf("network failure = %+v", got)
	}
}
