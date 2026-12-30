package telemetry

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// PGClass identifies the read-only PostgreSQL bulkhead priority class for a query.
type PGClass uint8

const (
	// PGClassRealTime bypasses the OLAP semaphore so real-time scheduling and health ticks
	// always retain reserved pool capacity even under heavy OLAP/report load.
	PGClassRealTime PGClass = iota
	// PGClassOLAP acquires one leaf-level OLAP concurrency slot before hitting pgxpool.
	PGClassOLAP
)

type pgClassCtxKey struct{}

// WithPGClass attaches a PGClass tag to ctx without acquiring any lock or slot.
func WithPGClass(ctx context.Context, class PGClass) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, pgClassCtxKey{}, class)
}

// PGClassFromContext extracts the PGClass tag from ctx (defaults to PGClassRealTime).
func PGClassFromContext(ctx context.Context) PGClass {
	if ctx == nil {
		return PGClassRealTime
	}
	if class, ok := ctx.Value(pgClassCtxKey{}).(PGClass); ok {
		return class
	}
	return PGClassRealTime
}

// DBDiagnostics reports read-only pool saturation, OLAP bulkhead concurrency, and 1h timeouts.
type DBDiagnostics struct {
	PoolAcquired int32
	PoolMax      int32
	OLAPInflight int64
	OLAPMax      int
	Timeouts1h   int64
}

// ComputeOLAPMaxSlots computes the bounded OLAP concurrency cap for a given pgxpool MaxConns,
// guaranteeing at least ceil(MaxConns/2) connections remain reserved for PGClassRealTime
// (except MaxConns==1, where 1 shared slot avoids permanent OLAP starvation).
func ComputeOLAPMaxSlots(maxConns int32) int {
	n := int(maxConns)
	if n <= 0 {
		n = 10
	}
	if n == 1 {
		return 1
	}
	olap := (n * 4) / 10
	if olap < 1 {
		olap = 1
	}
	maxAllowed := n - (n+1)/2
	if olap > maxAllowed {
		olap = maxAllowed
	}
	return olap
}

type timeoutBucket struct {
	minuteEpoch int64
	count       int64
}

// PGBulkhead enforces leaf-level concurrency isolation between PGClassOLAP and PGClassRealTime
// queries against a shared read-only pgxpool and tracks 60-minute query timeouts.
type PGBulkhead struct {
	pool               *pgxpool.Pool
	configuredMaxConns int32
	olapMax            int
	olapSem            chan struct{}
	olapInflight       atomic.Int64

	timeoutMu      sync.Mutex
	timeoutBuckets [60]timeoutBucket
	nowFunc        func() time.Time

	// Optional test hooks for deterministic unit/race testing without a live PostgreSQL server.
	queryFn        func(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	queryRowScanFn func(ctx context.Context, sql string, args []any, dest ...any) error
	beginTxFn      func(ctx context.Context, opts pgx.TxOptions) (pgx.Tx, error)
	poolStatFn     func() (acquired int32, max int32)
}

// NewPGBulkhead creates a leaf-level PG bulkhead around pool sized for maxConns.
func NewPGBulkhead(pool *pgxpool.Pool, maxConns int32) *PGBulkhead {
	if maxConns <= 0 && pool != nil && pool.Config() != nil {
		maxConns = pool.Config().MaxConns
	}
	olapMax := ComputeOLAPMaxSlots(maxConns)
	return &PGBulkhead{
		pool:               pool,
		configuredMaxConns: maxConns,
		olapMax:            olapMax,
		olapSem:            make(chan struct{}, olapMax),
		nowFunc:            time.Now,
	}
}

// OLAPMax returns the maximum concurrent OLAP slots enforced by this bulkhead.
func (b *PGBulkhead) OLAPMax() int {
	if b == nil {
		return 0
	}
	return b.olapMax
}

func (b *PGBulkhead) now() time.Time {
	if b != nil && b.nowFunc != nil {
		return b.nowFunc()
	}
	return time.Now()
}

func (b *PGBulkhead) acquireOLAP(ctx context.Context) (func(), error) {
	if err := ctx.Err(); err != nil {
		b.RecordError(err)
		return nil, err
	}
	select {
	case b.olapSem <- struct{}{}:
		b.olapInflight.Add(1)
		var once sync.Once
		release := func() {
			once.Do(func() {
				b.olapInflight.Add(-1)
				<-b.olapSem
			})
		}
		return release, nil
	case <-ctx.Done():
		err := ctx.Err()
		b.RecordError(err)
		return nil, err
	}
}

// Query executes a read-only SQL query through the bulkhead.
// PGClassOLAP callers acquire 1 OLAP slot held until the returned rows finish or close.
// PGClassRealTime callers bypass the OLAP semaphore and hit the pool directly.
func (b *PGBulkhead) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if b == nil {
		return nil, errors.New("pg bulkhead is nil")
	}
	if ctx == nil {
		ctx = context.Background()
	}

	var release func()
	if PGClassFromContext(ctx) == PGClassOLAP && !b.olapSlotHeld(ctx) {
		var err error
		release, err = b.acquireOLAP(ctx)
		if err != nil {
			return nil, err
		}
	}
	transferred := false
	defer func() {
		if !transferred && release != nil {
			release()
		}
	}()

	var (
		rows pgx.Rows
		err  error
	)
	if b.queryFn != nil {
		rows, err = b.queryFn(ctx, sql, args...)
	} else if b.pool != nil {
		rows, err = b.pool.Query(ctx, sql, args...)
	} else {
		err = errors.New("pg bulkhead pool is nil")
	}
	if err != nil {
		b.RecordError(err)
		return nil, err
	}
	transferred = true
	return &bulkheadRows{
		Rows:     rows,
		bulkhead: b,
		release:  release,
	}, nil
}

