package scoring

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"sub2api-plugin-host/internal/redact"
	"sub2api-plugin-host/internal/telemetry"
)

type stateMutationRecord struct {
	Seq        uint64
	AccountIDs []int64
	Action     string
	At         time.Time
}

func (s *Service) recordMutationLocked(ids []int64, action string, now time.Time) {
	if len(s.recentMutations) >= 512 {
		s.recentMutations = s.recentMutations[1:]
	}
	s.recentMutations = append(s.recentMutations, stateMutationRecord{s.stateMutationSeq.Add(1), ids, action, now})
}

func (s *Service) mutatedAccountIDsSinceLocked(seq uint64) (map[int64]bool, bool) {
	ids := map[int64]bool{}
	if seq == s.stateMutationSeq.Load() {
		return ids, false
	}
	if len(s.recentMutations) == 0 || s.recentMutations[0].Seq > seq+1 {
		return ids, true
	}
	for _, r := range s.recentMutations {
		if r.Seq > seq {
			for _, id := range r.AccountIDs {
				ids[id] = true
			}
		}
	}
	return ids, false
}

func (s *Service) SetBlackoutOverrideObserver(obs BlackoutOverrideObserver) {
	s.hookMu.Lock()
	s.blackoutOverrideObserver = obs
	s.hookMu.Unlock()
}

func (s *Service) notifyBlackoutOverride(ev BlackoutOverrideEvent) {
	s.hookMu.RLock()
	obs := s.blackoutOverrideObserver
	s.hookMu.RUnlock()
	if obs != nil {
		obs.ObserveBlackoutOverride(ev)
	}
}

func clearDrain(st *AccountScoringState) {
	st.ManualDrainedAt = nil
	st.ManualDrainReason = ""
	st.PreDrainPriority = nil
}

func setControls(a *AccountScoringOverviewItem, st AccountScoringState, confirmed bool, cfg telemetry.ScoringConfig, now time.Time) {
	dur := time.Duration(cfg.EffectiveV2().AuthLockMinutes) * time.Minute
	if dur < 0 {
		dur = 120 * time.Minute
	}
	if confirmed || st.LastAuthErrorAt != nil {
		until := now.Add(dur)
		if !confirmed {
			until = st.LastAuthErrorAt.Add(dur)
		}
		if confirmed || until.After(now) {
			a.AuthLocked = true
			a.AuthLockUntil = formatTimeOpt(&until)
			a.AuthLockRemainingSec = int64(math.Ceil(until.Sub(now).Seconds()))
		}
	}
	a.LastAuthErrorAt = formatTimeOpt(st.LastAuthErrorAt)
	a.AuthResetAt = watermarkTime(st.AuthResetAt)
	a.TTFTCBResetAt = watermarkTime(st.TTFTCBResetAt)
	a.CircuitBreakFailCount = st.CircuitBreakFailCount
	a.CircuitBrokenByPlugin = st.CircuitBrokenByPlugin && !a.Schedulable && a.HealthState != HealthStateDead
	if a.CircuitBrokenByPlugin {
		a.CircuitBreakResumeAt = formatTimeOpt(st.CircuitBreakResumeAt)
	} else {
		a.CircuitBreakResumeAt = nil
	}
	a.ManualDrained = st.ManualDrainedAt != nil && !a.Schedulable
	if a.ManualDrained {
		a.ManualDrainedAt = formatTimeOpt(st.ManualDrainedAt)
		a.ManualDrainReason = st.ManualDrainReason
		a.PreDrainPriority = copyIntPtr(st.PreDrainPriority)
	}
	a.LastInterventionAction = st.LastInterventionAction
	a.LastInterventionAt = formatTimeOpt(st.LastInterventionAt)
}

func watermarkTime(t *time.Time) *string {
	if t == nil {
		return nil
	}
	v := t.UTC().Format(time.RFC3339Nano)
	return &v
}

var interventionKey = regexp.MustCompile(`^[A-Za-z0-9._:-]{8,128}$`)

func sanitizeInterventionReason(raw string) string {
	clean := strings.Join(strings.Fields(redact.Credentials(raw)), " ")
	// Never count a truncated redaction marker as operator input.
	var b strings.Builder
	for n := 0; clean != "" && n < 200; {
		if strings.HasPrefix(clean, redact.Placeholder) {
			if n+len(redact.Placeholder) > 200 {
				break
			}
			b.WriteString(redact.Placeholder)
			n += len(redact.Placeholder)
			clean = clean[len(redact.Placeholder):]
			continue
		}
		r, size := utf8.DecodeRuneInString(clean)
		b.WriteRune(r)
		n++
		clean = clean[size:]
	}
	return strings.TrimSpace(b.String())
}

func meaningfulReasonRunes(clean string) int {
	n := 0
	for _, r := range strings.ReplaceAll(clean, redact.Placeholder, "") {
		if unicode.IsGraphic(r) && !unicode.IsSpace(r) {
			n++
		}
	}
	return n
}

