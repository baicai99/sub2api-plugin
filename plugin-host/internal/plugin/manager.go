package plugin

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

var (
	ErrPluginNotFound    = errors.New("plugin not found")
	ErrPluginInvalid     = errors.New("invalid plugin package")
	ErrSourceDirDisabled = errors.New("plugin source directory is disabled")
	ErrSourcePathInvalid = errors.New("invalid plugin source path")
	ErrArchiveTooLarge   = errors.New("plugin archive exceeds size limit")
)

var nonceFallbackSeq atomic.Uint64

// Manager owns plugin installation, lifecycle state transitions, and asset serving lookups.
//
// Lock ordering DAG:
//   Level 0: hookMu — serializes lifecycle write operations (BootstrapFromSource, InstallFromPath,
//                     InstallFromArchiveBytes, Enable, Disable, Uninstall) and lifecycle hooks
//                     (onDisable, onPurgeConfig). NEVER acquired by read-only methods.
//   Level 1: mu     — protects plugins, installGen, lifecycleGen, stateExisted, and hook pointers.
//                     Always acquired after hookMu when both are taken.
//   Lock-free: enabledFlags (sync.Map of *atomic.Bool) — updated under mu.Lock; read without locks
//                     by IsEnabledLockFree so callers holding external locks (e.g. alerting.Engine.mu)
//                     never introduce an ordering edge into Manager.mu.
type Manager struct {
	dataDir   string
	sourceDir string

	hookMu sync.Mutex

	mu                sync.RWMutex
	plugins           map[string]Record
	enabledFlags      sync.Map // pluginID string -> *atomic.Bool
	installGen        map[string]uint64
	lifecycleGen      map[string]uint64
	stateExisted      bool
	onDisable         func(pluginID string)
	onPurgeConfig     func(pluginID string)
	beforeDisableHook func() // optional test hook invoked after Disable unlocks mu (while hookMu is held)
	beforePurgeHook   func() // optional test hook invoked after Uninstall unlocks mu (while hookMu is held)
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
		dataDir:      absData,
		sourceDir:    strings.TrimSpace(sourceDir),
		plugins:      make(map[string]Record),
		installGen:   make(map[string]uint64),
		lifecycleGen: make(map[string]uint64),
	}
	// Deterministic 3-stage crash-safe startup protocol:
	// 1. Load committed state
	// 2. Recover interrupted install/upgrade/uninstall transitions from valid backup candidates
	// 3. Clean remaining orphan work directories
	if err := m.loadState(); err != nil {
		return nil, err
	}
	m.recoverInterruptedTransitions()
	m.cleanupOrphanWorkDirs()
	return m, nil
}

type backupCandidate struct {
	path     string
	name     string
	checksum string
	isBackup bool
	modTime  time.Time
}

func validatePluginDir(dir, expectedID string) (Manifest, string, error) {
	fi, err := os.Lstat(dir)
	if err != nil {
		return Manifest{}, "", err
	}
	if fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
		return Manifest{}, "", fmt.Errorf("plugin directory %q is not a real directory", dir)
	}
	manifestPath := filepath.Join(dir, "plugin.json")
	raw, err := readLimitedFile(manifestPath, 1<<20)
	if err != nil {
		return Manifest{}, "", fmt.Errorf("read plugin.json: %w", err)
	}
	var mf Manifest
	if err := json.Unmarshal(raw, &mf); err != nil {
		return Manifest{}, "", fmt.Errorf("parse plugin.json: %w", err)
	}
	if err := mf.Validate(); err != nil {
		return Manifest{}, "", err
	}
	if expectedID != "" && mf.ID != expectedID {
		return Manifest{}, "", fmt.Errorf("manifest id %q does not match expected %q", mf.ID, expectedID)
	}
	if mf.Frontend.EntryJS != "" {
		if err := ensureAssetExistsNoFollow(dir, mf.Frontend.EntryJS); err != nil {
			return Manifest{}, "", fmt.Errorf("frontend.entry_js: %w", err)
		}
	}
	if mf.Frontend.EntryCSS != "" {
		if err := ensureAssetExistsNoFollow(dir, mf.Frontend.EntryCSS); err != nil {
			return Manifest{}, "", fmt.Errorf("frontend.entry_css: %w", err)
		}
	}
	checksum, err := computeDirChecksum(dir)
	if err != nil {
		return Manifest{}, "", fmt.Errorf("compute checksum: %w", err)
	}
	return mf, checksum, nil
}

