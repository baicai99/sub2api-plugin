package telemetry

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type fakePGXRows struct {
	pgx.Rows
	remaining int
	err       error
	closed    atomic.Bool
	onClose   func()
}

func (r *fakePGXRows) Next() bool {
	if r.closed.Load() {
		return false
	}
	if r.remaining > 0 {
		r.remaining--
		return true
	}
	r.Close()
	return false
}

func (r *fakePGXRows) Err() error { return r.err }

func (r *fakePGXRows) Close() {
	if r.closed.CompareAndSwap(false, true) && r.onClose != nil {
		r.onClose()
	}
}

type fakePGXTx struct {
	pgx.Tx
	queryCount atomic.Int64
	commitErr  error
	closed     atomic.Bool
}

func (tx *fakePGXTx) Query(_ context.Context, _ string, _ ...any) (pgx.Rows, error) {
	tx.queryCount.Add(1)
	return &fakePGXRows{remaining: 1}, nil
}

func (tx *fakePGXTx) Commit(_ context.Context) error {
	if !tx.closed.CompareAndSwap(false, true) {
		return pgx.ErrTxClosed
	}
	return tx.commitErr
}

func (tx *fakePGXTx) Rollback(_ context.Context) error {
	if !tx.closed.CompareAndSwap(false, true) {
		return pgx.ErrTxClosed
	}
	return nil
}

func TestBulkhead_ComputeOLAPMaxSlots(t *testing.T) {
	cases := []struct {
		maxConns int32
		want     int
	}{
		{maxConns: -5, want: 4},
		{maxConns: 0, want: 4},
		{maxConns: 1, want: 1},
		{maxConns: 2, want: 1},
		{maxConns: 3, want: 1},
		{maxConns: 4, want: 1},
		{maxConns: 5, want: 2},
		{maxConns: 6, want: 2},
		{maxConns: 8, want: 3},
		{maxConns: 10, want: 4},
		{maxConns: 15, want: 6},
		{maxConns: 20, want: 8},
		{maxConns: 100, want: 40},
	}
	for _, tc := range cases {
		got := ComputeOLAPMaxSlots(tc.maxConns)
		if got != tc.want {
			t.Fatalf("ComputeOLAPMaxSlots(%d) = %d, want %d", tc.maxConns, got, tc.want)
		}
		if tc.maxConns >= 2 {
			rtReserve := int(tc.maxConns) - got
			minReserve := (int(tc.maxConns) + 1) / 2
			if rtReserve < minReserve {
				t.Fatalf("ComputeOLAPMaxSlots(%d) = %d leaves only %d realtime conns (< ceil(N/2)=%d)",
					tc.maxConns, got, rtReserve, minReserve)
			}
		}
	}
}

func TestPGClassContextDefaults(t *testing.T) {
	if got := PGClassFromContext(nil); got != PGClassRealTime {
		t.Fatalf("PGClassFromContext(nil) = %v, want PGClassRealTime", got)
	}
	if got := PGClassFromContext(context.Background()); got != PGClassRealTime {
		t.Fatalf("PGClassFromContext(bg) = %v, want PGClassRealTime", got)
	}
	olapCtx := WithPGClass(nil, PGClassOLAP)
	if got := PGClassFromContext(olapCtx); got != PGClassOLAP {
		t.Fatalf("PGClassFromContext(olap) = %v, want PGClassOLAP", got)
	}
	rtCtx := WithPGClass(olapCtx, PGClassRealTime)
	if got := PGClassFromContext(rtCtx); got != PGClassRealTime {
		t.Fatalf("PGClassFromContext(rt override) = %v, want PGClassRealTime", got)
	}
}

