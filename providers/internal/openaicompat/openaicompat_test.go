package openaicompat_test

import (
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"reflect"
	"strings"
	"testing"

	"github.com/openai/openai-go/v4"

	"github.com/loomagent/loom"
	"github.com/loomagent/loom/providers/internal/openaicompat"
)

func TestTools(t *testing.T) {
	t.Parallel()

	if tools, err := openaicompat.Tools(nil); err != nil || tools != nil {
		t.Fatalf("nil tools = %v (%v)", tools, err)
	}

	tools, err := openaicompat.Tools([]*loom.ToolInfo{
		nil,
		{Name: "search", Description: "Search.", Parameters: &loom.Schema{
			Type:                 "object",
			Properties:           map[string]*loom.Schema{"q": {Type: "string", ID: "", Schema: "", Properties: nil, PropertyOrder: nil, Required: nil, AdditionalProperties: nil, Items: nil, AllOf: nil, Enum: nil, Const: nil, Format: "", Pattern: "", Minimum: nil, Maximum: nil, ExclusiveMinimum: nil, ExclusiveMaximum: nil, MinLength: nil, MaxLength: nil, MinItems: nil, MaxItems: nil, UniqueItems: false, Description: "", Examples: nil}},
			ID:                   "",
			Schema:               "",
			PropertyOrder:        nil,
			Required:             nil,
			AdditionalProperties: nil,
			Items:                nil,
			AllOf:                nil,
			Enum:                 nil,
			Const:                nil,
			Format:               "",
			Pattern:              "",
			Minimum:              nil,
			Maximum:              nil,
			ExclusiveMinimum:     nil,
			ExclusiveMaximum:     nil,
			MinLength:            nil,
			MaxLength:            nil,
			MinItems:             nil,
			MaxItems:             nil,
			UniqueItems:          false,
			Description:          "",
			Examples:             nil,
		}, Billable: false, EndsToolPhase: false},
		{Name: "plain", Description: "No parameters.", Parameters: nil, Billable: false, EndsToolPhase: false},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(tools) != 2 {
		t.Fatalf("tools = %d, want 2: a nil entry is skipped, not an error", len(tools))
	}
	first := tools[0].GetFunction()
	if first == nil || first.Name != "search" || first.Parameters["type"] != "object" {
		t.Fatalf("tool = %+v", tools[0])
	}
	second := tools[1].GetFunction()
	properties, ok := second.Parameters["properties"].(map[string]any)
	if !ok || len(properties) != 0 {
		t.Fatalf("a tool without parameters must still declare an empty object: %+v", second.Parameters)
	}
}

// A schema that cannot be serialized is a caller mistake, and the error names
// the tool that carries it.
func TestToolsRejectsUnserializableSchema(t *testing.T) {
	t.Parallel()

	_, err := openaicompat.Tools([]*loom.ToolInfo{{Name: "broken", Parameters: &loom.Schema{Enum: []any{make(chan int)}, ID: "", Schema: "", Type: "", Properties: nil, PropertyOrder: nil, Required: nil, AdditionalProperties: nil, Items: nil, AllOf: nil, Const: nil, Format: "", Pattern: "", Minimum: nil, Maximum: nil, ExclusiveMinimum: nil, ExclusiveMaximum: nil, MinLength: nil, MaxLength: nil, MinItems: nil, MaxItems: nil, UniqueItems: false, Description: "", Examples: nil}, Description: "", Billable: false, EndsToolPhase: false}})
	if err == nil {
		t.Fatal("an unserializable schema must fail")
	}
	if !strings.Contains(err.Error(), "broken") {
		t.Fatalf("error does not name the tool: %v", err)
	}
}

func TestToolChoice(t *testing.T) {
	t.Parallel()

	if got := openaicompat.ToolChoice(nil); got.OfAuto.Valid() {
		t.Fatalf("nil tool choice = %+v", got)
	}
	for _, tc := range []struct {
		mode loom.ToolChoiceMode
		want string
	}{
		{mode: loom.ToolChoiceAuto, want: "auto"},
		{mode: loom.ToolChoiceNone, want: "none"},
		{mode: loom.ToolChoiceRequired, want: "required"},
	} {
		choice := openaicompat.ToolChoice(&loom.ToolChoice{Mode: tc.mode, Name: ""})
		if choice.OfAuto.Value != tc.want {
			t.Errorf("mode %q mapped to %q, want %q", tc.mode, choice.OfAuto.Value, tc.want)
		}
	}
	got := openaicompat.ToolChoice(&loom.ToolChoice{Mode: loom.ToolChoiceSpecific, Name: "lookup"})
	if got.OfFunctionToolChoice == nil || got.OfFunctionToolChoice.Function.Name != "lookup" {
		t.Errorf("specific choice = %+v", got)
	}
	// An unknown mode is not sent at all, leaving the provider default in place.
	if toolChoiceGot := openaicompat.ToolChoice(&loom.ToolChoice{Mode: loom.ToolChoiceMode("unknown"), Name: ""}); toolChoiceGot.OfAuto.Valid() || toolChoiceGot.OfFunctionToolChoice != nil {
		t.Errorf("unknown mode sent %+v", toolChoiceGot)
	}
}

// Only function calls are modelled, so any other tool call is dropped rather
// than translated into a call the runtime cannot dispatch.
func TestToolCalls(t *testing.T) {
	t.Parallel()

	if got := openaicompat.ToolCalls(nil); got != nil {
		t.Fatalf("nil calls = %+v", got)
	}
	var calls []openai.ChatCompletionMessageToolCallUnion
	if err := jsonv2.Unmarshal([]byte(`[
		{"id":"1","type":"function","function":{"name":"search","arguments":"{\"q\":\"x\"}"}},
		{"id":"2","type":"custom","custom":{"name":"grep","input":"x"}}
	]`), &calls); err != nil {
		t.Fatalf("decode tool calls: %v", err)
	}
	got := openaicompat.ToolCalls(calls)
	if len(got) != 1 {
		t.Fatalf("calls = %+v, want only the function call", got)
	}
	if got[0].ID != "1" || got[0].Name != "search" || got[0].Arguments != `{"q":"x"}` {
		t.Fatalf("call = %+v", got[0])
	}
}

func TestToolCallDeltas(t *testing.T) {
	t.Parallel()

	if got := openaicompat.ToolCallDeltas(nil); got != nil {
		t.Fatalf("nil deltas = %+v", got)
	}
	var deltas []openai.ChatCompletionChunkChoiceDeltaToolCall
	if err := jsonv2.Unmarshal([]byte(`[
		{"index":2,"id":"1","type":"function","function":{"name":"search","arguments":"{\"q\":"}}
	]`), &deltas); err != nil {
		t.Fatalf("decode tool call deltas: %v", err)
	}
	got := openaicompat.ToolCallDeltas(deltas)
	if len(got) != 1 {
		t.Fatalf("deltas = %+v", got)
	}
	if got[0].Index != 2 || got[0].ID != "1" || got[0].Name != "search" || got[0].Arguments != `{"q":` {
		t.Fatalf("delta = %+v", got[0])
	}
}

// ReasoningTokensKnown separates "the provider reported zero" from "the provider
// did not report at all", which a probe report has to keep apart.
func TestUsage(t *testing.T) {
	t.Parallel()

	if got := openaicompat.Usage(nil); got != (loom.Usage{PromptTokens: 0, CompletionTokens: 0, CachedTokens: 0, ReasoningTokens: 0, ReasoningTokensKnown: false, TotalTokens: 0}) {
		t.Fatalf("nil usage = %+v", got)
	}

	usage := decodeUsage(t, `{
		"prompt_tokens": 1, "completion_tokens": 2, "total_tokens": 3,
		"prompt_tokens_details": {"cached_tokens": 4},
		"completion_tokens_details": {"reasoning_tokens": 5}
	}`)
	got := openaicompat.Usage(usage)
	if got.PromptTokens != 1 || got.CompletionTokens != 2 || got.TotalTokens != 3 || got.CachedTokens != 4 {
		t.Fatalf("usage = %+v", got)
	}
	if got.ReasoningTokens != 5 || !got.ReasoningTokensKnown {
		t.Fatalf("reasoning presence = %+v", got)
	}

	bare := decodeUsage(t, `{"prompt_tokens": 1, "completion_tokens": 2, "total_tokens": 3}`)
	if usageGot := openaicompat.Usage(bare); usageGot.ReasoningTokensKnown || usageGot.CachedTokens != 0 {
		t.Fatalf("absent details = %+v", usageGot)
	}

	negative := decodeUsage(t, `{"prompt_tokens": -1, "completion_tokens": -2, "total_tokens": -3}`)
	if usageGot := openaicompat.Usage(negative); usageGot.PromptTokens != 0 || usageGot.CompletionTokens != 0 || usageGot.TotalTokens != 0 {
		t.Fatalf("negative counts became %+v", usageGot)
	}

	// A reasoning count that is present and zero is not the same as one that never arrived.
	explicitZero := decodeUsage(t, `{"completion_tokens_details":{"reasoning_tokens":0}}`)
	if usageGot := openaicompat.Usage(explicitZero); !usageGot.ReasoningTokensKnown || usageGot.ReasoningTokens != 0 {
		t.Fatalf("explicit zero = %+v", usageGot)
	}
	explicitNull := decodeUsage(t, `{"completion_tokens_details":{"reasoning_tokens":null}}`)
	if usageGot := openaicompat.Usage(explicitNull); usageGot.ReasoningTokensKnown {
		t.Fatalf("a null count reported as known = %+v", usageGot)
	}

	// One vendor reports its cache-hit count under its own key, which is read only when the
	// standard field said nothing.
	vendorCache := decodeUsage(t, `{"prompt_tokens":9,"prompt_cache_hit_tokens":4}`)
	if usageGot := openaicompat.Usage(vendorCache); usageGot.CachedTokens != 4 {
		t.Fatalf("vendor cache key = %+v", usageGot)
	}
	// A standard count wins over the vendor key.
	both := decodeUsage(t, `{"prompt_tokens_details":{"cached_tokens":7},"prompt_cache_hit_tokens":4}`)
	if usageGot := openaicompat.Usage(both); usageGot.CachedTokens != 7 {
		t.Fatalf("standard cache count = %+v", usageGot)
	}
}

// The wire shape of a conversation. Two things here are load-bearing: an unknown role is
// refused rather than quietly sent as the user's words, and an assistant turn's reasoning
// travels back in the field the endpoint asks for, because a multi-turn thinking tool loop is
// rejected without it.
// decodeUsage reads a provider usage object the way the SDK would receive it.
func decodeUsage(t *testing.T, raw string) *openai.CompletionUsage {
	t.Helper()
	var usage openai.CompletionUsage
	if err := jsonv2.Unmarshal([]byte(raw), &usage); err != nil {
		t.Fatal(err)
	}
	return &usage
}

func TestMessages(t *testing.T) {
	t.Parallel()

	provider := openaicompat.Provider{FinishReason: finishReason, ReasoningField: openaicompat.ReasoningContentField, Reasoning: nil, CheckFinish: nil, NormalizeError: nil, ReasoningDetailsField: ""}
	messages, err := provider.Messages([]loom.Message{
		{Role: loom.RoleSystem, Parts: []loom.ContentPart{loom.TextPart("rules")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""},
		{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("hi")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""},
		{
			Role:             loom.RoleAssistant,
			Parts:            []loom.ContentPart{loom.TextPart("calling")},
			ReasoningContent: "why",
			Name:             "assistant",
			ToolCalls:        []loom.ToolCall{{ID: "c1", Name: "search", Arguments: `{"q":"x"}`}},
			ReasoningDetails: nil,
			ToolCallID:       "",
		},
		{Role: loom.RoleTool, Parts: []loom.ContentPart{loom.TextPart("result")}, ToolCallID: "c1", ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: ""},
	})
	if err != nil {
		t.Fatal(err)
	}
	data, err := jsonv2.Marshal(messages)
	if err != nil {
		t.Fatal(err)
	}
	var wire []map[string]any
	if unmarshalErr := jsonv2.Unmarshal(data, &wire); unmarshalErr != nil {
		t.Fatal(unmarshalErr)
	}
	if len(wire) != 4 {
		t.Fatalf("messages = %d", len(wire))
	}
	for index, want := range []string{"system", "user", "assistant", "tool"} {
		if wire[index]["role"] != want {
			t.Errorf("message %d role = %v, want %q", index, wire[index]["role"], want)
		}
	}
	assistant := wire[2]
	if assistant["reasoning_content"] != "why" || assistant["name"] != "assistant" {
		t.Errorf("assistant = %#v", assistant)
	}
	if calls, ok := assistant["tool_calls"].([]any); !ok || len(calls) != 1 {
		t.Errorf("assistant tool calls = %#v", assistant["tool_calls"])
	}
	if tool := wire[3]; tool["tool_call_id"] != "c1" || tool["content"] != "result" {
		t.Errorf("tool = %#v", tool)
	}
}

// The parameter means what it says: no field name, no reasoning on the wire, for a caller
// whose messages carry none.
func TestMessagesWithoutAReasoningField(t *testing.T) {
	t.Parallel()

	provider := openaicompat.Provider{FinishReason: finishReason, Reasoning: nil, CheckFinish: nil, NormalizeError: nil, ReasoningField: "", ReasoningDetailsField: ""}
	messages, err := provider.Messages([]loom.Message{{Role: loom.RoleAssistant, Parts: []loom.ContentPart{loom.TextPart("answer")}, ReasoningContent: "why", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}})
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := jsonv2.Marshal(messages)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), "why") {
		t.Fatalf("reasoning was sent anyway: %s", encoded)
	}
}

func TestMessagesRejectsAnUnknownRole(t *testing.T) {
	t.Parallel()

	provider := openaicompat.Provider{FinishReason: finishReason, ReasoningField: openaicompat.ReasoningContentField, Reasoning: nil, CheckFinish: nil, NormalizeError: nil, ReasoningDetailsField: ""}
	_, err := provider.Messages([]loom.Message{{Role: loom.Role("assistent"), Parts: []loom.ContentPart{loom.TextPart("typo")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}})
	if err == nil || !strings.Contains(err.Error(), `unknown role "assistent"`) {
		t.Fatalf("error = %v", err)
	}
}

// A part of a kind no endpoint takes is an error, not a message that quietly lacks it.
func TestMessagesRejectsAnUnknownContentPartType(t *testing.T) {
	t.Parallel()

	provider := openaicompat.Provider{FinishReason: finishReason, Reasoning: nil, CheckFinish: nil, NormalizeError: nil, ReasoningField: "", ReasoningDetailsField: ""}
	_, err := provider.Messages([]loom.Message{
		{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("task")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""},
		{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.ImagePart("https://example.com/cat.png", ""), {Type: loom.ContentType("file"), Text: "", ImageURL: "", ImageDetail: ""}}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""},
	})
	if err == nil || !strings.Contains(err.Error(), `message 1 uses unknown content part type "file"`) {
		t.Fatalf("error = %v, want the message and the part type named", err)
	}
}

// A user message that carries an image goes out as the content-parts array, in the order the
// caller gave the parts, and a user message of text only stays the plain string. The detail
// is the provider's to default: one the caller did not set is left off the wire entirely.
func TestOpenaiCompatMessagesMultimodal(t *testing.T) {
	t.Parallel()

	provider := openaicompat.Provider{FinishReason: finishReason, Reasoning: nil, CheckFinish: nil, NormalizeError: nil, ReasoningField: "", ReasoningDetailsField: ""}
	const cat = "https://example.com/cat.png"
	tests := []struct {
		name     string
		parts    []loom.ContentPart
		want     string // the JSON the user message's content takes on the wire
		textOnly bool   // the message goes out as the plain string form
	}{
		{
			name:     "text then image, no detail",
			parts:    []loom.ContentPart{loom.TextPart("What is in this image?"), loom.ImagePart(cat, "")},
			want:     `[{"type":"text","text":"What is in this image?"},{"type":"image_url","image_url":{"url":"https://example.com/cat.png"}}]`,
			textOnly: false,
		},
		{
			name:     "an image alone",
			parts:    []loom.ContentPart{loom.ImagePart(cat, "")},
			want:     `[{"type":"image_url","image_url":{"url":"https://example.com/cat.png"}}]`,
			textOnly: false,
		},
		{
			name:     "a detail the caller set is sent as given",
			parts:    []loom.ContentPart{loom.ImagePart(cat, "original")},
			want:     `[{"type":"image_url","image_url":{"url":"https://example.com/cat.png","detail":"original"}}]`,
			textOnly: false,
		},
		{
			name: "parts keep their order",
			parts: []loom.ContentPart{
				loom.ImagePart("https://example.com/a.png", ""),
				loom.TextPart("Which is larger?"),
				loom.ImagePart("data:image/png;base64,AAAA", "high"),
			},
			want:     `[{"type":"image_url","image_url":{"url":"https://example.com/a.png"}},{"type":"text","text":"Which is larger?"},{"type":"image_url","image_url":{"url":"data:image/png;base64,AAAA","detail":"high"}}]`,
			textOnly: false,
		},
		{name: "text only stays the plain string", parts: []loom.ContentPart{loom.TextPart("hi"), loom.TextPart(" there")}, want: `"hi there"`, textOnly: true},
		{name: "no parts", parts: nil, want: `""`, textOnly: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			messages, err := provider.Messages([]loom.Message{{Role: loom.RoleUser, Parts: tt.parts, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}})
			if err != nil {
				t.Fatal(err)
			}
			assertUserWireContent(t, messages, tt.want)

			// In memory too, each part carries what the caller set and nothing more: a Detail only
			// when one was chosen.
			content := messages[0].OfUser.Content
			if tt.textOnly {
				if !content.OfString.Valid() || content.OfString.Value != loom.TextOf(tt.parts) || content.OfArrayOfContentParts != nil {
					t.Fatalf("a text-only message = %+v, want the plain string", content)
				}
				return
			}
			if content.OfString.Valid() || len(content.OfArrayOfContentParts) != len(tt.parts) {
				t.Fatalf("content = %+v, want one wire part per message part", content)
			}
			for i, part := range tt.parts {
				assertWirePart(t, i, content.OfArrayOfContentParts[i], part)
			}
		})
	}
}

