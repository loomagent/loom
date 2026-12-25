package loom_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/loomagent/loom"
)

func TestStreamGuardDetectsReasoningLoopInStepAndFinal(t *testing.T) {
	t.Parallel()

	phrase := strings.Repeat("Let me double-check the exact parameter constraints and verify every edge case carefully. ", 5) // ~440 bytes
	frames := make([]*loom.Chunk, 0, 20)
	for range 16 {
		frames = append(frames, &loom.Chunk{
			ReasoningContentDelta: phrase,
			ContentDelta:          "",
			ReasoningDetails:      nil,
			ToolCallDeltas:        nil,
			FinishReason:          "",
			Usage:                 nil,
			Model:                 "test/loop",
		})
	}
	frames = append(frames, &loom.Chunk{
		ContentDelta:          "answer",
		ReasoningContentDelta: "",
		ReasoningDetails:      nil,
		ToolCallDeltas:        nil,
		FinishReason:          loom.FinishReasonStop,
		Usage:                 nil,
		Model:                 "test/loop",
	})

	t.Run("step", func(t *testing.T) {
		t.Parallel()
		model := &finalStreamModel{frames: frames, err: nil, streamErr: nil, beforeRecv: nil, caps: loom.ModelCapabilities{StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}}
		_, err := loom.Run(t.Context(), func(ctx context.Context, w loom.TurnWriter, _ []loom.Turn, _ loom.UserMessage) error {
			_, stepErr := loom.StreamLLMToStep(ctx, w, "step", model, loom.ChatRequest{
				Messages:         []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("hi")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}},
				Tools:            nil,
				ToolChoice:       nil,
				Temperature:      nil,
				TopP:             nil,
				MaxTokens:        nil,
				Stop:             nil,
				ResponseFormat:   "",
				StructuredOutput: nil,
				Reasoning:        loom.Reasoning{Mode: loom.ReasoningModeEnabled, Effort: ""},
			})
			return stepErr
		}, loom.RunOptions{ConversationID: "reasoning-loop-step", Sinks: nil, StrictSink: false, History: nil, Input: loom.UserMessage{Parts: nil, Source: "", Purpose: ""}, TurnIndex: 0, Metadata: nil, OnSinkErr: nil, CaptureContent: false, AgentName: "", SpanAttributes: nil})
		if !errors.Is(err, loom.ErrReasoningLoop) {
			t.Fatalf("got err=%v, want ErrReasoningLoop", err)
		}
		if class, ok := loom.ErrorClassOf(err); !ok || class != loom.ErrorClassPermanent {
			t.Fatalf("ErrorClassOf = (%v, %v), want Permanent", class, ok)
		}
	})

	t.Run("final_answer", func(t *testing.T) {
		t.Parallel()
		model := &finalStreamModel{frames: frames, err: nil, streamErr: nil, beforeRecv: nil, caps: loom.ModelCapabilities{StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}}
		turn, err := loom.Run(t.Context(), func(ctx context.Context, w loom.TurnWriter, _ []loom.Turn, _ loom.UserMessage) error {
			_, finalErr := loom.StreamLLMToFinalAnswer(ctx, w, "final", model, loom.ChatRequest{
				Messages:         []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("hi")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}},
				Tools:            nil,
				ToolChoice:       nil,
				Temperature:      nil,
				TopP:             nil,
				MaxTokens:        nil,
				Stop:             nil,
				ResponseFormat:   "",
				StructuredOutput: nil,
				Reasoning:        loom.Reasoning{Mode: loom.ReasoningModeEnabled, Effort: ""},
			})
			return finalErr
		}, loom.RunOptions{ConversationID: "reasoning-loop-final", Sinks: nil, StrictSink: false, History: nil, Input: loom.UserMessage{Parts: nil, Source: "", Purpose: ""}, TurnIndex: 0, Metadata: nil, OnSinkErr: nil, CaptureContent: false, AgentName: "", SpanAttributes: nil})
		if !errors.Is(err, loom.ErrReasoningLoop) {
			t.Fatalf("got err=%v, want ErrReasoningLoop", err)
		}
		if turn.Status != loom.TurnStatusFailed {
			t.Fatalf("turn status = %s, want failed", turn.Status)
		}
	})
}

func TestStreamGuardAllowsLongNonRepeatingReasoning(t *testing.T) {
	t.Parallel()

	frames := make([]*loom.Chunk, 0, 121)
	for i := range 120 {
		frames = append(frames, &loom.Chunk{
			ReasoningContentDelta: fmt.Sprintf("Step %04d: evaluating unique hypothesis #%d with evidence token %x.\n", i, i*37, i*7919),
			ContentDelta:          "",
			ReasoningDetails:      nil,
			ToolCallDeltas:        nil,
			FinishReason:          "",
			Usage:                 nil,
			Model:                 "test/normal",
		})
	}
	frames = append(frames, &loom.Chunk{
		ContentDelta:          "clean final answer",
		ReasoningContentDelta: "",
		ReasoningDetails:      nil,
		ToolCallDeltas:        nil,
		FinishReason:          loom.FinishReasonStop,
		Usage:                 nil,
		Model:                 "test/normal",
	})

	model := &finalStreamModel{frames: frames, err: nil, streamErr: nil, beforeRecv: nil, caps: loom.ModelCapabilities{StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}}
	turn, err := loom.Run(t.Context(), func(ctx context.Context, w loom.TurnWriter, _ []loom.Turn, _ loom.UserMessage) error {
		_, finalErr := loom.StreamLLMToFinalAnswer(ctx, w, "final", model, loom.ChatRequest{
			Messages:         []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("hi")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}},
			Tools:            nil,
			ToolChoice:       nil,
			Temperature:      nil,
			TopP:             nil,
			MaxTokens:        nil,
			Stop:             nil,
			ResponseFormat:   "",
			StructuredOutput: nil,
			Reasoning:        loom.Reasoning{Mode: loom.ReasoningModeEnabled, Effort: ""},
		})
		return finalErr
	}, loom.RunOptions{ConversationID: "reasoning-normal-long", Sinks: nil, StrictSink: false, History: nil, Input: loom.UserMessage{Parts: nil, Source: "", Purpose: ""}, TurnIndex: 0, Metadata: nil, OnSinkErr: nil, CaptureContent: false, AgentName: "", SpanAttributes: nil})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if turn.Status != loom.TurnStatusCompleted {
		t.Fatalf("turn status = %s, want completed", turn.Status)
	}
}

