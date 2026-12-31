package memsrc

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/exitline"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

const segmentAsOf = "2026-12-30"

func pendingStoreEntry(id, text string) *entry.Entry {
	return &entry.Entry{
		ID: id, Facet: entry.Interaction, Type: "correction", Status: entry.Candidate,
		Origin: entry.Behavior, Text: text, First: "2026-11-01", Last: "2026-11-01",
		Flags: []string{entry.FlagFastHot + "2026-11-01"},
	}
}

func segmentLedgerRule(id, text string) entry.ResidentLedgerItem {
	return entry.ResidentLedgerItem{
		ID: id, Kind: entry.LedgerKindRule, Scope: "global", Status: entry.LedgerStatusActive,
		Origin: "user_authored", ConfirmedBy: "user", Text: text,
		EvidenceCount: 1, LastEvidenceAt: "2026-12-01",
	}
}

func compileSegmentFixture(t *testing.T, st *store.State, extras []Extra, profile string, wireSources ...*exitline.ClaimsSource) ([]Entry, []Candidate, []entry.ExitTraceItem) {
	t.Helper()
	ClearPagePoolCache()
	var claims *exitline.ClaimsSource
	if len(wireSources) > 0 {
		claims = wireSources[0]
	}
	var fold *WireFoldOptions
	wireBase := WireReadingBase{}
	if claims != nil {
		fold = &WireFoldOptions{Now: segmentAsOf, Source: claims}
		wireBase = WireReadingBase{KnownProjects: claims.KnownProjects, MainSpaceNames: claims.MainSpaceNames}
	}
	opts := CompileOptions{
		StandingProfile: profile, AsOfDay: segmentAsOf, UnifiedLine: true,
		ClaimsSource: claims, WireApplicabilityActive: claims != nil, WireFoldOptions: fold,
	}
	cands, traces := CompileResidentWithOptions(st, extras, Nucleus4KTotalBudgetBytes, opts)
	res, _, err := HubPageWith(st, nil, extras, Params{
		Contribution: "memory", Limit: 500, AsOfDay: segmentAsOf,
		StandingProfile: profile, ResidentBytes: Nucleus4KTotalBudgetBytes, UnifiedLine: true,
		ClaimsSource: claims, WireApplicability: claims != nil, WireSource: claims,
		WireBase: wireBase,
	})
	if err != nil {
		t.Fatalf("HubPageWith: %v", err)
	}
	return res.Entries, cands, traces
}

func pageByID(entries []Entry) map[string]Entry {
	out := map[string]Entry{}
	for _, e := range entries {
		out[e.ID] = e
	}
	return out
}

func traceReason(traces []entry.ExitTraceItem, id string) string {
	for _, tr := range traces {
		if tr.ID == id {
			return tr.ExcludeReason
		}
	}
	return ""
}

func TestRealPath11PendingAnd61CatalogRowsNotLost(t *testing.T) {
	st := &store.State{Entries: map[string]*entry.Entry{}}
	for i := 0; i < 11; i++ {
		e := pendingStoreEntry(fmt.Sprintf("i-pending%02d", i), fmt.Sprintf("Synthetic pending requirement %02d", i))
		st.Entries[e.ID] = e
	}
	rules := make([]entry.ResidentLedgerItem, 0, 61)
	for i := 0; i < 61; i++ {
		rules = append(rules, segmentLedgerRule(fmt.Sprintf("lr-catalog%02d", i), fmt.Sprintf("Synthetic catalog requirement %02d", i)))
	}
	entries, _, traces := compileSegmentFixture(t, st, []Extra{{LedgerItems: rules}}, StandingProfileNucleus4K)
	byID := pageByID(entries)
	pending, catalog := 0, 0
	for i := 0; i < 11; i++ {
		id := fmt.Sprintf("i-pending%02d", i)
		if e := byID[id]; !e.Standing || !strings.HasPrefix(e.Text, pendingCorrectionTag) {
			t.Fatalf("%s missing from pending segment: %+v", id, e)
		}
		pending++
	}
	for i := 0; i < 61; i++ {
		id := fmt.Sprintf("lr-catalog%02d", i)
		e := byID[id]
		if !e.Standing || !strings.HasPrefix(e.Text, sceneCatalogTag) {
			t.Fatalf("%s missing from catalog segment: %+v", id, e)
		}
		if e.Who == nil || len(e.Who.Executors) != 2 || e.Who.Executors[0] != "main" || e.Who.Executors[1] != "leader" {
			t.Fatalf("%s who=%+v", id, e.Who)
		}
		catalog++
	}
	sum := SummarizePendingCorrections(st, traces)
	if sum.Total != 11 || sum.Sent != 11 || sum.Blocked != 0 {
		t.Fatalf("pending summary=%+v", sum)
	}
}

