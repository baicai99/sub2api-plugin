package alerting

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// DeliveryOutcome is emitted after a synchronous or asynchronous delivery completes.
type DeliveryOutcome struct {
	Entry      HistoryEntry
	ChannelID  string
	SSRFBlock  bool
	HTTPStatus int
	LatencyMs  int64
}

// Dispatcher executes bounded non-blocking async webhook delivery (cap=256, 2 workers)
// and synchronous zero-retry test delivery with SSRF/redirect/4KiB/sanitization protection.
type Dispatcher struct {
	store      *Store
	ssrfGuard  *SSRFGuard
	httpClient *http.Client
	logger     *slog.Logger

	jobs          chan DispatchJob
	retryBackoffs []time.Duration // default [1s, 3s]; overridable in tests
	nowFunc       func() time.Time
	onDelivered   func(DispatchJob, HistoryEntry)
	onDeliveredMu sync.RWMutex

	mu                sync.Mutex
	started           bool
	closing           bool
	closed            bool
	drainCtx          context.Context
	drainStop         context.CancelFunc
	wg                sync.WaitGroup
	inFlight          atomic.Int64
	queueDroppedTotal atomic.Int64

	idleMu  sync.Mutex
	pending int64
	idleCh  chan struct{}
}

// NewDispatcher constructs a bounded Dispatcher with cap=256 and 2 workers.
func NewDispatcher(store *Store, guard *SSRFGuard, logger *slog.Logger) *Dispatcher {
	if logger == nil {
		logger = slog.Default()
	}
	if guard == nil {
		guard, _ = NewSSRFGuard(SSRFConfig{Logger: logger})
	}
	drainCtx, drainStop := context.WithCancel(context.Background())
	return &Dispatcher{
		store:         store,
		ssrfGuard:     guard,
		httpClient:    guard.NewHTTPClient(DefaultDeliveryTimeout),
		logger:        logger,
		jobs:          make(chan DispatchJob, DispatchQueueCap),
		retryBackoffs: []time.Duration{1 * time.Second, 3 * time.Second},
		nowFunc:       func() time.Time { return time.Now().UTC() },
		drainCtx:      drainCtx,
		drainStop:     drainStop,
	}
}

// SetOnDelivered registers a callback invoked after each delivery outcome is recorded.
func (d *Dispatcher) SetOnDelivered(fn func(DispatchJob, HistoryEntry)) {
	d.onDeliveredMu.Lock()
	d.onDelivered = fn
	d.onDeliveredMu.Unlock()
}

func (d *Dispatcher) notifyDelivered(job DispatchJob, entry HistoryEntry) {
	d.onDeliveredMu.RLock()
	fn := d.onDelivered
	d.onDeliveredMu.RUnlock()
	if fn != nil {
		fn(job, entry)
	}
}

// QueueDroppedTotal returns the cumulative number of jobs dropped due to a full queue.
func (d *Dispatcher) QueueDroppedTotal() int64 {
	if d == nil {
		return 0
	}
	return d.queueDroppedTotal.Load()
}

// ResetQueueDropped zeroes the dropped-job counter (called on plugin purge/uninstall).
func (d *Dispatcher) ResetQueueDropped() {
	if d == nil {
		return
	}
	d.queueDroppedTotal.Store(0)
}

func (d *Dispatcher) addPending(delta int64) {
	d.idleMu.Lock()
	if d.pending == 0 && delta > 0 {
		d.idleCh = make(chan struct{})
	}
	d.pending += delta
	if d.pending <= 0 {
		d.pending = 0
		if d.idleCh != nil {
			select {
			case <-d.idleCh:
			default:
				close(d.idleCh)
			}
		}
	}
	d.idleMu.Unlock()
}

func (d *Dispatcher) markJobDone() {
	d.addPending(-1)
}

// WaitIdle blocks until all queued and in-flight jobs finish delivery AND their
// onDelivered callbacks return, or until timeout expires.
func (d *Dispatcher) WaitIdle(timeout time.Duration) bool {
	if d == nil {
		return true
	}
	d.idleMu.Lock()
	if d.pending == 0 {
		d.idleMu.Unlock()
		return true
	}
	ch := d.idleCh
	d.idleMu.Unlock()

	if timeout <= 0 {
		<-ch
		return true
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-ch:
		return true
	case <-timer.C:
		return false
	}
}

func (d *Dispatcher) SSRFGuard() *SSRFGuard {
	if d == nil {
		return nil
	}
	return d.ssrfGuard
}

