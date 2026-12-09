package modelprobe_test

import (
	"context"
	"slices"
	"testing"

	"github.com/loomagent/loom"
	"github.com/loomagent/loom/modelprobe"
)

type optionsSnapshotCase struct {
	name             string
	candidates       []loom.ReasoningEffort
	wantCandidates   []loom.ReasoningEffort
	emptyDeclaration bool
}

func TestProbeSnapshotsOptionsBeforeBuildingModels(t *testing.T) {
	t.Parallel()

	for _, test := range []optionsSnapshotCase{
		{"declared candidates", nil, []loom.ReasoningEffort{"high", "low"}, false},
		{"explicit candidates", []loom.ReasoningEffort{"low"}, []loom.ReasoningEffort{"low"}, false},
		{"explicitly no candidates", []loom.ReasoningEffort{}, []loom.ReasoningEffort{}, false},
		{"known empty effort universe", nil, nil, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			checkOptionsSnapshot(t, test)
		})
	}
}

// checkOptionsSnapshot mutates the caller's options while the first model is
// built and asserts Probe still used and reported the original values.
func checkOptionsSnapshot(t *testing.T, test optionsSnapshotCase) {
	t.Helper()
	declared := loom.ModelCapabilities{Reasoning: loom.ReasoningSupportToggleable, ReasoningEfforts: []loom.ReasoningEffort{"high", "low"}, StructuredOutput: "", ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}
	var wantDeclared []loom.ReasoningEffort
	if test.emptyDeclaration {
		declared.ReasoningEfforts = nil
	} else {
		wantDeclared = []loom.ReasoningEffort{"high", "low"}
	}
	sources := []string{"https://example.invalid/original"}
	options := modelprobe.Options{DeclaredCapabilities: &declared, ReasoningEfforts: test.candidates, DeclarationSourceURLs: sources, TargetRef: nil, PerCallTimeout: 0, DeclarationSource: "", ErrorClassifier: nil}
	var sentEfforts []loom.ReasoningEffort
	builder := reloadingBuilder(t, &declared, sources, test.candidates, &sentEfforts)
	report, err := modelprobe.Probe(t.Context(), builder, options)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(sentEfforts, test.wantCandidates) {
		t.Errorf("probed efforts = %v, want original candidates %v", sentEfforts, test.wantCandidates)
	}
	coverage := report.EffortCoverage
	if !slices.Equal(coverage.Declared, wantDeclared) || !coverage.UniverseKnown {
		t.Errorf("report changed its original declaration: %+v", coverage)
	}
	if !slices.Equal(coverage.SourceURLs, []string{"https://example.invalid/original"}) {
		t.Errorf("report changed its original sources: %v", coverage.SourceURLs)
	}
}

// reloadingBuilder returns a builder that, on its first build, mutates the
// declaration, source URLs and candidates in place (as a host reloading its
// configuration would), and records every reasoning effort sent.
func reloadingBuilder(t *testing.T, declared *loom.ModelCapabilities, sources []string, candidates []loom.ReasoningEffort, sentEfforts *[]loom.ReasoningEffort) modelprobe.BuilderFunc {
	t.Helper()
	firstBuild := true
	return modelprobe.BuilderFunc(func(_ context.Context, caps loom.ModelCapabilities) (loom.ChatModel, error) {
		if firstBuild {
			firstBuild = false
			// A host may reload its configuration while constructing clients.
			if len(declared.ReasoningEfforts) > 0 {
				declared.ReasoningEfforts[0] = "max"
			}
			declared.Reasoning = ""
			sources[0] = "https://example.invalid/updated"
			if len(candidates) > 0 {
				candidates[0] = "xhigh"
			}
		}
		return &fakeModel{capabilities: caps, handler: effortRecordingHandler(t, sentEfforts), name: ""}, nil
	})
}

// effortRecordingHandler answers structured requests with valid JSON and
// reasoning requests with zero reasoning tokens, recording sent efforts.
func effortRecordingHandler(t *testing.T, sentEfforts *[]loom.ReasoningEffort) func(loom.ModelCapabilities, loom.ChatRequest) (*loom.ChatResponse, error) {
	t.Helper()
	return func(_ loom.ModelCapabilities, request loom.ChatRequest) (*loom.ChatResponse, error) {
		if request.Reasoning.Effort != "" {
			*sentEfforts = append(*sentEfforts, request.Reasoning.Effort)
		}
		if request.StructuredOutput != nil || request.ResponseFormat == loom.ResponseFormatJSONObject {
			return &loom.ChatResponse{Content: validStructuredResponse(t, request), FinishReason: loom.FinishReasonStop, ReasoningContent: "", ReasoningDetails: nil, ToolCalls: nil, Usage: loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, Model: ""}, nil
		}
		return reasoningResponse(0), nil
	}
}