func ensureAssetExistsNoFollow(pluginRoot, declared string) error {
	norm, err := NormalizeAssetRelPath(declared)
	if err != nil {
		return err
	}
	assetsRoot := filepath.Join(pluginRoot, "assets")
	assetPath, err := safeJoin(assetsRoot, norm)
	if err != nil {
		return err
	}
	f, _, err := openRegularNoFollow(assetPath)
	if err != nil {
		return fmt.Errorf("missing or invalid file assets/%s: %w", norm, err)
	}
	_ = f.Close()
	return nil
}

func findBestBackupCandidate(pluginsDir, id, wantChecksum string, requireChecksumMatch, backupOnly bool) (string, string) {
	entries, err := os.ReadDir(pluginsDir)
	if err != nil {
		return "", ""
	}
	backupPrefix := ".backup-" + id + "-"
	uninstallingPrefix := ".uninstalling-" + id + "-"
	var candidates []backupCandidate
	for _, e := range entries {
		name := e.Name()
		isBackup := strings.HasPrefix(name, backupPrefix)
		isUninstalling := !backupOnly && strings.HasPrefix(name, uninstallingPrefix)
		if !isBackup && !isUninstalling {
			continue
		}
		if e.Type()&os.ModeSymlink != 0 {
			continue
		}
		candPath := filepath.Join(pluginsDir, name)
		info, lstatErr := os.Lstat(candPath)
		if lstatErr != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			continue
		}
		_, checksum, valErr := validatePluginDir(candPath, id)
		if valErr != nil {
			continue
		}
		if requireChecksumMatch && wantChecksum != "" && checksum != wantChecksum {
			continue
		}
		candidates = append(candidates, backupCandidate{
			path:     candPath,
			name:     name,
			checksum: checksum,
			isBackup: isBackup,
			modTime:  info.ModTime(),
		})
	}
	if len(candidates) == 0 {
		return "", ""
	}
	sort.Slice(candidates, func(i, j int) bool {
		a, b := candidates[i], candidates[j]
		if wantChecksum != "" {
			aMatch := a.checksum == wantChecksum
			bMatch := b.checksum == wantChecksum
			if aMatch != bMatch {
				return aMatch
			}
		}
		if a.isBackup != b.isBackup {
			return a.isBackup
		}
		if !a.modTime.Equal(b.modTime) {
			return a.modTime.After(b.modTime)
		}
		return a.name > b.name
	})
	return candidates[0].path, candidates[0].checksum
}

