package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/hubapi"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
)

// TestInvalidationLogs_Coalesced30sAndContentFree verifies that every
// invalidation entry point (invalidateMemoryCaches and
// invalidateLocalMemoryCaches) logs its reason with 30s same-class coalescing
// and never leaks raw text, while preserving exact upstream invalidation
// behavior (every call clears caches and notifies the hub).
func TestInvalidationLogs_Coalesced30sAndContentFree(t *testing.T) {
	a, st := toolApp(t)
	st.S.Entries = map[string]*entry.Entry{
		"i-a": {
			ID: "i-a", Facet: entry.Interaction, Grain: entry.Class,
			Text: "keep responses concise", Status: entry.Stable, Count: 2, Origin: entry.Behavior,
			Leverage: &entry.Leverage{Reach: entry.ReachCrossProject, Horizon: entry.HorizonLasting},
		},
	}
	a.c.Live = &curate.Live{}
	a.c.Publish()

	var logMu sync.Mutex
	var logs []string
	curTime := time.Date(2026, 12, 26, 8, 0, 0, 0, time.UTC)

	a.memCacheMu.Lock()
	a.memCache.invLogWindow = 30 * time.Second
	a.memCache.invLogNow = func() time.Time { return curTime }
	a.memCache.invLogf = func(format string, args ...any) {
		logMu.Lock()
		logs = append(logs, fmt.Sprintf(format, args...))
		logMu.Unlock()
	}
	a.memCacheMu.Unlock()

	// 1. Same reason repeated within 30s coalesces into 1 log line; cache still clears every time.
	gen0 := a.memCacheGeneration()
	a.invalidateMemoryCaches("curate")
	a.invalidateMemoryCaches("curate")
	a.invalidateMemoryCaches("curate")
	if got := a.memCacheGeneration() - gen0; got != 3 {
		t.Fatalf("invalidateMemoryCaches must still invalidate every time: gen delta=%d, want 3", got)
	}

	// Local-only invalidations log under scope=local and coalesce independently.
	a.servedChanged(true, "local")
	a.servedChanged(true, "local")

	// Empty reason maps to "unspecified"; free-form / secret text maps to "other".
	const secretReason = "secret user note with spaces"
	a.invalidateMemoryCaches("")
	a.invalidateMemoryCaches(secretReason)

	// Advance clock by 30s: next "curate" log reports suppressed=2 from the previous window.
	curTime = curTime.Add(30 * time.Second)
	a.invalidateMemoryCaches("curate")
	a.servedChanged(true, "local")

	logMu.Lock()
	gotLogs := append([]string(nil), logs...)
	logMu.Unlock()

	for _, line := range gotLogs {
		if strings.Contains(line, secretReason) || strings.Contains(line, "secret") {
			t.Fatalf("invalidation log leaked raw text: %q", line)
		}
	}
	wantSubstrings := []string{
		"scope=memory reason=curate suppressed=0",
		"scope=local reason=local suppressed=0",
		"scope=memory reason=unspecified suppressed=0",
		"scope=memory reason=other suppressed=0",
		"scope=memory reason=curate suppressed=2",
		"scope=local reason=local suppressed=1",
	}
	joined := strings.Join(gotLogs, "\n")
	for _, want := range wantSubstrings {
		if !strings.Contains(joined, want) {
			t.Fatalf("missing %q in invalidation logs:\n%s", want, joined)
		}
	}
}

