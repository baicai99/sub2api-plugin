package scoring

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

const (
	storeSchemaVersion     = 1
	maxAuditLines          = 10000
	keepAuditLines         = 5000
	maxAuditBytes          = 20 * 1024 * 1024
	maxDryRunBytes         = 512 * 1024
	maxDryRunLines         = 50
	keepDryRunLines        = 25
	maxAuditLineBytes      = 4 * 1024 * 1024
	maxSamplesPerAccount   = 100
	maxSampleRetentionDays = 7
	statePruneInactiveDays = 30
	writeProbePayloadBytes = 4096
)

var (
	// ErrInvalidDate is returned when a daily snapshot date fails strict YYYY-MM-DD validation.
	ErrInvalidDate = errors.New("invalid date format: expected YYYY-MM-DD")

	validDateRe = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)
)

// ValidateDateKey enforces strict YYYY-MM-DD format and calendar validity (prevents path traversal).
func ValidateDateKey(date string) error {
	if !validDateRe.MatchString(date) {
		return fmt.Errorf("%w: %q", ErrInvalidDate, date)
	}
	if _, err := time.Parse("2006-01-02", date); err != nil {
		return fmt.Errorf("%w: %q", ErrInvalidDate, date)
	}
	return nil
}

// Store manages all isolated local persistence for the account-quality scoring extension
// strictly inside PLUGIN_DATA_DIR.
type Store struct {
	dataDir    string
	scoringDir string
	dailyDir   string

	stateMu   sync.Mutex
	dailyMu   sync.Mutex
	auditMu   sync.Mutex
	samplesMu sync.Mutex
	secretMu  sync.Mutex

	purgeGen atomic.Uint64

	auditWindow
	dryRunWindow auditWindow
	// Package-private fault-injection hooks for deterministic CI testing (incl. UID 0 containers).
	testCheckWritableHook func() error
	testLoadStateHook     func() (StateLoadResult, bool)
	testSaveStateHook     func() error
	testAppendAuditHook   func() error

	// Lightweight (mtime, size) summary cache for ListDailyDates, guarded by dailyMu.
	dailyDateCache  map[string]dailyDateCacheEntry
	dailyCacheReads int
}
type auditWindow struct {
	// Configurable limits (overridable in unit tests)
	maxAuditLines  int
	keepAuditLines int
	maxAuditBytes  int64

	// In-memory line-count tracker for AppendAudit compaction, guarded by auditMu.
	auditLineCount      int
	auditLineCountKnown bool
	auditLastSize       int64
	auditCompactScans   int
}

type dailyDateCacheEntry struct {
	modTime time.Time
	size    int64
	item    DailyDateIndexItem
}

// NewStore initializes the isolated scoring directories under pluginDataDir.
func NewStore(pluginDataDir string) (*Store, error) {
	if strings.TrimSpace(pluginDataDir) == "" {
		return nil, fmt.Errorf("pluginDataDir must not be empty")
	}
	absRoot, err := filepath.Abs(pluginDataDir)
	if err != nil {
		return nil, fmt.Errorf("resolve pluginDataDir: %w", err)
	}
	scoringDir := filepath.Join(absRoot, "scoring")
	dailyDir := filepath.Join(scoringDir, "daily")
	if err := os.MkdirAll(dailyDir, 0o755); err != nil {
		return nil, fmt.Errorf("create scoring/daily dir: %w", err)
	}
	cleanupStrayWriteProbes(scoringDir)
	return &Store{
		dataDir:      absRoot,
		scoringDir:   scoringDir,
		dailyDir:     dailyDir,
		dryRunWindow: newDryRunWindow(),
		auditWindow: auditWindow{maxAuditLines: maxAuditLines,
			keepAuditLines: keepAuditLines,
			maxAuditBytes:  maxAuditBytes},
		dailyDateCache: make(map[string]dailyDateCacheEntry),
	}, nil
}

