package loom_test

import (
	"testing"
	"time"

	"github.com/loomagent/loom"
)

func TestHistoryToMessages_ReasoningPairing(t *testing.T) {
	t.Parallel()

	history := []loom.Turn{
		{
			Index:  0,
			Status: loom.TurnStatusCompleted,
			Items: []loom.Item{
				{Kind: loom.ItemKindUserMessage, Text: "find AI tools", Index: 0, Path: "", Status: "", MessageSource: "", MessagePurpose: "", Label: "", ToolName: "", ToolCallID: "", Arguments: "", Output: "", Error: nil, Children: nil, Usage: loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, StartedAt: time.Time{}, UpdatedAt: time.Time{}},
				{Kind: loom.ItemKindReasoning, Text: "search first", Index: 0, Path: "", Status: "", MessageSource: "", MessagePurpose: "", Label: "", ToolName: "", ToolCallID: "", Arguments: "", Output: "", Error: nil, Children: nil, Usage: loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, StartedAt: time.Time{}, UpdatedAt: time.Time{}},
				{Kind: loom.ItemKindToolCall, ToolCallID: "c1", ToolName: "web_search", Arguments: `{"q":"ai"}`, Index: 0, Path: "", Status: "", Text: "", MessageSource: "", MessagePurpose: "", Label: "", Output: "", Error: nil, Children: nil, Usage: loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, StartedAt: time.Time{}, UpdatedAt: time.Time{}},
				{Kind: loom.ItemKindToolResult, ToolCallID: "c1", Output: `{"r":[...]}`, Index: 0, Path: "", Status: "", Text: "", MessageSource: "", MessagePurpose: "", Label: "", ToolName: "", Arguments: "", Error: nil, Children: nil, Usage: loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, StartedAt: time.Time{}, UpdatedAt: time.Time{}},
				{Kind: loom.ItemKindReasoning, Text: "good results, summarize", Index: 0, Path: "", Status: "", MessageSource: "", MessagePurpose: "", Label: "", ToolName: "", ToolCallID: "", Arguments: "", Output: "", Error: nil, Children: nil, Usage: loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, StartedAt: time.Time{}, UpdatedAt: time.Time{}},
				{Kind: loom.ItemKindFinalAnswer, Text: "found 5 tools", Status: loom.ItemStatusCompleted, Index: 0, Path: "", MessageSource: "", MessagePurpose: "", Label: "", ToolName: "", ToolCallID: "", Arguments: "", Output: "", Error: nil, Children: nil, Usage: loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, StartedAt: time.Time{}, UpdatedAt: time.Time{}},
			},
			Path:           "",
			ConversationID: "",
			CloseReason:    nil,
			Usage:          loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0},
			Metadata:       nil,
			CreatedAt:      time.Time{},
			UpdatedAt:      time.Time{},
		},
	}
	msgs, err := loom.HistoryToMessages(history, loom.TextUserMessage("find one more"))
	if err != nil {
		t.Fatalf("HistoryToMessages: %v", err)
	}

	// Expect five:
	//   [0] user=find AI tools
	//   [1] assistant reasoning=search first, tool_calls=[c1]
	//   [2] tool callID=c1 content="{r:[...]}"
	//   [3] assistant reasoning=good results summarize, content=found 5 tools
	//   [4] user=find one more
	if len(msgs) != 5 {
		t.Fatalf("len=%d, want 5; msgs=%+v", len(msgs), msgs)
	}
	if msgs[0].Role != loom.RoleUser || loom.TextOf(msgs[0].Parts) != "find AI tools" {
		t.Errorf("msg[0]: %+v", msgs[0])
	}
	if msgs[1].Role != loom.RoleAssistant || msgs[1].ReasoningContent != "search first" || len(msgs[1].ToolCalls) != 1 {
		t.Errorf("msg[1]: %+v", msgs[1])
	}
	if msgs[1].ToolCalls[0].ID != "c1" || msgs[1].ToolCalls[0].Name != "web_search" {
		t.Errorf("msg[1].ToolCalls[0]: %+v", msgs[1].ToolCalls[0])
	}
	if msgs[2].Role != loom.RoleTool || msgs[2].ToolCallID != "c1" {
		t.Errorf("msg[2]: %+v", msgs[2])
	}
	if msgs[3].Role != loom.RoleAssistant || msgs[3].ReasoningContent != "good results, summarize" || loom.TextOf(msgs[3].Parts) != "found 5 tools" {
		t.Errorf("msg[3]: %+v", msgs[3])
	}
	if msgs[4].Role != loom.RoleUser || loom.TextOf(msgs[4].Parts) != "find one more" {
		t.Errorf("msg[4]: %+v", msgs[4])
	}
}