// TestLedgerChangedLogs_StatusClassAndRulebookEmpty verifies that ledger.changed
// events record only status_class and rulebook_empty (with 30s coalescing),
// without leaking rulebook slugs, entry texts, or unknown status strings.
func TestLedgerChangedLogs_StatusClassAndRulebookEmpty(t *testing.T) {
	a, _ := toolApp(t)
	a.c.Live = &curate.Live{}
	a.c.Publish()

	var logMu sync.Mutex
	var logs []string
	curTime := time.Date(2026, 12, 26, 8, 10, 0, 0, time.UTC)

	a.memCacheMu.Lock()
	a.memCache.invLogWindow = 30 * time.Second
	a.memCache.invLogNow = func() time.Time { return curTime }
	a.memCache.invLogf = func(format string, args ...any) {
		logMu.Lock()
		logs = append(logs, fmt.Sprintf(format, args...))
		logMu.Unlock()
	}
	a.memCacheMu.Unlock()

	send := func(raw []byte) {
		if _, err := a.event(context.Background(), hubapi.LedgerChanged, raw); err != nil {
			t.Fatalf("event(%s): %v", string(raw), err)
		}
	}
	marshal := func(v any) []byte {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}

	const secretSlug = "private-rulebook-slug"
	const secretText = "PRIVATE_ENTRY_TEXT"
	const secretStatus = "custom_private_status"

	// Same (active, rulebook_empty=false) twice within 30s coalesces.
	send(marshal(map[string]any{"status": "active", "rulebook": secretSlug, "text": secretText}))
	send(marshal(map[string]any{"status": "active", "rulebook": secretSlug, "text": secretText}))
	// Wrong mark with empty rulebook.
	send(marshal(map[string]any{"id": "i-a", "status": "wrong", "rulebook": "", "text": secretText}))
	// Unknown status string must normalize to "other".
	send(marshal(map[string]any{"status": secretStatus, "rulebook": ""}))
	// Empty params and malformed JSON.
	send(nil)
	send([]byte("{not-json"))

	// After 30s, next matching event reports suppressed=1.
	curTime = curTime.Add(30 * time.Second)
	send(marshal(map[string]any{"status": "active", "rulebook": secretSlug}))

	logMu.Lock()
	gotLogs := append([]string(nil), logs...)
	logMu.Unlock()

	for _, line := range gotLogs {
		for _, forbidden := range []string{secretSlug, secretText, secretStatus} {
			if strings.Contains(line, forbidden) {
				t.Fatalf("ledger.changed log leaked %q: %q", forbidden, line)
			}
		}
	}
	joined := strings.Join(gotLogs, "\n")
	for _, want := range []string{
		"ledger.changed: status_class=active rulebook_empty=false suppressed=0",
		"ledger.changed: status_class=wrong rulebook_empty=true suppressed=0",
		"ledger.changed: status_class=other rulebook_empty=true suppressed=0",
		"ledger.changed: status_class=empty rulebook_empty=true suppressed=0",
		"ledger.changed: status_class=malformed rulebook_empty=true suppressed=0",
		"ledger.changed: status_class=active rulebook_empty=false suppressed=1",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("missing %q in logs:\n%s", want, joined)
		}
	}
}

