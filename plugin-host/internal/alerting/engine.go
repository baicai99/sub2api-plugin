package alerting

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"log/slog"
	"math"
	"regexp"
	"sort"
	"strings"
	"sub2api-plugin-host/internal/telemetry"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	deliveryRetryBackoff   = 3 * time.Minute
	inflightAttemptTimeout = 2 * time.Minute
	autoApplyEntityKey     = "scheduler:auto_apply"
)

type inflightAttempt struct {
	attemptID    uint64
	stateKey     string
	purgeGen     uint64
	dispatchedAt time.Time
	remaining    int
	anySent      bool
	reminder     bool
	action       AlertAction
	severity     string
}

type failureHourBucket struct {
	hourEpoch int64
	count     int64
}

var reTelegramBotTokenStrict = regexp.MustCompile(`^[0-9]{1,20}:[A-Za-z0-9_-]{8,220}$`)

// Engine owns the alert policy, channel registry, 7-event state machine,
// storm-control rate limiter, and dispatches batches asynchronously.
// Lock order: Engine.mu -> Store.*Mu (never hold locks during network I/O).
type Engine struct {
	store      *Store
	dispatcher *Dispatcher
	logger     *slog.Logger
	nowFunc    func() time.Time

	mu                 sync.Mutex
	pluginEnabled      func() bool
	onPolicyChanged    func()
	policy             PolicyConfig
	channels           []Channel
	state              StateFile
	stateSaveSeq       uint64
	lastTestAt         map[string]time.Time
	lastDelivery       map[string]ChannelLastDelivery
	failed24h          int
	nextAttemptID      uint64
	inflightAttempts   map[uint64]*inflightAttempt
	activeAttemptByKey map[string]uint64
	unroutedRing       [24]failureHourBucket
	failureRing        [24]failureHourBucket
}

// NewEngine loads policy.json, state.json (with .bak fallback), channels.json, and recent history summary.
func NewEngine(store *Store, dispatcher *Dispatcher, logger *slog.Logger) (*Engine, error) {
	if logger == nil {
		logger = slog.Default()
	}
	if store == nil {
		return nil, fmt.Errorf("alert store must not be nil")
	}

	policy, err := store.LoadPolicy()
	if err != nil {
		logger.Warn("failed to load alerts policy.json; using defaults", "error", err)
		policy = DefaultPolicy()
	}
	channels, err := store.LoadChannels()
	if err != nil {
		logger.Warn("failed to load alerts channels.json; starting with empty list", "error", err)
		channels = []Channel{}
	}
	state := store.LoadState(logger)
	now := time.Now().UTC()
	lastDel, failed24h := store.ComputeRecentMetrics(now)

	eng := &Engine{
		store:              store,
		dispatcher:         dispatcher,
		logger:             logger,
		nowFunc:            func() time.Time { return time.Now().UTC() },
		policy:             policy,
		channels:           channels,
		state:              state,
		lastTestAt:         make(map[string]time.Time),
		lastDelivery:       lastDel,
		failed24h:          failed24h,
		inflightAttempts:   make(map[uint64]*inflightAttempt),
		activeAttemptByKey: make(map[string]uint64),
	}
	eng.warmFailureRing(now)

	if dispatcher != nil {
		dispatcher.SetOnDelivered(eng.onJobCompleted)
	}
	return eng, nil
}

func (e *Engine) warmFailureRing(now time.Time) {
	cutoff := now.UTC().Add(-24 * time.Hour)
	offset := 0
	for {
		resp, err := e.store.ListHistory(HistoryFilter{
			Limit:    200,
			Offset:   offset,
			Statuses: []string{StatusFailed, StatusBlockedSSRF},
		})
		if err != nil || len(resp.Entries) == 0 {
			return
		}
		reachedCutoff := false
		for _, entry := range resp.Entries {
			if entry.Timestamp.Before(cutoff) {
				reachedCutoff = true
				break
			}
			e.recordFailure24hLocked(entry.Timestamp)
		}
		if reachedCutoff || !resp.HasMore {
			return
		}
		offset += len(resp.Entries)
	}
}

func (e *Engine) recordFailure24hLocked(ts time.Time) {
	h := ts.UTC().Unix() / 3600
	idx := ((h % 24) + 24) % 24
	if e.failureRing[idx].hourEpoch != h {
		e.failureRing[idx] = failureHourBucket{hourEpoch: h, count: 1}
	} else {
		e.failureRing[idx].count++
	}
}

func (e *Engine) countFailures24hLocked(now time.Time) int64 {
	curHour := now.UTC().Unix() / 3600
	minHour := curHour - 23
	var total int64
	for i := range e.failureRing {
		b := e.failureRing[i]
		if b.hourEpoch >= minHour && b.hourEpoch <= curHour {
			total += b.count
		}
	}
	return total
}

func (e *Engine) recordUnrouted24hLocked(ts time.Time) {
	h := ts.UTC().Unix() / 3600
	idx := ((h % 24) + 24) % 24
	if e.unroutedRing[idx].hourEpoch != h {
		e.unroutedRing[idx] = failureHourBucket{hourEpoch: h, count: 1}
	} else {
		e.unroutedRing[idx].count++
	}
}

func (e *Engine) countUnrouted24hLocked(now time.Time) int64 {
	curHour := now.UTC().Unix() / 3600
	minHour := curHour - 23
	var total int64
	for i := range e.unroutedRing {
		b := e.unroutedRing[i]
		if b.hourEpoch >= minHour && b.hourEpoch <= curHour {
			total += b.count
		}
	}
	return total
}

func (e *Engine) getActiveInflightLocked(stateKey string, now time.Time) (*inflightAttempt, bool) {
	attID, ok := e.activeAttemptByKey[stateKey]
	if !ok {
		return nil, false
	}
	att, exists := e.inflightAttempts[attID]
	if !exists {
		delete(e.activeAttemptByKey, stateKey)
		return nil, false
	}
	if now.Sub(att.dispatchedAt) >= inflightAttemptTimeout {
		delete(e.activeAttemptByKey, stateKey)
		delete(e.inflightAttempts, attID)
		return nil, false
	}
	return att, true
}

func (e *Engine) clearActiveInflightLocked(stateKey string) {
	if attID, ok := e.activeAttemptByKey[stateKey]; ok {
		delete(e.activeAttemptByKey, stateKey)
		delete(e.inflightAttempts, attID)
	}
}

// SetPluginEnabled registers a LOCK-FREE predicate (e.g. backed by atomic.Bool)
// checked inside Engine.mu during EvaluateSnapshot to close Disable/in-flight races.
// Caller MUST NOT pass a closure that acquires plugin.Manager.mu or scoring locks.
func (e *Engine) SetPluginEnabled(fn func() bool) {
	if e == nil {
		return
	}
	e.mu.Lock()
	e.pluginEnabled = fn
	e.mu.Unlock()
}

func (e *Engine) refundHourlyQuotaLocked(dispatchedAt time.Time) bool {
	for i := len(e.state.HourlySentTimestamps) - 1; i >= 0; i-- {
		if e.state.HourlySentTimestamps[i].Equal(dispatchedAt) {
			e.state.HourlySentTimestamps = append(e.state.HourlySentTimestamps[:i], e.state.HourlySentTimestamps[i+1:]...)
			return true
		}
	}
	return false
}

// CancelPurgedJobs cleans up inflightAttempts/activeAttemptByKey and refunds
// QuotaReserved timestamps for jobs drained by Dispatcher.PurgePending() on Disable/Purge.
func (e *Engine) CancelPurgedJobs(jobs []DispatchJob) {
	if e == nil || len(jobs) == 0 {
		return
	}

	e.mu.Lock()
	now := e.nowFunc().UTC()
	currentGen := e.store.PurgeGen()
	stateDirty := false

	for _, job := range jobs {
		if job.PurgeGen != currentGen {
			continue
		}
		if job.QuotaReserved {
			if e.refundHourlyQuotaLocked(job.DispatchedAt) {
				stateDirty = true
			}
		}
		for _, ref := range job.EntityRefs {
			if ref.AttemptID == 0 {
				continue
			}
			att, ok := e.inflightAttempts[ref.AttemptID]
			if !ok || att.purgeGen != job.PurgeGen {
				continue
			}
			if att.remaining > 0 {
				att.remaining--
			}
			if att.remaining <= 0 {
				delete(e.inflightAttempts, ref.AttemptID)
				stateKey := ref.StateKey
				if stateKey == "" {
					stateKey = att.stateKey
				}
				if e.activeAttemptByKey[stateKey] == ref.AttemptID {
					delete(e.activeAttemptByKey, stateKey)
				}
			}
		}
	}

	var stateToSave *StateFile
	var saveSeq uint64
	if stateDirty {
		e.stateSaveSeq++
		saveSeq = e.stateSaveSeq
		cp := e.state.Clone()
		stateToSave = &cp
	}
	e.mu.Unlock()

	if stateToSave != nil {
		if err := e.store.SaveStateIfGenSeq(currentGen, saveSeq, *stateToSave, now); err != nil {
			e.logger.Warn("failed to persist alerts state.json after canceling purged jobs", "error", err)
		}
	}
}

func (p PolicyConfig) reminderDelay(count int) time.Duration {
	minutes := float64(p.CooldownMinutes) * math.Pow(*p.ReminderBackoffMultiplier, float64(count))
	return time.Duration(min(1440, minutes) * float64(time.Minute))
}

func (p PolicyConfig) reminderDue(st EntityAlertState, now time.Time) bool {
	if st.ReminderCount >= *p.MaxRemindersPerIncident {
		return false
	}
	if st.NextReminderAt != nil {
		return !now.Before(*st.NextReminderAt)
	}
	// Legacy firing state predates persisted reminder deadlines.
	return st.LastNotifiedAt == nil || !now.Before(st.LastNotifiedAt.Add(p.reminderDelay(st.ReminderCount)))
}

func (st *EntityAlertState) resetReminders() {
	st.ReminderCount, st.NextReminderAt, st.StaleSince = 0, nil, nil
}

func (e *Engine) onJobCompleted(job DispatchJob, entry HistoryEntry) {
	e.mu.Lock()
	if e.store.PurgeGen() != job.PurgeGen {
		e.mu.Unlock()
		return
	}
	now := e.nowFunc().UTC()

	if entry.ChannelID != "" && (entry.Status == StatusSent || entry.Status == StatusFailed || entry.Status == StatusBlockedSSRF) {
		e.lastDelivery[entry.ChannelID] = ChannelLastDelivery{
			Status:       entry.Status,
			Timestamp:    entry.Timestamp,
			HTTPStatus:   entry.HTTPStatus,
			LatencyMs:    entry.LatencyMs,
			ErrorCode:    entry.ErrorCode,
			ErrorMessage: entry.ErrorMessage,
		}
	}
	if entry.Status == StatusFailed || entry.Status == StatusBlockedSSRF {
		e.failed24h++
		ts := entry.Timestamp
		if ts.IsZero() {
			ts = now
		}
		e.recordFailure24hLocked(ts)
	}

	if len(job.EntityRefs) == 0 && !job.QuotaReserved {
		e.mu.Unlock()
		return
	}

	stateDirty := false
	sent := entry.Status == StatusSent

	// Refund 1 hourly quota slot if this job reserved one and did not succeed.
	if !sent && job.QuotaReserved {
		if e.refundHourlyQuotaLocked(job.DispatchedAt) {
			stateDirty = true
		}
	}

	for _, ref := range job.EntityRefs {
		if ref.AttemptID == 0 {
			continue
		}
		att, ok := e.inflightAttempts[ref.AttemptID]
		if !ok || att.purgeGen != job.PurgeGen {
			continue
		}
		if att.remaining > 0 {
			att.remaining--
		}
		// Multiple channels share one attempt. Only the first success counts.
		if sent && !att.anySent {
			att.anySent = true
			if att.action == ActionFiring && e.activeAttemptByKey[att.stateKey] == att.attemptID {
				if st, exists := e.state.Entities[att.stateKey]; exists && st.State == EntityStateFiring {
					st.LastNotifiedAt = &now
					if att.reminder {
						st.ReminderCount++
					} else {
						st.ReminderCount = 0
					}
					st.NextReminderAt = nil
					if st.ReminderCount < *e.policy.MaxRemindersPerIncident {
						st.NextReminderAt = valuePtr(now.Add(e.policy.reminderDelay(st.ReminderCount)))
					}
					st.NotifiedInEpisode = true
					st.LastAttemptFailedAt = nil
					if SeverityRank(att.severity) > SeverityRank(st.MaxNotifiedSeverity) {
						st.MaxNotifiedSeverity = att.severity
					}
					e.state.Entities[att.stateKey] = st
					stateDirty = true
				}
			}
		}
		if att.remaining <= 0 {
			delete(e.inflightAttempts, att.attemptID)
			isLatestActive := e.activeAttemptByKey[att.stateKey] == att.attemptID
			if isLatestActive {
				delete(e.activeAttemptByKey, att.stateKey)
			}
			if !att.anySent && att.action == ActionFiring && isLatestActive {
				if st, exists := e.state.Entities[att.stateKey]; exists && st.State == EntityStateFiring {
					if st.LastNotifiedAt == nil || !st.LastNotifiedAt.After(att.dispatchedAt) {
						failTs := now
						st.LastAttemptFailedAt = &failTs
						e.state.Entities[att.stateKey] = st
						stateDirty = true
					}
				}
			}
		}
	}

	var stateToSave *StateFile
	var saveSeq uint64
	if stateDirty {
		e.stateSaveSeq++
		saveSeq = e.stateSaveSeq
		cp := e.state.Clone()
		stateToSave = &cp
	}
	e.mu.Unlock()

	if stateToSave != nil {
		if err := e.store.SaveStateIfGenSeq(job.PurgeGen, saveSeq, *stateToSave, now); err != nil {
			e.logger.Warn("failed to persist alerts state.json after delivery", "error", err)
		}
	}
}

