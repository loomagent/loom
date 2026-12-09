package calculator_test

import (
	"context"
	jsonv2 "encoding/json/v2"
	"errors"
	"testing"
	"time"

	"github.com/loomagent/loom/tools/calculator"
)

func TestEvaluate(t *testing.T) {
	t.Parallel()

	tests := map[string]string{
		"(2 + 3) * 4":    "20",
		"math.sqrt(144)": "12.0",
		"math.pow(2, 8)": "256.0",
	}
	for expression, want := range tests {
		got, err := calculator.Evaluate(t.Context(), expression)
		if err != nil {
			t.Fatalf("Evaluate(%q): %v", expression, err)
		}
		if got != want {
			t.Fatalf("Evaluate(%q) = %q, want %q", expression, got, want)
		}
	}
}

// toolResponse is the JSON the tool returns to the model.
type toolResponse struct {
	Expression string `json:"expression"`
	Result     string `json:"result"`
}

func TestTool(t *testing.T) {
	t.Parallel()

	tool := calculator.New()
	out, err := tool.Invoke(t.Context(), `{"expression":"6 * 7"}`)
	if err != nil {
		t.Fatal(err)
	}
	var got toolResponse
	if unmarshalErr := jsonv2.Unmarshal([]byte(out), &got); unmarshalErr != nil {
		t.Fatal(unmarshalErr)
	}
	if got.Expression != "6 * 7" || got.Result != "42" {
		t.Fatalf("response = %+v", got)
	}
}

func TestToolRejectsEmptyExpression(t *testing.T) {
	t.Parallel()

	if _, err := calculator.New().Invoke(t.Context(), `{"expression":" "}`); err == nil {
		t.Fatal("expected error")
	}
}

// The expression comes from a model, so what the environment refuses matters as much as
// what it computes: statements, loops, definitions, loading, and recursion are all off.
func TestEvaluateRefusesWhatTheSandboxIsFor(t *testing.T) {
	t.Parallel()

	refused := map[string]string{
		"syntax error":       "2 +",
		"unknown name":       "definitely_not_defined",
		"assignment":         "x = 1",
		"while loop":         "while True:\n  pass",
		"for loop":           "for x in [1]:\n  pass",
		"function":           "def f():\n  return 1",
		"load":               `load("other", "thing")`,
		"recursion":          "def f(n):\n  return f(n - 1)\nf(1)",
		"attribute escape":   "math.sqrt.__class__",
		"chained comparison": "1 < 2 < 3",
		// Starlark has no ** operator; a model that writes it is told so, and math.pow is
		// the way. The tool documents Starlark syntax for exactly this reason.
		"python power operator": "2 ** 3",
	}
	for name, expression := range refused {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			if got, err := calculator.Evaluate(t.Context(), expression); err == nil {
				t.Fatalf("Evaluate(%q) = %q, want a refusal", expression, got)
			}
		})
	}
}

// Whatever it does compute comes back in its Starlark spelling, which is what the model
// reads next.
func TestEvaluateReturnsStarlarkValues(t *testing.T) {
	t.Parallel()

	for expression, want := range map[string]string{
		"1 / 2":            "0.5",
		"math.pow(2, 10)":  "1024.0",
		"'text'":           `"text"`,
		"[1, 2]":           "[1, 2]",
		"True":             "True",
		"math.pi > 3":      "True",
		"abs(-3)":          "3",
		"1 if True else 2": "1",
		// A function value is a value: the environment allows defining one and only
		// forbids recursion, so calling it is an ordinary call.
		"(lambda x: x)(1)": "1",
	} {
		got, err := calculator.Evaluate(t.Context(), expression)
		if err != nil {
			t.Fatalf("Evaluate(%q): %v", expression, err)
		}
		if got != want {
			t.Errorf("Evaluate(%q) = %q, want %q", expression, got, want)
		}
	}
}

// The tool reports the expression as the caller wrote it, without the padding, and a
// failure reaches the caller as an error rather than as a result.
func TestToolTrimsTheExpressionAndReportsFailures(t *testing.T) {
	t.Parallel()

	tool := calculator.New()
	out, err := tool.Invoke(t.Context(), `{"expression":"  math.pow(2, 10)  "}`)
	if err != nil {
		t.Fatal(err)
	}
	var got toolResponse
	if unmarshalErr := jsonv2.Unmarshal([]byte(out), &got); unmarshalErr != nil {
		t.Fatal(unmarshalErr)
	}
	if got.Expression != "math.pow(2, 10)" || got.Result != "1024.0" {
		t.Fatalf("response = %+v", got)
	}

	if _, invokeErr := tool.Invoke(t.Context(), `{"expression":"2 +"}`); invokeErr == nil {
		t.Fatal("a broken expression must fail")
	}
}

// The tool a model sees: its name, its description, and the argument contract behind it.
func TestToolMetadata(t *testing.T) {
	t.Parallel()

	info := calculator.New().Info()
	if info.Name != calculator.ToolName || info.Description == "" {
		t.Fatalf("info = %+v", info)
	}
	if info.Parameters == nil || info.Parameters.Properties["expression"] == nil {
		t.Fatalf("parameters = %+v", info.Parameters)
	}
}

func TestToolTimeoutDefaultsAndOverrides(t *testing.T) {
	t.Parallel()

	if got := calculator.New().Timeout(); got != calculator.DefaultTimeout {
		t.Fatalf("default timeout = %s, want %s", got, calculator.DefaultTimeout)
	}
	if got := calculator.New(calculator.WithTimeout(3 * time.Second)).Timeout(); got != 3*time.Second {
		t.Fatalf("overridden timeout = %s, want 3s", got)
	}
	defer func() {
		if recover() == nil {
			t.Fatal("WithTimeout(0) did not panic")
		}
	}()
	calculator.WithTimeout(0)
}

// The per-call limit only works for a tool that honors ctx, so evaluation must stop
// once ctx ends, even inside a long comprehension.
func TestEvaluateStopsWhenTheContextEnds(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := calculator.Evaluate(ctx, "len([x for x in range(100000000)])")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want the context's cancellation", err)
	}
}
