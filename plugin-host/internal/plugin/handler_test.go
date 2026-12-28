package plugin

import (
	"bytes"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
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