func (m *Manager) recoverInterruptedTransitions() {
	if len(m.plugins) == 0 {
		return
	}
	pluginsDir := filepath.Join(m.dataDir, "plugins")
	ids := make([]string, 0, len(m.plugins))
	for id := range m.plugins {
		ids = append(ids, id)
	}
	sort.Strings(ids)

	for _, id := range ids {
		rec := m.plugins[id]
		targetDir := filepath.Join(pluginsDir, id)
		_, statErr := os.Lstat(targetDir)
		if errors.Is(statErr, os.ErrNotExist) {
			// Case A: targetDir missing (crash between Rename(target->backup/uninstalling) and activation/state save).
			bestPath, _ := findBestBackupCandidate(pluginsDir, id, rec.Checksum, false, false)
			if bestPath == "" {
				slog.Error("missing installed plugin directory and no valid backup candidate found", "plugin_id", id)
				continue
			}
			if err := os.Rename(bestPath, targetDir); err != nil {
				slog.Error("failed to recover missing plugin directory from backup", "plugin_id", id, "backup", filepath.Base(bestPath), "error", err)
				continue
			}
			syncDirBestEffort(pluginsDir)
			slog.Warn("recovered missing plugin directory from backup after interrupted transition", "plugin_id", id, "backup", filepath.Base(bestPath))
			continue
		}
		if statErr != nil {
			slog.Error("failed to stat installed plugin directory during startup recovery", "plugin_id", id, "error", statErr)
			continue
		}

		// Case B: targetDir exists but is invalid or uncommitted upgrade (checksum mismatches plugin-state.json).
		_, targetChecksum, valErr := validatePluginDir(targetDir, id)
		mismatch := rec.Checksum != "" && targetChecksum != rec.Checksum
		if valErr == nil && !mismatch {
			continue
		}
		bestPath, _ := findBestBackupCandidate(pluginsDir, id, rec.Checksum, rec.Checksum != "", true)
		if bestPath == "" && valErr != nil {
			bestPath, _ = findBestBackupCandidate(pluginsDir, id, rec.Checksum, false, false)
		}
		if bestPath == "" {
			slog.Error("installed plugin directory invalid or checksum mismatch without matching backup", "plugin_id", id, "validation_err", valErr)
			continue
		}
		uncommittedDir := filepath.Join(pluginsDir, fmt.Sprintf(".staging-uncommitted-%s-%s", id, randomHex8()))
		if err := os.Rename(targetDir, uncommittedDir); err != nil {
			slog.Error("failed to quarantine uncommitted plugin directory during recovery", "plugin_id", id, "error", err)
			continue
		}
		if err := os.Rename(bestPath, targetDir); err != nil {
			_ = os.Rename(uncommittedDir, targetDir)
			slog.Error("failed to restore committed plugin backup during recovery", "plugin_id", id, "backup", filepath.Base(bestPath), "error", err)
			continue
		}
		syncDirBestEffort(pluginsDir)
		slog.Warn("rolled back uncommitted or invalid plugin directory to committed backup", "plugin_id", id, "backup", filepath.Base(bestPath))
	}
	m.syncAllEnabledFlagsLocked()
}

func (m *Manager) cleanupOrphanWorkDirs() {
	pluginsDir := filepath.Join(m.dataDir, "plugins")
	entries, err := os.ReadDir(pluginsDir)
	if err != nil {
		return
	}
	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, ".staging-") ||
			strings.HasPrefix(name, ".uninstalling-") ||
			strings.HasPrefix(name, ".backup-") {
			_ = os.RemoveAll(filepath.Join(pluginsDir, name))
		}
	}
}

// SetOnDisable registers a hook called when a plugin is disabled or uninstalled with purge=false.
func (m *Manager) SetOnDisable(fn func(pluginID string)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.onDisable = fn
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
	m.hookMu.Lock()
	defer m.hookMu.Unlock()

	m.mu.RLock()
	existed := m.stateExisted
	m.mu.RUnlock()
	if existed {
		return nil, nil
	}

	_, realRoot, err := m.resolveSourceRoot()
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("resolve PLUGIN_SOURCE_DIR: %w", err)
	}

	entries, err := os.ReadDir(realRoot)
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
		if !e.IsDir() || e.Type()&os.ModeSymlink != 0 || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		dirPath := filepath.Join(realRoot, e.Name())
		dirInfo, statErr := os.Lstat(dirPath)
		if statErr != nil || dirInfo.Mode()&os.ModeSymlink != 0 || !dirInfo.IsDir() {
			continue
		}
		manifestPath := filepath.Join(dirPath, "plugin.json")
		mfInfo, mfErr := os.Lstat(manifestPath)
		if mfErr != nil || mfInfo.Mode()&os.ModeSymlink != 0 || !mfInfo.Mode().IsRegular() {
			continue
		}
		raw, err := readLimitedFile(manifestPath, 1<<20)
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
		rec, err := m.installFromPathHookLocked(e.Name(), true)
		if err != nil {
			return enabled, fmt.Errorf("auto-enable plugin %q: %w", e.Name(), err)
		}
		enabled = append(enabled, rec.ID)
	}
	return enabled, nil
}

