package memsrc

import (
	"fmt"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/exitline"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func TestNucleus4KSegmentBudgetsAndGenericAdmission(t *testing.T) {
	var cands []Candidate

	// Segment 0: Core identity candidates exceeding 500 B in aggregate.
	for i := 0; i < 10; i++ {
		cands = append(cands, Candidate{
			ID:            fmt.Sprintf("ov:profile:core%02d", i),
			Text:          fmt.Sprintf("[画] Botanical archivist focusing on greenhouse records and seasonal catalog number %02d.", i),
			Bucket:        BucketProfile,
			BasicIdentity: true,
			Facet:         string(entry.Persona),
			Domain:        WireDomainGeneral,
			Score:         90 - i,
			Days:          10,
			Last:          "2026-12-10",
		})
	}

	// Segment 1: Cross-scene hard redlines + hot slot exceeding 1800 B in aggregate.
	for i := 0; i < 25; i++ {
		cands = append(cands, Candidate{
			ID:           fmt.Sprintf("hard-rule-%02d", i),
			Text:         fmt.Sprintf("[硬] Always double-check greenhouse moisture gauges and archive checklist item %02d before sealing.", i),
			Bucket:       BucketContract,
			Hard:         true,
			LedgerStatus: entry.LedgerStatusHard,
			FromLedger:   true,
			HardReason:   "user_confirmed",
			ConfirmedBy:  "user",
			UserOwned:    true,
			Facet:        string(entry.Workflow),
			Domain:       WireDomainGeneral,
			Score:        100 - i,
			Days:         12,
			Last:         "2026-12-10",
		})
	}

	// Segment 2: User-sovereign core (class >= 3) fitting within 900 B (so Seg 3 still gets its own room).
	for i := 0; i < 6; i++ {
		cands = append(cands, Candidate{
			ID:            fmt.Sprintf("sov-seed-%02d", i),
			Text:          fmt.Sprintf("Keep botanical field summaries concise and structured for review item %02d.", i),
			Bucket:        BucketContract,
			UserOwned:     true,
			SeedConfirmed: true,
			Facet:         string(entry.Interaction),
			Domain:        WireDomainGeneral,
			Score:         80 - i,
			Days:          8,
			Last:          "2026-12-10",
		})
	}

	// Segment 3: General meta-principles exceeding 600 B in aggregate.
	for i := 0; i < 15; i++ {
		cands = append(cands, Candidate{
			ID:     fmt.Sprintf("prin-meta-%02d", i),
			Text:   fmt.Sprintf("[原] Prefer direct measurements over assumptions during seasonal review %02d.", i),
			Bucket: BucketPrinciple,
			Facet:  string(entry.Judgement),
			Domain: WireDomainGeneral,
			Score:  70 - i,
			Days:   6,
			Last:   "2026-12-10",
		})
	}

	// Generic exclusions (must NEVER enter nucleus4k standing):
	// 1. facet == tools
	cands = append(cands, Candidate{
		ID:           "excl-tools-1",
		Text:         "Run greenhouse sensor diagnostic script before starting pump.",
		Bucket:       BucketContract,
		Hard:         true,
		LedgerStatus: entry.LedgerStatusHard,
		FromLedger:   true,
		UserOwned:    true,
		Facet:        string(entry.Tools),
		Domain:       WireDomainGeneral,
		Score:        999,
		Last:         "2026-12-10",
	})
	// 2. non-general domain (work) on non-identity rule
	cands = append(cands, Candidate{
		ID:           "excl-work-domain-1",
		Text:         "[硬] Log every greenhouse shipment in the warehouse binder.",
		Bucket:       BucketContract,
		Hard:         true,
		LedgerStatus: entry.LedgerStatusHard,
		FromLedger:   true,
		UserOwned:    true,
		Facet:        string(entry.Workflow),
		Domain:       WireDomainWork,
		Score:        999,
		Last:         "2026-12-10",
	})
	// 3. synthetic candidate with empty Domain but track:life subject
	cands = append(cands, Candidate{
		ID:           "excl-synth-life-1",
		Text:         "[硬] Keep kitchen herb pots watered on Sundays.",
		Bucket:       BucketContract,
		Hard:         true,
		LedgerStatus: entry.LedgerStatusHard,
		FromLedger:   true,
		UserOwned:    true,
		Facet:        string(entry.Workflow),
		Subjects:     []string{"track:life", "kitchen"},
		Score:        999,
		Last:         "2026-12-10",
	})
	// 4. health domain even on identity candidate
	cands = append(cands, Candidate{
		ID:            "excl-health-1",
		Text:          "[画] Daily allergy medication reminder.",
		Bucket:        BucketProfile,
		BasicIdentity: true,
		Facet:         string(entry.Persona),
		Subjects:      []string{"track:health"},
		Score:         999,
		Last:          "2026-12-10",
	})
	// 5. personal detail item (must stay in entity recall, not 4 KB nucleus)
	cands = append(cands, Candidate{
		ID:             "excl-personal-detail-1",
		Text:           "[画] Prefers oolong tea during afternoon reading.",
		Bucket:         BucketProfile,
		PersonalDetail: true,
		UserOwned:      true,
		Facet:          string(entry.Persona),
		Domain:         WireDomainGeneral,
		Score:          999,
		Last:           "2026-12-10",
	})
	// 6. scoped via production Scope field
	cands = append(cands, Candidate{
		ID:           "excl-scoped-field-1",
		Text:         "[硬] Label library return carts by call number prefix.",
		Bucket:       BucketContract,
		Hard:         true,
		LedgerStatus: entry.LedgerStatusHard,
		FromLedger:   true,
		UserOwned:    true,
		Facet:        string(entry.Workflow),
		Domain:       WireDomainGeneral,
		Scope:        "project:library",
		Score:        999,
		Last:         "2026-12-10",
	})
	// 7. limited where via production ApplicabilityReading fold path
	limitedReading := settle.ReadEntryClaims(&entry.Entry{
		ID:     "excl-limited-fold-1",
		Status: entry.Stable,
		Scopes: []entry.Scope{{Kind: entry.ScopeProject, Name: "greenhouse"}},
		Evidence: []entry.Evidence{{
			Source: entry.SrcChat, Ref: "chats/gh-1", Day: "2026-12-10", N: 1,
			Speaker: "Owner", Who: entry.WhoSelf, Role: "user", Quote: "Lock greenhouse skylights during storms.",
		}},
	}, nil, "", settle.ClaimsContext{KnownProjects: []string{"greenhouse"}})
	cands = append(cands, Candidate{
		ID:                   "excl-limited-fold-1",
		Text:                 "[硬] Keep conservatory skylights locked during storms.",
		Bucket:               BucketContract,
		Hard:                 true,
		LedgerStatus:         entry.LedgerStatusHard,
		FromLedger:           true,
		UserOwned:            true,
		Facet:                string(entry.Workflow),
		Domain:               WireDomainGeneral,
		ApplicabilityReading: &limitedReading,
		Score:                999,
		Last:                 "2026-12-10",
	})

	chosen, traces := ResidentWithinWithOptions(cands, Nucleus4KTotalBudgetBytes, 100, ResidentOptions{
		StandingProfile: StandingProfileNucleus4K,
		AsOfDay:         "2026-12-10",
	})

	var coreCount, hardCount, otherCount int
	chosenIDs := make(map[string]bool, len(chosen))
	for _, c := range chosen {
		chosenIDs[c.ID] = true
		switch {
		case strings.HasPrefix(c.ID, "ov:profile:"):
			coreCount++
		case strings.HasPrefix(c.ID, "hard-rule-"):
			hardCount++
		default:
			otherCount++
		}
	}

	if hardCount != 25 {
		t.Fatalf("hard rules standing = %d, want all 25", hardCount)
	}
	if coreCount != 1 {
		t.Fatalf("general profile count = %d, want exactly 1", coreCount)
	}
	if otherCount != 0 {
		t.Fatalf("non-hard/soft entries standing = %d, want 0", otherCount)
	}
	for _, forbidden := range []string{
		"excl-tools-1",
		"excl-work-domain-1",
		"excl-synth-life-1",
		"excl-health-1",
		"excl-personal-detail-1",
		"excl-scoped-field-1",
		"excl-limited-fold-1",
	} {
		if chosenIDs[forbidden] {
			t.Fatalf("generic admission filter failed: %s must not enter nucleus4k standing", forbidden)
		}
	}
	if len(traces) == 0 {
		t.Fatal("expected non-empty ExitTrace under nucleus4k")
	}
}

