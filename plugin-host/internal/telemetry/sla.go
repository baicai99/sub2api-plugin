package telemetry

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"sub2api-plugin-host/internal/httpx"
	"sub2api-plugin-host/internal/redact"
	"unicode"
	"unicode/utf8"
)

const (
	MaxGroupPolicies = 200
)

var ReCanonicalGroupKey = regexp.MustCompile(`^(group:[1-9][0-9]{0,17}|platform:[a-z0-9_-]{1,32})$`)

type GroupSLAPolicyOverride struct {
	SLATier                              string   `json:"sla_tier,omitempty"` // "vip" | "standard" | "batch" | "custom"
	Note                                 string   `json:"note,omitempty"`     // <= 120 UTF-8 runes, redacted
	TTFTCircuitBreakEnabled              *bool    `json:"ttft_circuit_break_enabled,omitempty"`
	TTFTCircuitBreakAvgMs                *int     `json:"ttft_circuit_break_avg_ms,omitempty"` // [3000, 120000]
	TTFTCircuitBreakDisableSchedulable   *bool    `json:"ttft_circuit_break_disable_schedulable,omitempty"`
	TTFTCircuitBreakMaxGroupDisablePct   *int     `json:"ttft_circuit_break_max_group_disable_pct,omitempty"`  // [0, 80], 0 = disallow auto disable
	MinAvailableAccountsFloor            *int     `json:"min_available_accounts_floor,omitempty"`              // [1, 100]
	MinAvailableConcurrencyFloor         *int     `json:"min_available_concurrency_floor,omitempty"`           // [0, 100000]
	MinAvailableConcurrencyRatioPct      *float64 `json:"min_available_concurrency_ratio_pct,omitempty"`       // [0, 95]
	AlertMinAvailableAccounts            *int     `json:"alert_min_available_accounts,omitempty"`              // [0, 100]
	AlertMinAvailableRatioPct            *float64 `json:"alert_min_available_ratio_pct,omitempty"`             // [5, 95]
	AlertMinAvailableConcurrency         *int     `json:"alert_min_available_concurrency,omitempty"`           // [0, 100000]
	AlertMinAvailableConcurrencyRatioPct *float64 `json:"alert_min_available_concurrency_ratio_pct,omitempty"` // 0 or [5, 95]
	HeadMinScore                         *float64 `json:"head_min_score,omitempty"`                            // [40, 95]
	HeadGapPoints                        *float64 `json:"head_gap_points,omitempty"`                           // [1, 15]
	MaxCanariesPerGroup                  *int     `json:"max_canaries_per_group,omitempty"`                    // [1, 10]
}

func ptrSLA[T any](x T) *T { return &x }

func copySLA[T any](x *T) *T {
	if x == nil {
		return nil
	}
	return ptrSLA(*x)
}

func outside[T int | float64](x *T, l, h T) bool {
	return x != nil && (*x < l || *x > h || math.IsNaN(float64(*x)))
}

func NormalizeGroupPolicies(sc *ScoringConfig) {
	if sc.GroupPolicies == nil {
		sc.GroupPolicies = map[string]GroupSLAPolicyOverride{}
	}
	for k, p := range sc.GroupPolicies {
		if p.SLATier == "" {
			p.SLATier = "custom"
		}
		p.Note = redact.Credentials(strings.Map(func(r rune) rune {
			if unicode.IsControl(r) {
				return -1
			}
			return r
		}, p.Note))
		sc.GroupPolicies[k] = p
	}
}

