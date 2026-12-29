package guardrails

import (
	"regexp"
	"strings"
)

var (
	sensitiveKeys = []string{"nsec", "privkey", "private_key", "secret", "macaroon", "preimage", "authorization", "seed", "password", "token"}
	nsecPattern   = regexp.MustCompile(`nsec1[0-9a-z]{58}`)
	kvPattern     = regexp.MustCompile(`(?i)("(?:[^"]*(?:nsec|privkey|private_key|secret|macaroon|preimage|authorization|seed|password|token)[^"]*)"\s*:\s*")[^"]*(")`)
)

// IsSensitiveKey reports whether a map/header key must be redacted before logging.
func IsSensitiveKey(k string) bool {
	low := strings.ToLower(k)
	for _, s := range sensitiveKeys {
		if strings.Contains(low, s) {
			return true
		}
	}
	return false
}

// RedactText strips bech32 nsec keys and sensitive JSON field values from arbitrary log text.
func RedactText(s string) string {
	s = nsecPattern.ReplaceAllString(s, "[REDACTED]")
	return kvPattern.ReplaceAllString(s, `${1}[REDACTED]${2}`)
}

// RedactMap returns a shallow-copied map (recursing into nested maps) with sensitive values replaced.
func RedactMap(in map[string]any) map[string]any {
	out := make(map[string]any, len(in))
	for k, v := range in {
		if IsSensitiveKey(k) {
			out[k] = "[REDACTED]"
			continue
		}
		if nested, ok := v.(map[string]any); ok {
			out[k] = RedactMap(nested)
			continue
		}
		if s, ok := v.(string); ok {
			out[k] = RedactText(s)
			continue
		}
		out[k] = v
	}
	return out
}
