package instrument

import (
	"regexp"
	"strconv"
	"strings"
	"time"

	acp "github.com/coder/acp-go-sdk"
)

// rateLimitPattern spots provider quota refusals in agent output and errors
var rateLimitPattern = regexp.MustCompile(`(?i)(rate.?limit|usage limit|too many requests|quota exceeded|\b429\b|overloaded)`)

// isRateLimited reports whether text reads like a provider quota refusal
func isRateLimited(text string) bool {
	return rateLimitPattern.MatchString(text)
}

// toolAllowed decides an ACP permission request from the section's policy:
// read_only lets the agent look around, edit also lets it change files, full lets it do anything
func toolAllowed(policy string, kind acp.ToolKind) bool {
	switch policy {
	case PermissionsFull:
		return true
	case PermissionsReadOnly:
		return isReadKind(kind)
	default:
		return isReadKind(kind) || isEditKind(kind)
	}
}

func isReadKind(kind acp.ToolKind) bool {
	return kind == acp.ToolKindRead || kind == acp.ToolKindSearch || kind == acp.ToolKindThink
}

func isEditKind(kind acp.ToolKind) bool {
	return kind == acp.ToolKindEdit || kind == acp.ToolKindDelete || kind == acp.ToolKindMove
}

// canWriteFiles reports whether the policy allows file writes through the client
func canWriteFiles(policy string) bool {
	return policy != PermissionsReadOnly
}

func policyOrDefault(policy string) string {
	if policy == "" {
		return PermissionsEdit
	}
	return policy
}

// Reset hints providers put in rate limit messages
var (
	// Claude's usage limit message ends with "|<unix seconds>" when the window resets
	epochHintPattern = regexp.MustCompile(`\|(\d{10})\b`)
	// "try again in 2h 13m", "retry after 90 seconds", "resets in 45m"
	durationHintPattern = regexp.MustCompile(`(?i)(?:try again|retry|resets?)\s+(?:in|after)\s+((?:\d+\s*(?:h|hours?|m|mins?|minutes?|s|secs?|seconds?)\s*)+)`)
	durationPartPattern = regexp.MustCompile(`(?i)(\d+)\s*(h|m|s)`)
)

// retryHint reads how long the provider asked to wait, or 0 when the text carries no hint
func retryHint(text string) time.Duration {
	return retryHintAt(text, time.Now())
}

func retryHintAt(text string, now time.Time) time.Duration {
	if match := epochHintPattern.FindStringSubmatch(text); match != nil {
		if secs, err := strconv.ParseInt(match[1], 10, 64); err == nil {
			if wait := time.Unix(secs, 0).Sub(now); wait > 0 {
				return wait
			}
		}
	}
	match := durationHintPattern.FindStringSubmatch(text)
	if match == nil {
		return 0
	}
	var total time.Duration
	units := map[string]time.Duration{"h": time.Hour, "m": time.Minute, "s": time.Second}
	for _, part := range durationPartPattern.FindAllStringSubmatch(match[1], -1) {
		n, err := strconv.Atoi(part[1])
		if err != nil {
			continue
		}
		total += time.Duration(n) * units[strings.ToLower(part[2])]
	}
	return total
}
