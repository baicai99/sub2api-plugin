package scoring

import (
	"reflect"
	"strconv"
	"time"

	"sub2api-plugin-host/internal/plugin"
	"sub2api-plugin-host/internal/redact"
	"sub2api-plugin-host/internal/telemetry"
)

const CausalSnapshotSchemaVersion = 2

// Canonical GuardTag enum — 严禁前端/后端私造未登记标签
const (
	GuardTagModelTearingBlockedT1    = "model_tearing_blocked_t1"     // 单主力模型 critical 撕裂拦截升 T1（封顶 T2）
	GuardTagModelTearingCappedT3     = "model_tearing_capped_t3"      // 多主力模型严重撕裂合计占比>=50%（封顶 T3）
	GuardTagT1TearingFallbackLeader  = "t1_tearing_fallback_leader"   // 全组撕裂防黑洞保底放行最优 1 个 T1
	GuardTagProvenGoodExploreAligned = "proven_good_explore_aligned"  // 72h 优质记忆防饿死探索动态对齐活跃档
	GuardTagProvenGoodExploreExtend  = "proven_good_explore_extended" // 稀疏流量无错一次延展 (+10m, 总计<=20m)
	GuardTagCacheColdStartDamped     = "cache_cold_start_damped"      // 大上下文冷启平滑阻尼已生效 (>=1pp 纠偏)
	GuardTagCacheModelExempted       = "cache_model_exempted"         // 池内同行中位缓存率<25% 非缓存模型豁免
	GuardTagZeroTrafficProbeDamped   = "zero_traffic_probe_damped"    // 7d 零真流量 + 僵尸/高败探针 30m+3-tick 阻尼
	GuardTagTTFTCircuitBreak         = "ttft_circuit_break"           // 连续严重 TTFT 触发熔断/降级
	GuardTagGroupSLAFloorProtected   = "group_sla_floor_protected"    // 分组可用数/并发下限拦住 schedulable=false
	GuardTagDwellConfirmed           = "dwell_confirmed"              // 通过非对称驻留期确认后执行变权
	GuardTagCutoverRampDeferred      = "cutover_ramp_deferred"        // 热更 10m 软着陆窗内限速延后
	GuardTagManualIntervention       = "manual_intervention"          // 人工干预（清锁/强解熔断/排空/恢复）
	GuardTagManualRollback           = "manual_rollback"              // 一键回滚
	GuardTagManualPin                = "manual_pin"                   // 人工 Pin/Unpin
)

// AllValidGuardTags 用于 GET /scheduling/audit?guard_tag= 严格白名单校验
var AllValidGuardTags = map[string]struct{}{
	GuardTagModelTearingBlockedT1:    {},
	GuardTagModelTearingCappedT3:     {},
	GuardTagT1TearingFallbackLeader:  {},
	GuardTagProvenGoodExploreAligned: {},
	GuardTagProvenGoodExploreExtend:  {},
	GuardTagCacheColdStartDamped:     {},
	GuardTagCacheModelExempted:       {},
	GuardTagZeroTrafficProbeDamped:   {},
	GuardTagTTFTCircuitBreak:         {},
	GuardTagGroupSLAFloorProtected:   {},
	GuardTagDwellConfirmed:           {},
	GuardTagCutoverRampDeferred:      {},
	GuardTagManualIntervention:       {},
	GuardTagManualRollback:           {},
	GuardTagManualPin:                {},
}

type CausalPoint struct {
	Score            float64  `json:"score"`     // DynamicScore (round2)
	RawScore         float64  `json:"raw_score"` // round2
	EMAScore         float64  `json:"ema_score"` // round2
	Tier             string   `json:"tier"`      // T1..T6
	Priority         int      `json:"priority"`
	GroupRank        int      `json:"group_rank"` // 1-based, 0=池外
	GroupSize        int      `json:"group_size"`
	GroupLeaderScore *float64 `json:"group_leader_score,omitempty"`
	HealthState      string   `json:"health_state"` // healthy|degraded|quarantined|dead|idle
	CacheHitRatePct  *float64 `json:"cache_hit_rate_pct,omitempty"`
	TTFTP95Ms        *int     `json:"ttft_p95_ms,omitempty"`
	ErrorRatePct     *float64 `json:"error_rate_pct,omitempty"`
}

