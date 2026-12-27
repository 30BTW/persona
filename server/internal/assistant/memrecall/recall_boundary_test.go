package memrecall

import (
	"context"
	"fmt"
	"math"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/memorycontrols"
	"pgregory.net/rapid"
)

func TestChannelTrackIsolationCaseAndFallback(t *testing.T) {
	t.Run("mixed-case and padded track tags isolate work and personal channels", func(t *testing.T) {
		entries := []RecallEntry{
			makeRecallEntry("life-upper", "personal weekend journal", "world", []string{" Track:Life "}, 900, 0),
			makeRecallEntry("portrait-upper", "personal value summary", "world", []string{"TRACK:PORTRAIT"}, 850, 1),
			makeRecallEntry("work-upper", "work deployment checklist", "workflow", []string{" Track:Work "}, 800, 2),
			makeRecallEntry("general", "general reminder", "world", nil, 700, 3),
		}
		gotWork := selectedRawIDs((Query{channel: routeWork}).Select(true, entries, "", "", nil, "", 3072, nil))
		if slices.Contains(gotWork, "life-upper") || slices.Contains(gotWork, "portrait-upper") {
			t.Fatalf("mixed-case personal track tag leaked into work channel: %v", gotWork)
		}
		if !slices.Contains(gotWork, "work-upper") {
			t.Fatalf("work entry missing from work channel: %v", gotWork)
		}

		gotLife := selectedRawIDs((Query{channel: routeLife}).Select(true, entries, "", "", nil, "", 3072, nil))
		if slices.Contains(gotLife, "work-upper") {
			t.Fatalf("mixed-case work track tag leaked into life channel: %v", gotLife)
		}
		if !slices.Contains(gotLife, "life-upper") {
			t.Fatalf("mixed-case life entry missing from life channel: %v", gotLife)
		}
	})

	t.Run("InSpace recognizes mixed-case track tags", func(t *testing.T) {
		entries := []RecallEntry{
			makeRecallEntry("life-1", "daily habit", "world", []string{"space:home", " Track:Life "}, 600, 0),
		}
		q := (Query{}).InSpace("home", true, entries)
		if got := q.route("", "", nil); got != routeLife {
			t.Fatalf("InSpace route = %q, want %q", got.name, routeLife.name)
		}
	})

	t.Run("empty rawID falls back to id for summary isolation", func(t *testing.T) {
		portraitOnlyID := NewRecallEntry("memory-extension:portrait:owner", "", "owner portrait summary", "world", []string{"deploy"}, nil, "ext", 950, 0)
		workRule := NewRecallEntry("memory-extension:lr-1", "lr-1", "deploy rule", "workflow", []string{"deploy"}, nil, "ext", 500, 1)
		got := (Query{channel: routeWork, tag: "deploy"}).Select(true, []RecallEntry{portraitOnlyID, workRule}, "", "", nil, "", 3072, nil)
		if len(got) != 1 || got[0].ID() != workRule.ID() {
			t.Fatalf("portrait entry with empty rawID leaked into work channel: %+v", got)
		}
	})

	t.Run("packChannel trims whitespace when deduplicating without a ledger", func(t *testing.T) {
		entries := []RecallEntry{
			NewRecallEntry(" dup-1 ", "dup-1", "first body", "world", []string{"track:life"}, nil, "ext", 900, 0),
			NewRecallEntry("dup-1", "dup-1", "second body", "world", []string{"track:life"}, nil, "ext", 800, 1),
		}
		got := (Query{channel: routeLife}).Select(true, entries, "", "", nil, "", 3072, nil)
		if len(got) != 1 {
			t.Fatalf("trimmed duplicate ID leaked in packChannel: got %d entries (%+v)", len(got), got)
		}
	})
}

