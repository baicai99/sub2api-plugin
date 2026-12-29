// Package redact shares operator text filtering across persistence and notification boundaries.
package redact

import (
	"regexp"
	"strings"
	"unicode"
)

const Placeholder = "***REDACTED***"

var credentials = regexp.MustCompile(`(?i)\bbearer\s+[^\s&;,"']+|[a-z0-9_-]*(?:api[_-]?key|token|secret|password|passwd)["']?\s*[:=]\s*["']?[^\s&;,"']+|\bsk-[a-z0-9_-]{8,}|(?:/bot|\b(?:bot)?)\d{6,}:[a-z0-9_-]{16,}|\beyJ[a-z0-9_-]+\.[a-z0-9_-]+\.[a-z0-9_-]+`)

// Credentials preserves word boundaries across lines and removes invisible format controls.
func Credentials(text string) string {
	text = strings.Map(func(r rune) rune {
		switch {
		case unicode.Is(unicode.Cf, r):
			return -1
		case unicode.IsControl(r) || unicode.IsSpace(r):
			return ' '
		}
		return r
	}, text)
	return credentials.ReplaceAllString(text, Placeholder)
}
