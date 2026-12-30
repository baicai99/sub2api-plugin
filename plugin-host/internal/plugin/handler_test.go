package plugin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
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

func TestInstallFromPath_FourAttackClassesAndZeroOracle(t *testing.T) {
	// 1. Empty PLUGIN_SOURCE_DIR -> HTTP 400 SOURCE_DIR_DISABLED
	disabledMgr, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	disabledMux := http.NewServeMux()
	NewHandler(disabledMgr, nil).RegisterAdminRoutes(disabledMux, func(h http.Handler) http.Handler { return h })

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/plugins/install", strings.NewReader(`{"source_path":"account-quality","enable":true}`))
	req.Header.Set("Content-Type", "application/json")
	disabledMux.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 when PLUGIN_SOURCE_DIR empty, got %d (%s)", rec.Code, rec.Body.String())
	}
	var env map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatal(err)
	}
	if env["reason"] != "SOURCE_DIR_DISABLED" {
		t.Fatalf("expected reason SOURCE_DIR_DISABLED, got %v", env["reason"])
	}

	// 2. Configured PLUGIN_SOURCE_DIR (on macOS t.TempDir() lives under symlinked /var -> /private/var)
	dataDir := t.TempDir()
	sourceRoot := t.TempDir()
	validPluginDir := createSamplePluginDirIn(t, sourceRoot, "account-quality")

	// External valid plugin outside sourceRoot
	outsideRoot := t.TempDir()
	outsidePlugin := createSamplePluginDirIn(t, outsideRoot, "outside-plugin")
	// Unreadable directory outside sourceRoot
	noPermDir := filepath.Join(outsideRoot, "no-perm")
	if err := os.MkdirAll(noPermDir, 0o000); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(noPermDir, 0o755)

	// Leaf symlink inside sourceRoot pointing outside
	leafLink := filepath.Join(sourceRoot, "leaf-link")
	if err := os.Symlink(outsidePlugin, leafLink); err != nil {
		t.Fatal(err)
	}
	// Intermediate directory symlink inside sourceRoot pointing to outsideRoot
	midLink := filepath.Join(sourceRoot, "mid-link")
	if err := os.Symlink(outsideRoot, midLink); err != nil {
		t.Fatal(err)
	}
	// Non-plugin regular file & non-plugin dir inside sourceRoot
	nonPluginFile := filepath.Join(sourceRoot, "readme.txt")
	if err := os.WriteFile(nonPluginFile, []byte("not a plugin"), 0o644); err != nil {
		t.Fatal(err)
	}
	nonPluginDir := filepath.Join(sourceRoot, "empty-dir")
	if err := os.MkdirAll(nonPluginDir, 0o755); err != nil {
		t.Fatal(err)
	}

	mgr, err := NewManager(dataDir, sourceRoot)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	NewHandler(mgr, nil).RegisterAdminRoutes(mux, func(h http.Handler) http.Handler { return h })

	postPath := func(p string) (int, []byte) {
		body, _ := json.Marshal(map[string]any{"source_path": p, "enable": true})
		r := httptest.NewRequest(http.MethodPost, "/api/plugins/install", bytes.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		return w.Code, w.Body.Bytes()
	}

	// All 4 attack classes + Oracle probes must return byte-for-byte identical 400 INVALID_SOURCE_PATH
	oracleProbes := []struct {
		name string
		path string
	}{
		{"nonexistent_relative", "does-not-exist"},
		{"parent_traversal", "../outside-plugin"},
		{"nested_parent_traversal", "account-quality/../account-quality"},
		{"nul_byte", "account-quality\x00evil"},
		{"out_of_tree_etc_hosts", "/etc/hosts"},
		{"out_of_tree_valid_plugin", outsidePlugin},
		{"out_of_tree_unreadable_dir", noPermDir},
		{"source_root_itself", sourceRoot},
		{"leaf_symlink", "leaf-link"},
		{"intermediate_symlink", "mid-link/outside-plugin"},
		{"non_plugin_file", "readme.txt"},
		{"non_plugin_dir", "empty-dir"},
	}

	var baselineBody []byte
	for _, tc := range oracleProbes {
		code, body := postPath(tc.path)
		if code != http.StatusBadRequest {
			t.Fatalf("%s (%q): expected 400, got %d (%s)", tc.name, tc.path, code, string(body))
		}
		if strings.Contains(string(body), sourceRoot) || strings.Contains(string(body), outsideRoot) || strings.Contains(string(body), "/etc/hosts") {
			t.Fatalf("%s: response leaked host path: %s", tc.name, string(body))
		}
		var parsed map[string]any
		if err := json.Unmarshal(body, &parsed); err != nil {
			t.Fatalf("%s: invalid JSON: %v", tc.name, err)
		}
		if parsed["reason"] != "INVALID_SOURCE_PATH" || parsed["message"] != "invalid or disallowed plugin source path" {
			t.Fatalf("%s: unexpected oracle response: %s", tc.name, string(body))
		}
		if baselineBody == nil {
			baselineBody = body
		} else if !bytes.Equal(baselineBody, body) {
			t.Fatalf("zero-oracle violation on %s: got %s, want %s", tc.name, string(body), string(baselineBody))
		}
	}

	// Legitimate relative ID (s2pctl style) -> 201 Created
	if code, body := postPath("account-quality"); code != http.StatusCreated {
		t.Fatalf("expected 201 for legitimate relative plugin ID, got %d (%s)", code, string(body))
	}

	// Legitimate absolute subpath inside sourceRoot -> 201 Created
	if code, body := postPath(validPluginDir); code != http.StatusCreated {
		t.Fatalf("expected 201 for legitimate absolute subpath inside sourceRoot, got %d (%s)", code, string(body))
	}

	// BootstrapFromSource with relative name + symlink skip
	bootMgr, err := NewManager(t.TempDir(), sourceRoot)
	if err != nil {
		t.Fatal(err)
	}
	enabled, err := bootMgr.BootstrapFromSource([]string{"*"})
	if err != nil {
		t.Fatalf("BootstrapFromSource failed: %v", err)
	}
	if len(enabled) != 1 || enabled[0] != "account-quality" {
		t.Fatalf("expected BootstrapFromSource to enable only real account-quality (skipping symlinks), got %v", enabled)
	}
}