func TestToolErrorInputIsolationAndBounds(t *testing.T) {
	mainOwn := NewSpaceOwnership("", "").WithOwnerPersonal(true).WithSpaceKnown(true).WithRole("main")

	t.Run("WithProjects clones caller slice", func(t *testing.T) {
		callerProjects := []string{"alpha", "beta"}
		in := NewToolErrorInput(true, "sess-clone", "cli:git", "sig-1", mainOwn).WithProjects(callerProjects)
		callerProjects[0] = "mutated"

		caller := &fakeActiveCaller{}
		_ = ExecuteToolErrorRecall(t.Context(), caller, NewTurnRecallLedger(8), in)
		calls := caller.snapshot()
		if len(calls) != 1 || !slices.Equal(calls[0].Projects, []string{"alpha", "beta"}) {
			t.Fatalf("projects mutated via caller slice alias: %+v", calls)
		}
	})

	t.Run("global sentinel project does not downgrade owner main to work", func(t *testing.T) {
		caller := &fakeActiveCaller{}
		in := NewToolErrorInput(true, "sess-global", "cli:git", "sig-2", mainOwn).WithProjects([]string{"scope:project:global", "global"})
		_ = ExecuteToolErrorRecall(t.Context(), caller, NewTurnRecallLedger(8), in)
		calls := caller.snapshot()
		if len(calls) != 1 {
			t.Fatalf("calls = %d, want 1", len(calls))
		}
		if calls[0].Domain != wire.MemoryBriefDomainGeneral || !calls[0].IsOwnerPrivateSpace || len(calls[0].Projects) != 0 {
			t.Fatalf("global sentinel downgraded ownership: domain=%q private=%v projects=%v",
				calls[0].Domain, calls[0].IsOwnerPrivateSpace, calls[0].Projects)
		}
	})

	t.Run("projects are normalized, deduplicated, and capped at schema ceiling", func(t *testing.T) {
		raw := make([]string, 0, 22)
		for i := range 20 {
			raw = append(raw, fmt.Sprintf(" Scope:Project:Proj-%02d ", i))
		}
		raw = append(raw, "proj-00", "global")
		caller := &fakeActiveCaller{}
		in := NewToolErrorInput(true, "sess-cap", "cli:git", "sig-3", mainOwn).WithProjects(raw)
		_ = ExecuteToolErrorRecall(t.Context(), caller, NewTurnRecallLedger(8), in)
		calls := caller.snapshot()
		if len(calls) != 1 || len(calls[0].Projects) != ActiveRecallProjectsMost || calls[0].Projects[0] != "proj-00" {
			t.Fatalf("projects not normalized/capped: %+v", calls)
		}
	})

	t.Run("sub-millisecond timeout clamps BudgetMs to at least 1", func(t *testing.T) {
		caller := &fakeActiveCaller{}
		in := NewToolErrorInput(true, "sess-subms", "cli:git", "sig-4", mainOwn).WithTimeout(500 * time.Microsecond)
		_ = ExecuteToolErrorRecall(t.Context(), caller, NewTurnRecallLedger(8), in)
		calls := caller.snapshot()
		if len(calls) != 1 || calls[0].BudgetMs < 1 {
			t.Fatalf("sub-millisecond timeout produced BudgetMs=%d, want >= 1", calls[0].BudgetMs)
		}
	})

	t.Run("whitespace item ID falls back to scope:sig instead of dropping antidote", func(t *testing.T) {
		caller := &fakeActiveCaller{
			fn: func(context.Context, string, wire.MemoryRecallParams) (wire.MemoryRecallResult, error) {
				return wire.MemoryRecallResult{
					Items: []wire.MemoryRecallItem{
						{ID: "   ", DoInstead: "Pass --root before running.", Status: wire.MemoryRecallItemStatusActive, Domain: wire.MemoryBriefDomainGeneral},
					},
				}, nil
			},
		}
		in := NewToolErrorInput(true, "sess-blank-id", "cli:git", "sig-5", mainOwn)
		reply := ExecuteToolErrorRecall(t.Context(), caller, NewTurnRecallLedger(8), in)
		if reply.Antidote != "Pass --root before running." || reply.ItemID != "cli:git:sig-5" {
			t.Fatalf("whitespace item ID dropped valid antidote: %+v", reply)
		}
	})
}

