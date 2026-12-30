package memsrc

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"unsafe"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/exitline"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/voice"
)

func buildSourceRefSyntheticEntries(n int, asOfDay string) map[string]*entry.Entry {
	entries := make(map[string]*entry.Entry, n)
	for i := 0; i < n; i++ {
		id := fmt.Sprintf("sr-%05d", i)
		e := &entry.Entry{
			ID:     id,
			Facet:  entry.Work,
			Domain: entry.Work,
			Grain:  entry.Class,
			Status: entry.Stable,
			Origin: entry.Behavior,
			Text:   fmt.Sprintf("Synthetic operational pattern %05d for orchard service", i),
			Count:  2 + (i % 4),
			First:  "2026-08-01",
			Last:   "2026-11-15",
			Evidence: []entry.Evidence{
				{
					Source: entry.SrcChat,
					Ref:    fmt.Sprintf("chats/c-%03d", i%80),
					Day:    "2026-08-01",
					N:      10 + (i % 20),
					Who:    entry.WhoSelf,
					Role:   voice.RoleUser,
					Quote:  "baseline note",
				},
				{
					Source: entry.SrcChat,
					Ref:    fmt.Sprintf("chats/c-%03d", (i+1)%80),
					Day:    "2026-11-15",
					N:      40 + (i % 30),
					Who:    entry.WhoSelf,
					Role:   voice.RoleUser,
				},
			},
		}
		switch {
		case i == 0:
			// Curated standing candidate with multi-row authority tie-break on same day:
			// row 0 has higher authority than row 1 (which is the latest representative row).
			e.Facet = entry.Interaction
			e.Domain = ""
			e.Pinned = true
			e.Text = "Always verify dry-run output before applying configuration changes."
			e.Last = "2026-12-20"
			e.Evidence = []entry.Evidence{
				{
					Source:    entry.SrcChat,
					Ref:       "chats/c-standing-auth",
					Day:       "2026-12-20",
					N:         12,
					Who:       entry.WhoSelf,
					Role:      voice.RoleUser,
					Authority: entry.AuthDirectSelfCorrection,
					Quote:     "Always check dry-run output first.",
				},
				{
					Source: entry.SrcChat,
					Ref:    "chats/c-standing-plain",
					Day:    "2026-12-20",
					N:      99,
					Who:    "other",
					Role:   voice.RoleOther,
					Quote:  "noted",
				},
			}
		case i == 1:
			// Non-standing base entry with distinctive SourceRef for scene query matching
			// and empty Ref on latest row so sidecar read is required to find row 0.
			e.Last = "2026-12-20"
			e.Evidence = []entry.Evidence{
				{
					Source:    entry.SrcChat,
					Ref:       "chats/c-special",
					Day:       "2026-12-20",
					N:         77,
					Who:       entry.WhoSelf,
					Role:      voice.RoleUser,
					Authority: entry.AuthDirectSelfStatement,
					Quote:     "special reference row",
				},
				{
					Source: entry.SrcChat,
					Ref:    "",
					Day:    "2026-12-22",
					N:      88,
					Who:    entry.WhoSelf,
					Role:   voice.RoleUser,
				},
			}
		case i%10 == 0:
			e.Facet = entry.Workflow
			e.Last = asOfDay
		case i%7 == 0:
			e.Facet = entry.World
			e.OriginSpace = "work-main"
			e.Scopes = []entry.Scope{{Kind: "project", Name: "proj-alpha"}}
		}
		entries[id] = e
	}
	return entries
}

func openLazySyntheticStore(t *testing.T, entries map[string]*entry.Entry) (*store.Store, string) {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	st.Lock()
	st.S.Entries = entries
	if _, err := st.SaveHotStateOnly(); err != nil {
		st.Unlock()
		t.Fatalf("SaveHotStateOnly: %v", err)
	}
	if _, err := st.MigrateToSplit(store.SplitMigrateOptions{}); err != nil {
		st.Unlock()
		t.Fatalf("MigrateToSplit: %v", err)
	}
	st.Unlock()
	if err := st.Close(); err != nil {
		t.Fatalf("Close initial store: %v", err)
	}
	lazy, err := store.OpenWithOptions(dir, store.OpenOptions{
		LazyEvidence:      true,
		LazyLedgers:       true,
		LazyMemberSummary: true,
		SlimServeEntries:  true,
	})
	if err != nil {
		t.Fatalf("OpenWithOptions lazy: %v", err)
	}
	return lazy, dir
}

func pullAllHubPages(t *testing.T, st *store.State, extras []Extra, p Params) ([]Entry, int) {
	t.Helper()
	ctx := context.Background()
	var all []Entry
	pages := 0
	after := ""
	for {
		cur := p
		cur.After = after
		res, _, err := HubPageWithContext(ctx, st, nil, extras, cur)
		if err != nil {
			t.Fatalf("HubPageWithContext page %d: %v", pages, err)
		}
		all = append(all, res.Entries...)
		pages++
		if !res.HasMore {
			break
		}
		if res.After == "" {
			t.Fatalf("page %d returned HasMore=true with empty After cursor", pages)
		}
		after = res.After
		if pages > 5000 {
			t.Fatalf("pagination did not terminate after %d pages", pages)
		}
	}
	return all, pages
}

