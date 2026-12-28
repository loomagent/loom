package calc_test

import (
	"context"
	jsonv2 "encoding/json/v2"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/loomagent/loom/calc"
)

func TestEvaluateExactArithmetic(t *testing.T) {
	t.Parallel()

	cases := []struct {
		expr    string
		places  int
		exact   string
		decimal string
		rounded bool
	}{
		{expr: "0.1 + 0.2", places: 20, exact: "3/10", decimal: "0.3", rounded: false},
		{expr: "(2 + 3) * 4", places: 20, exact: "20", decimal: "20", rounded: false},
		{expr: "1 / 2", places: 20, exact: "1/2", decimal: "0.5", rounded: false},
		{expr: "1 / 3", places: 6, exact: "1/3", decimal: "0.333333", rounded: true},
		{expr: "2 / 3", places: 4, exact: "2/3", decimal: "0.6667", rounded: true},
		{expr: "-2^2", places: 20, exact: "-4", decimal: "-4", rounded: false},
		{expr: "(-2)^2", places: 20, exact: "4", decimal: "4", rounded: false},
		{expr: "2^3^2", places: 20, exact: "512", decimal: "512", rounded: false},
		{expr: "2 ** 10", places: 20, exact: "1024", decimal: "1024", rounded: false},
		{expr: "2^-3", places: 20, exact: "1/8", decimal: "0.125", rounded: false},
		{expr: "0^0", places: 20, exact: "1", decimal: "1", rounded: false},
		{expr: "10 % 3", places: 20, exact: "1", decimal: "1", rounded: false},
		{expr: "-7.5 % 2", places: 20, exact: "-3/2", decimal: "-1.5", rounded: false},
		{expr: "1_000_000 + 2_500.50", places: 20, exact: "2005001/2", decimal: "1002500.5", rounded: false},
		{expr: "1e9 + 0.5", places: 20, exact: "2000000001/2", decimal: "1000000000.5", rounded: false},
		{expr: "0x1F + 0b1010 + 0o17", places: 20, exact: "56", decimal: "56", rounded: false},
		{expr: ".5 + .25", places: 20, exact: "3/4", decimal: "0.75", rounded: false},
		{expr: "abs(-7/2)", places: 20, exact: "7/2", decimal: "3.5", rounded: false},
		{expr: "floor(-1.2)", places: 20, exact: "-2", decimal: "-2", rounded: false},
		{expr: "ceil(-1.2)", places: 20, exact: "-1", decimal: "-1", rounded: false},
		{expr: "trunc(-1.8)", places: 20, exact: "-1", decimal: "-1", rounded: false},
		{expr: "round(2.5)", places: 20, exact: "3", decimal: "3", rounded: false},
		{expr: "round(-2.5)", places: 20, exact: "-3", decimal: "-3", rounded: false},
		{expr: "min(3, -1, 2/3)", places: 20, exact: "-1", decimal: "-1", rounded: false},
		{expr: "max(3, -1, 10/3)", places: 20, exact: "10/3", decimal: "3.33333333333333333333", rounded: true},
		{expr: "gcd(1071, 462)", places: 20, exact: "21", decimal: "21", rounded: false},
		{expr: "lcm(12, 18, 20)", places: 20, exact: "180", decimal: "180", rounded: false},
		{expr: "lcm(0, 5)", places: 20, exact: "0", decimal: "0", rounded: false},
		{expr: "fact(0) + fact(5)", places: 20, exact: "121", decimal: "121", rounded: false},
		{expr: "-0.0001", places: 2, exact: "-1/10000", decimal: "0", rounded: true},
	}

	for _, tc := range cases {
		t.Run(tc.expr, func(t *testing.T) {
			t.Parallel()
			got, err := calc.Evaluate(t.Context(), tc.expr, tc.places)
			if err != nil {
				t.Fatalf("Evaluate(%q): %v", tc.expr, err)
			}
			if got.Exact != tc.exact || got.Decimal != tc.decimal || got.Rounded != tc.rounded {
				t.Fatalf("Evaluate(%q) = %+v, want exact=%q decimal=%q rounded=%v", tc.expr, got, tc.exact, tc.decimal, tc.rounded)
			}
		})
	}
}

