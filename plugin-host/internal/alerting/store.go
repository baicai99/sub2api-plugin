package alerting

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	alertsDirName       = "alerts"
	channelsFileName    = "channels.json"
	policyFileName      = "policy.json"
	stateFileName       = "state.json"
	stateBackupFileName = "state.json.bak"
	historyFileName     = "history.jsonl"

	dirPerm        = 0o700
	secretFilePerm = 0o600
	publicFilePerm = 0o644
)

// Store manages isolated disk persistence under PLUGIN_DATA_DIR/alerts/.
// Lock order: channelsMu -> policyMu -> stateMu -> historyMu.
type Store struct {
	alertsDir string

	purgeGen atomic.Uint64

	channelsMu       sync.Mutex
	policyMu         sync.Mutex
	stateMu          sync.Mutex
	lastStateSaveSeq uint64
	historyMu        sync.Mutex
}

// NewStore validates and caches PLUGIN_DATA_DIR/alerts without creating empty directories upfront.
func NewStore(pluginDataDir string) (*Store, error) {
	dir := strings.TrimSpace(pluginDataDir)
	if dir == "" {
		return nil, errors.New("plugin data dir must not be empty")
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, fmt.Errorf("resolve plugin data dir: %w", err)
	}
	return &Store{
		alertsDir: filepath.Join(abs, alertsDirName),
	}, nil
}

func (s *Store) AlertsDir() string       { return s.alertsDir }
func (s *Store) ChannelsPath() string    { return filepath.Join(s.alertsDir, channelsFileName) }
func (s *Store) PolicyPath() string      { return filepath.Join(s.alertsDir, policyFileName) }
func (s *Store) StatePath() string       { return filepath.Join(s.alertsDir, stateFileName) }
func (s *Store) StateBackupPath() string { return filepath.Join(s.alertsDir, stateBackupFileName) }
func (s *Store) HistoryPath() string     { return filepath.Join(s.alertsDir, historyFileName) }
func (s *Store) PurgeGen() uint64        { return s.purgeGen.Load() }

func (s *Store) ensureDir() error {
	if err := os.MkdirAll(s.alertsDir, dirPerm); err != nil {
		return fmt.Errorf("create alerts dir: %w", err)
	}
	if err := os.Chmod(s.alertsDir, dirPerm); err != nil {
		return fmt.Errorf("chmod alerts dir: %w", err)
	}
	return nil
}

// PurgeAll completely removes PLUGIN_DATA_DIR/alerts and all files inside it without recreating empty dirs.
func (s *Store) PurgeAll() error {
	s.channelsMu.Lock()
	defer s.channelsMu.Unlock()
	s.policyMu.Lock()
	defer s.policyMu.Unlock()
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	s.historyMu.Lock()
	defer s.historyMu.Unlock()

	s.purgeGen.Add(1)
	s.lastStateSaveSeq = 0
	if err := os.RemoveAll(s.alertsDir); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("purge alerts directory: %w", err)
	}
	return nil
}

// -----------------------------------------------------------------------------
// Channels (0600)
// -----------------------------------------------------------------------------

func (s *Store) LoadChannels() ([]Channel, error) {
	s.channelsMu.Lock()
	defer s.channelsMu.Unlock()

	raw, err := os.ReadFile(s.ChannelsPath())
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return []Channel{}, nil
		}
		return nil, fmt.Errorf("read channels.json: %w", err)
	}
	var file ChannelsFile
	if err := json.Unmarshal(raw, &file); err != nil {
		return nil, fmt.Errorf("parse channels.json: %w", err)
	}
	if file.Channels == nil {
		return []Channel{}, nil
	}
	// A legacy wildcard subscribed to the nine pre-model events only.
	for i := range file.Channels {
		if len(file.Channels[i].Events) == 0 {
			for _, event := range AllRuntimeEventTypes {
				if !IsModelHealthDomainEventType(event) {
					file.Channels[i].Events = append(file.Channels[i].Events, event)
				}
			}
		}
	}
	return file.Channels, nil
}

func (s *Store) SaveChannels(channels []Channel) error {
	s.channelsMu.Lock()
	defer s.channelsMu.Unlock()

	if err := s.ensureDir(); err != nil {
		return err
	}
	if channels == nil {
		channels = []Channel{}
	}
	file := ChannelsFile{
		SchemaVersion: SchemaVersion,
		UpdatedAt:     time.Now().UTC(),
		Channels:      channels,
	}
	raw, err := json.MarshalIndent(file, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal channels.json: %w", err)
	}
	raw = append(raw, '\n')
	return atomicWriteFileMode(s.ChannelsPath(), raw, secretFilePerm)
}