type interventionError struct {
	status    int
	code, msg string
}

func (e *interventionError) Error() string { return e.msg }

func reject(status int, code, msg string) error { return &interventionError{status, code, msg} }

func (q AccountInterventionRequest) validate() error {
	switch q.Action {
	case "clear_auth_lock", "force_unbreak_cb", "manual_drain", "manual_undrain":
	default:
		return reject(400, "INVALID_ARGUMENT", "invalid action")
	}
	if q.AcknowledgeBlackoutRisk && q.Action != "manual_drain" {
		return reject(400, "INVALID_ARGUMENT", "blackout acknowledgement requires manual_drain")
	}
	if q.AccountID <= 0 ||
		q.TargetPriority != nil && (*q.TargetPriority < 1 || *q.TargetPriority > 1000) ||
		utf8.RuneCountInString(strings.TrimSpace(q.Reason)) > 200 ||
		q.IdempotencyKey != "" && !interventionKey.MatchString(q.IdempotencyKey) {
		return reject(400, "INVALID_ARGUMENT", "invalid account_id, priority, reason or idempotency_key")
	}
	return nil
}

func (q AccountInterventionRequest) fingerprint() string {
	q.Reason = ""
	q.IdempotencyKey = ""
	q.DryRun = nil
	// The wire field is optional, but the operation has only two meanings.
	q.EnableSchedulable = boolPtr(q.EnableSchedulable != nil && *q.EnableSchedulable)
	data, _ := json.Marshal(q)
	return string(data)
}

func replayableIntervention(rec PriorityAuditRecord, key string, since time.Time) bool {
	if rec.Trigger != "intervention" || rec.IdempotencyKey != key || rec.InterventionResult == nil {
		return false
	}
	t, err := time.Parse(time.RFC3339Nano, rec.ExecutedAt)
	if err != nil || t.Before(since) {
		return false
	}
	switch rec.InterventionResult.Status {
	case "applied", "partial_failed", "noop":
		return true
	}
	return false
}

func (s *Store) FindInterventionByIdempotencyKey(key string, since time.Time) (*PriorityAuditRecord, error) {
	s.auditMu.Lock()
	defer s.auditMu.Unlock()
	lines, err := readNonEmptyLines(s.AuditPath())
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	for i := len(lines) - 1; i >= 0; i-- {
		var rec PriorityAuditRecord
		if json.Unmarshal(lines[i], &rec) != nil {
			continue
		}
		if replayableIntervention(rec, key, since) {
			return &rec, nil
		}
		// Auto batches may finish out of order. Only intervention timestamps
		// are serialized for the entire operation.
		if rec.Trigger == "intervention" {
			if ts, err := time.Parse(time.RFC3339Nano, rec.ExecutedAt); err == nil && ts.Before(since) {
				break
			}
		}
	}
	return nil, nil
}

func (s *Service) replayLocked(q AccountInterventionRequest, now time.Time) (*AccountInterventionResponse, error) {
	if q.IdempotencyKey == "" {
		return nil, nil
	}
	since := now.Add(-10 * time.Minute)
	var rec *PriorityAuditRecord
	for i := len(s.replayCache) - 1; i >= 0; i-- {
		if replayableIntervention(s.replayCache[i], q.IdempotencyKey, since) {
			rec = &s.replayCache[i]
			break
		}
	}
	if rec == nil {
		var err error
		rec, err = s.store.FindInterventionByIdempotencyKey(q.IdempotencyKey, since)
		if err != nil {
			return nil, reject(503, "PERSISTENCE_UNAVAILABLE", "无法读取审计记录")
		}
	}
	if rec == nil {
		return nil, nil
	}
	// Older records may have serialized the default false as null.
	fingerprint := strings.Replace(rec.InterventionFingerprint, `"enable_schedulable":null`, `"enable_schedulable":false`, 1)
	if fingerprint != q.fingerprint() {
		return nil, reject(409, "IDEMPOTENCY_CONFLICT", "幂等键已用于不同的请求")
	}
	out := cloneInterventionResult(rec.InterventionResult)
	out.IdempotentReplay = true
	return out, nil
}

func cloneInterventionResult(r *AccountInterventionResponse) *AccountInterventionResponse {
	data, _ := json.Marshal(r)
	var out AccountInterventionResponse
	_ = json.Unmarshal(data, &out)
	return &out
}