// InstallFromPath installs or upgrades a plugin from a directory, .tar.gz, or .zip path
// strictly confined within m.sourceDir (PLUGIN_SOURCE_DIR).
func (m *Manager) InstallFromPath(srcPath string, enable bool) (Record, error) {
	m.hookMu.Lock()
	defer m.hookMu.Unlock()
	return m.installFromPathHookLocked(srcPath, enable)
}

func (m *Manager) installFromPathHookLocked(srcPath string, enable bool) (Record, error) {
	resolved, err := m.resolveSafeSourcePath(srcPath)
	if err != nil {
		return Record{}, err
	}

	stagingDir, err := os.MkdirTemp(filepath.Join(m.dataDir, "plugins"), ".staging-*")
	if err != nil {
		return Record{}, err
	}
	defer os.RemoveAll(stagingDir)

	if err := extractPackageFromPath(resolved, stagingDir); err != nil {
		if errors.Is(err, ErrArchiveTooLarge) {
			return Record{}, err
		}
		return Record{}, fmt.Errorf("%w: %v", ErrSourcePathInvalid, err)
	}
	if fi, statErr := os.Lstat(filepath.Join(stagingDir, "plugin.json")); statErr != nil || !fi.Mode().IsRegular() {
		return Record{}, fmt.Errorf("%w: missing plugin.json", ErrSourcePathInvalid)
	}
	return m.finalizeInstallHookLocked(stagingDir, enable)
}

func (m *Manager) resolveSourceRoot() (absRoot, realRoot string, err error) {
	if strings.TrimSpace(m.sourceDir) == "" {
		return "", "", ErrSourceDirDisabled
	}
	absRoot, err = filepath.Abs(m.sourceDir)
	if err != nil {
		return "", "", fmt.Errorf("resolve source root: %w", err)
	}
	realRoot, err = filepath.EvalSymlinks(absRoot)
	if err != nil {
		return "", "", err
	}
	if realRoot == "" || realRoot == string(os.PathSeparator) {
		return "", "", fmt.Errorf("invalid source root")
	}
	rootFi, err := os.Stat(realRoot)
	if err != nil {
		return "", "", err
	}
	if !rootFi.IsDir() {
		return "", "", fmt.Errorf("source root is not a directory")
	}
	return absRoot, realRoot, nil
}

