package alerting

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"

	"sub2api-plugin-host/internal/httpx"
	"sub2api-plugin-host/internal/telemetry"
)

// Handler exposes all 7 Admin HTTP endpoints under /api/plugins/account-quality/alerts/*.
type Handler struct {
	engine  *Engine
	plugins telemetry.EnabledChecker
}

// NewHandler creates the HTTP handler for proactive alerting endpoints.
func NewHandler(engine *Engine, plugins telemetry.EnabledChecker) *Handler {
	return &Handler{
		engine:  engine,
		plugins: plugins,
	}
}

func (h *Handler) enabled(fn http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if h.plugins == nil || !h.plugins.IsEnabled(telemetry.PluginIDAccountQuality) {
			httpx.WriteError(w, http.StatusNotFound, "PLUGIN_DISABLED", "plugin account-quality is not enabled")
			return
		}
		fn(w, r)
	})
}

// RegisterRoutes mounts the 7 alerting routes behind adminWrap + account-quality plugin enabled guard.
func (h *Handler) RegisterRoutes(mux *http.ServeMux, adminWrap func(http.Handler) http.Handler) {
	guard := func(fn http.HandlerFunc) http.Handler { return adminWrap(h.enabled(fn)) }
	mux.Handle("GET /api/plugins/account-quality/alerts/config", guard(h.handleGetConfig))
	mux.Handle("PUT /api/plugins/account-quality/alerts/config", guard(h.handlePutConfig))
	mux.Handle("POST /api/plugins/account-quality/alerts/channels", guard(h.handleCreateChannel))
	mux.Handle("PUT /api/plugins/account-quality/alerts/channels/{id}", guard(h.handleUpdateChannel))
	mux.Handle("DELETE /api/plugins/account-quality/alerts/channels/{id}", guard(h.handleDeleteChannel))
	mux.Handle("POST /api/plugins/account-quality/alerts/channels/{id}/test", guard(h.handleTestChannel))
	mux.Handle("GET /api/plugins/account-quality/alerts/history", guard(h.handleGetHistory))
}

func (h *Handler) handleGetConfig(w http.ResponseWriter, _ *http.Request) {
	httpx.WriteJSON(w, h.engine.GetConfig())
}

func (h *Handler) handlePutConfig(w http.ResponseWriter, r *http.Request) {
	body, err := readBoundedBody(w, r)
	if err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "INVALID_JSON", "request body too large or unreadable")
		return
	}

	var req PolicyUpdateRequest
	if err := decodeStrictJSON(body, &req); err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "INVALID_JSON", "invalid alert config payload")
		return
	}

	// Pointer fields distinguish an omitted setting from a numeric zero.
	// Explicit null must not silently succeed as a no-op update.
	type stormRule struct {
		Confirm json.RawMessage `json:"confirm_ticks"`
		Expire  json.RawMessage `json:"stale_expire_hours"`
	}
	storm := struct {
		Multiplier json.RawMessage       `json:"reminder_backoff_multiplier"`
		Maximum    json.RawMessage       `json:"max_reminders_per_incident"`
		Rules      map[string]*stormRule `json:"rules"`
	}{Rules: make(map[string]*stormRule)}
	if err := json.Unmarshal(body, &storm); err != nil || storm.Rules == nil || string(storm.Multiplier) == "null" || string(storm.Maximum) == "null" {
		httpx.WriteError(w, http.StatusBadRequest, "INVALID_ALERT_CONFIG", "alert storm thresholds cannot be null")
		return
	}
	for name, rule := range storm.Rules {
		if name != strings.TrimSpace(name) || rule == nil || bytes.Equal(bytes.TrimSpace(rule.Confirm), []byte("null")) || bytes.Equal(bytes.TrimSpace(rule.Expire), []byte("null")) {
			httpx.WriteError(w, http.StatusBadRequest, "INVALID_ALERT_CONFIG", "invalid rule name or null threshold")
			return
		}
	}
	if err := validateModelRuleJSON(body); err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "INVALID_ALERT_CONFIG", "model health rules and thresholds cannot be null")
		return
	}
	if values := r.Header.Values("If-Match"); len(values) > 0 {
		v, err := telemetry.ResolveExpectedConfigVersion(req.ExpectedPolicyVersion, "", values[0])
		if len(values) != 1 || values[0] == "" || err != nil || v == nil {
			httpx.WriteError(w, http.StatusBadRequest, "INVALID_ALERT_CONFIG", "invalid or inconsistent If-Match")
			return
		}
		req.ExpectedPolicyVersion = v
	}
	if len(req.SilencedUntilRaw) > 0 {
		req.SilencedUntilSet = true
		trimmed := bytes.TrimSpace(req.SilencedUntilRaw)
		if !bytes.Equal(trimmed, []byte("null")) {
			var s string
			if err := json.Unmarshal(trimmed, &s); err != nil {
				httpx.WriteError(w, http.StatusBadRequest, "INVALID_ALERT_CONFIG", "silenced_until must be RFC3339 string or null")
				return
			}
			req.SilencedUntil = &s
		}
	}

	resp, err := h.engine.UpdatePolicy(req)
	var conflict *PolicyVersionConflictError
	if errors.As(err, &conflict) {
		httpx.WriteErrorData(w, 409, "ALERT_POLICY_VERSION_CONFLICT", conflict.Error(), conflict)
		return
	}
	if err != nil {
		if errors.Is(err, ErrInvalidAlertConfig) || errors.Is(err, ErrInvalidArgument) {
			httpx.WriteError(w, http.StatusBadRequest, "INVALID_ALERT_CONFIG", err.Error())
			return
		}
		httpx.WriteError(w, http.StatusInternalServerError, "ALERT_CONFIG_SAVE_FAILED", "failed to save alert config")
		return
	}
	httpx.WriteJSON(w, resp)
}

