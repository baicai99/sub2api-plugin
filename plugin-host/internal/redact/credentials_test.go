package redact

import (
	"strings"
	"testing"
)

func TestR2Credentials(t *testing.T) {
	for _, s := range []string{"Bearer user:pass", "sk-project-secret123", "eyJfixture.payload.sig", "123456789:AAHdqTcvCH1vGWJxfSeofSAs0K5PALDsaw", "bot_token=example", "admin_api_key=example", "db_password=example", "refresh_token=example", "client_secret=example", "to\u200bken=example"} {
		if got := Credentials("note\n" + s); got != "note "+Placeholder || Credentials(got) != got {
			t.Error(got)
		}
	}
}

func TestSanitizeText(t *testing.T) {
	for raw, want := range map[string]string{
		"https://user:pass@host/path?sign=value&ok=1": "https://" + Placeholder + "@host/path?sign=" + Placeholder + "&ok=1",
		"message?si\u200bgn=value":                    "message?sign=" + Placeholder,
		`a=1\u0026auth=private`:                       `a=1\u0026auth=` + Placeholder,
		"error: Bearer sample":                        "error: " + Placeholder,
		"bad gateway 502":                             "bad gateway 502",
	} {
		if got := SanitizeText(raw); got != want || SanitizeText(got) != got {
			t.Errorf("got %q, want %q", got, want)
		}
	}
}

func TestOperatorTextRedactionBoundaries(t *testing.T) {
	for _, raw := range []string{
		"API key not valid: AIzaDummy0123456789abcdefghijklmno9876",
		`{\"x-goog-api-key\":\"Dummy1\",\"access_token\":\"Dummy2\",\"api_key\":\"Dummy3\"}`,
		"Authorization: Basic Dummy", `"Authorization":"Token Dummy"`, `{\"Authorization\":\"ApiKey Dummy\"}`,
		"API key: Dummy", "Authorization: Dummy", "Basic Dummy", "Token Dummy", "ApiKey Dummy",
		"GET /v1?x=1&amp;key=Dummy", "GET /v1?key=Dummy%26api-key=Dummy%26ok=1",
		"GET /v1?x=1%26key=Dummy", "GET /v1?api-key=Dummy",
	} {
		for _, f := range []func(string) string{Credentials, SanitizeText} {
			got := f(raw)
			if strings.Contains(got, "Dummy") || !strings.Contains(got, Placeholder) || f(got) != got || strings.HasSuffix(raw, "%26ok=1") && !strings.HasSuffix(got, "%26ok=1") {
				t.Errorf("%q -> %q", raw, got)
			}
		}
	}
	for _, url := range []string{"https://api.example.com?email=ops@corp.com", "https://api.example.com#ops@corp.com"} {
		if got := SanitizeText(url); got != url {
			t.Errorf("domain changed: %s", got)
		}
	}
}
