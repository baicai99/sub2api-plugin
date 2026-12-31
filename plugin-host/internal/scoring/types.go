package scoring

import (
	"context"
	"time"

	"sub2api-plugin-host/internal/telemetry"
)

// Latency source identifiers.
const (
	LatencySourceScheduledTest = "scheduled_test"
	LatencySourceManualSample  = "manual_sample"
	LatencySourceDurationProxy = "duration_proxy"
	LatencySourceTTFTProxy     = "ttft_proxy"
	LatencySourceNone          = "none"
)

// Hysteresis & priority action identifiers.
const (
	HysteresisStable           = "stable"
	HysteresisDeadband         = "deadband"
	HysteresisCooldown         = "cooldown"
	HysteresisPendingChange    = "pending_change"
	HysteresisEmergencyBypass  = "emergency_bypass"
	HysteresisPinned           = "pinned"
	HysteresisStarvationProbe  = "starvation_probe"
	HysteresisInsufficientData = "insufficient_data"
	HysteresisDwellConfirming  = "dwell_confirming"
	HysteresisCanaryProbing    = "canary_probing"
	HysteresisCircuitBroken    = "circuit_broken"

	// Engine v2 orthogonal health states & discrete operational priority tiers.
	HealthStateHealthy     = "healthy"
	HealthStateIdle        = "idle"
	HealthStateDegraded    = "degraded"
	HealthStateQuarantined = "quarantined"
	HealthStateDead        = "dead"

	TierPrimary    = "T1"
	TierSecondary  = "T2"
	TierStandby    = "T3"
	TierDegraded   = "T4"
	TierQuarantine = "T5"
	TierDead       = "T6"

	PriorityActionKeep         = "keep"
	PriorityActionPromote      = "promote"
	PriorityActionDemote       = "demote"
	PriorityActionProbeRecover = "probe_recover"
	PriorityActionCircuitBreak = "circuit_break"
	PriorityActionPinned       = "pinned"
	PriorityActionRollback     = "rollback"
)

// Canonical daily recharge recommendation tiers (4 tiers + 1 independent neutral + disabled).
const (
	RechargeTierStrongTopup      = "strong_topup"
	RechargeTierMaintain         = "maintain"
	RechargeTierReduceObserve    = "reduce_observe"
	RechargeTierStopTopup        = "stop_topup"
	RechargeTierInsufficientData = "insufficient_data"
	RechargeTierExcludedDisabled = "excluded_disabled"
)

// Confidence levels.
const (
	ConfidenceHigh             = "high"
	ConfidenceMedium           = "medium"
	ConfidenceLow              = "low"
	ConfidenceInsufficientData = "insufficient_data"
)

// Volume contribution tiers.
const (
	VolumeTierCoreHigh = "core_high_volume"
	VolumeTierRegular  = "regular"
	VolumeTierPilot    = "pilot"
	VolumeTierMinimal  = "minimal"
)

// -----------------------------------------------------------------------------
// Read-Only Feature Repository Row Types & Interface (repo_ext.go)
// -----------------------------------------------------------------------------

// ScheduledTestSample represents a single scheduled_test_results record.
type ScheduledTestSample struct {
	LatencyMs    int64     `json:"latency_ms"`
	Status       string    `json:"status"`
	ErrorMessage string    `json:"error_message,omitempty"`
	CreatedAt    time.Time `json:"created_at"`
}

// ScheduledTestAggRow holds per-account scheduled_test_plans + scheduled_test_results telemetry.
type ScheduledTestAggRow struct {
	AccountID              int64
	PlanCount              int64
	HasEnabledPlan         bool
	LatestLatencyMs        *int64
	LatestStatus           string
	LatestErrorMessage     string
	LatestCreatedAt        *time.Time
	WindowTotalCount       int64
	WindowSuccessCount     int64
	WindowFailCount        int64
	WindowBalanceFailCount int64
	AvgLatencyMs           *int64
	P50LatencyMs           *int64
	P95LatencyMs           *int64
	RecentSamples          []ScheduledTestSample
	RecentBalanceFailCount int64
	LatestBalanceFailAt    *time.Time
}

// WindowUsageStats holds aggregated usage_logs metrics for one rolling window.
type WindowUsageStats struct {
	SuccessCount             int64
	TTFTSampleCount          int64
	TTFTAvgMs                *int
	TTFTP50Ms                *int
	TTFTP95Ms                *int
	TTFTSlowCount            int64 // Count of requests with first_token_ms >= circuit-break threshold
	TTFTSlowSpanSec          int64 // Time span (seconds) between earliest & latest slow request in window
	DurationP50Ms            *int
	DurationP95Ms            *int
	OutputTokens             int64
	TPSSampleCount           int64
	TPSP50                   *float64
	TPSOutputTokens          int64
	TPSDecodeMs              int64
	E2ETPSSampleCount        int64
	E2ETPSOutputTokens       int64
	E2ETPSDurationMs         int64
	InputTokens              int64
	CacheReadTokens          int64
	CacheCreationTokens      int64
	CacheEligibleRequests    int64
	CacheEligibleInputTokens int64
	LargeCold                CacheColdStats
}

// CacheColdStats counts large low-hit requests without changing raw usage totals.
type CacheColdStats struct{ Requests, Input, Read int64 }

// MultiWindowUsageRow holds short/medium/long usage_logs stats from a single index scan.
type MultiWindowUsageRow struct {
	AccountID            int64
	Short                WindowUsageStats
	Medium               WindowUsageStats
	Long                 WindowUsageStats
	BurstSuccessCount    int64 // Last 5m successes (zero-extra-query burst guard)
	BurstTTFTSampleCount int64 // Last 5m valid TTFT samples (zero-extra-query severe-TTFT circuit breaker)
	BurstTTFTAvgMs       *int  // Last 5m average TTFT in ms
	BurstTTFTSlowCount   int64 // Last 5m count of requests with first_token_ms >= circuit-break threshold
}

// WindowErrorStats holds MECE 6-bucket error counts split by client-visible vs recovered failover.
type WindowErrorStats struct {
	ErrorCount              int64
	ExemptErrorCount        int64
	RecoveredFailoverCount  int64
	ClientVisibleErrorCount int64
	ErrorAuthCount          int64
	ErrorAuthRecovered      int64
	ErrorHardAuthCount      int64
	ErrorTimeoutCount       int64
	ErrorTimeoutRecovered   int64
	Error5xxCount           int64
	Error5xxRecovered       int64
	Error429Count           int64
	Error429Recovered       int64
	ErrorOther4xxCount      int64
	ErrorOther4xxRecovered  int64
	ErrorOtherCount         int64
	ErrorOtherRecovered     int64
	LastErrorAt             *time.Time
}

// MultiWindowErrorRow holds short/medium/long MECE error stats from a single scan.
type MultiWindowErrorRow struct {
	AccountID                  int64
	Short                      WindowErrorStats
	Medium                     WindowErrorStats
	Long                       WindowErrorStats
	BurstHardErrorCount        int64 // Last 5m non-exempt auth/timeout/5xx errors
	BurstVisibleHardErrorCount int64 // Last 5m non-exempt, non-recovered (user-visible) auth/timeout/5xx errors
}

// FinOps capability & cost formula constants.
const (
	FinOpsCapabilityFull        = "full"
	FinOpsCapabilityActualOnly  = "actual_only"
	FinOpsCapabilityUnavailable = "unavailable"

	FinOpsCostFormulaStatsOrTotalXMultiplier = "account_stats_or_total_x_multiplier"
	FinOpsCostFormulaTotalXMultiplier        = "total_x_multiplier"
	FinOpsCostFormulaActualOnly              = "actual_cost_only"
	FinOpsCostFormulaUnavailable             = "unavailable"
)

// HourlyUsageRow holds one (account_id, hour_idx) usage_logs bucket for daily analysis.
type HourlyUsageRow struct {
	AccountID                int64
	HourIdx                  int
	SuccessCount             int64
	TTFTSampleCount          int64
	TTFTAvgMs                *int
	TTFTP50Ms                *int
	TTFTP95Ms                *int
	DurationP50Ms            *int
	DurationP95Ms            *int
	OutputTokens             int64
	TPSSampleCount           int64
	TPSP50                   *float64
	TPSOutputTokens          int64
	TPSDecodeMs              int64
	E2ETPSSampleCount        int64
	E2ETPSOutputTokens       int64
	E2ETPSDurationMs         int64
	InputTokens              int64
	CacheReadTokens          int64
	CacheCreationTokens      int64
	CacheEligibleRequests    int64
	CacheEligibleInputTokens int64
	ActualCostDec            string
	AccountCostDec           string
	HasActualCost            bool
	HasAccountCost           bool
}

// DailyFinOpsGroupRow holds one group-level raw PostgreSQL aggregate row before MicroUSD quantization.
type DailyFinOpsGroupRow struct {
	GroupID             int64
	GroupName           string
	Platform            string
	Status              string
	IsDeleted           bool
	IsUnassigned        bool
	RateMultiplierDec   string
	HasRateMultiplier   bool
	Requests            int64
	InputTokens         int64
	OutputTokens        int64
	CacheReadTokens     int64
	CacheCreationTokens int64
	ActualCostDec       string
	AccountCostDec      string
	HasActualCost       bool
	HasAccountCost      bool
}

// DailyFinOpsModelRow holds one model-level raw PostgreSQL aggregate row before MicroUSD quantization.
type DailyFinOpsModelRow struct {
	Model               string
	Requests            int64
	InputTokens         int64
	OutputTokens        int64
	CacheReadTokens     int64
	CacheCreationTokens int64
	ActualCostDec       string
	AccountCostDec      string
	HasActualCost       bool
	HasAccountCost      bool
}

// DailyFinOpsBreakdown carries the single-scan GROUPING SETS FinOps ledger result for one day.
type DailyFinOpsBreakdown struct {
	Capability         string
	CostFormula        string
	PoolRequests       int64
	PoolActualCostDec  string
	PoolAccountCostDec string
	HasPoolActualCost  bool
	HasPoolAccountCost bool
	Groups             []DailyFinOpsGroupRow
	Models             []DailyFinOpsModelRow
}

// FinOpsMetadata exposes financial reconciliation, precision, capability, and guardrail stats.
type FinOpsMetadata struct {
	GuardrailThresholds         telemetry.FinOpsGuardrailCfg `json:"guardrail_thresholds"`
	LowMarginThresholdPct       float64                      `json:"low_margin_threshold_pct"`
	Capability                  string                       `json:"capability"`
	Currency                    string                       `json:"currency"`
	PrecisionMicros             int64                        `json:"precision_micros"`
	CostFormula                 string                       `json:"cost_formula"`
	ReconciliationOK            bool                         `json:"reconciliation_ok"`
	ReconciliationMaxDiffMicros int64                        `json:"reconciliation_max_diff_micros"`
	HighROIPriorityCount        int                          `json:"high_roi_priority_count"`
	FinOpsDowngradedCount       int                          `json:"finops_downgraded_count"`
	Warning                     string                       `json:"warning"`
}

// FinOpsGroupBreakdown holds quantized fixed-point financial metrics for one scheduling group.
type FinOpsGroupBreakdown struct {
	GroupID             int64     `json:"group_id"`
	GroupName           string    `json:"group_name"`
	Platform            string    `json:"platform"`
	Status              string    `json:"status"`
	IsDeleted           bool      `json:"is_deleted"`
	IsUnassigned        bool      `json:"is_unassigned"`
	RateMultiplier      *float64  `json:"rate_multiplier"`
	Requests            int64     `json:"requests"`
	TotalTokens         int64     `json:"total_tokens"`
	InputTokens         int64     `json:"input_tokens"`
	OutputTokens        int64     `json:"output_tokens"`
	CacheReadTokens     int64     `json:"cache_read_tokens"`
	CacheCreationTokens int64     `json:"cache_creation_tokens"`
	ActualCost          *MicroUSD `json:"actual_cost"`
	AccountCost         *MicroUSD `json:"account_cost"`
	GrossMargin         *MicroUSD `json:"gross_margin"`
	GrossMarginPct      *float64  `json:"gross_margin_pct"`
	ROIPct              *float64  `json:"roi_pct"`
	RevenueSharePct     *float64  `json:"revenue_share_pct"`
	CostSharePct        *float64  `json:"cost_share_pct"`
}

// FinOpsModelBreakdown holds quantized fixed-point financial metrics for one model.
type FinOpsModelBreakdown struct {
	Model               string    `json:"model"`
	Requests            int64     `json:"requests"`
	TotalTokens         int64     `json:"total_tokens"`
	InputTokens         int64     `json:"input_tokens"`
	OutputTokens        int64     `json:"output_tokens"`
	CacheReadTokens     int64     `json:"cache_read_tokens"`
	CacheCreationTokens int64     `json:"cache_creation_tokens"`
	ActualCost          *MicroUSD `json:"actual_cost"`
	AccountCost         *MicroUSD `json:"account_cost"`
	GrossMargin         *MicroUSD `json:"gross_margin"`
	GrossMarginPct      *float64  `json:"gross_margin_pct"`
	ROIPct              *float64  `json:"roi_pct"`
	RevenueSharePct     *float64  `json:"revenue_share_pct"`
	CostSharePct        *float64  `json:"cost_share_pct"`
}

// HourlyErrorRow holds one (account_id, hour_idx) MECE error bucket for daily analysis.
type HourlyErrorRow struct {
	AccountID               int64
	HourIdx                 int
	ErrorCount              int64
	ExemptErrorCount        int64
	RecoveredFailoverCount  int64
	ClientVisibleErrorCount int64
	ErrorTimeoutCount       int64
	Error429Count           int64
	ErrorAuthCount          int64
	Error5xxCount           int64
	ErrorOther4xxCount      int64
	ErrorOtherCount         int64
}