func TestSourceRefPrecomputedZeroEvidenceReads25K(t *testing.T) {
	ClearPagePoolCache()
	t.Cleanup(ClearPagePoolCache)

	const totalEntries = 25000
	asOfDay := "2026-12-25"
	st, _ := openLazySyntheticStore(t, buildSourceRefSyntheticEntries(totalEntries, asOfDay))
	defer st.Close()

	if probe := st.S.Entries["sr-00001"]; probe == nil || !st.S.IsEvidenceLazy(probe) || len(probe.Evidence) > 1 {
		t.Fatalf("expected sr-00001 to have externalized lazy evidence, got lazy=%v len=%d", st.S.IsEvidenceLazy(probe), len(probe.Evidence))
	}

	baseParams := Params{
		Contribution:    "memory",
		Limit:           200,
		AsOfDay:         asOfDay,
		StandingProfile: StandingProfileNucleus4K,
		ResidentBytes:   Nucleus4KTotalBudgetBytes,
		UnifiedLine:     true,
	}

	// Pull #1: cold pool build + full 125-page pull to warm pool and lazy per-slot state.
	pull1, pages1 := pullAllHubPages(t, st.S, nil, baseParams)
	if len(pull1) != totalEntries {
		t.Fatalf("pull #1 entries = %d, want %d (pages=%d)", len(pull1), totalEntries, pages1)
	}
	byID := make(map[string]Entry, len(pull1))
	for _, ent := range pull1 {
		byID[ent.ID] = ent
	}
	if got := byID["sr-00000"].SourceRef; got != "chats/c-standing-auth@2026-12-20#n12" {
		t.Fatalf("standing sr-00000 SourceRef = %q, want chats/c-standing-auth@2026-12-20#n12", got)
	}
	if got := byID["sr-00001"].SourceRef; got != "chats/c-special@2026-12-20#n77" {
		t.Fatalf("base sr-00001 SourceRef = %q, want chats/c-special@2026-12-20#n77", got)
	}

	// Pull #2: unchanged state must perform 0 evidence disk reads and 0 evidence cache lookups.
	evBefore := st.S.EvidenceDiskReads()
	rcBefore := st.S.ServeReadCacheStats()
	pull2, pages2 := pullAllHubPages(t, st.S, nil, baseParams)
	evAfter := st.S.EvidenceDiskReads()
	rcAfter := st.S.ServeReadCacheStats()
	if len(pull2) != len(pull1) {
		t.Fatalf("pull #2 entries = %d (pages=%d), want %d", len(pull2), pages2, len(pull1))
	}
	if evAfter != evBefore {
		t.Fatalf("pull #2 triggered %d evidence disk reads, want 0", evAfter-evBefore)
	}
	if rcAfter.Hits != rcBefore.Hits || rcAfter.Misses != rcBefore.Misses {
		t.Fatalf("pull #2 touched serveReadCache (hits +%d, misses +%d), want 0",
			rcAfter.Hits-rcBefore.Hits, rcAfter.Misses-rcBefore.Misses)
	}
	for _, ent := range pull2 {
		if ent.SourceRef == "" {
			t.Fatalf("pull #2 emitted entry %s with empty SourceRef", ent.ID)
		}
	}

	// Scene queries on warm pool (without layers, by SourceRef token, with layers, with space/project)
	// must all perform 0 evidence reads.
	sceneCases := []struct {
		name      string
		params    Params
		wantID    string
		wantCount int // >0 requires at least wantCount matches
	}{
		{
			name: "scene_no_layers_full_scan",
			params: Params{
				Contribution:    "memory",
				Limit:           200,
				AsOfDay:         asOfDay,
				StandingProfile: StandingProfileNucleus4K,
				ResidentBytes:   Nucleus4KTotalBudgetBytes,
				UnifiedLine:     true,
				Domain:          WireDomainWork,
				Query:           "orchard",
			},
			wantCount: 100,
		},
		{
			name: "scene_query_matches_precomputed_source_ref",
			params: Params{
				Contribution:    "memory",
				Limit:           200,
				AsOfDay:         asOfDay,
				StandingProfile: StandingProfileNucleus4K,
				ResidentBytes:   Nucleus4KTotalBudgetBytes,
				UnifiedLine:     true,
				Query:           "chats/c-special@2026-12-20#n77",
			},
			wantID:    "sr-00001",
			wantCount: 1,
		},
		{
			name: "scene_with_layers",
			params: Params{
				Contribution:    "memory",
				Limit:           200,
				AsOfDay:         asOfDay,
				StandingProfile: StandingProfileNucleus4K,
				ResidentBytes:   Nucleus4KTotalBudgetBytes,
				UnifiedLine:     true,
				Domain:          WireDomainWork,
				Layers:          []string{WireLayerInteractionRule},
			},
			wantCount: 100,
		},
		{
			name: "scene_with_space_and_project",
			params: Params{
				Contribution:    "memory",
				Limit:           200,
				AsOfDay:         asOfDay,
				StandingProfile: StandingProfileNucleus4K,
				ResidentBytes:   Nucleus4KTotalBudgetBytes,
				UnifiedLine:     true,
				Space:           "work-main",
				Projects:        []string{"proj-alpha"},
			},
			wantCount: 100,
		},
	}

	for _, tc := range sceneCases {
		t.Run(tc.name, func(t *testing.T) {
			ev0 := st.S.EvidenceDiskReads()
			rc0 := st.S.ServeReadCacheStats()
			got, _ := pullAllHubPages(t, st.S, nil, tc.params)
			ev1 := st.S.EvidenceDiskReads()
			rc1 := st.S.ServeReadCacheStats()
			if ev1 != ev0 {
				t.Fatalf("%s triggered %d evidence disk reads, want 0", tc.name, ev1-ev0)
			}
			if rc1.Hits != rc0.Hits || rc1.Misses != rc0.Misses {
				t.Fatalf("%s touched serveReadCache (hits +%d, misses +%d), want 0",
					tc.name, rc1.Hits-rc0.Hits, rc1.Misses-rc0.Misses)
			}
			if len(got) < tc.wantCount {
				t.Fatalf("%s returned %d entries, want >= %d", tc.name, len(got), tc.wantCount)
			}
			for _, ent := range got {
				if ent.SourceRef == "" {
					t.Fatalf("%s emitted entry %s with empty SourceRef", tc.name, ent.ID)
				}
			}
			if tc.wantID != "" {
				found := false
				for _, ent := range got {
					if ent.ID == tc.wantID {
						found = true
						if ent.SourceRef != "chats/c-special@2026-12-20#n77" {
							t.Fatalf("%s matched %s with SourceRef=%q, want chats/c-special@2026-12-20#n77", tc.name, ent.ID, ent.SourceRef)
						}
					}
				}
				if !found {
					t.Fatalf("%s did not return expected entry %s", tc.name, tc.wantID)
				}
			}
		})
	}

	// Also verify repeated scene queries perform 0 evidence reads without any prior full pull
	// (once the first scene scan resolves lazy unified-line slots on the fresh pool).
	t.Run("scene_repeated_without_prior_full_pull", func(t *testing.T) {
		ClearPagePoolCache()
		sceneParams := Params{
			Contribution:    "memory",
			Limit:           200,
			AsOfDay:         asOfDay,
			StandingProfile: StandingProfileNucleus4K,
			ResidentBytes:   Nucleus4KTotalBudgetBytes,
			UnifiedLine:     true,
			Query:           "chats/c-special@2026-12-20#n77",
		}
		first, _ := pullAllHubPages(t, st.S, nil, sceneParams)
		if len(first) != 1 || first[0].ID != "sr-00001" {
			t.Fatalf("first cold scene scan got=%+v, want sr-00001", first)
		}
		ev0 := st.S.EvidenceDiskReads()
		rc0 := st.S.ServeReadCacheStats()
		got, _ := pullAllHubPages(t, st.S, nil, sceneParams)
		ev1 := st.S.EvidenceDiskReads()
		rc1 := st.S.ServeReadCacheStats()
		if ev1 != ev0 {
			t.Fatalf("second scene scan triggered %d evidence disk reads, want 0", ev1-ev0)
		}
		if rc1.Hits != rc0.Hits || rc1.Misses != rc0.Misses {
			t.Fatalf("second scene scan touched serveReadCache (hits +%d, misses +%d), want 0",
				rc1.Hits-rc0.Hits, rc1.Misses-rc0.Misses)
		}
		if len(got) != 1 || got[0].ID != "sr-00001" || got[0].SourceRef != "chats/c-special@2026-12-20#n77" {
			t.Fatalf("second scene scan got=%+v, want sr-00001 with precomputed SourceRef", got)
		}
	})

	// Verify that for entries carrying valid Claims (normal migrated store), even the VERY FIRST
	// scene query right after a cold pool build performs 0 evidence reads (confirming no separate
	// scene-path evidence read exists; the first-touch reads above are solely the pre-existing
	// e.Claims==nil legacy fallback in unifiedRecallMeta.resolveSlotViewWithCache).
	t.Run("first_cold_scene_zero_reads_with_valid_claims", func(t *testing.T) {
		ClearPagePoolCache()
		withClaims := buildSourceRefSyntheticEntries(1000, asOfDay)
		for _, e := range withClaims {
			if c, err := entry.LegacyClaims(e, e.First); err == nil {
				c.Seen = entry.ClaimsSeenDigest(e.Evidence)
				e.Claims = c
			}
		}
		stClaims, _ := openLazySyntheticStore(t, withClaims)
		defer stClaims.Close()

		claimsSrc := &exitline.ClaimsSource{Mode: exitline.ClaimsReadOn}
		coldP := baseParams
		coldP.Limit = 1
		coldP.ClaimsSource = claimsSrc
		if _, _, err := HubPageWithContext(context.Background(), stClaims.S, nil, nil, coldP); err != nil {
			t.Fatalf("cold build with claims: %v", err)
		}
		ev0 := stClaims.S.EvidenceDiskReads()
		rc0 := stClaims.S.ServeReadCacheStats()
		got, _ := pullAllHubPages(t, stClaims.S, nil, Params{
			Contribution:    "memory",
			Limit:           200,
			AsOfDay:         asOfDay,
			StandingProfile: StandingProfileNucleus4K,
			ResidentBytes:   Nucleus4KTotalBudgetBytes,
			UnifiedLine:     true,
			ClaimsSource:    claimsSrc,
			Query:           "chats/c-special@2026-12-20#n77",
		})
		ev1 := stClaims.S.EvidenceDiskReads()
		rc1 := stClaims.S.ServeReadCacheStats()
		if ev1 != ev0 {
			t.Fatalf("first cold scene with valid claims triggered %d evidence disk reads, want 0", ev1-ev0)
		}
		if rc1.Hits != rc0.Hits || rc1.Misses != rc0.Misses {
			t.Fatalf("first cold scene with valid claims touched serveReadCache (hits +%d, misses +%d), want 0",
				rc1.Hits-rc0.Hits, rc1.Misses-rc0.Misses)
		}
		if len(got) != 1 || got[0].ID != "sr-00001" || got[0].SourceRef != "chats/c-special@2026-12-20#n77" {
			t.Fatalf("first cold scene with valid claims got=%+v, want sr-00001", got)
		}
	})
}