// TestStandingCache_AppMarkWrongDeleteAndSnapshotSwitchDuringBuild verifies
// end-to-end through app.memoryPageCtx that when mark_wrong, delete, or
// snapshot publish occurs during standing computation or right before cache
// install, any read started afterward never sees the withdrawn or old entry.
func TestStandingCache_AppMarkWrongDeleteAndSnapshotSwitchDuringBuild(t *testing.T) {
	moments := []string{"in_build", "before_install"}
	ops := []string{"mark_wrong", "delete", "snapshot_switch"}

	for _, moment := range moments {
		for _, op := range ops {
			t.Run(moment+"/"+op, func(t *testing.T) {
				memsrc.ClearPagePoolCache()
				t.Cleanup(memsrc.ClearPagePoolCache)

				a, st := toolApp(t)
				st.S.Entries = map[string]*entry.Entry{
					"i-target": {
						ID: "i-target", Facet: entry.Interaction, Grain: entry.Class,
						Text: "old-standing-entry-content", Status: entry.Stable, Count: 5, Origin: entry.Behavior,
						First: "2026-12-20", Last: "2026-12-25",
						Leverage: &entry.Leverage{Reach: entry.ReachCrossProject, Horizon: entry.HorizonLasting},
					},
					"i-keep": {
						ID: "i-keep", Facet: entry.Workflow, Grain: entry.Class,
						Text: "keep-this-standing-entry", Status: entry.Stable, Count: 3, Origin: entry.Behavior,
						First: "2026-12-20", Last: "2026-12-25",
						Leverage: &entry.Leverage{Reach: entry.ReachCrossProject, Horizon: entry.HorizonLasting},
					},
				}
				a.c.Live = &curate.Live{}
				a.c.OnPublish = a.onPublish
				a.c.Publish()

				paused := make(chan struct{})
				resume := make(chan struct{})
				var once sync.Once
				hook := func() {
					once.Do(func() {
						close(paused)
						<-resume
					})
				}
				var restore func()
				if moment == "in_build" {
					restore = memsrc.SetStandingBuildHooksForTest(hook, nil)
				} else {
					restore = memsrc.SetStandingBuildHooksForTest(nil, hook)
				}
				defer restore()

				r1Done := make(chan memsrc.Result, 1)
				go func() {
					r1Res, _, _ := a.memoryPageCtx(context.Background(), memsrc.Params{
						Contribution:  memorySourceID,
						Limit:         200,
						AsOfDay:       "2026-12-25",
						ResidentBytes: 4096,
					})
					r1Done <- r1Res
				}()

				select {
				case <-paused:
				case <-time.After(3 * time.Second):
					close(resume)
					t.Fatalf("R1 did not hit %s hook", moment)
				}

				// Perform the real user/app operation while R1 is paused inside standing build.
				genBefore := a.memCacheGeneration()
				st.Lock()
				switch op {
				case "mark_wrong":
					if err := a.c.UserAct("i-target", curate.ActWrong, "user marked wrong"); err != nil {
						st.Unlock()
						close(resume)
						t.Fatalf("UserAct wrong: %v", err)
					}
				case "delete":
					if err := a.c.UserAct("i-target", curate.ActDelete, ""); err != nil {
						st.Unlock()
						close(resume)
						t.Fatalf("UserAct delete: %v", err)
					}
				case "snapshot_switch":
					st.MutateEntry("i-target").Text = "replacement-standing-entry-content"
				}
				if err := st.Save(); err != nil {
					st.Unlock()
					close(resume)
					t.Fatalf("Save: %v", err)
				}
				a.c.Publish()
				st.Unlock()
				if a.memCacheGeneration() <= genBefore {
					close(resume)
					t.Fatalf("%s Publish did not advance memCacheGeneration (%d -> %d)", op, genBefore, a.memCacheGeneration())
				}

				close(resume)
				r1Res := <-r1Done
				restore()

				r1HadTargetStanding := false
				for _, e := range r1Res.Entries {
					if e.ID == "i-target" && e.Standing {
						r1HadTargetStanding = true
						break
					}
				}
				if !r1HadTargetStanding {
					t.Fatalf("R1 did not produce i-target as standing (entries=%d); test would be vacuous", len(r1Res.Entries))
				}

				res, _, err := a.memoryPageCtx(context.Background(), memsrc.Params{
					Contribution:  memorySourceID,
					Limit:         200,
					AsOfDay:       "2026-12-25",
					ResidentBytes: 4096,
				})
				if err != nil {
					t.Fatalf("post-%s memoryPageCtx: %v", op, err)
				}
				for _, e := range res.Entries {
					if (op == "mark_wrong" || op == "delete") && e.ID == "i-target" {
						t.Fatalf("post-%s read returned withdrawn entry i-target: %+v", op, e)
					}
					if op == "snapshot_switch" && strings.Contains(e.Text, "old-standing-entry-content") {
						t.Fatalf("post-snapshot_switch read returned stale entry text: %q", e.Text)
					}
				}
			})
		}
	}
}
