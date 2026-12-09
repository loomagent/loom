package loom_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/loomagent/loom"
)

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

	newNamedTool := func() *loom.Tool {
		return loom.NewArgsTool(loom.MustArgsContract("duplicate"), "test", time.Minute, func(context.Context, loom.Args) (string, error) {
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
	if infos := registry.InfoList(); len(infos) != 1 {
		t.Fatalf("registry contents = %#v", infos)
	}
}

func TestToolRegistryRejectsToolsNotBuiltByAConstructor(t *testing.T) {
	t.Parallel()

	// A zero Tool has no timeout, so it must never reach a registry or run.
	if err := loom.NewToolRegistry().Register(&loom.Tool{}); err == nil || !strings.Contains(err.Error(), "not built") {
		t.Fatalf("zero tool registration error = %v", err)
	}
	if err := loom.NewToolRegistry().Register(nil); err == nil {
		t.Fatal("nil tool registration succeeded")
	}
	if _, err := (&loom.Tool{}).Invoke(t.Context(), "{}"); err == nil || !strings.Contains(err.Error(), "not built") {
		t.Fatalf("zero tool Invoke error = %v", err)
	}
}

func TestToolInfoIsAnIndependentCopy(t *testing.T) {
	t.Parallel()

	query := loom.String("query").Required().Desc("Query text.")
	tool := loom.NewArgsTool(loom.MustArgsContract("lookup", query), "Look up.", time.Minute, func(context.Context, loom.Args) (string, error) {
		return "ok", nil
	})
	params := tool.Info().Parameters
	params.Properties["query"].Description = "changed"
	params.Required = nil

	again := tool.Info()
	if again.Description != "Look up." || again.Parameters.Properties["query"].Description != "Query text." || len(again.Parameters.Required) != 1 {
		t.Fatalf("Info shares state with the tool: %+v", again)
	}
	if tool.Name() != "lookup" || tool.Timeout() != time.Minute {
		t.Fatalf("Name/Timeout = %q/%s", tool.Name(), tool.Timeout())
	}
}

func TestNewToolCopiesItsParameters(t *testing.T) {
	t.Parallel()

	params := &loom.Schema{Type: "object", Description: "original", ID: "", Schema: "", Properties: nil, PropertyOrder: nil, Required: nil, AdditionalProperties: nil, Items: nil, AllOf: nil, Enum: nil, Const: nil, Format: "", Pattern: "", Minimum: nil, Maximum: nil, ExclusiveMinimum: nil, ExclusiveMaximum: nil, MinLength: nil, MaxLength: nil, MinItems: nil, MaxItems: nil, UniqueItems: false, Examples: nil}
	tool := loom.NewTool("raw", "Raw JSON tool.", params, time.Minute, func(_ context.Context, argumentsJSON string) (string, error) {
		return argumentsJSON, nil
	})
	params.Description = "changed"
	if got := tool.Info().Parameters.Description; got != "original" {
		t.Fatalf("parameters description = %q, want the value at construction", got)
	}
	out, err := tool.Invoke(t.Context(), `{"a":1}`)
	if err != nil || out != `{"a":1}` {
		t.Fatalf("Invoke = %q, %v", out, err)
	}
}

func TestNewToolPanicsOnConfigurationMistakes(t *testing.T) {
	t.Parallel()

	ok := func(context.Context, string) (string, error) { return "", nil }
	cases := map[string]func(){
		"invalid name":       func() { loom.NewTool("Bad-Name", "", nil, time.Second, ok) },
		"zero timeout":       func() { loom.NewTool("tool", "", nil, 0, ok) },
		"negative timeout":   func() { loom.NewTool("tool", "", nil, -time.Second, ok) },
		"nil invoke":         func() { loom.NewTool("tool", "", nil, time.Second, nil) },
		"billable phase end": func() { loom.NewTool("tool", "", nil, time.Second, ok, loom.WithEndsToolPhase(), loom.WithBillable()) },
		"args zero timeout": func() {
			loom.NewArgsTool(loom.MustArgsContract("tool"), "", 0, func(context.Context, loom.Args) (string, error) { return "", nil })
		},
		"nil middleware":        func() { loom.WithMiddleware(nil) },
		"zero output limit":     func() { loom.WithMaxOutputBytes(0) },
		"negative output limit": func() { loom.WithMaxOutputBytes(-1) },
		"middleware returns nil": func() {
			loom.NewTool("tool", "", nil, time.Second, ok, loom.WithMiddleware(func(loom.InvokeFunc) loom.InvokeFunc { return nil }))
		},
		"With on a zero tool": func() { (&loom.Tool{}).With() },
		"With making a phase end billable": func() {
			loom.NewTool("tool", "", nil, time.Second, ok, loom.WithEndsToolPhase()).With(loom.WithBillable())
		},
	}
	for name, build := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			defer func() {
				if recover() == nil {
					t.Fatal("did not panic")
				}
			}()
			build()
		})
	}
}

func TestToolRegistryMaxTimeout(t *testing.T) {
	t.Parallel()

	ok := func(context.Context, string) (string, error) { return "", nil }
	if got := loom.NewToolRegistry().MaxTimeout(); got != 0 {
		t.Fatalf("empty registry MaxTimeout = %s, want 0", got)
	}
	registry := loom.NewToolRegistry(
		loom.NewTool("fast", "", nil, 10*time.Second, ok),
		loom.NewTool("slow", "", nil, 2*time.Minute, ok),
		loom.NewTool("medium", "", nil, 30*time.Second, ok),
	)
	if got := registry.MaxTimeout(); got != 2*time.Minute {
		t.Fatalf("MaxTimeout = %s, want 2m", got)
	}
	subset, err := registry.Subset([]string{"fast", "medium"})
	if err != nil {
		t.Fatal(err)
	}
	if got := subset.MaxTimeout(); got != 30*time.Second {
		t.Fatalf("subset MaxTimeout = %s, want 30s", got)
	}
}