func TestSourceRefByteForByteParityFullPaginatedAndScene(t *testing.T) {
	ClearPagePoolCache()
	t.Cleanup(ClearPagePoolCache)

	asOfDay := "2026-12-25"
	inMem := &store.State{Entries: buildSourceRefSyntheticEntries(120, asOfDay)}
	lazy, _ := openLazySyntheticStore(t, buildSourceRefSyntheticEntries(120, asOfDay))
	defer lazy.Close()

	extras := []Extra{{
		LedgerItems: []entry.ResidentLedgerItem{{
			ID:             "lr-parity-1",
			Kind:           entry.LedgerKindRule,
			Status:         entry.LedgerStatusActive,
			Origin:         "extracted",
			ConfirmedBy:    "evidence_auto",
			Scope:          "project:proj-alpha",
			Text:           "Keep generated fixtures inside the test temp directory.",
			CompactText:    "Keep test fixtures inside temp dir.",
			LastEvidenceAt: "2026-12-18",
		}},
		Stances: []entry.StanceExportView{{
			ID:        "st-parity-1",
			Layer:     WireLayerStance,
			Domain:    WireDomainWork,
			Topic:     "benchmarking",
			Text:      "Prefer deterministic synthetic benchmarks over ad-hoc timing.",
			Rank:      900,
			Status:    "active",
			SourceRef: "chats/c-stance@2026-12-19#n5",
			UpdatedAt: "2026-12-19",
		}},
	}}

	cases := []struct {
		name   string
		params Params
	}{
		{
			name: "full",
			params: Params{
				Contribution:    "memory",
				Limit:           200,
				AsOfDay:         asOfDay,
				StandingProfile: StandingProfileNucleus4K,
				ResidentBytes:   Nucleus4KTotalBudgetBytes,
				UnifiedLine:     true,
			},
		},
		{
			name: "paginated_limit_7",
			params: Params{
				Contribution:    "memory",
				Limit:           7,
				AsOfDay:         asOfDay,
				StandingProfile: StandingProfileNucleus4K,
				ResidentBytes:   Nucleus4KTotalBudgetBytes,
				UnifiedLine:     true,
			},
		},
		{
			name: "scene_no_layers",
			params: Params{
				Contribution:    "memory",
				Limit:           25,
				AsOfDay:         asOfDay,
				StandingProfile: StandingProfileNucleus4K,
				ResidentBytes:   Nucleus4KTotalBudgetBytes,
				UnifiedLine:     true,
				Domain:          WireDomainWork,
				Query:           "orchard",
			},
		},
		{
			name: "scene_source_ref_query",
			params: Params{
				Contribution:    "memory",
				Limit:           25,
				AsOfDay:         asOfDay,
				StandingProfile: StandingProfileNucleus4K,
				ResidentBytes:   Nucleus4KTotalBudgetBytes,
				UnifiedLine:     true,
				Query:           "chats/c-special@2026-12-20#n77",
			},
		},
		{
			name: "scene_with_layers_and_project",
			params: Params{
				Contribution:    "memory",
				Limit:           25,
				AsOfDay:         asOfDay,
				StandingProfile: StandingProfileNucleus4K,
				ResidentBytes:   Nucleus4KTotalBudgetBytes,
				UnifiedLine:     true,
				Space:           "work-main",
				Projects:        []string{"proj-alpha"},
				Layers:          []string{WireLayerFact, WireLayerStance},
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ClearPagePoolCache()
			gotMem, pagesMem := pullAllHubPages(t, inMem, extras, tc.params)
			ClearPagePoolCache()
			gotLazy, pagesLazy := pullAllHubPages(t, lazy.S, extras, tc.params)

			if pagesMem != pagesLazy {
				t.Fatalf("%s page count mismatch: inMem=%d lazy=%d", tc.name, pagesMem, pagesLazy)
			}
			bMem, err := json.Marshal(gotMem)
			if err != nil {
				t.Fatalf("marshal inMem: %v", err)
			}
			bLazy, err := json.Marshal(gotLazy)
			if err != nil {
				t.Fatalf("marshal lazy: %v", err)
			}
			if !bytes.Equal(bMem, bLazy) {
				t.Fatalf("%s JSON output differs between in-memory and lazy-evidence pools", tc.name)
			}
			nonEmptyCurated := 0
			for _, ent := range gotLazy {
				if raw, ok := inMem.Entries[ent.ID]; ok {
					want := expectedSourceRefIndependent(raw.Evidence)
					if ent.SourceRef != want {
						t.Fatalf("%s entry %s SourceRef = %q, want independent %q", tc.name, ent.ID, ent.SourceRef, want)
					}
					if ent.SourceRef != "" {
						nonEmptyCurated++
					}
				}
			}
			if nonEmptyCurated == 0 {
				t.Fatalf("%s expected >0 non-empty curated SourceRef values, got 0", tc.name)
			}
			sum := sha256.Sum256(bLazy)
			t.Logf("PARITY_SHA256 %s entries=%d pages=%d nonEmptyCurated=%d sha256=%s", tc.name, len(gotLazy), pagesLazy, nonEmptyCurated, hex.EncodeToString(sum[:]))
		})
	}
}