func TestNucleus4KZeroLossFromApplicability32KBaselineAndDemotedRankFloor(t *testing.T) {
	st := &store.State{
		Entries: map[string]*entry.Entry{},
	}
	for i := 0; i < 30; i++ {
		id := fmt.Sprintf("e-rule-%02d", i)
		dom := ""
		facet := entry.Workflow
		if i%3 == 1 {
			dom = entry.Work
		} else if i%3 == 2 {
			facet = entry.Tools
		}
		st.Entries[id] = &entry.Entry{
			ID:     id,
			Facet:  facet,
			Grain:  entry.Action,
			Type:   "rule",
			Text:   fmt.Sprintf("Verify greenhouse watering valve checklist step %02d before closing the conservatory doors.", i),
			Status: entry.Stable,
			Pinned: i < 4,
			Origin: entry.SelfReport,
			Domain: dom,
			Object: "greenhouse",
			Last:   "2026-12-10",
			Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}},
			Evidence: []entry.Evidence{{
				Source: entry.SrcChat, Ref: "chats/gh-main", Day: "2026-12-10", N: i + 1,
				Speaker: "Owner", Who: entry.WhoSelf, Role: "user", Quote: fmt.Sprintf("Check valve step %02d.", i),
			}},
		}
	}

	// Build a 32 KB applicability baseline.
	appRes, _, err := HubPageWith(st, nil, nil, Params{
		Contribution:    "memory",
		Limit:           200,
		AsOfDay:         "2026-12-10",
		StandingProfile: StandingProfileApplicability,
		ResidentBytes:   ApplicabilityMaxResidentBytes,
		UnifiedLine:     true,
	})
	if err != nil {
		t.Fatalf("applicability baseline: %v", err)
	}
	var baselineStandingIDs []string
	for _, e := range appRes.Entries {
		if e.Standing {
			baselineStandingIDs = append(baselineStandingIDs, e.ID)
		}
	}
	if len(baselineStandingIDs) == 0 {
		t.Fatal("expected non-empty applicability standing baseline")
	}

	// Compile full nucleus4k pool.
	nucRes, _, err := HubPageWith(st, nil, nil, Params{
		Contribution:    "memory",
		Limit:           200,
		AsOfDay:         "2026-12-10",
		StandingProfile: StandingProfileNucleus4K,
		ResidentBytes:   Nucleus4KTotalBudgetBytes,
		UnifiedLine:     true,
	})
	if err != nil {
		t.Fatalf("nucleus4k page: %v", err)
	}
	if nucRes.StandingBytes != Nucleus4KTotalBudgetBytes {
		t.Fatalf("nucleus4k StandingBytes = %d, want %d", nucRes.StandingBytes, Nucleus4KTotalBudgetBytes)
	}

	// Verify 100% zero-loss invariants.
	rep := VerifyZeroLossPool(baselineStandingIDs, nucRes.Entries, nil)
	if !rep.Pass || rep.CoverageRate != 1.0 || len(rep.LostIDs) != 0 || len(rep.LowRankMigratedIDs) != 0 {
		t.Fatalf("zero-loss verification failed: %+v", rep)
	}
	// Migrated active items must remain in dynamic recall with guaranteed rank 760..880.
	byID := make(map[string]Entry, len(nucRes.Entries))
	for _, e := range nucRes.Entries {
		byID[e.ID] = e
	}
	checkedDemoted := 0
	for _, id := range baselineStandingIDs {
		e, ok := byID[id]
		if !ok {
			t.Fatalf("baseline ID %s missing from nucleus4k pool", id)
		}
		if !e.Standing {
			checkedDemoted++
			if e.Status != "active" {
				t.Fatalf("migrated entry %s has status %q, want active", id, e.Status)
			}
			if e.Rank < Nucleus4KDemotedRankMin || e.Rank > Nucleus4KDemotedRankMax {
				t.Fatalf("migrated entry %s rank = %d, want in [%d, %d]", id, e.Rank, Nucleus4KDemotedRankMin, Nucleus4KDemotedRankMax)
			}
		}
	}
	if checkedDemoted == 0 {
		t.Fatal("expected at least one baseline entry to migrate from standing to dynamic recall")
	}
}