func TestBulkhead_OLAPSaturationZeroRealTimeStarvation(t *testing.T) {
	const (
		poolMax    = 10
		olapLaunch = 6
		rtLaunch   = 20
	)
	b := NewPGBulkhead(nil, poolMax)
	if b.OLAPMax() != 4 {
		t.Fatalf("expected olapMax=4 for MaxConns=10, got %d", b.OLAPMax())
	}

	// Simulate a bounded 10-connection pool to verify OLAP never consumes more than 4 pool slots
	// and RealTime queries always acquire connections with zero starvation.
	poolSem := make(chan struct{}, poolMax)
	var (
		poolAcquired  atomic.Int32
		olapActive    atomic.Int64
		maxOLAPActive atomic.Int64
		rtCompleted   atomic.Int64
		olapEnteredCh = make(chan struct{}, olapLaunch)
		releaseOLAPCh = make(chan struct{})
	)

	b.poolStatFn = func() (int32, int32) {
		return poolAcquired.Load(), poolMax
	}
	b.queryFn = func(ctx context.Context, sql string, _ ...any) (pgx.Rows, error) {
		select {
		case poolSem <- struct{}{}:
			poolAcquired.Add(1)
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		releasePool := func() {
			poolAcquired.Add(-1)
			<-poolSem
		}

		if sql == "OLAP_SLOW" {
			cur := olapActive.Add(1)
			for {
				prev := maxOLAPActive.Load()
				if cur <= prev || maxOLAPActive.CompareAndSwap(prev, cur) {
					break
				}
			}
			olapEnteredCh <- struct{}{}
			// Keep the connection/slot held until released (simulating slow streaming OLAP scan).
			<-releaseOLAPCh
			return &fakePGXRows{
				remaining: 1,
				onClose: func() {
					olapActive.Add(-1)
					releasePool()
				},
			}, nil
		}

		// RealTime fast query
		time.Sleep(5 * time.Millisecond)
		return &fakePGXRows{
			remaining: 1,
			onClose:   releasePool,
		}, nil
	}
	b.queryRowScanFn = func(ctx context.Context, _ string, _ []any, _ ...any) error {
		select {
		case poolSem <- struct{}{}:
			poolAcquired.Add(1)
			defer func() {
				poolAcquired.Add(-1)
				<-poolSem
			}()
		case <-ctx.Done():
			return ctx.Err()
		}
		time.Sleep(5 * time.Millisecond)
		return nil
	}

	var olapWG sync.WaitGroup
	olapErrs := make(chan error, olapLaunch)
	for i := 0; i < olapLaunch; i++ {
		olapWG.Add(1)
		go func(idx int) {
			defer olapWG.Done()
			ctx, cancel := context.WithTimeout(WithPGClass(context.Background(), PGClassOLAP), 3*time.Second)
			defer cancel()
			rows, err := b.Query(ctx, "OLAP_SLOW")
			if err != nil {
				olapErrs <- err
				return
			}
			if idx%2 == 0 {
				// Exhaust rows via Next() == false, then redundant Close()
				for rows.Next() {
				}
				rows.Close()
			} else {
				// Early Close() without exhausting
				rows.Close()
				rows.Close()
			}
		}(i)
	}

	// Wait until all 4 OLAP slots are saturated (while 2 more OLAP goroutines wait on olapSem).
	for i := 0; i < 4; i++ {
		select {
		case <-olapEnteredCh:
		case <-time.After(2 * time.Second):
			t.Fatalf("timed out waiting for OLAP slot %d to saturate", i+1)
		}
	}
	// Give the remaining 2 OLAP goroutines a moment to block on olapSem.
	time.Sleep(25 * time.Millisecond)

	diag := b.Diagnostics(time.Now())
	if diag.OLAPInflight != 4 || diag.OLAPMax != 4 {
		t.Fatalf("expected OLAP saturated at 4/4, got %+v", diag)
	}
	if diag.PoolAcquired != 4 {
		t.Fatalf("expected only 4 pool conns held by saturated OLAP, got %d", diag.PoolAcquired)
	}

	// Now launch 20 concurrent RealTime queries with tight 500ms deadlines while OLAP stays completely blocked.
	var rtWG sync.WaitGroup
	rtErrs := make(chan error, rtLaunch)
	for i := 0; i < rtLaunch; i++ {
		rtWG.Add(1)
		go func(idx int) {
			defer rtWG.Done()
			ctx, cancel := context.WithTimeout(WithPGClass(context.Background(), PGClassRealTime), 500*time.Millisecond)
			defer cancel()
			if idx%2 == 0 {
				rows, err := b.Query(ctx, "RT_FAST")
				if err != nil {
					rtErrs <- err
					return
				}
				for rows.Next() {
				}
				rows.Close()
			} else {
				if err := b.QueryRowScan(ctx, "RT_ROW", nil); err != nil {
					rtErrs <- err
					return
				}
			}
			rtCompleted.Add(1)
		}(i)
	}
	rtWG.Wait()
	close(rtErrs)
	for err := range rtErrs {
		t.Fatalf("RealTime query starved/failed while OLAP was saturated: %v", err)
	}
	if rtCompleted.Load() != rtLaunch {
		t.Fatalf("expected %d RealTime queries completed, got %d", rtLaunch, rtCompleted.Load())
	}

	// Unblock OLAP queries and ensure all 6 complete cleanly and release all slots.
	close(releaseOLAPCh)
	olapWG.Wait()
	close(olapErrs)
	for err := range olapErrs {
		t.Fatalf("OLAP query failed unexpectedly: %v", err)
	}

	if gotMax := maxOLAPActive.Load(); gotMax > 4 {
		t.Fatalf("OLAP concurrency exceeded olapMax=4: peak=%d", gotMax)
	}
	finalDiag := b.Diagnostics(time.Now())
	if finalDiag.OLAPInflight != 0 || finalDiag.PoolAcquired != 0 {
		t.Fatalf("expected 0 inflight/acquired after completion, got %+v", finalDiag)
	}
	if finalDiag.Timeouts1h != 0 {
		t.Fatalf("expected 0 timeouts, got %d", finalDiag.Timeouts1h)
	}
}

func TestBulkhead_BeginReadOnlyTxSingleSlotAndNoNestedReacquire(t *testing.T) {
	// MaxConns=2 -> olapMax=1; if tx.Query tried to re-acquire olapSem, it would immediately deadlock!
	b := NewPGBulkhead(nil, 2)
	if b.OLAPMax() != 1 {
		t.Fatalf("expected olapMax=1 for MaxConns=2, got %d", b.OLAPMax())
	}

	var gotOpts pgx.TxOptions
	ftx := &fakePGXTx{}
	b.beginTxFn = func(_ context.Context, opts pgx.TxOptions) (pgx.Tx, error) {
		gotOpts = opts
		return ftx, nil
	}

	ctx, cancel := context.WithTimeout(WithPGClass(context.Background(), PGClassOLAP), time.Second)
	defer cancel()

	tx, err := b.BeginReadOnlyTx(ctx)
	if err != nil {
		t.Fatalf("BeginReadOnlyTx failed: %v", err)
	}
	if gotOpts.AccessMode != pgx.ReadOnly {
		t.Fatalf("expected pgx.ReadOnly access mode, got %v", gotOpts.AccessMode)
	}
	if b.Diagnostics(time.Now()).OLAPInflight != 1 {
		t.Fatalf("expected OLAPInflight=1 while tx active, got %d", b.Diagnostics(time.Now()).OLAPInflight)
	}

	// Execute a query inside the tx using the same OLAP ctx: must NOT deadlock.
	rows, err := tx.Query(ctx, "SELECT 1")
	if err != nil {
		t.Fatalf("tx.Query inside OLAP tx failed: %v", err)
	}
	for rows.Next() {
	}
	rows.Close()
	if ftx.queryCount.Load() != 1 {
		t.Fatalf("expected 1 query executed inside tx, got %d", ftx.queryCount.Load())
	}

	// Commit + deferred Rollback must release the slot exactly once.
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("tx.Commit failed: %v", err)
	}
	_ = tx.Rollback(ctx)

	if b.Diagnostics(time.Now()).OLAPInflight != 0 {
		t.Fatalf("expected OLAPInflight=0 after Commit+Rollback, got %d", b.Diagnostics(time.Now()).OLAPInflight)
	}
}

