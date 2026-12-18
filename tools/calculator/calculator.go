// Package calculator provides a sandboxed exact rational arithmetic tool.
//
// Deprecated: prefer [github.com/loomagent/loom/tools/calc] for the full
// exact arithmetic, unit conversion, and calendar date math tool suite.
package calculator

import (
	"context"
	jsonv2 "encoding/json/v2"
	"fmt"
	"strings"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"

	"github.com/loomagent/loom"
	"github.com/loomagent/loom/calc"
)

// ToolName is the name exposed to models.
const ToolName = "calculator"

type response struct {
	Expression string `json:"expression"`
	Result     string `json:"result"`
}

// DefaultTimeout is the calculator's per-call limit unless [WithTimeout] sets
// another. Evaluation is local and normally takes microseconds; the limit only
// bounds pathological expressions.
const DefaultTimeout = 10 * time.Second

// Option configures [New].
type Option func(*config)

type config struct {
	timeout time.Duration
}

// WithTimeout overrides [DefaultTimeout]. It panics when timeout is not positive.
func WithTimeout(timeout time.Duration) Option {
	if timeout <= 0 {
		panic(fmt.Sprintf("calculator: timeout must be positive, got %s", timeout))
	}
	return func(c *config) { c.timeout = timeout }
}

// New constructs a calculator Loom tool backed by [calc.Evaluate].
func New(opts ...Option) *loom.Tool {
	cfg := config{timeout: DefaultTimeout}
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	description := "Evaluate a mathematical expression using exact rational arithmetic. Supports + - * / % ^ (or **), parentheses, decimals, 1e9, 0x/0b/0o literals, 1_000, and abs, floor, ceil, round, trunc, min, max, gcd, lcm, fact."
	expression := loom.String("expression").
		Required().
		MinLen(1).
		MaxLen(calc.MaxInputBytes).
		NotBlank().
		Example("(2 + 3) * 4").
		Desc("Mathematical expression, e.g. '(2 + 3) * 4', '0.1 + 0.2', or '2^8'.")
	contract := loom.MustArgsContract(ToolName, expression)
	return loom.NewArgsTool(contract, description, cfg.timeout, func(ctx context.Context, args loom.Args) (string, error) {
		return invoke(ctx, expression.Get(args))
	})
}

func invoke(ctx context.Context, rawExpression string) (string, error) {
	ctx, span := otel.Tracer("github.com/loomagent/loom/tools/calculator").Start(ctx, "calculator.evaluate")
	defer span.End()

	expression := strings.TrimSpace(rawExpression)
	span.SetAttributes(attribute.String("calculator.expression", expression))

	result, err := Evaluate(ctx, expression)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return "", err
	}
	span.SetAttributes(attribute.String("calculator.result", result))

	out, err := jsonv2.Marshal(response{Expression: expression, Result: result})
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return "", fmt.Errorf("calculator: marshal result: %w", err)
	}
	span.SetStatus(codes.Ok, "")
	return string(out), nil
}

// Evaluate evaluates expression using exact rational arithmetic and returns the
// formatted decimal result. Evaluation stops promptly when ctx ends.
func Evaluate(ctx context.Context, expression string) (string, error) {
	res, err := calc.Evaluate(ctx, expression, calc.DefaultPlaces)
	if err != nil {
		return "", fmt.Errorf("calculator: evaluate: %w", err)
	}
	return res.Decimal, nil
}
