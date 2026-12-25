package loom

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

const (
	minParsedContextWindow uint64 = 1024
	maxParsedContextWindow uint64 = 100_000_000
)

// ContextWindowExceededError wraps a provider error indicating the request
// exceeded the model's context window. ReportedLimit carries the token limit
// explicitly named by the provider error response, or 0 when the provider did
// not report a numeric ceiling.
type ContextWindowExceededError struct {
	ReportedLimit uint64
	Cause         error
}

// Error returns a diagnostic string preserving the underlying provider error.
func (e *ContextWindowExceededError) Error() string {
	if e == nil {
		return ErrContextWindowExceeded.Error()
	}
	if e.Cause != nil {
		if e.ReportedLimit > 0 {
			return fmt.Sprintf("%s (reported_limit=%d): %v", ErrContextWindowExceeded.Error(), e.ReportedLimit, e.Cause)
		}
		return fmt.Sprintf("%s: %v", ErrContextWindowExceeded.Error(), e.Cause)
	}
	if e.ReportedLimit > 0 {
		return fmt.Sprintf("%s (reported_limit=%d)", ErrContextWindowExceeded.Error(), e.ReportedLimit)
	}
	return ErrContextWindowExceeded.Error()
}

// Unwrap preserves the underlying provider error chain.
func (e *ContextWindowExceededError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Cause
}

// Is matches [ErrContextWindowExceeded].
func (e *ContextWindowExceededError) Is(target error) bool {
	return target == ErrContextWindowExceeded
}

// WrapContextWindowExceeded wraps cause as a [*ContextWindowExceededError],
// preserving an existing wrapper if cause already carries one.
func WrapContextWindowExceeded(cause error, reportedLimit uint64) error {
	if cause == nil {
		return &ContextWindowExceededError{ReportedLimit: reportedLimit, Cause: nil}
	}
	if existing, ok := ContextWindowExceededOf(cause); ok {
		if existing.ReportedLimit == 0 && reportedLimit > 0 {
			return &ContextWindowExceededError{ReportedLimit: reportedLimit, Cause: cause}
		}
		return cause
	}
	return &ContextWindowExceededError{ReportedLimit: reportedLimit, Cause: cause}
}

// ContextWindowExceededOf extracts [*ContextWindowExceededError] from err.
func ContextWindowExceededOf(err error) (*ContextWindowExceededError, bool) {
	return errors.AsType[*ContextWindowExceededError](err)
}

var contextWindowLimitPatterns = []*regexp.Regexp{ //nolint:gochecknoglobals // read-only compiled context-window limit patterns
	// OpenAI / DeepSeek / OpenRouter / Ark:
	// "This model's maximum context length is 131072 tokens."
	regexp.MustCompile(`(?i)maximum\s+context\s+(?:length|window)\s*(?:is|of|:)?\s*(\d[\d,]*)\s*tokens?`),
	// "context length limit is 131072" / "max context length: 262144"
	regexp.MustCompile(`(?i)max(?:imum)?\s+context\s+(?:length|window|size)\s*(?:is|of|:)?\s*(\d[\d,]*)`),
	// "context_length_exceeded ... limit of 200000 tokens" / "exceeds the limit of 131072"
	regexp.MustCompile(`(?i)(?:context[\s_]+(?:length|window)(?:_exceeded)?|input\s+length|token\s+limit)[^.\n]{0,80}?(?:limit|max(?:imum)?)\s*(?:is|of|:)?\s*(\d[\d,]*)\s*tokens?`),
	// "prompt is too long: 210000 tokens > 200000 maximum"
	regexp.MustCompile(`(?i)(?:prompt|input|context|messages?)[^.\n]{0,40}>\s*(\d[\d,]*)\s*(?:maximum|max)\b`),
	// Chinese official messages: "最大上下文长度为 131072" / "上下文长度上限 128000"
	regexp.MustCompile(`(?:最大上下文长度|上下文长度上限|上下文窗口上限|最大输入长度)(?:为|是|:|：)?\s*(\d[\d,]*)`),
	// Anchored Chinese limit: "输入长度不能超过 131072 tokens" / "上下文不能超过 128000 tokens"
	regexp.MustCompile(`(?i)(?:上下文|输入|prompt)[^.\n。]{0,20}?(?:不超过|不能超过|超出上限)\s*(\d[\d,]*)\s*tokens?`),
}

// IsContextWindowErrorMessage reports whether an upstream 400/413 error message
// explicitly describes a context-window or input-token-length overflow (and not
// an unrelated output max_tokens parameter range error).
func IsContextWindowErrorMessage(message string) bool {
	if strings.TrimSpace(message) == "" {
		return false
	}
	lower := strings.ToLower(message)
	for _, needle := range []string{
		"context_length_exceeded",
		"context length exceeded",
		"maximum context length",
		"maximum context window",
		"context window exceeded",
		"context_window_exceeded",
		"model_context_window_exceeded",
		"prompt is too long",
		"input is too long",
		"request input length",
		"exceeds the model's maximum context",
		"exceeds the maximum context",
		"exceed max message tokens",
		"exceeds max message tokens",
		"exceed max input tokens",
		"exceeds max input tokens",
		"reduce the length of the messages",
		"最大上下文长度",
		"上下文长度上限",
		"上下文窗口上限",
		"上下文超长",
		"prompt 过长",
		"prompt过长",
	} {
		if strings.Contains(lower, needle) {
			return true
		}
	}
	return false
}

// ParseContextWindowLimit extracts an explicitly stated token window ceiling
// from a provider's error message. It returns 0 when no plausible limit is
// present rather than guessing from unrelated numbers.
func ParseContextWindowLimit(message string) uint64 {
	if strings.TrimSpace(message) == "" {
		return 0
	}
	for _, re := range contextWindowLimitPatterns {
		m := re.FindStringSubmatch(message)
		if len(m) < 2 {
			continue
		}
		digits := strings.ReplaceAll(m[1], ",", "")
		n, err := strconv.ParseUint(digits, 10, 64)
		if err != nil {
			continue
		}
		if n >= minParsedContextWindow && n <= maxParsedContextWindow {
			return n
		}
	}
	return 0
}
