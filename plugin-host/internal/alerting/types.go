package alerting

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

const (
	SchemaVersion      = 1
	AlertPayloadSchema = "s2p.alert.v1"

	MaxChannels              = 20
	MaxBatchEvents           = 15
	MaxHistoryEntries        = 1000
	MaxHistoryBytes          = 4 * 1024 * 1024 // 4 MiB
	CompactHistoryMaxEntries = 800
	CompactHistoryMaxBytes   = 2 * 1024 * 1024 // 2 MiB
	MaxWebhookURLLength      = 2048
	MaxSecretLength          = 512
	MaxBotTokenLength        = 256
	MaxChannelNameRunes      = 64
	MaxResponseBodyBytes     = 4096
	MaxResponseExcerptBytes  = 512
	MaxHistoryErrorBytes     = 512
	MaxRequestBodyBytes      = 64 << 10 // 64 KiB
	DispatchQueueCap         = 256
	DispatcherWorkers        = 2
	TestRateLimitWindow      = 10 * time.Second
	DefaultDeliveryTimeout   = 8 * time.Second
	StatePruneDays           = 7
	MaxSilenceDuration       = 30 * 24 * time.Hour
	MaxHistoryEntitiesStored = 5
)

// Channel types.
const (
	ChannelTypeFeishu   = "feishu"
	ChannelTypeDingTalk = "dingtalk"
	ChannelTypeTelegram = "telegram"
	ChannelTypeWebhook  = "webhook"
)

// Webhook auth modes.
const (
	AuthModeHMAC   = "hmac"
	AuthModeBearer = "bearer"
	AuthModeNone   = "none"
)

// Severity levels.
const (
	SeverityCritical = "critical"
	SeverityHigh     = "high"
	SeverityWarning  = "warning"
	SeverityInfo     = "info"
)

// EventType is a type alias for alert event type strings.
type EventType = string

// AlertAction is a type alias for alert action strings ("firing" | "resolved" | "mixed" | "test").
type AlertAction = string

// Event types (6 runtime + 3 financial + 1 explicit test).
const (
	EventAccountAuthDead         = "account_auth_dead"
	EventAccountBalanceExhausted = "account_balance_exhausted"
	EventTTFTCircuitBreak        = "ttft_circuit_break"
	EventGroupCapacityRisk       = "group_capacity_risk"
	EventBurstHardError          = "burst_hard_error"
	EventAutoApplyFailure        = "auto_apply_failure"
	EventTestAlert               = "test_alert"
)

// Batch / event actions.
const (
	ActionFiring   = "firing"
	ActionResolved = "resolved"
	ActionMixed    = "mixed"
	ActionTest     = "test"
)

// Entity states.
const (
	EntityStateOK     = "ok"
	EntityStateFiring = "firing"
)

// Delivery statuses.
const (
	StatusSent                = "sent"
	StatusFailed              = "failed"
	StatusBlockedSSRF         = "blocked_ssrf"
	StatusSuppressedCooldown  = "suppressed_cooldown"
	StatusSuppressedRateLimit = "suppressed_rate_limit"
	StatusSuppressedSilenced  = "suppressed_silenced"
	StatusSuppressedQueueFull = "suppressed_queue_full"
)

// Sentinel errors.
var (
	ErrInvalidArgument     = errors.New("invalid argument")
	ErrInvalidAlertConfig  = errors.New("invalid alert config")
	ErrSSRFBlocked         = errors.New("webhook target blocked by SSRF guard")
	ErrRedirectBlocked     = errors.New("webhook HTTP redirect blocked")
	ErrChannelNotFound     = errors.New("alert channel not found")
	ErrChannelLimitReached = errors.New("maximum number of alert channels reached")
	ErrTestRateLimited     = errors.New("channel test is rate limited")
	ErrDeliveryFailed      = errors.New("alert delivery failed")
)

// TestRateLimitError carries retry_after seconds for HTTP 429 responses.
type TestRateLimitError struct {
	RetryAfterSeconds int
}

func (e *TestRateLimitError) Error() string {
	return fmt.Sprintf("channel test rate limited, retry after %ds", e.RetryAfterSeconds)
}

func (e *TestRateLimitError) Unwrap() error {
	return ErrTestRateLimited
}

// AllRuntimeEventTypes lists the 11 automatically evaluated alert event types in canonical order.
var AllRuntimeEventTypes = []string{
	EventAccountAuthDead,
	EventAccountBalanceExhausted,
	EventTTFTCircuitBreak,
	EventGroupCapacityRisk,
	EventBurstHardError,
	EventAutoApplyFailure,
	EventFinOpsNegativeMargin, EventFinOpsCostBurnSpike, EventFinOpsCacheCollapse,
	EventAccountModelDegraded, EventProbeZombieStorm,
}

// AllEventTypes lists all 12 event types including test_alert.
var AllEventTypes = []string{
	EventAccountAuthDead,
	EventAccountBalanceExhausted,
	EventTTFTCircuitBreak,
	EventGroupCapacityRisk,
	EventBurstHardError,
	EventAutoApplyFailure,
	EventFinOpsNegativeMargin, EventFinOpsCostBurnSpike, EventFinOpsCacheCollapse,
	EventAccountModelDegraded, EventProbeZombieStorm,
	EventTestAlert,
}

func IsValidRuntimeEventType(v string) bool { return DomainOfEventType(v) != 0 }
func IsRuntimeDomainEventType(v string) bool {
	switch v {
	case EventAccountAuthDead, EventAccountBalanceExhausted, EventTTFTCircuitBreak,
		EventGroupCapacityRisk, EventBurstHardError, EventAutoApplyFailure:
		return true
	default:
		return false
	}
}

func IsValidEventType(v string) bool {
	return IsValidRuntimeEventType(v) || v == EventTestAlert
}

func IsValidChannelType(v string) bool {
	switch v {
	case ChannelTypeFeishu, ChannelTypeDingTalk, ChannelTypeTelegram, ChannelTypeWebhook:
		return true
	default:
		return false
	}
}

func IsValidAuthMode(v string) bool {
	switch v {
	case AuthModeHMAC, AuthModeBearer, AuthModeNone:
		return true
	default:
		return false
	}
}

func IsValidSeverity(v string) bool {
	switch v {
	case SeverityCritical, SeverityHigh, SeverityWarning, SeverityInfo:
		return true
	default:
		return false
	}
}

