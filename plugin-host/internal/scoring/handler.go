package scoring

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"

	"sub2api-plugin-host/internal/httpx"
	"sub2api-plugin-host/internal/telemetry"
)

// Handler exposes all dynamic scoring, curve preview, priority sync, daily evaluation,
// audit, and manual latency sample HTTP endpoints under /api/plugins/account-quality/*.
type Handler struct {
	service *Service
	plugins telemetry.EnabledChecker
}

// NewHandler creates the HTTP handler for the scoring extension endpoints.
func NewHandler(svc *Service, plugins telemetry.EnabledChecker) *Handler {
	return &Handler{
		service: svc,
		plugins: plugins,
	}
}

// RegisterRoutes mounts all 7 scoring endpoints behind both adminWrap and plugin enabled guard.
func (h *Handler) RegisterRoutes(mux *http.ServeMux, adminWrap func(http.Handler) http.Handler) {
	guard := func(fn http.HandlerFunc) http.Handler {
		return adminWrap(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if h.plugins != nil && !h.plugins.IsEnabled(telemetry.PluginIDAccountQuality) {
				httpx.WriteError(w, http.StatusNotFound, "PLUGIN_DISABLED", "plugin account-quality is not enabled")
				return
			}
			fn(w, r)
		}))
	}

	mux.Handle("GET /api/plugins/account-quality/scoring/overview", guard(h.handleOverview))
	mux.Handle("POST /api/plugins/account-quality/scoring/preview-curve", guard(h.handlePreviewCurve))
	mux.Handle("POST /api/plugins/account-quality/scheduling/apply", guard(h.handleApplyScheduling))
	mux.Handle("POST /api/plugins/account-quality/scheduling/rollback", guard(h.handleRollbackScheduling))
	mux.Handle("GET /api/plugins/account-quality/daily", guard(h.handleDailyReport))
	mux.Handle("GET /api/plugins/account-quality/daily/dates", guard(h.handleDailyDates))
	mux.Handle("GET /api/plugins/account-quality/period", guard(h.handlePeriodReport))
	mux.Handle("GET /api/plugins/account-quality/scheduling/audit", guard(h.handleSchedulingAudit))
	mux.Handle("GET /api/plugins/account-quality/scheduling/admin-key", guard(h.handleGetAdminKey))
	mux.Handle("PUT /api/plugins/account-quality/scheduling/admin-key", guard(h.handlePutAdminKey))
	mux.Handle("DELETE /api/plugins/account-quality/scheduling/admin-key", guard(h.handleDeleteAdminKey))
	mux.Handle("POST /api/plugins/account-quality/latency-samples", guard(h.handlePostLatencySamples))
	mux.Handle("GET /api/plugins/account-quality/latency-samples", guard(h.handleGetLatencySamples))
}

func (h *Handler) handleOverview(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	includeDisabled, err := parseOptionalBool(q.Get("include_disabled"))
	if err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "INVALID_ARGUMENT", "include_disabled must be a boolean")
		return
	}
	refresh, err := parseOptionalBool(q.Get("refresh"))
	if err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "INVALID_ARGUMENT", "refresh must be a boolean")
		return
	}

	resp, err := h.service.GetOverview(r.Context(), OverviewFilter{
		Platform:        strings.TrimSpace(q.Get("platform")),
		Status:          strings.TrimSpace(q.Get("status")),
		IncludeDisabled: includeDisabled,
		Refresh:         refresh,
	})
	if err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, "SCORING_QUERY_FAILED", err.Error())
		return
	}
	httpx.WriteJSON(w, resp)
}

func (h *Handler) handlePreviewCurve(w http.ResponseWriter, r *http.Request) {
	var req CurvePreviewRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 256<<10)).Decode(&req); err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "INVALID_JSON", "invalid JSON request body")
		return
	}

	resp, err := h.service.PreviewCurve(r.Context(), req)
	if err != nil {
		if errors.Is(err, telemetry.ErrInvalidArgument) {
			httpx.WriteError(w, http.StatusBadRequest, "INVALID_ARGUMENT", err.Error())
			return
		}
		httpx.WriteError(w, http.StatusInternalServerError, "CURVE_PREVIEW_FAILED", err.Error())
		return
	}
	httpx.WriteJSON(w, resp)
}