// ExactUsageQuantileRow holds exact window-level SQL quantiles and TPS aggregates
// computed directly in PostgreSQL without averaging sub-window quantiles.
// AccountID == 0 denotes the pool-wide rollup; PeriodIdx in [0..3] denotes one of the
// 4 operational daily periods (00-06, 06-12, 12-18, 18-24), and PeriodIdx == -1 denotes full window.
type ExactUsageQuantileRow struct {
	AccountID          int64
	PeriodIdx          int
	SuccessCount       int64
	TTFTSampleCount    int64
	TTFTAvgMs          *int
	TTFTP50Ms          *int
	TTFTP95Ms          *int
	DurationP50Ms      *int
	DurationP95Ms      *int
	TPSSampleCount     int64
	TPSP50             *float64
	TPSOutputTokens    int64
	TPSDecodeMs        int64
	E2ETPSSampleCount  int64
	E2ETPSOutputTokens int64
	E2ETPSDurationMs   int64
}

// AccountModelStatsRow holds per-(account_id, model) read-only usage aggregates
// used for model-normalized TTFT and cache peer baseline evaluation (Engine v2).
type AccountModelStatsRow struct {
	LargeColdStartRequests, LargeColdStartInputTokens, LargeColdStartReadTokens int64
	AccountID                                                                   int64
	Model                                                                       string
	RequestCount                                                                int64
	TTFTSampleCount                                                             int64
	TTFTP50Ms                                                                   *int
	TTFTP95Ms                                                                   *int
	CacheReadTokens                                                             int64
	CacheEligibleRequests                                                       int64
	CacheEligibleInputTokens                                                    int64
}

// FeatureRepository extends telemetry.Repository with read-only scoring & daily report queries.
type FeatureRepository interface {
	telemetry.Repository

	QueryAllActiveAccounts(ctx context.Context) ([]telemetry.AccountRuntimeRow, error)
	QueryScheduledTestLatencyBatch(
		ctx context.Context,
		accountIDs []int64,
		windowStart, windowEnd, latestLookback time.Time,
	) (map[int64]ScheduledTestAggRow, error)
	QueryUsageMultiWindowBatch(
		ctx context.Context,
		accountIDs []int64,
		longStart, medStart, shortStart, end time.Time,
		ttftSlowThresholdMs int,
	) (map[int64]MultiWindowUsageRow, error)
	QueryErrorsMultiWindowBatch(
		ctx context.Context,
		accountIDs []int64,
		longStart, medStart, shortStart, end time.Time,
		includeRecovered bool,
		exemptNonUpstream bool,
	) (map[int64]MultiWindowErrorRow, error)
	QueryHourlyUsageBatch(
		ctx context.Context,
		accountIDs []int64,
		dayStart, dayEnd time.Time,
	) (map[int64][]HourlyUsageRow, error)
	QueryHourlyErrorsBatch(
		ctx context.Context,
		accountIDs []int64,
		dayStart, dayEnd time.Time,
		includeRecovered bool,
		exemptNonUpstream bool,
	) (map[int64][]HourlyErrorRow, error)
}

// -----------------------------------------------------------------------------
// Dynamic Scoring Engine Types (engine.go, curve.go, hysteresis.go)
// -----------------------------------------------------------------------------

// WindowTelemetry combines usage and MECE error stats for one rolling window.
type WindowTelemetry struct {
	SuccessCount             int64
	ErrorCount               int64
	ExemptErrorCount         int64
	RecoveredFailoverCount   int64
	ClientVisibleErrorCount  int64
	ErrorAuthCount           int64
	ErrorAuthRecovered       int64
	ErrorHardAuthCount       int64
	ErrorTimeoutCount        int64
	ErrorTimeoutRecovered    int64
	Error5xxCount            int64
	Error5xxRecovered        int64
	Error429Count            int64
	Error429Recovered        int64
	ErrorOther4xxCount       int64
	ErrorOther4xxRecovered   int64
	ErrorOtherCount          int64
	ErrorOtherRecovered      int64
	LastErrorAt              *time.Time
	TTFTSampleCount          int64
	TTFTAvgMs                *int
	TTFTP50Ms                *int
	TTFTP95Ms                *int
	TTFTSlowCount            int64
	TTFTSlowSpanSec          int64
	DurationP50Ms            *int
	DurationP95Ms            *int
	OutputTokens             int64
	TPSSampleCount           int64
	TPSP50                   *float64
	TPSOutputTokens          int64
	TPSDecodeMs              int64
	E2ETPSSampleCount        int64
	E2ETPSOutputTokens       int64
	E2ETPSDurationMs         int64
	InputTokens              int64
	CacheReadTokens          int64
	CacheCreationTokens      int64
	CacheEligibleRequests    int64
	CacheEligibleInputTokens int64
	LargeCold                CacheColdStats
}

// TotalRequests returns success_count + error_count.
func (w WindowTelemetry) TotalRequests() int64 {
	return w.SuccessCount + w.ErrorCount
}

// LatencySignal represents the merged scheduled-test + manual-sample latency signal for an account.
type LatencySignal struct {
	LatestLatencyMs        *int64
	LatestStatus           string // "success" | "failed" | "error" | "timeout" | ""
	LatestErrorMessage     string
	LatestTestedAt         *time.Time
	Source                 string // LatencySource*
	WindowTotalCount       int64
	WindowSuccessCount     int64
	WindowFailCount        int64
	WindowBalanceFailCount int64
	AvgLatencyMs           *int64
	P50LatencyMs           *int64
	P95LatencyMs           *int64
	RecentSamples          []ScheduledTestSample
	OnlineSuccessPostTest  int64 // online successes after LatestTestedAt (clears fail cap when >= OnlineRecoverySuccesses)
	RecentBalanceFailCount int64
	LatestBalanceFailAt    *time.Time
}

// AccountEvalInput holds all pure-Go inputs required to compute one account's dynamic score.
type AccountEvalInput struct {
	Account                  telemetry.AccountRuntimeRow
	OpsMonitoringEnabled     bool
	IncludeRecoveredFailover bool
	AuthImmediateUnhealthy   bool
	Thresholds               telemetry.Thresholds
	Short                    WindowTelemetry
	Medium                   WindowTelemetry
	Long                     WindowTelemetry
	Latency                  LatencySignal
}

// ScoreBreakdown holds detailed explainable sub-scores and effective weights.
type ScoreBreakdown struct {
	ArithScore           float64  `json:"arith_score,omitempty"`
	ImbalanceDelta       float64  `json:"imbalance_delta,omitempty"`
	PriorScore           float64  `json:"prior_score,omitempty"`
	PrevEMAScore         float64  `json:"prev_ema_score,omitempty"`
	ReliabilityScore     float64  `json:"reliability_score"`
	ReliabilityAvailable bool     `json:"reliability_available"`
	ReliabilityEnabled   bool     `json:"reliability_enabled"`
	ReliabilityWeightEff float64  `json:"reliability_weight_eff"`
	TTFTScore            float64  `json:"ttft_score"`
	TTFTAvailable        bool     `json:"ttft_available"`
	TTFTEnabled          bool     `json:"ttft_enabled"`
	TTFTWeightEff        float64  `json:"ttft_weight_eff"`
	ProbeLatencyScore    float64  `json:"probe_latency_score"`
	ProbeAvailable       bool     `json:"probe_available"`
	ProbeWeightEff       float64  `json:"probe_weight_eff"`
	DurationScore        float64  `json:"duration_score"`
	DurationAvailable    bool     `json:"duration_available"`
	DurationWeightEff    float64  `json:"duration_weight_eff"`
	LatencyEnabled       bool     `json:"latency_enabled"`
	LatencyCombinedScore float64  `json:"latency_combined_score"`
	StabilityScore       float64  `json:"stability_score"`
	StabilityAvailable   bool     `json:"stability_available"`
	StabilityEnabled     bool     `json:"stability_enabled"`
	StabilityWeightEff   float64  `json:"stability_weight_eff"`
	CacheRateScore       float64  `json:"cache_rate_score"`
	CacheRateAvailable   bool     `json:"cache_rate_available"`
	CacheRateEnabled     bool     `json:"cache_rate_enabled"`
	CacheRateWeightEff   float64  `json:"cache_rate_weight_eff"`
	CacheHitRatePct      *float64 `json:"cache_hit_rate_pct,omitempty"`
	TPSEnabled           bool     `json:"tps_enabled"`
	TPSAvailable         bool     `json:"tps_available"`
	TPSValue             *float64 `json:"tps_value,omitempty"`
	TPSP50               *float64 `json:"tps_p50,omitempty"`
	TPSAvg               *float64 `json:"tps_avg,omitempty"`
	TPSSampleCount       int64    `json:"tps_sample_count,omitempty"`
	TPSSource            string   `json:"tps_source,omitempty"`
	TPSConfidence        float64  `json:"tps_confidence,omitempty"`
	TPSPenalty           float64  `json:"tps_penalty"`
	TTFTPenalty          float64  `json:"ttft_penalty"`
	TTFTPenaltyAvgMs     *int     `json:"ttft_penalty_avg_ms,omitempty"`
	HasActiveEvidence    bool     `json:"has_active_evidence"`
	ActiveDimensions     []string `json:"active_dimensions,omitempty"`
	DisabledDimensions   []string `json:"disabled_dimensions,omitempty"`
	LatencyFreshness     float64  `json:"latency_freshness"`
	EffectiveSamples     float64  `json:"effective_samples"`
	Confidence           float64  `json:"confidence"`
	ObservedScore        float64  `json:"observed_score"`
	BayesScore           float64  `json:"bayes_score"`
	RuntimePenalty       float64  `json:"runtime_penalty"`
	HardCap              *float64 `json:"hard_cap,omitempty"`
	SeverityPenaltyRate  float64  `json:"severity_penalty_rate"`
	JitterRatio          *float64 `json:"jitter_ratio,omitempty"`
	ModelTTFTRatio       *float64 `json:"model_ttft_ratio,omitempty"`
	GroupProbeRatio      *float64 `json:"group_probe_ratio,omitempty"`
	HealthState          string   `json:"health_state,omitempty"`
	AssignedTier         string   `json:"assigned_tier,omitempty"`
	RawScore             float64  `json:"raw_score"`
	EMAScore             float64  `json:"ema_score"`
	EMAAlphaUsed         float64  `json:"ema_alpha_used"`

	Transition *telemetry.TierTransition `json:"tier_transition,omitempty"`
}

// ToLite converts the detailed ScoreBreakdown into the compact AccountQualityMetric representation.
func (b ScoreBreakdown) ToLite() *telemetry.ScoreBreakdownLite {
	var active, disabled []string
	if len(b.ActiveDimensions) > 0 {
		active = append([]string(nil), b.ActiveDimensions...)
	}
	if len(b.DisabledDimensions) > 0 {
		disabled = append([]string(nil), b.DisabledDimensions...)
	}
	var tpsVal *float64
	if b.TPSValue != nil {
		v := *b.TPSValue
		tpsVal = &v
	}
	var ttftPenAvg *int
	if b.TTFTPenaltyAvgMs != nil {
		v := *b.TTFTPenaltyAvgMs
		ttftPenAvg = &v
	}
	return &telemetry.ScoreBreakdownLite{
		Reliability:            b.ReliabilityScore,
		TTFT:                   b.TTFTScore,
		Latency:                b.LatencyCombinedScore,
		Stability:              b.StabilityScore,
		CacheRate:              b.CacheRateScore,
		ScoringCacheHitRatePct: copyFloat64Ptr(b.CacheHitRatePct),
		RawScore:               b.RawScore,
		EMAScore:               b.EMAScore,
		Confidence:             b.Confidence,
		Penalty:                b.RuntimePenalty,
		TPSValue:               tpsVal,
		TPSPenalty:             b.TPSPenalty,
		TTFTPenalty:            b.TTFTPenalty,
		TTFTPenaltyAvgMs:       ttftPenAvg,
		HealthState:            b.HealthState,
		AssignedTier:           b.AssignedTier,
		Transition:             b.Transition,
		ActiveDimensions:       active,
		DisabledDimensions:     disabled,
	}
}

// AccountEvalOutput is the deterministic output of EvaluateAccount.
type AccountEvalOutput struct {
	AccountID          int64          `json:"account_id"`
	DynamicScore       float64        `json:"dynamic_score"`
	RawScore           float64        `json:"raw_score"`
	EMAScore           float64        `json:"ema_score"`
	IsFatal            bool           `json:"is_fatal"`
	IsBalanceExhausted bool           `json:"is_balance_exhausted,omitempty"`
	ProbeAllFailed     bool           `json:"probe_all_failed,omitempty"`
	HasActiveEvidence  bool           `json:"has_active_evidence"`
	SkipPriorityAdjust bool           `json:"skip_priority_adjust"`
	ScoreDropFromPrev  float64        `json:"score_drop_from_prev"`
	ConfidenceLabel    string         `json:"confidence"`
	LatencyMsLatest    *int64         `json:"latency_ms_latest,omitempty"`
	LatencyMsAgeSec    *int64         `json:"latency_ms_age_sec,omitempty"`
	LatencySource      string         `json:"latency_source"`
	ProbeRecommended   bool           `json:"probe_recommended"`
	ProbeReason        string         `json:"probe_reason,omitempty"`
	Breakdown          ScoreBreakdown `json:"score_breakdown"`
	Reasons            []string       `json:"reasons"`
}

