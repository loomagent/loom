// Package modelfactory constructs Loom chat models from provider-neutral
// configuration. It does not prescribe where configuration comes from: an
// application may load it from a file, environment variables, a secrets
// manager, or a database.
package modelfactory

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/loomagent/loom"
	"github.com/loomagent/loom/providers/ark"
	"github.com/loomagent/loom/providers/deepseek"
	"github.com/loomagent/loom/providers/openrouter"
	"github.com/loomagent/loom/providers/responses"
	"github.com/loomagent/loom/providers/zhipuai"
)

// ErrInvalidConfig reports configuration that cannot construct a model.
var ErrInvalidConfig = errors.New("modelfactory: invalid config")

// Config contains the provider-neutral settings needed to construct a model.
// Secrets are consumed in memory and are never logged by this package.
type Config struct {
	// Ref is supplied by the host and is passed unchanged to the selected provider.
	Ref loom.ModelRef
	// Provider is required and must be one of ProviderValues.
	Provider Provider
	// APIKey is required by every built-in provider.
	APIKey string
	// Model is the provider's model name or endpoint ID. DeepSeek permits an
	// empty value and then uses its provider default; other providers require it.
	Model string
	// BaseURL overrides the provider's default endpoint when non-empty.
	BaseURL string
	// Retry overrides Loom's default retry policy when non-nil.
	Retry *loom.RetryConfig
	// Capabilities declares the selected model's capabilities. A nil value
	// leaves capabilities unspecified and skips capability gating.
	Capabilities *loom.ModelCapabilities
	// HTTPClient replaces the client every provider request goes through. Use it
	// for a proxy, custom timeouts, or a test server's in-memory client.
	HTTPClient *http.Client
	// RequestHeaders adds optional extra headers to every Chat/Stream request,
	// including retries, for any Provider. Build validates and snapshots the map.
	// Configure account-specific requirements in the application's shared loader
	// or construction boundary; there are no implicit provider policy defaults.
	RequestHeaders map[string]string

	// AttemptLimiter, when set, paces this model's physical requests: it is asked
	// for a permit around every attempt the retry schedule makes. Loom ships no
	// implementation, because how many requests a credential may have in flight,
	// and how that changes as the provider pushes back, is deployment policy.
	AttemptLimiter loom.AttemptLimiter
	// QuotaKey identifies the credential the limiter shares, and is required with
	// AttemptLimiter. Pass a fingerprint of the credential rather than the secret:
	// the limiter decides what to do with it.
	QuotaKey string
	// QuotaLabel is a stable, non-secret, low-cardinality name for that credential,
	// such as its API authority, for whatever the limiter reports.
	QuotaLabel string
}

