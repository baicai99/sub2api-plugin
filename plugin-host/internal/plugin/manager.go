package plugin

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

var (
	ErrPluginNotFound = errors.New("plugin not found")
	ErrPluginInvalid  = errors.New("invalid plugin package")
)

// Manager owns plugin installation, lifecycle state transitions, and asset serving lookups.
type Manager struct {
	dataDir   string
	sourceDir string

	mu            sync.RWMutex
	plugins       map[string]Record
	stateExisted  bool
	onPurgeConfig func(pluginID string)
}

// NewManager initializes the plugin manager rooted at dataDir (isolated from Sub2API).
func NewManager(dataDir, sourceDir string) (*Manager, error) {
	if strings.TrimSpace(dataDir) == "" {
		return nil, fmt.Errorf("PLUGIN_DATA_DIR must not be empty")
	}
	absData, err := filepath.Abs(dataDir)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Join(absData, "plugins"), 0o755); err != nil {
		return nil, fmt.Errorf("create plugins dir: %w", err)
	}
	if err := os.MkdirAll(filepath.Join(absData, "configs"), 0o755); err != nil {
		return nil, fmt.Errorf("create configs dir: %w", err)
	}

	m := &Manager{
		dataDir:   absData,
		sourceDir: strings.TrimSpace(sourceDir),
		plugins:   make(map[string]Record),
	}
	if err := m.loadState(); err != nil {
		return nil, err
	}
	return m, nil
}

// SetOnPurgeConfig registers a hook called when a plugin is uninstalled with purge=true.
func (m *Manager) SetOnPurgeConfig(fn func(pluginID string)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.onPurgeConfig = fn
}

// DataDir returns the isolated plugin data root directory.
func (m *Manager) DataDir() string {
	return m.dataDir
}

// ConfigPath returns the isolated config file path for a given plugin ID.
func (m *Manager) ConfigPath(pluginID string) string {
	return filepath.Join(m.dataDir, "configs", pluginID+".json")
}

// BootstrapFromSource auto-installs and enables plugins listed in autoEnable on first boot
// (when plugin-state.json did not previously exist).
func (m *Manager) BootstrapFromSource(autoEnable []string) ([]string, error) {
	if m.sourceDir == "" || len(autoEnable) == 0 {
		return nil, nil
	}
	m.mu.RLock()
	existed := m.stateExisted
	m.mu.RUnlock()
	if existed {
		return nil, nil
	}

	entries, err := os.ReadDir(m.sourceDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("read PLUGIN_SOURCE_DIR: %w", err)
	}

	wantAll := false
	wantSet := make(map[string]bool, len(autoEnable))
	for _, id := range autoEnable {
		if id == "*" {
			wantAll = true
		} else {
			wantSet[id] = true
		}
	}

	var enabled []string
	for _, e := range entries {
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		dirPath := filepath.Join(m.sourceDir, e.Name())
		manifestPath := filepath.Join(dirPath, "plugin.json")
		raw, err := os.ReadFile(manifestPath)
		if err != nil {
			continue
		}
		var mf Manifest
		if err := json.Unmarshal(raw, &mf); err != nil {
			continue
		}
		if !wantAll && !wantSet[mf.ID] && !wantSet[e.Name()] {
			continue
		}
		rec, err := m.InstallFromPath(dirPath, true)
		if err != nil {
			return enabled, fmt.Errorf("auto-enable plugin %q: %w", e.Name(), err)
		}
		enabled = append(enabled, rec.ID)
	}
	return enabled, nil
}