func ValidateGroupPolicies(m map[string]GroupSLAPolicyOverride) error {
	if len(m) > MaxGroupPolicies {
		return errors.New("too many group policies")
	}
	for k, p := range m {
		if !ReCanonicalGroupKey.MatchString(k) || !utf8.ValidString(p.Note) || utf8.RuneCountInString(p.Note) > 120 {
			return errors.New("invalid group key or note")
		}
		switch p.SLATier {
		case "", "vip", "standard", "batch", "custom":
		default:
			return errors.New("invalid SLA tier")
		}
		if outside(p.TTFTCircuitBreakAvgMs, 3000, 120000) {
			return errors.New("invalid TTFTCircuitBreakAvgMs")
		}
		if outside(p.TTFTCircuitBreakMaxGroupDisablePct, 0, 80) {
			return errors.New("invalid TTFTCircuitBreakMaxGroupDisablePct")
		}
		if outside(p.MinAvailableAccountsFloor, 1, 100) {
			return errors.New("invalid MinAvailableAccountsFloor")
		}
		if outside(p.MinAvailableConcurrencyFloor, 0, 100000) {
			return errors.New("invalid MinAvailableConcurrencyFloor")
		}
		if outside(p.MinAvailableConcurrencyRatioPct, 0, 95) {
			return errors.New("invalid MinAvailableConcurrencyRatioPct")
		}
		if outside(p.AlertMinAvailableAccounts, 0, 100) {
			return errors.New("invalid AlertMinAvailableAccounts")
		}
		if outside(p.AlertMinAvailableRatioPct, 5, 95) {
			return errors.New("invalid AlertMinAvailableRatioPct")
		}
		if outside(p.AlertMinAvailableConcurrency, 0, 100000) {
			return errors.New("invalid AlertMinAvailableConcurrency")
		}
		if outside(p.AlertMinAvailableConcurrencyRatioPct, 5, 95) && *p.AlertMinAvailableConcurrencyRatioPct != 0 {
			return errors.New("invalid AlertMinAvailableConcurrencyRatioPct")
		}
		if outside(p.HeadMinScore, 40, 95) {
			return errors.New("invalid HeadMinScore")
		}
		if outside(p.HeadGapPoints, 1, 15) {
			return errors.New("invalid HeadGapPoints")
		}
		if outside(p.MaxCanariesPerGroup, 1, 10) {
			return errors.New("invalid MaxCanariesPerGroup")
		}
	}
	return nil
}

var ErrConfigVersionConflict = errors.New("config version conflict")

type ConfigVersionConflictError struct {
	ExpectedVersion int64 `json:"expected_config_version"`
	CurrentVersion  int64 `json:"current_config_version"`
}

func (e *ConfigVersionConflictError) Error() string {
	return fmt.Sprintf("config version conflict: expected %d, current %d", e.ExpectedVersion, e.CurrentVersion)
}

func (e *ConfigVersionConflictError) Unwrap() error { return ErrConfigVersionConflict }

func ResolveExpectedConfigVersion(v *int64, q, h string) (*int64, error) {
	bad := fmt.Errorf("%w: invalid or inconsistent config version", ErrInvalidArgument)
	if v != nil && *v < 1 {
		return nil, bad
	}
	if h != "" && strings.TrimPrefix(strings.TrimSpace(h), "W/") == "" {
		return nil, bad
	}
	h = strings.TrimPrefix(strings.TrimSpace(h), "W/")
	if len(h) >= 2 && h[0] == '"' && h[len(h)-1] == '"' {
		h = h[1 : len(h)-1]
		if h == "" {
			return nil, bad
		}
	}
	for _, s := range []string{q, h} {
		if s == "" {
			continue
		}
		n, e := strconv.ParseInt(s, 10, 64)
		if e != nil || s[0] == '+' || n < 1 || v != nil && *v != n {
			return nil, bad
		}
		v = &n
	}
	return v, nil
}

type RiskGate struct {
	Level                string   `json:"level"`
	RequiresConfirmation bool     `json:"requires_confirmation"`
	DegradedOLAP         bool     `json:"degraded_olap"`
	Reasons              []string `json:"reasons"`
	Summary              string   `json:"summary"`
}

type GateConflict struct {
	Gate    RiskGate `json:"risk_gate"`
	Version int64    `json:"current_config_version"`
}

func (e *GateConflict) Error() string { return e.Gate.Summary }

