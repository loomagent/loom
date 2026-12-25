package loom_test

import (
	"context"
	jsonv2 "encoding/json/v2"
	"errors"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"
	"unicode/utf8"

	"go.opentelemetry.io/otel/codes"

	"github.com/loomagent/loom"
)

// slowLookupTimeout is the per-call limit of the tool newSlowLookup builds.
const slowLookupTimeout = 30 * time.Second

// newSlowLookup builds a slow_lookup tool with a 30s limit that only returns once its
// context ends, the way a stuck network call behaves when it honors ctx.
func newSlowLookup() *loom.Tool {
	return loom.NewTool("slow_lookup", "Blocks until its context ends.", nil, slowLookupTimeout, func(ctx context.Context, _ string) (string, error) {
		<-ctx.Done()
		return "partial", ctx.Err()
	})
}

// newOutputTool builds a tool that returns output and err verbatim.
func newOutputTool(output string, err error, opts ...loom.ToolOption) *loom.Tool {
	return loom.NewTool("emit", "Returns a fixed output.", nil, time.Minute, func(context.Context, string) (string, error) {
		return output, err
	}, opts...)
}

func emptyRunOptions(conversationID string) loom.RunOptions {
	return loom.RunOptions{ConversationID: conversationID, Input: loom.TextUserMessage("x"), Sinks: nil, History: nil, TurnIndex: 0, Metadata: nil, OnSinkErr: nil, StrictSink: false, CaptureContent: false, AgentName: "", SpanAttributes: nil}
}

func TestToolThatHangsTimesOutAtItsOwnLimit(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		// Given a tool with a 30s limit that never returns on its own.
		tool := newSlowLookup()
		started := time.Now()

		// When it is invoked.
		out, err := tool.Invoke(t.Context(), `{}`)

		// Then it returns exactly at its limit with a ToolTimeoutError and no output.
		if elapsed := time.Since(started); elapsed != 30*time.Second {
			t.Fatalf("returned after %s, want 30s", elapsed)
		}
		if !errors.Is(err, loom.ErrToolTimeout) {
			t.Fatalf("err = %v, want ErrToolTimeout", err)
		}
		timeout, ok := errors.AsType[*loom.ToolTimeoutError](err)
		if !ok || timeout.Tool != "slow_lookup" || timeout.Timeout != 30*time.Second {
			t.Fatalf("timeout = %+v", timeout)
		}
		if out != "" {
			t.Fatalf("output = %q, want none after a timeout", out)
		}
		// A tool timeout is not the turn's deadline, nor a cancellation of it.
		if errors.Is(err, context.DeadlineExceeded) || loom.IsCancelError(err) {
			t.Fatalf("timeout %v must not read as a cancellation", err)
		}
		if msg := err.Error(); !strings.Contains(msg, "slow_lookup") || !strings.Contains(msg, "30s") || !strings.Contains(msg, "another tool") {
			t.Fatalf("model-facing text %q does not name the tool, the limit, and a way on", msg)
		}
	})
}

func TestToolFinishingWithinItsLimitIsUnaffected(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		tool := loom.NewTool("quick", "", nil, 30*time.Second, func(ctx context.Context, _ string) (string, error) {
			deadline, ok := ctx.Deadline()
			if !ok || time.Until(deadline) != 30*time.Second {
				t.Errorf("handler deadline = %v, %v; want 30s from now", deadline, ok)
			}
			timer := time.NewTimer(5 * time.Second)
			defer timer.Stop()
			select {
			case <-timer.C:
				return `"found"`, nil
			case <-ctx.Done():
				return "", ctx.Err()
			}
		})
		out, err := tool.Invoke(t.Context(), `{}`)
		if err != nil || out != `"found"` {
			t.Fatalf("Invoke = %q, %v", out, err)
		}
	})
}

