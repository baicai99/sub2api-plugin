package plugin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"sub2api-plugin-host/internal/config"
	"sub2api-plugin-host/internal/httpx"
)

const (
	maxMultipartBodyBytes = maxArchiveBytes + (2 << 20) // 34 MiB (32 MiB archive + 2 MiB multipart framing)
	multipartMemoryLimit  = 8 << 20                     // 8 MiB RAM buffer; overflow bounded by MaxBytesReader
	maxJSONInstallBytes   = 64 << 10                    // 64 KiB JSON body cap
)

// DBHealthChecker reports PostgreSQL read-only telemetry connectivity.
type DBHealthChecker interface {
	Ping(ctx context.Context) error
}

// Handler exposes plugin lifecycle APIs, dynamic bootstrap.js, and static asset serving.
type Handler struct {
	manager   *Manager
	db        DBHealthChecker
	startedAt time.Time

	diagMu        sync.RWMutex
	diagProviders DiagnosticsProviders
}

// NewHandler creates the plugin HTTP handler.
func NewHandler(manager *Manager, db DBHealthChecker) *Handler {
	return &Handler{
		manager:   manager,
		db:        db,
		startedAt: time.Now().UTC(),
	}
}

// SetDiagnosticsProviders registers decoupled value providers for health and diagnostics endpoints.
func (h *Handler) SetDiagnosticsProviders(p DiagnosticsProviders) {
	h.diagMu.Lock()
	h.diagProviders = p
	h.diagMu.Unlock()
}

func (h *Handler) getDiagnosticsProviders() DiagnosticsProviders {
	h.diagMu.RLock()
	p := h.diagProviders
	h.diagMu.RUnlock()
	return p
}

// RegisterPublicRoutes registers unauthenticated public endpoints (/api/plugins/health, /plugins/*).
func (h *Handler) RegisterPublicRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/plugins/health", h.handleHealth)
	mux.HandleFunc("GET /plugins/bootstrap.js", h.handleBootstrapJS)
	mux.HandleFunc("GET /plugins/{id}/assets/{path...}", h.handleAsset)
}

// RegisterAdminRoutes registers admin-protected lifecycle and diagnostics routes.
func (h *Handler) RegisterAdminRoutes(mux *http.ServeMux, wrap func(http.Handler) http.Handler) {
	mux.Handle("GET /api/plugins", wrap(http.HandlerFunc(h.handleList)))
	mux.Handle("GET /api/plugins/diagnostics", wrap(http.HandlerFunc(h.handleDiagnostics)))
	mux.Handle("POST /api/plugins/install", wrap(http.HandlerFunc(h.handleInstall)))
	mux.Handle("POST /api/plugins/{id}/enable", wrap(http.HandlerFunc(h.handleEnable)))
	mux.Handle("POST /api/plugins/{id}/disable", wrap(http.HandlerFunc(h.handleDisable)))
	mux.Handle("DELETE /api/plugins/{id}", wrap(http.HandlerFunc(h.handleUninstall)))
}

type evaluatedDiagnostics struct {
	uptimeSec      int64
	enabledPlugins []string
	publicStatus   string
	diagStatus     string
	publicDBStatus string
	subsystems     subsystemStatuses
	scheduler      SchedulerDiagnostics
	persistence    PersistenceDiagnostics
	database       DatabaseDiagnostics
	alerting       AlertingDiagnostics
}

