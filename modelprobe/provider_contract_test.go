package modelprobe_test

import (
	"context"
	json "encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/loomagent/loom"
	"github.com/loomagent/loom/modelprobe"
	"github.com/loomagent/loom/providers/ark"
)

func TestArkProbeRecordsExactCandidatesWithoutGuessingNativeSemantics(t *testing.T) {
	t.Parallel()

	server := httptest.NewTestServer(t, arkContractHandler(t))
	client := server.Client()
	report, err := modelprobe.Probe(t.Context(), modelprobe.BuilderFunc(func(_ context.Context, caps loom.ModelCapabilities) (loom.ChatModel, error) {
		return ark.New(ark.Config{APIKey: "test", ModelName: "deepseek-v4-pro-ga-260813", BaseURL: server.URL, Capabilities: &caps, Ref: loom.ModelRef{InstanceID: "", SnapshotID: ""}, Retry: nil, RequestHeaders: nil, HTTPClient: client})
	}), modelprobe.Options{DeclaredCapabilities: &loom.ModelCapabilities{Reasoning: loom.ReasoningSupportToggleable, ReasoningEfforts: []loom.ReasoningEffort{"low", "high", "max", "medium"}, StructuredOutput: "", ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}, ReasoningEfforts: []loom.ReasoningEffort{"low", "high", "max", "medium"}, TargetRef: nil, PerCallTimeout: 0, DeclarationSource: "", DeclarationSourceURLs: nil, ErrorClassifier: nil})
	if err != nil {
		t.Fatal(err)
	}
	c := report.EffortCoverage
	if !c.Complete || c.NativeIndependenceProven || c.CandidateSource != "explicit_candidates" {
		t.Fatalf("coverage=%+v", c)
	}
	if report.Checks[1].Outcome != modelprobe.OutcomeNegative {
		t.Fatalf("ignored disable counted as success: %+v", report.Checks[1])
	}
	assertArkWireEvidence(t, report.Checks)
	data, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	var roundTrip modelprobe.Report
	if unmarshalErr := json.Unmarshal(data, &roundTrip); unmarshalErr != nil {
		t.Fatal(unmarshalErr)
	}
	if roundTrip.EffortCoverage.NativeIndependenceProven {
		t.Fatalf("lost semantics: %+v", roundTrip)
	}
}

// arkContractHandler fakes the Ark chat endpoint, answering every request with
// a JSON object and reasoning telemetry.
func arkContractHandler(t *testing.T) http.HandlerFunc {
	t.Helper()
	return func(w http.ResponseWriter, r *http.Request) {
		var req map[string]any
		if err := json.UnmarshalRead(r.Body, &req); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if req["model"] != "deepseek-v4-pro-ga-260813" {
			t.Errorf("model=%v", req["model"])
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"model":"deepseek-v4-pro-ga-260813","choices":[{"index":0,"message":{"role":"assistant","content":"{\"ok\":true}","reasoning_content":"reason"},"finish_reason":"stop"}],"usage":{"completion_tokens_details":{"reasoning_tokens":3}}}`))
	}
}

// assertArkWireEvidence checks every check recorded the exact accepted wire
// parameters without mapping efforts locally.
func assertArkWireEvidence(t *testing.T, checks []modelprobe.Check) {
	t.Helper()
	for _, check := range checks {
		e := check.Evidence
		if !e.SentParametersKnown || e.Acceptance != "accepted" {
			t.Fatalf("missing wire evidence: %+v", check)
		}
		if check.Name == modelprobe.CheckReasoningDefault && len(e.SentParameters) != 0 {
			t.Fatalf("default probe sent controls: %+v", check)
		}
		if check.Effort != "" && e.SentParameters["reasoning_effort"] != string(check.Effort) {
			t.Fatalf("effort mapped locally: %+v", check)
		}
	}
}
