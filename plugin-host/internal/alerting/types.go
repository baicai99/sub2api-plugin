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

// Event types (6 runtime + 1 explicit test).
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

// AllRuntimeEventTypes lists the 6 runtime-evaluated alert event types in canonical order.
var AllRuntimeEventTypes = []string{
	EventAccountAuthDead,
	EventAccountBalanceExhausted,
	EventTTFTCircuitBreak,
	EventGroupCapacityRisk,
	EventBurstHardError,
	EventAutoApplyFailure,
}

// AllEventTypes lists all 7 event types including test_alert.
var AllEventTypes = []string{
	EventAccountAuthDead,
	EventAccountBalanceExhausted,
	EventTTFTCircuitBreak,
	EventGroupCapacityRisk,
	EventBurstHardError,
	EventAutoApplyFailure,
	EventTestAlert,
}

func IsValidRuntimeEventType(v string) bool {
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
	MinAvailableConcurrencyRatio *float64 `json:"min_available_concurrency_ratio,omitempty"`
	Enabled                      bool     `json:"enabled"`
	Severity                     string   `json:"severity"`
	MinAvailableAccounts         int      `json:"min_available_accounts,omitempty"`
	MinAvailableRatio            float64  `json:"min_available_ratio,omitempty"`
	MinBurstErrors               int      `json:"min_burst_errors,omitempty"`
	MinBurstRate                 float64  `json:"min_burst_rate,omitempty"`
}

type RulesConfig struct {
	AccountAuthDead         RuleConfig `json:"account_auth_dead"`
	AccountBalanceExhausted RuleConfig `json:"account_balance_exhausted"`
	TTFTCircuitBreak        RuleConfig `json:"ttft_circuit_break"`
	GroupCapacityRisk       RuleConfig `json:"group_capacity_risk"`
	BurstHardError          RuleConfig `json:"burst_hard_error"`
	AutoApplyFailure        RuleConfig `json:"auto_apply_failure"`
}

type PolicyConfig struct {
	SchemaVersion    int         `json:"schema_version"`
	Enabled          bool        `json:"enabled"`
	CooldownMinutes  int         `json:"cooldown_minutes"`
	MaxAlertsPerHour int         `json:"max_alerts_per_hour"`
	SendRecovery     bool        `json:"send_recovery"`
	BatchAggregate   *bool       `json:"batch_aggregate,omitempty"`
	SilencedUntil    *time.Time  `json:"silenced_until"`
	Rules            RulesConfig `json:"rules"`
	UpdatedAt        time.Time   `json:"updated_at"`
}

