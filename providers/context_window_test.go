package providers_test

import (
	"errors"
	"fmt"
	"testing"
	"testing/synctest"

	"github.com/loomagent/loom"
)

func assertContextWindowCase(t *testing.T, err error, wantCW bool, wantLimit uint64) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected error, got nil")
	}
	if errors.Is(err, loom.ErrContextWindowExceeded) != wantCW {
		t.Fatalf("errors.Is(ErrContextWindowExceeded) = %t, want %t (err=%v)", errors.Is(err, loom.ErrContextWindowExceeded), wantCW, err)
	}
	if !wantCW {
		return
	}
	cw, ok := loom.ContextWindowExceededOf(err)
	if !ok || cw.ReportedLimit != wantLimit {
		t.Fatalf("ContextWindowExceededOf = (%+v, %t), want limit %d", cw, ok, wantLimit)
	}
	if class, hasClass := loom.ErrorClassOf(err); !hasClass || class != loom.ErrorClassPermanent {
		t.Fatalf("ErrorClassOf = (%v, %t), want Permanent", class, hasClass)
	}
	if classified, isClassified := errors.AsType[*loom.ClassifiedError](err); isClassified && classified.Attempts != 1 {
		t.Fatalf("context window error must not retry, attempts=%d", classified.Attempts)
	}
}

func TestProvidersMapContextWindowExceededWithReportedLimit(t *testing.T) {
	t.Parallel()

	fixtures := []struct {
		name      string
		provider  string
		status    int
		body      string
		wantCW    bool
		wantLimit uint64
	}{
		{
			name:      "deepseek_400_maximum_context_length",
			provider:  "deepseek",
			status:    400,
			body:      `{"error":{"message":"This model's maximum context length is 131072 tokens. However, you requested 150000 tokens.","type":"invalid_request_error","code":"invalid_request_error"}}`,
			wantCW:    true,
			wantLimit: 131072,
		},
		{
			name:      "deepseek_400_unrelated_param",
			provider:  "deepseek",
			status:    400,
			body:      `{"error":{"message":"invalid temperature value 5","type":"invalid_request_error","code":"invalid_request_error"}}`,
			wantCW:    false,
			wantLimit: 0,
		},
		{
			name:      "ark_400_invalid_parameter_context_length",
			provider:  "ark",
			status:    400,
			body:      `{"error":{"code":"InvalidParameter","message":"The request input length exceeds the model's maximum context length of 262144 tokens.","type":"BadRequest","request_id":"trace-1"}}`,
			wantCW:    true,
			wantLimit: 262144,
		},
		{
			name:      "ark_400_context_length_exceeded_code",
			provider:  "ark",
			status:    400,
			body:      `{"error":{"code":"ContextLengthExceeded","message":"input too long","type":"BadRequest","request_id":"trace-2"}}`,
			wantCW:    true,
			wantLimit: 0,
		},
		{
			name:      "ark_400_total_tokens_exceed_max_message_tokens",
			provider:  "ark",
			status:    400,
			body:      `{"error":{"code":"InvalidParameter.TotalTokens","message":"Total tokens of image and text exceed max message tokens","type":"BadRequest","request_id":"trace-2b"}}`,
			wantCW:    true,
			wantLimit: 0,
		},
		{
			name:      "zhipuai_400_code_1261",
			provider:  "zhipuai",
			status:    400,
			body:      `{"error":{"code":"1261","message":"Prompt 过长，最大上下文长度为 128000","request_id":"trace-3"}}`,
			wantCW:    true,
			wantLimit: 128000,
		},
		{
			name:      "zhipuai_400_model_context_window_exceeded",
			provider:  "zhipuai",
			status:    400,
			body:      `{"error":{"code":"model_context_window_exceeded","message":"context window exceeded","request_id":"trace-4"}}`,
			wantCW:    true,
			wantLimit: 0,
		},
		{
			name:      "openrouter_400_endpoint_context_length",
			provider:  "openrouter",
			status:    400,
			body:      `{"error":{"code":400,"message":"This endpoint's maximum context length is 262144 tokens. However, you requested about 280000 tokens.","metadata":{"error_type":"context_length_exceeded","provider_name":"xai"}}}`,
			wantCW:    true,
			wantLimit: 262144,
		},
		{
			name:      "openrouter_400_provider_returned_error_with_metadata_raw",
			provider:  "openrouter",
			status:    400,
			body:      `{"error":{"code":400,"message":"Provider returned error","metadata":{"raw":"This endpoint's maximum context length is 262144 tokens."}}}`,
			wantCW:    true,
			wantLimit: 262144,
		},
		{
			name:      "openrouter_413_without_body_code",
			provider:  "openrouter",
			status:    413,
			body:      `{"error":{"message":"This endpoint's maximum context length is 1000000 tokens."}}`,
			wantCW:    true,
			wantLimit: 1000000,
		},
		{
			name:      "openrouter_400_unrelated",
			provider:  "openrouter",
			status:    400,
			body:      `{"error":{"code":400,"message":"invalid top_p parameter","metadata":{"error_type":"invalid_request"}}}`,
			wantCW:    false,
			wantLimit: 0,
		},
	}

	for _, tc := range fixtures {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/stream=%t", tc.name, stream), func(t *testing.T) {
				t.Parallel()

				synctest.Test(t, func(t *testing.T) {
					model := policyModel(t, tc.provider, tc.status, tc.body, false, false)
					_, err := consumePolicyModel(t, model, stream)
					assertContextWindowCase(t, err, tc.wantCW, tc.wantLimit)
				})
			})
		}
	}
}