// -----------------------------------------------------------------------------
// Policy (0644)
// -----------------------------------------------------------------------------

func (s *Store) LoadPolicy() (PolicyConfig, error) {
	s.policyMu.Lock()
	defer s.policyMu.Unlock()

	raw, err := os.ReadFile(s.PolicyPath())
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return DefaultPolicy(), nil
		}
		return DefaultPolicy(), fmt.Errorf("read policy.json: %w", err)
	}
	p := DefaultPolicy()
	if err := json.Unmarshal(raw, &p); err != nil {
		return DefaultPolicy(), fmt.Errorf("parse policy.json: %w", err)
	}
	if err := validateModelRuleJSON(raw); err != nil {
		return DefaultPolicy(), err
	}
	if err := validateModelHealthRules(&p); err != nil {
		return DefaultPolicy(), err
	}
	if err := validateStormPolicy(&p); err != nil {
		return DefaultPolicy(), err
	}
	if err := validateFinOpsRules(&p); err != nil {
		return DefaultPolicy(), err
	}
	if p.PolicyVersion < 1 {
		p.PolicyVersion = 1
	}
	p.SchemaVersion = SchemaVersion
	if p.BatchAggregate == nil {
		agg := true
		p.BatchAggregate = &agg
	}
	return p, nil
}

func (s *Store) SavePolicy(p PolicyConfig) error {
	s.policyMu.Lock()
	defer s.policyMu.Unlock()

	if err := s.ensureDir(); err != nil {
		return err
	}
	if p.PolicyVersion < 1 {
		p.PolicyVersion = 1
	}
	p.SchemaVersion = SchemaVersion
	if p.UpdatedAt.IsZero() {
		p.UpdatedAt = time.Now().UTC()
	}
	raw, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal policy.json: %w", err)
	}
	raw = append(raw, '\n')
	return atomicWriteFileMode(s.PolicyPath(), raw, publicFilePerm)
}

// -----------------------------------------------------------------------------
// State (0644) + state.json.bak recovery
// -----------------------------------------------------------------------------

func parseStateFile(raw []byte) (StateFile, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return StateFile{}, errors.New("empty or null state.json")
	}
	var st StateFile
	if err := json.Unmarshal(trimmed, &st); err != nil {
		return StateFile{}, err
	}
	if st.Entities == nil {
		st.Entities = make(map[string]EntityAlertState)
	}
	if st.HourlySentTimestamps == nil {
		st.HourlySentTimestamps = []time.Time{}
	}
	if st.SchemaVersion == 0 {
		st.SchemaVersion = SchemaVersion
	}
	return st, nil
}

func (s *Store) LoadState(logger *slog.Logger) StateFile {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()

	if logger == nil {
		logger = slog.Default()
	}

	raw, readErr := os.ReadFile(s.StatePath())
	if readErr == nil {
		if parsed, parseErr := parseStateFile(raw); parseErr == nil {
			return parsed
		} else {
			if bakRaw, bakErr := os.ReadFile(s.StateBackupPath()); bakErr == nil {
				if bakParsed, bakParseErr := parseStateFile(bakRaw); bakParseErr == nil {
					logger.Warn("corrupt or missing alerts state.json; recovered from state.json.bak",
						"state_path", s.StatePath(), "backup_path", s.StateBackupPath(), "primary_error", parseErr)
					return bakParsed
				}
			}
			logger.Warn("alerts state.json and backup both unreadable; starting with empty state", "error", parseErr)
			return NewEmptyStateFile()
		}
	}

	if bakRaw, bakErr := os.ReadFile(s.StateBackupPath()); bakErr == nil {
		if bakParsed, bakParseErr := parseStateFile(bakRaw); bakParseErr == nil {
			logger.Warn("corrupt or missing alerts state.json; recovered from state.json.bak",
				"state_path", s.StatePath(), "backup_path", s.StateBackupPath(), "primary_error", readErr)
			return bakParsed
		}
	}
	if !errors.Is(readErr, os.ErrNotExist) {
		logger.Warn("failed to read alerts state.json; starting with empty state", "error", readErr)
	}
	return NewEmptyStateFile()
}

