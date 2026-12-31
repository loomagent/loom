package modelfactory_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/loomagent/loom"
	"github.com/loomagent/loom/modelfactory"
)

func TestBuild(t *testing.T) {
	t.Parallel()

	caps := &loom.ModelCapabilities{MaxContextTokens: 128_000, StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, Vision: false}
	tests := []struct {
		name     string
		cfg      modelfactory.Config
		wantName string
	}{
		{
			name:     "zhipuai",
			cfg:      modelfactory.Config{Provider: modelfactory.ProviderZhipuAI, APIKey: "key", Model: "glm-5.3", Capabilities: caps, Ref: loom.ModelRef{InstanceID: "", SnapshotID: ""}, BaseURL: "", Retry: nil, HTTPClient: nil, RequestHeaders: nil, AttemptLimiter: nil, QuotaKey: "", QuotaLabel: ""},
			wantName: "zhipuai/glm-5.3",
		},
		{
			name: "ark",
			cfg: modelfactory.Config{
				Provider:       modelfactory.ProviderArk,
				APIKey:         "test-key",
				Model:          "ep-test",
				Capabilities:   caps,
				Ref:            loom.ModelRef{InstanceID: "", SnapshotID: ""},
				BaseURL:        "",
				Retry:          nil,
				HTTPClient:     nil,
				RequestHeaders: nil,
				AttemptLimiter: nil,
				QuotaKey:       "",
				QuotaLabel:     "",
			},
			wantName: "ark/ep-test",
		},
		{
			name: "deepseek default model",
			cfg: modelfactory.Config{
				Provider:       modelfactory.ProviderDeepSeek,
				APIKey:         "test-key",
				Capabilities:   caps,
				Ref:            loom.ModelRef{InstanceID: "", SnapshotID: ""},
				Model:          "",
				BaseURL:        "",
				Retry:          nil,
				HTTPClient:     nil,
				RequestHeaders: nil,
				AttemptLimiter: nil,
				QuotaKey:       "",
				QuotaLabel:     "",
			},
			wantName: "deepseek/deepseek-v4-flash",
		},
		{
			name: "openrouter",
			cfg: modelfactory.Config{
				Provider:       modelfactory.ProviderOpenRouter,
				APIKey:         "test-key",
				Model:          "x-ai/grok-4.3",
				Capabilities:   caps,
				Ref:            loom.ModelRef{InstanceID: "", SnapshotID: ""},
				BaseURL:        "",
				Retry:          nil,
				HTTPClient:     nil,
				RequestHeaders: nil,
				AttemptLimiter: nil,
				QuotaKey:       "",
				QuotaLabel:     "",
			},
			wantName: "openrouter/x-ai/grok-4.3",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			model, err := modelfactory.Build(tt.cfg)
			if err != nil {
				t.Fatalf("Build(): %v", err)
			}
			if got := model.Name(); got != tt.wantName {
				t.Fatalf("Name() = %q, want %q", got, tt.wantName)
			}
			if got := model.Capabilities().MaxContextTokens; got != caps.MaxContextTokens {
				t.Fatalf("MaxContextTokens = %d, want %d", got, caps.MaxContextTokens)
			}
		})
	}
}