// QueryRowScan executes a single-row read-only SQL query and scans into dest through the bulkhead.
func (b *PGBulkhead) QueryRowScan(ctx context.Context, sql string, args []any, dest ...any) error {
	if b == nil {
		return errors.New("pg bulkhead is nil")
	}
	if ctx == nil {
		ctx = context.Background()
	}

	if PGClassFromContext(ctx) == PGClassOLAP && !b.olapSlotHeld(ctx) {
		release, err := b.acquireOLAP(ctx)
		if err != nil {
			return err
		}
		defer release()
	}

	var err error
	if b.queryRowScanFn != nil {
		err = b.queryRowScanFn(ctx, sql, args, dest...)
	} else if b.pool != nil {
		err = b.pool.QueryRow(ctx, sql, args...).Scan(dest...)
	} else {
		err = errors.New("pg bulkhead pool is nil")
	}
	b.RecordError(err)
	return err
}

// BeginReadOnlyTx starts a read-only PostgreSQL transaction.
// For PGClassOLAP, a single OLAP slot is acquired once for the transaction lifetime and released on
// Commit or Rollback; individual statements inside the transaction never re-acquire a slot.
func (b *PGBulkhead) BeginReadOnlyTx(ctx context.Context) (pgx.Tx, error) {
	if b == nil {
		return nil, errors.New("pg bulkhead is nil")
	}
	if ctx == nil {
		ctx = context.Background()
	}

	var release func()
	if PGClassFromContext(ctx) == PGClassOLAP && !b.olapSlotHeld(ctx) {
		var err error
		release, err = b.acquireOLAP(ctx)
		if err != nil {
			return nil, err
		}
	}
	transferred := false
	defer func() {
		if !transferred && release != nil {
			release()
		}
	}()

	opts := pgx.TxOptions{AccessMode: pgx.ReadOnly}
	var (
		tx  pgx.Tx
		err error
	)
	if b.beginTxFn != nil {
		tx, err = b.beginTxFn(ctx, opts)
	} else if b.pool != nil {
		tx, err = b.pool.BeginTx(ctx, opts)
	} else {
		err = errors.New("pg bulkhead pool is nil")
	}
	if err != nil {
		b.RecordError(err)
		return nil, err
	}
	transferred = true
	return &bulkheadTx{
		Tx:       tx,
		bulkhead: b,
		release:  release,
	}, nil
}

func isTimeoutError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr != nil && pgErr.Code == "57014" {
		return true
	}
	return false
}

// RecordError records context deadline exceeded or PostgreSQL statement_timeout (SQLSTATE 57014)
// into the 60-minute rolling ring buffer.
func (b *PGBulkhead) RecordError(err error) {
	if b == nil || !isTimeoutError(err) {
		return
	}
	minuteEpoch := b.now().UTC().Unix() / 60
	idx := int(minuteEpoch % 60)
	if idx < 0 {
		idx += 60
	}
	b.timeoutMu.Lock()
	if b.timeoutBuckets[idx].minuteEpoch != minuteEpoch {
		b.timeoutBuckets[idx] = timeoutBucket{
			minuteEpoch: minuteEpoch,
			count:       1,
		}
	} else {
		b.timeoutBuckets[idx].count++
	}
	b.timeoutMu.Unlock()
}

