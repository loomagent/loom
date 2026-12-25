package contextpolicy_test

import (
	"strings"
	"testing"

	"github.com/loomagent/loom/contextpolicy"
)

func TestExtractIdentifiersAndFormatBlock(t *testing.T) {
	t.Parallel()

	text := strings.Join([]string{
		"Source citation wolo://src/3#12 confirmed revenue growth.",
		"See https://docs.example.com/v2/spec.html, and file `pkg/agent/loomexec/react_host.go`.",
		"Error code `ERR_42901` in commit `9f2e1c4a`.",
		"Plain word `hello` is not a handle.",
		"Updated mention of wolo://src/3#12 with final verified figure.",
	}, "\n")

	ids := contextpolicy.ExtractIdentifiers(text, 20)
	wantValues := []string{
		"wolo://src/3#12",
		"pkg/agent/loomexec/react_host.go",
		"https://docs.example.com/v2/spec.html",
		"ERR_42901",
		"9f2e1c4a",
	}
	if len(ids) != len(wantValues) {
		t.Fatalf("got %d identifiers (%+v), want %d", len(ids), ids, len(wantValues))
	}
	for i, want := range wantValues {
		if ids[i].Value != want {
			t.Fatalf("ids[%d].Value = %q, want %q", i, ids[i].Value, want)
		}
	}
	// Duplicate wolo://src/3#12 kept its earliest slot but updated its line to the latest mention.
	if !strings.Contains(ids[0].Line, "final verified figure") {
		t.Fatalf("expected latest mention line, got %q", ids[0].Line)
	}

	block := contextpolicy.FormatIdentifiersBlock(ids)
	if !strings.HasPrefix(block, "<identifiers>\n") || !strings.HasSuffix(block, "</identifiers>") {
		t.Fatalf("unexpected block framing:\n%s", block)
	}
	if !strings.Contains(block, "- wolo://src/3#12 | ") {
		t.Fatalf("expected wolo URI in block:\n%s", block)
	}
}

func TestExtractIdentifiersRespectsCapAndEmpty(t *testing.T) {
	t.Parallel()

	if got := contextpolicy.FormatIdentifiersBlock(nil); got != "" {
		t.Fatalf("FormatIdentifiersBlock(nil) = %q, want empty", got)
	}
	text := "`a/1`\n`b/2`\n`c/3`\n`d/4`"
	ids := contextpolicy.ExtractIdentifiers(text, 2)
	if len(ids) != 2 || ids[0].Value != "c/3" || ids[1].Value != "d/4" {
		t.Fatalf("capped ids = %+v, want [c/3 d/4]", ids)
	}
}
