package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"sub2api-plugin-host/internal/config"
	"sub2api-plugin-host/internal/httpx"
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
}

// NewHandler creates the plugin HTTP handler.
func NewHandler(manager *Manager, db DBHealthChecker) *Handler {
	return &Handler{
		manager:   manager,
		db:        db,
		startedAt: time.Now().UTC(),
	}
}

// RegisterPublicRoutes registers unauthenticated public endpoints (/api/plugins/health, /plugins/*).
func (h *Handler) RegisterPublicRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/plugins/health", h.handleHealth)
	mux.HandleFunc("GET /plugins/bootstrap.js", h.handleBootstrapJS)
	mux.HandleFunc("GET /plugins/{id}/assets/{path...}", h.handleAsset)
}

// RegisterAdminRoutes registers admin-protected lifecycle routes.
func (h *Handler) RegisterAdminRoutes(mux *http.ServeMux, wrap func(http.Handler) http.Handler) {
	mux.Handle("GET /api/plugins", wrap(http.HandlerFunc(h.handleList)))
	mux.Handle("POST /api/plugins/install", wrap(http.HandlerFunc(h.handleInstall)))
	mux.Handle("POST /api/plugins/{id}/enable", wrap(http.HandlerFunc(h.handleEnable)))
	mux.Handle("POST /api/plugins/{id}/disable", wrap(http.HandlerFunc(h.handleDisable)))
	mux.Handle("DELETE /api/plugins/{id}", wrap(http.HandlerFunc(h.handleUninstall)))
}

func (h *Handler) handleHealth(w http.ResponseWriter, r *http.Request) {
	dbStatus := "ok"
	if h.db != nil {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if err := h.db.Ping(ctx); err != nil {
			dbStatus = "error"
		}
	} else {
		dbStatus = "disabled"
	}

	httpx.WriteJSON(w, map[string]any{
		"status":          "ok",
		"version":         config.HostVersion,
		"uptime_sec":      int64(time.Since(h.startedAt).Seconds()),
		"database":        dbStatus,
		"enabled_plugins": h.manager.EnabledIDs(),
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
		rec Record
		err error
	)

	switch {
	case strings.HasPrefix(ct, "multipart/form-data"):
		if err := r.ParseMultipartForm(maxArchiveBytes); err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "INVALID_MULTIPART", "failed to parse multipart upload: "+err.Error())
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
			httpx.WriteError(w, http.StatusBadRequest, "READ_FAILED", readErr.Error())
			return
		}
		if len(data) > maxArchiveBytes {
			httpx.WriteError(w, http.StatusRequestEntityTooLarge, "ARCHIVE_TOO_LARGE", "plugin archive exceeds 32MB limit")
			return
		}
		enable := enableQuery || parseBoolQuery(r.FormValue("enable"))
		rec, err = h.manager.InstallFromArchiveBytes(data, enable)

	case strings.HasPrefix(ct, "application/json") || ct == "":
		var payload struct {
			SourcePath string `json:"source_path"`
			SourceDir  string `json:"source_dir"`
			Enable     bool   `json:"enable"`
		}
		if decErr := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&payload); decErr != nil {
			httpx.WriteError(w, http.StatusBadRequest, "INVALID_JSON", "invalid JSON request body")
			return
		}
		src := strings.TrimSpace(payload.SourcePath)
		if src == "" {
			src = strings.TrimSpace(payload.SourceDir)
		}
		if src == "" {
			httpx.WriteError(w, http.StatusBadRequest, "INVALID_ARGUMENT", "source_path is required")
			return
		}
		rec, err = h.manager.InstallFromPath(src, payload.Enable || enableQuery)

	default:
		// Raw .tar.gz / .zip binary upload
		data, readErr := io.ReadAll(io.LimitReader(r.Body, maxArchiveBytes+1))
		if readErr != nil {
			httpx.WriteError(w, http.StatusBadRequest, "READ_FAILED", readErr.Error())
			return
		}
		if len(data) > maxArchiveBytes {
			httpx.WriteError(w, http.StatusRequestEntityTooLarge, "ARCHIVE_TOO_LARGE", "plugin archive exceeds 32MB limit")
			return
		}
		rec, err = h.manager.InstallFromArchiveBytes(data, enableQuery)
	}

	if err != nil {
		if errors.Is(err, ErrPluginInvalid) {
			httpx.WriteError(w, http.StatusBadRequest, "INVALID_PLUGIN", err.Error())
			return
		}
		httpx.WriteError(w, http.StatusInternalServerError, "INSTALL_FAILED", err.Error())
		return
	}

	httpx.WriteJSONStatus(w, http.StatusCreated, serializeRecord(rec))
}

func (h *Handler) handleEnable(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	rec, err := h.manager.Enable(id)
	if err != nil {
		if errors.Is(err, ErrPluginNotFound) {
			httpx.WriteError(w, http.StatusNotFound, "PLUGIN_NOT_FOUND", fmt.Sprintf("plugin %q is not installed", id))
			return
		}
		httpx.WriteError(w, http.StatusInternalServerError, "ENABLE_FAILED", err.Error())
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
		httpx.WriteError(w, http.StatusInternalServerError, "DISABLE_FAILED", err.Error())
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
		httpx.WriteError(w, http.StatusInternalServerError, "UNINSTALL_FAILED", err.Error())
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

	fullPath, err := h.manager.ResolveEnabledAsset(pluginID, relPath)
	if err != nil {
		w.Header().Set("Cache-Control", "no-store")
		http.NotFound(w, r)
		return
	}

	w.Header().Set("X-Content-Type-Options", "nosniff")
	if strings.TrimSpace(r.URL.Query().Get("v")) != "" {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		w.Header().Set("Cache-Control", "no-cache")
	}
	http.ServeFile(w, r, fullPath)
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
