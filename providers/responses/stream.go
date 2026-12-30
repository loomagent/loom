package responses

import (
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"fmt"
	"io"
	"strings"

	"github.com/openai/openai-go/v4/packages/ssestream"
	openairesponses "github.com/openai/openai-go/v4/responses"

	"github.com/loomagent/loom"
)

type responsesStream struct {
	raw          *ssestream.Stream[openairesponses.ResponseStreamEventUnion]
	toolIndex    map[int64]int
	nextToolIdx  int
	hasToolCalls bool
	closed       bool
}

func newResponsesStream(raw *ssestream.Stream[openairesponses.ResponseStreamEventUnion]) *responsesStream {
	return &responsesStream{
		raw:          raw,
		toolIndex:    make(map[int64]int),
		nextToolIdx:  0,
		hasToolCalls: false,
		closed:       false,
	}
}

func (s *responsesStream) Recv() (*loom.Chunk, error) {
	if s.closed {
		return nil, io.EOF
	}
	for {
		if !s.raw.Next() {
			if err := s.raw.Err(); err != nil {
				return nil, fmt.Errorf("loom/responses: stream: %w", err)
			}
			return nil, io.EOF
		}
		chunk, emit, err := s.translateEvent(s.raw.Current())
		if err != nil {
			return nil, err
		}
		if emit {
			return chunk, nil
		}
	}
}

func (s *responsesStream) Close() error {
	if s.closed {
		return nil
	}
	s.closed = true
	return s.raw.Close()
}

func emptyChunk() *loom.Chunk {
	return &loom.Chunk{
		ContentDelta:          "",
		ReasoningContentDelta: "",
		ReasoningDetails:      nil,
		ToolCallDeltas:        nil,
		FinishReason:          "",
		Usage:                 nil,
		Model:                 "",
	}
}

func (s *responsesStream) translateEvent(ev openairesponses.ResponseStreamEventUnion) (*loom.Chunk, bool, error) {
	switch ev.Type {
	case "response.output_text.delta":
		c := emptyChunk()
		c.ContentDelta = ev.AsResponseOutputTextDelta().Delta
		return c, true, nil
	case "response.reasoning_text.delta":
		c := emptyChunk()
		c.ReasoningContentDelta = ev.AsResponseReasoningTextDelta().Delta
		return c, true, nil
	case "response.reasoning_summary_text.delta":
		c := emptyChunk()
		c.ReasoningContentDelta = ev.AsResponseReasoningSummaryTextDelta().Delta
		return c, true, nil
	case "response.output_item.added":
		c := s.translateItemAdded(ev.AsResponseOutputItemAdded())
		return c, c != nil, nil
	case "response.function_call_arguments.delta":
		return s.translateToolDelta(ev.AsResponseFunctionCallArgumentsDelta()), true, nil
	case "response.output_item.done":
		c := translateItemDone(ev.AsResponseOutputItemDone())
		return c, c != nil, nil
	case "response.completed", "response.incomplete":
		return s.translateTerminal(ev.Response), true, nil
	case "response.failed":
		return nil, false, fmt.Errorf("loom/responses: stream failed: %s (%s)", ev.Response.Error.Message, ev.Response.Error.Code)
	case "error":
		return nil, false, fmt.Errorf("loom/responses: stream error: %s (%s)", ev.Message, ev.Code)
	default:
		return nil, false, nil
	}
}

func (s *responsesStream) translateItemAdded(added openairesponses.ResponseOutputItemAddedEvent) *loom.Chunk {
	if added.Item.Type != "function_call" {
		return nil
	}
	fc := added.Item.AsFunctionCall()
	idx := s.assignToolIndex(added.OutputIndex)
	s.hasToolCalls = true
	c := emptyChunk()
	c.ToolCallDeltas = []loom.ToolCallDelta{{
		Index:     idx,
		ID:        fc.CallID,
		Name:      fc.Name,
		Arguments: fc.Arguments,
	}}
	return c
}

func (s *responsesStream) translateToolDelta(delta openairesponses.ResponseFunctionCallArgumentsDeltaEvent) *loom.Chunk {
	idx := s.assignToolIndex(delta.OutputIndex)
	s.hasToolCalls = true
	c := emptyChunk()
	c.ToolCallDeltas = []loom.ToolCallDelta{{
		Index:     idx,
		ID:        "",
		Name:      "",
		Arguments: delta.Delta,
	}}
	return c
}

func translateItemDone(done openairesponses.ResponseOutputItemDoneEvent) *loom.Chunk {
	if done.Item.Type != "reasoning" {
		return nil
	}
	raw := strings.TrimSpace(done.Item.RawJSON())
	if raw == "" {
		return nil
	}
	encoded, err := jsonv2.Marshal([]jsontext.Value{jsontext.Value(raw)})
	if err != nil {
		return nil
	}
	c := emptyChunk()
	c.ReasoningDetails = jsontext.Value(encoded)
	return c
}

func (s *responsesStream) translateTerminal(resp openairesponses.Response) *loom.Chunk {
	usage := translateUsage(resp.Usage)
	c := emptyChunk()
	c.FinishReason = deriveFinishReason(&resp, s.hasToolCalls)
	c.Usage = &usage
	c.Model = resp.Model
	return c
}

func (s *responsesStream) assignToolIndex(outputIndex int64) int {
	if idx, ok := s.toolIndex[outputIndex]; ok {
		return idx
	}
	idx := s.nextToolIdx
	s.nextToolIdx++
	s.toolIndex[outputIndex] = idx
	return idx
}
