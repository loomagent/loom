package loom_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/loomagent/loom"
)

type staticUnaryModel struct {
	resp *loom.ChatResponse
}

func (*staticUnaryModel) Name() string { return "deepseek/deepseek-v4-flash" }
func (*staticUnaryModel) Capabilities() loom.ModelCapabilities {
	return loom.ModelCapabilities{StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}
}
func (m *staticUnaryModel) Chat(context.Context, loom.ChatRequest) (*loom.ChatResponse, error) {
	cp := *m.resp
	return &cp, nil
}
func (*staticUnaryModel) Stream(context.Context, loom.ChatRequest) (loom.Stream, error) {
	return nil, errors.New("not implemented")
}

func TestDSMLFinalAnswerStripsOrphanClosersRuneByRune(t *testing.T) {
	t.Parallel()

	// Exact leaked suffix observed in production/dev DeepSeek V4.1 output.
	full := "以下是总结结论。\n</｜｜DSML｜｜ parameter>\n</｜｜DSML｜｜ invoke>\n</｜｜DSML｜｜ calls>"
	frames := make([]*loom.Chunk, 0, len([]rune(full))+1)
	for _, r := range full {
		frames = append(frames, &loom.Chunk{
			ContentDelta:          string(r),
			ReasoningContentDelta: "",
			ReasoningDetails:      nil,
			ToolCallDeltas:        nil,
			FinishReason:          "",
			Usage:                 nil,
			Model:                 "deepseek/v4-flash",
		})
	}
	frames = append(frames, &loom.Chunk{
		ContentDelta:          "",
		ReasoningContentDelta: "",
		ReasoningDetails:      nil,
		ToolCallDeltas:        nil,
		FinishReason:          loom.FinishReasonStop,
		Usage:                 nil,
		Model:                 "deepseek/v4-flash",
	})

	var mu sync.Mutex
	var obs []loom.LeakedMarkupObservation
	ctx := loom.WithLeakedMarkupObserver(t.Context(), func(_ context.Context, o loom.LeakedMarkupObservation) {
		mu.Lock()
		obs = append(obs, o)
		mu.Unlock()
	})

	model := &finalStreamModel{frames: frames, err: nil, streamErr: nil, beforeRecv: nil, caps: loom.ModelCapabilities{StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}}
	var resp *loom.ChatResponse
	turn, err := loom.Run(ctx, func(runCtx context.Context, w loom.TurnWriter, _ []loom.Turn, _ loom.UserMessage) error {
		var finalErr error
		resp, finalErr = loom.StreamLLMToFinalAnswer(runCtx, w, "final", model, loom.ChatRequest{
			Messages:         []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("summarize")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}},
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
		return finalErr
	}, loom.RunOptions{ConversationID: "dsml-orphan-final", Sinks: nil, StrictSink: false, History: nil, Input: loom.UserMessage{Parts: nil, Source: "", Purpose: ""}, TurnIndex: 0, Metadata: nil, OnSinkErr: nil, CaptureContent: false, AgentName: "", SpanAttributes: nil})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if turn.Status != loom.TurnStatusCompleted {
		t.Fatalf("status = %s, want completed", turn.Status)
	}
	if strings.Contains(resp.Content, "DSML") || strings.TrimSpace(resp.Content) != "以下是总结结论。" {
		t.Fatalf("resp.Content = %q, want trimmed %q without DSML", resp.Content, "以下是总结结论。")
	}
	if len(obs) != 1 || obs[0].Phase != "final_answer" || obs[0].Kind != "dsml_orphan_closer" {
		t.Fatalf("observations = %+v, want 1 dsml_orphan_closer", obs)
	}
}

