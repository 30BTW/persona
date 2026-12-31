package curate

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/history"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/schema"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/verify"
)

func TestH01_TrimEvidenceNeverEvictsLiveEvidenceAndSurvivesPurge(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	c := &Curator{St: st}

	text := "Project Cedar uses Postgres for state."
	id := EntryID(entry.World, entry.Action, text, "")
	liveEv := entry.Evidence{
		Source:  entry.SrcChat,
		Ref:     "chats/live-dm",
		Day:     "2026-08-15",
		N:       1,
		Speaker: "Owner",
		Who:     entry.WhoSelf,
		Quote:   text,
	}
	liveEntry := &entry.Entry{
		ID:       id,
		Facet:    entry.World,
		Grain:    entry.Action,
		Text:     text,
		Status:   entry.Stable,
		Count:    2,
		First:    "2026-08-01",
		Last:     "2026-08-15",
		Evidence: []entry.Evidence{liveEv},
	}
	cl, err := entry.LegacyClaimsWithEvidence(liveEntry, liveEntry.Evidence, entry.ClaimBirthChannel(liveEntry))
	if err != nil || cl == nil {
		t.Fatalf("build initial live claims: %v", err)
	}
	cl.SetSeen(liveEntry.Evidence)
	liveEntry.Claims = cl

	st.Lock()
	st.PutNewEntry(liveEntry)

	// Merge 65 distinct EraHistory evidence sightings (> maxEvidence=60) via ObserveHistoryLocked.
	histEntries := make([]*entry.Entry, 0, 65)
	for i := 1; i <= 65; i++ {
		day := fmt.Sprintf("2025-%02d-%02d", ((i-1)/28)+1, ((i-1)%28)+1)
		histEntries = append(histEntries, &entry.Entry{
			ID:     id,
			Facet:  entry.World,
			Grain:  entry.Action,
			Text:   text,
			Status: entry.Candidate,
			Count:  0,
			First:  day,
			Last:   day,
			Evidence: []entry.Evidence{{
				Source:  entry.SrcChat,
				Ref:     "chats/hist-dm",
				Day:     day,
				N:       i,
				Speaker: "Owner",
				Who:     entry.WhoSelf,
				Quote:   text,
				Era:     entry.EraHistory,
			}},
		})
	}
	if _, err := c.ObserveHistoryLocked(histEntries, "history-h01"); err != nil {
		st.Unlock()
		t.Fatalf("ObserveHistoryLocked: %v", err)
	}

	got := st.S.Entries[id]
	if got == nil {
		st.Unlock()
		t.Fatalf("live entry %s disappeared after history merge", id)
	}
	gotEv := st.S.EntryEvidence(got)
	if len(gotEv) != maxEvidence {
		st.Unlock()
		t.Fatalf("len(Evidence) = %d, want maxEvidence=%d", len(gotEv), maxEvidence)
	}
	hasLive := false
	histCount := 0
	for _, ev := range gotEv {
		if ev.Era == entry.EraHistory {
			histCount++
		} else if ev.Ref == liveEv.Ref && ev.Day == liveEv.Day && ev.N == liveEv.N {
			hasLive = true
		}
	}
	if !hasLive {
		st.Unlock()
		t.Fatalf("H01 violation: live evidence row was evicted by %d history rows", histCount)
	}
	if got.Status != entry.Stable || got.Count != 2 || got.Last != "2026-08-15" {
		st.Unlock()
		t.Fatalf("live entry invariants damaged: status=%q count=%d last=%q", got.Status, got.Count, got.Last)
	}
	if err := st.Save(); err != nil {
		st.Unlock()
		t.Fatalf("st.Save: %v", err)
	}
	st.Unlock()

	// Now run history-purge: the live entry, its live evidence, Count, and Claims MUST survive intact!
	st.Lock()
	purgeRep := history.PurgeHistoryEraEntries(st.S.Entries)
	st.Unlock()
	if purgeRep.PurgedEntries != 0 {
		t.Fatalf("H01 violation: PurgeHistoryEraEntries purged %d live entry(ies), want 0", purgeRep.PurgedEntries)
	}
	if purgeRep.KeptMixed != 1 {
		t.Fatalf("PurgeHistoryEraEntries KeptMixed = %d, want 1", purgeRep.KeptMixed)
	}

	st.Lock()
	defer st.Unlock()
	after := st.S.Entries[id]
	if after == nil {
		t.Fatalf("H01 violation: live entry %s deleted by history-purge", id)
	}
	afterEv := st.S.EntryEvidence(after)
	if len(afterEv) != 1 || afterEv[0].Era != "" || afterEv[0].Ref != liveEv.Ref || afterEv[0].Day != liveEv.Day {
		t.Fatalf("live evidence corrupted after purge: %+v", afterEv)
	}
	if after.Status != entry.Stable || after.Count != 2 || after.Last != "2026-08-15" {
		t.Fatalf("live entry metadata corrupted after purge: status=%q count=%d last=%q", after.Status, after.Count, after.Last)
	}
	if after.Claims == nil {
		t.Fatalf("live entry Claims lost after purge")
	}
	if ok, reason := after.Claims.ReadableFor(afterEv); !ok {
		t.Fatalf("live entry Claims unreadable after purge: %s", reason)
	}
}

