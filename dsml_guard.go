package loom

// DeepSeek DSML leaked tool-markup stream filter and recovery guard,
// adapted from yetone/alma (MIT License, g407_dsmlorphan.go & dsml.go DeepSeek subset).
//
// Scope is deliberately focused on DeepSeek V4 DSML markup (including double
// full-width bars `｜｜DSML｜｜`, ASCII bars with spaces `< | DSML | ...>`, and
// full-width angle brackets `＜｜DSML｜ ...＞`):
//   - Layer A (orphan closer filter): strips stray closing tags such as
//     `</｜｜DSML｜｜ parameter></｜｜DSML｜｜ invoke></｜｜DSML｜｜ calls>` in
//     streaming and unary output without delaying ordinary text.
//   - Layer B (block recovery / stripping):
//     * In tool-capable calls, recovers `<｜DSML｜ calls>...<｜DSML｜ invoke>`
//       blocks into structured ToolCalls ONLY when every invoked name is declared
//       in req.Tools (prose quoting undeclared markup is left untouched).
//     * In tool-free final delivery (StreamLLMToFinalAnswer), never recovers or
//       executes tools; strips both orphan closers and leaked DSML blocks so raw
//       XML never reaches user-facing final answers.

import (
	"context"
	jsonv2 "encoding/json/v2"
	"fmt"
	"log/slog"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
)

// LeakedMarkupObservation is an immutable diagnostic snapshot emitted when the
// DSML guard strips orphan closing tags, strips a leaked block in a final
// answer, or recovers declared tool calls from a leaked DSML block.
type LeakedMarkupObservation struct {
	Invocation     Invocation
	Phase          string // step, final_answer, unary
	Kind           string // dsml_orphan_closer, dsml_block_recovered, dsml_block_stripped
	RecoveredTools []string
}

// LeakedMarkupObserver receives leaked-markup observations. Panics are contained.
type LeakedMarkupObserver func(context.Context, LeakedMarkupObservation)

type leakedMarkupObserverHolder struct{ observer LeakedMarkupObserver }
type leakedMarkupObserverKey struct{}

var defaultLeakedMarkupObserver atomic.Pointer[leakedMarkupObserverHolder] //nolint:gochecknoglobals // mirrors SetTextIntegrityObserver
var dsmlFallbackCallSeq atomic.Uint64                                      //nolint:gochecknoglobals // unique IDs for unary DSML tool-call recovery

// SetLeakedMarkupObserver installs the process-wide diagnostic observer; nil disables it.
func SetLeakedMarkupObserver(observer LeakedMarkupObserver) {
	defaultLeakedMarkupObserver.Store(&leakedMarkupObserverHolder{observer: observer})
}

// WithLeakedMarkupObserver overrides the process observer for ctx, including explicit nil.
func WithLeakedMarkupObserver(ctx context.Context, observer LeakedMarkupObserver) context.Context {
	return context.WithValue(ctx, leakedMarkupObserverKey{}, leakedMarkupObserverHolder{observer: observer})
}

func emitLeakedMarkup(ctx context.Context, obs LeakedMarkupObservation) {
	var observer LeakedMarkupObserver
	if holder, ok := ctx.Value(leakedMarkupObserverKey{}).(leakedMarkupObserverHolder); ok {
		observer = holder.observer
	} else if holder := defaultLeakedMarkupObserver.Load(); holder != nil {
		observer = holder.observer
	}
	if observer == nil {
		return
	}
	obs.Invocation = InvocationFromContext(ctx)
	defer func() {
		if recovered := recover(); recovered != nil {
			slog.WarnContext(ctx, "loom: leaked markup observer panicked", "panic", recovered) //nolint:sloglint // library has no logger of its own; host configures default
		}
	}()
	observer(ctx, obs)
}

func emitLeakedMarkupEvent(ctx context.Context, phase, kind string, recoveredTools []string) {
	emitLeakedMarkup(ctx, LeakedMarkupObservation{
		Invocation:     InvocationFromContext(ctx),
		Phase:          phase,
		Kind:           kind,
		RecoveredTools: recoveredTools,
	})
}