// IsEnabled returns whether the alert engine is enabled in policy.json.
func (e *Engine) IsEnabled() bool {
	if e == nil {
		return false
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.policy.Enabled
}

// IsEntityFiring reports whether the specified (eventType, entityKey) is currently firing.
func (e *Engine) IsEntityFiring(eventType EventType, entityKey string) bool {
	if e == nil {
		return false
	}
	stateKey := string(eventType) + ":" + entityKey
	e.mu.Lock()
	defer e.mu.Unlock()
	st, ok := e.state.Entities[stateKey]
	return ok && st.State == EntityStateFiring
}

// ConvergeAutoApplyFailure silently transitions auto_apply_failure from Firing to OK
// without emitting any notification, then persists outside Engine.mu.
func (e *Engine) ConvergeAutoApplyFailure(reason string) {
	if e == nil {
		return
	}
	stateKey := EventAutoApplyFailure + ":" + autoApplyEntityKey

	e.mu.Lock()
	now := e.nowFunc().UTC()
	e.clearActiveInflightLocked(stateKey)

	st, exists := e.state.Entities[stateKey]
	if !exists || st.State != EntityStateFiring {
		e.mu.Unlock()
		return
	}

	st.State = EntityStateOK
	st.PendingConfirmTicks = 0
	st.ConsecutiveCleanTicks = 0
	st.resetReminders()
	st.NotifiedInEpisode = false
	st.MaxNotifiedSeverity = ""
	st.LastAttemptFailedAt = nil
	st.LastEvaluatedAt = now
	trimmedReason := strings.TrimSpace(reason)
	if trimmedReason != "" {
		st.LastSummary = fmt.Sprintf("auto_apply_failure silently converged (%s)", SanitizeText(trimmedReason))
	} else {
		st.LastSummary = "auto_apply_failure silently converged"
	}
	e.state.Entities[stateKey] = st

	purgeGen := e.store.PurgeGen()
	e.stateSaveSeq++
	saveSeq := e.stateSaveSeq
	stateCopy := e.state.Clone()
	e.mu.Unlock()

	if err := e.store.SaveStateIfGenSeq(purgeGen, saveSeq, stateCopy, now); err != nil {
		e.logger.Warn("failed to persist alerts state.json after auto_apply_failure converge", "error", err)
	}
}

// Diagnostics returns an O(1), zero-disk-scan snapshot of alerting runtime health.
func (e *Engine) Diagnostics(now time.Time) AlertingRuntimeDiagnostics {
	if e == nil {
		return AlertingRuntimeDiagnostics{}
	}
	if now.IsZero() {
		now = e.nowFunc().UTC()
	} else {
		now = now.UTC()
	}

	e.mu.Lock()
	enabled := e.policy.Enabled
	firingCount := 0
	for _, st := range e.state.Entities {
		if st.State == EntityStateFiring {
			firingCount++
		}
	}
	failures24h := e.countFailures24hLocked(now)
	e.mu.Unlock()

	var queueDropped int64
	if e.dispatcher != nil {
		queueDropped = e.dispatcher.QueueDroppedTotal()
	}

	return AlertingRuntimeDiagnostics{
		Enabled:             enabled,
		FiringCount:         firingCount,
		QueueDroppedTotal:   queueDropped,
		DeliveryFailures24h: failures24h,
	}
}

// PurgeAll resets in-memory alerting state and deletes PLUGIN_DATA_DIR/alerts completely.
func (e *Engine) PurgeAll() error {
	e.mu.Lock()
	defer e.mu.Unlock()

	if e.dispatcher != nil {
		e.dispatcher.PurgePending()
		e.dispatcher.ResetQueueDropped()
	}
	err := e.store.PurgeAll()

	e.policy = DefaultPolicy()
	e.channels = []Channel{}
	e.state = NewEmptyStateFile()
	e.stateSaveSeq = 0
	e.lastTestAt = make(map[string]time.Time)
	e.lastDelivery = make(map[string]ChannelLastDelivery)
	e.failed24h = 0
	e.nextAttemptID = 0
	e.inflightAttempts = make(map[uint64]*inflightAttempt)
	e.activeAttemptByKey = make(map[string]uint64)
	e.unroutedRing = [24]failureHourBucket{}
	e.failureRing = [24]failureHourBucket{}
	return err
}

// -----------------------------------------------------------------------------
// Config & Channel CRUD APIs
// -----------------------------------------------------------------------------

func (e *Engine) GetConfig() ConfigResponse {
	e.mu.Lock()
	now := e.nowFunc().UTC()
	policy := e.policy.Clone()
	if policy.SilencedUntil != nil && !policy.SilencedUntil.After(now) {
		policy.SilencedUntil = nil
	}
	channels := make([]Channel, len(e.channels))
	for i, c := range e.channels {
		channels[i] = c.Clone()
	}
	firingCount, finCount, modelCount := 0, 0, 0
	unrouted := e.countUnrouted24hLocked(now)
	for _, st := range e.state.Entities {
		if st.State == EntityStateFiring {
			firingCount++
			if IsModelHealthDomainEventType(st.EventType) {
				modelCount++
			}
			if IsFinOpsDomainEventType(st.EventType) {
				finCount++
			}
		}
	}
	hourlyUsed := countRecentHours(e.state.HourlySentTimestamps, now)
	lastDelCopy := make(map[string]ChannelLastDelivery, len(e.lastDelivery))
	for k, v := range e.lastDelivery {
		lastDelCopy[k] = v
	}
	e.mu.Unlock()

	// Refresh accurate 24h failed count from disk history (bounded & fast).
	_, failed24h := e.store.ComputeRecentMetrics(now)

	views := make([]ChannelView, 0, len(channels))
	activeChannels := 0
	for _, c := range channels {
		if c.Enabled {
			activeChannels++
		}
		var ldPtr *ChannelLastDelivery
		if ld, ok := lastDelCopy[c.ID]; ok {
			ldCopy := ld
			ldPtr = &ldCopy
		}
		views = append(views, MaskChannel(c, ldPtr))
	}

	silenced := policy.SilencedUntil != nil && now.Before(*policy.SilencedUntil)
	queueDepth := 0
	queueCap := DispatchQueueCap
	allowInsecure := false
	privAllowlist := false
	if e.dispatcher != nil {
		queueDepth = e.dispatcher.QueueDepth()
		queueCap = e.dispatcher.QueueCapacity()
		if g := e.dispatcher.SSRFGuard(); g != nil {
			allowInsecure = g.AllowInsecureHTTP()
			privAllowlist = g.HasPrivateHostsAllowlist()
		}
	}

	return ConfigResponse{
		Policy:   policy,
		Channels: views,
		Runtime: RuntimeStatus{ModelHealthFiringCount: modelCount, FinOpsFiringCount: finCount, UnroutedEvents24h: unrouted,
			AlertingActive:                  policy.Enabled && activeChannels > 0 && !silenced,
			Silenced:                        silenced,
			FiringCount:                     firingCount,
			ActiveChannels:                  activeChannels,
			Failed24h:                       failed24h,
			QueueDepth:                      queueDepth,
			QueueCapacity:                   queueCap,
			HourlySentCount:                 hourlyUsed,
			HourlyLimit:                     policy.MaxAlertsPerHour,
			AllowInsecureHTTP:               allowInsecure,
			PrivateHostsAllowlistConfigured: privAllowlist,
		},
	}
}

func (e *Engine) UpdatePolicy(req PolicyUpdateRequest) (ConfigResponse, error) {
	e.mu.Lock()
	now := e.nowFunc().UTC()
	next := e.policy.Clone()
	if v := req.ExpectedPolicyVersion; v != nil {
		if *v < 1 {
			e.mu.Unlock()
			return ConfigResponse{}, ErrInvalidAlertConfig
		}
		if *v != next.PolicyVersion {
			e.mu.Unlock()
			return ConfigResponse{}, &PolicyVersionConflictError{*v, next.PolicyVersion}
		}
	}
	if next.PolicyVersion == math.MaxInt64 {
		e.mu.Unlock()
		return ConfigResponse{}, ErrInvalidAlertConfig
	}
	next.PolicyVersion++

	if req.Enabled != nil {
		next.Enabled = *req.Enabled
	}
	if v := req.ReminderBackoffMultiplier; v != nil {
		next.ReminderBackoffMultiplier = valuePtr(*v)
	}
	if v := req.MaxRemindersPerIncident; v != nil {
		next.MaxRemindersPerIncident = valuePtr(*v)
	}
	if req.CooldownMinutes != nil {
		next.CooldownMinutes = *req.CooldownMinutes
	}
	if req.MaxAlertsPerHour != nil {
		next.MaxAlertsPerHour = *req.MaxAlertsPerHour
	}
	if req.SendRecovery != nil {
		next.SendRecovery = *req.SendRecovery
	}
	if req.BatchAggregate != nil {
		v := *req.BatchAggregate
		next.BatchAggregate = &v
	}
	if req.SilencedUntilSet {
		if req.SilencedUntil == nil || strings.TrimSpace(*req.SilencedUntil) == "" {
			next.SilencedUntil = nil
		} else {
			parsed, err := time.Parse(time.RFC3339, strings.TrimSpace(*req.SilencedUntil))
			if err != nil {
				e.mu.Unlock()
				return ConfigResponse{}, fmt.Errorf("%w: silenced_until must be valid RFC3339", ErrInvalidAlertConfig)
			}
			utc := parsed.UTC()
			next.SilencedUntil = &utc
		}
	}

	for ruleName, patch := range req.Rules {
		var dst *RuleConfig
		switch strings.TrimSpace(ruleName) {
		case EventAccountModelDegraded:
			dst = &next.Rules.AccountModelDegraded
		case EventProbeZombieStorm:
			dst = &next.Rules.ProbeZombieStorm
		case EventFinOpsNegativeMargin:
			dst = &next.Rules.FinOpsNegativeMargin
		case EventFinOpsCostBurnSpike:
			dst = &next.Rules.FinOpsCostBurnSpike
		case EventFinOpsCacheCollapse:
			dst = &next.Rules.FinOpsCacheCollapse

		case EventAccountAuthDead:
			dst = &next.Rules.AccountAuthDead
		case EventAccountBalanceExhausted:
			dst = &next.Rules.AccountBalanceExhausted
		case EventTTFTCircuitBreak:
			dst = &next.Rules.TTFTCircuitBreak
		case EventGroupCapacityRisk:
			dst = &next.Rules.GroupCapacityRisk
		case EventBurstHardError:
			dst = &next.Rules.BurstHardError
		case EventAutoApplyFailure:
			dst = &next.Rules.AutoApplyFailure
		default:
			e.mu.Unlock()
			return ConfigResponse{}, fmt.Errorf("%w: unknown rule %q", ErrInvalidAlertConfig, ruleName)
		}
		if err := patchModelHealthRule(&next.Rules, dst, patch); err != nil {
			e.mu.Unlock()
			return ConfigResponse{}, err
		}
		if v := patch.ConfirmTicks; v != nil {
			if dst != &next.Rules.GroupCapacityRisk {
				e.mu.Unlock()
				return ConfigResponse{}, ErrInvalidAlertConfig
			}
			dst.ConfirmTicks = valuePtr(*v)
		}
		if v := patch.StaleExpireHours; v != nil {
			if dst != &next.Rules.FinOpsCacheCollapse {
				e.mu.Unlock()
				return ConfigResponse{}, ErrInvalidAlertConfig
			}
			dst.StaleExpireHours = valuePtr(*v)
		}
		if v := patch.MinRequests; v != nil {
			if dst != &next.Rules.FinOpsNegativeMargin && dst != &next.Rules.AccountModelDegraded {
				e.mu.Unlock()
				return ConfigResponse{}, ErrInvalidAlertConfig
			}
			dst.MinRequests = valuePtr(*v)
		}
		if v := patch.MinLossUSD; v != nil {
			if dst != &next.Rules.FinOpsNegativeMargin {
				e.mu.Unlock()
				return ConfigResponse{}, ErrInvalidAlertConfig
			}
			dst.MinLossUSD = valuePtr(*v)
		}
		if v := patch.SpikeMultiplier; v != nil {
			if dst != &next.Rules.FinOpsCostBurnSpike {
				e.mu.Unlock()
				return ConfigResponse{}, ErrInvalidAlertConfig
			}
			dst.SpikeMultiplier = valuePtr(*v)
		}
		if v := patch.MinSpikeCostUSD; v != nil {
			if dst != &next.Rules.FinOpsCostBurnSpike {
				e.mu.Unlock()
				return ConfigResponse{}, ErrInvalidAlertConfig
			}
			dst.MinSpikeCostUSD = valuePtr(*v)
		}
		if v := patch.MinActiveHours; v != nil {
			if dst != &next.Rules.FinOpsCostBurnSpike {
				e.mu.Unlock()
				return ConfigResponse{}, ErrInvalidAlertConfig
			}
			dst.MinActiveHours = valuePtr(*v)
		}
		if v := patch.BudgetWarnPct; v != nil {
			if dst != &next.Rules.FinOpsCostBurnSpike {
				e.mu.Unlock()
				return ConfigResponse{}, ErrInvalidAlertConfig
			}
			dst.BudgetWarnPct = valuePtr(*v)
		}
		if v := patch.MinBaselineHitPct; v != nil {
			if dst != &next.Rules.FinOpsCacheCollapse {
				e.mu.Unlock()
				return ConfigResponse{}, ErrInvalidAlertConfig
			}
			dst.MinBaselineHitPct = valuePtr(*v)
		}
		if v := patch.CollapseHitPct; v != nil {
			if dst != &next.Rules.FinOpsCacheCollapse {
				e.mu.Unlock()
				return ConfigResponse{}, ErrInvalidAlertConfig
			}
			dst.CollapseHitPct = valuePtr(*v)
		}
		if v := patch.MinDropPP; v != nil {
			if dst != &next.Rules.FinOpsCacheCollapse {
				e.mu.Unlock()
				return ConfigResponse{}, ErrInvalidAlertConfig
			}
			dst.MinDropPP = valuePtr(*v)
		}
		if v := patch.MinEligibleReqs; v != nil {
			if dst != &next.Rules.FinOpsCacheCollapse {
				e.mu.Unlock()
				return ConfigResponse{}, ErrInvalidAlertConfig
			}
			dst.MinEligibleReqs = valuePtr(*v)
		}
		if v := patch.MinEligibleTokens; v != nil {
			if dst != &next.Rules.FinOpsCacheCollapse {
				e.mu.Unlock()
				return ConfigResponse{}, ErrInvalidAlertConfig
			}
			dst.MinEligibleTokens = valuePtr(*v)
		}
		if patch.Enabled != nil {
			dst.Enabled = *patch.Enabled
		}
		if patch.Severity != nil {
			dst.Severity = *patch.Severity
		}
		if patch.MinAvailableAccounts != nil {
			dst.MinAvailableAccounts = *patch.MinAvailableAccounts
		}
		if patch.MinAvailableConcurrencyRatio != nil {
			v := *patch.MinAvailableConcurrencyRatio
			dst.MinAvailableConcurrencyRatio = &v
		}
		if patch.MinAvailableRatio != nil {
			dst.MinAvailableRatio = *patch.MinAvailableRatio
		}
		if patch.MinBurstErrors != nil {
			dst.MinBurstErrors = *patch.MinBurstErrors
		}
		if patch.MinBurstRate != nil {
			dst.MinBurstRate = *patch.MinBurstRate
		}
	}

	if err := ValidatePolicy(&next, now); err != nil {
		e.mu.Unlock()
		return ConfigResponse{}, err
	}
	next.UpdatedAt = now

	if err := e.store.SavePolicy(next); err != nil {
		e.mu.Unlock()
		return ConfigResponse{}, err
	}
	e.policy = next
	changed := e.onPolicyChanged
	e.mu.Unlock()
	if changed != nil {
		changed()
	}

	return e.GetConfig(), nil
}

func (e *Engine) CreateChannel(req ChannelUpsertRequest) (ChannelView, error) {
	e.mu.Lock()
	defer e.mu.Unlock()

	if len(e.channels) >= MaxChannels {
		return ChannelView{}, fmt.Errorf("%w: max %d channels allowed", ErrChannelLimitReached, MaxChannels)
	}

	now := e.nowFunc().UTC()
	ch, err := e.validateNewChannel(req, now)
	if err != nil {
		return ChannelView{}, err
	}

	next := append(append([]Channel(nil), e.channels...), ch)
	if err := e.store.SaveChannels(next); err != nil {
		return ChannelView{}, err
	}
	e.channels = next
	return MaskChannel(ch, nil), nil
}

func (e *Engine) UpdateChannel(id string, req ChannelUpsertRequest) (ChannelView, error) {
	e.mu.Lock()
	defer e.mu.Unlock()

	idx := -1
	for i := range e.channels {
		if e.channels[i].ID == id {
			idx = i
			break
		}
	}
	if idx < 0 {
		return ChannelView{}, ErrChannelNotFound
	}

	old := e.channels[idx]
	now := e.nowFunc().UTC()
	updated, err := e.mergeChannelUpdate(old, req, now)
	if err != nil {
		return ChannelView{}, err
	}

	next := append([]Channel(nil), e.channels...)
	next[idx] = updated
	if err := e.store.SaveChannels(next); err != nil {
		return ChannelView{}, err
	}
	e.channels = next

	var ldPtr *ChannelLastDelivery
	if ld, ok := e.lastDelivery[id]; ok {
		ldCopy := ld
		ldPtr = &ldCopy
	}
	return MaskChannel(updated, ldPtr), nil
}

func (e *Engine) DeleteChannel(id string) error {
	e.mu.Lock()
	defer e.mu.Unlock()

	idx := -1
	for i := range e.channels {
		if e.channels[i].ID == id {
			idx = i
			break
		}
	}
	if idx < 0 {
		return ErrChannelNotFound
	}

	next := make([]Channel, 0, len(e.channels)-1)
	next = append(next, e.channels[:idx]...)
	next = append(next, e.channels[idx+1:]...)

	if err := e.store.SaveChannels(next); err != nil {
		return err
	}
	e.channels = next
	delete(e.lastTestAt, id)
	delete(e.lastDelivery, id)
	return nil
}

// TestChannel executes a synchronous, zero-retry test delivery with 10s per-channel rate limiting.
// If optionalOverride != nil, merges non-empty fields against the saved channel (or validates a "_draft" channel).
func (e *Engine) TestChannel(ctx context.Context, id string, optionalOverride *ChannelUpsertRequest) (TestDeliveryResult, error) {
	e.mu.Lock()
	now := e.nowFunc().UTC()

	var target Channel
	if id == "_draft" {
		if optionalOverride == nil {
			e.mu.Unlock()
			return TestDeliveryResult{}, fmt.Errorf("%w: draft channel payload required", ErrInvalidArgument)
		}
		draft, err := e.validateNewChannel(*optionalOverride, now)
		if err != nil {
			e.mu.Unlock()
			return TestDeliveryResult{}, err
		}
		draft.ID = "_draft"
		target = draft
	} else {
		found := false
		for _, c := range e.channels {
			if c.ID == id {
				target = c.Clone()
				found = true
				break
			}
		}
		if !found {
			e.mu.Unlock()
			return TestDeliveryResult{}, ErrChannelNotFound
		}
		if optionalOverride != nil {
			merged, err := e.mergeChannelUpdate(target, *optionalOverride, now)
			if err != nil {
				e.mu.Unlock()
				return TestDeliveryResult{}, err
			}
			target = merged
		}
	}

	// Atomic 10s per-channel cooldown reservation BEFORE unlocking so concurrent double-clicks cannot bypass.
	if prev, ok := e.lastTestAt[id]; ok {
		elapsed := now.Sub(prev)
		if elapsed < TestRateLimitWindow {
			retryAfter := int(math.Ceil((TestRateLimitWindow - elapsed).Seconds()))
			if retryAfter < 1 {
				retryAfter = 1
			}
			e.mu.Unlock()
			return TestDeliveryResult{}, &TestRateLimitError{RetryAfterSeconds: retryAfter}
		}
	}
	e.lastTestAt[id] = now
	purgeGen := e.store.PurgeGen()
	e.mu.Unlock()

	deliveryID := generateDeliveryID(now)
	batch := AlertBatch{
		DeliveryID:      deliveryID,
		CreatedAt:       now,
		BatchKind:       ActionTest,
		HighestSeverity: SeverityInfo,
		Title:           fmt.Sprintf("[Sub2API 测试告警] 通道连通性验证 — %s", target.Name),
		TotalEvents:     1,
		OverflowCount:   0,
		CountsByType:    map[string]int{EventTestAlert: 1},
		Events: []AlertEventItem{
			{
				EventType:  EventTestAlert,
				Action:     ActionTest,
				Severity:   SeverityInfo,
				EntityKey:  "channel:" + target.ID,
				EntityName: target.Name,
				Summary:    "这是一条由 Sub2API 主动告警引擎发起的连通性测试消息。" + target.RouteScope.summary(),
				ObservedAt: now,
			},
		},
	}

	outcome := e.dispatcher.SendSyncWithGen(ctx, target, batch, purgeGen)
	res := TestDeliveryResult{RouteScopeSummary: target.RouteScope.summary(),
		DeliveryID:      outcome.Entry.DeliveryID,
		ChannelID:       target.ID,
		ChannelName:     target.Name,
		ChannelType:     target.Type,
		EventType:       EventTestAlert,
		Status:          outcome.Entry.Status,
		HTTPStatus:      outcome.Entry.HTTPStatus,
		LatencyMs:       outcome.Entry.LatencyMs,
		ErrorCode:       outcome.Entry.ErrorCode,
		ErrorMessage:    outcome.Entry.ErrorMessage,
		ResponseExcerpt: outcome.Entry.ResponseExcerpt,
		SentAt:          now,
	}

	if outcome.SSRFBlock {
		return res, ErrSSRFBlocked
	}
	if outcome.Entry.Status != StatusSent {
		return res, ErrDeliveryFailed
	}
	return res, nil
}

func (e *Engine) ListHistory(filter HistoryFilter) (HistoryResponse, error) {
	return e.store.ListHistory(filter)
}

// -----------------------------------------------------------------------------
// Channel Validation & Secret-Preservation Logic (§5.3)
// -----------------------------------------------------------------------------

func (e *Engine) ssrfGuard() *SSRFGuard {
	if e.dispatcher != nil && e.dispatcher.SSRFGuard() != nil {
		return e.dispatcher.SSRFGuard()
	}
	g, _ := NewSSRFGuard(SSRFConfig{})
	return g
}

func isMaskedPlaceholder(v string) bool {
	return strings.Contains(v, "****") || strings.Contains(v, "***REDACTED***") || v == "***"
}

func validateTelegramAPIBaseURL(guard *SSRFGuard, raw string) (string, error) {
	apiBase := strings.TrimRight(strings.TrimSpace(raw), "/")
	if apiBase == "" {
		return "", nil
	}
	if strings.Contains(strings.ToLower(apiBase), "/bot") {
		return "", fmt.Errorf("%w: api_base_url must not contain /bot path", ErrInvalidArgument)
	}
	u, err := guard.ValidateWebhookURL(apiBase)
	if err != nil {
		return "", err
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("%w: api_base_url must not contain query parameters or fragments", ErrInvalidArgument)
	}
	if strings.Contains(strings.ToLower(u.Path), "/bot") || strings.Contains(strings.ToLower(u.EscapedPath()), "/bot") {
		return "", fmt.Errorf("%w: api_base_url must not contain /bot path", ErrInvalidArgument)
	}
	return apiBase, nil
}

func (e *Engine) validateNewChannel(req ChannelUpsertRequest, now time.Time) (Channel, error) {
	if req.ClearSecret {
		return Channel{}, fmt.Errorf("%w: clear_secret is not allowed when creating a channel", ErrInvalidArgument)
	}
	name := strings.TrimSpace(req.Name)
	if name == "" || utf8.RuneCountInString(name) > MaxChannelNameRunes {
		return Channel{}, fmt.Errorf("%w: channel name must be 1..%d characters", ErrInvalidArgument, MaxChannelNameRunes)
	}
	chType := strings.ToLower(strings.TrimSpace(req.Type))
	if !IsValidChannelType(chType) {
		return Channel{}, fmt.Errorf("%w: unsupported channel type %q", ErrInvalidArgument, req.Type)
	}

	enabled := true
	if req.Enabled != nil {
		enabled = *req.Enabled
	}

	events, err := normalizeChannelEvents(req.Events)
	if err != nil {
		return Channel{}, err
	}
	minSev, err := normalizeMinSeverity(req.MinSeverity)
	if err != nil {
		return Channel{}, err
	}

	scope, err := normalizeRouteScope(req.RouteScope)
	if err != nil {
		return Channel{}, err
	}
	ch := Channel{RouteScope: scope,
		ID:          generateChannelID(),
		Name:        name,
		Type:        chType,
		Enabled:     enabled,
		Events:      events,
		MinSeverity: minSev,
		CreatedAt:   now,
		UpdatedAt:   now,
	}

	guard := e.ssrfGuard()

	switch chType {
	case ChannelTypeFeishu, ChannelTypeDingTalk:
		urlStr := strings.TrimSpace(req.WebhookURL)
		if isMaskedPlaceholder(urlStr) {
			return Channel{}, fmt.Errorf("%w: webhook_url must not contain masked placeholder", ErrInvalidArgument)
		}
		if _, err := guard.ValidateWebhookURL(urlStr); err != nil {
			return Channel{}, err
		}
		sec := strings.TrimSpace(req.Secret)
		if isMaskedPlaceholder(sec) {
			return Channel{}, fmt.Errorf("%w: secret must not contain masked placeholder", ErrInvalidArgument)
		}
		if len(sec) > MaxSecretLength {
			return Channel{}, fmt.Errorf("%w: secret exceeds %d bytes", ErrInvalidArgument, MaxSecretLength)
		}
		ch.WebhookURL = urlStr
		ch.Secret = sec

	case ChannelTypeWebhook:
		urlStr := strings.TrimSpace(req.WebhookURL)
		if isMaskedPlaceholder(urlStr) {
			return Channel{}, fmt.Errorf("%w: webhook_url must not contain masked placeholder", ErrInvalidArgument)
		}
		if _, err := guard.ValidateWebhookURL(urlStr); err != nil {
			return Channel{}, err
		}
		sec := strings.TrimSpace(req.Secret)
		if isMaskedPlaceholder(sec) {
			return Channel{}, fmt.Errorf("%w: secret must not contain masked placeholder", ErrInvalidArgument)
		}
		if len(sec) > MaxSecretLength {
			return Channel{}, fmt.Errorf("%w: secret exceeds %d bytes", ErrInvalidArgument, MaxSecretLength)
		}
		authMode := strings.ToLower(strings.TrimSpace(req.AuthMode))
		if authMode == "" {
			if sec != "" {
				authMode = AuthModeHMAC
			} else {
				authMode = AuthModeNone
			}
		}
		if !IsValidAuthMode(authMode) {
			return Channel{}, fmt.Errorf("%w: invalid auth_mode %q", ErrInvalidArgument, req.AuthMode)
		}
		if authMode == AuthModeNone {
			sec = ""
		} else if sec == "" {
			return Channel{}, fmt.Errorf("%w: secret is required when auth_mode is %s", ErrInvalidArgument, authMode)
		}
		ch.WebhookURL = urlStr
		ch.Secret = sec
		ch.AuthMode = authMode

	case ChannelTypeTelegram:
		tok := strings.TrimSpace(req.BotToken)
		if err := validateBotToken(tok); err != nil {
			return Channel{}, err
		}
		chatID := strings.TrimSpace(req.ChatID)
		if !reTelegramChatID.MatchString(chatID) {
			return Channel{}, fmt.Errorf("%w: invalid telegram chat_id", ErrInvalidArgument)
		}
		var threadID int64
		if req.ThreadID != nil {
			if *req.ThreadID < 0 {
				return Channel{}, fmt.Errorf("%w: thread_id must be non-negative", ErrInvalidArgument)
			}
			threadID = *req.ThreadID
		}
		var apiBase string
		if req.APIBaseURL != nil {
			var err error
			apiBase, err = validateTelegramAPIBaseURL(guard, *req.APIBaseURL)
			if err != nil {
				return Channel{}, err
			}
		}
		ch.BotToken = tok
		ch.ChatID = chatID
		ch.ThreadID = threadID
		ch.APIBaseURL = apiBase
	}

	return ch, nil
}

func (e *Engine) mergeChannelUpdate(old Channel, req ChannelUpsertRequest, now time.Time) (Channel, error) {
	if t := strings.ToLower(strings.TrimSpace(req.Type)); t != "" && t != old.Type {
		return Channel{}, fmt.Errorf("%w: channel type cannot be changed after creation", ErrInvalidArgument)
	}

	next := old.Clone()
	if req.RouteScope != nil {
		scope, err := normalizeRouteScope(req.RouteScope)
		if err != nil {
			return Channel{}, err
		}
		next.RouteScope = scope
	}
	next.UpdatedAt = now

	if name := strings.TrimSpace(req.Name); name != "" {
		if utf8.RuneCountInString(name) > MaxChannelNameRunes {
			return Channel{}, fmt.Errorf("%w: channel name exceeds %d characters", ErrInvalidArgument, MaxChannelNameRunes)
		}
		next.Name = name
	}
	if req.Enabled != nil {
		next.Enabled = *req.Enabled
	}
	if req.Events != nil {
		evs, err := normalizeChannelEvents(req.Events)
		if err != nil {
			return Channel{}, err
		}
		next.Events = evs
	}
	if strings.TrimSpace(req.MinSeverity) != "" {
		minSev, err := normalizeMinSeverity(req.MinSeverity)
		if err != nil {
			return Channel{}, err
		}
		next.MinSeverity = minSev
	}

	guard := e.ssrfGuard()

	switch old.Type {
	case ChannelTypeFeishu, ChannelTypeDingTalk, ChannelTypeWebhook:
		if rawURL := strings.TrimSpace(req.WebhookURL); rawURL != "" {
			if isMaskedPlaceholder(rawURL) || (old.WebhookURL != "" && rawURL == MaskWebhookURL(old.WebhookURL)) {
				return Channel{}, fmt.Errorf("%w: masked webhook_url cannot be sent back; leave empty to preserve existing value", ErrInvalidArgument)
			}
			if _, err := guard.ValidateWebhookURL(rawURL); err != nil {
				return Channel{}, err
			}
			next.WebhookURL = rawURL
		}

		rawSecret := strings.TrimSpace(req.Secret)
		if req.ClearSecret && rawSecret != "" {
			return Channel{}, fmt.Errorf("%w: clear_secret and non-empty secret cannot both be specified", ErrInvalidArgument)
		}
		if req.ClearSecret {
			next.Secret = ""
			if old.Type == ChannelTypeWebhook {
				next.AuthMode = AuthModeNone
			}
		} else if rawSecret != "" {
			if isMaskedPlaceholder(rawSecret) || (old.Secret != "" && rawSecret == MaskSecret(old.Secret)) {
				return Channel{}, fmt.Errorf("%w: masked secret cannot be sent back; leave empty to preserve existing value", ErrInvalidArgument)
			}
			if len(rawSecret) > MaxSecretLength {
				return Channel{}, fmt.Errorf("%w: secret exceeds %d bytes", ErrInvalidArgument, MaxSecretLength)
			}
			next.Secret = rawSecret
		}

		if old.Type == ChannelTypeWebhook {
			if am := strings.ToLower(strings.TrimSpace(req.AuthMode)); am != "" {
				if !IsValidAuthMode(am) {
					return Channel{}, fmt.Errorf("%w: invalid auth_mode %q", ErrInvalidArgument, req.AuthMode)
				}
				next.AuthMode = am
			}
			if req.ClearSecret {
				next.AuthMode = AuthModeNone
			}
			if next.AuthMode == AuthModeNone {
				next.Secret = ""
			} else if strings.TrimSpace(next.Secret) == "" {
				return Channel{}, fmt.Errorf("%w: secret is required when auth_mode is %s", ErrInvalidArgument, next.AuthMode)
			}
		}

	case ChannelTypeTelegram:
		if req.ClearSecret {
			return Channel{}, fmt.Errorf("%w: clear_secret is not supported for telegram channels", ErrInvalidArgument)
		}
		if rawTok := strings.TrimSpace(req.BotToken); rawTok != "" {
			if isMaskedPlaceholder(rawTok) || (old.BotToken != "" && rawTok == MaskBotToken(old.BotToken)) {
				return Channel{}, fmt.Errorf("%w: masked bot_token cannot be sent back; leave empty to preserve existing value", ErrInvalidArgument)
			}
			if err := validateBotToken(rawTok); err != nil {
				return Channel{}, err
			}
			next.BotToken = rawTok
		}
		if chatID := strings.TrimSpace(req.ChatID); chatID != "" {
			if !reTelegramChatID.MatchString(chatID) {
				return Channel{}, fmt.Errorf("%w: invalid telegram chat_id", ErrInvalidArgument)
			}
			next.ChatID = chatID
		}
		if req.ThreadID != nil {
			if *req.ThreadID < 0 {
				return Channel{}, fmt.Errorf("%w: thread_id must be non-negative", ErrInvalidArgument)
			}
			next.ThreadID = *req.ThreadID
		}
		if req.APIBaseURL != nil {
			apiBase, err := validateTelegramAPIBaseURL(guard, *req.APIBaseURL)
			if err != nil {
				return Channel{}, err
			}
			next.APIBaseURL = apiBase
		}
	}

	return next, nil
}

func validateBotToken(tok string) error {
	if tok == "" {
		return fmt.Errorf("%w: telegram bot_token is required", ErrInvalidArgument)
	}
	if isMaskedPlaceholder(tok) {
		return fmt.Errorf("%w: telegram bot_token must not contain masked placeholder", ErrInvalidArgument)
	}
	if len(tok) > MaxBotTokenLength {
		return fmt.Errorf("%w: telegram bot_token exceeds %d bytes", ErrInvalidArgument, MaxBotTokenLength)
	}
	if !reTelegramBotTokenStrict.MatchString(tok) {
		return fmt.Errorf("%w: telegram bot_token has invalid format", ErrInvalidArgument)
	}
	return nil
}

func normalizeChannelEvents(raw []string) ([]string, error) {
	if len(raw) == 0 {
		return append([]string(nil), AllRuntimeEventTypes...), nil
	}
	seen := make(map[string]struct{}, len(raw))
	out := make([]string, 0, len(raw))
	for _, ev := range raw {
		e := strings.ToLower(strings.TrimSpace(ev))
		if !IsValidRuntimeEventType(e) {
			return nil, fmt.Errorf("%w: invalid channel event type %q", ErrInvalidArgument, ev)
		}
		if _, ok := seen[e]; !ok {
			seen[e] = struct{}{}
			out = append(out, e)
		}
	}
	return out, nil
}

func normalizeMinSeverity(raw string) (string, error) {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return SeverityHigh, nil
	}
	if !IsValidSeverity(s) {
		return "", fmt.Errorf("%w: invalid min_severity %q", ErrInvalidArgument, raw)
	}
	return s, nil
}