type CausalContribution struct {
	Dim             string   `json:"dim"`   // reliability|ttft|latency|stability|cache_rate
	Label           string   `json:"label"` // 可靠性|首字TTFT|探测延迟|稳定性|缓存命中
	Enabled         bool     `json:"enabled"`
	Available       bool     `json:"available"`
	RawScore        float64  `json:"raw_score"`               // 0..100 (round2)
	EffectiveWeight float64  `json:"effective_weight"`        // 0..1 (round4), 5 维之和=1.0(有证据)或0(无证据)
	WeightedPoints  float64  `json:"weighted_points"`         // round2(RawScore * EffectiveWeight)
	DeltaVsPrev     *float64 `json:"delta_vs_prev,omitempty"` // 当前 WeightedPoints - 上次真实变更 WeightedPoints
}

type ModelTearingEvidenceItem struct {
	Model           string   `json:"model"` // 经 redact.Credentials + 120 字符截断
	Requests24h     int64    `json:"requests_24h"`
	RequestSharePct float64  `json:"request_share_pct"` // 0..100 (round2)
	RevenueSharePct float64  `json:"revenue_share_pct"` // 0..100 (round2, 无成本口径为 0)
	TTFTP95Ms       *int     `json:"ttft_p95_ms,omitempty"`
	ErrorRatePct    *float64 `json:"error_rate_pct,omitempty"`
	Flags           []string `json:"flags,omitempty"`
}

type CausalSnapshot struct {
	SchemaVersion        int                        `json:"schema_version"` // 固定为 2
	Before               *CausalPoint               `json:"before,omitempty"`
	After                CausalPoint                `json:"after"`
	Contributions        []CausalContribution       `json:"contributions"`                    // 恒定 5 项，顺序 reliability,ttft,latency,stability,cache_rate
	WeightedSum          float64                    `json:"weighted_sum"`                     // round2(Σ WeightedPoints)
	ImbalanceDelta       float64                    `json:"imbalance_delta"`                  // ObservedScore - WeightedSum (AM/GM 惩罚 <= 0)
	BayesShrinkageDelta  float64                    `json:"bayes_shrinkage_delta"`            // BayesScore - ObservedScore (向 prior_score 收缩)
	PriorScore           float64                    `json:"prior_score"`                      // 基准先验分（默认 72.0）
	Confidence           float64                    `json:"confidence"`                       // 0..1 (round4)
	RuntimePenalty       float64                    `json:"runtime_penalty"`                  // >= 0 (限流/过载/临时不可调度)
	TPSPenalty           float64                    `json:"tps_penalty"`                      // >= 0
	TTFTPenalty          float64                    `json:"ttft_penalty"`                     // >= 0
	FloorClampDelta      float64                    `json:"floor_clamp_delta"`                // >= 0 (仅当扣罚后<0 归零截断时非零)
	HardCapDelta         float64                    `json:"hard_cap_delta"`                   // <= 0 (仅当 HardCap 封顶时非零)
	EMASmoothingDelta    float64                    `json:"ema_smoothing_delta"`              // EMAScore - RawScore
	ReconciledScore      float64                    `json:"reconciled_score"`                 // 瀑布恒等式加总结果，断言 |ReconciledScore - After.Score| <= 0.1
	GuardTags            []string                   `json:"guard_tags"`                       // 非 nil []string{}
	Reasons              []string                   `json:"reasons"`                          // 非 nil []string{}，全部经 redact.Credentials 清洗
	ModelTearingEvidence []ModelTearingEvidenceItem `json:"model_tearing_evidence,omitempty"` // Top-3 撕裂模型证据
}
type AccountCausalTimelineResponse struct {
	AccountID           int64                 `json:"account_id"`
	AccountName         string                `json:"account_name"`
	Platform            string                `json:"platform"`
	Window              string                `json:"window"` // "24h"|"7d"|"30d"
	Limit               int                   `json:"limit"`
	GeneratedAt         string                `json:"generated_at"`  // RFC3339 UTC
	BridgeStatus        string                `json:"bridge_status"` // active|warming_bypassed|stale_bypassed|degraded_bypassed|disabled|unwired
	BridgeDegraded      bool                  `json:"bridge_degraded"`
	Current             *CausalSnapshot       `json:"current,omitempty"` // 当前实时可验算 5 维瀑布 + 相对上次真实变更 Diff
	ProvenGoodMemory    *ProvenGoodMemoryView `json:"proven_good_memory,omitempty"`
	TotalEventsInWindow int                   `json:"total_events_in_window"`
	HasMore             bool                  `json:"has_more"`
	Events              []CausalTimelineEvent `json:"events"` // 非 nil []，按时间倒序
}