func TestQuotaDedupOverflowAndScoreNormalization(t *testing.T) {
	t.Run("SelectRecallOrRecent deduplicates intra-batch IDs and normalized text keeping newest", func(t *testing.T) {
		entries := []RecallEntry{
			NewRecallEntry("e1", "e1", "duplicate line", "world", nil, nil, "ext", 100, 0),
			NewRecallEntry("e2", "e2", "distinct middle", "world", nil, nil, "ext", 200, 1),
			NewRecallEntry("e1", "e1", "  DUPLICATE   LINE ", "world", nil, nil, "ext", 300, 2),
		}
		led := NewTurnRecallLedger(8)
		led.BeginTurn("sess-or-recent", nil)
		got := SelectRecallOrRecent(true, entries, "", "", "", led, "sess-or-recent", 1024, nil)
		if len(got) != 2 || got[0].ID() != "e2" || got[1].ID() != "e1" || got[1].Entry().Rank() != 300 {
			t.Fatalf("SelectRecallOrRecent returned duplicates or wrong order: %+v", got)
		}
	})

	t.Run("SelectRecallLegacy deduplicates intra-batch entries when ledger is nil", func(t *testing.T) {
		entries := []RecallEntry{
			makeRecallEntry("dup", "cobalt deploy checklist", "workflow", []string{"cobalt"}, 900, 1),
			makeRecallEntry("dup", "cobalt deploy checklist second", "workflow", []string{"cobalt"}, 800, 0),
			makeRecallEntry("other", "  COBALT   deploy checklist ", "workflow", []string{"cobalt"}, 700, 2),
		}
		got := SelectRecallLegacy(entries, "cobalt", "", "", nil, "", 4096, nil)
		if len(got) != 1 || got[0].Entry().Rank() != 900 {
			t.Fatalf("SelectRecallLegacy emitted duplicates without ledger: %+v", got)
		}
	})

	t.Run("SelectRecall does not overflow percentage budgets at large maxBytes", func(t *testing.T) {
		entries := []RecallEntry{
			makeRecallEntry("portrait:big", "portrait summary "+strings.Repeat("p", 500), "persona", []string{"cobalt"}, 990, 0),
			makeRecallEntry("rule-1", "cobalt workflow rule", "workflow", []string{"cobalt"}, 800, 1),
			makeRecallEntry("fact-1", "cobalt world fact", "world", []string{"cobalt"}, 700, 2),
		}
		got := SelectRecall(entries, "cobalt", "", "", nil, "", math.MaxInt/20, nil)
		if !slices.Contains(selectedRawIDs(got), "portrait:big") {
			t.Fatalf("percentage budget overflow dropped valid summary under large maxBytes: %v", selectedRawIDs(got))
		}
	})

	t.Run("ScoreEntry and weightedLexicalScore trim padded facets and tags consistently", func(t *testing.T) {
		matched, subjects, exact := ScoreEntry("body", " Workflow ", []string{" Redis "}, nil, []string{"workflow"})
		if matched != 1 || subjects != 1 || exact != 1 {
			t.Fatalf("ScoreEntry padded facet = (%d,%d,%d), want (1,1,1)", matched, subjects, exact)
		}
		classFacet, scoreFacet := weightedLexicalScore("body", " Workflow ", nil, nil, []string{"workflow"})
		if classFacet != lexicalMatchExactSubject || scoreFacet != lexicalWeightExactSubject {
			t.Fatalf("weightedLexicalScore padded facet = (%d,%d), want (%d,%d)", classFacet, scoreFacet, lexicalMatchExactSubject, lexicalWeightExactSubject)
		}
		classTag, scoreTag := weightedLexicalScore("body", "", []string{" Redis "}, nil, []string{"redis"})
		if classTag != lexicalMatchExactSubject || scoreTag != lexicalWeightExactSubject {
			t.Fatalf("weightedLexicalScore padded tag = (%d,%d), want (%d,%d)", classTag, scoreTag, lexicalMatchExactSubject, lexicalWeightExactSubject)
		}
	})
}