func TestSourceRefUpdatesImmediatelyOnAllMutations(t *testing.T) {
	ClearPagePoolCache()
	t.Cleanup(ClearPagePoolCache)

	asOfDay := "2026-12-25"
	p := Params{
		Contribution:    "memory",
		Limit:           200,
		AsOfDay:         asOfDay,
		StandingProfile: StandingProfileNucleus4K,
		ResidentBytes:   Nucleus4KTotalBudgetBytes,
		UnifiedLine:     true,
	}

	findEntry := func(t *testing.T, st *store.State, id string, qp Params) (Entry, bool) {
		t.Helper()
		all, _ := pullAllHubPages(t, st, nil, qp)
		for _, ent := range all {
			if ent.ID == id {
				return ent, true
			}
		}
		return Entry{}, false
	}

	// Curated standing path: nucleus4k only admits confirmed ledger hard rules and
	// general ov:profile: extras (neither passes through buildStandingItems' curated
	// sourceRef precomputation), so curated standing entries are verified under
	// StandingProfileApplicability with a scene parameter to emit Contract 2 metadata.
	pStand := p
	pStand.StandingProfile = StandingProfileApplicability
	pStand.ResidentBytes = MaxResidentBytes
	pStand.Domain = WireDomainGeneral

	// Part 1: Small in-place State mutations (no ClearPagePoolCache between reads).
	st := &store.State{Entries: buildSourceRefSyntheticEntries(16, asOfDay)}
	eBase := st.Entries["sr-00002"]
	eStand := st.Entries["sr-00000"]

	// Baseline read populates pool cache.
	ent, ok := findEntry(t, st, "sr-00002", p)
	if !ok || ent.SourceRef != "chats/c-003@2026-11-15#n42" {
		t.Fatalf("initial sr-00002 ok=%v SourceRef=%q", ok, ent.SourceRef)
	}
	entS, ok := findEntry(t, st, "sr-00000", pStand)
	if !ok || !entS.Standing || entS.SourceRef != "chats/c-standing-auth@2026-12-20#n12" {
		t.Fatalf("initial sr-00000 ok=%v standing=%v SourceRef=%q", ok, entS.Standing, entS.SourceRef)
	}

	// 1. Add newer evidence row.
	eBase.Evidence = append(eBase.Evidence, entry.Evidence{
		Source: entry.SrcChat, Ref: "chats/c-added", Day: "2026-12-24", N: 55,
		Who: entry.WhoSelf, Role: voice.RoleUser,
	})
	eStand.Evidence = append(eStand.Evidence, entry.Evidence{
		Source: entry.SrcChat, Ref: "chats/c-standing-new", Day: "2026-12-24", N: 66,
		Who: entry.WhoSelf, Role: voice.RoleUser, Authority: entry.AuthDirectSelfCorrection,
		Quote: "Updated standing instruction.",
	})
	if ent, ok := findEntry(t, st, "sr-00002", p); !ok || ent.SourceRef != "chats/c-added@2026-12-24#n55" {
		t.Fatalf("after add: sr-00002 ok=%v SourceRef=%q", ok, ent.SourceRef)
	}
	if entS, ok := findEntry(t, st, "sr-00000", pStand); !ok || !entS.Standing || entS.SourceRef != "chats/c-standing-new@2026-12-24#n66" {
		t.Fatalf("after add: sr-00000 ok=%v standing=%v SourceRef=%q", ok, entS.Standing, entS.SourceRef)
	}

	// 2. Modify existing winning evidence row (N-only, then Ref+Day).
	eBase.Evidence[len(eBase.Evidence)-1].N = 99
	if ent, ok := findEntry(t, st, "sr-00002", p); !ok || ent.SourceRef != "chats/c-added@2026-12-24#n99" {
		t.Fatalf("after modify N: sr-00002 ok=%v SourceRef=%q", ok, ent.SourceRef)
	}
	eBase.Evidence[len(eBase.Evidence)-1].Ref = "chats/c-edited"
	eBase.Evidence[len(eBase.Evidence)-1].Day = "2026-12-25"
	if ent, ok := findEntry(t, st, "sr-00002", p); !ok || ent.SourceRef != "chats/c-edited@2026-12-25#n99" {
		t.Fatalf("after modify Ref+Day: sr-00002 ok=%v SourceRef=%q", ok, ent.SourceRef)
	}

	// 3. Delete winning evidence row -> falls back to older row; delete all -> empty SourceRef.
	eBase.Evidence = eBase.Evidence[:len(eBase.Evidence)-1]
	if ent, ok := findEntry(t, st, "sr-00002", p); !ok || ent.SourceRef != "chats/c-003@2026-11-15#n42" {
		t.Fatalf("after delete winning row: sr-00002 ok=%v SourceRef=%q", ok, ent.SourceRef)
	}
	eBase.Evidence = nil
	if ent, ok := findEntry(t, st, "sr-00002", p); !ok || ent.SourceRef != "" {
		t.Fatalf("after delete all evidence: sr-00002 ok=%v SourceRef=%q, want empty", ok, ent.SourceRef)
	}

	// 4. Mark wrong (rejected verdict) -> immediately disappears.
	eWrong := st.Entries["sr-00003"]
	if ent, ok := findEntry(t, st, "sr-00003", p); !ok || ent.SourceRef == "" {
		t.Fatalf("before mark wrong: sr-00003 ok=%v SourceRef=%q", ok, ent.SourceRef)
	}
	eWrong.Verdicts = append(eWrong.Verdicts, entry.Verdict{Mark: "wrong", At: "2026-12-25T00:00:00Z"})
	if ent, ok := findEntry(t, st, "sr-00003", p); ok {
		t.Fatalf("after mark wrong: sr-00003 still returned with SourceRef=%q", ent.SourceRef)
	}

	// 5. Retire -> immediately disappears from hub active pull.
	eRetire := st.Entries["sr-00004"]
	if ent, ok := findEntry(t, st, "sr-00004", p); !ok || ent.SourceRef == "" {
		t.Fatalf("before retire: sr-00004 ok=%v SourceRef=%q", ok, ent.SourceRef)
	}
	eRetire.Status = entry.Retired
	if ent, ok := findEntry(t, st, "sr-00004", p); ok {
		t.Fatalf("after retire: sr-00004 still returned with SourceRef=%q", ent.SourceRef)
	}

	// 6. Withdraw / retract (Deleted=true and ExitQuarantine) -> immediately disappears.
	eDel := st.Entries["sr-00005"]
	if ent, ok := findEntry(t, st, "sr-00005", p); !ok || ent.SourceRef == "" {
		t.Fatalf("before delete/withdraw: sr-00005 ok=%v SourceRef=%q", ok, ent.SourceRef)
	}
	eDel.Deleted = true
	if ent, ok := findEntry(t, st, "sr-00005", p); ok {
		t.Fatalf("after withdraw (Deleted): sr-00005 still returned with SourceRef=%q", ent.SourceRef)
	}
	pq := p
	pq.ExitQuarantine = entry.NewExitQuarantine([]string{"sr-00006"})
	if ent, ok := findEntry(t, st, "sr-00006", pq); ok {
		t.Fatalf("after quarantine withdraw: sr-00006 still returned with SourceRef=%q", ent.SourceRef)
	}

	// Part 2: On-disk lazy evidence persistence + reload (new *store.State snapshot).
	lazy1, dir := openLazySyntheticStore(t, buildSourceRefSyntheticEntries(32, asOfDay))
	if ent, ok := findEntry(t, lazy1.S, "sr-00001", p); !ok || ent.SourceRef != "chats/c-special@2026-12-20#n77" {
		lazy1.Close()
		t.Fatalf("lazy1 sr-00001 ok=%v SourceRef=%q", ok, ent.SourceRef)
	}
	if entS, ok := findEntry(t, lazy1.S, "sr-00000", pStand); !ok || !entS.Standing || entS.SourceRef != "chats/c-standing-auth@2026-12-20#n12" {
		lazy1.Close()
		t.Fatalf("lazy1 standing sr-00000 ok=%v standing=%v SourceRef=%q", ok, entS.Standing, entS.SourceRef)
	}
	lazy1.Close()

	// Mutate evidence on disk, save, reopen lazy, verify new SourceRef immediately without ClearPagePoolCache.
	rw, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open rw: %v", err)
	}
	rw.Lock()
	eDisk := rw.S.Entries["sr-00001"]
	eDisk.Evidence = append(rw.S.EntryEvidence(eDisk), entry.Evidence{
		Source: entry.SrcChat, Ref: "chats/c-disk-updated", Day: "2026-12-25", N: 123,
		Who: entry.WhoSelf, Role: voice.RoleUser, Authority: entry.AuthDirectSelfCorrection,
	})
	eStandDisk := rw.S.Entries["sr-00000"]
	eStandDisk.Evidence = append(rw.S.EntryEvidence(eStandDisk), entry.Evidence{
		Source: entry.SrcChat, Ref: "chats/c-standing-disk", Day: "2026-12-25", N: 124,
		Who: entry.WhoSelf, Role: voice.RoleUser, Authority: entry.AuthDirectSelfCorrection,
		Quote: "Updated standing instruction on disk.",
	})
	if _, err := rw.SaveHotStateOnly(); err != nil {
		rw.Unlock()
		rw.Close()
		t.Fatalf("SaveHotStateOnly updated: %v", err)
	}
	rw.Unlock()
	rw.Close()

	lazy2, err := store.OpenWithOptions(dir, store.OpenOptions{
		LazyEvidence: true, LazyLedgers: true, LazyMemberSummary: true, SlimServeEntries: true,
	})
	if err != nil {
		t.Fatalf("reopen lazy2: %v", err)
	}
	defer lazy2.Close()
	if ent, ok := findEntry(t, lazy2.S, "sr-00001", p); !ok || ent.SourceRef != "chats/c-disk-updated@2026-12-25#n123" {
		t.Fatalf("lazy2 after disk update: sr-00001 ok=%v SourceRef=%q", ok, ent.SourceRef)
	}
	if entS, ok := findEntry(t, lazy2.S, "sr-00000", pStand); !ok || !entS.Standing || entS.SourceRef != "chats/c-standing-disk@2026-12-25#n124" {
		t.Fatalf("lazy2 after disk update: standing sr-00000 ok=%v standing=%v SourceRef=%q", ok, entS.Standing, entS.SourceRef)
	}
}