func TestH05_MultiDayPartialVerifyFailureTriggersNeedsBisect(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	c := &Curator{St: st}
	port := c.HistoryDailyPipeline()

	lines := []norm.Line{
		{N: 1, Speaker: "Owner", Body: "Project Cedar uses Postgres for state."},
		{N: 2, Speaker: "Owner", Body: "Project Cedar runs in harbor-west."},
	}
	shown := map[int]bool{1: true, 2: true}
	who := map[int]string{1: entry.WhoSelf, 2: entry.WhoSelf}
	lineDay := map[int]string{1: "2025-01-10", 2: "2025-01-11"}
	lineOrigN := map[int]int{1: 1, 2: 1}

	baseReq := history.DailyVerifyRequest{
		Chat:       "chats/h05-dm",
		ChatName:   "H05 DM",
		Kind:       "dm",
		Source:     "synth-im",
		Entity:     "chats",
		Day:        "2025-01-11",
		Language:   "en",
		NowRFC:     "2026-12-01T00:00:00Z",
		OwnerNames: []string{"Owner"},
		Projects:   []schema.Entity{{ID: "projects/proj-cedar", Type: "project", Name: "Project Cedar"}},
		Lines:      lines,
		Shown:      shown,
		Who:        who,
		LineDay:    lineDay,
		LineOrigN:  lineOrigN,
	}

	// Case 1: Day 1 fact passes, Day 2 fact cites a non-existent quote -> MUST set NeedsBisect=true!
	reqPartial := baseReq
	reqPartial.RawAnswer = `{
	  "facts": [
	    {
	      "claim": "Project Cedar uses Postgres for state.",
	      "about": "projects/proj-cedar",
	      "when": "2025-01-10",
	      "kind": "decision",
	      "moment": "kb_lookup",
	      "impact": "report Project Cedar database choice",
	      "impact_object": "Project Cedar",
	      "domain": "work",
	      "confidence": "high",
	      "evidence": [{"n": 1, "quote": "Project Cedar uses Postgres for state.", "speaker": "Owner"}]
	    },
	    {
	      "claim": "Project Cedar runs in harbor-moon.",
	      "about": "projects/proj-cedar",
	      "when": "2025-01-11",
	      "kind": "status",
	      "moment": "kb_lookup",
	      "impact": "report Project Cedar region",
	      "impact_object": "Project Cedar",
	      "domain": "work",
	      "confidence": "high",
	      "evidence": [{"n": 2, "quote": "fabric quote missing from line", "speaker": "Owner"}]
	    }
	  ],
	  "observations": []
	}`
	resPartial, err := port.VerifyAndProject(reqPartial)
	if err != nil {
		t.Fatalf("VerifyAndProject partial: %v", err)
	}
	if len(resPartial.Entries) != 1 || resPartial.Rejected != 1 {
		t.Fatalf("partial verify entries=%d rejected=%d, want 1/1", len(resPartial.Entries), resPartial.Rejected)
	}
	if !resPartial.NeedsBisect {
		t.Fatalf("H05 violation: NeedsBisect=false on multi-day partial verification failure")
	}

	// Case 2: Legitimate empty response -> NeedsBisect MUST remain false.
	reqEmpty := baseReq
	reqEmpty.RawAnswer = `{"facts": [], "observations": []}`
	resEmpty, err := port.VerifyAndProject(reqEmpty)
	if err != nil {
		t.Fatalf("VerifyAndProject empty: %v", err)
	}
	if resEmpty.NeedsBisect {
		t.Fatalf("H05 violation: legitimate empty multi-day output must not trigger NeedsBisect")
	}

	// Case 3: NonReal-only items -> NeedsBisect MUST remain false.
	reqNonReal := baseReq
	reqNonReal.RawAnswer = `{"facts": [{"ctx": "hypothetical", "claim": "Maybe use SQLite"}], "observations": []}`
	resNonReal, err := port.VerifyAndProject(reqNonReal)
	if err != nil {
		t.Fatalf("VerifyAndProject non-real: %v", err)
	}
	if resNonReal.NonRealFiltered != 1 || resNonReal.NeedsBisect {
		t.Fatalf("H05 violation: non-real filtered=%d NeedsBisect=%v, want 1/false", resNonReal.NonRealFiltered, resNonReal.NeedsBisect)
	}
}