// AccountScoringState is persisted per account in PLUGIN_DATA_DIR/scoring/state.json.
type AccountScoringState struct {
	// Successful probe starts remain chargeable for one hour, even after graduation or abort.
	ProbeStarts         []time.Time            `json:"probe_starts,omitempty"`
	LastProvenGoodAt    *time.Time             `json:"last_proven_good_at,omitempty"`
	LastProvenGoodScore float64                `json:"last_proven_good_score,omitempty"`
	LastProvenGoodTier  string                 `json:"last_proven_good_tier,omitempty"`
	ExploreExtended     bool                   `json:"explore_extended,omitempty"` // 标识本轮探索是否已使用唯一一次 +10m 延展
	LastCausalBaseline  *AccountCausalBaseline `json:"last_causal_baseline,omitempty"`
	ActiveEdgeGuardTags []string               `json:"active_edge_guard_tags,omitempty"`
	// Single-account emergency intervention state & telemetry watermarks (R6 / v1.6.0)
	AuthResetAt            *time.Time `json:"auth_reset_at,omitempty"`
	TTFTCBResetAt          *time.Time `json:"ttft_cb_reset_at,omitempty"`
	ManualDrainedAt        *time.Time `json:"manual_drained_at,omitempty"`
	ManualDrainReason      string     `json:"manual_drain_reason,omitempty"`
	PreDrainPriority       *int       `json:"pre_drain_priority,omitempty"`
	LastInterventionAt     *time.Time `json:"last_intervention_at,omitempty"`
	LastInterventionAction string     `json:"last_intervention_action,omitempty"`

	AccountID             int64      `json:"account_id"`
	EMAScore              float64    `json:"ema_score"`
	HasEMA                bool       `json:"has_ema"`
	LastRawScore          float64    `json:"last_raw_score"`
	LastEvaluatedAt       *time.Time `json:"last_evaluated_at,omitempty"`
	LastProjectedPriority int        `json:"last_projected_priority"`
	LastAppliedPriority   *int       `json:"last_applied_priority,omitempty"`
	LastAppliedScore      *float64   `json:"last_applied_score,omitempty"`
	LastAppliedAt         *time.Time `json:"last_applied_at,omitempty"`
	LastPriorityChangeAt  *time.Time `json:"last_priority_change_at,omitempty"`
	LastHeadTierIndex     int        `json:"last_head_tier_index"` // -1 when outside head tiers
	DemotedSince          *time.Time `json:"demoted_since,omitempty"`
	ProbeTriggeredAt      *time.Time `json:"probe_triggered_at,omitempty"`
	LastProbeRecommended  *time.Time `json:"last_probe_recommended,omitempty"`
	LastAuthErrorAt       *time.Time `json:"last_auth_error_at,omitempty"`
	LastSeenActiveAt      *time.Time `json:"last_seen_active_at,omitempty"`
	// Engine v2 dwell & bounded canary state (strictly additive & backward-compatible)
	AssignedTier           string     `json:"assigned_tier,omitempty"`
	HealthState            string     `json:"health_state,omitempty"`
	PendingTargetTier      string     `json:"pending_target_tier,omitempty"`
	PendingTargetPrio      int        `json:"pending_target_prio,omitempty"`
	PendingCacheOnly       bool       `json:"pending_cache_only,omitempty"`
	PendingDwellTicks      int        `json:"pending_dwell_ticks,omitempty"`
	CanaryStartedAt        *time.Time `json:"canary_started_at,omitempty"`
	CanaryCooldownUntil    *time.Time `json:"canary_cooldown_until,omitempty"`
	CanaryFailCount        int        `json:"canary_fail_count,omitempty"`
	CanaryBaselineSucc     int64      `json:"canary_baseline_succ,omitempty"`
	CanaryBaselineHardErrs int64      `json:"canary_baseline_hard_errs,omitempty"`
	// Plugin-managed TTFT circuit breaker isolation & gradual recovery state.
	// Only accounts with CircuitBrokenByPlugin=true may be auto re-enabled (schedulable=true) after hold.
	PendingTTFTCircuitBreakTicks int        `json:"pending_ttft_circuit_break_ticks,omitempty"`
	CircuitBrokenByPlugin        bool       `json:"circuit_broken_by_plugin,omitempty"`
	CircuitBrokenAt              *time.Time `json:"circuit_broken_at,omitempty"`
	CircuitBreakResumeAt         *time.Time `json:"circuit_break_resume_at,omitempty"`
	CircuitBreakReason           string     `json:"circuit_break_reason,omitempty"`
	CircuitBreakFailCount        int        `json:"circuit_break_fail_count,omitempty"`
	CanaryFromCircuitBreak       bool       `json:"canary_from_circuit_break,omitempty"`
	// Bounded cold-start exploration state for accounts without scheduled latency_ms tests.
	ExploreStartedAt        *time.Time `json:"explore_started_at,omitempty"`
	ExploreCooldownUntil    *time.Time `json:"explore_cooldown_until,omitempty"`
	LastExploredAt          *time.Time `json:"last_explored_at,omitempty"`
	ExploreFailCount        int        `json:"explore_fail_count,omitempty"`
	ExploreBaselineSucc     int64      `json:"explore_baseline_succ,omitempty"`
	ExploreBaselineHardErrs int64      `json:"explore_baseline_hard_errs,omitempty"`
}

// ScoringStateFile is the root JSON schema of PLUGIN_DATA_DIR/scoring/state.json.
type ScoringStateFile struct {
	AutoHeartbeat      *AutoHeartbeatState            `json:"auto_heartbeat,omitempty"`
	SchemaVersion      int                            `json:"schema_version"`
	UpdatedAt          time.Time                      `json:"updated_at"`
	ScoringProfileHash string                         `json:"scoring_profile_hash,omitempty"`
	Accounts           map[string]AccountScoringState `json:"accounts"`
}

// HysteresisInput supplies inputs to ApplyHysteresis.
type HysteresisInput struct {
	AccountID            int64
	CurrentPriority      int
	TargetPriorityRaw    int
	DynamicScore         float64
	PrevEMAScore         float64
	HasPrevEMA           bool
	LastAppliedScore     *float64
	IsFatal              bool
	IsBalanceExhausted   bool
	ProbeAllFailed       bool
	IsPinned             bool
	SkipPriorityAdjust   bool
	AccountRuntimeStatus string
	Schedulable          bool
	IsRateLimitedNow     bool
	IsOverloadedNow      bool
	IsTempUnschedNow     bool
	RecentAuthError      bool
	ShortWindowRequests  int64
	MediumWindowRequests int64
	LongWindowRequests   int64
	PeerHasHeadTraffic   bool
	ForceIgnoreCooldown  bool
	ProbeBudgetRemaining int
}

// HysteresisOutput captures the stabilized priority projection and decision metadata.
type HysteresisOutput struct {
	ProjectedPriority    int      `json:"projected_priority"`
	TargetPriorityRaw    int      `json:"target_priority_raw"`
	PriorityDelta        int      `json:"priority_delta"`
	PriorityDirection    string   `json:"priority_direction"` // "promote" | "demote" | "unchanged"
	PriorityAction       string   `json:"priority_action"`    // PriorityAction*
	HysteresisStatus     string   `json:"hysteresis_status"`  // Hysteresis*
	CooldownRemainingSec int64    `json:"cooldown_remaining_sec"`
	Changed              bool     `json:"changed"`
	TargetSchedulable    *bool    `json:"target_schedulable,omitempty"`
	ProbeRecommended     bool     `json:"probe_recommended"`
	ProbeReason          string   `json:"probe_reason,omitempty"`
	ConsumedProbeBudget  bool     `json:"consumed_probe_budget"`
	Reasons              []string `json:"reasons"`
}

// -----------------------------------------------------------------------------
// Curve Mapping & Preview Types (curve.go)
// -----------------------------------------------------------------------------

// CurvePoint represents one (score -> priority) coordinate on the mapping curve.
type CurvePoint struct {
	Score              float64 `json:"score"`
	Priority           int     `json:"priority"`
	ContinuousPriority int     `json:"continuous_priority"`
}

// DistributionBucket compares current vs simulated account counts in a priority band.
type DistributionBucket struct {
	Range          string `json:"range"`
	MinPriority    int    `json:"min_priority"`
	MaxPriority    int    `json:"max_priority"`
	CurrentCount   int    `json:"current_count"`
	SimulatedCount int    `json:"simulated_count"`
}

// SimulatedAccountItem shows per-account impact under candidate curve parameters.
type SimulatedAccountItem struct {
	AccountID         int64    `json:"account_id"`
	Name              string   `json:"name"`
	Platform          string   `json:"platform"`
	DynamicScore      float64  `json:"dynamic_score"`
	CurrentPriority   int      `json:"current_priority"`
	SimulatedPriority int      `json:"simulated_priority"`
	PriorityDelta     int      `json:"priority_delta"`
	Pinned            bool     `json:"pinned"`
	CacheHitRatePct   *float64 `json:"cache_hit_rate_pct,omitempty"`
	TPSEffective      *float64 `json:"tps_effective,omitempty"`
	TPSPenalty        float64  `json:"tps_penalty,omitempty"`
	TTFTPenalty       float64  `json:"ttft_penalty,omitempty"`
	HealthState       string   `json:"health_state,omitempty"`
	AssignedTier      string   `json:"assigned_tier,omitempty"`
}

// CurvePreviewImpactSummary summarizes aggregate pool impact for a candidate curve.
type CurvePreviewImpactSummary struct {
	TotalAccounts             int     `json:"total_accounts"`
	WouldChangeCount          int     `json:"would_change_count"`
	PromotedCount             int     `json:"promoted_count"`
	DemotedCount              int     `json:"demoted_count"`
	PinnedSkippedCount        int     `json:"pinned_skipped_count"`
	MissingSignalSkippedCount int     `json:"missing_signal_skipped_count"`
	AvgAbsDelta               float64 `json:"avg_abs_delta"`
	MaxAbsDelta               int     `json:"max_abs_delta"`
}

// CurvePreviewRequest is the POST body for /api/plugins/account-quality/scoring/preview-curve.
type CurvePreviewRequest struct {
	AlgorithmVersion        string                           `json:"algorithm_version,omitempty"`
	V2                      *telemetry.ScoringV2Cfg          `json:"v2,omitempty"`
	Curve                   telemetry.PriorityCurveCfg       `json:"curve"`
	Step                    int                              `json:"step,omitempty"`
	IncludeAccounts         *bool                            `json:"include_accounts,omitempty"`
	Dimensions              *telemetry.ScoringDimensionsCfg  `json:"dimensions,omitempty"`
	Weights                 *telemetry.ScoringWeightsCfg     `json:"weights,omitempty"`
	CacheRate               *telemetry.ScoringCacheRateCfg   `json:"cache_rate,omitempty"`
	TPS                     *telemetry.ScoringTPSCfg         `json:"tps,omitempty"`
	TTFTPenalty             *telemetry.ScoringTTFTPenaltyCfg `json:"ttft_penalty,omitempty"`
	AllowDurationFallback   *bool                            `json:"allow_duration_fallback,omitempty"`
	MissingActiveDataPolicy string                           `json:"missing_active_data_policy,omitempty"`
}

// CurvePreviewResponse is the response data for /scoring/preview-curve.
type CurvePreviewResponse struct {
	AlgorithmVersion  string                     `json:"algorithm_version,omitempty"`
	Curve             telemetry.PriorityCurveCfg `json:"curve"`
	CurvePoints       []CurvePoint               `json:"curve_points"`
	Distribution      []DistributionBucket       `json:"distribution"`
	ImpactSummary     CurvePreviewImpactSummary  `json:"impact_summary"`
	SimulatedAccounts []SimulatedAccountItem     `json:"simulated_accounts,omitempty"`
}

// -----------------------------------------------------------------------------
// Overview Response Types (service.go / handler.go)
// -----------------------------------------------------------------------------

// WindowSampleSummary exposes request volume across the 3 rolling windows.
type WindowSampleSummary struct {
	ShortRequests  int64 `json:"short_requests"`
	MediumRequests int64 `json:"medium_requests"`
	LongRequests   int64 `json:"long_requests"`
}