func (h *Handler) evaluateRuntimeDiagnostics(ctx context.Context) evaluatedDiagnostics {
	providers := h.getDiagnosticsProviders()

	pingStatus := HealthStatusDisabled
	hasDB := h.db != nil
	if hasDB {
		pingCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		if err := h.db.Ping(pingCtx); err != nil {
			pingStatus = HealthStatusError
		} else {
			pingStatus = HealthStatusOK
		}
	}

	var schedDiag SchedulerDiagnostics
	if providers.Scheduler != nil {
		schedDiag = sanitizeSchedulerDiagnostics(providers.Scheduler())
	} else {
		schedDiag = SchedulerDiagnostics{Mode: "disabled"}
	}

	var persistDiag PersistenceDiagnostics
	if providers.Persistence != nil {
		persistDiag = sanitizePersistenceDiagnostics(providers.Persistence())
	} else {
		persistDiag = PersistenceDiagnostics{
			StateHealthy: true,
			AuditHealthy: true,
		}
	}

	var rawDB DatabaseDiagnostics
	if providers.Database != nil {
		rawDB = providers.Database()
	}
	dbDiag, publicDBStatus := sanitizeDatabaseDiagnostics(rawDB, pingStatus, hasDB)

	var alertDiag AlertingDiagnostics
	if providers.Alerting != nil {
		alertDiag = sanitizeAlertingDiagnostics(providers.Alerting())
	}

	subsystems := subsystemStatuses{
		Scheduler:   sanitizeTriStateSubsystem(computeSchedulerSubsystemStatus(schedDiag, providers.Scheduler != nil)),
		Persistence: sanitizeBiStateSubsystem(computePersistenceSubsystemStatus(persistDiag, providers.Persistence != nil)),
		Alerting:    sanitizeTriStateSubsystem(computeAlertingSubsystemStatus(alertDiag, providers.Alerting != nil, providers.Scheduler != nil, schedDiag.PluginEnabled)),
	}

	publicStatus := HealthStatusOK
	if publicDBStatus == HealthStatusError ||
		subsystems.Scheduler == HealthStatusDegraded ||
		subsystems.Persistence == HealthStatusDegraded ||
		subsystems.Alerting == HealthStatusDegraded {
		publicStatus = HealthStatusDegraded
	}

	diagStatus := publicStatus
	if dbDiag.Status == HealthStatusError || dbDiag.Status == HealthStatusDegraded {
		diagStatus = HealthStatusDegraded
	}

	uptimeSec := int64(time.Since(h.startedAt).Seconds())
	if uptimeSec < 0 {
		uptimeSec = 0
	}
	enabledPlugins := h.manager.EnabledIDs()
	if enabledPlugins == nil {
		enabledPlugins = []string{}
	}

	return evaluatedDiagnostics{
		uptimeSec:      uptimeSec,
		enabledPlugins: enabledPlugins,
		publicStatus:   publicStatus,
		diagStatus:     diagStatus,
		publicDBStatus: publicDBStatus,
		subsystems:     subsystems,
		scheduler:      schedDiag,
		persistence:    persistDiag,
		database:       dbDiag,
		alerting:       alertDiag,
	}
}

func (h *Handler) handleHealth(w http.ResponseWriter, r *http.Request) {
	ev := h.evaluateRuntimeDiagnostics(r.Context())
	httpx.WriteJSON(w, map[string]any{
		"status":          ev.publicStatus,
		"version":         config.HostVersion,
		"uptime_sec":      ev.uptimeSec,
		"database":        ev.publicDBStatus,
		"enabled_plugins": ev.enabledPlugins,
		"subsystems":      ev.subsystems,
	})
}

func (h *Handler) handleDiagnostics(w http.ResponseWriter, r *http.Request) {
	ev := h.evaluateRuntimeDiagnostics(r.Context())
	var wd FinOpsWatchdogDiagnostics
	providers := h.getDiagnosticsProviders()
	if f := providers.FinOpsWatchdog; f != nil {
		wd = sanitizeWatchdog(f())
	}
	bridge := ModelTearingBridgeDiagnostics{Status: "unwired"}
	if f := providers.ModelTearingBridge; f != nil {
		bridge = f()
	}
	mh := ModelHealthWatchdogDiagnostics{LastStatus: "disabled"}
	if f := providers.ModelHealthWatchdog; f != nil {
		mh = sanitizeModelHealthWatchdog(f())
	}
	httpx.WriteJSON(w, map[string]any{
		"model_health_watchdog": mh, "model_tearing_bridge": bridge,
		"finops_watchdog": wd,
		"status":          ev.diagStatus,
		"version":         config.HostVersion,
		"uptime_sec":      ev.uptimeSec,
		"enabled_plugins": ev.enabledPlugins,
		"subsystems":      ev.subsystems,
		"scheduler":       ev.scheduler,
		"persistence":     ev.persistence,
		"database":        ev.database,
		"alerting":        ev.alerting,
	})
}

func (h *Handler) handleList(w http.ResponseWriter, r *http.Request) {
	records := h.manager.List()
	items := make([]map[string]any, 0, len(records))
	for _, rec := range records {
		items = append(items, serializeRecord(rec))
	}
	httpx.WriteJSON(w, map[string]any{
		"items": items,
		"total": len(items),
	})
}