func TestRealPathOldProfilesKeepSevenDayAndKindGate(t *testing.T) {
	old := pendingStoreEntry("i-oldpending", "Synthetic old unresolved correction")
	recent := pendingStoreEntry("i-recent-understanding", "Synthetic recent non-rule correction")
	recent.Facet = entry.Judgement
	recent.Flags = []string{entry.FlagFastHot + "2026-12-26"}
	st := &store.State{Entries: map[string]*entry.Entry{old.ID: old, recent.ID: recent}}
	now, _ := time.Parse("2006-01-02", segmentAsOf)
	if _, ok := HotSlotCandidate(st, old, nil, now); ok {
		t.Fatal("hardeval-compatible HotSlotCandidate accepted an expired fast_hot row")
	}
	if _, ok := HotSlotCandidate(st, recent, nil, now); ok {
		t.Fatal("hardeval-compatible HotSlotCandidate accepted a non-rule row")
	}
	for _, profile := range []string{StandingProfileLegacy, StandingProfileCore15, StandingProfileApplicability, StandingProfileNucleus4K} {
		entries, cands, _ := compileSegmentFixture(t, st, nil, profile)
		byID := pageByID(entries)
		for _, id := range []string{old.ID, recent.ID} {
			hot := false
			for _, c := range cands {
				hot = hot || c.ID == id && c.Bucket == BucketHot
			}
			wantStanding := profile == StandingProfileNucleus4K
			if hot != wantStanding || byID[id].Standing != wantStanding {
				t.Fatalf("%s %s hot=%v standing=%v, want both %v", profile, id, hot, byID[id].Standing, wantStanding)
			}
		}
	}
}

func TestRealPathPendingDomainsSubjectsAndPersonalDetail(t *testing.T) {
	life := pendingStoreEntry("i-lifedomain", "Synthetic life-domain correction")
	life.Domain = entry.Life
	health := pendingStoreEntry("i-healthdomain", "Synthetic health-domain correction")
	health.Domain = "health"
	work := pendingStoreEntry("i-workdomain", "Synthetic work-domain correction")
	work.Domain = entry.Work
	sensitive := pendingStoreEntry("i-derivedsensitive", "Synthetic correction with a derived sensitive subject")
	sensitive.Object = "health"
	mention := pendingStoreEntry("i-mentionslife", "Synthetic interaction correction mentioning life and 生活 only in passing") // i18n-ignore
	mention.Status = entry.Stable
	space := pendingStoreEntry("i-lifespace", "Synthetic correction originating in a personal life space")
	space.OriginSpace = "life"
	personal := pendingStoreEntry("i-personaldetail", "Synthetic personal detail correction")
	personal.Facet = entry.Persona
	personal.Type = "values"
	personal.Status = entry.Stable
	personal.Origin = entry.SelfReport
	st := &store.State{Entries: map[string]*entry.Entry{
		life.ID: life, health.ID: health, work.ID: work, sensitive.ID: sensitive,
		mention.ID: mention, space.ID: space, personal.ID: personal,
	}}
	entries, _, traces := compileSegmentFixture(t, st, nil, StandingProfileNucleus4K)
	byID := pageByID(entries)
	for _, id := range []string{work.ID, mention.ID} {
		if !byID[id].Standing {
			t.Fatalf("%s was blocked: reason=%q", id, traceReason(traces, id))
		}
	}
	for _, id := range []string{life.ID, health.ID, sensitive.ID, space.ID} {
		if byID[id].Standing {
			t.Fatalf("%s was sent despite life/health subject, domain or space", id)
		}
		if reason := traceReason(traces, id); reason != entry.ExitReasonNucleus4KDomainRecallOnly {
			t.Fatalf("%s reason=%q", id, reason)
		}
	}
	if byID[personal.ID].Standing {
		t.Fatal("personal-detail correction was sent")
	}
	if reason := traceReason(traces, personal.ID); reason != entry.ExitReasonNucleus4KPersonalDetailRecallOnly {
		t.Fatalf("personal-detail reason=%q", reason)
	}
	sum := SummarizePendingCorrections(st, traces)
	if sum.Total != 7 || sum.Sent != 2 || sum.Blocked != 5 ||
		sum.Reasons[entry.ExitReasonNucleus4KDomainRecallOnly] != 4 ||
		sum.Reasons[entry.ExitReasonNucleus4KPersonalDetailRecallOnly] != 1 {
		t.Fatalf("summary=%+v", sum)
	}
}