// AccountScoringOverviewItem is one row in GET /api/plugins/account-quality/scoring/overview.
type AccountScoringOverviewItem struct {
	GuardTags                      []string                   `json:"guard_tags,omitempty"`
	ModelTearingEvidence           []ModelTearingEvidenceItem `json:"model_tearing_evidence,omitempty"`
	ProvenGoodMemory               *ProvenGoodMemoryView      `json:"proven_good_memory,omitempty"`
	Causal                         *CausalSnapshot            `json:"-"`
	burstFastDemote                bool
	MatchedPolicyGroupKey          string  `json:"matched_policy_group_key,omitempty"`
	EffectiveTTFTCircuitBreakAvgMs *int    `json:"effective_ttft_circuit_break_avg_ms,omitempty"`
	AuthLocked                     bool    `json:"auth_locked,omitempty"`
	AuthLockRemainingSec           int64   `json:"auth_lock_remaining_sec,omitempty"`
	AuthLockUntil                  *string `json:"auth_lock_until,omitempty"`
	LastAuthErrorAt                *string `json:"last_auth_error_at,omitempty"`
	AuthResetAt                    *string `json:"auth_reset_at,omitempty"`
	CircuitBreakFailCount          int     `json:"circuit_break_fail_count,omitempty"`
	TTFTCBResetAt                  *string `json:"ttft_cb_reset_at,omitempty"`
	ManualDrained                  bool    `json:"manual_drained,omitempty"`
	ManualDrainedAt                *string `json:"manual_drained_at,omitempty"`
	ManualDrainReason              string  `json:"manual_drain_reason,omitempty"`
	PreDrainPriority               *int    `json:"pre_drain_priority,omitempty"`
	LastInterventionAction         string  `json:"last_intervention_action,omitempty"`
	LastInterventionAt             *string `json:"last_intervention_at,omitempty"`

	AccountID                     int64               `json:"account_id"`
	Name                          string              `json:"name"`
	Platform                      string              `json:"platform"`
	Type                          string              `json:"type"`
	Status                        string              `json:"status"`
	Schedulable                   bool                `json:"schedulable"`
	CurrentPriority               int                 `json:"current_priority"`
	GroupIDs                      []int64             `json:"group_ids"`
	GroupKeys                     []string            `json:"group_keys"`
	GroupNames                    []string            `json:"group_names"`
	Concurrency                   *int                `json:"concurrency,omitempty"`
	ConcurrencyKnown              bool                `json:"concurrency_known"`
	DynamicScore                  float64             `json:"dynamic_score"`
	RawScore                      float64             `json:"raw_score"`
	EMAScore                      float64             `json:"ema_score"`
	Confidence                    string              `json:"confidence"`
	ScoreBreakdown                ScoreBreakdown      `json:"score_breakdown"`
	WindowSamples                 WindowSampleSummary `json:"window_samples"`
	LatencyMsLatest               *int64              `json:"latency_ms_latest"`
	LatencyMsAvg                  *int64              `json:"latency_ms_avg"`
	LatencyMsP50                  *int64              `json:"latency_ms_p50"`
	LatencyMsP95                  *int64              `json:"latency_ms_p95"`
	LatencyMsAgeSec               *int64              `json:"latency_ms_age_sec"`
	LatencySource                 string              `json:"latency_source"`
	ScheduledTestPassRatePct      *float64            `json:"scheduled_test_pass_rate_pct"`
	ScheduledTestBalanceFailCount int64               `json:"scheduled_test_balance_fail_count,omitempty"`
	CacheHitRatePct               *float64            `json:"cache_hit_rate_pct"`
	ScoringCacheHitRatePct        *float64            `json:"scoring_cache_hit_rate_pct,omitempty"`
	InputTokens                   int64               `json:"input_tokens,omitempty"`
	CacheReadTokens               int64               `json:"cache_read_tokens,omitempty"`
	CacheCreationTokens           int64               `json:"cache_creation_tokens,omitempty"`
	CacheTotalInputTokens         int64               `json:"cache_total_input_tokens,omitempty"`
	OutputTokens                  int64               `json:"output_tokens,omitempty"`
	TPSSampleCount                int64               `json:"tps_sample_count,omitempty"`
	TPSAvg                        *float64            `json:"tps_avg,omitempty"`
	TPSP50                        *float64            `json:"tps_p50,omitempty"`
	TPSEffective                  *float64            `json:"tps_effective,omitempty"`
	TPSSource                     string              `json:"tps_source,omitempty"`
	TPSOutputTokens               int64               `json:"tps_output_tokens,omitempty"`
	TPSDecodeMs                   int64               `json:"tps_decode_ms,omitempty"`
	TPSPenalty                    float64             `json:"tps_penalty,omitempty"`
	TTFTPenalty                   float64             `json:"ttft_penalty,omitempty"`
	ProbeRecommended              bool                `json:"probe_recommended"`
	ProbeReason                   string              `json:"probe_reason"`
	TargetPriorityRaw             int                 `json:"target_priority_raw"`
	ProjectedPriority             int                 `json:"projected_priority"`
	PriorityDelta                 int                 `json:"priority_delta"`
	PriorityDirection             string              `json:"priority_direction"`
	PriorityAction                string              `json:"priority_action"`
	HysteresisStatus              string              `json:"hysteresis_status"`
	CooldownRemainingSec          int64               `json:"cooldown_remaining_sec"`
	Pinned                        bool                `json:"pinned"`
	DemotedSince                  *string             `json:"demoted_since"`
	LastAppliedAt                 *string             `json:"last_applied_at"`
	LastAppliedPriority           *int                `json:"last_applied_priority"`
	HealthState                   string              `json:"health_state,omitempty"`
	AssignedTier                  string              `json:"assigned_tier,omitempty"`
	GroupLeaderScore              *float64            `json:"group_leader_score,omitempty"`
	GroupRank                     int                 `json:"group_rank,omitempty"`
	GroupPoolSize                 int                 `json:"group_pool_size,omitempty"`
	GroupPercentile               float64             `json:"group_percentile,omitempty"`
	ModelTTFTRatio                *float64            `json:"model_ttft_ratio,omitempty"`
	DwellProgress                 string              `json:"dwell_progress,omitempty"`
	CanaryState                   string              `json:"canary_state,omitempty"`
	CircuitBrokenByPlugin         bool                `json:"circuit_broken_by_plugin,omitempty"`
	CircuitBreakResumeAt          *string             `json:"circuit_break_resume_at,omitempty"`
	CircuitBreakReason            string              `json:"circuit_break_reason,omitempty"`
	TargetSchedulable             *bool               `json:"target_schedulable,omitempty"`
	ShortTTFTAvgMs                *int                `json:"short_ttft_avg_ms,omitempty"`
	Reasons                       []string            `json:"reasons"`
}

// ScoringOverviewSummary holds pool-level KPIs for /scoring/overview.
type ScoringOverviewSummary struct {
	TotalAccounts         int      `json:"total_accounts"`
	ScoredAccounts        int      `json:"scored_accounts"`
	AvgDynamicScore       float64  `json:"avg_dynamic_score"`
	AvgCacheHitRatePct    *float64 `json:"avg_cache_hit_rate_pct,omitempty"`
	AvgTPS                *float64 `json:"avg_tps,omitempty"`
	LowTPSCount           int      `json:"low_tps_count"`
	HighTTFTCount         int      `json:"high_ttft_count"`
	PendingChangesCount   int      `json:"pending_changes_count"`
	PromoteCount          int      `json:"promote_count"`
	DemoteCount           int      `json:"demote_count"`
	StaleLatencyCount     int      `json:"stale_latency_count"`
	ProbeRecommendedCount int      `json:"probe_recommended_count"`
	PinnedCount           int      `json:"pinned_count"`
	StarvationProbeCount  int      `json:"starvation_probe_count"`
	CircuitBrokenCount    int      `json:"circuit_broken_count"`
}

// ScoringOverviewResponse is the response data for GET /api/plugins/account-quality/scoring/overview.
type ScoringOverviewResponse struct {
	BridgeStatus             string                       `json:"bridge_status"`
	BridgeDegraded           bool                         `json:"bridge_degraded"`
	ConfigVersion            int64                        `json:"config_version"`
	GeneratedAt              string                       `json:"generated_at"`
	AlgorithmVersion         string                       `json:"algorithm_version,omitempty"`
	Mode                     string                       `json:"mode"`
	AutoApplyReady           bool                         `json:"auto_apply_ready"`
	ActiveDimensions         []string                     `json:"active_dimensions,omitempty"`
	DisabledDimensions       []string                     `json:"disabled_dimensions,omitempty"`
	DimensionProfile         string                       `json:"dimension_profile,omitempty"`
	EffectiveWeights         map[string]float64           `json:"effective_weights,omitempty"`
	ScoringProfileHash       string                       `json:"scoring_profile_hash,omitempty"`
	MissingActiveSignalCount int                          `json:"missing_active_signal_count"`
	DataCompleteness         telemetry.DataCompleteness   `json:"data_completeness"`
	Summary                  ScoringOverviewSummary       `json:"summary"`
	Groups                   []GroupSLATopologyItem       `json:"groups"`
	GroupSummary             GroupTopologySummary         `json:"group_summary"`
	GroupTopologyDegraded    bool                         `json:"group_topology_degraded,omitempty"`
	GroupTopologyWarning     string                       `json:"group_topology_warning,omitempty"`
	CurvePreview             []CurvePoint                 `json:"curve_preview"`
	ConfigSnapshot           telemetry.ScoringConfig      `json:"config_snapshot"`
	Accounts                 []AccountScoringOverviewItem `json:"accounts"`
}

// -----------------------------------------------------------------------------
// Group SLA Topology & Read-Only Group Metadata Types (Contract 2 & 3)
// -----------------------------------------------------------------------------

const (
	GroupRiskCritical = "critical"
	GroupRiskSPOF     = "spof"
	GroupRiskWarning  = "warning"
	GroupRiskHealthy  = "healthy"
)

// GroupMeta holds read-only metadata for an active Sub2API scheduling group.
type GroupMeta struct {
	ID             int64   `json:"id"`
	Name           string  `json:"name"`
	Platform       string  `json:"platform"`
	RateMultiplier float64 `json:"rate_multiplier"`
	RateKnown      bool    `json:"-"` // false on legacy schemas missing groups.rate_multiplier
}

// AccountGroupsMetaResult carries active account->group memberships and group metadata.
type AccountGroupsMetaResult struct {
	AccountGroupIDs map[int64][]int64   // account_id -> deduplicated sorted active group_ids
	GroupsByID      map[int64]GroupMeta // group_id -> GroupMeta
	SchemaFallback  string              // "" | "minimal_groups" | "account_groups_only"
}

// GroupCBCapacity captures exact Engine v2 circuit-breaker headroom and last-in-group blackout floor.
type GroupCBCapacity struct {
	MaxDisablePct       int
	UsableNonDead       int
	SchedulableNonDead  int
	PluginDisabledCount int
	CBMaxAllowed        int  // floor(UsableNonDead * MaxDisablePct / 100)
	CBRemainingSlots    int  // max(0, min(CBMaxAllowed - PluginDisabledCount, SchedulableNonDead - 1))
	BlackoutFloor       int  // 1 when UsableNonDead >= 1 else 0
	BlackoutProtected   bool // SchedulableNonDead <= 1 (last-in-group blackout floor reached)
	CBCapReached        bool // UsableNonDead > 0 && CBRemainingSlots == 0
}

// GroupSLATopologyItem represents one scheduling group's real-time SLA capacity & circuit-breaker headroom.
type GroupSLATopologyItem struct {
	ConcurrencyCoverage          string                  `json:"concurrency_coverage"`
	AvailableConcurrencyRatioPct *float64                `json:"available_concurrency_ratio_pct,omitempty"`
	PolicyCustomized             bool                    `json:"policy_customized"`
	SLATier                      string                  `json:"sla_tier"`
	PolicyNote                   string                  `json:"policy_note,omitempty"`
	EffectivePolicy              EffectiveGroupSLAPolicy `json:"effective_policy"`
	AccountFloorProtected        *bool                   `json:"account_floor_protected,omitempty"`
	ConcurrencyFloorProtected    *bool                   `json:"concurrency_floor_protected,omitempty"`

	// 1. Group identity & PG metadata
	GroupKey           string   `json:"group_key"`                 // "group:<id>" | "platform:<plat>"
	GroupID            *int64   `json:"group_id,omitempty"`        // nil for platform fallback bucket
	DisplayName        string   `json:"display_name"`              // groups.name; fallback "Group #<id>" or "Platform:<plat>"
	Platform           string   `json:"platform"`                  // groups.platform or account platform
	IsPlatformFallback bool     `json:"is_platform_fallback"`      // true for platform:<plat> bucket
	RateMultiplier     *float64 `json:"rate_multiplier,omitempty"` // real groups.rate_multiplier; nil on fallback/legacy

	// 2. Deterministic risk state machine (critical > spof > warning > healthy)
	RiskLevel   string   `json:"risk_level"`   // "critical" | "spof" | "warning" | "healthy"
	RiskReasons []string `json:"risk_reasons"` // never nil (empty [] when healthy)

	// 3. Active pool capacity counts (TotalAccounts excludes status=="disabled")
	TotalAccounts       int     `json:"total_accounts"`
	DisabledAccounts    int     `json:"disabled_accounts"`
	AvailableAccounts   int     `json:"available_accounts"`
	AvailableRatioPct   float64 `json:"available_ratio_pct"`
	HealthyAccounts     int     `json:"healthy_accounts"`
	IdleAccounts        *int    `json:"idle_accounts,omitempty"` // Engine v2 only (nil in v1)
	DegradedAccounts    int     `json:"degraded_accounts"`
	QuarantinedAccounts int     `json:"quarantined_accounts"`
	DeadAccounts        int     `json:"dead_accounts"`
	TempUnschedAccounts int     `json:"temp_unsched_accounts"`
	PinnedAccounts      int     `json:"pinned_accounts"`

	// 4. Concurrency summary (from accounts.concurrency; nil when ConcurrencyKnownCount == 0)
	ConcurrencyKnownCount int  `json:"concurrency_known_count"`
	TotalConcurrency      *int `json:"total_concurrency,omitempty"`
	AvailableConcurrency  *int `json:"available_concurrency,omitempty"`

	// 5. Quality & routing summary
	AvgDynamicScore float64 `json:"avg_dynamic_score"`
	BestPriority    *int    `json:"best_priority,omitempty"`

	// 6. Engine v2 exclusive circuit-breaker headroom, blackout protection & tier distribution (strictly nil in v1)
	TierDistribution     map[string]int `json:"tier_distribution,omitempty"`
	CBEnabled            *bool          `json:"cb_enabled,omitempty"`
	CBDisableSchedulable *bool          `json:"cb_disable_schedulable,omitempty"`
	CBMaxDisablePct      *int           `json:"cb_max_disable_pct,omitempty"`
	UsableNonDead        *int           `json:"usable_non_dead,omitempty"`
	SchedulableNonDead   *int           `json:"schedulable_non_dead,omitempty"`
	CBMaxAllowed         *int           `json:"cb_max_allowed,omitempty"`
	CBActiveCount        *int           `json:"cb_active_count,omitempty"`
	CBPlannedCount       *int           `json:"cb_planned_count,omitempty"`
	CBConfirmingCount    *int           `json:"cb_confirming_count,omitempty"`
	CBRemainingSlots     *int           `json:"cb_remaining_slots,omitempty"`
	BlackoutFloor        *int           `json:"blackout_floor,omitempty"`
	BlackoutProtected    *bool          `json:"blackout_protected,omitempty"`
	CBCapReached         *bool          `json:"cb_cap_reached,omitempty"`
	CanaryActiveCount    *int           `json:"canary_active_count,omitempty"`
	CanaryMaxSlots       *int           `json:"canary_max_slots,omitempty"`
	NextCBResumeAt       *string        `json:"next_cb_resume_at,omitempty"`
	NextCBResumeSec      *int64         `json:"next_cb_resume_sec,omitempty"`

	// 7. Member indexes (sorted by current_priority ASC, dynamic_score DESC, account_id ASC)
	AccountIDs     []int64 `json:"account_ids"`
	UnavailableIDs []int64 `json:"unavailable_account_ids,omitempty"`
}

// GroupTopologySummary aggregates pool-wide SLA risk & circuit-breaker posture across visible groups.
type GroupTopologySummary struct {
	TotalGroups            int `json:"total_groups"`
	CriticalGroups         int `json:"critical_groups"`
	SPOFGroups             int `json:"spof_groups"`
	WarningGroups          int `json:"warning_groups"`
	HealthyGroups          int `json:"healthy_groups"`
	PlatformFallbackGroups int `json:"platform_fallback_groups"`
	TotalCBActive          int `json:"total_cb_active"`
	GroupsAtCBCap          int `json:"groups_at_cb_cap"`
	GroupsBlackoutGuard    int `json:"groups_blackout_guard"`
}

// -----------------------------------------------------------------------------
// Atomic Pin / Unpin Types (Contract 4)
// -----------------------------------------------------------------------------