// InstallFromPath installs or upgrades a plugin from a directory, .tar.gz, or .zip path.
func (m *Manager) InstallFromPath(srcPath string, enable bool) (Record, error) {
	srcPath = strings.TrimSpace(srcPath)
	if srcPath == "" {
		return Record{}, fmt.Errorf("%w: empty source_path", ErrPluginInvalid)
	}

	resolved := srcPath
	if _, err := os.Stat(resolved); err != nil && m.sourceDir != "" {
		if candidate, joinErr := safeJoin(m.sourceDir, srcPath); joinErr == nil {
			if _, statErr := os.Stat(candidate); statErr == nil {
				resolved = candidate
			}
		}
	}

	stagingDir, err := os.MkdirTemp(filepath.Join(m.dataDir, "plugins"), ".staging-*")
	if err != nil {
		return Record{}, err
	}
	defer os.RemoveAll(stagingDir)

	if err := extractPackageFromPath(resolved, stagingDir); err != nil {
		return Record{}, fmt.Errorf("%w: %v", ErrPluginInvalid, err)
	}
	return m.finalizeInstall(stagingDir, enable)
}

// InstallFromArchiveBytes installs or upgrades a plugin from raw .tar.gz or .zip bytes.
func (m *Manager) InstallFromArchiveBytes(data []byte, enable bool) (Record, error) {
	stagingDir, err := os.MkdirTemp(filepath.Join(m.dataDir, "plugins"), ".staging-*")
	if err != nil {
		return Record{}, err
	}
	defer os.RemoveAll(stagingDir)

	if err := extractArchiveBytes(data, stagingDir); err != nil {
		return Record{}, fmt.Errorf("%w: %v", ErrPluginInvalid, err)
	}
	return m.finalizeInstall(stagingDir, enable)
}