func TestResolveProjectCrossInputAliasConflict(t *testing.T) {
	t.Setenv(EnvMemoryLab, "1")
	t.Setenv(memorycontrols.EnvUniqueProjectAlias, "1")

	alpha := NewKnownProject("proj-alpha", "Alpha Platform", "ab", "alpha-core")
	beta := NewKnownProject("proj-beta", "Beta Console", "beta-ui")
	catalog := []KnownProject{alpha, beta}

	cases := []struct {
		name  string
		query string
		tag   string
	}{
		{
			name:  "exact slug in query conflicts with exact alias in tag",
			query: "proj-beta",
			tag:   "ab",
		},
		{
			name:  "prose mention in query conflicts with exact alias in tag",
			query: "review beta-ui retries",
			tag:   "ab",
		},
		{
			name:  "exact alias in query conflicts with prose mention in tag",
			query: "ab",
			tag:   "check beta-ui status",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotSlug, gotName := ResolveProjectWithContext("", false, "", "", NewProjectContext(nil, tc.query, tc.tag, catalog))
			if gotSlug != "" || gotName != "" {
				t.Fatalf("cross-project conflict resolved to (%q, %q), want empty fail-open", gotSlug, gotName)
			}
		})
	}
}

func TestRecallQuotaFatigueAndCacheProperties(t *testing.T) {
	t.Run("quota and channel selection preserve budget, dedup, and isolation", func(t *testing.T) {
		idPool := []string{"e1", " e1 ", "e2", "portrait:one", "profile:two", "lr-1", "person:p1", ""}
		rawPool := []string{"", "e1", "portrait:one", "profile:two", "lr-1", "person:p1"}
		facetPool := []string{"", "world", "workflow", " Workflow ", "tools", "people", "interaction"}
		tagPool := []string{
			"cobalt", " Cobalt ", "redis", "track:work", " Track:Work ",
			"track:life", " Track:Life ", "track:portrait", "TRACK:PORTRAIT",
			"scope:project:alpha", "scope:project:beta", "space:home",
		}
		textPool := []string{
			"cobalt pipeline rule",
			"  COBALT   pipeline rule ",
			"redis cache timeout note",
			"personal weekend plan",
			strings.Repeat("x", 120),
			strings.Repeat("y", 400),
		}

		assertResult := func(rt *rapid.T, label string, got []SelectedEntry, maxBytes int) {
			total := 0
			seenIDs := make(map[string]bool, len(got))
			seenNorms := make(map[string]bool, len(got))
			for _, item := range got {
				total += len(item.Text())
				if id := strings.TrimSpace(item.ID()); id != "" {
					if seenIDs[id] {
						rt.Fatalf("%s returned duplicate ID %q", label, id)
					}
					seenIDs[id] = true
				}
				if norm := defaultNormText(item.Text()); norm != "" {
					if seenNorms[norm] {
						rt.Fatalf("%s returned duplicate normalized text %q", label, norm)
					}
					seenNorms[norm] = true
				}
			}
			budget := max(0, maxBytes)
			if total > budget {
				rt.Fatalf("%s exceeded budget: %d > %d", label, total, budget)
			}
		}

		rapid.Check(t, func(rt *rapid.T) {
			n := rapid.IntRange(0, 14).Draw(rt, "entryCount")
			entries := make([]RecallEntry, 0, n)
			for i := range n {
				id := rapid.SampledFrom(idPool).Draw(rt, fmt.Sprintf("id_%d", i))
				rawID := rapid.SampledFrom(rawPool).Draw(rt, fmt.Sprintf("raw_%d", i))
				text := rapid.SampledFrom(textPool).Draw(rt, fmt.Sprintf("text_%d", i))
				facet := rapid.SampledFrom(facetPool).Draw(rt, fmt.Sprintf("facet_%d", i))
				tags := rapid.SliceOfN(rapid.SampledFrom(tagPool), 0, 3).Draw(rt, fmt.Sprintf("tags_%d", i))
				rank := rapid.IntRange(0, 1000).Draw(rt, fmt.Sprintf("rank_%d", i))
				entries = append(entries, NewRecallEntry(id, rawID, text, facet, tags, nil, "ext", rank, i))
			}
			budgetChoice := rapid.IntRange(0, 5).Draw(rt, "budgetKind")
			maxBytes := rapid.IntRange(-16, 1600).Draw(rt, "maxBytes")
			if budgetChoice == 5 {
				maxBytes = math.MaxInt / 20
			}
			query := rapid.SampledFrom([]string{"", "cobalt", "cobalt redis", "space:home"}).Draw(rt, "query")
			proj := rapid.SampledFrom([]string{"", "alpha"}).Draw(rt, "project")

			gotSNR := SelectRecall(entries, query, proj, "", nil, "", maxBytes, nil)
			assertResult(rt, "SelectRecall", gotSNR, maxBytes)
			gotLegacy := SelectRecallLegacy(entries, query, proj, "", nil, "", maxBytes, nil)
			assertResult(rt, "SelectRecallLegacy", gotLegacy, maxBytes)
			gotRecent := SelectRecallOrRecent(true, entries, query, proj, "", nil, "", maxBytes, nil)
			assertResult(rt, "SelectRecallOrRecent", gotRecent, maxBytes)

			if proj == "alpha" {
				for _, item := range gotSNR {
					scoped, matched := EntryProjectMatch(item.Entry().Tags(), "alpha", "")
					if scoped && !matched {
						rt.Fatalf("SelectRecall leaked foreign project entry: %+v", item.Entry().Tags())
					}
				}
			}

			gotWork := (Query{channel: routeWork, tag: query}).Select(true, entries, "", "", nil, "", maxBytes, nil)
			assertResult(rt, "routeWork", gotWork, maxBytes)
			for _, item := range gotWork {
				e := item.Entry()
				layer := ClassifyLayer(effectiveRawID(e), e.Facet())
				portrait := layer == LayerSummary || hasFoldedTag(e.Tags(), "track:portrait")
				life := hasFoldedTag(e.Tags(), "track:life")
				work := hasFoldedTag(e.Tags(), "track:work")
				if portrait || (life && !work) {
					rt.Fatalf("routeWork leaked personal/portrait item: id=%q raw=%q tags=%v", e.ID(), e.RawID(), e.Tags())
				}
			}

			gotLife := (Query{channel: routeLife, tag: query}).Select(true, entries, "", "", nil, "", maxBytes, nil)
			assertResult(rt, "routeLife", gotLife, maxBytes)
			for _, item := range gotLife {
				e := item.Entry()
				scoped, _ := EntryProjectMatch(e.Tags(), "", "")
				if scoped || hasFoldedTag(e.Tags(), "track:work") {
					rt.Fatalf("routeLife leaked work/project item: tags=%v", e.Tags())
				}
			}
		})
	})

	t.Run("ledger and fatigue state machine maintain strict bounds", func(t *testing.T) {
		t.Setenv(EnvMemoryLab, "1")
		t.Setenv(memorycontrols.EnvRepeatMemoryCooldown, "1")

		rapid.Check(t, func(rt *rapid.T) {
			capSessions := rapid.IntRange(1, 5).Draw(rt, "maxSessions")
			led := NewTurnRecallLedger(capSessions)
			sessions := []string{"s1", "s2", "s3", "s4", "s5", "s6"}
			steps := rapid.IntRange(1, 24).Draw(rt, "steps")
			for step := range steps {
				sess := rapid.SampledFrom(sessions).Draw(rt, fmt.Sprintf("sess_%d", step))
				op := rapid.IntRange(0, 4).Draw(rt, fmt.Sprintf("op_%d", step))
				switch op {
				case 0:
					q := rapid.SampledFrom([]string{"status check", "status check now", "deploy service"}).Draw(rt, fmt.Sprintf("q_%d", step))
					cwd := rapid.SampledFrom([]string{"/work/a", "/work/b"}).Draw(rt, fmt.Sprintf("cwd_%d", step))
					led.BeginTurnWithContext(sess, nil, q, cwd)
				case 1:
					id := fmt.Sprintf("id-%d", rapid.IntRange(0, 90).Draw(rt, fmt.Sprintf("uid_%d", step)))
					led.CommitUnifiedRecall(sess, []wire.MemoryRecallItemID{wire.MemoryRecallItemID(id)})
				case 2:
					id := fmt.Sprintf("err-%d", rapid.IntRange(0, 90).Draw(rt, fmt.Sprintf("eid_%d", step)))
					led.TryMarkToolErrorSeen(sess, wire.MemoryRecallItemID(id))
				case 3:
					id := fmt.Sprintf("mem-%d", rapid.IntRange(0, 90).Draw(rt, fmt.Sprintf("mid_%d", step)))
					led.SelectAndCommitWithTier1(sess, func(delivered func(string, string) bool, commit func(string, string), _ int, addTier1 func(int)) {
						if !delivered(id, "body "+id) {
							commit(id, "body "+id)
							addTier1(rapid.IntRange(-20, 200).Draw(rt, fmt.Sprintf("t1_%d", step)))
						}
					})
				case 4:
					id := fmt.Sprintf("act-%d", rapid.IntRange(0, 90).Draw(rt, fmt.Sprintf("aid_%d", step)))
					led.SelectAndCommitActiveRecallForScene(sess, []wire.MemoryRecallItem{
						{ID: wire.MemoryRecallItemID(id), Text: "active " + id, Status: wire.MemoryRecallItemStatusActive, Domain: wire.MemoryBriefDomainWork},
					}, wire.MemoryCallerSceneWorkSpace, "work", "", nil, 3, 512, nil)
				}

				if led.SessionCount() > capSessions {
					rt.Fatalf("SessionCount=%d exceeded cap %d", led.SessionCount(), capSessions)
				}
				if led.SessionTier1Bytes(sess) < 0 {
					rt.Fatalf("SessionTier1Bytes became negative: %d", led.SessionTier1Bytes(sess))
				}
				excl := led.ActiveRecallExcludeIDs(sess)
				if len(excl) > maxUnifiedSessionIDs {
					rt.Fatalf("ActiveRecallExcludeIDs len=%d > %d", len(excl), maxUnifiedSessionIDs)
				}
				seenExcl := make(map[wire.MemoryRecallItemID]bool, len(excl))
				for _, id := range excl {
					if seenExcl[id] {
						rt.Fatalf("duplicate ID %q in ActiveRecallExcludeIDs", id)
					}
					seenExcl[id] = true
				}
				errSeen := led.ToolErrorSeenIDs(sess)
				if len(errSeen) > maxUnifiedSessionIDs {
					rt.Fatalf("ToolErrorSeenIDs len=%d > %d", len(errSeen), maxUnifiedSessionIDs)
				}
			}
		})
	})

	t.Run("cache retry backoff is monotonic and bounded and concurrent access stays race-free", func(t *testing.T) {
		rapid.Check(t, func(rt *rapid.T) {
			a := rapid.IntRange(-10, 200).Draw(rt, "failuresA")
			b := rapid.IntRange(a, 200).Draw(rt, "failuresB")
			ba := RetryBackoff(a)
			bb := RetryBackoff(b)
			if ba < CacheRetryBase || ba > CacheRetryMax || bb < CacheRetryBase || bb > CacheRetryMax {
				rt.Fatalf("backoff out of bounds: a=%d->%s b=%d->%s", a, ba, b, bb)
			}
			if bb < ba {
				rt.Fatalf("backoff not monotonic: a=%d->%s > b=%d->%s", a, ba, b, bb)
			}
		})

		var mu sync.Mutex
		gen := uint64(1)
		version := 0
		cache := NewBatchCache(func(context.Context) ([]string, ReadOutcome) {
			mu.Lock()
			v := version
			mu.Unlock()
			return []string{fmt.Sprintf("v-%d", v)}, (ReadOutcome{}).WithSource(false)
		}, func() uint64 {
			mu.Lock()
			defer mu.Unlock()
			return gen
		}, func(b []string) bool { return len(b) > 0 }, nil)

		ctx := t.Context()
		var wg sync.WaitGroup
		for w := range 4 {
			wg.Add(1)
			go func(worker int) {
				defer wg.Done()
				for i := range 25 {
					switch (worker + i) % 4 {
					case 0:
						_, _ = cache.Get(ctx, 50*time.Millisecond, context.DeadlineExceeded)
					case 1:
						_ = cache.Cached(ctx)
					case 2:
						mu.Lock()
						version++
						if i%5 == 0 {
							gen++
						}
						mu.Unlock()
						cache.NotifyChange(ctx)
					case 3:
						cache.Invalidate()
					}
				}
			}(w)
		}
		wg.Wait()
		waitCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		if err := cache.Wait(waitCtx); err != nil {
			t.Fatalf("cache.Wait failed: %v", err)
		}
	})
}
