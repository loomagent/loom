package modelprobe_test

import (
	"context"
	jsonv2 "encoding/json/v2"
	"errors"
	"testing"
	"time"

	"github.com/loomagent/loom"
	"github.com/loomagent/loom/modelprobe"
)

type boundProbeModel struct {
	loom.ChatModel

	ref loom.ModelRef
}

func (m *boundProbeModel) ModelInfo() loom.ModelInfo {
	return loom.ModelInfo{Ref: m.ref, Provider: "test", RequestModel: "same-alias"}
}

func TestProbeCapturesTargetAndMeasurementInterval(t *testing.T) {
	t.Parallel()

	for _, partial := range []bool{false, true} {
		t.Run(map[bool]string{false: "complete", true: "partial"}[partial], func(t *testing.T) {
			t.Parallel()
			checkTargetAndInterval(t, partial)
		})
	}
}

// checkTargetAndInterval probes (optionally cancelling mid-run) while the
// caller's target is mutated during build, and asserts the report keeps the
// original target and a valid measurement interval across a JSON roundtrip.
func checkTargetAndInterval(t *testing.T, partial bool) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	target := loom.ModelRef{InstanceID: "provider:alias", SnapshotID: "snapshot-before-build"}
	want := target
	started := time.Now()
	builder := mutatingTargetBuilder(t, &target, want, partial, cancel)
	report, err := modelprobe.Probe(ctx, builder, modelprobe.Options{TargetRef: &target, PerCallTimeout: 0, DeclaredCapabilities: nil, DeclarationSource: "", DeclarationSourceURLs: nil, ReasoningEfforts: nil, ErrorClassifier: nil})
	if partial {
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("partial error changed: %v", err)
		}
	} else if err != nil {
		t.Fatal(err)
	}
	if report.TargetRef == nil || *report.TargetRef != want {
		t.Fatalf("target mutated: %+v", report.TargetRef)
	}
	if report.StartedAt.Before(started) || report.FinishedAt.Before(report.StartedAt) || report.FinishedAt.After(time.Now()) {
		t.Fatal("measurement interval missing or invalid")
	}
	wire, err := jsonv2.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	var roundtrip modelprobe.Report
	if unmarshalErr := jsonv2.Unmarshal(wire, &roundtrip); unmarshalErr != nil {
		t.Fatal(unmarshalErr)
	}
	if roundtrip.TargetRef == nil || *roundtrip.TargetRef != want || !roundtrip.FinishedAt.Equal(report.FinishedAt) {
		t.Fatal("report lost identity or interval on JSON roundtrip")
	}
	t.Logf("target=%+v checks=%d started=%s finished=%s", *report.TargetRef, len(report.Checks), report.StartedAt, report.FinishedAt)
}

// mutatingTargetBuilder returns a builder that rewrites *target during every
// build and returns a model bound to want; when partial it cancels on every
// request.
func mutatingTargetBuilder(t *testing.T, target *loom.ModelRef, want loom.ModelRef, partial bool, cancel context.CancelFunc) modelprobe.BuilderFunc {
	t.Helper()
	return modelprobe.BuilderFunc(func(_ context.Context, caps loom.ModelCapabilities) (loom.ChatModel, error) {
		target.SnapshotID = "reloaded-during-build"
		return &boundProbeModel{ref: want, ChatModel: &fakeModel{capabilities: caps, handler: func(_ loom.ModelCapabilities, request loom.ChatRequest) (*loom.ChatResponse, error) {
			if partial {
				cancel()
			}
			if request.StructuredOutput != nil || request.ResponseFormat == loom.ResponseFormatJSONObject {
				return &loom.ChatResponse{Content: validStructuredResponse(t, request), FinishReason: loom.FinishReasonStop, ReasoningContent: "", ReasoningDetails: nil, ToolCalls: nil, Usage: loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, Model: ""}, nil
			}
			return reasoningResponse(0), nil
		}, name: ""}}, nil
	})
}

func TestProbeRejectsConflictingBindingsBeforeRequests(t *testing.T) {
	t.Parallel()

	for _, explicit := range []bool{false, true} {
		t.Run(map[bool]string{false: "different providers same alias", true: "different explicit target"}[explicit], func(t *testing.T) {
			t.Parallel()

			builds, calls := 0, 0
			builder := modelprobe.BuilderFunc(func(_ context.Context, caps loom.ModelCapabilities) (loom.ChatModel, error) {
				builds++
				ref := loom.ModelRef{InstanceID: "account-A:alias", SnapshotID: "snapshot-A"}
				if builds == 2 && !explicit {
					ref = loom.ModelRef{InstanceID: "account-B:alias", SnapshotID: "snapshot-B"}
				}
				return &boundProbeModel{ref: ref, ChatModel: &fakeModel{name: "same/alias", capabilities: caps, handler: func(loom.ModelCapabilities, loom.ChatRequest) (*loom.ChatResponse, error) {
					calls++
					return reasoningResponse(0), nil
				}}}, nil
			})
			opts := modelprobe.Options{TargetRef: nil, PerCallTimeout: 0, DeclaredCapabilities: nil, DeclarationSource: "", DeclarationSourceURLs: nil, ReasoningEfforts: nil, ErrorClassifier: nil}
			if explicit {
				opts.TargetRef = &loom.ModelRef{InstanceID: "account-C:alias", SnapshotID: "snapshot-C"}
			}
			_, err := modelprobe.Probe(t.Context(), builder, opts)
			if err == nil || calls != 0 {
				t.Fatalf("conflicting binding reached provider: calls=%d err=%v", calls, err)
			}
		})
	}
}

func TestHistoricalProbeReportHasNoInferredTargetOrTimes(t *testing.T) {
	t.Parallel()

	var report modelprobe.Report
	if err := jsonv2.Unmarshal([]byte(`{"schema_version":2,"model":"deepseek/alias","checks":[]}`), &report); err != nil {
		t.Fatal(err)
	}
	if report.TargetRef != nil || !report.StartedAt.IsZero() || !report.FinishedAt.IsZero() {
		t.Fatal("historical unknown binding or measurement time filled")
	}
	wire, err := jsonv2.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if unmarshalErr := jsonv2.Unmarshal(wire, &fields); unmarshalErr != nil {
		t.Fatal(unmarshalErr)
	}
	for _, key := range []string{"target_ref", "started_at", "finished_at"} {
		if _, ok := fields[key]; ok {
			t.Fatalf("unknown historical field present: %s", key)
		}
	}
}