func TestRealPathCatalogActorLimitBeforeWireGate(t *testing.T) {
	coord := entry.ClaimCoord{
		S: entry.SrcAssistant, RK: "chats", Cls: string(entry.SessionCodingAgent), Ro: "user",
	}
	backing := synthAppRuleEntry(t, "i-worker-claims", "Synthetic worker-owned backing evidence", "", "", "2026-12-01",
		entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeGlobal}}, Ss: entry.ClaimStated, D: true, To: []string{string(settle.ActorWorker)}}, coord)
	worker := segmentLedgerRule("lr-workeronly", "Synthetic worker-only catalog rule")
	worker.CoveredIDs = []string{backing.ID}
	hard := entry.ResidentLedgerItem{
		ID: "lr-hard-prefix", Kind: entry.LedgerKindRule, Scope: "global", Status: entry.LedgerStatusHard,
		Origin: "user_authored", ConfirmedBy: "user", HardReason: "user_confirmed",
		Text:      "[场合] Synthetic hard rule whose own wording starts with the catalog tag",
		Executors: []string{"worker"}, EvidenceCount: 1, LastEvidenceAt: "2026-12-01",
	}
	st := &store.State{Entries: map[string]*entry.Entry{backing.ID: backing}}
	src := synthAppClaimsSource(st, nil, nil, nil)
	entries, _, traces := compileSegmentFixture(t, st, []Extra{{LedgerItems: []entry.ResidentLedgerItem{worker, hard}}}, StandingProfileNucleus4K, src)
	byID := pageByID(entries)
	if byID[worker.ID].Standing {
		t.Fatal("worker-only catalog row was sent")
	}
	if reason := traceReason(traces, worker.ID); reason != entry.ExitReasonApplicabilityNoSend {
		t.Fatalf("worker-only catalog reason=%q", reason)
	}
	if e := byID[hard.ID]; !e.Standing || e.Who == nil || len(e.Who.Executors) != 1 || e.Who.Executors[0] != "worker" {
		t.Fatalf("hard row actor restriction changed: standing=%v who=%+v", e.Standing, e.Who)
	}
}

func TestRealPathCatalogGrantAuthority(t *testing.T) {
	supervisor := segmentLedgerRule("lr-supervisor-grant", "Synthetic supervisor grant catalog rule")
	supervisor.Origin = "extracted"
	supervisor.ConfirmedBy = entry.ConfirmedBySupervisor
	supervisor.HardReason = entry.HardReasonSupervisor
	supervisor.PermissionPolarity = entry.PermissionGrantOrRelax
	user := segmentLedgerRule("lr-user-grant", "Synthetic user grant catalog rule")
	user.PermissionPolarity = entry.PermissionGrantOrRelax
	st := &store.State{Entries: map[string]*entry.Entry{}}
	entries, _, traces := compileSegmentFixture(t, st, []Extra{{LedgerItems: []entry.ResidentLedgerItem{supervisor, user}}}, StandingProfileNucleus4K)
	byID := pageByID(entries)
	if byID[supervisor.ID].Standing {
		t.Fatal("supervisor-only grant/relax rule entered catalog")
	}
	if reason := traceReason(traces, supervisor.ID); reason != entry.ExitReasonPendingUserConfirm {
		t.Fatalf("supervisor grant reason=%q", reason)
	}
	if !byID[user.ID].Standing || !strings.HasPrefix(byID[user.ID].Text, sceneCatalogTag) {
		t.Fatalf("user-authored grant rule missing catalog: %+v", byID[user.ID])
	}
}