func cleanupStrayWriteProbes(dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if !e.IsDir() && strings.HasPrefix(e.Name(), ".write-probe-") {
			_ = os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}

// PurgeGen returns the current monotonic purge generation counter.
func (s *Store) PurgeGen() uint64 {
	if s == nil {
		return 0
	}
	return s.purgeGen.Load()
}

// BumpPurgeGen atomically increments the purge generation counter to fence in-flight writes.
func (s *Store) BumpPurgeGen() uint64 {
	if s == nil {
		return 0
	}
	return s.purgeGen.Add(1)
}

// CheckWritable verifies that the scoring directory and existing state/audit files are writable.
func (s *Store) CheckWritable() error {
	if s == nil {
		return nil
	}
	return s.CheckWritableIfGen(s.PurgeGen())
}

// CheckWritableIfGen verifies writability using a 4 KiB synced block probe and audit append check
// while asserting the store has not been purged since gen. Lock order: stateMu -> auditMu.
func (s *Store) CheckWritableIfGen(gen uint64) error {
	if s == nil {
		return nil
	}
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	s.auditMu.Lock()
	defer s.auditMu.Unlock()

	if s.purgeGen.Load() != gen {
		return ErrStorePurged
	}
	if s.testCheckWritableHook != nil {
		if err := s.testCheckWritableHook(); err != nil {
			return err
		}
	}

	if err := os.MkdirAll(s.scoringDir, 0o755); err != nil {
		return fmt.Errorf("create scoring dir: %w", err)
	}

	probe, err := os.CreateTemp(s.scoringDir, ".write-probe-*")
	if err != nil {
		return fmt.Errorf("create write probe: %w", err)
	}
	probePath := probe.Name()
	var payload [writeProbePayloadBytes]byte
	for i := range payload {
		payload[i] = 'W'
	}
	if _, err := probe.Write(payload[:]); err != nil {
		_ = probe.Close()
		_ = os.Remove(probePath)
		return fmt.Errorf("write probe payload: %w", err)
	}
	if err := probe.Sync(); err != nil {
		_ = probe.Close()
		_ = os.Remove(probePath)
		return fmt.Errorf("sync write probe: %w", err)
	}
	if err := probe.Close(); err != nil {
		_ = os.Remove(probePath)
		return fmt.Errorf("close write probe: %w", err)
	}
	if err := os.Remove(probePath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove write probe: %w", err)
	}

	auditPath := s.AuditPath()
	if info, statErr := os.Stat(auditPath); statErr == nil {
		if info.IsDir() {
			return fmt.Errorf("audit path is a directory: %w", syscall.EISDIR)
		}
		af, openErr := os.OpenFile(auditPath, os.O_WRONLY|os.O_APPEND, 0)
		if openErr != nil {
			return fmt.Errorf("open existing audit log for append: %w", openErr)
		}
		if _, wErr := af.Write(nil); wErr != nil {
			_ = af.Close()
			return fmt.Errorf("probe existing audit log write: %w", wErr)
		}
		if closeErr := af.Close(); closeErr != nil {
			return fmt.Errorf("close probed audit log: %w", closeErr)
		}
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return fmt.Errorf("stat audit log: %w", statErr)
	}

	for _, p := range []string{s.StatePath(), s.StateBackupPath()} {
		if info, statErr := os.Stat(p); statErr == nil {
			if info.IsDir() {
				return fmt.Errorf("state path is a directory: %w", syscall.EISDIR)
			}
		} else if !errors.Is(statErr, os.ErrNotExist) {
			return fmt.Errorf("stat state file: %w", statErr)
		}
	}

	return nil
}

// StatePath returns PLUGIN_DATA_DIR/scoring/state.json.
func (s *Store) StatePath() string {
	return filepath.Join(s.scoringDir, "state.json")
}

// StateBackupPath returns PLUGIN_DATA_DIR/scoring/state.json.bak.
func (s *Store) StateBackupPath() string {
	return filepath.Join(s.scoringDir, "state.json.bak")
}

// AuditPath returns PLUGIN_DATA_DIR/scoring/priority-audit.jsonl.
func (s *Store) AuditPath() string {
	return filepath.Join(s.scoringDir, "priority-audit.jsonl")
}

// LatencySamplesPath returns PLUGIN_DATA_DIR/latency-samples.json.
func (s *Store) LatencySamplesPath() string {
	return filepath.Join(s.dataDir, "latency-samples.json")
}

// AdminAPIKeyPath returns PLUGIN_DATA_DIR/scoring/admin-api-key.json (0600 secret file).
func (s *Store) AdminAPIKeyPath() string {
	return filepath.Join(s.scoringDir, "admin-api-key.json")
}

type adminAPIKeyFile struct {
	SchemaVersion int       `json:"schema_version"`
	UpdatedAt     time.Time `json:"updated_at"`
	APIKey        string    `json:"api_key"`
}

// LoadAdminAPIKey reads the UI-configured Sub2API Admin API Key if present.
// Returns ("", nil) when no UI key has been saved.
func (s *Store) LoadAdminAPIKey() (string, error) {
	s.secretMu.Lock()
	defer s.secretMu.Unlock()

	raw, err := os.ReadFile(s.AdminAPIKeyPath())
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", nil
		}
		return "", fmt.Errorf("read admin api key: %w", err)
	}
	var file adminAPIKeyFile
	if err := json.Unmarshal(raw, &file); err != nil {
		return "", fmt.Errorf("parse admin api key: %w", err)
	}
	return strings.TrimSpace(file.APIKey), nil
}

// SaveAdminAPIKey atomically persists the UI-configured Sub2API Admin API Key with 0600 permissions.
// Passing an empty key removes the secret file cleanly.
func (s *Store) SaveAdminAPIKey(apiKey string) error {
	return s.SaveAdminAPIKeyIfGen(s.PurgeGen(), apiKey)
}

// SaveAdminAPIKeyIfGen persists or removes the UI-configured Admin API Key only when purgeGen == gen.
func (s *Store) SaveAdminAPIKeyIfGen(gen uint64, apiKey string) error {
	s.secretMu.Lock()
	defer s.secretMu.Unlock()

	if s.purgeGen.Load() != gen {
		return ErrStorePurged
	}

	trimmed := strings.TrimSpace(apiKey)
	target := s.AdminAPIKeyPath()
	if trimmed == "" {
		if err := os.Remove(target); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("remove admin api key: %w", err)
		}
		return nil
	}

	payload := adminAPIKeyFile{
		SchemaVersion: storeSchemaVersion,
		UpdatedAt:     time.Now().UTC(),
		APIKey:        trimmed,
	}
	data, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal admin api key: %w", err)
	}
	return atomicWriteFileMode(target, append(data, '\n'), 0o600)
}

// DailyPath returns PLUGIN_DATA_DIR/scoring/daily/YYYY-MM-DD.json after strict validation.
func (s *Store) DailyPath(date string) (string, error) {
	if err := ValidateDateKey(date); err != nil {
		return "", err
	}
	return filepath.Join(s.dailyDir, date+".json"), nil
}

// -----------------------------------------------------------------------------
// EMA / Hysteresis / Anti-Starvation State (scoring/state.json)
// -----------------------------------------------------------------------------

// StateLoadOutcome classifies the exact read outcome across state.json and state.json.bak.
type StateLoadOutcome string

const (
	StateLoadOK                  StateLoadOutcome = "ok"
	StateLoadFreshEmpty          StateLoadOutcome = "fresh_empty"
	StateLoadRecoveredFromBackup StateLoadOutcome = "recovered_from_backup"
	StateLoadDegraded            StateLoadOutcome = "degraded"
)

// StateLoadResult captures full read-path diagnostics so callers never overwrite durable
// state.json / state.json.bak with an empty state after transient I/O or corruption errors.
type StateLoadResult struct {
	State               ScoringStateFile
	Outcome             StateLoadOutcome
	Degraded            bool
	RecoveredFromBackup bool
	PrimaryErr          error
	BackupErr           error
}

func emptyScoringState() ScoringStateFile {
	return ScoringStateFile{
		SchemaVersion: storeSchemaVersion,
		Accounts:      make(map[string]AccountScoringState),
	}
}

func parseScoringState(raw []byte) (ScoringStateFile, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) || trimmed[0] != '{' {
		return ScoringStateFile{}, errCorruptScoringState
	}
	var st ScoringStateFile
	if err := json.Unmarshal(trimmed, &st); err != nil {
		return ScoringStateFile{}, err
	}
	if st.SchemaVersion == 0 {
		st.SchemaVersion = storeSchemaVersion
	}
	if st.Accounts == nil {
		st.Accounts = make(map[string]AccountScoringState)
	}
	return st, nil
}