// SchedulingPinRequest is the strict JSON payload for POST /api/plugins/account-quality/scheduling/pin.
type SchedulingPinRequest struct {
	ExpectedConfigVersion *int64 `json:"expected_config_version,omitempty"`
	AccountID             int64  `json:"account_id"`
	Pinned                *bool  `json:"pinned"`
	Reason                string `json:"reason,omitempty"`
}

// SchedulingPinResponse is returned in Envelope.Data on HTTP 200.
type SchedulingPinResponse struct {
	ConfigVersion       int64    `json:"config_version"`
	RunID               string   `json:"run_id,omitempty"`
	PersistenceWarnings []string `json:"persistence_warnings,omitempty"`

	AccountID        int64   `json:"account_id"`
	Pinned           bool    `json:"pinned"`
	Changed          bool    `json:"changed"`
	PinnedAccountIDs []int64 `json:"pinned_account_ids"`
	PinnedCount      int     `json:"pinned_count"`
	SchedulingMode   string  `json:"scheduling_mode"`
	UpdatedAt        string  `json:"updated_at"`
}

// -----------------------------------------------------------------------------
// Daily Evaluation Report Types (daily.go)
// -----------------------------------------------------------------------------

// HourlyAccountBucket represents one zero-filled hour (0..23) of an account's day.
type HourlyAccountBucket struct {
	Hour                    int      `json:"hour"`
	TotalRequests           int64    `json:"total_requests"`
	SuccessCount            int64    `json:"success_count"`
	ErrorCount              int64    `json:"error_count"`
	ExemptErrorCount        int64    `json:"exempt_error_count"`
	RecoveredFailoverCount  int64    `json:"recovered_failover_count"`
	ClientVisibleErrorCount int64    `json:"client_visible_error_count"`
	ErrorRatePct            *float64 `json:"error_rate_pct"`
	HardErrorRatePct        *float64 `json:"hard_error_rate_pct"`
	TTFTSampleCount         int64    `json:"ttft_sample_count"`
	TTFTAvgMs               *int     `json:"ttft_avg_ms"`
	TTFTP50Ms               *int     `json:"ttft_p50_ms"`
	TTFTP95Ms               *int     `json:"ttft_p95_ms"`
	DurationP50Ms           *int     `json:"duration_p50_ms"`
	DurationP95Ms           *int     `json:"duration_p95_ms"`
	ErrorAuthCount          int64    `json:"error_auth_count"`
	ErrorTimeoutCount       int64    `json:"error_timeout_count"`
	Error5xxCount           int64    `json:"error_5xx_count"`
	Error429Count           int64    `json:"error_429_count"`
	ErrorOther4xxCount      int64    `json:"error_other_4xx_count"`
	ErrorOtherCount         int64    `json:"error_other_count"`
	HourScore               *float64 `json:"hour_score"`
	TopErrorCategory        string   `json:"top_error_category"`
	CacheHitRatePct         *float64 `json:"cache_hit_rate_pct,omitempty"`
	InputTokens             int64    `json:"input_tokens,omitempty"`
	CacheReadTokens         int64    `json:"cache_read_tokens,omitempty"`
	CacheCreationTokens     int64    `json:"cache_creation_tokens,omitempty"`
	CacheTotalInputTokens   int64    `json:"cache_total_input_tokens,omitempty"`
	OutputTokens            int64    `json:"output_tokens,omitempty"`
	TPSSampleCount          int64    `json:"tps_sample_count,omitempty"`
	TPSAvg                  *float64 `json:"tps_avg,omitempty"`
	TPSP50                  *float64 `json:"tps_p50,omitempty"`
}

// PeriodStats aggregates one of the 4 operational time-of-day periods:
// night (00-06), morning (06-12), afternoon_peak (12-18), evening_peak (18-24).
type PeriodStats struct {
	Period                string   `json:"period"`
	Label                 string   `json:"label"`
	TotalRequests         int64    `json:"total_requests"`
	SuccessCount          int64    `json:"success_count"`
	ErrorCount            int64    `json:"error_count"`
	ExemptErrorCount      int64    `json:"exempt_error_count"`
	SharePct              float64  `json:"share_pct"`
	ErrorRatePct          *float64 `json:"error_rate_pct"`
	HardErrorRatePct      *float64 `json:"hard_error_rate_pct"`
	TTFTP95Ms             *int     `json:"ttft_p95_ms"`
	PeriodScore           *float64 `json:"period_score"`
	CacheHitRatePct       *float64 `json:"cache_hit_rate_pct,omitempty"`
	CacheReadTokens       int64    `json:"cache_read_tokens,omitempty"`
	CacheTotalInputTokens int64    `json:"cache_total_input_tokens,omitempty"`
	OutputTokens          int64    `json:"output_tokens,omitempty"`
	TPSSampleCount        int64    `json:"tps_sample_count,omitempty"`
	TPSAvg                *float64 `json:"tps_avg,omitempty"`
	TPSP50                *float64 `json:"tps_p50,omitempty"`
}

// RechargeRecommendation encodes the canonical 4-tier + neutral recharge decision.
type RechargeRecommendation struct {
	Tier                string   `json:"tier"`       // strong_topup | maintain | reduce_observe | stop_topup | insufficient_data | excluded_disabled
	Label               string   `json:"label"`      // Chinese human-readable label
	Grade               string   `json:"grade"`      // S | A | B | C | D | N/A
	Confidence          string   `json:"confidence"` // high | medium | low | insufficient_data
	VolumeTier          string   `json:"volume_tier"`
	BaseQualityTier     string   `json:"base_quality_tier"`
	FinOpsGuardrail     string   `json:"finops_guardrail"`
	TierChangedByFinOps bool     `json:"tier_changed_by_finops"`
	ROIPriorityTag      string   `json:"roi_priority_tag"`
	Reasons             []string `json:"reasons"`
}

// DailyAccountTotals summarizes full-day throughput, error rates, latency, and scheduled tests.
type DailyAccountTotals struct {
	TotalRequests            int64     `json:"total_requests"`
	SuccessCount             int64     `json:"success_count"`
	ErrorCount               int64     `json:"error_count"`
	ExemptErrorCount         int64     `json:"exempt_error_count"`
	ClientVisibleErrorCount  int64     `json:"client_visible_error_count"`
	RecoveredFailoverCount   int64     `json:"recovered_failover_count"`
	AvailabilityPct          *float64  `json:"availability_pct"`
	ErrorRatePct             *float64  `json:"error_rate_pct"`
	HardErrorRatePct         *float64  `json:"hard_error_rate_pct"`
	FailoverBleedRatePct     *float64  `json:"failover_bleed_rate_pct"`
	TTFTAvgMs                *int      `json:"ttft_avg_ms"`
	TTFTP50Ms                *int      `json:"ttft_p50_ms"`
	TTFTP95Ms                *int      `json:"ttft_p95_ms"`
	DurationP50Ms            *int      `json:"duration_p50_ms"`
	DurationP95Ms            *int      `json:"duration_p95_ms"`
	TestTotalCount           int64     `json:"test_total_count"`
	TestPassCount            int64     `json:"test_pass_count"`
	TestFailCount            int64     `json:"test_fail_count"`
	TestBalanceFailCount     int64     `json:"test_balance_fail_count,omitempty"`
	TestPassRatePct          *float64  `json:"test_pass_rate_pct"`
	LatencyMsAvg             *int64    `json:"latency_ms_avg"`
	LatencyMsP95             *int64    `json:"latency_ms_p95"`
	CacheHitRatePct          *float64  `json:"cache_hit_rate_pct,omitempty"`
	CacheEligibleHitRatePct  *float64  `json:"cache_eligible_hit_rate_pct,omitempty"`
	InputTokens              int64     `json:"input_tokens,omitempty"`
	CacheReadTokens          int64     `json:"cache_read_tokens,omitempty"`
	CacheCreationTokens      int64     `json:"cache_creation_tokens,omitempty"`
	CacheTotalInputTokens    int64     `json:"cache_total_input_tokens,omitempty"`
	CacheEligibleRequests    int64     `json:"cache_eligible_requests,omitempty"`
	CacheEligibleInputTokens int64     `json:"cache_eligible_input_tokens,omitempty"`
	OutputTokens             int64     `json:"output_tokens,omitempty"`
	TPSSampleCount           int64     `json:"tps_sample_count,omitempty"`
	TPSAvg                   *float64  `json:"tps_avg,omitempty"`
	TPSP50                   *float64  `json:"tps_p50,omitempty"`
	TPSEffective             *float64  `json:"tps_effective,omitempty"`
	TPSSource                string    `json:"tps_source,omitempty"`
	TPSOutputTokens          int64     `json:"tps_output_tokens,omitempty"`
	TPSDecodeMs              int64     `json:"tps_decode_ms,omitempty"`
	TPSPenalty               float64   `json:"tps_penalty,omitempty"`
	TTFTPenalty              float64   `json:"ttft_penalty,omitempty"`
	ModelTTFTRatio           *float64  `json:"model_ttft_ratio,omitempty"`
	ActualCost               *MicroUSD `json:"actual_cost"`
	AccountCost              *MicroUSD `json:"account_cost"`
	GrossMargin              *MicroUSD `json:"gross_margin"`
	GrossMarginPct           *float64  `json:"gross_margin_pct"`
	ROIPct                   *float64  `json:"roi_pct"`
}

// DailyStabilityMetrics captures 24h & 4-period stability and peak-hour degradation.
type DailyStabilityMetrics struct {
	ActiveHours           int      `json:"active_hours"`
	HealthyHours          int      `json:"healthy_hours"`
	DegradedHours         int      `json:"degraded_hours"`
	UnhealthyHours        int      `json:"unhealthy_hours"`
	HourlyPassRatio       float64  `json:"hourly_pass_ratio"`
	PeriodCV              float64  `json:"period_cv"`
	PeakDropScore         float64  `json:"peak_drop_score"`
	PeakHourDegradation   bool     `json:"peak_hour_degradation"`
	WorstHour             *int     `json:"worst_hour"`
	WorstHourErrorRatePct *float64 `json:"worst_hour_error_rate_pct"`
	WorstPeriod           string   `json:"worst_period"`
	StabilityScore        float64  `json:"stability_score"`
}

// DailyAnomalyAttribution explains top error buckets, burst hours, and failover bleed.
type DailyAnomalyAttribution struct {
	PrimaryCategory     string   `json:"primary_category"`
	ErrorAuthCount      int64    `json:"error_auth_count"`
	ErrorTimeoutCount   int64    `json:"error_timeout_count"`
	Error5xxCount       int64    `json:"error_5xx_count"`
	Error429Count       int64    `json:"error_429_count"`
	ErrorOther4xxCount  int64    `json:"error_other_4xx_count"`
	ErrorOtherCount     int64    `json:"error_other_count"`
	ExemptErrorCount    int64    `json:"exempt_error_count"`
	BurstHours          []int    `json:"burst_hours"`
	FailoverBleedMasked bool     `json:"failover_bleed_masked"`
	Summary             string   `json:"summary"`
	AttributionNotes    []string `json:"attribution_notes"`
}

// DailyAccountReport is one account's full daily evaluation entry.
type DailyAccountReport struct {
	AccountID              int64                   `json:"account_id"`
	Name                   string                  `json:"name"`
	Platform               string                  `json:"platform"`
	Type                   string                  `json:"type"`
	Status                 string                  `json:"status"`
	IsDeleted              bool                    `json:"is_deleted,omitempty"`
	CurrentPriority        int                     `json:"current_priority"`
	DailyScore             *float64                `json:"daily_score"`
	DailyGrade             string                  `json:"daily_grade"`
	RankOverall            *int                    `json:"rank_overall"`
	RankInPlatform         *int                    `json:"rank_in_platform"`
	PlatformPercentile     *float64                `json:"platform_percentile"`
	RechargeRecommendation RechargeRecommendation  `json:"recharge_recommendation"`
	Totals                 DailyAccountTotals      `json:"totals"`
	Stability              DailyStabilityMetrics   `json:"stability"`
	Periods                []PeriodStats           `json:"periods"`
	Hourly                 []HourlyAccountBucket   `json:"hourly"`
	AnomalyAttribution     DailyAnomalyAttribution `json:"anomaly_attribution"`
}

// DailyPoolSummary holds aggregate pool KPIs for a daily report.
type DailyPoolSummary struct {
	TotalAccounts           int            `json:"total_accounts"`
	ActiveAccountsWithUsage int            `json:"active_accounts_with_usage"`
	TotalRequests           int64          `json:"total_requests"`
	TotalSuccess            int64          `json:"total_success"`
	TotalErrors             int64          `json:"total_errors"`
	ExemptErrorCount        int64          `json:"exempt_error_count"`
	OverallSuccessRatePct   *float64       `json:"overall_success_rate_pct"`
	OverallCacheHitRatePct  *float64       `json:"overall_cache_hit_rate_pct,omitempty"`
	TotalCacheReadTokens    int64          `json:"total_cache_read_tokens,omitempty"`
	TotalCacheInputTokens   int64          `json:"total_cache_input_tokens,omitempty"`
	OverallTPSAvg           *float64       `json:"overall_tps_avg,omitempty"`
	TPSP50                  *float64       `json:"tps_p50,omitempty"`
	TTFTP95Ms               *int           `json:"ttft_p95_ms,omitempty"`
	TotalTPSOutputTokens    int64          `json:"total_tps_output_tokens,omitempty"`
	TotalTPSDecodeMs        int64          `json:"total_tps_decode_ms,omitempty"`
	LowTPSAccounts          int            `json:"low_tps_accounts,omitempty"`
	AvgDailyScore           *float64       `json:"avg_daily_score"`
	TierCounts              map[string]int `json:"tier_counts"`
	ActualCost              *MicroUSD      `json:"actual_cost"`
	AccountCost             *MicroUSD      `json:"account_cost"`
	GrossMargin             *MicroUSD      `json:"gross_margin"`
	GrossMarginPct          *float64       `json:"gross_margin_pct"`
	ROIPct                  *float64       `json:"roi_pct"`
	HighROIPriorityAccounts int            `json:"high_roi_priority_accounts"`
	NegativeMarginAccounts  int            `json:"negative_margin_accounts"`
	DeepInversionAccounts   int            `json:"deep_inversion_accounts"`
}

