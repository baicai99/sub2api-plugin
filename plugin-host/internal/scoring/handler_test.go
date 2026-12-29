package scoring

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"sub2api-plugin-host/internal/telemetry"
)

type stubEnabledChecker struct {
	enabled bool
}

func (s *stubEnabledChecker) IsEnabled(string) bool { return s.enabled }

func TestHandler_PluginDisabledGuardOnAllRoutes(t *testing.T) {
	svc, _, _, _, _ := newTestServiceHarness(t)
	checker := &stubEnabledChecker{enabled: false}
	h := NewHandler(svc, checker)

	mux := http.NewServeMux()
	h.RegisterRoutes(mux, func(next http.Handler) http.Handler { return next })

	endpoints := []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodGet, "/api/plugins/account-quality/scoring/overview", ""},
		{http.MethodPost, "/api/plugins/account-quality/scoring/preview-curve", `{}`},
		{http.MethodPost, "/api/plugins/account-quality/scheduling/apply", `{}`},
		{http.MethodPost, "/api/plugins/account-quality/scheduling/rollback", `{"run_id":"r1"}`},
		{http.MethodPost, "/api/plugins/account-quality/scheduling/pin", `{"account_id":101,"pinned":true}`},
		{http.MethodGet, "/api/plugins/account-quality/daily", ""},
		{http.MethodGet, "/api/plugins/account-quality/daily/dates", ""},
		{http.MethodGet, "/api/plugins/account-quality/period", ""},
		{http.MethodGet, "/api/plugins/account-quality/finops/export?scope=daily&format=csv", ""},
		{http.MethodGet, "/api/plugins/account-quality/scheduling/audit", ""},
		{http.MethodGet, "/api/plugins/account-quality/scheduling/admin-key", ""},
		{http.MethodPut, "/api/plugins/account-quality/scheduling/admin-key", `{"api_key":"test"}`},
		{http.MethodDelete, "/api/plugins/account-quality/scheduling/admin-key", ""},
		{http.MethodPost, "/api/plugins/account-quality/latency-samples", `{"samples":[]}`},
		{http.MethodGet, "/api/plugins/account-quality/latency-samples", ""},
	}

	for _, ep := range endpoints {
		req := httptest.NewRequest(ep.method, ep.path, bytes.NewBufferString(ep.body))
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("%s %s: expected 404 when disabled, got %d (%s)", ep.method, ep.path, rec.Code, rec.Body.String())
		}
		var env map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &env)
		if env["reason"] != "PLUGIN_DISABLED" {
			t.Fatalf("%s %s: expected reason PLUGIN_DISABLED, got %v", ep.method, ep.path, env["reason"])
		}
	}
}