var (
	// Matches orphan DSML closing tags with optional preceding whitespace/newlines:
	// e.g. `</｜DSML｜ parameter>`, `</｜｜DSML｜｜ calls>`, `＜/ | DSML | invoke＞`.
	dsmlOrphanCloserRE = regexp.MustCompile(`[ \t\r\n]*[<＜]\s*/\s*[|｜]+\s*DSML\s*[|｜]+\s*(?:parameter|invoke|function_calls|calls)\s*[>＞]`)

	// Matches a complete DSML calls block (`<｜DSML｜ calls>...` or `<｜DSML｜ function_calls>...`).
	dsmlCallsBlockRE = regexp.MustCompile(`(?s)[<＜]\s*[|｜]+\s*DSML\s*[|｜]+\s*(?:function_)?calls\s*[>＞](.*?)[<＜]\s*/\s*[|｜]+\s*DSML\s*[|｜]+\s*(?:function_)?calls\s*[>＞]`)

	// Matches an `<｜DSML｜ invoke name="...">...</｜DSML｜ invoke>` element inside a calls block.
	dsmlInvokeRE = regexp.MustCompile(`(?s)[<＜]\s*[|｜]+\s*DSML\s*[|｜]+\s*invoke\s+name\s*=\s*(?:"([^"]+)"|'([^']+)')\s*[>＞](.*?)[<＜]\s*/\s*[|｜]+\s*DSML\s*[|｜]+\s*invoke\s*[>＞]`)

	// Matches `<｜DSML｜ parameter name="..." string="true|false">...</｜DSML｜ parameter>`.
	dsmlParamRE = regexp.MustCompile(`(?s)[<＜]\s*[|｜]+\s*DSML\s*[|｜]+\s*parameter\s+([^>＞]+)[>＞](.*?)[<＜]\s*/\s*[|｜]+\s*DSML\s*[|｜]+\s*parameter\s*[>＞]`)

	dsmlAttrRE = regexp.MustCompile(`([A-Za-z_][A-Za-z0-9_]*)\s*=\s*(?:"([^"]*)"|'([^']*)')`)

	// Detects the opening of any DSML calls block (for streaming hold-back in final answers).
	dsmlCallsOpenRE = regexp.MustCompile(`[<＜]\s*[|｜]+\s*DSML\s*[|｜]+\s*(?:function_)?calls\s*[>＞]`)

	// Detects any DSML closing tag for calls/function_calls.
	dsmlCallsCloseRE = regexp.MustCompile(`[<＜]\s*/\s*[|｜]+\s*DSML\s*[|｜]+\s*(?:function_)?calls\s*[>＞]`)

	// Detects an invoke opener inside a buffered DSML calls block.
	dsmlInvokeOpenRE = regexp.MustCompile(`[<＜]\s*[|｜]+\s*DSML\s*[|｜]+\s*invoke\b`)
)

const (
	dsmlMaxHoldBytes      = 80
	dsmlBlockConfirmBytes = 256
	dsmlMaxBlockBytes     = 16 * 1024
)

func skipASCIIWS(rs []rune, i int) int {
	for i < len(rs) && (rs[i] == ' ' || rs[i] == '\t' || rs[i] == '\n' || rs[i] == '\r') {
		i++
	}
	return i
}

func consumeDSMLBars(rs []rune, i int) (int, bool) {
	start := i
	for i < len(rs) && (rs[i] == '|' || rs[i] == '｜') {
		i++
	}
	return i, i > start
}

// isDSMLTagPrefix reports whether s (starting at '<' or '＜') could still grow
// into a DSML opener or orphan closer as more streaming deltas arrive.
func isDSMLTagPrefix(s string) bool {
	if s == "" || len(s) > dsmlMaxHoldBytes {
		return false
	}
	rs := []rune(s)
	if rs[0] != '<' && rs[0] != '＜' {
		return false
	}
	i := skipASCIIWS(rs, 1)
	if i == len(rs) {
		return true
	}
	if rs[i] == '/' {
		if i = skipASCIIWS(rs, i+1); i == len(rs) {
			return true
		}
	}
	var hasBars bool
	if i, hasBars = consumeDSMLBars(rs, i); !hasBars {
		return false
	}
	if i = skipASCIIWS(rs, i); i == len(rs) {
		return true
	}
	const dsml = "DSML"
	for k := 0; k < len(dsml) && i < len(rs); k++ {
		if rs[i] != rune(dsml[k]) {
			return false
		}
		i++
	}
	if i = skipASCIIWS(rs, i); i == len(rs) {
		return true
	}
	if i, hasBars = consumeDSMLBars(rs, i); !hasBars {
		return false
	}
	// After `< [/] | DSML |`, hold until `>` / `＞` or length limit.
	for ; i < len(rs); i++ {
		if rs[i] == '>' || rs[i] == '＞' {
			return false
		}
	}
	return true
}

