package main

import (
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/profile"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona/sdk/go/wire"
)

func addSyntheticEntries(a *app, n int) {
	a.c.St.Lock()
	defer a.c.St.Unlock()
	for i := 0; i < n; i++ {
		id := fmt.Sprintf("e-%05d", i)
		a.c.St.S.Entries[id] = &entry.Entry{ID: id, Facet: entry.Workflow, Text: "synthetic memory " + id, Status: entry.Stable}
	}
}

func viewItems(v *wire.View) []wire.Component {
	var out []wire.Component
	for _, s := range v.Sections {
		out = append(out, s.Items...)
	}
	return out
}

func TestPhoneListReachesLastAndSearches(t *testing.T) {
	a := v4App(t)
	addSyntheticEntries(a, 32001)
	last := page{Tab: tabFacets, Facet: string(entry.Workflow), Sub: "32000"}
	v, _ := render(t, a, last, "en")
	found := false
	for _, it := range viewItems(v) {
		if strings.Contains(it.Title, "e-32000") {
			found = true
		}
		if strings.Contains(it.Text, "more (lower by count") || strings.Contains(it.Text, "还有") {
			t.Fatalf("truncation caption remains: %q", it.Text)
		}
	}
	if !found {
		t.Fatal("last synthetic entry e-32000 is not reachable on the last page")
	}

	v, _ = render(t, a, page{Tab: tabFacets, Facet: string(entry.Workflow), Query: "e-32000"}, "en")
	rows := 0
	for _, it := range viewItems(v) {
		if it.Type == wire.ComponentRow && strings.Contains(it.Title, "synthetic memory") {
			rows++
			if !strings.Contains(it.Title, "e-32000") {
				t.Fatalf("search returned wrong row %q", it.Title)
			}
		}
	}
	if rows != 1 {
		t.Fatalf("search returned %d rows, want 1", rows)
	}
}

func TestPhoneDeletedHasFixedEntryAndRestoreDetail(t *testing.T) {
	a := v4App(t)
	addSyntheticEntries(a, 32000)
	a.c.St.Lock()
	a.c.St.S.Entries["e-deleted"] = &entry.Entry{ID: "e-deleted", Facet: entry.Workflow, Text: "synthetic deleted", Status: entry.Stable, Deleted: true}
	a.c.St.Unlock()

	manage, _ := render(t, a, page{Tab: tabStart, Open: "manage"}, "en")
	fixed := false
	for _, it := range viewItems(manage) {
		if it.Action != nil && it.Action.ID == "open:deleted" && it.Action.Push != nil {
			var p page
			if err := decodePageState(it.Action.Push.State, &p); err == nil && p.Show == "deleted" {
				fixed = true
			}
		}
	}
	if !fixed {
		t.Fatal("manage page has no fixed deleted-list entry")
	}

	v, _ := render(t, a, page{Tab: tabFacets, Show: "deleted", Query: "e-deleted"}, "en")
	if len(viewItems(v)) == 0 {
		t.Fatal("deleted list did not render")
	}
	found := false
	for _, it := range viewItems(v) {
		if strings.Contains(it.Title, "synthetic deleted") {
			found = true
		}
	}
	if !found {
		t.Fatal("deleted entry is not searchable in the fixed deleted list")
	}
}

func decodePageState(raw string, p *page) error {
	return json.Unmarshal([]byte(raw), p)
}

