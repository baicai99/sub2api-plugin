package redact

import "testing"

func TestR2Credentials(t *testing.T) {
	for _, s := range []string{"Bearer user:pass", "sk-project-secret123", "eyJfixture.payload.sig", "123456789:AAHdqTcvCH1vGWJxfSeofSAs0K5PALDsaw", "bot_token=example", "admin_api_key=example", "db_password=example", "refresh_token=example", "client_secret=example", "to\u200bken=example"} {
		if got := Credentials("note\n" + s); got != "note "+Placeholder || Credentials(got) != got {
			t.Error(got)
		}
	}
}
