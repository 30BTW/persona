package extension

import (
	"encoding/json"
	"testing"
)

// claimedNotes is upgradedNotes with its connector reserved by the hub, which lets only an official package declare it.
// edit is the installed row, which keeps where both versions came from.
func claimedNotes(t *testing.T, edit func(*Record)) *Registry {
	t.Helper()
	r, store := upgradedNotes(t)
	r = rewriteRow(t, r, store, edit)
	onlyOfficialConnectors(r)
	return r
}

func onlyOfficialConnectors(r *Registry) {
	r.Reserve("connectors", "examplenotes")
	r.HostClaim = func(_ *Manifest, source Source, official bool, _, _ string) bool {
		return source.Kind == "market" && official
	}
}

// Only a signature the hub verified makes an installed package official. Where it says it came from does not.
func TestProvenanceNeedsTheOfficialKey(t *testing.T) {
	official := MarketOrigin(officialMarketID(), "example-notes")
	retired := Official.PreviousSigningKeys[0]
	for _, c := range []struct {
		name        string
		origin, key string
		want        bool
	}{
		{"signed", official, Official.SigningKey, true},
		{"signed with a retired key", official, retired, true},
		{"no key saved", official, "", false},
		{"another key", official, "ed25519:other", false},
		{"the origin of another id", MarketOrigin(officialMarketID(), "other"), Official.SigningKey, false},
		{"not from a market", "dir:/tmp/example-notes", Official.SigningKey, false},
	} {
		row := Record{ID: "example-notes", Source: SourceInstalled, Origin: c.origin, MarketKey: c.key}
		if _, got := ProvenanceOf(&Extension{Record: row}); got != c.want {
			t.Errorf("%s: official %v, want %v", c.name, got, c.want)
		}
	}
}

// An official package installed before keys were saved goes on as before: its settings, an upgrade and a rollback do not
// ask for the key. Only a connector the hub reserves does.
func TestAnOfficialPackageWithoutASavedKeyGoesOn(t *testing.T) {
	origin := MarketOrigin(officialMarketID(), "example-notes")
	r, store := upgradedNotes(t)
	r = rewriteRow(t, r, store, func(row *Record) {
		row.Origin, row.MarketKey, row.PreviousOrigin, row.PreviousMarketKey = origin, "", origin, ""
	})
	r.HostClaim = func(_ *Manifest, _ Source, official bool, point, _ string) bool {
		t.Errorf("asked about %s with official %v, though nothing it declares is reserved", point, official)
		return false
	}
	if _, err := r.SetConfigClearing(t.Context(), "example-notes", json.RawMessage(`{}`), "cli"); err != nil {
		t.Fatalf("settings: %v", err)
	}
	next := t.TempDir()
	writePackage(t, next, func(m map[string]any) { m["version"] = "1.4.0" })
	pv, err := r.Preview(t.Context(), next, "example-notes")
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	if _, err := r.Upgrade(t.Context(), "example-notes", pv.ID, pv.Digest, "cli"); err != nil {
		t.Fatalf("upgrade: %v", err)
	}
	if p, err := r.Rollback(t.Context(), "example-notes", "cli"); err != nil || p.Record.Version != "1.3.0" || p.Record.Origin != origin {
		t.Fatalf("rollback: %v", err)
	}
}

// A rollback judges the version it brings back by where that one came from, never by the version it replaces.
func TestARollbackIsJudgedByItsTarget(t *testing.T) {
	official := MarketOrigin(officialMarketID(), "example-notes")
	for _, c := range []struct {
		name                       string
		key, previousKey, previous string
		want                       bool
	}{
		{"both official", Official.SigningKey, Official.SigningKey, official, true},
		{"only the target official", "", Official.SigningKey, official, true},
		{"the target has no key", Official.SigningKey, "", official, false},
		{"the target from a private market", Official.SigningKey, "ed25519:other", MarketOrigin("example-market", "example-notes"), false},
		{"nobody saved where the target came from", Official.SigningKey, "", "", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := claimedNotes(t, func(row *Record) {
				row.Origin, row.MarketKey, row.PreviousOrigin, row.PreviousMarketKey = official, c.key, c.previous, c.previousKey
			})
			_, err := r.Rollback(t.Context(), "example-notes", "cli")
			want := map[bool]string{true: "1.2.0", false: "1.3.0"}[c.want]
			if got := r.Get("example-notes").Record.Version; (err == nil) != c.want || got != want {
				t.Fatalf("%v, now at %s, want %s", err, got, want)
			}
		})
	}
}

// The same after the version in between changed the id: a signed package gets its earlier id back, an unsigned one not.
func TestARollbackOfARenameIsJudgedByItsTarget(t *testing.T) {
	for _, signed := range []bool{true, false} {
		r, store, preview := identityFixture(t, false, true)
		old := r.Get("old-example")
		old.Record.Origin = MarketOrigin(officialMarketID(), "old-example")
		pv, err := preview("new-example", "old-example", officialMarketID())
		if err != nil {
			t.Fatal(err)
		}
		if signed {
			old.Record.MarketKey = Official.SigningKey // the fixture's, of the preview
		}
		if err := store.PutExtension(t.Context(), old.Record); err != nil {
			t.Fatal(err)
		}
		onlyOfficialConnectors(r)
		if _, err := r.UpgradePlan(t.Context(), "old-example", pv.ID, pv.Digest, nil, "test"); err != nil {
			t.Fatal(err)
		}
		_, err = r.Rollback(t.Context(), "new-example", "test")
		if back := r.GetExact("old-example") != nil; (err == nil) != signed || back != signed || (r.GetExact("new-example") != nil) == signed {
			t.Fatalf("signed %v: %v, back %v", signed, err, back)
		}
	}
}