// -----------------------------------------------------------------------------
// 7-Event State Machine, Single-Tick Aggregation & Storm Control
// -----------------------------------------------------------------------------

type evaluatedCandidate struct {
	groupKeys                                  []string
	confirmTicksRequired, resolveTicksRequired int
	stale                                      bool
	staleExpireHours                           int
	observation                                telemetry.FinOpsObservation
	eventType                                  string
	entityKey                                  string
	entityName                                 string
	platform                                   string
	groupLabel                                 string
	groupIDs                                   []int64
	active                                     bool
	resolvedOK                                 bool // true when recovery conditions are explicitly satisfied
	silentClose                                bool // true when account disabled/deleted or group vanished
	severity                                   string
	summary                                    string
	details                                    map[string]any
}

// EvaluateSnapshot processes one read-only HealthSnapshot from scoring.Service.
// Strict lock hygiene: acquires Engine.mu for pure state evaluation and releases BEFORE dispatching or logging.
func (e *Engine) EvaluateSnapshot(snap HealthSnapshot) {
	e.EvaluateRuntimeTick(snap)
}
func (e *Engine) EvaluateRuntimeTick(snap HealthSnapshot) {
	e.applyCandidatesAndDispatch(snap, nil, DomainRuntime, nil, nil, nil)
}