func (h *Handler) handleApplyScheduling(w http.ResponseWriter, r *http.Request) {
	var req PriorityApplyRequest
	bodyBytes, err := io.ReadAll(io.LimitReader(r.Body, 512<<10))
	if err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "READ_FAILED", "failed to read request body")
		return
	}
	if len(strings.TrimSpace(string(bodyBytes))) > 0 {
		if err := json.Unmarshal(bodyBytes, &req); err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "INVALID_JSON", "invalid JSON request body")
			return
		}
	}

	forwarded := extractForwardedAuth(r)
	rec, err := h.service.ApplyScheduling(r.Context(), req, forwarded, "manual")
	if err != nil {
		switch {
		case errors.Is(err, telemetry.ErrInvalidArgument):
			httpx.WriteError(w, http.StatusBadRequest, "INVALID_ARGUMENT", err.Error())
		case errors.Is(err, ErrAdminCredentialRequired):
			httpx.WriteError(w, http.StatusPreconditionFailed, "ADMIN_CREDENTIAL_REQUIRED",
				"live priority apply requires Sub2API admin Bearer token, x-api-key, or SUB2API_ADMIN_API_KEY")
		case isUpstreamAuthError(err):
			httpx.WriteError(w, http.StatusBadGateway, "UPSTREAM_AUTH_FAILED", err.Error())
		default:
			httpx.WriteError(w, http.StatusInternalServerError, "SCHEDULING_APPLY_FAILED", err.Error())
		}
		return
	}
	httpx.WriteJSON(w, rec)
}

func (h *Handler) handleRollbackScheduling(w http.ResponseWriter, r *http.Request) {
	var req PriorityRollbackRequest
	bodyBytes, err := io.ReadAll(io.LimitReader(r.Body, 512<<10))
	if err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "READ_FAILED", "failed to read request body")
		return
	}
	if len(strings.TrimSpace(string(bodyBytes))) == 0 {
		httpx.WriteError(w, http.StatusBadRequest, "INVALID_ARGUMENT", "request body with run_id is required")
		return
	}
	if err := json.Unmarshal(bodyBytes, &req); err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "INVALID_JSON", "invalid JSON request body")
		return
	}

	forwarded := extractForwardedAuth(r)
	resp, err := h.service.RollbackScheduling(r.Context(), req, forwarded)
	if err != nil {
		var conflictErr *RollbackConflictError
		switch {
		case errors.Is(err, telemetry.ErrInvalidArgument):
			httpx.WriteError(w, http.StatusBadRequest, "INVALID_ARGUMENT", err.Error())
		case errors.Is(err, ErrAuditRunNotFound):
			httpx.WriteError(w, http.StatusNotFound, "AUDIT_RUN_NOT_FOUND", err.Error())
		case errors.As(err, &conflictErr):
			httpx.WriteErrorData(w, http.StatusConflict, "ALREADY_ROLLED_BACK", conflictErr.Error(), conflictErr)
		case errors.Is(err, ErrRollbackConflict):
			httpx.WriteError(w, http.StatusConflict, "ALREADY_ROLLED_BACK", err.Error())
		case errors.Is(err, ErrAdminCredentialRequired):
			httpx.WriteError(w, http.StatusPreconditionFailed, "ADMIN_CREDENTIAL_REQUIRED",
				"live priority rollback requires Sub2API admin Bearer token, x-api-key, or SUB2API_ADMIN_API_KEY")
		case isUpstreamAuthError(err):
			httpx.WriteErrorData(w, http.StatusBadGateway, "UPSTREAM_AUTH_FAILED", err.Error(), resp)
		default:
			httpx.WriteError(w, http.StatusInternalServerError, "SCHEDULING_ROLLBACK_FAILED", err.Error())
		}
		return
	}
	httpx.WriteJSON(w, resp)
}

