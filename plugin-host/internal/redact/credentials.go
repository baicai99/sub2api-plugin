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
	return credentials.ReplaceAllString(normalizeText(text), Placeholder)
}

func normalizeText(text string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case unicode.Is(unicode.Cf, r):
			return -1
		case unicode.IsControl(r) || unicode.IsSpace(r):
			return ' '
		}
		return r
	}, text)
}

var (
	reQuerySecretParam = regexp.MustCompile(`(?i)((?:[?&]|\\u0026)(?:access_token|token|sign|secret|key|api_key|apikey|auth|password|passwd|sig|signature|webhook_key)=)[^&\s"'\\]+`)
	reUserInfo         = regexp.MustCompile(`(?i)([a-z][a-z0-9+.-]*://)[^/\s]+@`)
)

// SanitizeText strips credentials from operator-visible messages.
func SanitizeText(raw string) string {
	raw = reUserInfo.ReplaceAllString(normalizeText(raw), "${1}"+Placeholder+"@")
	raw = reQuerySecretParam.ReplaceAllString(raw, "${1}"+Placeholder)
	return credentials.ReplaceAllString(raw, Placeholder)
}
