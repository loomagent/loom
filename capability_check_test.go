package loom_test

import (
	"strings"
	"testing"

	"github.com/loomagent/loom"
)

// TestCheckRequestAgainstCapabilities is the capability-check matrix: a request
// that uses a capability declared unsupported fails, and an undeclared capability,
// a zero value, passes through.
func TestCheckRequestAgainstCapabilities(t *testing.T) {
	t.Parallel()

	jsonSchemaReq := loom.ChatRequest{StructuredOutput: &loom.StructuredOutput{Mode: loom.StructuredOutputJSONSchema, Name: "", Description: "", Schema: nil}, Messages: nil, Tools: nil, ToolChoice: nil, Temperature: nil, TopP: nil, MaxTokens: nil, Stop: nil, Reasoning: loom.Reasoning{Mode: "", Effort: ""}, ResponseFormat: ""}
	jsonObjectReq := loom.ChatRequest{StructuredOutput: &loom.StructuredOutput{Mode: loom.StructuredOutputJSONObject, Name: "", Description: "", Schema: nil}, Messages: nil, Tools: nil, ToolChoice: nil, Temperature: nil, TopP: nil, MaxTokens: nil, Stop: nil, Reasoning: loom.Reasoning{Mode: "", Effort: ""}, ResponseFormat: ""}
	responseFormatReq := loom.ChatRequest{ResponseFormat: loom.ResponseFormatJSONObject, Messages: nil, Tools: nil, ToolChoice: nil, Temperature: nil, TopP: nil, MaxTokens: nil, Stop: nil, Reasoning: loom.Reasoning{Mode: "", Effort: ""}, StructuredOutput: nil}

	tests := []struct {
		name    string
		caps    loom.ModelCapabilities
		req     loom.ChatRequest
		wantErr string // non-empty = an error whose message contains this substring
	}{
		// ===== a json_schema request =====
		{"schema x declared schema", loom.ModelCapabilities{StructuredOutput: loom.StructuredOutputJSONSchema, Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}, jsonSchemaReq, ""},
		{"schema x declared object", loom.ModelCapabilities{StructuredOutput: loom.StructuredOutputJSONObject, Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}, jsonSchemaReq, "does not support json_schema"},
		{"schema x declared none", loom.ModelCapabilities{StructuredOutput: loom.StructuredOutputNone, Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}, jsonSchemaReq, "does not support json_schema"},
		{"schema x undeclared passes through", loom.ModelCapabilities{StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}, jsonSchemaReq, ""},

		// ===== a json_object request =====
		{"object x declared object", loom.ModelCapabilities{StructuredOutput: loom.StructuredOutputJSONObject, Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}, jsonObjectReq, ""},
		{"object x declared schema", loom.ModelCapabilities{StructuredOutput: loom.StructuredOutputJSONSchema, Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}, jsonObjectReq, ""},
		{"object x declared none", loom.ModelCapabilities{StructuredOutput: loom.StructuredOutputNone, Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}, jsonObjectReq, "does not support json_object"},
		{"object x undeclared passes through", loom.ModelCapabilities{StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}, jsonObjectReq, ""},

		// ===== a response_format request =====
		{"rf-object x declared object", loom.ModelCapabilities{StructuredOutput: loom.StructuredOutputJSONObject, Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}, responseFormatReq, ""},
		{"rf-object x declared none", loom.ModelCapabilities{StructuredOutput: loom.StructuredOutputNone, Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}, responseFormatReq, "does not support response_format"},
		{"rf-object x undeclared passes through", loom.ModelCapabilities{StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}, responseFormatReq, ""},

		// ===== an invalid value on the request side =====
		{"request Mode none is invalid", loom.ModelCapabilities{StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}, loom.ChatRequest{StructuredOutput: &loom.StructuredOutput{Mode: loom.StructuredOutputNone, Name: "", Description: "", Schema: nil}, Messages: nil, Tools: nil, ToolChoice: nil, Temperature: nil, TopP: nil, MaxTokens: nil, Stop: nil, Reasoning: loom.Reasoning{Mode: "", Effort: ""}, ResponseFormat: ""}, "reserved for capability declarations"},

		// ===== MaxTokens =====
		{"MaxTokens above the limit", loom.ModelCapabilities{MaxOutputTokens: 100, StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxContextTokens: 0, Vision: false}, loom.ChatRequest{MaxTokens: new(int(200)), Messages: nil, Tools: nil, ToolChoice: nil, Temperature: nil, TopP: nil, Stop: nil, Reasoning: loom.Reasoning{Mode: "", Effort: ""}, ResponseFormat: "", StructuredOutput: nil}, "exceeds the output limit"},
		{"MaxTokens within the limit", loom.ModelCapabilities{MaxOutputTokens: 100, StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxContextTokens: 0, Vision: false}, loom.ChatRequest{MaxTokens: new(int(50)), Messages: nil, Tools: nil, ToolChoice: nil, Temperature: nil, TopP: nil, Stop: nil, Reasoning: loom.Reasoning{Mode: "", Effort: ""}, ResponseFormat: "", StructuredOutput: nil}, ""},
		{"MaxTokens x unknown limit passes through", loom.ModelCapabilities{StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}, loom.ChatRequest{MaxTokens: new(int(999999)), Messages: nil, Tools: nil, ToolChoice: nil, Temperature: nil, TopP: nil, Stop: nil, Reasoning: loom.Reasoning{Mode: "", Effort: ""}, ResponseFormat: "", StructuredOutput: nil}, ""},

		// ===== no relevant request field =====
		{"plain request x declared none", loom.ModelCapabilities{StructuredOutput: loom.StructuredOutputNone, Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}, loom.ChatRequest{Messages: nil, Tools: nil, ToolChoice: nil, Temperature: nil, TopP: nil, MaxTokens: nil, Stop: nil, Reasoning: loom.Reasoning{Mode: "", Effort: ""}, ResponseFormat: "", StructuredOutput: nil}, ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			err := loom.CheckRequestAgainstCapabilities(tt.caps, tt.req)
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("expected success, got %v", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("expected an error containing %q, got none", tt.wantErr)
			}
			if !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("error %q does not contain %q", err.Error(), tt.wantErr)
			}
		})
	}
}