func (s *Store) SaveState(st StateFile, now time.Time) error {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()

	return s.saveStateLocked(st, now)
}

// SaveStateIfGen persists state.json only if purgeGen still matches gen (prevents post-PurgeAll dir recreation).
func (s *Store) SaveStateIfGen(gen uint64, st StateFile, now time.Time) error {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()

	if s.purgeGen.Load() != gen {
		return nil
	}
	return s.saveStateLocked(st, now)
}

// SaveStateIfGenSeq persists state.json only if purgeGen matches gen and seq is strictly newer than last written seq.
func (s *Store) SaveStateIfGenSeq(gen, seq uint64, st StateFile, now time.Time) error {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()

	if s.purgeGen.Load() != gen {
		return nil
	}
	if seq != 0 && seq <= s.lastStateSaveSeq {
		return nil
	}
	if err := s.saveStateLocked(st, now); err != nil {
		return err
	}
	if seq > s.lastStateSaveSeq {
		s.lastStateSaveSeq = seq
	}
	return nil
}

// The caller owns the map or holds Engine.mu. Keep pending confirmations,
// firing episodes and recent cooldown history, but discard unconfirmed noise.
func pruneEntity(st EntityAlertState, cutoff time.Time) bool {
	if st.State != EntityStateOK || st.PendingConfirmTicks != 0 {
		return false
	}
	return !st.LastEvaluatedAt.IsZero() && st.LastEvaluatedAt.Before(cutoff) ||
		IsModelHealthDomainEventType(st.EventType) && st.FireCount == 0 && st.FirstFiredAt == nil && st.LastNotifiedAt == nil && !st.NotifiedInEpisode
}

func (s *Store) saveStateLocked(st StateFile, now time.Time) error {
	if err := s.ensureDir(); err != nil {
		return err
	}

	nowUTC := now.UTC()
	st.SchemaVersion = SchemaVersion
	st.UpdatedAt = nowUTC

	// Prune hourly timestamps older than 1h
	hourCutoff := nowUTC.Add(-time.Hour)
	keptHours := make([]time.Time, 0, len(st.HourlySentTimestamps))
	for _, ts := range st.HourlySentTimestamps {
		if ts.After(hourCutoff) {
			keptHours = append(keptHours, ts.UTC())
		}
	}
	sort.Slice(keptHours, func(i, j int) bool { return keptHours[i].Before(keptHours[j]) })
	st.HourlySentTimestamps = keptHours

	// Prune resolved/ok entities older than 7 days
	entityCutoff := nowUTC.Add(-time.Duration(StatePruneDays) * 24 * time.Hour)
	if st.Entities == nil {
		st.Entities = make(map[string]EntityAlertState)
	} else {
		for k, v := range st.Entities {
			if pruneEntity(v, entityCutoff) {
				delete(st.Entities, k)
			}
		}
	}

	// Backup previous valid state.json before replacing
	if oldRaw, err := os.ReadFile(s.StatePath()); err == nil && len(bytes.TrimSpace(oldRaw)) > 0 {
		if _, parseErr := parseStateFile(oldRaw); parseErr == nil {
			_ = atomicWriteFileMode(s.StateBackupPath(), oldRaw, publicFilePerm)
		}
	}

	raw, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal state.json: %w", err)
	}
	raw = append(raw, '\n')
	return atomicWriteFileMode(s.StatePath(), raw, publicFilePerm)
}

// -----------------------------------------------------------------------------
// History (history.jsonl, 0644, atomic compaction >1000 lines or >4MiB)
// -----------------------------------------------------------------------------

func (s *Store) AppendHistory(entry HistoryEntry) error {
	s.historyMu.Lock()
	defer s.historyMu.Unlock()

	return s.appendHistoryLocked(entry)
}

// AppendHistoryIfGen appends to history.jsonl only if purgeGen still matches gen.
func (s *Store) AppendHistoryIfGen(gen uint64, entry HistoryEntry) error {
	s.historyMu.Lock()
	defer s.historyMu.Unlock()

	if s.purgeGen.Load() != gen {
		return nil
	}
	return s.appendHistoryLocked(entry)
}