func (d *Dispatcher) QueueDepth() int {
	if d == nil {
		return 0
	}
	return len(d.jobs)
}

func (d *Dispatcher) QueueCapacity() int {
	return DispatchQueueCap
}

// Start launches the 2 fixed worker goroutines. Idempotent.
func (d *Dispatcher) Start() {
	if d == nil {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.started || d.closed {
		return
	}
	d.started = true
	for i := 0; i < DispatcherWorkers; i++ {
		d.wg.Add(1)
		go d.worker()
	}
}

// PurgePending drains queued unstarted jobs without closing the channel and
// returns the discarded jobs so the engine can release inflight tracking and quota.
// Strictly lock-free of Engine.mu and Dispatcher.mu.
func (d *Dispatcher) PurgePending() []DispatchJob {
	if d == nil {
		return nil
	}
	var drained []DispatchJob
	for {
		select {
		case job, ok := <-d.jobs:
			if !ok {
				return drained
			}
			d.markJobDone()
			drained = append(drained, job)
		default:
			return drained
		}
	}
}

// Enqueue attempts a non-blocking send to the bounded queue.
// Returns false immediately when shutting down (without writing QUEUE_FULL) or when queue is full.
func (d *Dispatcher) Enqueue(job DispatchJob) bool {
	if d == nil {
		return false
	}
	d.mu.Lock()
	if d.closing || d.closed {
		d.mu.Unlock()
		return false
	}
	// Increment pending BEFORE sending so a worker cannot decrement before we increment.
	d.addPending(1)
	// Hold lock only around the non-blocking select so Shutdown() cannot close d.jobs concurrently.
	select {
	case d.jobs <- job:
		d.mu.Unlock()
		return true
	default:
		d.mu.Unlock()
		d.markJobDone()
		d.queueDroppedTotal.Add(1)
		d.recordQueueFull(job)
		return false
	}
}

func (d *Dispatcher) recordQueueFull(job DispatchJob) {
	entry := buildBaseHistoryEntry(job.Channel, job.Batch, d.nowFunc())
	entry.Status = StatusSuppressedQueueFull
	entry.ErrorCode = "QUEUE_FULL"
	entry.ErrorMessage = "alert dispatch queue full (cap=256); dropped to protect host"
	if d.store != nil {
		if err := d.store.AppendHistoryIfGen(job.PurgeGen, entry); err != nil {
			d.logger.Warn("failed to append queue-full alert history", "error", err)
		}
	}
	d.logger.Warn("alert dispatch queue full; dropped batch",
		"delivery_id", job.Batch.DeliveryID,
		"channel_id", job.Channel.ID,
		"channel_type", job.Channel.Type,
	)
}

// Shutdown stops accepting new jobs, closes the queue, and waits up to timeout for workers to drain.
func (d *Dispatcher) Shutdown(timeout time.Duration) {
	if d == nil {
		return
	}
	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		return
	}
	wasStarted := d.started
	d.closing = true
	d.closed = true
	close(d.jobs)
	d.mu.Unlock()

	if !wasStarted {
		d.drainStop()
		return
	}

	done := make(chan struct{})
	go func() {
		d.wg.Wait()
		close(done)
	}()

	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()

	select {
	case <-done:
		d.drainStop()
	case <-timer.C:
		d.logger.Warn("alert dispatcher drain timed out; canceling in-flight deliveries", "timeout", timeout)
		d.drainStop()
		<-done
	}
}

func (d *Dispatcher) worker() {
	defer d.wg.Done()
	for job := range d.jobs {
		d.processJob(job)
	}
}

func (d *Dispatcher) processJob(job DispatchJob) {
	defer d.markJobDone()
	if d.drainCtx.Err() != nil {
		return
	}
	if d.store != nil && d.store.PurgeGen() != job.PurgeGen {
		return
	}
	d.inFlight.Add(1)
	entry := d.deliverWithRetries(d.drainCtx, job.Channel, job.Batch, len(d.retryBackoffs))
	d.inFlight.Add(-1)
	if d.store != nil {
		if err := d.store.AppendHistoryIfGen(job.PurgeGen, entry); err != nil {
			d.logger.Warn("failed to persist alert history entry", "delivery_id", entry.DeliveryID, "error", err)
		}
		if d.store.PurgeGen() == job.PurgeGen {
			d.notifyDelivered(job, entry)
		}
	} else {
		d.notifyDelivered(job, entry)
	}
}