func TestHandleInstall_Multipart34MiBMaxBytesAndTempCleanup(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("TMPDIR", tmpDir)

	mgr, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	NewHandler(mgr, nil).RegisterAdminRoutes(mux, func(h http.Handler) http.Handler { return h })

	assertNoMultipartTempFiles := func(label string) {
		t.Helper()
		entries, err := os.ReadDir(tmpDir)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), "multipart-") {
				t.Fatalf("%s: leaked multipart temp file in TMPDIR: %s", label, e.Name())
			}
		}
	}

	// 1. Streaming >34 MiB (35 MiB) multipart upload -> 413 ARCHIVE_TOO_LARGE
	pr, pw := io.Pipe()
	mw := multipart.NewWriter(pw)
	ct := mw.FormDataContentType()
	go func() {
		part, err := mw.CreateFormFile("file", "huge.tar.gz")
		if err != nil {
			_ = pw.CloseWithError(err)
			return
		}
		chunk := bytes.Repeat([]byte("Z"), 1<<20)
		for i := 0; i < 35; i++ {
			if _, err := part.Write(chunk); err != nil {
				_ = pw.CloseWithError(err)
				return
			}
		}
		_ = mw.Close()
		_ = pw.Close()
	}()
	req := httptest.NewRequest(http.MethodPost, "/api/plugins/install", pr)
	req.Header.Set("Content-Type", ct)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413 ARCHIVE_TOO_LARGE for 35MiB multipart, got %d (%s)", rec.Code, rec.Body.String())
	}
	var env map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &env)
	if env["reason"] != "ARCHIVE_TOO_LARGE" {
		t.Fatalf("expected reason ARCHIVE_TOO_LARGE, got %v", env["reason"])
	}
	assertNoMultipartTempFiles("oversize_35mb")

	// 2. Malformed multipart boundary -> 400 INVALID_MULTIPART with sanitized message
	req = httptest.NewRequest(http.MethodPost, "/api/plugins/install", strings.NewReader("garbage-not-multipart"))
	req.Header.Set("Content-Type", "multipart/form-data; boundary=---missing")
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for malformed multipart, got %d (%s)", rec.Code, rec.Body.String())
	}
	env = map[string]any{}
	_ = json.Unmarshal(rec.Body.Bytes(), &env)
	if env["reason"] != "INVALID_MULTIPART" || env["message"] != "failed to parse multipart upload" {
		t.Fatalf("expected sanitized INVALID_MULTIPART, got %v", env)
	}
	assertNoMultipartTempFiles("malformed_multipart")

	// 3. Missing 'file' field (with large non-file field spilling to disk > 8 MiB) -> 400 MISSING_FILE + 0 temp files
	var missingFileBuf bytes.Buffer
	mw3 := multipart.NewWriter(&missingFileBuf)
	fw, _ := mw3.CreateFormField("other")
	_, _ = fw.Write(bytes.Repeat([]byte("A"), 9<<20))
	_ = mw3.Close()
	req = httptest.NewRequest(http.MethodPost, "/api/plugins/install", &missingFileBuf)
	req.Header.Set("Content-Type", mw3.FormDataContentType())
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 MISSING_FILE, got %d (%s)", rec.Code, rec.Body.String())
	}
	assertNoMultipartTempFiles("missing_file_spilled")

	// 4. Valid multipart upload -> 201 Created + 0 temp files
	var validBuf bytes.Buffer
	mw4 := multipart.NewWriter(&validBuf)
	part, _ := mw4.CreateFormFile("file", "account-quality.zip")
	_, _ = part.Write(buildSampleZipArchive(t, "console.log('mp-ok');"))
	_ = mw4.Close()
	req = httptest.NewRequest(http.MethodPost, "/api/plugins/install?enable=true", &validBuf)
	req.Header.Set("Content-Type", mw4.FormDataContentType())
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("expected 201 for valid multipart upload, got %d (%s)", rec.Code, rec.Body.String())
	}
	assertNoMultipartTempFiles("valid_upload")

	// 5. Invalid archive via multipart -> 400 INVALID_PLUGIN + 0 temp files
	var badArchBuf bytes.Buffer
	mw5 := multipart.NewWriter(&badArchBuf)
	part5, _ := mw5.CreateFormFile("file", "bad.tar.gz")
	_, _ = part5.Write([]byte("not-a-valid-archive"))
	_ = mw5.Close()
	req = httptest.NewRequest(http.MethodPost, "/api/plugins/install", &badArchBuf)
	req.Header.Set("Content-Type", mw5.FormDataContentType())
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 INVALID_PLUGIN, got %d (%s)", rec.Code, rec.Body.String())
	}
	assertNoMultipartTempFiles("invalid_archive")
}

