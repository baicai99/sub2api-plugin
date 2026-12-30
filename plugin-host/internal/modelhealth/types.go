// Package modelhealth implements read-only per-account, per-model diagnostics.
package modelhealth

import "sub2api-plugin-host/internal/scoring"

type ModelMatrixResponse struct {
	Window            string              `json:"window"`
	WindowStart       string              `json:"window_start"`
	WindowEnd         string              `json:"window_end"`
	GeneratedAt       string              `json:"generated_at"`
	IncludeRecovered  bool                `json:"include_recovered"`
	CacheHit          bool                `json:"cache_hit"`
	Throttled         bool                `json:"throttled,omitempty"`
	RetryAfterSeconds int                 `json:"retry_after_seconds,omitempty"`
	ConfigVersion     int64               `json:"config_version"`
	Filters           ModelMatrixFilters  `json:"filters"`
	Summary           ModelMatrixSummary  `json:"summary"`
	Models            []ModelAggregateRow `json:"models"`
	Cells             []AccountModelCell  `json:"cells"`
}

type ModelMatrixFilters struct {
	GroupKey      string `json:"group_key"`
	Platform      string `json:"platform"`
	Model         string `json:"model"`
	AccountID     *int64 `json:"account_id,omitempty"`
	OnlyAnomalies bool   `json:"only_anomalies"`
}

type ModelMatrixSummary struct {
	TotalModels          int      `json:"total_models"`
	TotalAccounts        int      `json:"total_accounts"`
	TotalCells           int      `json:"total_cells"`
	ReturnedCells        int      `json:"returned_cells"`
	MaxCells             int      `json:"max_cells"` // 1000
	Truncated            bool     `json:"truncated"`
	CriticalCells        int      `json:"critical_cells"`
	DegradedCells        int      `json:"degraded_cells"`
	LowSampleCells       int      `json:"low_sample_cells"`
	TearingAccounts      int      `json:"tearing_accounts"`
	TearingCells         int      `json:"tearing_cells"`
	SilentFailoverCells  int      `json:"silent_failover_cells"`
	MarginInversionCells int      `json:"margin_inversion_cells"`
	ProbeCoveragePct     *float64 `json:"probe_coverage_pct"`    // null when empty/unavailable
	UncoveredRevenuePct  *float64 `json:"uncovered_revenue_pct"` // null when coverage_basis!="revenue"
	UncoveredRequestPct  *float64 `json:"uncovered_request_pct"` // null when no requests
	CoverageBasis        string   `json:"coverage_basis"`        // "revenue"|"requests"|"none"
	ZombiePlanCount      int      `json:"zombie_plan_count"`
	ZombieFail24hTotal   int64    `json:"zombie_fail_24h_total"`
	OpsAvailable         bool     `json:"ops_available"`
	ProbesAvailable      bool     `json:"probes_available"`
	FinOpsCapability     string   `json:"finops_capability"` // "full"|"actual_only"|"unavailable"
	Warnings             []string `json:"warnings"`
}

type ModelAggregateRow struct {
	Model                  string            `json:"model"`
	Platforms              []string          `json:"platforms"`
	AccountCount           int               `json:"account_count"`
	AnomalyAccountCount    int               `json:"anomaly_account_count"`
	CriticalAccountCount   int               `json:"critical_account_count"`
	TearingAccountCount    int               `json:"tearing_account_count"`
	TotalRequests          int64             `json:"total_requests"`
	SuccessCount           int64             `json:"success_count"`
	VisibleErrorCount      int64             `json:"visible_error_count"`
	RecoveredErrorCount    int64             `json:"recovered_error_count"`
	ExemptErrorCount       int64             `json:"exempt_error_count"`
	ErrorRatePct           *float64          `json:"error_rate_pct"`
	VisibleErrorRatePct    *float64          `json:"visible_error_rate_pct"`
	TTFTSampleCount        int64             `json:"ttft_sample_count"`
	TTFTAvgMs              *int              `json:"ttft_avg_ms"`
	TTFTP50Ms              *int              `json:"ttft_p50_ms"`
	TTFTP95Ms              *int              `json:"ttft_p95_ms"`
	TPSEffective           *float64          `json:"tps_effective"`
	CacheHitRatePct        *float64          `json:"cache_hit_rate_pct"`
	CacheEligibleRequests  int64             `json:"cache_eligible_requests"`
	LargeColdStartRequests int64             `json:"large_cold_start_requests"`
	ActualCost             *scoring.MicroUSD `json:"actual_cost"`
	AccountCost            *scoring.MicroUSD `json:"account_cost"`
	GrossMargin            *scoring.MicroUSD `json:"gross_margin"`
	GrossMarginPct         *float64          `json:"gross_margin_pct"`
	RevenueSharePct        *float64          `json:"revenue_share_pct"`
	RequestSharePct        *float64          `json:"request_share_pct"`
	ProbeCoverageStatus    string            `json:"probe_coverage_status"` // "covered_ok"|"covered_failing"|"has_zombie"|"uncovered"|"unavailable"
	ProbeCoveredAccounts   int               `json:"probe_covered_accounts"`
	ProbeZombiePlans       int               `json:"probe_zombie_plans"`
}