func (m *Manager) resolveSafeSourcePath(srcPath string) (string, error) {
	if strings.TrimSpace(m.sourceDir) == "" {
		return "", ErrSourceDirDisabled
	}
	raw := strings.TrimSpace(srcPath)
	if raw == "" || strings.ContainsRune(raw, '\x00') {
		return "", fmt.Errorf("%w: empty or nul byte", ErrSourcePathInvalid)
	}
	slash := strings.ReplaceAll(raw, "\\", "/")
	for _, seg := range strings.Split(slash, "/") {
		if seg == ".." {
			return "", fmt.Errorf("%w: parent traversal rejected", ErrSourcePathInvalid)
		}
	}

	absRoot, realRoot, err := m.resolveSourceRoot()
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrSourcePathInvalid, err)
	}

	var candidate, rel string
	if !filepath.IsAbs(raw) {
		if filepath.VolumeName(raw) != "" || strings.HasPrefix(raw, "\\") {
			return "", fmt.Errorf("%w: disallowed path prefix", ErrSourcePathInvalid)
		}
		candidate, err = safeJoin(realRoot, raw)
		if err != nil || candidate == realRoot {
			return "", fmt.Errorf("%w: path outside source root", ErrSourcePathInvalid)
		}
		rel, err = filepath.Rel(realRoot, candidate)
		if err != nil || rel == "." || rel == "" || strings.HasPrefix(rel, "..") || filepath.IsAbs(rel) {
			return "", fmt.Errorf("%w: invalid relative source path", ErrSourcePathInvalid)
		}
	} else {
		cleaned := filepath.Clean(raw)
		var ok bool
		if rel, ok = strictRelChild(absRoot, cleaned); !ok {
			rel, ok = strictRelChild(realRoot, cleaned)
		}
		if !ok {
			return "", fmt.Errorf("%w: absolute path outside source root", ErrSourcePathInvalid)
		}
		candidate, err = safeJoin(realRoot, rel)
		if err != nil || candidate == realRoot {
			return "", fmt.Errorf("%w: candidate outside source root", ErrSourcePathInvalid)
		}
	}

	// Component-by-component Lstat to reject intermediate and leaf symlinks.
	cur := realRoot
	var lastInfo os.FileInfo
	for _, seg := range strings.Split(rel, string(os.PathSeparator)) {
		if seg == "" || seg == "." {
			continue
		}
		cur = filepath.Join(cur, seg)
		fi, lstatErr := os.Lstat(cur)
		if lstatErr != nil {
			return "", fmt.Errorf("%w: lstat failed: %v", ErrSourcePathInvalid, lstatErr)
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			return "", fmt.Errorf("%w: symlink rejected", ErrSourcePathInvalid)
		}
		lastInfo = fi
	}
	if lastInfo == nil || (!lastInfo.IsDir() && !lastInfo.Mode().IsRegular()) {
		return "", fmt.Errorf("%w: source must be directory or regular file", ErrSourcePathInvalid)
	}

	realTarget, err := filepath.EvalSymlinks(candidate)
	if err != nil {
		return "", fmt.Errorf("%w: eval symlinks failed: %v", ErrSourcePathInvalid, err)
	}
	if !isStrictSubpath(realRoot, realTarget) {
		return "", fmt.Errorf("%w: resolved path escapes source root", ErrSourcePathInvalid)
	}
	return realTarget, nil
}

func strictRelChild(root, target string) (string, bool) {
	rel, err := filepath.Rel(root, target)
	if err != nil || rel == "" || rel == "." || rel == ".." ||
		strings.HasPrefix(rel, ".."+string(os.PathSeparator)) || filepath.IsAbs(rel) {
		return "", false
	}
	return rel, true
}

func isStrictSubpath(realRoot, realTarget string) bool {
	if realRoot == "" || realTarget == "" || realTarget == realRoot {
		return false
	}
	prefix := realRoot
	if !strings.HasSuffix(prefix, string(os.PathSeparator)) {
		prefix += string(os.PathSeparator)
	}
	return strings.HasPrefix(realTarget, prefix)
}

func randomHex8() string {
	var buf [4]byte
	if _, err := rand.Read(buf[:]); err == nil {
		return hex.EncodeToString(buf[:])
	}
	return fmt.Sprintf("%08x", nonceFallbackSeq.Add(1))
}

// InstallFromArchiveBytes installs or upgrades a plugin from raw .tar.gz or .zip bytes.
func (m *Manager) InstallFromArchiveBytes(data []byte, enable bool) (Record, error) {
	m.hookMu.Lock()
	defer m.hookMu.Unlock()

	stagingDir, err := os.MkdirTemp(filepath.Join(m.dataDir, "plugins"), ".staging-*")
	if err != nil {
		return Record{}, err
	}
	defer os.RemoveAll(stagingDir)

	if err := extractArchiveBytes(data, stagingDir); err != nil {
		if errors.Is(err, ErrArchiveTooLarge) {
			return Record{}, err
		}
		return Record{}, fmt.Errorf("%w: %v", ErrPluginInvalid, err)
	}
	return m.finalizeInstallHookLocked(stagingDir, enable)
}