func SeverityRank(v string) int {
	switch v {
	case SeverityCritical:
		return 4
	case SeverityHigh:
		return 3
	case SeverityWarning:
		return 2
	case SeverityInfo:
		return 1
	default:
		return 0
	}
}

func IsValidHistoryStatus(v string) bool {
	switch v {
	case StatusSent, StatusFailed, StatusBlockedSSRF,
		StatusSuppressedCooldown, StatusSuppressedRateLimit,
		StatusSuppressedSilenced, StatusSuppressedQueueFull:
		return true
	default:
		return false
	}
}

func EventDisplayName(eventType string) string {
	switch eventType {
	case EventAccountAuthDead:
		return "账号认证失效"
	case EventAccountBalanceExhausted:
		return "账号余额耗尽"
	case EventTTFTCircuitBreak:
		return "TTFT 熔断"
	case EventGroupCapacityRisk:
		return "分组容量告警"
	case EventBurstHardError:
		return "突发硬错误"
	case EventAutoApplyFailure:
		return "自动调权失败"
	case EventAccountModelDegraded:
		return "单账号单模型暗病与跨模型撕裂"
	case EventProbeZombieStorm:
		return "僵尸 / 连败定时探针"
	case EventFinOpsNegativeMargin:
		return "毛利倒挂失血"
	case EventFinOpsCostBurnSpike:
		return "成本暴涨/预算超限"
	case EventFinOpsCacheCollapse:
		return "缓存命中率塌方"
	case EventTestAlert:
		return "连通性测试"
	default:
		return eventType
	}
}

// -----------------------------------------------------------------------------
// Policy & Rule Configuration (PLUGIN_DATA_DIR/alerts/policy.json, 0644)
// -----------------------------------------------------------------------------

type RuleConfig struct {
	ConfirmTicks           *int     `json:"confirm_ticks,omitempty"`
	StaleExpireHours       *int     `json:"stale_expire_hours,omitempty"`
	ErrorRatePct           *float64 `json:"error_rate_pct,omitempty"`
	MinErrors              *int     `json:"min_errors,omitempty"`
	TTFTP95Ms              *int     `json:"ttft_p95_ms,omitempty"`
	TTFTPoolP50Ratio       *float64 `json:"ttft_pool_p50_ratio,omitempty"`
	MinConsecutiveFailures *int     `json:"min_consecutive_failures,omitempty"`

	MinRequests       *int     `json:"min_requests,omitempty"`
	MinLossUSD        *float64 `json:"min_loss_usd,omitempty"`
	SpikeMultiplier   *float64 `json:"spike_multiplier,omitempty"`
	MinSpikeCostUSD   *float64 `json:"min_spike_cost_usd,omitempty"`
	MinActiveHours    *int     `json:"min_active_hours,omitempty"`
	BudgetWarnPct     *float64 `json:"budget_warn_pct,omitempty"`
	MinBaselineHitPct *float64 `json:"min_baseline_hit_pct,omitempty"`
	CollapseHitPct    *float64 `json:"collapse_hit_pct,omitempty"`
	MinDropPP         *float64 `json:"min_drop_pp,omitempty"`
	MinEligibleReqs   *int     `json:"min_eligible_reqs,omitempty"`
	MinEligibleTokens *int     `json:"min_eligible_tokens,omitempty"`

	MinAvailableConcurrencyRatio *float64 `json:"min_available_concurrency_ratio,omitempty"`
	Enabled                      bool     `json:"enabled"`
	Severity                     string   `json:"severity"`
	MinAvailableAccounts         int      `json:"min_available_accounts,omitempty"`
	MinAvailableRatio            float64  `json:"min_available_ratio,omitempty"`
	MinBurstErrors               int      `json:"min_burst_errors,omitempty"`
	MinBurstRate                 float64  `json:"min_burst_rate,omitempty"`
}

type RulesConfig struct {
	AccountModelDegraded RuleConfig `json:"account_model_degraded"`
	ProbeZombieStorm     RuleConfig `json:"probe_zombie_storm"`
	FinOpsNegativeMargin RuleConfig `json:"finops_negative_margin"`
	FinOpsCostBurnSpike  RuleConfig `json:"finops_cost_burn_spike"`
	FinOpsCacheCollapse  RuleConfig `json:"finops_cache_collapse"`

	AccountAuthDead         RuleConfig `json:"account_auth_dead"`
	AccountBalanceExhausted RuleConfig `json:"account_balance_exhausted"`
	TTFTCircuitBreak        RuleConfig `json:"ttft_circuit_break"`
	GroupCapacityRisk       RuleConfig `json:"group_capacity_risk"`
	BurstHardError          RuleConfig `json:"burst_hard_error"`
	AutoApplyFailure        RuleConfig `json:"auto_apply_failure"`
}

type PolicyConfig struct {
	ReminderBackoffMultiplier *float64    `json:"reminder_backoff_multiplier,omitempty"`
	MaxRemindersPerIncident   *int        `json:"max_reminders_per_incident,omitempty"`
	PolicyVersion             int64       `json:"policy_version"`
	SchemaVersion             int         `json:"schema_version"`
	Enabled                   bool        `json:"enabled"`
	CooldownMinutes           int         `json:"cooldown_minutes"`
	MaxAlertsPerHour          int         `json:"max_alerts_per_hour"`
	SendRecovery              bool        `json:"send_recovery"`
	BatchAggregate            *bool       `json:"batch_aggregate,omitempty"`
	SilencedUntil             *time.Time  `json:"silenced_until"`
	Rules                     RulesConfig `json:"rules"`
	UpdatedAt                 time.Time   `json:"updated_at"`
}