// InterveneAccount previews without a write lock. Live operations serialize
// the topology read, upstream changes, audit and replay cache under applyMu.
func (s *Service) InterveneAccount(ctx context.Context, q AccountInterventionRequest, auth ForwardedAuth) (*AccountInterventionResponse, error) {
	if err := q.validate(); err != nil {
		return nil, err
	}
	q.Reason = sanitizeInterventionReason(q.Reason)
	dry := q.DryRun == nil || *q.DryRun
	var event BlackoutOverrideEvent
	if !dry {
		s.applyMu.Lock()
		defer func() {
			s.applyMu.Unlock()
			if len(event.Groups) > 0 {
				s.notifyBlackoutOverride(event)
			}
		}()
	}
	if !s.isPluginEnabled() {
		return nil, reject(404, "PLUGIN_DISABLED", "插件已停用")
	}
	now := s.nowFunc().UTC().Truncate(time.Microsecond)
	var gen uint64
	if s.store != nil {
		gen = s.store.PurgeGen()
	}
	if !dry {
		if s.syncClient == nil || (strings.TrimSpace(auth.BearerToken) == "" && strings.TrimSpace(auth.APIKey) == "" && !s.syncClient.HasDefaultAPIKey()) {
			return nil, reject(412, "ADMIN_CREDENTIAL_REQUIRED", "需要管理员写凭据")
		}
		if s.store == nil {
			return nil, reject(503, "PERSISTENCE_UNAVAILABLE", "持久层不可用")
		}
		if r, err := s.replayLocked(q, now); err != nil || r != nil {
			return r, err
		}
		if pending, g, ok := s.persistHealth.PendingState(); ok && g == gen {
			err := s.store.CheckWritableIfGen(gen)
			if err == nil {
				err = s.store.SaveStateIfGen(gen, *pending)
			}
			if err != nil {
				if errors.Is(err, ErrStorePurged) {
					return nil, reject(404, "PLUGIN_DISABLED", "插件已停用")
				}
				s.persistHealth.RecordStateSaveFailure(err, now, nil, gen)
				return nil, reject(503, "PERSISTENCE_UNAVAILABLE", "无法保存待写状态")
			}
			s.persistHealth.ClearPendingState(gen)
		}
	}
	// Keep the persisted state separate from projected dwell/CB transitions.
	state := emptyScoringState()
	if s.store != nil {
		loaded := s.store.LoadStateDetailed()
		if loaded.Degraded && !dry {
			cause := loaded.PrimaryErr
			if cause == nil || errors.Is(cause, os.ErrNotExist) {
				cause = firstNonNilErr(loaded.BackupErr, cause)
			}
			s.persistHealth.RecordStateLoadDegraded(cause, now)
			return nil, reject(503, "STATE_LOAD_DEGRADED", "状态文件受损")
		}
		state = loaded.State
	}
	pool, err := s.evaluatePool(telemetry.WithPGClass(ctx, telemetry.PGClassRealTime), now, false, false)
	if err != nil {
		return nil, reject(503, "SCORING_QUERY_FAILED", "无法获取账号状态")
	}
	if !dry && pool.stateLoadDegraded {
		return nil, reject(503, "STATE_LOAD_DEGRADED", "状态文件受损")
	}
	key := strconv.FormatInt(q.AccountID, 10)
	prev := state.Accounts[key]
	r, next, noop, err := previewIntervention(q, pool, prev, now, dry)
	if err != nil || dry {
		return r, err
	}
	if !s.isPluginEnabled() || gen != s.store.PurgeGen() {
		return nil, reject(404, "PLUGIN_DISABLED", "插件已停用")
	}
	if toPinnedSet(s.cfgStore.Get().EffectiveScoring().Scheduling.PinnedAccountIDs)[q.AccountID] {
		return r, reject(409, "ACCOUNT_PINNED", "请先取消 Pin 固定")
	}
	if err := s.store.CheckWritableIfGen(gen); err != nil {
		if errors.Is(err, ErrStorePurged) {
			return nil, reject(404, "PLUGIN_DISABLED", "插件已停用")
		}
		s.persistHealth.RecordPrecheckFailure(err, now)
		return nil, reject(503, "PERSISTENCE_UNAVAILABLE", "持久层不可写")
	}
	if gen != s.store.PurgeGen() || !s.isPluginEnabled() {
		return nil, reject(404, "PLUGIN_DISABLED", "插件已停用")
	}
	r.RunID = "itv-" + strings.TrimPrefix(generateRunID(now), "apply-")
	ch, execErr := s.executeIntervention(ctx, r, auth, noop, gen)
	if r.Status != "applied" {
		r.ForcedBlackoutOverride = false
		r.ForcedFloorOverride = false
	}
	if r.Status == "partial_failed" {
		next = prev
		setInterventionAnchor(&next, q, r.After.Priority, now)
	}
	ch.Causal = manualSnapshot(ch, GuardTagManualIntervention, q.Reason, pool.scCfg, pool.items)
	rec := PriorityAuditRecord{SchemaVersion: 2, AlgorithmVersion: s.cfgStore.Get().EffectiveScoring().EffectiveAlgorithmVersion(),
		Trigger:                "intervention",
		RunID:                  r.RunID,
		ExecutedAt:             now.Format(time.RFC3339Nano),
		ActorAuthType:          auth.AuthType,
		Reason:                 q.Reason,
		InterventionAction:     q.Action,
		IdempotencyKey:         q.IdempotencyKey,
		ForcedBlackoutOverride: r.ForcedBlackoutOverride, ForcedFloorOverride: r.ForcedFloorOverride,
		ClearedFields: r.After.ClearedFields,
		Changes:       []PriorityApplyChange{ch},
	}
	rec.Summary = summarizeApplyChanges([]PriorityChangePlan{{AccountID: q.AccountID}}, rec.Changes)
	if !isRollbackableChange(ch) {
		rec.Summary.Applied = 0
	}
	if r.Status == "applied" || r.Status == "partial_failed" {
		if state.Accounts == nil {
			state.Accounts = map[string]AccountScoringState{}
		}
		next.LastCausalBaseline = ch.Causal.baseline()
		state.Accounts[key] = next
		state.UpdatedAt = now
		s.recordMutationLocked([]int64{q.AccountID}, q.Action, now)
		if err := s.store.SaveStateIfGen(gen, state); err != nil {
			if !errors.Is(err, ErrStorePurged) {
				s.persistHealth.RecordStateSaveFailure(err, now, &state, gen)
				r.PersistenceWarnings = append(r.PersistenceWarnings, "state_save_failed:"+classifyPersistenceErrorCode(err))
			}
		} else if r.Status == "applied" {
			if q.Action == "clear_auth_lock" || q.Action == "manual_undrain" && q.ResetWatermarks {
				rec.WatermarksSet = append(rec.WatermarksSet, "auth")
			}
			if q.Action == "force_unbreak_cb" || q.Action == "manual_undrain" && q.ResetWatermarks {
				rec.WatermarksSet = append(rec.WatermarksSet, "ttft_cb")
			}
		}
	}
	rec.PersistenceWarnings = r.PersistenceWarnings
	if q.IdempotencyKey != "" && r.Status != "failed" {
		rec.InterventionFingerprint = q.fingerprint()
		rec.InterventionResult = cloneInterventionResult(r)
	}
	if err := s.store.AppendAuditIfGen(gen, rec); err != nil && !errors.Is(err, ErrStorePurged) {
		s.persistHealth.RecordAuditAppendFailure(err, now)
		r.PersistenceWarnings = append(r.PersistenceWarnings, "audit_append_failed:"+classifyPersistenceErrorCode(err))
	}
	if rec.InterventionResult != nil {
		rec.InterventionResult.PersistenceWarnings = append([]string{}, r.PersistenceWarnings...)
		if len(s.replayCache) >= 1000 {
			s.replayCache = s.replayCache[1:]
		}
		s.replayCache = append(s.replayCache, rec)
	}
	if r.Status == "applied" || r.Status == "partial_failed" {
		if gen == s.store.PurgeGen() && len(r.PersistenceWarnings) == 0 && s.persistHealth.RecordFullPersistSuccess(now) {
			s.resetAutoProbeThrottle()
		}
		s.InvalidateCache()
		s.notifyPriorityApplied()
	}
	if r.ForcedBlackoutOverride && r.Status == "applied" {
		event = overrideEvent(r, pool, q.Reason, auth.AuthType, now)
	}
	return r, execErr
}