// dsmlFinalStreamFilter filters streaming content deltas in StreamLLMToFinalAnswer:
//   - strips orphan DSML closing tags immediately via minimal hold-back;
//   - strips complete leaked `<｜DSML｜ calls>...</｜DSML｜ calls>` blocks so raw
//     tool markup never reaches the user-visible final answer.
//
// Normal text without `<` / `＜` passes through with zero buffering delay.
type dsmlFinalStreamFilter struct {
	hold            string
	inBlock         bool
	blockBuf        strings.Builder
	blockLeadingWS  string
	blockOpenLen    int
	blockConfirmed  bool
	strippedOrphans bool
	strippedBlocks  bool
}

func (f *dsmlFinalStreamFilter) Feed(chunk string) string {
	if chunk == "" {
		return ""
	}
	if f.inBlock {
		f.blockBuf.WriteString(chunk)
		return f.drainBlock(false, len(chunk))
	}
	return f.process(f.hold+chunk, false)
}

func (f *dsmlFinalStreamFilter) Flush() string {
	if f.inBlock {
		return f.drainBlock(true, 0)
	}
	out := f.process(f.hold, true)
	f.hold = ""
	return out
}

func (f *dsmlFinalStreamFilter) resetBlock() {
	f.inBlock = false
	f.blockBuf.Reset()
	f.blockLeadingWS = ""
	f.blockOpenLen = 0
	f.blockConfirmed = false
}

func (f *dsmlFinalStreamFilter) drainBlock(final bool, addedBytes int) string {
	buf := f.blockBuf.String()
	scanFrom := 0
	if addedBytes > 0 {
		scanFrom = max(0, len(buf)-addedBytes-dsmlMaxHoldBytes)
	}
	if rel := dsmlCallsCloseRE.FindStringIndex(buf[scanFrom:]); rel != nil {
		rest := buf[scanFrom+rel[1]:]
		f.strippedBlocks = true
		f.resetBlock()
		return f.process(rest, final)
	}
	if !f.blockConfirmed {
		afterOpener := buf[f.blockOpenLen:]
		if dsmlInvokeOpenRE.MatchString(afterOpener) {
			f.blockConfirmed = true
		} else if len(afterOpener) > dsmlBlockConfirmBytes {
			// Ordinary prose mentioning an unclosed opener: emit the opener verbatim,
			// then continue scanning the tail for orphan closers or later DSML blocks.
			prefix := f.blockLeadingWS + buf[:f.blockOpenLen]
			tail := buf[f.blockOpenLen:]
			f.resetBlock()
			return prefix + f.process(tail, final)
		}
	}
	if !final {
		if f.blockConfirmed && len(buf) > dsmlMaxBlockBytes {
			// Keep memory bounded while continuing to watch for the closing tag.
			tail := buf[len(buf)-dsmlMaxHoldBytes:]
			f.blockBuf.Reset()
			f.blockBuf.WriteString(tail)
			f.blockOpenLen = 0
		}
		return ""
	}
	// Stream ended inside an unclosed block: drop only if it actually began a
	// DSML invoke structure or had nothing but whitespace after the opener;
	// otherwise flush prose verbatim so user-facing answers are never swallowed.
	if f.blockConfirmed || strings.TrimSpace(buf[f.blockOpenLen:]) == "" {
		f.strippedBlocks = true
		f.resetBlock()
		return ""
	}
	prefix := f.blockLeadingWS + buf[:f.blockOpenLen]
	tail := buf[f.blockOpenLen:]
	f.resetBlock()
	return prefix + f.process(tail, true)
}