// LoadStateDetailed reads state.json with automatic fallback to state.json.bak across all 6
// combinations of (missing / corrupt / I/O error / valid). Never silently treats corrupt or
// unreadable backup files as fresh empty state.
func (s *Store) LoadStateDetailed() StateLoadResult {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()

	if s.testLoadStateHook != nil {
		if res, override := s.testLoadStateHook(); override {
			if res.State.Accounts == nil {
				res.State.Accounts = make(map[string]AccountScoringState)
			}
			return res
		}
	}

	raw, readErr := os.ReadFile(s.StatePath())
	if readErr == nil {
		parsed, parseErr := parseScoringState(raw)
		if parseErr == nil {
			return StateLoadResult{
				State:   parsed,
				Outcome: StateLoadOK,
			}
		}
		// Primary state.json failed JSON parsing; attempt recovery from state.json.bak.
		bakRaw, bakReadErr := os.ReadFile(s.StateBackupPath())
		if bakReadErr == nil {
			if bakSt, bakParseErr := parseScoringState(bakRaw); bakParseErr == nil {
				return StateLoadResult{
					State:               bakSt,
					Outcome:             StateLoadRecoveredFromBackup,
					RecoveredFromBackup: true,
					PrimaryErr:          parseErr,
				}
			} else {
				return StateLoadResult{
					State:      emptyScoringState(),
					Outcome:    StateLoadDegraded,
					Degraded:   true,
					PrimaryErr: parseErr,
					BackupErr:  bakParseErr,
				}
			}
		}
		return StateLoadResult{
			State:      emptyScoringState(),
			Outcome:    StateLoadDegraded,
			Degraded:   true,
			PrimaryErr: parseErr,
			BackupErr:  bakReadErr,
		}
	}

	if errors.Is(readErr, os.ErrNotExist) {
		bakRaw, bakReadErr := os.ReadFile(s.StateBackupPath())
		if bakReadErr == nil {
			if bakSt, bakParseErr := parseScoringState(bakRaw); bakParseErr == nil {
				return StateLoadResult{
					State:               bakSt,
					Outcome:             StateLoadRecoveredFromBackup,
					RecoveredFromBackup: true,
					PrimaryErr:          readErr,
				}
			} else {
				return StateLoadResult{
					State:      emptyScoringState(),
					Outcome:    StateLoadDegraded,
					Degraded:   true,
					PrimaryErr: readErr,
					BackupErr:  bakParseErr,
				}
			}
		}
		if errors.Is(bakReadErr, os.ErrNotExist) {
			return StateLoadResult{
				State:   emptyScoringState(),
				Outcome: StateLoadFreshEmpty,
			}
		}
		return StateLoadResult{
			State:      emptyScoringState(),
			Outcome:    StateLoadDegraded,
			Degraded:   true,
			PrimaryErr: readErr,
			BackupErr:  bakReadErr,
		}
	}

	// Primary state.json returned a non-ErrNotExist error (e.g. EACCES, EMFILE, EIO).
	bakRaw, bakReadErr := os.ReadFile(s.StateBackupPath())
	if bakReadErr == nil {
		if bakSt, bakParseErr := parseScoringState(bakRaw); bakParseErr == nil {
			return StateLoadResult{
				State:               bakSt,
				Outcome:             StateLoadRecoveredFromBackup,
				RecoveredFromBackup: true,
				PrimaryErr:          readErr,
			}
		} else {
			return StateLoadResult{
				State:      emptyScoringState(),
				Outcome:    StateLoadDegraded,
				Degraded:   true,
				PrimaryErr: readErr,
				BackupErr:  bakParseErr,
			}
		}
	}
	return StateLoadResult{
		State:      emptyScoringState(),
		Outcome:    StateLoadDegraded,
		Degraded:   true,
		PrimaryErr: readErr,
		BackupErr:  bakReadErr,
	}
}

func firstNonNilErr(errs ...error) error {
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

// LoadState reads PLUGIN_DATA_DIR/scoring/state.json, automatically falling back to
// state.json.bak if the primary file is corrupted, or returns an initialized empty state.
func (s *Store) LoadState() (ScoringStateFile, error) {
	res := s.LoadStateDetailed()
	if res.RecoveredFromBackup {
		slog.Warn("corrupt or missing scoring state.json; recovered from state.json.bak",
			"state_path", s.StatePath(),
			"backup_path", s.StateBackupPath(),
			"primary_error", res.PrimaryErr,
		)
	}
	if res.Degraded {
		cause := res.PrimaryErr
		if cause == nil || errors.Is(cause, os.ErrNotExist) {
			cause = firstNonNilErr(res.BackupErr, res.PrimaryErr)
		}
		return ScoringStateFile{}, fmt.Errorf("load scoring state: %w", cause)
	}
	return res.State, nil
}

// SaveState atomically persists PLUGIN_DATA_DIR/scoring/state.json (preserving the previous valid
// snapshot in state.json.bak first) and lazily prunes entries unseen for > 30 days.
func (s *Store) SaveState(st ScoringStateFile) error {
	return s.SaveStateIfGen(s.PurgeGen(), st)
}

// SaveStateIfGen atomically persists scoring/state.json only when purgeGen == gen.
func (s *Store) SaveStateIfGen(gen uint64, st ScoringStateFile) error {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()

	if s.purgeGen.Load() != gen {
		return ErrStorePurged
	}
	if s.testSaveStateHook != nil {
		if err := s.testSaveStateHook(); err != nil {
			return err
		}
	}

	now := time.Now().UTC()
	st.SchemaVersion = storeSchemaVersion
	if st.UpdatedAt.IsZero() {
		st.UpdatedAt = now
	}
	if st.Accounts == nil {
		st.Accounts = make(map[string]AccountScoringState)
	} else {
		cutoff := st.UpdatedAt.UTC().Add(-time.Duration(statePruneInactiveDays) * 24 * time.Hour)
		for k, acc := range st.Accounts {
			if acc.LastSeenActiveAt != nil && acc.LastSeenActiveAt.Before(cutoff) {
				delete(st.Accounts, k)
			}
		}
	}

	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal scoring state: %w", err)
	}

	statePath := s.StatePath()
	if prevRaw, readErr := os.ReadFile(statePath); readErr == nil && len(bytes.TrimSpace(prevRaw)) > 0 {
		if _, parseErr := parseScoringState(prevRaw); parseErr == nil {
			_ = atomicWriteFile(s.StateBackupPath(), prevRaw)
		}
	}
	return atomicWriteFile(statePath, append(data, '\n'))
}

// -----------------------------------------------------------------------------
// Daily Evaluation Snapshots (scoring/daily/YYYY-MM-DD.json)
// -----------------------------------------------------------------------------