// assertUserWireContent checks that the messages encode to a single user message whose content is want.
func assertUserWireContent(t *testing.T, messages []openai.ChatCompletionMessageParamUnion, wantJSON string) {
	t.Helper()
	encoded, err := jsonv2.Marshal(messages)
	if err != nil {
		t.Fatal(err)
	}
	var wire []struct {
		Role    string         `json:"role"`
		Content jsontext.Value `json:"content"`
	}
	if unmarshalErr := jsonv2.Unmarshal(encoded, &wire); unmarshalErr != nil {
		t.Fatal(unmarshalErr)
	}
	if len(wire) != 1 || wire[0].Role != "user" {
		t.Fatalf("messages = %s", encoded)
	}
	var got, want any
	if unmarshalErr := jsonv2.Unmarshal(wire[0].Content, &got); unmarshalErr != nil {
		t.Fatal(unmarshalErr)
	}
	if unmarshalErr := jsonv2.Unmarshal([]byte(wantJSON), &want); unmarshalErr != nil {
		t.Fatal(unmarshalErr)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("content = %s, want %s", wire[0].Content, wantJSON)
	}
}

// assertWirePart checks that one in-memory wire part carries exactly what the caller's part set.
func assertWirePart(t *testing.T, i int, wirePart openai.ChatCompletionContentPartUnionParam, part loom.ContentPart) {
	t.Helper()
	switch part.Type {
	case loom.ContentText:
		if wirePart.OfText == nil || wirePart.OfText.Text != part.Text {
			t.Fatalf("part %d = %+v, want the text %q", i, wirePart, part.Text)
		}
	case loom.ContentImage:
		if wirePart.OfImageURL == nil || wirePart.OfImageURL.ImageURL.URL != part.ImageURL {
			t.Fatalf("part %d = %+v, want the image %q", i, wirePart, part.ImageURL)
		}
		if got := wirePart.OfImageURL.ImageURL.Detail; got != part.ImageDetail {
			t.Fatalf("part %d detail = %q, want %q", i, got, part.ImageDetail)
		}
	default:
		t.Fatalf("part %d has unexpected type %q", i, part.Type)
	}
}