func TestH06_ObserveHistoryLockedWithPreStageAtomicOnStageFailure(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	c := &Curator{St: st}

	eventsPath := filepath.Join(dir, "events.jsonl")
	beforeSize := int64(0)
	if fi, serr := os.Stat(eventsPath); serr == nil {
		beforeSize = fi.Size()
	}

	text := "Project Pine deploys to harbor-east."
	id := EntryID(entry.World, entry.Action, text, "")
	incoming := []*entry.Entry{{
		ID:     id,
		Facet:  entry.World,
		Grain:  entry.Action,
		Text:   text,
		Status: entry.Candidate,
		Count:  0,
		First:  "2025-04-01",
		Last:   "2025-04-01",
		Evidence: []entry.Evidence{{
			Source:  entry.SrcChat,
			Ref:     "chats/pine-dm",
			Day:     "2025-04-01",
			N:       1,
			Speaker: "Owner",
			Who:     entry.WhoSelf,
			Quote:   text,
			Era:     entry.EraHistory,
		}},
	}}

	stageErr := errors.New("simulated StageHistoryEntries disk full")
	st.Lock()
	written, err := c.ObserveHistoryLockedWithPreStage(incoming, "history-h06", func(staged []*entry.Entry) error {
		if len(staged) != 1 || staged[0].ID != id {
			t.Fatalf("unexpected staged slice: %+v", staged)
		}
		return stageErr
	})
	entriesAfter := len(st.S.Entries)
	st.Unlock()

	if !errors.Is(err, stageErr) {
		t.Fatalf("err = %v, want %v", err, stageErr)
	}
	if len(written) != 0 {
		t.Fatalf("written = %d, want 0 on preStage failure", len(written))
	}
	if entriesAfter != 0 {
		t.Fatalf("H06 violation: st.S.Entries mutated (%d entries) despite preStage failure", entriesAfter)
	}
	afterSize := int64(0)
	if fi, serr := os.Stat(eventsPath); serr == nil {
		afterSize = fi.Size()
	}
	if afterSize != beforeSize {
		t.Fatalf("H06 violation: events.jsonl grew from %d to %d bytes despite preStage failure", beforeSize, afterSize)
	}
}

