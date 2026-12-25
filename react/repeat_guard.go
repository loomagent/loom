package react

// Consecutive identical tool-call loop guard adapted from yetone/alma (MIT License,
// internal/turns/repeatcall.go).

import (
	"crypto/sha256"
	"encoding/json/jsontext"
	"fmt"
	"strings"

	"github.com/loomagent/loom"
)

// DefaultMaxConsecutiveRepeatedCalls is the default limit on consecutive
// identical executed tool calls (same tool name, canonicalized arguments, and
// identical result/error digest) before the loop guard ends the tool phase and
// soft-lands the run.
const DefaultMaxConsecutiveRepeatedCalls = 8

// reasonRepeatedToolCalls is the FinalizationReason when the repeat-call guard
// ends the tool phase so the run soft-lands on its next round.
const reasonRepeatedToolCalls = "repeated_tool_calls"

type repeatCallGuard struct {
	limit   int
	lastSig string
	streak  int
}

func newRepeatCallGuard(limit int) repeatCallGuard {
	if limit == 0 {
		limit = DefaultMaxConsecutiveRepeatedCalls
	}
	return repeatCallGuard{
		limit:   limit,
		lastSig: "",
		streak:  0,
	}
}

func (g *repeatCallGuard) observe(results []loom.ToolExecResult, executedPositions []int) bool {
	if g.limit < 0 {
		return false
	}
	for _, pos := range executedPositions {
		if pos < 0 || pos >= len(results) {
			continue
		}
		sig := repeatCallSignature(results[pos])
		if sig == g.lastSig {
			g.streak++
		} else {
			g.lastSig = sig
			g.streak = 1
		}
		if g.streak >= g.limit {
			return true
		}
	}
	return false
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
	val := jsontext.Value(trimmed)
	if err := val.Canonicalize(jsontext.CanonicalizeRawInts(false)); err != nil {
		return trimmed
	}
	return string(val)
}