// LoadDailyReport loads a cached daily report if present and matching tz (when tz != "").
func (s *Store) LoadDailyReport(date, tz string) (*DailyReport, bool, error) {
	target, err := s.DailyPath(date)
	if err != nil {
		return nil, false, err
	}

	s.dailyMu.Lock()
	defer s.dailyMu.Unlock()

	raw, err := os.ReadFile(target)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("read daily report %s: %w", date, err)
	}
	var rep DailyReport
	if err := json.Unmarshal(raw, &rep); err != nil {
		return nil, false, fmt.Errorf("parse daily report %s: %w", date, err)
	}
	if rep.SchemaVersion != dailyReportSchemaVersion {
		return nil, false, nil
	}
	if tz != "" && rep.Timezone != "" && rep.Timezone != tz {
		return nil, false, nil
	}
	if rep.ByGroup == nil {
		rep.ByGroup = []FinOpsGroupBreakdown{}
	}
	if rep.ByModel == nil {
		rep.ByModel = []FinOpsModelBreakdown{}
	}
	if rep.Accounts == nil {
		rep.Accounts = []DailyAccountReport{}
	}
	return &rep, true, nil
}

// SaveDailyReport atomically writes PLUGIN_DATA_DIR/scoring/daily/YYYY-MM-DD.json
// and enforces retentionDays cleanup.
func (s *Store) SaveDailyReport(rep *DailyReport, retentionDays int) error {
	return s.SaveDailyReportIfGen(s.PurgeGen(), rep, retentionDays)
}

// SaveDailyReportIfGen atomically writes a daily report snapshot only when purgeGen == gen.
func (s *Store) SaveDailyReportIfGen(gen uint64, rep *DailyReport, retentionDays int) error {
	if rep == nil {
		return fmt.Errorf("daily report must not be nil")
	}
	target, err := s.DailyPath(rep.Date)
	if err != nil {
		return err
	}

	copied := *rep
	copied.SchemaVersion = dailyReportSchemaVersion
	copied.CacheHit = false

	data, err := json.MarshalIndent(copied, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal daily report %s: %w", rep.Date, err)
	}

	s.dailyMu.Lock()
	defer s.dailyMu.Unlock()

	if s.purgeGen.Load() != gen {
		return ErrStorePurged
	}

	if err := atomicWriteFile(target, append(data, '\n')); err != nil {
		return err
	}
	if s.dailyDateCache == nil {
		s.dailyDateCache = make(map[string]dailyDateCacheEntry)
	}
	if info, statErr := os.Stat(target); statErr == nil {
		s.dailyDateCache[rep.Date] = dailyDateCacheEntry{
			modTime: info.ModTime(),
			size:    info.Size(),
			item: DailyDateIndexItem{
				Date:          rep.Date,
				Timezone:      copied.Timezone,
				GeneratedAt:   copied.GeneratedAt,
				IsFinalized:   copied.IsFinalized,
				AccountCount:  len(copied.Accounts),
				AvgDailyScore: copyFloat64Ptr(copied.PoolSummary.AvgDailyScore),
			},
		}
	} else {
		delete(s.dailyDateCache, rep.Date)
	}
	if retentionDays > 0 {
		s.pruneDailyReportsLocked(retentionDays, time.Now().UTC())
	}
	return nil
}

func (s *Store) pruneDailyReportsLocked(retentionDays int, now time.Time) {
	entries, err := os.ReadDir(s.dailyDir)
	if err != nil {
		return
	}
	cutoffDate := now.Add(-time.Duration(retentionDays) * 24 * time.Hour).Format("2006-01-02")
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		dateStr := strings.TrimSuffix(e.Name(), ".json")
		if err := ValidateDateKey(dateStr); err != nil {
			continue
		}
		if dateStr < cutoffDate {
			_ = os.Remove(filepath.Join(s.dailyDir, e.Name()))
			delete(s.dailyDateCache, dateStr)
		}
	}
}

// ListDailyDates lists all cached daily snapshot dates in descending chronological order.
// Uses a lightweight (mtime, size) in-memory summary cache under dailyMu to avoid re-reading
// and unmarshaling unchanged historical daily snapshots on repeated calls.
func (s *Store) ListDailyDates() ([]DailyDateIndexItem, error) {
	s.dailyMu.Lock()
	defer s.dailyMu.Unlock()

	if s.dailyDateCache == nil {
		s.dailyDateCache = make(map[string]dailyDateCacheEntry)
	}

	entries, err := os.ReadDir(s.dailyDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			clear(s.dailyDateCache)
			return []DailyDateIndexItem{}, nil
		}
		return nil, fmt.Errorf("list daily dir: %w", err)
	}

	seen := make(map[string]struct{}, len(entries))
	out := make([]DailyDateIndexItem, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		dateStr := strings.TrimSuffix(e.Name(), ".json")
		if err := ValidateDateKey(dateStr); err != nil {
			continue
		}
		info, infoErr := e.Info()
		if infoErr != nil {
			continue
		}
		seen[dateStr] = struct{}{}

		if cached, ok := s.dailyDateCache[dateStr]; ok &&
			cached.size == info.Size() &&
			cached.modTime.Equal(info.ModTime()) {
			item := cached.item
			item.AvgDailyScore = copyFloat64Ptr(item.AvgDailyScore)
			out = append(out, item)
			continue
		}

		s.dailyCacheReads++
		raw, err := os.ReadFile(filepath.Join(s.dailyDir, e.Name()))
		if err != nil {
			continue
		}
		var rep DailyReport
		if err := json.Unmarshal(raw, &rep); err != nil {
			continue
		}
		item := DailyDateIndexItem{
			Date:          dateStr,
			Timezone:      rep.Timezone,
			GeneratedAt:   rep.GeneratedAt,
			IsFinalized:   rep.IsFinalized,
			AccountCount:  len(rep.Accounts),
			AvgDailyScore: copyFloat64Ptr(rep.PoolSummary.AvgDailyScore),
		}
		s.dailyDateCache[dateStr] = dailyDateCacheEntry{
			modTime: info.ModTime(),
			size:    info.Size(),
			item:    item,
		}
		ret := item
		ret.AvgDailyScore = copyFloat64Ptr(item.AvgDailyScore)
		out = append(out, ret)
	}

	for dateStr := range s.dailyDateCache {
		if _, ok := seen[dateStr]; !ok {
			delete(s.dailyDateCache, dateStr)
		}
	}

	sort.Slice(out, func(i, j int) bool {
		return out[i].Date > out[j].Date
	})
	return out, nil
}

// -----------------------------------------------------------------------------
// Bounded Priority Audit Log (scoring/priority-audit.jsonl)
// -----------------------------------------------------------------------------

// AppendAudit appends one JSONL audit record with f.Sync() crash durability and atomically
// compacts the file when line count or byte size exceeds configured bounds.
func (s *Store) AppendAudit(rec PriorityAuditRecord) error {
	return s.AppendAuditIfGen(s.PurgeGen(), rec)
}