func TestEvaluateRefusalsAndLimits(t *testing.T) {
	t.Parallel()

	refused := []struct {
		name    string
		expr    string
		places  int
		wantErr error
	}{
		{name: "empty", expr: "   ", places: 20, wantErr: calc.ErrSyntax},
		{name: "trailing op", expr: "2 +", places: 20, wantErr: calc.ErrSyntax},
		{name: "div by zero", expr: "1 / 0", places: 20, wantErr: calc.ErrDivisionByZero},
		{name: "mod by zero", expr: "5 % 0", places: 20, wantErr: calc.ErrDivisionByZero},
		{name: "zero neg pow", expr: "0 ^ -1", places: 20, wantErr: calc.ErrDivisionByZero},
		{name: "fractional pow", expr: "2 ^ 0.5", places: 20, wantErr: calc.ErrSyntax},
		{name: "unknown func", expr: "sqrt(4)", places: 20, wantErr: calc.ErrSyntax},
		{name: "unknown ident", expr: "pi", places: 20, wantErr: calc.ErrSyntax},
		{name: "assignment", expr: "x = 1", places: 20, wantErr: calc.ErrSyntax},
		{name: "gcd non int", expr: "gcd(1.5, 3)", places: 20, wantErr: calc.ErrSyntax},
		{name: "fact negative", expr: "fact(-1)", places: 20, wantErr: calc.ErrSyntax},
		{name: "fact too big", expr: "fact(5001)", places: 20, wantErr: calc.ErrLimitExceeded},
		{name: "power too big", expr: "2 ^ 100001", places: 20, wantErr: calc.ErrLimitExceeded},
		{name: "bit len blowup", expr: "1000000 ^ 100000", places: 20, wantErr: calc.ErrLimitExceeded},
		{name: "huge literal exp", expr: "1e99999", places: 20, wantErr: calc.ErrLimitExceeded},
		{name: "deep nesting", expr: strings.Repeat("(", 70) + "1" + strings.Repeat(")", 70), places: 20, wantErr: calc.ErrLimitExceeded},
		{name: "too long", expr: strings.Repeat("1+", 2100) + "1", places: 20, wantErr: calc.ErrLimitExceeded},
		{name: "places too big", expr: "1", places: 1001, wantErr: calc.ErrLimitExceeded},
		{name: "places negative", expr: "1", places: -1, wantErr: calc.ErrLimitExceeded},
	}

	for _, tc := range refused {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := calc.Evaluate(t.Context(), tc.expr, tc.places)
			if err == nil {
				t.Fatalf("Evaluate(%q) = %+v, want error %v", tc.expr, got, tc.wantErr)
			}
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("Evaluate(%q) err = %v, want %v", tc.expr, err, tc.wantErr)
			}
		})
	}
}

func TestEvaluateHonorsContextCancellation(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := calc.Evaluate(ctx, "fact(5000)", 20)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}

func TestConvert(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		value   string
		from    string
		to      string
		exact   string
		decimal string
	}{
		{name: "GiB to MB", value: "1", from: "GiB", to: "MB", exact: "16777216/15625", decimal: "1073.741824"},
		{name: "MB vs Mb", value: "1", from: "MB", to: "Mb", exact: "8", decimal: "8"},
		{name: "expr value", value: "3 * 1024", from: "KiB", to: "MiB", exact: "3", decimal: "3"},
		{name: "time", value: "1.5", from: "h", to: "min", exact: "90", decimal: "90"},
		{name: "length", value: "1", from: "in", to: "cm", exact: "127/50", decimal: "2.54"},
		{name: "css", value: "12", from: "pt", to: "px", exact: "16", decimal: "16"},
		{name: "mass", value: "1", from: "lb", to: "oz", exact: "16", decimal: "16"},
		{name: "angle", value: "0.25", from: "turn", to: "deg", exact: "90", decimal: "90"},
		{name: "C to F", value: "100", from: "C", to: "F", exact: "212", decimal: "212"},
		{name: "F to C", value: "32", from: "F", to: "C", exact: "0", decimal: "0"},
		{name: "C to K", value: "0", from: "C", to: "K", exact: "5463/20", decimal: "273.15"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := calc.Convert(t.Context(), tc.value, tc.from, tc.to, 20)
			if err != nil {
				t.Fatalf("Convert: %v", err)
			}
			if got.Exact != tc.exact || got.Decimal != tc.decimal || got.Unit != tc.to {
				t.Fatalf("Convert = %+v, want exact=%q decimal=%q unit=%q", got, tc.exact, tc.decimal, tc.to)
			}
		})
	}
}

func TestConvertRejectsInvalidOrMismatchedUnits(t *testing.T) {
	t.Parallel()

	if _, err := calc.Convert(t.Context(), "1", "kg", "km", 20); err == nil {
		t.Fatal("expected dimension mismatch error")
	}
	if _, err := calc.Convert(t.Context(), "1", "px", "m", 20); err == nil {
		t.Fatal("expected css vs length mismatch error")
	}
	if _, err := calc.Convert(t.Context(), "1", "furlong", "m", 20); err == nil {
		t.Fatal("expected unknown unit error")
	}
}