func DefaultPolicy() PolicyConfig {
	agg := true
	return PolicyConfig{
		SchemaVersion:    SchemaVersion,
		Enabled:          false,
		CooldownMinutes:  30,
		MaxAlertsPerHour: 30,
		SendRecovery:     true,
		BatchAggregate:   &agg,
		SilencedUntil:    nil,
		Rules: RulesConfig{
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

// ValidatePolicy validates and normalizes a PolicyConfig against strict production bounds.
func ValidatePolicy(p *PolicyConfig, now time.Time) error {
	if p == nil {
		return fmt.Errorf("%w: policy is nil", ErrInvalidAlertConfig)
	}
	p.SchemaVersion = SchemaVersion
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

	rules := []*RuleConfig{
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
	Enabled          *bool                     `json:"enabled,omitempty"`
	CooldownMinutes  *int                      `json:"cooldown_minutes,omitempty"`
	MaxAlertsPerHour *int                      `json:"max_alerts_per_hour,omitempty"`
	SendRecovery     *bool                     `json:"send_recovery,omitempty"`
	BatchAggregate   *bool                     `json:"batch_aggregate,omitempty"`
	SilencedUntilRaw json.RawMessage           `json:"silenced_until,omitempty"`
	SilencedUntilSet bool                      `json:"-"`
	SilencedUntil    *string                   `json:"-"`
	Rules            map[string]RulePatchInput `json:"rules,omitempty"`
}

type RulePatchInput struct {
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
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	Type        string    `json:"type"`
	Enabled     bool      `json:"enabled"`
	WebhookURL  string    `json:"webhook_url,omitempty"`
	Secret      string    `json:"secret,omitempty"`
	BotToken    string    `json:"bot_token,omitempty"`
	ChatID      string    `json:"chat_id,omitempty"`
	ThreadID    int64     `json:"thread_id,omitempty"`
	APIBaseURL  string    `json:"api_base_url,omitempty"`
	AuthMode    string    `json:"auth_mode,omitempty"`
	Events      []string  `json:"events"`
	MinSeverity string    `json:"min_severity"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

func (c Channel) Clone() Channel {
	cp := c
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
	Name        string   `json:"name"`
	Type        string   `json:"type"`
	Enabled     *bool    `json:"enabled,omitempty"`
	WebhookURL  string   `json:"webhook_url"`
	Secret      string   `json:"secret"`
	ClearSecret bool     `json:"clear_secret,omitempty"`
	BotToken    string   `json:"bot_token"`
	ChatID      string   `json:"chat_id"`
	ThreadID    *int64   `json:"thread_id,omitempty"`
	APIBaseURL  *string  `json:"api_base_url,omitempty"`
	AuthMode    string   `json:"auth_mode"`
	Events      []string `json:"events"`
	MinSeverity string   `json:"min_severity"`
}

// RuntimeStatus reports live alert engine metrics in GET/PUT /alerts/config.
type RuntimeStatus struct {
	AlertingActive                  bool `json:"alerting_active"`
	Silenced                        bool `json:"silenced"`
	FiringCount                     int  `json:"firing_count"`
	ActiveChannels                  int  `json:"active_channels"`
	Failed24h                       int  `json:"failed_24h"`
	QueueDepth                      int  `json:"queue_depth"`
	QueueCapacity                   int  `json:"queue_capacity"`
	HourlySentCount                 int  `json:"hourly_sent_count"`
	HourlyLimit                     int  `json:"hourly_limit"`
	AllowInsecureHTTP               bool `json:"allow_insecure_http"`
	PrivateHostsAllowlistConfigured bool `json:"private_hosts_allowlist_configured"`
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
	EventType             string     `json:"event_type"`
	EntityKey             string     `json:"entity_key"`
	EntityName            string     `json:"entity_name"`
	Platform              string     `json:"platform,omitempty"`
	GroupLabel            string     `json:"group_label,omitempty"`
	GroupIDs              []int64    `json:"group_ids,omitempty"`
	State                 string     `json:"state"` // "ok" | "firing"
	Severity              string     `json:"severity"`
	FirstFiredAt          *time.Time `json:"first_fired_at,omitempty"`
	LastEvaluatedAt       time.Time  `json:"last_evaluated_at"`
	LastNotifiedAt        *time.Time `json:"last_notified_at,omitempty"`
	LastResolvedAt        *time.Time `json:"last_resolved_at,omitempty"`
	NotifiedInEpisode     bool       `json:"notified_in_episode"`
	PendingConfirmTicks   int        `json:"pending_confirm_ticks"`
	ConsecutiveCleanTicks int        `json:"consecutive_clean_ticks"`
	FireCount             int        `json:"fire_count"`
	SuppressedCount       int        `json:"suppressed_count"`
	LastSummary           string     `json:"last_summary,omitempty"`
	MaxNotifiedSeverity   string     `json:"max_notified_severity,omitempty"`
	LastAttemptFailedAt   *time.Time `json:"last_attempt_failed_at,omitempty"`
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
	EntityKey  string `json:"entity_key"`
	EntityName string `json:"entity_name"`
	Platform   string `json:"platform,omitempty"`
	GroupLabel string `json:"group_label,omitempty"`
	Severity   string `json:"severity,omitempty"`
	Summary    string `json:"summary,omitempty"`
}

// HistoryEntry is one line in PLUGIN_DATA_DIR/alerts/history.jsonl (STRICTLY ZERO PLAINTEXT SECRETS).
type HistoryEntry struct {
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
	DeliveryID      string    `json:"delivery_id"`
	ChannelID       string    `json:"channel_id"`
	ChannelName     string    `json:"channel_name"`
	ChannelType     string    `json:"channel_type"`
	EventType       string    `json:"event_type"`
	Status          string    `json:"status"`
	HTTPStatus      int       `json:"http_status"`
	LatencyMs       int64     `json:"latency_ms"`
	ErrorCode       string    `json:"error_code,omitempty"`
	ErrorMessage    string    `json:"error_message,omitempty"`
	ResponseExcerpt string    `json:"response_excerpt"`
	SentAt          time.Time `json:"sent_at"`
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
