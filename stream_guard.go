package loom

// Streaming degeneration guards adapted from yetone/alma (MIT License):
//   - reasoningLoopDetector: stops verbatim repetition loops inside reasoning streams
//   - runawayArgsDetector: stops streaming tool_call.arguments that degenerate into a
//     short repeating unit or exceed a hard per-call byte ceiling

import "strings"

const (
	reasoningLoopWindow     = 32 * 1024 // tail bytes scanned
	reasoningLoopNeedle     = 200       // trailing probe bytes
	reasoningLoopMinSpan    = 4000      // minimum contiguous exact-repeat span in bytes
	reasoningLoopMinRepeats = 4         // minimum consecutive copies of the period
	reasoningLoopCheckEvery = 512       // bytes between checks

	runawayArgWindow          = 16 * 1024  // trailing runes checked for short-period repetition
	runawayArgMaxPeriod       = 256        // maximum period in runes
	runawayArgCheckEvery      = 1024       // new runes between checks
	maxSingleToolCallArgBytes = 256 * 1024 // hard safety cap for non-periodic runaway payloads
)

const reasoningLoopMaxCandidates = 8

// isReasoningLooping reports whether s ends in one passage repeated verbatim:
// at least reasoningLoopMinRepeats consecutive copies covering at least
// reasoningLoopMinSpan bytes. It checks up to reasoningLoopMaxCandidates
// backward needle occurrences so a repeated 200-byte clause inside a longer
// period cannot mask the outer loop.
func isReasoningLooping(s string) bool {
	if len(s) > reasoningLoopWindow {
		s = s[len(s)-reasoningLoopWindow:]
	}
	n := len(s)
	if n < reasoningLoopMinSpan || n <= reasoningLoopNeedle {
		return false
	}
	needle := s[n-reasoningLoopNeedle:]
	maxPeriod := n / reasoningLoopMinRepeats
	searchEnd := n - 1
	for range reasoningLoopMaxCandidates {
		if searchEnd < reasoningLoopNeedle {
			return false
		}
		i := strings.LastIndex(s[:searchEnd], needle)
		if i < 0 {
			return false
		}
		period := n - reasoningLoopNeedle - i
		if period > maxPeriod {
			return false
		}
		if period > 0 {
			j := n - period - 1
			for j >= 0 && s[j] == s[j+period] {
				j--
			}
			span := n - (j + 1)
			if span >= reasoningLoopMinSpan && span >= reasoningLoopMinRepeats*period {
				return true
			}
		}
		searchEnd = i + reasoningLoopNeedle - 1
	}
	return false
}

// isRunawayRepeatingRunes reports whether the trailing runawayArgWindow runes
// consist solely of one repeating unit of length 1..runawayArgMaxPeriod.
func isRunawayRepeatingRunes(runes []rune) bool {
	if len(runes) < runawayArgWindow {
		return false
	}
	s := runes[len(runes)-runawayArgWindow:]
outer:
	for p := 1; p <= runawayArgMaxPeriod; p++ {
		for i := p; i < len(s); i++ {
			if s[i] != s[i-p] {
				continue outer
			}
		}
		return true
	}
	return false
}

type reasoningLoopGuard struct {
	lastCheckedLen int
}

func (g *reasoningLoopGuard) check(totalReasoning string) error {
	if len(totalReasoning) < reasoningLoopMinSpan {
		return nil
	}
	if len(totalReasoning)-g.lastCheckedLen < reasoningLoopCheckEvery {
		return nil
	}
	g.lastCheckedLen = len(totalReasoning)
	if isReasoningLooping(totalReasoning) {
		return ErrReasoningLoop
	}
	return nil
}

type runawayToolArgsGuard struct {
	byIndex map[int]*runawayArgState
}

type runawayArgState struct {
	totalBytes    int
	tailRunes     []rune
	seenRunes     int
	lastCheckedAt int
}

func (g *runawayToolArgsGuard) checkDelta(index int, argsDelta string) error {
	if argsDelta == "" {
		return nil
	}
	if g.byIndex == nil {
		g.byIndex = make(map[int]*runawayArgState)
	}
	st, ok := g.byIndex[index]
	if !ok {
		st = &runawayArgState{totalBytes: 0, tailRunes: nil, seenRunes: 0, lastCheckedAt: 0}
		g.byIndex[index] = st
	}
	st.totalBytes += len(argsDelta)
	if st.totalBytes > maxSingleToolCallArgBytes {
		return ErrRunawayToolArguments
	}
	deltaRunes := []rune(argsDelta)
	st.seenRunes += len(deltaRunes)
	st.tailRunes = append(st.tailRunes, deltaRunes...)
	if len(st.tailRunes) >= 2*runawayArgWindow {
		n := copy(st.tailRunes, st.tailRunes[len(st.tailRunes)-runawayArgWindow:])
		st.tailRunes = st.tailRunes[:n]
	}
	if st.seenRunes < runawayArgWindow || st.seenRunes-st.lastCheckedAt < runawayArgCheckEvery {
		return nil
	}
	st.lastCheckedAt = st.seenRunes
	if isRunawayRepeatingRunes(st.tailRunes) {
		return ErrRunawayToolArguments
	}
	return nil
}