func (h *Handler) handleDailyReport(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	refresh, err := parseOptionalBool(q.Get("refresh"))
	if err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "INVALID_ARGUMENT", "refresh must be a boolean")
		return
	}

	rep, err := h.service.GetDailyReport(r.Context(), q.Get("date"), q.Get("tz"), refresh)
	if err != nil {
		if errors.Is(err, telemetry.ErrInvalidArgument) || errors.Is(err, ErrInvalidDate) {
			httpx.WriteError(w, http.StatusBadRequest, "INVALID_ARGUMENT", err.Error())
			return
		}
		httpx.WriteError(w, http.StatusInternalServerError, "DAILY_REPORT_FAILED", err.Error())
		return
	}
	httpx.WriteJSON(w, rep)
}

func (h *Handler) handleDailyDates(w http.ResponseWriter, r *http.Request) {
	dates, err := h.service.ListDailyDates()
	if err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, "DAILY_DATES_FAILED", err.Error())
		return
	}
	if dates == nil {
		dates = []DailyDateIndexItem{}
	}
	httpx.WriteJSON(w, map[string]any{
		"dates": dates,
	})
}

func (h *Handler) handlePeriodReport(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	refresh, err := parseOptionalBool(q.Get("refresh"))
	if err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "INVALID_ARGUMENT", "refresh must be a boolean")
		return
	}

	rep, err := h.service.GetPeriodReport(
		r.Context(),
		q.Get("preset"),
		q.Get("start_date"),
		q.Get("end_date"),
		q.Get("tz"),
		refresh,
	)
	if err != nil {
		if errors.Is(err, telemetry.ErrInvalidArgument) || errors.Is(err, ErrInvalidDate) {
			httpx.WriteError(w, http.StatusBadRequest, "INVALID_ARGUMENT", err.Error())
			return
		}
		httpx.WriteError(w, http.StatusInternalServerError, "PERIOD_REPORT_FAILED", err.Error())
		return
	}
	httpx.WriteJSON(w, rep)
}

func (h *Handler) handleSchedulingAudit(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit := 50
	if raw := strings.TrimSpace(q.Get("limit")); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "INVALID_ARGUMENT", "limit must be an integer")
			return
		}
		limit = parsed
	}
	if limit < 1 {
		limit = 1
	}
	if limit > 200 {
		limit = 200
	}

	offset := 0
	if raw := strings.TrimSpace(q.Get("offset")); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 0 {
			httpx.WriteError(w, http.StatusBadRequest, "INVALID_ARGUMENT", "offset must be a non-negative integer")
			return
		}
		offset = parsed
	}

	trigger := strings.ToLower(strings.TrimSpace(q.Get("trigger")))
	switch trigger {
	case "", "all", "auto", "manual", "rollback":
	default:
		httpx.WriteError(w, http.StatusBadRequest, "INVALID_ARGUMENT", "trigger must be one of all, auto, manual, rollback")
		return
	}

	res, err := h.service.ListAuditFiltered(AuditListOptions{
		Limit:   limit,
		Offset:  offset,
		Trigger: trigger,
	})
	if err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, "AUDIT_READ_FAILED", err.Error())
		return
	}
	if res.Entries == nil {
		res.Entries = []PriorityAuditRecord{}
	}
	httpx.WriteJSON(w, res)
}

func (h *Handler) handleGetAdminKey(w http.ResponseWriter, _ *http.Request) {
	httpx.WriteJSON(w, h.service.GetAdminKeyStatus())
}