// SendSync performs a single synchronous delivery with strictly 0 retries (used by /channels/{id}/test).
func (d *Dispatcher) SendSync(ctx context.Context, ch Channel, batch AlertBatch) DeliveryOutcome {
	var gen uint64
	if d.store != nil {
		gen = d.store.PurgeGen()
	}
	return d.SendSyncWithGen(ctx, ch, batch, gen)
}

// SendSyncWithGen executes a synchronous 0-retry delivery guarded by a caller-captured purge generation.
func (d *Dispatcher) SendSyncWithGen(ctx context.Context, ch Channel, batch AlertBatch, gen uint64) DeliveryOutcome {
	reqCtx, cancel := context.WithTimeout(ctx, DefaultDeliveryTimeout)
	defer cancel()

	entry := d.deliverWithRetries(reqCtx, ch, batch, 0)
	syncJob := DispatchJob{
		Channel:  ch,
		Batch:    batch,
		PurgeGen: gen,
	}
	if d.store != nil {
		if err := d.store.AppendHistoryIfGen(gen, entry); err != nil {
			d.logger.Warn("failed to persist test alert history entry", "delivery_id", entry.DeliveryID, "error", err)
		}
		if d.store.PurgeGen() == gen {
			d.notifyDelivered(syncJob, entry)
		}
	} else {
		d.notifyDelivered(syncJob, entry)
	}
	return DeliveryOutcome{
		Entry:      entry,
		ChannelID:  ch.ID,
		SSRFBlock:  entry.Status == StatusBlockedSSRF,
		HTTPStatus: entry.HTTPStatus,
		LatencyMs:  entry.LatencyMs,
	}
}

func (d *Dispatcher) deliverWithRetries(ctx context.Context, ch Channel, batch AlertBatch, maxRetries int) HistoryEntry {
	entry := buildBaseHistoryEntry(ch, batch, d.nowFunc())
	secrets := ChannelSecrets(ch)

	// Re-validate target URL statically before attempting network I/O.
	targetToCheck := ch.WebhookURL
	if ch.Type == ChannelTypeTelegram {
		targetToCheck = strings.TrimSpace(ch.APIBaseURL)
		if targetToCheck == "" {
			targetToCheck = defaultTelegramAPIBase
		}
	}
	if _, err := d.ssrfGuard.ValidateWebhookURL(targetToCheck); err != nil {
		entry.Attempts = 1
		if errors.Is(err, ErrSSRFBlocked) || errors.Is(err, ErrRedirectBlocked) {
			entry.Status = StatusBlockedSSRF
			entry.ErrorCode = "SSRF_BLOCKED"
		} else {
			entry.Status = StatusFailed
			entry.ErrorCode = "INVALID_URL"
		}
		entry.ErrorMessage = SanitizeError(err, secrets...)
		return entry
	}

	totalAttempts := 1 + maxRetries
	var lastHTTP int
	var lastLatency int64
	var lastExcerpt string
	var lastErrMsg string
	var lastErrCode string
	var lastStatus = StatusFailed

	for attempt := 1; attempt <= totalAttempts; attempt++ {
		entry.Attempts = attempt
		attemptStart := time.Now()
		now := d.nowFunc()

		req, err := BuildChannelRequest(ctx, ch, batch, now)
		if err != nil {
			lastLatency = time.Since(attemptStart).Milliseconds()
			lastStatus = StatusFailed
			lastErrCode = "REQUEST_BUILD_FAILED"
			lastErrMsg = SanitizeError(err, secrets...)
			break
		}

		resp, doErr := d.httpClient.Do(req)
		lastLatency = time.Since(attemptStart).Milliseconds()

		if doErr != nil {
			if errors.Is(doErr, ErrSSRFBlocked) || errors.Is(doErr, ErrRedirectBlocked) {
				lastStatus = StatusBlockedSSRF
				lastErrCode = "SSRF_BLOCKED"
				if errors.Is(doErr, ErrRedirectBlocked) {
					lastErrMsg = "HTTP redirect blocked by SSRF policy"
				} else {
					lastErrMsg = SanitizeError(doErr, secrets...)
				}
				break // Never retry SSRF/redirect blocks
			}
			lastStatus = StatusFailed
			lastErrCode = "NETWORK_ERROR"
			lastErrMsg = SanitizeError(doErr, secrets...)
			if errors.Is(doErr, context.Canceled) || ctx.Err() == context.Canceled {
				break
			}
			// Retry network/timeout errors if retries remain.
			if attempt < totalAttempts && d.sleepBackoff(ctx, attempt-1) {
				continue
			}
			break
		}

		bodyBytes := ReadBoundedResponse(resp.Body)
		lastHTTP = resp.StatusCode
		lastExcerpt = TruncateUTF8(SanitizeText(string(bodyBytes), secrets...), MaxResponseExcerptBytes)

		check := VerifyChannelResponse(ch.Type, resp.StatusCode, bodyBytes)
		if check.Success {
			entry.Status = StatusSent
			entry.HTTPStatus = lastHTTP
			entry.LatencyMs = lastLatency
			entry.ResponseExcerpt = lastExcerpt
			entry.ErrorCode = ""
			entry.ErrorMessage = ""
			return entry
		}

		lastStatus = StatusFailed
		lastErrCode = "DELIVERY_REJECTED"
		lastErrMsg = TruncateUTF8(SanitizeText(check.ErrorMsg, secrets...), MaxHistoryErrorBytes)

		if !check.Retryable || attempt >= totalAttempts {
			break
		}
		if !d.sleepBackoff(ctx, attempt-1) {
			break
		}
	}

	entry.Status = lastStatus
	entry.HTTPStatus = lastHTTP
	entry.LatencyMs = lastLatency
	entry.ErrorCode = lastErrCode
	entry.ErrorMessage = lastErrMsg
	entry.ResponseExcerpt = lastExcerpt
	return entry
}