func TestCallerCancellationIsNotAToolTimeout(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		// Given a 30s tool already running.
		tool := newSlowLookup()
		ctx, cancel := context.WithCancel(t.Context())
		type outcome struct {
			out string
			err error
		}
		done := make(chan outcome, 1)
		go func() {
			out, err := tool.Invoke(ctx, `{}`)
			done <- outcome{out: out, err: err}
		}()
		synctest.Wait()

		// When the caller cancels before the limit, as a turn ending does.
		cancel()
		got := <-done

		// Then the handler's own result comes back unchanged.
		if !errors.Is(got.err, context.Canceled) || errors.Is(got.err, loom.ErrToolTimeout) {
			t.Fatalf("err = %v, want the caller's cancellation", got.err)
		}
		if got.out != "partial" {
			t.Fatalf("output = %q, want the handler's output unchanged", got.out)
		}
	})
}

func TestCallerDeadlineBeforeTheToolLimitIsNotAToolTimeout(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		tool := newSlowLookup()
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		started := time.Now()

		_, err := tool.Invoke(ctx, `{}`)

		if elapsed := time.Since(started); elapsed != 5*time.Second {
			t.Fatalf("returned after %s, want the caller's 5s", elapsed)
		}
		if !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, loom.ErrToolTimeout) {
			t.Fatalf("err = %v, want the caller's deadline", err)
		}
	})
}

func TestToolTimeoutBecomesAToolTimeoutResultAndTheTurnContinues(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		// Given a stuck tool and a healthy one in the same batch.
		registry := loom.NewToolRegistry(newSlowLookup(), newOutputTool(`"ok"`, nil))
		var results []loom.ToolExecResult
		var byName string
		var byNameErr error
		turn, err := loom.Run(t.Context(), func(ctx context.Context, w loom.TurnWriter, _ []loom.Turn, _ loom.UserMessage) error {
			var execErr error
			results, execErr = loom.ExecuteToolCalls(ctx, w, registry, []loom.ToolCall{
				{ID: "c1", Name: "slow_lookup", Arguments: `{}`},
				{ID: "c2", Name: "emit", Arguments: `{}`},
			})
			if execErr != nil {
				return execErr
			}
			// When product code runs the same tool by name.
			byName, byNameErr = loom.RunToolByName(ctx, w, "slow", registry, "slow_lookup", map[string]any{})
			return w.FinalAnswer(ctx, "done")
		}, emptyRunOptions("tool-timeout"))
		if err != nil {
			t.Fatal(err)
		}

		// Then only the stuck call fails, as a tool_timeout the model can read.
		if !errors.Is(results[0].Err, loom.ErrToolTimeout) || results[0].Output != "" {
			t.Fatalf("stuck call = %+v", results[0])
		}
		if results[1].Err != nil || results[1].Output != `"ok"` {
			t.Fatalf("healthy call = %+v", results[1])
		}
		if !errors.Is(byNameErr, loom.ErrToolTimeout) || byName != "" {
			t.Fatalf("RunToolByName = %q, %v", byName, byNameErr)
		}
		assertTimeoutResults(t, turn, 2)
	})
}

// assertTimeoutResults checks that the turn completed and recorded want failed
// tool results, all of them tool_timeout results naming slow_lookup.
func assertTimeoutResults(t *testing.T, turn *loom.Turn, want int) {
	t.Helper()
	if turn.Status != loom.TurnStatusCompleted {
		t.Fatalf("turn status = %s, want completed", turn.Status)
	}
	var timeouts int
	for _, item := range turn.Items {
		if item.Kind != loom.ItemKindToolResult || item.Error == nil {
			continue
		}
		if item.Error.Code != "tool_timeout" || !strings.Contains(item.Error.Message, "slow_lookup") || item.Status != loom.ItemStatusFailed {
			t.Fatalf("tool_result = %+v", item)
		}
		timeouts++
	}
	if timeouts != want {
		t.Fatalf("tool_timeout results = %d, want %d", timeouts, want)
	}
}