// Image input is the one capability that fails closed. Vision has no "undeclared" state that
// lets a request through: a model that has not declared it refuses an image before anything
// is sent, and a request without images is never affected.
func TestCheckRequestAgainstCapabilitiesVision(t *testing.T) {
	t.Parallel()

	image := loom.ImagePart("https://example.com/cat.png", "")
	user := func(parts ...loom.ContentPart) loom.ChatRequest {
		return loom.ChatRequest{Messages: []loom.Message{{Role: loom.RoleUser, Parts: parts, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}}, Tools: nil, ToolChoice: nil, Temperature: nil, TopP: nil, MaxTokens: nil, Stop: nil, Reasoning: loom.Reasoning{Mode: "", Effort: ""}, ResponseFormat: "", StructuredOutput: nil}
	}
	tests := []struct {
		name    string
		caps    loom.ModelCapabilities
		req     loom.ChatRequest
		wantErr string // non-empty = an error whose message contains this substring
	}{
		{"image x vision declared", loom.ModelCapabilities{Vision: true, StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0}, user(image), ""},
		{"image after text x vision declared", loom.ModelCapabilities{Vision: true, StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0}, user(loom.TextPart("what is this?"), image), ""},
		{"image x vision undeclared", loom.ModelCapabilities{StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}, user(image), "does not declare vision support"},
		{"image x vision declared false", loom.ModelCapabilities{Vision: false, StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0}, user(image), "does not declare vision support"},
		{"text x vision undeclared", loom.ModelCapabilities{StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}, user(loom.TextPart("hello")), ""},
		{"no parts x vision undeclared", loom.ModelCapabilities{StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}, user(), ""},
		{"image on a later message x undeclared", loom.ModelCapabilities{StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}, loom.ChatRequest{Messages: []loom.Message{
			{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("hello")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""},
			{Role: loom.RoleUser, Parts: []loom.ContentPart{image}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""},
		}, Tools: nil, ToolChoice: nil, Temperature: nil, TopP: nil, MaxTokens: nil, Stop: nil, Reasoning: loom.Reasoning{Mode: "", Effort: ""}, ResponseFormat: "", StructuredOutput: nil}, "message 1 carries an image part"},
		// Vision is asked first: an undeclared model is refused whatever role carries the image.
		{"image on an assistant message x undeclared", loom.ModelCapabilities{StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0, Vision: false}, loom.ChatRequest{Messages: []loom.Message{
			{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("hello")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""},
			{Role: loom.RoleAssistant, Parts: []loom.ContentPart{image}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""},
		}, Tools: nil, ToolChoice: nil, Temperature: nil, TopP: nil, MaxTokens: nil, Stop: nil, Reasoning: loom.Reasoning{Mode: "", Effort: ""}, ResponseFormat: "", StructuredOutput: nil}, "does not declare vision support"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			err := loom.CheckRequestAgainstCapabilities(tt.caps, tt.req)
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("expected success, got %v", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("expected an error containing %q, got none", tt.wantErr)
			}
			if !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("error %q does not contain %q", err.Error(), tt.wantErr)
			}
		})
	}
}