func TestSourceRefPoolBuildLatencyAndMemory25K(t *testing.T) {
	ClearPagePoolCache()
	t.Cleanup(ClearPagePoolCache)

	const totalEntries = 25000
	const runs = 5
	asOfDay := "2026-12-25"

	initStore, dir := openLazySyntheticStore(t, buildSourceRefSyntheticEntries(totalEntries, asOfDay))
	initStore.Close()

	p := Params{
		Contribution:    "memory",
		Limit:           1,
		AsOfDay:         asOfDay,
		StandingProfile: StandingProfileNucleus4K,
		ResidentBytes:   Nucleus4KTotalBudgetBytes,
		UnifiedLine:     true,
	}

	durations := make([]time.Duration, 0, runs)
	var headerDeltaBytes, uniqueStringBytes, uniqueStrings, poolItemCount int
	for i := 0; i < runs; i++ {
		ClearPagePoolCache()
		st, err := store.OpenWithOptions(dir, store.OpenOptions{
			LazyEvidence: true, LazyLedgers: true, LazyMemberSummary: true, SlimServeEntries: true,
		})
		if err != nil {
			t.Fatalf("run %d OpenWithOptions: %v", i, err)
		}
		t0 := time.Now()
		res, counts, err := HubPageWithContext(context.Background(), st.S, nil, nil, p)
		elapsed := time.Since(t0)
		if i == runs-1 {
			pagePoolCache.mu.RLock()
			if len(pagePoolCache.bases) > 0 && pagePoolCache.bases[0].base != nil {
				items := pagePoolCache.bases[0].base.items
				poolItemCount = len(items)
				headerDeltaBytes = poolItemCount * int(unsafe.Sizeof(""))
				seenPtr := make(map[*byte]struct{}, 1024)
				for _, ci := range items {
					if ci.sourceRef == "" {
						continue
					}
					ptr := unsafe.StringData(ci.sourceRef)
					if _, dup := seenPtr[ptr]; !dup {
						seenPtr[ptr] = struct{}{}
						uniqueStrings++
						uniqueStringBytes += len(ci.sourceRef)
					}
				}
			}
			pagePoolCache.mu.RUnlock()
		}
		st.Close()
		if err != nil {
			t.Fatalf("run %d HubPageWithContext: %v", i, err)
		}
		if len(res.Entries) != 1 || counts.Entries != totalEntries {
			t.Fatalf("run %d unexpected result len=%d counts=%d", i, len(res.Entries), counts.Entries)
		}
		durations = append(durations, elapsed)
	}

	totalMemBytes := headerDeltaBytes + uniqueStringBytes
	const maxAllowedMemBytes = 2 * 1024 * 1024
	if poolItemCount == 0 || totalMemBytes > maxAllowedMemBytes {
		t.Fatalf("resident sourceRef memory out of bounds: items=%d total=%dB (limit=%dB)",
			poolItemCount, totalMemBytes, maxAllowedMemBytes)
	}

	sorted := slices.Clone(durations)
	slices.Sort(sorted)
	median := sorted[len(sorted)/2]
	maxDur := sorted[len(sorted)-1]
	t.Logf("COLD_POOL_BUILD_25K runs=%d all=%v median=%s max=%s compactItemSize=%dB poolItems=%d uniqueSourceRefs=%d headerDeltaBytes=%d uniqueStringBytes=%d totalMemBytes=%d (%.3f MiB)",
		runs, durations, median.Round(time.Millisecond), maxDur.Round(time.Millisecond), unsafe.Sizeof(compactItem{}),
		poolItemCount, uniqueStrings, headerDeltaBytes, uniqueStringBytes, totalMemBytes, float64(totalMemBytes)/(1024*1024))
}

