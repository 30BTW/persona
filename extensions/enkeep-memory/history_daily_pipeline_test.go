package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/history"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// TestRunHistoryExecuteReusesDailyPipelineAndPreservesInvariants verifies end-to-end
// in package main that RunHistoryExecute wires Curator's daily pipeline port
// (dailyParts chunking, speaker attribution, verify.Window multi-day day/origN
// mapping, and Curator.Observe ingestion) while enforcing all history invariants:
//   - Candidate status, Era=history, Count=0;
//   - preserving newer Last dates when merging into an existing live entry;
//   - never resurrecting deleted, rejected, tombstoned, or user-edited entries;
//   - rejecting fabricated quotes via verify.Window.
func TestRunHistoryExecuteReusesDailyPipelineAndPreservesInvariants(t *testing.T) {
	root := t.TempDir()
	writeFile := func(rel, body string) {
		t.Helper()
		full := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeFile("owner.json", `{"name":"Orion","aliases":["Ori"]}`)
	writeFile("projects/proj-cedar/meta.json", `{"id":"proj-cedar","name":"Project Cedar"}`)
	writeFile("chats/pipe-dm/meta.json", `{
		"id":"pipe-dm",
		"source":"synth-im",
		"kind":"dm",
		"name":"Synthetic Pipe DM",
		"projects":["proj-cedar"],
		"messages":4,
		"last_at":"2025-02-05T10:00:00Z"
	}`)
	writeFile("chats/pipe-dm/messages/2025-01-10.md",
		"- 09:00 我: Project Cedar uses Postgres for state.\n"+
			"- 09:05 我: Deleted legacy claim text.\n"+
			"- 09:06 我: Rejected legacy claim text.\n"+
			"- 09:07 我: User edited legacy claim text.\n",
	)
	writeFile("chats/pipe-dm/messages/2025-02-05.md",
		"- 10:00 我: Project Cedar runs in harbor-west.\n",
	)
	// P1-7: dedicated single-day chat to genuinely inject a fabricated quote
	// and verify verify.Window rejects it (so hallucID negative check is live).
	writeFile("chats/pipe-halluc-dm/meta.json", `{
		"id":"pipe-halluc-dm",
		"source":"synth-im",
		"kind":"dm",
		"name":"Synthetic Halluc DM",
		"projects":["proj-cedar"],
		"messages":1,
		"last_at":"2025-02-06T10:00:00Z"
	}`)
	writeFile("chats/pipe-halluc-dm/messages/2025-02-06.md",
		"- 10:00 我: Project Cedar tracks latency in Grafana.\n",
	)

	fx, err := kbsrc.LoadFixture(root)
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	pinned := time.Date(2026, 12, 5, 2, 0, 0, 0, time.UTC)

	// Seed pre-existing live, deleted, rejected, and user-edited entries keyed by curate.EntryID.
	liveID := curate.EntryID(entry.World, entry.Action, "Project Cedar uses Postgres for state.", "")
	delID := curate.EntryID(entry.World, entry.Action, "Deleted legacy claim text.", "")
	rejID := curate.EntryID(entry.World, entry.Action, "Rejected legacy claim text.", "")
	editID := curate.EntryID(entry.World, entry.Action, "User edited legacy claim text.", "")

	st.Lock()
	st.S.Entries[liveID] = &entry.Entry{
		ID: liveID, Facet: entry.World, Grain: entry.Action, Type: "decision",
		Text: "Project Cedar uses Postgres for state.", Subject: "project:proj-cedar",
		First: "2026-05-01", Last: "2026-08-15", Count: 2, Status: entry.Stable, Origin: entry.Behavior,
		Evidence: []entry.Evidence{{Source: entry.SrcChat, Ref: "chats/live-dm", Day: "2026-08-15", N: 1, Who: entry.WhoSelf, Quote: "Project Cedar uses Postgres for state."}},
	}
	st.S.Entries[delID] = &entry.Entry{
		ID: delID, Facet: entry.World, Grain: entry.Action, Text: "Deleted legacy claim text.",
		First: "2025-01-10", Last: "2025-01-10", Status: entry.Candidate, Deleted: true,
		Evidence: []entry.Evidence{{Source: entry.SrcChat, Ref: "chats/pipe-dm", Day: "2025-01-10", N: 2, Era: entry.EraHistory}},
	}
	st.S.Entries[rejID] = &entry.Entry{
		ID: rejID, Facet: entry.World, Grain: entry.Action, Text: "Rejected legacy claim text.",
		First: "2025-01-10", Last: "2025-01-10", Status: entry.Candidate,
		Verdicts: []entry.Verdict{{Mark: "wrong", At: "2026-01-01T00:00:00Z", By: "user"}},
		Evidence: []entry.Evidence{{Source: entry.SrcChat, Ref: "chats/pipe-dm", Day: "2025-01-10", N: 3, Era: entry.EraHistory}},
	}
	st.S.Entries[editID] = &entry.Entry{
		ID: editID, Facet: entry.World, Grain: entry.Action, Text: "User edited legacy claim text.",
		User:  &entry.UserEdit{Text: "User customized wording.", At: "2026-02-01T00:00:00Z"},
		First: "2025-01-10", Last: "2025-01-10", Status: entry.Candidate,
		Evidence: []entry.Evidence{{Source: entry.SrcChat, Ref: "chats/pipe-dm", Day: "2025-01-10", N: 4, Era: entry.EraHistory}},
	}
	st.Unlock()

	cfg := curate.Defaults()
	cfg.Language = "en"
	cfg.HistoryLane.Enabled = true
	cfg.HistoryLane.Mode = curate.HistoryModePilot
	cfg.HistoryLane.PilotMonths = []string{"2025-01", "2025-02"}
	cfg.HistoryLane.HistoryHorizon = "2026-03-01"
	cfg.HistoryLane.MaxBytesPerNight = 0
	cfg.HistoryLane.MaxDaysPerNight = 0

	a := newApp()
	a.c = &curate.Curator{Src: fx, St: st, Cfg: cfg, Loc: time.UTC, Now: func() time.Time { return pinned }}
	a.openLedger(st.Dir)
	t.Cleanup(a.Close)

	hs, err := history.Open(st.Dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range []history.QueueItem{
		{Chat: "pipe-dm", Day: "2025-01-10", Fingerprint: "fp-pipe-jan", Era: history.EraHistory, Source: "synth-im", Batch: "pipe-test", EnqueuedAt: "2026-12-01T00:00:00Z", Kind: history.QueueKindEnqueued},
		{Chat: "pipe-dm", Day: "2025-02-05", Fingerprint: "fp-pipe-feb", Era: history.EraHistory, Source: "synth-im", Batch: "pipe-test", EnqueuedAt: "2026-12-01T00:01:00Z", Kind: history.QueueKindEnqueued},
		{Chat: "pipe-halluc-dm", Day: "2025-02-06", Fingerprint: "fp-pipe-halluc", Era: history.EraHistory, Source: "synth-im", Batch: "pipe-test", EnqueuedAt: "2026-12-01T00:02:00Z", Kind: history.QueueKindEnqueued},
	} {
		if _, err := hs.TypedQueue().EnqueueIfNew(it); err != nil {
			t.Fatal(err)
		}
	}

	var calls atomic.Int32
	caller := &pipelineTestCaller{fn: func(_ context.Context, req history.ContractRequest) (string, error) {
		calls.Add(1)
		if req.Chat == "pipe-halluc-dm" {
			// Single-day unit with a genuinely fabricated quote to verify verify.Window rejects it.
			return `{
			  "summary": [],
			  "facts": [
			    {
			      "claim": "Hallucinated region harbor-moon.",
			      "about": "projects/proj-cedar",
			      "when": "2025-02-06",
			      "kind": "status",
			      "moment": "kb_lookup",
			      "impact": "report hallucinated region",
			      "impact_object": "Project Cedar",
			      "domain": "work",
			      "confidence": "high",
			      "evidence": [{"n": 1, "quote": "never existed in transcript", "speaker": "我"}]
			    }
			  ],
			  "mentions": [],
			  "assertions": [],
			  "observations": []
			}`, nil
		}
		// Composite lines: 1..4 from 2025-01-10, line 5 from 2025-02-05 (origN=1).
		return `{
		  "summary": [],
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
		      "evidence": [{"n": 1, "quote": "Project Cedar uses Postgres for state.", "speaker": "我"}]
		    },
		    {
		      "claim": "Deleted legacy claim text.",
		      "about": "projects/proj-cedar",
		      "when": "2025-01-10",
		      "kind": "status",
		      "moment": "kb_lookup",
		      "impact": "report legacy status",
		      "impact_object": "Project Cedar",
		      "domain": "work",
		      "confidence": "high",
		      "evidence": [{"n": 2, "quote": "Deleted legacy claim text.", "speaker": "我"}]
		    },
		    {
		      "claim": "Rejected legacy claim text.",
		      "about": "projects/proj-cedar",
		      "when": "2025-01-10",
		      "kind": "status",
		      "moment": "kb_lookup",
		      "impact": "report rejected legacy status",
		      "impact_object": "Project Cedar",
		      "domain": "work",
		      "confidence": "high",
		      "evidence": [{"n": 3, "quote": "Rejected legacy claim text.", "speaker": "我"}]
		    },
		    {
		      "claim": "User edited legacy claim text.",
		      "about": "projects/proj-cedar",
		      "when": "2025-01-10",
		      "kind": "status",
		      "moment": "kb_lookup",
		      "impact": "report edited legacy status",
		      "impact_object": "Project Cedar",
		      "domain": "work",
		      "confidence": "high",
		      "evidence": [{"n": 4, "quote": "User edited legacy claim text.", "speaker": "我"}]
		    },
		    {
		      "claim": "Project Cedar runs in harbor-west.",
		      "about": "projects/proj-cedar",
		      "when": "2025-02-05",
		      "kind": "status",
		      "moment": "kb_lookup",
		      "impact": "report Project Cedar deployment region",
		      "impact_object": "Project Cedar",
		      "domain": "work",
		      "confidence": "high",
		      "evidence": [{"n": 5, "quote": "Project Cedar runs in harbor-west.", "speaker": "我"}]
		    }
		  ],
		  "mentions": [],
		  "assertions": [],
		  "observations": []
		}`, nil
	}}
	a.histSeams = &historyRunSeams{
		Caller:       caller,
		Now:          func() time.Time { return pinned },
		MemorySample: func() int64 { return 12 },
	}

	rep, err := a.RunHistoryExecute(t.Context())
	if err != nil {
		t.Fatalf("RunHistoryExecute: %v", err)
	}
	// 2 days of pipe-dm packed into 1 composite call + 1 call for pipe-halluc-dm = 2 calls total.
	if calls.Load() != 2 || rep.ModelCalls != 2 {
		t.Fatalf("model calls = %d/%d, want 2 (1 composite + 1 single-day halluc check)", calls.Load(), rep.ModelCalls)
	}
	if rep.Processed != 3 || rep.Acked != 3 {
		t.Fatalf("processed/acked = %d/%d, want 3/3 (report=%+v)", rep.Processed, rep.Acked, rep)
	}

	st.Lock()
	defer st.Unlock()
	// 1. Fresh day-2 entry ingested via Curator.Observe with Candidate, Count=0, Era=history, Day=2025-02-05, OrigN=1.
	febID := curate.EntryID(entry.World, entry.Action, "Project Cedar runs in harbor-west.", "")
	febEnt := st.S.Entries[febID]
	if febEnt == nil {
		t.Fatalf("fresh day-2 entry %s missing from state", febID)
	}
	if febEnt.Status != entry.Candidate || febEnt.Count != 0 || febEnt.First != "2025-02-05" || febEnt.Last != "2025-02-05" {
		t.Errorf("fresh history entry invariants violated: status=%q count=%d first=%q last=%q",
			febEnt.Status, febEnt.Count, febEnt.First, febEnt.Last)
	}
	febEv := st.S.EntryEvidence(febEnt)
	if len(febEv) != 1 || febEv[0].Era != entry.EraHistory || febEv[0].Day != "2025-02-05" || febEv[0].N != 1 {
		t.Errorf("fresh history evidence not mapped cleanly: %+v", febEv)
	}

	// 2. Existing live entry merged history evidence without bumping Count or clobbering newer Last!
	liveEnt := st.S.Entries[liveID]
	if liveEnt == nil || liveEnt.Count != 2 || liveEnt.Status != entry.Stable || liveEnt.Last != "2026-08-15" || liveEnt.First != "2025-01-10" {
		t.Errorf("live entry invariants damaged: count=%d status=%q first=%q last=%q",
			liveEnt.Count, liveEnt.Status, liveEnt.First, liveEnt.Last)
	}

	// 3. Deleted, rejected, user-edited entries NEVER resurrected or overwritten
	//    (neither at their original IDs nor duplicated under any other ID in state).
	if e := st.S.Entries[delID]; e == nil || !e.Deleted {
		t.Errorf("deleted entry resurrected: %+v", e)
	}
	if e := st.S.Entries[rejID]; e == nil || e.Live() {
		t.Errorf("rejected entry resurrected: %+v", e)
	}
	if e := st.S.Entries[editID]; e == nil || e.User == nil || e.User.Text != "User customized wording." {
		t.Errorf("user-edited entry overwritten: %+v", e)
	}
	// H12: full-store scan ensures no protected entry was duplicated under another ID.
	if len(st.S.Entries) != 5 {
		t.Errorf("H12 violation: expected exactly 5 entries in store (live+del+rej+edit+feb), got %d", len(st.S.Entries))
	}
	for id, e := range st.S.Entries {
		if id != delID && strings.Contains(e.Text, "Deleted legacy claim") {
			t.Errorf("H12 violation: deleted claim resurrected under alternate id %s", id)
		}
		if id != rejID && strings.Contains(e.Text, "Rejected legacy claim") {
			t.Errorf("H12 violation: rejected claim resurrected under alternate id %s", id)
		}
		if id != editID && strings.Contains(e.Text, "User edited legacy claim") {
			t.Errorf("H12 violation: user-edited claim duplicated under alternate id %s", id)
		}
	}

	// 4. Fabricated quote was rejected by verify.Window (never reached state).
	hallucID := curate.EntryID(entry.World, entry.Action, "Hallucinated region harbor-moon.", "")
	if st.S.Entries[hallucID] != nil {
		t.Errorf("fabricated quote was not rejected by verify.Window")
	}
}

func TestCurateHistoryDailyPipelineReusesDailyParts(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	c := &curate.Curator{St: st, Cfg: curate.Defaults()}
	pipe := c.HistoryDailyPipeline()
	if pipe == nil {
		t.Fatal("HistoryDailyPipeline returned nil")
	}
	// Construct an oversized single day (~16K tokens > dailyBatchTokens=12000) to verify dailyParts chunking.
	lines := make([]history.KBMessage, 0, 40)
	longBody := strings.Repeat("detailed technical review notes for chunking ", 40)
	for i := 1; i <= 40; i++ {
		lines = append(lines, history.KBMessage{N: i, Text: "09:00 我: " + longBody})
	}
	parsed := history.ParseKBMessages(lines)
	chunks := pipe.ChunkLines(parsed)
	if len(chunks) < 2 {
		t.Fatalf("expected dailyParts to split >12K-token day into >=2 chunks, got %d", len(chunks))
	}
	// Verify every line is covered by at least one chunk and adjacent chunks overlap.
	seen := map[int]bool{}
	for _, ch := range chunks {
		for n := range ch.Shown {
			seen[n] = true
		}
	}
	if len(seen) != len(lines) {
		t.Fatalf("chunks covered %d/%d lines", len(seen), len(lines))
	}
	overlap := 0
	for n := range chunks[0].Shown {
		if chunks[1].Shown[n] {
			overlap++
		}
	}
	if overlap == 0 {
		t.Errorf("expected dailyParts overlap between adjacent chunks, got 0")
	}
	_ = json.Marshal
}

// TestRunHistoryExecuteBisectsOnVerifyWindowFailureAndReplaysArchive exercises
// bounded date-bisect retry triggered by a real verify.Window citation failure
// (NeedsBisect) on a multi-day pack, then verifies zero-model history-replay
// compatibility against the resulting per-day monthly archives.
func TestRunHistoryExecuteBisectsOnVerifyWindowFailureAndReplaysArchive(t *testing.T) {
	root := t.TempDir()
	writeFile := func(rel, body string) {
		t.Helper()
		full := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeFile("owner.json", `{"name":"Orion"}`)
	writeFile("projects/proj-oak/meta.json", `{"id":"proj-oak","name":"Project Oak"}`)
	writeFile("chats/bisect-dm/meta.json", `{
		"id":"bisect-dm",
		"source":"synth-im",
		"kind":"dm",
		"name":"Synthetic Bisect DM",
		"projects":["proj-oak"],
		"messages":2,
		"last_at":"2025-03-12T10:00:00Z"
	}`)
	writeFile("chats/bisect-dm/messages/2025-03-10.md", "- 09:00 我: Project Oak uses SQLite.\n")
	writeFile("chats/bisect-dm/messages/2025-03-12.md", "- 10:00 我: Project Oak deploys to harbor-north.\n")

	fx, err := kbsrc.LoadFixture(root)
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	pinned := time.Date(2026, 12, 5, 2, 0, 0, 0, time.UTC)

	cfg := curate.Defaults()
	cfg.Language = "en"
	cfg.HistoryLane.Enabled = true
	cfg.HistoryLane.Mode = curate.HistoryModePilot
	cfg.HistoryLane.PilotMonths = []string{"2025-03"}
	cfg.HistoryLane.HistoryHorizon = "2026-03-01"
	cfg.HistoryLane.MaxBytesPerNight = 0
	cfg.HistoryLane.MaxDaysPerNight = 0

	a := newApp()
	a.c = &curate.Curator{Src: fx, St: st, Cfg: cfg, Loc: time.UTC, Now: func() time.Time { return pinned }}
	a.openLedger(st.Dir)
	t.Cleanup(a.Close)

	hs, err := history.Open(st.Dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range []history.QueueItem{
		{Chat: "bisect-dm", Day: "2025-03-10", Fingerprint: "fp-bd-1", Era: history.EraHistory, Source: "synth-im", Batch: "bd", EnqueuedAt: "2026-12-01T00:00:00Z", Kind: history.QueueKindEnqueued},
		{Chat: "bisect-dm", Day: "2025-03-12", Fingerprint: "fp-bd-2", Era: history.EraHistory, Source: "synth-im", Batch: "bd", EnqueuedAt: "2026-12-01T00:01:00Z", Kind: history.QueueKindEnqueued},
	} {
		if _, err := hs.TypedQueue().EnqueueIfNew(it); err != nil {
			t.Fatal(err)
		}
	}

	var calls atomic.Int32
	caller := &pipelineTestCaller{fn: func(_ context.Context, req history.ContractRequest) (string, error) {
		calls.Add(1)
		// Composite 2-day request: return a bogus out-of-range anchor n=99 so verify.Window
		// rejects with ANCHOR_NOT_FOUND and triggers NeedsBisect -> splits into 2 single-day calls.
		if strings.Contains(req.UserJSON, "2025-03-10..2025-03-12") {
			return `{
			  "summary": [],
			  "facts": [{
			    "claim": "Project Oak uses SQLite.",
			    "about": "projects/proj-oak",
			    "when": "2025-03-10",
			    "kind": "decision",
			    "moment": "kb_lookup",
			    "impact": "report Project Oak storage engine",
			    "impact_object": "Project Oak",
			    "domain": "work",
			    "confidence": "high",
			    "evidence": [{"n": 99, "quote": "Project Oak uses SQLite.", "speaker": "我"}]
			  }],
			  "mentions": [],
			  "assertions": [],
			  "observations": []
			}`, nil
		}
		if strings.Contains(req.UserJSON, "2025-03-10") {
			return `{
			  "summary": [],
			  "facts": [{
			    "claim": "Project Oak uses SQLite.",
			    "about": "projects/proj-oak",
			    "when": "2025-03-10",
			    "kind": "decision",
			    "moment": "kb_lookup",
			    "impact": "report Project Oak storage engine",
			    "impact_object": "Project Oak",
			    "domain": "work",
			    "confidence": "high",
			    "evidence": [{"n": 1, "quote": "Project Oak uses SQLite.", "speaker": "我"}]
			  }],
			  "mentions": [],
			  "assertions": [],
			  "observations": []
			}`, nil
		}
		return `{
		  "summary": [],
		  "facts": [{
		    "claim": "Project Oak deploys to harbor-north.",
		    "about": "projects/proj-oak",
		    "when": "2025-03-12",
		    "kind": "status",
		    "moment": "kb_lookup",
		    "impact": "report Project Oak deployment region",
		    "impact_object": "Project Oak",
		    "domain": "work",
		    "confidence": "high",
		    "evidence": [{"n": 1, "quote": "Project Oak deploys to harbor-north.", "speaker": "我"}]
		  }],
		  "mentions": [],
		  "assertions": [],
		  "observations": []
		}`, nil
	}}
	a.histSeams = &historyRunSeams{
		Caller:       caller,
		Now:          func() time.Time { return pinned },
		MemorySample: func() int64 { return 12 },
	}

	rep, err := a.RunHistoryExecute(t.Context())
	if err != nil {
		t.Fatalf("RunHistoryExecute bisect verify: %v", err)
	}
	// 1 composite call (NeedsBisect) + 2 single-day retries = 3 calls, 2 processed, 2 entries!
	if calls.Load() != 3 || rep.ModelCalls != 3 {
		t.Fatalf("model calls = %d/%d, want 3 (1 composite + 2 bisected single days)", calls.Load(), rep.ModelCalls)
	}
	if rep.Processed != 2 || rep.Acked != 2 || rep.EntriesProduced != 2 {
		t.Fatalf("report wrong: %+v", rep)
	}

	// H12: verify exact canonical IDs, Evidence (Day, OrigN, Era=history), Claims,
	// and zero-model history-replay idempotence (Added=0, Merged=0, SkippedUnchanged=2).
	oakSQLiteID := curate.EntryID(entry.World, entry.Action, "Project Oak uses SQLite.", "")
	oakNorthID := curate.EntryID(entry.World, entry.Action, "Project Oak deploys to harbor-north.", "")
	st.Lock()
	for _, tc := range []struct {
		id, day string
	}{
		{oakSQLiteID, "2025-03-10"},
		{oakNorthID, "2025-03-12"},
	} {
		ent := st.S.Entries[tc.id]
		if ent == nil {
			st.Unlock()
			t.Fatalf("H12 violation: expected canonical entry %s in state", tc.id)
		}
		ev := st.S.EntryEvidence(ent)
		if len(ev) != 1 || ev[0].Day != tc.day || ev[0].N != 1 || ev[0].Era != entry.EraHistory {
			st.Unlock()
			t.Fatalf("H12 violation: entry %s evidence = %+v, want (day=%s, n=1, era=history)", tc.id, ev, tc.day)
		}
		if ent.Claims == nil {
			st.Unlock()
			t.Fatalf("P1-7/H12 violation: entry %s Claims is nil, want initialized readable Claims", tc.id)
		}
		if ok, reason := ent.Claims.ReadableFor(ev); !ok {
			st.Unlock()
			t.Fatalf("H12 violation: entry %s Claims unreadable: %s", tc.id, reason)
		}
	}
	st.Unlock()

	rr, err := runHistoryReplay(st.Dir, "2025-03", "2026-12-05", true)
	if err != nil {
		t.Fatalf("runHistoryReplay: %v", err)
	}
	if rr.Report == nil || rr.Report.ModelCalls != 0 || rr.Report.Projections != 2 || rr.Report.Entries != 2 {
		t.Fatalf("history-replay report = %+v, want 0 model calls / 2 projections / 2 entries", rr.Report)
	}
	if rr.Added != 0 || rr.Merged != 0 || rr.SkippedUnchanged != 2 {
		t.Fatalf("H12 violation: history-replay dry-run added=%d merged=%d skipped_unchanged=%d, want 0/0/2",
			rr.Added, rr.Merged, rr.SkippedUnchanged)
	}
}

func TestH11_SpacePropagationAndPerDayProvenancePackSplit(t *testing.T) {
	pinned := time.Date(2026, 12, 10, 2, 0, 0, 0, time.UTC)

	t.Run("health_space_propagates_to_verify_and_entry", func(t *testing.T) {
		kbDir := t.TempDir()
		stateDir := t.TempDir()
		writeFile := func(rel, content string) {
			t.Helper()
			full := filepath.Join(kbDir, rel)
			if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(full, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		writeFile("owner.json", `{"name":"Orion","aliases":["Ori"]}`)
		writeFile("projects/proj-clinic/meta.json", `{"id":"proj-clinic","name":"East Clinic"}`)
		writeFile("chats/health-dm/meta.json", `{
			"id":"health-dm",
			"source":"synth-im",
			"kind":"dm",
			"name":"Wellness Check",
			"space":"health",
			"projects":["proj-clinic"],
			"messages":1,
			"last_at":"2025-05-01T10:00:00Z"
		}`)
		writeFile("chats/health-dm/messages/2025-05-01.md", "- 10:00 我: East Clinic runs morning checkups every Monday.\n")

		fx, err := kbsrc.LoadFixture(kbDir)
		if err != nil {
			t.Fatal(err)
		}
		st, err := store.Open(stateDir)
		if err != nil {
			t.Fatal(err)
		}
		cfg := curate.Defaults()
		cfg.Language = "en"
		cfg.HistoryLane.Enabled = true
		cfg.HistoryLane.Mode = curate.HistoryModePilot
		cfg.HistoryLane.PilotMonths = []string{"2025-05"}
		cfg.HistoryLane.HistoryHorizon = "2026-03-01"

		a := newApp()
		a.c = &curate.Curator{Src: fx, St: st, Cfg: cfg, Loc: time.UTC, Now: func() time.Time { return pinned }}
		a.openLedger(st.Dir)
		t.Cleanup(a.Close)

		hs, err := history.Open(stateDir)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := hs.TypedQueue().EnqueueIfNew(history.QueueItem{
			Chat: "health-dm", Day: "2025-05-01", Fingerprint: "fp-health-1", Era: history.EraHistory, Source: "synth-im", Kind: history.QueueKindEnqueued,
		}); err != nil {
			t.Fatal(err)
		}

		a.histSeams = &historyRunSeams{
			Caller: &pipelineTestCaller{fn: func(_ context.Context, _ history.ContractRequest) (string, error) {
				return `{
				  "facts": [{
				    "claim": "East Clinic runs morning checkups every Monday.",
				    "about": "projects/proj-clinic",
				    "when": "2025-05-01",
				    "kind": "status",
				    "moment": "kb_lookup",
				    "impact": "remind about weekly checkup hours",
				    "impact_object": "East Clinic",
				    "domain": "life",
				    "confidence": "high",
				    "evidence": [{"n": 1, "quote": "East Clinic runs morning checkups every Monday.", "speaker": "我"}]
				  }],
				  "observations": []
				}`, nil
			}},
			Now:          func() time.Time { return pinned },
			MemorySample: func() int64 { return 12 },
		}

		rep, err := a.RunHistoryExecute(t.Context())
		if err != nil {
			t.Fatalf("RunHistoryExecute health space: %v", err)
		}
		if rep.Processed != 1 || rep.EntriesProduced != 1 {
			t.Fatalf("health space rep unexpected: %+v", rep)
		}
		wantID := curate.EntryID(entry.World, entry.Action, "East Clinic runs morning checkups every Monday.", "")
		st.Lock()
		ent := st.S.Entries[wantID]
		st.Unlock()
		if ent == nil {
			t.Fatalf("expected health entry %s in store", wantID)
		}
		if ent.OriginSpace != "health" {
			t.Fatalf("H11 violation: OriginSpace = %q, want %q", ent.OriginSpace, "health")
		}
		if !slices.Contains(ent.Cats(), entry.CatHealth) {
			t.Fatalf("H11 violation: health space entry Cats = %v, want %q", ent.Cats(), entry.CatHealth)
		}
		if ent.Resident(nil) {
			t.Fatalf("H11 violation: health space fact must not be allowed in resident exits")
		}
		arch, err := hs.RawArchive()
		if err != nil {
			t.Fatal(err)
		}
		var gotProvSpace string
		if err := arch.StreamMonth("2025-05", func(e history.RawEntry) error {
			if e.Provenance != nil {
				gotProvSpace = e.Provenance.Space
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if gotProvSpace != "health" {
			t.Fatalf("H11 violation: RawEntry.Provenance.Space = %q, want %q", gotProvSpace, "health")
		}
	})

	t.Run("unequal_session_class_days_split_into_separate_packs", func(t *testing.T) {
		kbDir := t.TempDir()
		stateDir := t.TempDir()
		writeFile := func(rel, content string) {
			t.Helper()
			full := filepath.Join(kbDir, rel)
			if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(full, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		writeFile("owner.json", `{"name":"Orion","aliases":["Ori"]}`)
		// Persona assistant chat (chats/persona-*): Day 1 is a pure scheduled cron day,
		// Day 2 is a normal direct human day -> archiveProvenance derives different SessionClass!
		writeFile("chats/persona-assist-mix/meta.json", `{
			"id":"persona-assist-mix",
			"source":"persona",
			"kind":"dm",
			"name":"Persona Assistant Mix",
			"messages":2,
			"last_at":"2025-06-02T10:00:00Z"
		}`)
		writeFile("chats/persona-assist-mix/messages/2025-06-01.md", "- 02:00 我: [scheduled] Run daily patrol and send the summary report to the user.\n")
		writeFile("chats/persona-assist-mix/messages/2025-06-02.md", "- 10:00 我: Please remember I prefer morning standups at 9am.\n")

		fx, err := kbsrc.LoadFixture(kbDir)
		if err != nil {
			t.Fatal(err)
		}
		st, err := store.Open(stateDir)
		if err != nil {
			t.Fatal(err)
		}
		cfg := curate.Defaults()
		cfg.Language = "en"
		cfg.HistoryLane.Enabled = true
		cfg.HistoryLane.Mode = curate.HistoryModeShadow
		cfg.HistoryLane.HistoryHorizon = "2026-03-01"

		a := newApp()
		a.c = &curate.Curator{Src: fx, St: st, Cfg: cfg, Loc: time.UTC, Now: func() time.Time { return pinned }}
		a.openLedger(st.Dir)
		t.Cleanup(a.Close)

		hs, err := history.Open(stateDir)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range []struct{ day, fp string }{
			{"2025-06-01", "fp-cron-1"},
			{"2025-06-02", "fp-human-2"},
		} {
			if _, err := hs.TypedQueue().EnqueueIfNew(history.QueueItem{
				Chat: "persona-assist-mix", Day: d.day, Fingerprint: d.fp, Era: history.EraHistory, Source: "persona", Kind: history.QueueKindEnqueued,
			}); err != nil {
				t.Fatal(err)
			}
		}

		var calls atomic.Int32
		a.histSeams = &historyRunSeams{
			Caller: &pipelineTestCaller{fn: func(_ context.Context, _ history.ContractRequest) (string, error) {
				calls.Add(1)
				return `{"facts":[],"observations":[]}`, nil
			}},
			Now:          func() time.Time { return pinned },
			MemorySample: func() int64 { return 12 },
		}

		rep, err := a.RunHistoryExecute(t.Context())
		if err != nil {
			t.Fatalf("RunHistoryExecute provenance split: %v", err)
		}
		if calls.Load() != 2 || rep.Shadow != 2 {
			t.Fatalf("H11 violation: expected 2 separate model calls when Day 1 (scheduled) and Day 2 (direct_human) have unequal provenance; calls=%d rep=%+v", calls.Load(), rep)
		}
		arch, err := hs.RawArchive()
		if err != nil {
			t.Fatal(err)
		}
		clsByDay := map[string]string{}
		if err := arch.StreamMonth("2025-06", func(e history.RawEntry) error {
			if e.Provenance != nil {
				clsByDay[e.Day] = e.Provenance.SessionClass
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if clsByDay["2025-06-01"] != "scheduled" || clsByDay["2025-06-02"] == "scheduled" {
			t.Fatalf("H11 violation: archived per-day SessionClass = %v, want 2025-06-01=scheduled and 2025-06-02!=scheduled", clsByDay)
		}
	})
}

func TestH12_H14_RealDailyPipelineCrossMonthPackReplayAndNonRealReconcile(t *testing.T) {
	pinned := time.Date(2026, 12, 10, 2, 0, 0, 0, time.UTC)
	kbDir := t.TempDir()
	stateDir := t.TempDir()
	writeFile := func(rel, content string) {
		t.Helper()
		full := filepath.Join(kbDir, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeFile("owner.json", `{"name":"Orion","aliases":["Ori"]}`)
	writeFile("projects/proj-birch/meta.json", `{"id":"proj-birch","name":"Project Birch"}`)
	writeFile("chats/xmonth-dm/meta.json", `{
		"id":"xmonth-dm",
		"source":"synth-im",
		"kind":"dm",
		"name":"Cross Month DM",
		"projects":["proj-birch"],
		"messages":3,
		"last_at":"2025-02-04T11:00:00Z"
	}`)
	writeFile("chats/xmonth-dm/messages/2025-01-25.md", "- 09:00 我: Project Birch uses Postgres for state.\n")
	writeFile("chats/xmonth-dm/messages/2025-01-30.md", "- 10:00 我: Routine check-in with no milestone changes today.\n")
	writeFile("chats/xmonth-dm/messages/2025-02-04.md", "- 11:00 我: Project Birch runs in harbor-east.\n")

	fx, err := kbsrc.LoadFixture(kbDir)
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	cfg := curate.Defaults()
	cfg.Language = "en"
	cfg.HistoryLane.Enabled = true
	cfg.HistoryLane.Mode = curate.HistoryModePilot
	cfg.HistoryLane.PilotMonths = []string{"2025-01", "2025-02"}
	cfg.HistoryLane.HistoryHorizon = "2026-03-01"

	a := newApp()
	a.c = &curate.Curator{Src: fx, St: st, Cfg: cfg, Loc: time.UTC, Now: func() time.Time { return pinned }}
	a.openLedger(st.Dir)
	t.Cleanup(a.Close)

	hs, err := history.Open(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range []struct{ day, fp string }{
		{"2025-01-25", "fp-xm-1"},
		{"2025-01-30", "fp-xm-2"},
		{"2025-02-04", "fp-xm-3"},
	} {
		if _, err := hs.TypedQueue().EnqueueIfNew(history.QueueItem{
			Chat: "xmonth-dm", Day: d.day, Fingerprint: d.fp, Era: history.EraHistory, Source: "synth-im", Kind: history.QueueKindEnqueued,
		}); err != nil {
			t.Fatal(err)
		}
	}

	var calls atomic.Int32
	a.histSeams = &historyRunSeams{
		Caller: &pipelineTestCaller{fn: func(_ context.Context, _ history.ContractRequest) (string, error) {
			calls.Add(1)
			// 2 real facts (one on 2025-01-25 line 1, one on 2025-02-04 line 3) +
			// 3 NonReal items (1 citing line 1 -> 2025-01-25, 2 citing line 3 -> 2025-02-04).
			return `{
			  "facts": [
			    {
			      "claim": "Project Birch uses Postgres for state.",
			      "about": "projects/proj-birch",
			      "when": "2025-01-25",
			      "kind": "decision",
			      "moment": "kb_lookup",
			      "impact": "report Project Birch database",
			      "impact_object": "Project Birch",
			      "domain": "work",
			      "confidence": "high",
			      "evidence": [{"n": 1, "quote": "Project Birch uses Postgres for state.", "speaker": "我"}]
			    },
			    {
			      "ctx": "hypothetical",
			      "claim": "Maybe Project Birch tries DynamoDB.",
			      "evidence": [{"n": 1, "quote": "Project Birch uses Postgres for state.", "speaker": "我"}]
			    },
			    {
			      "claim": "Project Birch runs in harbor-east.",
			      "about": "projects/proj-birch",
			      "when": "2025-02-04",
			      "kind": "status",
			      "moment": "kb_lookup",
			      "impact": "report Project Birch region",
			      "impact_object": "Project Birch",
			      "domain": "work",
			      "confidence": "high",
			      "evidence": [{"n": 3, "quote": "Project Birch runs in harbor-east.", "speaker": "我"}]
			    },
			    {
			      "ctx": "joke",
			      "claim": "Project Birch runs on Mars.",
			      "evidence": [{"n": 3, "quote": "Project Birch runs in harbor-east.", "speaker": "我"}]
			    },
			    {
			      "ctx": "fiction",
			      "claim": "Project Birch runs on Venus.",
			      "evidence": [{"n": 3, "quote": "Project Birch runs in harbor-east.", "speaker": "我"}]
			    }
			  ],
			  "observations": []
			}`, nil
		}},
		Now:          func() time.Time { return pinned },
		MemorySample: func() int64 { return 12 },
	}

	rep, err := a.RunHistoryExecute(t.Context())
	if err != nil {
		t.Fatalf("RunHistoryExecute cross-month: %v", err)
	}
	if calls.Load() != 1 || rep.Processed != 3 || rep.Acked != 3 || rep.EntriesProduced != 2 {
		t.Fatalf("cross-month real daily pipeline rep unexpected: calls=%d rep=%+v", calls.Load(), rep)
	}

	// H14: verify per-day NonRealFiltered recorded in extract-done.jsonl reconciles (1, 0, 2).
	nonRealByDay := map[string]int{}
	if err := hs.ExtractDoneLog().Stream(func(line []byte) error {
		var rec history.ExtractDoneRecord
		if err := json.Unmarshal(line, &rec); err != nil {
			return err
		}
		nonRealByDay[rec.Day] = rec.NonRealFiltered
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if nonRealByDay["2025-01-25"] != 1 || nonRealByDay["2025-01-30"] != 0 || nonRealByDay["2025-02-04"] != 2 {
		t.Fatalf("H14 violation: per-day NonRealFiltered = %v, want {2025-01-25:1, 2025-01-30:0, 2025-02-04:2}", nonRealByDay)
	}

	// H12: verify zero-model history-replay on BOTH months restores exact canonical IDs,
	// Evidence (day, origN=1, Era=history), and reports Added=0 / Merged=0 (idempotent).
	janRep, err := runHistoryReplay(st.Dir, "2025-01", "2026-12-10", true)
	if err != nil {
		t.Fatalf("replay 2025-01: %v", err)
	}
	febRep, err := runHistoryReplay(st.Dir, "2025-02", "2026-12-10", true)
	if err != nil {
		t.Fatalf("replay 2025-02: %v", err)
	}
	if janRep.Report.ModelCalls != 0 || janRep.Report.Entries != 1 || janRep.Added != 0 || janRep.Merged != 0 || janRep.SkippedUnchanged != 1 {
		t.Fatalf("H12 violation 2025-01 replay: %+v", janRep)
	}
	if febRep.Report.ModelCalls != 0 || febRep.Report.Entries != 1 || febRep.Added != 0 || febRep.Merged != 0 || febRep.SkippedUnchanged != 1 {
		t.Fatalf("H12 violation 2025-02 replay: %+v", febRep)
	}
}

func TestH03_H04_H05_ShadowToPilotReplayCrossDayPrivacyAndIdempotentCLI(t *testing.T) {
	pinned := time.Date(2026, 12, 10, 2, 0, 0, 0, time.UTC)
	kbDir := t.TempDir()
	stateDir := t.TempDir()

	writeFile := func(rel, content string) {
		t.Helper()
		full := filepath.Join(kbDir, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeFile("owner.json", `{"name":"Orion","aliases":["Ori"]}`)
	writeFile("projects/proj-cedar/meta.json", `{"id":"proj-cedar","name":"Project Cedar"}`)
	writeFile("chats/rework-dm/meta.json", `{
		"id":"rework-dm",
		"source":"synth-im",
		"kind":"dm",
		"name":"Rework DM",
		"projects":["proj-cedar"],
		"messages":2,
		"last_at":"2025-04-02T11:00:00Z"
	}`)
	day1Text := "- 10:00 我: Project Cedar uses Postgres for state and secret-cobalt-token.\n"
	day2Text := "- 11:00 我: Project Cedar deploys to harbor-west every Friday.\n"
	writeFile("chats/rework-dm/messages/2025-04-01.md", day1Text)
	writeFile("chats/rework-dm/messages/2025-04-02.md", day2Text)

	fx, err := kbsrc.LoadFixture(kbDir)
	if err != nil {
		t.Fatal(err)
	}
	kbr := history.NewKBSourceAdapter(fx)
	kbDay1, err := kbr.ReadDay(t.Context(), "rework-dm", "2025-04-01")
	if err != nil {
		t.Fatal(err)
	}
	kbDay2, err := kbr.ReadDay(t.Context(), "rework-dm", "2025-04-02")
	if err != nil {
		t.Fatal(err)
	}
	fp1 := history.FingerprintDay("rework-dm", "2025-04-01", history.CanonicalDayLines(kbDay1.Messages), time.Time{}).Fingerprint
	fp2 := history.FingerprintDay("rework-dm", "2025-04-02", history.CanonicalDayLines(kbDay2.Messages), time.Time{}).Fingerprint

	st, err := store.Open(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	cfg := curate.Defaults()
	cfg.Language = "en"
	cfg.PrivateKeywords = []string{"unrelated-guard-word"}
	cfg.HistoryLane.Enabled = true
	cfg.HistoryLane.Mode = curate.HistoryModeShadow
	cfg.HistoryLane.PilotMonths = []string{"2025-04"}
	cfg.HistoryLane.HistoryHorizon = "2026-03-01"
	cfg.HistoryLane.MaxBytesPerNight = 0
	cfg.HistoryLane.MaxDaysPerNight = 0

	cfgBytes, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(stateDir, "config.json")
	if err := os.WriteFile(cfgPath, cfgBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	a := newApp()
	a.c = &curate.Curator{Src: fx, St: st, Cfg: cfg, Loc: time.UTC, Now: func() time.Time { return pinned }}
	a.openLedger(st.Dir)

	hs, err := history.Open(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range []history.QueueItem{
		{Chat: "rework-dm", Day: "2025-04-01", Fingerprint: fp1, Era: history.EraHistory, Source: "synth-im", Kind: history.QueueKindEnqueued},
		{Chat: "rework-dm", Day: "2025-04-02", Fingerprint: fp2, Era: history.EraHistory, Source: "synth-im", Kind: history.QueueKindEnqueued},
	} {
		if _, err := hs.TypedQueue().EnqueueIfNew(it); err != nil {
			t.Fatal(err)
		}
	}

	// Phase 1 (Shadow): 2-day composite returns 1 cross-day fact referencing BOTH Day 1 (n=1)
	// and Day 2 (n=2) -> single composite call (1 model call), archived with PipelineVersion,
	// VerifiedEntries, SourceDays=["2025-04-01","2025-04-02"], SourceLineWho, and VerifiedQuotes.
	// Also test H03 rejection persistence on a separate single day (2025-04-05) whose raw answer
	// contains 1 valid fact + 1 rejected fabricated fact.
	day5Text := "- 12:00 我: Project Cedar uses Redis for cache.\n"
	writeFile("chats/rework-dm/messages/2025-04-05.md", day5Text)
	fx, err = kbsrc.LoadFixture(kbDir)
	if err != nil {
		t.Fatal(err)
	}
	a.c.Src = fx
	kbr = history.NewKBSourceAdapter(fx)
	kbDay5, err := kbr.ReadDay(t.Context(), "rework-dm", "2025-04-05")
	if err != nil {
		t.Fatal(err)
	}
	fp5 := history.FingerprintDay("rework-dm", "2025-04-05", history.CanonicalDayLines(kbDay5.Messages), time.Time{}).Fingerprint
	// Enqueue 2025-04-05 on a second chat so it runs as a single-day unit where a rejected item stays archived in raw text.
	writeFile("chats/rework-dm2/meta.json", `{
		"id":"rework-dm2",
		"source":"synth-im",
		"kind":"dm",
		"name":"Rework DM 2",
		"projects":["proj-cedar"],
		"messages":1,
		"last_at":"2025-04-05T12:00:00Z"
	}`)
	writeFile("chats/rework-dm2/messages/2025-04-05.md", day5Text)
	fx, err = kbsrc.LoadFixture(kbDir)
	if err != nil {
		t.Fatal(err)
	}
	a.c.Src = fx
	kbr = history.NewKBSourceAdapter(fx)
	kbDay5, err = kbr.ReadDay(t.Context(), "rework-dm2", "2025-04-05")
	if err != nil {
		t.Fatal(err)
	}
	fp5 = history.FingerprintDay("rework-dm2", "2025-04-05", history.CanonicalDayLines(kbDay5.Messages), time.Time{}).Fingerprint
	if _, err := hs.TypedQueue().EnqueueIfNew(history.QueueItem{
		Chat: "rework-dm2", Day: "2025-04-05", Fingerprint: fp5, Era: history.EraHistory, Source: "synth-im", Kind: history.QueueKindEnqueued,
	}); err != nil {
		t.Fatal(err)
	}

	var shadowCalls atomic.Int32
	a.histSeams = &historyRunSeams{
		Caller: &pipelineTestCaller{fn: func(_ context.Context, req history.ContractRequest) (string, error) {
			shadowCalls.Add(1)
			if req.Chat == "rework-dm2" {
				// 1 valid fact + 1 rejected fabricated-quote fact in the raw model output!
				return `{
				  "facts": [
				    {
				      "claim": "Project Cedar uses Redis for cache.",
				      "about": "projects/proj-cedar",
				      "when": "2025-04-05",
				      "kind": "decision",
				      "moment": "kb_lookup",
				      "impact": "report Project Cedar cache choice",
				      "impact_object": "Project Cedar",
				      "domain": "work",
				      "confidence": "high",
				      "evidence": [{"n": 1, "quote": "Project Cedar uses Redis for cache.", "speaker": "我"}]
				    },
				    {
				      "claim": "Fabricated ungrounded claim should never be re-admitted on replay.",
				      "about": "projects/proj-cedar",
				      "when": "2025-04-05",
				      "kind": "status",
				      "moment": "kb_lookup",
				      "impact": "report fabricated status",
				      "impact_object": "Project Cedar",
				      "domain": "work",
				      "confidence": "high",
				      "evidence": [{"n": 1, "quote": "completely invented quote not in transcript", "speaker": "我"}]
				    }
				  ],
				  "observations": []
				}`, nil
			}
			return `{
			  "facts": [
			    {
			      "claim": "Project Cedar deploys to harbor-west and uses Postgres.",
			      "about": "projects/proj-cedar",
			      "when": "2025-04-02",
			      "kind": "status",
			      "moment": "kb_lookup",
			      "impact": "report Project Cedar deployment and storage",
			      "impact_object": "Project Cedar",
			      "domain": "work",
			      "confidence": "high",
			      "evidence": [
			        {"n": 1, "quote": "Project Cedar uses Postgres for state", "speaker": "我"},
			        {"n": 2, "quote": "Project Cedar deploys to harbor-west", "speaker": "我"}
			      ]
			    }
			  ],
			  "observations": []
			}`, nil
		}},
		Now:          func() time.Time { return pinned },
		MemorySample: func() int64 { return 12 },
	}
	shadowRep, err := a.RunHistoryExecute(t.Context())
	if err != nil {
		t.Fatalf("shadow RunHistoryExecute: %v", err)
	}
	if shadowCalls.Load() != 2 || shadowRep.Shadow != 3 || shadowRep.DoneMarked != 3 || shadowRep.Archived != 3 {
		t.Fatalf("shadow rep unexpected: calls=%d rep=%+v", shadowCalls.Load(), shadowRep)
	}

	// Re-enqueue all 3 days and switch to Pilot mode: replay MUST cost 0 model calls,
	// restore exact VerifiedEntries (with curate.EntryID and both cross-day evidence rows),
	// NEVER re-admit the rejected fabricated fact from rework-dm2, and preserve Candidate/Count=0/Era=history.
	for _, it := range []history.QueueItem{
		{Chat: "rework-dm", Day: "2025-04-01", Fingerprint: fp1, Era: history.EraHistory, Source: "synth-im", Kind: history.QueueKindEnqueued},
		{Chat: "rework-dm", Day: "2025-04-02", Fingerprint: fp2, Era: history.EraHistory, Source: "synth-im", Kind: history.QueueKindEnqueued},
		{Chat: "rework-dm2", Day: "2025-04-05", Fingerprint: fp5, Era: history.EraHistory, Source: "synth-im", Kind: history.QueueKindEnqueued},
	} {
		if _, err := hs.TypedQueue().EnqueueIfNew(it); err != nil {
			t.Fatal(err)
		}
	}
	a.c.Cfg.HistoryLane.Mode = curate.HistoryModePilot
	var pilotCalls atomic.Int32
	a.histSeams = &historyRunSeams{
		Caller: &pipelineTestCaller{fn: func(_ context.Context, _ history.ContractRequest) (string, error) {
			pilotCalls.Add(1)
			return "", os.ErrInvalid
		}},
		Now:          func() time.Time { return pinned.Add(time.Minute) },
		MemorySample: func() int64 { return 12 },
	}
	pilotRep, err := a.RunHistoryExecute(t.Context())
	if err != nil {
		t.Fatalf("pilot replay RunHistoryExecute: %v", err)
	}
	if pilotCalls.Load() != 0 || pilotRep.Replayed != 3 || pilotRep.Acked != 3 {
		t.Fatalf("pilot replay unexpected: calls=%d rep=%+v", pilotCalls.Load(), pilotRep)
	}

	wantID := curate.EntryID(entry.World, entry.Action, "Project Cedar deploys to harbor-west and uses Postgres.", "")
	wantRedisID := curate.EntryID(entry.World, entry.Action, "Project Cedar uses Redis for cache.", "")
	st.Lock()
	if len(st.S.Entries) != 2 {
		st.Unlock()
		t.Fatalf("H03 violation: expected exactly 2 verified entries (rejected fabricated item must NOT be re-admitted on replay), got %d", len(st.S.Entries))
	}
	if st.S.Entries[wantRedisID] == nil {
		st.Unlock()
		t.Fatalf("expected valid rework-dm2 entry %s missing", wantRedisID)
	}
	gotEnt := st.S.Entries[wantID]
	if gotEnt == nil {
		st.Unlock()
		t.Fatalf("H03/H04 violation: expected canonical entry %s after shadow->pilot replay; entries=%d", wantID, len(st.S.Entries))
	}
	gotEv := st.S.EntryEvidence(gotEnt)
	hasDay1, hasDay2 := false, false
	for _, ev := range gotEv {
		if ev.Era != entry.EraHistory {
			st.Unlock()
			t.Fatalf("expected Era=history on restored evidence row: %+v", ev)
		}
		if ev.Day == "2025-04-01" {
			hasDay1 = true
		}
		if ev.Day == "2025-04-02" {
			hasDay2 = true
		}
	}
	if !hasDay1 || !hasDay2 {
		st.Unlock()
		t.Fatalf("H05 violation: expected cross-day evidence rows from both 2025-04-01 and 2025-04-02 restored, got %+v", gotEv)
	}
	st.Unlock()
	a.Close()

	// H04: running history-replay -apply on the same month MUST be 100% idempotent
	// (0 added, 0 merged, NO duplicate h3- entry created!).
	cliRep, err := runHistoryReplayWithOptions(stateDir, "2025-04", historyReplayOptions{
		AsOf:       "2026-12-10",
		Apply:      true,
		ConfigPath: cfgPath,
		KBDir:      kbDir,
	})
	if err != nil {
		t.Fatalf("runHistoryReplayWithOptions -apply: %v", err)
	}
	if cliRep.Added != 0 || cliRep.Merged != 0 || cliRep.SkippedUnchanged != 2 {
		t.Fatalf("H04/P1-7 violation: history-replay -apply must be idempotent (no duplicate h3- writes); got added=%d merged=%d skipped_unchanged=%d (want 2) ids=%v",
			cliRep.Added, cliRep.Merged, cliRep.SkippedUnchanged, cliRep.EntryIDsAdded)
	}

	// H03 cross-day privacy: add PrivateKeyword matching ONLY Day 1 ("secret-cobalt-token"),
	// NOT Day 2. Both history-replay CLI AND executor replay of Day 2 MUST fail closed!
	cfgPriv := cfg
	cfgPriv.PrivateKeywords = []string{"secret-cobalt-token"}
	cfgPrivBytes, err := json.Marshal(cfgPriv)
	if err != nil {
		t.Fatal(err)
	}
	privCfgPath := filepath.Join(stateDir, "config-priv.json")
	if err := os.WriteFile(privCfgPath, cfgPrivBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	privCliRep, err := runHistoryReplayWithOptions(stateDir, "2025-04", historyReplayOptions{
		AsOf:       "2026-12-10",
		Apply:      false,
		ConfigPath: privCfgPath,
		KBDir:      kbDir,
	})
	if err != nil {
		t.Fatalf("privacy dry-run replay: %v", err)
	}
	if privCliRep.Added != 0 || privCliRep.Merged != 0 || privCliRep.SkippedPrivacy == 0 {
		t.Fatalf("H03 violation: history-replay failed to block Day 2 when contributing Day 1 matched new privacy keyword: %+v", privCliRep)
	}

	// Also verify executor replay of Day 2 fails closed with unsafe_archived_answer when Day 1 matches new privacy keyword!
	if _, err := hs.TypedQueue().EnqueueIfNew(history.QueueItem{
		Chat: "rework-dm", Day: "2025-04-02", Fingerprint: fp2, Era: history.EraHistory, Source: "synth-im", Kind: history.QueueKindEnqueued,
	}); err != nil {
		t.Fatal(err)
	}
	st2, err := store.Open(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	cfgPriv.HistoryLane.Mode = curate.HistoryModePilot
	a2 := newApp()
	a2.c = &curate.Curator{Src: fx, St: st2, Cfg: cfgPriv, Loc: time.UTC, Now: func() time.Time { return pinned.Add(2 * time.Minute) }}
	a2.openLedger(st2.Dir)
	t.Cleanup(a2.Close)
	a2.histSeams = &historyRunSeams{
		Caller: &pipelineTestCaller{fn: func(_ context.Context, _ history.ContractRequest) (string, error) {
			return "", os.ErrInvalid
		}},
		Now:          func() time.Time { return pinned.Add(2 * time.Minute) },
		MemorySample: func() int64 { return 12 },
	}
	privExecRep, err := a2.RunHistoryExecute(t.Context())
	if err != nil {
		t.Fatalf("privExec RunHistoryExecute: %v", err)
	}
	if privExecRep.SkippedUnsafeArchive != 1 {
		t.Fatalf("H03 violation: executor replay of Day 2 did not skip unsafe cross-day archive (SkippedUnsafeArchive=%d, rep=%+v)",
			privExecRep.SkippedUnsafeArchive, privExecRep)
	}
}

func TestH06_CommitHistoryUnitPreStageFailureLeavesZeroMutations(t *testing.T) {
	stateDir := t.TempDir()
	st, err := store.Open(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	cfg := curate.Defaults()
	cfg.Language = "en"
	cfg.HistoryLane.Enabled = true
	cfg.HistoryLane.Mode = curate.HistoryModePilot

	a := newApp()
	a.c = &curate.Curator{St: st, Cfg: cfg, Loc: time.UTC}
	a.openLedger(st.Dir)
	t.Cleanup(a.Close)

	eventsPath := filepath.Join(stateDir, "events.jsonl")
	beforeEvents := int64(0)
	if fi, serr := os.Stat(eventsPath); serr == nil {
		beforeEvents = fi.Size()
	}

	// Sabotage history/staged-entries.jsonl by making it a directory so StageHistoryEntries fails.
	stagePath := filepath.Join(stateDir, "history", "staged-entries.jsonl")
	if err := os.MkdirAll(stagePath, 0o755); err != nil {
		t.Fatal(err)
	}

	text := "Project Spruce deploys to harbor-south."
	id := curate.EntryID(entry.World, entry.Action, text, "")
	proj := &history.UnitProjection{
		Item:             history.QueueItem{Chat: "spruce-dm", Day: "2025-05-01", Fingerprint: "fp-spruce"},
		ViaDailyPipeline: true,
		Entries: []*entry.Entry{{
			ID:     id,
			Facet:  entry.World,
			Grain:  entry.Action,
			Text:   text,
			Status: entry.Candidate,
			Count:  0,
			First:  "2025-05-01",
			Last:   "2025-05-01",
			Evidence: []entry.Evidence{{
				Source:  entry.SrcChat,
				Ref:     "chats/spruce-dm",
				Day:     "2025-05-01",
				N:       1,
				Speaker: "Owner",
				Who:     entry.WhoSelf,
				Quote:   text,
				Era:     entry.EraHistory,
			}},
		}},
	}

	sink := &historyStateSink{a: a}
	err = sink.CommitHistoryUnit(t.Context(), proj, history.ModePilot)
	if err == nil {
		t.Fatalf("H06 violation: expected CommitHistoryUnit to fail when StageHistoryEntries fails")
	}

	st.Lock()
	entriesAfter := len(st.S.Entries)
	st.Unlock()
	if entriesAfter != 0 {
		t.Fatalf("H06 violation: st.S.Entries has %d entries after staging failure, want 0", entriesAfter)
	}
	afterEvents := int64(0)
	if fi, serr := os.Stat(eventsPath); serr == nil {
		afterEvents = fi.Size()
	}
	if afterEvents != beforeEvents {
		t.Fatalf("H06 violation: events.jsonl grew from %d to %d bytes after staging failure", beforeEvents, afterEvents)
	}
}

func TestP0_2_CrossDaySourceDriftBlocksPrivacyBypassOnReplayAndCLI(t *testing.T) {
	pinned := time.Date(2026, 12, 10, 2, 0, 0, 0, time.UTC)
	kbDir := t.TempDir()
	stateDir := t.TempDir()
	writeFile := func(rel, content string) {
		t.Helper()
		full := filepath.Join(kbDir, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeFile("owner.json", `{"name":"Orion","aliases":["Ori"]}`)
	writeFile("projects/proj-cedar/meta.json", `{"id":"proj-cedar","name":"Project Cedar"}`)
	writeFile("chats/drift-dm/meta.json", `{
		"id":"drift-dm",
		"source":"synth-im",
		"kind":"dm",
		"name":"Drift DM",
		"projects":["proj-cedar"],
		"messages":2,
		"last_at":"2025-08-02T11:00:00Z"
	}`)
	// Day A contains amber-codename; Day B is benign. The claim itself omits
	// amber-codename so blocking after Day A is edited proves SourceDayFingerprints
	// drift detection (not merely claim-text matching) catches the privacy bypass.
	writeFile("chats/drift-dm/messages/2025-08-01.md", "- 10:00 我: Project Cedar uses Postgres for state and amber-codename cluster.\n")
	writeFile("chats/drift-dm/messages/2025-08-02.md", "- 11:00 我: Project Cedar deploys to harbor-west.\n")

	fx, err := kbsrc.LoadFixture(kbDir)
	if err != nil {
		t.Fatal(err)
	}
	kbr := history.NewKBSourceAdapter(fx)
	kbDayA, err := kbr.ReadDay(t.Context(), "drift-dm", "2025-08-01")
	if err != nil {
		t.Fatal(err)
	}
	kbDayB, err := kbr.ReadDay(t.Context(), "drift-dm", "2025-08-02")
	if err != nil {
		t.Fatal(err)
	}
	fpA := history.FingerprintDay("drift-dm", "2025-08-01", history.CanonicalDayLines(kbDayA.Messages), time.Time{}).Fingerprint
	fpB := history.FingerprintDay("drift-dm", "2025-08-02", history.CanonicalDayLines(kbDayB.Messages), time.Time{}).Fingerprint

	st, err := store.Open(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	cfg := curate.Defaults()
	cfg.Language = "en"
	cfg.PrivateKeywords = []string{"unrelated-word"}
	cfg.HistoryLane.Enabled = true
	cfg.HistoryLane.Mode = curate.HistoryModeShadow
	cfg.HistoryLane.HistoryHorizon = "2026-03-01"

	a := newApp()
	a.c = &curate.Curator{Src: fx, St: st, Cfg: cfg, Loc: time.UTC, Now: func() time.Time { return pinned }}
	a.openLedger(st.Dir)

	hs, err := history.Open(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range []history.QueueItem{
		{Chat: "drift-dm", Day: "2025-08-01", Fingerprint: fpA, Era: history.EraHistory, Source: "synth-im", Kind: history.QueueKindEnqueued},
		{Chat: "drift-dm", Day: "2025-08-02", Fingerprint: fpB, Era: history.EraHistory, Source: "synth-im", Kind: history.QueueKindEnqueued},
	} {
		if _, err := hs.TypedQueue().EnqueueIfNew(it); err != nil {
			t.Fatal(err)
		}
	}

	// Shadow packs Day A + Day B and archives a cross-day fact referencing Day A's line into Day B's archive!
	a.histSeams = &historyRunSeams{
		Caller: &pipelineTestCaller{fn: func(_ context.Context, _ history.ContractRequest) (string, error) {
			return `{
			  "facts": [{
			    "claim": "Project Cedar deploys to harbor-west and uses Postgres.",
			    "about": "projects/proj-cedar",
			    "when": "2025-08-02",
			    "kind": "status",
			    "moment": "kb_lookup",
			    "impact": "report Project Cedar deployment and storage",
			    "impact_object": "Project Cedar",
			    "domain": "work",
			    "confidence": "high",
			    "evidence": [
			      {"n": 1, "quote": "Project Cedar uses Postgres for state", "speaker": "我"},
			      {"n": 2, "quote": "Project Cedar deploys to harbor-west", "speaker": "我"}
			    ]
			  }],
			  "observations": []
			}`, nil
		}},
		Now:          func() time.Time { return pinned },
		MemorySample: func() int64 { return 12 },
	}
	shadowRep, err := a.RunHistoryExecute(t.Context())
	if err != nil || shadowRep.Shadow != 2 || shadowRep.EntriesProduced != 1 {
		t.Fatalf("shadow run failed: err=%v rep=%+v", err, shadowRep)
	}
	// R3-P1-5: assert Day B's archived RawEntry carries complete SourceDays and SourceDayFingerprints.
	archCheck, err := hs.RawArchive()
	if err != nil {
		t.Fatal(err)
	}
	var dayBRaw history.RawEntry
	if err := archCheck.StreamMonth("2025-08", func(e history.RawEntry) error {
		if e.Day == "2025-08-02" {
			dayBRaw = e
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(dayBRaw.SourceDays) != 2 || dayBRaw.SourceDays[0] != "2025-08-01" || dayBRaw.SourceDays[1] != "2025-08-02" {
		t.Fatalf("R3-P1-5 violation: Day B archive SourceDays = %v, want [2025-08-01 2025-08-02]", dayBRaw.SourceDays)
	}
	if dayBRaw.SourceDayFingerprints["2025-08-01"] != fpA || dayBRaw.SourceDayFingerprints["2025-08-02"] != fpB {
		t.Fatalf("R3-P1-5 violation: Day B archive SourceDayFingerprints = %v, want A=%s B=%s", dayBRaw.SourceDayFingerprints, fpA, fpB)
	}
	a.Close()

	// Now EDIT Day A on disk to remove "amber-codename" AND add "amber-codename" to PrivateKeywords!
	writeFile("chats/drift-dm/messages/2025-08-01.md", "- 10:00 我: Project Cedar uses Postgres in neutral cluster.\n")
	fxEdited, err := kbsrc.LoadFixture(kbDir)
	if err != nil {
		t.Fatal(err)
	}

	// 1. CLI history-replay MUST fail closed (0 added/merged, SkippedPrivacy > 0) because Day A drifted!
	cfgPriv := cfg
	cfgPriv.PrivateKeywords = []string{"amber-codename"}
	cfgPrivPath := filepath.Join(stateDir, "config-p02-priv.json")
	b, _ := json.Marshal(cfgPriv)
	if err := os.WriteFile(cfgPrivPath, b, 0o600); err != nil {
		t.Fatal(err)
	}
	cliRep, err := runHistoryReplayWithOptions(stateDir, "2025-08", historyReplayOptions{
		AsOf:       "2026-12-10",
		Apply:      false,
		ConfigPath: cfgPrivPath,
		KBDir:      kbDir,
	})
	if err != nil {
		t.Fatalf("CLI replay after drift: %v", err)
	}
	if cliRep.Added != 0 || cliRep.Merged != 0 || cliRep.SkippedPrivacy == 0 {
		t.Fatalf("P0-2 violation: CLI replay leaked drifted cross-day archive after Day A edit: %+v", cliRep)
	}

	// 2. Runtime Pilot replay of Day B MUST fail closed with SkippedUnsafeArchive == 1 (0 entries committed)!
	st2, err := store.Open(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	cfgPriv.HistoryLane.Mode = curate.HistoryModePilot
	cfgPriv.HistoryLane.PilotMonths = []string{"2025-08"}
	a2 := newApp()
	a2.c = &curate.Curator{Src: fxEdited, St: st2, Cfg: cfgPriv, Loc: time.UTC, Now: func() time.Time { return pinned.Add(time.Minute) }}
	a2.openLedger(st2.Dir)
	t.Cleanup(a2.Close)
	a2.histSeams = &historyRunSeams{
		Caller: &pipelineTestCaller{fn: func(_ context.Context, _ history.ContractRequest) (string, error) {
			return "", os.ErrInvalid
		}},
		Now:          func() time.Time { return pinned.Add(time.Minute) },
		MemorySample: func() int64 { return 12 },
	}
	pilotRep, err := a2.RunHistoryExecute(t.Context())
	if err != nil {
		t.Fatalf("pilot replay after drift: %v", err)
	}
	if pilotRep.SkippedUnsafeArchive < 1 || pilotRep.Committed != 0 {
		t.Fatalf("P0-2 violation: Pilot replay did not block drifted Day B archive (SkippedUnsafeArchive=%d Committed=%d rep=%+v)",
			pilotRep.SkippedUnsafeArchive, pilotRep.Committed, pilotRep)
	}
	// R3-P1-5: explicitly assert Day B (2025-08-02) specifically was skipped as
	// unsafe_archived_answer (either in Outcomes or recorded durably in
	// privacy-skip.jsonl during scan-phase validation).
	dayBBlocked := false
	for _, oc := range pilotRep.Outcomes {
		if oc.Day == "2025-08-02" && oc.Status == "skipped" && oc.Reason == "unsafe_archived_answer" {
			dayBBlocked = true
		}
	}
	if !dayBBlocked {
		hs2 := history.OpenReadOnly(stateDir)
		ps := hs2.PrivacySkips()
		if err := ps.Load(); err != nil {
			t.Fatalf("load privacy skips: %v", err)
		}
		guard := history.PrivacyGuardID(cfgPriv.PrivateKeywords, cfgPriv.BlockSenders)
		rec, ok := ps.Match(history.QueueKey("drift-dm", "2025-08-02", fpB), guard)
		if !ok || rec.Reason != "unsafe_archived_answer" {
			t.Fatalf("R3-P1-5 violation: expected Day B (2025-08-02) specifically blocked as unsafe_archived_answer; outcomes=%+v skipFound=%v skipRec=%+v",
				pilotRep.Outcomes, ok, rec)
		}
	}
	st2.Lock()
	entryCount := len(st2.S.Entries)
	st2.Unlock()
	if entryCount != 0 {
		t.Fatalf("P0-2 violation: %d leaked entry(ies) written to state despite Day A drift + new privacy keyword", entryCount)
	}
}

func TestP0_3_CrossMonthShadowArchiveNeverLeaksOutsidePilotMonths(t *testing.T) {
	pinned := time.Date(2026, 12, 10, 2, 0, 0, 0, time.UTC)
	kbDir := t.TempDir()
	stateDir := t.TempDir()
	writeFile := func(rel, content string) {
		t.Helper()
		full := filepath.Join(kbDir, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeFile("owner.json", `{"name":"Orion","aliases":["Ori"]}`)
	writeFile("projects/proj-cedar/meta.json", `{"id":"proj-cedar","name":"Project Cedar"}`)
	writeFile("chats/pilot-scope-dm/meta.json", `{
		"id":"pilot-scope-dm",
		"source":"synth-im",
		"kind":"dm",
		"name":"Pilot Scope DM",
		"projects":["proj-cedar"],
		"messages":2,
		"last_at":"2025-02-01T11:00:00Z"
	}`)
	writeFile("chats/pilot-scope-dm/messages/2025-01-31.md", "- 10:00 我: Project Cedar uses Postgres in January.\n")
	writeFile("chats/pilot-scope-dm/messages/2025-02-01.md", "- 11:00 我: Project Cedar runs in harbor-west in February.\n")

	fx, err := kbsrc.LoadFixture(kbDir)
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	cfg := curate.Defaults()
	cfg.Language = "en"
	cfg.HistoryLane.Enabled = true
	cfg.HistoryLane.Mode = curate.HistoryModeShadow
	cfg.HistoryLane.HistoryHorizon = "2026-03-01"

	a := newApp()
	a.c = &curate.Curator{Src: fx, St: st, Cfg: cfg, Loc: time.UTC, Now: func() time.Time { return pinned }}
	a.openLedger(st.Dir)
	t.Cleanup(a.Close)

	hs, err := history.Open(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range []history.QueueItem{
		{Chat: "pilot-scope-dm", Day: "2025-01-31", Fingerprint: "fp-jan31", Era: history.EraHistory, Source: "synth-im", Kind: history.QueueKindEnqueued},
		{Chat: "pilot-scope-dm", Day: "2025-02-01", Fingerprint: "fp-feb01", Era: history.EraHistory, Source: "synth-im", Kind: history.QueueKindEnqueued},
	} {
		if _, err := hs.TypedQueue().EnqueueIfNew(it); err != nil {
			t.Fatal(err)
		}
	}

	// Shadow packs 2025-01-31 + 2025-02-01 and stores cross-month evidence (including 2025-01-31) in 2025-02-01's archive!
	a.histSeams = &historyRunSeams{
		Caller: &pipelineTestCaller{fn: func(_ context.Context, _ history.ContractRequest) (string, error) {
			return `{
			  "facts": [{
			    "claim": "Project Cedar uses Postgres and runs in harbor-west.",
			    "about": "projects/proj-cedar",
			    "when": "2025-02-01",
			    "kind": "status",
			    "moment": "kb_lookup",
			    "impact": "report deployment",
			    "impact_object": "Project Cedar",
			    "domain": "work",
			    "confidence": "high",
			    "evidence": [
			      {"n": 1, "quote": "Project Cedar uses Postgres in January.", "speaker": "我"},
			      {"n": 2, "quote": "Project Cedar runs in harbor-west in February.", "speaker": "我"}
			    ]
			  }],
			  "observations": []
			}`, nil
		}},
		Now:          func() time.Time { return pinned },
		MemorySample: func() int64 { return 12 },
	}
	shadowRep, err := a.RunHistoryExecute(t.Context())
	if err != nil || shadowRep.Shadow != 2 {
		t.Fatalf("shadow failed: err=%v rep=%+v", err, shadowRep)
	}

	// Switch to Pilot with PilotMonths=["2025-02"] ONLY!
	a.c.Cfg.HistoryLane.Mode = curate.HistoryModePilot
	a.c.Cfg.HistoryLane.PilotMonths = []string{"2025-02"}
	var pilotCalls atomic.Int32
	a.histSeams = &historyRunSeams{
		Caller: &pipelineTestCaller{fn: func(_ context.Context, _ history.ContractRequest) (string, error) {
			pilotCalls.Add(1)
			// Fresh in-scope extraction for 2025-02-01 ONLY (line 1 = Feb 1).
			return `{
			  "facts": [{
			    "claim": "Project Cedar runs in harbor-west in February.",
			    "about": "projects/proj-cedar",
			    "when": "2025-02-01",
			    "kind": "status",
			    "moment": "kb_lookup",
			    "impact": "report February deployment",
			    "impact_object": "Project Cedar",
			    "domain": "work",
			    "confidence": "high",
			    "evidence": [{"n": 1, "quote": "Project Cedar runs in harbor-west in February.", "speaker": "我"}]
			  }],
			  "observations": []
			}`, nil
		}},
		Now:          func() time.Time { return pinned.Add(time.Minute) },
		MemorySample: func() int64 { return 12 },
	}
	pilotRep, err := a.RunHistoryExecute(t.Context())
	if err != nil {
		t.Fatalf("pilot failed: %v", err)
	}
	if pilotCalls.Load() != 1 || pilotRep.Replayed != 0 || pilotRep.Processed != 1 {
		t.Fatalf("P0-3 violation: expected cross-month archive rejection + 1 fresh in-scope call for 2025-02-01; calls=%d rep=%+v", pilotCalls.Load(), pilotRep)
	}
	st.Lock()
	defer st.Unlock()
	// R3-P1-5: explicitly assert the expected February target entry was written (empty set must NOT pass).
	wantFebID := curate.EntryID(entry.World, entry.Action, "Project Cedar runs in harbor-west in February.", "")
	if len(st.S.Entries) != 1 || st.S.Entries[wantFebID] == nil {
		t.Fatalf("R3-P1-5/P0-3 violation: expected exactly 1 February entry %s in state, got %d entries", wantFebID, len(st.S.Entries))
	}
	for _, ent := range st.S.Entries {
		for _, ev := range st.S.EntryEvidence(ent) {
			if !strings.HasPrefix(ev.Day, "2025-02") {
				t.Fatalf("P0-3 violation: out-of-pilot-month evidence %q leaked into state!", ev.Day)
			}
		}
	}
}

func TestP1_1_LegacyArchiveRuntimeAndCLIUnifiedH3AndMissingKBDay(t *testing.T) {
	pinned := time.Date(2026, 12, 10, 2, 0, 0, 0, time.UTC)
	kbDir := t.TempDir()
	stateDir := t.TempDir()
	writeFile := func(rel, content string) {
		t.Helper()
		full := filepath.Join(kbDir, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeFile("owner.json", `{"name":"Orion","aliases":["Ori"]}`)
	// Chat exists in KB, but its 2024-11-05 message day has been DELETED (ErrDayNotFound)!
	writeFile("chats/legacy-dm/meta.json", `{
		"id":"legacy-dm",
		"source":"synth-im",
		"kind":"dm",
		"name":"Legacy DM",
		"messages":0
	}`)

	fx, err := kbsrc.LoadFixture(kbDir)
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	hs, err := history.Open(stateDir)
	if err != nil {
		t.Fatal(err)
	}

	it := history.QueueItem{Chat: "legacy-dm", Day: "2024-11-05", Fingerprint: "fp-legacy-nov", Era: history.EraHistory, Source: "synth-im", Kind: history.QueueKindEnqueued}
	if _, err := hs.TypedQueue().EnqueueIfNew(it); err != nil {
		t.Fatal(err)
	}
	archKey := history.ArchiveKeyFor(it.Chat, it.Day, it.Fingerprint)
	rawAns := `{"observations":[{"facet":"preference","text":"Prefer terse changelog notes.","evidence":[{"n":1,"quote":"Prefer terse changelog notes.","speaker":"我"}]}],"facts":[]}`
	arch, err := hs.RawArchive()
	if err != nil {
		t.Fatal(err)
	}
	// Legacy archive row: PipelineVersion == "" (pre-Part-4 format) with VerifiedQuotes + LineWho!
	if err := arch.Append("2024-11", history.RawEntry{
		Key:            archKey,
		Chat:           it.Chat,
		Day:            it.Day,
		At:             "2025-01-01T00:00:00Z",
		Step:           "daily",
		Prompt:         "daily/21",
		Text:           rawAns,
		LineWho:        map[int]string{1: entry.WhoSelf},
		LineSpeaker:    map[int]string{1: "我"},
		VerifiedQuotes: []string{history.VerifiedQuoteDigest(1, "Prefer terse changelog notes.")},
	}); err != nil {
		t.Fatal(err)
	}
	if err := hs.ExtractDone().Append(history.ExtractDoneRecord{
		Key:         history.QueueKey(it.Chat, it.Day, it.Fingerprint),
		Chat:        it.Chat,
		Day:         it.Day,
		Fingerprint: it.Fingerprint,
		Mode:        "shadow",
		Prompt:      "daily/21",
		At:          "2025-01-01T00:00:00Z",
		Month:       "2024-11",
		ArchiveKey:  archKey,
	}); err != nil {
		t.Fatal(err)
	}

	cfg := curate.Defaults()
	cfg.Language = "en"
	cfg.HistoryLane.Enabled = true
	cfg.HistoryLane.Mode = curate.HistoryModePilot
	cfg.HistoryLane.PilotMonths = []string{"2024-11"}
	cfg.HistoryLane.HistoryHorizon = "2026-03-01"

	a := newApp()
	a.c = &curate.Curator{Src: fx, St: st, Cfg: cfg, Loc: time.UTC, Now: func() time.Time { return pinned }}
	a.openLedger(st.Dir)
	a.histSeams = &historyRunSeams{
		Caller: &pipelineTestCaller{fn: func(_ context.Context, _ history.ContractRequest) (string, error) {
			return "", os.ErrInvalid
		}},
		Now:          func() time.Time { return pinned },
		MemorySample: func() int64 { return 12 },
	}

	// Production runtime (with real DailyPipeline wired!) replays legacy archive with
	// 0 model calls even though 2024-11-05 is deleted from KB, and writes legacy h3- ID!
	rep, err := a.RunHistoryExecute(t.Context())
	if err != nil {
		t.Fatalf("legacy runtime replay failed: %v", err)
	}
	if rep.ModelCalls != 0 || rep.Replayed != 1 || rep.Acked != 1 {
		t.Fatalf("P1-1 violation: legacy replay with deleted KB day failed: %+v", rep)
	}
	st.Lock()
	if len(st.S.Entries) != 1 {
		st.Unlock()
		t.Fatalf("expected 1 legacy entry in state, got %d", len(st.S.Entries))
	}
	var gotID string
	for id := range st.S.Entries {
		gotID = id
	}
	st.Unlock()
	if !strings.HasPrefix(gotID, "h3-") {
		t.Fatalf("P1-1 violation: legacy archive runtime replay used ID %q, want legacy h3- prefix", gotID)
	}
	a.Close()

	// CLI history-replay on the same month MUST match the EXACT same h3- ID (idempotent: Added=0, SkippedUnchanged=1)!
	cliRep, err := runHistoryReplay(stateDir, "2024-11", "2026-12-10", true)
	if err != nil {
		t.Fatalf("CLI legacy replay failed: %v", err)
	}
	if cliRep.Added != 0 || cliRep.Merged != 0 || cliRep.SkippedUnchanged != 1 {
		t.Fatalf("P1-1 violation: CLI vs runtime identity mismatch on legacy archive: added=%d merged=%d skipped_unchanged=%d ids=%v",
			cliRep.Added, cliRep.Merged, cliRep.SkippedUnchanged, cliRep.EntryIDsAdded)
	}
}

func TestP1_3_CLIReplaySameIDMultiCandidatesAndHealthSpaceMerge(t *testing.T) {
	stateDir := t.TempDir()
	st, err := store.Open(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	text := "East Clinic runs morning checkups."
	canonID := curate.EntryID(entry.World, entry.Action, text, "")

	// Seed an ordinary non-health live entry with the same canonical ID at line 0.
	st.Lock()
	st.PutNewEntry(&entry.Entry{
		ID:     canonID,
		Facet:  entry.World,
		Grain:  entry.Action,
		Text:   text,
		Status: entry.Stable,
		Count:  1,
		First:  "2026-06-01",
		Last:   "2026-06-01",
		Evidence: []entry.Evidence{{
			Source: entry.SrcChat,
			Ref:    "chats/general-dm",
			Day:    "2026-06-01",
			N:      1,
			Quote:  text,
		}},
	})
	if err := st.Save(); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	st.Unlock()

	// Archive a single unit containing TWO VerifiedEntries sharing canonID (citing
	// distinct lines 1 and 2) AND carrying OriginSpace="health" + CatHealth!
	hs, err := history.Open(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	archKey := history.ArchiveKeyFor("health-dm", "2025-05-10", "fp-p13")
	candA := &entry.Entry{
		ID:          canonID,
		Facet:       entry.World,
		Grain:       entry.Action,
		Text:        text,
		Status:      entry.Candidate,
		Count:       0,
		First:       "2025-05-10",
		Last:        "2025-05-10",
		OriginSpace: "health",
		Categories:  []entry.Category{{Name: entry.CatHealth, By: entry.BySpaceDefault}},
		Evidence: []entry.Evidence{{
			Source: entry.SrcChat, Ref: "chats/health-dm", Day: "2025-05-10", N: 1,
			Speaker: "我", Who: entry.WhoSelf, Quote: "East Clinic runs morning checkups.", Era: entry.EraHistory,
		}},
	}
	candB := &entry.Entry{
		ID:          canonID,
		Facet:       entry.World,
		Grain:       entry.Action,
		Text:        text,
		Status:      entry.Candidate,
		Count:       0,
		First:       "2025-05-10",
		Last:        "2025-05-10",
		OriginSpace: "health",
		Categories:  []entry.Category{{Name: entry.CatHealth, By: entry.BySpaceDefault}},
		Evidence: []entry.Evidence{{
			Source: entry.SrcChat, Ref: "chats/health-dm", Day: "2025-05-10", N: 2,
			Speaker: "我", Who: entry.WhoSelf, Quote: "Confirmed East Clinic morning checkups.", Era: entry.EraHistory,
		}},
	}
	arch, err := hs.RawArchive()
	if err != nil {
		t.Fatal(err)
	}
	if err := arch.Append("2025-05", history.RawEntry{
		Key:             archKey,
		Chat:            "health-dm",
		Day:             "2025-05-10",
		At:              "2026-12-01T00:00:00Z",
		Step:            "daily",
		Prompt:          "daily/25",
		Text:            `{"facts":[],"observations":[]}`,
		LineWho:         map[int]string{1: entry.WhoSelf, 2: entry.WhoSelf},
		LineSpeaker:     map[int]string{1: "我", 2: "我"},
		VerifiedQuotes:  []string{history.VerifiedQuoteDigest(1, "East Clinic runs morning checkups."), history.VerifiedQuoteDigest(2, "Confirmed East Clinic morning checkups.")},
		PipelineVersion: "daily/25@rules/5",
		VerifiedEntries: []*entry.Entry{candA, candB},
	}); err != nil {
		t.Fatal(err)
	}
	if err := hs.ExtractDone().Append(history.ExtractDoneRecord{
		Key:              history.QueueKey("health-dm", "2025-05-10", "fp-p13"),
		Chat:             "health-dm",
		Day:              "2025-05-10",
		Fingerprint:      "fp-p13",
		Mode:             "shadow",
		Prompt:           "daily/25",
		At:               "2026-12-01T00:00:00Z",
		Month:            "2025-05",
		ArchiveKey:       archKey,
		ViaDailyPipeline: true,
	}); err != nil {
		t.Fatal(err)
	}

	cfg := curate.Defaults()
	cfgPath := filepath.Join(stateDir, "config.json")
	b, _ := json.Marshal(cfg)
	if err := os.WriteFile(cfgPath, b, 0o600); err != nil {
		t.Fatal(err)
	}

	// First -apply: MUST accumulate BOTH candidates' evidence rows (total 3 rows) AND inherit health space!
	rep1, err := runHistoryReplayWithOptions(stateDir, "2025-05", historyReplayOptions{
		AsOf:       "2026-12-10",
		Apply:      true,
		ConfigPath: cfgPath,
	})
	if err != nil {
		t.Fatalf("first CLI replay -apply: %v", err)
	}
	if rep1.Merged != 1 || rep1.Added != 0 {
		t.Fatalf("first CLI apply expected Merged=1 Added=0, got %+v", rep1)
	}
	stAfter, err := store.OpenReadOnly(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	ent := stAfter.S.Entries[canonID]
	if ent == nil {
		t.Fatalf("merged entry %s missing", canonID)
	}
	ev := stAfter.S.EntryEvidence(ent)
	if len(ev) != 3 {
		t.Fatalf("P1-3 violation: same-ID multi-candidate apply dropped evidence; len(ev)=%d, want 3 (1 live + 2 history)", len(ev))
	}
	if ent.OriginSpace != "health" || !slices.Contains(ent.Cats(), entry.CatHealth) || ent.Resident(nil) {
		t.Fatalf("P1-3 violation: health space/categories not inherited on merge: space=%q cats=%v resident=%v",
			ent.OriginSpace, ent.Cats(), ent.Resident(nil))
	}

	// Second -apply: MUST be 100% idempotent (Added=0, Merged=0)!
	rep2, err := runHistoryReplayWithOptions(stateDir, "2025-05", historyReplayOptions{
		AsOf:       "2026-12-10",
		Apply:      true,
		ConfigPath: cfgPath,
	})
	if err != nil {
		t.Fatalf("second CLI replay -apply: %v", err)
	}
	if rep2.Added != 0 || rep2.Merged != 0 {
		t.Fatalf("P1-3 violation: second CLI apply not idempotent: added=%d merged=%d", rep2.Added, rep2.Merged)
	}
}

func TestR3_P0_1_OldDoneCannotVouchForNewerUncommittedArchive(t *testing.T) {
	pinned := time.Date(2026, 12, 10, 2, 0, 0, 0, time.UTC)
	kbDir := t.TempDir()
	writeFile := func(rel, content string) {
		t.Helper()
		full := filepath.Join(kbDir, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeFile("owner.json", `{"name":"Orion","aliases":["Ori"]}`)
	writeFile("projects/proj-cedar/meta.json", `{"id":"proj-cedar","name":"Project Cedar"}`)
	writeFile("chats/p01-bind-dm/meta.json", `{
		"id":"p01-bind-dm",
		"source":"synth-im",
		"kind":"dm",
		"name":"Bind DM",
		"projects":["proj-cedar"],
		"messages":3,
		"last_at":"2025-09-03T11:00:00Z"
	}`)
	// Day A (clean), Day B (primary), Day C (later edited to contain private keyword "restricted-delta-term").
	writeFile("chats/p01-bind-dm/messages/2025-09-01.md", "- 09:00 我: Project Cedar uses Postgres for state.\n")
	writeFile("chats/p01-bind-dm/messages/2025-09-02.md", "- 10:00 我: Project Cedar deploys to harbor-west.\n")
	writeFile("chats/p01-bind-dm/messages/2025-09-03.md", "- 11:00 我: Project Cedar discusses restricted-delta-term rollout.\n")

	fx, err := kbsrc.LoadFixture(kbDir)
	if err != nil {
		t.Fatal(err)
	}
	kbr := history.NewKBSourceAdapter(fx)
	dayA, _ := kbr.ReadDay(t.Context(), "p01-bind-dm", "2025-09-01")
	dayB, _ := kbr.ReadDay(t.Context(), "p01-bind-dm", "2025-09-02")
	dayC, _ := kbr.ReadDay(t.Context(), "p01-bind-dm", "2025-09-03")
	fpA := history.FingerprintDay("p01-bind-dm", "2025-09-01", history.CanonicalDayLines(dayA.Messages), time.Time{}).Fingerprint
	fpB := history.FingerprintDay("p01-bind-dm", "2025-09-02", history.CanonicalDayLines(dayB.Messages), time.Time{}).Fingerprint
	fpC := history.FingerprintDay("p01-bind-dm", "2025-09-03", history.CanonicalDayLines(dayC.Messages), time.Time{}).Fingerprint

	for _, withDigest := range []bool{true, false} {
		name := "legacy_done_no_digest_validates_actual_archive"
		if withDigest {
			name = "bound_done_digest_ignores_uncommitted_newer_raw"
		}
		t.Run(name, func(t *testing.T) {
			sdir := t.TempDir()
			st, err := store.Open(sdir)
			if err != nil {
				t.Fatal(err)
			}
			hs, err := history.Open(sdir)
			if err != nil {
				t.Fatal(err)
			}
			itB := history.QueueItem{Chat: "p01-bind-dm", Day: "2025-09-02", Fingerprint: fpB, Era: history.EraHistory, Source: "synth-im", Kind: history.QueueKindEnqueued}
			if _, err := hs.TypedQueue().EnqueueIfNew(itB); err != nil {
				t.Fatal(err)
			}
			ak := history.ArchiveKeyFor(itB.Chat, itB.Day, itB.Fingerprint)
			arch, err := hs.RawArchive()
			if err != nil {
				t.Fatal(err)
			}
			safeID := curate.EntryID(entry.World, entry.Action, "Project Cedar deploys to harbor-west.", "")
			safeEntry := &entry.Entry{
				ID: safeID, Facet: entry.World, Grain: entry.Action, Text: "Project Cedar deploys to harbor-west.",
				Status: entry.Candidate, First: "2025-09-01", Last: "2025-09-02",
				Evidence: []entry.Evidence{{Source: entry.SrcChat, Ref: "chats/p01-bind-dm", Day: "2025-09-02", N: 1, Speaker: "我", Who: entry.WhoSelf, Quote: "Project Cedar deploys to harbor-west.", Era: entry.EraHistory}},
			}
			rawAB := history.RawEntry{
				Key: ak, Chat: itB.Chat, Day: itB.Day, At: "2026-12-01T00:00:00Z", Step: "daily", Prompt: "daily/25",
				Text: `{"facts":[],"observations":[]}`, PipelineVersion: "daily/25@rules/5",
				LineWho: map[int]string{1: entry.WhoSelf}, VerifiedEntries: []*entry.Entry{safeEntry},
				SourceDays: []string{"2025-09-01", "2025-09-02"}, SourceDayFingerprints: map[string]string{"2025-09-01": fpA, "2025-09-02": fpB},
			}
			if err := arch.Append("2025-09", rawAB); err != nil {
				t.Fatal(err)
			}
			// Old done marker for {A, B}.
			doneDigest := ""
			if withDigest {
				doneDigest = history.ArchiveDigest(rawAB)
			}
			if err := hs.ExtractDone().Append(history.ExtractDoneRecord{
				Key: history.QueueKey(itB.Chat, itB.Day, itB.Fingerprint), Chat: itB.Chat, Day: itB.Day, Fingerprint: itB.Fingerprint,
				Mode: "shadow", Prompt: "daily/25", At: "2026-12-01T00:00:00Z", Month: "2025-09", ArchiveKey: ak, ArchiveDigest: doneDigest,
				PrivacyGuard: history.PrivacyGuardID([]string{"unrelated"}, nil),
				SourceDays:   []string{"2025-09-01", "2025-09-02"}, SourceDayFingerprints: map[string]string{"2025-09-01": fpA, "2025-09-02": fpB},
				ViaDailyPipeline: true,
			}); err != nil {
				t.Fatal(err)
			}
			// Interrupted Phase A appends a NEW uncommitted RawEntry {C, B} under the SAME ArchiveKey!
			leakedID := curate.EntryID(entry.World, entry.Action, "Project Cedar plans neutral rollout.", "")
			leakedEntry := &entry.Entry{
				ID: leakedID, Facet: entry.World, Grain: entry.Action, Text: "Project Cedar plans neutral rollout.",
				Status: entry.Candidate, First: "2025-09-02", Last: "2025-09-03",
				Evidence: []entry.Evidence{{Source: entry.SrcChat, Ref: "chats/p01-bind-dm", Day: "2025-09-02", N: 1, Speaker: "我", Who: entry.WhoSelf, Quote: "Project Cedar deploys to harbor-west.", Era: entry.EraHistory}},
			}
			rawCB := history.RawEntry{
				Key: ak, Chat: itB.Chat, Day: itB.Day, At: "2026-12-02T00:00:00Z", Step: "daily", Prompt: "daily/25",
				Text: `{"facts":[],"observations":[]}`, PipelineVersion: "daily/25@rules/5",
				LineWho: map[int]string{1: entry.WhoSelf}, VerifiedEntries: []*entry.Entry{leakedEntry},
				SourceDays: []string{"2025-09-02", "2025-09-03"}, SourceDayFingerprints: map[string]string{"2025-09-02": fpB, "2025-09-03": fpC},
			}
			if err := arch.Append("2025-09", rawCB); err != nil {
				t.Fatal(err)
			}

			// Now privacy policy adds "restricted-delta-term" (present in Day C, NOT in Day A or Day B!).
			cfg := curate.Defaults()
			cfg.Language = "en"
			cfg.PrivateKeywords = []string{"restricted-delta-term"}
			cfg.HistoryLane.Enabled = true
			cfg.HistoryLane.Mode = curate.HistoryModePilot
			cfg.HistoryLane.PilotMonths = []string{"2025-09"}
			cfg.HistoryLane.HistoryHorizon = "2026-03-01"

			a := newApp()
			a.c = &curate.Curator{Src: fx, St: st, Cfg: cfg, Loc: time.UTC, Now: func() time.Time { return pinned }}
			a.openLedger(st.Dir)
			t.Cleanup(a.Close)
			a.histSeams = &historyRunSeams{
				Caller:       &pipelineTestCaller{fn: func(_ context.Context, _ history.ContractRequest) (string, error) { return "", os.ErrInvalid }},
				Now:          func() time.Time { return pinned },
				MemorySample: func() int64 { return 12 },
			}
			rep, err := a.RunHistoryExecute(t.Context())
			if err != nil {
				t.Fatalf("RunHistoryExecute: %v", err)
			}
			st.Lock()
			gotLeaked := st.S.Entries[leakedID]
			gotSafe := st.S.Entries[safeID]
			st.Unlock()
			if gotLeaked != nil {
				t.Fatalf("R3-P0-1 violation: uncommitted {C,B} archive bypassed privacy check on C and committed leaked entry %s!", leakedID)
			}
			if withDigest {
				if gotSafe == nil || rep.Replayed != 1 {
					t.Fatalf("expected ArchiveDigest-bound done to replay exact safe {A,B} entry; rep=%+v", rep)
				}
			} else {
				if rep.SkippedUnsafeArchive != 1 || gotSafe != nil {
					t.Fatalf("R3-P0-1 violation: legacy done without digest failed to block newer {C,B} archive matching privacy keyword on C; rep=%+v", rep)
				}
			}
		})
	}
}

func TestR3_P0_2_PhaseBInterruptAfterDayAAckPreservesCrossDayFactForDayB(t *testing.T) {
	pinned := time.Date(2026, 12, 10, 2, 0, 0, 0, time.UTC)
	kbDir := t.TempDir()
	stateDir := t.TempDir()
	writeFile := func(rel, content string) {
		t.Helper()
		full := filepath.Join(kbDir, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeFile("owner.json", `{"name":"Orion","aliases":["Ori"]}`)
	writeFile("projects/proj-cedar/meta.json", `{"id":"proj-cedar","name":"Project Cedar"}`)
	writeFile("chats/p02-rec-dm/meta.json", `{
		"id":"p02-rec-dm",
		"source":"synth-im",
		"kind":"dm",
		"name":"Recovery DM",
		"projects":["proj-cedar"],
		"messages":2,
		"last_at":"2025-10-02T11:00:00Z"
	}`)
	writeFile("chats/p02-rec-dm/messages/2025-10-01.md", "- 10:00 我: Project Cedar uses Postgres for state and staging.\n")
	writeFile("chats/p02-rec-dm/messages/2025-10-02.md", "- 11:00 我: Project Cedar deploys to harbor-west.\n")

	fx, err := kbsrc.LoadFixture(kbDir)
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	cfg := curate.Defaults()
	cfg.Language = "en"
	cfg.HistoryLane.Enabled = true
	cfg.HistoryLane.Mode = curate.HistoryModePilot
	cfg.HistoryLane.PilotMonths = []string{"2025-10"}
	cfg.HistoryLane.HistoryHorizon = "2026-03-01"
	// R4-P1-4: pin explicit MemoryYieldMiB so the 350 MiB sample triggers yield
	// deterministically regardless of host RAM / adaptive soft limits.
	cfg.HistoryLane.MemoryYieldMiB = 200

	a := newApp()
	a.c = &curate.Curator{Src: fx, St: st, Cfg: cfg, Loc: time.UTC, Now: func() time.Time { return pinned }}
	a.openLedger(st.Dir)
	t.Cleanup(a.Close)

	hs, err := history.Open(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range []history.QueueItem{
		{Chat: "p02-rec-dm", Day: "2025-10-01", Fingerprint: "fp-rec-a", Era: history.EraHistory, Source: "synth-im", Kind: history.QueueKindEnqueued},
		{Chat: "p02-rec-dm", Day: "2025-10-02", Fingerprint: "fp-rec-b", Era: history.EraHistory, Source: "synth-im", Kind: history.QueueKindEnqueued},
	} {
		if _, err := hs.TypedQueue().EnqueueIfNew(it); err != nil {
			t.Fatal(err)
		}
	}

	// Round 1: A+B pack produces ONE cross-day fact attributed to Day B (Day A has 0 entries).
	// Once Day A finishes & Acks in Phase B (pending drops from 2 -> 1), YieldCheck stops Phase B
	// BEFORE Day B commits!
	var r1Calls atomic.Int32
	a.histSeams = &historyRunSeams{
		Caller: &pipelineTestCaller{fn: func(_ context.Context, _ history.ContractRequest) (string, error) {
			r1Calls.Add(1)
			return `{
			  "facts": [{
			    "claim": "Project Cedar deploys to harbor-west and uses Postgres.",
			    "about": "projects/proj-cedar",
			    "when": "2025-10-02",
			    "kind": "status",
			    "moment": "kb_lookup",
			    "impact": "report Project Cedar deployment and storage",
			    "impact_object": "Project Cedar",
			    "domain": "work",
			    "confidence": "high",
			    "evidence": [
			      {"n": 1, "quote": "Project Cedar uses Postgres for state", "speaker": "我"},
			      {"n": 2, "quote": "Project Cedar deploys to harbor-west", "speaker": "我"}
			    ]
			  }],
			  "observations": []
			}`, nil
		}},
		Now: func() time.Time { return pinned },
		MemorySample: func() int64 {
			// Once Day A has been Acked (pending count drops to 1), trigger memory yield
			// right before Day B commits in Phase B!
			if pc, perr := hs.TypedQueue().PendingCount(); perr == nil && pc == 1 {
				return 350
			}
			return 12
		},
	}

	rep1, err := a.RunHistoryExecute(t.Context())
	if err != nil {
		t.Fatalf("Round 1 RunHistoryExecute: %v", err)
	}
	if r1Calls.Load() != 1 || rep1.Acked != 1 || !rep1.Yielded {
		t.Fatalf("R3-P0-2 setup check: want Day A Acked (1) and Yielded before Day B; calls=%d rep1=%+v", r1Calls.Load(), rep1)
	}

	// Round 2: ONLY Day B remains pending (Day A is already Acked!).
	// With Model forbidden to be called (0 model calls!), Day B MUST recover its
	// durable ArchiveDigest-bound cross-day archive and commit the FULL cross-day fact!
	var r2Calls atomic.Int32
	a.histSeams = &historyRunSeams{
		Caller: &pipelineTestCaller{fn: func(_ context.Context, _ history.ContractRequest) (string, error) {
			r2Calls.Add(1)
			return "", os.ErrInvalid
		}},
		Now:          func() time.Time { return pinned.Add(time.Minute) },
		MemorySample: func() int64 { return 12 },
	}
	rep2, err := a.RunHistoryExecute(t.Context())
	if err != nil {
		t.Fatalf("Round 2 recovery RunHistoryExecute: %v", err)
	}
	if r2Calls.Load() != 0 || rep2.Replayed != 1 || rep2.Acked != 1 {
		t.Fatalf("R3-P0-2 violation: Day B failed zero-model recovery after Day A Ack; r2Calls=%d rep2=%+v", r2Calls.Load(), rep2)
	}
	wantID := curate.EntryID(entry.World, entry.Action, "Project Cedar deploys to harbor-west and uses Postgres.", "")
	st.Lock()
	defer st.Unlock()
	ent := st.S.Entries[wantID]
	if ent == nil {
		t.Fatalf("R3-P0-2 violation: cross-day fact %s lost after Phase B interrupt!", wantID)
	}
	ev := st.S.EntryEvidence(ent)
	hasA, hasB := false, false
	for _, row := range ev {
		if row.Day == "2025-10-01" {
			hasA = true
		}
		if row.Day == "2025-10-02" {
			hasB = true
		}
	}
	if !hasA || !hasB {
		t.Fatalf("R3-P0-2 violation: recovered cross-day fact missing Day A or Day B evidence: %+v", ev)
	}
}

func TestR3_P1_2_CLICategoryMergeNoOpReturnsCommitUnchangedNoUndoJournal(t *testing.T) {
	stateDir := t.TempDir()
	st, err := store.Open(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	text := "East Clinic runs morning checkups."
	canonID := curate.EntryID(entry.World, entry.Action, text, "")

	// Seed existing entry where the user explicitly REMOVED CatHealth, already
	// carrying the exact evidence row and OriginSpace="health".
	st.Lock()
	st.PutNewEntry(&entry.Entry{
		ID:          canonID,
		Facet:       entry.World,
		Grain:       entry.Action,
		Text:        text,
		Status:      entry.Stable,
		Count:       1,
		First:       "2025-05-10",
		Last:        "2026-06-01",
		OriginSpace: "health",
		CatsRemoved: []string{entry.CatHealth},
		Evidence: []entry.Evidence{{
			Source: entry.SrcChat, Ref: "chats/health-dm", Day: "2025-05-10", N: 1,
			Speaker: "我", Who: entry.WhoSelf, Quote: text, Era: entry.EraHistory,
		}},
	})
	if err := st.Save(); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	st.Unlock()

	hs, err := history.Open(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	archKey := history.ArchiveKeyFor("health-dm", "2025-05-10", "fp-r3p12")
	cand := &entry.Entry{
		ID:          canonID,
		Facet:       entry.World,
		Grain:       entry.Action,
		Text:        text,
		Status:      entry.Candidate,
		Count:       0,
		First:       "2025-05-10",
		Last:        "2025-05-10",
		OriginSpace: "health",
		Categories:  []entry.Category{{Name: entry.CatHealth, By: entry.BySpaceDefault}},
		Evidence: []entry.Evidence{{
			Source: entry.SrcChat, Ref: "chats/health-dm", Day: "2025-05-10", N: 1,
			Speaker: "我", Who: entry.WhoSelf, Quote: text, Era: entry.EraHistory,
		}},
	}
	arch, err := hs.RawArchive()
	if err != nil {
		t.Fatal(err)
	}
	rawEnt := history.RawEntry{
		Key: archKey, Chat: "health-dm", Day: "2025-05-10", At: "2026-12-01T00:00:00Z", Step: "daily", Prompt: "daily/25",
		Text: `{"facts":[],"observations":[]}`, LineWho: map[int]string{1: entry.WhoSelf},
		VerifiedQuotes:  []string{history.VerifiedQuoteDigest(1, text)},
		PipelineVersion: "daily/25@rules/5", VerifiedEntries: []*entry.Entry{cand},
	}
	if err := arch.Append("2025-05", rawEnt); err != nil {
		t.Fatal(err)
	}
	if err := hs.ExtractDone().Append(history.ExtractDoneRecord{
		Key: history.QueueKey("health-dm", "2025-05-10", "fp-r3p12"), Chat: "health-dm", Day: "2025-05-10", Fingerprint: "fp-r3p12",
		Mode: "shadow", Prompt: "daily/25", At: "2026-12-01T00:00:00Z", Month: "2025-05", ArchiveKey: archKey, ArchiveDigest: history.ArchiveDigest(rawEnt),
		ViaDailyPipeline: true,
	}); err != nil {
		t.Fatal(err)
	}

	cfg := curate.Defaults()
	cfgPath := filepath.Join(stateDir, "config.json")
	b, _ := json.Marshal(cfg)
	if err := os.WriteFile(cfgPath, b, 0o600); err != nil {
		t.Fatal(err)
	}

	eventsPath := filepath.Join(stateDir, "events.jsonl")
	beforeEvSize := int64(0)
	if fi, serr := os.Stat(eventsPath); serr == nil {
		beforeEvSize = fi.Size()
	}

	rep, err := runHistoryReplayWithOptions(stateDir, "2025-05", historyReplayOptions{
		AsOf:       "2026-12-10",
		Apply:      true,
		ConfigPath: cfgPath,
	})
	if err != nil {
		t.Fatalf("runHistoryReplayWithOptions -apply: %v", err)
	}
	if rep.Added != 0 || rep.Merged != 0 || rep.SkippedUnchanged != 1 || rep.JournalID != "" {
		t.Fatalf("R3-P1-2 violation: user-removed category triggered spurious CommitWrite/journal: added=%d merged=%d skipped_unchanged=%d journal=%q",
			rep.Added, rep.Merged, rep.SkippedUnchanged, rep.JournalID)
	}
	afterEvSize := int64(0)
	if fi, serr := os.Stat(eventsPath); serr == nil {
		afterEvSize = fi.Size()
	}
	if afterEvSize != beforeEvSize {
		t.Fatalf("R3-P1-2 violation: events.jsonl grew on no-op apply (%d -> %d)", beforeEvSize, afterEvSize)
	}
}

func TestR4_P0_1_CLIMissingArchiveDigestRefusesFallbackAndRejectsAlteredProjection(t *testing.T) {
	t.Run("missing_bound_digest_refuses_fallback_to_v2", func(t *testing.T) {
		stateDir := t.TempDir()
		if _, err := store.Open(stateDir); err != nil {
			t.Fatal(err)
		}
		hs, err := history.Open(stateDir)
		if err != nil {
			t.Fatal(err)
		}
		ak := history.ArchiveKeyFor("cli-bind-dm", "2025-09-02", "fp-bind-b")
		v1Entry := &entry.Entry{
			ID:    curate.EntryID(entry.World, entry.Action, "Project Cedar uses harbor-west.", ""),
			Facet: entry.World, Grain: entry.Action, Text: "Project Cedar uses harbor-west.",
			Status: entry.Candidate, First: "2025-09-02", Last: "2025-09-02",
			Evidence: []entry.Evidence{{Source: entry.SrcChat, Ref: "chats/cli-bind-dm", Day: "2025-09-02", N: 1, Speaker: "我", Who: entry.WhoSelf, Quote: "Project Cedar uses harbor-west.", Era: entry.EraHistory}},
		}
		rawV1 := history.RawEntry{
			Key: ak, Chat: "cli-bind-dm", Day: "2025-09-02", At: "2026-12-01T00:00:00Z", Step: "daily", Prompt: "daily/25",
			Text: `{"facts":[],"observations":[]}`, LineWho: map[int]string{1: entry.WhoSelf},
			VerifiedQuotes:  []string{history.VerifiedQuoteDigest(1, "Project Cedar uses harbor-west.")},
			PipelineVersion: "daily/25@rules/5", VerifiedEntries: []*entry.Entry{v1Entry},
		}
		v1Digest := history.ArchiveDigest(rawV1)

		// ONLY uncommitted V2 is present in the monthly archive (V1 is missing!).
		v2ID := curate.EntryID(entry.World, entry.Action, "Uncommitted V2 projection must not apply.", "")
		v2Entry := &entry.Entry{
			ID: v2ID, Facet: entry.World, Grain: entry.Action, Text: "Uncommitted V2 projection must not apply.",
			Status: entry.Candidate, First: "2025-09-02", Last: "2025-09-02",
			Evidence: []entry.Evidence{{Source: entry.SrcChat, Ref: "chats/cli-bind-dm", Day: "2025-09-02", N: 1, Speaker: "我", Who: entry.WhoSelf, Quote: "Uncommitted V2 projection must not apply.", Era: entry.EraHistory}},
		}
		rawV2 := history.RawEntry{
			Key: ak, Chat: "cli-bind-dm", Day: "2025-09-02", At: "2026-12-02T00:00:00Z", Step: "daily", Prompt: "daily/25",
			Text: `{"facts":[],"observations":[]}`, LineWho: map[int]string{1: entry.WhoSelf},
			VerifiedQuotes:  []string{history.VerifiedQuoteDigest(1, "Uncommitted V2 projection must not apply.")},
			PipelineVersion: "daily/25@rules/5", VerifiedEntries: []*entry.Entry{v2Entry},
		}
		arch, err := hs.RawArchive()
		if err != nil {
			t.Fatal(err)
		}
		if err := arch.Append("2025-09", rawV2); err != nil {
			t.Fatal(err)
		}
		// Done marker explicitly binds V1's ArchiveDigest.
		if err := hs.ExtractDone().Append(history.ExtractDoneRecord{
			Key: history.QueueKey("cli-bind-dm", "2025-09-02", "fp-bind-b"), Chat: "cli-bind-dm", Day: "2025-09-02", Fingerprint: "fp-bind-b",
			Mode: "shadow", Prompt: "daily/25", At: "2026-12-01T00:00:00Z", Month: "2025-09", ArchiveKey: ak, ArchiveDigest: v1Digest,
			ViaDailyPipeline: true,
		}); err != nil {
			t.Fatal(err)
		}
		cfg := curate.Defaults()
		cfgPath := filepath.Join(stateDir, "config.json")
		b, _ := json.Marshal(cfg)
		if err := os.WriteFile(cfgPath, b, 0o600); err != nil {
			t.Fatal(err)
		}

		for _, apply := range []bool{false, true} {
			rep, err := runHistoryReplayWithOptions(stateDir, "2025-09", historyReplayOptions{
				AsOf:       "2026-12-10",
				Apply:      apply,
				ConfigPath: cfgPath,
			})
			if err != nil {
				t.Fatalf("CLI replay (apply=%v): %v", apply, err)
			}
			if rep.Added != 0 || rep.Merged != 0 || rep.SkippedUnverifiedIdentityUnits != 1 {
				t.Fatalf("R4-P0-1 violation (apply=%v): CLI fell back to V2 instead of rejecting missing bound digest! rep=%+v", apply, rep)
			}
		}
		stCheck, err := store.OpenReadOnly(stateDir)
		if err != nil {
			t.Fatal(err)
		}
		if len(stCheck.S.Entries) != 0 {
			t.Fatalf("R4-P0-1 violation: V2 leaked into state (%d entries)", len(stCheck.S.Entries))
		}
	})

	t.Run("altered_verified_entries_rejected_by_full_payload_digest", func(t *testing.T) {
		stateDir := t.TempDir()
		if _, err := store.Open(stateDir); err != nil {
			t.Fatal(err)
		}
		hs, err := history.Open(stateDir)
		if err != nil {
			t.Fatal(err)
		}
		ak := history.ArchiveKeyFor("cli-alt-dm", "2025-09-03", "fp-alt")
		origEntry := &entry.Entry{
			ID:    curate.EntryID(entry.World, entry.Action, "Original safe projection.", ""),
			Facet: entry.World, Grain: entry.Action, Text: "Original safe projection.",
			Status: entry.Candidate, First: "2025-09-03", Last: "2025-09-03",
			Evidence: []entry.Evidence{{Source: entry.SrcChat, Ref: "chats/cli-alt-dm", Day: "2025-09-03", N: 1, Speaker: "我", Who: entry.WhoSelf, Quote: "Original safe projection.", Era: entry.EraHistory}},
		}
		origRaw := history.RawEntry{
			Key: ak, Chat: "cli-alt-dm", Day: "2025-09-03", At: "2026-12-01T00:00:00Z", Step: "daily", Prompt: "daily/25",
			Text: `{"facts":[],"observations":[]}`, LineWho: map[int]string{1: entry.WhoSelf},
			VerifiedQuotes:  []string{history.VerifiedQuoteDigest(1, "Original safe projection.")},
			PipelineVersion: "daily/25@rules/5", VerifiedEntries: []*entry.Entry{origEntry},
			SourceDays: []string{"2025-09-03"}, SourceDayFingerprints: map[string]string{"2025-09-03": "fp-alt"},
		}
		origDigest := history.ArchiveDigest(origRaw)

		// Tampered/different projection with IDENTICAL Key/At/Text/SourceDays/Fingerprints.
		alteredEntry := &entry.Entry{
			ID:    curate.EntryID(entry.World, entry.Action, "Altered projection same metadata.", ""),
			Facet: entry.World, Grain: entry.Action, Text: "Altered projection same metadata.",
			Status: entry.Candidate, First: "2025-09-03", Last: "2025-09-03",
			Evidence: []entry.Evidence{{Source: entry.SrcChat, Ref: "chats/cli-alt-dm", Day: "2025-09-03", N: 1, Speaker: "我", Who: entry.WhoSelf, Quote: "Altered projection same metadata.", Era: entry.EraHistory}},
		}
		alteredRaw := origRaw
		alteredRaw.VerifiedEntries = []*entry.Entry{alteredEntry}
		if history.ArchiveDigest(alteredRaw) == origDigest {
			t.Fatalf("R4-P1-1 violation: altering VerifiedEntries produced identical ArchiveDigest %s", origDigest)
		}
		arch, err := hs.RawArchive()
		if err != nil {
			t.Fatal(err)
		}
		if err := arch.Append("2025-09", alteredRaw); err != nil {
			t.Fatal(err)
		}
		if err := hs.ExtractDone().Append(history.ExtractDoneRecord{
			Key: history.QueueKey("cli-alt-dm", "2025-09-03", "fp-alt"), Chat: "cli-alt-dm", Day: "2025-09-03", Fingerprint: "fp-alt",
			Mode: "shadow", Prompt: "daily/25", At: "2026-12-01T00:00:00Z", Month: "2025-09", ArchiveKey: ak, ArchiveDigest: origDigest,
			SourceDays: []string{"2025-09-03"}, SourceDayFingerprints: map[string]string{"2025-09-03": "fp-alt"},
			ViaDailyPipeline: true,
		}); err != nil {
			t.Fatal(err)
		}
		cfg := curate.Defaults()
		cfgPath := filepath.Join(stateDir, "config.json")
		b, _ := json.Marshal(cfg)
		if err := os.WriteFile(cfgPath, b, 0o600); err != nil {
			t.Fatal(err)
		}
		rep, err := runHistoryReplayWithOptions(stateDir, "2025-09", historyReplayOptions{
			AsOf:       "2026-12-10",
			Apply:      true,
			ConfigPath: cfgPath,
		})
		if err != nil {
			t.Fatalf("CLI replay altered projection: %v", err)
		}
		if rep.Added != 0 || rep.Merged != 0 || rep.SkippedUnverifiedIdentityUnits != 1 {
			t.Fatalf("R4-P1-1 violation: altered VerifiedEntries matched old done digest! rep=%+v", rep)
		}
	})
}

func TestR4_P0_2_PhaseA2SplitCrashRecoversCrossDayFactShadowAndActive(t *testing.T) {
	for _, mode := range []string{curate.HistoryModeShadow, curate.HistoryModeActive} {
		t.Run("mode_"+mode, func(t *testing.T) {
			pinned := time.Date(2026, 12, 10, 2, 0, 0, 0, time.UTC)
			kbDir := t.TempDir()
			stateDir := t.TempDir()
			writeFile := func(rel, content string) {
				t.Helper()
				full := filepath.Join(kbDir, rel)
				if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(full, []byte(content), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			writeFile("owner.json", `{"name":"Orion","aliases":["Ori"]}`)
			writeFile("projects/proj-cedar/meta.json", `{"id":"proj-cedar","name":"Project Cedar"}`)
			writeFile("chats/a2-split-dm/meta.json", `{
				"id":"a2-split-dm",
				"source":"synth-im",
				"kind":"dm",
				"name":"A2 Split DM",
				"projects":["proj-cedar"],
				"messages":2,
				"last_at":"2025-10-02T11:00:00Z"
			}`)
			writeFile("chats/a2-split-dm/messages/2025-10-01.md", "- 10:00 我: Project Cedar uses Postgres for state and staging.\n")
			writeFile("chats/a2-split-dm/messages/2025-10-02.md", "- 11:00 我: Project Cedar deploys to harbor-west.\n")

			fx, err := kbsrc.LoadFixture(kbDir)
			if err != nil {
				t.Fatal(err)
			}
			kbr := history.NewKBSourceAdapter(fx)
			dayA, _ := kbr.ReadDay(t.Context(), "a2-split-dm", "2025-10-01")
			dayB, _ := kbr.ReadDay(t.Context(), "a2-split-dm", "2025-10-02")
			fpA := history.FingerprintDay("a2-split-dm", "2025-10-01", history.CanonicalDayLines(dayA.Messages), time.Time{}).Fingerprint
			fpB := history.FingerprintDay("a2-split-dm", "2025-10-02", history.CanonicalDayLines(dayB.Messages), time.Time{}).Fingerprint

			st, err := store.Open(stateDir)
			if err != nil {
				t.Fatal(err)
			}
			hs, err := history.Open(stateDir)
			if err != nil {
				t.Fatal(err)
			}
			itA := history.QueueItem{Chat: "a2-split-dm", Day: "2025-10-01", Fingerprint: fpA, Era: history.EraHistory, Source: "synth-im", Kind: history.QueueKindEnqueued}
			itB := history.QueueItem{Chat: "a2-split-dm", Day: "2025-10-02", Fingerprint: fpB, Era: history.EraHistory, Source: "synth-im", Kind: history.QueueKindEnqueued}
			for _, it := range []history.QueueItem{itA, itB} {
				if _, err := hs.TypedQueue().EnqueueIfNew(it); err != nil {
					t.Fatal(err)
				}
			}

			// Simulate Phase A writing BOTH Day A (empty) and Day B (cross-day fact
			// referencing both Day A and Day B), followed by a hard crash that wrote
			// ONLY Day A's done marker in Phase A2 (leaving Day B without a done marker!).
			packAt := "2026-12-10T02:00:00Z"
			srcDays := []string{"2025-10-01", "2025-10-02"}
			srcFPs := map[string]string{"2025-10-01": fpA, "2025-10-02": fpB}
			akA := history.ArchiveKeyFor(itA.Chat, itA.Day, itA.Fingerprint)
			akB := history.ArchiveKeyFor(itB.Chat, itB.Day, itB.Fingerprint)
			crossText := "Project Cedar deploys to harbor-west and uses Postgres."
			crossID := curate.EntryID(entry.World, entry.Action, crossText, "")
			crossEnt := &entry.Entry{
				ID: crossID, Facet: entry.World, Grain: entry.Action, Text: crossText,
				Status: entry.Candidate, First: "2025-10-01", Last: "2025-10-02",
				Evidence: []entry.Evidence{
					{Source: entry.SrcChat, Ref: "chats/a2-split-dm", Day: "2025-10-01", N: 1, Speaker: "我", Who: entry.WhoSelf, Quote: "Project Cedar uses Postgres for state", Era: entry.EraHistory},
					{Source: entry.SrcChat, Ref: "chats/a2-split-dm", Day: "2025-10-02", N: 1, Speaker: "我", Who: entry.WhoSelf, Quote: "Project Cedar deploys to harbor-west", Era: entry.EraHistory},
				},
			}
			rawA := history.RawEntry{
				Key: akA, Chat: itA.Chat, Day: itA.Day, At: packAt, Step: "daily", Prompt: "daily/25",
				Text: `{"facts":[],"observations":[]}`, PipelineVersion: "daily/25@rules/5",
				SourceDays: srcDays, SourceDayFingerprints: srcFPs,
			}
			rawB := history.RawEntry{
				Key: akB, Chat: itB.Chat, Day: itB.Day, At: packAt, Step: "daily", Prompt: "daily/25",
				Text: `{"facts":[],"observations":[]}`, PipelineVersion: "daily/25@rules/5",
				LineWho:       map[int]string{1: entry.WhoSelf},
				SourceLineWho: map[string]string{"2025-10-01#1": entry.WhoSelf},
				VerifiedQuotes: []string{
					history.VerifiedQuoteDigest(1, "Project Cedar deploys to harbor-west"),
				},
				VerifiedEntries: []*entry.Entry{crossEnt},
				SourceDays:      srcDays, SourceDayFingerprints: srcFPs,
			}
			arch, err := hs.RawArchive()
			if err != nil {
				t.Fatal(err)
			}
			if err := arch.Append("2025-10", rawA); err != nil {
				t.Fatal(err)
			}
			if err := arch.Append("2025-10", rawB); err != nil {
				t.Fatal(err)
			}
			// Only Day A's done marker survived the simulated Phase A2 crash!
			if err := hs.ExtractDone().Append(history.ExtractDoneRecord{
				Key: history.QueueKey(itA.Chat, itA.Day, itA.Fingerprint), Chat: itA.Chat, Day: itA.Day, Fingerprint: itA.Fingerprint,
				Mode: mode, Prompt: "daily/25", At: packAt, ExtractAt: packAt, Month: "2025-10", ArchiveKey: akA, ArchiveDigest: history.ArchiveDigest(rawA),
				SourceDays: srcDays, SourceDayFingerprints: srcFPs, ViaDailyPipeline: true,
			}); err != nil {
				t.Fatal(err)
			}

			// Restart RunHistoryExecute with Model FORBIDDEN (0 model calls!).
			cfg := curate.Defaults()
			cfg.Language = "en"
			cfg.HistoryLane.Enabled = true
			cfg.HistoryLane.Mode = mode
			cfg.HistoryLane.HistoryHorizon = "2026-03-01"
			cfg.HistoryLane.MemoryYieldMiB = 200

			a := newApp()
			a.c = &curate.Curator{Src: fx, St: st, Cfg: cfg, Loc: time.UTC, Now: func() time.Time { return pinned.Add(time.Minute) }}
			a.openLedger(st.Dir)
			t.Cleanup(a.Close)

			var modelCalls atomic.Int32
			a.histSeams = &historyRunSeams{
				Caller: &pipelineTestCaller{fn: func(_ context.Context, _ history.ContractRequest) (string, error) {
					modelCalls.Add(1)
					return "", os.ErrInvalid
				}},
				Now:          func() time.Time { return pinned.Add(time.Minute) },
				MemorySample: func() int64 { return 12 },
			}
			rep, err := a.RunHistoryExecute(t.Context())
			if err != nil {
				t.Fatalf("recovery RunHistoryExecute (%s): %v", mode, err)
			}
			if modelCalls.Load() != 0 {
				t.Fatalf("R4-P0-2 violation (%s): Day B fell back to single-day model call (%d) instead of recovering cross-day archive; rep=%+v", mode, modelCalls.Load(), rep)
			}
			// Day B must now have its own durable ArchiveDigest-bound done marker!
			hsCheck := history.OpenReadOnly(stateDir)
			recB, okB, derr := hsCheck.ExtractDone().Latest(itB.Chat, itB.Day, itB.Fingerprint)
			if derr != nil || !okB || recB.ArchiveDigest != history.ArchiveDigest(rawB) {
				t.Fatalf("R4-P0-2 violation (%s): Day B done marker missing or wrong digest after recovery: ok=%v err=%v rec=%+v", mode, okB, derr, recB)
			}
			if mode == curate.HistoryModeActive {
				st.Lock()
				ent := st.S.Entries[crossID]
				var ev []entry.Evidence
				if ent != nil {
					ev = st.S.EntryEvidence(ent)
				}
				st.Unlock()
				if ent == nil || len(ev) != 2 {
					t.Fatalf("R4-P0-2 violation (active): cross-day fact not fully recovered (ent=%v ev=%+v)", ent, ev)
				}
			} else {
				// Shadow: verify CLI replay with the newly persisted Day B done marker yields the full cross-day fact!
				cfgPath := filepath.Join(stateDir, "config.json")
				b, _ := json.Marshal(cfg)
				if err := os.WriteFile(cfgPath, b, 0o600); err != nil {
					t.Fatal(err)
				}
				cliRep, cerr := runHistoryReplayWithOptions(stateDir, "2025-10", historyReplayOptions{
					AsOf: "2026-12-10", Apply: false, ConfigPath: cfgPath, KBDir: kbDir,
				})
				if cerr != nil || cliRep.Added != 1 || len(cliRep.EntryIDsAdded) != 1 || cliRep.EntryIDsAdded[0] != crossID {
					t.Fatalf("R4-P0-2 violation (shadow): recovered Day B archive failed CLI replay: err=%v rep=%+v", cerr, cliRep)
				}
			}
		})
	}
}

func TestR4_P1_2_CLIReplayOverlapTwinNeverSplitsEntry(t *testing.T) {
	// Two genuinely distinct norm.Q IDs citing the exact same line with Jaccard >= 0.6
	// and different Scopes (project vs global). Runtime merges them into ONE entry;
	// subsequent CLI history-replay -apply MUST NOT split out a second entry (both
	// onto the already-populated store AND onto a fresh empty store)!
	textA := "Project Cedar deploys Postgres cluster to harbor-west primary"
	textB := "Project Cedar deploys Postgres cluster to harbor-west"
	idA := curate.EntryID(entry.World, entry.Action, textA, "")
	idB := curate.EntryID(entry.World, entry.Action, textB, "")
	if idA == idB {
		t.Fatalf("test setup error: expected distinct canonical IDs, both %s", idA)
	}
	evA := entry.Evidence{Source: entry.SrcChat, Ref: "chats/twin-dm", Day: "2025-08-10", N: 5, Speaker: "我", Who: entry.WhoSelf, Quote: "Project Cedar deploys Postgres cluster to harbor-west primary", Era: entry.EraHistory}
	evB := entry.Evidence{Source: entry.SrcChat, Ref: "chats/twin-dm", Day: "2025-08-10", N: 5, Speaker: "我", Who: entry.WhoSelf, Quote: "Project Cedar deploys Postgres cluster to harbor-west", Era: entry.EraHistory}
	candA := &entry.Entry{
		ID: idA, Facet: entry.World, Grain: entry.Action, Text: textA,
		Status: entry.Candidate, First: "2025-08-10", Last: "2025-08-10",
		Scopes:   []entry.Scope{{Kind: "project", Name: "proj-cedar"}},
		Evidence: []entry.Evidence{evA},
	}
	candB := &entry.Entry{
		ID: idB, Facet: entry.World, Grain: entry.Action, Text: textB,
		Status: entry.Candidate, First: "2025-08-10", Last: "2025-08-10",
		Scopes:   []entry.Scope{{Kind: "global"}},
		Evidence: []entry.Evidence{evB},
	}

	// 1. Runtime merges candA + candB into 1 entry via ObserveHistoryLockedWithPreStage.
	stateDir := t.TempDir()
	st, err := store.Open(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	cur := &curate.Curator{St: st, Cfg: curate.Defaults(), Loc: time.UTC, Now: func() time.Time {
		return time.Date(2026, 12, 10, 2, 0, 0, 0, time.UTC)
	}}
	st.Lock()
	if _, err := cur.ObserveHistoryLockedWithPreStage([]*entry.Entry{candA.Clone(), candB.Clone()}, "history-twin", nil); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	if err := st.Save(); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	runtimeCount := len(st.S.Entries)
	st.Unlock()
	if runtimeCount != 1 {
		t.Fatalf("setup check: runtime should have merged overlap twin into 1 entry, got %d", runtimeCount)
	}

	// Write the pre-observe archive row carrying BOTH [candA, candB] (just like executeFreshPack).
	writeArchive := func(dir string) string {
		t.Helper()
		hs, err := history.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		ak := history.ArchiveKeyFor("twin-dm", "2025-08-10", "fp-twin")
		rawEnt := history.RawEntry{
			Key: ak, Chat: "twin-dm", Day: "2025-08-10", At: "2026-12-01T00:00:00Z", Step: "daily", Prompt: "daily/25",
			Text: `{"facts":[],"observations":[]}`, LineWho: map[int]string{5: entry.WhoSelf},
			VerifiedQuotes: []string{
				history.VerifiedQuoteDigest(5, evA.Quote),
				history.VerifiedQuoteDigest(5, evB.Quote),
			},
			PipelineVersion: "daily/25@rules/5",
			VerifiedEntries: []*entry.Entry{candA.Clone(), candB.Clone()},
		}
		arch, err := hs.RawArchive()
		if err != nil {
			t.Fatal(err)
		}
		if err := arch.Append("2025-08", rawEnt); err != nil {
			t.Fatal(err)
		}
		if err := hs.ExtractDone().Append(history.ExtractDoneRecord{
			Key: history.QueueKey("twin-dm", "2025-08-10", "fp-twin"), Chat: "twin-dm", Day: "2025-08-10", Fingerprint: "fp-twin",
			Mode: "active", Prompt: "daily/25", At: "2026-12-01T00:00:00Z", Month: "2025-08", ArchiveKey: ak, ArchiveDigest: history.ArchiveDigest(rawEnt),
			ViaDailyPipeline: true,
		}); err != nil {
			t.Fatal(err)
		}
		cfg := curate.Defaults()
		cfgPath := filepath.Join(dir, "config.json")
		b, _ := json.Marshal(cfg)
		if err := os.WriteFile(cfgPath, b, 0o600); err != nil {
			t.Fatal(err)
		}
		return cfgPath
	}

	// 1a. CLI history-replay -apply onto the already-populated store MUST NOT split!
	cfgPath1 := writeArchive(stateDir)
	rep1, err := runHistoryReplayWithOptions(stateDir, "2025-08", historyReplayOptions{
		AsOf: "2026-12-10", Apply: true, ConfigPath: cfgPath1,
	})
	if err != nil {
		t.Fatalf("CLI replay -apply onto populated store: %v", err)
	}
	stAfter1, err := store.OpenReadOnly(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(stAfter1.S.Entries) != 1 {
		t.Fatalf("R4-P1-2 violation: CLI replay split overlap twin on populated store (%d entries, rep=%+v)", len(stAfter1.S.Entries), rep1)
	}
	if rep1.Added != 0 {
		t.Fatalf("R4-P1-2 violation: expected Added=0 on populated store, got %+v", rep1)
	}

	// 2. CLI history-replay -apply onto a FRESH empty store MUST also merge into 1 entry (not 2)!
	freshDir := t.TempDir()
	if _, err := store.Open(freshDir); err != nil {
		t.Fatal(err)
	}
	cfgPath2 := writeArchive(freshDir)
	rep2, err := runHistoryReplayWithOptions(freshDir, "2025-08", historyReplayOptions{
		AsOf: "2026-12-10", Apply: true, ConfigPath: cfgPath2,
	})
	if err != nil {
		t.Fatalf("CLI replay -apply onto fresh store: %v", err)
	}
	stAfter2, err := store.OpenReadOnly(freshDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(stAfter2.S.Entries) != 1 || rep2.Added != 1 {
		t.Fatalf("R4-P1-2 violation: CLI replay onto fresh store split overlap twin into %d entries (rep=%+v)", len(stAfter2.S.Entries), rep2)
	}
	onlyEnt := stAfter2.S.Entries[idA]
	if onlyEnt == nil {
		t.Fatalf("R4-P1-2 violation: expected merged entry %s, got keys %v", idA, stAfter2.S.Entries)
	}
	if len(stAfter2.S.EntryEvidence(onlyEnt)) != 2 {
		t.Fatalf("R4-P1-2 violation: expected merged entry to carry both evidence rows, got %d", len(stAfter2.S.EntryEvidence(onlyEnt)))
	}
}

func TestR5_P0_1_ShadowA2SplitThenSwitchToActiveMaxConcurrency1RecoversCrossDayFact(t *testing.T) {
	// R5-P0-1 regression: Shadow packs A+B at T1, A2 crashes leaving ONLY Day A's
	// shadow done marker. Next round switches to Active with MaxConcurrency=1 at T2:
	// Day A replays FIRST (appending a new mode="active" done marker at At=T2 while
	// preserving immutable ExtractAt=T1!), and Day B runs second in the SAME round
	// and MUST still find peer Day A via EffectiveExtractAt()==T1 and recover the
	// full cross-day fact with 0 model calls!
	pinned := time.Date(2026, 12, 10, 2, 0, 0, 0, time.UTC)
	kbDir := t.TempDir()
	stateDir := t.TempDir()
	writeFile := func(rel, content string) {
		t.Helper()
		full := filepath.Join(kbDir, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeFile("owner.json", `{"name":"Orion","aliases":["Ori"]}`)
	writeFile("projects/proj-cedar/meta.json", `{"id":"proj-cedar","name":"Project Cedar"}`)
	writeFile("chats/r5p01-dm/meta.json", `{
		"id":"r5p01-dm",
		"source":"synth-im",
		"kind":"dm",
		"name":"R5P01 Cross Mode DM",
		"projects":["proj-cedar"],
		"messages":2,
		"last_at":"2025-10-02T11:00:00Z"
	}`)
	writeFile("chats/r5p01-dm/messages/2025-10-01.md", "- 10:00 我: Project Cedar uses Postgres for state and staging.\n")
	writeFile("chats/r5p01-dm/messages/2025-10-02.md", "- 11:00 我: Project Cedar deploys to harbor-west.\n")

	fx, err := kbsrc.LoadFixture(kbDir)
	if err != nil {
		t.Fatal(err)
	}
	kbr := history.NewKBSourceAdapter(fx)
	dayA, _ := kbr.ReadDay(t.Context(), "r5p01-dm", "2025-10-01")
	dayB, _ := kbr.ReadDay(t.Context(), "r5p01-dm", "2025-10-02")
	fpA := history.FingerprintDay("r5p01-dm", "2025-10-01", history.CanonicalDayLines(dayA.Messages), time.Time{}).Fingerprint
	fpB := history.FingerprintDay("r5p01-dm", "2025-10-02", history.CanonicalDayLines(dayB.Messages), time.Time{}).Fingerprint

	st, err := store.Open(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	hs, err := history.Open(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	itA := history.QueueItem{Chat: "r5p01-dm", Day: "2025-10-01", Fingerprint: fpA, Era: history.EraHistory, Source: "synth-im", Kind: history.QueueKindEnqueued}
	itB := history.QueueItem{Chat: "r5p01-dm", Day: "2025-10-02", Fingerprint: fpB, Era: history.EraHistory, Source: "synth-im", Kind: history.QueueKindEnqueued}
	for _, it := range []history.QueueItem{itA, itB} {
		if _, err := hs.TypedQueue().EnqueueIfNew(it); err != nil {
			t.Fatal(err)
		}
	}

	packAt := pinned.Format(time.RFC3339Nano)
	srcDays := []string{"2025-10-01", "2025-10-02"}
	srcFPs := map[string]string{"2025-10-01": fpA, "2025-10-02": fpB}
	akA := history.ArchiveKeyFor(itA.Chat, itA.Day, itA.Fingerprint)
	akB := history.ArchiveKeyFor(itB.Chat, itB.Day, itB.Fingerprint)
	crossText := "Project Cedar deploys to harbor-west and uses Postgres."
	crossID := curate.EntryID(entry.World, entry.Action, crossText, "")
	crossEnt := &entry.Entry{
		ID: crossID, Facet: entry.World, Grain: entry.Action, Text: crossText,
		Status: entry.Candidate, First: "2025-10-01", Last: "2025-10-02",
		Evidence: []entry.Evidence{
			{Source: entry.SrcChat, Ref: "chats/r5p01-dm", Day: "2025-10-01", N: 1, Speaker: "我", Who: entry.WhoSelf, Quote: "Project Cedar uses Postgres for state", Era: entry.EraHistory},
			{Source: entry.SrcChat, Ref: "chats/r5p01-dm", Day: "2025-10-02", N: 1, Speaker: "我", Who: entry.WhoSelf, Quote: "Project Cedar deploys to harbor-west", Era: entry.EraHistory},
		},
	}
	rawA := history.RawEntry{
		Key: akA, Chat: itA.Chat, Day: itA.Day, At: packAt, Step: "daily", Prompt: "daily/25",
		Text: `{"facts":[],"observations":[]}`, PipelineVersion: "daily/25@rules/5",
		SourceDays: srcDays, SourceDayFingerprints: srcFPs,
	}
	rawB := history.RawEntry{
		Key: akB, Chat: itB.Chat, Day: itB.Day, At: packAt, Step: "daily", Prompt: "daily/25",
		Text: `{"facts":[],"observations":[]}`, PipelineVersion: "daily/25@rules/5",
		LineWho: map[int]string{1: entry.WhoSelf}, SourceLineWho: map[string]string{"2025-10-01#1": entry.WhoSelf},
		VerifiedQuotes:  []string{history.VerifiedQuoteDigest(1, "Project Cedar deploys to harbor-west")},
		VerifiedEntries: []*entry.Entry{crossEnt},
		SourceDays:      srcDays, SourceDayFingerprints: srcFPs,
	}
	arch, err := hs.RawArchive()
	if err != nil {
		t.Fatal(err)
	}
	if err := arch.Append("2025-10", rawA); err != nil {
		t.Fatal(err)
	}
	if err := arch.Append("2025-10", rawB); err != nil {
		t.Fatal(err)
	}
	// Shadow A2 left ONLY Day A's shadow done marker (even testing legacy marker without ExtractAt!).
	if err := hs.ExtractDone().Append(history.ExtractDoneRecord{
		Key: history.QueueKey(itA.Chat, itA.Day, itA.Fingerprint), Chat: itA.Chat, Day: itA.Day, Fingerprint: itA.Fingerprint,
		Mode: curate.HistoryModeShadow, Prompt: "daily/25", At: packAt, Month: "2025-10", ArchiveKey: akA, ArchiveDigest: history.ArchiveDigest(rawA),
		SourceDays: srcDays, SourceDayFingerprints: srcFPs, ViaDailyPipeline: true,
	}); err != nil {
		t.Fatal(err)
	}

	// Switch to Active mode at T2 = pinned + 10m with MaxConcurrency=1 and Model forbidden!
	cfg := curate.Defaults()
	cfg.Language = "en"
	cfg.HistoryLane.Enabled = true
	cfg.HistoryLane.Mode = curate.HistoryModeActive
	cfg.HistoryLane.HistoryHorizon = "2026-03-01"
	cfg.HistoryLane.MaxConcurrency = 1
	cfg.HistoryLane.MemoryYieldMiB = 200

	t2 := pinned.Add(10 * time.Minute)
	a := newApp()
	a.c = &curate.Curator{Src: fx, St: st, Cfg: cfg, Loc: time.UTC, Now: func() time.Time { return t2 }}
	a.openLedger(st.Dir)
	t.Cleanup(a.Close)

	var modelCalls atomic.Int32
	a.histSeams = &historyRunSeams{
		Caller: &pipelineTestCaller{fn: func(_ context.Context, _ history.ContractRequest) (string, error) {
			modelCalls.Add(1)
			return "", os.ErrInvalid
		}},
		Now:          func() time.Time { return t2 },
		MemorySample: func() int64 { return 12 },
	}
	rep, err := a.RunHistoryExecute(t.Context())
	if err != nil {
		t.Fatalf("Active recovery after Shadow A2 split: %v", err)
	}
	if modelCalls.Load() != 0 || rep.Replayed != 2 || rep.Acked != 2 {
		t.Fatalf("R5-P0-1 violation: Shadow->Active (MaxConcurrency=1) failed cross-day peer recovery! modelCalls=%d rep=%+v", modelCalls.Load(), rep)
	}
	// Verify Day A's updated active done marker preserved immutable ExtractAt==packAt!
	hsCheck := history.OpenReadOnly(stateDir)
	recA, okA, derr := hsCheck.ExtractDone().Latest(itA.Chat, itA.Day, itA.Fingerprint)
	if derr != nil || !okA || recA.Mode != curate.HistoryModeActive || recA.EffectiveExtractAt() != packAt {
		t.Fatalf("R5-P0-1 violation: Day A active done marker did not preserve ExtractAt=%q: rec=%+v", packAt, recA)
	}
	st.Lock()
	ent := st.S.Entries[crossID]
	var ev []entry.Evidence
	if ent != nil {
		ev = st.S.EntryEvidence(ent)
	}
	st.Unlock()
	if ent == nil || len(ev) != 2 {
		t.Fatalf("R5-P0-1 violation: cross-day fact lost across Shadow->Active switch (ent=%v ev=%+v)", ent, ev)
	}
}

func TestR5_P1_2_LegacyH3ArchiveNeverTriggersOverlapTwinMerge(t *testing.T) {
	// R5-P1-2 regression: legacy h3- archive (PipelineVersion == "", ViaDailyPipeline == false)
	// carrying two distinct observations citing the same line with high text similarity MUST
	// keep BOTH distinct h3- entries (never merged by DailyPipeline overlap-twin logic) in
	// BOTH CLI history-replay -apply and runtime commit!
	stateDir := t.TempDir()
	st, err := store.Open(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	hs, err := history.Open(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	q1 := "Project Cedar deploys Postgres cluster to harbor-west primary"
	q2 := "Project Cedar deploys Postgres cluster to harbor-west"
	legacyRawJSON := `{
		"observations": [
			{"facet":"world","type":"deploy","subject":"proj-cedar","text":"` + q1 + `","domain":"work","kind":"state","ctx":"real","evidence":[{"n":1,"quote":"` + q1 + `","speaker":"Me"}]},
			{"facet":"world","type":"backup","subject":"proj-backup","text":"` + q2 + `","domain":"work","kind":"state","ctx":"real","evidence":[{"n":1,"quote":"` + q2 + `","speaker":"Me"}]}
		],
		"facts": []
	}`
	ak := history.ArchiveKeyFor("legacy-h3-dm", "2025-07-10", "fp-leg-h3")
	re := history.RawEntry{
		Key: ak, Chat: "legacy-h3-dm", Day: "2025-07-10", At: "2026-12-01T00:00:00Z", Step: "daily", Prompt: "daily/21",
		Text:    legacyRawJSON, // PipelineVersion == "" => legacy h3- archive!
		LineWho: map[int]string{1: entry.WhoSelf}, LineSpeaker: map[int]string{1: "Me"},
		VerifiedQuotes: []string{
			history.VerifiedQuoteDigest(1, q1),
			history.VerifiedQuoteDigest(1, q2),
		},
	}
	arch, err := hs.RawArchive()
	if err != nil {
		t.Fatal(err)
	}
	if err := arch.Append("2025-07", re); err != nil {
		t.Fatal(err)
	}
	if err := hs.ExtractDone().Append(history.ExtractDoneRecord{
		Key: history.QueueKey("legacy-h3-dm", "2025-07-10", "fp-leg-h3"), Chat: "legacy-h3-dm", Day: "2025-07-10", Fingerprint: "fp-leg-h3",
		Mode: "shadow", Prompt: "daily/21", At: "2026-12-01T00:00:00Z", Month: "2025-07", ArchiveKey: ak, ArchiveDigest: history.ArchiveDigest(re),
	}); err != nil {
		t.Fatal(err)
	}
	st.Close()

	cfg := curate.Defaults()
	cfgPath := filepath.Join(stateDir, "config.json")
	b, _ := json.Marshal(cfg)
	if err := os.WriteFile(cfgPath, b, 0o600); err != nil {
		t.Fatal(err)
	}
	rep, err := runHistoryReplayWithOptions(stateDir, "2025-07", historyReplayOptions{
		AsOf: "2026-12-10", Apply: true, ConfigPath: cfgPath,
	})
	if err != nil {
		t.Fatalf("CLI replay legacy h3- archive: %v", err)
	}
	if rep.Added != 2 {
		t.Fatalf("R5-P1-2 violation: legacy h3- archive merged distinct observations via overlap twin! added=%d rep=%+v", rep.Added, rep)
	}
	stAfter, err := store.OpenReadOnly(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(stAfter.S.Entries) != 2 {
		t.Fatalf("R5-P1-2 violation: expected 2 distinct legacy h3- entries, got %d", len(stAfter.S.Entries))
	}
	for id := range stAfter.S.Entries {
		if !strings.HasPrefix(id, "h3-") {
			t.Fatalf("R5-P1-2 violation: legacy archive produced non-h3 ID %q", id)
		}
	}
}

type pipelineTestCaller struct {
	fn func(ctx context.Context, req history.ContractRequest) (string, error)
}

func (p *pipelineTestCaller) CallContract(ctx context.Context, req history.ContractRequest) (string, error) {
	return p.fn(ctx, req)
}