func TestH07_HistoryMergePreservesUnreadableAndRejectedClaims(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	c := &Curator{St: st}

	// Entry A: Claims with intentionally stale/mismatched Seen (ReadableFor == false).
	textA := "Project Maple runs Go 1.24."
	idA := EntryID(entry.World, entry.Action, textA, "")
	evA := []entry.Evidence{{
		Source:  entry.SrcChat,
		Ref:     "chats/maple-dm",
		Day:     "2026-07-10",
		N:       1,
		Speaker: "Owner",
		Who:     entry.WhoSelf,
		Quote:   textA,
	}}
	entA := &entry.Entry{
		ID:       idA,
		Facet:    entry.World,
		Grain:    entry.Action,
		Text:     textA,
		Status:   entry.Stable,
		Count:    1,
		First:    "2026-07-10",
		Last:     "2026-07-10",
		Evidence: evA,
	}
	claimsA, err := entry.LegacyClaimsWithEvidence(entA, evA, entry.ClaimBirthChannel(entA))
	if err != nil || claimsA == nil {
		t.Fatalf("build claimsA: %v", err)
	}
	// Stamp Seen with mismatched evidence so ReadableFor(evA) is strictly false!
	claimsA.SetSeen([]entry.Evidence{{Source: entry.SrcChat, Ref: "chats/other", Day: "2020-01-01", N: 99, Quote: "stale"}})
	if ok, _ := claimsA.ReadableFor(evA); ok {
		t.Fatalf("test setup error: expected claimsA to be unreadable against evA")
	}
	entA.Claims = claimsA

	// Entry B: Claims explicitly marked Rejected.
	textB := "Project Maple builds on Linux."
	idB := EntryID(entry.World, entry.Action, textB, "")
	evB := []entry.Evidence{{
		Source:  entry.SrcChat,
		Ref:     "chats/maple-dm",
		Day:     "2026-07-11",
		N:       2,
		Speaker: "Owner",
		Who:     entry.WhoSelf,
		Quote:   textB,
	}}
	entB := &entry.Entry{
		ID:       idB,
		Facet:    entry.World,
		Grain:    entry.Action,
		Text:     textB,
		Status:   entry.Stable,
		Count:    1,
		First:    "2026-07-11",
		Last:     "2026-07-11",
		Evidence: evB,
	}
	claimsB, err := entry.LegacyClaimsWithEvidence(entB, evB, entry.ClaimBirthChannel(entB))
	if err != nil || claimsB == nil {
		t.Fatalf("build claimsB: %v", err)
	}
	claimsB.Reject()
	entB.Claims = claimsB

	st.Lock()
	defer st.Unlock()
	st.PutNewEntry(entA)
	st.PutNewEntry(entB)

	incoming := []*entry.Entry{
		{
			ID:     idA,
			Facet:  entry.World,
			Grain:  entry.Action,
			Text:   textA,
			Status: entry.Candidate,
			Count:  0,
			First:  "2025-02-01",
			Last:   "2025-02-01",
			Evidence: []entry.Evidence{{
				Source:  entry.SrcChat,
				Ref:     "chats/maple-dm",
				Day:     "2025-02-01",
				N:       5,
				Speaker: "Owner",
				Who:     entry.WhoSelf,
				Quote:   textA,
				Era:     entry.EraHistory,
			}},
		},
		{
			ID:     idB,
			Facet:  entry.World,
			Grain:  entry.Action,
			Text:   textB,
			Status: entry.Candidate,
			Count:  0,
			First:  "2025-02-02",
			Last:   "2025-02-02",
			Evidence: []entry.Evidence{{
				Source:  entry.SrcChat,
				Ref:     "chats/maple-dm",
				Day:     "2025-02-02",
				N:       6,
				Speaker: "Owner",
				Who:     entry.WhoSelf,
				Quote:   textB,
				Era:     entry.EraHistory,
			}},
		},
	}
	if _, err := c.ObserveHistoryLocked(incoming, "history-h07"); err != nil {
		t.Fatalf("ObserveHistoryLocked: %v", err)
	}

	gotA := st.S.Entries[idA]
	gotAEv := st.S.EntryEvidence(gotA)
	if len(gotAEv) != 2 {
		t.Fatalf("expected history evidence merged into entA, got %d rows", len(gotAEv))
	}
	if gotA.Claims == nil {
		t.Fatalf("entA Claims disappeared")
	}
	if ok, _ := gotA.Claims.ReadableFor(gotAEv); ok {
		t.Fatalf("H07 violation: unreadable Claims on entA were re-blessed as readable by history merge")
	}

	gotB := st.S.Entries[idB]
	if gotB.Claims == nil || !gotB.Claims.Rejected() {
		t.Fatalf("H07 violation: Rejected Claims on entB were cleared by history merge: %+v", gotB.Claims)
	}
}

