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
	"time"
)

const (
	storeSchemaVersion     = 1
	maxAuditLines          = 5000
	keepAuditLines         = 2500
	maxAuditBytes          = 5 * 1024 * 1024 // 5 MiB
	maxSamplesPerAccount   = 100
	maxSampleRetentionDays = 7
	statePruneInactiveDays = 30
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

	// Configurable limits (overridable in unit tests)
	maxAuditLines  int
	keepAuditLines int
	maxAuditBytes  int64

	// Lightweight (mtime, size) summary cache for ListDailyDates, guarded by dailyMu.
	dailyDateCache  map[string]dailyDateCacheEntry
	dailyCacheReads int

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
	return &Store{
		dataDir:        absRoot,
		scoringDir:     scoringDir,
		dailyDir:       dailyDir,
		maxAuditLines:  maxAuditLines,
		keepAuditLines: keepAuditLines,
		maxAuditBytes:  maxAuditBytes,
		dailyDateCache: make(map[string]dailyDateCacheEntry),
	}, nil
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
	s.secretMu.Lock()
	defer s.secretMu.Unlock()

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

func parseScoringState(raw []byte) (ScoringStateFile, error) {
	var st ScoringStateFile
	if err := json.Unmarshal(raw, &st); err != nil {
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

func (s *Store) loadStateDetailed() (st ScoringStateFile, recoveredFromBackup bool, primaryErr error, err error) {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()

	raw, readErr := os.ReadFile(s.StatePath())
	if readErr == nil {
		parsed, parseErr := parseScoringState(raw)
		if parseErr == nil {
			return parsed, false, nil, nil
		}
		// Primary state.json failed JSON parsing; attempt recovery from state.json.bak
		// so critical durable flags (e.g. CircuitBrokenByPlugin=true) are not silently lost.
		if bakRaw, bakReadErr := os.ReadFile(s.StateBackupPath()); bakReadErr == nil {
			if bakSt, bakParseErr := parseScoringState(bakRaw); bakParseErr == nil {
				return bakSt, true, parseErr, nil
			}
		}
		return ScoringStateFile{}, false, parseErr, fmt.Errorf("parse scoring state: %w", parseErr)
	}

	if errors.Is(readErr, os.ErrNotExist) {
		if bakRaw, bakReadErr := os.ReadFile(s.StateBackupPath()); bakReadErr == nil {
			if bakSt, bakParseErr := parseScoringState(bakRaw); bakParseErr == nil {
				return bakSt, true, readErr, nil
			}
		}
		return ScoringStateFile{
			SchemaVersion: storeSchemaVersion,
			Accounts:      make(map[string]AccountScoringState),
		}, false, nil, nil
	}

	if bakRaw, bakReadErr := os.ReadFile(s.StateBackupPath()); bakReadErr == nil {
		if bakSt, bakParseErr := parseScoringState(bakRaw); bakParseErr == nil {
			return bakSt, true, readErr, nil
		}
	}
	return ScoringStateFile{}, false, readErr, fmt.Errorf("read scoring state: %w", readErr)
}

// LoadState reads PLUGIN_DATA_DIR/scoring/state.json, automatically falling back to
// state.json.bak if the primary file is corrupted, or returns an initialized empty state.
func (s *Store) LoadState() (ScoringStateFile, error) {
	st, recovered, primaryErr, err := s.loadStateDetailed()
	if recovered {
		slog.Warn("corrupt or missing scoring state.json; recovered from state.json.bak",
			"state_path", s.StatePath(),
			"backup_path", s.StateBackupPath(),
			"primary_error", primaryErr,
		)
	}
	return st, err
}

// SaveState atomically persists PLUGIN_DATA_DIR/scoring/state.json (preserving the previous valid
// snapshot in state.json.bak first) and lazily prunes entries unseen for > 30 days.
func (s *Store) SaveState(st ScoringStateFile) error {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()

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
	if rep.SchemaVersion < dailyReportSchemaVersion {
		return nil, false, nil
	}
	if tz != "" && rep.Timezone != "" && rep.Timezone != tz {
		return nil, false, nil
	}
	return &rep, true, nil
}

// SaveDailyReport atomically writes PLUGIN_DATA_DIR/scoring/daily/YYYY-MM-DD.json
// and enforces retentionDays cleanup.
func (s *Store) SaveDailyReport(rep *DailyReport, retentionDays int) error {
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

// AppendAudit appends one JSONL audit record and atomically compacts the file
// when line count or byte size exceeds configured bounds.
func (s *Store) AppendAudit(rec PriorityAuditRecord) error {
	line, err := json.Marshal(rec)
	if err != nil {
		return fmt.Errorf("marshal audit record: %w", err)
	}
	line = append(line, '\n')

	s.auditMu.Lock()
	defer s.auditMu.Unlock()

	if err := os.MkdirAll(s.scoringDir, 0o755); err != nil {
		return fmt.Errorf("create scoring dir: %w", err)
	}

	path := s.AuditPath()
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return fmt.Errorf("open audit log: %w", err)
	}
	if _, err := f.Write(line); err != nil {
		_ = f.Close()
		return fmt.Errorf("append audit log: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("close audit log: %w", err)
	}

	return s.compactAuditIfNeededLocked(path, int64(len(line)))
}

func (s *Store) compactAuditIfNeededLocked(path string, appendedBytes int64) error {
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

// ListAudit returns up to limit recent audit entries in reverse chronological order (newest first).
func (s *Store) ListAudit(limit int) ([]PriorityAuditRecord, error) {
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}

	s.auditMu.Lock()
	defer s.auditMu.Unlock()

	lines, err := readNonEmptyLines(s.AuditPath())
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return []PriorityAuditRecord{}, nil
		}
		return nil, fmt.Errorf("read audit log: %w", err)
	}

	out := make([]PriorityAuditRecord, 0, minInt(limit, len(lines)))
	for i := len(lines) - 1; i >= 0 && len(out) < limit; i-- {
		var rec PriorityAuditRecord
		if err := json.Unmarshal(lines[i], &rec); err != nil {
			continue
		}
		out = append(out, rec)
	}
	return out, nil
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
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}

	s.samplesMu.Lock()
	defer s.samplesMu.Unlock()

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
// and recreates empty scoring/daily directory.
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

	_ = os.RemoveAll(s.scoringDir)
	_ = os.Remove(s.LatencySamplesPath())
	clear(s.dailyDateCache)
	s.auditLineCount = 0
	s.auditLineCountKnown = false
	s.auditLastSize = 0
	return os.MkdirAll(s.dailyDir, 0o755)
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
	// Allow audit lines up to 2 MiB (large pool apply diffs)
	scanner.Buffer(make([]byte, 0, 64*1024), 2*1024*1024)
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