func (d *Dispatcher) sleepBackoff(ctx context.Context, idx int) bool {
	delay := time.Second
	if idx >= 0 && idx < len(d.retryBackoffs) {
		delay = d.retryBackoffs[idx]
	} else if len(d.retryBackoffs) > 0 {
		delay = d.retryBackoffs[len(d.retryBackoffs)-1]
	}
	if delay <= 0 {
		return ctx.Err() == nil
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func buildBaseHistoryEntry(ch Channel, batch AlertBatch, now time.Time) HistoryEntry {
	eventTypesSet := make(map[string]struct{}, len(batch.Events))
	eventTypes := make([]string, 0, len(batch.Events))
	entityKeys := make([]string, 0, len(batch.Events))
	entities := make([]HistoryEntitySnapshot, 0, MaxHistoryEntitiesStored)
	primaryEvent := ""

	for _, ev := range batch.Events {
		if primaryEvent == "" {
			primaryEvent = ev.EventType
		}
		if _, ok := eventTypesSet[ev.EventType]; !ok {
			eventTypesSet[ev.EventType] = struct{}{}
			eventTypes = append(eventTypes, ev.EventType)
		}
		if ev.EntityKey != "" {
			entityKeys = append(entityKeys, ev.EntityKey)
		}
		if len(entities) < MaxHistoryEntitiesStored {
			id, key, model, planID := parseHistoryIdentity(ev.EntityKey)
			if m, ok := ev.Details["model"].(string); ok && m != "" && IsModelHealthDomainEventType(ev.EventType) {
				model = SanitizeModelName(m)
			}
			entities = append(entities, HistoryEntitySnapshot{AccountID: id, Model: model, PlanID: planID, GroupKey: key, EventType: ev.EventType, Metrics: historyMetrics(ev),
				EntityKey:  ev.EntityKey,
				EntityName: ev.EntityName,
				Platform:   ev.Platform,
				GroupLabel: ev.GroupLabel,
				Severity:   ev.Severity,
				Summary:    TruncateUTF8(SanitizeText(ev.Summary), 200),
			})
		}
	}
	sort.Strings(eventTypes)
	if primaryEvent == "" && batch.BatchKind == ActionTest {
		primaryEvent = EventTestAlert
		eventTypes = []string{EventTestAlert}
	}

	ts := batch.CreatedAt
	if ts.IsZero() {
		ts = now.UTC()
	}

	return HistoryEntry{RouteScopeSummary: ch.RouteScope.summary(),
		DeliveryID:          batch.DeliveryID,
		Timestamp:           ts.UTC(),
		EventType:           primaryEvent,
		EventTypes:          eventTypes,
		Action:              batch.BatchKind,
		Severity:            batch.HighestSeverity,
		ChannelID:           ch.ID,
		ChannelName:         ch.Name,
		ChannelType:         ch.Type,
		ChannelTargetMasked: ChannelTargetMasked(ch),
		EntityCount:         batch.TotalEvents,
		EntityKeys:          entityKeys,
		Entities:            entities,
		Title:               batch.Title,
	}
}
