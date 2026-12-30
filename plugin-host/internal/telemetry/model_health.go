package telemetry

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"math/big"
	"strconv"
)

type ModelHealthConfig struct {
	WatchdogEnabled    bool    `json:"watchdog_enabled"`
	IntervalMinutes    int     `json:"interval_minutes"`
	WindowMinutes      int     `json:"window_minutes"`
	MinSamples         int     `json:"min_samples"`
	TearingErrorGapPP  float64 `json:"tearing_error_gap_pp"`
	TearingTTFTRatio   float64 `json:"tearing_ttft_ratio"`
	TearingTTFTFloorMs int     `json:"tearing_ttft_floor_ms"`
	ZombieFailStreak   int     `json:"zombie_fail_streak"`
}

func DefaultModelHealthConfig() ModelHealthConfig {
	return ModelHealthConfig{true, 5, 60, 5, 15, 2.5, 10000, 5}
}

func (c AccountQualityConfig) EffectiveModelHealth() ModelHealthConfig {
	if c.ModelHealth == nil {
		return DefaultModelHealthConfig()
	}
	return *c.ModelHealth
}

// Decode onto a copy so partial updates preserve omitted settings and failed
// updates cannot mutate a live configuration. Unmarshal rejects trailing tokens.
func (c *ModelHealthConfig) UnmarshalJSON(raw []byte) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	if fields == nil {
		return ErrInvalidJSON
	}
	for _, v := range fields {
		if bytes.Equal(bytes.TrimSpace(v), []byte("null")) {
			return ErrInvalidJSON
		}
	}
	type plain ModelHealthConfig
	next := *c
	if next == (ModelHealthConfig{}) {
		next = DefaultModelHealthConfig()
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode((*plain)(&next)); err != nil {
		return err
	}
	*c = next
	return nil
}

func ValidateModelHealthConfig(c ModelHealthConfig) error {
	for _, field := range []struct {
		name             string
		value, low, high float64
	}{
		{"interval_minutes", float64(c.IntervalMinutes), 5, 60},
		{"window_minutes", float64(c.WindowMinutes), 15, 360},
		{"min_samples", float64(c.MinSamples), 3, 100},
		{"tearing_error_gap_pp", c.TearingErrorGapPP, 5, 60},
		{"tearing_ttft_ratio", c.TearingTTFTRatio, 1.5, 10},
		{"tearing_ttft_floor_ms", float64(c.TearingTTFTFloorMs), 2000, 60000},
		{"zombie_fail_streak", float64(c.ZombieFailStreak), 3, 100},
	} {
		if math.IsNaN(field.value) || field.value < field.low || field.value > field.high {
			return fmt.Errorf("model_health.%s must be in [%g, %g]", field.name, field.low, field.high)
		}
	}
	return nil
}

// markDetailModelFlags uses the full account before truncation. Since both
// tearing thresholds require a strict increase, a minimum cannot flag itself.
func markDetailModelFlags(items []ModelBreakdownItem, cfg ModelHealthConfig, ops bool) {
	minSamples := int64(max(10, cfg.MinSamples))
	var lowest *big.Rat
	var fastest int
	rates := make([]*big.Rat, len(items))
	validLatency := func(m *ModelBreakdownItem) bool {
		return m.TTFTSampleCount >= minSamples && m.TTFTP95Ms != nil && *m.TTFTP95Ms > 0
	}
	for i := range items {
		m := &items[i]
		if ops && m.TotalRequests >= minSamples {
			rates[i] = big.NewRat(m.ErrorCount, m.TotalRequests)
			if lowest == nil || rates[i].Cmp(lowest) < 0 {
				lowest = rates[i]
			}
		}
		if validLatency(m) && (fastest == 0 || *m.TTFTP95Ms < fastest) {
			fastest = *m.TTFTP95Ms
		}
	}
	decimal := func(v float64) *big.Rat {
		r, _ := new(big.Rat).SetString(strconv.FormatFloat(v, 'f', -1, 64))
		return r
	}
	gap := new(big.Rat).Quo(decimal(cfg.TearingErrorGapPP), big.NewRat(100, 1))
	ratio := decimal(cfg.TearingTTFTRatio)
	for i := range items {
		m := &items[i]
		if q := rates[i]; q != nil && q.Cmp(big.NewRat(15, 100)) >= 0 && new(big.Rat).Sub(q, lowest).Cmp(gap) >= 0 {
			m.Flags = append(m.Flags, "tearing_error")
		}
		if validLatency(m) && *m.TTFTP95Ms >= cfg.TearingTTFTFloorMs && big.NewRat(int64(*m.TTFTP95Ms), int64(fastest)).Cmp(ratio) >= 0 {
			m.Flags = append(m.Flags, "tearing_latency")
		}
		// 100R >= 15(S+R) simplifies to 17R >= 3S.
		if r := m.RecoveredErrorCount; ops && r >= 5 {
			recovered := new(big.Int).Mul(big.NewInt(17), big.NewInt(r))
			success := new(big.Int).Mul(big.NewInt(3), big.NewInt(m.SuccessCount))
			if recovered.Cmp(success) >= 0 {
				m.Flags = append(m.Flags, "silent_failover_hotspot")
			}
		}
	}
}
