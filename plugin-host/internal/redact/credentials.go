// Package redact shares operator text filtering across persistence and notification boundaries.
package redact

import (
	"regexp"
	"strings"
	"unicode"
)

const Placeholder = "***REDACTED***"

const (
	scheme     = `(?:bearer|basic|token|apikey)\s+`
	assignment = `(?:\\?["'])?\s*[:=]\s*(?:\\?["'])?`
	value      = `[^\s&;,"'\\}\]]+`
)

var credentials = regexp.MustCompile(`(?i)\bauthorization` + assignment + `(?:` + scheme + `)?` + value +
	`|\b` + scheme + value +
	`|[a-z0-9_-]*(?:api[ _-]?key|token|secret|password|passwd)` + assignment + value +
	`|\bAIza[a-z0-9_-]{30,}|\bgh[pousr]_[a-z0-9_]{20,}|\bxox[baprs]-[a-z0-9-]{10,}|\bAKIA[a-z0-9]{16}` +
	`|\bsk-[a-z0-9_-]{8,}|(?:/bot|\b(?:bot)?)\d{6,}:[a-z0-9_-]{16,}|\beyJ[a-z0-9_-]+\.[a-z0-9_-]+\.[a-z0-9_-]+`)

// Credentials preserves word boundaries across lines and removes invisible format controls.
func Credentials(text string) string {
	return SanitizeText(text)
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
	reQuerySecretParam = regexp.MustCompile(`(?i)((?:&amp;|%26|[?&]|\\u0026)(?:access_token|token|sign|secret|key|api[_-]?key|auth|password|passwd|sig|signature|webhook_key)=)[^&\s"'\\]+`)
	reUserInfo         = regexp.MustCompile(`(?i)([a-z][a-z0-9+.-]*://)[^/\s?#]+@`)
)

// SanitizeText strips credentials from operator-visible messages.
func SanitizeText(raw string) string {
	raw = reUserInfo.ReplaceAllString(normalizeText(raw), "${1}"+Placeholder+"@")
	// Preserve encoded separators and the following non-secret fields.
	var out strings.Builder
	for i, part := range strings.Split(raw, "%26") {
		if i > 0 {
			part = "%26" + part
			out.WriteString("%26")
		}
		part = reQuerySecretParam.ReplaceAllString(part, "${1}"+Placeholder)
		out.WriteString(credentials.ReplaceAllString(strings.TrimPrefix(part, "%26"), Placeholder))
	}
	return out.String()
}