// Build constructs a ChatModel from cfg.
//
// Provider selection is explicit. Build never infers a provider from BaseURL,
// so custom gateways and private endpoints behave consistently.
func Build(cfg Config) (loom.ChatModel, error) {
	if !cfg.Provider.Valid() {
		return nil, fmt.Errorf("%w: %w: %q", ErrInvalidConfig, ErrInvalidProvider, cfg.Provider)
	}
	if strings.TrimSpace(cfg.APIKey) == "" {
		return nil, fmt.Errorf("%w: APIKey is required", ErrInvalidConfig)
	}
	if cfg.Model != "" && strings.TrimSpace(cfg.Model) == "" {
		return nil, fmt.Errorf("%w: Model cannot contain only whitespace", ErrInvalidConfig)
	}
	if cfg.BaseURL != "" && strings.TrimSpace(cfg.BaseURL) == "" {
		return nil, fmt.Errorf("%w: BaseURL cannot contain only whitespace", ErrInvalidConfig)
	}

	if cfg.Capabilities != nil {
		if err := loom.ValidateModelReasoningCapabilities(string(cfg.Provider), cfg.Model, *cfg.Capabilities); err != nil {
			return nil, fmt.Errorf("%w: %w", ErrInvalidConfig, err)
		}
	}

	// A limiter without a quota is a mistake rather than an unshared one: every attempt
	// would be paced under a key nobody else uses, which looks like pacing and is not.
	retry := cfg.Retry
	if cfg.AttemptLimiter != nil {
		if strings.TrimSpace(cfg.QuotaKey) == "" {
			return nil, fmt.Errorf("%w: QuotaKey is required when AttemptLimiter is set", ErrInvalidConfig)
		}
		policy := loom.DefaultRetryConfig()
		if retry != nil {
			copied := *retry
			policy = &copied
		}
		policy.AttemptLimiter = cfg.AttemptLimiter
		policy.AttemptMeta = loom.AttemptMeta{QuotaKey: cfg.QuotaKey, QuotaLabel: cfg.QuotaLabel, Model: cfg.Model, ModelInfo: loom.ModelInfo{Ref: loom.ModelRef{InstanceID: "", SnapshotID: ""}, Provider: "", RequestModel: ""}}
		retry = policy
	}

	var (
		model loom.ChatModel
		err   error
	)
	switch cfg.Provider {
	case ProviderZhipuAI:
		model, err = zhipuai.New(zhipuai.Config{Ref: cfg.Ref, APIKey: cfg.APIKey, ModelName: cfg.Model, BaseURL: cfg.BaseURL, Retry: retry, HTTPClient: cfg.HTTPClient, Capabilities: cfg.Capabilities, RequestHeaders: cfg.RequestHeaders})
	case ProviderArk:
		model, err = ark.New(ark.Config{
			Ref:            cfg.Ref,
			APIKey:         cfg.APIKey,
			ModelName:      cfg.Model,
			BaseURL:        cfg.BaseURL,
			Retry:          retry,
			HTTPClient:     cfg.HTTPClient,
			Capabilities:   cfg.Capabilities,
			RequestHeaders: cfg.RequestHeaders,
		})
	case ProviderDeepSeek:
		model, err = deepseek.New(deepseek.Config{
			Ref:            cfg.Ref,
			APIKey:         cfg.APIKey,
			ModelName:      cfg.Model,
			BaseURL:        cfg.BaseURL,
			Retry:          retry,
			HTTPClient:     cfg.HTTPClient,
			Capabilities:   cfg.Capabilities,
			RequestHeaders: cfg.RequestHeaders,
		})
	case ProviderOpenRouter:
		model, err = openrouter.New(openrouter.Config{
			Ref:            cfg.Ref,
			APIKey:         cfg.APIKey,
			ModelName:      cfg.Model,
			BaseURL:        cfg.BaseURL,
			Retry:          retry,
			HTTPClient:     cfg.HTTPClient,
			Capabilities:   cfg.Capabilities,
			RequestHeaders: cfg.RequestHeaders,
		})
	case ProviderResponses:
		model, err = responses.New(responses.Config{
			Ref:            cfg.Ref,
			APIKey:         cfg.APIKey,
			ModelName:      cfg.Model,
			BaseURL:        cfg.BaseURL,
			Retry:          retry,
			HTTPClient:     cfg.HTTPClient,
			Capabilities:   cfg.Capabilities,
			RequestHeaders: cfg.RequestHeaders,
		})
	default:
		// Unreachable: the provider was validated above and every valid one has a case.
		return nil, fmt.Errorf("%w: %w: %q", ErrInvalidConfig, ErrInvalidProvider, cfg.Provider)
	}
	if err != nil {
		return nil, fmt.Errorf("%w: build %s model: %w", ErrInvalidConfig, cfg.Provider, err)
	}
	return model, nil
}

// ConfigLoader loads model configuration by an application-defined ID.
// Implementations may use files, environment variables, secret managers, or
// databases; modelfactory itself has no storage dependency.
type ConfigLoader interface {
	LoadModelConfig(ctx context.Context, modelID string) (Config, error)
}

// Factory combines a ConfigLoader with Build for applications that select
// models by ID at runtime.
type Factory struct {
	Loader ConfigLoader
}

// Build loads modelID through f.Loader and constructs the selected model.
func (f Factory) Build(ctx context.Context, modelID string) (loom.ChatModel, error) {
	if f.Loader == nil {
		return nil, fmt.Errorf("%w: Loader is required", ErrInvalidConfig)
	}
	if strings.TrimSpace(modelID) == "" {
		return nil, fmt.Errorf("%w: modelID is required", ErrInvalidConfig)
	}
	cfg, err := f.Loader.LoadModelConfig(ctx, modelID)
	if err != nil {
		return nil, fmt.Errorf("modelfactory: load model %q: %w", modelID, err)
	}
	model, err := Build(cfg)
	if err != nil {
		return nil, fmt.Errorf("modelfactory: model %q: %w", modelID, err)
	}
	return model, nil
}
