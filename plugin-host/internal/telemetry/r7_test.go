package telemetry

import (
	"errors"
	"math"
	"os"
	"path/filepath"
	"testing"
)

func TestR7ConfigMigration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	if e := os.WriteFile(path, []byte(`{"scoring":{"scheduling":{"pinned_account_ids":[101]}}}`), 0600); e != nil {
		t.Fatal(e)
	}
	s, e := NewConfigStore(path)
	if e != nil {
		t.Fatal(e)
	}
	b := s.Get()
	if b.ConfigVersion != 1 || b.Scoring.GroupPolicies == nil || *b.Scoring.V2.DefaultMinAvailableConcurrencyRatioPct != 25 || b.Scoring.Scheduling.PinnedAccountIDs[0] != 101 {
		t.Fatal(b)
	}
	v := 1
	b.Scoring.GroupPolicies["group:1"] = GroupSLAPolicyOverride{MinAvailableAccountsFloor: &v}
	b.ConfigVersion = 88
	if e = s.Save(b); e != nil {
		t.Fatal(e)
	}
	v = 90
	if s.Get().ConfigVersion != 2 || *s.Get().Scoring.GroupPolicies["group:1"].MinAvailableAccountsFloor != 1 {
		t.Fatal("alias")
	}
	zero := int64(0)
	if _, e = ResolveExpectedConfigVersion(&zero, "", ""); !errors.Is(e, ErrInvalidArgument) {
		t.Fatal(e)
	}
	if n, e := ResolveExpectedConfigVersion(nil, "2", `W/"2"`); e != nil || *n != 2 {
		t.Fatal(e)
	}
	for _, h := range []string{"*", "3", "0", "-1"} {
		if _, e := ResolveExpectedConfigVersion(nil, "2", h); e == nil {
			t.Fatal(h)
		}
	}
	for _, v := range []float64{math.NaN(), math.Inf(1), 1, 96} {
		if ValidateGroupPolicies(map[string]GroupSLAPolicyOverride{"group:1": {AlertMinAvailableConcurrencyRatioPct: &v}}) == nil {
			t.Fatal(v)
		}
	}
	sc := DefaultScoringV2Cfg()
	sc.MaxCanariesPerGroup = 6
	if ValidateScoringV2Config(sc) == nil {
		t.Fatal("legacy validation")
	}
}

func TestR7ReloadVersion(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	s, err := NewConfigStore(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range []string{"0", "-12", "7"} {
		if err := os.WriteFile(path, []byte(`{"config_version":`+v+"}"), 0600); err != nil {
			t.Fatal(err)
		}
		want := int64(1)
		if v == "7" {
			want = 7
		}
		if err := s.Reload(); err != nil || s.Get().ConfigVersion != want {
			t.Fatal(v, err, s.Get().ConfigVersion)
		}
	}
}
