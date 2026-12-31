package scoring

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"sync"
	"syscall"
	"time"
)

var (
	// ErrPersistenceUnavailable is returned when pre-write persistence checks fail
	// (fail-closed before mutating upstream Sub2API state).
	ErrPersistenceUnavailable = errors.New("scoring persistence unavailable")

	// ErrStateLoadDegraded is returned when both state.json and state.json.bak fail to load
	// due to I/O or corruption errors, blocking live mutations to prevent empty-state clobber.
	ErrStateLoadDegraded = errors.New("scoring state load degraded")

	// ErrStorePurged is returned when an in-flight write observes a newer purge generation.
	ErrStorePurged = errors.New("scoring store purged")

	errCorruptScoringState = errors.New("corrupt scoring state json")
)

// PersistenceError wraps a local persistence failure with sanitized operation & error code
// metadata so HTTP/diagnostics responses never leak OS file paths or raw system error strings.
type PersistenceError struct {
	Op   string
	Code string
	Err  error
}

func (e *PersistenceError) Error() string {
	if e == nil {
		return ""
	}
	if e.Op != "" && e.Code != "" {
		return fmt.Sprintf("scoring persistence %s failed (%s)", e.Op, e.Code)
	}
	if e.Code != "" {
		return fmt.Sprintf("scoring persistence failed (%s)", e.Code)
	}
	return "scoring persistence failed"
}

func (e *PersistenceError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

// PersistenceHealthSnapshot is a sanitized read-only snapshot of local scoring persistence health,
// consumed by /api/plugins/health and /api/plugins/diagnostics.
type PersistenceHealthSnapshot struct {
	StateHealthy      bool       `json:"state_healthy"`
	AuditHealthy      bool       `json:"audit_healthy"`
	StateLoadDegraded bool       `json:"state_load_degraded"`
	SafeGuardActive   bool       `json:"safe_guard_active"`
	SafeGuardReason   string     `json:"safe_guard_reason,omitempty"`
	ConsecutiveErrors int        `json:"consecutive_errors"`
	LastErrorCode     string     `json:"last_error_code,omitempty"`
	LastErrorOp       string     `json:"last_error_op,omitempty"`
	LastErrorAt       *time.Time `json:"last_error_at,omitempty"`
	LastSuccessAt     *time.Time `json:"last_success_at,omitempty"`
	PendingStateDirty bool       `json:"pending_state_dirty,omitempty"`
}

// classifyPersistenceErrorCode maps OS/JSON errors to a fixed, sanitized snake_case whitelist.
func classifyPersistenceErrorCode(err error) string {
	if err == nil {
		return ""
	}
	var pe *PersistenceError
	if errors.As(err, &pe) && pe != nil && isValidPersistenceErrorCode(pe.Code) {
		return pe.Code
	}
	switch {
	case errors.Is(err, syscall.ENOSPC):
		return "disk_full"
	case errors.Is(err, syscall.EROFS):
		return "read_only_fs"
	case errors.Is(err, os.ErrPermission), errors.Is(err, syscall.EACCES), errors.Is(err, syscall.EPERM):
		return "permission_denied"
	case errors.Is(err, syscall.EMFILE), errors.Is(err, syscall.ENFILE):
		return "too_many_open_files"
	case errors.Is(err, syscall.EDQUOT):
		return "quota_exceeded"
	case errors.Is(err, syscall.EIO), errors.Is(err, syscall.EISDIR):
		return "io_error"
	case errors.Is(err, os.ErrNotExist), errors.Is(err, syscall.ENOENT), errors.Is(err, syscall.ENOTDIR):
		return "path_missing"
	}
	var syntaxErr *json.SyntaxError
	var typeErr *json.UnmarshalTypeError
	if errors.Is(err, errCorruptScoringState) || errors.As(err, &syntaxErr) || errors.As(err, &typeErr) {
		return "corrupt_state"
	}
	return "persistence_io_error"
}

func isValidPersistenceErrorCode(code string) bool {
	switch code {
	case "disk_full",
		"read_only_fs",
		"permission_denied",
		"too_many_open_files",
		"quota_exceeded",
		"io_error",
		"path_missing",
		"corrupt_state",
		"persistence_io_error":
		return true
	default:
		return false
	}
}

// persistenceHealthTracker holds leaf-locked runtime persistence health and an optional
// deep-copied in-memory pending ScoringStateFile when post-write SaveState fails transiently.
// Lock invariant: mu is a strict leaf lock (never invokes callbacks or acquires any other lock).
type persistenceHealthTracker struct {
	mu sync.RWMutex

	stateHealthy      bool
	auditHealthy      bool
	stateLoadDegraded bool
	safeGuardActive   bool
	safeGuardReason   string
	consecutiveErrors int
	lastErrorCode     string
	lastErrorOp       string
	lastErrorAt       *time.Time
	lastSuccessAt     *time.Time

	pendingState    *ScoringStateFile
	pendingStateGen uint64
}

func newPersistenceHealthTracker() *persistenceHealthTracker {
	return &persistenceHealthTracker{
		stateHealthy: true,
		auditHealthy: true,
	}
}

func (t *persistenceHealthTracker) Snapshot() PersistenceHealthSnapshot {
	if t == nil {
		return PersistenceHealthSnapshot{StateHealthy: true, AuditHealthy: true}
	}
	t.mu.RLock()
	defer t.mu.RUnlock()

	return PersistenceHealthSnapshot{
		StateHealthy:      t.stateHealthy,
		AuditHealthy:      t.auditHealthy,
		StateLoadDegraded: t.stateLoadDegraded,
		SafeGuardActive:   t.safeGuardActive,
		SafeGuardReason:   t.safeGuardReason,
		ConsecutiveErrors: t.consecutiveErrors,
		LastErrorCode:     t.lastErrorCode,
		LastErrorOp:       t.lastErrorOp,
		LastErrorAt:       copyTimePtr(t.lastErrorAt),
		LastSuccessAt:     copyTimePtr(t.lastSuccessAt),
		PendingStateDirty: t.pendingState != nil,
	}
}

func (t *persistenceHealthTracker) IsSafeGuardActive() bool {
	if t == nil {
		return false
	}
	t.mu.RLock()
	defer t.mu.RUnlock()
	return t.safeGuardActive
}

func (t *persistenceHealthTracker) PendingState() (*ScoringStateFile, uint64, bool) {
	if t == nil {
		return nil, 0, false
	}
	t.mu.RLock()
	defer t.mu.RUnlock()
	if t.pendingState == nil {
		return nil, 0, false
	}
	cp := cloneScoringStateFile(*t.pendingState)
	return &cp, t.pendingStateGen, true
}

func (t *persistenceHealthTracker) ClearPendingState(gen uint64) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.pendingState != nil && t.pendingStateGen == gen {
		t.pendingState = nil
		t.pendingStateGen = 0
	}
}