type ProvenGoodMemoryView struct {
	Active           bool    `json:"active"`
	LastProvenGoodAt *string `json:"last_proven_good_at,omitempty"`
	Score            float64 `json:"score"`
	Tier             string  `json:"tier,omitempty"`
	RemainingHours   float64 `json:"remaining_hours"`
	ExploreExtended  bool    `json:"explore_extended"`
}

type CausalTimelineEvent struct {
	RunID              string          `json:"run_id"`
	ExecutedAt         string          `json:"executed_at"`
	Trigger            string          `json:"trigger"`      // auto|manual|rollback|pin|intervention
	Status             string          `json:"status"`       // applied|failed|partial_failed|blocked_transition
	Rollbackable       bool            `json:"rollbackable"` // 实盘且未被回滚且非 pin/rollback/blocked_transition
	RollbackOfRunID    string          `json:"rollback_of_run_id,omitempty"`
	RolledBackByRunID  string          `json:"rolled_back_by_run_id,omitempty"`
	OldPriority        int             `json:"old_priority"`
	NewPriority        int             `json:"new_priority"`
	PriorityDelta      int             `json:"priority_delta"`
	OldSchedulable     *bool           `json:"old_schedulable,omitempty"`
	NewSchedulable     *bool           `json:"new_schedulable,omitempty"`
	SchedulableChanged bool            `json:"schedulable_changed,omitempty"`
	ScoreBefore        *float64        `json:"score_before,omitempty"`
	ScoreAfter         *float64        `json:"score_after,omitempty"`
	ScoreDelta         *float64        `json:"score_delta,omitempty"`
	TierBefore         string          `json:"tier_before,omitempty"`
	TierAfter          string          `json:"tier_after,omitempty"`
	RankBefore         int             `json:"rank_before,omitempty"`
	RankAfter          int             `json:"rank_after,omitempty"`
	GuardTags          []string        `json:"guard_tags"`    // 非 nil []
	Reasons            []string        `json:"reasons"`       // 非 nil []，已脱敏
	LegacyRecord       bool            `json:"legacy_record"` // true 表示 v1.9 无 causal 快照
	Causal             *CausalSnapshot `json:"causal,omitempty"`
}
type AuditHeartbeatInfo struct {
	LastTickAt               *string `json:"last_tick_at"` // RFC3339 UTC 或 null
	LastNoopAt               *string `json:"last_noop_at"` // RFC3339 UTC 或 null
	NoopTicksSinceLastChange int64   `json:"noop_ticks_since_last_change"`
	LastAppliedRunID         string  `json:"last_applied_run_id,omitempty"`
	LastAppliedAt            *string `json:"last_applied_at"`
	RetentionSpanHours       float64 `json:"retention_span_hours"` // 审计文件最旧→最新行时间跨度（小时，round2）
	AuditFileBytes           int64   `json:"audit_file_bytes"`
	AuditMaxBytes            int64   `json:"audit_max_bytes"` // 20971520
	AuditLineCount           int     `json:"audit_line_count"`
	AuditMaxLines            int     `json:"audit_max_lines"` // 10000
}