func (h *Handler) handleInstall(w http.ResponseWriter, r *http.Request) {
	ct := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type")))
	enableQuery := parseBoolQuery(r.URL.Query().Get("enable"))

	var (
		rec  Record
		err  error
		mode string
		src  string
	)

	switch {
	case strings.HasPrefix(ct, "multipart/form-data"):
		mode = "multipart"
		r.Body = http.MaxBytesReader(w, r.Body, maxMultipartBodyBytes)
		defer func() {
			if r.MultipartForm != nil {
				_ = r.MultipartForm.RemoveAll()
			}
		}()
		if parseErr := r.ParseMultipartForm(multipartMemoryLimit); parseErr != nil {
			var maxErr *http.MaxBytesError
			if errors.As(parseErr, &maxErr) {
				slog.Warn("plugin multipart upload exceeds size limit", "limit", maxMultipartBodyBytes, "error", parseErr)
				httpx.WriteError(w, http.StatusRequestEntityTooLarge, "ARCHIVE_TOO_LARGE", "plugin upload exceeds 34MB limit")
				return
			}
			slog.Warn("failed to parse multipart plugin upload", "error", parseErr)
			httpx.WriteError(w, http.StatusBadRequest, "INVALID_MULTIPART", "failed to parse multipart upload")
			return
		}
		file, _, fileErr := r.FormFile("file")
		if fileErr != nil {
			httpx.WriteError(w, http.StatusBadRequest, "MISSING_FILE", "multipart form requires 'file' field")
			return
		}
		defer file.Close()
		data, readErr := io.ReadAll(io.LimitReader(file, maxArchiveBytes+1))
		if readErr != nil {
			var maxErr *http.MaxBytesError
			if errors.As(readErr, &maxErr) {
				slog.Warn("plugin multipart upload exceeds size limit during read", "error", readErr)
				httpx.WriteError(w, http.StatusRequestEntityTooLarge, "ARCHIVE_TOO_LARGE", "plugin package exceeds size limit")
				return
			}
			slog.Warn("failed to read uploaded plugin file", "error", readErr)
			httpx.WriteError(w, http.StatusBadRequest, "READ_FAILED", "failed to read uploaded plugin archive")
			return
		}
		if len(data) > maxArchiveBytes {
			httpx.WriteError(w, http.StatusRequestEntityTooLarge, "ARCHIVE_TOO_LARGE", "plugin package exceeds size limit")
			return
		}
		enable := enableQuery || parseBoolQuery(r.FormValue("enable"))
		rec, err = h.manager.InstallFromArchiveBytes(data, enable)

	case strings.HasPrefix(ct, "application/json") || ct == "":
		mode = "path"
		r.Body = http.MaxBytesReader(w, r.Body, maxJSONInstallBytes)
		bodyBytes, readErr := io.ReadAll(r.Body)
		if readErr != nil {
			var maxErr *http.MaxBytesError
			if errors.As(readErr, &maxErr) {
				httpx.WriteError(w, http.StatusRequestEntityTooLarge, "REQUEST_BODY_TOO_LARGE", "request body exceeds 64KiB limit")
				return
			}
			httpx.WriteError(w, http.StatusBadRequest, "INVALID_JSON", "invalid JSON request body")
			return
		}
		var payload struct {
			SourcePath string `json:"source_path"`
			SourceDir  string `json:"source_dir"`
			Enable     bool   `json:"enable"`
		}
		if decErr := decodeInstallJSON(bodyBytes, &payload); decErr != nil {
			httpx.WriteError(w, http.StatusBadRequest, "INVALID_JSON", "invalid JSON request body")
			return
		}
		src = strings.TrimSpace(payload.SourcePath)
		if src == "" {
			src = strings.TrimSpace(payload.SourceDir)
		}
		if src == "" {
			httpx.WriteError(w, http.StatusBadRequest, "INVALID_ARGUMENT", "source_path is required")
			return
		}
		rec, err = h.manager.InstallFromPath(src, payload.Enable || enableQuery)

	default:
		mode = "raw"
		// Raw .tar.gz / .zip binary upload
		r.Body = http.MaxBytesReader(w, r.Body, maxArchiveBytes+1)
		data, readErr := io.ReadAll(r.Body)
		if readErr != nil {
			var maxErr *http.MaxBytesError
			if errors.As(readErr, &maxErr) {
				slog.Warn("raw plugin archive upload exceeds size limit", "error", readErr)
				httpx.WriteError(w, http.StatusRequestEntityTooLarge, "ARCHIVE_TOO_LARGE", "plugin package exceeds size limit")
				return
			}
			slog.Warn("failed to read raw plugin upload", "error", readErr)
			httpx.WriteError(w, http.StatusBadRequest, "READ_FAILED", "failed to read plugin archive")
			return
		}
		if len(data) > maxArchiveBytes {
			httpx.WriteError(w, http.StatusRequestEntityTooLarge, "ARCHIVE_TOO_LARGE", "plugin package exceeds size limit")
			return
		}
		rec, err = h.manager.InstallFromArchiveBytes(data, enableQuery)
	}

	if err != nil {
		switch {
		case errors.Is(err, ErrSourceDirDisabled):
			slog.Warn("install from path rejected: source dir disabled", "src_path", src)
			httpx.WriteError(w, http.StatusBadRequest, "SOURCE_DIR_DISABLED", "path-based plugin installation is disabled")
		case errors.Is(err, ErrSourcePathInvalid):
			slog.Warn("install from path rejected", "src_path", src, "error", err)
			httpx.WriteError(w, http.StatusBadRequest, "INVALID_SOURCE_PATH", "invalid or disallowed plugin source path")
		case errors.Is(err, ErrArchiveTooLarge):
			slog.Warn("plugin package exceeds size limit", "mode", mode, "error", err)
			httpx.WriteError(w, http.StatusRequestEntityTooLarge, "ARCHIVE_TOO_LARGE", "plugin package exceeds size limit")
		case errors.Is(err, ErrPluginInvalid):
			slog.Warn("invalid plugin package", "mode", mode, "error", err)
			httpx.WriteError(w, http.StatusBadRequest, "INVALID_PLUGIN", "invalid plugin package")
		default:
			slog.Error("plugin installation failed", "mode", mode, "error", err)
			httpx.WriteError(w, http.StatusInternalServerError, "INSTALL_FAILED", "failed to install plugin")
		}
		return
	}

	httpx.WriteJSONStatus(w, http.StatusCreated, serializeRecord(rec))
}