func TestBulkhead_Timeouts1hRingBufferAndErrorClassification(t *testing.T) {
	var mu sync.Mutex
	curTime := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	getNow := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return curTime
	}
	advance := func(d time.Duration) {
		mu.Lock()
		curTime = curTime.Add(d)
		mu.Unlock()
	}

	b := NewPGBulkhead(nil, 10)
	b.nowFunc = getNow

	// 1. Direct timeout errors are counted; non-timeout errors are ignored.
	b.RecordError(context.DeadlineExceeded)
	b.RecordError(&pgconn.PgError{Code: "57014", Message: "canceling statement due to statement timeout"})
	b.RecordError(context.Canceled)
	b.RecordError(&pgconn.PgError{Code: "42703", Message: "undefined column"})
	b.RecordError(errors.New("generic network error"))

	if got := b.Diagnostics(getNow()).Timeouts1h; got != 2 {
		t.Fatalf("expected Timeouts1h=2 at t=0, got %d", got)
	}

	// 2. Streaming rows.Err() with SQLSTATE 57014 is recorded exactly once across Next()==false + Close().
	b.queryFn = func(_ context.Context, _ string, _ ...any) (pgx.Rows, error) {
		return &fakePGXRows{
			remaining: 0,
			err:       &pgconn.PgError{Code: "57014"},
		}, nil
	}
	advance(30 * time.Minute)
	rows, err := b.Query(WithPGClass(context.Background(), PGClassOLAP), "SELECT slow")
	if err != nil {
		t.Fatalf("Query failed: %v", err)
	}
	for rows.Next() {
	}
	rows.Close()
	if got := b.Diagnostics(getNow()).Timeouts1h; got != 3 {
		t.Fatalf("expected Timeouts1h=3 at t=30m, got %d", got)
	}

	// 3. Advance 30 more minutes (t=60m): t=0 bucket (2 timeouts) expires, leaving only t=30m bucket (1 timeout).
	advance(30 * time.Minute)
	if got := b.Diagnostics(getNow()).Timeouts1h; got != 1 {
		t.Fatalf("expected Timeouts1h=1 at t=60m after t=0 expiry, got %d", got)
	}

	// 4. Advance 30 more minutes (t=90m): all previous timeouts expired.
	advance(30 * time.Minute)
	if got := b.Diagnostics(getNow()).Timeouts1h; got != 0 {
		t.Fatalf("expected Timeouts1h=0 at t=90m, got %d", got)
	}
}