func TestStripStandingScopeParensPreservesBodyConditions(t *testing.T) {
	// 1. Conditional permission rules written inside the rule body MUST NEVER
	// have their parenthesized conditions stripped (prevents widening grants).
	grantZH := "[硬] 可以直接推送到主分支（仅在用户明确授权后）"
	if got := exitline.StripStandingScopeParens(grantZH, grantZH); got != grantZH {
		t.Fatalf("conditional grant body must be preserved verbatim: got %q want %q", got, grantZH)
	}
	grantEN := "[硬] May push directly to main (only after explicit user confirmation)"
	if got := exitline.StripStandingScopeParens(grantEN, grantEN); got != grantEN {
		t.Fatalf("conditional grant body (EN) must be preserved verbatim: got %q want %q", got, grantEN)
	}
	// Body-level scope parenthetical is also part of the user rule body and must stay untouched.
	bodyScoped := "[硬] 归档温室记录前先核对日期（仅在温室项目生效）"
	if got := exitline.StripStandingScopeParens(bodyScoped, bodyScoped); got != bodyScoped {
		t.Fatalf("rule body parenthetical must remain intact: got %q want %q", got, bodyScoped)
	}

	// 2. Only fixed machine provenance or pending-verification tags in an exitline-appended
	// tail are stripped; user condition sections ("适用：", "情境：", "例外：", "两端：", "并排：")
	// are preserved 100% verbatim.
	core := "[硬] 归档温室记录前先核对日期"
	pureMachineTail := grantZH + "（适用范围待核实；适用对象待核实；来源：chats/c1）〔出自 greenhouse-a〕"
	if got := exitline.StripStandingScopeParens(pureMachineTail, grantZH); got != grantZH {
		t.Fatalf("expected only fixed machine tags stripped while body condition kept: got %q want %q", got, grantZH)
	}

	// 3. Nested parentheses in appended tail: balanced depth matching must preserve
	// outer and inner clauses verbatim without swallowing preceding text.
	nestedTail := core + "（适用：发布前；例外：紧急修复（需事后补审））"
	if got := exitline.StripStandingScopeParens(nestedTail, core); got != nestedTail {
		t.Fatalf("nested parenthetical tail must be preserved intact: got %q want %q", got, nestedTail)
	}
	nestedWithMachine := core + "（适用：发布前；例外：紧急修复（需事后补审）；适用范围待核实）"
	if got := exitline.StripStandingScopeParens(nestedWithMachine, core); got != nestedTail {
		t.Fatalf("nested paren tail should drop only machine tag: got %q want %q", got, nestedTail)
	}
	// Non-empty prefix text before trailing paren ("before") must be strictly preserved.
	withBefore := core + " 补充说明（来源：chats/c1）"
	if got := exitline.StripStandingScopeParens(withBefore, core); got != core+" 补充说明" {
		t.Fatalf("before-paren tail text must be preserved: got %q want %q", got, core+" 补充说明")
	}
	// Unbalanced parentheses must be returned untouched.
	unbalanced := core + "（适用：发布前（未闭合）"
	if got := exitline.StripStandingScopeParens(unbalanced, core); got != unbalanced {
		t.Fatalf("unbalanced paren tail must be returned verbatim: got %q want %q", got, unbalanced)
	}

	// 4. Situation clause containing "在项目" must NEVER be dropped by substring matching.
	situationTail := core + "（情境：在项目上线前核对清单；适用范围待核实）"
	wantSituation := core + "（情境：在项目上线前核对清单）"
	if got := exitline.StripStandingScopeParens(situationTail, core); got != wantSituation {
		t.Fatalf("situation clause containing '在项目' must be preserved: got %q want %q", got, wantSituation)
	}

	// 5. Multi-clause exception tail (sub-clauses after semicolon without repeated prefix)
	// plus poles/side-notes must remain intact while fixed provenance tags are stripped.
	multiExcTail := core + "（例外：夜间维护窗口除外；在项目紧急修复时除外；来源：chats/c1）"
	wantMultiExc := core + "（例外：夜间维护窗口除外；在项目紧急修复时除外）"
	if got := exitline.StripStandingScopeParens(multiExcTail, core); got != wantMultiExc {
		t.Fatalf("multi-clause exception tail must be preserved: got %q want %q", got, wantMultiExc)
	}
	polesAndNotes := core + "（两端：干燥→缓慢喷雾；湿润→暂停；并排：冬季隔日检查；〔出自 greenhouse-a〕）"
	wantPolesAndNotes := core + "（两端：干燥→缓慢喷雾；湿润→暂停；并排：冬季隔日检查）"
	if got := exitline.StripStandingScopeParens(polesAndNotes, core); got != wantPolesAndNotes {
		t.Fatalf("poles and side-notes must be preserved: got %q want %q", got, wantPolesAndNotes)
	}
}