func (m *Manager) finalizeInstall(stagingDir string, enable bool) (Record, error) {
	manifestBytes, err := os.ReadFile(filepath.Join(stagingDir, "plugin.json"))
	if err != nil {
		return Record{}, fmt.Errorf("%w: missing plugin.json", ErrPluginInvalid)
	}
	var mf Manifest
	if err := json.Unmarshal(manifestBytes, &mf); err != nil {
		return Record{}, fmt.Errorf("%w: parse plugin.json: %v", ErrPluginInvalid, err)
	}
	if err := mf.Validate(); err != nil {
		return Record{}, fmt.Errorf("%w: %v", ErrPluginInvalid, err)
	}

	// Verify declared frontend entry files exist under stagingDir/assets/
	if mf.Frontend.EntryJS != "" {
		if err := ensureAssetExists(stagingDir, mf.Frontend.EntryJS); err != nil {
			return Record{}, fmt.Errorf("%w: frontend.entry_js: %v", ErrPluginInvalid, err)
		}
	}
	if mf.Frontend.EntryCSS != "" {
		if err := ensureAssetExists(stagingDir, mf.Frontend.EntryCSS); err != nil {
			return Record{}, fmt.Errorf("%w: frontend.entry_css: %v", ErrPluginInvalid, err)
		}
	}

	checksum, err := computeDirChecksum(stagingDir)
	if err != nil {
		return Record{}, fmt.Errorf("compute checksum: %w", err)
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	targetDir := filepath.Join(m.dataDir, "plugins", mf.ID)
	backupDir := ""
	if _, err := os.Stat(targetDir); err == nil {
		backupDir = filepath.Join(m.dataDir, "plugins", fmt.Sprintf(".backup-%s-%d", mf.ID, time.Now().UnixNano()))
		if err := os.Rename(targetDir, backupDir); err != nil {
			return Record{}, fmt.Errorf("backup existing plugin: %w", err)
		}
	}

	if err := os.Rename(stagingDir, targetDir); err != nil {
		if backupDir != "" {
			_ = os.Rename(backupDir, targetDir)
		}
		return Record{}, fmt.Errorf("activate plugin directory: %w", err)
	}

	now := time.Now().UTC()
	prev, existed := m.plugins[mf.ID]
	status := StatusDisabled
	installedAt := now
	if existed {
		installedAt = prev.InstalledAt
		status = prev.Status
	}
	if enable {
		status = StatusEnabled
	}

	rec := Record{
		ID:          mf.ID,
		Status:      status,
		Checksum:    checksum,
		InstalledAt: installedAt,
		UpdatedAt:   now,
		Manifest:    mf,
	}
	m.plugins[mf.ID] = rec
	if err := m.saveStateLocked(); err != nil {
		if existed {
			m.plugins[mf.ID] = prev
		} else {
			delete(m.plugins, mf.ID)
		}
		_ = os.RemoveAll(targetDir)
		if backupDir != "" {
			_ = os.Rename(backupDir, targetDir)
		}
		return Record{}, err
	}
	if backupDir != "" {
		_ = os.RemoveAll(backupDir)
	}
	return rec, nil
}

func ensureAssetExists(pluginRoot, declared string) error {
	norm, err := NormalizeAssetRelPath(declared)
	if err != nil {
		return err
	}
	assetPath := filepath.Join(pluginRoot, "assets", filepath.FromSlash(norm))
	info, err := os.Stat(assetPath)
	if err != nil {
		return fmt.Errorf("missing file assets/%s", norm)
	}
	if info.IsDir() {
		return fmt.Errorf("assets/%s is a directory", norm)
	}
	return nil
}

// Enable transitions an installed plugin to enabled.
func (m *Manager) Enable(id string) (Record, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	prev, ok := m.plugins[id]
	if !ok {
		return Record{}, ErrPluginNotFound
	}
	if prev.Status != StatusEnabled {
		next := prev
		next.Status = StatusEnabled
		next.UpdatedAt = time.Now().UTC()
		m.plugins[id] = next
		if err := m.saveStateLocked(); err != nil {
			m.plugins[id] = prev
			return Record{}, err
		}
		return next, nil
	}
	return prev, nil
}

// Disable transitions an installed plugin to disabled.
func (m *Manager) Disable(id string) (Record, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	prev, ok := m.plugins[id]
	if !ok {
		return Record{}, ErrPluginNotFound
	}
	if prev.Status != StatusDisabled {
		next := prev
		next.Status = StatusDisabled
		next.UpdatedAt = time.Now().UTC()
		m.plugins[id] = next
		if err := m.saveStateLocked(); err != nil {
			m.plugins[id] = prev
			return Record{}, err
		}
		return next, nil
	}
	return prev, nil
}

// Uninstall disables (if enabled), removes plugin files and registry entry, and optionally purges config.
func (m *Manager) Uninstall(id string, purge bool) error {
	m.mu.Lock()
	prev, ok := m.plugins[id]
	if !ok {
		m.mu.Unlock()
		return ErrPluginNotFound
	}

	delete(m.plugins, id)
	if err := m.saveStateLocked(); err != nil {
		m.plugins[id] = prev
		m.mu.Unlock()
		return err
	}
	hook := m.onPurgeConfig
	m.mu.Unlock()

	_ = os.RemoveAll(filepath.Join(m.dataDir, "plugins", id))
	if purge {
		_ = os.Remove(m.ConfigPath(id))
		if hook != nil {
			hook(id)
		}
	}
	return nil
}

// List returns all installed plugins sorted deterministically by ID.
func (m *Manager) List() []Record {
	m.mu.RLock()
	defer m.mu.RUnlock()

	out := make([]Record, 0, len(m.plugins))
	for _, r := range m.plugins {
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].ID < out[j].ID
	})
	return out
}

// Get returns a single plugin record by ID.
func (m *Manager) Get(id string) (Record, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	r, ok := m.plugins[id]
	return r, ok
}

// IsEnabled returns true iff the plugin is installed and currently enabled.
func (m *Manager) IsEnabled(id string) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	r, ok := m.plugins[id]
	return ok && r.Status == StatusEnabled
}