func (s *Store) appendHistoryLocked(entry HistoryEntry) error {
	if err := s.ensureDir(); err != nil {
		return err
	}
	if entry.Timestamp.IsZero() {
		entry.Timestamp = time.Now().UTC()
	} else {
		entry.Timestamp = entry.Timestamp.UTC()
	}
	// Defense-in-depth sanitization before writing to history.jsonl.
	entry.ErrorMessage = TruncateUTF8(SanitizeText(entry.ErrorMessage), MaxHistoryErrorBytes)
	entry.ResponseExcerpt = TruncateUTF8(SanitizeText(entry.ResponseExcerpt), MaxResponseExcerptBytes)
	entry.Title = SanitizeText(entry.Title)

	line, err := json.Marshal(entry)
	if err != nil {
		return fmt.Errorf("marshal history entry: %w", err)
	}
	line = append(line, '\n')

	f, err := os.OpenFile(s.HistoryPath(), os.O_CREATE|os.O_WRONLY|os.O_APPEND, publicFilePerm)
	if err != nil {
		return fmt.Errorf("open history.jsonl: %w", err)
	}
	if _, err := f.Write(line); err != nil {
		_ = f.Close()
		return fmt.Errorf("append history.jsonl: %w", err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return fmt.Errorf("sync history.jsonl: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("close history.jsonl: %w", err)
	}

	return s.compactHistoryIfNeededLocked()
}

func (s *Store) compactHistoryIfNeededLocked() error {
	info, err := os.Stat(s.HistoryPath())
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	lines, err := readRawHistoryLines(s.HistoryPath())
	if err != nil {
		return err
	}
	if len(lines) <= MaxHistoryEntries && info.Size() <= MaxHistoryBytes {
		return nil
	}

	// Retain newest entries up to CompactHistoryMaxEntries and CompactHistoryMaxBytes.
	startIdx := 0
	if len(lines) > CompactHistoryMaxEntries {
		startIdx = len(lines) - CompactHistoryMaxEntries
	}
	kept := lines[startIdx:]

	totalBytes := 0
	trimStart := len(kept)
	for i := len(kept) - 1; i >= 0; i-- {
		lineBytes := len(kept[i]) + 1
		if totalBytes+lineBytes > CompactHistoryMaxBytes && trimStart < len(kept) {
			break
		}
		totalBytes += lineBytes
		trimStart = i
	}
	kept = kept[trimStart:]

	var buf bytes.Buffer
	buf.Grow(totalBytes)
	for _, ln := range kept {
		buf.Write(ln)
		buf.WriteByte('\n')
	}
	return atomicWriteFileMode(s.HistoryPath(), buf.Bytes(), publicFilePerm)
}

func readRawHistoryLines(path string) ([][]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	defer f.Close()

	var lines [][]byte
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 64*1024), 1024*1024)
	for scanner.Scan() {
		raw := bytes.TrimSpace(scanner.Bytes())
		if len(raw) == 0 {
			continue
		}
		cp := make([]byte, len(raw))
		copy(cp, raw)
		lines = append(lines, cp)
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	return lines, nil
}

// ListHistory reads history.jsonl newest-first with exact filtering and pagination.
func (s *Store) ListHistory(filter HistoryFilter) (HistoryResponse, error) {
	s.historyMu.Lock()
	lines, err := readRawHistoryLines(s.HistoryPath())
	s.historyMu.Unlock()
	if err != nil {
		return HistoryResponse{}, fmt.Errorf("read history.jsonl: %w", err)
	}

	limit := filter.Limit
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	offset := filter.Offset
	if offset < 0 {
		offset = 0
	}

	evFilter := strings.ToLower(strings.TrimSpace(filter.EventType))
	if evFilter == "" {
		evFilter = "all"
	}
	sevFilter := strings.ToLower(strings.TrimSpace(filter.Severity))
	if sevFilter == "" {
		sevFilter = "all"
	}
	chFilter := strings.TrimSpace(filter.ChannelID)
	statusSet := make(map[string]bool, len(filter.Statuses))
	for _, st := range filter.Statuses {
		st = strings.ToLower(strings.TrimSpace(st))
		if st != "" && st != "all" {
			statusSet[st] = true
		}
	}
	statusRaw := strings.TrimSpace(filter.StatusRaw)
	if statusRaw == "" {
		statusRaw = "all"
	}

	matched := make([]HistoryEntry, 0, len(lines))
	// Iterate newest-first (file is append-only oldest->newest).
	for i := len(lines) - 1; i >= 0; i-- {
		var entry HistoryEntry
		if unmarshalErr := json.Unmarshal(lines[i], &entry); unmarshalErr != nil {
			continue
		}
		if evFilter != "all" && !entryMatchesEventType(entry, evFilter) {
			continue
		}
		if len(statusSet) > 0 && !statusSet[strings.ToLower(entry.Status)] {
			continue
		}
		if chFilter != "" && entry.ChannelID != chFilter {
			continue
		}
		if sevFilter != "all" && !strings.EqualFold(entry.Severity, sevFilter) {
			continue
		}
		matched = append(matched, entry)
	}

	total := len(matched)
	if offset > total {
		offset = total
	}
	end := offset + limit
	if end > total {
		end = total
	}
	page := matched[offset:end]
	if page == nil {
		page = []HistoryEntry{}
	}

	return HistoryResponse{
		Limit:         limit,
		Offset:        offset,
		Total:         total,
		TotalReturned: len(page),
		HasMore:       end < total,
		Filters: map[string]string{
			"event_type": evFilter,
			"status":     statusRaw,
			"channel_id": chFilter,
			"severity":   sevFilter,
		},
		Entries: page,
	}, nil
}

// ComputeRecentMetrics reads history.jsonl once to reconstruct per-channel last delivery and 24h failure count.
func (s *Store) ComputeRecentMetrics(now time.Time) (map[string]ChannelLastDelivery, int) {
	s.historyMu.Lock()
	lines, err := readRawHistoryLines(s.HistoryPath())
	s.historyMu.Unlock()
	if err != nil || len(lines) == 0 {
		return map[string]ChannelLastDelivery{}, 0
	}

	cutoff24h := now.UTC().Add(-24 * time.Hour)
	lastByCh := make(map[string]ChannelLastDelivery)
	failed24h := 0

	for i := len(lines) - 1; i >= 0; i-- {
		var entry HistoryEntry
		if json.Unmarshal(lines[i], &entry) != nil {
			continue
		}
		if entry.Timestamp.After(cutoff24h) && (entry.Status == StatusFailed || entry.Status == StatusBlockedSSRF) {
			failed24h++
		}
		if entry.ChannelID != "" {
			if _, exists := lastByCh[entry.ChannelID]; !exists {
				// Track real outbound attempts (sent / failed / blocked_ssrf) for last_delivery pill.
				if entry.Status == StatusSent || entry.Status == StatusFailed || entry.Status == StatusBlockedSSRF {
					lastByCh[entry.ChannelID] = ChannelLastDelivery{
						Status:       entry.Status,
						Timestamp:    entry.Timestamp,
						HTTPStatus:   entry.HTTPStatus,
						LatencyMs:    entry.LatencyMs,
						ErrorCode:    entry.ErrorCode,
						ErrorMessage: entry.ErrorMessage,
					}
				}
			}
		}
	}
	return lastByCh, failed24h
}

func entryMatchesEventType(entry HistoryEntry, target string) bool {
	if target == "finops" && IsFinOpsDomainEventType(entry.EventType) || target == "model_health" && IsModelHealthDomainEventType(entry.EventType) || strings.EqualFold(entry.EventType, target) {
		return true
	}
	for _, et := range entry.EventTypes {
		if target == "finops" && IsFinOpsDomainEventType(et) || target == "model_health" && IsModelHealthDomainEventType(et) || strings.EqualFold(et, target) {
			return true
		}
	}
	return false
}

// -----------------------------------------------------------------------------
// Crash-safe atomic file writer (CreateTemp -> Write -> Chmod -> Sync -> Close -> Rename)
// -----------------------------------------------------------------------------

func atomicWriteFileMode(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	base := filepath.Base(path)

	tmp, err := os.CreateTemp(dir, "."+base+".tmp-*")
	if err != nil {
		return fmt.Errorf("create temp file for %s: %w", base, err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("chmod temp file %s: %w", base, err)
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write temp file %s: %w", base, err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("sync temp file %s: %w", base, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp file %s: %w", base, err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return fmt.Errorf("rename temp file %s: %w", base, err)
	}
	cleanup = false
	syncDirBestEffort(dir)
	return nil
}

func syncDirBestEffort(dir string) {
	d, err := os.Open(dir)
	if err != nil {
		return
	}
	defer d.Close()
	_ = d.Sync()
}