// recordingMiddleware logs entry and exit around next.
func recordingMiddleware(name string, log *[]string) loom.ToolMiddleware {
	return func(next loom.InvokeFunc) loom.InvokeFunc {
		return func(ctx context.Context, argumentsJSON string) (string, error) {
			*log = append(*log, name+">")
			out, err := next(ctx, argumentsJSON)
			*log = append(*log, "<"+name)
			return out, err
		}
	}
}

// Middleware added later wraps what was there before, so a host decorating a tool
// it was handed sees the tool's finished result.
func TestLaterMiddlewareWrapsEarlierMiddleware(t *testing.T) {
	t.Parallel()

	var log []string
	base := loom.NewTool("traced", "", nil, time.Minute, func(context.Context, string) (string, error) {
		log = append(log, "tool")
		return "ok", nil
	}, loom.WithMiddleware(recordingMiddleware("a", &log)), loom.WithMiddleware(recordingMiddleware("b", &log)))
	decorated := base.With(loom.WithMiddleware(recordingMiddleware("c", &log)))

	if _, err := decorated.Invoke(t.Context(), "{}"); err != nil {
		t.Fatal(err)
	}
	if want := []string{"c>", "b>", "a>", "tool", "<a", "<b", "<c"}; !slices.Equal(log, want) {
		t.Fatalf("order = %v, want %v", log, want)
	}

	// The original keeps only its own middleware.
	log = nil
	if _, err := base.Invoke(t.Context(), "{}"); err != nil {
		t.Fatal(err)
	}
	if want := []string{"b>", "a>", "tool", "<a", "<b"}; !slices.Equal(log, want) {
		t.Fatalf("original order = %v, want %v", log, want)
	}
}

func TestMiddlewareCanShortCircuit(t *testing.T) {
	t.Parallel()

	calls := 0
	cache := map[string]string{}
	dedupe := func(next loom.InvokeFunc) loom.InvokeFunc {
		return func(ctx context.Context, argumentsJSON string) (string, error) {
			if out, ok := cache[argumentsJSON]; ok {
				return out, nil
			}
			out, err := next(ctx, argumentsJSON)
			if err == nil {
				cache[argumentsJSON] = out
			}
			return out, err
		}
	}
	tool := loom.NewTool("lookup", "", nil, time.Minute, func(_ context.Context, argumentsJSON string) (string, error) {
		calls++
		return "result for " + argumentsJSON, nil
	}, loom.WithMiddleware(dedupe))

	for range 3 {
		out, err := tool.Invoke(t.Context(), `{"q":"a"}`)
		if err != nil || out != `result for {"q":"a"}` {
			t.Fatalf("Invoke = %q, %v", out, err)
		}
	}
	if calls != 1 {
		t.Fatalf("handler ran %d times, want once", calls)
	}
}

func TestStuckMiddlewareIsBoundedByTheToolLimit(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		// Given middleware that blocks, such as a guard waiting on a busy resource.
		handlerRan := false
		stuck := func(loom.InvokeFunc) loom.InvokeFunc {
			return func(ctx context.Context, _ string) (string, error) {
				<-ctx.Done()
				return "", ctx.Err()
			}
		}
		tool := loom.NewTool("guarded", "", nil, 10*time.Second, func(context.Context, string) (string, error) {
			handlerRan = true
			return "ok", nil
		}, loom.WithMiddleware(stuck))
		started := time.Now()

		_, err := tool.Invoke(t.Context(), "{}")

		// Then the call still ends at the tool's limit, as a tool timeout.
		if elapsed := time.Since(started); elapsed != 10*time.Second {
			t.Fatalf("returned after %s, want 10s", elapsed)
		}
		if !errors.Is(err, loom.ErrToolTimeout) || handlerRan {
			t.Fatalf("err = %v, handler ran = %v", err, handlerRan)
		}
	})
}

// truncationNotice decodes the notice that replaces an oversized result.
type truncationNotice struct {
	Truncated bool   `json:"truncated"`
	Bytes     int    `json:"bytes"`
	Limit     int    `json:"limit"`
	Preview   string `json:"preview"`
}