type AccountModelCell struct {
	AccountID                int64             `json:"account_id"`
	AccountName              string            `json:"account_name"`
	Platform                 string            `json:"platform"`
	AccountType              string            `json:"account_type"`
	Status                   string            `json:"status"`
	Priority                 int               `json:"priority"`
	Schedulable              bool              `json:"schedulable"`
	GroupIDs                 []int64           `json:"group_ids"`
	GroupKeys                []string          `json:"group_keys"`
	GroupNames               []string          `json:"group_names"`
	Model                    string            `json:"model"`
	CellStatus               string            `json:"cell_status"` // "critical"|"degraded"|"healthy"|"low_sample"
	Flags                    []string          `json:"flags"`       // tearing_error|tearing_latency|silent_failover_hotspot|model_margin_inversion
	TotalRequests            int64             `json:"total_requests"`
	SuccessCount             int64             `json:"success_count"`
	VisibleErrorCount        int64             `json:"visible_error_count"`
	RecoveredErrorCount      int64             `json:"recovered_error_count"`
	ExemptErrorCount         int64             `json:"exempt_error_count"`
	ErrorRatePct             *float64          `json:"error_rate_pct"`
	VisibleErrorRatePct      *float64          `json:"visible_error_rate_pct"`
	SilentFailoverRatePct    *float64          `json:"silent_failover_rate_pct"`
	TopErrorStatus           *int              `json:"top_error_status"`
	TopErrorType             string            `json:"top_error_type,omitempty"`
	LatestErrorSummary       string            `json:"latest_error_summary,omitempty"` // redact.SanitizeText <=200 runes
	TTFTSampleCount          int64             `json:"ttft_sample_count"`
	TTFTAvgMs                *int              `json:"ttft_avg_ms"`
	TTFTP50Ms                *int              `json:"ttft_p50_ms"`
	TTFTP95Ms                *int              `json:"ttft_p95_ms"`
	TPSSampleCount           int64             `json:"tps_sample_count"`
	TPSEffective             *float64          `json:"tps_effective"`
	TPSSource                string            `json:"tps_source,omitempty"`
	CacheHitRatePct          *float64          `json:"cache_hit_rate_pct"`
	CacheEligibleRequests    int64             `json:"cache_eligible_requests"`
	CacheEligibleInputTokens int64             `json:"cache_eligible_input_tokens"`
	LargeColdStartRequests   int64             `json:"large_cold_start_requests"`
	SiblingBestModel         string            `json:"sibling_best_model,omitempty"`
	SiblingBestErrorRatePct  *float64          `json:"sibling_best_error_rate_pct,omitempty"`
	TearingErrorGapPP        *float64          `json:"tearing_error_gap_pp,omitempty"`
	SiblingBestTTFTP95Ms     *int              `json:"sibling_best_ttft_p95_ms,omitempty"`
	TearingTTFTRatio         *float64          `json:"tearing_ttft_ratio,omitempty"`
	ModelPoolTTFTP50Ms       *int              `json:"model_pool_ttft_p50_ms,omitempty"`
	ActualCost               *scoring.MicroUSD `json:"actual_cost"`
	AccountCost              *scoring.MicroUSD `json:"account_cost"`
	GrossMargin              *scoring.MicroUSD `json:"gross_margin"`
	GrossMarginPct           *float64          `json:"gross_margin_pct"`
	Probe                    CellProbeSummary  `json:"probe"`
}

type CellProbeSummary struct {
	Status              string  `json:"status"` // "covered_ok"|"covered_failing"|"zombie"|"uncovered"|"disabled"|"unavailable"
	PlanID              *int64  `json:"plan_id,omitempty"`
	Enabled             *bool   `json:"enabled,omitempty"`
	CronExpression      string  `json:"cron_expression,omitempty"`
	ConsecutiveFailures int     `json:"consecutive_failures"`
	Total24h            int64   `json:"total_24h"`
	Success24h          int64   `json:"success_24h"`
	Fail24h             int64   `json:"fail_24h"`
	LatestStatus        string  `json:"latest_status,omitempty"`
	LatestLatencyMs     *int    `json:"latest_latency_ms,omitempty"`
	LastRunAt           *string `json:"last_run_at,omitempty"`
	LatestErrorSummary  string  `json:"latest_error_summary,omitempty"`
}