// Diagnostics returns a point-in-time snapshot of pool usage, OLAP inflight count, and 1h timeouts.
func (b *PGBulkhead) Diagnostics(now time.Time) DBDiagnostics {
	if b == nil {
		return DBDiagnostics{}
	}
	if now.IsZero() {
		now = b.now()
	}

	var acquired, maxConns int32
	if b.poolStatFn != nil {
		acquired, maxConns = b.poolStatFn()
	} else if b.pool != nil {
		stat := b.pool.Stat()
		acquired = stat.AcquiredConns()
		maxConns = stat.MaxConns()
	} else {
		maxConns = b.configuredMaxConns
	}

	curMinute := now.UTC().Unix() / 60
	minValidMinute := curMinute - 59
	var timeouts1h int64
	b.timeoutMu.Lock()
	for _, bucket := range b.timeoutBuckets {
		if bucket.count > 0 && bucket.minuteEpoch >= minValidMinute && bucket.minuteEpoch <= curMinute {
			timeouts1h += bucket.count
		}
	}
	b.timeoutMu.Unlock()

	return DBDiagnostics{
		PoolAcquired: acquired,
		PoolMax:      maxConns,
		OLAPInflight: b.olapInflight.Load(),
		OLAPMax:      b.olapMax,
		Timeouts1h:   timeouts1h,
	}
}

type bulkheadRows struct {
	pgx.Rows
	bulkhead *PGBulkhead
	release  func()
	errOnce  sync.Once
}

func (r *bulkheadRows) recordFinalErr() {
	r.errOnce.Do(func() {
		if r.bulkhead != nil && r.Rows != nil {
			r.bulkhead.RecordError(r.Rows.Err())
		}
	})
}

func (r *bulkheadRows) Next() bool {
	if r.Rows == nil {
		if r.release != nil {
			r.release()
		}
		return false
	}
	if r.Rows.Next() {
		return true
	}
	r.recordFinalErr()
	if r.release != nil {
		r.release()
	}
	return false
}

func (r *bulkheadRows) Close() {
	if r.release != nil {
		defer r.release()
	}
	if r.Rows != nil {
		r.Rows.Close()
		r.recordFinalErr()
	}
}

type bulkheadTx struct {
	pgx.Tx
	bulkhead *PGBulkhead
	release  func()
}

func (t *bulkheadTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	rows, err := t.Tx.Query(ctx, sql, args...)
	if err != nil {
		t.bulkhead.RecordError(err)
		return nil, err
	}
	// Do not re-acquire an OLAP slot inside an active transaction; only track timeout errors.
	return &bulkheadRows{
		Rows:     rows,
		bulkhead: t.bulkhead,
	}, nil
}

func (t *bulkheadTx) Commit(ctx context.Context) error {
	if t.release != nil {
		defer t.release()
	}
	err := t.Tx.Commit(ctx)
	t.bulkhead.RecordError(err)
	return err
}

func (t *bulkheadTx) Rollback(ctx context.Context) error {
	if t.release != nil {
		defer t.release()
	}
	err := t.Tx.Rollback(ctx)
	t.bulkhead.RecordError(err)
	return err
}

var ErrOLAPBulkheadBusy = errors.New("pg olap bulkhead busy")

type olapSlotHeldCtxKey struct{}
type olapLease struct {
	owner    *PGBulkhead
	released atomic.Bool
}

func (b *PGBulkhead) olapSlotHeld(ctx context.Context) bool {
	l, _ := ctx.Value(olapSlotHeldCtxKey{}).(*olapLease)
	return l != nil && l.owner == b && !l.released.Load()
}

// Acquire leases one slot for sequential queries. Parallel queries need separate leases.
func (b *PGBulkhead) Acquire(ctx context.Context, class PGClass) (context.Context, func(), error) {
	return b.AcquireWithWait(ctx, class, 1500*time.Millisecond)
}

func (b *PGBulkhead) AcquireWithWait(ctx context.Context, class PGClass, maxWait time.Duration) (context.Context, func(), error) {
	ctx = WithPGClass(ctx, class)
	if err := ctx.Err(); err != nil {
		return ctx, nil, err
	}
	if class != PGClassOLAP || b.olapSlotHeld(ctx) {
		return ctx, func() {}, nil
	}
	if b == nil {
		return ctx, nil, errors.New("pg bulkhead is nil")
	}
	// A zero wait still permits acquisition of an immediately available slot.
	select {
	case b.olapSem <- struct{}{}:
	default:
		if maxWait <= 0 {
			return ctx, nil, ErrOLAPBulkheadBusy
		}
		timer := time.NewTimer(maxWait)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return ctx, nil, ctx.Err()
		case <-timer.C:
			return ctx, nil, ErrOLAPBulkheadBusy
		case b.olapSem <- struct{}{}:
		}
	}
	b.olapInflight.Add(1)
	lease := &olapLease{owner: b}
	return context.WithValue(ctx, olapSlotHeldCtxKey{}, lease), func() {
		if !lease.released.Swap(true) {
			b.olapInflight.Add(-1)
			<-b.olapSem
		}
	}, nil
}