type antiNoiseArgumentError struct{ err error }

func (e *antiNoiseArgumentError) Error() string { return e.err.Error() }
func (e *antiNoiseArgumentError) Unwrap() error { return ErrInvalidArgument }

func WriteConflict(w http.ResponseWriter, err error) bool {
	var invalid *antiNoiseArgumentError
	var v *ConfigVersionConflictError
	var g *GateConflict
	switch {
	case errors.As(err, &invalid):
		httpx.WriteError(w, 400, "INVALID_ARGUMENT", invalid.Error())
	case errors.As(err, &v):
		httpx.WriteErrorData(w, 409, "CONFIG_VERSION_CONFLICT", v.Error(), v)
	case errors.As(err, &g):
		httpx.WriteErrorData(w, 409, "HIGH_RISK_CONFIG_CONFIRM_REQUIRED", g.Error(), g)
	default:
		return false
	}
	return true
}

type ConfigRiskGateEvaluator interface {
	EvaluateConfigRiskGate(context.Context, AccountQualityConfig, AccountQualityConfig) (RiskGate, error)
}

type ConfigChangeAuditor interface {
	RecordConfigChangeAudit(AccountQualityConfig, AccountQualityConfig, UpdateConfigOptions)
}

type UpdateConfigOptions struct {
	AuditGeneration       *uint64 `json:"-"`
	checkAntiNoise        bool
	ExpectedConfigVersion *int64 `json:"expected_config_version"`
	EnforceWhatIfGate     bool   `json:"enforce_what_if_gate"`
	HighRiskAck           bool   `json:"high_risk_ack"`
	ChangeReason          string `json:"change_reason"`
	ActorAuthType         string `json:"-"`
	IfMatch               string `json:"-"`
}

func (s *Service) SetConfigRiskGateEvaluator(g ConfigRiskGateEvaluator) { s.gate = g }

func (s *Service) SetConfigChangeAuditor(a ConfigChangeAuditor) { s.auditor = a }

func safeChange(a, b ScoringConfig) bool {
	if a.Enabled && !b.Enabled {
		a.Enabled = false
	}
	if a.Scheduling.Mode == "auto" && b.Scheduling.Mode == "dry_run" {
		a.Scheduling.Mode = "dry_run"
	}
	return a.SchedulingControlDigest() == b.SchedulingControlDigest()
}

// CommitConfigChange runs slow risk evaluation outside the store lock and binds
// the final write to the exact baseline evaluated, even for unversioned clients.
func (s *ConfigStore) CommitConfigChange(ctx context.Context, o UpdateConfigOptions, gate ConfigRiskGateEvaluator, audit ConfigChangeAuditor, mutate func(*AccountQualityConfig) error) (AccountQualityConfig, error) {
	var zero AccountQualityConfig
	if source, ok := audit.(interface{ ConfigAuditGeneration() uint64 }); ok {
		gen := source.ConfigAuditGeneration()
		o.AuditGeneration = &gen
	}
	expected, err := ResolveExpectedConfigVersion(o.ExpectedConfigVersion, "", o.IfMatch)
	if err != nil {
		return zero, err
	}
	if utf8.RuneCountInString(o.ChangeReason) > 200 {
		return zero, fmt.Errorf("%w: reason too long", ErrInvalidArgument)
	}
	if (o.EnforceWhatIfGate || o.checkAntiNoise) && !o.HighRiskAck {
		before := s.Get()
		if expected != nil && *expected != before.ConfigVersion {
			return zero, &ConfigVersionConflictError{*expected, before.ConfigVersion}
		}
		cand := before.Clone()
		if err := mutate(&cand); err != nil {
			return before, err
		}
		if cand.Scoring == nil {
			sc := DefaultScoringConfig()
			cand.Scoring = &sc
		}
		normalizeScoringConfig(cand.Scoring)
		if err := ValidateConfig(cand); err != nil {
			return zero, fmt.Errorf("%w: %v", ErrInvalidArgument, err)
		}
		if o.checkAntiNoise && !reflect.DeepEqual(before.EffectiveScoring().EffectiveAntiNoiseV2(), cand.EffectiveScoring().EffectiveAntiNoiseV2()) {
			o.EnforceWhatIfGate = true
		}
		if o.EnforceWhatIfGate && !safeChange(before.EffectiveScoring(), cand.EffectiveScoring()) {
			var g RiskGate
			if gate != nil {
				g, err = gate.EvaluateConfigRiskGate(ctx, before, cand)
			}
			if gate == nil || err != nil {
				g = RiskGate{"high", true, true, []string{"what_if_olap_unavailable"}, "预演暂不可用，无法评估策略影响。请确认是否应急提交。"}
			}
			if g.RequiresConfirmation {
				return zero, &GateConflict{g, before.ConfigVersion}
			}
		}
		expected = &before.ConfigVersion
	}
	before, after, err := s.UpdateVersioned(expected, mutate)
	if err == nil && audit != nil {
		audit.RecordConfigChangeAudit(before, after, o)
	}
	return after, err
}

