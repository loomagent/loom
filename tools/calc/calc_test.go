package calc_test

import (
	"context"
	jsonv2 "encoding/json/v2"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/loomagent/loom"
	core "github.com/loomagent/loom/calc"
	"github.com/loomagent/loom/tools/calc"
)

func TestNewEvalTool(t *testing.T) {
	t.Parallel()

	tool := calc.NewEval()
	out, err := tool.Invoke(t.Context(), `{"expression":"0.1 + 0.2"}`)
	if err != nil {
		t.Fatal(err)
	}
	var got core.EvalResult
	if unmarshalErr := jsonv2.Unmarshal([]byte(out), &got); unmarshalErr != nil {
		t.Fatal(unmarshalErr)
	}
	if got.Expression != "0.1 + 0.2" || got.Exact != "3/10" || got.Decimal != "0.3" || got.Rounded {
		t.Fatalf("got = %+v", got)
	}
	if strings.Contains(out, `"rounded"`) {
		t.Fatalf("exact eval result should omit rounded: %s", out)
	}
}

func TestNewEvalPlacesAndCancellation(t *testing.T) {
	t.Parallel()

	tool := calc.NewEval()
	out, err := tool.Invoke(t.Context(), `{"expression":"1 / 3","places":4}`)
	if err != nil {
		t.Fatal(err)
	}
	var got core.EvalResult
	if unmarshalErr := jsonv2.Unmarshal([]byte(out), &got); unmarshalErr != nil {
		t.Fatal(unmarshalErr)
	}
	if got.Decimal != "0.3333" || !got.Rounded {
		t.Fatalf("got = %+v", got)
	}
	if !strings.Contains(out, `"rounded":true`) {
		t.Fatalf("rounded eval result missing rounded=true: %s", out)
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, cancelErr := tool.Invoke(ctx, `{"expression":"fact(5000)"}`); !errors.Is(cancelErr, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", cancelErr)
	}
}

func TestNewConvertTool(t *testing.T) {
	t.Parallel()

	tool := calc.NewConvert()
	out, err := tool.Invoke(t.Context(), `{"value":"1","from":"GiB","to":"MB"}`)
	if err != nil {
		t.Fatal(err)
	}
	var got core.ConvertResult
	if unmarshalErr := jsonv2.Unmarshal([]byte(out), &got); unmarshalErr != nil {
		t.Fatal(unmarshalErr)
	}
	if got.Exact != "16777216/15625" || got.Decimal != "1073.741824" || got.Unit != "MB" {
		t.Fatalf("got = %+v", got)
	}
	if strings.Contains(out, `"rounded"`) {
		t.Fatalf("exact convert result should omit rounded: %s", out)
	}

	roundedOut, err := tool.Invoke(t.Context(), `{"value":"100","from":"F","to":"C","places":4}`)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(roundedOut, `"rounded":true`) {
		t.Fatalf("rounded convert result missing rounded=true: %s", roundedOut)
	}
}

func TestNewDateToolWithDeterministicClock(t *testing.T) {
	t.Parallel()

	fixed := time.Date(2026, 10, 16, 1, 30, 0, 0, time.UTC)
	tool := calc.NewDate(calc.WithClock(func() time.Time { return fixed }))
	out, err := tool.Invoke(t.Context(), `{"add":"1mo","timeZone":"Asia/Shanghai"}`)
	if err != nil {
		t.Fatal(err)
	}
	var got core.DateResult
	if unmarshalErr := jsonv2.Unmarshal([]byte(out), &got); unmarshalErr != nil {
		t.Fatal(unmarshalErr)
	}
	if got.Local != "2026-11-16T09:30:00+08:00" || got.TimeZone != "Asia/Shanghai" {
		t.Fatalf("got = %+v", got)
	}
}

func TestNewAllRegistersCleanly(t *testing.T) {
	t.Parallel()

	tools := calc.NewAll(calc.WithTimeout(3 * time.Second))
	if len(tools) != 3 {
		t.Fatalf("len(tools) = %d, want 3", len(tools))
	}
	reg := loom.NewToolRegistry(tools...)
	for _, name := range []string{calc.ToolNameEval, calc.ToolNameConvert, calc.ToolNameDate} {
		tool, ok := reg.Lookup(name)
		if !ok {
			t.Fatalf("missing tool %q", name)
		}
		if tool.Timeout() != 3*time.Second {
			t.Fatalf("tool %q timeout = %s, want 3s", name, tool.Timeout())
		}
	}
}

func TestWithTimeoutPanicsOnNonPositive(t *testing.T) {
	t.Parallel()

	defer func() {
		if recover() == nil {
			t.Fatal("expected panic")
		}
	}()
	calc.NewEval(calc.WithTimeout(0))
}