func (t *persistenceHealthTracker) RecordStateLoadDegraded(err error, now time.Time) {
	if t == nil {
		return
	}
	ts := now.UTC()
	code := classifyPersistenceErrorCode(err)
	t.mu.Lock()
	defer t.mu.Unlock()
	t.stateHealthy = false
	t.stateLoadDegraded = true
	t.safeGuardActive = true
	t.safeGuardReason = "state_load_degraded"
	t.consecutiveErrors++
	t.lastErrorCode = code
	t.lastErrorOp = "load_state"
	t.lastErrorAt = &ts
}

func (t *persistenceHealthTracker) RecordStateLoadHealthy() {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.stateLoadDegraded = false
	if t.safeGuardReason == "state_load_degraded" && t.pendingState == nil && t.auditHealthy {
		t.stateHealthy = true
		t.safeGuardActive = false
		t.safeGuardReason = ""
		t.consecutiveErrors = 0
		t.lastErrorCode = ""
		t.lastErrorOp = ""
	}
}

func (t *persistenceHealthTracker) RecordPrecheckFailure(err error, now time.Time) {
	if t == nil {
		return
	}
	ts := now.UTC()
	code := classifyPersistenceErrorCode(err)
	t.mu.Lock()
	defer t.mu.Unlock()
	t.stateHealthy = false
	t.auditHealthy = false
	t.safeGuardActive = true
	t.safeGuardReason = "precheck_failed"
	t.consecutiveErrors++
	t.lastErrorCode = code
	t.lastErrorOp = "precheck"
	t.lastErrorAt = &ts
}