func DefaultPolicy() PolicyConfig {
	agg := true
	return PolicyConfig{PolicyVersion: 1,
		ReminderBackoffMultiplier: valuePtr(2.0), MaxRemindersPerIncident: valuePtr(5),
		SchemaVersion:    SchemaVersion,
		Enabled:          false,
		CooldownMinutes:  30,
		MaxAlertsPerHour: 30,
		SendRecovery:     true,
		BatchAggregate:   &agg,
		SilencedUntil:    nil,
		Rules: RulesConfig{
			AccountModelDegraded: RuleConfig{Enabled: true, Severity: SeverityHigh, MinRequests: valuePtr(10), MinErrors: valuePtr(5), ErrorRatePct: valuePtr(25.0), TTFTP95Ms: valuePtr(20000), TTFTPoolP50Ratio: valuePtr(2.5)},
			ProbeZombieStorm:     RuleConfig{Enabled: true, Severity: SeverityHigh, MinConsecutiveFailures: valuePtr(10)},
			FinOpsNegativeMargin: RuleConfig{Enabled: true, Severity: SeverityHigh, MinRequests: valuePtr(10), MinLossUSD: valuePtr(2.0)},
			FinOpsCostBurnSpike:  RuleConfig{Enabled: true, Severity: SeverityHigh, SpikeMultiplier: valuePtr(3.0), MinSpikeCostUSD: valuePtr(5.0), MinActiveHours: valuePtr(4), BudgetWarnPct: valuePtr(80.0)},
			FinOpsCacheCollapse:  RuleConfig{StaleExpireHours: valuePtr(6), Enabled: true, Severity: SeverityHigh, MinBaselineHitPct: valuePtr(40.0), CollapseHitPct: valuePtr(15.0), MinDropPP: valuePtr(25.0), MinEligibleReqs: valuePtr(15), MinEligibleTokens: valuePtr(50000)},

			AccountAuthDead: RuleConfig{
				Enabled:  true,
				Severity: SeverityCritical,
			},
			AccountBalanceExhausted: RuleConfig{
				Enabled:  true,
				Severity: SeverityCritical,
			},
			TTFTCircuitBreak: RuleConfig{
				Enabled:  true,
				Severity: SeverityCritical,
			},
			GroupCapacityRisk: RuleConfig{
				ConfirmTicks:         valuePtr(2),
				Enabled:              true,
				Severity:             SeverityCritical,
				MinAvailableAccounts: 1,
				MinAvailableRatio:    0.30,
			},
			BurstHardError: RuleConfig{
				Enabled:        true,
				Severity:       SeverityHigh,
				MinBurstErrors: 3,
				MinBurstRate:   0.20,
			},
			AutoApplyFailure: RuleConfig{
				Enabled:  true,
				Severity: SeverityHigh,
			},
		},
	}
}

func (p PolicyConfig) Clone() PolicyConfig {
	cp := p
	if v := p.ReminderBackoffMultiplier; v != nil {
		cp.ReminderBackoffMultiplier = valuePtr(*v)
	}
	if v := p.MaxRemindersPerIncident; v != nil {
		cp.MaxRemindersPerIncident = valuePtr(*v)
	}
	if v := p.Rules.GroupCapacityRisk.ConfirmTicks; v != nil {
		cp.Rules.GroupCapacityRisk.ConfirmTicks = valuePtr(*v)
	}
	if v := p.Rules.FinOpsCacheCollapse.StaleExpireHours; v != nil {
		cp.Rules.FinOpsCacheCollapse.StaleExpireHours = valuePtr(*v)
	}
	if v := p.Rules.AccountModelDegraded.ErrorRatePct; v != nil {
		cp.Rules.AccountModelDegraded.ErrorRatePct = valuePtr(*v)
	}
	if v := p.Rules.AccountModelDegraded.MinErrors; v != nil {
		cp.Rules.AccountModelDegraded.MinErrors = valuePtr(*v)
	}
	if v := p.Rules.AccountModelDegraded.TTFTP95Ms; v != nil {
		cp.Rules.AccountModelDegraded.TTFTP95Ms = valuePtr(*v)
	}
	if v := p.Rules.AccountModelDegraded.TTFTPoolP50Ratio; v != nil {
		cp.Rules.AccountModelDegraded.TTFTPoolP50Ratio = valuePtr(*v)
	}
	if v := p.Rules.ProbeZombieStorm.MinConsecutiveFailures; v != nil {
		cp.Rules.ProbeZombieStorm.MinConsecutiveFailures = valuePtr(*v)
	}
	if v := p.Rules.AccountModelDegraded.MinRequests; v != nil {
		cp.Rules.AccountModelDegraded.MinRequests = valuePtr(*v)
	}
	if v := p.Rules.FinOpsNegativeMargin.MinRequests; v != nil {
		cp.Rules.FinOpsNegativeMargin.MinRequests = valuePtr(*v)
	}
	if v := p.Rules.FinOpsNegativeMargin.MinLossUSD; v != nil {
		cp.Rules.FinOpsNegativeMargin.MinLossUSD = valuePtr(*v)
	}
	if v := p.Rules.FinOpsCostBurnSpike.SpikeMultiplier; v != nil {
		cp.Rules.FinOpsCostBurnSpike.SpikeMultiplier = valuePtr(*v)
	}
	if v := p.Rules.FinOpsCostBurnSpike.MinSpikeCostUSD; v != nil {
		cp.Rules.FinOpsCostBurnSpike.MinSpikeCostUSD = valuePtr(*v)
	}
	if v := p.Rules.FinOpsCostBurnSpike.MinActiveHours; v != nil {
		cp.Rules.FinOpsCostBurnSpike.MinActiveHours = valuePtr(*v)
	}
	if v := p.Rules.FinOpsCostBurnSpike.BudgetWarnPct; v != nil {
		cp.Rules.FinOpsCostBurnSpike.BudgetWarnPct = valuePtr(*v)
	}
	if v := p.Rules.FinOpsCacheCollapse.MinBaselineHitPct; v != nil {
		cp.Rules.FinOpsCacheCollapse.MinBaselineHitPct = valuePtr(*v)
	}
	if v := p.Rules.FinOpsCacheCollapse.CollapseHitPct; v != nil {
		cp.Rules.FinOpsCacheCollapse.CollapseHitPct = valuePtr(*v)
	}
	if v := p.Rules.FinOpsCacheCollapse.MinDropPP; v != nil {
		cp.Rules.FinOpsCacheCollapse.MinDropPP = valuePtr(*v)
	}
	if v := p.Rules.FinOpsCacheCollapse.MinEligibleReqs; v != nil {
		cp.Rules.FinOpsCacheCollapse.MinEligibleReqs = valuePtr(*v)
	}
	if v := p.Rules.FinOpsCacheCollapse.MinEligibleTokens; v != nil {
		cp.Rules.FinOpsCacheCollapse.MinEligibleTokens = valuePtr(*v)
	}
	if x := p.Rules.GroupCapacityRisk.MinAvailableConcurrencyRatio; x != nil {
		v := *x
		cp.Rules.GroupCapacityRisk.MinAvailableConcurrencyRatio = &v
	}
	if p.SilencedUntil != nil {
		t := p.SilencedUntil.UTC()
		cp.SilencedUntil = &t
	}
	if p.BatchAggregate != nil {
		v := *p.BatchAggregate
		cp.BatchAggregate = &v
	}
	return cp
}