// An image belongs on a user message. DeepSeek and OpenRouter refuse one on an
// assistant message, and on a system or tool message it could not be put on the wire at all,
// so the request is refused rather than sent without the image.
func TestAssistantMessageImagePartRejected(t *testing.T) {
	t.Parallel()

	parts := []loom.ContentPart{loom.TextPart("look at this"), loom.ImagePart("https://example.com/cat.png", "high")}
	for _, role := range []loom.Role{loom.RoleSystem, loom.RoleAssistant, loom.RoleTool} {
		t.Run(string(role), func(t *testing.T) {
			t.Parallel()

			err := loom.CheckRequestAgainstCapabilities(loom.ModelCapabilities{Vision: true, StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0}, loom.ChatRequest{Messages: []loom.Message{
				{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("task")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""},
				{Role: role, Parts: parts, ToolCallID: "call-1", ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: ""},
			}, Tools: nil, ToolChoice: nil, Temperature: nil, TopP: nil, MaxTokens: nil, Stop: nil, Reasoning: loom.Reasoning{Mode: "", Effort: ""}, ResponseFormat: "", StructuredOutput: nil})
			if err == nil {
				t.Fatal("expected the image part to be refused")
			}
			if want := `message 1 has role "` + string(role) + `"`; !strings.Contains(err.Error(), want) {
				t.Fatalf("error %q does not name the message and its role, %q", err.Error(), want)
			}
			if !strings.Contains(err.Error(), "only a user message can carry one") {
				t.Fatalf("error %q does not say where an image may go", err.Error())
			}
		})
	}
	// The same parts are a valid user message once the model has declared vision.
	if err := loom.CheckRequestAgainstCapabilities(loom.ModelCapabilities{Vision: true, StructuredOutput: "", Reasoning: "", ReasoningEfforts: nil, ReasoningEffortsUnconfirmed: false, OfficialDefaultReasoningEffort: "", MaxOutputTokens: 0, MaxContextTokens: 0}, loom.ChatRequest{Messages: []loom.Message{
		{Role: loom.RoleUser, Parts: parts, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""},
	}, Tools: nil, ToolChoice: nil, Temperature: nil, TopP: nil, MaxTokens: nil, Stop: nil, Reasoning: loom.Reasoning{Mode: "", Effort: ""}, ResponseFormat: "", StructuredOutput: nil}); err != nil {
		t.Fatalf("an image on a user message: %v", err)
	}
}