func (t *persistenceHealthTracker) RecordStateSaveFailure(err error, now time.Time, holdState *ScoringStateFile, gen uint64) {
	if t == nil {
		return
	}
	ts := now.UTC()
	code := classifyPersistenceErrorCode(err)
	var cloned *ScoringStateFile
	if holdState != nil {
		cp := cloneScoringStateFile(*holdState)
		cloned = &cp
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.stateHealthy = false
	t.safeGuardActive = true
	t.safeGuardReason = "state_save_failed"
	t.consecutiveErrors++
	t.lastErrorCode = code
	t.lastErrorOp = "save_state"
	t.lastErrorAt = &ts
	if cloned != nil {
		t.pendingState = cloned
		t.pendingStateGen = gen
	}
}

func (t *persistenceHealthTracker) RecordAuditAppendFailure(err error, now time.Time) {
	if t == nil {
		return
	}
	ts := now.UTC()
	code := classifyPersistenceErrorCode(err)
	t.mu.Lock()
	defer t.mu.Unlock()
	t.auditHealthy = false
	t.safeGuardActive = true
	if t.safeGuardReason == "" || t.safeGuardReason == "precheck_failed" {
		t.safeGuardReason = "audit_append_failed"
	} else if t.stateHealthy {
		t.safeGuardReason = "audit_append_failed"
	}
	t.consecutiveErrors++
	t.lastErrorCode = code
	t.lastErrorOp = "append_audit"
	t.lastErrorAt = &ts
}

func (t *persistenceHealthTracker) RecordConfigSaveFailure(err error, now time.Time) {
	if t == nil {
		return
	}
	ts := now.UTC()
	code := classifyPersistenceErrorCode(err)
	t.mu.Lock()
	defer t.mu.Unlock()
	t.consecutiveErrors++
	t.lastErrorCode = code
	t.lastErrorOp = "save_config"
	t.lastErrorAt = &ts
}

// RecordFullPersistSuccess clears safe-guard and failure flags after a full live cycle
// persists both state.json and priority-audit.jsonl cleanly. Returns true if it transitioned
// out of a degraded/safe-guard state.
func (t *persistenceHealthTracker) RecordFullPersistSuccess(now time.Time) bool {
	if t == nil {
		return false
	}
	ts := now.UTC()
	t.mu.Lock()
	defer t.mu.Unlock()
	wasDegraded := !t.stateHealthy || !t.auditHealthy || t.stateLoadDegraded || t.safeGuardActive || t.consecutiveErrors > 0
	t.stateHealthy = true
	t.auditHealthy = true
	t.stateLoadDegraded = false
	t.safeGuardActive = false
	t.safeGuardReason = ""
	t.consecutiveErrors = 0
	t.lastErrorCode = ""
	t.lastErrorOp = ""
	t.lastSuccessAt = &ts
	t.pendingState = nil
	t.pendingStateGen = 0
	return wasDegraded
}

func (t *persistenceHealthTracker) ResetOnPurge() {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.stateHealthy = true
	t.auditHealthy = true
	t.stateLoadDegraded = false
	t.safeGuardActive = false
	t.safeGuardReason = ""
	t.consecutiveErrors = 0
	t.lastErrorCode = ""
	t.lastErrorOp = ""
	t.lastErrorAt = nil
	t.lastSuccessAt = nil
	t.pendingState = nil
	t.pendingStateGen = 0
}

func copyTimePtr(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	v := t.UTC()
	return &v
}

func cloneAccountScoringState(src AccountScoringState) AccountScoringState {
	cp := src
	cp.AuthResetAt = copyTimePtr(src.AuthResetAt)
	cp.TTFTCBResetAt = copyTimePtr(src.TTFTCBResetAt)
	cp.ManualDrainedAt = copyTimePtr(src.ManualDrainedAt)
	cp.PreDrainPriority = copyIntPtr(src.PreDrainPriority)
	cp.LastInterventionAt = copyTimePtr(src.LastInterventionAt)
	cp.LastEvaluatedAt = copyTimePtr(src.LastEvaluatedAt)
	cp.LastAppliedPriority = copyIntPtr(src.LastAppliedPriority)
	cp.LastAppliedScore = copyFloat64Ptr(src.LastAppliedScore)
	cp.LastAppliedAt = copyTimePtr(src.LastAppliedAt)
	cp.LastPriorityChangeAt = copyTimePtr(src.LastPriorityChangeAt)
	cp.DemotedSince = copyTimePtr(src.DemotedSince)
	cp.ProbeTriggeredAt = copyTimePtr(src.ProbeTriggeredAt)
	cp.LastProbeRecommended = copyTimePtr(src.LastProbeRecommended)
	cp.LastAuthErrorAt = copyTimePtr(src.LastAuthErrorAt)
	cp.LastSeenActiveAt = copyTimePtr(src.LastSeenActiveAt)
	cp.CanaryStartedAt = copyTimePtr(src.CanaryStartedAt)
	cp.CanaryCooldownUntil = copyTimePtr(src.CanaryCooldownUntil)
	cp.CircuitBrokenAt = copyTimePtr(src.CircuitBrokenAt)
	cp.CircuitBreakResumeAt = copyTimePtr(src.CircuitBreakResumeAt)
	cp.ExploreStartedAt = copyTimePtr(src.ExploreStartedAt)
	cp.ExploreCooldownUntil = copyTimePtr(src.ExploreCooldownUntil)
	cp.LastExploredAt = copyTimePtr(src.LastExploredAt)
	cp.LastProvenGoodAt = copyTimePtr(src.LastProvenGoodAt)
	cp.ProbeStarts = slices.Clone(src.ProbeStarts)
	cp.ActiveEdgeGuardTags = slices.Clone(src.ActiveEdgeGuardTags)
	if src.LastCausalBaseline != nil {
		b := *src.LastCausalBaseline
		b.Point = cloneCausalPoint(b.Point)
		b.DimWeighted = maps.Clone(b.DimWeighted)
		cp.LastCausalBaseline = &b
	}
	return cp
}

func cloneScoringStateFile(src ScoringStateFile) ScoringStateFile {
	cp := ScoringStateFile{
		SchemaVersion:      src.SchemaVersion,
		UpdatedAt:          src.UpdatedAt,
		ScoringProfileHash: src.ScoringProfileHash,
		Accounts:           make(map[string]AccountScoringState, len(src.Accounts)),
	}
	if src.AutoHeartbeat != nil {
		h := *src.AutoHeartbeat
		h.LastTickAt = copyTimePtr(h.LastTickAt)
		h.LastNoopAt = copyTimePtr(h.LastNoopAt)
		h.LastAppliedAt = copyTimePtr(h.LastAppliedAt)
		cp.AutoHeartbeat = &h
	}
	for k, v := range src.Accounts {
		cp.Accounts[k] = cloneAccountScoringState(v)
	}
	return cp
}