// EmitGroupCapacityRiskOverride shares delivery, silence and quota handling,
// but never marks a whole event type as evaluated for the missing-entity sweep.
func (e *Engine) EmitGroupCapacityRiskOverride(sig BlackoutOverrideSignal) {
	e.applyCandidatesAndDispatch(HealthSnapshot{ObservedAt: sig.ObservedAt}, &sig, DomainRuntime, nil, nil, nil)
}

func (e *Engine) applyCandidatesAndDispatch(snap HealthSnapshot, override *BlackoutOverrideSignal, domain EvaluationDomain, finance *FinOpsAlertSnapshot, states map[string]telemetry.FinOpsState, health *modelHealthTick) {
	if e == nil {
		return
	}

	e.mu.Lock()
	pluginEnabledFn := e.pluginEnabled
	if (pluginEnabledFn != nil && !pluginEnabledFn()) ||
		domain != DomainFinOps && !e.policy.Enabled ||
		health != nil && health.version != e.policy.PolicyVersion ||
		finance != nil && finance.PolicyVersion != 0 && finance.PolicyVersion != e.policy.PolicyVersion {
		e.mu.Unlock()
		return
	}

	now := snap.ObservedAt.UTC()
	if now.IsZero() {
		now = e.nowFunc().UTC()
	}

	purgeGen := e.store.PurgeGen()
	policy := e.policy.Clone()
	channels := make([]Channel, 0, len(e.channels))
	for _, c := range e.channels {
		if c.Enabled {
			channels = append(channels, c.Clone())
		}
	}

	stateDirty := false
	silenced := policy.SilencedUntil != nil && now.Before(*policy.SilencedUntil)
	cooldown := time.Duration(policy.CooldownMinutes) * time.Minute
	isLiveAuto := strings.EqualFold(snap.Trigger, "auto") && strings.EqualFold(snap.Mode, "auto")

	// Prune expired hourly timestamps in-memory first.
	hourCutoff := now.Add(-time.Hour)
	prunedHours := make([]time.Time, 0, len(e.state.HourlySentTimestamps))
	for _, ts := range e.state.HourlySentTimestamps {
		if ts.After(hourCutoff) {
			prunedHours = append(prunedHours, ts)
		}
	}
	if len(prunedHours) != len(e.state.HourlySentTimestamps) {
		e.state.HourlySentTimestamps = prunedHours
		stateDirty = true
	}

	// Build candidate evaluations for this tick.
	var candidates []evaluatedCandidate
	var evaluatedTypes map[string]bool
	if health != nil {
		candidates = e.modelHealthCandidatesLocked(health)
	} else if finance != nil {
		candidates, evaluatedTypes = finOpsCandidates(finance, policy)
	} else if override == nil {
		candidates, evaluatedTypes = e.buildTickCandidates(snap, policy)
	} else {
		if !policy.Rules.GroupCapacityRisk.Enabled {
			e.mu.Unlock()
			return
		}
		for _, g := range override.Groups {
			if g.AvailableAccountsAfter >= 1 && !g.FloorBreachRisk {
				continue
			}
			var ids []int64
			if g.GroupID != nil {
				ids = []int64{*g.GroupID}
			}
			candidates = append(candidates, evaluatedCandidate{
				eventType: EventGroupCapacityRisk, entityKey: g.GroupKey, entityName: SanitizeText(g.DisplayName), groupLabel: SanitizeText(g.DisplayName), groupIDs: ids, platform: g.Platform, groupKeys: []string{g.GroupKey},
				active: true, severity: SeverityCritical,
				summary: fmt.Sprintf("[应急绕过摘流] 账号 #%d(%s) 手动 Drain 后分组可用 %d/%d %s", override.AccountID, SanitizeText(override.AccountName), g.AvailableAccountsAfter, g.TotalActiveAccounts, strings.Join(g.FloorBreachReasons, ",")),
				details: map[string]any{"available": g.AvailableAccountsAfter, "total": g.TotalActiveAccounts, "ratio": float64(g.AvailableAccountsAfter) / float64(max(1, g.TotalActiveAccounts)), "floor_breach_risk": g.FloorBreachRisk, "concurrency_before": g.AvailableConcurrencyBefore, "concurrency_after": g.AvailableConcurrencyAfter, "forced_blackout_override": true, "run_id": override.RunID, "account_id": override.AccountID, "reason": SanitizeText(override.Reason)},
			})
		}
	}

	presentKeys := make(map[string]struct{}, len(candidates))
	var poolEvents []AlertEventItem
	var suppressedEntries []HistoryEntry
	newEdgeDuringSilence := make([]AlertEventItem, 0)

	for _, cand := range candidates {
		if DomainOfEventType(cand.eventType) != domain {
			continue
		}
		cand.platform = strings.ToLower(strings.TrimSpace(cand.platform))
		if cand.platform == "" && strings.HasPrefix(cand.entityKey, "platform:") {
			cand.platform = strings.TrimPrefix(cand.entityKey, "platform:")
		}
		if cand.eventType != EventAutoApplyFailure {
			cand.groupKeys = normalizeEventGroupKeys(cand.groupKeys, cand.groupIDs, cand.platform)
		}
		cand.entityName = cleanEventText(cand.entityName)
		cand.groupLabel = cleanEventText(cand.groupLabel)
		cand.summary = cleanEventText(cand.summary)

		stateKey := cand.eventType + ":" + cand.entityKey
		presentKeys[stateKey] = struct{}{}

		ruleCfg, _ := policy.RuleByType(cand.eventType)
		prev, existed := e.state.Entities[stateKey]
		next := prev
		next.EventType = cand.eventType
		if model, ok := cand.details["model"].(string); ok {
			next.Model = model
		}
		next.EntityKey = cand.entityKey
		next.EntityName = cand.entityName
		next.Platform = cand.platform
		next.GroupLabel = cand.groupLabel
		next.GroupKeys = cand.groupKeys
		next.GroupIDs = append([]int64(nil), cand.groupIDs...)
		next.LastEvaluatedAt = now
		if next.State == "" {
			next.State = EntityStateOK
		}

		// Silent close (disabled/dead account, vanished group, or dry_run auto_apply converge) -> reset to OK without recovery alert.
		if cand.silentClose {
			if existed && (prev.State != EntityStateOK || prev.PendingConfirmTicks != 0 || prev.ConsecutiveCleanTicks != 0) {
				next.State = EntityStateOK
				next.PendingConfirmTicks = 0
				next.ConsecutiveCleanTicks = 0
				next.resetReminders()
				next.NotifiedInEpisode = false
				next.MaxNotifiedSeverity = ""
				next.LastAttemptFailedAt = nil
				next.LastSummary = cand.summary
				e.state.Entities[stateKey] = next
				e.clearActiveInflightLocked(stateKey)
				stateDirty = true
			}
			continue
		}

		// All domains use the same consecutive observation and dead-band rules.
		if domain == DomainFinOps {
			next.LastObservedDayKey = cand.observation.DayKey
			next.LastObservedMetricInt64 = valuePtr(cand.observation.TodayLoss)
			if cand.active {
				next.TriggerBasis = cand.observation.TriggerBasis
			}
			stateDirty = true
			ruleCfg.Enabled = ruleCfg.Enabled && policy.Enabled
		}
		if cand.eventType == EventTTFTCircuitBreak && !isLiveAuto {
			if cb, _ := cand.details["circuit_broken_by_plugin"].(bool); !cb {
				cand.confirmTicksRequired = 3
				if n, ok := cand.details["confirm_ticks"].(int); ok && n > 0 {
					cand.confirmTicksRequired = n
				}
				cand.resolveTicksRequired = 2
				cand.active, _ = cand.details["severe_ttft"].(bool)
				cand.resolvedOK = !cand.active
			}
		}
		if cand.stale && cand.eventType == EventFinOpsCacheCollapse && prev.State == EntityStateFiring {
			next.ConsecutiveCleanTicks = 0
			if next.StaleSince == nil {
				next.StaleSince = &now
			}
			expiry := cand.staleExpireHours
			if expiry <= 0 {
				expiry = *policy.Rules.FinOpsCacheCollapse.StaleExpireHours
			}
			if now.Sub(*next.StaleSince) >= time.Duration(expiry)*time.Hour {
				next.State = EntityStateOK
				next.resetReminders()
				next.LastResolvedAt = &now
				next.NotifiedInEpisode = false
				next.MaxNotifiedSeverity = ""
				next.LastAttemptFailedAt = nil
				next.LastSummary = "cache samples insufficient; silently archived"
				e.clearActiveInflightLocked(stateKey)
			}
			e.state.Entities[stateKey] = next
			stateDirty = true
			continue
		}
		next.StaleSince = nil
		activeNow, resolvedNow := cand.active, cand.resolvedOK
		if cand.active {
			next.ConsecutiveCleanTicks = 0
			if prev.State != EntityStateFiring {
				next.PendingConfirmTicks++
				activeNow = next.PendingConfirmTicks >= max(1, cand.confirmTicksRequired)
				if activeNow && (domain == DomainFinOps || cand.eventType != EventTTFTCircuitBreak || isLiveAuto) {
					next.PendingConfirmTicks = 0
				}
			}
		} else {
			next.PendingConfirmTicks = 0
			if cand.resolvedOK && prev.State == EntityStateFiring {
				next.ConsecutiveCleanTicks++
				resolvedNow = next.ConsecutiveCleanTicks >= max(1, cand.resolveTicksRequired)
			} else {
				next.ConsecutiveCleanTicks = 0
			}
		}
		if next.PendingConfirmTicks != prev.PendingConfirmTicks || next.ConsecutiveCleanTicks != prev.ConsecutiveCleanTicks {
			stateDirty = true
		}
		if activeNow {
			if domain == DomainModelHealth && next.TriggerBasis != cand.observation.TriggerBasis {
				next.TriggerBasis = cand.observation.TriggerBasis
				stateDirty = true
			}
			next.Severity = cand.severity
			next.LastSummary = cand.summary
			next.ConsecutiveCleanTicks = 0

			prevNotifiedSev := effectiveNotifiedSeverity(prev)
			inCooldown := override == nil && prev.LastNotifiedAt != nil && now.Sub(*prev.LastNotifiedAt) < cooldown

			if prev.State != EntityStateFiring {
				// Transition: ok -> firing
				t := now
				next.State = EntityStateFiring
				next.FirstFiredAt = &t
				next.FireCount++
				next.resetReminders()
				next.NotifiedInEpisode = false
				next.MaxNotifiedSeverity = ""
				next.LastAttemptFailedAt = nil
				stateDirty = true

				baselineRank := max(SeverityRank(prev.Severity), SeverityRank(prevNotifiedSev))
				escalated := inCooldown && prev.Severity != "" && SeverityRank(cand.severity) > baselineRank

				if ruleCfg.Enabled {
					details := cand.details
					if escalated {
						details = cloneDetails(cand.details)
						details["escalated_from"] = prev.Severity
					}
					item := AlertEventItem{
						EventType:  cand.eventType,
						Action:     ActionFiring,
						Severity:   cand.severity,
						EntityKey:  cand.entityKey,
						EntityName: cand.entityName,
						Platform:   cand.platform,
						GroupLabel: cand.groupLabel,
						GroupKeys:  cand.groupKeys, GroupIDs: append([]int64(nil), cand.groupIDs...),
						Summary:      cand.summary,
						FirstFiredAt: next.FirstFiredAt,
						ObservedAt:   now,
						Details:      details,
					}
					if silenced {
						next.SuppressedCount++
						newEdgeDuringSilence = append(newEdgeDuringSilence, item)
					} else if inCooldown && !escalated {
						next.SuppressedCount++
						suppressedEntries = append(suppressedEntries, buildSuppressedHistoryEntry(item, StatusSuppressedCooldown, "COOLDOWN", "suppressed by entity cooldown_minutes", now))
					} else {
						poolEvents = append(poolEvents, item)
					}
				}
			} else {
				// Persistent firing -> firing
				if prev.LastSummary != cand.summary || prev.Severity != cand.severity {
					stateDirty = true
				}
				baselineRank := max(SeverityRank(prev.Severity), SeverityRank(prevNotifiedSev))
				escalated := SeverityRank(cand.severity) > baselineRank
				unnotifiedEscalation := !escalated && prev.NotifiedInEpisode && prevNotifiedSev != "" && SeverityRank(cand.severity) > SeverityRank(prevNotifiedSev)

				inflightAtt, hasInflight := e.getActiveInflightLocked(stateKey, now)
				inRetryBackoff := prev.LastAttemptFailedAt != nil && now.Sub(*prev.LastAttemptFailedAt) < deliveryRetryBackoff

				if ruleCfg.Enabled {
					if silenced {
						next.SuppressedCount++
						stateDirty = true
					} else if override != nil {
						stateDirty = true
						poolEvents = append(poolEvents, AlertEventItem{EventType: cand.eventType, Action: ActionFiring, Severity: cand.severity, EntityKey: cand.entityKey, EntityName: cand.entityName, GroupLabel: cand.groupLabel, GroupKeys: cand.groupKeys, Platform: cand.platform, GroupIDs: cand.groupIDs, Summary: cand.summary, FirstFiredAt: prev.FirstFiredAt, ObservedAt: now, Details: cand.details})
					} else if escalated {
						// Severity escalation pierces cooldown_minutes and deliveryRetryBackoff.
						if !hasInflight || SeverityRank(cand.severity) > SeverityRank(inflightAtt.severity) {
							details := cloneDetails(cand.details)
							details["escalated_from"] = prev.Severity
							item := AlertEventItem{
								EventType:  cand.eventType,
								Action:     ActionFiring,
								Severity:   cand.severity,
								EntityKey:  cand.entityKey,
								EntityName: cand.entityName,
								Platform:   cand.platform,
								GroupLabel: cand.groupLabel,
								GroupKeys:  cand.groupKeys, GroupIDs: append([]int64(nil), cand.groupIDs...),
								Summary:      cand.summary,
								Reminder:     false,
								FirstFiredAt: prev.FirstFiredAt,
								ObservedAt:   now,
								Details:      details,
							}
							poolEvents = append(poolEvents, item)
						}
					} else if hasInflight {
						// Active in-flight delivery for this entity; avoid duplicate dispatch on next tick.
					} else if inRetryBackoff {
						// Short backoff after all-channel delivery failure; avoid retry storm.
					} else if !unnotifiedEscalation && (inCooldown || (prev.NotifiedInEpisode && !policy.reminderDue(prev, now))) {
						next.SuppressedCount++
						stateDirty = true
					} else {
						// Cooldown expired, never confirmed notified yet, or retrying failed escalation after backoff.
						details := cand.details
						if unnotifiedEscalation {
							details = cloneDetails(cand.details)
							details["escalated_from"] = prevNotifiedSev
						}
						item := AlertEventItem{
							EventType:  cand.eventType,
							Action:     ActionFiring,
							Severity:   cand.severity,
							EntityKey:  cand.entityKey,
							EntityName: cand.entityName,
							Platform:   cand.platform,
							GroupLabel: cand.groupLabel,
							GroupKeys:  cand.groupKeys, GroupIDs: append([]int64(nil), cand.groupIDs...),
							Summary:      cand.summary,
							Reminder:     prev.NotifiedInEpisode && !unnotifiedEscalation,
							FirstFiredAt: prev.FirstFiredAt,
							ObservedAt:   now,
							Details:      details,
						}
						poolEvents = append(poolEvents, item)
					}
				}
			}
			e.state.Entities[stateKey] = next
		} else if prev.State == EntityStateFiring && resolvedNow {
			// Transition: firing -> resolved (ok)
			t := now
			next.State = EntityStateOK
			next.LastResolvedAt = &t
			next.PendingConfirmTicks = 0
			next.ConsecutiveCleanTicks = 0
			next.LastSummary = cand.summary
			wasNotified := prev.NotifiedInEpisode
			next.resetReminders()
			next.NotifiedInEpisode = false
			next.MaxNotifiedSeverity = ""
			next.LastAttemptFailedAt = nil
			e.state.Entities[stateKey] = next
			e.clearActiveInflightLocked(stateKey)
			stateDirty = true

			// Recovery notifications bypass cooldown_minutes and hourly quota, ONLY if notified_in_episode && policy.SendRecovery && rule enabled.
			if wasNotified && policy.SendRecovery && ruleCfg.Enabled {
				item := AlertEventItem{
					EventType:  cand.eventType,
					Action:     ActionResolved,
					Severity:   SeverityInfo,
					EntityKey:  cand.entityKey,
					EntityName: cand.entityName,
					Platform:   cand.platform,
					GroupLabel: cand.groupLabel,
					GroupKeys:  cand.groupKeys, GroupIDs: append([]int64(nil), cand.groupIDs...),
					Summary:      cand.summary,
					FirstFiredAt: prev.FirstFiredAt,
					ObservedAt:   now,
					Details:      cand.details,
				}
				if silenced {
					newEdgeDuringSilence = append(newEdgeDuringSilence, item)
				} else {
					poolEvents = append(poolEvents, item)
				}
			}
		} else if domain == DomainFinOps || existed || next.PendingConfirmTicks > 0 {
			// Keep existing state updated if confirmation/clean counters changed.
			e.state.Entities[stateKey] = next
		}
	}

	// Silently close firing entities that disappeared from the snapshot (e.g. soft-deleted account or vanished group),
	// ONLY for event types evaluated in this tick (never touch account entities on a credential-only auto_apply_failure snapshot!).
	entityCutoff := now.Add(-time.Duration(StatePruneDays) * 24 * time.Hour)
	for stateKey, st := range e.state.Entities {
		if pruneEntity(st, entityCutoff) {
			delete(e.state.Entities, stateKey)
			stateDirty = true
			continue
		}
		if DomainOfEventType(st.EventType) != domain || !evaluatedTypes[st.EventType] || finance != nil && finance.Preserve[st.EntityKey] {
			continue
		}
		if _, present := presentKeys[stateKey]; present {
			continue
		}
		if st.State == EntityStateFiring || st.PendingConfirmTicks != 0 {
			st.State = EntityStateOK
			st.PendingConfirmTicks = 0
			st.ConsecutiveCleanTicks = 0
			st.resetReminders()
			st.NotifiedInEpisode = false
			st.MaxNotifiedSeverity = ""
			st.LastAttemptFailedAt = nil
			st.LastEvaluatedAt = now
			st.LastSummary = "entity no longer present; silently closed"
			e.state.Entities[stateKey] = st
			e.clearActiveInflightLocked(stateKey)
			stateDirty = true
		}
	}

	// Record a single aggregated silenced audit item if new edges happened during silence.
	if silenced && len(newEdgeDuringSilence) > 0 {
		batch := buildAlertBatch(newEdgeDuringSilence, now)
		entry := buildBaseHistoryEntry(Channel{Name: "全局静默期"}, batch, now)
		entry.Status = StatusSuppressedSilenced
		entry.ErrorCode = "SILENCED"
		entry.ErrorMessage = "suppressed while global silenced_until is active"
		suppressedEntries = append(suppressedEntries, entry)
	}

	// Route poolEvents to enabled channels respecting per-channel events/min_severity and hourly quota.
	// ActionResolved batches are exempt from MaxAlertsPerHour; ActionMixed splits under rate limit.
	type pendingBatch struct {
		batch  AlertBatch
		events []AlertEventItem
	}

	var pendingJobs []DispatchJob
	tickAttempts := make(map[string]*inflightAttempt)

	enqueuePending := func(ch Channel, pb pendingBatch, quotaReserved bool) {
		refs := make([]DispatchEntityRef, 0, len(pb.events))
		for _, ev := range pb.events {
			stateKey := ev.EventType + ":" + ev.EntityKey
			if ev.Action == ActionFiring {
				att, ok := tickAttempts[stateKey]
				if !ok {
					e.nextAttemptID++
					att = &inflightAttempt{
						attemptID:    e.nextAttemptID,
						stateKey:     stateKey,
						purgeGen:     purgeGen,
						dispatchedAt: now,
						action:       ActionFiring,
						severity:     ev.Severity,
						reminder:     ev.Reminder,
					}
					tickAttempts[stateKey] = att
					e.inflightAttempts[att.attemptID] = att
					e.activeAttemptByKey[stateKey] = att.attemptID
				}
				att.remaining++
				refs = append(refs, DispatchEntityRef{
					AttemptID: att.attemptID,
					StateKey:  stateKey,
					Action:    ActionFiring,
					Severity:  ev.Severity,
				})
			} else {
				refs = append(refs, DispatchEntityRef{
					StateKey: stateKey,
					Action:   ev.Action,
					Severity: ev.Severity,
				})
			}
		}
		pendingJobs = append(pendingJobs, DispatchJob{
			Channel:       ch,
			Batch:         pb.batch,
			PurgeGen:      purgeGen,
			DispatchedAt:  now,
			QuotaReserved: quotaReserved,
			EntityRefs:    refs,
		})
	}

	routed := map[string]bool{}
	if len(poolEvents) > 0 && len(channels) > 0 {
		for _, ch := range channels {
			chEvents := filterEventsForChannel(poolEvents, ch)
			for _, v := range chEvents {
				routed[v.EventType+":"+v.EntityKey] = true
			}
			if len(chEvents) == 0 {
				continue
			}

			var batches []pendingBatch
			if policy.EffectiveBatchAggregate() {
				batches = []pendingBatch{{
					batch:  buildAlertBatch(chEvents, now),
					events: chEvents,
				}}
			} else {
				batches = make([]pendingBatch, 0, len(chEvents))
				for _, ev := range chEvents {
					single := []AlertEventItem{ev}
					batches = append(batches, pendingBatch{
						batch:  buildAlertBatch(single, now),
						events: single,
					})
				}
			}

			for _, pb := range batches {
				// Pure ActionResolved batches are exempt from MaxAlertsPerHour.
				if pb.batch.BatchKind == ActionResolved {
					enqueuePending(ch, pb, false)
					continue
				}

				if len(e.state.HourlySentTimestamps) >= policy.MaxAlertsPerHour {
					if pb.batch.BatchKind == ActionMixed {
						// Split mixed batch: rate-limit firing events, still dispatch resolved events exempt from quota.
						var firingEvs, resolvedEvs []AlertEventItem
						for _, ev := range pb.events {
							if ev.Action == ActionResolved {
								resolvedEvs = append(resolvedEvs, ev)
							} else {
								firingEvs = append(firingEvs, ev)
							}
						}
						if len(firingEvs) > 0 {
							firingBatch := buildAlertBatch(firingEvs, now)
							entry := buildBaseHistoryEntry(ch, firingBatch, now)
							entry.Status = StatusSuppressedRateLimit
							entry.ErrorCode = "RATE_LIMIT"
							entry.ErrorMessage = fmt.Sprintf("suppressed by hourly quota (%d/%d)", len(e.state.HourlySentTimestamps), policy.MaxAlertsPerHour)
							suppressedEntries = append(suppressedEntries, entry)
						}
						if len(resolvedEvs) > 0 {
							enqueuePending(ch, pendingBatch{
								batch:  buildAlertBatch(resolvedEvs, now),
								events: resolvedEvs,
							}, false)
						}
						continue
					}

					entry := buildBaseHistoryEntry(ch, pb.batch, now)
					entry.Status = StatusSuppressedRateLimit
					entry.ErrorCode = "RATE_LIMIT"
					entry.ErrorMessage = fmt.Sprintf("suppressed by hourly quota (%d/%d)", len(e.state.HourlySentTimestamps), policy.MaxAlertsPerHour)
					suppressedEntries = append(suppressedEntries, entry)
					continue
				}

				e.state.HourlySentTimestamps = append(e.state.HourlySentTimestamps, now)
				stateDirty = true
				enqueuePending(ch, pb, true)
			}
		}
	}

	for _, v := range poolEvents {
		if v.Action == ActionFiring && !routed[v.EventType+":"+v.EntityKey] {
			e.recordUnrouted24hLocked(now)
		}
	}
	if finance != nil {
		for key := range presentKeys {
			st := e.state.Entities[key]
			states[key] = telemetry.FinOpsState{ObservingStale: st.StaleSince != nil, Pending: st.PendingConfirmTicks > 0, Firing: st.State == EntityStateFiring, Severity: st.Severity, FirstFiredAt: st.FirstFiredAt}
		}
	}
	var stateToSave *StateFile
	var saveSeq uint64
	if stateDirty {
		e.stateSaveSeq++
		saveSeq = e.stateSaveSeq
		cp := e.state.Clone()
		stateToSave = &cp
	}
	e.mu.Unlock()

	// Enqueue non-blocking async deliveries OUTSIDE Engine.mu.
	// If the plugin was disabled after releasing Engine.mu, cancel remaining pending jobs
	// cleanly instead of enqueueing them post-Disable.
	// If Enqueue fails (queue full / shutting down / nil dispatcher), complete immediately to roll back attempt & quota.
	for i, job := range pendingJobs {
		if pluginEnabledFn != nil && !pluginEnabledFn() {
			e.CancelPurgedJobs(pendingJobs[i:])
			break
		}
		ok := false
		if e.dispatcher != nil {
			ok = e.dispatcher.Enqueue(job)
		}
		if !ok {
			e.onJobCompleted(job, HistoryEntry{Status: StatusSuppressedQueueFull})
		}
	}

	// Persist state & suppressed entries OUTSIDE Engine.mu, guarded by purgeGen & saveSeq.
	if stateToSave != nil {
		if err := e.store.SaveStateIfGenSeq(purgeGen, saveSeq, *stateToSave, now); err != nil {
			e.logger.Warn("failed to persist alerts state.json", "error", err)
		}
	}
	for _, entry := range suppressedEntries {
		if err := e.store.AppendHistoryIfGen(purgeGen, entry); err != nil {
			e.logger.Warn("failed to append suppressed alert history", "error", err)
		}
	}
}

