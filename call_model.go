package loom

import (
	"context"
	"errors"
	"fmt"

	"go.opentelemetry.io/otel/attribute"
)

const internalFailoverAttemptLimit uint64 = 8

// CallModelOption configures one synchronous model call.
type CallModelOption func(*callModelConfig)

type callModelConfig struct {
	failover        *FailoverConfig
	captureContent  bool
	requestForModel func(ChatModel) (ChatRequest, error)
}

// FailoverConfig follows Eino's failover shape: the caller decides whether to
// switch and which model to switch to.
type FailoverConfig struct {
	ShouldFailover   func(ctx context.Context, attempt FailoverAttempt) bool
	GetFailoverModel func(ctx context.Context, attempt FailoverAttempt) (ChatModel, error)
}

// FailoverAttempt describes one model attempt that has already finished.
type FailoverAttempt struct {
	// ModelInfo is the target captured before this attempt, including failed calls without usage.
	ModelInfo ModelInfo
	Attempt   uint64
	Model     ChatModel
	Request   ChatRequest
	Response  *ChatResponse
	Error     error
}

// WithModelFailover enables failover for this CallModel.
func WithModelFailover(cfg FailoverConfig) CallModelOption {
	return func(c *callModelConfig) {
		c.failover = &cfg
	}
}

// WithCallModelCaptureContent controls whether a synchronous call's span records
// the prompt and the completion.
func WithCallModelCaptureContent(capture bool) CallModelOption {
	return func(c *callModelConfig) {
		c.captureContent = capture
	}
}

func withCallModelRequestForModel(fn func(ChatModel) (ChatRequest, error)) CallModelOption {
	return func(c *callModelConfig) {
		c.requestForModel = fn
	}
}

// ShouldFailoverOnErrorOrFinishReason is the common failover rule: switch when the
// call errors or the finish reason is one of those listed.
func ShouldFailoverOnErrorOrFinishReason(reasons ...FinishReason) func(context.Context, FailoverAttempt) bool {
	reasonSet := make(map[FinishReason]struct{}, len(reasons))
	for _, reason := range reasons {
		reasonSet[reason] = struct{}{}
	}
	return func(_ context.Context, attempt FailoverAttempt) bool {
		if attempt.Error != nil {
			return true
		}
		if attempt.Response == nil {
			return false
		}
		_, ok := reasonSet[attempt.Response.FinishReason]
		return ok
	}
}

// CallModel is the single entry point for synchronous model calls. Providers still
// own retries; this handles tracing and per-call failover.
func CallModel(
	ctx context.Context,
	purpose string,
	model ChatModel,
	req ChatRequest,
	opts ...CallModelOption,
) (*ChatResponse, error) {
	if model == nil {
		return nil, errors.New("loom.CallModel: model must not be nil")
	}
	cfg := callModelConfig{failover: nil, captureContent: false, requestForModel: nil}
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}

	ctx = WithCallScope(ctx, purpose)
	current := model
	for attemptNum := uint64(1); ; attemptNum++ {
		callReq, err := requestForCall(cfg, current, req)
		if err != nil {
			return nil, err
		}
		info := DescribeModel(current)
		resp, callErr := callModelOnce(ctx, purpose, current, callReq, cfg.captureContent, info)
		attempt := FailoverAttempt{
			ModelInfo: info,
			Attempt:   attemptNum,
			Model:     current,
			Request:   callReq,
			Response:  resp,
			Error:     callErr,
		}
		if !shouldFailover(ctx, cfg.failover, attempt) {
			return resp, callErr
		}
		next, nextErr := nextFailoverModel(ctx, cfg.failover, attempt)
		if nextErr != nil {
			return resp, nextErr
		}
		current = next
	}
}

// requestForCall builds and validates the request sent to model.
func requestForCall(cfg callModelConfig, model ChatModel, req ChatRequest) (ChatRequest, error) {
	callReq := req
	if cfg.requestForModel != nil {
		built, err := cfg.requestForModel(model)
		if err != nil {
			return ChatRequest{}, err
		}
		callReq = built
	}
	if err := ValidateChatRequest(callReq); err != nil {
		return ChatRequest{}, LocalRequestError(err)
	}
	return callReq, nil
}

// nextFailoverModel returns the model for the attempt after a failed one, or
// the error that ends the call, joined with the attempt's own error.
func nextFailoverModel(ctx context.Context, failover *FailoverConfig, attempt FailoverAttempt) (ChatModel, error) {
	err := attempt.Error
	if attempt.Attempt >= internalFailoverAttemptLimit {
		if err != nil {
			return nil, fmt.Errorf("loom.CallModel: failover attempt limit reached after %d attempts: %w", attempt.Attempt, err)
		}
		return nil, fmt.Errorf("loom.CallModel: failover attempt limit reached after %d attempts", attempt.Attempt)
	}
	next, failoverErr := failover.GetFailoverModel(ctx, attempt)
	if failoverErr != nil {
		return nil, joinAttemptError(err, fmt.Errorf("loom.CallModel: get failover model: %w", failoverErr))
	}
	if next == nil {
		return nil, joinAttemptError(err, errors.New("loom.CallModel: failover model must not be nil"))
	}
	return next, nil
}

func joinAttemptError(attemptErr, failure error) error {
	if attemptErr != nil {
		return errors.Join(attemptErr, failure)
	}
	return failure
}

func callModelOnce(ctx context.Context, purpose string, model ChatModel, req ChatRequest, captureContent bool, info ModelInfo) (*ChatResponse, error) {
	ctx = modelObserverContext(ctx, model)
	ctx = prepareInvocation(ctx, info, false)
	displayName := model.Name()
	llmCtx, span := startLLMSpan(ctx, model, req, purpose, captureContent)
	span.SetAttributes(attribute.Bool(attrGenAIRequestIsStream, false))
	resp, err := ObserveChat(llmCtx, info, func(callCtx context.Context) (*ChatResponse, error) { return model.Chat(callCtx, req) }, WithObservedRequest(req))
	if err == nil && resp != nil {
		sanitizeStepDSML(llmCtx, "unary", resp, req.Tools, nil)
	}
	finalizeLLMSpan(span, resp, captureContent, err)
	if resp != nil && nonZeroUsage(resp.Usage) {
		if scope := usageScopeFromContext(ctx); scope != nil {
			modelID := resp.Model
			if modelID == "" {
				modelID = displayName
			}
			scope.state.emitLLMCalled(ctx, scope, modelID, purpose, resp.Usage, info, resp.Model)
		}
	}
	return resp, err
}

func shouldFailover(ctx context.Context, cfg *FailoverConfig, attempt FailoverAttempt) bool {
	if _, ok := errors.AsType[*ObservationError](attempt.Error); ok {
		return false
	}
	if cfg == nil || cfg.GetFailoverModel == nil {
		return false
	}
	if ctx.Err() != nil {
		return false
	}
	if cfg.ShouldFailover == nil {
		return attempt.Error != nil
	}
	return cfg.ShouldFailover(ctx, attempt)
}

// WithCallModelRequestForModel builds the request for each selected model,
// including failover models. Hosts use it to select a declared response format
// without sending one provider's capability assumptions to another provider.
func WithCallModelRequestForModel(build func(ChatModel) (ChatRequest, error)) CallModelOption {
	return withCallModelRequestForModel(build)
}
