package loom_test

import (
	"testing"

	"github.com/loomagent/loom"
)

func TestMessageProvenanceSeparatesTaskAndFrameworkUserRoles(t *testing.T) {
	t.Parallel()

	terminal := loom.NewTerminalUserMessage("question")
	scheduled := loom.NewTaskUserMessage(loom.MessageSourceScheduledTask, "scheduled question")
	status := loom.NewFrameworkUserMessage(loom.MessagePurposeRuntimeStatus, "same role, internal state")

	if terminal.Role != loom.RoleUser || !terminal.IsExternalUserMessage() || terminal.Source() != loom.MessageSourceTerminalUser {
		t.Fatalf("terminal message provenance = %#v", terminal)
	}
	if !scheduled.IsExternalUserMessage() || scheduled.Source() != loom.MessageSourceScheduledTask {
		t.Fatalf("scheduled message provenance = %#v", scheduled)
	}
	// A framework message carries a purpose but no trust as external input, and reading it
	// back needs only the accessors every Message has.
	if status.Role != loom.RoleUser || status.IsExternalUserMessage() ||
		status.Source() != loom.MessageSourceFramework || status.Purpose() != loom.MessagePurposeRuntimeStatus {
		t.Fatalf("framework message provenance = %#v", status)
	}
	if status.Name != "" {
		t.Fatalf("internal provenance must not use provider-facing Name: %#v", status)
	}
}

func TestUntaggedUserMessageIsNotTrustedAsExternal(t *testing.T) {
	t.Parallel()

	legacy := loom.Message{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("legacy question")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}
	if legacy.IsExternalUserMessage() || legacy.Source() != loom.MessageSourceUnknown {
		t.Fatalf("untagged user message must not be trusted as external: %#v", legacy)
	}
}
