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
		"(2 + 3) * 4": "20",
		"0.1 + 0.2":   "0.3",
		"2^8":         "256",
		"2 ** 10":     "1024",
		"1 / 2":       "0.5",
		"abs(-3)":     "3",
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

type toolResponse struct {
	Expression string `json:"expression"`
	Result     string `json:"result"`
}

func TestTool(t *testing.T) {
	t.Parallel()

	tool := calculator.New()
	out, err := tool.Invoke(t.Context(), `{"expression":"  2^10  "}`)
	if err != nil {
		t.Fatal(err)
	}
	var got toolResponse
	if unmarshalErr := jsonv2.Unmarshal([]byte(out), &got); unmarshalErr != nil {
		t.Fatal(unmarshalErr)
	}
	if got.Expression != "2^10" || got.Result != "1024" {
		t.Fatalf("response = %+v", got)
	}
}

func TestEvaluateRefusesUnsupportedExpressions(t *testing.T) {
	t.Parallel()

	refused := map[string]string{
		"syntax error":   "2 +",
		"unknown name":   "definitely_not_defined",
		"assignment":     "x = 1",
		"division zero":  "1 / 0",
		"fractional pow": "2 ^ 0.5",
	}
	for name, expression := range refused {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			if got, err := calculator.Evaluate(t.Context(), expression); err == nil {
				t.Fatalf("Evaluate(%q) = %q, want refusal", expression, got)
			}
		})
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

func TestEvaluateStopsWhenTheContextEnds(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := calculator.Evaluate(ctx, "fact(5000)")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}