func (p PolicyConfig) EffectiveBatchAggregate() bool {
	if p.BatchAggregate == nil {
		return true
	}
	return *p.BatchAggregate
}

func (p *PolicyConfig) RuleByType(eventType string) (RuleConfig, bool) {
	switch eventType {
	case EventAccountModelDegraded:
		return p.Rules.AccountModelDegraded, true
	case EventProbeZombieStorm:
		return p.Rules.ProbeZombieStorm, true
	case EventFinOpsNegativeMargin:
		return p.Rules.FinOpsNegativeMargin, true
	case EventFinOpsCostBurnSpike:
		return p.Rules.FinOpsCostBurnSpike, true
	case EventFinOpsCacheCollapse:
		return p.Rules.FinOpsCacheCollapse, true
	case EventAccountAuthDead:
		return p.Rules.AccountAuthDead, true
	case EventAccountBalanceExhausted:
		return p.Rules.AccountBalanceExhausted, true
	case EventTTFTCircuitBreak:
		return p.Rules.TTFTCircuitBreak, true
	case EventGroupCapacityRisk:
		return p.Rules.GroupCapacityRisk, true
	case EventBurstHardError:
		return p.Rules.BurstHardError, true
	case EventAutoApplyFailure:
		return p.Rules.AutoApplyFailure, true
	default:
		return RuleConfig{}, false
	}
}

func validateFinOpsRules(p *PolicyConfig) error {
	if v := p.Rules.FinOpsNegativeMargin.MinRequests; v == nil || !(*v >= 1 && *v <= 10000) {
		return fmt.Errorf("%w: invalid min_requests", ErrInvalidAlertConfig)
	}
	if v := p.Rules.FinOpsNegativeMargin.MinLossUSD; v == nil || !(*v >= 0.1 && *v <= 100000) {
		return fmt.Errorf("%w: invalid min_loss_usd", ErrInvalidAlertConfig)
	}
	if v := p.Rules.FinOpsCostBurnSpike.SpikeMultiplier; v == nil || !(*v >= 1.5 && *v <= 20) {
		return fmt.Errorf("%w: invalid spike_multiplier", ErrInvalidAlertConfig)
	}
	if v := p.Rules.FinOpsCostBurnSpike.MinSpikeCostUSD; v == nil || !(*v >= 0.5 && *v <= 100000) {
		return fmt.Errorf("%w: invalid min_spike_cost_usd", ErrInvalidAlertConfig)
	}
	if v := p.Rules.FinOpsCostBurnSpike.MinActiveHours; v == nil || !(*v >= 1 && *v <= 23) {
		return fmt.Errorf("%w: invalid min_active_hours", ErrInvalidAlertConfig)
	}
	if v := p.Rules.FinOpsCostBurnSpike.BudgetWarnPct; v == nil || !(*v >= 50 && *v <= 99) {
		return fmt.Errorf("%w: invalid budget_warn_pct", ErrInvalidAlertConfig)
	}
	if v := p.Rules.FinOpsCacheCollapse.MinBaselineHitPct; v == nil || !(*v >= 10 && *v <= 95) {
		return fmt.Errorf("%w: invalid min_baseline_hit_pct", ErrInvalidAlertConfig)
	}
	if v := p.Rules.FinOpsCacheCollapse.CollapseHitPct; v == nil || !(*v >= 0 && *v <= 80) {
		return fmt.Errorf("%w: invalid collapse_hit_pct", ErrInvalidAlertConfig)
	}
	if v := p.Rules.FinOpsCacheCollapse.MinDropPP; v == nil || !(*v >= 5 && *v <= 90) {
		return fmt.Errorf("%w: invalid min_drop_pp", ErrInvalidAlertConfig)
	}
	if v := p.Rules.FinOpsCacheCollapse.MinEligibleReqs; v == nil || !(*v >= 5 && *v <= 10000) {
		return fmt.Errorf("%w: invalid min_eligible_reqs", ErrInvalidAlertConfig)
	}
	if v := p.Rules.FinOpsCacheCollapse.MinEligibleTokens; v == nil || !(*v >= 1000 && *v <= 100000000) {
		return fmt.Errorf("%w: invalid min_eligible_tokens", ErrInvalidAlertConfig)
	}
	cache := p.Rules.FinOpsCacheCollapse
	if *cache.CollapseHitPct >= *cache.MinBaselineHitPct || *cache.MinDropPP > *cache.MinBaselineHitPct {
		return fmt.Errorf("%w: invalid cache collapse thresholds", ErrInvalidAlertConfig)
	}
	return nil
}

func validateStormPolicy(p *PolicyConfig) error {
	if p.ReminderBackoffMultiplier == nil {
		p.ReminderBackoffMultiplier = valuePtr(2.0)
	}
	if p.MaxRemindersPerIncident == nil {
		p.MaxRemindersPerIncident = valuePtr(5)
	}
	if p.Rules.GroupCapacityRisk.ConfirmTicks == nil {
		p.Rules.GroupCapacityRisk.ConfirmTicks = valuePtr(2)
	}
	if p.Rules.FinOpsCacheCollapse.StaleExpireHours == nil {
		p.Rules.FinOpsCacheCollapse.StaleExpireHours = valuePtr(6)
	}
	if v := *p.ReminderBackoffMultiplier; !(v >= 1 && v <= 4) {
		return fmt.Errorf("%w: reminder_backoff_multiplier must be in [1, 4]", ErrInvalidAlertConfig)
	}
	if v := *p.MaxRemindersPerIncident; v < 0 || v > 50 {
		return fmt.Errorf("%w: max_reminders_per_incident must be in [0, 50]", ErrInvalidAlertConfig)
	}
	if v := *p.Rules.GroupCapacityRisk.ConfirmTicks; v < 1 || v > 10 {
		return fmt.Errorf("%w: confirm_ticks must be in [1, 10]", ErrInvalidAlertConfig)
	}
	if v := *p.Rules.FinOpsCacheCollapse.StaleExpireHours; v < 1 || v > 48 {
		return fmt.Errorf("%w: stale_expire_hours must be in [1, 48]", ErrInvalidAlertConfig)
	}
	return nil
}

