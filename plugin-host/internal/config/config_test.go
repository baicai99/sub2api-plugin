package config

import (
	"strings"
	"testing"
)

func TestConfig_AuthCacheTTLAndUpstreamURLValidation(t *testing.T) {
	t.Run("auth_cache_ttl_semantics", func(t *testing.T) {
		cases := []struct {
			name string
			val  string
			set  bool
			want int
		}{
			{name: "unset_defaults_to_30", set: false, want: DefaultAuthCacheTTLSeconds},
			{name: "empty_defaults_to_30", set: true, val: "", want: DefaultAuthCacheTTLSeconds},
			{name: "whitespace_defaults_to_30", set: true, val: "   ", want: DefaultAuthCacheTTLSeconds},
			{name: "invalid_string_defaults_to_30", set: true, val: "abc", want: DefaultAuthCacheTTLSeconds},
			{name: "negative_defaults_to_30", set: true, val: "-10", want: DefaultAuthCacheTTLSeconds},
			{name: "zero_explicitly_disables_cache", set: true, val: "0", want: 0},
			{name: "one_second_preserved", set: true, val: "1", want: 1},
			{name: "in_range_preserved", set: true, val: "120", want: 120},
			{name: "max_boundary_preserved", set: true, val: "300", want: MaxAuthCacheTTLSeconds},
			{name: "over_max_clamped_to_300", set: true, val: "301", want: MaxAuthCacheTTLSeconds},
			{name: "huge_value_clamped_to_300", set: true, val: "86400", want: MaxAuthCacheTTLSeconds},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Setenv("SUB2API_UPSTREAM_URL", "http://sub2api:8080")
				if tc.set {
					t.Setenv("AUTH_CACHE_TTL_SECONDS", tc.val)
				} else {
					t.Setenv("AUTH_CACHE_TTL_SECONDS", "")
				}
				cfg, err := Load()
				if err != nil {
					t.Fatalf("Load() failed: %v", err)
				}
				if cfg.AuthCacheTTLSeconds != tc.want {
					t.Fatalf("AuthCacheTTLSeconds = %d, want %d", cfg.AuthCacheTTLSeconds, tc.want)
				}
			})
		}
	})

	t.Run("upstream_url_validation", func(t *testing.T) {
		validURLs := []struct {
			input string
			want  string
		}{
			{"http://sub2api:8080", "http://sub2api:8080"},
			{"https://sub2api.example.com/", "https://sub2api.example.com"},
			{"HTTP://127.0.0.1:8080/prefix/", "HTTP://127.0.0.1:8080/prefix"},
			{"http://[::1]:8080", "http://[::1]:8080"},
		}
		for _, tc := range validURLs {
			t.Run("valid_"+tc.input, func(t *testing.T) {
				t.Setenv("SUB2API_UPSTREAM_URL", tc.input)
				cfg, err := Load()
				if err != nil {
					t.Fatalf("expected valid URL %q to pass, got error: %v", tc.input, err)
				}
				if cfg.Sub2APIUpstreamURL != tc.want {
					t.Fatalf("Sub2APIUpstreamURL = %q, want %q", cfg.Sub2APIUpstreamURL, tc.want)
				}
			})
		}

		invalidURLs := []struct {
			name  string
			input string
		}{
			{"file_scheme", "file:///etc/passwd"},
			{"ftp_scheme", "ftp://sub2api:21"},
			{"javascript_scheme", "javascript:alert(1)"},
			{"missing_scheme", "sub2api:8080"},
			{"missing_host", "http:///api"},
			{"only_port_no_hostname", "http://:8080"},
			{"embedded_user_pass", "http://admin:supersecret@sub2api:8080"},
			{"embedded_user_only", "https://admin@sub2api.example.com"},
			{"space_in_host", "http://sub2 api:8080"},
			{"query_params", "http://sub2api:8080?a=1"},
			{"force_query_empty", "http://sub2api:8080?"},
			{"fragment", "http://sub2api:8080#frag"},
			{"empty_fragment", "http://sub2api:8080#"},
			{"query_and_fragment", "http://sub2api:8080/api?a=1#frag"},
			{"malformed_url_with_credentials", "http://user:secret@bad:port:123"},
		}
		for _, tc := range invalidURLs {
			t.Run("invalid_"+tc.name, func(t *testing.T) {
				t.Setenv("SUB2API_UPSTREAM_URL", tc.input)
				cfg, err := Load()
				if err == nil {
					t.Fatalf("expected invalid URL %q to fail, got cfg=%+v", tc.input, cfg)
				}
				if strings.Contains(err.Error(), "supersecret") || strings.Contains(err.Error(), "secret") {
					t.Fatalf("error message must not leak embedded credentials: %v", err)
				}
			})
		}
	})
}
