package redact

import "testing"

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