// expectedSourceRefIndependent computes the canonical SourceRef independently from
// complete evidence rows (without invoking formatSourceRefFromEvidence) so parity tests
// verify real per-entry values rather than comparing two paths that could both emit "".
func expectedSourceRefIndependent(evs []entry.Evidence) string {
	prio := func(ev entry.Evidence) int {
		switch ev.Authority {
		case entry.AuthDirectSelfCorrection:
			return 4
		case entry.AuthDirectSelfStatement:
			return 3
		default:
			if ev.Who == entry.WhoSelf && ev.Role == voice.RoleUser && !ev.Reported {
				return 2
			}
			return 1
		}
	}
	var best entry.Evidence
	hasBest := false
	for _, ev := range evs {
		ref := strings.TrimSpace(ev.Ref)
		if ref == "" {
			continue
		}
		if !hasBest ||
			ev.Day > best.Day ||
			(ev.Day == best.Day && prio(ev) > prio(best)) ||
			(ev.Day == best.Day && prio(ev) == prio(best) && ev.N > best.N) {
			best = ev
			hasBest = true
		}
	}
	if !hasBest {
		return ""
	}
	out := strings.TrimSpace(best.Ref)
	if d := strings.TrimSpace(best.Day); d != "" {
		out += "@" + d
	}
	if best.N > 0 {
		out += fmt.Sprintf("#n%d", best.N)
	}
	return out
}

