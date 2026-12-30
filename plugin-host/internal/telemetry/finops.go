package telemetry

import (
	"bytes"
	"encoding/json"
	"fmt"
)

type FinOpsConfig struct {
	Guardrail FinOpsGuardrailCfg `json:"guardrail"`
	Watchdog  FinOpsWatchdogCfg  `json:"watchdog"`
}
type FinOpsGuardrailCfg struct {
	MinCostUSD             float64 `json:"min_cost_usd"`
	DeepInversionLossUSD   float64 `json:"deep_inversion_loss_usd"`
	DeepInversionMarginPct float64 `json:"deep_inversion_margin_pct"`
	ThinMarginPct          float64 `json:"thin_margin_pct"`
	HighROIMarginPct       float64 `json:"high_roi_margin_pct"`
}
type FinOpsGroupOverride struct {
	MinCostUSD             *float64 `json:"min_cost_usd,omitempty"`
	DeepInversionLossUSD   *float64 `json:"deep_inversion_loss_usd,omitempty"`
	DeepInversionMarginPct *float64 `json:"deep_inversion_margin_pct,omitempty"`
	ThinMarginPct          *float64 `json:"thin_margin_pct,omitempty"`
	HighROIMarginPct       *float64 `json:"high_roi_margin_pct,omitempty"`
	DailyBudgetUSD         *float64 `json:"daily_budget_usd,omitempty"`
}
type FinOpsWatchdogCfg struct {
	Enabled            bool                           `json:"enabled"`
	IntervalMinutes    int                            `json:"interval_minutes"`
	WindowMinutes      int                            `json:"window_minutes"`
	PoolDailyBudgetUSD *float64                       `json:"pool_daily_budget_usd"`
	GroupOverrides     map[string]FinOpsGroupOverride `json:"group_overrides"`
}

func DefaultFinOpsConfig() FinOpsConfig {
	return FinOpsConfig{FinOpsGuardrailCfg{1, 5, -10, 5, 15}, FinOpsWatchdogCfg{true, 5, 60, nil, map[string]FinOpsGroupOverride{}}}
}
func (c *FinOpsConfig) UnmarshalJSON(raw []byte) error {
	type plain FinOpsConfig
	if c.Watchdog.IntervalMinutes == 0 {
		*c = DefaultFinOpsConfig()
	}
	var fields struct {
		Guardrail json.RawMessage `json:"guardrail"`
		Watchdog  json.RawMessage `json:"watchdog"`
	}
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	isNull := func(v json.RawMessage) bool { return bytes.Equal(bytes.TrimSpace(v), []byte("null")) }
	if isNull(fields.Guardrail) || isNull(fields.Watchdog) {
		return ErrInvalidJSON
	}
	if fields.Watchdog != nil {
		var w struct {
			Groups json.RawMessage `json:"group_overrides"`
		}
		if err := json.Unmarshal(fields.Watchdog, &w); err != nil {
			return err
		}
		if isNull(w.Groups) {
			return ErrInvalidJSON
		}
		if w.Groups != nil {
			c.Watchdog.GroupOverrides = nil
		}
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode((*plain)(c)); err != nil {
		return err
	}
	if c.Watchdog.GroupOverrides == nil {
		c.Watchdog.GroupOverrides = map[string]FinOpsGroupOverride{}
	}
	return nil
}
func copyUSD(x *float64) *float64 {
	if x == nil {
		return nil
	}
	v := *x
	return &v
}
func (c FinOpsConfig) Clone() FinOpsConfig {
	w := &c.Watchdog
	w.PoolDailyBudgetUSD = copyUSD(w.PoolDailyBudgetUSD)
	groups := w.GroupOverrides
	w.GroupOverrides = make(map[string]FinOpsGroupOverride, len(groups))
	for k, g := range groups {
		w.GroupOverrides[k] = FinOpsGroupOverride{copyUSD(g.MinCostUSD), copyUSD(g.DeepInversionLossUSD), copyUSD(g.DeepInversionMarginPct), copyUSD(g.ThinMarginPct), copyUSD(g.HighROIMarginPct), copyUSD(g.DailyBudgetUSD)}
	}
	return c
}
func (c AccountQualityConfig) EffectiveFinOps() FinOpsConfig {
	if c.FinOps == nil {
		return DefaultFinOpsConfig()
	}
	return c.FinOps.Clone()
}
func (g FinOpsGroupOverride) Apply(r FinOpsGuardrailCfg) FinOpsGuardrailCfg {
	if g.MinCostUSD != nil {
		r.MinCostUSD = *g.MinCostUSD
	}
	if g.DeepInversionLossUSD != nil {
		r.DeepInversionLossUSD = *g.DeepInversionLossUSD
	}
	if g.DeepInversionMarginPct != nil {
		r.DeepInversionMarginPct = *g.DeepInversionMarginPct
	}
	if g.ThinMarginPct != nil {
		r.ThinMarginPct = *g.ThinMarginPct
	}
	if g.HighROIMarginPct != nil {
		r.HighROIMarginPct = *g.HighROIMarginPct
	}
	return r
}
func ValidateFinOpsConfig(c FinOpsConfig) error {
	valid := func(r FinOpsGuardrailCfg, b *float64) bool {
		return r.MinCostUSD >= .01 && r.MinCostUSD <= 10000 && r.DeepInversionLossUSD >= .1 && r.DeepInversionLossUSD <= 100000 && r.DeepInversionMarginPct >= -100 && r.DeepInversionMarginPct <= 0 && r.ThinMarginPct >= 0 && r.ThinMarginPct <= 80 && r.HighROIMarginPct >= 1 && r.HighROIMarginPct <= 95 && r.HighROIMarginPct > r.ThinMarginPct && (b == nil || *b >= 1 && *b <= 10000000)
	}
	w := c.Watchdog
	if !valid(c.Guardrail, w.PoolDailyBudgetUSD) || w.IntervalMinutes < 5 || w.IntervalMinutes > 60 || w.WindowMinutes < 15 || w.WindowMinutes > 360 || len(w.GroupOverrides) > 100 {
		return fmt.Errorf("invalid finops guardrail or watchdog")
	}
	for k, g := range w.GroupOverrides {
		if !ReCanonicalGroupKey.MatchString(k) || !valid(g.Apply(c.Guardrail), g.DailyBudgetUSD) {
			return fmt.Errorf("invalid finops group override")
		}
	}
	return nil
}
