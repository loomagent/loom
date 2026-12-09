package gettime_test

import (
	jsonv2 "encoding/json/v2"
	"errors"
	"testing"
	"time"

	"github.com/loomagent/loom"
	"github.com/loomagent/loom/tools/gettime"
)

func TestAt(t *testing.T) {
	t.Parallel()

	got := gettime.At(time.Date(2026, 7, 13, 1, 2, 3, 0, time.UTC))
	if got.UTCTime != "2026-07-13T01:02:03Z" {
		t.Fatalf("UTCTime = %q", got.UTCTime)
	}
	if got.LocalTime != "2026-07-13T09:02:03+08:00" {
		t.Fatalf("LocalTime = %q", got.LocalTime)
	}
	if got.Timezone != "Asia/Shanghai" || got.LocalWeekday != "Monday (星期一)" {
		t.Fatalf("response = %+v", got)
	}
}

func TestToolUsesEmptyArgumentContract(t *testing.T) {
	t.Parallel()

	tool := gettime.New()
	info := tool.Info()
	if info.Parameters == nil || info.Parameters.Type != "object" || len(info.Parameters.Properties) != 0 {
		t.Fatalf("argument schema = %#v", info.Parameters)
	}
	out, err := tool.Invoke(t.Context(), `{}`)
	if err != nil {
		t.Fatal(err)
	}
	var got gettime.Response
	if unmarshalErr := jsonv2.Unmarshal([]byte(out), &got); unmarshalErr != nil {
		t.Fatal(unmarshalErr)
	}
	if got.Timezone != "Asia/Shanghai" {
		t.Fatalf("Timezone = %q", got.Timezone)
	}
	_, err = tool.Invoke(t.Context(), `{"timezone":"UTC"}`)
	if err == nil {
		t.Fatal("unexpected timezone argument should be rejected")
	}
	var argumentError *loom.ToolArgumentError
	if !errors.As(err, &argumentError) || argumentError.Tool != gettime.ToolName || argumentError.ExampleArguments != `{}` {
		t.Fatalf("argument error = %#v, err = %v", argumentError, err)
	}
}

func TestToolTimeoutDefaultsAndOverrides(t *testing.T) {
	t.Parallel()

	if got := gettime.New().Timeout(); got != gettime.DefaultTimeout {
		t.Fatalf("default timeout = %s, want %s", got, gettime.DefaultTimeout)
	}
	if got := gettime.New(gettime.WithTimeout(time.Second)).Timeout(); got != time.Second {
		t.Fatalf("overridden timeout = %s, want 1s", got)
	}
	defer func() {
		if recover() == nil {
			t.Fatal("WithTimeout(-1s) did not panic")
		}
	}()
	gettime.WithTimeout(-time.Second)
}