func TestSourceRefStreamErrorFallbackToRepresentative(t *testing.T) {
	ClearPagePoolCache()
	t.Cleanup(ClearPagePoolCache)

	const total = 40
	asOfDay := "2026-12-25"
	makeEntries := func() map[string]*entry.Entry {
		m := make(map[string]*entry.Entry, total)
		for i := 0; i < total; i++ {
			id := fmt.Sprintf("sf-%03d", i)
			// Row 0 has higher authority on the same day (full-evidence winner);
			// Row 1 is the latest representative row retained in memory under lazy mode.
			m[id] = &entry.Entry{
				ID:     id,
				Facet:  entry.Work,
				Domain: entry.Work,
				Grain:  entry.Class,
				Status: entry.Stable,
				Origin: entry.Behavior,
				Text:   fmt.Sprintf("Synthetic stream fallback pattern %03d", i),
				Count:  2,
				First:  "2026-11-15",
				Last:   "2026-11-15",
				Evidence: []entry.Evidence{
					{
						Source:    entry.SrcChat,
						Ref:       fmt.Sprintf("chats/c-full-%03d", i),
						Day:       "2026-11-15",
						N:         10 + i,
						Who:       entry.WhoSelf,
						Role:      voice.RoleUser,
						Authority: entry.AuthDirectSelfCorrection,
						Quote:     "authoritative row",
					},
					{
						Source: entry.SrcChat,
						Ref:    fmt.Sprintf("chats/c-rep-%03d", i),
						Day:    "2026-11-15",
						N:      50 + i,
						Who:    entry.WhoSelf,
						Role:   voice.RoleUser,
					},
				},
			}
		}
		return m
	}

	findSidecarFile := func(t *testing.T, dir string) string {
		t.Helper()
		matches, err := filepath.Glob(filepath.Join(dir, store.EvidenceDirName, "*.jsonl"))
		if err != nil || len(matches) == 0 {
			t.Fatalf("expected evidence sidecar file in %s, err=%v matches=%v", dir, err, matches)
		}
		return matches[0]
	}

	p := Params{
		Contribution:    "memory",
		Limit:           200,
		AsOfDay:         asOfDay,
		StandingProfile: StandingProfileNucleus4K,
		ResidentBytes:   Nucleus4KTotalBudgetBytes,
		UnifiedLine:     true,
	}

	t.Run("corrupt_mid_sorted_line", func(t *testing.T) {
		ClearPagePoolCache()
		fullEntries := makeEntries()
		lazy, dir := openLazySyntheticStore(t, makeEntries())
		defer lazy.Close()

		evPath := findSidecarFile(t, dir)
		raw, err := os.ReadFile(evPath)
		if err != nil {
			t.Fatalf("ReadFile sidecar: %v", err)
		}
		lines := bytes.Split(raw, []byte("\n"))
		mid := len(lines) / 2
		if mid <= 1 || len(lines[mid]) == 0 {
			t.Fatalf("unexpected sidecar line layout: lines=%d mid=%d", len(lines), mid)
		}
		// Overwrite the middle sorted line with invalid JSON of the exact same byte length
		// so file-size check passes and streamLazy fails mid-stream while reading sortedBytes.
		bad := bytes.Repeat([]byte("x"), len(lines[mid]))
		bad[0] = '{'
		lines[mid] = bad
		if err := os.WriteFile(evPath, bytes.Join(lines, []byte("\n")), 0o600); err != nil {
			t.Fatalf("WriteFile corrupt sidecar: %v", err)
		}

		// Verify ForEachEntryEvidenceE still returns the corruption error directly.
		if err := lazy.S.ForEachEntryEvidenceE(nil, func(*entry.Entry, []entry.Evidence) {}); err == nil {
			t.Fatalf("ForEachEntryEvidenceE returned nil error on corrupted sidecar, want error")
		}

		// Verify ForEachEntryEvidence visits every entry exactly once (no drops, no duplicates).
		visitCount := make(map[string]int, total)
		lazy.S.ForEachEntryEvidence(nil, func(e *entry.Entry, _ []entry.Evidence) {
			visitCount[e.ID]++
		})
		if len(visitCount) != total {
			t.Fatalf("ForEachEntryEvidence visited %d entries, want %d", len(visitCount), total)
		}
		for id, cnt := range visitCount {
			if cnt != 1 {
				t.Fatalf("ForEachEntryEvidence visited %s %d times, want 1", id, cnt)
			}
		}

		// End-to-end HubPageWithContext must emit non-empty SourceRef for every entry,
		// equal to either full-evidence value (before corruption) or resident representative (fallback).
		got, _ := pullAllHubPages(t, lazy.S, nil, p)
		if len(got) != total {
			t.Fatalf("emitted %d entries, want %d", len(got), total)
		}
		fullHits, repHits := 0, 0
		for _, ent := range got {
			if ent.SourceRef == "" {
				t.Fatalf("entry %s has empty SourceRef after mid-stream corruption", ent.ID)
			}
			wantFull := expectedSourceRefIndependent(fullEntries[ent.ID].Evidence)
			wantRep := expectedSourceRefIndependent(lazy.S.Entries[ent.ID].Evidence)
			switch ent.SourceRef {
			case wantFull:
				fullHits++
			case wantRep:
				repHits++
			default:
				t.Fatalf("entry %s SourceRef=%q, want full %q or representative %q", ent.ID, ent.SourceRef, wantFull, wantRep)
			}
		}
		if fullHits == 0 || repHits == 0 {
			t.Fatalf("expected mix of pre-error full (%d) and post-error representative fallback (%d) hits", fullHits, repHits)
		}
	})

	t.Run("unreadable_sidecar_file", func(t *testing.T) {
		ClearPagePoolCache()
		lazy, dir := openLazySyntheticStore(t, makeEntries())
		defer lazy.Close()

		evPath := findSidecarFile(t, dir)
		if err := os.Remove(evPath); err != nil {
			t.Fatalf("Remove sidecar: %v", err)
		}

		if err := lazy.S.ForEachEntryEvidenceE(nil, func(*entry.Entry, []entry.Evidence) {}); err == nil {
			t.Fatalf("ForEachEntryEvidenceE returned nil error on missing sidecar, want error")
		}

		got, _ := pullAllHubPages(t, lazy.S, nil, p)
		if len(got) != total {
			t.Fatalf("emitted %d entries, want %d", len(got), total)
		}
		for _, ent := range got {
			wantRep := expectedSourceRefIndependent(lazy.S.Entries[ent.ID].Evidence)
			if ent.SourceRef == "" || ent.SourceRef != wantRep {
				t.Fatalf("entry %s SourceRef=%q, want representative %q", ent.ID, ent.SourceRef, wantRep)
			}
		}
	})
}