type ModelProbesResponse struct {
	Window            string               `json:"window"`
	WindowStart       string               `json:"window_start"`
	WindowEnd         string               `json:"window_end"`
	GeneratedAt       string               `json:"generated_at"`
	ProbesAvailable   bool                 `json:"probes_available"`
	FinOpsCapability  string               `json:"finops_capability"`
	CacheHit          bool                 `json:"cache_hit"`
	Throttled         bool                 `json:"throttled,omitempty"`
	RetryAfterSeconds int                  `json:"retry_after_seconds,omitempty"`
	Warnings          []string             `json:"warnings"`
	CoverageSummary   ProbeCoverageSummary `json:"coverage_summary"`
	UncoveredModels   []UncoveredModelItem `json:"uncovered_models"` // 按 actual_cost DESC (降级 total_requests DESC)
	Plans             []ProbePlanAuditItem `json:"plans"`            // 按 zombie > failing > ok > disabled
}

type ProbeCoverageSummary struct {
	ActiveModelsCount   int      `json:"active_models_count"`  // 窗口内 >=10 请求活跃模型数
	CoveredModelsCount  int      `json:"covered_models_count"` // 含 >=1 条 enabled 非 zombie 计划
	TotalPlans          int      `json:"total_plans"`
	EnabledPlans        int      `json:"enabled_plans"`
	OKPlans             int      `json:"ok_plans"`
	FailingPlans        int      `json:"failing_plans"`
	ZombiePlans         int      `json:"zombie_plans"`
	DisabledPlans       int      `json:"disabled_plans"`
	Fail24hTotal        int64    `json:"fail_24h_total"`
	ZombieFail24hTotal  int64    `json:"zombie_fail_24h_total"`
	CoverageBasis       string   `json:"coverage_basis"` // "revenue"|"requests"|"none"
	RequestCoveragePct  *float64 `json:"request_coverage_pct"`
	RevenueCoveragePct  *float64 `json:"revenue_coverage_pct"`
	UncoveredRevenuePct *float64 `json:"uncovered_revenue_pct"`
	UncoveredRequestPct *float64 `json:"uncovered_request_pct"`
}

type UncoveredModelItem struct {
	Model               string                  `json:"model"`
	Platforms           []string                `json:"platforms"`
	TotalRequests       int64                   `json:"total_requests"`
	RequestSharePct     *float64                `json:"request_share_pct"`
	ActualCost          *scoring.MicroUSD       `json:"actual_cost"`
	RevenueSharePct     *float64                `json:"revenue_share_pct"`
	ActiveAccountCount  int                     `json:"active_account_count"`
	RecommendedAccounts []RecommendedAccountRef `json:"recommended_accounts"` // Top 3
}

type RecommendedAccountRef struct {
	AccountID    int64    `json:"account_id"`
	AccountName  string   `json:"account_name"`
	Platform     string   `json:"platform"`
	GroupKeys    []string `json:"group_keys"`
	GroupNames   []string `json:"group_names"`
	Priority     int      `json:"priority"`
	Schedulable  bool     `json:"schedulable"`
	SuccessCount int64    `json:"success_count"`
	HasOtherPlan bool     `json:"has_other_plan"`
}

type ProbePlanAuditItem struct {
	PlanID              int64    `json:"plan_id"`
	AccountID           int64    `json:"account_id"`
	AccountName         string   `json:"account_name"`
	AccountStatus       string   `json:"account_status"`
	Platform            string   `json:"platform"`
	GroupKeys           []string `json:"group_keys"`
	GroupNames          []string `json:"group_names"`
	ModelID             string   `json:"model_id"`
	CronExpression      string   `json:"cron_expression"`
	Enabled             bool     `json:"enabled"`
	Status              string   `json:"status"` // "zombie"|"failing"|"ok"|"disabled"
	ConsecutiveFailures int      `json:"consecutive_failures"`
	Total24h            int64    `json:"total_24h"`
	Success24h          int64    `json:"success_24h"`
	Fail24h             int64    `json:"fail_24h"`
	LatestStatus        string   `json:"latest_status"`
	LatestLatencyMs     *int     `json:"latest_latency_ms"`
	LastRunAt           *string  `json:"last_run_at"`
	LastFailureAt       *string  `json:"last_failure_at"`
	Traffic7dSuccess    int64    `json:"traffic_7d_success"`
	LatestErrorSummary  string   `json:"latest_error_summary"`
	DiagnosisCode       string   `json:"diagnosis_code"` // model_not_supported_zero_traffic|auth_or_waf_blocked_zero_traffic|persistent_100pct_failure|intermittent_failure|healthy|no_runs_24h|plan_disabled
	DiagnosisReason     string   `json:"diagnosis_reason"`
}
