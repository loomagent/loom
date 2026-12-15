package loom_test

import (
	"context"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"

	"github.com/loomagent/loom"
	"github.com/loomagent/loom/providers/deepseek"
	"github.com/loomagent/loom/react"
)

func TestUserFinalDeltasPassThroughRealProviderAdapter(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		// Given an in-memory HTTP endpoint using the provider's real SSE protocol.
		// The official SDK and production adapter decode these fixtures; no paid
		// endpoint or credentials are used, and JSON v2 validates the wire contract.
		frames := make(chan string)
		server := httptest.NewTestServer(t, finalStreamWireHandler(t, frames))
		model, err := deepseek.New(deepseek.Config{APIKey: "test-only", ModelName: "contract-fixture", BaseURL: "https://example.com", HTTPClient: server.Client(), Capabilities: &loom.ModelCapabilities{Reasoning: loom.ReasoningSupportToggleable, ReasoningEfforts: []loom.ReasoningEffort{loom.ReasoningEffortHigh}, StructuredOutput: "", ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}, Ref: loom.ModelRef{InstanceID: "", SnapshotID: ""}, Retry: nil, RequestHeaders: nil})
		if err != nil {
			t.Fatal(err)
		}
		terminal := loom.NewArgsTool(loom.MustArgsContract("finalize_answer"), "End the tool phase", time.Minute, func(context.Context, loom.Args) (string, error) { return `{"ok":true}`, nil }, loom.WithEndsToolPhase())
		sink := loom.NewMemorySink()
		done := make(chan struct{})
		var turn *loom.Turn
		var runErr error
		go func() {
			defer close(done)
			turn, runErr = loom.Run(t.Context(), func(ctx context.Context, w loom.TurnWriter, _ []loom.Turn, _ loom.UserMessage) error {
				_, finalErr := react.RunToFinalAnswer(ctx, w, react.Config{Messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("test task")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}}, Model: model, Tools: loom.NewToolRegistry(terminal), Reasoning: loom.Reasoning{Mode: loom.ReasoningModeEnabled, Effort: loom.ReasoningEffortHigh}, SensitiveFallback: nil, MaxSteps: 0, MaxToolRounds: 0, MaxToolCalls: 0, ToolCallLimits: nil, MaxConsecutiveRefusals: 0, SoftLandingPrompt: "", ToolPhaseEndedPrompt: "", SoftLandingReserve: 0, DeadlineSoftLandingPrompt: "", Purpose: "", CallModel: nil, PrepareModelCallContext: nil, ReserveTools: nil, ExecuteTools: nil, MaxTokens: nil, StepPolicies: nil, AfterToolsPolicies: nil, FinishPolicies: nil, TransformToolResults: nil, StableToolPrefix: false, PrefixToolCallPrompt: "", MaxPrefixToolCallRetries: 0, KeepFinalReasoning: false})
				return finalErr
			}, loom.RunOptions{ConversationID: "wire-stream", Sinks: []loom.Sink{sink}, StrictSink: true, History: nil, Input: loom.UserMessage{Parts: nil, Source: "", Purpose: ""}, TurnIndex: 0, Metadata: nil, OnSinkErr: nil, CaptureContent: false, AgentName: "", SpanAttributes: nil})
		}()
		// When wire frames are released independently, the sink sees each delta
		// while the HTTP stream is still open, through the real provider adapter.
		for i, delta := range []string{`{"reasoning_content":"reason"}`, `{"reasoning_content":" more"}`, `{"content":"answer"}`, `{"content":" now"}`} {
			frame := fmt.Sprintf(`{"id":"final","object":"chat.completion.chunk","model":"contract-fixture","choices":[{"index":0,"delta":%s,"finish_reason":null}]}`, delta)
			select {
			case frames <- frame:
			case <-done:
				t.Fatalf("early stop: %v", runErr)
			}
			synctest.Wait()
			if len(sink.DeltaEvents()) != i+1 {
				t.Fatalf("provider delta %d was buffered: %v", i+1, sink.DeltaEvents())
			}
		}
		frames <- `{"id":"final","object":"chat.completion.chunk","choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":2,"completion_tokens":4,"total_tokens":6}}`
		close(frames)
		<-done
		// Then the answer commits once, after both channels have been delivered.
		if runErr != nil || turn.Status != loom.TurnStatusCompleted || turn.Usage.TotalTokens != 6 {
			t.Fatalf("turn=%+v err=%v", turn, runErr)
		}
	})
}

// finalStreamWireRequest is the part of the provider's chat request the wire fixture checks.
type finalStreamWireRequest struct {
	Tools    []jsontext.Value `json:"tools"`
	Thinking struct {
		Type string `json:"type"`
	} `json:"thinking"`
	Effort string `json:"reasoning_effort"`
	Stream bool   `json:"stream"`
}

// finalStreamWireHandler serves the provider's SSE protocol: a research request with tools gets a
// terminal tool call, and the final request streams whatever frames are released on frames.
func finalStreamWireHandler(t *testing.T, frames <-chan string) http.HandlerFunc {
	t.Helper()
	return func(w http.ResponseWriter, r *http.Request) {
		hasTools, ok := checkFinalStreamWireRequest(t, r)
		if !ok {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		if hasTools {
			writeFinalStreamFrame(t, w, `{"id":"research","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"finish","type":"function","function":{"name":"finalize_answer","arguments":"{}"}}]},"finish_reason":"tool_calls"}]}`)
		} else {
			for frame := range frames {
				writeFinalStreamFrame(t, w, frame)
			}
		}
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}
}

// checkFinalStreamWireRequest decodes the request and checks its streaming and reasoning settings.
// It reports whether the request carries tools and whether it is acceptable.
func checkFinalStreamWireRequest(t *testing.T, r *http.Request) (bool, bool) {
	t.Helper()
	body, err := io.ReadAll(r.Body)
	if err != nil {
		t.Error(err)
		return false, false
	}
	var req finalStreamWireRequest
	if unmarshalErr := jsonv2.Unmarshal(body, &req); unmarshalErr != nil {
		t.Error(unmarshalErr)
		return false, false
	}
	if !req.Stream {
		t.Errorf("explicit reasoning changed: %s", body)
		return false, false
	}
	hasTools := len(req.Tools) > 0
	if hasTools {
		if req.Thinking.Type != "enabled" || req.Effort != "high" {
			t.Errorf("research reasoning changed: %s", body)
			return false, false
		}
	} else if req.Thinking.Type != "disabled" || req.Effort != "" {
		t.Errorf("final reasoning was not disabled: %s", body)
		return false, false
	}
	return hasTools, true
}

// writeFinalStreamFrame validates frame as JSON and writes it as one flushed SSE event.
func writeFinalStreamFrame(t *testing.T, w http.ResponseWriter, frame string) {
	t.Helper()
	var value any
	if unmarshalErr := jsonv2.Unmarshal([]byte(frame), &value); unmarshalErr != nil {
		t.Error(unmarshalErr)
		return
	}
	_, _ = fmt.Fprintf(w, "data: %s\n\n", frame)
	if flushErr := http.NewResponseController(w).Flush(); flushErr != nil {
		t.Error(flushErr)
	}
}