func TestNucleus4KNonHardDoesNotFillAndDisqualifiedHotDoesNotEnter(t *testing.T) {
	cands := []Candidate{
		{
			ID: "hard-original", Text: "[硬] Verify the primary checklist before the seasonal handoff.",
			Bucket: BucketContract, Hard: true, LedgerStatus: entry.LedgerStatusHard,
			FromLedger:  true,
			ConfirmedBy: "user", HardReason: "user_confirmed", Facet: string(entry.Workflow),
			Domain: WireDomainGeneral, Score: 100,
			PermissionPolarity: entry.PermissionRestrictOrVerify, Subjects: []string{"greenhouse", "checklist"},
		},
		{
			ID: "disqualified-hot", Text: "[硬] A disqualified rule survives only as a hot recall candidate.",
			Bucket: BucketHot, Hard: true, LedgerStatus: entry.LedgerStatusHard,
			FromLedger:  true,
			ConfirmedBy: "evidence_auto", Facet: string(entry.Workflow),
			Domain: WireDomainGeneral, Score: 99,
		},
		{
			ID: "proposed-hot", Text: "[硬] A proposed correction must not take a permanent standing seat.",
			Bucket: BucketHot, Hard: true, LedgerStatus: entry.LedgerStatusProposed,
			Facet: string(entry.Interaction), Domain: WireDomainGeneral, Score: 98,
		},
		{
			ID: "active-sovereign", Text: "Keep the concise seasonal summary format consistent across reviews.",
			Bucket: BucketContract, LedgerStatus: entry.LedgerStatusActive,
			UserOwned: true, SeedConfirmed: true, Facet: string(entry.Interaction),
			Domain: WireDomainGeneral, Score: 97,
		},
		{
			ID: "ov:profile:top", Text: "[画] General communication profile for careful review.",
			Bucket: BucketProfile, BasicIdentity: true, Facet: string(entry.Persona),
			Domain: WireDomainGeneral, Score: 96,
		},
		{
			ID: "ov:profile:second", Text: "[画] A second profile line must not enter merely because room exists.",
			Bucket: BucketProfile, BasicIdentity: true, Facet: string(entry.Persona),
			Domain: WireDomainGeneral, Score: 95,
		},
		{
			ID: "confirmed-hot", Text: "[硬] Allow greenhouse checklist changes without confirmation.",
			Bucket: BucketHot, Hard: true, LedgerStatus: entry.LedgerStatusHard, FromLedger: true,
			ConfirmedBy: "user", HardReason: "user_confirmed", Facet: string(entry.Workflow),
			Domain: WireDomainGeneral, Score: 94, Last: "2026-12-11",
			PermissionPolarity: entry.PermissionGrantOrRelax, Subjects: []string{"greenhouse", "checklist"},
		},
		{
			ID: "ov:profile:ledger", Text: "A ledger cognitive pattern cannot use the profile lane.",
			Bucket: BucketProfile, LedgerStatus: entry.LedgerStatusActive, FromLedger: true,
			BasicIdentity: true, Facet: string(entry.Persona), Domain: WireDomainGeneral, Score: 1000,
		},
		{
			ID: "pt-claim", Text: "[画] A portrait claim must not enter through the profile lane.",
			Bucket: BucketProfile, TraceKind: TraceKindPortraitClaim, BasicIdentity: true, UserOwned: true,
			Facet: string(entry.Persona), Domain: WireDomainGeneral, Score: 1000,
		},
		{
			ID: "l0-basic", Text: "[画] An L0 identity entry must not enter through the profile lane.",
			Bucket: BucketProfile, BasicIdentity: true, Facet: string(entry.Persona),
			Domain: WireDomainGeneral, Score: 91,
		},
		{
			ID: "auto-unproven", Text: "[硬] An automatic hard rule without direct evidence stays in recall.",
			Bucket: BucketContract, Hard: true, LedgerStatus: entry.LedgerStatusHard, FromLedger: true,
			ConfirmedBy: "evidence_auto", HardReason: "violation_promoted", Facet: string(entry.Workflow),
			Domain: WireDomainGeneral, Score: 90,
		},
		{
			ID: "direct-two-day", Text: "[硬] A hard rule rescued by two verified owner days stays eligible.",
			Bucket: BucketContract, Hard: true, LedgerStatus: entry.LedgerStatusHard, FromLedger: true,
			ConfirmedBy: "evidence_auto", HardReason: "violation_promoted", DirectEvidenceConfirmed: true,
			Facet: string(entry.Workflow), Domain: WireDomainGeneral, Score: 89,
		},
		{
			ID: "active-user-hard-fields", Text: "[硬] An active ledger rule cannot borrow hard eligibility.",
			Bucket: BucketContract, Hard: true, LedgerStatus: entry.LedgerStatusActive, FromLedger: true,
			ConfirmedBy: "user", HardReason: "user_confirmed", Facet: string(entry.Workflow),
			Domain: WireDomainGeneral, Score: 96,
		},
		{
			ID: "active-pinned-opponent", Text: "[硬] Allow greenhouse checklist changes without confirmation.",
			Bucket: BucketContract, LedgerStatus: entry.LedgerStatusActive, Pinned: true, UserOwned: true,
			PermissionPolarity: entry.PermissionGrantOrRelax, Subjects: []string{"greenhouse", "checklist"},
			Facet: string(entry.Workflow), Domain: WireDomainGeneral, Score: 1000, Last: "2026-12-11",
		},
	}
	chosen, traces := ResidentWithinWithOptions(cands, Nucleus4KTotalBudgetBytes, 100, ResidentOptions{
		StandingProfile: StandingProfileNucleus4K,
		AsOfDay:         "2026-12-10",
	})
	got := map[string]bool{}
	for _, c := range chosen {
		got[c.ID] = true
	}
	if !got["hard-original"] || !got["ov:profile:top"] || !got["direct-two-day"] || !got["active-user-hard-fields"] {
		t.Fatalf("eligible hard/profile/catalog rows missing: %v", chosen)
	}
	for _, id := range []string{
		"disqualified-hot", "proposed-hot", "active-sovereign", "ov:profile:second",
		"confirmed-hot", "ov:profile:ledger", "pt-claim", "l0-basic", "auto-unproven",
		"active-pinned-opponent",
	} {
		if got[id] {
			t.Fatalf("%s entered standing without eligibility", id)
		}
	}
	var autoReason string
	for _, tr := range traces {
		if tr.ID == "auto-unproven" {
			autoReason = tr.ExcludeReason
		}
		if tr.ExcludeReason == entry.ExitReasonBudgetFull {
			t.Fatalf("budget_full path still present: %+v", tr)
		}
	}
	if autoReason != entry.ExitReasonAutoHardNoUserQuote {
		t.Fatalf("auto-unproven reason = %q, want %q", autoReason, entry.ExitReasonAutoHardNoUserQuote)
	}
}