// AppendAuditIfGen appends one JSONL audit record only when purgeGen == gen.
func (s *Store) AppendAuditIfGen(gen uint64, rec PriorityAuditRecord) error {
	return s.appendRecordIfGen(gen, rec, false)
}
func newDryRunWindow() auditWindow {
	return auditWindow{maxAuditLines: maxDryRunLines, keepAuditLines: keepDryRunLines, maxAuditBytes: maxDryRunBytes}
}
func (s *Store) DryRunPath() string { return filepath.Join(s.scoringDir, "priority-dryrun.jsonl") }
func (s *Store) AppendDryRunAuditIfGen(gen uint64, rec PriorityAuditRecord) error {
	rec.DryRun = true
	return s.appendRecordIfGen(gen, rec, true)
}
func (s *Store) appendRecordIfGen(gen uint64, rec PriorityAuditRecord, preview bool) error {
	sanitizeAuditRecord(&rec)

	// Strip read-derived bidirectional rollback summary fields before persisting
	// so priority-audit.jsonl remains minimal and append-only.
	rec.RolledBackByRunID = ""
	rec.RolledBackByRunIDs = nil
	rec.RolledBackAccountIDs = nil
	rec.RollbackStatus = ""

	line, err := json.Marshal(rec)
	if err != nil {
		return fmt.Errorf("marshal audit record: %w", err)
	}
	line = append(line, '\n')

	s.auditMu.Lock()
	defer s.auditMu.Unlock()

	if s.purgeGen.Load() != gen {
		return ErrStorePurged
	}
	if s.testAppendAuditHook != nil {
		if err := s.testAppendAuditHook(); err != nil {
			s.auditLineCountKnown = false
			return err
		}
	}

	if preview {
		return s.dryRunWindow.appendAuditLocked(s.scoringDir, s.DryRunPath(), line)
	}
	return s.auditWindow.appendAuditLocked(s.scoringDir, s.AuditPath(), line)
}

func (s *auditWindow) appendAuditLocked(dir, path string, line []byte) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		s.auditLineCountKnown = false
		return fmt.Errorf("create scoring dir: %w", err)
	}

	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		s.auditLineCountKnown = false
		return fmt.Errorf("open audit log: %w", err)
	}
	var origSize int64
	if fi, statErr := f.Stat(); statErr == nil {
		origSize = fi.Size()
	} else {
		_ = f.Close()
		s.auditLineCountKnown = false
		return fmt.Errorf("stat audit log: %w", statErr)
	}
	wasNew := origSize == 0

	if _, err := f.Write(line); err != nil {
		_ = f.Truncate(origSize)
		_ = f.Close()
		s.auditLineCountKnown = false
		return fmt.Errorf("append audit log: %w", err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Truncate(origSize)
		_ = f.Close()
		s.auditLineCountKnown = false
		return fmt.Errorf("sync audit log: %w", err)
	}
	if err := f.Close(); err != nil {
		s.auditLineCountKnown = false
		return fmt.Errorf("close audit log: %w", err)
	}
	if wasNew {
		syncDirBestEffort(dir)
	}

	if err := s.compactAuditIfNeededLocked(path, int64(len(line))); err != nil {
		s.auditLineCountKnown = false
		return err
	}
	return nil
}

func (s *auditWindow) compactAuditIfNeededLocked(path string, appendedBytes int64) error {
	info, err := os.Stat(path)
	if err != nil {
		return nil
	}
	size := info.Size()

	var lines [][]byte
	if s.auditLineCountKnown && size == s.auditLastSize+appendedBytes {
		s.auditLineCount++
		s.auditLastSize = size
		if s.auditLineCount <= s.maxAuditLines && size <= s.maxAuditBytes {
			return nil
		}
	} else if !s.auditLineCountKnown && size == appendedBytes {
		// Newly created file containing exactly the single record just appended.
		s.auditLineCount = 1
		s.auditLineCountKnown = true
		s.auditLastSize = size
		if s.auditLineCount <= s.maxAuditLines && size <= s.maxAuditBytes {
			return nil
		}
	} else {
		// First append against a pre-existing file or after an external modification:
		// scan once to sync exact line count so subsequent appends remain O(1).
		s.auditCompactScans++
		var readErr error
		lines, readErr = readNonEmptyLines(path)
		if readErr != nil {
			return readErr
		}
		s.auditLineCount = len(lines)
		s.auditLineCountKnown = true
		s.auditLastSize = size
		if s.auditLineCount <= s.maxAuditLines && size <= s.maxAuditBytes {
			return nil
		}
	}

	if lines == nil {
		s.auditCompactScans++
		lines, err = readNonEmptyLines(path)
		if err != nil {
			return err
		}
		s.auditLineCount = len(lines)
		s.auditLineCountKnown = true
		if len(lines) <= s.maxAuditLines && size <= s.maxAuditBytes {
			s.auditLastSize = size
			return nil
		}
	}

	trimmed := lines
	if len(trimmed) > s.maxAuditLines {
		keep := s.keepAuditLines
		if keep <= 0 || keep >= len(trimmed) {
			keep = len(trimmed) / 2
		}
		if keep < 1 {
			keep = 1
		}
		trimmed = trimmed[len(trimmed)-keep:]
	}

	// Enforce byte budget from newest backwards if still oversized.
	targetBytes := s.maxAuditBytes / 2
	if targetBytes > 0 {
		var total int64
		startIdx := len(trimmed)
		for i := len(trimmed) - 1; i >= 0; i-- {
			lineSize := int64(len(trimmed[i]) + 1)
			if startIdx < len(trimmed) && total+lineSize > targetBytes {
				break
			}
			total += lineSize
			startIdx = i
		}
		trimmed = trimmed[startIdx:]
	}

	var buf bytes.Buffer
	for _, l := range trimmed {
		buf.Write(l)
		buf.WriteByte('\n')
	}
	if err := atomicWriteFile(path, buf.Bytes()); err != nil {
		return err
	}
	s.auditLineCount = len(trimmed)
	s.auditLineCountKnown = true
	s.auditLastSize = int64(buf.Len())
	return nil
}

type auditRollbackTracker struct {
	runIDs     []string
	runIDSet   map[string]struct{}
	accountMap map[int64]string // account_id -> newest live rollback run_id
}