func (h *Handler) handlePutAdminKey(w http.ResponseWriter, r *http.Request) {
	var req AdminKeyUpdateRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 16<<10)).Decode(&req); err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "INVALID_JSON", "invalid JSON request body")
		return
	}
	verify := true
	if req.Verify != nil {
		verify = *req.Verify
	}
	status, err := h.service.SetAdminAPIKey(r.Context(), req.APIKey, verify)
	if err != nil {
		switch {
		case errors.Is(err, telemetry.ErrInvalidArgument):
			httpx.WriteError(w, http.StatusBadRequest, "INVALID_ARGUMENT", err.Error())
		case errors.Is(err, ErrUpstreamAuthFailed):
			httpx.WriteError(w, http.StatusBadRequest, "INVALID_ADMIN_KEY", "Sub2API 拒绝了该 Admin API Key（请确认 Key 正确且具备管理员权限）")
		case errors.Is(err, ErrUpstreamUnreachable):
			httpx.WriteError(w, http.StatusBadGateway, "UPSTREAM_UNREACHABLE", "无法连接 Sub2API 校验该 Admin API Key")
		default:
			httpx.WriteError(w, http.StatusInternalServerError, "ADMIN_KEY_SAVE_FAILED", err.Error())
		}
		return
	}
	httpx.WriteJSON(w, status)
}

func (h *Handler) handleDeleteAdminKey(w http.ResponseWriter, _ *http.Request) {
	status, err := h.service.ClearAdminAPIKey()
	if err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, "ADMIN_KEY_CLEAR_FAILED", err.Error())
		return
	}
	httpx.WriteJSON(w, status)
}

func (h *Handler) handlePostLatencySamples(w http.ResponseWriter, r *http.Request) {
	var payload struct {
		Samples []ManualLatencySample `json:"samples"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&payload); err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "INVALID_JSON", "invalid JSON request body")
		return
	}

	accepted, err := h.service.AddLatencySamples(payload.Samples)
	if err != nil {
		if errors.Is(err, telemetry.ErrInvalidArgument) {
			httpx.WriteError(w, http.StatusBadRequest, "INVALID_ARGUMENT", err.Error())
			return
		}
		httpx.WriteError(w, http.StatusInternalServerError, "LATENCY_SAMPLE_SAVE_FAILED", err.Error())
		return
	}
	httpx.WriteJSON(w, map[string]any{
		"accepted": accepted,
		"received": len(payload.Samples),
	})
}

func (h *Handler) handleGetLatencySamples(w http.ResponseWriter, r *http.Request) {
	var accountID int64
	if raw := strings.TrimSpace(r.URL.Query().Get("account_id")); raw != "" {
		parsed, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || parsed <= 0 {
			httpx.WriteError(w, http.StatusBadRequest, "INVALID_ARGUMENT", "account_id must be a positive integer")
			return
		}
		accountID = parsed
	}

	summary, err := h.service.GetLatencySamples(accountID)
	if err != nil {
		if errors.Is(err, telemetry.ErrInvalidArgument) {
			httpx.WriteError(w, http.StatusBadRequest, "INVALID_ARGUMENT", err.Error())
			return
		}
		httpx.WriteError(w, http.StatusInternalServerError, "LATENCY_SAMPLE_READ_FAILED", err.Error())
		return
	}
	httpx.WriteJSON(w, summary)
}

func extractForwardedAuth(r *http.Request) ForwardedAuth {
	if authHeader := strings.TrimSpace(r.Header.Get("Authorization")); authHeader != "" {
		if len(authHeader) > 7 && strings.EqualFold(authHeader[:7], "Bearer ") {
			if tok := strings.TrimSpace(authHeader[7:]); tok != "" {
				return ForwardedAuth{
					AuthType:    "bearer",
					BearerToken: tok,
				}
			}
		}
	}
	if apiKey := strings.TrimSpace(r.Header.Get("x-api-key")); apiKey != "" {
		return ForwardedAuth{
			AuthType: "api_key",
			APIKey:   apiKey,
		}
	}
	if strings.TrimSpace(r.Header.Get("X-Plugin-Ctl-Token")) != "" {
		return ForwardedAuth{
			AuthType: "ctl_token",
		}
	}
	return ForwardedAuth{}
}

func parseOptionalBool(raw string) (bool, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return false, nil
	}
	return strconv.ParseBool(raw)
}

func isUpstreamAuthError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, ErrUpstreamAuthFailed) {
		return true
	}
	var statusErr interface{ HTTPStatusCode() int }
	if errors.As(err, &statusErr) {
		return isFatalUpstreamAuthStatus(statusErr.HTTPStatusCode())
	}
	return false
}