func (e *Engine) buildTickCandidates(snap HealthSnapshot, policy PolicyConfig) ([]evaluatedCandidate, map[string]bool) {
	evaluatedTypes := make(map[string]bool)
	candidates := make([]evaluatedCandidate, 0, len(snap.Accounts)*4+len(snap.Groups)+1)

	if snap.Accounts != nil {
		evaluatedTypes[EventAccountAuthDead] = true
		evaluatedTypes[EventAccountBalanceExhausted] = true
		evaluatedTypes[EventTTFTCircuitBreak] = true
		evaluatedTypes[EventBurstHardError] = true

		for _, acc := range snap.Accounts {
			entityKey := fmt.Sprintf("account:%d", acc.AccountID)
			statusNorm := strings.ToLower(strings.TrimSpace(acc.Status))
			isDisabled := statusNorm == "disabled"
			isDead := strings.EqualFold(strings.TrimSpace(acc.HealthState), "dead") || acc.ConfirmedAuthDead || statusNorm == "error"
			isActiveStatus := statusNorm == "" || statusNorm == "active"
			groupLabel := formatAccountGroupLabel(acc.GroupNames, acc.GroupIDs, acc.Platform)

			// 1) account_auth_dead
			authActive := !isDisabled && acc.ConfirmedAuthDead
			authResolved := isActiveStatus && !acc.ConfirmedAuthDead &&
				((acc.ShortSuccesses >= 2 && acc.ShortAuthErrors == 0) || strings.EqualFold(acc.LatestProbeStatus, "success"))
			authSummary := "confirmed_auth_error"
			if authActive {
				authSummary = fmt.Sprintf("confirmed_auth_error (status=%s, short_auth_err=%d)", nonEmpty(acc.Status, "active"), acc.ShortAuthErrors)
			} else if authResolved {
				authSummary = fmt.Sprintf("auth recovered (short_ok=%d, probe=%s)", acc.ShortSuccesses, nonEmpty(acc.LatestProbeStatus, "n/a"))
			}
			candidates = append(candidates, evaluatedCandidate{
				eventType:  EventAccountAuthDead,
				entityKey:  entityKey,
				entityName: acc.Name,
				platform:   acc.Platform,
				groupLabel: groupLabel,
				groupIDs:   acc.GroupIDs, groupKeys: acc.GroupKeys,
				active:      authActive,
				resolvedOK:  authResolved,
				silentClose: isDisabled,
				severity:    policy.Rules.AccountAuthDead.Severity,
				summary:     authSummary,
				details: map[string]any{
					"account_id":      acc.AccountID,
					"short_auth_errs": acc.ShortAuthErrors,
					"short_successes": acc.ShortSuccesses,
				},
			})

			// 2) account_balance_exhausted
			balActive := !isDisabled && acc.IsBalanceExhausted
			balResolved := isActiveStatus && !acc.IsBalanceExhausted
			balSummary := "account balance exhausted"
			if balResolved {
				balSummary = "account balance recovered"
			}
			candidates = append(candidates, evaluatedCandidate{
				eventType:  EventAccountBalanceExhausted,
				entityKey:  entityKey,
				entityName: acc.Name,
				platform:   acc.Platform,
				groupLabel: groupLabel,
				groupIDs:   acc.GroupIDs, groupKeys: acc.GroupKeys,
				active:      balActive,
				resolvedOK:  balResolved,
				silentClose: isDisabled,
				severity:    policy.Rules.AccountBalanceExhausted.Severity,
				summary:     balSummary,
				details: map[string]any{
					"account_id": acc.AccountID,
				},
			})

			// 3) ttft_circuit_break (silentClose when disabled OR degraded to dead so no fake TTFT recovery fires)
			var ttftActive, ttftResolved bool
			isLiveAuto := strings.EqualFold(snap.Trigger, "auto") && strings.EqualFold(snap.Mode, "auto")
			if isLiveAuto {
				ttftActive = !isDisabled && !isDead && (acc.CircuitBrokenByPlugin ||
					strings.EqualFold(acc.PriorityAction, "circuit_break") ||
					strings.EqualFold(acc.HysteresisStatus, "circuit_broken"))
				ttftResolved = !isDisabled && !isDead && !acc.CircuitBrokenByPlugin &&
					!strings.EqualFold(acc.PriorityAction, "circuit_break") &&
					!strings.EqualFold(acc.HysteresisStatus, "circuit_broken") &&
					!acc.SevereTTFTCircuitBreak
			} else {
				ttftActive = !isDisabled && !isDead && acc.CircuitBrokenByPlugin
				ttftResolved = !isDisabled && !isDead && !acc.CircuitBrokenByPlugin && !acc.SevereTTFTCircuitBreak
			}
			ttftSummary := "TTFT circuit break active"
			if acc.ShortTTFTAvgMs != nil {
				ttftSummary = fmt.Sprintf("TTFT avg=%dms (threshold=%dms, reason=%s)", *acc.ShortTTFTAvgMs, acc.TTFTCircuitBreakAvgMs, nonEmpty(acc.CircuitBreakReason, "severe_ttft"))
			}
			if isDead {
				ttftSummary = "account degraded to dead; ttft_circuit_break silently closed"
			} else if !ttftActive && ttftResolved {
				ttftSummary = "TTFT latency recovered below circuit-break threshold"
			}
			candidates = append(candidates, evaluatedCandidate{
				eventType:  EventTTFTCircuitBreak,
				entityKey:  entityKey,
				entityName: acc.Name,
				platform:   acc.Platform,
				groupLabel: groupLabel,
				groupIDs:   acc.GroupIDs, groupKeys: acc.GroupKeys,
				active:      ttftActive,
				resolvedOK:  ttftResolved,
				silentClose: isDisabled || isDead,
				severity:    policy.Rules.TTFTCircuitBreak.Severity,
				summary:     ttftSummary,
				details: map[string]any{
					"account_id":               acc.AccountID,
					"circuit_broken_by_plugin": acc.CircuitBrokenByPlugin,
					"severe_ttft":              acc.SevereTTFTCircuitBreak,
					"confirm_ticks":            acc.TTFTCircuitBreakConfirmTicks,
					"short_ttft_avg_ms":        acc.ShortTTFTAvgMs,
				},
			})

			// 5) burst_hard_error (suppressed when account_auth_dead is active to avoid duplicate dual alerts)
			burstRule := policy.Rules.BurstHardError
			burstTotal := acc.BurstSuccesses + acc.BurstVisibleHardErrors
			burstRate := 0.0
			if burstTotal > 0 {
				burstRate = float64(acc.BurstVisibleHardErrors) / float64(burstTotal)
			}
			shortVisRate := 0.0
			if acc.ShortTotalRequests > 0 {
				shortVisRate = float64(acc.ShortVisibleHardErrors) / float64(acc.ShortTotalRequests)
			}
			burstActive := !isDisabled && snap.OpsEnabled && !authActive &&
				((acc.BurstFastDemote && !acc.SevereTTFTCircuitBreak) ||
					(acc.BurstVisibleHardErrors >= int64(burstRule.MinBurstErrors) && burstRate >= burstRule.MinBurstRate))
			burstResolved := !isDisabled && acc.BurstVisibleHardErrors == 0 &&
				(acc.ShortVisibleHardErrors == 0 || shortVisRate < 0.05)

			burstSev := burstRule.Severity
			if burstActive && acc.BurstSuccesses == 0 && acc.BurstVisibleHardErrors >= 5 {
				burstSev = SeverityCritical
			}
			burstSummary := fmt.Sprintf("burst_vis_hard_err=%d, burst_ok=%d (rate=%.0f%%)", acc.BurstVisibleHardErrors, acc.BurstSuccesses, burstRate*100)
			if !burstActive && burstResolved {
				burstSummary = "burst hard errors cleared"
			}
			candidates = append(candidates, evaluatedCandidate{
				eventType:  EventBurstHardError,
				entityKey:  entityKey,
				entityName: acc.Name,
				platform:   acc.Platform,
				groupLabel: groupLabel,
				groupIDs:   acc.GroupIDs, groupKeys: acc.GroupKeys,
				active:      burstActive,
				resolvedOK:  burstResolved,
				silentClose: isDisabled,
				severity:    burstSev,
				summary:     burstSummary,
				details: map[string]any{
					"account_id":                acc.AccountID,
					"burst_visible_hard_errors": acc.BurstVisibleHardErrors,
					"burst_successes":           acc.BurstSuccesses,
					"burst_rate":                math.Round(burstRate*1000) / 1000,
				},
			})
		}
	}

	// 4) group_capacity_risk
	if snap.Groups != nil {
		evaluatedTypes[EventGroupCapacityRisk] = true
		gRule := policy.Rules.GroupCapacityRisk
		confirm := 2
		if gRule.ConfirmTicks != nil {
			confirm = max(1, *gRule.ConfirmTicks)
		}

		for _, grp := range snap.Groups {
			if grp.TotalActiveAccounts <= 0 {
				candidates = append(candidates, evaluatedCandidate{
					eventType:   EventGroupCapacityRisk,
					entityKey:   grp.GroupKey,
					entityName:  grp.DisplayName,
					silentClose: true,
					summary:     "group has no active accounts",
				})
				continue
			}

			ratio := float64(grp.AvailableAccounts) / float64(grp.TotalActiveAccounts)
			minAcc, minRatio := gRule.MinAvailableAccounts, gRule.MinAvailableRatio
			if grp.EffectiveMinAvailAccounts != nil {
				minAcc = *grp.EffectiveMinAvailAccounts
			}
			if grp.EffectiveMinAvailRatio != nil {
				minRatio = *grp.EffectiveMinAvailRatio
			}
			minConcRatio := min(gRule.MinAvailableRatio, 0.25)
			if gRule.MinAvailableConcurrencyRatio != nil {
				minConcRatio = *gRule.MinAvailableConcurrencyRatio
			}
			if grp.EffectiveMinAvailConcurrencyRatio != nil {
				minConcRatio = *grp.EffectiveMinAvailConcurrencyRatio
			}
			grpActive := grp.AvailableAccounts <= minAcc || ratio < minRatio
			grpResolved := grp.AvailableAccounts > minAcc && ratio+1e-9 >= minRatio+0.05
			if grp.TotalActiveAccounts == 1 {
				grpActive = grp.AvailableAccounts == 0
				grpResolved = !grpActive
			}
			grpSev := gRule.Severity
			if grpSev == SeverityCritical {
				grpSev = SeverityHigh
			}
			if grp.AvailableAccounts == 0 {
				grpSev = SeverityCritical
			}
			concSummary := ""
			if grp.TotalConcurrency > 0 && grp.ConcurrencyCoverage != "unknown" {
				n := grp.AvailableConcurrency
				cr := float64(n) / float64(grp.TotalConcurrency)
				hard := (grp.HasCustomConcurrencyAbsFloor && n < grp.HardConcurrencyFloor) ||
					(grp.HasCustomConcurrencyRatioFloor && cr*100+1e-9 < grp.HardConcurrencyRatioPct)
				hardRatioResolved := !grp.HasCustomConcurrencyRatioFloor || cr*100+1e-9 >= grp.HardConcurrencyRatioPct+5
				if hard || n == 0 && (minConcRatio > 0 || grp.EffectiveMinAvailConcurrency > 0) {
					grpSev = SeverityCritical
					grpActive = true
				}
				grpActive = grpActive || n < grp.EffectiveMinAvailConcurrency || cr+1e-9 < minConcRatio
				grpResolved = grpResolved && !hard && hardRatioResolved && n >= grp.EffectiveMinAvailConcurrency && (minConcRatio == 0 || cr+1e-9 >= minConcRatio+0.05)
				concSummary = fmt.Sprintf(" [%s] 可用并发 %d/%d (%.1f%%，阈值 %.1f%% / %d)", grp.SLATier, n, grp.TotalConcurrency, cr*100, minConcRatio*100, grp.EffectiveMinAvailConcurrency)
				if len(grp.TopUnavailableConcurrencyAccounts) > 0 {
					concSummary += "，缺失主力 " + SanitizeText(strings.Join(grp.TopUnavailableConcurrencyAccounts, "、"))
				}
			}
			var gids []int64
			if grp.GroupID != nil {
				gids = []int64{*grp.GroupID}
			}
			grpSummary := fmt.Sprintf("可用 %d/%d (%.0f%%), dead=%d, quarantined=%d, cb=%d",
				grp.AvailableAccounts, grp.TotalActiveAccounts, ratio*100,
				grp.DeadAccounts, grp.QuarantinedAccounts, grp.CircuitBrokenAccounts)

			candidates = append(candidates, evaluatedCandidate{
				eventType:  EventGroupCapacityRisk,
				entityKey:  grp.GroupKey,
				entityName: grp.DisplayName,
				groupLabel: grp.DisplayName,
				groupIDs:   gids, platform: grp.Platform, groupKeys: []string{grp.GroupKey},
				active:               grpActive,
				confirmTicksRequired: confirm,
				resolvedOK:           grpResolved,
				severity:             grpSev,
				summary:              grpSummary + concSummary,
				details: map[string]any{
					"available": grp.AvailableAccounts,
					"total":     grp.TotalActiveAccounts,
					"ratio":     math.Round(ratio*1000) / 1000,
				},
			})
		}
	}

	// 6) auto_apply_failure (auto ticks + health_inspect credential/converge handling)
	if strings.EqualFold(snap.Trigger, "auto") {
		evaluatedTypes[EventAutoApplyFailure] = true
		errStr := strings.TrimSpace(snap.AutoApplyError)
		failed := errStr != "" || snap.AutoApplyFailed > 0
		sev := policy.Rules.AutoApplyFailure.Severity
		if failed {
			if snap.AutoApplyHTTPStatus == 401 || snap.AutoApplyHTTPStatus == 403 || snap.AutoApplyHTTPStatus == 423 ||
				(snap.AutoApplyEligible > 0 && snap.AutoApplyApplied == 0) || errStr != "" {
				sev = SeverityCritical
			} else {
				sev = SeverityHigh
			}
		}
		// Only allow recovery when at least one write succeeded OR upstream health was explicitly verified via probe.
		resolvedOK := !failed && (snap.AutoApplyApplied > 0 || snap.AutoApplyHealthVerified)
		summary := "auto priority apply no-op tick (unverified)"
		if failed {
			if errStr != "" {
				summary = fmt.Sprintf("auto apply failed: %s (applied=%d, failed=%d)", SanitizeText(errStr), snap.AutoApplyApplied, snap.AutoApplyFailed)
			} else {
				summary = fmt.Sprintf("auto apply partial failure: applied=%d, failed=%d/%d", snap.AutoApplyApplied, snap.AutoApplyFailed, snap.AutoApplyEligible)
			}
		} else if resolvedOK {
			if snap.AutoApplyApplied > 0 {
				summary = "auto priority apply succeeded"
			} else {
				summary = "auto apply health verified (upstream probe ok)"
			}
		}
		candidates = append(candidates, evaluatedCandidate{
			eventType:  EventAutoApplyFailure,
			entityKey:  autoApplyEntityKey,
			entityName: "后台自动调权调度器",
			active:     failed,
			resolvedOK: resolvedOK,
			severity:   sev,
			summary:    summary,
			details: map[string]any{
				"run_id":          snap.AutoApplyRunID,
				"http_status":     snap.AutoApplyHTTPStatus,
				"eligible":        snap.AutoApplyEligible,
				"applied":         snap.AutoApplyApplied,
				"failed":          snap.AutoApplyFailed,
				"health_verified": snap.AutoApplyHealthVerified,
			},
		})
	} else if strings.EqualFold(snap.Trigger, "health_inspect") {
		errStr := strings.TrimSpace(snap.AutoApplyError)
		if strings.EqualFold(snap.Mode, "auto") && errStr == "admin_credential_required" {
			evaluatedTypes[EventAutoApplyFailure] = true
			candidates = append(candidates, evaluatedCandidate{
				eventType:  EventAutoApplyFailure,
				entityKey:  autoApplyEntityKey,
				entityName: "后台自动调权调度器",
				active:     true,
				resolvedOK: false,
				severity:   SeverityCritical,
				summary:    "auto apply failed: admin_credential_required (missing Sub2API admin API key)",
				details: map[string]any{
					"trigger": "health_inspect",
					"mode":    "auto",
					"error":   "admin_credential_required",
				},
			})
		} else if errStr == "" {
			// Switched to dry_run or scoring disabled -> silently converge any stale firing auto_apply_failure.
			evaluatedTypes[EventAutoApplyFailure] = true
			candidates = append(candidates, evaluatedCandidate{
				eventType:   EventAutoApplyFailure,
				entityKey:   autoApplyEntityKey,
				entityName:  "后台自动调权调度器",
				silentClose: true,
				summary:     "auto_apply_failure silently converged (health_inspect mode)",
			})
		}
	}

	return candidates, evaluatedTypes
}