func TestPhoneEvidencePagerAndLinks(t *testing.T) {
	a := v4App(t)
	ev := make([]entry.Evidence, 45)
	for i := range ev {
		ref := "chats/external-1"
		switch i % 4 {
		case 0:
			ref = "agents/machine-a/session-1"
		case 1:
			ref = "todos/todo-1"
		case 2:
			ref = "memory/note.md"
		}
		ev[i] = entry.Evidence{Source: entry.SrcChat, Ref: ref, Day: "2026-12-22", Quote: fmt.Sprintf("synthetic quote %d", i)}
		if i%4 == 2 {
			ev[i].Source = entry.SrcMemory
		}
	}
	seen := map[string]bool{}
	notes := false
	for _, off := range []string{"", "20", "40"} {
		secs := evidenceSections(tr{en: true}, a.c.St.S, ev, off, "Evidence")
		v := &wire.View{Sections: secs}
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("evidence page %s fails view check: %v", off, err)
		}
		for _, it := range viewItems(v) {
			if strings.Contains(it.Text, "not your words") {
				notes = true
			}
			if it.Action != nil && it.Action.Open != "" {
				seen[it.Action.Open] = true
			}
		}
	}
	if !seen["persona://session/machine-a/session-1"] {
		t.Fatal("agent evidence has no session link")
	}
	if !seen["persona://task/todo-1"] {
		t.Fatal("todo evidence has no task link")
	}
	if !notes {
		t.Fatal("assistant memory is not distinguished from the user's own words")
	}
	if got := evidenceOpenTarget("chats/external-1"); got != "" {
		t.Fatalf("unsupported source emitted link %q", got)
	}
}

func TestPhoneCurationStatusThreeStatesAndSharedDay(t *testing.T) {
	a := v4App(t)
	a.c.St.Lock()
	a.c.St.S.Runs = []*store.Run{{Kind: "daily", Finished: "2026-12-23T04:14:00Z", Period: "2026-12-22"}}
	a.c.St.Unlock()
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	tr := tr{en: true}
	if got := curationStatusAt(tr, a.c.St.S, "03:30", false, false, now); !strings.Contains(got, "stalled") {
		t.Fatalf("stale status = %q, want stalled", got)
	}
	if got := curationStatusAt(tr, a.c.St.S, "03:30", true, false, now); !strings.Contains(got, "paused") {
		t.Fatalf("paused status = %q", got)
	}
	if got := curationStatusAt(tr, a.c.St.S, "", false, false, now); !strings.Contains(got, "off") {
		t.Fatalf("off status = %q", got)
	}
	if got := curationStatusAt(tr, a.c.St.S, "03:30", false, true, now); !strings.Contains(got, "catching up") {
		t.Fatalf("running backfill status = %q, want catching up", got)
	}
	a.c.St.Lock()
	a.c.St.S.Runs[0].Period = "2026-12-28"
	a.c.St.S.Runs[0].Finished = now.Add(-time.Hour).Format(time.RFC3339)
	a.c.St.Unlock()
	if got := curationStatusAt(tr, a.c.St.S, "03:30", false, false, now); !strings.Contains(got, "on") || strings.Contains(got, "catching up") {
		t.Fatalf("current status = %q, want on", got)
	}

	sum := &profile.Summary{Day: "2026-12-23", GeneratedAt: "2026-12-23T04:13:00Z", CoveredCount: 6}
	a.c.St.Lock()
	a.c.St.S.Runs[0].Period = "2026-12-22"
	a.c.St.Unlock()
	v := a.profilePage(tr, a.c.St.S, sum)
	raw := fmt.Sprint(v)
	if !strings.Contains(raw, "2026-12-22") || strings.Contains(raw, "data day 2026-12-23") {
		t.Fatalf("profile did not use the shared daily-run date: %s", raw)
	}
}

func TestPhoneFieldLabelsHideUnknownMachineNames(t *testing.T) {
	tr := tr{}
	if got := tr.fieldLabel("collaborates_with"); got != "合作" {
		t.Fatalf("known relation = %q", got)
	}
	if got := tr.fieldLabel("global"); got != "所有项目" {
		t.Fatalf("global scope = %q", got)
	}
	if got := tr.fieldLabel("technical_observation"); got != "" {
		t.Fatalf("unknown machine field leaked as %q", got)
	}
	if got := tr.fieldLabel("任务推进"); got != "任务推进" {
		t.Fatalf("ordinary type changed to %q", got)
	}
}