func TestRealPathPendingOpsExemptionPreservesGrantReason(t *testing.T) {
	ops := pendingStoreEntry("i-opsmention", "Synthetic correction mentioning CI 门禁 and 工作树 and 推分支")
	ops.MemoryClassV06 = entry.ClassEnvProcedure
	grant := pendingStoreEntry("i-granttool", "Synthetic tool correction granting temporary permission")
	grant.Facet = entry.Tools
	grant.Flags = append(grant.Flags, entry.PermissionGrantOrRelax)
	st := &store.State{Entries: map[string]*entry.Entry{ops.ID: ops, grant.ID: grant}}
	if !entry.IsOpsRunbookEntry(ops) {
		t.Fatal("ops fixture did not trigger the existing ops classifier")
	}
	entries, _, traces := compileSegmentFixture(t, st, nil, StandingProfileNucleus4K)
	byID := pageByID(entries)
	if !byID[ops.ID].Standing {
		t.Fatalf("ops-mentioned correction blocked: reason=%q", traceReason(traces, ops.ID))
	}
	if byID[grant.ID].Standing {
		t.Fatal("grant/relax tool correction was sent")
	}
	if reason := traceReason(traces, grant.ID); reason != entry.Band0ExcludeGrantOrRelax {
		t.Fatalf("grant reason=%q, want %q (trace=%+v)", reason, entry.Band0ExcludeGrantOrRelax, traces)
	}
}

func TestRealPathPendingWithLedgerRefSurvivesHardCoverage(t *testing.T) {
	pending := pendingStoreEntry("i-coveredrepeat", "Synthetic repeated correction covered by a hard rule")
	pending.LedgerRef = "lr-covering-hard"
	st := &store.State{Entries: map[string]*entry.Entry{pending.ID: pending}}
	hard := entry.ResidentLedgerItem{
		ID: "lr-covering-hard", Kind: entry.LedgerKindRule, Scope: "global", Status: entry.LedgerStatusHard,
		Origin: "user_authored", ConfirmedBy: "user", HardReason: "user_confirmed",
		Text: "Synthetic hard rule covering the repeated correction", CoveredIDs: []string{pending.ID},
		EvidenceCount: 2, LastEvidenceAt: "2026-12-01",
	}
	entries, _, _ := compileSegmentFixture(t, st, []Extra{{LedgerItems: []entry.ResidentLedgerItem{hard}}}, StandingProfileNucleus4K)
	byID := pageByID(entries)
	if !byID[hard.ID].Standing || !byID[pending.ID].Standing {
		t.Fatalf("hard=%+v pending=%+v", byID[hard.ID], byID[pending.ID])
	}
}

func TestRealPathDispositionRoundtripAndActorWhoShape(t *testing.T) {
	e := pendingStoreEntry("i-roundtrip", "Synthetic disposition roundtrip correction")
	st := &store.State{Entries: map[string]*entry.Entry{e.ID: e}}
	compile := func() map[string]Entry {
		entries, _, _ := compileSegmentFixture(t, st, nil, StandingProfileNucleus4K)
		return pageByID(entries)
	}
	if !compile()[e.ID].Standing {
		t.Fatal("pending row missing before disposition")
	}
	e.Flags = nil
	e.Verdicts = []entry.Verdict{{Disposition: &entry.DispositionRecord{PendingDay: "2026-11-01"}}}
	if compile()[e.ID].Standing {
		t.Fatal("resolved row remained in pending segment")
	}
	e.Verdicts = nil
	e.Flags = []string{entry.FlagFastHot + "2026-11-01"}
	if !compile()[e.ID].Standing {
		t.Fatal("undone row did not return")
	}
}