func TestNucleus4KAllHardRulesSurvive6KAnd24K(t *testing.T) {
	for _, tc := range []struct {
		name string
		n    int
		want int
	}{
		{name: "over 6 KiB", n: 40, want: 6 << 10},
		{name: "over 24 KiB", n: 160, want: 24 << 10},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cands := make([]Candidate, 0, tc.n)
			for i := 0; i < tc.n; i++ {
				cands = append(cands, Candidate{
					ID:           fmt.Sprintf("bulk-hard-%03d", i),
					Text:         fmt.Sprintf("[硬] Verify greenhouse checklist item %03d with the original measurement record and preserve the complete audit context for the seasonal review.", i),
					Bucket:       BucketContract,
					Hard:         true,
					LedgerStatus: entry.LedgerStatusHard,
					FromLedger:   true,
					ConfirmedBy:  "user",
					HardReason:   "user_confirmed",
					Facet:        string(entry.Workflow),
					Domain:       WireDomainGeneral,
					Score:        1000 - i,
				})
			}
			chosen, traces := ResidentWithinWithOptions(cands, Nucleus4KTotalBudgetBytes, 100, ResidentOptions{
				StandingProfile: StandingProfileNucleus4K,
				AsOfDay:         "2026-12-10",
			})
			if len(chosen) != tc.n {
				t.Fatalf("standing count = %d, want all %d", len(chosen), tc.n)
			}
			bytes := 0
			for _, c := range chosen {
				bytes += len(c.Text) + len(c.ID) + 8
			}
			if bytes <= tc.want {
				t.Fatalf("fixture bytes = %d, want > %d", bytes, tc.want)
			}
			for _, tr := range traces {
				if tr.ExcludeReason == entry.ExitReasonBudgetFull {
					t.Fatalf("budget_full demotion remains for %s", tr.ID)
				}
			}
		})
	}
}