func filterEventsForChannel(events []AlertEventItem, ch Channel) []AlertEventItem {
	allowed := make(map[string]bool, len(ch.Events))
	for _, ev := range ch.Events {
		allowed[ev] = true
	}
	minRank := SeverityRank(ch.MinSeverity)
	out := make([]AlertEventItem, 0, len(events))
	for _, ev := range events {
		if len(allowed) > 0 && !allowed[ev.EventType] {
			continue
		}
		// Recovery notifications always pass min_severity filter if the channel subscribes to the event type.
		if ev.Action != ActionResolved && SeverityRank(ev.Severity) < minRank {
			continue
		}
		if ch.RouteScope.matches(ev) {
			out = append(out, ev)
		}
	}
	return out
}

func buildAlertBatch(events []AlertEventItem, now time.Time) AlertBatch {
	sorted := make([]AlertEventItem, len(events))
	copy(sorted, events)

	// Deterministic sort: firing before resolved -> severity desc -> event_type asc -> entity_key asc.
	sort.Slice(sorted, func(i, j int) bool {
		ai := actionOrder(sorted[i].Action)
		aj := actionOrder(sorted[j].Action)
		if ai != aj {
			return ai < aj
		}
		si := SeverityRank(sorted[i].Severity)
		sj := SeverityRank(sorted[j].Severity)
		if si != sj {
			return si > sj
		}
		if sorted[i].EventType != sorted[j].EventType {
			return sorted[i].EventType < sorted[j].EventType
		}
		return sorted[i].EntityKey < sorted[j].EntityKey
	})

	firingCount := 0
	resolvedCount := 0
	highestSev := SeverityInfo
	countsByType := make(map[string]int)

	for _, ev := range sorted {
		countsByType[ev.EventType]++
		if ev.Action == ActionResolved {
			resolvedCount++
		} else {
			firingCount++
		}
		if SeverityRank(ev.Severity) > SeverityRank(highestSev) {
			highestSev = ev.Severity
		}
	}

	kind := ActionFiring
	switch {
	case firingCount > 0 && resolvedCount > 0:
		kind = ActionMixed
	case firingCount == 0 && resolvedCount > 0:
		kind = ActionResolved
	}

	overflow := 0
	visible := sorted
	if len(sorted) > MaxBatchEvents {
		overflow = len(sorted) - MaxBatchEvents
		visible = sorted[:MaxBatchEvents]
	}

	title := buildBatchTitle(kind, highestSev, sorted, firingCount, resolvedCount, countsByType)

	return AlertBatch{
		DeliveryID:      generateDeliveryID(now),
		CreatedAt:       now.UTC(),
		BatchKind:       kind,
		HighestSeverity: highestSev,
		Title:           title,
		TotalEvents:     len(sorted),
		OverflowCount:   overflow,
		Events:          visible,
		CountsByType:    countsByType,
	}
}

