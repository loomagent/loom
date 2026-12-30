package responses

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/openai/openai-go/v4"

	"github.com/loomagent/loom"
)

type classifier struct{}

var (
	_ loom.ErrorClassifier              = classifier{}
	_ loom.RetryAfterClassifier         = classifier{}
	_ loom.ServiceUnavailableClassifier = classifier{}
)

func (classifier) ClassifyError(err error) loom.ErrorClass {
	if err == nil {
		return loom.ErrorClassUnknown
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return loom.ErrorClassPermanent
	}
	if errors.Is(err, loom.ErrSensitiveContentRisk) {
		return loom.ErrorClassPermanent
	}
	if apiErr, ok := errors.AsType[*openai.Error](err); ok {
		switch apiErr.StatusCode {
		case http.StatusTooManyRequests:
			return loom.ErrorClassRateLimit
		case http.StatusBadRequest, http.StatusUnauthorized, http.StatusPaymentRequired,
			http.StatusForbidden, http.StatusNotFound:
			return loom.ErrorClassPermanent
		}
		if apiErr.StatusCode >= http.StatusInternalServerError {
			return loom.ErrorClassTransient
		}
		if apiErr.StatusCode >= http.StatusBadRequest {
			return loom.ErrorClassPermanent
		}
	}
	return loom.ErrorClassTransient
}

func (classifier) RetryAfter(err error) time.Duration {
	apiErr, ok := errors.AsType[*openai.Error](err)
	if !ok || apiErr.Response == nil {
		return 0
	}
	value := strings.TrimSpace(apiErr.Response.Header.Get("Retry-After"))
	if value == "" {
		return 0
	}
	if seconds, parseErr := strconv.ParseInt(value, 10, 64); parseErr == nil {
		return max(time.Duration(0), time.Duration(seconds)*time.Second)
	}
	when, parseErr := http.ParseTime(value)
	if parseErr != nil {
		return 0
	}
	return max(time.Duration(0), time.Until(when))
}

func (classifier) IsServiceUnavailable(err error) bool {
	apiErr, ok := errors.AsType[*openai.Error](err)
	return ok && apiErr.StatusCode == http.StatusServiceUnavailable
}