func TestResolveEnabledAsset_SymlinkEscapeAndNonRegularReturn404(t *testing.T) {
	dataDir := t.TempDir()
	mgr, err := NewManager(dataDir, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.InstallFromArchiveBytes(buildSampleZipArchive(t, "console.log('safe-asset');"), true); err != nil {
		t.Fatal(err)
	}

	assetsDir := filepath.Join(dataDir, "plugins", "account-quality", "assets")
	extDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(extDir, "secret.txt"), []byte("top-secret"), 0o644); err != nil {
		t.Fatal(err)
	}

	// (a) File symlink pointing to ../../plugin-state.json
	if err := os.Symlink(filepath.Join(dataDir, "plugin-state.json"), filepath.Join(assetsDir, "state-link.json")); err != nil {
		t.Fatal(err)
	}
	// (b) Dir symlink pointing to external dir
	if err := os.Symlink(extDir, filepath.Join(assetsDir, "ext-link")); err != nil {
		t.Fatal(err)
	}
	// (c) Real subdirectory inside assets/
	if err := os.MkdirAll(filepath.Join(assetsDir, "subdir"), 0o755); err != nil {
		t.Fatal(err)
	}
	// (d) FIFO named pipe inside assets/
	if err := syscall.Mkfifo(filepath.Join(assetsDir, "pipe.fifo"), 0o644); err != nil {
		t.Fatal(err)
	}

	mux := http.NewServeMux()
	NewHandler(mgr, nil).RegisterPublicRoutes(mux)

	blockedPaths := []string{
		"/plugins/account-quality/assets/state-link.json?v=1.0.0",
		"/plugins/account-quality/assets/ext-link/secret.txt?v=1.0.0",
		"/plugins/account-quality/assets/subdir?v=1.0.0",
		"/plugins/account-quality/assets/pipe.fifo?v=1.0.0",
	}
	for _, p := range blockedPaths {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, p, nil))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("%s: expected 404, got %d (body=%q)", p, rec.Code, rec.Body.String())
		}
		if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
			t.Fatalf("%s: expected Cache-Control: no-store on 404, got %q", p, cc)
		}
	}

	// Legitimate regular asset still returns 200 + nosniff + immutable
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/plugins/account-quality/assets/loader.js?v=1.0.0", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "safe-asset") {
		t.Fatalf("expected 200 for legitimate asset, got %d (%q)", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("expected X-Content-Type-Options: nosniff, got %q", rec.Header().Get("X-Content-Type-Options"))
	}
	if !strings.Contains(rec.Header().Get("Cache-Control"), "immutable") {
		t.Fatalf("expected immutable Cache-Control for versioned asset, got %q", rec.Header().Get("Cache-Control"))
	}
}