func recordRollbackTracker(byTarget map[string]*auditRollbackTracker, rec PriorityAuditRecord) {
	if rec.Trigger != "rollback" || rec.DryRun || strings.TrimSpace(rec.RollbackOfRunID) == "" {
		return
	}
	appliedIDs := make([]int64, 0, len(rec.Changes))
	for _, ch := range rec.Changes {
		if ch.Status == "applied" && ch.AccountID > 0 {
			appliedIDs = append(appliedIDs, ch.AccountID)
		}
	}
	if len(appliedIDs) == 0 {
		return
	}
	targetID := strings.TrimSpace(rec.RollbackOfRunID)
	tr, ok := byTarget[targetID]
	if !ok {
		tr = &auditRollbackTracker{
			runIDSet:   make(map[string]struct{}),
			accountMap: make(map[int64]string),
		}
		byTarget[targetID] = tr
	}
	if _, seen := tr.runIDSet[rec.RunID]; !seen && rec.RunID != "" {
		tr.runIDSet[rec.RunID] = struct{}{}
		tr.runIDs = append(tr.runIDs, rec.RunID)
	}
	for _, accID := range appliedIDs {
		if _, exists := tr.accountMap[accID]; !exists {
			tr.accountMap[accID] = rec.RunID
		}
	}
}

func isPriorityApplied(ch PriorityApplyChange) bool {
	if ch.PriorityApplied != nil {
		return *ch.PriorityApplied
	}
	return ch.Status == "applied" && ch.OldPriority != ch.NewPriority
}

func isSchedulableApplied(ch PriorityApplyChange) bool {
	if ch.SchedulableApplied != nil {
		return *ch.SchedulableApplied
	}
	return ch.Status == "applied" && (ch.SchedulableChanged ||
		(ch.OldSchedulable != nil && ch.NewSchedulable != nil && *ch.OldSchedulable != *ch.NewSchedulable))
}

func isRollbackableChange(ch PriorityApplyChange) bool {
	if ch.Status == "applied" && ch.PriorityApplied != nil && !*ch.PriorityApplied && (ch.SchedulableApplied == nil || !*ch.SchedulableApplied) {
		return false
	}
	return ch.AccountID > 0 && (ch.Status == "applied" ||
		(ch.Status == "partial_failed" && (isPriorityApplied(ch) || isSchedulableApplied(ch))))
}

func applyRollbackLinkMetadata(rec *PriorityAuditRecord, tr *auditRollbackTracker) {
	if rec == nil || tr == nil || len(tr.accountMap) == 0 {
		return
	}
	if len(tr.runIDs) > 0 {
		rec.RolledBackByRunID = tr.runIDs[0]
		rec.RolledBackByRunIDs = append([]string(nil), tr.runIDs...)
	}
	ids := make([]int64, 0, len(tr.accountMap))
	for id := range tr.accountMap {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	rec.RolledBackAccountIDs = ids

	appliedSet := make(map[int64]struct{})
	for _, ch := range rec.Changes {
		if isRollbackableChange(ch) {
			appliedSet[ch.AccountID] = struct{}{}
		}
	}
	if len(appliedSet) == 0 {
		return
	}
	allRolledBack := true
	for accID := range appliedSet {
		if _, ok := tr.accountMap[accID]; !ok {
			allRolledBack = false
			break
		}
	}
	if allRolledBack {
		rec.RollbackStatus = "full"
	} else {
		rec.RollbackStatus = "partial"
	}
}

// ListAudit returns up to limit recent audit entries in reverse chronological order (newest first),
// enriched with bidirectional rollback links from live rollback records.
func (s *Store) ListAudit(limit int) ([]PriorityAuditRecord, error) {
	res, err := s.ListAuditFiltered(AuditListOptions{Limit: limit})
	if err != nil {
		return nil, err
	}
	// Legacy Go callers also expect previews. The HTTP and rollback paths only read the live log.
	s.auditMu.Lock()
	defer s.auditMu.Unlock()
	lines, e := readNonEmptyLines(s.DryRunPath())
	if e != nil && !errors.Is(e, os.ErrNotExist) {
		return nil, e
	}
	if len(lines) == 0 {
		return res.Entries, nil
	}
	for i := len(lines) - 1; i >= 0; i-- {
		var rec PriorityAuditRecord
		if json.Unmarshal(lines[i], &rec) == nil {
			sanitizeAuditRecord(&rec)
			res.Entries = append(res.Entries, rec)
		}
	}
	sort.SliceStable(res.Entries, func(i, j int) bool {
		a, _ := time.Parse(time.RFC3339Nano, res.Entries[i].ExecutedAt)
		b, _ := time.Parse(time.RFC3339Nano, res.Entries[j].ExecutedAt)
		return a.After(b)
	})
	return res.Entries[:min(res.Limit, len(res.Entries))], nil
}

// ListAuditFiltered returns paginated audit entries in reverse chronological order (newest first),
// optionally filtered by trigger ("all"|"auto"|"manual"|"rollback"), while always populating
// bidirectional rollback metadata (rolled_back_by_run_id / rollback_status).
func (s *Store) ListAuditFiltered(opts AuditListOptions) (AuditListResult, error) {
	limit := opts.Limit
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	offset := opts.Offset
	if offset < 0 {
		offset = 0
	}
	trigger := strings.ToLower(strings.TrimSpace(opts.Trigger))
	if trigger == "" {
		trigger = "all"
	}

	s.auditMu.Lock()
	defer s.auditMu.Unlock()

	hb := &AuditHeartbeatInfo{AuditMaxBytes: s.maxAuditBytes, AuditMaxLines: s.maxAuditLines}
	lines, err := readNonEmptyLines(s.AuditPath())
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return AuditListResult{ChangesOnly: opts.ChangesOnly, GuardTag: opts.GuardTag, Heartbeat: hb,
				Limit:     limit,
				Offset:    offset,
				Trigger:   trigger,
				AccountID: opts.AccountID,
				Entries:   []PriorityAuditRecord{},
			}, nil
		}
		return AuditListResult{}, fmt.Errorf("read audit log: %w", err)
	}

	hb.AuditLineCount = len(lines)
	if fi, e := os.Stat(s.AuditPath()); e == nil {
		hb.AuditFileBytes = fi.Size()
	}
	var earliest, latest time.Time
	tags := make(map[string]struct{})
	if opts.GuardTag != "" {
		for _, t := range strings.Split(opts.GuardTag, ",") {
			tags[t] = struct{}{}
		}
	}
	rollbacksByTarget := make(map[string]*auditRollbackTracker)
	out := make([]PriorityAuditRecord, 0, minInt(limit, len(lines)))
	totalAvailable := 0

	for i := len(lines) - 1; i >= 0; i-- {
		var rec PriorityAuditRecord
		if err := json.Unmarshal(lines[i], &rec); err != nil {
			slog.Warn("skipping corrupt audit record", "line", i+1)
			continue
		}
		// Always observe live rollback records before trigger filtering so target entries
		// in filtered views (e.g. trigger=manual/auto) retain accurate rollback status links.
		recordRollbackTracker(rollbacksByTarget, rec)
		if t, e := time.Parse(time.RFC3339Nano, rec.ExecutedAt); e == nil {
			if earliest.IsZero() || t.Before(earliest) {
				earliest = t
			}
			if t.After(latest) {
				latest = t
			}
		}
		if opts.ChangesOnly && (rec.DryRun || rec.Trigger == "auto" && rec.Summary.Applied+rec.Summary.Failed+rec.Summary.PartialFailed == 0 && len(rec.PersistenceWarnings) == 0 && !hasLiveChanges(rec)) {
			continue
		}

		if opts.AccountID != nil || opts.GuardTag != "" {
			match := false
			for _, ch := range rec.Changes {
				if (opts.AccountID == nil || ch.AccountID == *opts.AccountID) && (opts.GuardTag == "" || matchesGuard(ch, tags)) {
					match = true
					break
				}
			}
			if !match {
				continue
			}
		}
		if trigger != "all" && !strings.EqualFold(strings.TrimSpace(rec.Trigger), trigger) {
			continue
		}
		if totalAvailable >= offset && len(out) < limit {
			applyRollbackLinkMetadata(&rec, rollbacksByTarget[rec.RunID])
			sanitizeAuditRecord(&rec)
			out = append(out, rec)
		}
		totalAvailable++
	}

	hb.RetentionSpanHours = round2(latest.Sub(earliest).Hours())
	return AuditListResult{Heartbeat: hb, ChangesOnly: opts.ChangesOnly, GuardTag: opts.GuardTag,
		Limit:          limit,
		Offset:         offset,
		Trigger:        trigger,
		AccountID:      opts.AccountID,
		TotalReturned:  len(out),
		TotalAvailable: totalAvailable,
		HasMore:        offset+len(out) < totalAvailable,
		Entries:        out,
	}, nil
}