// ValidatePolicy validates and normalizes a PolicyConfig against strict production bounds.
func ValidatePolicy(p *PolicyConfig, now time.Time) error {
	if p == nil {
		return fmt.Errorf("%w: policy is nil", ErrInvalidAlertConfig)
	}
	p.SchemaVersion = SchemaVersion
	if err := validateStormPolicy(p); err != nil {
		return err
	}
	if p.CooldownMinutes < 5 || p.CooldownMinutes > 1440 {
		return fmt.Errorf("%w: cooldown_minutes must be in [5, 1440]", ErrInvalidAlertConfig)
	}
	if p.MaxAlertsPerHour < 5 || p.MaxAlertsPerHour > 300 {
		return fmt.Errorf("%w: max_alerts_per_hour must be in [5, 300]", ErrInvalidAlertConfig)
	}
	if p.BatchAggregate == nil {
		agg := true
		p.BatchAggregate = &agg
	}
	if p.SilencedUntil != nil {
		t := p.SilencedUntil.UTC()
		if !t.After(now.UTC()) {
			p.SilencedUntil = nil
		} else if t.After(now.UTC().Add(MaxSilenceDuration)) {
			return fmt.Errorf("%w: silenced_until cannot exceed 30 days from now", ErrInvalidAlertConfig)
		} else {
			p.SilencedUntil = &t
		}
	}

	if err := validateFinOpsRules(p); err != nil {
		return err
	}
	if err := validateModelHealthRules(p); err != nil {
		return err
	}
	rules := []*RuleConfig{&p.Rules.AccountModelDegraded, &p.Rules.ProbeZombieStorm, &p.Rules.FinOpsNegativeMargin, &p.Rules.FinOpsCostBurnSpike, &p.Rules.FinOpsCacheCollapse,
		&p.Rules.AccountAuthDead,
		&p.Rules.AccountBalanceExhausted,
		&p.Rules.TTFTCircuitBreak,
		&p.Rules.GroupCapacityRisk,
		&p.Rules.BurstHardError,
		&p.Rules.AutoApplyFailure,
	}
	for _, r := range rules {
		r.Severity = strings.ToLower(strings.TrimSpace(r.Severity))
		if !IsValidSeverity(r.Severity) {
			return fmt.Errorf("%w: invalid rule severity %q", ErrInvalidAlertConfig, r.Severity)
		}
	}

	g := &p.Rules.GroupCapacityRisk
	if g.MinAvailableAccounts < 0 || g.MinAvailableAccounts > 100 {
		return fmt.Errorf("%w: group_capacity_risk.min_available_accounts must be in [0, 100]", ErrInvalidAlertConfig)
	}
	if x := g.MinAvailableConcurrencyRatio; x != nil && (*x < 0 || *x > 0.95 || *x != *x) {
		return fmt.Errorf("%w: invalid min_available_concurrency_ratio", ErrInvalidAlertConfig)
	}
	if g.MinAvailableRatio < 0.05 || g.MinAvailableRatio > 0.95 {
		return fmt.Errorf("%w: group_capacity_risk.min_available_ratio must be in [0.05, 0.95]", ErrInvalidAlertConfig)
	}

	b := &p.Rules.BurstHardError
	if b.MinBurstErrors < 1 || b.MinBurstErrors > 100 {
		return fmt.Errorf("%w: burst_hard_error.min_burst_errors must be in [1, 100]", ErrInvalidAlertConfig)
	}
	if b.MinBurstRate < 0.05 || b.MinBurstRate > 1.0 {
		return fmt.Errorf("%w: burst_hard_error.min_burst_rate must be in [0.05, 1.0]", ErrInvalidAlertConfig)
	}

	return nil
}

// PolicyUpdateRequest is the partial/full overlay payload for PUT /alerts/config.
type PolicyUpdateRequest struct {
	ReminderBackoffMultiplier *float64                  `json:"reminder_backoff_multiplier,omitempty"`
	MaxRemindersPerIncident   *int                      `json:"max_reminders_per_incident,omitempty"`
	ExpectedPolicyVersion     *int64                    `json:"expected_policy_version,omitempty"`
	Enabled                   *bool                     `json:"enabled,omitempty"`
	CooldownMinutes           *int                      `json:"cooldown_minutes,omitempty"`
	MaxAlertsPerHour          *int                      `json:"max_alerts_per_hour,omitempty"`
	SendRecovery              *bool                     `json:"send_recovery,omitempty"`
	BatchAggregate            *bool                     `json:"batch_aggregate,omitempty"`
	SilencedUntilRaw          json.RawMessage           `json:"silenced_until,omitempty"`
	SilencedUntilSet          bool                      `json:"-"`
	SilencedUntil             *string                   `json:"-"`
	Rules                     map[string]RulePatchInput `json:"rules,omitempty"`
}

type RulePatchInput struct {
	ConfirmTicks           *int     `json:"confirm_ticks,omitempty"`
	StaleExpireHours       *int     `json:"stale_expire_hours,omitempty"`
	ErrorRatePct           *float64 `json:"error_rate_pct,omitempty"`
	MinErrors              *int     `json:"min_errors,omitempty"`
	TTFTP95Ms              *int     `json:"ttft_p95_ms,omitempty"`
	TTFTPoolP50Ratio       *float64 `json:"ttft_pool_p50_ratio,omitempty"`
	MinConsecutiveFailures *int     `json:"min_consecutive_failures,omitempty"`

	MinRequests       *int     `json:"min_requests,omitempty"`
	MinLossUSD        *float64 `json:"min_loss_usd,omitempty"`
	SpikeMultiplier   *float64 `json:"spike_multiplier,omitempty"`
	MinSpikeCostUSD   *float64 `json:"min_spike_cost_usd,omitempty"`
	MinActiveHours    *int     `json:"min_active_hours,omitempty"`
	BudgetWarnPct     *float64 `json:"budget_warn_pct,omitempty"`
	MinBaselineHitPct *float64 `json:"min_baseline_hit_pct,omitempty"`
	CollapseHitPct    *float64 `json:"collapse_hit_pct,omitempty"`
	MinDropPP         *float64 `json:"min_drop_pp,omitempty"`
	MinEligibleReqs   *int     `json:"min_eligible_reqs,omitempty"`
	MinEligibleTokens *int     `json:"min_eligible_tokens,omitempty"`

	MinAvailableConcurrencyRatio *float64 `json:"min_available_concurrency_ratio,omitempty"`
	Enabled                      *bool    `json:"enabled,omitempty"`
	Severity                     *string  `json:"severity,omitempty"`
	MinAvailableAccounts         *int     `json:"min_available_accounts,omitempty"`
	MinAvailableRatio            *float64 `json:"min_available_ratio,omitempty"`
	MinBurstErrors               *int     `json:"min_burst_errors,omitempty"`
	MinBurstRate                 *float64 `json:"min_burst_rate,omitempty"`
}

