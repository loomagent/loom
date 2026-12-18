// Package calc provides Loom tools for exact rational arithmetic, unit
// conversion, and real-calendar date math backed by [github.com/loomagent/loom/calc].
package calc

import (
	"context"
	jsonv2 "encoding/json/v2"
	"fmt"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"github.com/loomagent/loom"
	core "github.com/loomagent/loom/calc"
)

// Tool names exposed to models.
const (
	ToolNameEval    = "calc_eval"
	ToolNameConvert = "calc_convert"
	ToolNameDate    = "calc_date"
)

// DefaultTimeout is each calc tool's per-call limit unless [WithTimeout] sets
// another. Evaluation is local and normally takes microseconds; the limit only
// bounds pathological inputs.
const DefaultTimeout = 10 * time.Second

const tracerName = "github.com/loomagent/loom/tools/calc"

// Option configures [NewEval], [NewConvert], [NewDate], and [NewAll].
type Option func(*config)

type config struct {
	timeout         time.Duration
	clock           func() time.Time
	defaultLocation *time.Location
}

// WithTimeout overrides [DefaultTimeout]. It panics when timeout is not positive.
func WithTimeout(timeout time.Duration) Option {
	if timeout <= 0 {
		panic(fmt.Sprintf("calc: timeout must be positive, got %s", timeout))
	}
	return func(c *config) { c.timeout = timeout }
}

// WithClock overrides the clock used by [NewDate] when date is omitted or "now".
func WithClock(clock func() time.Time) Option {
	return func(c *config) { c.clock = clock }
}

// WithDefaultLocation sets the fallback timezone used by [NewDate] when timeZone
// is omitted. Nil defaults to UTC.
func WithDefaultLocation(loc *time.Location) Option {
	return func(c *config) { c.defaultLocation = loc }
}