func decodeInstallJSON(body []byte, dst any) error {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 {
		return errors.New("empty JSON body")
	}
	if bytes.Equal(trimmed, []byte("null")) {
		return errors.New("JSON body must not be null")
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	if err := dec.Decode(dst); err != nil {
		return err
	}
	if dec.More() {
		return errors.New("unexpected trailing JSON data")
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return errors.New("unexpected trailing JSON token")
	}
	return nil
}

func (h *Handler) handleEnable(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	rec, err := h.manager.Enable(id)
	if err != nil {
		if errors.Is(err, ErrPluginNotFound) {
			httpx.WriteError(w, http.StatusNotFound, "PLUGIN_NOT_FOUND", fmt.Sprintf("plugin %q is not installed", id))
			return
		}
		slog.Error("failed to enable plugin", "plugin_id", id, "error", err)
		httpx.WriteError(w, http.StatusInternalServerError, "ENABLE_FAILED", "failed to enable plugin")
		return
	}
	httpx.WriteJSON(w, serializeRecord(rec))
}

func (h *Handler) handleDisable(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	rec, err := h.manager.Disable(id)
	if err != nil {
		if errors.Is(err, ErrPluginNotFound) {
			httpx.WriteError(w, http.StatusNotFound, "PLUGIN_NOT_FOUND", fmt.Sprintf("plugin %q is not installed", id))
			return
		}
		slog.Error("failed to disable plugin", "plugin_id", id, "error", err)
		httpx.WriteError(w, http.StatusInternalServerError, "DISABLE_FAILED", "failed to disable plugin")
		return
	}
	httpx.WriteJSON(w, serializeRecord(rec))
}

func (h *Handler) handleUninstall(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	purge := parseBoolQuery(r.URL.Query().Get("purge"))
	if err := h.manager.Uninstall(id, purge); err != nil {
		if errors.Is(err, ErrPluginNotFound) {
			httpx.WriteError(w, http.StatusNotFound, "PLUGIN_NOT_FOUND", fmt.Sprintf("plugin %q is not installed", id))
			return
		}
		slog.Error("failed to uninstall plugin", "plugin_id", id, "purge", purge, "error", err)
		httpx.WriteError(w, http.StatusInternalServerError, "UNINSTALL_FAILED", "failed to uninstall plugin")
		return
	}
	httpx.WriteJSON(w, map[string]any{
		"id":          id,
		"uninstalled": true,
		"purged":      purge,
	})
}

func (h *Handler) handleBootstrapJS(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache, no-store, must-revalidate")
	w.Header().Set("X-Content-Type-Options", "nosniff")

	assets := h.manager.EnabledFrontendAssets()
	if len(assets) == 0 {
		_, _ = io.WriteString(w, "/* no active plugins */\n")
		return
	}

	type jsEntry struct {
		ID  string `json:"id"`
		CSS string `json:"css,omitempty"`
		JS  string `json:"js,omitempty"`
	}
	entries := make([]jsEntry, 0, len(assets))
	for _, a := range assets {
		entries = append(entries, jsEntry{
			ID:  a.ID,
			CSS: a.CSSURL,
			JS:  a.JSURL,
		})
	}
	payload, _ := json.Marshal(entries)

	var sb strings.Builder
	sb.WriteString("(function(){\n")
	sb.WriteString("  var plugins = ")
	sb.Write(payload)
	sb.WriteString(";\n")
	sb.WriteString("  var currentScript = document.currentScript;\n")
	sb.WriteString("  var nonce = currentScript && (currentScript.nonce || currentScript.getAttribute('nonce'));\n")
	sb.WriteString("  for (var i = 0; i < plugins.length; i++) {\n")
	sb.WriteString("    var p = plugins[i];\n")
	sb.WriteString("    if (p.css && !document.querySelector('link[data-s2p-plugin-css=\"' + p.id + '\"]')) {\n")
	sb.WriteString("      var link = document.createElement('link');\n")
	sb.WriteString("      link.rel = 'stylesheet';\n")
	sb.WriteString("      link.href = p.css;\n")
	sb.WriteString("      link.setAttribute('data-s2p-plugin-css', p.id);\n")
	sb.WriteString("      document.head.appendChild(link);\n")
	sb.WriteString("    }\n")
	sb.WriteString("    if (p.js && !document.querySelector('script[data-s2p-plugin-js=\"' + p.id + '\"]')) {\n")
	sb.WriteString("      var s = document.createElement('script');\n")
	sb.WriteString("      s.defer = true;\n")
	sb.WriteString("      s.src = p.js;\n")
	sb.WriteString("      s.setAttribute('data-s2p-plugin-js', p.id);\n")
	sb.WriteString("      if (nonce) { s.nonce = nonce; }\n")
	sb.WriteString("      document.body.appendChild(s);\n")
	sb.WriteString("    }\n")
	sb.WriteString("  }\n")
	sb.WriteString("})();\n")
	_, _ = io.WriteString(w, sb.String())
}

func (h *Handler) handleAsset(w http.ResponseWriter, r *http.Request) {
	pluginID := r.PathValue("id")
	relPath := r.PathValue("path")

	f, fi, baseName, err := h.manager.OpenEnabledAsset(pluginID, relPath)
	if err != nil {
		w.Header().Set("Cache-Control", "no-store")
		http.NotFound(w, r)
		return
	}
	defer f.Close()

	w.Header().Set("X-Content-Type-Options", "nosniff")
	if strings.TrimSpace(r.URL.Query().Get("v")) != "" {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		w.Header().Set("Cache-Control", "no-cache")
	}
	http.ServeContent(w, r, baseName, fi.ModTime(), f)
}

func serializeRecord(rec Record) map[string]any {
	return map[string]any{
		"id":                rec.ID,
		"name":              rec.Manifest.Name,
		"version":           rec.Manifest.Version,
		"description":       rec.Manifest.Description,
		"author":            rec.Manifest.Author,
		"status":            rec.Status,
		"checksum":          rec.Checksum,
		"installed_at":      rec.InstalledAt.UTC().Format(time.RFC3339),
		"updated_at":        rec.UpdatedAt.UTC().Format(time.RFC3339),
		"assets_url_prefix": fmt.Sprintf("/plugins/%s/assets/", rec.ID),
		"manifest":          rec.Manifest,
	}
}

func parseBoolQuery(v string) bool {
	v = strings.TrimSpace(strings.ToLower(v))
	b, err := strconv.ParseBool(v)
	return err == nil && b
}