type AutoHeartbeatState struct {
	LastTickAt               *time.Time `json:"last_tick_at,omitempty"`
	LastNoopAt               *time.Time `json:"last_noop_at,omitempty"`
	NoopTicksSinceLastChange int64      `json:"noop_ticks_since_last_change"`
	LastAppliedRunID         string     `json:"last_applied_run_id,omitempty"`
	LastAppliedAt            *time.Time `json:"last_applied_at,omitempty"`
}

const ModelTearingBridgeMaxAge = 15 * time.Minute

type resolvedModelHealthBridge struct {
	DataFresh          bool
	Active             bool
	Status             string // active|warming_bypassed|stale_bypassed|degraded_bypassed|disabled|unwired
	SnapshotAgeSec     *int64
	LastWatchdogStatus string
	Accounts           map[int64]AccountModelHealthSignal
}

type ModelHealthBridgeProvider func() ModelHealthBridgeSnapshot
type ModelHealthBridgeSnapshot struct {
	GeneratedAt time.Time
	LastStatus  string
	Accounts    map[int64]AccountModelHealthSignal
}
type AccountModelHealthSignal struct {
	AccountID, Total24hRequests, Total24hActualCostMicro int64
	HasRevenueBasis                                      bool
	CriticalModels                                       []ModelTearingModelSignal
	Traffic7dSuccessKnown                                bool
	Traffic7dSuccessTotal                                int64
	HasZombiePlan                                        bool
	ZombieModels                                         []string
	ProbeTotal24h, ProbeFail24h                          int64
	ProbeFailRate24hPct                                  float64
}
type ModelTearingModelSignal struct {
	Model, CellStatus                string
	Requests24h                      int64
	RequestSharePct, RevenueSharePct float64
	TTFTP95Ms                        *int
	ErrorRatePct                     *float64
	Flags                            []string
}

func (s *Service) SetModelHealthBridge(fn ModelHealthBridgeProvider) {
	s.hookMu.Lock()
	s.bridgeProvider = fn
	s.hookMu.Unlock()
}
func (s *Service) snapshotBridge() *ModelHealthBridgeSnapshot {
	s.hookMu.RLock()
	fn := s.bridgeProvider
	s.hookMu.RUnlock()
	if fn == nil {
		return nil
	}
	snap := fn()
	return &snap
}
func resolveBridge(snap *ModelHealthBridgeSnapshot, c telemetry.AntiNoiseV2Config, now time.Time) resolvedModelHealthBridge {
	r := resolvedModelHealthBridge{Status: "unwired"}
	if snap == nil {
		return r
	}
	r.LastWatchdogStatus = snap.LastStatus
	age := now.Sub(snap.GeneratedAt)
	if !snap.GeneratedAt.IsZero() {
		v := int64(age.Seconds())
		r.SnapshotAgeSec = &v
	}
	switch {
	case snap.LastStatus == "disabled":
		r.Status = "disabled"
	case snap.LastStatus == "idle" || snap.GeneratedAt.IsZero():
		r.Status = "warming_bypassed"
	case snap.LastStatus != "ok":
		r.Status = "degraded_bypassed"
	case age < 0 || age > ModelTearingBridgeMaxAge:
		r.Status = "stale_bypassed"
	default:
		r.DataFresh = true
		r.Active = true
		r.Status = "active"
		r.Accounts = snap.Accounts
	}
	if !c.EffectiveModelTearingT1GateEnabled() {
		r.Active = false
		r.Status = "disabled"
	}
	return r
}
func (r resolvedModelHealthBridge) degraded() bool {
	return r.Status != "" && !r.Active && r.Status != "disabled"
}
func (s *Service) publishBridgeDiagnostics(res *poolEvalResult, now time.Time) {
	d := plugin.ModelTearingBridgeDiagnostics{LastEvaluatedAt: now.UTC().Format(time.RFC3339)}
	for _, item := range res.items {
		for _, tag := range item.GuardTags {
			switch tag {
			case GuardTagModelTearingBlockedT1:
				d.BlockedT1Count++
			case GuardTagModelTearingCappedT3:
				d.CappedT3Count++
			case GuardTagT1TearingFallbackLeader:
				d.FallbackLeaderGroups++
			case GuardTagZeroTrafficProbeDamped:
				d.ZombieDampedCount++
			}
		}
	}
	s.bridgeDiagnostics.Store(&d)
}
func (s *Service) ModelTearingBridgeDiagnostics() plugin.ModelTearingBridgeDiagnostics {
	var d plugin.ModelTearingBridgeDiagnostics
	if last := s.bridgeDiagnostics.Load(); last != nil {
		d = *last
	}
	cfg := s.cfgStore.Get().EffectiveScoring().EffectiveAntiNoiseV2()
	r := resolveBridge(s.snapshotBridge(), cfg, s.nowFunc())
	d.Enabled = cfg.EffectiveModelTearingT1GateEnabled()
	d.Status, d.SnapshotAgeSec, d.LastWatchdogStatus = r.Status, r.SnapshotAgeSec, r.LastWatchdogStatus
	return d
}