func TestHandleInstall_SizeCapsAndSanitizedLifecycle500s(t *testing.T) {
	dataDir := t.TempDir()
	sourceRoot := t.TempDir()
	mgr, err := NewManager(dataDir, sourceRoot)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	NewHandler(mgr, nil).RegisterAdminRoutes(mux, func(h http.Handler) http.Handler { return h })

	// 1. Raw binary upload > 32 MiB -> 413 ARCHIVE_TOO_LARGE
	prRaw, pwRaw := io.Pipe()
	go func() {
		chunk := bytes.Repeat([]byte("R"), 1<<20)
		for i := 0; i < 33; i++ {
			if _, err := pwRaw.Write(chunk); err != nil {
				_ = pwRaw.CloseWithError(err)
				return
			}
		}
		_ = pwRaw.Close()
	}()
	req := httptest.NewRequest(http.MethodPost, "/api/plugins/install", prRaw)
	req.Header.Set("Content-Type", "application/octet-stream")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("raw >32MiB expected 413, got %d (%s)", rec.Code, rec.Body.String())
	}
	var env map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &env)
	if env["reason"] != "ARCHIVE_TOO_LARGE" {
		t.Fatalf("raw >32MiB expected ARCHIVE_TOO_LARGE, got %v", env["reason"])
	}

	// 2. JSON install body > 64 KiB -> 413 REQUEST_BODY_TOO_LARGE
	bigJSON := `{"source_path":"` + strings.Repeat("a", 66<<10) + `"}`
	req = httptest.NewRequest(http.MethodPost, "/api/plugins/install", strings.NewReader(bigJSON))
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("JSON >64KiB expected 413, got %d (%s)", rec.Code, rec.Body.String())
	}
	env = map[string]any{}
	_ = json.Unmarshal(rec.Body.Bytes(), &env)
	if env["reason"] != "REQUEST_BODY_TOO_LARGE" {
		t.Fatalf("JSON >64KiB expected REQUEST_BODY_TOO_LARGE, got %v", env["reason"])
	}

	// 3. Multipart total <= 34 MiB with file part > 32 MiB (32.5 MiB) -> 413 ARCHIVE_TOO_LARGE
	prMP, pwMP := io.Pipe()
	mw := multipart.NewWriter(pwMP)
	mpCT := mw.FormDataContentType()
	go func() {
		part, err := mw.CreateFormFile("file", "oversize-part.zip")
		if err != nil {
			_ = pwMP.CloseWithError(err)
			return
		}
		chunk := bytes.Repeat([]byte("M"), 512<<10) // 512 KiB x 65 = 32.5 MiB
		for i := 0; i < 65; i++ {
			if _, err := part.Write(chunk); err != nil {
				_ = pwMP.CloseWithError(err)
				return
			}
		}
		_ = mw.Close()
		_ = pwMP.Close()
	}()
	req = httptest.NewRequest(http.MethodPost, "/api/plugins/install", prMP)
	req.Header.Set("Content-Type", mpCT)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("multipart file >32MiB (total <=34MiB) expected 413, got %d (%s)", rec.Code, rec.Body.String())
	}
	env = map[string]any{}
	_ = json.Unmarshal(rec.Body.Bytes(), &env)
	if env["reason"] != "ARCHIVE_TOO_LARGE" {
		t.Fatalf("multipart file >32MiB expected ARCHIVE_TOO_LARGE, got %v", env["reason"])
	}

	// 4. P2-3: Enable / Disable / Uninstall HTTP 500 responses must be sanitized (zero host paths)
	if _, err := mgr.InstallFromArchiveBytes(buildSampleZipArchive(t, "console.log('x');"), false); err != nil {
		t.Fatal(err)
	}
	statePath := filepath.Join(dataDir, "plugin-state.json")
	_ = os.Remove(statePath)
	if err := os.MkdirAll(filepath.Join(statePath, "blocker"), 0o755); err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(statePath)

	for _, tc := range []struct {
		method string
		path   string
		reason string
		msg    string
	}{
		{http.MethodPost, "/api/plugins/account-quality/enable", "ENABLE_FAILED", "failed to enable plugin"},
		{http.MethodDelete, "/api/plugins/account-quality", "UNINSTALL_FAILED", "failed to uninstall plugin"},
	} {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest(tc.method, tc.path, nil))
		if w.Code != http.StatusInternalServerError {
			t.Fatalf("%s %s: expected 500, got %d (%s)", tc.method, tc.path, w.Code, w.Body.String())
		}
		if strings.Contains(w.Body.String(), dataDir) {
			t.Fatalf("%s %s: leaked host path in 500 response: %s", tc.method, tc.path, w.Body.String())
		}
		var e map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &e)
		if e["reason"] != tc.reason || e["message"] != tc.msg {
			t.Fatalf("%s %s: expected sanitized %s/%q, got %v", tc.method, tc.path, tc.reason, tc.msg, e)
		}
	}
}