func TestHandler_AllEndpointsHappyPathAndErrorMapping(t *testing.T) {
	svc, _, syncClient, _, _ := newTestServiceHarness(t)
	checker := &stubEnabledChecker{enabled: true}
	h := NewHandler(svc, checker)

	mux := http.NewServeMux()
	h.RegisterRoutes(mux, func(next http.Handler) http.Handler { return next })

	// 1. GET /scoring/overview
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/plugins/account-quality/scoring/overview?platform=anthropic", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /scoring/overview expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	// 2. POST /scoring/preview-curve (valid & invalid)
	validCurve, _ := json.Marshal(CurvePreviewRequest{
		Curve: telemetry.DefaultScoringConfig().Curve,
		Step:  5,
	})
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/plugins/account-quality/scoring/preview-curve", bytes.NewReader(validCurve)))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /scoring/preview-curve expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/plugins/account-quality/scoring/preview-curve", bytes.NewBufferString(`{"curve":{"type":"invalid"}}`)))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("POST /scoring/preview-curve invalid expected 400, got %d", rec.Code)
	}

	// 2b. POST /scoring/preview-curve with draft cache_rate dimension & custom thresholds (valid & invalid)
	validCacheDraftBody, _ := json.Marshal(CurvePreviewRequest{
		Curve: telemetry.DefaultScoringConfig().Curve,
		Step:  5,
		Dimensions: &telemetry.ScoringDimensionsCfg{
			CacheRate: telemetry.BoolPtr(true),
		},
		CacheRate: &telemetry.ScoringCacheRateCfg{
			GoodPct:        70.0,
			WarnPct:        30.0,
			MinInputTokens: 2048,
			MinRequests:    2,
		},
	})
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/plugins/account-quality/scoring/preview-curve", bytes.NewReader(validCacheDraftBody)))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /scoring/preview-curve draft cache_rate expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	invalidCacheDraftBody, _ := json.Marshal(CurvePreviewRequest{
		Curve: telemetry.DefaultScoringConfig().Curve,
		Dimensions: &telemetry.ScoringDimensionsCfg{
			CacheRate: telemetry.BoolPtr(true),
		},
		CacheRate: &telemetry.ScoringCacheRateCfg{
			GoodPct:        40.0,
			WarnPct:        40.0, // invalid: warn_pct >= good_pct
			MinInputTokens: 2048,
			MinRequests:    2,
		},
	})
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/plugins/account-quality/scoring/preview-curve", bytes.NewReader(invalidCacheDraftBody)))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("POST /scoring/preview-curve invalid draft cache_rate expected 400, got %d: %s", rec.Code, rec.Body.String())
	}
	var cacheErrEnv map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &cacheErrEnv)
	if cacheErrEnv["reason"] != "INVALID_ARGUMENT" {
		t.Fatalf("expected reason INVALID_ARGUMENT for invalid draft cache_rate, got %v", cacheErrEnv["reason"])
	}

	// 3. POST /scheduling/apply — empty body defaults dry_run=true -> 200
	req := httptest.NewRequest(http.MethodPost, "/api/plugins/account-quality/scheduling/apply", nil)
	req.Header.Set("Authorization", "Bearer my-admin-jwt")
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /scheduling/apply dry-run expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if syncClient.lastAuth.AuthType != "bearer" || syncClient.lastAuth.BearerToken != "my-admin-jwt" {
		t.Fatalf("expected forwarded bearer auth, got %+v", syncClient.lastAuth)
	}

	// 4. POST /scheduling/apply — dry_run=false without creds -> 412 ADMIN_CREDENTIAL_REQUIRED
	req = httptest.NewRequest(http.MethodPost, "/api/plugins/account-quality/scheduling/apply", bytes.NewBufferString(`{"dry_run":false}`))
	req.Header.Set("X-Plugin-Ctl-Token", "ctl-secret")
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusPreconditionFailed {
		t.Fatalf("expected 412 ADMIN_CREDENTIAL_REQUIRED, got %d: %s", rec.Code, rec.Body.String())
	}
	var env map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &env)
	if env["reason"] != "ADMIN_CREDENTIAL_REQUIRED" {
		t.Fatalf("expected reason ADMIN_CREDENTIAL_REQUIRED, got %v", env["reason"])
	}

	// 5. POST /scheduling/apply — ErrUpstreamAuthFailed -> 502 UPSTREAM_AUTH_FAILED
	syncClient.execErr = ErrUpstreamAuthFailed
	req = httptest.NewRequest(http.MethodPost, "/api/plugins/account-quality/scheduling/apply", bytes.NewBufferString(`{"dry_run":false}`))
	req.Header.Set("x-api-key", "bad-admin-key")
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("expected 502 UPSTREAM_AUTH_FAILED, got %d: %s", rec.Code, rec.Body.String())
	}
	env = map[string]any{}
	_ = json.Unmarshal(rec.Body.Bytes(), &env)
	if env["reason"] != "UPSTREAM_AUTH_FAILED" {
		t.Fatalf("expected reason UPSTREAM_AUTH_FAILED, got %v", env["reason"])
	}
	syncClient.execErr = nil

	// 6. GET /daily, GET /daily/dates & GET /period
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/plugins/account-quality/daily?date=2026-11-24&tz=Asia/Shanghai", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /daily expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/plugins/account-quality/daily/dates", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /daily/dates expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/plugins/account-quality/period?preset=7d&tz=Asia/Shanghai", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /period?preset=7d expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/plugins/account-quality/period?preset=custom&start_date=2026-11-24&end_date=2026-11-20", nil))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("GET /period invalid custom range expected 400, got %d: %s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/plugins/account-quality/period?preset=invalid", nil))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("GET /period invalid preset expected 400, got %d: %s", rec.Code, rec.Body.String())
	}

	// 7. GET /scheduling/audit
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/plugins/account-quality/scheduling/audit?limit=10", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /scheduling/audit expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	// 8. POST & GET /latency-samples
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(
		http.MethodPost,
		"/api/plugins/account-quality/latency-samples",
		bytes.NewBufferString(`{"samples":[{"account_id":101,"latency_ms":512,"status":"success","model":"claude-sonnet-4-5"}]}`),
	))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /latency-samples expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/plugins/account-quality/latency-samples?account_id=101", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /latency-samples expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestHandler_EngineV2OverviewAndPreviewCurve(t *testing.T) {
	svc, _, _, _, _ := newTestServiceHarness(t)
	checker := &stubEnabledChecker{enabled: true}
	h := NewHandler(svc, checker)

	mux := http.NewServeMux()
	h.RegisterRoutes(mux, func(next http.Handler) http.Handler { return next })

	// 1. GET /scoring/overview exposes algorithm_version=v2 and per-account health_state & assigned_tier
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/plugins/account-quality/scoring/overview", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /scoring/overview expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var ovEnv struct {
		Data ScoringOverviewResponse `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &ovEnv); err != nil {
		t.Fatalf("decode overview: %v", err)
	}
	if ovEnv.Data.AlgorithmVersion != telemetry.AlgorithmVersionV2 {
		t.Fatalf("expected algorithm_version=v2, got %q", ovEnv.Data.AlgorithmVersion)
	}
	if len(ovEnv.Data.Accounts) == 0 || ovEnv.Data.Accounts[0].AssignedTier == "" || ovEnv.Data.Accounts[0].HealthState == "" {
		t.Fatalf("expected v2 assigned_tier and health_state on overview items, got %+v", ovEnv.Data.Accounts)
	}

	// 2. POST /scoring/preview-curve with explicit v2 draft tier slots
	v2Draft := telemetry.DefaultScoringV2Cfg()
	v2Draft.Tiers.Primary = 2
	v2Draft.Tiers.Secondary = 15
	v2Body, _ := json.Marshal(CurvePreviewRequest{
		AlgorithmVersion: telemetry.AlgorithmVersionV2,
		V2:               &v2Draft,
		Step:             5,
	})
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/plugins/account-quality/scoring/preview-curve", bytes.NewReader(v2Body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /scoring/preview-curve v2 expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var pvEnv struct {
		Data CurvePreviewResponse `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &pvEnv); err != nil {
		t.Fatalf("decode v2 preview: %v", err)
	}
	if pvEnv.Data.AlgorithmVersion != telemetry.AlgorithmVersionV2 {
		t.Fatalf("expected preview algorithm_version=v2, got %q", pvEnv.Data.AlgorithmVersion)
	}
	if len(pvEnv.Data.SimulatedAccounts) == 0 || pvEnv.Data.SimulatedAccounts[0].AssignedTier == "" {
		t.Fatalf("expected simulated_accounts with assigned_tier, got %+v", pvEnv.Data.SimulatedAccounts)
	}

	// 3. POST /scoring/preview-curve with explicit v1 rollback preview
	v1Body, _ := json.Marshal(CurvePreviewRequest{
		AlgorithmVersion: telemetry.AlgorithmVersionV1,
		Curve:            telemetry.DefaultScoringConfig().Curve,
		Step:             5,
	})
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/plugins/account-quality/scoring/preview-curve", bytes.NewReader(v1Body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /scoring/preview-curve v1 expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var pv1Env struct {
		Data CurvePreviewResponse `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &pv1Env); err != nil {
		t.Fatalf("decode v1 preview: %v", err)
	}
	if pv1Env.Data.AlgorithmVersion != telemetry.AlgorithmVersionV1 {
		t.Fatalf("expected preview algorithm_version=v1, got %q", pv1Env.Data.AlgorithmVersion)
	}

	// 4. POST /scoring/preview-curve rejects non-monotonic v2 tiers with 400 INVALID_ARGUMENT
	badV2 := telemetry.DefaultScoringV2Cfg()
	badV2.Tiers.Primary = 50
	badV2.Tiers.Secondary = 10
	badV2Body, _ := json.Marshal(CurvePreviewRequest{
		AlgorithmVersion: telemetry.AlgorithmVersionV2,
		V2:               &badV2,
	})
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/plugins/account-quality/scoring/preview-curve", bytes.NewReader(badV2Body)))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("POST /scoring/preview-curve invalid v2 expected 400, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestHandler_RollbackSchedulingAndAuditFiltering(t *testing.T) {
	svc, _, syncClient, store, cfgStore := newTestServiceHarness(t)
	h := NewHandler(svc, &stubEnabledChecker{enabled: true})
	mux := http.NewServeMux()
	h.RegisterRoutes(mux, func(next http.Handler) http.Handler { return next })

	// Seed a live audit run (auto) and a dry-run audit run
	origTrue := true
	origFalse := false
	if err := store.AppendAudit(PriorityAuditRecord{
		RunID:      "apply-live-1",
		ExecutedAt: "2026-11-24T18:00:00Z",
		Trigger:    "auto",
		DryRun:     false,
		Reason:     "scheduled auto-apply",
		Summary:    PriorityAuditSummary{TotalEvaluated: 2, Eligible: 2, Applied: 2},
		Changes: []PriorityApplyChange{
			{
				AccountID: 101, AccountName: "claude-01",
				OldPriority: 1, NewPriority: 600, PriorityDelta: 599,
				OldSchedulable: &origTrue, NewSchedulable: &origFalse, SchedulableChanged: true,
				Status: "applied", Reason: "ttft_circuit_break_disabled", HTTPStatus: 200,
			},
			{
				AccountID: 102, AccountName: "openai-02",
				OldPriority: 50, NewPriority: 10, PriorityDelta: -40,
				Status: "applied", Reason: "score_promoted", HTTPStatus: 200,
			},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.AppendAudit(PriorityAuditRecord{
		RunID:      "apply-dry-1",
		ExecutedAt: "2026-11-24T18:01:00Z",
		Trigger:    "manual",
		DryRun:     true,
		Summary:    PriorityAuditSummary{TotalEvaluated: 1, Eligible: 1, DryRunPlanned: 1},
		Changes:    []PriorityApplyChange{{AccountID: 101, OldPriority: 1, NewPriority: 10, Status: "dry_run"}},
	}); err != nil {
		t.Fatal(err)
	}

	// Put scheduling into auto mode to verify rollback switches it back to dry_run.
	cfg := cfgStore.Get()
	cfg.Scoring.Scheduling.Mode = "auto"
	if err := cfgStore.Save(cfg); err != nil {
		t.Fatal(err)
	}

	// 1. Empty body -> 400
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/plugins/account-quality/scheduling/rollback", nil))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("empty body expected 400, got %d: %s", rec.Code, rec.Body.String())
	}

	// 2. Missing run_id -> 404 AUDIT_RUN_NOT_FOUND
	req := httptest.NewRequest(http.MethodPost, "/api/plugins/account-quality/scheduling/rollback", bytes.NewBufferString(`{"run_id":"nonexistent","dry_run":true}`))
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown run_id expected 404, got %d: %s", rec.Code, rec.Body.String())
	}

	// 3. Dry-run target run -> 400 INVALID_ARGUMENT
	req = httptest.NewRequest(http.MethodPost, "/api/plugins/account-quality/scheduling/rollback", bytes.NewBufferString(`{"run_id":"apply-dry-1","dry_run":true}`))
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("dry-run target expected 400, got %d: %s", rec.Code, rec.Body.String())
	}

	// 4. Live rollback without credentials -> 412 ADMIN_CREDENTIAL_REQUIRED
	req = httptest.NewRequest(http.MethodPost, "/api/plugins/account-quality/scheduling/rollback", bytes.NewBufferString(`{"run_id":"apply-live-1","dry_run":false}`))
	req.Header.Set("X-Plugin-Ctl-Token", "ctl-secret")
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusPreconditionFailed {
		t.Fatalf("live without creds expected 412, got %d: %s", rec.Code, rec.Body.String())
	}

	// 5. Omitted dry_run defaults to dry_run=true (fail-closed) and succeeds without write creds -> 200
	req = httptest.NewRequest(http.MethodPost, "/api/plugins/account-quality/scheduling/rollback", bytes.NewBufferString(`{"run_id":"apply-live-1"}`))
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("omitted dry_run preview expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var omitDryEnv struct {
		Data PriorityRollbackResponse `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &omitDryEnv); err != nil {
		t.Fatalf("decode omitted dry_run resp: %v", err)
	}
	if !omitDryEnv.Data.DryRun || omitDryEnv.Data.Summary.DryRunPlanned != 2 {
		t.Fatalf("omitted dry_run must default to dry_run=true preview, got %+v", omitDryEnv.Data)
	}

	// 6. Live rollback with Bearer auth -> 200, pauses auto mode, persists rollback audit
	req = httptest.NewRequest(http.MethodPost, "/api/plugins/account-quality/scheduling/rollback", bytes.NewBufferString(`{"run_id":"apply-live-1","dry_run":false,"reason":"false cb recovery"}`))
	req.Header.Set("Authorization", "Bearer admin-jwt")
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("live rollback expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var rbEnv struct {
		Data PriorityRollbackResponse `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &rbEnv); err != nil {
		t.Fatalf("decode rollback resp: %v", err)
	}
	if !rbEnv.Data.PausedAutoMode || rbEnv.Data.SchedulingModeAfter != "dry_run" || rbEnv.Data.RunID == "" {
		t.Fatalf("unexpected live rollback resp: %+v", rbEnv.Data)
	}

	// 6b. P1-2: Recursive rollback targeting the newly created trigger="rollback" batch -> 400 INVALID_ARGUMENT
	req = httptest.NewRequest(http.MethodPost, "/api/plugins/account-quality/scheduling/rollback", bytes.NewBufferString(`{"run_id":"`+rbEnv.Data.RunID+`","dry_run":false}`))
	req.Header.Set("Authorization", "Bearer admin-jwt")
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("recursive rollback of rollback batch expected 400, got %d: %s", rec.Code, rec.Body.String())
	}

	// 7. Repeat live rollback on same run_id -> 409 ALREADY_ROLLED_BACK with structured data
	req = httptest.NewRequest(http.MethodPost, "/api/plugins/account-quality/scheduling/rollback", bytes.NewBufferString(`{"run_id":"apply-live-1","dry_run":false}`))
	req.Header.Set("Authorization", "Bearer admin-jwt")
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusConflict {
		t.Fatalf("duplicate live rollback expected 409, got %d: %s", rec.Code, rec.Body.String())
	}
	var conflictEnv struct {
		Reason string                `json:"reason"`
		Data   RollbackConflictError `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &conflictEnv); err != nil {
		t.Fatalf("decode 409 conflict: %v", err)
	}
	if conflictEnv.Reason != "ALREADY_ROLLED_BACK" || len(conflictEnv.Data.ConflictingIDs) != 2 || conflictEnv.Data.RolledBackAccounts[101] != rbEnv.Data.RunID {
		t.Fatalf("unexpected 409 conflict payload: %+v", conflictEnv)
	}

	// 8. GET /scheduling/audit?trigger=auto verifies bidirectional rolled_back_by_run_id & pagination fields
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/plugins/account-quality/scheduling/audit?trigger=auto&limit=10&offset=0", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /scheduling/audit?trigger=auto expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var auditEnv struct {
		Data AuditListResult `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &auditEnv); err != nil {
		t.Fatalf("decode audit list: %v", err)
	}
	if auditEnv.Data.TotalAvailable != 1 || len(auditEnv.Data.Entries) != 1 || auditEnv.Data.Entries[0].RolledBackByRunID != rbEnv.Data.RunID || auditEnv.Data.Entries[0].RollbackStatus != "full" {
		t.Fatalf("unexpected filtered audit list: %+v", auditEnv.Data)
	}

	// 9. Invalid trigger -> 400
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/plugins/account-quality/scheduling/audit?trigger=invalid", nil))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid trigger expected 400, got %d", rec.Code)
	}

	// 10. Upstream 401 on live rollback -> 502 UPSTREAM_AUTH_FAILED
	if err := store.AppendAudit(PriorityAuditRecord{
		RunID:      "apply-live-2",
		ExecutedAt: "2026-11-24T18:10:00Z",
		Trigger:    "manual",
		DryRun:     false,
		Changes:    []PriorityApplyChange{{AccountID: 101, OldPriority: 10, NewPriority: 50, Status: "applied", HTTPStatus: 200}},
	}); err != nil {
		t.Fatal(err)
	}
	syncClient.execErr = &UpstreamAuthError{StatusCode: http.StatusUnauthorized}
	req = httptest.NewRequest(http.MethodPost, "/api/plugins/account-quality/scheduling/rollback", bytes.NewBufferString(`{"run_id":"apply-live-2","dry_run":false}`))
	req.Header.Set("x-api-key", "bad-key")
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("upstream 401 expected 502, got %d: %s", rec.Code, rec.Body.String())
	}
	syncClient.execErr = nil
}

func TestHandlePinAccount_StrictValidationAuthFailClosedAndCap500(t *testing.T) {
	svc, _, _, _, cfgStore := newTestServiceHarness(t)

	// 1. Fail-closed when plugins checker is nil -> 404 PLUGIN_DISABLED
	nilMux := http.NewServeMux()
	NewHandler(svc, nil).RegisterRoutes(nilMux, func(next http.Handler) http.Handler { return next })
	rec := httptest.NewRecorder()
	nilMux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/plugins/account-quality/scheduling/pin", strings.NewReader(`{"account_id":101,"pinned":true}`)))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected fail-closed 404 when plugins checker is nil, got %d (%s)", rec.Code, rec.Body.String())
	}
	var nilEnv map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &nilEnv)
	if nilEnv["reason"] != "PLUGIN_DISABLED" {
		t.Fatalf("expected reason PLUGIN_DISABLED for nil plugins, got %v", nilEnv["reason"])
	}

	// 2. Unauthenticated request blocked by adminWrap -> 401
	authMux := http.NewServeMux()
	NewHandler(svc, &stubEnabledChecker{enabled: true}).RegisterRoutes(authMux, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") == "" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			next.ServeHTTP(w, r)
		})
	})
	rec = httptest.NewRecorder()
	authMux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/plugins/account-quality/scheduling/pin", strings.NewReader(`{"account_id":101,"pinned":true}`)))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for unauthenticated pin request, got %d", rec.Code)
	}

	// 3. Wire enabled mux with telemetry invalidation observer
	var telemetryInvalidated atomic.Int64
	svc.SetOnPriorityApplied(func() { telemetryInvalidated.Add(1) })
	mux := http.NewServeMux()
	NewHandler(svc, &stubEnabledChecker{enabled: true}).RegisterRoutes(mux, func(next http.Handler) http.Handler { return next })

	postPin := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/plugins/account-quality/scheduling/pin", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer admin-jwt")
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		return w
	}

	// >16 KiB body -> 413 REQUEST_BODY_TOO_LARGE
	oversize := `{"account_id":101,"pinned":true,"reason":"` + strings.Repeat("a", 17<<10) + `"}`
	if w := postPin(oversize); w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413 for >16KiB pin body, got %d (%s)", w.Code, w.Body.String())
	} else {
		var env map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &env)
		if env["reason"] != "REQUEST_BODY_TOO_LARGE" {
			t.Fatalf("expected reason REQUEST_BODY_TOO_LARGE, got %v", env["reason"])
		}
	}

	// Strict JSON validation rejections -> 400 INVALID_JSON
	badJSONs := []string{
		``,
		`null`,
		`{"account_id":101,"pinned":true,"unknown_field":1}`,
		`{"account_id":101,"pinned":true}{}`,
	}
	for _, b := range badJSONs {
		w := postPin(b)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("body %q: expected 400, got %d (%s)", b, w.Code, w.Body.String())
		}
		var env map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &env)
		if env["reason"] != "INVALID_JSON" {
			t.Fatalf("body %q: expected reason INVALID_JSON, got %v", b, env["reason"])
		}
	}

	// Semantic validation rejections -> 400 INVALID_ARGUMENT
	badArgs := []string{
		`{"account_id":0,"pinned":true}`,
		`{"account_id":-5,"pinned":true}`,
		`{"account_id":101}`, // missing pinned pointer
		`{"account_id":101,"pinned":true,"reason":"` + strings.Repeat("中", 201) + `"}`,
	}
	for _, b := range badArgs {
		w := postPin(b)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("args %q: expected 400, got %d (%s)", b, w.Code, w.Body.String())
		}
		var env map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &env)
		if env["reason"] != "INVALID_ARGUMENT" {
			t.Fatalf("args %q: expected reason INVALID_ARGUMENT, got %v", b, env["reason"])
		}
	}

	// Warm overview cache first so we prove pin immediately invalidates scoring cache too
	cfg := cfgStore.Get()
	cfg.Scoring.Scheduling.Mode = "auto"
	if err := cfgStore.Save(cfg); err != nil {
		t.Fatal(err)
	}
	ovBefore, err := svc.GetOverview(context.Background(), OverviewFilter{})
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range ovBefore.Accounts {
		if a.AccountID == 101 && a.Pinned {
			t.Fatal("expected account 101 unpinned before pin call")
		}
	}

	// Valid Pin -> 200, changed=true, scheduling_mode preserved ("auto"), both caches invalidated
	w := postPin(`{"account_id":101,"pinned":true,"reason":"keep primary"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 on pin, got %d (%s)", w.Code, w.Body.String())
	}
	var pinEnv struct {
		Data SchedulingPinResponse `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &pinEnv); err != nil {
		t.Fatal(err)
	}
	if !pinEnv.Data.Pinned || !pinEnv.Data.Changed || pinEnv.Data.SchedulingMode != "auto" || pinEnv.Data.PinnedCount != 1 {
		t.Fatalf("unexpected pin response: %+v", pinEnv.Data)
	}
	if telemetryInvalidated.Load() != 1 {
		t.Fatalf("expected telemetry cache invalidated once, got %d", telemetryInvalidated.Load())
	}
	// Disk reload confirms persistence & mode preserved
	if err := cfgStore.Reload(); err != nil {
		t.Fatal(err)
	}
	reloaded := cfgStore.Get().EffectiveScoring().Scheduling
	if reloaded.Mode != "auto" || len(reloaded.PinnedAccountIDs) != 1 || reloaded.PinnedAccountIDs[0] != 101 {
		t.Fatalf("unexpected reloaded config after pin: %+v", reloaded)
	}
	// Overview immediately reflects pinned=true (cache was invalidated!)
	ovAfter, err := svc.GetOverview(context.Background(), OverviewFilter{})
	if err != nil {
		t.Fatal(err)
	}
	foundPinned := false
	for _, a := range ovAfter.Accounts {
		if a.AccountID == 101 && a.Pinned {
			foundPinned = true
		}
	}
	if !foundPinned {
		t.Fatal("expected /scoring/overview to immediately show account 101 pinned=true after cache invalidation")
	}

	// Unpin -> 200, changed=true, pinned_count=0
	w = postPin(`{"account_id":101,"pinned":false}`)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 on unpin, got %d (%s)", w.Code, w.Body.String())
	}
	pinEnv = struct {
		Data SchedulingPinResponse `json:"data"`
	}{}
	_ = json.Unmarshal(w.Body.Bytes(), &pinEnv)
	if pinEnv.Data.Pinned || !pinEnv.Data.Changed || pinEnv.Data.PinnedCount != 0 {
		t.Fatalf("unexpected unpin response: %+v", pinEnv.Data)
	}

	// 500 cap enforcement: prefill 1..500 -> adding 501 fails 400, idempotent re-pin of 500 succeeds 200 changed=false
	ids500 := make([]int64, telemetry.MaxPinnedAccountIDs)
	for i := 0; i < telemetry.MaxPinnedAccountIDs; i++ {
		ids500[i] = int64(i + 1)
	}
	if _, err := cfgStore.Update(func(c *telemetry.AccountQualityConfig) {
		sc := c.EffectiveScoring()
		sc.Scheduling.PinnedAccountIDs = ids500
		c.Scoring = &sc
	}); err != nil {
		t.Fatal(err)
	}
	if w := postPin(`{"account_id":501,"pinned":true}`); w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 when exceeding 500 pinned cap, got %d (%s)", w.Code, w.Body.String())
	} else {
		var env map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &env)
		if env["reason"] != "INVALID_ARGUMENT" {
			t.Fatalf("expected reason INVALID_ARGUMENT for 501st pin, got %v", env["reason"])
		}
	}
	w = postPin(`{"account_id":500,"pinned":true}`)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 for idempotent re-pin at cap 500, got %d (%s)", w.Code, w.Body.String())
	}
	pinEnv = struct {
		Data SchedulingPinResponse `json:"data"`
	}{}
	_ = json.Unmarshal(w.Body.Bytes(), &pinEnv)
	if pinEnv.Data.Changed || pinEnv.Data.PinnedCount != 500 {
		t.Fatalf("expected changed=false & pinned_count=500, got %+v", pinEnv.Data)
	}
}