type AccountCausalBaseline struct {
	Point       CausalPoint        `json:"point"`
	DimWeighted map[string]float64 `json:"dim_weighted"`
}

func (c *CausalSnapshot) baseline() *AccountCausalBaseline {
	if c == nil {
		return nil
	}
	b := &AccountCausalBaseline{Point: c.After, DimWeighted: map[string]float64{}}
	for _, d := range c.Contributions {
		b.DimWeighted[d.Dim] = d.WeightedPoints
	}
	return b
}
func sanitizeCausalText(s string, n int) string {
	r := []rune(redact.Credentials(s))
	return string(r[:min(n, len(r))])
}
func cleanStrings(ss []string) []string {
	out := make([]string, len(ss))
	for i, v := range ss {
		out[i] = sanitizeCausalText(v, 240)
	}
	return out
}
func (c *CausalSnapshot) sanitize() {
	c.Reasons = cleanStrings(c.Reasons)
	c.ModelTearingEvidence = append([]ModelTearingEvidenceItem(nil), c.ModelTearingEvidence[:min(3, len(c.ModelTearingEvidence))]...)
	for i := range c.ModelTearingEvidence {
		m := &c.ModelTearingEvidence[i]
		m.Model = sanitizeCausalText(m.Model, 120)
		m.Flags = cleanStrings(m.Flags)
	}
}