func TestHandler_HotUpgradeConcurrentAssetZero404(t *testing.T) {
	dataDir := t.TempDir()
	mgr, err := NewManager(dataDir, "")
	if err != nil {
		t.Fatal(err)
	}

	makePayload := func(i int) string {
		return fmt.Sprintf("console.log('hot-upgrade-v%02d');/*%s*/", i, strings.Repeat("x", 1024))
	}
	if _, err := mgr.InstallFromArchiveBytes(buildSampleZipArchive(t, makePayload(0)), true); err != nil {
		t.Fatal(err)
	}

	mux := http.NewServeMux()
	NewHandler(mgr, nil).RegisterPublicRoutes(mux)

	const (
		numReaders  = 8
		numUpgrades = 30
	)
	stopCh := make(chan struct{})
	var totalReqs atomic.Int64
	var non200 atomic.Int64
	var corruptBody atomic.Int64

	var wg sync.WaitGroup
	wg.Add(numReaders)
	for r := 0; r < numReaders; r++ {
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stopCh:
					return
				default:
				}
				rec := httptest.NewRecorder()
				req := httptest.NewRequest(http.MethodGet, "/plugins/account-quality/assets/loader.js?v=live", nil)
				mux.ServeHTTP(rec, req)
				totalReqs.Add(1)
				if rec.Code != http.StatusOK {
					non200.Add(1)
					continue
				}
				body := rec.Body.String()
				if !strings.HasPrefix(body, "console.log('hot-upgrade-v") || !strings.HasSuffix(body, "*/") {
					corruptBody.Add(1)
				}
			}
		}()
	}

	for u := 1; u <= numUpgrades; u++ {
		archive := buildSampleZipArchive(t, makePayload(u))
		if _, err := mgr.InstallFromArchiveBytes(archive, true); err != nil {
			close(stopCh)
			wg.Wait()
			t.Fatalf("hot upgrade %d failed: %v", u, err)
		}
	}
	close(stopCh)
	wg.Wait()

	if totalReqs.Load() == 0 {
		t.Fatal("expected concurrent asset readers to execute requests during hot upgrades")
	}
	if non200.Load() != 0 {
		t.Fatalf("expected 0 non-200 (0%% 404) responses across %d concurrent reads during %d hot upgrades, got %d",
			totalReqs.Load(), numUpgrades, non200.Load())
	}
	if corruptBody.Load() != 0 {
		t.Fatalf("expected 0 truncated/corrupt asset bodies, got %d", corruptBody.Load())
	}
}

type stubDBHealthChecker struct {
	err atomic.Pointer[error]
}

func (s *stubDBHealthChecker) SetErr(err error) {
	if err == nil {
		s.err.Store(nil)
		return
	}
	s.err.Store(&err)
}

func (s *stubDBHealthChecker) Ping(ctx context.Context) error {
	if p := s.err.Load(); p != nil {
		return *p
	}
	return nil
}