// -----------------------------------------------------------------------------
// Channels (PLUGIN_DATA_DIR/alerts/channels.json, 0600)
// -----------------------------------------------------------------------------

type Channel struct {
	RouteScope  *RouteScope `json:"route_scope,omitempty"`
	ID          string      `json:"id"`
	Name        string      `json:"name"`
	Type        string      `json:"type"`
	Enabled     bool        `json:"enabled"`
	WebhookURL  string      `json:"webhook_url,omitempty"`
	Secret      string      `json:"secret,omitempty"`
	BotToken    string      `json:"bot_token,omitempty"`
	ChatID      string      `json:"chat_id,omitempty"`
	ThreadID    int64       `json:"thread_id,omitempty"`
	APIBaseURL  string      `json:"api_base_url,omitempty"`
	AuthMode    string      `json:"auth_mode,omitempty"`
	Events      []string    `json:"events"`
	MinSeverity string      `json:"min_severity"`
	CreatedAt   time.Time   `json:"created_at"`
	UpdatedAt   time.Time   `json:"updated_at"`
}

func (c Channel) Clone() Channel {
	cp := c
	cp.RouteScope = c.RouteScope.clone()
	if c.Events != nil {
		cp.Events = append([]string(nil), c.Events...)
	}
	return cp
}

type ChannelsFile struct {
	SchemaVersion int       `json:"schema_version"`
	UpdatedAt     time.Time `json:"updated_at"`
	Channels      []Channel `json:"channels"`
}

// ChannelLastDelivery summarizes the latest delivery outcome for UI status pills (zero secrets).
type ChannelLastDelivery struct {
	Status       string    `json:"status"`
	Timestamp    time.Time `json:"timestamp"`
	HTTPStatus   int       `json:"http_status,omitempty"`
	LatencyMs    int64     `json:"latency_ms,omitempty"`
	ErrorCode    string    `json:"error_code,omitempty"`
	ErrorMessage string    `json:"error_message,omitempty"`
}

// ChannelView is the strictly masked API output DTO. It NEVER contains plaintext secrets.
type ChannelView struct {
	RouteScope       *RouteScope          `json:"route_scope,omitempty"`
	ID               string               `json:"id"`
	Name             string               `json:"name"`
	Type             string               `json:"type"`
	Enabled          bool                 `json:"enabled"`
	WebhookURLMasked string               `json:"webhook_url_masked"`
	HasWebhookURL    bool                 `json:"has_webhook_url"`
	SecretMasked     string               `json:"secret_masked"`
	HasSecret        bool                 `json:"has_secret"`
	BotTokenMasked   string               `json:"bot_token_masked"`
	HasBotToken      bool                 `json:"has_bot_token"`
	ChatID           string               `json:"chat_id"`
	ThreadID         int64                `json:"thread_id,omitempty"`
	APIBaseURL       string               `json:"api_base_url"`
	AuthMode         string               `json:"auth_mode"`
	Events           []string             `json:"events"`
	MinSeverity      string               `json:"min_severity"`
	LastDelivery     *ChannelLastDelivery `json:"last_delivery,omitempty"`
	CreatedAt        time.Time            `json:"created_at"`
	UpdatedAt        time.Time            `json:"updated_at"`
}

// ChannelUpsertRequest is the payload for POST /alerts/channels and PUT /alerts/channels/{id}.
type ChannelUpsertRequest struct {
	RouteScope  *RouteScope `json:"route_scope,omitempty"`
	Name        string      `json:"name"`
	Type        string      `json:"type"`
	Enabled     *bool       `json:"enabled,omitempty"`
	WebhookURL  string      `json:"webhook_url"`
	Secret      string      `json:"secret"`
	ClearSecret bool        `json:"clear_secret,omitempty"`
	BotToken    string      `json:"bot_token"`
	ChatID      string      `json:"chat_id"`
	ThreadID    *int64      `json:"thread_id,omitempty"`
	APIBaseURL  *string     `json:"api_base_url,omitempty"`
	AuthMode    string      `json:"auth_mode"`
	Events      []string    `json:"events"`
	MinSeverity string      `json:"min_severity"`
}

// RuntimeStatus reports live alert engine metrics in GET/PUT /alerts/config.
type RuntimeStatus struct {
	ModelHealthFiringCount          int   `json:"model_health_firing_count"`
	FinOpsFiringCount               int   `json:"finops_firing_count"`
	UnroutedEvents24h               int64 `json:"unrouted_events_24h"`
	AlertingActive                  bool  `json:"alerting_active"`
	Silenced                        bool  `json:"silenced"`
	FiringCount                     int   `json:"firing_count"`
	ActiveChannels                  int   `json:"active_channels"`
	Failed24h                       int   `json:"failed_24h"`
	QueueDepth                      int   `json:"queue_depth"`
	QueueCapacity                   int   `json:"queue_capacity"`
	HourlySentCount                 int   `json:"hourly_sent_count"`
	HourlyLimit                     int   `json:"hourly_limit"`
	AllowInsecureHTTP               bool  `json:"allow_insecure_http"`
	PrivateHostsAllowlistConfigured bool  `json:"private_hosts_allowlist_configured"`
}

// AlertingRuntimeDiagnostics provides an O(1), zero-disk-scan health summary
// for /api/plugins/health and /api/plugins/diagnostics.
type AlertingRuntimeDiagnostics struct {
	Enabled             bool
	FiringCount         int
	QueueDroppedTotal   int64
	DeliveryFailures24h int64
}

// DispatchEntityRef links an outbound DispatchJob back to an in-flight entity delivery attempt.
type DispatchEntityRef struct {
	AttemptID uint64
	StateKey  string
	Action    AlertAction
	Severity  string
}