func (h *Handler) handleCreateChannel(w http.ResponseWriter, r *http.Request) {
	body, err := readBoundedBody(w, r)
	if err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "INVALID_JSON", "request body too large or unreadable")
		return
	}
	var req ChannelUpsertRequest
	if err := decodeStrictJSON(body, &req); err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "INVALID_JSON", "invalid JSON request body")
		return
	}

	view, err := h.engine.CreateChannel(req)
	if err != nil {
		writeChannelError(w, err, "ALERT_CHANNEL_SAVE_FAILED")
		return
	}
	httpx.WriteJSONStatus(w, http.StatusCreated, view)
}

func (h *Handler) handleUpdateChannel(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		httpx.WriteError(w, http.StatusBadRequest, "INVALID_ARGUMENT", "channel id is required")
		return
	}
	body, err := readBoundedBody(w, r)
	if err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "INVALID_JSON", "request body too large or unreadable")
		return
	}
	var req ChannelUpsertRequest
	if err := decodeStrictJSON(body, &req); err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "INVALID_JSON", "invalid JSON request body")
		return
	}

	view, err := h.engine.UpdateChannel(id, req)
	if err != nil {
		writeChannelError(w, err, "ALERT_CHANNEL_SAVE_FAILED")
		return
	}
	httpx.WriteJSON(w, view)
}

func (h *Handler) handleDeleteChannel(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		httpx.WriteError(w, http.StatusBadRequest, "INVALID_ARGUMENT", "channel id is required")
		return
	}
	if err := h.engine.DeleteChannel(id); err != nil {
		if errors.Is(err, ErrChannelNotFound) {
			httpx.WriteError(w, http.StatusNotFound, "ALERT_CHANNEL_NOT_FOUND", err.Error())
			return
		}
		httpx.WriteError(w, http.StatusInternalServerError, "ALERT_CHANNEL_DELETE_FAILED", "failed to delete alert channel")
		return
	}
	httpx.WriteJSON(w, map[string]any{
		"id":      id,
		"deleted": true,
	})
}

func (h *Handler) handleTestChannel(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		httpx.WriteError(w, http.StatusBadRequest, "INVALID_ARGUMENT", "channel id is required")
		return
	}

	body, err := readBoundedBody(w, r)
	if err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "INVALID_JSON", "request body too large or unreadable")
		return
	}

	var override *ChannelUpsertRequest
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) > 0 {
		var parsed ChannelUpsertRequest
		if err := decodeStrictJSON(trimmed, &parsed); err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "INVALID_JSON", "invalid JSON request body")
			return
		}
		var rawObj map[string]json.RawMessage
		if json.Unmarshal(trimmed, &rawObj) == nil && len(rawObj) > 0 {
			override = &parsed
		}
	}

	res, err := h.engine.TestChannel(r.Context(), id, override)
	if err != nil {
		var rlErr *TestRateLimitError
		if errors.As(err, &rlErr) {
			w.Header().Set("Retry-After", strconv.Itoa(rlErr.RetryAfterSeconds))
			httpx.WriteErrorData(w, http.StatusTooManyRequests, "TEST_RATE_LIMITED", rlErr.Error(), map[string]any{
				"retry_after_seconds": rlErr.RetryAfterSeconds,
			})
			return
		}
		if errors.Is(err, ErrChannelNotFound) {
			httpx.WriteError(w, http.StatusNotFound, "ALERT_CHANNEL_NOT_FOUND", err.Error())
			return
		}
		if errors.Is(err, ErrInvalidArgument) {
			httpx.WriteError(w, http.StatusBadRequest, "INVALID_ARGUMENT", err.Error())
			return
		}
		if errors.Is(err, ErrSSRFBlocked) || errors.Is(err, ErrRedirectBlocked) {
			msg := res.ErrorMessage
			if msg == "" {
				msg = err.Error()
			}
			httpx.WriteErrorData(w, http.StatusBadRequest, "SSRF_BLOCKED", msg, map[string]any{
				"delivery_id":   res.DeliveryID,
				"channel_id":    res.ChannelID,
				"status":        StatusBlockedSSRF,
				"error_code":    "SSRF_BLOCKED",
				"error_message": msg,
			})
			return
		}
		if errors.Is(err, ErrDeliveryFailed) {
			httpx.WriteErrorData(w, http.StatusBadGateway, "ALERT_DELIVERY_FAILED", res.ErrorMessage, map[string]any{
				"delivery_id":      res.DeliveryID,
				"channel_id":       res.ChannelID,
				"status":           StatusFailed,
				"http_status":      res.HTTPStatus,
				"latency_ms":       res.LatencyMs,
				"error_code":       res.ErrorCode,
				"error_message":    res.ErrorMessage,
				"response_excerpt": res.ResponseExcerpt,
			})
			return
		}
		httpx.WriteError(w, http.StatusInternalServerError, "ALERT_DELIVERY_FAILED", "failed to execute channel test")
		return
	}
	httpx.WriteJSON(w, res)
}

