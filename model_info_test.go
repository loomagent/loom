package loom_test

import (
	"context"
	jsonv2 "encoding/json/v2"
	"errors"
	"testing"

	"github.com/loomagent/loom"
)

type infoTestModel struct {
	loom.ChatModel

	info   loom.ModelInfo
	before func()
}

func (m *infoTestModel) ModelInfo() loom.ModelInfo { return m.info }
func (m *infoTestModel) Chat(ctx context.Context, req loom.ChatRequest) (*loom.ChatResponse, error) {
	if m.before != nil {
		m.before()
	}
	return m.ChatModel.Chat(ctx, req)
}
func (m *infoTestModel) Stream(ctx context.Context, req loom.ChatRequest) (loom.Stream, error) {
	if m.before != nil {
		m.before()
	}
	return m.ChatModel.Stream(ctx, req)
}

func TestDescribeModelKeepsUnknownIdentity(t *testing.T) {
	t.Parallel()

	for _, model := range []loom.ChatModel{nil, &fakeCallModel{name: "deepseek/same-alias", responses: nil, errs: nil, requests: nil, capabilities: loom.ModelCapabilities{StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}}} {
		if got := loom.DescribeModel(model); got != (loom.ModelInfo{Ref: loom.ModelRef{InstanceID: "", SnapshotID: ""}, Provider: "", RequestModel: ""}) {
			t.Fatalf("inferred binding: %+v", got)
		}
	}
	model := &infoTestModel{info: loom.ModelInfo{Ref: loom.ModelRef{InstanceID: "instance", SnapshotID: "snapshot"}, Provider: "test", RequestModel: "alias"}, ChatModel: nil, before: nil}
	info := loom.DescribeModel(model)
	info.Ref.SnapshotID = "modified"
	if loom.DescribeModel(model).Ref.SnapshotID != "snapshot" {
		t.Fatal("returned metadata aliases model")
	}
}

func TestCallModelCapturesEachFailoverTarget(t *testing.T) {
	t.Parallel()

	for _, paid := range []bool{false, true} {
		t.Run(map[bool]string{false: "unmetered failure", true: "paid failure"}[paid], func(t *testing.T) {
			t.Parallel()
			checkFailoverTargetCapture(t, paid)
		})
	}
}

// checkFailoverTargetCapture fails over from a primary model (optionally one
// that reported paid usage) and checks the recorded per-target metadata.
func checkFailoverTargetCapture(t *testing.T, paid bool) {
	t.Helper()
	sink := loom.NewMemorySink()
	failure := errors.New("primary failed")
	primaryInfo := loom.ModelInfo{Ref: loom.ModelRef{InstanceID: "account-A:alias", SnapshotID: "snapshot-A"}, Provider: "test", RequestModel: "alias"}
	fallbackInfo := loom.ModelInfo{Ref: loom.ModelRef{InstanceID: "account-B:alias", SnapshotID: "snapshot-B"}, Provider: "test", RequestModel: "alias"}
	var primaryResponse *loom.ChatResponse
	if paid {
		primaryResponse = &loom.ChatResponse{Model: "provider-revision-A", Usage: loom.Usage{PromptTokens: 7, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, Content: "", ReasoningContent: "", ReasoningDetails: nil, ToolCalls: nil, FinishReason: ""}
	}
	primary := &infoTestModel{ChatModel: &fakeCallModel{name: "test/alias", responses: []*loom.ChatResponse{primaryResponse}, errs: []error{failure}, requests: nil, capabilities: loom.ModelCapabilities{StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}}, info: primaryInfo, before: nil}
	fallback := &infoTestModel{ChatModel: &fakeCallModel{name: "test/alias", responses: []*loom.ChatResponse{{Content: "ok", Usage: loom.Usage{PromptTokens: 9, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, ReasoningContent: "", ReasoningDetails: nil, ToolCalls: nil, FinishReason: "", Model: ""}}, errs: nil, requests: nil, capabilities: loom.ModelCapabilities{StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}}, info: fallbackInfo, before: nil}
	// Metadata is captured before invocation, even with a mutable custom model.
	primary.before = func() { primary.info.Ref.SnapshotID = "reloaded" }
	_, err := loom.Run(t.Context(), func(ctx context.Context, w loom.TurnWriter, _ []loom.Turn, _ loom.UserMessage) error {
		_, err := loom.CallModel(ctx, "auxiliary.review", primary, loom.ChatRequest{Messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("question")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}}, Tools: nil, ToolChoice: nil, Temperature: nil, TopP: nil, MaxTokens: nil, Stop: nil, Reasoning: loom.Reasoning{Mode: "", Effort: ""}, ResponseFormat: "", StructuredOutput: nil}, loom.WithModelFailover(loom.FailoverConfig{
			GetFailoverModel: func(_ context.Context, attempt loom.FailoverAttempt) (loom.ChatModel, error) {
				if attempt.ModelInfo != primaryInfo || !errors.Is(attempt.Error, failure) {
					t.Fatalf("failed attempt lost identity: %+v", attempt)
				}
				return fallback, nil
			},
			ShouldFailover: nil,
		}))
		if err != nil {
			return err
		}
		return w.FinalAnswer(ctx, "done")
	}, loom.RunOptions{ConversationID: "identity", Sinks: []loom.Sink{sink}, Input: loom.TextUserMessage("question"), History: nil, TurnIndex: 0, Metadata: nil, OnSinkErr: nil, StrictSink: false, CaptureContent: false, AgentName: "", SpanAttributes: nil})
	if err != nil {
		t.Fatal(err)
	}
	assertFailoverTargetCalls(t, sink.LLMCalls(), paid, primaryInfo, fallbackInfo)
}