func TestBuildRejectsInvalidConfig(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		cfg     modelfactory.Config
		wantErr error
	}{
		{name: "zero provider", cfg: modelfactory.Config{APIKey: "key", Ref: loom.ModelRef{InstanceID: "", SnapshotID: ""}, Provider: "", Model: "", BaseURL: "", Retry: nil, Capabilities: nil, HTTPClient: nil, RequestHeaders: nil, AttemptLimiter: nil, QuotaKey: "", QuotaLabel: ""}, wantErr: modelfactory.ErrInvalidProvider},
		{name: "unknown provider", cfg: modelfactory.Config{Provider: "other", APIKey: "key", Ref: loom.ModelRef{InstanceID: "", SnapshotID: ""}, Model: "", BaseURL: "", Retry: nil, Capabilities: nil, HTTPClient: nil, RequestHeaders: nil, AttemptLimiter: nil, QuotaKey: "", QuotaLabel: ""}, wantErr: modelfactory.ErrInvalidProvider},
		{name: "missing API key", cfg: modelfactory.Config{Provider: modelfactory.ProviderDeepSeek, Ref: loom.ModelRef{InstanceID: "", SnapshotID: ""}, APIKey: "", Model: "", BaseURL: "", Retry: nil, Capabilities: nil, HTTPClient: nil, RequestHeaders: nil, AttemptLimiter: nil, QuotaKey: "", QuotaLabel: ""}, wantErr: modelfactory.ErrInvalidConfig},
		{name: "zhipuai missing model", cfg: modelfactory.Config{Provider: modelfactory.ProviderZhipuAI, APIKey: "key", Ref: loom.ModelRef{InstanceID: "", SnapshotID: ""}, Model: "", BaseURL: "", Retry: nil, Capabilities: nil, HTTPClient: nil, RequestHeaders: nil, AttemptLimiter: nil, QuotaKey: "", QuotaLabel: ""}, wantErr: modelfactory.ErrInvalidConfig},
		{name: "ark missing model", cfg: modelfactory.Config{Provider: modelfactory.ProviderArk, APIKey: "key", Ref: loom.ModelRef{InstanceID: "", SnapshotID: ""}, Model: "", BaseURL: "", Retry: nil, Capabilities: nil, HTTPClient: nil, RequestHeaders: nil, AttemptLimiter: nil, QuotaKey: "", QuotaLabel: ""}, wantErr: modelfactory.ErrInvalidConfig},
		{name: "openrouter missing model", cfg: modelfactory.Config{Provider: modelfactory.ProviderOpenRouter, APIKey: "key", Ref: loom.ModelRef{InstanceID: "", SnapshotID: ""}, Model: "", BaseURL: "", Retry: nil, Capabilities: nil, HTTPClient: nil, RequestHeaders: nil, AttemptLimiter: nil, QuotaKey: "", QuotaLabel: ""}, wantErr: modelfactory.ErrInvalidConfig},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			model, err := modelfactory.Build(tt.cfg)
			if model != nil {
				t.Fatalf("Build() model = %T, want nil", model)
			}
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("Build() error = %v, want errors.Is(_, %v)", err, tt.wantErr)
			}
		})
	}
}

type stubLoader struct {
	cfg   modelfactory.Config
	err   error
	gotID string
}

func (l *stubLoader) LoadModelConfig(_ context.Context, modelID string) (modelfactory.Config, error) {
	l.gotID = modelID
	return l.cfg, l.err
}

func TestFactoryBuild(t *testing.T) {
	t.Parallel()

	loader := &stubLoader{cfg: modelfactory.Config{
		Provider:       modelfactory.ProviderOpenRouter,
		APIKey:         "test-key",
		Model:          "openai/gpt-test",
		Ref:            loom.ModelRef{InstanceID: "", SnapshotID: ""},
		BaseURL:        "",
		Retry:          nil,
		Capabilities:   nil,
		HTTPClient:     nil,
		RequestHeaders: nil,
		AttemptLimiter: nil,
		QuotaKey:       "",
		QuotaLabel:     "",
	}, err: nil, gotID: ""}
	factory := modelfactory.Factory{Loader: loader}

	model, err := factory.Build(t.Context(), "primary")
	if err != nil {
		t.Fatal(err)
	}
	if loader.gotID != "primary" {
		t.Fatalf("loader modelID = %q", loader.gotID)
	}
	if got := model.Name(); got != "openrouter/openai/gpt-test" {
		t.Fatalf("Name() = %q", got)
	}
}