type panickingPGXRows struct {
	pgx.Rows
}

func (r *panickingPGXRows) Close() {
	panic("simulated rows.Close panic")
}

type panickingPGXTx struct {
	pgx.Tx
	panicOnCommit   bool
	panicOnRollback bool
}

func (tx *panickingPGXTx) Commit(_ context.Context) error {
	if tx.panicOnCommit {
		panic("simulated tx.Commit panic")
	}
	return nil
}

func (tx *panickingPGXTx) Rollback(_ context.Context) error {
	if tx.panicOnRollback {
		panic("simulated tx.Rollback panic")
	}
	return nil
}

func TestBulkhead_PanicRecoveryReleasesOLAPSlot(t *testing.T) {
	// MaxConns=2 => olapMax=1: any leaked OLAP slot will immediately block follow-up OLAP calls!
	b := NewPGBulkhead(nil, 2)
	if b.OLAPMax() != 1 {
		t.Fatalf("expected olapMax=1 for MaxConns=2, got %d", b.OLAPMax())
	}

	expectRecoveredPanic := func(t *testing.T, name string, fn func()) {
		t.Helper()
		var recovered any
		func() {
			defer func() {
				recovered = recover()
			}()
			fn()
		}()
		if recovered == nil {
			t.Fatalf("%s: expected panic, got none", name)
		}
		if inflight := b.Diagnostics(time.Now()).OLAPInflight; inflight != 0 {
			t.Fatalf("%s: OLAPInflight leaked after panic: got %d, want 0", name, inflight)
		}
		// Verify the single OLAP slot is genuinely usable again without blocking.
		b.queryRowScanFn = func(_ context.Context, _ string, _ []any, _ ...any) error { return nil }
		ctx, cancel := context.WithTimeout(WithPGClass(context.Background(), PGClassOLAP), 200*time.Millisecond)
		defer cancel()
		if err := b.QueryRowScan(ctx, "SELECT 1", nil); err != nil {
			t.Fatalf("%s: follow-up OLAP query failed (slot leaked): %v", name, err)
		}
	}

	olapCtx := WithPGClass(context.Background(), PGClassOLAP)

	// 1. Panic inside Query (queryFn)
	b.queryFn = func(_ context.Context, _ string, _ ...any) (pgx.Rows, error) {
		panic("simulated pool.Query panic")
	}
	expectRecoveredPanic(t, "Query panic", func() {
		_, _ = b.Query(olapCtx, "SELECT 1")
	})

	// 2. Panic inside QueryRowScan (queryRowScanFn)
	b.queryRowScanFn = func(_ context.Context, _ string, _ []any, _ ...any) error {
		panic("simulated pool.QueryRow.Scan panic")
	}
	expectRecoveredPanic(t, "QueryRowScan panic", func() {
		_ = b.QueryRowScan(olapCtx, "SELECT 1", nil)
	})

	// 3. Panic inside BeginReadOnlyTx (beginTxFn)
	b.beginTxFn = func(_ context.Context, _ pgx.TxOptions) (pgx.Tx, error) {
		panic("simulated pool.BeginTx panic")
	}
	expectRecoveredPanic(t, "BeginReadOnlyTx panic", func() {
		_, _ = b.BeginReadOnlyTx(olapCtx)
	})

	// 4. Panic inside bulkheadRows.Close
	b.queryFn = func(_ context.Context, _ string, _ ...any) (pgx.Rows, error) {
		return &panickingPGXRows{}, nil
	}
	rows, err := b.Query(olapCtx, "SELECT 1")
	if err != nil {
		t.Fatalf("Query setup for rows.Close panic failed: %v", err)
	}
	if inflight := b.Diagnostics(time.Now()).OLAPInflight; inflight != 1 {
		t.Fatalf("expected OLAPInflight=1 before rows.Close, got %d", inflight)
	}
	expectRecoveredPanic(t, "bulkheadRows.Close panic", func() {
		rows.Close()
	})

	// 5. Panic inside bulkheadTx.Commit
	b.beginTxFn = func(_ context.Context, _ pgx.TxOptions) (pgx.Tx, error) {
		return &panickingPGXTx{panicOnCommit: true}, nil
	}
	tx1, err := b.BeginReadOnlyTx(olapCtx)
	if err != nil {
		t.Fatalf("BeginReadOnlyTx setup for Commit panic failed: %v", err)
	}
	if inflight := b.Diagnostics(time.Now()).OLAPInflight; inflight != 1 {
		t.Fatalf("expected OLAPInflight=1 before tx.Commit, got %d", inflight)
	}
	expectRecoveredPanic(t, "bulkheadTx.Commit panic", func() {
		_ = tx1.Commit(olapCtx)
	})

	// 6. Panic inside bulkheadTx.Rollback
	b.beginTxFn = func(_ context.Context, _ pgx.TxOptions) (pgx.Tx, error) {
		return &panickingPGXTx{panicOnRollback: true}, nil
	}
	tx2, err := b.BeginReadOnlyTx(olapCtx)
	if err != nil {
		t.Fatalf("BeginReadOnlyTx setup for Rollback panic failed: %v", err)
	}
	if inflight := b.Diagnostics(time.Now()).OLAPInflight; inflight != 1 {
		t.Fatalf("expected OLAPInflight=1 before tx.Rollback, got %d", inflight)
	}
	expectRecoveredPanic(t, "bulkheadTx.Rollback panic", func() {
		_ = tx2.Rollback(olapCtx)
	})
}

