package engine

import (
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/saembit/concertmaster/internal/score"
)

// Limits on perform time params
const (
	MaxParams          = 64
	MaxParamValueBytes = 16 * 1024
)

var paramNamePattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,63}$`)

// validateParams checks names are usable as {{ .Params.name }} and sizes stay bounded
func validateParams(params map[string]string) error {
	if len(params) > MaxParams {
		return &score.ValidationError{Problems: []string{fmt.Sprintf("params: at most %d allowed", MaxParams)}}
	}
	names := make([]string, 0, len(params))
	for name := range params {
		names = append(names, name)
	}
	sort.Strings(names)
	var problems []string
	for _, name := range names {
		if !paramNamePattern.MatchString(name) {
			problems = append(problems, fmt.Sprintf("params: name %q must match %s", name, paramNamePattern))
		}
		if len(params[name]) > MaxParamValueBytes {
			problems = append(problems, fmt.Sprintf("params: %q is over %d bytes", name, MaxParamValueBytes))
		}
	}
	if len(problems) > 0 {
		return &score.ValidationError{Problems: problems}
	}
	return nil
}

// feedbackFrom builds the note a retry or loop passes to the next attempt's prompt
func feedbackFrom(section, outputTail, class string) string {
	body := strings.TrimSpace(tail(outputTail, score.MaxFeedbackBytes))
	if body == "" {
		body = "(no output)"
	}
	return fmt.Sprintf("section %s failed (%s):\n%s", section, class, body)
}