func setInterventionAnchor(st *AccountScoringState, q AccountInterventionRequest, p int, now time.Time) {
	st.AccountID = q.AccountID
	st.LastAppliedPriority = &p
	st.LastAppliedAt = &now
	st.LastPriorityChangeAt = &now
	st.LastProjectedPriority = p
	st.LastInterventionAt = &now
	st.LastInterventionAction = q.Action
}

func previewIntervention(q AccountInterventionRequest, pool *poolEvalResult, st AccountScoringState, now time.Time, dry bool) (*AccountInterventionResponse, AccountScoringState, bool, error) {
	var target GroupTopologyAccountInput
	for _, a := range pool.topoInputs {
		if a.Item.AccountID == q.AccountID {
			target = a
			break
		}
	}
	a := target.Item
	if a.AccountID == 0 {
		return nil, st, false, reject(404, "ACCOUNT_NOT_FOUND", "账号不存在")
	}
	before := AccountInterventionBefore{
		Priority:               a.CurrentPriority,
		Schedulable:            a.Schedulable,
		HealthState:            a.HealthState,
		AssignedTier:           a.AssignedTier,
		Pinned:                 a.Pinned,
		AuthLocked:             a.AuthLocked,
		AuthLockUntil:          a.AuthLockUntil,
		AuthLockRemainingSec:   a.AuthLockRemainingSec,
		LastAuthErrorAt:        a.LastAuthErrorAt,
		AuthResetAt:            a.AuthResetAt,
		CircuitBrokenByPlugin:  st.CircuitBrokenByPlugin,
		CircuitBreakResumeAt:   a.CircuitBreakResumeAt,
		CircuitBreakFailCount:  a.CircuitBreakFailCount,
		TTFTCBResetAt:          a.TTFTCBResetAt,
		ManualDrained:          a.ManualDrained,
		ManualDrainedAt:        a.ManualDrainedAt,
		ManualDrainReason:      a.ManualDrainReason,
		PreDrainPriority:       a.PreDrainPriority,
		LastInterventionAt:     a.LastInterventionAt,
		LastInterventionAction: a.LastInterventionAction,
	}
	r := &AccountInterventionResponse{
		AccountID:           a.AccountID,
		AccountName:         a.Name,
		Platform:            a.Platform,
		RuntimeStatus:       a.Status,
		Action:              q.Action,
		DryRun:              dry,
		Status:              "preview",
		Before:              before,
		Warnings:            []string{},
		PersistenceWarnings: []string{},
		GroupImpacts:        []AccountInterventionImpact{},
	}
	tiers := pool.scCfg.EffectiveV2().Tiers
	best := 0
	for _, peer := range pool.topoInputs {
		if peer.Item.AccountID == a.AccountID || !availableMember(peer) || peer.RawHealthState != HealthStateHealthy {
			continue
		}
		for _, k := range target.GroupKeys {
			if sliceContainsString(peer.GroupKeys, k) && (best == 0 || peer.Item.CurrentPriority < best) {
				best = peer.Item.CurrentPriority
			}
		}
	}
	rec := computeV2CanaryPriority(tiers, best)
	if pool.scCfg.EffectiveAlgorithmVersion() != telemetry.AlgorithmVersionV2 {
		rec = pool.scCfg.AntiStarvation.ProbePriority
		if rec <= 0 {
			rec = 180
		}
	}
	sched := a.Schedulable
	switch q.Action {
	case "manual_drain":
		rec = a.CurrentPriority
		sched = false
	case "manual_undrain":
		sched = true
		rec = tiers.Standby
		if st.PreDrainPriority != nil && *st.PreDrainPriority >= 1 && *st.PreDrainPriority <= 1000 {
			rec = *st.PreDrainPriority
		}
	case "clear_auth_lock":
		sched = sched || q.EnableSchedulable != nil && *q.EnableSchedulable
	case "force_unbreak_cb":
		sched = true
	}
	r.RecommendedPriority = rec
	priority := rec
	if q.TargetPriority != nil {
		priority = *q.TargetPriority
	}
	same := priority == a.CurrentPriority && sched == a.Schedulable
	noop := q.Action == "manual_undrain" && a.Schedulable && st.ManualDrainedAt == nil && !q.ResetWatermarks && (q.TargetPriority == nil || same) ||
		q.Action == "manual_drain" && a.ManualDrained && !st.CircuitBrokenByPlugin && same ||
		q.Action == "clear_auth_lock" && !a.AuthLocked && st.LastAuthErrorAt == nil && same
	if noop {
		priority = a.CurrentPriority
	}
	next := st
	cleared := []string{}
	if !noop {
		setInterventionAnchor(&next, q, priority, now)
		next.AssignedTier = v2InferTierFromPriority(priority, tiers)
		next.LastAppliedScore = nil
		next.LastHeadTierIndex = v2HeadTierIndex(next.AssignedTier)
		next.PendingTargetTier = ""
		next.PendingTargetPrio = 0
		next.PendingDwellTicks = 0
		next.PendingCacheOnly = false
		next.PendingTTFTCircuitBreakTicks = 0
		next.CanaryStartedAt = nil
		next.CanaryCooldownUntil = nil
		next.CanaryFailCount = 0
		next.CanaryBaselineSucc = 0
		next.CanaryBaselineHardErrs = 0
		next.CanaryFromCircuitBreak = false
		next.ExploreStartedAt = nil
		next.ExploreCooldownUntil = nil
		next.LastExploredAt = nil
		next.ExploreFailCount = 0
		next.ExploreBaselineHardErrs = 0
		next.ExploreBaselineSucc = 0
		next.DemotedSince = nil
		next.ProbeTriggeredAt = nil
		next.LastProbeRecommended = nil
		next.HasEMA = false
		next.EMAScore = 0
		next.LastRawScore = 0
		cleared = append(cleared, "pending_dwell", "pending_ttft_circuit_break_ticks", "canary_*", "explore_*", "demoted_since", "ema_score")
		if q.Action != "clear_auth_lock" || sched {
			clearCircuitBreakFields(&next)
			next.CircuitBreakFailCount = 0
			cleared = append(cleared, "circuit_broken_by_plugin", "circuit_break_fail_count")
		}
		if sched {
			clearDrain(&next)
			if st.ManualDrainedAt != nil {
				cleared = append(cleared, "manual_drained_at")
			}
		}
		if q.Action == "manual_drain" {
			clearProvenGood(&next)
			next.ManualDrainedAt = &now
			next.ManualDrainReason = q.Reason
			if !a.ManualDrained {
				next.PreDrainPriority = &a.CurrentPriority
			}
		}
		if q.Action == "clear_auth_lock" || q.Action == "manual_undrain" && q.ResetWatermarks {
			next.LastAuthErrorAt = nil
			next.AuthResetAt = &now
			cleared = append(cleared, "last_auth_error_at")
		}
		if q.Action == "force_unbreak_cb" || q.Action == "manual_undrain" && q.ResetWatermarks {
			next.TTFTCBResetAt = &now
		}
	}
	r.After = AccountInterventionAfter{
		Priority:      priority,
		Schedulable:   sched,
		AuthResetAt:   watermarkTime(next.AuthResetAt),
		TTFTCBResetAt: watermarkTime(next.TTFTCBResetAt),
		ManualDrained: next.ManualDrainedAt != nil,
		ClearedFields: cleared,
	}
	r.computeImpacts(pool, target)
	switch {
	case strings.EqualFold(strings.TrimSpace(a.Status), "disabled") || strings.EqualFold(strings.TrimSpace(a.Status), "error"):
		return r, st, false, reject(409, "ACCOUNT_RUNTIME_BLOCKED", "请先在 Sub2API 后台启用账号")
	case q.Action == "force_unbreak_cb" && !st.CircuitBrokenByPlugin && st.PendingTTFTCircuitBreakTicks == 0 && a.Schedulable:
		return r, st, false, reject(409, "NOT_CIRCUIT_BROKEN", "当前账号未熔断")
	case q.Action == "manual_drain" && (pool.topologyUnknown || len(r.GroupImpacts) != len(target.GroupKeys)):
		return r, st, false, reject(503, "TOPOLOGY_UNAVAILABLE", "无法核实分组余量")
	case !dry && r.BlackoutRisk && (!q.AcknowledgeBlackoutRisk || meaningfulReasonRunes(q.Reason) < 4):
		return r, st, false, reject(409, "GROUP_BLACKOUT_GUARD", "摘流将导致分组无可用账号，请确认风险并填写至少 4 字原因")
	case !dry && r.FloorBreachRisk && (!q.AcknowledgeBlackoutRisk || meaningfulReasonRunes(q.Reason) < 4):
		return r, st, false, reject(409, "GROUP_SLA_FLOOR_GUARD", "摘流将跌穿分组 SLA 护底，请确认风险并填写至少 4 字原因")
	case !dry && q.AcknowledgeBlackoutRisk && meaningfulReasonRunes(q.Reason) < 4:
		return r, st, false, reject(400, "INVALID_ARGUMENT", "请填写至少 4 字原因")
	}
	r.ForcedFloorOverride = !dry && r.FloorBreachRisk && q.AcknowledgeBlackoutRisk
	r.ForcedBlackoutOverride = !dry && (r.BlackoutRisk || r.FloorBreachRisk) && q.AcknowledgeBlackoutRisk
	return r, next, noop, nil
}

