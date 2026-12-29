package alerting

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestDispatcher_RetryPolicyTimeoutAndQueueFull(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	guard, err := NewSSRFGuard(SSRFConfig{
		AllowInsecureHTTP: true,
		AllowPrivateHosts: []string{"127.0.0.1"},
	})
	if err != nil {
		t.Fatalf("NewSSRFGuard: %v", err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	disp := NewDispatcher(store, guard, logger)
	disp.retryBackoffs = []time.Duration{5 * time.Millisecond, 10 * time.Millisecond}

	// 1. 500 -> retried 2x (3 total attempts), succeeds on 3rd; 1MiB body bounded to <=4KiB and redacted.
	var attempts500 atomic.Int32
	hugeSecret := "SUPER_SECRET_TOKEN_99999"
	srvRetry := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := attempts500.Add(1)
		if n < 3 {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte("temporary 500"))
			return
		}
		w.WriteHeader(http.StatusOK)
		// Write 1 MiB response containing secret to verify 4KiB cap & redaction.
		payload := "ok " + hugeSecret + " " + strings.Repeat("A", 1024*1024)
		_, _ = w.Write([]byte(payload))
	}))
	defer srvRetry.Close()

	chRetry := Channel{
		ID:         "ch_retry",
		Name:       "Retry Test",
		Type:       ChannelTypeWebhook,
		WebhookURL: srvRetry.URL + "/hook",
		Secret:     hugeSecret,
		AuthMode:   AuthModeHMAC,
	}
	batch := AlertBatch{
		DeliveryID:      "dlv-retry-1",
		CreatedAt:       time.Now().UTC(),
		BatchKind:       ActionFiring,
		HighestSeverity: SeverityCritical,
		Title:           "Retry Test",
		TotalEvents:     1,
		CountsByType:    map[string]int{EventAccountAuthDead: 1},
		Events:          []AlertEventItem{{EventType: EventAccountAuthDead, Action: ActionFiring, Severity: SeverityCritical, EntityKey: "account:1", Summary: "auth dead"}},
	}

	entry := disp.deliverWithRetries(context.Background(), chRetry, batch, 2)
	if entry.Status != StatusSent || entry.Attempts != 3 || attempts500.Load() != 3 {
		t.Fatalf("expected sent after 3 attempts, got status=%s attempts=%d hits=%d", entry.Status, entry.Attempts, attempts500.Load())
	}
	if len(entry.ResponseExcerpt) > MaxResponseExcerptBytes {
		t.Fatalf("response_excerpt exceeded %d bytes: got %d", MaxResponseExcerptBytes, len(entry.ResponseExcerpt))
	}
	if strings.Contains(entry.ResponseExcerpt, hugeSecret) {
		t.Fatalf("secret leaked in response_excerpt: %s", entry.ResponseExcerpt)
	}

	// 2. HTTP 400/401/403 -> strictly 0 retries (1 attempt total).
	for _, code := range []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden} {
		var hits atomic.Int32
		srv4xx := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			w.WriteHeader(code)
			_, _ = w.Write([]byte("rejected"))
		}))
		ch4xx := chRetry
		ch4xx.WebhookURL = srv4xx.URL + "/hook"
		res := disp.deliverWithRetries(context.Background(), ch4xx, batch, 2)
		srv4xx.Close()
		if res.Status != StatusFailed || res.Attempts != 1 || hits.Load() != 1 {
			t.Fatalf("HTTP %d must NOT retry: status=%s attempts=%d hits=%d", code, res.Status, res.Attempts, hits.Load())
		}
	}

	// 3. SSRF blocked -> strictly 0 retries.
	strictGuard, _ := NewSSRFGuard(SSRFConfig{})
	strictDisp := NewDispatcher(store, strictGuard, logger)
	strictDisp.retryBackoffs = []time.Duration{5 * time.Millisecond, 10 * time.Millisecond}
	ssrfCh := chRetry
	ssrfCh.WebhookURL = "https://169.254.169.254/latest/meta-data"
	ssrfRes := strictDisp.deliverWithRetries(context.Background(), ssrfCh, batch, 2)
	if ssrfRes.Status != StatusBlockedSSRF || ssrfRes.Attempts != 1 {
		t.Fatalf("SSRF block must not retry: status=%s attempts=%d", ssrfRes.Status, ssrfRes.Attempts)
	}

	// 4. Fill cap=256 bounded queue (workers not started) -> 257th Enqueue returns false non-blocking & writes suppressed_queue_full.
	dispFull := NewDispatcher(store, guard, logger)
	for i := 0; i < DispatchQueueCap; i++ {
		if !dispFull.Enqueue(DispatchJob{Channel: chRetry, Batch: batch}) {
			t.Fatalf("expected enqueue #%d to succeed before cap=%d", i, DispatchQueueCap)
		}
	}
	start := time.Now()
	ok := dispFull.Enqueue(DispatchJob{Channel: chRetry, Batch: batch})
	elapsed := time.Since(start)
	if ok {
		t.Fatalf("expected 257th Enqueue on full queue to return false")
	}
	if elapsed > 100*time.Millisecond {
		t.Fatalf("Enqueue blocked on full queue: elapsed=%v", elapsed)
	}
	if got := dispFull.QueueDroppedTotal(); got != 1 {
		t.Fatalf("expected QueueDroppedTotal()=1, got %d", got)
	}

	// PurgePending drains queued jobs, returns them, and releases WaitIdle cleanly.
	purged := dispFull.PurgePending()
	if len(purged) != DispatchQueueCap {
		t.Fatalf("expected PurgePending to return %d drained jobs, got %d", DispatchQueueCap, len(purged))
	}
	if !dispFull.WaitIdle(time.Second) {
		t.Fatalf("expected WaitIdle=true immediately after PurgePending")
	}
	if secondPurge := dispFull.PurgePending(); len(secondPurge) != 0 {
		t.Fatalf("expected second PurgePending to return 0 jobs, got %d", len(secondPurge))
	}

	// ResetQueueDropped zeroes QueueDroppedTotal cleanly (including nil safety).
	dispFull.ResetQueueDropped()
	if got := dispFull.QueueDroppedTotal(); got != 0 {
		t.Fatalf("expected QueueDroppedTotal()=0 after ResetQueueDropped, got %d", got)
	}
	var nilDisp *Dispatcher
	nilDisp.ResetQueueDropped()
	if got := nilDisp.PurgePending(); got != nil {
		t.Fatalf("expected nil Dispatcher.PurgePending() to return nil, got %v", got)
	}

	hist, err := store.ListHistory(HistoryFilter{Statuses: []string{StatusSuppressedQueueFull}})
	if err != nil {
		t.Fatalf("ListHistory: %v", err)
	}
	if hist.Total != 1 || hist.Entries[0].Status != StatusSuppressedQueueFull {
		t.Fatalf("expected 1 suppressed_queue_full entry, got total=%d", hist.Total)
	}

	// 5. WaitIdle blocks until both HTTP delivery AND onDelivered callback finish.
	var callbackDone atomic.Bool
	dispIdle := NewDispatcher(store, guard, logger)
	dispIdle.SetOnDelivered(func(job DispatchJob, entry HistoryEntry) {
		time.Sleep(30 * time.Millisecond)
		callbackDone.Store(true)
	})
	dispIdle.Start()
	defer dispIdle.Shutdown(3 * time.Second)

	srvOK := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srvOK.Close()

	chOK := chRetry
	chOK.WebhookURL = srvOK.URL + "/hook"
	if !dispIdle.Enqueue(DispatchJob{Channel: chOK, Batch: batch, PurgeGen: store.PurgeGen()}) {
		t.Fatal("Enqueue failed")
	}
	if !dispIdle.WaitIdle(3 * time.Second) {
		t.Fatal("WaitIdle timed out")
	}
	if !callbackDone.Load() {
		t.Fatal("WaitIdle returned before onDelivered callback completed")
	}
}