func TestH10_WorkflowGateUsesCompositeWindowAuthorityAndDayDedupeKey(t *testing.T) {
	// Counterexample from H10:
	// Two days both have day-local line N=1:
	//   - Composite window line 1 (Day 1, 2025-01-01, origN=1): AuthAutomatedDispatch
	//   - Composite window line 2 (Day 2, 2025-01-02, origN=1): AuthDirectSelfStatement
	// directUserWorkflowLinesForUnit MUST query u.WhoAuthority[x.winN()] (not x.N),
	// so Day 2's direct human line (N=1, windowN=2) is kept while Day 1's automated
	// line (N=1, windowN=1) is filtered out.
	u := &Unit{
		Ref: "chats/h10-wf",
		WhoAuthority: map[int]entry.SpeakerAuthority{
			1: entry.AuthAutomatedDispatch,
			2: entry.AuthDirectSelfStatement,
		},
	}
	w := &verify.Window{
		Day:   "2025-01-02",
		Kind:  "dm",
		Owner: []string{"Owner"},
		All: map[int]norm.Line{
			1: {N: 1, Speaker: norm.Me, Body: "Automated dispatch reminder: always run lint first.", AutomatedAuthor: true},
			2: {N: 2, Speaker: norm.Me, Body: "Always run unit tests before opening a PR."},
		},
		Shown:     map[int]bool{1: true, 2: true},
		LineDay:   map[int]string{1: "2025-01-01", 2: "2025-01-02"},
		LineOrigN: map[int]int{1: 1, 2: 1},
	}
	own := []obsEvidence{
		{
			Evidence: store.Evidence{Day: "2025-01-01", N: 1, Speaker: norm.Me, Role: "user", Quote: "Automated dispatch reminder: always run lint first."},
			who:      entry.WhoSelf,
			windowN:  1,
		},
		{
			Evidence: store.Evidence{Day: "2025-01-02", N: 1, Speaker: norm.Me, Role: "user", Quote: "Always run unit tests before opening a PR."},
			who:      entry.WhoSelf,
			windowN:  2,
		},
	}
	direct := directUserWorkflowLinesForUnit(u, w, own)
	if len(direct) != 1 || direct[0].Day != "2025-01-02" || direct[0].winN() != 2 {
		t.Fatalf("H10 violation: directUserWorkflowLinesForUnit = %+v, want only Day 2 (windowN=2)", direct)
	}

	// withWorkflowStimulus dedupe key MUST include Day so cross-day rows sharing
	// day-local N=1 and identical Quote are NOT collapsed into one row.
	day1Stim := obsEvidence{Evidence: store.Evidence{Day: "2025-01-01", N: 1, Quote: "Confirmed rollout checklist."}}
	day2Stim := obsEvidence{Evidence: store.Evidence{Day: "2025-01-02", N: 1, Quote: "Confirmed rollout checklist."}}
	merged := withWorkflowStimulus([]obsEvidence{day1Stim}, []obsEvidence{day1Stim, day2Stim})
	if len(merged) != 2 || merged[0].Day != "2025-01-01" || merged[1].Day != "2025-01-02" {
		t.Fatalf("H10 violation: withWorkflowStimulus collapsed cross-day evidence with same N/Quote: %+v", merged)
	}
}

