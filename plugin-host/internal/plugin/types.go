package plugin

import (
	"fmt"
	"path"
	"regexp"
	"strings"
	"time"
)

const (
	StatusDisabled = "disabled"
	StatusEnabled  = "enabled"
)

var validPluginIDRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

// FrontendManifest declares frontend injection entrypoints.
type FrontendManifest struct {
	EntryJS     string   `json:"entry_js,omitempty"`
	EntryCSS    string   `json:"entry_css,omitempty"`
	MountRoutes []string `json:"mount_routes,omitempty"`
}

// Manifest matches the plugin.json contract defined in docs/architecture-research.md.
type Manifest struct {
	SchemaVersion     int              `json:"schema_version"`
	ID                string           `json:"id"`
	Name              string           `json:"name"`
	Version           string           `json:"version"`
	Description       string           `json:"description,omitempty"`
	Author            string           `json:"author,omitempty"`
	CompatibleSub2API string           `json:"compatible_sub2api,omitempty"`
	Capabilities      []string         `json:"capabilities,omitempty"`
	Frontend          FrontendManifest `json:"frontend,omitempty"`
	DefaultConfig     map[string]any   `json:"default_config,omitempty"`
}

// Validate enforces strict schema and path safety rules on a plugin manifest.
func (m *Manifest) Validate() error {
	if m.SchemaVersion != 1 {
		return fmt.Errorf("unsupported plugin schema_version %d (expected 1)", m.SchemaVersion)
	}
	if !validPluginIDRe.MatchString(m.ID) {
		return fmt.Errorf("invalid plugin id %q: must match %s", m.ID, validPluginIDRe.String())
	}
	if strings.TrimSpace(m.Name) == "" {
		return fmt.Errorf("plugin manifest missing name")
	}
	if strings.TrimSpace(m.Version) == "" {
		return fmt.Errorf("plugin manifest missing version")
	}
	if m.Frontend.EntryJS != "" {
		if _, err := NormalizeAssetRelPath(m.Frontend.EntryJS); err != nil {
			return fmt.Errorf("invalid frontend.entry_js: %w", err)
		}
	}
	if m.Frontend.EntryCSS != "" {
		if _, err := NormalizeAssetRelPath(m.Frontend.EntryCSS); err != nil {
			return fmt.Errorf("invalid frontend.entry_css: %w", err)
		}
	}
	return nil
}

// NormalizeAssetRelPath normalizes a manifest asset path (e.g. "assets/loader.js" or "loader.js")
// to a clean relative path under the plugin's assets/ directory ("loader.js").
func NormalizeAssetRelPath(raw string) (string, error) {
	raw = strings.TrimSpace(strings.ReplaceAll(raw, "\\", "/"))
	raw = strings.TrimPrefix(raw, "./")
	raw = strings.TrimPrefix(raw, "/")
	if raw == "" {
		return "", fmt.Errorf("empty asset path")
	}
	clean := path.Clean(raw)
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") || strings.HasPrefix(clean, "/") {
		return "", fmt.Errorf("path traversal rejected: %q", raw)
	}
	if clean == "assets" {
		return "", fmt.Errorf("asset path points to directory: %q", raw)
	}
	clean = strings.TrimPrefix(clean, "assets/")
	if clean == "" || clean == "." || strings.HasPrefix(clean, "../") {
		return "", fmt.Errorf("invalid asset path: %q", raw)
	}
	return clean, nil
}

// Record represents an installed plugin persisted in plugin-state.json.
type Record struct {
	ID          string    `json:"id"`
	Status      string    `json:"status"`
	Checksum    string    `json:"checksum"`
	InstalledAt time.Time `json:"installed_at"`
	UpdatedAt   time.Time `json:"updated_at"`
	Manifest    Manifest  `json:"manifest"`
}

// AssetTag returns a stable cache-busting query token for the plugin version + checksum.
func (r Record) AssetTag() string {
	short := r.Checksum
	if len(short) > 8 {
		short = short[:8]
	}
	if short == "" {
		return r.Manifest.Version
	}
	return r.Manifest.Version + "-" + short
}

// FrontendAssets describes the URLs to inject for an enabled plugin.
type FrontendAssets struct {
	ID         string
	VersionTag string
	CSSURL     string
	JSURL      string
}

// StateFile is persisted atomically at <PLUGIN_DATA_DIR>/plugin-state.json.
type StateFile struct {
	SchemaVersion int               `json:"schema_version"`
	UpdatedAt     time.Time         `json:"updated_at"`
	Plugins       map[string]Record `json:"plugins"`
}
