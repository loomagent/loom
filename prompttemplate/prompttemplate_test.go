package prompttemplate_test

import (
	"strings"
	"testing"

	"github.com/loomagent/loom/prompttemplate"
)

func TestValidateExactlyOnce(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		prompt  string
		wantErr bool
	}{
		{name: "once", prompt: "User input: {{user_input}}", wantErr: false},
		{name: "missing", prompt: "User input:", wantErr: true},
		{name: "duplicate", prompt: "{{user_input}}\n{{user_input}}", wantErr: true},
		{name: "empty", prompt: " ", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			err := prompttemplate.ValidateExactlyOnce(tt.prompt, prompttemplate.UserInputVariable, "system_prompt")
			if (err != nil) != tt.wantErr {
				t.Fatalf("ValidateExactlyOnce() error = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}

func TestRenderExactlyOnce(t *testing.T) {
	t.Parallel()

	got, err := prompttemplate.RenderExactlyOnce("Translate: {{user_input}}", prompttemplate.UserInputVariable, "hello", "system_prompt")
	if err != nil {
		t.Fatalf("RenderExactlyOnce: %v", err)
	}
	if got != "Translate: hello" {
		t.Fatalf("rendered = %q", got)
	}
}

func TestValidateAllExactlyOnce(t *testing.T) {
	t.Parallel()

	err := prompttemplate.ValidateAllExactlyOnce(
		"Context: {{conversation_context}}\nQuestion: {{user_input}}\nAnswer: {{assistant_answer}}",
		"followups system_prompt",
		prompttemplate.ConversationContextVariable,
		prompttemplate.UserInputVariable,
		prompttemplate.AssistantAnswerVariable,
	)
	if err != nil {
		t.Fatalf("ValidateAllExactlyOnce() unexpected error: %v", err)
	}

	err = prompttemplate.ValidateAllExactlyOnce(
		"Question: {{user_input}}\nAnswer: {{assistant_answer}}",
		"followups system_prompt",
		prompttemplate.ConversationContextVariable,
		prompttemplate.UserInputVariable,
		prompttemplate.AssistantAnswerVariable,
	)
	if err == nil {
		t.Fatal("ValidateAllExactlyOnce() error = nil, want missing variable error")
	}
}

func TestRenderAllExactlyOnce(t *testing.T) {
	t.Parallel()

	got, err := prompttemplate.RenderAllExactlyOnce(
		"Context: {{conversation_context}}\nQuestion: {{user_input}}\nAnswer: {{assistant_answer}}",
		"followups system_prompt",
		map[string]string{
			prompttemplate.ConversationContextVariable: "previous text",
			prompttemplate.UserInputVariable:           "the user question",
			prompttemplate.AssistantAnswerVariable:     "the assistant answer",
		},
		prompttemplate.ConversationContextVariable,
		prompttemplate.UserInputVariable,
		prompttemplate.AssistantAnswerVariable,
	)
	if err != nil {
		t.Fatalf("RenderAllExactlyOnce(): %v", err)
	}
	want := "Context: previous text\nQuestion: the user question\nAnswer: the assistant answer"
	if got != want {
		t.Fatalf("RenderAllExactlyOnce() = %q, want %q", got, want)
	}
}

// A template that is missing a placeholder is rejected before it is rendered, and the message
// names the variable so the author can find it.
func TestValidateAllExactlyOnceReportsWhatIsWrong(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		template  string
		variables []string
		want      string
	}{
		"empty":          {"   ", []string{prompttemplate.UserInputVariable}, "must not be empty"},
		"missing":        {"a prompt with no placeholder", []string{prompttemplate.UserInputVariable}, "must contain exactly one"},
		"duplicated":     {"{{user_input}} and {{user_input}}", []string{prompttemplate.UserInputVariable}, "must contain exactly one"},
		"later variable": {"{{user_input}}", []string{prompttemplate.UserInputVariable, prompttemplate.AssistantAnswerVariable}, "must contain exactly one"},
	}
	for name, testCase := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			err := prompttemplate.ValidateAllExactlyOnce(testCase.template, "prompt", testCase.variables...)
			if err == nil || !strings.Contains(err.Error(), testCase.want) {
				t.Fatalf("error = %v, want one containing %q", err, testCase.want)
			}
		})
	}
	if err := prompttemplate.ValidateAllExactlyOnce("{{user_input}} {{assistant_answer}}", "prompt", prompttemplate.UserInputVariable, prompttemplate.AssistantAnswerVariable); err != nil {
		t.Fatalf("a valid template failed: %v", err)
	}
	// No variables is a template that has nothing to require.
	if err := prompttemplate.ValidateAllExactlyOnce("plain", "prompt"); err != nil {
		t.Fatalf("a template without variables failed: %v", err)
	}
}

// Rendering refuses what validation refuses rather than rendering a half-filled template, and
// both the template and the value lose their surrounding whitespace.
func TestRenderingTrimsAndRefuses(t *testing.T) {
	t.Parallel()

	if _, err := prompttemplate.RenderExactlyOnce("", prompttemplate.UserInputVariable, "value", "prompt"); err == nil {
		t.Fatal("an empty template must fail")
	}
	if _, err := prompttemplate.RenderExactlyOnce("no placeholder", prompttemplate.UserInputVariable, "value", "prompt"); err == nil {
		t.Fatal("a missing placeholder must fail")
	}
	if _, err := prompttemplate.RenderAllExactlyOnce("no placeholder", "prompt", map[string]string{prompttemplate.UserInputVariable: "value"}, prompttemplate.UserInputVariable); err == nil {
		t.Fatal("a missing placeholder must fail")
	}

	got, err := prompttemplate.RenderExactlyOnce("  {{user_input}}  ", prompttemplate.UserInputVariable, "  spaced  ", "prompt")
	if err != nil || got != "spaced" {
		t.Fatalf("RenderExactlyOnce = %q, %v", got, err)
	}
	got, err = prompttemplate.RenderAllExactlyOnce(" {{user_input}}/{{assistant_answer}} ", "prompt",
		map[string]string{prompttemplate.UserInputVariable: " q ", prompttemplate.AssistantAnswerVariable: " a "},
		prompttemplate.UserInputVariable, prompttemplate.AssistantAnswerVariable)
	if err != nil || got != "q/a" {
		t.Fatalf("RenderAllExactlyOnce = %q, %v", got, err)
	}
	// A variable the caller forgot to supply renders as empty rather than leaving the
	// placeholder in front of the model.
	got, err = prompttemplate.RenderAllExactlyOnce("{{user_input}}!", "prompt", map[string]string{}, prompttemplate.UserInputVariable)
	if err != nil || got != "!" {
		t.Fatalf("RenderAllExactlyOnce = %q, %v", got, err)
	}
}