func (h *Handler) handleGetHistory(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit := 50
	if raw := strings.TrimSpace(q.Get("limit")); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil || v < 1 || v > 200 {
			httpx.WriteError(w, http.StatusBadRequest, "INVALID_ARGUMENT", "limit must be an integer in [1, 200]")
			return
		}
		limit = v
	}
	offset := 0
	if raw := strings.TrimSpace(q.Get("offset")); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil || v < 0 {
			httpx.WriteError(w, http.StatusBadRequest, "INVALID_ARGUMENT", "offset must be a non-negative integer")
			return
		}
		offset = v
	}

	evType := strings.ToLower(strings.TrimSpace(q.Get("event_type")))
	if evType == "" {
		evType = "all"
	} else if evType != "all" && evType != "finops" && evType != "model_health" && !IsValidEventType(evType) {
		httpx.WriteError(w, http.StatusBadRequest, "INVALID_ARGUMENT", "invalid event_type filter")
		return
	}

	sev := strings.ToLower(strings.TrimSpace(q.Get("severity")))
	if sev == "" {
		sev = "all"
	} else if sev != "all" && !IsValidSeverity(sev) {
		httpx.WriteError(w, http.StatusBadRequest, "INVALID_ARGUMENT", "invalid severity filter")
		return
	}

	statusRaw := strings.ToLower(strings.TrimSpace(q.Get("status")))
	if statusRaw == "" {
		statusRaw = "all"
	}
	statuses, ok := parseHistoryStatusFilter(statusRaw)
	if !ok {
		httpx.WriteError(w, http.StatusBadRequest, "INVALID_ARGUMENT", "invalid status filter")
		return
	}

	resp, err := h.engine.ListHistory(HistoryFilter{
		Limit:     limit,
		Offset:    offset,
		EventType: evType,
		Statuses:  statuses,
		StatusRaw: statusRaw,
		ChannelID: strings.TrimSpace(q.Get("channel_id")),
		Severity:  sev,
	})
	if err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, "ALERT_HISTORY_READ_FAILED", "failed to load alert history")
		return
	}
	httpx.WriteJSON(w, resp)
}

func parseHistoryStatusFilter(raw string) ([]string, bool) {
	if raw == "" || raw == "all" {
		return nil, true
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		switch p {
		case "delivered":
			out = append(out, StatusSent)
		case "suppressed":
			out = append(out, StatusSuppressedCooldown, StatusSuppressedRateLimit, StatusSuppressedSilenced, StatusSuppressedQueueFull)
		default:
			if !IsValidHistoryStatus(p) {
				return nil, false
			}
			out = append(out, p)
		}
	}
	return out, true
}

func readBoundedBody(w http.ResponseWriter, r *http.Request) ([]byte, error) {
	if r.Body == nil {
		return nil, nil
	}
	r.Body = http.MaxBytesReader(w, r.Body, MaxRequestBodyBytes)
	data, err := io.ReadAll(r.Body)
	if err != nil {
		return nil, err
	}
	if len(data) > MaxRequestBodyBytes {
		return nil, errors.New("body exceeds 64KiB limit")
	}
	return data, nil
}

func decodeStrictJSON(body []byte, dst any) error {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 {
		return errors.New("empty JSON body")
	}
	if bytes.Equal(trimmed, []byte("null")) {
		return errors.New("JSON body must not be null")
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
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

func writeChannelError(w http.ResponseWriter, err error, internalReason string) {
	switch {
	case errors.Is(err, ErrChannelNotFound):
		httpx.WriteError(w, http.StatusNotFound, "ALERT_CHANNEL_NOT_FOUND", err.Error())
	case errors.Is(err, ErrChannelLimitReached):
		httpx.WriteError(w, http.StatusBadRequest, "ALERT_CHANNEL_LIMIT_EXCEEDED", err.Error())
	case errors.Is(err, ErrSSRFBlocked) || errors.Is(err, ErrRedirectBlocked):
		httpx.WriteError(w, http.StatusBadRequest, "SSRF_BLOCKED", err.Error())
	case errors.Is(err, ErrInvalidArgument):
		httpx.WriteError(w, http.StatusBadRequest, "INVALID_ARGUMENT", err.Error())
	default:
		httpx.WriteError(w, http.StatusInternalServerError, internalReason, "failed to save alert channel")
	}
}
