package loom_test

import (
	"errors"
	"testing"

	"github.com/loomagent/loom"
)

func TestParseContextWindowLimit(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		msg  string
		want uint64
	}{
		{
			name: "openai_deepseek_standard",
			msg:  "This model's maximum context length is 131072 tokens. However, your messages resulted in 145000 tokens.",
			want: 131072,
		},
		{
			name: "openrouter_endpoint_limit",
			msg:  "This endpoint's maximum context length is 262144 tokens. However, you requested about 280000 tokens.",
			want: 262144,
		},
		{
			name: "ark_comma_formatted",
			msg:  "The request input length exceeds the model's maximum context length of 1,000,000 tokens.",
			want: 1000000,
		},
		{
			name: "context_length_exceeded_underscore_limit_of",
			msg:  "context_length_exceeded: exceeds the limit of 200000 tokens",
			want: 200000,
		},
		{
			name: "anthropic_prompt_too_long",
			msg:  "prompt is too long: 210500 tokens > 200000 maximum",
			want: 200000,
		},
		{
			name: "zhipu_chinese_limit",
			msg:  "Prompt 过长，当前模型最大上下文长度为 128000",
			want: 128000,
		},
		{
			name: "chinese_cannot_exceed_input",
			msg:  "输入长度不能超过 65536 tokens",
			want: 65536,
		},
		{
			name: "unrelated_output_max_tokens_rejected",
			msg:  "输出不能超过 8192 tokens",
			want: 0,
		},
		{
			name: "no_numeric_limit",
			msg:  "Please reduce the length of the messages.",
			want: 0,
		},
		{
			name: "unrelated_error_number",
			msg:  "HTTP 400 invalid temperature 4096",
			want: 0,
		},
		{
			name: "too_small_number_rejected",
			msg:  "maximum context length is 512 tokens",
			want: 0,
		},
		{
			name: "empty",
			msg:  "",
			want: 0,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := loom.ParseContextWindowLimit(tc.msg); got != tc.want {
				t.Fatalf("ParseContextWindowLimit(%q) = %d, want %d", tc.msg, got, tc.want)
			}
		})
	}
}

func TestContextWindowExceededErrorChainAndClass(t *testing.T) {
	t.Parallel()

	root := errors.New("upstream 400")
	wrapped := loom.WrapContextWindowExceeded(root, 131072)

	if !errors.Is(wrapped, loom.ErrContextWindowExceeded) {
		t.Fatalf("expected errors.Is ErrContextWindowExceeded, got %v", wrapped)
	}
	if !errors.Is(wrapped, root) {
		t.Fatalf("expected Unwrap to preserve root cause")
	}
	cw, ok := loom.ContextWindowExceededOf(wrapped)
	if !ok || cw.ReportedLimit != 131072 {
		t.Fatalf("ContextWindowExceededOf = (%+v, %v), want limit 131072", cw, ok)
	}
	if class, hasClass := loom.ErrorClassOf(wrapped); !hasClass || class != loom.ErrorClassPermanent {
		t.Fatalf("ErrorClassOf = (%v, %v), want Permanent", class, hasClass)
	}

	// Re-wrapping upgrades a zero ReportedLimit without losing the cause.
	noLimit := loom.WrapContextWindowExceeded(root, 0)
	upgraded := loom.WrapContextWindowExceeded(noLimit, 200000)
	cw2, ok := loom.ContextWindowExceededOf(upgraded)
	if !ok || cw2.ReportedLimit != 200000 || !errors.Is(upgraded, root) {
		t.Fatalf("upgraded wrapper = (%+v, %v)", cw2, ok)
	}
}