func (f *dsmlFinalStreamFilter) process(s string, final bool) string {
	f.hold = ""
	var out strings.Builder
	for s != "" {
		// 1. Check earliest complete DSML calls opener or orphan closer.
		openLoc := dsmlCallsOpenRE.FindStringIndex(s)
		closeLoc := dsmlOrphanCloserRE.FindStringIndex(s)

		if openLoc != nil && (closeLoc == nil || openLoc[0] <= closeLoc[0]) {
			// Inline code quoting `<｜DSML｜ calls>` is prose, never a leaked tool block.
			if openLoc[0] > 0 && s[openLoc[0]-1] == '`' {
				out.WriteString(s[:openLoc[1]])
				s = s[openLoc[1]:]
				continue
			}
			before := s[:openLoc[0]]
			trimmed := strings.TrimRight(before, " \t\r\n")
			out.WriteString(trimmed)
			f.inBlock = true
			f.blockBuf.Reset()
			f.blockLeadingWS = before[len(trimmed):]
			f.blockOpenLen = openLoc[1] - openLoc[0]
			f.blockConfirmed = false
			blockSlice := s[openLoc[0]:]
			f.blockBuf.WriteString(blockSlice)
			out.WriteString(f.drainBlock(final, len(blockSlice)))
			return out.String()
		}
		if closeLoc != nil {
			out.WriteString(s[:closeLoc[0]])
			f.strippedOrphans = true
			s = s[closeLoc[1]:]
			continue
		}

		// 2. No complete tag in s. If streaming, check whether a suffix could still become one.
		if !final {
			if idx := findDSMLHoldStart(s); idx >= 0 {
				out.WriteString(s[:idx])
				f.hold = s[idx:]
				return out.String()
			}
		}
		out.WriteString(s)
		return out.String()
	}
	return out.String()
}

// findDSMLHoldStart returns the byte offset in s where a potentially incomplete
// DSML tag (including leading whitespace that orphan closer removal would eat)
// begins, or -1 if all of s can be flushed immediately.
func findDSMLHoldStart(s string) int {
	// Look backwards for '<' or '＜' within the tail hold window.
	scanStart := max(0, len(s)-dsmlMaxHoldBytes)
	for i := len(s) - 1; i >= scanStart; i-- {
		if s[i] == '<' || (i+2 < len(s) && s[i] == 0xef && s[i+1] == 0xbc && s[i+2] == 0x9c) {
			if isDSMLTagPrefix(s[i:]) {
				// Include immediately preceding spaces/newlines so orphan closer
				// cleanup removes the separator cleanly too.
				j := i
				for j > 0 && (s[j-1] == ' ' || s[j-1] == '\t' || s[j-1] == '\n' || s[j-1] == '\r') {
					j--
				}
				return j
			}
		}
	}
	return -1
}

type dsmlSanitizeResult struct {
	content         string
	recovered       []ToolCall
	recoveredNames  []string
	strippedBlocks  bool
	strippedOrphans bool
}

func scanStepDSML(content string, known map[string]struct{}, nextCallID func() string) dsmlSanitizeResult {
	var (
		out strings.Builder
		res dsmlSanitizeResult
	)
	stripOrphans := func(seg string) string {
		if dsmlOrphanCloserRE.MatchString(seg) {
			res.strippedOrphans = true
			return dsmlOrphanCloserRE.ReplaceAllString(seg, "")
		}
		return seg
	}
	pos := 0
	for _, loc := range dsmlCallsBlockRE.FindAllStringIndex(content, -1) {
		out.WriteString(stripOrphans(content[pos:loc[0]]))
		block := content[loc[0]:loc[1]]
		if len(known) == 0 {
			res.strippedBlocks = true
		} else if calls, ok := parseDSMLBlockCalls(block, known, nextCallID); ok && len(calls) > 0 {
			for _, c := range calls {
				res.recovered = append(res.recovered, c)
				res.recoveredNames = append(res.recoveredNames, c.Name)
			}
		} else {
			out.WriteString(block)
		}
		pos = loc[1]
	}
	out.WriteString(stripOrphans(content[pos:]))
	res.content = out.String()
	return res
}