// A system, tool, or assistant message is sent as the text of its parts joined, which is what
// it was before messages had parts.
func TestMessagesTakeTheTextOfPartsOnOtherRoles(t *testing.T) {
	t.Parallel()

	provider := openaicompat.Provider{FinishReason: finishReason, ReasoningField: openaicompat.ReasoningContentField, Reasoning: nil, CheckFinish: nil, NormalizeError: nil, ReasoningDetailsField: ""}
	messages, err := provider.Messages([]loom.Message{
		{Role: loom.RoleSystem, Parts: []loom.ContentPart{loom.TextPart("rules, "), loom.TextPart("in two parts")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""},
		{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("task")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""},
		{Role: loom.RoleAssistant, ToolCalls: []loom.ToolCall{{ID: "c1", Name: "lookup", Arguments: `{}`}}, Parts: nil, ReasoningContent: "", ReasoningDetails: nil, Name: "", ToolCallID: ""},
		{Role: loom.RoleTool, ToolCallID: "c1", Parts: []loom.ContentPart{loom.TextPart("result")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: ""},
	})
	if err != nil {
		t.Fatal(err)
	}
	data, err := jsonv2.Marshal(messages)
	if err != nil {
		t.Fatal(err)
	}
	var wire []map[string]any
	if unmarshalErr := jsonv2.Unmarshal(data, &wire); unmarshalErr != nil {
		t.Fatal(unmarshalErr)
	}
	for index, want := range []string{"rules, in two parts", "task", "", "result"} {
		if wire[index]["content"] != want {
			t.Errorf("message %d content = %#v, want %q", index, wire[index]["content"], want)
		}
	}
}

// A provider's structured reasoning is its own sequence of blocks, and it asks for them back
// unchanged and in order, so they travel verbatim — and only to a provider that carries such a
// field at all.
func TestMessagesCarryStructuredReasoningVerbatim(t *testing.T) {
	t.Parallel()

	details := jsontext.Value(`[{"type":"reasoning.encrypted","data":"AAAA","id":"r1","format":"anthropic-claude-v1","index":0}]`)
	message := loom.Message{Role: loom.RoleAssistant, Parts: []loom.ContentPart{loom.TextPart("answer")}, ReasoningContent: "summary", ReasoningDetails: details, ToolCalls: nil, Name: "", ToolCallID: ""}

	provider := openaicompat.Provider{
		FinishReason:          finishReason,
		ReasoningField:        openaicompat.ReasoningField,
		ReasoningDetailsField: openaicompat.ReasoningDetailsField,
		Reasoning:             nil,
		CheckFinish:           nil,
		NormalizeError:        nil,
	}
	messages, err := provider.Messages([]loom.Message{message})
	if err != nil {
		t.Fatal(err)
	}
	data, err := jsonv2.Marshal(messages)
	if err != nil {
		t.Fatal(err)
	}
	var wire []map[string]any
	if unmarshalErr := jsonv2.Unmarshal(data, &wire); unmarshalErr != nil {
		t.Fatal(unmarshalErr)
	}
	if wire[0]["reasoning"] != "summary" {
		t.Fatalf("text reasoning = %#v", wire[0]["reasoning"])
	}
	blocks, ok := wire[0]["reasoning_details"].([]any)
	if !ok || len(blocks) != 1 {
		t.Fatalf("blocks = %#v", wire[0]["reasoning_details"])
	}
	block, _ := blocks[0].(map[string]any)
	if block["type"] != "reasoning.encrypted" || block["data"] != "AAAA" || block["index"] != float64(0) {
		t.Fatalf("block = %#v", block)
	}

	// A provider without a structured form never sees the field, even when a message carries
	// one from another endpoint.
	plain := openaicompat.Provider{FinishReason: finishReason, ReasoningField: openaicompat.ReasoningContentField, Reasoning: nil, CheckFinish: nil, NormalizeError: nil, ReasoningDetailsField: ""}
	messages, err = plain.Messages([]loom.Message{message})
	if err != nil {
		t.Fatal(err)
	}
	data, err = jsonv2.Marshal(messages)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "reasoning_details") {
		t.Fatalf("a field the provider has no place for was sent: %s", data)
	}
}

func TestUserToolSchemaKeepsExactInteger(t *testing.T) {
	t.Parallel()

	schema, err := loom.ExternalSchema([]byte(`{"type":"object","properties":{"id":{"const":9007199254740993},"urls":{"type":"array","minItems":1,"items":{"type":"string"}}}}`))
	if err != nil {
		t.Fatal(err)
	}
	tools, err := openaicompat.Tools([]*loom.ToolInfo{{Name: "lookup", Parameters: schema, Description: "", Billable: false, EndsToolPhase: false}})
	if err != nil {
		t.Fatal(err)
	}
	data, err := jsonv2.Marshal(tools)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"const":9007199254740993`) || !strings.Contains(string(data), `"minItems":1`) {
		t.Fatalf("tool constraint rounded: %s", data)
	}
}