func TestBulkheadAcquireWithWaitNoSelfDeadlockAndBusy(t *testing.T) {
	b := NewPGBulkhead(nil, 1)
	b.queryFn = func(context.Context, string, ...any) (pgx.Rows, error) { return &fakePGXRows{}, nil }
	b.queryRowScanFn = func(context.Context, string, []any, ...any) error { return nil }
	b.beginTxFn = func(_ context.Context, opts pgx.TxOptions) (pgx.Tx, error) {
		if opts.AccessMode != pgx.ReadOnly {
			t.Fatal("expected read only")
		}
		return &fakePGXTx{}, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	held, release, err := b.Acquire(ctx, PGClassOLAP)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	rows, err := b.Query(held, "SELECT 1")
	if err != nil {
		t.Fatal(err)
	}
	rows.Close()
	if err = b.QueryRowScan(held, "SELECT 1", nil); err != nil {
		t.Fatal(err)
	}
	tx, err := b.BeginReadOnlyTx(held)
	if err != nil {
		t.Fatal(err)
	}
	if err = tx.Rollback(held); err != nil {
		t.Fatal(err)
	}
	_, done, err := b.Acquire(ctx, PGClassRealTime)
	if err != nil {
		t.Fatal(err)
	}
	done()
	if _, _, err = b.AcquireWithWait(ctx, PGClassOLAP, time.Millisecond); !errors.Is(err, ErrOLAPBulkheadBusy) {
		t.Fatalf("expected busy, got %v", err)
	}
	if d := b.Diagnostics(time.Now()); d.OLAPInflight != 1 || d.Timeouts1h != 0 {
		t.Fatalf("wrong diagnostics %+v", d)
	}
	release()
	release()
	if b.olapSlotHeld(held) {
		t.Fatal("released lease remained active")
	}
	_, done, err = b.AcquireWithWait(held, PGClassOLAP, 0)
	if err != nil {
		t.Fatal(err)
	}
	if b.olapInflight.Load() != 1 {
		t.Fatal("stale lease bypass")
	}
	done()
	cancel()
	if _, _, err = b.Acquire(ctx, PGClassOLAP); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