func TestPhoneOwnWordsRankFirstInSamePager(t *testing.T) {
	a := v4App(t)
	a.c.St.Lock()
	a.c.St.S.Entries["e-normal"] = &entry.Entry{ID: "e-normal", Facet: entry.Workflow, Text: "synthetic normal", Status: entry.Stable, Count: 100}
	a.c.St.S.Entries["e-own"] = &entry.Entry{ID: "e-own", Facet: entry.Workflow, Text: "synthetic own", Status: entry.Stable, Count: 1, Origin: entry.FromOnboarding}
	a.c.St.Unlock()
	v, _ := render(t, a, page{Tab: tabFacets, Facet: string(entry.Workflow)}, "en")
	for _, it := range viewItems(v) {
		if it.Type != wire.ComponentRow || it.Action == nil || it.Action.Push == nil {
			continue
		}
		if !strings.Contains(it.Action.Push.State, "e:") {
			continue
		}
		if !strings.Contains(it.Action.Push.State, "e-own") || !strings.Contains(it.Subtitle, "you said this yourself") {
			t.Fatalf("first memory row is not the user's own low-count entry: %+v", it)
		}
		return
	}
	t.Fatal("no memory row rendered")
}

func TestPhoneCheckSelectionStillUsesScoreOrder(t *testing.T) {
	a := v4App(t)
	a.c.St.Lock()
	a.c.St.S.Entries["e-normal"] = &entry.Entry{ID: "e-normal", Facet: entry.Interaction, Text: "synthetic normal", Status: entry.Stable, Count: 100}
	a.c.St.S.Entries["e-own"] = &entry.Entry{ID: "e-own", Facet: entry.Interaction, Text: "synthetic own", Status: entry.Stable, Count: 1, Origin: entry.FromOnboarding}
	a.c.St.Unlock()
	got := pickFacet(a.c.St.S, entry.Interaction)
	if len(got) != 2 || got[0].ID != "e-normal" || got[1].ID != "e-own" {
		ids := []string{}
		for _, e := range got {
			ids = append(ids, e.ID)
		}
		t.Fatalf("check selection changed from score order: %v", ids)
	}
}

func TestPhoneEvidenceOrderSelfThenOthersThenNotes(t *testing.T) {
	a := v4App(t)
	ev := []entry.Evidence{
		{Source: entry.SrcAssistant, Who: entry.WhoSelf, Day: "2026-01-01", Quote: "self-old"},
		{Source: entry.SrcMemory, Who: entry.WhoSelf, Day: "2026-12-31", Quote: "memory-new"},
		{Source: entry.SrcChat, Who: "person:other", Day: "2026-12-01", Quote: "other"},
		{Source: entry.SrcAssistant, Who: entry.WhoSelf, Day: "2026-02-01", Quote: "self-new"},
	}
	secs := evidenceSections(tr{en: true}, a.c.St.S, ev, "", "Evidence")
	var got []string
	for _, it := range viewItems(&wire.View{Sections: secs}) {
		for _, q := range []string{"self-old", "self-new", "other", "memory-new"} {
			if it.Text == "「"+q+"」" {
				got = append(got, q)
			}
		}
	}
	want := []string{"self-new", "self-old", "other", "memory-new"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("evidence order = %v, want %v", got, want)
	}
}

func TestPhoneSearchP95Synthetic32k(t *testing.T) {
	if os.Getenv("PHONE_SEARCH_BENCH") == "" {
		t.Skip("set PHONE_SEARCH_BENCH=1 in the managed CI slot")
	}
	a := v4App(t)
	addSyntheticEntries(a, 32000)
	s := page{Tab: tabFacets, Facet: string(entry.Workflow), Query: "synthetic"}
	var ds []time.Duration
	for i := 0; i < 30; i++ {
		start := time.Now()
		render(t, a, s, "en")
		ds = append(ds, time.Since(start))
	}
	sort.Slice(ds, func(i, j int) bool { return ds[i] < ds[j] })
	p95 := ds[int(float64(len(ds)-1)*0.95)]
	t.Logf("32k full-page search p95=%s median=%s", p95, ds[len(ds)/2])
	if p95 > 300*time.Millisecond {
		t.Fatalf("p95 %s exceeds 300ms", p95)
	}
}