func (m *Manager) finalizeInstallHookLocked(stagingDir string, enable bool) (Record, error) {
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

	pluginsDir := filepath.Join(m.dataDir, "plugins")
	targetDir := filepath.Join(pluginsDir, mf.ID)
	backupDir := ""
	if _, err := os.Lstat(targetDir); err == nil {
		backupDir = filepath.Join(pluginsDir, fmt.Sprintf(".backup-%s-%020d-%s", mf.ID, time.Now().UTC().UnixNano(), randomHex8()))
		if err := os.Rename(targetDir, backupDir); err != nil {
			m.mu.Unlock()
			return Record{}, fmt.Errorf("backup existing plugin: %w", err)
		}
		syncDirBestEffort(pluginsDir)
	}

	if err := os.Rename(stagingDir, targetDir); err != nil {
		if backupDir != "" {
			_ = os.Rename(backupDir, targetDir)
			syncDirBestEffort(pluginsDir)
		}
		m.mu.Unlock()
		return Record{}, fmt.Errorf("activate plugin directory: %w", err)
	}
	syncDirBestEffort(pluginsDir)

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
			if rbErr := os.Rename(backupDir, targetDir); rbErr != nil {
				slog.Error("failed to restore plugin backup dir after state save failure", "plugin_id", mf.ID, "error", rbErr)
			} else {
				syncDirBestEffort(pluginsDir)
			}
		}
		m.mu.Unlock()
		return Record{}, err
	}
	m.setEnabledFlagLocked(mf.ID, rec.Status == StatusEnabled)
	m.installGen[mf.ID]++
	m.lifecycleGen[mf.ID]++
	m.mu.Unlock()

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
	m.hookMu.Lock()
	defer m.hookMu.Unlock()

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
		m.setEnabledFlagLocked(id, true)
		m.lifecycleGen[id]++
		return next, nil
	}
	return prev, nil
}

// Disable transitions an installed plugin to disabled and fires onDisable outside m.mu
// while still holding Level 0 hookMu so concurrent Enable/Install cannot race with the hook.
func (m *Manager) Disable(id string) (Record, error) {
	m.hookMu.Lock()
	defer m.hookMu.Unlock()

	m.mu.Lock()
	prev, ok := m.plugins[id]
	if !ok {
		m.mu.Unlock()
		return Record{}, ErrPluginNotFound
	}
	if prev.Status == StatusDisabled {
		m.mu.Unlock()
		return prev, nil
	}

	next := prev
	next.Status = StatusDisabled
	next.UpdatedAt = time.Now().UTC()
	m.plugins[id] = next
	if err := m.saveStateLocked(); err != nil {
		m.plugins[id] = prev
		m.mu.Unlock()
		return Record{}, err
	}
	m.setEnabledFlagLocked(id, false)
	m.lifecycleGen[id]++
	disableGen := m.lifecycleGen[id]
	hook := m.onDisable
	beforeHook := m.beforeDisableHook
	m.mu.Unlock()

	if beforeHook != nil {
		beforeHook()
	}
	if hook != nil {
		m.mu.RLock()
		cur, exists := m.plugins[id]
		stillDisabled := m.lifecycleGen[id] == disableGen && (!exists || cur.Status != StatusEnabled)
		m.mu.RUnlock()
		if stillDisabled {
			hook(id)
		}
	}
	return next, nil
}

