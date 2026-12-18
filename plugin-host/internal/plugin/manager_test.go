package plugin

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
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

func createSamplePluginDir(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "account-quality")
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

func TestManager_FullLifecycleAndAssetAccess(t *testing.T) {
	dataDir := t.TempDir()
	srcDir := createSamplePluginDir(t)

	mgr, err := NewManager(dataDir, "")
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
	v1Dir := createSamplePluginDir(t)
	if err := os.WriteFile(filepath.Join(v1Dir, "assets", "loader.js"), []byte("console.log('v1');"), 0o644); err != nil {
		t.Fatal(err)
	}

	mgr, err := NewManager(dataDir, "")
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
	v2Dir := filepath.Join(t.TempDir(), "account-quality-v2")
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
	otherDir := filepath.Join(t.TempDir(), "other-plugin")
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
	}
	if _, exists := mgr.Get("other-plugin"); exists {
		t.Fatal("fresh install rollback must remove uncommitted plugin from in-memory map")
	}
	if _, err := os.Stat(filepath.Join(dataDir, "plugins", "other-plugin")); !os.IsNotExist(err) {
		t.Fatalf("fresh install rollback must remove uncommitted plugin directory, stat err=%v", err)
	}
}