// DispatchJob represents one channel-specific outbound alert batch queued for async delivery.
type DispatchJob struct {
	Channel       Channel
	Batch         AlertBatch
	PurgeGen      uint64
	DispatchedAt  time.Time
	QuotaReserved bool
	EntityRefs    []DispatchEntityRef
}

// ConfigResponse is returned by GET/PUT /api/plugins/account-quality/alerts/config.
type ConfigResponse struct {
	Policy   PolicyConfig  `json:"policy"`
	Channels []ChannelView `json:"channels"`
	Runtime  RuntimeStatus `json:"runtime"`
}

// -----------------------------------------------------------------------------
// Persistent State (PLUGIN_DATA_DIR/alerts/state.json + .bak, 0644)
// -----------------------------------------------------------------------------

type EntityAlertState struct {
	ReminderCount           int        `json:"reminder_count,omitempty"`
	NextReminderAt          *time.Time `json:"next_reminder_at,omitempty"`
	StaleSince              *time.Time `json:"stale_since,omitempty"`
	Model                   string     `json:"model,omitempty"`
	LastObservedMetricInt64 *int64     `json:"last_observed_metric_int64,omitempty"`
	LastObservedDayKey      string     `json:"last_observed_day_key,omitempty"`
	TriggerBasis            string     `json:"trigger_basis,omitempty"`
	GroupKeys               []string   `json:"group_keys,omitempty"`
	EventType               string     `json:"event_type"`
	EntityKey               string     `json:"entity_key"`
	EntityName              string     `json:"entity_name"`
	Platform                string     `json:"platform,omitempty"`
	GroupLabel              string     `json:"group_label,omitempty"`
	GroupIDs                []int64    `json:"group_ids,omitempty"`
	State                   string     `json:"state"` // "ok" | "firing"
	Severity                string     `json:"severity"`
	FirstFiredAt            *time.Time `json:"first_fired_at,omitempty"`
	LastEvaluatedAt         time.Time  `json:"last_evaluated_at"`
	LastNotifiedAt          *time.Time `json:"last_notified_at,omitempty"`
	LastResolvedAt          *time.Time `json:"last_resolved_at,omitempty"`
	NotifiedInEpisode       bool       `json:"notified_in_episode"`
	PendingConfirmTicks     int        `json:"pending_confirm_ticks"`
	ConsecutiveCleanTicks   int        `json:"consecutive_clean_ticks"`
	FireCount               int        `json:"fire_count"`
	SuppressedCount         int        `json:"suppressed_count"`
	LastSummary             string     `json:"last_summary,omitempty"`
	MaxNotifiedSeverity     string     `json:"max_notified_severity,omitempty"`
	LastAttemptFailedAt     *time.Time `json:"last_attempt_failed_at,omitempty"`
}

type StateFile struct {
	SchemaVersion        int                         `json:"schema_version"`
	UpdatedAt            time.Time                   `json:"updated_at"`
	HourlySentTimestamps []time.Time                 `json:"hourly_sent_timestamps"`
	Entities             map[string]EntityAlertState `json:"entities"`
}

func NewEmptyStateFile() StateFile {
	return StateFile{
		SchemaVersion:        SchemaVersion,
		HourlySentTimestamps: []time.Time{},
		Entities:             make(map[string]EntityAlertState),
	}
}

func (s StateFile) Clone() StateFile {
	cp := StateFile{
		SchemaVersion:        s.SchemaVersion,
		UpdatedAt:            s.UpdatedAt,
		HourlySentTimestamps: append([]time.Time(nil), s.HourlySentTimestamps...),
		Entities:             make(map[string]EntityAlertState, len(s.Entities)),
	}
	for k, v := range s.Entities {
		vc := v
		if v.NextReminderAt != nil {
			vc.NextReminderAt = valuePtr(*v.NextReminderAt)
		}
		if v.StaleSince != nil {
			vc.StaleSince = valuePtr(*v.StaleSince)
		}
		vc.GroupKeys = append([]string(nil), v.GroupKeys...)
		if v.LastObservedMetricInt64 != nil {
			vc.LastObservedMetricInt64 = valuePtr(*v.LastObservedMetricInt64)
		}
		if v.GroupIDs != nil {
			vc.GroupIDs = append([]int64(nil), v.GroupIDs...)
		}
		if v.FirstFiredAt != nil {
			t := *v.FirstFiredAt
			vc.FirstFiredAt = &t
		}
		if v.LastNotifiedAt != nil {
			t := *v.LastNotifiedAt
			vc.LastNotifiedAt = &t
		}
		if v.LastResolvedAt != nil {
			t := *v.LastResolvedAt
			vc.LastResolvedAt = &t
		}
		if v.LastAttemptFailedAt != nil {
			t := *v.LastAttemptFailedAt
			vc.LastAttemptFailedAt = &t
		}
		cp.Entities[k] = vc
	}
	return cp
}

// -----------------------------------------------------------------------------
// Alert Batch, History, Test Result & Health Snapshot (Decoupled from scoring)
// -----------------------------------------------------------------------------

type AlertEventItem struct {
	GroupKeys    []string       `json:"group_keys,omitempty"`
	EventType    string         `json:"event_type"`
	Action       string         `json:"action"` // "firing" | "resolved" | "test"
	Severity     string         `json:"severity"`
	EntityKey    string         `json:"entity_key"`
	EntityName   string         `json:"entity_name"`
	Platform     string         `json:"platform,omitempty"`
	GroupLabel   string         `json:"group_label,omitempty"`
	GroupIDs     []int64        `json:"group_ids,omitempty"`
	Summary      string         `json:"summary"`
	Reminder     bool           `json:"reminder,omitempty"`
	FirstFiredAt *time.Time     `json:"first_fired_at,omitempty"`
	ObservedAt   time.Time      `json:"observed_at"`
	Details      map[string]any `json:"details,omitempty"`
}

type AlertBatch struct {
	DeliveryID      string           `json:"delivery_id"`
	CreatedAt       time.Time        `json:"created_at"`
	BatchKind       string           `json:"batch_kind"` // "firing" | "resolved" | "mixed" | "test"
	HighestSeverity string           `json:"highest_severity"`
	Title           string           `json:"title"`
	TotalEvents     int              `json:"total_events"`
	OverflowCount   int              `json:"overflow_count"`
	Events          []AlertEventItem `json:"events"` // len <= 15
	CountsByType    map[string]int   `json:"counts_by_type"`
}