func resolveConfig(opts []Option) config {
	cfg := config{
		timeout:         DefaultTimeout,
		clock:           time.Now,
		defaultLocation: time.UTC,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	if cfg.clock == nil {
		cfg.clock = time.Now
	}
	return cfg
}

// NewAll constructs all three calc tools (calc_eval, calc_convert, calc_date).
func NewAll(opts ...Option) []*loom.Tool {
	return []*loom.Tool{
		NewEval(opts...),
		NewConvert(opts...),
		NewDate(opts...),
	}
}

// NewEval constructs the exact rational arithmetic tool (calc_eval).
func NewEval(opts ...Option) *loom.Tool {
	cfg := resolveConfig(opts)
	description := "Evaluate an arithmetic expression exactly in rational numbers (no floating point): 0.1+0.2 is 3/10, 2^64 is exact. Supports + - * / % ^ (or **), parentheses, decimals, 1e9, 0x/0b/0o literals, 1_000, and abs, floor, ceil, round, trunc, min, max, gcd, lcm, fact."
	expression := loom.String("expression").
		Required().
		MinLen(1).
		MaxLen(core.MaxInputBytes).
		NotBlank().
		Example("(17.5 * 3 - 2) / 7").
		Desc("Arithmetic expression to evaluate, e.g. '(2 + 3) * 4', '2^100', or 'gcd(1071, 462)'.")
	places := loom.Uint("places").
		Max(core.MaxPlaces).
		Desc("Decimal places to format (default 20, max 1000).")
	contract := loom.MustArgsContract(ToolNameEval, expression, places)
	return loom.NewArgsTool(contract, description, cfg.timeout, func(ctx context.Context, args loom.Args) (string, error) {
		return invokeEval(ctx, expression.Get(args), readPlaces(places, args))
	})
}

// NewConvert constructs the exact unit conversion tool (calc_convert).
func NewConvert(opts ...Option) *loom.Tool {
	cfg := resolveConfig(opts)
	description := "Convert a quantity between units exactly. Data: bit B kB MB GB TB (1000s), KiB MiB GiB TiB (1024s), kb Mb Gb. Time: ns us ms s min h d wk. Length: nm um mm cm m km in ft yd mi nmi. CSS: px pt pc. Mass: mg g kg t oz lb. Angle: deg turn grad. Temperature: C F K. Value may be an expression."
	value := loom.String("value").
		Required().
		MinLen(1).
		MaxLen(core.MaxInputBytes).
		NotBlank().
		Example("1.5").
		Desc("Numeric value or arithmetic expression, e.g. '1.5' or '3 * 1024'.")
	from := loom.String("from").
		Required().
		MinLen(1).
		NotBlank().
		Example("GiB").
		Desc("Source unit symbol, e.g. 'GiB'.")
	to := loom.String("to").
		Required().
		MinLen(1).
		NotBlank().
		Example("MB").
		Desc("Target unit symbol, e.g. 'MB'.")
	places := loom.Uint("places").
		Max(core.MaxPlaces).
		Desc("Decimal places to format (default 20, max 1000).")
	contract := loom.MustArgsContract(ToolNameConvert, value, from, to, places)
	return loom.NewArgsTool(contract, description, cfg.timeout, func(ctx context.Context, args loom.Args) (string, error) {
		return invokeConvert(ctx, value.Get(args), from.Get(args), to.Get(args), readPlaces(places, args))
	})
}

// NewDate constructs the calendar and timezone date math tool (calc_date).
func NewDate(opts ...Option) *loom.Tool {
	cfg := resolveConfig(opts)
	description := "Perform calendar and timezone-aware date math. Accepts ISO 8601, unix seconds or milliseconds, or 'now'; optionally adds a duration (e.g. '3d 4h', '-90m', '1y 2mo', 'P1DT2H') with end-of-month clamping and wall-clock DST handling; optionally computes the elapsed and calendar difference to a second date."
	date := loom.String("date").
		Desc("Base date: ISO 8601, unix seconds/ms, or 'now' (default).")
	add := loom.String("add").
		Desc("Optional duration to add, e.g. '3d 4h', '-2w', '1y 2mo', or 'P1M'.")
	to := loom.String("to").
		Desc("Optional second date; computes elapsed and calendar difference from date (after add) to it.")
	timeZone := loom.String("timeZone").
		Desc("Optional IANA timezone, e.g. 'Asia/Shanghai' or 'Europe/Berlin'. Defaults to UTC.")
	contract := loom.MustArgsContract(ToolNameDate, date, add, to, timeZone)
	return loom.NewArgsTool(contract, description, cfg.timeout, func(ctx context.Context, args loom.Args) (string, error) {
		return invokeDate(ctx, core.DateInput{
			Date:            date.Get(args),
			Add:             add.Get(args),
			To:              to.Get(args),
			TimeZone:        timeZone.Get(args),
			Now:             cfg.clock(),
			DefaultLocation: cfg.defaultLocation,
		})
	})
}

func readPlaces(arg *loom.UintArg, args loom.Args) int {
	if !arg.Present(args) {
		return core.DefaultPlaces
	}
	v := arg.Get(args)
	if v > core.MaxPlaces {
		return core.MaxPlaces + 1
	}
	return int(v)
}

func invokeEval(ctx context.Context, expression string, places int) (string, error) {
	ctx, span := otel.Tracer(tracerName).Start(ctx, "calc.eval")
	defer span.End()
	span.SetAttributes(attribute.String("calc.expression", expression))

	res, err := core.Evaluate(ctx, expression, places)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return "", fmt.Errorf("calc_eval: %w", err)
	}
	span.SetAttributes(attribute.String("calc.decimal", res.Decimal))
	return marshalResult(span, "calc_eval", res)
}

func invokeConvert(ctx context.Context, value, from, to string, places int) (string, error) {
	ctx, span := otel.Tracer(tracerName).Start(ctx, "calc.convert")
	defer span.End()
	span.SetAttributes(
		attribute.String("calc.from", from),
		attribute.String("calc.to", to),
	)

	res, err := core.Convert(ctx, value, from, to, places)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return "", fmt.Errorf("calc_convert: %w", err)
	}
	span.SetAttributes(attribute.String("calc.decimal", res.Decimal))
	return marshalResult(span, "calc_convert", res)
}

func invokeDate(ctx context.Context, input core.DateInput) (string, error) {
	ctx, span := otel.Tracer(tracerName).Start(ctx, "calc.date")
	defer span.End()

	res, err := core.ComputeDate(ctx, input)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return "", fmt.Errorf("calc_date: %w", err)
	}
	span.SetAttributes(attribute.String("calc.iso", res.ISO))
	return marshalResult(span, "calc_date", res)
}

func marshalResult(span trace.Span, toolName string, value any) (string, error) {
	out, err := jsonv2.Marshal(value)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return "", fmt.Errorf("%s: marshal result: %w", toolName, err)
	}
	span.SetStatus(codes.Ok, "")
	return string(out), nil
}