// DailyReport is persisted in PLUGIN_DATA_DIR/scoring/daily/YYYY-MM-DD.json and returned by GET /daily.
type DailyReport struct {
	SchemaVersion          int                        `json:"schema_version"`
	Date                   string                     `json:"date"`
	Timezone               string                     `json:"timezone"`
	DayStartUTC            string                     `json:"day_start_utc"`
	DayEndUTC              string                     `json:"day_end_utc"`
	GeneratedAt            string                     `json:"generated_at"`
	IsPartialDay           bool                       `json:"is_partial_day"`
	IsFinalized            bool                       `json:"is_finalized"`
	CacheHit               bool                       `json:"cache_hit"`
	ScoringScope           string                     `json:"scoring_scope,omitempty"`
	ActiveDimensions       []string                   `json:"active_dimensions,omitempty"`
	RealtimeProfileHash    string                     `json:"realtime_profile_hash,omitempty"`
	DailyPolicyHash        string                     `json:"daily_policy_hash,omitempty"`
	FinOpsCapability       string                     `json:"finops_capability"`
	FinOps                 FinOpsMetadata             `json:"finops"`
	DataCompleteness       telemetry.DataCompleteness `json:"data_completeness"`
	ExactQuantilesDegraded bool                       `json:"exact_quantiles_degraded,omitempty"`
	ExactQuantilesWarning  string                     `json:"exact_quantiles_warning,omitempty"`
	PoolSummary            DailyPoolSummary           `json:"pool_summary"`
	PeriodSummary          []PeriodStats              `json:"period_summary"`
	ByGroup                []FinOpsGroupBreakdown     `json:"by_group"`
	ByModel                []FinOpsModelBreakdown     `json:"by_model"`
	Accounts               []DailyAccountReport       `json:"accounts"`
}

// DailyDateIndexItem summarizes one cached daily snapshot for GET /daily/dates.
type DailyDateIndexItem struct {
	Date          string   `json:"date"`
	Timezone      string   `json:"timezone"`
	GeneratedAt   string   `json:"generated_at"`
	IsFinalized   bool     `json:"is_finalized"`
	AccountCount  int      `json:"account_count"`
	AvgDailyScore *float64 `json:"avg_daily_score"`
}

// DailyBuildInput supplies all raw data needed by BuildDailyReport (pure Go).
type DailyBuildInput struct {
	AccountGroupIDs      map[int64][]int64
	Date                 string
	Timezone             string
	DayStart             time.Time
	DayEnd               time.Time
	Now                  time.Time
	OpsMonitoringEnabled bool
	Config               telemetry.AccountQualityConfig
	Accounts             []telemetry.AccountRuntimeRow
	HourlyUsage          map[int64][]HourlyUsageRow
	HourlyErrors         map[int64][]HourlyErrorRow
	ScheduledTests       map[int64]ScheduledTestAggRow
	ManualSamples        map[int64][]ManualLatencySample
	ModelStats           []AccountModelStatsRow
	ExactQuantiles       []ExactUsageQuantileRow
	FinOpsBreakdown      *DailyFinOpsBreakdown
	FinOpsCapability     string
	FinOpsFormula        string
}

// -----------------------------------------------------------------------------
// Unified Period Evaluation Report Types (period.go)
// -----------------------------------------------------------------------------

// Period preset identifiers.
const (
	PeriodPresetToday     = "today"
	PeriodPresetYesterday = "yesterday"
	PeriodPreset7D        = "7d"
	PeriodPresetThisWeek  = "this_week"
	PeriodPreset30D       = "30d"
	PeriodPresetThisMonth = "this_month"
	PeriodPresetCustom    = "custom"

	TrendDirectionImproving = "improving"
	TrendDirectionDeclining = "declining"
	TrendDirectionStable    = "stable"
)

// PeriodPoolDayBucket summarizes pool-wide performance for one calendar day in a period.
type PeriodPoolDayBucket struct {
	Date              string    `json:"date"`
	IsPartialDay      bool      `json:"is_partial_day"`
	IsFinalized       bool      `json:"is_finalized"`
	TotalRequests     int64     `json:"total_requests"`
	SuccessCount      int64     `json:"success_count"`
	ErrorCount        int64     `json:"error_count"`
	ExemptErrorCount  int64     `json:"exempt_error_count"`
	ErrorRatePct      *float64  `json:"error_rate_pct"`
	AvailabilityPct   *float64  `json:"availability_pct"`
	TTFTP95Ms         *int      `json:"ttft_p95_ms"`
	CacheHitRatePct   *float64  `json:"cache_hit_rate_pct,omitempty"`
	TPSAvg            *float64  `json:"tps_avg,omitempty"`
	AvgDailyScore     *float64  `json:"avg_daily_score"`
	ActiveAccounts    int       `json:"active_accounts"`
	HealthyAccounts   int       `json:"healthy_accounts"`
	DegradedAccounts  int       `json:"degraded_accounts"`
	UnhealthyAccounts int       `json:"unhealthy_accounts"`
	ActualCost        *MicroUSD `json:"actual_cost"`
	AccountCost       *MicroUSD `json:"account_cost"`
	GrossMargin       *MicroUSD `json:"gross_margin"`
	GrossMarginPct    *float64  `json:"gross_margin_pct"`
	ROIPct            *float64  `json:"roi_pct"`
}

// PeriodAccountTotals holds period re-aggregated metrics across all calendar days in range.
type PeriodAccountTotals struct {
	TotalRequests            int64     `json:"total_requests"`
	SuccessCount             int64     `json:"success_count"`
	ErrorCount               int64     `json:"error_count"`
	ExemptErrorCount         int64     `json:"exempt_error_count"`
	ClientVisibleErrorCount  int64     `json:"client_visible_error_count"`
	RecoveredFailoverCount   int64     `json:"recovered_failover_count"`
	AvailabilityPct          *float64  `json:"availability_pct"`
	ErrorRatePct             *float64  `json:"error_rate_pct"`
	HardErrorRatePct         *float64  `json:"hard_error_rate_pct"`
	Rate429Pct               *float64  `json:"rate_429_pct"`
	FailoverBleedRatePct     *float64  `json:"failover_bleed_rate_pct"`
	TTFTAvgMs                *int      `json:"ttft_avg_ms"`
	TTFTP50Ms                *int      `json:"ttft_p50_ms"`
	TTFTP95Ms                *int      `json:"ttft_p95_ms"`
	DurationP50Ms            *int      `json:"duration_p50_ms"`
	DurationP95Ms            *int      `json:"duration_p95_ms"`
	TestTotalCount           int64     `json:"test_total_count"`
	TestPassCount            int64     `json:"test_pass_count"`
	TestFailCount            int64     `json:"test_fail_count"`
	TestBalanceFailCount     int64     `json:"test_balance_fail_count,omitempty"`
	TestPassRatePct          *float64  `json:"test_pass_rate_pct"`
	LatencyMsAvg             *int64    `json:"latency_ms_avg"`
	LatencyMsP95             *int64    `json:"latency_ms_p95"`
	CacheHitRatePct          *float64  `json:"cache_hit_rate_pct,omitempty"`
	CacheEligibleHitRatePct  *float64  `json:"cache_eligible_hit_rate_pct,omitempty"`
	InputTokens              int64     `json:"input_tokens,omitempty"`
	CacheReadTokens          int64     `json:"cache_read_tokens,omitempty"`
	CacheCreationTokens      int64     `json:"cache_creation_tokens,omitempty"`
	CacheTotalInputTokens    int64     `json:"cache_total_input_tokens,omitempty"`
	CacheEligibleRequests    int64     `json:"cache_eligible_requests,omitempty"`
	CacheEligibleInputTokens int64     `json:"cache_eligible_input_tokens,omitempty"`
	OutputTokens             int64     `json:"output_tokens,omitempty"`
	TPSSampleCount           int64     `json:"tps_sample_count,omitempty"`
	TPSAvg                   *float64  `json:"tps_avg,omitempty"`
	TPSP50                   *float64  `json:"tps_p50,omitempty"`
	TPSEffective             *float64  `json:"tps_effective,omitempty"`
	TPSSource                string    `json:"tps_source,omitempty"`
	TPSOutputTokens          int64     `json:"tps_output_tokens,omitempty"`
	TPSDecodeMs              int64     `json:"tps_decode_ms,omitempty"`
	TPSPenalty               float64   `json:"tps_penalty,omitempty"`
	TTFTPenalty              float64   `json:"ttft_penalty,omitempty"`
	ModelTTFTRatio           *float64  `json:"model_ttft_ratio,omitempty"`
	ActualCost               *MicroUSD `json:"actual_cost"`
	AccountCost              *MicroUSD `json:"account_cost"`
	GrossMargin              *MicroUSD `json:"gross_margin"`
	GrossMarginPct           *float64  `json:"gross_margin_pct"`
	ROIPct                   *float64  `json:"roi_pct"`
}

// CrossDayStability measures cross-day consistency, dispersion, and trend over a period.
type CrossDayStability struct {
	TotalDays       int      `json:"total_days"`
	ActiveDays      int      `json:"active_days"`
	QualifiedDays   int      `json:"qualified_days"`
	HealthyDays     int      `json:"healthy_days"`
	DegradedDays    int      `json:"degraded_days"`
	UnhealthyDays   int      `json:"unhealthy_days"`
	HealthyDayRatio float64  `json:"healthy_day_ratio"`
	ScoreMean       *float64 `json:"score_mean"`
	ScoreStddev     float64  `json:"score_stddev"`
	ScoreCV         float64  `json:"score_cv"`
	WorstDay        string   `json:"worst_day,omitempty"`
	WorstDayScore   *float64 `json:"worst_day_score"`
	BestDay         string   `json:"best_day,omitempty"`
	BestDayScore    *float64 `json:"best_day_score"`
	TrendDelta      float64  `json:"trend_delta"`
	TrendDirection  string   `json:"trend_direction"`
	StabilityScore  float64  `json:"stability_score"`
}

// PeriodAccountDayPoint represents one calendar day in an account's daily series.
type PeriodAccountDayPoint struct {
	Date             string    `json:"date"`
	TotalRequests    int64     `json:"total_requests"`
	SuccessCount     int64     `json:"success_count"`
	ErrorCount       int64     `json:"error_count"`
	ExemptErrorCount int64     `json:"exempt_error_count"`
	ErrorRatePct     *float64  `json:"error_rate_pct"`
	HardErrorRatePct *float64  `json:"hard_error_rate_pct"`
	Error429Count    int64     `json:"error_429_count"`
	AvailabilityPct  *float64  `json:"availability_pct"`
	TTFTP95Ms        *int      `json:"ttft_p95_ms"`
	CacheHitRatePct  *float64  `json:"cache_hit_rate_pct,omitempty"`
	TPSAvg           *float64  `json:"tps_avg,omitempty"`
	DailyScore       *float64  `json:"daily_score"`
	DailyGrade       string    `json:"daily_grade"`
	Tier             string    `json:"tier"`
	TopErrorCategory string    `json:"top_error_category"`
	ActualCost       *MicroUSD `json:"actual_cost"`
	AccountCost      *MicroUSD `json:"account_cost"`
	GrossMargin      *MicroUSD `json:"gross_margin"`
	GrossMarginPct   *float64  `json:"gross_margin_pct"`
	ROIPct           *float64  `json:"roi_pct"`
}

// PeriodAccountReport holds one account's full multi-day period evaluation entry.
type PeriodAccountReport struct {
	AccountID              int64                   `json:"account_id"`
	Name                   string                  `json:"name"`
	Platform               string                  `json:"platform"`
	Type                   string                  `json:"type"`
	Status                 string                  `json:"status"`
	IsDeleted              bool                    `json:"is_deleted,omitempty"`
	CurrentPriority        int                     `json:"current_priority"`
	PeriodScore            *float64                `json:"period_score"`
	PeriodGrade            string                  `json:"period_grade"`
	RankOverall            *int                    `json:"rank_overall"`
	RankInPlatform         *int                    `json:"rank_in_platform"`
	PlatformPercentile     *float64                `json:"platform_percentile"`
	RechargeRecommendation RechargeRecommendation  `json:"recharge_recommendation"`
	Totals                 PeriodAccountTotals     `json:"totals"`
	CrossDayStability      CrossDayStability       `json:"cross_day_stability"`
	DailySeries            []PeriodAccountDayPoint `json:"daily_series"`
	AnomalyAttribution     DailyAnomalyAttribution `json:"anomaly_attribution"`
}

// PeriodPoolSummary holds aggregate pool KPIs for a period report.
type PeriodPoolSummary struct {
	TotalAccounts           int            `json:"total_accounts"`
	ActiveAccountsWithUsage int            `json:"active_accounts_with_usage"`
	TotalRequests           int64          `json:"total_requests"`
	TotalSuccess            int64          `json:"total_success"`
	TotalErrors             int64          `json:"total_errors"`
	TotalExemptErrors       int64          `json:"total_exempt_errors"`
	OverallSuccessRatePct   *float64       `json:"overall_success_rate_pct"`
	OverallErrorRatePct     *float64       `json:"overall_error_rate_pct"`
	OverallCacheHitRatePct  *float64       `json:"overall_cache_hit_rate_pct,omitempty"`
	TotalCacheReadTokens    int64          `json:"total_cache_read_tokens,omitempty"`
	TotalCacheInputTokens   int64          `json:"total_cache_input_tokens,omitempty"`
	OverallTPSAvg           *float64       `json:"overall_tps_avg,omitempty"`
	TPSP50                  *float64       `json:"tps_p50,omitempty"`
	TTFTP95Ms               *int           `json:"ttft_p95_ms,omitempty"`
	TotalTPSOutputTokens    int64          `json:"total_tps_output_tokens,omitempty"`
	TotalTPSDecodeMs        int64          `json:"total_tps_decode_ms,omitempty"`
	LowTPSAccounts          int            `json:"low_tps_accounts,omitempty"`
	AvgPeriodScore          *float64       `json:"avg_period_score"`
	TierCounts              map[string]int `json:"tier_counts"`
	ActualCost              *MicroUSD      `json:"actual_cost"`
	AccountCost             *MicroUSD      `json:"account_cost"`
	GrossMargin             *MicroUSD      `json:"gross_margin"`
	GrossMarginPct          *float64       `json:"gross_margin_pct"`
	ROIPct                  *float64       `json:"roi_pct"`
	HighROIPriorityAccounts int            `json:"high_roi_priority_accounts"`
	NegativeMarginAccounts  int            `json:"negative_margin_accounts"`
	DeepInversionAccounts   int            `json:"deep_inversion_accounts"`
}