func assertFailoverTargetCalls(t *testing.T, calls []loom.LLMCalledEvent, paid bool, primaryInfo, fallbackInfo loom.ModelInfo) {
	t.Helper()
	wantCount := 1
	if paid {
		wantCount = 2
	}
	if len(calls) != wantCount {
		t.Fatalf("usage events=%d want %d", len(calls), wantCount)
	}
	last := calls[len(calls)-1]
	if last.ModelInfo != fallbackInfo || last.ProviderReportedModel != "" || last.Purpose != "auxiliary.review" {
		t.Fatalf("fallback attributed to wrong target: %+v", last)
	}
	if paid && (calls[0].ModelInfo != primaryInfo || calls[0].ProviderReportedModel != "provider-revision-A" || calls[0].Model != "provider-revision-A") {
		t.Fatalf("primary metadata changed: %+v", calls[0])
	}
	wire, err := jsonv2.Marshal(last)
	if err != nil {
		t.Fatal(err)
	}
	var roundtrip loom.LLMCalledEvent
	if unmarshalErr := jsonv2.Unmarshal(wire, &roundtrip); unmarshalErr != nil {
		t.Fatal(unmarshalErr)
	}
	if roundtrip.ModelInfo != fallbackInfo {
		t.Fatal("event lost binding on JSON roundtrip")
	}
	t.Logf("paid_primary=%t fallback_event=%s", paid, wire)
}

func TestStreamingEventsCaptureConfiguredTarget(t *testing.T) {
	t.Parallel()

	for _, final := range []bool{false, true} {
		for _, reported := range []string{"", "remote-revision"} {
			t.Run(map[bool]string{false: "research/", true: "final/"}[final]+reported, func(t *testing.T) {
				t.Parallel()
				checkStreamTargetCapture(t, final, reported)
			})
		}
	}
}

// checkStreamTargetCapture streams a research step or a final answer through a
// mutable custom model and checks the configured target was captured.
func checkStreamTargetCapture(t *testing.T, final bool, reported string) {
	t.Helper()
	sink := loom.NewMemorySink()
	info := loom.ModelInfo{Ref: loom.ModelRef{InstanceID: "account:alias", SnapshotID: "snapshot"}, Provider: "test", RequestModel: "alias"}
	model := &infoTestModel{ChatModel: &finalStreamModel{frames: []*loom.Chunk{{ContentDelta: "answer", ReasoningContentDelta: "", ReasoningDetails: nil, ToolCallDeltas: nil, FinishReason: "", Usage: nil, Model: ""}, {Model: reported, Usage: &loom.Usage{PromptTokens: 11, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, FinishReason: loom.FinishReasonStop, ContentDelta: "", ReasoningContentDelta: "", ReasoningDetails: nil, ToolCallDeltas: nil}}, err: nil, streamErr: nil, beforeRecv: nil, caps: loom.ModelCapabilities{StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}}, info: info, before: nil}
	model.before = func() { model.info.Ref.SnapshotID = "updated" }
	_, err := loom.Run(t.Context(), func(ctx context.Context, w loom.TurnWriter, _ []loom.Turn, _ loom.UserMessage) error {
		req := loom.ChatRequest{Messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("question")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}}, Reasoning: loom.Reasoning{Mode: loom.ReasoningModeDisabled, Effort: ""}, Tools: nil, ToolChoice: nil, Temperature: nil, TopP: nil, MaxTokens: nil, Stop: nil, ResponseFormat: "", StructuredOutput: nil}
		if final {
			_, err := loom.StreamLLMToFinalAnswer(ctx, w, "react.final", model, req)
			return err
		}
		resp, err := loom.StreamLLMToStep(ctx, w, "react.main", model, req)
		if err != nil {
			return err
		}
		return w.FinalAnswer(ctx, resp.Content)
	}, loom.RunOptions{ConversationID: "stream-identity", Sinks: []loom.Sink{sink}, Input: loom.TextUserMessage("question"), History: nil, TurnIndex: 0, Metadata: nil, OnSinkErr: nil, StrictSink: false, CaptureContent: false, AgentName: "", SpanAttributes: nil})
	if err != nil {
		t.Fatal(err)
	}
	calls := sink.LLMCalls()
	if len(calls) != 1 || calls[0].ModelInfo != info || calls[0].ProviderReportedModel != reported {
		t.Fatalf("stream metadata wrong: %+v", calls)
	}
}
