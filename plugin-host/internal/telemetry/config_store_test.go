package telemetry

import (
	"errors"
	"path/filepath"
	"testing"
)

func TestConfigStore_MaxPinned500AndAtomicUpdateE(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "account-quality.json")
	store, err := NewConfigStore(cfgPath)
	if err != nil {
		t.Fatal(err)
	}

	// 500 unique positive IDs allowed
	ids500 := make([]int64, MaxPinnedAccountIDs)
	for i := 0; i < MaxPinnedAccountIDs; i++ {
		ids500[i] = int64(i + 1)
	}
	updated, err := store.Update(func(cfg *AccountQualityConfig) {
		sc := cfg.EffectiveScoring()
		sc.Scheduling.PinnedAccountIDs = ids500
		cfg.Scoring = &sc
	})
	if err != nil {
		t.Fatalf("expected 500 pinned IDs to succeed, got %v", err)
	}
	if len(updated.EffectiveScoring().Scheduling.PinnedAccountIDs) != MaxPinnedAccountIDs {
		t.Fatalf("expected 500 pinned IDs, got %d", len(updated.EffectiveScoring().Scheduling.PinnedAccountIDs))
	}

	// 501st unique ID rejected and leaves in-memory + disk state intact
	_, err = store.Update(func(cfg *AccountQualityConfig) {
		sc := cfg.EffectiveScoring()
		sc.Scheduling.PinnedAccountIDs = append(sc.Scheduling.PinnedAccountIDs, 501)
		cfg.Scoring = &sc
	})
	if !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("expected ErrInvalidArgument for 501 pinned IDs, got %v", err)
	}
	if len(store.Get().EffectiveScoring().Scheduling.PinnedAccountIDs) != MaxPinnedAccountIDs {
		t.Fatalf("failed Update mutated in-memory state")
	}

	// UpdateE propagates custom mutate error without committing
	sentinel := errors.New("custom mutate failure")
	_, err = store.UpdateE(func(cfg *AccountQualityConfig) error {
		cfg.AutoRefreshSeconds = 99
		return sentinel
	})
	if !errors.Is(err, sentinel) {
		t.Fatalf("expected sentinel error from UpdateE, got %v", err)
	}
	if store.Get().AutoRefreshSeconds == 99 {
		t.Fatal("failed UpdateE must not commit mutation")
	}
}