func TestRealPathPendingProjectScopeRequiresDeliveredWhere(t *testing.T) {
	makeScoped := func(id, project string) *entry.Entry {
		coord := entry.ClaimCoord{
			S: entry.SrcAssistant, RK: "chats", Ws: project,
			Cls: string(entry.SessionDirectHuman), Ro: "user",
		}
		e := synthAppRuleEntry(t, id, "Synthetic project-scoped pending correction", "", "", "2026-12-01",
			entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeProject, N: project}}, Ss: entry.ClaimStated, D: true}, coord)
		e.Status = entry.Candidate
		e.Type = "correction"
		e.Scopes = []entry.Scope{{Kind: entry.ScopeProject, Name: project}}
		e.Flags = []string{entry.FlagFastHot + "2026-12-01"}
		return e
	}
	scoped := makeScoped("i-project-scoped", "project-alpha")
	unknown := makeScoped("i-project-unknown", "project-beta")
	global := pendingStoreEntry("i-global-pending", "Synthetic global pending correction")
	st := &store.State{
		Entries: map[string]*entry.Entry{scoped.ID: scoped, unknown.ID: unknown, global.ID: global},
		Exits:   &entry.Exits{Projects: []entry.KBProject{{ID: "project-alpha", Name: "project-alpha"}}},
	}

	entries, _, traces := compileSegmentFixture(t, st, nil, StandingProfileNucleus4K)
	byID := pageByID(entries)
	for _, e := range []*entry.Entry{scoped, unknown} {
		if byID[e.ID].Standing {
			t.Fatalf("%s was sent without wire applicability", e.ID)
		}
		if e.ID == scoped.ID {
			if reason := traceReason(traces, e.ID); reason != entry.ExitReasonNucleus4KScopedRecallOnly {
				t.Fatalf("%s scoped-off reason=%q", e.ID, reason)
			}
		}
	}
	if !byID[global.ID].Standing {
		t.Fatalf("global pending row blocked with applicability off: %+v", byID[global.ID])
	}

	src := synthAppClaimsSource(st, []string{"project-alpha"}, nil, nil)
	entries, _, traces = compileSegmentFixture(t, st, nil, StandingProfileNucleus4K, src)
	byID = pageByID(entries)
	got := byID[scoped.ID]
	if !got.Standing {
		t.Fatalf("project-scoped pending row blocked with applicability on: reason=%q", traceReason(traces, scoped.ID))
	}
	if got.Where == nil || got.Where.Mode != settle.WireModeLimited || len(got.Where.Places) == 0 {
		t.Fatalf("sent pending row lacks its limited where block: %+v", got.Where)
	}
	if byID[unknown.ID].Standing {
		t.Fatal("pending row whose where fold degraded to unstated was sent")
	}
	if !byID[global.ID].Standing {
		t.Fatal("global pending row missing with applicability on")
	}
	universal, delivered := nucleus4KWhereUniversal(Candidate{Scope: "project:project-alpha"}, segmentAsOf, ResidentOptions{WireApplicabilityActive: true})
	if universal || delivered {
		t.Fatalf("scope without reading: universal=%v delivered=%v, want false/false", universal, delivered)
	}
}

func TestVerifyZeroLossCountsOnlyLegacyToolsAndLimitedWhere(t *testing.T) {
	limited := &settle.WireWhere{Mode: settle.WireModeLimited, Places: []settle.WirePlace{{Kind: "project", ID: "project-alpha"}}}
	for _, tc := range []struct {
		name       string
		text       string
		facet      entry.Facet
		domain     string
		where      *settle.WireWhere
		wantPass   bool
		wantTools  int
		wantWhere  int
		wantHealth int
	}{
		{name: "pending tool and where", text: pendingCorrectionTag + "Synthetic pending", facet: entry.Tools, where: limited, wantPass: true},
		{name: "ordinary tool", text: "[契] Synthetic ordinary", facet: entry.Tools, wantTools: 1},
		{name: "ordinary where", text: "[契] Synthetic ordinary", where: limited, wantWhere: 1},
		{name: "pending health", text: pendingCorrectionTag + "Synthetic pending", domain: WireDomainHealth, wantHealth: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := Entry{ID: "i-zero-loss", Text: tc.text, Facet: string(tc.facet), Domain: tc.domain, Where: tc.where, Status: "active", Standing: true}
			rep := VerifyZeroLossPool([]string{e.ID}, []Entry{e}, nil)
			if rep.Pass != tc.wantPass || rep.StandingToolsFacetCount != tc.wantTools ||
				rep.StandingLimitedWhereCount != tc.wantWhere || rep.StandingLifeOrHealthCount != tc.wantHealth {
				t.Fatalf("report=%+v, want pass=%v tools=%d where=%d health=%d", rep, tc.wantPass, tc.wantTools, tc.wantWhere, tc.wantHealth)
			}
		})
	}
}
