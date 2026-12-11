package score

import (
	"fmt"
	"strings"
	"text/template"
)

// MaxFeedbackBytes caps how much of a failure's output is fed back into the next prompt
const MaxFeedbackBytes = 16 * 1024

// PromptData is what a section prompt template can read
type PromptData struct {
	Performance string
	Section     string
	Attempt     int
	// Params are the values given at perform time, read as {{ .Params.name }}
	Params map[string]string
	// Feedback is the output of the failure that led to this attempt, empty on a first run
	Feedback string
}

func parsePromptTemplate(source string) (*template.Template, error) {
	return template.New("prompt").Option("missingkey=zero").Parse(source)
}

func checkPromptTemplate(source string) error {
	if _, err := parsePromptTemplate(source); err != nil {
		return fmt.Errorf("template: %w", err)
	}
	return nil
}

// RenderPrompt fills the template. When there is feedback and the template never mentions it,
// the feedback is appended, so a retry or an on_fail loop always tells the agent what went wrong
func RenderPrompt(source string, data PromptData) (string, error) {
	tmpl, err := parsePromptTemplate(source)
	if err != nil {
		return "", fmt.Errorf("parse prompt: %w", err)
	}
	if data.Params == nil {
		data.Params = map[string]string{}
	}
	var out strings.Builder
	if err := tmpl.Execute(&out, data); err != nil {
		return "", fmt.Errorf("render prompt: %w", err)
	}
	if data.Feedback != "" && !strings.Contains(source, ".Feedback") {
		out.WriteString("\n\nThe previous attempt failed. Its output ended with:\n\n```\n")
		out.WriteString(data.Feedback)
		out.WriteString("\n```\n\nFix the cause of that failure.")
	}
	return out.String(), nil
}