// Uninstall disables (if enabled), atomically stages plugin files out of the active directory
// under lock, removes registry entry, optionally unlinks config under lock, cleans trash outside
// m.mu, and fires lifecycle hooks while holding Level 0 hookMu so concurrent Install/Enable cannot
// race with a late purge/disable hook.
func (m *Manager) Uninstall(id string, purge bool) error {
	m.hookMu.Lock()
	defer m.hookMu.Unlock()

	m.mu.Lock()
	prev, ok := m.plugins[id]
	if !ok {
		m.mu.Unlock()
		return ErrPluginNotFound
	}

	pluginsDir := filepath.Join(m.dataDir, "plugins")
	targetDir := filepath.Join(pluginsDir, id)
	var trashDir string
	if _, statErr := os.Lstat(targetDir); statErr == nil {
		trashDir = filepath.Join(pluginsDir, fmt.Sprintf(".uninstalling-%s-%s", id, randomHex8()))
		if err := os.Rename(targetDir, trashDir); err != nil {
			m.mu.Unlock()
			return fmt.Errorf("stage plugin uninstall: %w", err)
		}
		syncDirBestEffort(pluginsDir)
	} else if !errors.Is(statErr, os.ErrNotExist) {
		m.mu.Unlock()
		return fmt.Errorf("stat plugin directory: %w", statErr)
	}

	delete(m.plugins, id)
	if err := m.saveStateLocked(); err != nil {
		m.plugins[id] = prev
		if trashDir != "" {
			if rbErr := os.Rename(trashDir, targetDir); rbErr != nil {
				slog.Error("failed to rollback staged plugin uninstall rename", "plugin_id", id, "trash_dir", trashDir, "target_dir", targetDir, "error", rbErr)
			} else {
				syncDirBestEffort(pluginsDir)
			}
		}
		m.mu.Unlock()
		return err
	}
	m.setEnabledFlagLocked(id, false)
	m.installGen[id]++
	uninstallGen := m.installGen[id]
	m.lifecycleGen[id]++
	uninstallLifecycleGen := m.lifecycleGen[id]
	if purge {
		_ = os.Remove(m.ConfigPath(id))
	}
	purgeHook := m.onPurgeConfig
	disableHook := m.onDisable
	beforeHook := m.beforePurgeHook
	m.mu.Unlock()

	if trashDir != "" {
		_ = os.RemoveAll(trashDir)
	}
	if beforeHook != nil {
		beforeHook()
	}
	if purge {
		if purgeHook != nil {
			m.mu.RLock()
			stillUninstalled := m.installGen[id] == uninstallGen
			m.mu.RUnlock()
			if stillUninstalled {
				purgeHook(id)
			}
		}
	} else if disableHook != nil {
		m.mu.RLock()
		cur, exists := m.plugins[id]
		stillInactive := m.lifecycleGen[id] == uninstallLifecycleGen && (!exists || cur.Status != StatusEnabled)
		m.mu.RUnlock()
		if stillInactive {
			disableHook(id)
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

// IsEnabledLockFree returns true iff the plugin is currently enabled using an atomic flag
// with zero mutex acquisition (safe to call while holding external mutexes such as alerting.Engine.mu).
func (m *Manager) IsEnabledLockFree(id string) bool {
	v, ok := m.enabledFlags.Load(id)
	if !ok {
		return false
	}
	return v.(*atomic.Bool).Load()
}

func (m *Manager) setEnabledFlagLocked(id string, enabled bool) {
	if v, ok := m.enabledFlags.Load(id); ok {
		v.(*atomic.Bool).Store(enabled)
		return
	}
	flag := &atomic.Bool{}
	flag.Store(enabled)
	if actual, loaded := m.enabledFlags.LoadOrStore(id, flag); loaded {
		actual.(*atomic.Bool).Store(enabled)
	}
}

func (m *Manager) syncAllEnabledFlagsLocked() {
	m.enabledFlags.Range(func(k, v any) bool {
		id, _ := k.(string)
		rec, ok := m.plugins[id]
		v.(*atomic.Bool).Store(ok && rec.Status == StatusEnabled)
		return true
	})
	for id, rec := range m.plugins {
		m.setEnabledFlagLocked(id, rec.Status == StatusEnabled)
	}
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

// resolveAssetPathLocked resolves a confined asset path under m.mu.RLock/Lock.
func (m *Manager) resolveAssetPathLocked(pluginID, relPath string) (string, error) {
	if !validPluginIDRe.MatchString(pluginID) {
		return "", ErrPluginNotFound
	}
	rec, ok := m.plugins[pluginID]
	if !ok || rec.Status != StatusEnabled {
		return "", ErrPluginNotFound
	}
	if strings.ContainsRune(relPath, '\x00') {
		return "", ErrPluginNotFound
	}

	norm, err := NormalizeAssetRelPath(relPath)
	if err != nil {
		return "", ErrPluginNotFound
	}
	pluginsDir := filepath.Join(m.dataDir, "plugins")
	realPluginsDir, err := filepath.EvalSymlinks(pluginsDir)
	if err != nil {
		return "", ErrPluginNotFound
	}
	assetsRoot := filepath.Join(pluginsDir, pluginID, "assets")
	fullPath, err := safeJoin(assetsRoot, norm)
	if err != nil {
		return "", ErrPluginNotFound
	}
	realAssetsRoot, err := filepath.EvalSymlinks(assetsRoot)
	if err != nil {
		return "", ErrPluginNotFound
	}
	if !isStrictSubpath(realPluginsDir, realAssetsRoot) {
		return "", ErrPluginNotFound
	}
	rootInfo, err := os.Stat(realAssetsRoot)
	if err != nil || !rootInfo.IsDir() {
		return "", ErrPluginNotFound
	}
	realFullPath, err := filepath.EvalSymlinks(fullPath)
	if err != nil {
		return "", ErrPluginNotFound
	}
	if !isStrictSubpath(realAssetsRoot, realFullPath) {
		return "", ErrPluginNotFound
	}
	return realFullPath, nil
}

// OpenEnabledAsset atomically checks enabled status, validates asset confinement, and opens the
// regular file descriptor under a single RLock so concurrent hot upgrades never cause transient 404s.
func (m *Manager) OpenEnabledAsset(pluginID, relPath string) (*os.File, os.FileInfo, string, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	realFullPath, err := m.resolveAssetPathLocked(pluginID, relPath)
	if err != nil {
		return nil, nil, "", err
	}
	f, fi, err := openRegularNoFollow(realFullPath)
	if err != nil {
		return nil, nil, "", ErrPluginNotFound
	}
	return f, fi, filepath.Base(realFullPath), nil
}

// ResolveEnabledAsset resolves an asset file path ONLY if the plugin is installed and enabled,
// enforcing dual EvalSymlinks strict subtree confinement and regular-file validation under RLock.
func (m *Manager) ResolveEnabledAsset(pluginID, relPath string) (string, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	realFullPath, err := m.resolveAssetPathLocked(pluginID, relPath)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(realFullPath)
	if err != nil || !info.Mode().IsRegular() {
		return "", ErrPluginNotFound
	}
	return realFullPath, nil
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
	m.syncAllEnabledFlagsLocked()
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
	if err := atomicWriteFileMode(target, append(data, '\n'), 0o644); err != nil {
		return fmt.Errorf("commit plugin state: %w", err)
	}
	m.stateExisted = true
	return nil
}

func atomicWriteFileMode(target string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(target)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create dir: %w", err)
	}
	f, err := os.CreateTemp(dir, filepath.Base(target)+".tmp.*")
	if err != nil {
		return fmt.Errorf("create temp file: %w", err)
	}
	tmp := f.Name()
	committed := false
	defer func() {
		if !committed {
			_ = os.Remove(tmp)
		}
	}()
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return fmt.Errorf("write temp file: %w", err)
	}
	if err := f.Chmod(perm); err != nil {
		_ = f.Close()
		return fmt.Errorf("chmod temp file: %w", err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return fmt.Errorf("sync temp file: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("close temp file: %w", err)
	}
	if err := os.Rename(tmp, target); err != nil {
		return fmt.Errorf("rename temp file: %w", err)
	}
	committed = true
	syncDirBestEffort(dir)
	return nil
}

func syncDirBestEffort(dir string) {
	d, err := os.Open(dir)
	if err != nil {
		return
	}
	_ = d.Sync()
	_ = d.Close()
}
