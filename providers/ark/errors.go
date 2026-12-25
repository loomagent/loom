package ark

import (
	"errors"
	"fmt"
	"net/http"
	"strings"

	arkmodel "github.com/volcengine/volcengine-go-sdk/service/arkruntime/model"

	"github.com/loomagent/loom"
	"github.com/loomagent/loom/providers/internal/openaicompat"
)

// Ark's business code is authoritative; a phrase in Message is not. A dot
// separates policy subcategories, so similarly named parameter errors cannot
// match. HTTPStatusCode is absent (zero) on the SDK's in-stream APIError.
func normalizeError(err error) error {
	if err == nil || errors.Is(err, loom.ErrSensitiveContentRisk) || errors.Is(err, loom.ErrContextWindowExceeded) {
		return err
	}
	e, ok := errors.AsType[*arkmodel.APIError](err)
	if !ok {
		return err
	}
	if e.HTTPStatusCode == http.StatusRequestEntityTooLarge {
		return loom.WrapContextWindowExceeded(err, loom.ParseContextWindowLimit(e.Message))
	}
	if e.HTTPStatusCode != 0 && e.HTTPStatusCode != http.StatusBadRequest {
		return err
	}
	base, suffix, hasSuffix := strings.Cut(e.Code, ".")
	if hasSuffix && strings.TrimSpace(suffix) == "" {
		return err
	}
	switch base {
	case "SensitiveContentDetected", "InputTextSensitiveContentDetected", "OutputTextSensitiveContentDetected",
		"InputImageSensitiveContentDetected", "OutputImageSensitiveContentDetected",
		"InputVideoSensitiveContentDetected", "OutputVideoSensitiveContentDetected",
		"InputAudioSensitiveContentDetected", "OutputAudioSensitiveContentDetected",
		"InputTextRiskDetection", "OutputTextRiskDetection", "InputImageRiskDetection", "OutputImageRiskDetection":
		return fmt.Errorf("%w: %w", loom.ErrSensitiveContentRisk, err)
	case "ContextLengthExceeded", "ModelContextWindowExceeded", "InputTooLong", "InputTextTooLong":
		return loom.WrapContextWindowExceeded(err, loom.ParseContextWindowLimit(e.Message))
	case "InvalidParameter", "InvalidParameterValue", "InvalidRequest", "":
		if hasSuffix && (suffix == "TotalTokens" || suffix == "ContextLengthExceeded" || suffix == "InputTooLong") {
			return loom.WrapContextWindowExceeded(err, loom.ParseContextWindowLimit(e.Message))
		}
		if openaicompat.IsContextWindowMessage(e.Message) {
			return loom.WrapContextWindowExceeded(err, loom.ParseContextWindowLimit(e.Message))
		}
		return err
	default:
		return err
	}
}