// GetAuditByRunID reverse-scans priority-audit.jsonl to quickly locate the latest record
// matching runID, enriched with any newer live rollback association metadata.
func (s *Store) GetAuditByRunID(runID string) (*PriorityAuditRecord, bool, error) {
	st, err := s.GetRollbackState(runID)
	if err != nil {
		return nil, false, err
	}
	if st == nil || st.Target == nil {
		return nil, false, nil
	}
	return st.Target, true, nil
}

// GetRollbackState reverse-scans priority-audit.jsonl under auditMu to locate targetRunID
// and collect all newer live rollback records that successfully restored accounts from it.
// Returns (nil, nil) if targetRunID is not found.
func (s *Store) GetRollbackState(targetRunID string) (*AuditRollbackState, error) {
	targetRunID = strings.TrimSpace(targetRunID)
	if targetRunID == "" {
		return nil, nil
	}

	quotedNeedle, err := json.Marshal(targetRunID)
	if err != nil {
		return nil, fmt.Errorf("encode run_id needle: %w", err)
	}

	s.auditMu.Lock()
	defer s.auditMu.Unlock()

	lines, err := readNonEmptyLines(s.AuditPath())
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("read audit log: %w", err)
	}

	byTarget := make(map[string]*auditRollbackTracker)
	for i := len(lines) - 1; i >= 0; i-- {
		if !bytes.Contains(lines[i], quotedNeedle) {
			continue
		}
		var rec PriorityAuditRecord
		if err := json.Unmarshal(lines[i], &rec); err != nil {
			slog.Warn("skipping corrupt audit record", "line", i+1)
			continue
		}
		if rec.RunID == targetRunID {
			sanitizeAuditRecord(&rec)
			tr := byTarget[targetRunID]
			applyRollbackLinkMetadata(&rec, tr)
			state := &AuditRollbackState{
				Target:             &rec,
				RolledBackAccounts: make(map[int64]string),
			}
			if tr != nil {
				state.RollbackRunIDs = append([]string(nil), tr.runIDs...)
				for accID, rbRunID := range tr.accountMap {
					state.RolledBackAccounts[accID] = rbRunID
				}
			}
			return state, nil
		}
		if rec.RollbackOfRunID == targetRunID {
			recordRollbackTracker(byTarget, rec)
		}
	}
	return nil, nil
}

// -----------------------------------------------------------------------------
// Manual / External Latency Samples (PLUGIN_DATA_DIR/latency-samples.json)
// -----------------------------------------------------------------------------

// LoadLatencySamples reads PLUGIN_DATA_DIR/latency-samples.json or returns an empty structure.
func (s *Store) LoadLatencySamples() (LatencySamplesFile, error) {
	s.samplesMu.Lock()
	defer s.samplesMu.Unlock()

	return s.loadLatencySamplesLocked()
}

func (s *Store) loadLatencySamplesLocked() (LatencySamplesFile, error) {
	raw, err := os.ReadFile(s.LatencySamplesPath())
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return LatencySamplesFile{
				SchemaVersion:    storeSchemaVersion,
				SamplesByAccount: make(map[string][]ManualLatencySample),
			}, nil
		}
		return LatencySamplesFile{}, fmt.Errorf("read latency samples: %w", err)
	}
	var file LatencySamplesFile
	if err := json.Unmarshal(raw, &file); err != nil {
		return LatencySamplesFile{}, fmt.Errorf("parse latency samples: %w", err)
	}
	if file.SchemaVersion == 0 {
		file.SchemaVersion = storeSchemaVersion
	}
	if file.SamplesByAccount == nil {
		file.SamplesByAccount = make(map[string][]ManualLatencySample)
	}
	return file, nil
}

// AddLatencySamples merges, validates, retains (7d / max 100 per account), and atomically writes
// PLUGIN_DATA_DIR/latency-samples.json. Returns the number of accepted samples.
func (s *Store) AddLatencySamples(samples []ManualLatencySample, now time.Time) (int, error) {
	return s.AddLatencySamplesIfGen(s.PurgeGen(), samples, now)
}

