package scoring

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"sub2api-plugin-host/internal/httpx"
	"sub2api-plugin-host/internal/telemetry"
)

const maxPinRequestBodyBytes = 16 << 10 // 16 KiB

// Handler exposes all dynamic scoring, curve preview, priority sync, daily evaluation,
// audit, and manual latency sample HTTP endpoints under /api/plugins/account-quality/*.
type Handler struct {
	Watchdog          *FinOpsWatchdog
	whatIfSlots       chan struct{}
	service           *Service
	plugins           telemetry.EnabledChecker
	interventionSlots chan struct{}
}

// NewHandler creates the HTTP handler for the scoring extension endpoints.
func NewHandler(svc *Service, plugins telemetry.EnabledChecker) *Handler {
	return &Handler{whatIfSlots: make(chan struct{}, 4),
		service: svc,
		plugins: plugins, interventionSlots: make(chan struct{}, 8),
	}
}

const groupPolicyPrefix = "/api/plugins/account-quality/scoring/group-policies/"

// GuardGroupPolicyPaths rejects malformed keys before ServeMux can redirect
// a literal dot segment to a different endpoint. Preserve auth and plugin checks.
func (h *Handler) GuardGroupPolicyPaths(next http.Handler, adminWrap func(http.Handler) http.Handler) http.Handler {
	invalid := adminWrap(h.enabled(func(w http.ResponseWriter, r *http.Request) {
		httpx.WriteError(w, 400, "INVALID_ARGUMENT", "invalid group key")
	}))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if key, ok := strings.CutPrefix(r.URL.Path, groupPolicyPrefix); ok && (r.Method == http.MethodPut || r.Method == http.MethodDelete) && !telemetry.ReCanonicalGroupKey.MatchString(key) {
			invalid.ServeHTTP(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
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

// RegisterRoutes mounts all scoring endpoints behind both adminWrap and strict fail-closed enabled guard.
func (h *Handler) RegisterRoutes(mux *http.ServeMux, adminWrap func(http.Handler) http.Handler) {
	guard := func(fn http.HandlerFunc) http.Handler {
		return adminWrap(h.enabled(fn))
	}

	mux.Handle("POST /api/plugins/account-quality/scoring/what-if", guard(h.handleWhatIf))
	mux.Handle("PUT "+groupPolicyPrefix+"{groupKey...}", guard(h.handleGroupPolicy))
	mux.Handle("DELETE "+groupPolicyPrefix+"{groupKey...}", guard(h.handleGroupPolicy))
	mux.Handle("GET /api/plugins/account-quality/scoring/overview", guard(h.handleOverview))
	mux.Handle("POST /api/plugins/account-quality/scoring/preview-curve", guard(h.handlePreviewCurve))
	mux.Handle("POST /api/plugins/account-quality/scheduling/apply", guard(h.handleApplyScheduling))
	mux.Handle("POST /api/plugins/account-quality/scheduling/rollback", guard(h.handleRollbackScheduling))
	mux.Handle("POST /api/plugins/account-quality/scheduling/intervene", guard(h.handleIntervene))
	mux.Handle("POST /api/plugins/account-quality/scheduling/pin", guard(h.handlePinAccount))
	mux.Handle("GET /api/plugins/account-quality/daily", guard(h.handleDailyReport))
	mux.Handle("GET /api/plugins/account-quality/daily/dates", guard(h.handleDailyDates))
	mux.Handle("GET /api/plugins/account-quality/period", guard(h.handlePeriodReport))
	mux.Handle("GET /api/plugins/account-quality/finops/watchdog", guard(h.handleWatchdog))
	mux.Handle("GET /api/plugins/account-quality/finops/export", guard(h.handleFinOpsExport))
	mux.Handle("GET /api/plugins/account-quality/accounts/{id}/causal-timeline", guard(h.handleAccountCausalTimeline))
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
		var guardErr *interventionError
		switch {
		case errors.As(err, &guardErr):
			httpx.WriteError(w, guardErr.status, guardErr.code, guardErr.msg)
		case errors.Is(err, errPluginDisabled):
			httpx.WriteError(w, 404, "PLUGIN_DISABLED", "插件已停用")
		case errors.Is(err, telemetry.ErrInvalidArgument):
			httpx.WriteError(w, http.StatusBadRequest, "INVALID_ARGUMENT", err.Error())
		case errors.Is(err, ErrAdminCredentialRequired):
			httpx.WriteError(w, http.StatusPreconditionFailed, "ADMIN_CREDENTIAL_REQUIRED",
				"live priority apply requires Sub2API admin Bearer token, x-api-key, or SUB2API_ADMIN_API_KEY")
		case errors.Is(err, ErrStateLoadDegraded):
			httpx.WriteError(w, http.StatusServiceUnavailable, "STATE_LOAD_DEGRADED",
				"scoring state is temporarily unreadable; live priority apply blocked to prevent state loss")
		case errors.Is(err, ErrPersistenceUnavailable):
			httpx.WriteError(w, http.StatusServiceUnavailable, "PERSISTENCE_UNAVAILABLE",
				"scoring persistence storage is unavailable; live priority apply blocked")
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
		var guardErr *interventionError
		switch {
		case errors.Is(err, ErrStorePurged):
			httpx.WriteError(w, 404, "PLUGIN_DISABLED", "插件已停用")
		case errors.As(err, &guardErr):
			httpx.WriteError(w, guardErr.status, guardErr.code, guardErr.msg)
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
		case errors.Is(err, ErrStateLoadDegraded):
			httpx.WriteError(w, http.StatusServiceUnavailable, "STATE_LOAD_DEGRADED",
				"scoring state is temporarily unreadable; live rollback blocked to prevent state loss")
		case errors.Is(err, ErrPersistenceUnavailable):
			httpx.WriteError(w, http.StatusServiceUnavailable, "PERSISTENCE_UNAVAILABLE",
				"scoring persistence storage is unavailable; live rollback blocked")
		case isUpstreamAuthError(err):
			httpx.WriteErrorData(w, http.StatusBadGateway, "UPSTREAM_AUTH_FAILED", err.Error(), resp)
		default:
			httpx.WriteError(w, http.StatusInternalServerError, "SCHEDULING_ROLLBACK_FAILED", err.Error())
		}
		return
	}
	httpx.WriteJSON(w, resp)
}

func (h *Handler) handlePinAccount(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxPinRequestBodyBytes)
	bodyBytes, err := io.ReadAll(r.Body)
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			httpx.WriteError(w, http.StatusRequestEntityTooLarge, "REQUEST_BODY_TOO_LARGE", "request body exceeds 16KiB limit")
			return
		}
		httpx.WriteError(w, http.StatusBadRequest, "READ_FAILED", "failed to read request body")
		return
	}

	var req SchedulingPinRequest
	if decErr := decodeStrictJSON(bodyBytes, &req); decErr != nil {
		httpx.WriteError(w, http.StatusBadRequest, "INVALID_JSON", "invalid JSON request body")
		return
	}

	forwarded := extractForwardedAuth(r)
	req.ExpectedConfigVersion, err = telemetry.ResolveExpectedConfigVersion(req.ExpectedConfigVersion, "", r.Header.Get("If-Match"))
	if err != nil {
		httpx.WriteError(w, 400, "INVALID_ARGUMENT", err.Error())
		return
	}
	resp, err := h.service.SetAccountPinned(r.Context(), req, forwarded)
	if telemetry.WriteConflict(w, err) {
		return
	}
	if err != nil {
		if errors.Is(err, telemetry.ErrInvalidArgument) {
			httpx.WriteError(w, http.StatusBadRequest, "INVALID_ARGUMENT", err.Error())
			return
		}
		slog.Error("failed to update pinned account", "account_id", req.AccountID, "error", err)
		httpx.WriteError(w, http.StatusInternalServerError, "PIN_UPDATE_FAILED", "failed to update pinned account")
		return
	}
	httpx.WriteJSON(w, resp)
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
	if raw := q.Get("limit"); q.Has("limit") {
		parsed, err := strconv.Atoi(raw)
		if err != nil || strings.HasPrefix(raw, "+") || len(q["limit"]) != 1 {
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
	case "", "all", "auto", "manual", "rollback", "pin", "intervention", "config_change":
	default:
		httpx.WriteError(w, http.StatusBadRequest, "INVALID_ARGUMENT", "trigger must be one of all, auto, manual, rollback, pin, intervention, config_change")
		return
	}

	var accountID *int64
	if q.Has("account_id") {
		id, err := strconv.ParseInt(q.Get("account_id"), 10, 64)
		if err != nil || id <= 0 || strings.HasPrefix(q.Get("account_id"), "+") || len(q["account_id"]) != 1 {
			httpx.WriteError(w, 400, "INVALID_ARGUMENT", "invalid account_id")
			return
		}
		accountID = &id
	}
	changesOnly := true
	if q.Has("changes_only") {
		v, e := strconv.ParseBool(q.Get("changes_only"))
		if e != nil || len(q["changes_only"]) != 1 {
			httpx.WriteError(w, 400, "INVALID_ARGUMENT", "invalid changes_only")
			return
		}
		changesOnly = v
	}
	tags := q.Get("guard_tag")
	if q.Has("guard_tag") {
		if len(q["guard_tag"]) != 1 || strings.Count(tags, ",") >= len(AllValidGuardTags) {
			httpx.WriteError(w, 400, "INVALID_ARGUMENT", "invalid guard_tag")
			return
		}
		parts := strings.Split(tags, ",")
		unique := parts[:0]
		seen := make(map[string]struct{}, len(parts))
		for _, tag := range parts {
			if _, ok := AllValidGuardTags[tag]; !ok {
				httpx.WriteError(w, 400, "INVALID_ARGUMENT", "invalid guard_tag")
				return
			}
			if _, ok := seen[tag]; !ok {
				seen[tag] = struct{}{}
				unique = append(unique, tag)
			}
		}
		tags = strings.Join(unique, ",")
	}
	res, err := h.service.ListAuditFiltered(AuditListOptions{ChangesOnly: changesOnly, GuardTag: tags, AccountID: accountID,
		Limit:   limit,
		Offset:  offset,
		Trigger: trigger,
	})
	if err != nil {
		slog.Error("failed to read priority audit", "error", err)
		httpx.WriteError(w, http.StatusInternalServerError, "AUDIT_READ_FAILED", "无法读取审计日志")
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
		case errors.Is(err, ErrUpstreamComplianceLocked):
			httpx.WriteError(w, http.StatusLocked, "ADMIN_COMPLIANCE_ACK_REQUIRED", "Sub2API 要求管理员先完成合规确认（HTTP 423），暂不可保存为自动调权 Admin API Key")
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
	if strings.TrimSpace(r.Header.Get("X-Plugin-Ctl-Token")) != "" {
		return ForwardedAuth{
			AuthType: "ctl_token",
		}
	}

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

func (h *Handler) handleIntervene(w http.ResponseWriter, r *http.Request) {
	// Bound simultaneous full-pool previews and queued live requests.
	select {
	case h.interventionSlots <- struct{}{}:
		defer func() { <-h.interventionSlots }()
	default:
		httpx.WriteError(w, 429, "INTERVENTION_BUSY", "处置请求过多，请稍后重试")
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 64<<10))
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		httpx.WriteError(w, 413, "REQUEST_BODY_TOO_LARGE", "request body exceeds 64KiB")
		return
	}
	var q AccountInterventionRequest
	if err != nil || decodeStrictJSON(body, &q) != nil {
		httpx.WriteError(w, 400, "INVALID_JSON", "invalid JSON request body")
		return
	}
	resp, err := h.service.InterveneAccount(r.Context(), q, extractForwardedAuth(r))
	if err != nil {
		var e *interventionError
		if errors.As(err, &e) {
			if resp != nil {
				resp.ErrorCode = e.code
				resp.ErrorMessage = e.msg
			}
			httpx.WriteErrorData(w, e.status, e.code, e.msg, resp)
		} else {
			httpx.WriteError(w, 500, "INTERVENTION_FAILED", "处置失败")
		}
		return
	}
	httpx.WriteJSON(w, resp)
}

func (h *Handler) handleWatchdog(w http.ResponseWriter, r *http.Request) {
	refresh := false
	if v, ok := r.URL.Query()["refresh"]; ok {
		if len(v) != 1 || v[0] != "1" && v[0] != "0" && v[0] != "true" && v[0] != "false" {
			httpx.WriteError(w, 400, "INVALID_ARGUMENT", "invalid refresh")
			return
		}
		refresh = v[0] == "1" || v[0] == "true"
	}
	if h.Watchdog == nil {
		httpx.WriteJSON(w, FinOpsWatchdogSnapshot{LastStatus: "disabled"})
		return
	}
	if refresh {
		httpx.WriteJSON(w, h.Watchdog.Refresh(r.Context()))
		return
	}
	httpx.WriteJSON(w, h.Watchdog.Snapshot())
}

func (h *Handler) handleAccountCausalTimeline(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	invalid := func() { httpx.WriteError(w, 400, "INVALID_ARGUMENT", "账号、时间窗口或条数无效") }
	raw := r.PathValue("id")
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id <= 0 || strings.HasPrefix(raw, "+") {
		invalid()
		return
	}
	limit := 20
	if q.Has("limit") {
		limit, err = strconv.Atoi(q.Get("limit"))
		if err != nil || limit < 1 || limit > 100 || strings.HasPrefix(q.Get("limit"), "+") || len(q["limit"]) != 1 {
			invalid()
			return
		}
	}
	window := "7d"
	if q.Has("window") {
		window = q.Get("window")
	}
	days := map[string]int{"24h": 1, "7d": 7, "30d": 30}[window]
	if days == 0 || len(q["window"]) > 1 {
		invalid()
		return
	}
	s := h.service
	now := s.NowUTC()
	out := AccountCausalTimelineResponse{AccountID: id, Window: window, Limit: limit, GeneratedAt: now.Format(time.RFC3339), Events: []CausalTimelineEvent{}}
	found := false
	if s.store != nil {
		found, err = s.store.readTimeline(&out, now.Add(-time.Duration(days)*24*time.Hour))
		if err != nil {
			httpx.WriteError(w, 500, "AUDIT_READ_FAILED", "无法读取审计日志")
			return
		}
	}
	overview, e := s.GetOverview(r.Context(), OverviewFilter{IncludeDisabled: true})
	if e == nil {
		out.BridgeStatus, out.BridgeDegraded = overview.BridgeStatus, overview.BridgeDegraded
		for _, a := range overview.Accounts {
			if a.AccountID == id {
				found = true
				out.AccountName, out.Platform = a.Name, a.Platform
				out.Current = a.Causal
				if out.Current == nil {
					out.Current = BuildCausalSnapshot(a, AccountScoringState{})
				}
				out.ProvenGoodMemory = a.ProvenGoodMemory
				break
			}
		}
	} else if !found {
		httpx.WriteError(w, 503, "SCORING_QUERY_FAILED", "实时评分暂不可用")
		return
	} else {
		out.BridgeStatus = s.ModelTearingBridgeDiagnostics().Status
		out.BridgeDegraded = out.BridgeStatus != "active" && out.BridgeStatus != "disabled"
	}
	if !found {
		httpx.WriteError(w, 404, "ACCOUNT_NOT_FOUND", "未找到账号")
		return
	}
	httpx.WriteJSON(w, out)
}
