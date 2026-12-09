package loom_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/loomagent/loom"
)

// TextOf is the plain-text view of a message: its text parts in order, and nothing else.
func TestTextOf(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		parts []loom.ContentPart
		want  string
	}{
		{name: "no parts", parts: nil, want: ""},
		{name: "one text part", parts: []loom.ContentPart{loom.TextPart("hello")}, want: "hello"},
		{name: "text parts in order, nothing between them", parts: []loom.ContentPart{loom.TextPart("first "), loom.TextPart("second")}, want: "first second"},
		{
			name:  "an image is left out",
			parts: []loom.ContentPart{loom.TextPart("what is in "), loom.ImagePart("https://example.com/cat.png", "low"), loom.TextPart("this image?")},
			want:  "what is in this image?",
		},
		{name: "only an image", parts: []loom.ContentPart{loom.ImagePart("https://example.com/cat.png", "")}, want: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if got := loom.TextOf(tt.parts); got != tt.want {
				t.Fatalf("TextOf() = %q, want %q", got, tt.want)
			}
		})
	}
}

// A builder sets exactly the field its kind names, and an image with no detail chosen carries
// none, which is what tells the provider to keep its own default.
func TestContentPartBuilders(t *testing.T) {
	t.Parallel()

	if got := loom.TextPart("hello"); got != (loom.ContentPart{Type: loom.ContentText, Text: "hello", ImageURL: "", ImageDetail: ""}) {
		t.Fatalf("TextPart() = %+v", got)
	}
	const url = "https://example.com/cat.png"
	if got := loom.ImagePart(url, "low"); got != (loom.ContentPart{Type: loom.ContentImage, ImageURL: url, ImageDetail: "low", Text: ""}) {
		t.Fatalf("ImagePart() = %+v", got)
	}
	if got := loom.ImagePart(url, ""); got != (loom.ContentPart{Type: loom.ContentImage, ImageURL: url, Text: "", ImageDetail: ""}) {
		t.Fatalf("ImagePart() without a detail = %+v", got)
	}
}

func TestTextUserMessage(t *testing.T) {
	t.Parallel()

	got := loom.TextUserMessage("hello")
	if !slices.Equal(got.Parts, []loom.ContentPart{loom.TextPart("hello")}) {
		t.Fatalf("Parts = %#v, want the text as its one part", got.Parts)
	}
	if got.Source != loom.MessageSourceUnknown || got.Purpose != "" {
		t.Fatalf("a text message claims provenance it was not given: %+v", got)
	}
}

// This round's input reaches the model as it was given, images included, and keeps the
// provenance of every task input.
func TestHistoryToMessagesCarriesInputParts(t *testing.T) {
	t.Parallel()

	parts := []loom.ContentPart{loom.TextPart("what is in this image?"), loom.ImagePart("https://example.com/cat.png", "low")}
	msgs, err := loom.HistoryToMessages(nil, loom.UserMessage{Parts: parts, Source: loom.MessageSourceTerminalUser, Purpose: ""})
	if err != nil {
		t.Fatalf("HistoryToMessages: %v", err)
	}
	if len(msgs) != 1 {
		t.Fatalf("len=%d, want 1; msgs=%+v", len(msgs), msgs)
	}
	got := msgs[0]
	if got.Role != loom.RoleUser || !slices.Equal(got.Parts, parts) {
		t.Fatalf("input message = %+v, want its parts unchanged", got)
	}
	if got.Source() != loom.MessageSourceTerminalUser || !got.IsExternalUserMessage() {
		t.Fatalf("input message lost its provenance: %+v", got)
	}
}

// A part of a kind no provider can send is refused, and never left out of the message.
func TestValidateChatRequestRejectsUnknownContentPartType(t *testing.T) {
	t.Parallel()

	err := loom.ValidateChatRequest(loom.ChatRequest{Messages: []loom.Message{
		{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("task")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""},
		{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("and this: "), {Type: loom.ContentType("file"), ImageURL: "x", Text: "", ImageDetail: ""}}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""},
	}, Tools: nil, ToolChoice: nil, Temperature: nil, TopP: nil, MaxTokens: nil, Stop: nil, Reasoning: loom.Reasoning{Mode: "", Effort: ""}, ResponseFormat: "", StructuredOutput: nil})
	if err == nil || !strings.Contains(err.Error(), `message 1 uses unknown content part type "file"`) {
		t.Fatalf("error = %v, want the message and the part type named", err)
	}
	// It is not the missing-user failure, which callers match on.
	if errors.Is(err, loom.ErrMissingUserMessage) {
		t.Fatalf("an unknown part type was reported as a missing user message: %v", err)
	}
	if validateChatRequestErr := loom.ValidateChatRequest(loom.ChatRequest{Messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{
		loom.TextPart("task"), loom.ImagePart("https://example.com/cat.png", ""),
	}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}}, Tools: nil, ToolChoice: nil, Temperature: nil, TopP: nil, MaxTokens: nil, Stop: nil, Reasoning: loom.Reasoning{Mode: "", Effort: ""}, ResponseFormat: "", StructuredOutput: nil}); validateChatRequestErr != nil {
		t.Fatalf("text and image are known part types: %v", validateChatRequestErr)
	}
}