// BuildCausalSnapshot reconciles the displayed, rounded contributions to the same evaluation's EMA.
func BuildCausalSnapshot(item AccountScoringOverviewItem, prev AccountScoringState) *CausalSnapshot {
	b := item.ScoreBreakdown
	c := &CausalSnapshot{SchemaVersion: CausalSnapshotSchemaVersion, GuardTags: append([]string{}, item.GuardTags...), Reasons: item.Reasons, ModelTearingEvidence: item.ModelTearingEvidence,
		Before:     &CausalPoint{Score: round2(b.PrevEMAScore), EMAScore: round2(b.PrevEMAScore), Tier: prev.AssignedTier, Priority: item.CurrentPriority},
		After:      CausalPoint{Score: round2(item.DynamicScore), RawScore: round2(item.RawScore), EMAScore: round2(item.EMAScore), Tier: item.AssignedTier, Priority: item.ProjectedPriority, GroupRank: item.GroupRank, GroupSize: item.GroupPoolSize, GroupLeaderScore: item.GroupLeaderScore, HealthState: item.HealthState, CacheHitRatePct: item.ScoringCacheHitRatePct},
		PriorScore: b.PriorScore, Confidence: b.Confidence, RuntimePenalty: round2(b.RuntimePenalty), TPSPenalty: round2(b.TPSPenalty), TTFTPenalty: round2(b.TTFTPenalty)}
	if prev.LastCausalBaseline != nil {
		point := prev.LastCausalBaseline.Point
		c.Before = &point
	}
	add := func(dim, label string, enabled, avail bool, score, weight float64) {
		d := CausalContribution{Dim: dim, Label: label, Enabled: enabled, Available: avail, RawScore: round2(score), EffectiveWeight: round4(weight), WeightedPoints: round2(score * weight)}
		if prev.LastCausalBaseline != nil {
			v := round2(d.WeightedPoints - prev.LastCausalBaseline.DimWeighted[dim])
			d.DeltaVsPrev = &v
		}
		c.Contributions = append(c.Contributions, d)
		c.WeightedSum += d.WeightedPoints
	}
	add("reliability", "可靠性", b.ReliabilityEnabled, b.ReliabilityAvailable, b.ReliabilityScore, b.ReliabilityWeightEff)
	add("ttft", "首字TTFT", b.TTFTEnabled, b.TTFTAvailable, b.TTFTScore, b.TTFTWeightEff)
	add("latency", "探测延迟", b.LatencyEnabled, b.ProbeAvailable || b.DurationAvailable, b.LatencyCombinedScore, b.ProbeWeightEff+b.DurationWeightEff)
	add("stability", "稳定性", b.StabilityEnabled, b.StabilityAvailable, b.StabilityScore, b.StabilityWeightEff)
	add("cache_rate", "缓存命中", b.CacheRateEnabled, b.CacheRateAvailable, b.CacheRateScore, b.CacheRateWeightEff)
	c.WeightedSum = round2(c.WeightedSum)
	observed := 0.0
	if b.HasActiveEvidence {
		observed = b.ObservedScore
	}
	c.ImbalanceDelta = min(0, round2(observed-c.WeightedSum))
	c.BayesShrinkageDelta = round2(b.BayesScore - observed)
	raw := round2(b.BayesScore - c.RuntimePenalty - c.TPSPenalty - c.TTFTPenalty)
	c.FloorClampDelta = max(0, -raw)
	if b.HardCap != nil {
		c.HardCapDelta = min(0, round2(item.RawScore-clampFloat(raw, 0, 100)))
	}
	c.EMASmoothingDelta = round2(item.EMAScore - item.RawScore)
	c.ReconciledScore = round2(c.WeightedSum + c.ImbalanceDelta + c.BayesShrinkageDelta - c.RuntimePenalty - c.TPSPenalty - c.TTFTPenalty + c.FloorClampDelta + c.HardCapDelta + c.EMASmoothingDelta)
	c.sanitize()
	return c
}

func (c *CausalSnapshot) setWindowMetrics(w WindowTelemetry) {
	c.After.TTFTP95Ms = copyIntPtr(w.TTFTP95Ms)
	if total := w.TotalRequests(); total > 0 {
		pct := round2(100 * float64(w.ErrorCount) / float64(total))
		c.After.ErrorRatePct = &pct
	}
}

func matchesGuard(ch PriorityApplyChange, tags map[string]struct{}) bool {
	if ch.Causal != nil {
		for _, tag := range ch.Causal.GuardTags {
			if _, ok := tags[tag]; ok {
				return true
			}
		}
	}
	return false
}
func hasLiveChanges(r PriorityAuditRecord) bool {
	for _, ch := range r.Changes {
		switch ch.Status {
		case "blocked_transition", "applied", "failed", "partial_failed":
			return true
		}
	}
	return false
}
func sanitizeAuditRecord(r *PriorityAuditRecord) {
	r.Reason = redact.Credentials(r.Reason)
	if r.Changes == nil {
		return
	}
	r.Changes = append([]PriorityApplyChange{}, r.Changes...)
	for i := range r.Changes {
		ch := &r.Changes[i]
		ch.Reason = sanitizeCausalText(ch.Reason, 240)
		if ch.Causal != nil {
			c := *ch.Causal
			c.sanitize()
			ch.Causal = &c
		}
	}
}