func TestComputeDateCalendarAndDST(t *testing.T) {
	t.Parallel()

	fixedNow := time.Date(2026, 10, 16, 1, 30, 0, 0, time.UTC)

	t.Run("jan 31 plus 1mo clamps to feb 28", func(t *testing.T) {
		t.Parallel()
		got, err := calc.ComputeDate(t.Context(), calc.DateInput{
			Date: "2026-01-31", Add: "1mo", To: "", TimeZone: "", Now: fixedNow, DefaultLocation: nil,
		})
		if err != nil {
			t.Fatal(err)
		}
		if got.ISO != "2026-02-28T00:00:00Z" {
			t.Fatalf("got %q, want 2026-02-28T00:00:00Z", got.ISO)
		}
	})

	t.Run("leap year jan 31 plus 1mo clamps to feb 29", func(t *testing.T) {
		t.Parallel()
		got, err := calc.ComputeDate(t.Context(), calc.DateInput{
			Date: "2024-01-31", Add: "P1M", To: "", TimeZone: "", Now: fixedNow, DefaultLocation: nil,
		})
		if err != nil {
			t.Fatal(err)
		}
		if got.ISO != "2024-02-29T00:00:00Z" {
			t.Fatalf("got %q, want 2024-02-29T00:00:00Z", got.ISO)
		}
	})

	t.Run("dst spring forward preserves wall clock day", func(t *testing.T) {
		t.Parallel()
		// America/New_York springs forward on 2026-03-08 02:00.
		got, err := calc.ComputeDate(t.Context(), calc.DateInput{
			Date: "2026-03-07T09:00", Add: "1d", To: "", TimeZone: "America/New_York", Now: fixedNow, DefaultLocation: nil,
		})
		if err != nil {
			t.Fatal(err)
		}
		if got.Local != "2026-03-08T09:00:00-04:00" {
			t.Fatalf("local = %q, want 2026-03-08T09:00:00-04:00", got.Local)
		}
	})
}

func TestComputeDateBetweenAndUnix(t *testing.T) {
	t.Parallel()

	fixedNow := time.Date(2026, 10, 16, 1, 30, 0, 0, time.UTC)

	t.Run("between and shanghai local formatting", func(t *testing.T) {
		t.Parallel()
		got, err := calc.ComputeDate(t.Context(), calc.DateInput{
			Date: "2026-10-16T09:30", Add: "", To: "2026-11-18T13:30", TimeZone: "Asia/Shanghai", Now: fixedNow, DefaultLocation: nil,
		})
		if err != nil {
			t.Fatal(err)
		}
		if got.Local != "2026-10-16T09:30:00+08:00" || got.Weekday != "Friday" || got.ISOWeek != "2026-W42" {
			t.Fatalf("unexpected snapshot: %+v", got)
		}
		if got.Between == nil || got.Between.Calendar != "1mo 2d 4h" {
			t.Fatalf("between = %+v, want calendar '1mo 2d 4h'", got.Between)
		}
	})

	t.Run("unix seconds and milliseconds", func(t *testing.T) {
		t.Parallel()
		sec, err := calc.ComputeDate(t.Context(), calc.DateInput{
			Date: "1792114200", Add: "", To: "", TimeZone: "", Now: fixedNow, DefaultLocation: nil,
		})
		if err != nil {
			t.Fatal(err)
		}
		ms, err := calc.ComputeDate(t.Context(), calc.DateInput{
			Date: "1792114200000", Add: "", To: "", TimeZone: "", Now: fixedNow, DefaultLocation: nil,
		})
		if err != nil {
			t.Fatal(err)
		}
		if sec.ISO != "2026-10-16T01:30:00Z" || ms.ISO != sec.ISO {
			t.Fatalf("sec=%q ms=%q", sec.ISO, ms.ISO)
		}
	})
}

func TestResultJSONOmitsFalseRounded(t *testing.T) {
	t.Parallel()

	exactEval, err := jsonv2.Marshal(calc.EvalResult{Expression: "0.1 + 0.2", Exact: "3/10", Decimal: "0.3", Rounded: false})
	if err != nil {
		t.Fatal(err)
	}
	if string(exactEval) != `{"expression":"0.1 + 0.2","exact":"3/10","decimal":"0.3"}` {
		t.Fatalf("exact eval JSON = %s", exactEval)
	}

	roundedEval, err := jsonv2.Marshal(calc.EvalResult{Expression: "1 / 3", Exact: "1/3", Decimal: "0.3333", Rounded: true})
	if err != nil {
		t.Fatal(err)
	}
	if string(roundedEval) != `{"expression":"1 / 3","exact":"1/3","decimal":"0.3333","rounded":true}` {
		t.Fatalf("rounded eval JSON = %s", roundedEval)
	}

	exactConvert, err := jsonv2.Marshal(calc.ConvertResult{Exact: "16777216/15625", Decimal: "1073.741824", Unit: "MB", Rounded: false})
	if err != nil {
		t.Fatal(err)
	}
	if string(exactConvert) != `{"exact":"16777216/15625","decimal":"1073.741824","unit":"MB"}` {
		t.Fatalf("exact convert JSON = %s", exactConvert)
	}

	roundedConvert, err := jsonv2.Marshal(calc.ConvertResult{Exact: "340/9", Decimal: "37.7778", Unit: "C", Rounded: true})
	if err != nil {
		t.Fatal(err)
	}
	if string(roundedConvert) != `{"exact":"340/9","decimal":"37.7778","unit":"C","rounded":true}` {
		t.Fatalf("rounded convert JSON = %s", roundedConvert)
	}
}