func (s *Service) UpdateConfigJSONWithOptions(ctx context.Context, raw []byte, o UpdateConfigOptions) (AccountQualityConfig, error) {
	var m map[string]json.RawMessage
	if json.Unmarshal(raw, &m) != nil || m == nil || json.Unmarshal(raw, &o) != nil {
		return AccountQualityConfig{}, ErrInvalidJSON
	}
	for _, k := range []string{"config_version", "expected_config_version", "high_risk_ack", "enforce_what_if_gate", "change_reason"} {
		delete(m, k)
	}
	var sc map[string]json.RawMessage
	if b, ok := m["scoring"]; ok {
		if json.Unmarshal(b, &sc) != nil || sc == nil {
			return AccountQualityConfig{}, ErrInvalidJSON
		}
	}
	// A JSON null bypasses UnmarshalJSON on the optional configuration pointers.
	for k, b := range m {
		if strings.EqualFold(k, "finops") || strings.EqualFold(k, "model_health") {
			var fo map[string]json.RawMessage
			if json.Unmarshal(b, &fo) != nil || fo == nil {
				return AccountQualityConfig{}, ErrInvalidJSON
			}
		}
	}
	// Prevent an explicit false gate from bypassing an actual anti-noise policy change.
	for k, body := range m {
		if !strings.EqualFold(k, "scoring") {
			continue
		}
		var scoring map[string]json.RawMessage
		if json.Unmarshal(body, &scoring) != nil || scoring == nil {
			return AccountQualityConfig{}, ErrInvalidJSON
		}
		for key := range scoring {
			if strings.EqualFold(key, "anti_noise_v2") {
				o.checkAntiNoise = true
			}
		}
	}
	clean, _ := json.Marshal(m)
	saved, e := s.configStore.CommitConfigChange(ctx, o, s.gate, s.auditor, func(c *AccountQualityConfig) error {
		if _, ok := sc["group_policies"]; ok && c.Scoring != nil {
			c.Scoring.GroupPolicies = nil
		}
		if o.checkAntiNoise && c.Scoring != nil {
			v := c.Scoring.EffectiveAntiNoiseV2()
			c.Scoring.AntiNoiseV2 = &v
		}
		if err := json.Unmarshal(clean, c); err != nil {
			return fmt.Errorf("%w: %v", ErrInvalidJSON, err)
		}
		if o.checkAntiNoise {
			if c.Scoring == nil || c.Scoring.AntiNoiseV2 == nil {
				return &antiNoiseArgumentError{errors.New("anti_noise_v2 cannot be null")}
			}
			if err := ValidateAntiNoiseV2Config(*c.Scoring.AntiNoiseV2); err != nil {
				return &antiNoiseArgumentError{err}
			}
		}
		return nil
	})
	if e == nil {
		s.clearCaches()
		s.notifyConfigChanged()
	}
	return saved, e
}