// HistoryEntitySnapshot stores concise, secret-free Top 5 affected entity details for drawer display.
type HistoryEntitySnapshot struct {
	Model      string         `json:"model,omitempty"`
	PlanID     int64          `json:"plan_id,omitempty"`
	AccountID  int64          `json:"account_id,omitempty"`
	GroupKey   string         `json:"group_key,omitempty"`
	EventType  string         `json:"event_type,omitempty"`
	Metrics    map[string]any `json:"metrics,omitempty"`
	EntityKey  string         `json:"entity_key"`
	EntityName string         `json:"entity_name"`
	Platform   string         `json:"platform,omitempty"`
	GroupLabel string         `json:"group_label,omitempty"`
	Severity   string         `json:"severity,omitempty"`
	Summary    string         `json:"summary,omitempty"`
}

// HistoryEntry is one line in PLUGIN_DATA_DIR/alerts/history.jsonl (STRICTLY ZERO PLAINTEXT SECRETS).
type HistoryEntry struct {
	RouteScopeSummary   string                  `json:"route_scope_summary,omitempty"`
	DeliveryID          string                  `json:"delivery_id"`
	Timestamp           time.Time               `json:"timestamp"`
	EventType           string                  `json:"event_type"`
	EventTypes          []string                `json:"event_types,omitempty"`
	Action              string                  `json:"action"`
	Severity            string                  `json:"severity"`
	ChannelID           string                  `json:"channel_id"`
	ChannelName         string                  `json:"channel_name"`
	ChannelType         string                  `json:"channel_type"`
	ChannelTargetMasked string                  `json:"channel_target_masked,omitempty"`
	EntityCount         int                     `json:"entity_count"`
	EntityKeys          []string                `json:"entity_keys,omitempty"`
	Entities            []HistoryEntitySnapshot `json:"entities,omitempty"`
	Title               string                  `json:"title"`
	Status              string                  `json:"status"`
	Attempts            int                     `json:"attempts"`
	HTTPStatus          int                     `json:"http_status"`
	LatencyMs           int64                   `json:"latency_ms"`
	ErrorCode           string                  `json:"error_code,omitempty"`
	ErrorMessage        string                  `json:"error_message"`
	ResponseExcerpt     string                  `json:"response_excerpt"`
}

type HistoryFilter struct {
	Limit     int
	Offset    int
	EventType string   // "all" or specific event type
	Statuses  []string // empty or "all" means all; otherwise match any listed status
	StatusRaw string   // echo string in response filters
	ChannelID string
	Severity  string // "all" or specific severity
}

type HistoryResponse struct {
	Limit         int               `json:"limit"`
	Offset        int               `json:"offset"`
	Total         int               `json:"total"`
	TotalReturned int               `json:"total_returned"`
	HasMore       bool              `json:"has_more"`
	Filters       map[string]string `json:"filters"`
	Entries       []HistoryEntry    `json:"entries"`
}

type TestDeliveryResult struct {
	RouteScopeSummary string    `json:"route_scope_summary,omitempty"`
	DeliveryID        string    `json:"delivery_id"`
	ChannelID         string    `json:"channel_id"`
	ChannelName       string    `json:"channel_name"`
	ChannelType       string    `json:"channel_type"`
	EventType         string    `json:"event_type"`
	Status            string    `json:"status"`
	HTTPStatus        int       `json:"http_status"`
	LatencyMs         int64     `json:"latency_ms"`
	ErrorCode         string    `json:"error_code,omitempty"`
	ErrorMessage      string    `json:"error_message,omitempty"`
	ResponseExcerpt   string    `json:"response_excerpt"`
	SentAt            time.Time `json:"sent_at"`
}

// -----------------------------------------------------------------------------
// Decoupled Health Snapshot (mapped from scoring.TickSnapshot in cmd/plugin-host)
// -----------------------------------------------------------------------------

type AccountSignal struct {
	AccountID                    int64
	Name                         string
	Platform                     string
	Status                       string
	Schedulable                  bool
	Priority                     int
	GroupIDs                     []int64
	GroupKeys                    []string
	GroupNames                   []string
	HealthState                  string
	AssignedTier                 string
	DynamicScore                 float64
	ConfirmedAuthDead            bool
	IsBalanceExhausted           bool
	SevereTTFTCircuitBreak       bool
	CircuitBrokenByPlugin        bool
	CircuitBreakReason           string
	CircuitBreakResumeAt         *time.Time
	PriorityAction               string
	HysteresisStatus             string
	BurstFastDemote              bool
	BurstSuccesses               int64
	BurstHardErrors              int64
	BurstVisibleHardErrors       int64
	ShortVisibleHardErrors       int64
	ShortTotalRequests           int64
	ShortSuccesses               int64
	ShortAuthErrors              int64
	LatestProbeStatus            string
	ShortTTFTAvgMs               *int
	TTFTCircuitBreakAvgMs        int
	TTFTCircuitBreakConfirmTicks int
	IsTempUnschedNow             bool
	ErrorMessage                 string
	Reasons                      []string
}

type GroupSignal struct {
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

type HealthSnapshot struct {
	ObservedAt              time.Time
	Trigger                 string // "auto" | "health_inspect"
	Mode                    string // "auto" | "dry_run"
	OpsEnabled              bool
	Accounts                []AccountSignal // nil => skip account/group rules (e.g. credential-only failure)
	Groups                  []GroupSignal
	AutoApplyRunID          string
	AutoApplyError          string
	AutoApplyHTTPStatus     int
	AutoApplyEligible       int
	AutoApplyApplied        int
	AutoApplyFailed         int
	AutoApplyFailedIDs      []int64
	AutoApplyHealthVerified bool
}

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

// BlackoutOverrideSignal 描述一次经管理员显式确认的防全灭强绕过人工摘流事件。
type BlackoutOverrideSignal struct {
	ObservedAt    time.Time                     `json:"observed_at"`
	RunID         string                        `json:"run_id"`
	AccountID     int64                         `json:"account_id"`
	AccountName   string                        `json:"account_name"`
	ActorAuthType string                        `json:"actor_auth_type"`
	Reason        string                        `json:"reason"`
	Groups        []BlackoutOverrideGroupSignal `json:"groups"`
}