// Manual actions change the scheduler slot without re-scoring. Reuse the
// available evaluation without issuing a database query for the audit.
func manualSnapshot(ch PriorityApplyChange, tag, reason string, cfg telemetry.ScoringConfig, items []AccountScoringOverviewItem) *CausalSnapshot {
	a := AccountScoringOverviewItem{DynamicScore: ch.DynamicScore, RawScore: ch.DynamicScore, EMAScore: ch.DynamicScore, ScoreBreakdown: ScoreBreakdown{BayesScore: ch.DynamicScore}}
	for i := range items {
		if items[i].AccountID == ch.AccountID {
			a = items[i]
			break
		}
	}
	a.CurrentPriority, a.ProjectedPriority = ch.OldPriority, ch.NewPriority
	a.Reasons, a.GuardTags = []string{reason}, []string{tag}
	c := BuildCausalSnapshot(a, AccountScoringState{})
	if a.Causal != nil {
		c.After.TTFTP95Ms = a.Causal.After.TTFTP95Ms
		c.After.ErrorRatePct = a.Causal.After.ErrorRatePct
	}
	before := c.After
	before.Priority = ch.OldPriority
	c.Before = &before
	if cfg.EffectiveAlgorithmVersion() == "v2" {
		tiers := cfg.EffectiveV2().Tiers
		if ch.OldPriority > 0 {
			c.Before.Tier = v2InferTierFromPriority(ch.OldPriority, tiers)
		}
		if ch.NewPriority > 0 {
			c.After.Tier = v2InferTierFromPriority(ch.NewPriority, tiers)
		}
	}
	return c
}

func timelineEvent(r PriorityAuditRecord, ch PriorityApplyChange, rolled string) CausalTimelineEvent {
	e := CausalTimelineEvent{RunID: r.RunID, ExecutedAt: r.ExecutedAt, Trigger: r.Trigger, Status: ch.Status, Rollbackable: rolled == "" && r.Trigger != "pin" && r.Trigger != "rollback" && isRollbackableChange(ch), RollbackOfRunID: r.RollbackOfRunID, RolledBackByRunID: rolled, OldPriority: ch.OldPriority, NewPriority: ch.NewPriority, PriorityDelta: ch.PriorityDelta, OldSchedulable: ch.OldSchedulable, NewSchedulable: ch.NewSchedulable, SchedulableChanged: ch.SchedulableChanged, GuardTags: []string{}, Reasons: []string{}, LegacyRecord: ch.Causal == nil, Causal: ch.Causal}
	if c := ch.Causal; c != nil {
		c.sanitize()
		e.GuardTags = append(e.GuardTags, c.GuardTags...)
		e.Reasons = c.Reasons
		e.ScoreAfter = &c.After.Score
		e.TierAfter, e.RankAfter = c.After.Tier, c.After.GroupRank
		if c.Before != nil {
			e.ScoreBefore = &c.Before.Score
			delta := round2(c.After.Score - c.Before.Score)
			e.ScoreDelta = &delta
			e.TierBefore, e.RankBefore = c.Before.Tier, c.Before.GroupRank
		}
	} else {
		e.Reasons = cleanStrings([]string{ch.Reason})
	}
	return e
}

const CutoverRampMinutes = 10
const MaxNonEmergencyChangesPerTick = 3