func buildBatchTitle(kind, highestSev string, sorted []AlertEventItem, firingCount, resolvedCount int, countsByType map[string]int) string {
	sevTag := strings.ToUpper(highestSev)
	switch kind {
	case ActionResolved:
		if len(sorted) == 1 {
			ev := sorted[0]
			return fmt.Sprintf("[Sub2API 恢复] %s 已恢复 — %s", EventDisplayName(ev.EventType), nonEmpty(ev.EntityName, ev.EntityKey))
		}
		return fmt.Sprintf("[Sub2API 恢复] %d 项异常已恢复正常", resolvedCount)
	case ActionMixed:
		return fmt.Sprintf("[Sub2API 告警][%s] %d 项异常触发 / %d 项已恢复", sevTag, firingCount, resolvedCount)
	default:
		if len(sorted) == 1 {
			ev := sorted[0]
			return fmt.Sprintf("[Sub2API 告警][%s] %s — %s", sevTag, EventDisplayName(ev.EventType), nonEmpty(ev.EntityName, ev.EntityKey))
		}
		types := make([]string, 0, len(countsByType))
		for t := range countsByType {
			types = append(types, t)
		}
		sort.Strings(types)
		parts := make([]string, 0, len(types))
		for _, t := range types {
			parts = append(parts, fmt.Sprintf("%s×%d", EventDisplayName(t), countsByType[t]))
		}
		return fmt.Sprintf("[Sub2API 告警][%s] 发现 %d 项异常（%s）", sevTag, firingCount, strings.Join(parts, ", "))
	}
}