func decodeNotice(t *testing.T, out string) truncationNotice {
	t.Helper()
	var notice truncationNotice
	if err := jsonv2.Unmarshal([]byte(out), &notice, jsonv2.RejectUnknownMembers(true)); err != nil {
		t.Fatalf("notice %.80q is not the documented JSON: %v", out, err)
	}
	return notice
}

func TestOutputAtTheLimitPassesUnchanged(t *testing.T) {
	t.Parallel()

	output := strings.Repeat("x", loom.DefaultMaxToolOutputBytes)
	out, err := newOutputTool(output, nil).Invoke(t.Context(), "{}")
	if err != nil || out != output {
		t.Fatalf("an output of exactly the limit changed: %d bytes, %v", len(out), err)
	}
}

func TestOutputOverTheLimitIsReplacedByANotice(t *testing.T) {
	t.Parallel()

	output := strings.Repeat("x", loom.DefaultMaxToolOutputBytes+1)
	out, err := newOutputTool(output, nil).Invoke(t.Context(), "{}")
	if err != nil {
		t.Fatal(err)
	}
	notice := decodeNotice(t, out)
	if !notice.Truncated || notice.Bytes != loom.DefaultMaxToolOutputBytes+1 || notice.Limit != loom.DefaultMaxToolOutputBytes {
		t.Fatalf("notice = %+v", notice)
	}
	if notice.Preview != strings.Repeat("x", 1024) {
		t.Fatalf("preview is %d bytes, want the first 1 KiB", len(notice.Preview))
	}
}

func TestTruncationPreviewEndsOnAWholeCharacter(t *testing.T) {
	t.Parallel()

	// "ab" then three-byte characters: byte 1024 falls inside the 341st character.
	output := "ab" + strings.Repeat("字", loom.DefaultMaxToolOutputBytes)
	out, err := newOutputTool(output, nil).Invoke(t.Context(), "{}")
	if err != nil {
		t.Fatal(err)
	}
	notice := decodeNotice(t, out)
	if want := "ab" + strings.Repeat("字", 340); notice.Preview != want {
		t.Fatalf("preview = %d bytes, want %d bytes ending on a whole character", len(notice.Preview), len(want))
	}
	if notice.Bytes != len(output) {
		t.Fatalf("bytes = %d, want %d", notice.Bytes, len(output))
	}
}

func TestTruncationNoticeStaysValidJSONForInvalidUTF8(t *testing.T) {
	t.Parallel()

	t.Run("contiguous_invalid_run_collapses_to_replacement", func(t *testing.T) {
		t.Parallel()
		output := "\xff\xfe" + strings.Repeat("\x80", loom.DefaultMaxToolOutputBytes)
		out, err := newOutputTool(output, nil).Invoke(t.Context(), "{}")
		if err != nil {
			t.Fatal(err)
		}
		if notice := decodeNotice(t, out); !notice.Truncated || notice.Preview != "\uFFFD" || len(notice.Preview) > 1024 {
			t.Fatalf("notice = %+v", notice)
		}
	})

	t.Run("alternating_invalid_bytes_bounded_at_default_preview_limit", func(t *testing.T) {
		t.Parallel()
		output := strings.Repeat("\xffa", loom.DefaultMaxToolOutputBytes)
		out, err := newOutputTool(output, nil).Invoke(t.Context(), "{}")
		if err != nil {
			t.Fatal(err)
		}
		if notice := decodeNotice(t, out); !notice.Truncated || !utf8.ValidString(notice.Preview) || len(notice.Preview) > 1024 || len(notice.Preview) == 0 {
			t.Fatalf("notice = %+v (preview len=%d)", notice, len(notice.Preview))
		}
	})
}

