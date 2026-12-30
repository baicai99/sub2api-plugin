package alerting

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sub2api-plugin-host/internal/telemetry"
)

const (
	MaxRouteScopePlatforms = 16
	MaxRouteScopeGroupKeys = 50
)

type RouteScope struct {
	Platforms           []string `json:"platforms,omitempty"`
	GroupKeys           []string `json:"group_keys,omitempty"`
	IncludeGlobalEvents bool     `json:"include_global_events,omitempty"`
}

func (s *RouteScope) clone() *RouteScope {
	if s == nil {
		return nil
	}
	return &RouteScope{slices.Clone(s.Platforms), slices.Clone(s.GroupKeys), s.IncludeGlobalEvents}
}

var platformName = regexp.MustCompile("^[a-z0-9_-]{1,32}$")

func normalizeRouteScope(s *RouteScope) (*RouteScope, error) {
	if s == nil || len(s.Platforms)+len(s.GroupKeys) == 0 {
		return nil, nil
	}
	if len(s.Platforms) > MaxRouteScopePlatforms || len(s.GroupKeys) > MaxRouteScopeGroupKeys {
		return nil, ErrInvalidArgument
	}
	r := s.clone()
	for i, p := range r.Platforms {
		p = strings.ToLower(strings.TrimSpace(p))
		if !platformName.MatchString(p) {
			return nil, ErrInvalidArgument
		}
		r.Platforms[i] = p
	}
	for i, k := range r.GroupKeys {
		k = strings.TrimSpace(k)
		if !telemetry.ReCanonicalGroupKey.MatchString(k) {
			return nil, ErrInvalidArgument
		}
		r.GroupKeys[i] = k
	}
	slices.Sort(r.Platforms)
	slices.Sort(r.GroupKeys)
	r.Platforms = slices.Compact(r.Platforms)
	r.GroupKeys = slices.Compact(r.GroupKeys)
	return r, nil
}
func (s *RouteScope) summary() string {
	if s == nil || len(s.Platforms)+len(s.GroupKeys) == 0 {
		return "全范围（全部平台、分组及全池/系统级事件）"
	}
	parts := []string{}
	if len(s.Platforms) > 0 {
		parts = append(parts, "平台=["+strings.Join(s.Platforms, ",")+"]")
	}
	if len(s.GroupKeys) > 0 {
		parts = append(parts, "分组=["+strings.Join(s.GroupKeys, ",")+"]")
	}
	suffix := "（不含全池/系统级事件）"
	if s.IncludeGlobalEvents {
		suffix = "（含全池/系统级事件）"
	}
	return TruncateUTF8(SanitizeText(strings.Join(parts, " 且 ")+suffix), 240)
}
func (s *RouteScope) matches(ev AlertEventItem) bool {
	if s == nil || len(s.Platforms)+len(s.GroupKeys) == 0 {
		return true
	}
	if ev.EventType == EventAutoApplyFailure || ev.EntityKey == "finops:pool" {
		return s.IncludeGlobalEvents
	}
	if len(s.Platforms) > 0 && !slices.ContainsFunc(s.Platforms, func(p string) bool { return strings.EqualFold(ev.Platform, p) }) {
		return false
	}
	return len(s.GroupKeys) == 0 || slices.ContainsFunc(ev.GroupKeys, func(k string) bool { return slices.Contains(s.GroupKeys, k) })
}
func normalizeEventGroupKeys(keys []string, ids []int64, platform string) []string {
	var out []string
	for _, k := range keys {
		if telemetry.ReCanonicalGroupKey.MatchString(k) {
			out = append(out, k)
		}
	}
	for _, id := range ids {
		if id > 0 {
			out = append(out, fmt.Sprintf("group:%d", id))
		}
	}
	if len(out) == 0 && platformName.MatchString(platform) {
		out = append(out, "platform:"+platform)
	}
	slices.Sort(out)
	return slices.Compact(out)
}
func parseHistoryIdentity(key string) (accountID int64, groupKey, model string, planID int64) {
	if rest, ok := strings.CutPrefix(key, "model_health:account:"); ok {
		parts := strings.SplitN(rest, ":", 2)
		id, err := strconv.ParseInt(parts[0], 10, 64)
		if err != nil || id <= 0 {
			return
		}
		if len(parts) == 2 {
			model = SanitizeModelName(parts[1])
		}
		return id, "", model, 0
	}
	if rest, ok := strings.CutPrefix(key, "probe_zombie:account:"); ok {
		parts := strings.SplitN(rest, ":plan:", 2)
		if len(parts) != 2 {
			return
		}
		id, err := strconv.ParseInt(parts[0], 10, 64)
		plan, perr := strconv.ParseInt(parts[1], 10, 64)
		if err != nil || perr != nil || id <= 0 || plan <= 0 {
			return
		}
		return id, "", "", plan
	}
	if strings.HasPrefix(key, "finops:group:") {
		key = strings.TrimPrefix(key, "finops:group:")
	}
	if telemetry.ReCanonicalGroupKey.MatchString(key) {
		groupKey = key
		return
	}
	if k := strings.TrimPrefix(key, "finops:"); strings.HasPrefix(k, "account:") {
		accountID, _ = strconv.ParseInt(strings.TrimPrefix(k, "account:"), 10, 64)
	}
	return
}

func historyIdentity(key string) (int64, string) {
	id, group, _, _ := parseHistoryIdentity(key)
	return id, group
}

func historyMetrics(ev AlertEventItem) map[string]any {
	if !IsFinOpsDomainEventType(ev.EventType) && !IsModelHealthDomainEventType(ev.EventType) {
		return nil
	}
	m := map[string]any{}
	fields := "window_minutes requests actual_cost account_cost gross_margin gross_margin_pct today_loss is_deep_inversion burn_1h_cost baseline_hourly_avg_cost baseline_active_hours spike_ratio today_cost daily_budget_usd budget_used_pct baseline_hit_pct recent_hit_pct drop_pp recent_eligible_reqs recent_eligible_input_tokens extra_uncached_tokens estimated_waste_usd estimated_waste_is_estimate"
	if IsModelHealthDomainEventType(ev.EventType) {
		fields = "total_requests error_rate_pct visible_error_count recovered_error_count silent_failover_rate_pct ttft_p95_ms pool_p50_ms tearing_error_gap_pp tearing_ttft_ratio affected_models consecutive_failures traffic_7d_success fail_24h success_24h"
	}
	for _, k := range strings.Fields(fields) {
		if v, ok := ev.Details[k]; ok {
			switch v.(type) {
			case int, int64, float64, bool, json.Number, nil:
				m[k] = v
			}
		}
	}
	return m
}

func cleanEventText(s string) string {
	return TruncateUTF8(strings.Map(func(r rune) rune {
		if r < 32 || r == 127 {
			return ' '
		}
		return r
	}, SanitizeText(s)), 240)
}

var mdEscape = strings.NewReplacer("`", "′", "[", "［", "]", "］", "<", "＜", ">", "＞", "*", "＊", "@", "＠", "\\", "＼")

func markdownText(s string) string { return mdEscape.Replace(cleanEventText(s)) }
