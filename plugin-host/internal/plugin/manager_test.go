package plugin

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

const sampleManifestJSON = `{
  "schema_version": 1,
  "id": "account-quality",
  "name": "Account Quality",
  "version": "1.0.0",
  "frontend": {
    "entry_js": "assets/loader.js",
    "entry_css": "assets/loader.css",
    "mount_routes": ["/admin/accounts"]
  }
}`

func createSamplePluginDirIn(t *testing.T, parent, folderName string) string {
	t.Helper()
	dir := filepath.Join(parent, folderName)
	if err := os.MkdirAll(filepath.Join(dir, "assets"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "plugin.json"), []byte(sampleManifestJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "assets", "loader.js"), []byte("console.log('aq');"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "assets", "loader.css"), []byte(".s2p-aq{color:teal;}"), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func createSamplePluginDir(t *testing.T) string {
	t.Helper()
	return createSamplePluginDirIn(t, t.TempDir(), "account-quality")
}

func buildSampleZipArchive(t *testing.T, jsContent string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	writeFile := func(name, content string) {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	writeFile("plugin.json", sampleManifestJSON)
	writeFile("assets/loader.js", jsContent)
	writeFile("assets/loader.css", ".s2p-aq{color:teal;}")
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestManager_FullLifecycleAndAssetAccess(t *testing.T) {
	dataDir := t.TempDir()
	sourceRoot := t.TempDir()
	srcDir := createSamplePluginDirIn(t, sourceRoot, "account-quality")

	mgr, err := NewManager(dataDir, sourceRoot)
	if err != nil {
		t.Fatal(err)
	}

	// Install starts disabled
	rec, err := mgr.InstallFromPath(srcDir, false)
	if err != nil {
		t.Fatalf("InstallFromPath failed: %v", err)
	}
	if rec.Status != StatusDisabled {
		t.Fatalf("expected initial status disabled, got %q", rec.Status)
	}
	if mgr.IsEnabled("account-quality") {
		t.Fatal("plugin must not be enabled immediately after install")
	}

	handler := NewHandler(mgr, nil)
	mux := http.NewServeMux()
	handler.RegisterPublicRoutes(mux)

	// Disabled plugin: asset returns 404, bootstrap.js returns comment
	resp := httptest.NewRecorder()
	mux.ServeHTTP(resp, httptest.NewRequest(http.MethodGet, "/plugins/account-quality/assets/loader.js", nil))
	if resp.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for disabled plugin asset, got %d", resp.Code)
	}
	resp = httptest.NewRecorder()
	mux.ServeHTTP(resp, httptest.NewRequest(http.MethodGet, "/plugins/bootstrap.js", nil))
	if !strings.Contains(resp.Body.String(), "no active plugins") {
		t.Fatalf("expected empty bootstrap.js comment when disabled, got:\n%s", resp.Body.String())
	}

	// Enable -> assets 200, bootstrap.js contains normalized URL (not /assets/assets/)
	if _, err := mgr.Enable("account-quality"); err != nil {
		t.Fatal(err)
	}
	resp = httptest.NewRecorder()
	mux.ServeHTTP(resp, httptest.NewRequest(http.MethodGet, "/plugins/account-quality/assets/loader.js?v=1.0.0", nil))
	if resp.Code != http.StatusOK || !strings.Contains(resp.Body.String(), "console.log('aq')") {
		t.Fatalf("expected 200 asset when enabled, got %d %q", resp.Code, resp.Body.String())
	}
	resp = httptest.NewRecorder()
	mux.ServeHTTP(resp, httptest.NewRequest(http.MethodGet, "/plugins/bootstrap.js", nil))
	if strings.Contains(resp.Body.String(), "/assets/assets/") {
		t.Fatalf("bootstrap.js has duplicated assets prefix:\n%s", resp.Body.String())
	}
	if !strings.Contains(resp.Body.String(), "/plugins/account-quality/assets/loader.js") {
		t.Fatalf("bootstrap.js missing loader.js:\n%s", resp.Body.String())
	}

	// Path traversal blocked both at Manager level and via URL-encoded HTTP request
	if _, err := mgr.ResolveEnabledAsset("account-quality", "../../plugin-state.json"); err == nil {
		t.Fatal("expected ResolveEnabledAsset to reject path traversal")
	}
	resp = httptest.NewRecorder()
	mux.ServeHTTP(resp, httptest.NewRequest(http.MethodGet, "/plugins/account-quality/assets/%2e%2e/%2e%2e/plugin-state.json", nil))
	if resp.Code != http.StatusNotFound {
		t.Fatalf("expected 404 on encoded path traversal, got %d", resp.Code)
	}

	// Create a dummy config file and test Uninstall with purge=true
	cfgPath := mgr.ConfigPath("account-quality")
	if err := os.WriteFile(cfgPath, []byte(`{}`), 0o644); err != nil {
		t.Fatal(err)
	}
	purgedID := ""
	mgr.SetOnPurgeConfig(func(id string) { purgedID = id })

	if _, err := mgr.Disable("account-quality"); err != nil {
		t.Fatal(err)
	}
	if mgr.IsEnabled("account-quality") {
		t.Fatal("expected disabled after Disable()")
	}

	if err := mgr.Uninstall("account-quality", true); err != nil {
		t.Fatal(err)
	}
	if purgedID != "account-quality" {
		t.Fatalf("expected purge callback invoked, got %q", purgedID)
	}
	if _, err := os.Stat(cfgPath); !os.IsNotExist(err) {
		t.Fatalf("expected config file deleted on purge=true")
	}
	if len(mgr.List()) != 0 {
		t.Fatalf("expected empty plugin list after uninstall")
	}
}

func TestManager_InstallArchivesAndRejectZipSlip(t *testing.T) {
	mgr, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}

	// 1. Valid tar.gz with top-level folder
	var tarBuf bytes.Buffer
	gz := gzip.NewWriter(&tarBuf)
	tw := tar.NewWriter(gz)
	writeTarFile := func(name, content string) {
		_ = tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(content))})
		_, _ = tw.Write([]byte(content))
	}
	writeTarFile("account-quality/plugin.json", sampleManifestJSON)
	writeTarFile("account-quality/assets/loader.js", "/* js */")
	writeTarFile("account-quality/assets/loader.css", "/* css */")
	_ = tw.Close()
	_ = gz.Close()

	rec, err := mgr.InstallFromArchiveBytes(tarBuf.Bytes(), false)
	if err != nil {
		t.Fatalf("valid tar.gz install failed: %v", err)
	}
	if rec.ID != "account-quality" {
		t.Fatalf("unexpected plugin id %q", rec.ID)
	}

	// 2. Valid zip archive
	var zipBuf bytes.Buffer
	zw := zip.NewWriter(&zipBuf)
	writeZipFile := func(name, content string) {
		w, _ := zw.Create(name)
		_, _ = w.Write([]byte(content))
	}
	writeZipFile("plugin.json", sampleManifestJSON)
	writeZipFile("assets/loader.js", "/* zip js */")
	writeZipFile("assets/loader.css", "/* zip css */")
	_ = zw.Close()

	if _, err := mgr.InstallFromArchiveBytes(zipBuf.Bytes(), true); err != nil {
		t.Fatalf("valid zip install failed: %v", err)
	}

	// 3. Zip-slip malicious archive must be rejected
	var evilZip bytes.Buffer
	ezw := zip.NewWriter(&evilZip)
	ew, _ := ezw.Create("../../evil.txt")
	_, _ = ew.Write([]byte("pwned"))
	_ = ezw.Close()

	if _, err := mgr.InstallFromArchiveBytes(evilZip.Bytes(), false); err == nil {
		t.Fatal("expected zip-slip archive to be rejected")
	}
}

