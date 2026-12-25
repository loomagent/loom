package contextpolicy

// Deterministic identifier extraction for context compaction checklists,
// adapted from yetone/alma (MIT License, internal/compaction/identifiers.go).

import (
	"regexp"
	"strings"
	"unicode/utf8"
)

// DefaultMaxIdentifiers is the default cap on identifiers returned by
// [ExtractIdentifiers].
const DefaultMaxIdentifiers = 200

const (
	maxIdentifierLineRunes = 160
	maxIdentifierSpanRunes = 200
)

var (
	identBacktickRe  = regexp.MustCompile("`([^`\n]+)`")
	identURIRe       = regexp.MustCompile(`[a-zA-Z][a-zA-Z0-9+.-]{1,15}://[A-Za-z0-9\-._~:/?#\[\]@!$&'*+,;=%]+`)
	identURITailRe   = regexp.MustCompile(`[.,;:!?)'"\]]+$`)
	identCodeTokenRe = regexp.MustCompile(`\b[A-Z][A-Z0-9]{1,15}_[A-Z0-9_]{2,40}\b`)
	identHexRe       = regexp.MustCompile(`^[0-9a-f]{7,40}$`)
	identDigitRe     = regexp.MustCompile(`[0-9]`)
	identNumRe       = regexp.MustCompile(`[0-9]{3,}`)
	identNameRe      = regexp.MustCompile(`^[A-Za-z0-9]+(?:[-_.][A-Za-z0-9]+)+$`)
)

// Identifier is a critical handle and the bounded line where it was last
// mentioned in the compacted region.
type Identifier struct {
	Value string `json:"value"`
	Line  string `json:"line"`
}

func looksLikeHandle(v string) bool {
	n := utf8.RuneCountInString(v)
	if n < 2 || n > maxIdentifierSpanRunes || strings.ContainsAny(v, " \t\r\n\f\v") {
		return false
	}
	if identHexRe.MatchString(v) && identDigitRe.MatchString(v) {
		return true
	}
	return strings.ContainsAny(v, "/:") || identNumRe.MatchString(v) || identNameRe.MatchString(v)
}

func lineHandleValues(line string) []string {
	var values []string
	for _, m := range identBacktickRe.FindAllStringSubmatch(line, -1) {
		values = append(values, strings.Trim(m[1], " \t\r\f\v"))
	}
	for _, m := range identURIRe.FindAllString(line, -1) {
		values = append(values, identURITailRe.ReplaceAllString(m, ""))
	}
	values = append(values, identCodeTokenRe.FindAllString(line, -1)...)
	return values
}

func truncateIdentifierLine(line string) string {
	count := 0
	cutAt := -1
	for offset := range line {
		if count == maxIdentifierLineRunes-1 {
			cutAt = offset
		}
		if count == maxIdentifierLineRunes {
			return line[:cutAt] + "…"
		}
		count++
	}
	return line
}

// ExtractIdentifiers scans text line by line and extracts up to limit
// deterministic handles (HTTP/custom-scheme URIs such as wolo://src/n#k,
// backtick code spans, error codes, and identifier-like tokens). Duplicate
// values are collapsed to their latest mention line while preserving oldest-first
// discovery order.
func ExtractIdentifiers(text string, limit int) []Identifier {
	if limit <= 0 {
		limit = DefaultMaxIdentifiers
	}
	var order []string
	byValue := make(map[string]Identifier)

	for raw := range strings.SplitSeq(text, "\n") {
		line := strings.Trim(raw, " \t\r\f\v")
		if line == "" {
			continue
		}
		shown := truncateIdentifierLine(line)
		for _, v := range lineHandleValues(line) {
			if !looksLikeHandle(v) {
				continue
			}
			if _, exists := byValue[v]; !exists {
				order = append(order, v)
			}
			byValue[v] = Identifier{Value: v, Line: shown}
		}
	}

	if len(order) > limit {
		// Keep the most recently discovered handles when over budget.
		order = order[len(order)-limit:]
	}
	out := make([]Identifier, 0, len(order))
	for _, v := range order {
		out = append(out, byValue[v])
	}
	return out
}

// FormatIdentifiersBlock renders identifiers into a deterministic `<identifiers>`
// checklist block suitable for appending to a compaction prompt.
func FormatIdentifiersBlock(ids []Identifier) string {
	if len(ids) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("<identifiers>\n")
	for _, id := range ids {
		b.WriteString("- ")
		b.WriteString(id.Value)
		if id.Line != "" && id.Line != id.Value {
			b.WriteString(" | ")
			b.WriteString(id.Line)
		}
		b.WriteByte('\n')
	}
	b.WriteString("</identifiers>")
	return b.String()
}