func availableMember(a GroupTopologyAccountInput) bool {
	return IsAccountTrulyAvailable(a.RuntimeStatus, a.RawHealthState, a.Schedulable, a.PrevCBByPlugin && !a.Schedulable, a.IsTempUnschedNow, a.IsRateLimitedNow, a.IsOverloadedNow, a.ManualDrained)
}

func (r *AccountInterventionResponse) computeImpacts(pool *poolEvalResult, target GroupTopologyAccountInput) {
	was := availableMember(target)
	after := target
	after.Schedulable = r.After.Schedulable
	after.ManualDrained = r.After.ManualDrained
	if after.Schedulable {
		after.PrevCBByPlugin = false
	}
	if r.Action == "clear_auth_lock" && r.Before.AuthLocked || r.Action == "force_unbreak_cb" && after.RawHealthState == HealthStateQuarantined {
		after.RawHealthState = HealthStateHealthy
	}
	delta := 0
	if was {
		delta--
	}
	if availableMember(after) {
		delta++
	}
	for _, g := range pool.groups {
		if !sliceContainsString(target.GroupKeys, g.GroupKey) {
			continue
		}
		impact := AccountInterventionImpact{
			GroupKey:        g.GroupKey,
			GroupID:         g.GroupID,
			GroupName:       g.DisplayName,
			Platform:        g.Platform,
			TotalAccounts:   g.TotalAccounts,
			AvailableBefore: g.AvailableAccounts,
			AvailableAfter:  g.AvailableAccounts + delta,
		}
		impact.BlackoutRisk = r.Action == "manual_drain" && was && impact.AvailableAfter < 1
		r.BlackoutRisk = r.BlackoutRisk || impact.BlackoutRisk
		p := ResolveEffectiveGroupPolicy(g.GroupKey, pool.scCfg)
		impact.ConcurrencyCoverage = g.ConcurrencyCoverage
		impact.EffectiveMinAvailableAccountsFloor = max(1, min(p.MinAvailableAccountsFloor, g.TotalAccounts))
		impact.EffectiveMinAvailableConcurrencyFloor = p.MinAvailableConcurrencyFloor
		impact.EffectiveMinAvailableConcurrencyRatioPct = p.MinAvailableConcurrencyRatioPct
		if r.Action == "manual_drain" && was {
			guard := CanCircuitBreakDisableInGroupV2(GroupCapacityState{UsableNonDead: g.TotalAccounts, RemainingAvailAccs: g.AvailableAccounts, TotalConcurrency: inherited(g.TotalConcurrency, 0), RemainingAvailConc: inherited(g.AvailableConcurrency, 0), ConcurrencyCoverage: g.ConcurrencyCoverage}, p, true, target.Concurrency, target.ConcurrencyKnown)
			if guard.BlockedByAccountFloor && impact.AvailableAfter >= 1 {
				impact.FloorBreachReasons = append(impact.FloorBreachReasons, "group_account_floor_breach")
			}
			if guard.BlockedByConcurrencyFloor {
				impact.FloorBreachReasons = append(impact.FloorBreachReasons, "group_concurrency_floor_breach")
			}
			if guard.BlockedByConcurrencyRatio {
				impact.FloorBreachReasons = append(impact.FloorBreachReasons, "group_concurrency_ratio_breach")
			}
			impact.FloorBreachRisk = len(impact.FloorBreachReasons) > 0
			r.FloorBreachRisk = r.FloorBreachRisk || impact.FloorBreachRisk
		}
		if g.TotalConcurrency != nil && *g.TotalConcurrency > 0 && g.AvailableConcurrency != nil && target.ConcurrencyKnown && target.Concurrency > 0 {
			impact.ConcurrencyKnown = true
			impact.TotalConcurrency = g.TotalConcurrency
			impact.AvailableConcurrencyBefore = g.AvailableConcurrency
			v := *g.AvailableConcurrency + delta*target.Concurrency
			impact.AvailableConcurrencyAfter = &v
			impact.AvailableConcurrencyRatioBefore = g.AvailableConcurrencyRatioPct
			ratio := round2(100 * float64(v) / float64(*g.TotalConcurrency))
			impact.AvailableConcurrencyRatioAfter = &ratio
			if *g.AvailableConcurrency > 0 && delta < 0 {
				impact.ConcurrencyDropPct = math.Round(1000*float64(target.Concurrency)/float64(*g.AvailableConcurrency)) / 10
				if impact.ConcurrencyDropPct >= 50 && !impact.BlackoutRisk {
					r.Warnings = append(r.Warnings, fmt.Sprintf("concurrency_drop_warning:%s:%.1f%%", g.GroupKey, impact.ConcurrencyDropPct))
				}
			}
		}
		if impact.AvailableAfter < 1 && !impact.BlackoutRisk {
			r.Warnings = append(r.Warnings, "no_available_accounts:"+g.GroupKey)
		}
		r.GroupImpacts = append(r.GroupImpacts, impact)
	}
}

