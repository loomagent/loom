// Package gettime provides a current-time tool with a fixed Beijing timezone.
package gettime

import (
	"context"
	jsonv2 "encoding/json/v2"
	"fmt"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"

	"github.com/loomagent/loom"
)

// ToolName is the name exposed to models.
const ToolName = "get_time"

// Response is the JSON result returned by the tool.
type Response struct {
	UTCTime      string `json:"utcTime"`
	LocalTime    string `json:"localTime"`
	Timezone     string `json:"timezone"`
	LocalWeekday string `json:"localWeekday"`
}

// DefaultTimeout is the tool's per-call limit unless [WithTimeout] sets another.
// Reading the clock is local and instant; the limit exists because every Loom
// tool declares one.
const DefaultTimeout = 10 * time.Second

// Option configures [New].
type Option func(*config)

type config struct {
	timeout time.Duration
}

// WithTimeout overrides [DefaultTimeout]. It panics when timeout is not positive.
func WithTimeout(timeout time.Duration) Option {
	if timeout <= 0 {
		panic(fmt.Sprintf("gettime: timeout must be positive, got %s", timeout))
	}
	return func(c *config) { c.timeout = timeout }
}

// New constructs a time tool fixed to Asia/Shanghai (UTC+08:00). The tool has
// no arguments so a model cannot silently change the application's timezone.
func New(opts ...Option) *loom.Tool {
	cfg := config{timeout: DefaultTimeout}
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	description := "Get the current date and time. Local time is fixed to Asia/Shanghai (UTC+08:00). Returns UTC and local time in ISO 8601 format plus the weekday in English and Chinese."
	contract := loom.MustArgsContract(ToolName)
	return loom.NewArgsTool(contract, description, cfg.timeout, func(ctx context.Context, _ loom.Args) (string, error) {
		return invoke(ctx)
	})
}

func invoke(ctx context.Context) (string, error) {
	_, span := otel.Tracer("github.com/loomagent/loom/tools/gettime").Start(ctx, "get_time.now")
	defer span.End()

	response := At(time.Now())
	out, err := jsonv2.Marshal(response)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return "", fmt.Errorf("gettime: marshal result: %w", err)
	}
	span.SetStatus(codes.Ok, "")
	return string(out), nil
}

// At formats a point in time using the tool's fixed Beijing timezone. It is
// exported for deterministic rendering and tests; New always uses [time.Now].
func At(now time.Time) Response {
	localTime := now.In(beijing())
	weekday := localTime.Weekday()
	return Response{
		UTCTime:      now.UTC().Format(time.RFC3339),
		LocalTime:    localTime.Format(time.RFC3339),
		Timezone:     "Asia/Shanghai",
		LocalWeekday: fmt.Sprintf("%s (%s)", weekday.String(), weekdayCN(weekday)),
	}
}

func beijing() *time.Location { return time.FixedZone("Asia/Shanghai", 8*60*60) }

func weekdayCN(weekday time.Weekday) string {
	switch weekday {
	case time.Sunday:
		return "星期日"
	case time.Monday:
		return "星期一"
	case time.Tuesday:
		return "星期二"
	case time.Wednesday:
		return "星期三"
	case time.Thursday:
		return "星期四"
	case time.Friday:
		return "星期五"
	case time.Saturday:
		return "星期六"
	default:
		return ""
	}
}
