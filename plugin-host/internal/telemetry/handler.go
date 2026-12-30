package telemetry

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"sub2api-plugin-host/internal/httpx"
)

// EnabledChecker checks whether a plugin is currently enabled.
type EnabledChecker interface {
	IsEnabled(pluginID string) bool
}

// Handler serves /api/plugins/account-quality/* endpoints guarded by plugin enabled status.
type Handler struct {
	service *Service
	plugins EnabledChecker
}

// NewHandler creates the HTTP handler for the account-quality telemetry plugin.
func NewHandler(service *Service, plugins EnabledChecker) *Handler {
	return &Handler{
		service: service,
		plugins: plugins,
	}
}

func (h *Handler) enabled(fn http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if h.plugins == nil || !h.plugins.IsEnabled(PluginIDAccountQuality) {
			httpx.WriteError(w, http.StatusNotFound, "PLUGIN_DISABLED", "plugin account-quality is not enabled")
			return
		}
		fn(w, r)
	})
}

// RegisterRoutes mounts account-quality routes wrapped by both admin auth and enabled guard.
func (h *Handler) RegisterRoutes(mux *http.ServeMux, adminWrap func(http.Handler) http.Handler) {
	guard := func(fn http.HandlerFunc) http.Handler { return adminWrap(h.enabled(fn)) }
	mux.Handle("POST /api/plugins/account-quality/metrics/batch", guard(h.handleBatchMetrics))
	mux.Handle("GET /api/plugins/account-quality/accounts/{id}/detail", guard(h.handleAccountDetail))
	mux.Handle("GET /api/plugins/account-quality/config", guard(h.handleGetConfig))
	mux.Handle("PUT /api/plugins/account-quality/config", guard(h.handlePutConfig))
}

func (h *Handler) handleBatchMetrics(w http.ResponseWriter, r *http.Request) {
	var req BatchMetricsRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "INVALID_JSON", "invalid JSON request body")
		return
	}

	resp, err := h.service.GetBatchMetrics(r.Context(), req)
	if err != nil {
		if errors.Is(err, ErrInvalidArgument) {
			httpx.WriteError(w, http.StatusBadRequest, "INVALID_ARGUMENT", err.Error())
			return
		}
		httpx.WriteError(w, http.StatusInternalServerError, "TELEMETRY_QUERY_FAILED", err.Error())
		return
	}
	httpx.WriteJSON(w, resp)
}

func (h *Handler) handleAccountDetail(w http.ResponseWriter, r *http.Request) {
	idStr := r.PathValue("id")
	accountID, err := strconv.ParseInt(idStr, 10, 64)
	if err != nil || accountID <= 0 {
		httpx.WriteError(w, http.StatusBadRequest, "INVALID_ARGUMENT", "invalid account id")
		return
	}

	window := strings.TrimSpace(r.URL.Query().Get("window"))
	var includeRecovered *bool
	if raw := strings.TrimSpace(r.URL.Query().Get("include_recovered_failovers")); raw != "" {
		b, parseErr := strconv.ParseBool(raw)
		if parseErr != nil {
			httpx.WriteError(w, http.StatusBadRequest, "INVALID_ARGUMENT", "include_recovered_failovers must be a boolean")
			return
		}
		includeRecovered = &b
	}

	resp, err := h.service.GetAccountDetail(r.Context(), accountID, window, includeRecovered)
	if err != nil {
		switch {
		case errors.Is(err, ErrInvalidArgument):
			httpx.WriteError(w, http.StatusBadRequest, "INVALID_ARGUMENT", err.Error())
		case errors.Is(err, ErrAccountNotFound):
			httpx.WriteError(w, http.StatusNotFound, "ACCOUNT_NOT_FOUND", "account not found")
		default:
			httpx.WriteError(w, http.StatusInternalServerError, "TELEMETRY_QUERY_FAILED", err.Error())
		}
		return
	}
	httpx.WriteJSON(w, resp)
}

func (h *Handler) handleGetConfig(w http.ResponseWriter, r *http.Request) {
	httpx.WriteJSON(w, h.service.GetConfig())
}

func (h *Handler) handlePutConfig(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 256<<10)
	rawBody, readErr := io.ReadAll(r.Body)
	if readErr != nil {
		var maxErr *http.MaxBytesError
		if errors.As(readErr, &maxErr) {
			httpx.WriteError(w, http.StatusRequestEntityTooLarge, "REQUEST_BODY_TOO_LARGE", "request body exceeds 256KiB limit")
			return
		}
		httpx.WriteError(w, http.StatusBadRequest, "INVALID_JSON", "invalid JSON request body")
		return
	}
	actor := "unknown"
	switch {
	case r.Header.Get("X-Plugin-Ctl-Token") != "":
		actor = "ctl_token"
	case r.Header.Get("Authorization") != "":
		actor = "bearer"
	case r.Header.Get("X-Api-Key") != "":
		actor = "api_key"
	}
	saved, err := h.service.UpdateConfigJSONWithOptions(r.Context(), rawBody, UpdateConfigOptions{IfMatch: r.Header.Get("If-Match"), ActorAuthType: actor})
	if WriteConflict(w, err) {
		return
	}
	if err != nil {
		switch {
		case errors.Is(err, ErrInvalidJSON):
			httpx.WriteError(w, http.StatusBadRequest, "INVALID_JSON", "invalid JSON request body")
		case errors.Is(err, ErrInvalidArgument):
			httpx.WriteError(w, http.StatusBadRequest, "INVALID_CONFIG", err.Error())
		default:
			slog.Error("failed to save account-quality configuration", "error", err)
			httpx.WriteError(w, http.StatusInternalServerError, "CONFIG_SAVE_FAILED", "failed to save configuration")
		}
		return
	}
	httpx.WriteJSON(w, saved)
}