// AddLatencySamplesIfGen merges and writes latency samples only when purgeGen == gen.
func (s *Store) AddLatencySamplesIfGen(gen uint64, samples []ManualLatencySample, now time.Time) (int, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}

	s.samplesMu.Lock()
	defer s.samplesMu.Unlock()

	if s.purgeGen.Load() != gen {
		return 0, ErrStorePurged
	}

	file, err := s.loadLatencySamplesLocked()
	if err != nil {
		return 0, err
	}

	cutoff := now.Add(-time.Duration(maxSampleRetentionDays) * 24 * time.Hour)
	accepted := 0

	for _, sample := range samples {
		if sample.AccountID <= 0 {
			continue
		}
		if sample.LatencyMs < 0 || sample.LatencyMs > 300000 {
			continue
		}
		if sample.TestedAt.IsZero() {
			sample.TestedAt = now
		} else {
			sample.TestedAt = sample.TestedAt.UTC()
		}
		if sample.TestedAt.Before(cutoff) {
			continue
		}
		sample.Status = normalizeSampleStatus(sample.Status)
		if strings.TrimSpace(sample.Source) == "" {
			sample.Source = LatencySourceManualSample
		}
		key := strconv.FormatInt(sample.AccountID, 10)
		file.SamplesByAccount[key] = append(file.SamplesByAccount[key], sample)
		accepted++
	}

	// Retention & per-account ring truncation
	for key, list := range file.SamplesByAccount {
		kept := make([]ManualLatencySample, 0, len(list))
		for _, item := range list {
			if !item.TestedAt.Before(cutoff) {
				kept = append(kept, item)
			}
		}
		if len(kept) == 0 {
			delete(file.SamplesByAccount, key)
			continue
		}
		sort.Slice(kept, func(i, j int) bool {
			return kept[i].TestedAt.After(kept[j].TestedAt)
		})
		if len(kept) > maxSamplesPerAccount {
			kept = kept[:maxSamplesPerAccount]
		}
		file.SamplesByAccount[key] = kept
	}

	file.SchemaVersion = storeSchemaVersion
	file.UpdatedAt = now

	data, err := json.MarshalIndent(file, "", "  ")
	if err != nil {
		return 0, fmt.Errorf("marshal latency samples: %w", err)
	}
	if err := atomicWriteFile(s.LatencySamplesPath(), append(data, '\n')); err != nil {
		return 0, err
	}
	return accepted, nil
}

// PurgeAll deletes all isolated scoring data & latency samples (called on uninstall purge=true)
// and bumps purgeGen so in-flight writers cannot resurrect deleted directories or files.
// Lock order: stateMu -> dailyMu -> auditMu -> samplesMu -> secretMu.
func (s *Store) PurgeAll() error {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	s.dailyMu.Lock()
	defer s.dailyMu.Unlock()
	s.auditMu.Lock()
	defer s.auditMu.Unlock()
	s.samplesMu.Lock()
	defer s.samplesMu.Unlock()
	s.secretMu.Lock()
	defer s.secretMu.Unlock()

	s.purgeGen.Add(1)
	_ = os.RemoveAll(s.scoringDir)
	_ = os.Remove(s.LatencySamplesPath())
	clear(s.dailyDateCache)
	s.dryRunWindow = newDryRunWindow()
	s.auditLineCount = 0
	s.auditLineCountKnown = false
	s.auditLastSize = 0
	return nil
}

func normalizeSampleStatus(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", "ok", "success":
		return "success"
	case "timeout":
		return "timeout"
	case "error":
		return "error"
	default:
		return "failed"
	}
}

func atomicWriteFile(target string, data []byte) error {
	return atomicWriteFileMode(target, data, 0o644)
}

func atomicWriteFileMode(target string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(target)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create dir for %s: %w", target, err)
	}
	f, err := os.CreateTemp(dir, filepath.Base(target)+".tmp.*")
	if err != nil {
		return fmt.Errorf("create temp file for %s: %w", target, err)
	}
	tmp := f.Name()
	committed := false
	defer func() {
		if !committed {
			_ = os.Remove(tmp)
		}
	}()
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return fmt.Errorf("write temp file %s: %w", tmp, err)
	}
	if err := f.Chmod(perm); err != nil {
		_ = f.Close()
		return fmt.Errorf("chmod temp file %s: %w", tmp, err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return fmt.Errorf("sync temp file %s: %w", tmp, err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("close temp file %s: %w", tmp, err)
	}
	if err := os.Rename(tmp, target); err != nil {
		return fmt.Errorf("commit atomic file %s: %w", target, err)
	}
	committed = true
	syncDirBestEffort(dir)
	return nil
}

func syncDirBestEffort(dir string) {
	d, err := os.Open(dir)
	if err != nil {
		return
	}
	_ = d.Sync()
	_ = d.Close()
}

func readNonEmptyLines(path string) ([][]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	var lines [][]byte
	scanner := bufio.NewScanner(f)
	// Allow audit lines up to 4 MiB (large pool apply diffs)
	scanner.Buffer(make([]byte, 0, 64*1024), maxAuditLineBytes)
	for scanner.Scan() {
		trimmed := bytes.TrimSpace(scanner.Bytes())
		if len(trimmed) == 0 {
			continue
		}
		cp := make([]byte, len(trimmed))
		copy(cp, trimmed)
		lines = append(lines, cp)
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	return lines, nil
}

// readTimeline observes rollbacks even outside the requested window. Each file is scanned once.
func (s *Store) readTimeline(out *AccountCausalTimelineResponse, since time.Time) (bool, error) {
	s.auditMu.Lock()
	defer s.auditMu.Unlock()
	lines, err := readNonEmptyLines(s.AuditPath())
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	byTarget := map[string]*auditRollbackTracker{}
	found := false
	for i := len(lines) - 1; i >= 0; i-- {
		var rec PriorityAuditRecord
		if json.Unmarshal(lines[i], &rec) != nil || rec.DryRun {
			continue
		}
		recordRollbackTracker(byTarget, rec)
		for _, ch := range rec.Changes {
			if ch.AccountID != out.AccountID || ch.Status == "skipped" || ch.Status == "dry_run" {
				continue
			}
			found = true
			if out.AccountName == "" {
				out.AccountName = ch.AccountName
			}
			t, e := time.Parse(time.RFC3339Nano, rec.ExecutedAt)
			if e != nil || t.Before(since) {
				continue
			}
			var rolled string
			if tr := byTarget[rec.RunID]; tr != nil {
				rolled = tr.accountMap[ch.AccountID]
			}
			out.Events = append(out.Events, timelineEvent(rec, ch, rolled))
		}
	}
	sort.SliceStable(out.Events, func(i, j int) bool {
		a, _ := time.Parse(time.RFC3339Nano, out.Events[i].ExecutedAt)
		b, _ := time.Parse(time.RFC3339Nano, out.Events[j].ExecutedAt)
		return a.After(b)
	})
	out.TotalEventsInWindow = len(out.Events)
	if len(out.Events) > out.Limit {
		out.HasMore = true
		out.Events = out.Events[:out.Limit]
	}
	return found, nil
}