// EnabledIDs returns sorted IDs of all enabled plugins.
func (m *Manager) EnabledIDs() []string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	ids := make([]string, 0)
	for id, r := range m.plugins {
		if r.Status == StatusEnabled {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	return ids
}

// EnabledFrontendAssets returns frontend CSS/JS injection descriptors for all enabled plugins.
func (m *Manager) EnabledFrontendAssets() []FrontendAssets {
	m.mu.RLock()
	defer m.mu.RUnlock()

	var recs []Record
	for _, r := range m.plugins {
		if r.Status != StatusEnabled {
			continue
		}
		if r.Manifest.Frontend.EntryJS == "" && r.Manifest.Frontend.EntryCSS == "" {
			continue
		}
		recs = append(recs, r)
	}
	sort.Slice(recs, func(i, j int) bool {
		return recs[i].ID < recs[j].ID
	})

	out := make([]FrontendAssets, 0, len(recs))
	for _, r := range recs {
		tag := r.AssetTag()
		item := FrontendAssets{
			ID:         r.ID,
			VersionTag: tag,
		}
		if r.Manifest.Frontend.EntryCSS != "" {
			if norm, err := NormalizeAssetRelPath(r.Manifest.Frontend.EntryCSS); err == nil {
				item.CSSURL = fmt.Sprintf("/plugins/%s/assets/%s?v=%s", r.ID, norm, tag)
			}
		}
		if r.Manifest.Frontend.EntryJS != "" {
			if norm, err := NormalizeAssetRelPath(r.Manifest.Frontend.EntryJS); err == nil {
				item.JSURL = fmt.Sprintf("/plugins/%s/assets/%s?v=%s", r.ID, norm, tag)
			}
		}
		if item.CSSURL != "" || item.JSURL != "" {
			out = append(out, item)
		}
	}
	return out
}

// HasEnabledFrontendPlugins returns true if at least one enabled plugin declares frontend assets.
func (m *Manager) HasEnabledFrontendPlugins() bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, r := range m.plugins {
		if r.Status == StatusEnabled && (r.Manifest.Frontend.EntryJS != "" || r.Manifest.Frontend.EntryCSS != "") {
			return true
		}
	}
	return false
}

// ResolveEnabledAsset resolves an asset file path ONLY if the plugin is installed and enabled.
func (m *Manager) ResolveEnabledAsset(pluginID, relPath string) (string, error) {
	if !validPluginIDRe.MatchString(pluginID) {
		return "", ErrPluginNotFound
	}
	if !m.IsEnabled(pluginID) {
		return "", ErrPluginNotFound
	}

	norm, err := NormalizeAssetRelPath(relPath)
	if err != nil {
		return "", ErrPluginNotFound
	}
	assetsRoot := filepath.Join(m.dataDir, "plugins", pluginID, "assets")
	fullPath, err := safeJoin(assetsRoot, norm)
	if err != nil {
		return "", ErrPluginNotFound
	}
	info, err := os.Stat(fullPath)
	if err != nil || info.IsDir() {
		return "", ErrPluginNotFound
	}
	return fullPath, nil
}

func (m *Manager) stateFilePath() string {
	return filepath.Join(m.dataDir, "plugin-state.json")
}

func (m *Manager) loadState() error {
	raw, err := os.ReadFile(m.stateFilePath())
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			m.stateExisted = false
			return nil
		}
		return fmt.Errorf("read plugin state: %w", err)
	}
	m.stateExisted = true
	var st StateFile
	if err := json.Unmarshal(raw, &st); err != nil {
		return fmt.Errorf("parse plugin state: %w", err)
	}
	if st.Plugins != nil {
		m.plugins = st.Plugins
	}
	return nil
}

func (m *Manager) saveStateLocked() error {
	st := StateFile{
		SchemaVersion: 1,
		UpdatedAt:     time.Now().UTC(),
		Plugins:       m.plugins,
	}
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	target := m.stateFilePath()
	tmp := fmt.Sprintf("%s.tmp.%d", target, time.Now().UnixNano())
	if err := os.WriteFile(tmp, append(data, '\n'), 0o644); err != nil {
		return fmt.Errorf("write temp plugin state: %w", err)
	}
	if err := os.Rename(tmp, target); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("commit plugin state: %w", err)
	}
	m.stateExisted = true
	return nil
}