// spoofZipCentralDirUncompressedSize patches the central directory header uncompressed size
// of the named file in a ZIP byte buffer to simulate a zip-bomb lying about its decompressed size.
func spoofZipCentralDirUncompressedSize(t *testing.T, zipData []byte, targetName string, fakeSize uint32) []byte {
	t.Helper()
	out := append([]byte(nil), zipData...)
	sig := []byte{'P', 'K', 0x01, 0x02}
	patched := 0
	for i := 0; i+46 <= len(out); i++ {
		if !bytes.Equal(out[i:i+4], sig) {
			continue
		}
		nameLen := int(binary.LittleEndian.Uint16(out[i+28 : i+30]))
		if i+46+nameLen > len(out) {
			continue
		}
		name := string(out[i+46 : i+46+nameLen])
		if name == targetName {
			binary.LittleEndian.PutUint32(out[i+24:i+28], fakeSize)
			patched++
		}
	}
	if patched != 1 {
		t.Fatalf("expected to patch 1 central directory entry for %q, patched %d", targetName, patched)
	}
	return out
}

func TestExtractZip_EnforcesActualCopiedBytesAgainstSpoofedHeader(t *testing.T) {
	// Build a zip with two 600-byte compressible files (1200 bytes total).
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, name := range []string{"a.txt", "b.txt"} {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(bytes.Repeat([]byte("A"), 600)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	validZip := buf.Bytes()

	// 1. Valid zip within limits extracts cleanly.
	dstOK := t.TempDir()
	if err := extractZipWithLimits(validZip, dstOK, 1200, 10, 1000); err != nil {
		t.Fatalf("expected valid zip within 1200-byte budget to succeed, got %v", err)
	}
	gotA, err := os.ReadFile(filepath.Join(dstOK, "a.txt"))
	if err != nil || len(gotA) != 600 {
		t.Fatalf("unexpected extracted a.txt len=%d err=%v", len(gotA), err)
	}

	// 2. Cumulative actual copied bytes across files exceeding maxBytes (600 + 600 > 800) must fail
	//    and never write more than maxBytes+1 total bytes to disk.
	dstOver := t.TempDir()
	err = extractZipWithLimits(validZip, dstOver, 800, 10, 1000)
	if err == nil || !strings.Contains(err.Error(), "exceeds max total size") {
		t.Fatalf("expected multi-file zip exceeding 800-byte budget to fail with max total size error, got: %v", err)
	}
	var writtenBytes int64
	if walkErr := filepath.WalkDir(dstOver, func(p string, d os.DirEntry, wErr error) error {
		if wErr != nil || d.IsDir() {
			return wErr
		}
		info, statErr := d.Info()
		if statErr != nil {
			return statErr
		}
		writtenBytes += info.Size()
		return nil
	}); walkErr != nil {
		t.Fatal(walkErr)
	}
	if writtenBytes > 801 {
		t.Fatalf("expected written bytes bounded by maxBytes+1 (801), got %d", writtenBytes)
	}

	// 3. Spoof b.txt's central-directory UncompressedSize64 to 10 bytes (so header sum = 610 <= 800),
	//    while actual stream is 600 bytes. Must still be rejected (never trusted or accepted).
	forgedSmall := spoofZipCentralDirUncompressedSize(t, validZip, "b.txt", 10)
	zr, err := zip.NewReader(bytes.NewReader(forgedSmall), int64(len(forgedSmall)))
	if err != nil {
		t.Fatalf("forged zip unreadable: %v", err)
	}
	if zr.File[1].UncompressedSize64 != 10 {
		t.Fatalf("expected spoofed UncompressedSize64=10, got %d", zr.File[1].UncompressedSize64)
	}
	if err := extractZipWithLimits(forgedSmall, t.TempDir(), 800, 10, 1000); err == nil {
		t.Fatal("expected zip with spoofed smaller UncompressedSize64 to be rejected")
	}

	// 4. Spoof b.txt's UncompressedSize64 larger (900) while actual bytes exceed remaining budget:
	//    actual copied bytes stop at remaining+1 (201) and return max total size error.
	forgedLarge := spoofZipCentralDirUncompressedSize(t, validZip, "b.txt", 900)
	err = extractZipWithLimits(forgedLarge, t.TempDir(), 800, 10, 1000)
	if err == nil || !strings.Contains(err.Error(), "exceeds max total size") {
		t.Fatalf("expected spoofed-larger zip exceeding actual remaining bytes to fail with max total size error, got: %v", err)
	}

	// 5. Single file exceeding maxSingle (600 > 500) must be rejected.
	err = extractZipWithLimits(validZip, t.TempDir(), 2000, 10, 500)
	if err == nil || !strings.Contains(err.Error(), "exceeds max single file size") {
		t.Fatalf("expected single file exceeding maxSingle to be rejected, got: %v", err)
	}
}

func TestManager_TransactionalRollbackOnStateSaveFailure(t *testing.T) {
	dataDir := t.TempDir()
	sourceRoot := t.TempDir()
	v1Dir := createSamplePluginDirIn(t, sourceRoot, "account-quality")
	if err := os.WriteFile(filepath.Join(v1Dir, "assets", "loader.js"), []byte("console.log('v1');"), 0o644); err != nil {
		t.Fatal(err)
	}

	mgr, err := NewManager(dataDir, sourceRoot)
	if err != nil {
		t.Fatal(err)
	}

	recV1, err := mgr.InstallFromPath(v1Dir, false)
	if err != nil {
		t.Fatalf("initial v1 install failed: %v", err)
	}
	statePath := filepath.Join(dataDir, "plugin-state.json")

	// Helper to break saveStateLocked() atomically by replacing plugin-state.json with a non-empty dir.
	breakStateFile := func() []byte {
		saved, readErr := os.ReadFile(statePath)
		if readErr != nil {
			t.Fatal(readErr)
		}
		if rmErr := os.Remove(statePath); rmErr != nil {
			t.Fatal(rmErr)
		}
		if mkErr := os.MkdirAll(filepath.Join(statePath, "blocker"), 0o755); mkErr != nil {
			t.Fatal(mkErr)
		}
		return saved
	}
	restoreStateFile := func(saved []byte) {
		if rmErr := os.RemoveAll(statePath); rmErr != nil {
			t.Fatal(rmErr)
		}
		if wErr := os.WriteFile(statePath, saved, 0o644); wErr != nil {
			t.Fatal(wErr)
		}
	}

	// 1. Enable rollback when saveStateLocked() fails.
	savedState := breakStateFile()
	if _, err := mgr.Enable("account-quality"); err == nil {
		t.Fatal("expected Enable to fail when plugin-state.json commit fails")
	}
	if mgr.IsEnabled("account-quality") {
		t.Fatal("Enable must roll back in-memory status to disabled on save failure")
	}
	gotRec, ok := mgr.Get("account-quality")
	if !ok || !gotRec.UpdatedAt.Equal(recV1.UpdatedAt) {
		t.Fatalf("Enable rollback did not restore previous record metadata: got=%+v want=%+v", gotRec, recV1)
	}
	restoreStateFile(savedState)

	// Enable cleanly, then test Disable + Uninstall + Upgrade + Fresh Install rollbacks.
	recEnabled, err := mgr.Enable("account-quality")
	if err != nil {
		t.Fatalf("clean Enable failed: %v", err)
	}
	cfgPath := mgr.ConfigPath("account-quality")
	if err := os.WriteFile(cfgPath, []byte(`{"keep":true}`), 0o644); err != nil {
		t.Fatal(err)
	}
	purged := false
	mgr.SetOnPurgeConfig(func(string) { purged = true })

	savedState = breakStateFile()
	defer restoreStateFile(savedState)

	// 2. Disable rollback.
	if _, err := mgr.Disable("account-quality"); err == nil {
		t.Fatal("expected Disable to fail when plugin-state.json commit fails")
	}
	if !mgr.IsEnabled("account-quality") {
		t.Fatal("Disable must roll back in-memory status to enabled on save failure")
	}
	gotRec, _ = mgr.Get("account-quality")
	if !gotRec.UpdatedAt.Equal(recEnabled.UpdatedAt) {
		t.Fatalf("Disable rollback did not restore previous UpdatedAt")
	}

	// 3. Uninstall rollback.
	if err := mgr.Uninstall("account-quality", true); err == nil {
		t.Fatal("expected Uninstall to fail when plugin-state.json commit fails")
	}
	if !mgr.IsEnabled("account-quality") {
		t.Fatal("Uninstall must roll back in-memory map deletion on save failure")
	}
	if purged {
		t.Fatal("Uninstall must not invoke purge callback on save failure")
	}
	if _, err := os.Stat(cfgPath); err != nil {
		t.Fatalf("Uninstall must preserve config file on save failure: %v", err)
	}
	installedJS := filepath.Join(dataDir, "plugins", "account-quality", "assets", "loader.js")
	if raw, err := os.ReadFile(installedJS); err != nil || string(raw) != "console.log('v1');" {
		t.Fatalf("Uninstall must preserve installed plugin files on save failure: raw=%q err=%v", string(raw), err)
	}

	// 4. Upgrade finalizeInstall rollback: preserves previous v1 files from backupDir and restores v1 record.
	v2Dir := filepath.Join(sourceRoot, "account-quality-v2")
	if err := os.MkdirAll(filepath.Join(v2Dir, "assets"), 0o755); err != nil {
		t.Fatal(err)
	}
	v2Manifest := strings.Replace(sampleManifestJSON, `"1.0.0"`, `"2.0.0"`, 1)
	if err := os.WriteFile(filepath.Join(v2Dir, "plugin.json"), []byte(v2Manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(v2Dir, "assets", "loader.js"), []byte("console.log('v2');"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(v2Dir, "assets", "loader.css"), []byte(".v2{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.InstallFromPath(v2Dir, true); err == nil {
		t.Fatal("expected upgrade InstallFromPath to fail when plugin-state.json commit fails")
	} else if errors.Is(err, ErrSourcePathInvalid) || errors.Is(err, ErrSourceDirDisabled) {
		t.Fatalf("anti-fake-green: expected state-save rollback failure, not path rejection: %v", err)
	}
	gotRec, ok = mgr.Get("account-quality")
	if !ok || gotRec.Manifest.Version != "1.0.0" || gotRec.Checksum != recEnabled.Checksum {
		t.Fatalf("upgrade rollback must restore v1 in-memory record, got %+v", gotRec)
	}
	if raw, err := os.ReadFile(installedJS); err != nil || string(raw) != "console.log('v1');" {
		t.Fatalf("upgrade rollback must restore v1 files from backupDir, got %q (err=%v)", string(raw), err)
	}
	entries, err := os.ReadDir(filepath.Join(dataDir, "plugins"))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".backup-") {
			t.Fatalf("unexpected leftover backup directory after upgrade rollback: %s", e.Name())
		}
	}

	// 5. Fresh install finalizeInstall rollback: removes uncommitted directory and map entry.
	otherDir := filepath.Join(sourceRoot, "other-plugin")
	if err := os.MkdirAll(filepath.Join(otherDir, "assets"), 0o755); err != nil {
		t.Fatal(err)
	}
	otherManifest := strings.Replace(sampleManifestJSON, `"account-quality"`, `"other-plugin"`, 1)
	if err := os.WriteFile(filepath.Join(otherDir, "plugin.json"), []byte(otherManifest), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(otherDir, "assets", "loader.js"), []byte("/* other */"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(otherDir, "assets", "loader.css"), []byte("/* other */"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.InstallFromPath(otherDir, true); err == nil {
		t.Fatal("expected fresh InstallFromPath to fail when plugin-state.json commit fails")
	} else if errors.Is(err, ErrSourcePathInvalid) || errors.Is(err, ErrSourceDirDisabled) {
		t.Fatalf("anti-fake-green: expected state-save rollback failure, not path rejection: %v", err)
	}
	if _, exists := mgr.Get("other-plugin"); exists {
		t.Fatal("fresh install rollback must remove uncommitted plugin from in-memory map")
	}
	if _, err := os.Stat(filepath.Join(dataDir, "plugins", "other-plugin")); !os.IsNotExist(err) {
		t.Fatalf("fresh install rollback must remove uncommitted plugin directory, stat err=%v", err)
	}
}

func TestInstallFromPath_EmptySourceDirDisabled(t *testing.T) {
	dataDir := t.TempDir()
	validPluginDir := createSamplePluginDir(t)

	mgr, err := NewManager(dataDir, "")
	if err != nil {
		t.Fatal(err)
	}
	_, err = mgr.InstallFromPath(validPluginDir, false)
	if !errors.Is(err, ErrSourceDirDisabled) {
		t.Fatalf("expected ErrSourceDirDisabled when sourceDir is empty, got: %v", err)
	}
}

func TestCopyDirSafe_32MiBCapSymlinkSpecialAndStagingCleanup(t *testing.T) {
	// 1. Small-budget fast cumulative cap check
	srcSmall := t.TempDir()
	if err := os.WriteFile(filepath.Join(srcSmall, "a.bin"), bytes.Repeat([]byte("A"), 600), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcSmall, "b.bin"), bytes.Repeat([]byte("B"), 600), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := copyDirSafeWithLimits(srcSmall, t.TempDir(), 1000, 10, 800); !errors.Is(err, ErrArchiveTooLarge) {
		t.Fatalf("expected ErrArchiveTooLarge for cumulative >1000 bytes, got: %v", err)
	}

	// 2. Real >32 MiB directory (3 x 12 MiB files, each < 16 MiB single-file cap) via InstallFromPath
	dataDir := t.TempDir()
	sourceRoot := t.TempDir()
	bigPlugin := createSamplePluginDirIn(t, sourceRoot, "big-plugin")
	chunk12MiB := bytes.Repeat([]byte("X"), 12<<20)
	for _, name := range []string{"part1.bin", "part2.bin", "part3.bin"} {
		if err := os.WriteFile(filepath.Join(bigPlugin, "assets", name), chunk12MiB, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	mgr, err := NewManager(dataDir, sourceRoot)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.InstallFromPath("big-plugin", false); !errors.Is(err, ErrArchiveTooLarge) {
		t.Fatalf("expected ErrArchiveTooLarge for 36MiB plugin dir, got: %v", err)
	}
	entries, err := os.ReadDir(filepath.Join(dataDir, "plugins"))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".staging-") {
			t.Fatalf("expected 0 leftover .staging-* dirs after oversize failure, found %q", e.Name())
		}
	}

	// 3. Symlink inside source dir rejected
	symDir := createSamplePluginDirIn(t, sourceRoot, "sym-plugin")
	if err := os.Symlink("/etc/hosts", filepath.Join(symDir, "assets", "leak.js")); err != nil {
		t.Fatal(err)
	}
	if err := copyDirSafe(symDir, t.TempDir()); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("expected symlink inside plugin dir to be rejected, got: %v", err)
	}

	// 4. FIFO named pipe rejected immediately without blocking
	fifoDir := createSamplePluginDirIn(t, sourceRoot, "fifo-plugin")
	fifoPath := filepath.Join(fifoDir, "assets", "pipe.fifo")
	if err := syscall.Mkfifo(fifoPath, 0o644); err != nil {
		t.Fatalf("mkfifo: %v", err)
	}
	if err := copyDirSafe(fifoDir, t.TempDir()); err == nil || !strings.Contains(err.Error(), "non-regular") {
		t.Fatalf("expected FIFO inside plugin dir to be rejected immediately, got: %v", err)
	}

	// 5. Startup cleanup removes orphan .staging-* and .uninstalling-* directories
	orphanDataDir := t.TempDir()
	pluginsDir := filepath.Join(orphanDataDir, "plugins")
	for _, orphan := range []string{".staging-orphan-1", ".uninstalling-orphan-2"} {
		if err := os.MkdirAll(filepath.Join(pluginsDir, orphan), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := NewManager(orphanDataDir, sourceRoot); err != nil {
		t.Fatal(err)
	}
	rem, err := os.ReadDir(pluginsDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range rem {
		if strings.HasPrefix(e.Name(), ".staging-") || strings.HasPrefix(e.Name(), ".uninstalling-") {
			t.Fatalf("expected NewManager startup to clean orphan dir %q", e.Name())
		}
	}
}

func TestManager_UninstallInstallConcurrencyRace50Iterations(t *testing.T) {
	dataDir := t.TempDir()
	mgr, err := NewManager(dataDir, "")
	if err != nil {
		t.Fatal(err)
	}

	archiveBytes := buildSampleZipArchive(t, "console.log('race-safe');")
	if _, err := mgr.InstallFromArchiveBytes(archiveBytes, true); err != nil {
		t.Fatal(err)
	}

	for iter := 0; iter < 50; iter++ {
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			_ = mgr.Uninstall("account-quality", false)
		}()
		go func() {
			defer wg.Done()
			_, _ = mgr.InstallFromArchiveBytes(archiveBytes, true)
		}()
		wg.Wait()

		if _, exists := mgr.Get("account-quality"); exists {
			manifestPath := filepath.Join(dataDir, "plugins", "account-quality", "plugin.json")
			jsPath := filepath.Join(dataDir, "plugins", "account-quality", "assets", "loader.js")
			if _, err := os.ReadFile(manifestPath); err != nil {
				t.Fatalf("iter %d: installed plugin missing plugin.json after Uninstall+Install race: %v", iter, err)
			}
			rawJS, err := os.ReadFile(jsPath)
			if err != nil || string(rawJS) != "console.log('race-safe');" {
				t.Fatalf("iter %d: installed plugin loader.js corrupted/deleted after race: raw=%q err=%v", iter, string(rawJS), err)
			}
		}
	}

	entries, err := os.ReadDir(filepath.Join(dataDir, "plugins"))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".uninstalling-") || strings.HasPrefix(e.Name(), ".backup-") || strings.HasPrefix(e.Name(), ".staging-") {
			t.Fatalf("unexpected leftover temp directory after 50 race iterations: %s", e.Name())
		}
	}
}

func TestManager_UninstallSaveFailureRollbackRename(t *testing.T) {
	dataDir := t.TempDir()
	mgr, err := NewManager(dataDir, "")
	if err != nil {
		t.Fatal(err)
	}
	archiveBytes := buildSampleZipArchive(t, "console.log('keep-me');")
	if _, err := mgr.InstallFromArchiveBytes(archiveBytes, true); err != nil {
		t.Fatal(err)
	}

	statePath := filepath.Join(dataDir, "plugin-state.json")
	if err := os.Remove(statePath); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(statePath, "blocker"), 0o755); err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(statePath)

	if err := mgr.Uninstall("account-quality", true); err == nil {
		t.Fatal("expected Uninstall to fail when state save fails")
	}
	if !mgr.IsEnabled("account-quality") {
		t.Fatal("expected plugin to remain enabled after failed Uninstall rollback")
	}
	jsPath := filepath.Join(dataDir, "plugins", "account-quality", "assets", "loader.js")
	raw, err := os.ReadFile(jsPath)
	if err != nil || string(raw) != "console.log('keep-me');" {
		t.Fatalf("expected atomic rename rollback to restore plugin files, raw=%q err=%v", string(raw), err)
	}
	entries, err := os.ReadDir(filepath.Join(dataDir, "plugins"))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".uninstalling-") {
			t.Fatalf("unexpected leftover .uninstalling-* dir after Uninstall rollback: %s", e.Name())
		}
	}
}

func TestExtractTarGz_RejectsUnknownTypeflagAndDecompressionBomb(t *testing.T) {
	// 1. Unknown / non-regular tar entry types (FIFO, Char device) must be rejected
	for _, tc := range []struct {
		name     string
		typeflag byte
	}{
		{"fifo", tar.TypeFifo},
		{"char_dev", tar.TypeChar},
		{"block_dev", tar.TypeBlock},
	} {
		var buf bytes.Buffer
		gz := gzip.NewWriter(&buf)
		tw := tar.NewWriter(gz)
		if err := tw.WriteHeader(&tar.Header{
			Name:     "assets/evil",
			Mode:     0o644,
			Typeflag: tc.typeflag,
		}); err != nil {
			t.Fatalf("%s write header: %v", tc.name, err)
		}
		_ = tw.Close()
		_ = gz.Close()

		err := extractTarGz(buf.Bytes(), t.TempDir())
		if err == nil || !strings.Contains(err.Error(), "unsupported tar entry type") {
			t.Fatalf("%s: expected unsupported tar entry type error, got %v", tc.name, err)
		}
	}

	// 2. Small-budget tar stream bomb (multiple compressible files exceeding maxStreamBytes)
	var smallBomb bytes.Buffer
	gzSmall := gzip.NewWriter(&smallBomb)
	twSmall := tar.NewWriter(gzSmall)
	for i := 0; i < 6; i++ {
		payload := bytes.Repeat([]byte("0"), 2048)
		_ = twSmall.WriteHeader(&tar.Header{
			Name:     "file" + string(rune('a'+i)) + ".txt",
			Mode:     0o644,
			Size:     int64(len(payload)),
			Typeflag: tar.TypeReg,
		})
		_, _ = twSmall.Write(payload)
	}
	_ = twSmall.Close()
	_ = gzSmall.Close()

	if err := extractTarGzWithLimits(smallBomb.Bytes(), t.TempDir(), 64<<10, 4096, 50, 16<<10); !errors.Is(err, ErrArchiveTooLarge) {
		t.Fatalf("expected ErrArchiveTooLarge when decompressed tar stream exceeds maxStreamBytes, got %v", err)
	}

	// 3. Real gzip bomb (>36 MiB decompressed stream compressed into <100 KiB) rejected by InstallFromArchiveBytes
	var realBomb bytes.Buffer
	gzBig := gzip.NewWriter(&realBomb)
	twBig := tar.NewWriter(gzBig)
	chunk := bytes.Repeat([]byte("A"), 10<<20) // 10 MiB x 4 = 40 MiB > 36 MiB stream limit
	for i := 0; i < 4; i++ {
		_ = twBig.WriteHeader(&tar.Header{
			Name:     "part" + string(rune('0'+i)) + ".bin",
			Mode:     0o644,
			Size:     int64(len(chunk)),
			Typeflag: tar.TypeReg,
		})
		_, _ = twBig.Write(chunk)
	}
	_ = twBig.Close()
	_ = gzBig.Close()

	mgr, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.InstallFromArchiveBytes(realBomb.Bytes(), false); !errors.Is(err, ErrArchiveTooLarge) {
		t.Fatalf("expected ErrArchiveTooLarge for 40MiB gzip bomb, got %v", err)
	}
}

func TestOpenRegularNoFollow_RejectsSymlinkAndFIFOWithoutBlocking(t *testing.T) {
	dir := t.TempDir()
	realFile := filepath.Join(dir, "real.txt")
	if err := os.WriteFile(realFile, []byte("ok"), 0o644); err != nil {
		t.Fatal(err)
	}
	symPath := filepath.Join(dir, "leaf-link.txt")
	if err := os.Symlink(realFile, symPath); err != nil {
		t.Fatal(err)
	}
	fifoPath := filepath.Join(dir, "pipe.fifo")
	if err := syscall.Mkfifo(fifoPath, 0o644); err != nil {
		t.Fatal(err)
	}

	// Leaf symlink rejected immediately by O_NOFOLLOW
	if f, _, err := openRegularNoFollow(symPath); err == nil {
		_ = f.Close()
		t.Fatal("expected openRegularNoFollow to reject leaf symlink")
	}
	if _, err := readLimitedFile(symPath, 1024); err == nil {
		t.Fatal("expected readLimitedFile to reject leaf symlink")
	}

	// FIFO rejected immediately via O_NONBLOCK + !IsRegular (never blocks)
	if f, _, err := openRegularNoFollow(fifoPath); err == nil {
		_ = f.Close()
		t.Fatal("expected openRegularNoFollow to reject FIFO")
	}
	if _, err := readLimitedFile(fifoPath, 1024); err == nil {
		t.Fatal("expected readLimitedFile to reject FIFO")
	}

	// Regular file succeeds cleanly
	raw, err := readLimitedFile(realFile, 1024)
	if err != nil || string(raw) != "ok" {
		t.Fatalf("expected regular file read ok, got raw=%q err=%v", string(raw), err)
	}
}

func TestCopyDirSafe_CountsDirectoriesAgainstMaxFilesAndBackupCleanup(t *testing.T) {
	// P2-2: Directories count toward maxFiles limit
	src := t.TempDir()
	for i := 0; i < 6; i++ {
		if err := os.MkdirAll(filepath.Join(src, "dir-"+string(rune('a'+i))), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := copyDirSafeWithLimits(src, t.TempDir(), 1<<20, 4, 1<<20); err == nil || !strings.Contains(err.Error(), "max file count") {
		t.Fatalf("expected directory entries to be counted against maxFiles, got %v", err)
	}

	// P2-4: Startup cleans orphan .backup-* directories
	dataDir := t.TempDir()
	orphanBackup := filepath.Join(dataDir, "plugins", ".backup-account-quality-deadbeef")
	if err := os.MkdirAll(orphanBackup, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := NewManager(dataDir, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(orphanBackup); !os.IsNotExist(err) {
		t.Fatalf("expected NewManager startup to remove orphan .backup-* dir, stat err=%v", err)
	}
}

func TestManager_UninstallPurgeConcurrentReinstallSkipsPurgeHook(t *testing.T) {
	dataDir := t.TempDir()
	mgr, err := NewManager(dataDir, "")
	if err != nil {
		t.Fatal(err)
	}
	v1Zip := buildSampleZipArchive(t, "console.log('v1');")
	v2Zip := buildSampleZipArchive(t, "console.log('v2');")
	if _, err := mgr.InstallFromArchiveBytes(v1Zip, true); err != nil {
		t.Fatal(err)
	}
	cfgPath := mgr.ConfigPath("account-quality")
	if err := os.WriteFile(cfgPath, []byte(`{"v":1}`), 0o644); err != nil {
		t.Fatal(err)
	}

	var v2Installed atomic.Bool
	var purgeHookSawV2 atomic.Bool
	var purgeHookCalls atomic.Int32
	mgr.SetOnPurgeConfig(func(string) {
		purgeHookCalls.Add(1)
		if v2Installed.Load() {
			purgeHookSawV2.Store(true)
		}
		// Simulate realistic purge work (e.g. removing config / resetting state) while holding hookMu.
		_ = os.Remove(cfgPath)
	})

	// Launch a concurrent reinstall AFTER Uninstall unlocks m.mu and BEFORE Uninstall runs onPurgeConfig.
	// Level 0 hookMu must serialize InstallFromArchiveBytes strictly AFTER onPurgeConfig completes so
	// a late purge hook can NEVER run after or wipe the newly reinstalled v2 config.
	reinstallDone := make(chan error, 1)
	mgr.beforePurgeHook = func() {
		started := make(chan struct{})
		go func() {
			close(started)
			_, installErr := mgr.InstallFromArchiveBytes(v2Zip, true)
			if installErr == nil {
				v2Installed.Store(true)
				installErr = os.WriteFile(cfgPath, []byte(`{"v":2}`), 0o644)
			}
			reinstallDone <- installErr
		}()
		<-started
		time.Sleep(25 * time.Millisecond)
	}

	if err := mgr.Uninstall("account-quality", true); err != nil {
		t.Fatalf("Uninstall failed: %v", err)
	}
	if err := <-reinstallDone; err != nil {
		t.Fatalf("concurrent reinstall failed: %v", err)
	}
	if purgeHookCalls.Load() != 1 {
		t.Fatalf("expected v1 purge hook to run once before v2 install, got %d", purgeHookCalls.Load())
	}
	if purgeHookSawV2.Load() {
		t.Fatal("regression: stale Uninstall(purge=true) invoked onPurgeConfig after concurrent reinstall started!")
	}
	if !mgr.IsEnabled("account-quality") || !mgr.IsEnabledLockFree("account-quality") {
		t.Fatal("reinstalled v2 plugin must remain enabled (both locked and lock-free views)")
	}
	rawCfg, err := os.ReadFile(cfgPath)
	if err != nil || string(rawCfg) != `{"v":2}` {
		t.Fatalf("reinstalled v2 config must be preserved, got raw=%q err=%v", string(rawCfg), err)
	}
	rawJS, err := os.ReadFile(filepath.Join(dataDir, "plugins", "account-quality", "assets", "loader.js"))
	if err != nil || string(rawJS) != "console.log('v2');" {
		t.Fatalf("reinstalled v2 assets must be intact, got raw=%q err=%v", string(rawJS), err)
	}
}

func TestManager_DisableAndUninstallHooksAndGenGuard(t *testing.T) {
	dataDir := t.TempDir()
	mgr, err := NewManager(dataDir, "")
	if err != nil {
		t.Fatal(err)
	}

	zipBytes := buildSampleZipArchive(t, "console.log('hooks');")
	if _, err := mgr.InstallFromArchiveBytes(zipBytes, true); err != nil {
		t.Fatal(err)
	}

	var disableCalls atomic.Int32
	var purgeCalls atomic.Int32
	mgr.SetOnDisable(func(pluginID string) {
		if pluginID != "account-quality" {
			t.Errorf("unexpected pluginID in onDisable: %q", pluginID)
		}
		// Must be invoked outside m.mu so re-entrant read locks do not deadlock.
		if mgr.IsEnabled(pluginID) {
			t.Errorf("plugin must not be enabled when onDisable runs")
		}
		disableCalls.Add(1)
	})
	mgr.SetOnPurgeConfig(func(pluginID string) {
		if pluginID != "account-quality" {
			t.Errorf("unexpected pluginID in onPurgeConfig: %q", pluginID)
		}
		purgeCalls.Add(1)
	})

	// 1. Disable fires onDisable once and not onPurgeConfig.
	if _, err := mgr.Disable("account-quality"); err != nil {
		t.Fatalf("Disable failed: %v", err)
	}
	if disableCalls.Load() != 1 || purgeCalls.Load() != 0 {
		t.Fatalf("expected disable=1 purge=0, got disable=%d purge=%d", disableCalls.Load(), purgeCalls.Load())
	}

	// 2. Disable when already disabled is a no-op (no duplicate hook).
	if _, err := mgr.Disable("account-quality"); err != nil {
		t.Fatalf("idempotent Disable failed: %v", err)
	}
	if disableCalls.Load() != 1 {
		t.Fatalf("expected idempotent Disable not to re-fire onDisable, got %d", disableCalls.Load())
	}

	// 3. Re-enable, then simulate saveStateLocked failure during Disable -> rollback & no onDisable.
	if _, err := mgr.Enable("account-quality"); err != nil {
		t.Fatal(err)
	}
	statePath := filepath.Join(dataDir, "plugin-state.json")
	savedState, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(statePath)
	if err := os.MkdirAll(filepath.Join(statePath, "blocker"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.Disable("account-quality"); err == nil {
		t.Fatal("expected Disable to fail when state save fails")
	}
	if disableCalls.Load() != 1 {
		t.Fatalf("failed Disable must not fire onDisable, got %d", disableCalls.Load())
	}
	_ = os.RemoveAll(statePath)
	if err := os.WriteFile(statePath, savedState, 0o644); err != nil {
		t.Fatal(err)
	}

	// 4. Level 0 hookMu serialization on Disable: concurrent Enable blocks until onDisable finishes
	//    so onDisable NEVER observes enabled=true or fires late after Enable.
	enableDone := make(chan error, 1)
	mgr.beforeDisableHook = func() {
		started := make(chan struct{})
		go func() {
			close(started)
			_, enableErr := mgr.Enable("account-quality")
			enableDone <- enableErr
		}()
		<-started
		time.Sleep(25 * time.Millisecond)
	}
	if _, err := mgr.Disable("account-quality"); err != nil {
		t.Fatalf("Disable with concurrent Enable failed: %v", err)
	}
	mgr.beforeDisableHook = nil
	if err := <-enableDone; err != nil {
		t.Fatalf("concurrent Enable failed: %v", err)
	}
	if !mgr.IsEnabled("account-quality") || !mgr.IsEnabledLockFree("account-quality") {
		t.Fatal("plugin should be enabled after concurrent Enable")
	}
	if disableCalls.Load() != 2 {
		t.Fatalf("expected onDisable to complete cleanly before serialized Enable, got %d", disableCalls.Load())
	}

	// 5. Uninstall(purge=false) fires onDisable (not onPurgeConfig).
	if err := mgr.Uninstall("account-quality", false); err != nil {
		t.Fatalf("Uninstall(purge=false) failed: %v", err)
	}
	if disableCalls.Load() != 3 || purgeCalls.Load() != 0 {
		t.Fatalf("Uninstall(purge=false): expected disable=3 purge=0, got disable=%d purge=%d", disableCalls.Load(), purgeCalls.Load())
	}

	// 6. Uninstall(purge=false) hookMu serialization: concurrent reinstall waits until onDisable finishes.
	if _, err := mgr.InstallFromArchiveBytes(zipBytes, true); err != nil {
		t.Fatal(err)
	}
	reinstallDone := make(chan error, 1)
	mgr.beforePurgeHook = func() {
		started := make(chan struct{})
		go func() {
			close(started)
			_, installErr := mgr.InstallFromArchiveBytes(zipBytes, true)
			reinstallDone <- installErr
		}()
		<-started
		time.Sleep(25 * time.Millisecond)
	}
	if err := mgr.Uninstall("account-quality", false); err != nil {
		t.Fatalf("Uninstall(purge=false) with concurrent reinstall failed: %v", err)
	}
	mgr.beforePurgeHook = nil
	if err := <-reinstallDone; err != nil {
		t.Fatalf("concurrent reinstall failed: %v", err)
	}
	if disableCalls.Load() != 4 {
		t.Fatalf("expected onDisable to complete before serialized reinstall, got %d", disableCalls.Load())
	}
	if !mgr.IsEnabled("account-quality") || !mgr.IsEnabledLockFree("account-quality") {
		t.Fatal("reinstalled plugin should be enabled after Uninstall+reinstall")
	}

	// 7. Uninstall(purge=true) fires onPurgeConfig (not onDisable).
	if err := mgr.Uninstall("account-quality", true); err != nil {
		t.Fatalf("Uninstall(purge=true) failed: %v", err)
	}
	if disableCalls.Load() != 4 || purgeCalls.Load() != 1 {
		t.Fatalf("Uninstall(purge=true): expected disable=4 purge=1, got disable=%d purge=%d", disableCalls.Load(), purgeCalls.Load())
	}
	if mgr.IsEnabledLockFree("account-quality") {
		t.Fatal("IsEnabledLockFree must be false after Uninstall")
	}
}

func TestManager_StartupCrashRecoveryFromBackupAndUninstalling(t *testing.T) {
	// Helper to build a valid archive for an arbitrary plugin ID and JS body.
	buildPluginZip := func(id, version, jsBody string) []byte {
		mf := strings.Replace(sampleManifestJSON, `"account-quality"`, `"`+id+`"`, 1)
		mf = strings.Replace(mf, `"1.0.0"`, `"`+version+`"`, 1)
		var buf bytes.Buffer
		zw := zip.NewWriter(&buf)
		writeFile := func(name, content string) {
			w, err := zw.Create(name)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := w.Write([]byte(content)); err != nil {
				t.Fatal(err)
			}
		}
		writeFile("plugin.json", mf)
		writeFile("assets/loader.js", jsBody)
		writeFile("assets/loader.css", ".s2p{}")
		if err := zw.Close(); err != nil {
			t.Fatal(err)
		}
		return buf.Bytes()
	}

	// Case A1: Crash after Rename(targetDir -> .backup-*) before new dir activated;
	// plus prefix-colliding backup for "account-quality-extra" must be ignored.
	t.Run("case_A_recover_from_backup_and_prevent_prefix_collision", func(t *testing.T) {
		dataDir := t.TempDir()
		mgr, err := NewManager(dataDir, "")
		if err != nil {
			t.Fatal(err)
		}
		v1Rec, err := mgr.InstallFromArchiveBytes(buildPluginZip("account-quality", "1.0.0", "console.log('v1-committed');"), true)
		if err != nil {
			t.Fatal(err)
		}

		pluginsDir := filepath.Join(dataDir, "plugins")
		targetDir := filepath.Join(pluginsDir, "account-quality")
		backupDir := filepath.Join(pluginsDir, ".backup-account-quality-00000000000000000001-deadbeef")
		if err := os.Rename(targetDir, backupDir); err != nil {
			t.Fatal(err)
		}

		// Create a prefix-colliding backup belonging to another plugin ID "account-quality-extra" with newer mtime.
		collidingDir := filepath.Join(pluginsDir, ".backup-account-quality-extra-99999999999999999999-cafebabe")
		if err := os.MkdirAll(filepath.Join(collidingDir, "assets"), 0o755); err != nil {
			t.Fatal(err)
		}
		otherManifest := strings.Replace(sampleManifestJSON, `"account-quality"`, `"account-quality-extra"`, 1)
		if err := os.WriteFile(filepath.Join(collidingDir, "plugin.json"), []byte(otherManifest), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(collidingDir, "assets", "loader.js"), []byte("console.log('wrong-plugin');"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(collidingDir, "assets", "loader.css"), []byte(".x{}"), 0o644); err != nil {
			t.Fatal(err)
		}
		future := time.Now().Add(time.Minute)
		_ = os.Chtimes(collidingDir, future, future)

		// Restart Manager -> must recover targetDir BEFORE orphan cleanup!
		restarted, err := NewManager(dataDir, "")
		if err != nil {
			t.Fatalf("NewManager restart failed: %v", err)
		}
		if !restarted.IsEnabled("account-quality") {
			t.Fatal("plugin must remain enabled after restart")
		}
		f, fi, baseName, err := restarted.OpenEnabledAsset("account-quality", "loader.js")
		if err != nil {
			t.Fatalf("OpenEnabledAsset failed after crash recovery: %v", err)
		}
		defer f.Close()
		if baseName != "loader.js" || fi.Size() == 0 {
			t.Fatalf("unexpected asset metadata: base=%q size=%d", baseName, fi.Size())
		}
		raw, err := os.ReadFile(filepath.Join(targetDir, "assets", "loader.js"))
		if err != nil || string(raw) != "console.log('v1-committed');" {
			t.Fatalf("expected recovered v1 asset, got raw=%q err=%v", string(raw), err)
		}
		gotChecksum, err := computeDirChecksum(targetDir)
		if err != nil || gotChecksum != v1Rec.Checksum {
			t.Fatalf("recovered checksum mismatch: got=%q want=%q err=%v", gotChecksum, v1Rec.Checksum, err)
		}

		// Orphan cleanup must have removed collidingDir and any residual work dirs.
		entries, err := os.ReadDir(pluginsDir)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), ".") {
				t.Fatalf("unexpected leftover hidden dir after startup recovery: %s", e.Name())
			}
		}
	})

	// Case A2: Crash during Uninstall after Rename(targetDir -> .uninstalling-*) before state persisted.
	t.Run("case_A_recover_from_uninstalling_dir", func(t *testing.T) {
		dataDir := t.TempDir()
		mgr, err := NewManager(dataDir, "")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := mgr.InstallFromArchiveBytes(buildPluginZip("account-quality", "1.0.0", "console.log('from-uninstalling');"), true); err != nil {
			t.Fatal(err)
		}
		pluginsDir := filepath.Join(dataDir, "plugins")
		if err := os.Rename(
			filepath.Join(pluginsDir, "account-quality"),
			filepath.Join(pluginsDir, ".uninstalling-account-quality-12345678"),
		); err != nil {
			t.Fatal(err)
		}

		restarted, err := NewManager(dataDir, "")
		if err != nil {
			t.Fatalf("NewManager restart failed: %v", err)
		}
		f, _, _, err := restarted.OpenEnabledAsset("account-quality", "loader.js")
		if err != nil {
			t.Fatalf("expected OpenEnabledAsset to succeed after .uninstalling-* recovery: %v", err)
		}
		_ = f.Close()
		raw, err := os.ReadFile(filepath.Join(pluginsDir, "account-quality", "assets", "loader.js"))
		if err != nil || string(raw) != "console.log('from-uninstalling');" {
			t.Fatalf("unexpected recovered content: raw=%q err=%v", string(raw), err)
		}
	})

	// Case B: Uncommitted upgrade crash (targetDir holds v2 while plugin-state.json still has v1 checksum;
	// v1 sits in .backup-account-quality-*). Restart must roll back targetDir to committed v1!
	t.Run("case_B_rollback_uncommitted_upgrade_to_committed_backup", func(t *testing.T) {
		dataDir := t.TempDir()
		mgr, err := NewManager(dataDir, "")
		if err != nil {
			t.Fatal(err)
		}
		v1Rec, err := mgr.InstallFromArchiveBytes(buildPluginZip("account-quality", "1.0.0", "console.log('v1-safe');"), true)
		if err != nil {
			t.Fatal(err)
		}

		pluginsDir := filepath.Join(dataDir, "plugins")
		targetDir := filepath.Join(pluginsDir, "account-quality")
		backupV1 := filepath.Join(pluginsDir, ".backup-account-quality-00000000000000000010-aaaabbbb")
		if err := os.Rename(targetDir, backupV1); err != nil {
			t.Fatal(err)
		}

		// Place uncommitted v2 into targetDir without updating plugin-state.json.
		if err := os.MkdirAll(filepath.Join(targetDir, "assets"), 0o755); err != nil {
			t.Fatal(err)
		}
		v2Manifest := strings.Replace(sampleManifestJSON, `"1.0.0"`, `"2.0.0"`, 1)
		if err := os.WriteFile(filepath.Join(targetDir, "plugin.json"), []byte(v2Manifest), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(targetDir, "assets", "loader.js"), []byte("console.log('v2-uncommitted');"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(targetDir, "assets", "loader.css"), []byte(".v2{}"), 0o644); err != nil {
			t.Fatal(err)
		}

		restarted, err := NewManager(dataDir, "")
		if err != nil {
			t.Fatalf("NewManager restart failed: %v", err)
		}
		raw, err := os.ReadFile(filepath.Join(targetDir, "assets", "loader.js"))
		if err != nil || string(raw) != "console.log('v1-safe');" {
			t.Fatalf("expected uncommitted v2 rolled back to v1-safe, got raw=%q err=%v", string(raw), err)
		}
		gotChecksum, err := computeDirChecksum(targetDir)
		if err != nil || gotChecksum != v1Rec.Checksum {
			t.Fatalf("checksum mismatch after Case B rollback: got=%q want=%q err=%v", gotChecksum, v1Rec.Checksum, err)
		}
		if !restarted.IsEnabled("account-quality") {
			t.Fatal("plugin must remain enabled after Case B rollback")
		}
		entries, err := os.ReadDir(pluginsDir)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), ".") {
				t.Fatalf("expected all staging/backup dirs cleaned after Case B, found %q", e.Name())
			}
		}
	})

	// Case C: Missing targetDir with NO valid backup must NOT block NewManager startup.
	t.Run("missing_target_without_backup_does_not_block_startup", func(t *testing.T) {
		dataDir := t.TempDir()
		mgr, err := NewManager(dataDir, "")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := mgr.InstallFromArchiveBytes(buildPluginZip("account-quality", "1.0.0", "console.log('x');"), true); err != nil {
			t.Fatal(err)
		}
		if err := os.RemoveAll(filepath.Join(dataDir, "plugins", "account-quality")); err != nil {
			t.Fatal(err)
		}
		if _, err := NewManager(dataDir, ""); err != nil {
			t.Fatalf("NewManager must not fail startup when backup is absent, got: %v", err)
		}
	})
}

func TestComputeDirChecksumAndValidatePluginDir_RejectsSymlinkFIFOAndOversize(t *testing.T) {
	t.Run("symlink_inside_plugin_dir_rejected", func(t *testing.T) {
		dir := createSamplePluginDir(t)
		if err := os.Symlink("/etc/hosts", filepath.Join(dir, "assets", "leak.js")); err != nil {
			t.Fatal(err)
		}
		if _, err := computeDirChecksum(dir); err == nil || !strings.Contains(err.Error(), "symlink") {
			t.Fatalf("expected computeDirChecksum to reject symlink inside plugin dir, got: %v", err)
		}
		if _, _, err := validatePluginDir(dir, "account-quality"); err == nil || !strings.Contains(err.Error(), "symlink") {
			t.Fatalf("expected validatePluginDir to reject symlink inside plugin dir, got: %v", err)
		}
	})

	t.Run("fifo_inside_plugin_dir_rejected_without_hanging", func(t *testing.T) {
		dir := createSamplePluginDir(t)
		fifoPath := filepath.Join(dir, "assets", "stall.fifo")
		if err := syscall.Mkfifo(fifoPath, 0o644); err != nil {
			t.Fatalf("mkfifo: %v", err)
		}

		done := make(chan error, 1)
		go func() {
			_, err := computeDirChecksum(dir)
			done <- err
		}()
		select {
		case err := <-done:
			if err == nil || !strings.Contains(err.Error(), "non-regular") {
				t.Fatalf("expected computeDirChecksum to reject FIFO with non-regular error, got: %v", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("computeDirChecksum hung on FIFO inside plugin directory!")
		}

		valDone := make(chan error, 1)
		go func() {
			_, _, err := validatePluginDir(dir, "account-quality")
			valDone <- err
		}()
		select {
		case err := <-valDone:
			if err == nil || !strings.Contains(err.Error(), "non-regular") {
				t.Fatalf("expected validatePluginDir to reject FIFO with non-regular error, got: %v", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("validatePluginDir hung on FIFO inside plugin directory!")
		}
	})

	t.Run("oversize_file_rejected_by_bounded_checksum_stream", func(t *testing.T) {
		dir := createSamplePluginDir(t)
		if err := os.WriteFile(filepath.Join(dir, "assets", "big.bin"), bytes.Repeat([]byte("A"), 2048), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := computeDirChecksumWithLimit(dir, 1024); !errors.Is(err, ErrArchiveTooLarge) {
			t.Fatalf("expected ErrArchiveTooLarge when file exceeds checksum limit, got: %v", err)
		}
	})
}

func TestManager_ResolveAssetPath_RejectsEscapeOutsidePluginsDir(t *testing.T) {
	dataDir := t.TempDir()
	outsideDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(outsideDir, "loader.js"), []byte("console.log('escaped');"), 0o644); err != nil {
		t.Fatal(err)
	}

	mgr, err := NewManager(dataDir, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.InstallFromArchiveBytes(buildSampleZipArchive(t, "console.log('safe');"), true); err != nil {
		t.Fatal(err)
	}

	// Verify normal resolution succeeds before tampering.
	if _, err := mgr.ResolveEnabledAsset("account-quality", "loader.js"); err != nil {
		t.Fatalf("expected valid asset resolution to succeed: %v", err)
	}

	// Replace plugins/account-quality/assets with a symlink pointing outside pluginsDir.
	assetsDir := filepath.Join(dataDir, "plugins", "account-quality", "assets")
	if err := os.RemoveAll(assetsDir); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideDir, assetsDir); err != nil {
		t.Fatal(err)
	}

	if _, err := mgr.ResolveEnabledAsset("account-quality", "loader.js"); !errors.Is(err, ErrPluginNotFound) {
		t.Fatalf("expected ResolveEnabledAsset to reject assets dir symlink escaping plugins dir, got: %v", err)
	}
	if f, _, _, err := mgr.OpenEnabledAsset("account-quality", "loader.js"); !errors.Is(err, ErrPluginNotFound) {
		if f != nil {
			_ = f.Close()
		}
		t.Fatalf("expected OpenEnabledAsset to reject assets dir symlink escaping plugins dir, got: %v", err)
	}
}

func TestManager_ConcurrentLifecycleHooksLockFreeAndAssetRead_Race(t *testing.T) {
	dataDir := t.TempDir()
	mgr, err := NewManager(dataDir, "")
	if err != nil {
		t.Fatal(err)
	}
	archiveBytes := buildSampleZipArchive(t, "console.log('lockfree');")
	if _, err := mgr.InstallFromArchiveBytes(archiveBytes, true); err != nil {
		t.Fatal(err)
	}
	if !mgr.IsEnabledLockFree("account-quality") {
		t.Fatal("expected IsEnabledLockFree=true after enabled install")
	}

	var disableHookErrs atomic.Int32
	var purgeHookErrs atomic.Int32
	mgr.SetOnDisable(func(id string) {
		// Hooks run under Level 0 hookMu with m.mu released; read-only & lock-free calls must never deadlock
		// and must never see enabled=true during disable.
		if mgr.IsEnabled(id) || mgr.IsEnabledLockFree(id) {
			disableHookErrs.Add(1)
		}
	})
	mgr.SetOnPurgeConfig(func(id string) {
		if mgr.IsEnabled(id) || mgr.IsEnabledLockFree(id) {
			purgeHookErrs.Add(1)
		}
	})

	stop := make(chan struct{})
	var writerWG sync.WaitGroup
	var readerWG sync.WaitGroup

	// Writer 1: Enable/Disable churn
	writerWG.Add(1)
	go func() {
		defer writerWG.Done()
		for i := 0; i < 40; i++ {
			_, _ = mgr.Disable("account-quality")
			_, _ = mgr.Enable("account-quality")
		}
	}()

	// Writer 2: Uninstall/Install churn
	writerWG.Add(1)
	go func() {
		defer writerWG.Done()
		for i := 0; i < 20; i++ {
			_ = mgr.Uninstall("account-quality", i%2 == 0)
			_, _ = mgr.InstallFromArchiveBytes(archiveBytes, true)
		}
	}()

	// Reader 1: Continuous lock-free enabled checks
	readerWG.Add(1)
	go func() {
		defer readerWG.Done()
		for {
			select {
			case <-stop:
				return
			default:
				_ = mgr.IsEnabledLockFree("account-quality")
				_ = mgr.IsEnabled("account-quality")
			}
		}
	}()

	// Reader 2: Continuous OpenEnabledAsset calls (never acquires hookMu)
	readerWG.Add(1)
	go func() {
		defer readerWG.Done()
		for {
			select {
			case <-stop:
				return
			default:
				if f, _, _, openErr := mgr.OpenEnabledAsset("account-quality", "loader.js"); openErr == nil {
					_ = f.Close()
				}
			}
		}
	}()

	writerWG.Wait()
	close(stop)
	readerWG.Wait()

	if disableHookErrs.Load() != 0 {
		t.Fatalf("onDisable observed enabled state %d times (hookMu race!)", disableHookErrs.Load())
	}
	if purgeHookErrs.Load() != 0 {
		t.Fatalf("onPurgeConfig observed enabled state %d times (hookMu race!)", purgeHookErrs.Load())
	}

	// Final deterministic state convergence check: IsEnabled and IsEnabledLockFree must agree.
	if _, err := mgr.InstallFromArchiveBytes(archiveBytes, false); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.Disable("account-quality"); err != nil {
		t.Fatal(err)
	}
	if mgr.IsEnabled("account-quality") || mgr.IsEnabledLockFree("account-quality") {
		t.Fatal("expected disabled in both IsEnabled and IsEnabledLockFree")
	}
	if _, err := mgr.Enable("account-quality"); err != nil {
		t.Fatal(err)
	}
	if !mgr.IsEnabled("account-quality") || !mgr.IsEnabledLockFree("account-quality") {
		t.Fatal("expected enabled in both IsEnabled and IsEnabledLockFree")
	}

	// Persistence reload check: NewManager must populate enabledFlags from plugin-state.json.
	reloaded, err := NewManager(dataDir, "")
	if err != nil {
		t.Fatal(err)
	}
	if !reloaded.IsEnabledLockFree("account-quality") {
		t.Fatal("expected NewManager loadState to initialize IsEnabledLockFree=true")
	}
}