func buildSuppressedHistoryEntry(item AlertEventItem, status, code, msg string, now time.Time) HistoryEntry {
	batch := buildAlertBatch([]AlertEventItem{item}, now)
	entry := buildBaseHistoryEntry(Channel{Name: "策略防风暴"}, batch, now)
	entry.Status = status
	entry.ErrorCode = code
	entry.ErrorMessage = msg
	return entry
}

func effectiveNotifiedSeverity(st EntityAlertState) string {
	if st.MaxNotifiedSeverity != "" {
		return st.MaxNotifiedSeverity
	}
	if st.NotifiedInEpisode {
		return st.Severity
	}
	return ""
}

func cloneDetails(m map[string]any) map[string]any {
	if len(m) == 0 {
		return map[string]any{}
	}
	cp := make(map[string]any, len(m)+1)
	for k, v := range m {
		cp[k] = v
	}
	return cp
}

func actionOrder(action string) int {
	switch action {
	case ActionFiring:
		return 0
	case ActionResolved:
		return 1
	default:
		return 2
	}
}

func countRecentHours(timestamps []time.Time, now time.Time) int {
	cutoff := now.UTC().Add(-time.Hour)
	n := 0
	for _, ts := range timestamps {
		if ts.After(cutoff) {
			n++
		}
	}
	return n
}

func formatAccountGroupLabel(groupNames []string, groupIDs []int64, platform string) string {
	for _, name := range groupNames {
		if trimmed := strings.TrimSpace(name); trimmed != "" {
			return trimmed
		}
	}
	if len(groupIDs) > 0 {
		return fmt.Sprintf("分组 #%d", groupIDs[0])
	}
	if p := strings.TrimSpace(platform); p != "" {
		return "平台:" + p
	}
	return ""
}

func nonEmpty(v, fallback string) string {
	if strings.TrimSpace(v) != "" {
		return strings.TrimSpace(v)
	}
	return fallback
}

func generateChannelID() string {
	buf := make([]byte, 6)
	_, _ = rand.Read(buf)
	return "ch_" + hex.EncodeToString(buf)
}

func generateDeliveryID(now time.Time) string {
	buf := make([]byte, 4)
	_, _ = rand.Read(buf)
	return fmt.Sprintf("dlv-%s-%s", now.UTC().Format("20060102T150405Z"), hex.EncodeToString(buf))
}