func TestHistoryToMessages_StepNesting(t *testing.T) {
	t.Parallel()

	history := []loom.Turn{
		{
			Status: loom.TurnStatusCompleted,
			Items: []loom.Item{
				{Kind: loom.ItemKindUserMessage, Text: "Q", Index: 0, Path: "", Status: "", MessageSource: "", MessagePurpose: "", Label: "", ToolName: "", ToolCallID: "", Arguments: "", Output: "", Error: nil, Children: nil, Usage: loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, StartedAt: time.Time{}, UpdatedAt: time.Time{}},
				{Kind: loom.ItemKindStep, Label: "research", Children: []loom.Item{
					{Kind: loom.ItemKindReasoning, Text: "R1", Index: 0, Path: "", Status: "", MessageSource: "", MessagePurpose: "", Label: "", ToolName: "", ToolCallID: "", Arguments: "", Output: "", Error: nil, Children: nil, Usage: loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, StartedAt: time.Time{}, UpdatedAt: time.Time{}},
					{Kind: loom.ItemKindStep, Label: "round 1", Children: []loom.Item{
						{Kind: loom.ItemKindToolCall, ToolCallID: "c1", ToolName: "t", Arguments: "{}", Index: 0, Path: "", Status: "", Text: "", MessageSource: "", MessagePurpose: "", Label: "", Output: "", Error: nil, Children: nil, Usage: loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, StartedAt: time.Time{}, UpdatedAt: time.Time{}},
						{Kind: loom.ItemKindToolResult, ToolCallID: "c1", Output: "out", Index: 0, Path: "", Status: "", Text: "", MessageSource: "", MessagePurpose: "", Label: "", ToolName: "", Arguments: "", Error: nil, Children: nil, Usage: loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, StartedAt: time.Time{}, UpdatedAt: time.Time{}},
					}, Index: 0, Path: "", Status: "", Text: "", MessageSource: "", MessagePurpose: "", ToolName: "", ToolCallID: "", Arguments: "", Output: "", Error: nil, Usage: loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, StartedAt: time.Time{}, UpdatedAt: time.Time{}},
				}, Index: 0, Path: "", Status: "", Text: "", MessageSource: "", MessagePurpose: "", ToolName: "", ToolCallID: "", Arguments: "", Output: "", Error: nil, Usage: loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, StartedAt: time.Time{}, UpdatedAt: time.Time{}},
				{Kind: loom.ItemKindFinalAnswer, Text: "A", Status: loom.ItemStatusCompleted, Index: 0, Path: "", MessageSource: "", MessagePurpose: "", Label: "", ToolName: "", ToolCallID: "", Arguments: "", Output: "", Error: nil, Children: nil, Usage: loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, StartedAt: time.Time{}, UpdatedAt: time.Time{}},
			},
			Index:          0,
			Path:           "",
			ConversationID: "",
			CloseReason:    nil,
			Usage:          loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0},
			Metadata:       nil,
			CreatedAt:      time.Time{},
			UpdatedAt:      time.Time{},
		},
	}
	msgs, err := loom.HistoryToMessages(history, loom.TextUserMessage("Q2"))
	if err != nil {
		t.Fatalf("HistoryToMessages: %v", err)
	}
	// Expect:
	//   [0] user="Q"
	//   [1] assistant reasoning="R1" tool_calls=[c1]
	//   [2] tool callID=c1
	//   [3] assistant content="A"
	//   [4] user="Q2"
	if len(msgs) != 5 {
		t.Fatalf("len=%d, want 5; msgs=%+v", len(msgs), msgs)
	}
	if msgs[1].ReasoningContent != "R1" || len(msgs[1].ToolCalls) != 1 {
		t.Errorf("msg[1]: %+v", msgs[1])
	}
	if loom.TextOf(msgs[3].Parts) != "A" || msgs[3].ReasoningContent != "" {
		t.Errorf("msg[3]: %+v", msgs[3])
	}
}

func TestHistoryToMessages_OnlyInput(t *testing.T) {
	t.Parallel()

	msgs, err := loom.HistoryToMessages(nil, loom.TextUserMessage("hi"))
	if err != nil {
		t.Fatalf("HistoryToMessages: %v", err)
	}
	if len(msgs) != 1 || msgs[0].Role != loom.RoleUser || loom.TextOf(msgs[0].Parts) != "hi" {
		t.Errorf("got %+v", msgs)
	}
}

func TestHistoryToMessages_RejectsNonCompletedHistory(t *testing.T) {
	t.Parallel()

	cases := []loom.TurnStatus{
		loom.TurnStatusQueued,
		loom.TurnStatusInProgress,
		loom.TurnStatusCancelled,
		loom.TurnStatusFailed,
		"",
	}
	for _, status := range cases {
		_, err := loom.HistoryToMessages([]loom.Turn{
			{
				Index:  1,
				Status: status,
				Items: []loom.Item{
					{Kind: loom.ItemKindUserMessage, Text: "Q", Index: 0, Path: "", Status: "", MessageSource: "", MessagePurpose: "", Label: "", ToolName: "", ToolCallID: "", Arguments: "", Output: "", Error: nil, Children: nil, Usage: loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}, StartedAt: time.Time{}, UpdatedAt: time.Time{}},
				},
				Path:           "",
				ConversationID: "",
				CloseReason:    nil,
				Usage:          loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0},
				Metadata:       nil,
				CreatedAt:      time.Time{},
				UpdatedAt:      time.Time{},
			},
		}, loom.TextUserMessage("Q2"))
		if err == nil {
			t.Fatalf("status=%q: want error", status)
		}
	}
}
