package react

// Consecutive identical tool-call loop guard adapted from yetone/alma (MIT License,
// internal/turns/repeatcall.go).

import (
	"crypto/sha256"
	jsonv2 "encoding/json/v2"
	"fmt"
	"strings"

	"github.com/loomagent/loom"
)

// DefaultMaxConsecutiveRepeatedCalls is the default limit on consecutive
// identical executed tool calls (same tool name, canonicalized arguments, and
// identical result/error digest) before the loop guard triggers.
const DefaultMaxConsecutiveRepeatedCalls uint64 = 8

// reasonRepeatedToolCalls is the FinalizationReason when the repeat-call guard
// ends the tool phase for a streaming final answer.
const reasonRepeatedToolCalls = "repeated_tool_calls"

// RepeatedToolCallsError reports that a non-streaming ReAct run stopped after
// executing the same tool with identical arguments and receiving the same
// result consecutively without making progress.
type RepeatedToolCallsError struct {
	ToolName string
	Count    uint64
}

func (e *RepeatedToolCallsError) Error() string {
	return fmt.Sprintf("react: tool %q repeated %d consecutive times with identical arguments and output", e.ToolName, e.Count)
}

type repeatCallGuard struct {
	limit    uint64
	lastSig  string
	lastTool string
	streak   uint64
}

func newRepeatCallGuard(limit uint64) repeatCallGuard {
	if limit == 0 {
		limit = DefaultMaxConsecutiveRepeatedCalls
	}
	return repeatCallGuard{
		limit:    limit,
		lastSig:  "",
		lastTool: "",
		streak:   0,
	}
}

func (g *repeatCallGuard) observe(results []loom.ToolExecResult, executedPositions []int) (bool, string, uint64) {
	for _, pos := range executedPositions {
		if pos < 0 || pos >= len(results) {
			continue
		}
		res := results[pos]
		sig := repeatCallSignature(res)
		if sig == g.lastSig {
			g.streak++
		} else {
			g.lastSig = sig
			g.lastTool = res.Call.Name
			g.streak = 1
		}
		if g.streak >= g.limit {
			return true, g.lastTool, g.streak
		}
	}
	return false, "", 0
}

func repeatCallSignature(res loom.ToolExecResult) string {
	args := canonicalToolArgs(res.Call.Arguments)
	errText := ""
	if res.Err != nil {
		errText = res.Err.Error()
	}
	sum := sha256.Sum256([]byte(res.Output + "\x00" + errText))
	return fmt.Sprintf("%s\x00%s\x00%x", res.Call.Name, args, sum)
}

func canonicalToolArgs(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	var decoded any
	if err := jsonv2.Unmarshal([]byte(trimmed), &decoded); err != nil {
		return trimmed
	}
	out, err := jsonv2.Marshal(decoded, jsonv2.Deterministic(true))
	if err != nil {
		return trimmed
	}
	return string(out)
}