func TestP0_1_HistoryThenLiveSameCoordUpgradesAndSurvivesPurge(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	c := &Curator{St: st}

	text := "Project Cedar uses Postgres for primary state."
	id := EntryID(entry.World, entry.Action, text, "")

	// Step 1: History backfill observes (chats/p01-dm, 2025-07-01, N=1, Seq=0) first -> Count=0, Era=history.
	histEntry := &entry.Entry{
		ID:     id,
		Facet:  entry.World,
		Grain:  entry.Action,
		Text:   text,
		Status: entry.Candidate,
		Count:  0,
		First:  "2025-07-01",
		Last:   "2025-07-01",
		Evidence: []entry.Evidence{{
			Source:  entry.SrcChat,
			Ref:     "chats/p01-dm",
			Day:     "2025-07-01",
			N:       1,
			Seq:     0,
			Speaker: "Owner",
			Who:     entry.WhoSelf,
			Quote:   text,
			Era:     entry.EraHistory,
		}},
	}
	st.Lock()
	if _, err := c.ObserveHistoryLocked([]*entry.Entry{histEntry}, "history-p01"); err != nil {
		st.Unlock()
		t.Fatalf("ObserveHistoryLocked: %v", err)
	}
	gotHist := st.S.Entries[id]
	if gotHist == nil || gotHist.Count != 0 {
		st.Unlock()
		t.Fatalf("expected initial history entry with Count=0, got %+v", gotHist)
	}

	// Step 2: Live Daily pass re-observes the EXACT same (Ref, Day, N, Seq) with Era="".
	liveSighting := &entry.Entry{
		Facet:  entry.World,
		Grain:  entry.Action,
		Text:   text,
		Status: entry.Candidate,
		First:  "2025-07-01",
		Last:   "2025-07-01",
		Evidence: []entry.Evidence{{
			Source:  entry.SrcChat,
			Ref:     "chats/p01-dm",
			Day:     "2025-07-01",
			N:       1,
			Seq:     0,
			Speaker: "Owner",
			Who:     entry.WhoSelf,
			Quote:   text,
			Era:     "",
		}},
	}
	obsID := c.Observe(liveSighting, "daily-p01")
	if obsID != id {
		st.Unlock()
		t.Fatalf("live Observe returned %q, want %q", obsID, id)
	}
	upgraded := st.S.Entries[id]
	upgradedEv := st.S.EntryEvidence(upgraded)
	if len(upgradedEv) != 1 || upgradedEv[0].Era != "" {
		st.Unlock()
		t.Fatalf("P0-1 violation: same-coord live sighting did not upgrade history row to live: %+v", upgradedEv)
	}
	if upgraded.Count < 1 {
		st.Unlock()
		t.Fatalf("P0-1 violation: Count = %d after live upgrade, want >= 1", upgraded.Count)
	}
	if upgraded.Claims == nil {
		st.Unlock()
		t.Fatalf("P0-1 violation: Claims nil after live upgrade")
	}
	if ok, reason := upgraded.Claims.ReadableFor(upgradedEv); !ok {
		st.Unlock()
		t.Fatalf("P0-1 violation: Claims unreadable after live upgrade: %s", reason)
	}
	if err := st.Save(); err != nil {
		st.Unlock()
		t.Fatalf("st.Save: %v", err)
	}

	// Step 3: Run history-purge -> live-upgraded entry MUST survive with Count >= 1!
	purgeRep := history.PurgeHistoryEraEntries(st.S.Entries)
	st.Unlock()
	if purgeRep.PurgedEntries != 0 {
		t.Fatalf("P0-1 violation: PurgeHistoryEraEntries deleted %d live-upgraded entry(ies), want 0", purgeRep.PurgedEntries)
	}
	st.Lock()
	after := st.S.Entries[id]
	afterEv := st.S.EntryEvidence(after)
	st.Unlock()
	if after == nil || after.Count < 1 || len(afterEv) != 1 || afterEv[0].Era != "" {
		t.Fatalf("P0-1 violation: live-upgraded entry damaged after purge: ent=%+v ev=%+v", after, afterEv)
	}

	// Step 4: Verify events.jsonl v2 replay reproduces upgraded live evidence and Count >= 1!
	replayed, err := ReplayEventsFrom(st.StreamEvents)
	if err != nil {
		t.Fatalf("ReplayEventsFrom: %v", err)
	}
	reEnt := replayed[id]
	if reEnt == nil || reEnt.Count < 1 || len(reEnt.Evidence) != 1 || reEnt.Evidence[0].Era != "" {
		t.Fatalf("P0-1 violation: event replay did not preserve live upgrade: ent=%+v", reEnt)
	}
}