func overrideEvent(r *AccountInterventionResponse, pool *poolEvalResult, reason, actor string, now time.Time) BlackoutOverrideEvent {
	ev := BlackoutOverrideEvent{
		ObservedAt:    now,
		AccountID:     r.AccountID,
		AccountName:   r.AccountName,
		RunID:         r.RunID,
		Reason:        reason,
		ActorAuthType: actor,
	}
	for _, g := range r.GroupImpacts {
		if !g.BlackoutRisk && !g.FloorBreachRisk {
			continue
		}
		sig := BlackoutOverrideGroupSignal{Platform: g.Platform, FloorBreachRisk: g.FloorBreachRisk, FloorBreachReasons: g.FloorBreachReasons,
			GroupKey:                   g.GroupKey,
			GroupID:                    g.GroupID,
			DisplayName:                g.GroupName,
			TotalActiveAccounts:        g.TotalAccounts,
			AvailableAccountsBefore:    g.AvailableBefore,
			AvailableAccountsAfter:     g.AvailableAfter,
			TotalConcurrency:           g.TotalConcurrency,
			AvailableConcurrencyBefore: g.AvailableConcurrencyBefore,
			AvailableConcurrencyAfter:  g.AvailableConcurrencyAfter,
		}
		for _, a := range pool.topoInputs {
			if !sliceContainsString(a.GroupKeys, g.GroupKey) || a.RuntimeStatus == "disabled" {
				continue
			}
			if sig.Platform == "" {
				sig.Platform = a.Item.Platform
			}
			sig.UnavailableAccountIDs = append(sig.UnavailableAccountIDs, a.Item.AccountID)
			if a.ManualDrained || a.Item.AccountID == r.AccountID {
				sig.ManualDrainedAccounts++
			}
			if a.RawHealthState == HealthStateDead {
				sig.DeadAccounts++
			}
			if a.RawHealthState == HealthStateQuarantined {
				sig.QuarantinedAccounts++
			}
			if a.PrevCBByPlugin && !a.Schedulable {
				sig.CircuitBrokenAccounts++
			}
		}
		ev.Groups = append(ev.Groups, sig)
	}
	return ev
}