func TestFactoryBuildErrors(t *testing.T) {
	t.Parallel()

	t.Run("nil loader", func(t *testing.T) {
		t.Parallel()

		_, err := (modelfactory.Factory{Loader: nil}).Build(t.Context(), "model")
		if !errors.Is(err, modelfactory.ErrInvalidConfig) {
			t.Fatalf("error = %v", err)
		}
	})

	t.Run("empty model ID", func(t *testing.T) {
		t.Parallel()

		_, err := (modelfactory.Factory{Loader: &stubLoader{cfg: modelfactory.Config{Ref: loom.ModelRef{InstanceID: "", SnapshotID: ""}, Provider: "", APIKey: "", Model: "", BaseURL: "", Retry: nil, Capabilities: nil, HTTPClient: nil, RequestHeaders: nil, AttemptLimiter: nil, QuotaKey: "", QuotaLabel: ""}, err: nil, gotID: ""}}).Build(t.Context(), " ")
		if !errors.Is(err, modelfactory.ErrInvalidConfig) {
			t.Fatalf("error = %v", err)
		}
	})

	t.Run("loader error", func(t *testing.T) {
		t.Parallel()

		want := errors.New("load failed")
		_, err := (modelfactory.Factory{Loader: &stubLoader{err: want, cfg: modelfactory.Config{Ref: loom.ModelRef{InstanceID: "", SnapshotID: ""}, Provider: "", APIKey: "", Model: "", BaseURL: "", Retry: nil, Capabilities: nil, HTTPClient: nil, RequestHeaders: nil, AttemptLimiter: nil, QuotaKey: "", QuotaLabel: ""}, gotID: ""}}).Build(t.Context(), "model")
		if !errors.Is(err, want) {
			t.Fatalf("error = %v", err)
		}
	})
}

// recordingLimiter records what it was asked to admit, which is how a host sees the seam.
type recordingLimiter struct {
	acquired []loom.AttemptMeta
	finished []loom.AttemptResult
}

func (l *recordingLimiter) Acquire(_ context.Context, meta loom.AttemptMeta) (loom.AttemptPermit, error) {
	l.acquired = append(l.acquired, meta)
	return recordingPermit{l}, nil
}

type recordingPermit struct{ limiter *recordingLimiter }

func (p recordingPermit) Finish(result loom.AttemptResult) {
	p.limiter.finished = append(p.limiter.finished, result)
}

// A limiter a caller declares reaches the provider: it is asked before each physical attempt,
// with the quota identity that was declared, and told how the attempt ended. Loom ships no
// limiter, so this is the whole of the framework's part in pacing.
func TestBuildPassesAnAttemptLimiterThrough(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		server := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprint(w, `{"model":"deepseek-chat","choices":[{"message":{"content":"ok"},"finish_reason":"stop"}]}`)
		}))
		limiter := &recordingLimiter{acquired: nil, finished: nil}
		model, err := modelfactory.Build(modelfactory.Config{
			Provider:       modelfactory.ProviderDeepSeek,
			APIKey:         "key",
			Model:          "deepseek-chat",
			BaseURL:        "https://example.com",
			HTTPClient:     server.Client(),
			AttemptLimiter: limiter,
			QuotaKey:       "credential-fingerprint",
			QuotaLabel:     "deepseek",
			Ref:            loom.ModelRef{InstanceID: "", SnapshotID: ""},
			Retry:          nil,
			Capabilities:   nil,
			RequestHeaders: nil,
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, chatErr := model.Chat(t.Context(), loom.ChatRequest{
			Messages:         []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("hi")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}},
			Reasoning:        loom.Reasoning{Mode: loom.ReasoningModeDisabled, Effort: ""},
			Tools:            nil,
			ToolChoice:       nil,
			Temperature:      nil,
			TopP:             nil,
			MaxTokens:        nil,
			Stop:             nil,
			ResponseFormat:   "",
			StructuredOutput: nil,
		}); chatErr != nil {
			t.Fatal(chatErr)
		}
		if len(limiter.acquired) != 1 {
			t.Fatalf("acquired = %+v", limiter.acquired)
		}
		meta := limiter.acquired[0]
		if meta.QuotaKey != "credential-fingerprint" || meta.QuotaLabel != "deepseek" || meta.Model != "deepseek-chat" {
			t.Fatalf("meta = %+v", meta)
		}
		if len(limiter.finished) != 1 || !limiter.finished[0].Success {
			t.Fatalf("finished = %+v", limiter.finished)
		}
	})
}