func TestHandler_DualLayerHealthAndDiagnostics(t *testing.T) {
	dataDir := t.TempDir()
	mgr, err := NewManager(dataDir, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.InstallFromArchiveBytes(buildSampleZipArchive(t, "console.log('diag');"), true); err != nil {
		t.Fatal(err)
	}

	db := &stubDBHealthChecker{}
	h := NewHandler(mgr, db)

	now := time.Date(2026, 12, 29, 3, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	schedState := SchedulerDiagnostics{
		PluginEnabled:       true,
		Mode:                "auto",
		AutoApplyReady:      true,
		LastTickAt:          &now,
		LastSuccessAt:       &now,
		ConsecutiveFailures: 0,
	}
	persistState := PersistenceDiagnostics{
		StateHealthy: true,
		AuditHealthy: true,
	}
	dbState := DatabaseDiagnostics{
		Status:       "ok",
		PoolAcquired: 2,
		PoolMax:      10,
		OLAPInflight: 1,
		OLAPMax:      4,
		Timeouts1h:   0,
	}
	alertState := AlertingDiagnostics{
		Enabled:             true,
		FiringCount:         0,
		QueueDroppedTotal:   0,
		DeliveryFailures24h: 0,
	}

	h.SetDiagnosticsProviders(DiagnosticsProviders{
		FinOpsWatchdog: func() FinOpsWatchdogDiagnostics {
			return FinOpsWatchdogDiagnostics{Enabled: true, Capability: "bad-raw", LastStatus: "bad-raw", ActiveAnomalies: 42}
		},
		Scheduler: func() SchedulerDiagnostics {
			mu.Lock()
			defer mu.Unlock()
			return schedState
		},
		Persistence: func() PersistenceDiagnostics {
			mu.Lock()
			defer mu.Unlock()
			return persistState
		},
		Database: func() DatabaseDiagnostics {
			mu.Lock()
			defer mu.Unlock()
			return dbState
		},
		Alerting: func() AlertingDiagnostics {
			mu.Lock()
			defer mu.Unlock()
			return alertState
		},
	})

	requireAdmin := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("X-Admin-Test") != "ok" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			next.ServeHTTP(w, r)
		})
	}

	mux := http.NewServeMux()
	h.RegisterPublicRoutes(mux)
	h.RegisterAdminRoutes(mux, requireAdmin)

	// 1. Healthy baseline on public /api/plugins/health
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/plugins/health", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("health expected 200, got %d", rec.Code)
	}
	var env struct {
		Code int            `json:"code"`
		Data map[string]any `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatal(err)
	}
	if env.Data["status"] != "ok" || env.Data["database"] != "ok" {
		t.Fatalf("expected healthy status/database ok, got %v", env.Data)
	}
	subs := env.Data["subsystems"].(map[string]any)
	if subs["scheduler"] != "ok" || subs["persistence"] != "ok" || subs["alerting"] != "ok" {
		t.Fatalf("expected all subsystems ok, got %v", subs)
	}

	// 2. Unauthenticated /api/plugins/diagnostics -> 401
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/plugins/diagnostics", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("diagnostics without auth expected 401, got %d", rec.Code)
	}

	// 3. Degraded subsystems + raw sensitive string injection into provider error codes
	mu.Lock()
	schedState.ConsecutiveFailures = 2
	schedState.LastErrorCode = "persistence_save_failed"
	persistState.StateHealthy = false
	persistState.SafeGuardActive = true
	persistState.SafeGuardReason = "state_save_failed"
	persistState.LastErrorCode = "/data/scoring/state.json: permission denied" // must be sanitized to internal_error
	persistState.LastErrorOp = "save_state"
	persistState.LastErrorAt = &now
	dbState.Timeouts1h = 3
	alertState.FiringCount = 2
	alertState.QueueDroppedTotal = 1
	alertState.DeliveryFailures24h = 4
	mu.Unlock()

	// Public /api/plugins/health: ALWAYS HTTP 200, status="degraded", strictly enum subsystems, ZERO sensitive leaks!
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/plugins/health", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("degraded public health must still return HTTP 200, got %d", rec.Code)
	}
	rawHealth := rec.Body.String()
	for _, forbidden := range []string{
		"persistence_save_failed",
		"state_save_failed",
		"finops_watchdog", "active_anomalies", "/data/scoring",
		"permission denied",
		"internal_error",
		"firing_count",
		"pool_acquired",
		"timeouts_1h",
		"consecutive_failures",
		"last_error",
		"safe_guard",
		"queue_dropped",
	} {
		if strings.Contains(rawHealth, forbidden) {
			t.Fatalf("public /api/plugins/health leaked forbidden detail %q in body: %s", forbidden, rawHealth)
		}
	}
	env = struct {
		Code int            `json:"code"`
		Data map[string]any `json:"data"`
	}{}
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatal(err)
	}
	if env.Data["status"] != "degraded" {
		t.Fatalf("expected public health status=degraded, got %v", env.Data["status"])
	}
	subs = env.Data["subsystems"].(map[string]any)
	if subs["scheduler"] != "degraded" || subs["persistence"] != "degraded" || subs["alerting"] != "degraded" {
		t.Fatalf("expected degraded subsystems, got %v", subs)
	}

	// Admin /api/plugins/diagnostics: returns full structured schema + sanitized error code whitelist
	req := httptest.NewRequest(http.MethodGet, "/api/plugins/diagnostics", nil)
	req.Header.Set("X-Admin-Test", "ok")
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("admin diagnostics expected 200, got %d (%s)", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "finops_watchdog") || strings.Contains(rec.Body.String(), "bad-raw") {
		t.Fatal("missing or unsanitized watchdog diagnostics")
	}
	if strings.Contains(rec.Body.String(), "/data/scoring") {
		t.Fatalf("diagnostics must sanitize raw path error codes: %s", rec.Body.String())
	}
	var diagEnv struct {
		Code int `json:"code"`
		Data struct {
			Status         string                 `json:"status"`
			Version        string                 `json:"version"`
			UptimeSec      int64                  `json:"uptime_sec"`
			EnabledPlugins []string               `json:"enabled_plugins"`
			Subsystems     map[string]string      `json:"subsystems"`
			Scheduler      SchedulerDiagnostics   `json:"scheduler"`
			Persistence    PersistenceDiagnostics `json:"persistence"`
			Database       DatabaseDiagnostics    `json:"database"`
			Alerting       AlertingDiagnostics    `json:"alerting"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &diagEnv); err != nil {
		t.Fatal(err)
	}
	if diagEnv.Data.Status != "degraded" {
		t.Fatalf("expected diag status=degraded, got %q", diagEnv.Data.Status)
	}
	if diagEnv.Data.Scheduler.ConsecutiveFailures != 2 || diagEnv.Data.Scheduler.LastErrorCode != "persistence_save_failed" {
		t.Fatalf("unexpected scheduler diagnostics: %+v", diagEnv.Data.Scheduler)
	}
	if diagEnv.Data.Persistence.LastErrorCode != "internal_error" || diagEnv.Data.Persistence.SafeGuardReason != "state_save_failed" || diagEnv.Data.Persistence.LastErrorOp != "save_state" {
		t.Fatalf("unexpected persistence diagnostics: %+v", diagEnv.Data.Persistence)
	}
	if diagEnv.Data.Database.Status != "degraded" || diagEnv.Data.Database.Timeouts1h != 3 || diagEnv.Data.Database.OLAPMax != 4 {
		t.Fatalf("unexpected database diagnostics: %+v", diagEnv.Data.Database)
	}
	if diagEnv.Data.Alerting.FiringCount != 2 || diagEnv.Data.Alerting.QueueDroppedTotal != 1 || diagEnv.Data.Alerting.DeliveryFailures24h != 4 {
		t.Fatalf("unexpected alerting diagnostics: %+v", diagEnv.Data.Alerting)
	}

	// 4. Plugin disabled: /api/plugins/diagnostics MUST remain accessible (not 404),
	//    and "disabled" subsystems alone do NOT mark overall health as "degraded".
	if _, err := mgr.Disable("account-quality"); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	schedState = SchedulerDiagnostics{PluginEnabled: false, Mode: "auto", AutoApplyReady: false}
	persistState = PersistenceDiagnostics{StateHealthy: true, AuditHealthy: true}
	dbState = DatabaseDiagnostics{Status: "ok", PoolAcquired: 0, PoolMax: 10, OLAPMax: 4}
	alertState = AlertingDiagnostics{Enabled: false}
	mu.Unlock()

	req = httptest.NewRequest(http.MethodGet, "/api/plugins/diagnostics", nil)
	req.Header.Set("X-Admin-Test", "ok")
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("diagnostics must NOT be blocked when plugin is disabled, got %d", rec.Code)
	}

	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/plugins/health", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("health expected 200 when plugin disabled, got %d", rec.Code)
	}
	var disabledEnv struct {
		Data struct {
			Status         string            `json:"status"`
			Database       string            `json:"database"`
			EnabledPlugins []string          `json:"enabled_plugins"`
			Subsystems     map[string]string `json:"subsystems"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &disabledEnv); err != nil {
		t.Fatal(err)
	}
	if disabledEnv.Data.Status != "ok" {
		t.Fatalf("disabled subsystems must not trigger degraded overall status, got %+v", disabledEnv.Data)
	}
	if disabledEnv.Data.Subsystems["scheduler"] != "disabled" || disabledEnv.Data.Subsystems["alerting"] != "disabled" || disabledEnv.Data.Subsystems["persistence"] != "ok" {
		t.Fatalf("unexpected subsystems when plugin disabled: %+v", disabledEnv.Data.Subsystems)
	}
	if disabledEnv.Data.EnabledPlugins == nil || len(disabledEnv.Data.EnabledPlugins) != 0 {
		t.Fatalf("expected non-nil empty enabled_plugins slice, got %#v", disabledEnv.Data.EnabledPlugins)
	}

	// 5. DB Ping failure -> public health still HTTP 200, database="error", status="degraded"
	db.SetErr(errors.New("dial tcp: connection refused"))
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/plugins/health", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("health on DB failure must still return HTTP 200, got %d", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "connection refused") {
		t.Fatalf("health leaked DB error string: %s", rec.Body.String())
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &disabledEnv); err != nil {
		t.Fatal(err)
	}
	if disabledEnv.Data.Status != "degraded" || disabledEnv.Data.Database != "error" {
		t.Fatalf("expected status=degraded database=error on DB ping failure, got %+v", disabledEnv.Data)
	}
}

func TestDiagnosticsModelHealthWatchdogWhitelist(t *testing.T) {
	mgr, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	h := NewHandler(mgr, nil)
	mux := http.NewServeMux()
	h.RegisterAdminRoutes(mux, func(h http.Handler) http.Handler { return h })
	h.RegisterPublicRoutes(mux)
	at := time.Date(2026, 12, 30, 1, 2, 3, 0, time.FixedZone("local", 8*3600))
	calls := 0
	h.SetDiagnosticsProviders(DiagnosticsProviders{ModelHealthWatchdog: func() ModelHealthWatchdogDiagnostics {
		calls++
		return ModelHealthWatchdogDiagnostics{Enabled: true, OpsAvailable: true, LastRunAt: &at, LastStatus: "raw sql", LastErrorCode: "raw error", ActiveAnomalies: -1, ZombiePlans: -2, OLAPDeferredCount: -3}
	}})
	get := func(endpoint string) string {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest("GET", "/api/plugins/"+endpoint, nil))
		if w.Code != 200 {
			t.Fatal(w.Code)
		}
		return w.Body.String()
	}
	if strings.Contains(get("health"), "model_health_watchdog") || calls != 0 {
		t.Fatal("public health accessed private snapshot")
	}
	body := get("diagnostics")
	if strings.Contains(body, "raw ") || calls != 1 {
		t.Fatal("unsafe or repeated snapshot")
	}
	var out struct {
		Data struct {
			Watchdog ModelHealthWatchdogDiagnostics `json:"model_health_watchdog"`
		} `json:"data"`
	}
	if err = json.Unmarshal([]byte(body), &out); err != nil {
		t.Fatal(err)
	}
	d := out.Data.Watchdog
	if !d.Enabled || !d.OpsAvailable || d.LastStatus != "error" || d.LastErrorCode != "internal_error" || d.ActiveAnomalies != 0 || d.ZombiePlans != 0 || d.OLAPDeferredCount != 0 || d.LastRunAt == nil || !d.LastRunAt.Equal(at) || d.LastRunAt.Location() != time.UTC {
		t.Fatalf("bad snapshot: %+v", d)
	}
	zero := time.Time{}
	good := sanitizeModelHealthWatchdog(ModelHealthWatchdogDiagnostics{LastRunAt: &zero, LastStatus: "deferred_olap", LastErrorCode: "olap_busy_deferred"})
	if good.LastRunAt != nil || good.LastStatus != "deferred_olap" || good.LastErrorCode != "olap_busy_deferred" {
		t.Fatalf("valid snapshot changed: %+v", good)
	}
}