// PeriodReport is returned by GET /api/plugins/account-quality/period.
type PeriodReport struct {
	SchemaVersion          int                        `json:"schema_version"`
	Preset                 string                     `json:"preset"`
	StartDate              string                     `json:"start_date"`
	EndDate                string                     `json:"end_date"`
	DaysCount              int                        `json:"days_count"`
	Timezone               string                     `json:"timezone"`
	GeneratedAt            string                     `json:"generated_at"`
	IncludesPartialToday   bool                       `json:"includes_partial_today"`
	CacheHit               bool                       `json:"cache_hit"`
	ScoringScope           string                     `json:"scoring_scope,omitempty"`
	ActiveDimensions       []string                   `json:"active_dimensions,omitempty"`
	FinOpsCapability       string                     `json:"finops_capability"`
	FinOps                 FinOpsMetadata             `json:"finops"`
	DataCompleteness       telemetry.DataCompleteness `json:"data_completeness"`
	ExactQuantilesDegraded bool                       `json:"exact_quantiles_degraded,omitempty"`
	ExactQuantilesWarning  string                     `json:"exact_quantiles_warning,omitempty"`
	PoolSummary            PeriodPoolSummary          `json:"pool_summary"`
	DailyTrend             []PeriodPoolDayBucket      `json:"daily_trend"`
	ByGroup                []FinOpsGroupBreakdown     `json:"by_group"`
	ByModel                []FinOpsModelBreakdown     `json:"by_model"`
	Accounts               []PeriodAccountReport      `json:"accounts"`
}

// PeriodBuildInput supplies all inputs needed by BuildPeriodReport (pure Go).
type PeriodBuildInput struct {
	AccountGroupIDs map[int64][]int64
	Preset          string
	StartDate       string
	EndDate         string
	Dates           []string
	Timezone        string
	Now             time.Time
	Config          telemetry.AccountQualityConfig
	Accounts        []telemetry.AccountRuntimeRow
	DailyReports    []*DailyReport
	ExactQuantiles  []ExactUsageQuantileRow
}

// -----------------------------------------------------------------------------
// Priority Sync & Audit Types (sync_client.go, scheduler.go, store.go)
// -----------------------------------------------------------------------------

// ForwardedAuth carries verified admin credentials from an incoming HTTP request
// for manual priority apply against Sub2API Admin API.
type ForwardedAuth struct {
	AuthType    string // "bearer" | "api_key" | "ctl_token" | "scheduler"
	BearerToken string
	APIKey      string
}

// PriorityChangePlan describes one planned priority (and optional schedulable) mutation before execution.
type PriorityChangePlan struct {
	Causal            *CausalSnapshot
	emergency         bool
	AccountID         int64
	AccountName       string
	OldPriority       int
	NewPriority       int
	PriorityDelta     int
	OldSchedulable    bool
	TargetSchedulable *bool // nil => do not mutate schedulable; non-nil => toggle via POST /admin/accounts/{id}/schedulable
	DynamicScore      float64
	Action            string
	SkipReason        string // non-empty => skipped without calling Sub2API
}

// PriorityApplyChange records the per-account outcome of a dry-run or live apply.
type PriorityApplyChange struct {
	Causal             *CausalSnapshot `json:"causal,omitempty"`
	AccountID          int64           `json:"account_id"`
	AccountName        string          `json:"account_name"`
	OldPriority        int             `json:"old_priority"`
	NewPriority        int             `json:"new_priority"`
	PriorityDelta      int             `json:"priority_delta"`
	OldSchedulable     *bool           `json:"old_schedulable,omitempty"`
	NewSchedulable     *bool           `json:"new_schedulable,omitempty"`
	SchedulableChanged bool            `json:"schedulable_changed,omitempty"`
	PriorityApplied    *bool           `json:"priority_applied,omitempty"`
	SchedulableApplied *bool           `json:"schedulable_applied,omitempty"`
	DynamicScore       float64         `json:"dynamic_score"`
	Status             string          `json:"status"` // "applied" | "partial_failed" | "dry_run" | "skipped" | "failed"
	Reason             string          `json:"reason"`
	HTTPStatus         int             `json:"http_status"`
}

// PriorityApplyRequest is the POST body for /api/plugins/account-quality/scheduling/apply.
type PriorityApplyRequest struct {
	DryRun              *bool   `json:"dry_run,omitempty"`
	AccountIDs          []int64 `json:"account_ids,omitempty"`
	ForceIgnoreCooldown bool    `json:"force_ignore_cooldown,omitempty"`
	Reason              string  `json:"reason,omitempty"`
}

// PriorityAuditSummary counts per-status outcomes in a priority sync run.
type PriorityAuditSummary struct {
	TotalEvaluated int `json:"total_evaluated"`
	Eligible       int `json:"eligible"`
	Applied        int `json:"applied"`
	DryRunPlanned  int `json:"dry_run_planned"`
	Skipped        int `json:"skipped"`
	Failed         int `json:"failed"`
	PartialFailed  int `json:"partial_failed,omitempty"`
}

// PriorityAuditRecord is returned by POST /scheduling/apply and appended to priority-audit.jsonl.
type PriorityAuditRecord struct {
	SchemaVersion       int      `json:"schema_version,omitempty"`
	AlgorithmVersion    string   `json:"algorithm_version,omitempty"`
	ForcedFloorOverride bool     `json:"forced_floor_override,omitempty"`
	ConfigVersionBefore *int64   `json:"config_version_before,omitempty"`
	ConfigVersionAfter  *int64   `json:"config_version_after,omitempty"`
	ChangedSections     []string `json:"changed_sections,omitempty"`   // e.g. ["scoring.v2", "scoring.group_policies"]
	ChangedGroupKeys    []string `json:"changed_group_keys,omitempty"` // e.g. ["group:12"]
	HighRiskAck         bool     `json:"high_risk_ack,omitempty"`

	InterventionAction      string                       `json:"intervention_action,omitempty"`
	ForcedBlackoutOverride  bool                         `json:"forced_blackout_override,omitempty"`
	IdempotencyKey          string                       `json:"idempotency_key,omitempty"`
	PinnedState             *bool                        `json:"pinned_state,omitempty"`
	ClearedFields           []string                     `json:"cleared_fields,omitempty"`
	WatermarksSet           []string                     `json:"watermarks_set,omitempty"`
	InterventionFingerprint string                       `json:"intervention_fingerprint,omitempty"`
	InterventionResult      *AccountInterventionResponse `json:"intervention_result,omitempty"`

	RunID                string                `json:"run_id"`
	ExecutedAt           string                `json:"executed_at"`
	Trigger              string                `json:"trigger"` // "manual" | "auto" | "rollback"
	DryRun               bool                  `json:"dry_run"`
	ActorAuthType        string                `json:"actor_auth_type"`
	Reason               string                `json:"reason"`
	RollbackOfRunID      string                `json:"rollback_of_run_id,omitempty"`
	RolledBackByRunID    string                `json:"rolled_back_by_run_id,omitempty"`
	RolledBackByRunIDs   []string              `json:"rolled_back_by_run_ids,omitempty"`
	RolledBackAccountIDs []int64               `json:"rolled_back_account_ids,omitempty"`
	RollbackStatus       string                `json:"rollback_status,omitempty"` // "" | "partial" | "full"
	ActiveDimensions     []string              `json:"active_dimensions,omitempty"`
	DimensionProfile     string                `json:"dimension_profile,omitempty"`
	EffectiveWeights     map[string]float64    `json:"effective_weights,omitempty"`
	ScoringProfileHash   string                `json:"scoring_profile_hash,omitempty"`
	PersistenceWarnings  []string              `json:"persistence_warnings,omitempty"`
	Summary              PriorityAuditSummary  `json:"summary"`
	Changes              []PriorityApplyChange `json:"changes"`
}

// AuditRollbackState summarizes a target audit run and all prior successful live rollbacks against it.
type AuditRollbackState struct {
	Target             *PriorityAuditRecord
	RollbackRunIDs     []string         // newest first; live rollbacks with >= 1 applied account
	RolledBackAccounts map[int64]string // account_id -> latest live rollback run_id
}

// AuditListOptions filters and paginates GET /api/plugins/account-quality/scheduling/audit.
type AuditListOptions struct {
	ChangesOnly bool
	GuardTag    string
	AccountID   *int64
	Limit       int
	Offset      int
	Trigger     string // "" | "all" | "auto" | "manual" | "rollback"
}

// AuditListResult holds paginated audit entries along with total match count and pagination metadata.
type AuditListResult struct {
	ChangesOnly bool                `json:"changes_only"`
	GuardTag    string              `json:"guard_tag,omitempty"`
	Heartbeat   *AuditHeartbeatInfo `json:"heartbeat,omitempty"`
	AccountID   *int64              `json:"account_id,omitempty"`

	Limit          int                   `json:"limit"`
	Offset         int                   `json:"offset"`
	Trigger        string                `json:"trigger"`
	TotalReturned  int                   `json:"total_returned"`
	TotalAvailable int                   `json:"total_available"`
	HasMore        bool                  `json:"has_more"`
	Entries        []PriorityAuditRecord `json:"entries"`
}

// PriorityRollbackRequest is the POST body for /api/plugins/account-quality/scheduling/rollback.
// DryRun defaults to true (fail-closed preview) when omitted/nil.
type PriorityRollbackRequest struct {
	RunID         string  `json:"run_id"`
	AccountIDs    []int64 `json:"account_ids,omitempty"`
	DryRun        *bool   `json:"dry_run,omitempty"`
	PauseAutoMode *bool   `json:"pause_auto_mode,omitempty"`
	PinRolledBack bool    `json:"pin_rolled_back,omitempty"`
	Reason        string  `json:"reason,omitempty"`
	// Optional UI aliases for cross-client compatibility when canonical fields are omitted.
	PauseAutoSync *bool `json:"pause_auto_sync,omitempty"`
	PinAffected   *bool `json:"pin_affected,omitempty"`
}

// EffectiveDryRun returns true (safe fail-closed preview) unless dry_run is explicitly set to false.
func (r PriorityRollbackRequest) EffectiveDryRun() bool {
	if r.DryRun == nil {
		return true
	}
	return *r.DryRun
}

// EffectivePauseAutoMode returns true unless pause_auto_mode (or pause_auto_sync) is explicitly false.
func (r PriorityRollbackRequest) EffectivePauseAutoMode() bool {
	if r.PauseAutoMode != nil {
		return *r.PauseAutoMode
	}
	if r.PauseAutoSync != nil {
		return *r.PauseAutoSync
	}
	return true
}

// EffectivePinRolledBack returns true when pin_rolled_back (or pin_affected) is enabled.
func (r PriorityRollbackRequest) EffectivePinRolledBack() bool {
	if r.PinRolledBack {
		return true
	}
	return r.PinAffected != nil && *r.PinAffected
}

// PriorityRollbackResponse is returned by POST /api/plugins/account-quality/scheduling/rollback.
type PriorityRollbackResponse struct {
	RunID                     string                `json:"run_id,omitempty"`
	TargetRunID               string                `json:"target_run_id"`
	ExecutedAt                string                `json:"executed_at"`
	DryRun                    bool                  `json:"dry_run"`
	ActorAuthType             string                `json:"actor_auth_type"`
	Reason                    string                `json:"reason"`
	SchedulingModeBefore      string                `json:"scheduling_mode_before,omitempty"`
	SchedulingModeAfter       string                `json:"scheduling_mode_after,omitempty"`
	PausedAutoMode            bool                  `json:"paused_auto_mode"`
	AutoModePauseRequested    bool                  `json:"auto_mode_pause_requested"`
	PinnedAccountIDs          []int64               `json:"pinned_account_ids"`
	NewlyPinnedAccountIDs     []int64               `json:"newly_pinned_account_ids,omitempty"`
	SkippedPinAccountIDs      []int64               `json:"skipped_pin_account_ids,omitempty"`
	AlreadyRolledBackAccounts map[int64]string      `json:"already_rolled_back_accounts,omitempty"`
	SkippedAlreadyRolledBack  []int64               `json:"skipped_already_rolled_back,omitempty"`
	GuardrailWarnings         []string              `json:"guardrail_warnings,omitempty"`
	PersistenceWarnings       []string              `json:"persistence_warnings,omitempty"`
	Aborted                   bool                  `json:"aborted,omitempty"`
	AbortReason               string                `json:"abort_reason,omitempty"`
	Summary                   PriorityAuditSummary  `json:"summary"`
	Changes                   []PriorityApplyChange `json:"changes"`
}

// PrioritySyncClient abstracts Sub2API Admin API priority updates for testing & service wiring.
type PrioritySyncClient interface {
	HasDefaultAPIKey() bool
	ExecutePriorityPlan(
		ctx context.Context,
		plan []PriorityChangePlan,
		auth ForwardedAuth,
		dryRun bool,
	) ([]PriorityApplyChange, error)
}

// RuntimeAdminKeyManager is an optional capability implemented by Sub2APIAdminClient
// for managing a UI-configured Admin API Key at runtime without container restarts.
type RuntimeAdminKeyManager interface {
	SetRuntimeAPIKey(key string)
	AdminKeyInfo() (source string, masked string, uiConfigured bool, envConfigured bool)
	VerifyAdminAPIKey(ctx context.Context, apiKey string) error
}

// AdminKeyStatus is returned by GET/PUT/DELETE /api/plugins/account-quality/scheduling/admin-key.
// It NEVER contains the plaintext API key.
type AdminKeyStatus struct {
	Configured     bool   `json:"configured"`
	Source         string `json:"source"` // "ui" | "env" | "none"
	MaskedKey      string `json:"masked_key"`
	UIConfigured   bool   `json:"ui_configured"`
	EnvConfigured  bool   `json:"env_configured"`
	AutoApplyReady bool   `json:"auto_apply_ready"`
	Verified       bool   `json:"verified,omitempty"`
}