// A limiter with no quota would pace every attempt under a key nobody else shares, which looks
// like pacing and is not, so it is refused where it is configured.
func TestBuildRequiresAQuotaWithALimiter(t *testing.T) {
	t.Parallel()

	_, err := modelfactory.Build(modelfactory.Config{
		Provider:       modelfactory.ProviderDeepSeek,
		APIKey:         "key",
		Model:          "deepseek-chat",
		AttemptLimiter: &recordingLimiter{acquired: nil, finished: nil},
		Ref:            loom.ModelRef{InstanceID: "", SnapshotID: ""},
		BaseURL:        "",
		Retry:          nil,
		Capabilities:   nil,
		HTTPClient:     nil,
		RequestHeaders: nil,
		QuotaKey:       "",
		QuotaLabel:     "",
	})
	if err == nil || !strings.Contains(err.Error(), "QuotaKey") {
		t.Fatalf("error = %v", err)
	}
}

// A caller's own retry policy survives the limiter: the limiter is added to it rather than
// replacing it, which the attempt count shows.
func TestBuildKeepsTheCallersRetryPolicy(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		server := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = fmt.Fprint(w, `{"error":{"message":"down"}}`)
		}))
		limiter := &recordingLimiter{acquired: nil, finished: nil}
		model, err := modelfactory.Build(modelfactory.Config{
			Provider:       modelfactory.ProviderDeepSeek,
			APIKey:         "key",
			Model:          "deepseek-chat",
			BaseURL:        "https://example.com",
			HTTPClient:     server.Client(),
			Retry:          &loom.RetryConfig{Mode: loom.RetryModeDisabled, MaxRetries: 0, RateLimitMaxElapsed: 0, InitialBackoff: 0, MaxBackoff: 0, PerCallTimeout: 0, AttemptLimiter: nil, AttemptMeta: loom.AttemptMeta{ModelInfo: loom.ModelInfo{Ref: loom.ModelRef{InstanceID: "", SnapshotID: ""}, Provider: "", RequestModel: ""}, QuotaKey: "", QuotaLabel: "", Model: ""}},
			AttemptLimiter: limiter,
			QuotaKey:       "fingerprint",
			Ref:            loom.ModelRef{InstanceID: "", SnapshotID: ""},
			Capabilities:   nil,
			RequestHeaders: nil,
			QuotaLabel:     "",
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, chatErr := model.Chat(t.Context(), loom.ChatRequest{
			Messages:         []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("hi")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}},
			Reasoning:        loom.Reasoning{Mode: loom.ReasoningModeDisabled, Effort: ""},
			Tools:            nil,
			ToolChoice:       nil,
			Temperature:      nil,
			TopP:             nil,
			MaxTokens:        nil,
			Stop:             nil,
			ResponseFormat:   "",
			StructuredOutput: nil,
		}); chatErr == nil {
			t.Fatal("an endpoint that is down must fail")
		}
		// Retries are disabled by the caller's policy, so exactly one attempt was admitted.
		if len(limiter.acquired) != 1 {
			t.Fatalf("acquired = %d attempts, want the caller's policy to stand", len(limiter.acquired))
		}
		if len(limiter.finished) != 1 || limiter.finished[0].Success {
			t.Fatalf("finished = %+v", limiter.finished)
		}
	})
}