func TestDSMLFinalAnswerStripsFullBlockAndPreservesNormalAngleBrackets(t *testing.T) {
	t.Parallel()

	t.Run("strips_complete_block_without_executing", func(t *testing.T) {
		t.Parallel()
		frames := []*loom.Chunk{
			{ContentDelta: "结论：x < 5 且 <b>OK</b>。", ReasoningContentDelta: "", ReasoningDetails: nil, ToolCallDeltas: nil, FinishReason: "", Usage: nil, Model: "deepseek/v4"},
			{ContentDelta: "\n<｜DSML｜ calls><｜DSML｜ invoke name=\"web_search\"><｜DSML｜ parameter name=\"q\">hi</｜DSML｜ parameter></｜DSML｜ invoke></｜DSML｜ calls>", ReasoningContentDelta: "", ReasoningDetails: nil, ToolCallDeltas: nil, FinishReason: "", Usage: nil, Model: "deepseek/v4"},
			{ContentDelta: "", ReasoningContentDelta: "", ReasoningDetails: nil, ToolCallDeltas: nil, FinishReason: loom.FinishReasonStop, Usage: nil, Model: "deepseek/v4"},
		}
		var obs []loom.LeakedMarkupObservation
		ctx := loom.WithLeakedMarkupObserver(t.Context(), func(_ context.Context, o loom.LeakedMarkupObservation) {
			obs = append(obs, o)
		})
		model := &finalStreamModel{frames: frames, err: nil, streamErr: nil, beforeRecv: nil, caps: loom.ModelCapabilities{StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}}
		var resp *loom.ChatResponse
		_, err := loom.Run(ctx, func(runCtx context.Context, w loom.TurnWriter, _ []loom.Turn, _ loom.UserMessage) error {
			var finalErr error
			resp, finalErr = loom.StreamLLMToFinalAnswer(runCtx, w, "final", model, loom.ChatRequest{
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
			return finalErr
		}, loom.RunOptions{ConversationID: "dsml-block-final", Sinks: nil, StrictSink: false, History: nil, Input: loom.UserMessage{Parts: nil, Source: "", Purpose: ""}, TurnIndex: 0, Metadata: nil, OnSinkErr: nil, CaptureContent: false, AgentName: "", SpanAttributes: nil})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if resp.Content != "结论：x < 5 且 <b>OK</b>。" {
			t.Fatalf("resp.Content = %q", resp.Content)
		}
		if len(obs) != 1 || obs[0].Kind != "dsml_block_stripped" {
			t.Fatalf("obs = %+v", obs)
		}
	})

	t.Run("block_only_becomes_empty_final_answer", func(t *testing.T) {
		t.Parallel()
		frames := []*loom.Chunk{
			{ContentDelta: "<｜DSML｜ calls><｜DSML｜ invoke name=\"web_search\"></｜DSML｜ invoke></｜DSML｜ calls>", ReasoningContentDelta: "", ReasoningDetails: nil, ToolCallDeltas: nil, FinishReason: loom.FinishReasonStop, Usage: nil, Model: "deepseek/v4"},
		}
		model := &finalStreamModel{frames: frames, err: nil, streamErr: nil, beforeRecv: nil, caps: loom.ModelCapabilities{StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}}
		_, err := loom.Run(t.Context(), func(runCtx context.Context, w loom.TurnWriter, _ []loom.Turn, _ loom.UserMessage) error {
			_, finalErr := loom.StreamLLMToFinalAnswer(runCtx, w, "final", model, loom.ChatRequest{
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
			return finalErr
		}, loom.RunOptions{ConversationID: "dsml-only-final", Sinks: nil, StrictSink: false, History: nil, Input: loom.UserMessage{Parts: nil, Source: "", Purpose: ""}, TurnIndex: 0, Metadata: nil, OnSinkErr: nil, CaptureContent: false, AgentName: "", SpanAttributes: nil})
		if !errors.Is(err, loom.ErrEmptyFinalAnswer) {
			t.Fatalf("got err=%v, want ErrEmptyFinalAnswer", err)
		}
	})

	t.Run("trailing_angle_bracket_flushes_at_eof", func(t *testing.T) {
		t.Parallel()
		frames := []*loom.Chunk{
			{ContentDelta: "value <", ReasoningContentDelta: "", ReasoningDetails: nil, ToolCallDeltas: nil, FinishReason: loom.FinishReasonStop, Usage: nil, Model: "deepseek/v4"},
		}
		model := &finalStreamModel{frames: frames, err: nil, streamErr: nil, beforeRecv: nil, caps: loom.ModelCapabilities{StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}}
		var resp *loom.ChatResponse
		_, err := loom.Run(t.Context(), func(runCtx context.Context, w loom.TurnWriter, _ []loom.Turn, _ loom.UserMessage) error {
			var finalErr error
			resp, finalErr = loom.StreamLLMToFinalAnswer(runCtx, w, "final", model, loom.ChatRequest{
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
			return finalErr
		}, loom.RunOptions{ConversationID: "dsml-trailing-lt", Sinks: nil, StrictSink: false, History: nil, Input: loom.UserMessage{Parts: nil, Source: "", Purpose: ""}, TurnIndex: 0, Metadata: nil, OnSinkErr: nil, CaptureContent: false, AgentName: "", SpanAttributes: nil})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if resp.Content != "value <" {
			t.Fatalf("resp.Content = %q, want %q", resp.Content, "value <")
		}
	})

	t.Run("unclosed_prose_mention_of_dsml_opener_is_never_swallowed", func(t *testing.T) {
		t.Parallel()
		want := "日志中的 `<｜DSML｜ calls>` 和裸写 <｜DSML｜ calls> 都是 DeepSeek 的内部标记，后面的详细说明绝不能被吞掉：" + strings.Repeat("正常解释正文。", 60)
		frames := []*loom.Chunk{
			{ContentDelta: want[:40], ReasoningContentDelta: "", ReasoningDetails: nil, ToolCallDeltas: nil, FinishReason: "", Usage: nil, Model: "deepseek/v4"},
			{ContentDelta: want[40:], ReasoningContentDelta: "", ReasoningDetails: nil, ToolCallDeltas: nil, FinishReason: loom.FinishReasonStop, Usage: nil, Model: "deepseek/v4"},
		}
		model := &finalStreamModel{frames: frames, err: nil, streamErr: nil, beforeRecv: nil, caps: loom.ModelCapabilities{StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}}
		var resp *loom.ChatResponse
		_, err := loom.Run(t.Context(), func(runCtx context.Context, w loom.TurnWriter, _ []loom.Turn, _ loom.UserMessage) error {
			var finalErr error
			resp, finalErr = loom.StreamLLMToFinalAnswer(runCtx, w, "final", model, loom.ChatRequest{
				Messages:         []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("explain dsml")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}},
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
			return finalErr
		}, loom.RunOptions{ConversationID: "dsml-prose-mention", Sinks: nil, StrictSink: false, History: nil, Input: loom.UserMessage{Parts: nil, Source: "", Purpose: ""}, TurnIndex: 0, Metadata: nil, OnSinkErr: nil, CaptureContent: false, AgentName: "", SpanAttributes: nil})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if resp.Content != want {
			t.Fatalf("prose mention was corrupted:\ngot:  %q\nwant: %q", resp.Content, want)
		}
	})
}

func TestDSMLFinalAnswerUnclosedProseOpenerStillStripsOrphanCloser(t *testing.T) {
	t.Parallel()
	frames := []*loom.Chunk{
		{ContentDelta: "说明：<｜DSML｜ calls> 这是正文提及，末尾漏出 </｜DSML｜ parameter>", ReasoningContentDelta: "", ReasoningDetails: nil, ToolCallDeltas: nil, FinishReason: loom.FinishReasonStop, Usage: nil, Model: "deepseek/v4"},
	}
	var obs []loom.LeakedMarkupObservation
	ctx := loom.WithLeakedMarkupObserver(t.Context(), func(_ context.Context, o loom.LeakedMarkupObservation) {
		obs = append(obs, o)
	})
	model := &finalStreamModel{frames: frames, err: nil, streamErr: nil, beforeRecv: nil, caps: loom.ModelCapabilities{StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}}
	var resp *loom.ChatResponse
	_, err := loom.Run(ctx, func(runCtx context.Context, w loom.TurnWriter, _ []loom.Turn, _ loom.UserMessage) error {
		var finalErr error
		resp, finalErr = loom.StreamLLMToFinalAnswer(runCtx, w, "final", model, loom.ChatRequest{
			Messages:         []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("explain")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}},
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
		return finalErr
	}, loom.RunOptions{ConversationID: "dsml-prose-plus-orphan", Sinks: nil, StrictSink: false, History: nil, Input: loom.UserMessage{Parts: nil, Source: "", Purpose: ""}, TurnIndex: 0, Metadata: nil, OnSinkErr: nil, CaptureContent: false, AgentName: "", SpanAttributes: nil})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if resp.Content != "说明：<｜DSML｜ calls> 这是正文提及，末尾漏出" {
		t.Fatalf("resp.Content = %q", resp.Content)
	}
	if len(obs) != 1 || obs[0].Kind != "dsml_orphan_closer" {
		t.Fatalf("obs = %+v, want 1 dsml_orphan_closer", obs)
	}
}

func TestDSMLStepRecoveryRecoversDeclaredTool(t *testing.T) {
	t.Parallel()

	leaked := "先查一下\n<｜DSML｜ calls>\n<｜DSML｜ invoke name=\"web_search\">\n<｜DSML｜ parameter name=\"query\" string=\"true\">go 1.27</｜DSML｜ parameter>\n<｜DSML｜ parameter name=\"limit\" string=\"false\">5</｜DSML｜ parameter>\n</｜DSML｜ invoke>\n</｜DSML｜ calls>"
	declared := []loom.ToolInfo{{Name: "web_search", Description: "search", Parameters: nil, Billable: false, EndsToolPhase: false}}

	var obs []loom.LeakedMarkupObservation
	ctx := loom.WithLeakedMarkupObserver(t.Context(), func(_ context.Context, o loom.LeakedMarkupObservation) {
		obs = append(obs, o)
	})
	frames := []*loom.Chunk{
		{ContentDelta: leaked, ReasoningContentDelta: "", ReasoningDetails: nil, ToolCallDeltas: nil, FinishReason: loom.FinishReasonStop, Usage: nil, Model: "deepseek/v4"},
	}
	model := &finalStreamModel{frames: frames, err: nil, streamErr: nil, beforeRecv: nil, caps: loom.ModelCapabilities{StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}}
	var resp *loom.ChatResponse
	_, err := loom.Run(ctx, func(runCtx context.Context, w loom.TurnWriter, _ []loom.Turn, _ loom.UserMessage) error {
		var stepErr error
		resp, stepErr = loom.StreamLLMToStep(runCtx, w, "step", model, loom.ChatRequest{
			Messages:         []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("find")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}},
			Tools:            declared,
			ToolChoice:       nil,
			Temperature:      nil,
			TopP:             nil,
			MaxTokens:        nil,
			Stop:             nil,
			ResponseFormat:   "",
			StructuredOutput: nil,
			Reasoning:        loom.Reasoning{Mode: loom.ReasoningModeDisabled, Effort: ""},
		})
		if stepErr != nil {
			return stepErr
		}
		return w.FinalAnswer(runCtx, "ok")
	}, loom.RunOptions{ConversationID: "dsml-step-recover", Sinks: nil, StrictSink: false, History: nil, Input: loom.UserMessage{Parts: nil, Source: "", Purpose: ""}, TurnIndex: 0, Metadata: nil, OnSinkErr: nil, CaptureContent: false, AgentName: "", SpanAttributes: nil})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(resp.ToolCalls) != 1 || resp.ToolCalls[0].Name != "web_search" {
		t.Fatalf("ToolCalls = %+v", resp.ToolCalls)
	}
	if resp.ToolCalls[0].Arguments != `{"limit":5,"query":"go 1.27"}` {
		t.Fatalf("Arguments = %s", resp.ToolCalls[0].Arguments)
	}
	if resp.FinishReason != loom.FinishReasonToolCalls {
		t.Fatalf("FinishReason = %s, want tool_calls", resp.FinishReason)
	}
	if resp.Content != "先查一下" {
		t.Fatalf("Content = %q", resp.Content)
	}
	if len(obs) != 1 || obs[0].Phase != "step" || obs[0].Kind != "dsml_block_recovered" || !slices.Equal(obs[0].RecoveredTools, []string{"web_search"}) {
		t.Fatalf("obs = %+v", obs)
	}
}

func TestDSMLUnaryIgnoresUndeclaredToolAndContainsObserverPanic(t *testing.T) {
	t.Parallel()

	leaked := "先查一下\n<｜DSML｜ calls>\n<｜DSML｜ invoke name=\"web_search\">\n<｜DSML｜ parameter name=\"query\" string=\"true\">go 1.27</｜DSML｜ parameter>\n</｜DSML｜ invoke>\n</｜DSML｜ calls>\n</｜｜DSML｜｜ calls>"
	ctx := loom.WithLeakedMarkupObserver(t.Context(), func(context.Context, loom.LeakedMarkupObservation) {
		panic("observer boom")
	})
	model := &staticUnaryModel{resp: &loom.ChatResponse{
		Content:          leaked,
		ReasoningContent: "",
		ReasoningDetails: nil,
		ToolCalls:        nil,
		FinishReason:     loom.FinishReasonStop,
		Usage:            loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0},
		Model:            "deepseek/v4",
	}}
	// Undeclared tool -> block stays untouched in prose (not recovered), while trailing orphan closer triggers observer panic containment.
	resp, err := loom.CallModel(ctx, "unary", model, loom.ChatRequest{
		Messages:         []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("explain")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}},
		Tools:            []loom.ToolInfo{{Name: "other_tool", Description: "other", Parameters: nil, Billable: false, EndsToolPhase: false}},
		ToolChoice:       nil,
		Temperature:      nil,
		TopP:             nil,
		MaxTokens:        nil,
		Stop:             nil,
		ResponseFormat:   "",
		StructuredOutput: nil,
		Reasoning:        loom.Reasoning{Mode: loom.ReasoningModeDisabled, Effort: ""},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(resp.ToolCalls) != 0 {
		t.Fatalf("undeclared tool must not be recovered: %+v", resp.ToolCalls)
	}
	// Undeclared block must stay intact (its own closing tags must NOT be stripped),
	// while the trailing orphan closer outside the block is stripped.
	if !strings.Contains(resp.Content, "</｜DSML｜ calls>") {
		t.Fatalf("undeclared block closers were corrupted: %q", resp.Content)
	}
	if strings.Contains(resp.Content, "</｜｜DSML｜｜ calls>") {
		t.Fatalf("trailing orphan closer should have been stripped: %q", resp.Content)
	}
}

func TestDSMLUnaryStripsWhenNoToolsAndGeneratesUniqueIDsAcrossBlocks(t *testing.T) {
	t.Parallel()

	block := "<｜DSML｜ calls><｜DSML｜ invoke name=\"web_search\"><｜DSML｜ parameter name=\"query\" string=\"true\">\n\nkeep-leading-newline\n</｜DSML｜ parameter></｜DSML｜ invoke></｜DSML｜ calls>"

	t.Run("no_declared_tools_strips_full_block", func(t *testing.T) {
		t.Parallel()
		model := &staticUnaryModel{resp: &loom.ChatResponse{
			Content:          "正文结果\n" + block,
			ReasoningContent: "",
			ReasoningDetails: nil,
			ToolCalls:        nil,
			FinishReason:     loom.FinishReasonStop,
			Usage:            loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0},
			Model:            "deepseek/v4",
		}}
		resp, err := loom.CallModel(t.Context(), "unary-notools", model, loom.ChatRequest{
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
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if resp.Content != "正文结果" || len(resp.ToolCalls) != 0 {
			t.Fatalf("got content=%q calls=%+v, want clean prose with no tool calls", resp.Content, resp.ToolCalls)
		}
	})

	t.Run("multiple_blocks_get_unique_ids_and_exact_newline_strip", func(t *testing.T) {
		t.Parallel()
		model := &staticUnaryModel{resp: &loom.ChatResponse{
			Content:          block + "\n" + block,
			ReasoningContent: "",
			ReasoningDetails: nil,
			ToolCalls:        nil,
			FinishReason:     loom.FinishReasonStop,
			Usage:            loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0},
			Model:            "deepseek/v4",
		}}
		resp, err := loom.CallModel(t.Context(), "unary-multi", model, loom.ChatRequest{
			Messages:         []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("hi")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}},
			Tools:            []loom.ToolInfo{{Name: "web_search", Description: "search", Parameters: nil, Billable: false, EndsToolPhase: false}},
			ToolChoice:       nil,
			Temperature:      nil,
			TopP:             nil,
			MaxTokens:        nil,
			Stop:             nil,
			ResponseFormat:   "",
			StructuredOutput: nil,
			Reasoning:        loom.Reasoning{Mode: loom.ReasoningModeDisabled, Effort: ""},
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(resp.ToolCalls) != 2 {
			t.Fatalf("ToolCalls = %+v, want 2", resp.ToolCalls)
		}
		if resp.ToolCalls[0].ID == resp.ToolCalls[1].ID {
			t.Fatalf("colliding call IDs: %q", resp.ToolCalls[0].ID)
		}
		if resp.ToolCalls[0].Arguments != `{"query":"\nkeep-leading-newline"}` {
			t.Fatalf("Arguments = %s, want preserved inner leading newline", resp.ToolCalls[0].Arguments)
		}
	})
}