// AdminKeyUpdateRequest is the PUT body for /api/plugins/account-quality/scheduling/admin-key.
type AdminKeyUpdateRequest struct {
	APIKey string `json:"api_key"`
	Verify *bool  `json:"verify,omitempty"`
}

// SchedulerRunner is the narrow interface required by background Scheduler.
type SchedulerRunner interface {
	RunScheduledTick(ctx context.Context) error
	RunHealthInspectTick(ctx context.Context) error
	AutoApplyReady() bool
}

// -----------------------------------------------------------------------------
// Read-Only Alerting Tick Snapshot & Observer (Decoupled from internal/alerting)
// -----------------------------------------------------------------------------

// AccountAlertSignal carries read-only per-account health & burst signals from an existing pool evaluation.
type AccountAlertSignal struct {
	ManualDrained, IsRateLimitedNow, IsOverloadedNow bool
	AccountID                                        int64
	Name                                             string
	Platform                                         string
	Status                                           string
	Schedulable                                      bool
	Priority                                         int
	GroupIDs                                         []int64
	GroupKeys                                        []string
	GroupNames                                       []string
	HealthState                                      string
	RawHealthState                                   string
	AssignedTier                                     string
	DynamicScore                                     float64
	ConfirmedAuthDead                                bool
	IsBalanceExhausted                               bool
	SevereTTFTCircuitBreak                           bool
	CircuitBrokenByPlugin                            bool
	CircuitBreakReason                               string
	CircuitBreakResumeAt                             *time.Time
	PriorityAction                                   string
	HysteresisStatus                                 string
	BurstFastDemote                                  bool
	BurstSuccesses                                   int64
	BurstHardErrors                                  int64
	BurstVisibleHardErrors                           int64
	ShortVisibleHardErrors                           int64
	ShortTotalRequests                               int64
	ShortSuccesses                                   int64
	ShortAuthErrors                                  int64
	LatestProbeStatus                                string
	ShortTTFTAvgMs                                   *int
	TTFTCircuitBreakAvgMs                            int
	TTFTCircuitBreakConfirmTicks                     int
	IsTempUnschedNow                                 bool
	ErrorMessage                                     string
	Reasons                                          []string
}

// GroupCapacitySignal aggregates available vs active account counts per scheduling group or platform.
type GroupCapacitySignal struct {
	Platform                                                                       string
	TotalConcurrency, AvailableConcurrency, ConcurrencyKnownCount                  int
	ConcurrencyCoverage, SLATier                                                   string
	EffectiveMinAvailAccounts                                                      *int
	EffectiveMinAvailRatio                                                         *float64
	EffectiveMinAvailConcurrency                                                   int
	EffectiveMinAvailConcurrencyRatio                                              *float64
	PolicyCustomized, HasCustomConcurrencyAbsFloor, HasCustomConcurrencyRatioFloor bool
	HardConcurrencyFloor                                                           int
	HardConcurrencyRatioPct                                                        float64
	TopUnavailableConcurrencyAccounts                                              []string

	GroupKey              string
	GroupID               *int64
	DisplayName           string
	TotalActiveAccounts   int
	AvailableAccounts     int
	DeadAccounts          int
	QuarantinedAccounts   int
	CircuitBrokenAccounts int
	UnavailableAccountIDs []int64
}

// TickSnapshot is an immutable deep-copied snapshot pushed to TickObserver AFTER releasing applyMu/hookMu.
type TickSnapshot struct {
	ObservedAt              time.Time
	Trigger                 string // "auto" | "health_inspect"
	Mode                    string // "auto" | "dry_run"
	OpsEnabled              bool
	Accounts                []AccountAlertSignal
	Groups                  []GroupCapacitySignal
	AutoApplyRunID          string
	AutoApplyError          string
	AutoApplyHTTPStatus     int
	AutoApplyEligible       int
	AutoApplyApplied        int
	AutoApplyFailed         int
	AutoApplyFailedIDs      []int64
	AutoApplyHealthVerified bool
}

// TickObserver receives read-only tick snapshots for decoupled proactive alerting.
type TickObserver interface {
	ObserveTick(snap TickSnapshot)
}

// -----------------------------------------------------------------------------
// Manual / External Latency Sample Ingestion Types (store.go / handler.go)
// -----------------------------------------------------------------------------

// ManualLatencySample is one operator/probe-ingested latency record persisted locally.
type ManualLatencySample struct {
	AccountID    int64     `json:"account_id"`
	LatencyMs    int64     `json:"latency_ms"`
	Status       string    `json:"status"` // "success" | "failed" | "error" | "timeout"
	Model        string    `json:"model,omitempty"`
	Source       string    `json:"source,omitempty"`
	ErrorMessage string    `json:"error_message,omitempty"`
	TestedAt     time.Time `json:"tested_at"`
}

// LatencySamplesFile is the root JSON schema of PLUGIN_DATA_DIR/latency-samples.json.
type LatencySamplesFile struct {
	SchemaVersion    int                              `json:"schema_version"`
	UpdatedAt        time.Time                        `json:"updated_at"`
	SamplesByAccount map[string][]ManualLatencySample `json:"samples_by_account"`
}

// WatermarkedFeatureRepository 仅供实时调度路径调用；daily.go / period.go / export.go
// 仅调用无水位线原方法，从编译期彻底阻断历史账本被水位线污染的可能。
type WatermarkedFeatureRepository interface {
	QueryErrorsMultiWindowBatchWithWatermarks(
		ctx context.Context,
		accountIDs []int64,
		longStart, medStart, shortStart, end time.Time,
		includeRecovered, exemptNonUpstream bool,
		authWatermarks map[int64]time.Time,
	) (map[int64]MultiWindowErrorRow, error)

	QueryUsageMultiWindowBatchWithWatermarks(
		ctx context.Context,
		accountIDs []int64,
		longStart, medStart, shortStart, end time.Time,
		ttftSlowThresholdMs int,
		ttftWatermarks map[int64]time.Time,
	) (map[int64]MultiWindowUsageRow, error)

	QueryScheduledTestLatencyBatchWithWatermarks(
		ctx context.Context,
		accountIDs []int64,
		windowStart, windowEnd, latestLookback time.Time,
		authWatermarks map[int64]time.Time,
	) (map[int64]ScheduledTestAggRow, error)

	QueryAccountModelStatsBatchWithWatermarks(
		ctx context.Context,
		accountIDs []int64,
		start, end time.Time,
		ttftWatermarks map[int64]time.Time,
	) ([]AccountModelStatsRow, error)
}

// BlackoutOverrideGroupSignal 描述 manual_drain 强绕过防全灭时单个归零分组的实时快照。
type BlackoutOverrideGroupSignal struct {
	Platform           string
	FloorBreachRisk    bool     `json:"floor_breach_risk"`
	FloorBreachReasons []string `json:"floor_breach_reasons,omitempty"`

	GroupKey                   string  `json:"group_key"`
	GroupID                    *int64  `json:"group_id,omitempty"`
	DisplayName                string  `json:"display_name"`
	TotalActiveAccounts        int     `json:"total_active_accounts"`
	AvailableAccountsBefore    int     `json:"available_accounts_before"`
	AvailableAccountsAfter     int     `json:"available_accounts_after"`
	TotalConcurrency           *int    `json:"total_concurrency,omitempty"`
	AvailableConcurrencyBefore *int    `json:"available_concurrency_before,omitempty"`
	AvailableConcurrencyAfter  *int    `json:"available_concurrency_after,omitempty"`
	DeadAccounts               int     `json:"dead_accounts"`
	QuarantinedAccounts        int     `json:"quarantined_accounts"`
	CircuitBrokenAccounts      int     `json:"circuit_broken_accounts"`
	ManualDrainedAccounts      int     `json:"manual_drained_accounts"`
	UnavailableAccountIDs      []int64 `json:"unavailable_account_ids,omitempty"`
}

// BlackoutOverrideEvent 描述一次经管理员显式确认的防全灭强绕过人工摘流事件。
type BlackoutOverrideEvent struct {
	ObservedAt    time.Time                     `json:"observed_at"`
	RunID         string                        `json:"run_id"`
	AccountID     int64                         `json:"account_id"`
	AccountName   string                        `json:"account_name"`
	ActorAuthType string                        `json:"actor_auth_type"`
	Reason        string                        `json:"reason"`
	Groups        []BlackoutOverrideGroupSignal `json:"groups"`
}

// BlackoutOverrideObserver 接收 manual_drain 强绕过落盘提交后的告警通知。
// 实现方严禁回调用 scoring.Service 的任何加锁方法。
type BlackoutOverrideObserver interface {
	ObserveBlackoutOverride(ev BlackoutOverrideEvent)
}

type AccountInterventionRequest struct {
	AccountID               int64  `json:"account_id"`
	Action                  string `json:"action"`
	DryRun                  *bool  `json:"dry_run"`
	TargetPriority          *int   `json:"target_priority"`
	EnableSchedulable       *bool  `json:"enable_schedulable"`
	ResetWatermarks         bool   `json:"reset_watermarks"`
	AcknowledgeBlackoutRisk bool   `json:"acknowledge_blackout_risk"`
	Reason                  string `json:"reason"`
	IdempotencyKey          string `json:"idempotency_key"`
}

type AccountInterventionResponse struct {
	FloorBreachRisk     bool `json:"floor_breach_risk"`
	ForcedFloorOverride bool `json:"forced_floor_override,omitempty"`

	RunID                  string                      `json:"run_id"`
	DryRun                 bool                        `json:"dry_run"`
	Action                 string                      `json:"action"`
	Status                 string                      `json:"status"`
	IdempotentReplay       bool                        `json:"idempotent_replay"`
	AccountID              int64                       `json:"account_id"`
	AccountName            string                      `json:"account_name"`
	Platform               string                      `json:"platform"`
	RuntimeStatus          string                      `json:"runtime_status"`
	RecommendedPriority    int                         `json:"recommended_priority"`
	ForcedBlackoutOverride bool                        `json:"forced_blackout_override"`
	BlackoutRisk           bool                        `json:"blackout_risk"`
	CompensationAttempted  bool                        `json:"compensation_attempted"`
	CompensationSucceeded  bool                        `json:"compensation_succeeded"`
	Before                 AccountInterventionBefore   `json:"before"`
	After                  AccountInterventionAfter    `json:"after"`
	GroupImpacts           []AccountInterventionImpact `json:"group_impacts"`
	Warnings               []string                    `json:"warnings"`
	PersistenceWarnings    []string                    `json:"persistence_warnings"`
	ErrorCode              string                      `json:"error_code"`
	ErrorMessage           string                      `json:"error_message"`
}

type AccountInterventionBefore struct {
	Priority               int     `json:"priority"`
	Schedulable            bool    `json:"schedulable"`
	HealthState            string  `json:"health_state"`
	AssignedTier           string  `json:"assigned_tier"`
	AuthLocked             bool    `json:"auth_locked"`
	AuthLockRemainingSec   int64   `json:"auth_lock_remaining_sec"`
	AuthLockUntil          *string `json:"auth_lock_until"`
	LastAuthErrorAt        *string `json:"last_auth_error_at"`
	AuthResetAt            *string `json:"auth_reset_at"`
	CircuitBreakFailCount  int     `json:"circuit_break_fail_count"`
	TTFTCBResetAt          *string `json:"ttft_cb_reset_at"`
	ManualDrained          bool    `json:"manual_drained"`
	ManualDrainedAt        *string `json:"manual_drained_at"`
	ManualDrainReason      string  `json:"manual_drain_reason"`
	PreDrainPriority       *int    `json:"pre_drain_priority"`
	LastInterventionAction string  `json:"last_intervention_action"`
	LastInterventionAt     *string `json:"last_intervention_at"`
	Pinned                 bool    `json:"pinned"`
	CircuitBrokenByPlugin  bool    `json:"circuit_broken_by_plugin"`
	CircuitBreakResumeAt   *string `json:"circuit_break_resume_at"`
}

type AccountInterventionAfter struct {
	Priority      int      `json:"priority"`
	Schedulable   bool     `json:"schedulable"`
	AuthResetAt   *string  `json:"auth_reset_at"`
	TTFTCBResetAt *string  `json:"ttft_cb_reset_at"`
	ManualDrained bool     `json:"manual_drained"`
	ClearedFields []string `json:"cleared_fields"`
}

type AccountInterventionImpact struct {
	FloorBreachRisk                          bool     `json:"floor_breach_risk"`
	FloorBreachReasons                       []string `json:"floor_breach_reasons,omitempty"`
	ConcurrencyCoverage                      string   `json:"concurrency_coverage"`
	AvailableConcurrencyRatioBefore          *float64 `json:"available_concurrency_ratio_before,omitempty"`
	AvailableConcurrencyRatioAfter           *float64 `json:"available_concurrency_ratio_after,omitempty"`
	EffectiveMinAvailableAccountsFloor       int      `json:"effective_min_available_accounts_floor"`
	EffectiveMinAvailableConcurrencyFloor    int      `json:"effective_min_available_concurrency_floor"`
	EffectiveMinAvailableConcurrencyRatioPct float64  `json:"effective_min_available_concurrency_ratio_pct"`

	GroupKey                   string  `json:"group_key"`
	GroupID                    *int64  `json:"group_id"`
	GroupName                  string  `json:"group_name"`
	Platform                   string  `json:"platform"`
	TotalAccounts              int     `json:"total_accounts"`
	AvailableBefore            int     `json:"available_before"`
	AvailableAfter             int     `json:"available_after"`
	TotalConcurrency           *int    `json:"total_concurrency"`
	AvailableConcurrencyBefore *int    `json:"available_concurrency_before"`
	AvailableConcurrencyAfter  *int    `json:"available_concurrency_after"`
	ConcurrencyKnown           bool    `json:"concurrency_known"`
	BlackoutRisk               bool    `json:"blackout_risk"`
	ConcurrencyDropPct         float64 `json:"concurrency_drop_pct"`
}