func (s *Service) executeIntervention(ctx context.Context, r *AccountInterventionResponse, auth ForwardedAuth, noop bool, gen uint64) (PriorityApplyChange, error) {
	p := PriorityChangePlan{
		AccountID:      r.AccountID,
		AccountName:    r.AccountName,
		Action:         r.Action,
		OldPriority:    r.Before.Priority,
		NewPriority:    r.After.Priority,
		OldSchedulable: r.Before.Schedulable,
		PriorityDelta:  r.After.Priority - r.Before.Priority,
	}
	if r.Before.Schedulable != r.After.Schedulable {
		p.TargetSchedulable = boolPtr(r.After.Schedulable)
	}
	ch := newBaseApplyChange(p)
	ch.PriorityApplied = boolPtr(false)
	ch.SchedulableApplied = boolPtr(false)
	if noop {
		r.Status = "noop"
		ch.Status = "skipped"
		ch.Reason = "noop"
		return ch, nil
	}
	r.Status = "applied"
	ch.Status = "applied"
	ch.Reason = r.Action
	if p.PriorityDelta == 0 && p.TargetSchedulable == nil {
		return ch, nil
	}
	var changes []PriorityApplyChange
	var err error
	if c, ok := s.syncClient.(*Sub2APIAdminClient); ok {
		changes, err = c.ExecutePriorityPlanWithGuard(ctx, []PriorityChangePlan{p}, auth, false, func(id int64) string {
			if !s.isPluginEnabled() || s.store.PurgeGen() != gen {
				return "plugin_disabled"
			}
			if toPinnedSet(s.cfgStore.Get().EffectiveScoring().Scheduling.PinnedAccountIDs)[id] {
				return "pinned_mid_flight"
			}
			return ""
		})
	} else {
		changes, err = s.syncClient.ExecutePriorityPlan(ctx, []PriorityChangePlan{p}, auth, false)
	}
	if len(changes) == 1 {
		ch = changes[0]
		if ch.Status == "skipped" {
			r.Status = "failed"
			r.After = r.unchangedAfter()
			r.CompensationAttempted = strings.HasSuffix(ch.Reason, "; priority_compensated")
			r.CompensationSucceeded = r.CompensationAttempted
			status := 404
			r.ErrorCode, r.ErrorMessage = "PLUGIN_DISABLED", "插件已停用"
			if strings.HasPrefix(ch.Reason, "pinned_mid_flight") {
				status = 409
				r.ErrorCode, r.ErrorMessage = "ACCOUNT_PINNED", "请先取消 Pin 固定"
			}
			if r.CompensationSucceeded {
				r.ErrorMessage += "，已恢复原优先级"
			}
			return ch, reject(status, r.ErrorCode, r.ErrorMessage)
		}
		if ch.Status == "applied" && err == nil {
			return ch, nil
		}
	} else {
		ch.Status = "failed"
	}
	r.Status = "failed"
	r.ErrorCode = "INTERVENTION_UPSTREAM_FAILED"
	r.ErrorMessage = "上游写入失败"
	if isUpstreamAuthError(err) {
		r.ErrorCode = "UPSTREAM_AUTH_FAILED"
		r.ErrorMessage = "上游鉴权失败"
	}
	r.After = r.unchangedAfter()
	if strings.Contains(ch.Reason, "priority_compensated") {
		r.CompensationAttempted = true
		r.CompensationSucceeded = true
		r.ErrorMessage += "，已恢复原优先级"
	}
	if ch.Status == "partial_failed" {
		r.Status = ch.Status
		r.After.Priority = p.NewPriority
		r.CompensationAttempted = true
		r.ErrorCode = "INTERVENTION_PARTIAL_FAILED"
		r.ErrorMessage = "调度切换与优先级补偿均失败，请核实上游并回滚"
	}
	return ch, reject(502, r.ErrorCode, r.ErrorMessage)
}

func (r *AccountInterventionResponse) unchangedAfter() AccountInterventionAfter {
	return AccountInterventionAfter{
		Priority:      r.Before.Priority,
		Schedulable:   r.Before.Schedulable,
		AuthResetAt:   r.Before.AuthResetAt,
		TTFTCBResetAt: r.Before.TTFTCBResetAt,
		ManualDrained: r.Before.ManualDrained,
		ClearedFields: []string{},
	}
}