func TestSourceRefUpdatesOnPublishSnapshotOver64Entries(t *testing.T) {
	ClearPagePoolCache()
	t.Cleanup(ClearPagePoolCache)

	const total = 80 // strictly above smallStateFingerprintMax (64)
	asOfDay := "2026-12-25"
	st, _ := openLazySyntheticStore(t, buildSourceRefSyntheticEntries(total, asOfDay))
	defer st.Close()

	p := Params{
		Contribution:    "memory",
		Limit:           200,
		AsOfDay:         asOfDay,
		StandingProfile: StandingProfileNucleus4K,
		ResidentBytes:   Nucleus4KTotalBudgetBytes,
		UnifiedLine:     true,
	}

	findEntry := func(t *testing.T, state *store.State, id string) Entry {
		t.Helper()
		all, _ := pullAllHubPages(t, state, nil, p)
		for _, ent := range all {
			if ent.ID == id {
				return ent
			}
		}
		t.Fatalf("entry %s not found in %d entries", id, len(all))
		return Entry{}
	}

	st.Lock()
	snap1 := st.ReadServeProjection(time.Now())
	st.Unlock()
	if len(snap1.Entries) != total {
		t.Fatalf("snap1 entries=%d, want %d (> 64)", len(snap1.Entries), total)
	}
	ent1 := findEntry(t, snap1, "sr-00010")
	if ent1.SourceRef != "chats/c-011@2026-11-15#n50" {
		t.Fatalf("snap1 sr-00010 SourceRef=%q, want chats/c-011@2026-11-15#n50", ent1.SourceRef)
	}

	// Mutate evidence, persist, and publish a new serve snapshot without clearing pagePoolCache.
	st.Lock()
	e := st.MutateEntry("sr-00010")
	if e == nil {
		st.Unlock()
		t.Fatalf("MutateEntry(sr-00010) returned nil")
	}
	e.Evidence = append(st.S.EntryEvidence(e), entry.Evidence{
		Source:    entry.SrcChat,
		Ref:       "chats/c-published-v2",
		Day:       "2026-12-26",
		N:         202,
		Who:       entry.WhoSelf,
		Role:      voice.RoleUser,
		Authority: entry.AuthDirectSelfCorrection,
	})
	if _, err := st.SaveHotStateOnly(); err != nil {
		st.Unlock()
		t.Fatalf("SaveHotStateOnly: %v", err)
	}
	snap2 := st.ReadServeProjection(time.Now())
	st.Unlock()

	if snap1 == snap2 {
		t.Fatalf("expected ReadServeProjection to return a distinct *store.State snapshot")
	}
	ent2 := findEntry(t, snap2, "sr-00010")
	if ent2.SourceRef != "chats/c-published-v2@2026-12-26#n202" {
		t.Fatalf("snap2 sr-00010 SourceRef=%q, want chats/c-published-v2@2026-12-26#n202", ent2.SourceRef)
	}
}

func TestSourceRefSameDaySameAuthorityPrefersHigherLineNumber(t *testing.T) {
	ClearPagePoolCache()
	t.Cleanup(ClearPagePoolCache)

	asOfDay := "2026-12-25"
	entries := map[string]*entry.Entry{
		"tie-asc": {
			ID: "tie-asc", Facet: entry.Work, Domain: entry.Work, Grain: entry.Class,
			Status: entry.Stable, Origin: entry.Behavior,
			Text:  "Same day and authority with ascending line numbers.",
			Count: 2, First: "2026-12-20", Last: "2026-12-20",
			Evidence: []entry.Evidence{
				{Source: entry.SrcChat, Ref: "chats/c-low", Day: "2026-12-20", N: 15, Who: entry.WhoSelf, Role: voice.RoleUser},
				{Source: entry.SrcChat, Ref: "chats/c-high", Day: "2026-12-20", N: 88, Who: entry.WhoSelf, Role: voice.RoleUser},
			},
		},
		"tie-desc": {
			ID: "tie-desc", Facet: entry.Work, Domain: entry.Work, Grain: entry.Class,
			Status: entry.Stable, Origin: entry.Behavior,
			Text:  "Same day and explicit authority with descending line numbers.",
			Count: 2, First: "2026-12-20", Last: "2026-12-20",
			Evidence: []entry.Evidence{
				{Source: entry.SrcChat, Ref: "chats/c-high-stmt", Day: "2026-12-20", N: 88, Who: entry.WhoSelf, Role: voice.RoleUser, Authority: entry.AuthDirectSelfStatement},
				{Source: entry.SrcChat, Ref: "chats/c-low-stmt", Day: "2026-12-20", N: 15, Who: entry.WhoSelf, Role: voice.RoleUser, Authority: entry.AuthDirectSelfStatement},
			},
		},
	}

	lazy, _ := openLazySyntheticStore(t, entries)
	defer lazy.Close()

	all, _ := pullAllHubPages(t, lazy.S, nil, Params{
		Contribution:    "memory",
		Limit:           200,
		AsOfDay:         asOfDay,
		StandingProfile: StandingProfileNucleus4K,
		ResidentBytes:   Nucleus4KTotalBudgetBytes,
		UnifiedLine:     true,
	})
	byID := make(map[string]Entry, len(all))
	for _, ent := range all {
		byID[ent.ID] = ent
	}
	if got := byID["tie-asc"].SourceRef; got != "chats/c-high@2026-12-20#n88" {
		t.Fatalf("tie-asc SourceRef=%q, want chats/c-high@2026-12-20#n88", got)
	}
	if got := byID["tie-desc"].SourceRef; got != "chats/c-high-stmt@2026-12-20#n88" {
		t.Fatalf("tie-desc SourceRef=%q, want chats/c-high-stmt@2026-12-20#n88", got)
	}
}
