package upgrade

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func TestRetirementSplitFromLiveFile(t *testing.T) {
	dir := t.TempDir()
	retirementGit(t, dir, "init", "-q")
	const original = "server/internal/profile.go"
	const destination = "server/internal/retired/settings.go"
	const empty = "package example\n"
	const field = " struct { Saved *bool `json:\"saved\"` }"
	writeRetirementFile(t, dir, "server/internal/list.go", `package example
const list = "GET /api/v1/todos"`)
	writeRetirementFile(t, dir, original, empty+"type Settings struct{}")
	writeRetirementFile(t, dir, destination, empty+"type stored"+field)

	base, now := exampleLedger(t), exampleLedger(t)
	old := providerSite{File: original, selector: selector{"json-key", "saved"}, Type: "Settings", Symbol: "Saved"}
	base.Keep = []provider{{providerSite: old}}
	next := old
	next.File, next.Type = destination, "stored"
	now.Keep = []provider{{providerSite: next}}
	wantRejection(t, now.checkBase(base), "lost permanent")
	now.Keep[0].MovedFrom = &old
	if err := now.checkBase(base); err != nil {
		t.Fatal(err)
	}
	audit := func() error {
		return now.audit(retirementSources(t, dir, now), releasePolicy{MinClientProtocol: 1}, nil)
	}
	if err := audit(); err != nil {
		t.Fatal(err)
	}

	// A fresh checkout after merge protects the destination, even with the original record still present.
	raw, err := json.Marshal(now)
	if err != nil {
		t.Fatal(err)
	}
	merged, err := decodeRetirementsBase(raw)
	if err != nil {
		t.Fatal(err)
	}
	if err := now.checkBase(merged); err != nil {
		t.Fatal(err)
	}
	now.Keep[0].File = "server/internal/another.go"
	wantRejection(t, now.checkBase(merged), "lost permanent")
	now.Keep[0].File = destination

	writeRetirementFile(t, dir, destination, empty)
	wantRejection(t, audit(), "found 0, want 1")
	writeRetirementFile(t, dir, destination, empty+"type stored"+field)
	writeRetirementFile(t, dir, original, empty+"type Settings"+field)
	wantRejection(t, audit(), "found 1, want 0")
	if err := os.Remove(filepath.Join(dir, original)); err != nil {
		t.Fatal(err)
	}
	wantRejection(t, audit(), "missing source file")
}

func TestRetirementMoveFieldIdentityProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		key := rapid.StringMatching("[a-z][a-z_]{0,12}").Draw(rt, "key")
		field := rapid.StringMatching("[A-Z][a-zA-Z]{0,12}").Draw(rt, "field")
		check := func(name string, old, site providerSite, want bool) {
			base := retirementLedger{Keep: []provider{{providerSite: old}}}
			now := retirementLedger{Keep: []provider{{providerSite: site, MovedFrom: &old}}}
			if err := now.checkBase(base); (err == nil) != want {
				rt.Fatalf("%s %s: want acceptance %v, got %v", old.Match, name, want, err)
			}
		}
		// Leave Go field scoping out so a change of match kind is the only difference.
		for _, s := range []selector{{"route", "GET /" + key}, {"config-key", "settings." + key}, {"json-key", key}} {
			from := providerSite{File: "profile.go", selector: s}
			to := from
			to.File = "segment.go"
			check("same selector", from, to, true)
			changed := to
			changed.Value += "_other"
			check("changed value", from, changed, false)
			changed = to
			changed.Match = "literal"
			check("changed match", from, changed, false)
		}

		old := providerSite{File: "profile.go", selector: selector{"json-key", key}, Type: "Settings", Symbol: field}
		next := old
		next.File, next.Type = "segment.go", "stored"
		check("new owner", old, next, true)
		other := next
		other.Value += "_other"
		check("changed key", old, other, false)
		other = next
		other.Symbol += "Other"
		check("changed field", old, other, false)
		other = next
		other.Count = rapid.IntRange(2, 6).Draw(rt, "count")
		check("changed count", old, other, false)
	})
}

func TestRetirementMovePairingProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(2, 8).Draw(rt, "targets")
		count := rapid.IntRange(0, 4).Draw(rt, "count")
		base, now := exampleLedger(t), exampleLedger(t)
		origins, moves := make([]provider, n), make([]provider, n)
		for i := range origins {
			origins[i].providerSite = providerSite{File: fmt.Sprintf("part%d.go", i), selector: selector{"symbol", "Decode"}, Count: count}
			next := providerSite{File: "segment.go", selector: selector{"literal", fmt.Sprintf("v.decode%d()", i)}, Count: count}
			moves[i] = provider{providerSite: next, MovedFrom: &origins[i].providerSite}
		}
		base.Items[0].Providers = origins
		now.Items[0].Providers = moves
		check := func(name string, want bool) {
			if err := now.checkBase(base); (err == nil) != want {
				rt.Fatalf("%s: want acceptance %v, got %v", name, want, err)
			}
		}
		check("distinct moves", true)
		now.Items[0].State, now.Items[0].RemovedIn = "removed", "v1.1.0"
		check("move into a removal", false)
		now.Items[0].State, now.Items[0].RemovedIn = "deprecated", ""

		// Keep every original covered so the extra claim must fail on its own.
		extra := providerSite{File: "other.go", selector: selector{"symbol", "Decode"}, Count: count}
		unknown := providerSite{File: "unknown.go", selector: selector{"symbol", "Decode"}, Count: count}
		now.Items[0].Providers = append(moves, provider{providerSite: extra, MovedFrom: &unknown})
		check("unknown origin", false)
		i := rapid.IntRange(0, n-1).Draw(rt, "index")
		now.Items[0].Providers[n].MovedFrom = moves[i].MovedFrom
		check("reused origin", false)

		now.Items[0].Providers = moves
		moves[i].providerSite = moves[(i+1)%n].providerSite
		if count == 0 {
			moves[i].Count = 1
		}
		check("shared destination", false)
	})
}

func TestRetirementMoveCountsProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		count := rapid.IntRange(0, 4).Draw(rt, "declared")
		before := rapid.IntRange(0, 2).Draw(rt, "old hits")
		after := rapid.IntRange(0, 6).Draw(rt, "new hits")
		old := providerSite{File: "old.go", selector: selector{"symbol", "Decode"}, Count: count}
		next := providerSite{File: "new.go", selector: selector{"literal", "v.decode()"}, Count: count}
		tree := retirementTree{
			old.File:  {text: strings.Repeat("Decode()\n", before)},
			next.File: {text: strings.Repeat("v.decode()\n", after)},
		}
		p := provider{providerSite: next, MovedFrom: &old}
		err := checkProviders(tree, []provider{p}, false, map[string][]sourceSpan{})
		want := before == 0 && after == max(1, count)
		if (err == nil) != want {
			rt.Fatalf("old hits %d, new hits %d, declared %d, want acceptance %v, got %v", before, after, count, want, err)
		}
	})
}