func TestStreamGuardDetectsRunawayToolArguments(t *testing.T) {
	t.Parallel()

	t.Run("repeating_short_unit", func(t *testing.T) {
		t.Parallel()
		frames := []*loom.Chunk{
			{
				ToolCallDeltas:        []loom.ToolCallDelta{{Index: 0, ID: "c1", Name: "search", Arguments: `{"q":"`}},
				ContentDelta:          "",
				ReasoningContentDelta: "",
				ReasoningDetails:      nil,
				FinishReason:          "",
				Usage:                 nil,
				Model:                 "test/runaway",
			},
		}
		for range 20 {
			frames = append(frames, &loom.Chunk{
				ToolCallDeltas:        []loom.ToolCallDelta{{Index: 0, ID: "", Name: "", Arguments: strings.Repeat("ab", 512)}},
				ContentDelta:          "",
				ReasoningContentDelta: "",
				ReasoningDetails:      nil,
				FinishReason:          "",
				Usage:                 nil,
				Model:                 "test/runaway",
			})
		}
		model := &finalStreamModel{frames: frames, err: nil, streamErr: nil, beforeRecv: nil, caps: loom.ModelCapabilities{StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}}
		_, err := loom.Run(t.Context(), func(ctx context.Context, w loom.TurnWriter, _ []loom.Turn, _ loom.UserMessage) error {
			_, stepErr := loom.StreamLLMToStep(ctx, w, "step", model, loom.ChatRequest{
				Messages:         []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("hi")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}},
				Tools:            nil,
				ToolChoice:       nil,
				Temperature:      nil,
				TopP:             nil,
				MaxTokens:        nil,
				Stop:             nil,
				ResponseFormat:   "",
				StructuredOutput: nil,
				Reasoning:        loom.Reasoning{Mode: loom.ReasoningModeDisabled, Effort: ""},
			})
			return stepErr
		}, loom.RunOptions{ConversationID: "runaway-periodic", Sinks: nil, StrictSink: false, History: nil, Input: loom.UserMessage{Parts: nil, Source: "", Purpose: ""}, TurnIndex: 0, Metadata: nil, OnSinkErr: nil, CaptureContent: false, AgentName: "", SpanAttributes: nil})
		if !errors.Is(err, loom.ErrRunawayToolArguments) {
			t.Fatalf("got err=%v, want ErrRunawayToolArguments", err)
		}
		if class, ok := loom.ErrorClassOf(err); !ok || class != loom.ErrorClassPermanent {
			t.Fatalf("ErrorClassOf = (%v, %v), want Permanent", class, ok)
		}
	})

	t.Run("hard_byte_ceiling", func(t *testing.T) {
		t.Parallel()
		frames := make([]*loom.Chunk, 0, 300)
		for i := range 300 {
			frames = append(frames, &loom.Chunk{
				ToolCallDeltas:        []loom.ToolCallDelta{{Index: 0, ID: "c1", Name: "write", Arguments: fmt.Sprintf("chunk-%05d-%s", i, strings.Repeat(fmt.Sprintf("%03x", i), 340))}},
				ContentDelta:          "",
				ReasoningContentDelta: "",
				ReasoningDetails:      nil,
				FinishReason:          "",
				Usage:                 nil,
				Model:                 "test/ceiling",
			})
		}
		model := &finalStreamModel{frames: frames, err: nil, streamErr: nil, beforeRecv: nil, caps: loom.ModelCapabilities{StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}}
		_, err := loom.Run(t.Context(), func(ctx context.Context, w loom.TurnWriter, _ []loom.Turn, _ loom.UserMessage) error {
			_, stepErr := loom.StreamLLMToStep(ctx, w, "step", model, loom.ChatRequest{
				Messages:         []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("hi")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}},
				Tools:            nil,
				ToolChoice:       nil,
				Temperature:      nil,
				TopP:             nil,
				MaxTokens:        nil,
				Stop:             nil,
				ResponseFormat:   "",
				StructuredOutput: nil,
				Reasoning:        loom.Reasoning{Mode: loom.ReasoningModeDisabled, Effort: ""},
			})
			return stepErr
		}, loom.RunOptions{ConversationID: "runaway-ceiling", Sinks: nil, StrictSink: false, History: nil, Input: loom.UserMessage{Parts: nil, Source: "", Purpose: ""}, TurnIndex: 0, Metadata: nil, OnSinkErr: nil, CaptureContent: false, AgentName: "", SpanAttributes: nil})
		if !errors.Is(err, loom.ErrRunawayToolArguments) {
			t.Fatalf("got err=%v, want ErrRunawayToolArguments", err)
		}
	})
}