func TestTruncationNoticeBoundsNormalizedUTF8ToLimit(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name        string
		output      string
		limit       int
		wantPreview string
	}{
		{
			name:        "alternating_invalid_bytes_rebounded",
			output:      "\xffa\xffa\xffa\xffa\xffa\xff",
			limit:       10,
			wantPreview: "\uFFFDa\uFFFDa",
		},
		{
			name:        "tiny_limit_1_invalid_prefix",
			output:      "\xffab",
			limit:       1,
			wantPreview: "",
		},
		{
			name:        "tiny_limit_smaller_than_replacement_rune",
			output:      "\xff\xfe\xfd",
			limit:       2,
			wantPreview: "",
		},
		{
			name:        "stray_continuation_bytes_keep_preceding_ascii",
			output:      "abcd\x80\x80\x80",
			limit:       5,
			wantPreview: "abcd",
		},
		{
			name:        "incomplete_multibyte_prefix_limit_3",
			output:      "ab\xe5\xadcdef",
			limit:       3,
			wantPreview: "ab",
		},
		{
			name:        "incomplete_multibyte_prefix_limit_4",
			output:      "ab\xe5\xadcdef",
			limit:       4,
			wantPreview: "ab",
		},
		{
			name:        "incomplete_multibyte_prefix_limit_5",
			output:      "ab\xe5\xadcdef",
			limit:       5,
			wantPreview: "ab\uFFFD",
		},
		{
			name:        "four_byte_emoji_followed_by_stray_continuation_limit_4",
			output:      "😀\x80\x80",
			limit:       4,
			wantPreview: "😀",
		},
		{
			name:        "four_byte_emoji_followed_by_stray_continuation_limit_5",
			output:      "😀\x80\x80",
			limit:       5,
			wantPreview: "😀",
		},
		{
			name:        "multibyte_rune_wider_than_limit",
			output:      "字abc",
			limit:       2,
			wantPreview: "",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			out, err := newOutputTool(tc.output, nil, loom.WithMaxOutputBytes(tc.limit)).Invoke(t.Context(), "{}")
			if err != nil {
				t.Fatal(err)
			}
			notice := decodeNotice(t, out)
			if !notice.Truncated || notice.Bytes != len(tc.output) || notice.Limit != tc.limit {
				t.Fatalf("notice = %+v, want bytes=%d limit=%d", notice, len(tc.output), tc.limit)
			}
			if !utf8.ValidString(notice.Preview) || len(notice.Preview) > tc.limit || notice.Preview != tc.wantPreview {
				t.Fatalf("preview = %q (len=%d), want %q", notice.Preview, len(notice.Preview), tc.wantPreview)
			}
		})
	}
}

func TestMaxOutputBytesOverridesTheDefault(t *testing.T) {
	t.Parallel()

	tool := newOutputTool("0123456789abcdef", nil, loom.WithMaxOutputBytes(10))
	out, err := tool.Invoke(t.Context(), "{}")
	if err != nil {
		t.Fatal(err)
	}
	// The preview never exceeds the tool's own limit.
	if notice := decodeNotice(t, out); notice.Limit != 10 || notice.Bytes != 16 || notice.Preview != "0123456789" {
		t.Fatalf("notice = %+v", notice)
	}
	if exact, exactErr := newOutputTool("0123456789", nil, loom.WithMaxOutputBytes(10)).Invoke(t.Context(), "{}"); exactErr != nil || exact != "0123456789" {
		t.Fatalf("output at the overridden limit = %q, %v", exact, exactErr)
	}
}

func TestOutputAccompanyingAnErrorIsNotTruncated(t *testing.T) {
	t.Parallel()

	output := strings.Repeat("x", 100)
	out, err := newOutputTool(output, errors.New("boom"), loom.WithMaxOutputBytes(10)).Invoke(t.Context(), "{}")
	if err == nil || out != output {
		t.Fatalf("Invoke = %d bytes, %v; want the untouched output and the error", len(out), err)
	}
}

func TestMiddlewareResultsAreTruncatedToo(t *testing.T) {
	t.Parallel()

	cached := func(loom.InvokeFunc) loom.InvokeFunc {
		return func(context.Context, string) (string, error) { return strings.Repeat("y", 64), nil }
	}
	out, err := newOutputTool("small", nil, loom.WithMaxOutputBytes(32), loom.WithMiddleware(cached)).Invoke(t.Context(), "{}")
	if err != nil {
		t.Fatal(err)
	}
	if notice := decodeNotice(t, out); notice.Bytes != 64 || notice.Limit != 32 {
		t.Fatalf("notice = %+v", notice)
	}
}