func TestP1_2_PreStageMatchesObserveOverlapTwinAndCrashRecovery(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	c := &Curator{St: st}

	// R3-P1-1: use genuinely DIFFERENT norm.Q IDs (EntryID(cand1) != EntryID(cand2))
	// with high Jaccard similarity (>= overlapSame=0.6) on the same line, DIFFERENT
	// Scopes (project vs global), and unset Grain/Origin/Clock so we prove:
	//   1) cand2 actually takes the overlapTwin path (NOT exact-ID merge);
	//   2) pre-stage and Observe both use withScopes=false for overlap twin (so
	//      cand2's "global" scope does NOT pollute cand1's project scope);
	//   3) pre-ID normalization (Grain/Origin/Clock) & Claims match field-for-field.
	cand1 := &entry.Entry{
		Facet:  entry.World,
		Text:   "Project Cedar deploys Postgres cluster to harbor-west production region",
		Scopes: []entry.Scope{{Kind: "project", Name: "proj-cedar"}},
		Status: entry.Candidate,
		Count:  0,
		First:  "2025-07-10",
		Last:   "2025-07-10",
		Evidence: []entry.Evidence{{
			Source:  entry.SrcChat,
			Ref:     "chats/p12-dm",
			Day:     "2025-07-10",
			N:       5,
			Speaker: "Owner",
			Who:     entry.WhoSelf,
			Quote:   "Project Cedar deploys Postgres cluster to harbor-west production region.",
			Era:     entry.EraHistory,
		}},
	}
	cand2 := &entry.Entry{
		Facet:  entry.World,
		Text:   "Project Cedar deploys Postgres cluster to harbor-west primary region",
		Scopes: []entry.Scope{{Kind: "global"}},
		Status: entry.Candidate,
		Count:  0,
		First:  "2025-07-10",
		Last:   "2025-07-10",
		Evidence: []entry.Evidence{{
			Source:  entry.SrcChat,
			Ref:     "chats/p12-dm",
			Day:     "2025-07-10",
			N:       5,
			Seq:     1,
			Speaker: "Owner",
			Who:     entry.WhoSelf,
			Quote:   "Project Cedar deploys Postgres cluster to harbor-west production region.",
			Era:     entry.EraHistory,
		}},
	}
	id1 := EntryID(entry.World, entry.Action, cand1.Text, "")
	id2 := EntryID(entry.World, entry.Action, cand2.Text, "")
	if id1 == id2 {
		t.Fatalf("test setup error: cand1 and cand2 must have distinct norm.Q IDs to exercise overlapTwin")
	}
	if jac := norm.Jaccard(cand1.Text, cand2.Text); jac < overlapSame {
		t.Fatalf("test setup error: Jaccard=%v < overlapSame=%v", jac, overlapSame)
	}

	var stagedSnap []*entry.Entry
	st.Lock()
	written, err := c.ObserveHistoryLockedWithPreStage([]*entry.Entry{cand1, cand2}, "history-p12", func(staged []*entry.Entry) error {
		for _, s := range staged {
			stagedSnap = append(stagedSnap, s.Clone())
		}
		return st.StageHistoryEntries(staged)
	})
	if err != nil {
		st.Unlock()
		t.Fatalf("ObserveHistoryLockedWithPreStage: %v", err)
	}
	liveCount := len(st.S.Entries)
	var liveEntry *entry.Entry
	for _, e := range st.S.Entries {
		liveEntry = e.Clone()
		liveEntry.Evidence = st.S.EntryEvidence(e)
	}
	st.Unlock()

	if len(stagedSnap) != 1 || liveCount != 1 || len(written) != 1 {
		t.Fatalf("P1-2/R3-P1-1 violation: overlap twins split! staged=%d live=%d written=%d", len(stagedSnap), liveCount, len(written))
	}
	if stagedSnap[0].ID != id1 || liveEntry.ID != id1 {
		t.Fatalf("P1-2/R3-P1-1 violation: staged ID=%q live ID=%q, want %q", stagedSnap[0].ID, liveEntry.ID, id1)
	}
	// R3-P1-1: verify withScopes=false parity, Grain/Origin/Clock normalization, and Updated equality!
	if fmt.Sprint(stagedSnap[0].Scopes) != fmt.Sprint(liveEntry.Scopes) {
		t.Fatalf("R3-P1-1 violation: staged Scopes=%v != live Scopes=%v", stagedSnap[0].Scopes, liveEntry.Scopes)
	}
	for _, sc := range stagedSnap[0].Scopes {
		if sc.Kind == "global" {
			t.Fatalf("R3-P1-1 violation: overlap twin merge must NOT widen scopes with cand2's global scope: %v", stagedSnap[0].Scopes)
		}
	}
	if stagedSnap[0].Grain != liveEntry.Grain || stagedSnap[0].Origin != liveEntry.Origin || stagedSnap[0].Clock != liveEntry.Clock || stagedSnap[0].Updated != liveEntry.Updated {
		t.Fatalf("R3-P1-1 violation: staged normalized fields (%q/%q/%q/%q) != live (%q/%q/%q/%q)",
			stagedSnap[0].Grain, stagedSnap[0].Origin, stagedSnap[0].Clock, stagedSnap[0].Updated,
			liveEntry.Grain, liveEntry.Origin, liveEntry.Clock, liveEntry.Updated)
	}
	if stagedSnap[0].Claims == nil {
		t.Fatalf("P1-2 violation: staged preview missing initialized Claims")
	}
	if ok, reason := stagedSnap[0].Claims.ReadableFor(stagedSnap[0].Evidence); !ok {
		t.Fatalf("P1-2 violation: staged preview Claims unreadable: %s", reason)
	}
	if stagedSnap[0].Status != entry.Candidate || stagedSnap[0].Count != 0 || stagedSnap[0].First != "2025-07-10" || stagedSnap[0].Last != "2025-07-10" {
		t.Fatalf("P1-2 violation: staged preview metadata mismatch: %+v", stagedSnap[0])
	}

	// Simulate crash before st.Save(): reopening store replays history/staged-entries.jsonl
	// and MUST recover exactly 1 entry (matching liveEntry.ID, Scopes, Claims, zero split)!
	reopened, err := store.Open(dir)
	if err != nil {
		t.Fatalf("reopen store after crash: %v", err)
	}
	reopened.Lock()
	defer reopened.Unlock()
	if len(reopened.S.Entries) != 1 {
		t.Fatalf("P1-2 violation: crash recovery from staged-entries split into %d entries, want 1", len(reopened.S.Entries))
	}
	recEnt := reopened.S.Entries[liveEntry.ID]
	if recEnt == nil || recEnt.Claims == nil {
		t.Fatalf("P1-2 violation: recovered entry missing or lacks Claims: %+v", recEnt)
	}
	if fmt.Sprint(recEnt.Scopes) != fmt.Sprint(liveEntry.Scopes) {
		t.Fatalf("R3-P1-1 violation: recovered Scopes=%v != live Scopes=%v", recEnt.Scopes, liveEntry.Scopes)
	}
	recEv := reopened.S.EntryEvidence(recEnt)
	if len(recEv) != 2 {
		t.Fatalf("P1-2 violation: recovered entry evidence len = %d, want 2 (both overlap sightings)", len(recEv))
	}
}
