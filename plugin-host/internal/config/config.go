package config

import (
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"
)

const (
	HostVersion                = "1.0.0"
	DefaultAuthCacheTTLSeconds = 30
	MaxAuthCacheTTLSeconds     = 300
)

// Config holds runtime configuration for sub2api-plugin-host.
type Config struct {
	ListenAddr         string
	Sub2APIUpstreamURL string

	DatabaseURL      string
	DatabaseHost     string
	DatabasePort     int
	DatabaseUser     string
	DatabasePassword string
	DatabaseName     string
	DatabaseSSLMode  string
	DatabaseMaxConns int32
	DatabaseMinConns int32

	PluginDataDir     string
	PluginSourceDir   string
	AutoEnablePlugins []string
	PluginCtlToken    string

	// Optional Sub2API Admin API key for unattended auto-apply priority sync (NEVER logged).
	Sub2APIAdminAPIKey string

	AuthCacheTTLSeconds int
	LogLevel            string

	// Environment-only proactive alerting SSRF controls (NEVER writable via HTTP API or policy.json).
	AlertAllowInsecureHTTP        bool
	AlertWebhookAllowPrivateHosts []string
}

// Load reads host configuration from environment variables with safe defaults.
func Load() (*Config, error) {
	cfg := &Config{
		ListenAddr:          envOrDefault("LISTEN_ADDR", ":8088"),
		Sub2APIUpstreamURL:  strings.TrimRight(envOrDefault("SUB2API_UPSTREAM_URL", "http://sub2api:8080"), "/"),
		DatabaseURL:         strings.TrimSpace(os.Getenv("DATABASE_URL")),
		DatabaseHost:        envOrDefault("DATABASE_HOST", "postgres"),
		DatabasePort:        envInt("DATABASE_PORT", 5432),
		DatabaseUser:        envOrDefault("DATABASE_USER", envOrDefault("POSTGRES_USER", "sub2api")),
		DatabasePassword:    envOrDefault("DATABASE_PASSWORD", os.Getenv("POSTGRES_PASSWORD")),
		DatabaseName:        envOrDefault("DATABASE_DBNAME", envOrDefault("POSTGRES_DB", "sub2api")),
		DatabaseSSLMode:     envOrDefault("DATABASE_SSLMODE", "disable"),
		DatabaseMaxConns:    int32(envInt("DATABASE_MAX_CONNS", 10)),
		DatabaseMinConns:    int32(envInt("DATABASE_MIN_CONNS", 1)),
		PluginDataDir:       envOrDefault("PLUGIN_DATA_DIR", "/data"),
		PluginSourceDir:     strings.TrimSpace(os.Getenv("PLUGIN_SOURCE_DIR")),
		AutoEnablePlugins:   parseCSV(os.Getenv("AUTO_ENABLE_PLUGINS")),
		PluginCtlToken:      strings.TrimSpace(os.Getenv("PLUGIN_CTL_TOKEN")),
		Sub2APIAdminAPIKey:            strings.TrimSpace(os.Getenv("SUB2API_ADMIN_API_KEY")),
		AuthCacheTTLSeconds:           envInt("AUTH_CACHE_TTL_SECONDS", DefaultAuthCacheTTLSeconds),
		LogLevel:                      strings.ToLower(envOrDefault("LOG_LEVEL", "info")),
		AlertAllowInsecureHTTP:        envBool("ALERT_ALLOW_INSECURE_HTTP", false),
		AlertWebhookAllowPrivateHosts: parseCSV(os.Getenv("ALERT_WEBHOOK_ALLOW_PRIVATE_HOSTS")),
	}

	if err := validateUpstreamURL(cfg.Sub2APIUpstreamURL); err != nil {
		return nil, fmt.Errorf("invalid SUB2API_UPSTREAM_URL: %w", err)
	}
	if cfg.DatabaseMaxConns < 1 {
		cfg.DatabaseMaxConns = 10
	}
	if cfg.DatabaseMinConns < 0 {
		cfg.DatabaseMinConns = 0
	}
	if cfg.DatabaseMinConns > cfg.DatabaseMaxConns {
		cfg.DatabaseMinConns = cfg.DatabaseMaxConns
	}
	if cfg.AuthCacheTTLSeconds < 0 {
		cfg.AuthCacheTTLSeconds = DefaultAuthCacheTTLSeconds
	} else if cfg.AuthCacheTTLSeconds > MaxAuthCacheTTLSeconds {
		cfg.AuthCacheTTLSeconds = MaxAuthCacheTTLSeconds
	}
	return cfg, nil
}

func validateUpstreamURL(raw string) error {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return fmt.Errorf("empty URL")
	}
	u, err := url.Parse(raw)
	if err != nil {
		// Never return raw *url.Error which echoes the input URL (may contain credentials).
		return fmt.Errorf("malformed URL")
	}
	scheme := strings.ToLower(strings.TrimSpace(u.Scheme))
	if scheme != "http" && scheme != "https" {
		return fmt.Errorf("unsupported scheme %q (expected http or https)", u.Scheme)
	}
	if strings.TrimSpace(u.Host) == "" || strings.TrimSpace(u.Hostname()) == "" {
		return fmt.Errorf("missing host")
	}
	if u.User != nil {
		return fmt.Errorf("embedded credentials are not permitted")
	}
	if u.RawQuery != "" || u.ForceQuery {
		return fmt.Errorf("query parameters are not permitted")
	}
	if u.Fragment != "" || strings.Contains(raw, "#") {
		return fmt.Errorf("URL fragments are not permitted")
	}
	return nil
}

// BuildDatabaseDSN constructs the PostgreSQL connection string.
func (c *Config) BuildDatabaseDSN() string {
	if c.DatabaseURL != "" {
		return c.DatabaseURL
	}
	u := &url.URL{
		Scheme: "postgres",
		Host:   fmt.Sprintf("%s:%d", c.DatabaseHost, c.DatabasePort),
		Path:   "/" + c.DatabaseName,
	}
	if c.DatabasePassword != "" {
		u.User = url.UserPassword(c.DatabaseUser, c.DatabasePassword)
	} else {
		u.User = url.User(c.DatabaseUser)
	}
	q := u.Query()
	if c.DatabaseSSLMode != "" {
		q.Set("sslmode", c.DatabaseSSLMode)
	}
	u.RawQuery = q.Encode()
	return u.String()
}

func envOrDefault(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func envInt(key string, fallback int) int {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return fallback
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return fallback
	}
	return n
}

func envBool(key string, fallback bool) bool {
	v := strings.ToLower(strings.TrimSpace(os.Getenv(key)))
	if v == "" {
		return fallback
	}
	return v == "true"
}

func parseCSV(raw string) []string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}