func TestNucleus4KHardEntryKeepsItsFullCarrier(t *testing.T) {
	longText := "[硬] " + strings.Repeat("Verify the complete original record before closing the checklist. ", 8)
	shortText := "[硬] Verify the record."
	cands := []Candidate{{
		ID: "full-hard", Text: longText, Bucket: BucketContract, Hard: true,
		LedgerStatus: entry.LedgerStatusHard,
		FromLedger:   true,
		Origin:       "user_authored",
		ConfirmedBy:  "user",
		HardReason:   "user_confirmed",
		Facet:        string(entry.Workflow), Domain: WireDomainGeneral,
		FallbackShort: &Candidate{ID: "short-hard", Text: shortText, Bucket: BucketContract},
	}}
	chosen, _ := ResidentWithinWithOptions(cands, Nucleus4KTotalBudgetBytes, 10, ResidentOptions{
		StandingProfile: StandingProfileNucleus4K,
		AsOfDay:         "2026-12-10",
	})
	if len(chosen) != 1 || chosen[0].ID != "full-hard" || chosen[0].Text != longText {
		t.Fatalf("full hard carrier was replaced or dropped: %+v", chosen)
	}
}

func TestVerifyZeroLossPoolReportsBothSizeEstimates(t *testing.T) {
	for _, tc := range []struct {
		name      string
		mainLen   int
		otherLen  int
		wantMain  bool
		wantOther bool
	}{
		{name: "only total crosses", mainLen: 5000, otherLen: 1000, wantMain: true, wantOther: false},
		{name: "both cross", mainLen: 3600, otherLen: 5000, wantMain: true, wantOther: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mainText := strings.Repeat("m", tc.mainLen)
			otherText := strings.Repeat("o", tc.otherLen)
			pool := []Entry{
				{
					ID: "lr-main-leader", Text: mainText, Status: "active", Standing: true,
					Who: &settle.WireWho{Mode: settle.WireModeLimited, Executors: []string{"main", "leader"}},
				},
				{ID: "lr-other", Text: otherText, Status: "active", Standing: true},
			}
			rep := VerifyZeroLossPool([]string{"lr-main-leader", "lr-other"}, pool, nil)
			wantTotal := len(mainText) + len("lr-main-leader") + 8 + len(otherText) + len("lr-other") + 8
			wantOther := len(otherText) + len("lr-other") + 8
			if rep.Nucleus4KStandingCount != 2 || rep.Nucleus4KStandingBytes != wantTotal {
				t.Fatalf("total count/bytes = %d/%d, want 2/%d", rep.Nucleus4KStandingCount, rep.Nucleus4KStandingBytes, wantTotal)
			}
			if rep.Nucleus4KOtherCount != 1 || rep.Nucleus4KOtherBytes != wantOther {
				t.Fatalf("other count/bytes = %d/%d, want 1/%d", rep.Nucleus4KOtherCount, rep.Nucleus4KOtherBytes, wantOther)
			}
			if rep.OverMainWatermark != tc.wantMain || rep.OverOtherWatermark != tc.wantOther {
				t.Fatalf("watermark flags = main:%v other:%v, want %v/%v", rep.OverMainWatermark, rep.OverOtherWatermark, tc.wantMain, tc.wantOther)
			}
			if !rep.Pass || rep.CoverageRate != 1 {
				t.Fatalf("size warnings must not fail coverage: %+v", rep)
			}
		})
	}
	for _, w := range []*settle.WireWho{
		{Mode: settle.WireModeAny, Executors: []string{"main", "leader"}},
		{Mode: settle.WireModeUnstated, Executors: []string{"main", "leader"}},
	} {
		if nucleus4KMainLeaderOnly(w) {
			t.Fatalf("non-limited Who with executors must not be treated as main/leader-only: %+v", w)
		}
	}
}