func (p PriorityChangePlan) rampOrder() int {
	if p.emergency || p.TargetSchedulable != nil || p.Action == PriorityActionCircuitBreak {
		return 0
	}
	if p.Causal != nil {
		if p.PriorityDelta > 0 && (sliceContainsString(p.Causal.GuardTags, GuardTagModelTearingBlockedT1) || sliceContainsString(p.Causal.GuardTags, GuardTagModelTearingCappedT3)) {
			return 1
		}
		if sliceContainsString(p.Causal.GuardTags, GuardTagProvenGoodExploreAligned) {
			return 2
		}
	}
	return 3
}

func (s *Service) recordAutoHeartbeat(now time.Time, runID string, noop bool, summary PriorityAuditSummary) (AutoHeartbeatState, bool) {
	s.heartbeatMu.Lock()
	defer s.heartbeatMu.Unlock()
	h := &s.heartbeat
	h.LastTickAt = &now
	if noop {
		h.LastNoopAt = &now
		h.NoopTicksSinceLastChange++
	} else if summary.Applied > 0 || summary.PartialFailed > 0 {
		h.LastAppliedAt = &now
		h.LastAppliedRunID = runID
		h.NoopTicksSinceLastChange = 0
	}
	return *h, s.lastHeartbeatFlushAt.IsZero() || now.Sub(s.lastHeartbeatFlushAt) >= 5*time.Minute
}

// Time-only refreshes can wait for the heartbeat. Persist every safety, dwell or score transition immediately.
func criticalStateChange(a, b ScoringStateFile) bool {
	if len(a.Accounts) != len(b.Accounts) || a.ScoringProfileHash != b.ScoringProfileHash {
		return true
	}
	for k, y := range b.Accounts {
		x, ok := a.Accounts[k]
		if !ok {
			return true
		}
		x.LastEvaluatedAt, x.LastSeenActiveAt = y.LastEvaluatedAt, y.LastSeenActiveAt
		if x.LastProvenGoodAt != nil && y.LastProvenGoodAt != nil {
			x.LastProvenGoodAt = y.LastProvenGoodAt
		}
		if !reflect.DeepEqual(x, y) {
			return true
		}
	}
	return false
}
func filterAuditChanges(changes []PriorityApplyChange, plans []PriorityChangePlan, st *ScoringStateFile, auto bool) []PriorityApplyChange {
	byID := make(map[int64]PriorityChangePlan, len(plans))
	for _, p := range plans {
		byID[p.AccountID] = p
	}
	kept := make([]PriorityApplyChange, 0)
	for i := range changes {
		ch := &changes[i]
		p := byID[ch.AccountID]
		ch.Reason = sanitizeCausalText(ch.Reason, 240)
		if ch.Causal == nil {
			ch.Causal = p.Causal
		}
		if ch.Causal != nil {
			c := *ch.Causal
			c.sanitize()
			ch.Causal = &c
		}
		entered := false
		if auto && ch.Causal != nil && p.SkipReason != "intervened_mid_flight" && p.SkipReason != "pinned_mid_flight" {
			key := strconv.FormatInt(ch.AccountID, 10)
			state := st.Accounts[key]
			var edges []string
			for _, tag := range ch.Causal.GuardTags {
				switch tag {
				case GuardTagModelTearingBlockedT1, GuardTagModelTearingCappedT3, GuardTagZeroTrafficProbeDamped:
					edges = append(edges, tag)
					if !sliceContainsString(state.ActiveEdgeGuardTags, tag) {
						entered = true
					}
				}
			}
			state.ActiveEdgeGuardTags = edges
			if st.Accounts != nil {
				st.Accounts[key] = state
			}
		}
		if ch.Status == "skipped" {
			if !entered {
				continue
			}
			ch.Status = "blocked_transition"
			ch.NewPriority = ch.OldPriority
			ch.PriorityDelta = 0
			ch.Causal.After.Priority = ch.OldPriority
			ch.PriorityApplied = boolPtr(false)
			ch.SchedulableApplied = boolPtr(false)
			ch.SchedulableChanged = false
			ch.NewSchedulable = ch.OldSchedulable
		}
		kept = append(kept, *ch)
	}
	return kept
}