// sanitizeStepDSML cleans orphan DSML closers and (when declaredTools is non-empty)
// recovers complete DSML tool-call blocks referencing declared tools into ToolCalls.
// Undeclared blocks kept as prose quotes are protected from orphan-closer stripping,
// and when declaredTools is empty complete DSML blocks are stripped cleanly.
func sanitizeStepDSML(ctx context.Context, phase string, resp *ChatResponse, declaredTools []ToolInfo, nextCallID func() string) {
	if resp == nil || resp.Content == "" || !strings.Contains(resp.Content, "DSML") {
		return
	}
	known := make(map[string]struct{}, len(declaredTools))
	for _, t := range declaredTools {
		known[t.Name] = struct{}{}
	}
	res := scanStepDSML(resp.Content, known, nextCallID)
	if len(res.recovered) > 0 {
		resp.Content = strings.TrimSpace(res.content)
		resp.ToolCalls = append(resp.ToolCalls, res.recovered...)
		if resp.FinishReason == "" || resp.FinishReason == FinishReasonStop {
			resp.FinishReason = FinishReasonToolCalls
		}
		emitLeakedMarkupEvent(ctx, phase, "dsml_block_recovered", res.recoveredNames)
	} else if res.strippedBlocks || res.strippedOrphans {
		resp.Content = strings.TrimSpace(res.content)
	}
	if res.strippedBlocks {
		emitLeakedMarkupEvent(ctx, phase, "dsml_block_stripped", nil)
	}
	if res.strippedOrphans {
		emitLeakedMarkupEvent(ctx, phase, "dsml_orphan_closer", nil)
	}
}

func parseDSMLBlockCalls(block string, known map[string]struct{}, nextCallID func() string) ([]ToolCall, bool) {
	matches := dsmlInvokeRE.FindAllStringSubmatch(block, -1)
	if len(matches) == 0 {
		return nil, false
	}
	calls := make([]ToolCall, 0, len(matches))
	for _, m := range matches {
		name := m[1]
		if name == "" {
			name = m[2]
		}
		name = strings.TrimSpace(name)
		if _, ok := known[name]; !ok {
			// Undeclared tool name: treat the whole block as prose quoting markup.
			return nil, false
		}
		argsJSON, err := parseDSMLInvokeParams(m[3])
		if err != nil {
			return nil, false
		}
		var id string
		if nextCallID != nil {
			id = nextCallID()
		} else {
			id = fmt.Sprintf("dsml_call_%d", dsmlFallbackCallSeq.Add(1))
		}
		calls = append(calls, ToolCall{ID: id, Name: name, Arguments: argsJSON})
	}
	return calls, true
}

func parseDSMLInvokeParams(body string) (string, error) {
	leftover := dsmlParamRE.ReplaceAllString(body, "")
	if strings.Contains(leftover, "DSML") {
		return "", fmt.Errorf("malformed DSML parameter block")
	}
	params := dsmlParamRE.FindAllStringSubmatch(body, -1)
	args := make(map[string]any, len(params))
	for _, p := range params {
		attrs := parseDSMLAttrs(p[1])
		key := strings.TrimSpace(attrs["name"])
		if key == "" {
			continue
		}
		valStr := stripOuterSingleNewlines(p[2])
		isString := !strings.EqualFold(strings.TrimSpace(attrs["string"]), "false")
		if isString {
			args[key] = valStr
			continue
		}
		// Non-string parameter: decode JSON literal (number, bool, array, object); fallback to string.
		var decoded any
		if err := jsonv2.Unmarshal([]byte(strings.TrimSpace(valStr)), &decoded); err == nil {
			args[key] = decoded
		} else if n, intErr := strconv.ParseInt(strings.TrimSpace(valStr), 10, 64); intErr == nil {
			args[key] = n
		} else {
			args[key] = valStr
		}
	}
	raw, err := jsonv2.Marshal(args, jsonv2.Deterministic(true))
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

func parseDSMLAttrs(raw string) map[string]string {
	out := make(map[string]string)
	for _, m := range dsmlAttrRE.FindAllStringSubmatch(raw, -1) {
		val := m[2]
		if val == "" && m[3] != "" {
			val = m[3]
		}
		out[m[1]] = val
	}
	return out
}

func stripOuterSingleNewlines(s string) string {
	if trimmed, ok := strings.CutPrefix(s, "\r\n"); ok {
		s = trimmed
	} else {
		s, _ = strings.CutPrefix(s, "\n")
	}
	if trimmed, ok := strings.CutSuffix(s, "\r\n"); ok {
		s = trimmed
	} else {
		s, _ = strings.CutSuffix(s, "\n")
	}
	return s
}