func TestWithKeepsNameAndTimeoutAndLeavesTheOriginalAlone(t *testing.T) {
	t.Parallel()

	base := loom.NewTool("lookup", "Original.", nil, 42*time.Second, func(context.Context, string) (string, error) {
		return "ok", nil
	})
	decorated := base.With(loom.WithDescription("Rewritten."), loom.WithBillable(), loom.WithMaxOutputBytes(1))

	if decorated.Name() != "lookup" || decorated.Timeout() != 42*time.Second {
		t.Fatalf("decorated = %q/%s, want lookup/42s", decorated.Name(), decorated.Timeout())
	}
	if info := decorated.Info(); info.Description != "Rewritten." || !info.Billable {
		t.Fatalf("decorated info = %+v", info)
	}
	if info := base.Info(); info.Description != "Original." || info.Billable {
		t.Fatalf("original info changed: %+v", info)
	}
	if out, err := base.Invoke(t.Context(), "{}"); err != nil || out != "ok" {
		t.Fatalf("original Invoke = %q, %v; its output limit must be unchanged", out, err)
	}
}

func TestSiblingWithCallsDoNotShareMiddleware(t *testing.T) {
	t.Parallel()

	var log []string
	// Three middleware leave spare capacity behind the slice, the case where a
	// careless append would let siblings overwrite each other.
	base := loom.NewTool("tool", "", nil, time.Minute, func(context.Context, string) (string, error) { return "ok", nil },
		loom.WithMiddleware(recordingMiddleware("a", &log)),
		loom.WithMiddleware(recordingMiddleware("b", &log)),
		loom.WithMiddleware(recordingMiddleware("c", &log)))
	first := base.With(loom.WithMiddleware(recordingMiddleware("first", &log)))
	second := base.With(loom.WithMiddleware(recordingMiddleware("second", &log)))

	if _, err := first.Invoke(t.Context(), "{}"); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(log, "first>") || slices.Contains(log, "second>") {
		t.Fatalf("first ran %v", log)
	}
	log = nil
	if _, err := second.Invoke(t.Context(), "{}"); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(log, "second>") || slices.Contains(log, "first>") {
		t.Fatalf("second ran %v", log)
	}
}

//nolint:paralleltest // installs the process-wide OpenTelemetry TracerProvider the spans are read from
func TestToolTimeoutSpanIsAnErrorAndCarriesTheLimit(t *testing.T) {
	rec := installRecorder(t)
	synctest.Test(t, func(t *testing.T) {
		registry := loom.NewToolRegistry(newSlowLookup())
		_, err := loom.Run(t.Context(), func(ctx context.Context, w loom.TurnWriter, _ []loom.Turn, _ loom.UserMessage) error {
			if _, execErr := loom.ExecuteToolCalls(ctx, w, registry, []loom.ToolCall{{ID: "c1", Name: "slow_lookup", Arguments: `{}`}}); execErr != nil {
				return execErr
			}
			return w.FinalAnswer(ctx, "done")
		}, emptyRunOptions("tool-timeout-span"))
		if err != nil {
			t.Fatal(err)
		}
	})
	tools := spansByKind(rec)[spanKindTool]
	if len(tools) != 1 {
		t.Fatalf("tool spans = %d, want 1", len(tools))
	}
	attrs := spanAttrs(tools[0])
	if tools[0].Status().Code != codes.Error || attrs[attrGenAIToolFinished].AsString() != "timeout" {
		t.Fatalf("span status = %v, attrs = %v", tools[0].Status(), attrs)
	}
	if got := attrs["loom.tool.timeout_ms"].AsInt64(); got != 30_000 {
		t.Fatalf("loom.tool.timeout_ms = %d, want 30000", got)
	}
}
