package loom_test

import (
	"context"
	"strings"
	"testing"

	"github.com/loomagent/loom"
)

type registryTestTool struct {
	info *loom.ToolInfo
}

func (t *registryTestTool) Info(context.Context) (*loom.ToolInfo, error) { return t.info, nil }
func (*registryTestTool) Invoke(context.Context, string) (string, error) {
	return "", nil
}

// maxToolNameLength is the longest tool name ValidateToolName accepts.
const maxToolNameLength = 64

func TestValidateToolName(t *testing.T) {
	t.Parallel()

	for _, name := range []string{"a", "calculator", "web_search", "tool42", "tool_2", strings.Repeat("a", maxToolNameLength)} {
		if err := loom.ValidateToolName(name); err != nil {
			t.Errorf("ValidateToolName(%q): %v", name, err)
		}
	}
	for _, name := range []string{"", " web_search", "web_search ", "web-search", "web.search", "WebSearch", "1st_tool", "_private", "网页搜索", "name/with/slash", strings.Repeat("a", maxToolNameLength+1)} {
		if err := loom.ValidateToolName(name); err == nil {
			t.Errorf("ValidateToolName(%q) unexpectedly succeeded", name)
		}
	}
}

func TestToolRegistryRejectsDuplicateName(t *testing.T) {
	t.Parallel()

	newNamedTool := func() loom.Tool {
		return loom.NewArgsTool(loom.MustArgsContract("duplicate"), "test", func(context.Context, loom.Args) (string, error) {
			return "ok", nil
		})
	}
	registry := &loom.ToolRegistry{}
	if err := registry.Register(newNamedTool()); err != nil {
		t.Fatal(err)
	}
	if err := registry.Register(newNamedTool()); err == nil || !strings.Contains(err.Error(), "already registered") {
		t.Fatalf("duplicate registration error = %v", err)
	}
	infos, err := registry.InfoList(t.Context())
	if err != nil || len(infos) != 1 {
		t.Fatalf("registry contents = %#v, err = %v", infos, err)
	}
}

func TestToolRegistryValidatesCustomToolNameAndIdentity(t *testing.T) {
	t.Parallel()

	invalid := &registryTestTool{info: &loom.ToolInfo{Name: "invalid.name", Description: "", Parameters: nil, Billable: false, EndsToolPhase: false}}
	if err := loom.NewToolRegistry().Register(invalid); err == nil || !strings.Contains(err.Error(), "invalid tool name") {
		t.Fatalf("invalid custom tool error = %v", err)
	}

	mutable := &registryTestTool{info: &loom.ToolInfo{Name: "stable_name", Description: "", Parameters: nil, Billable: false, EndsToolPhase: false}}
	registry := loom.NewToolRegistry(mutable)
	mutable.info.Name = "changed_name"
	if _, err := registry.InfoList(t.Context()); err == nil || !strings.Contains(err.Error(), "now reports the name") {
		t.Fatalf("changed identity error = %v", err)
	}
}
