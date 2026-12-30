package history

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/schema"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestRunExecuteGroupChatCarriesSpeakerAndChatContext(t *testing.T) {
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

	writeFile("owner.json", `{"name":"Synthetic Owner","aliases":["SynthOwn"],"handles":[{"kind":"email","value":"owner@example.com"}]}`)
	writeFile("people/p-bob/meta.json", `{"id":"p-bob","name":"Bob Fixture","aliases":["Bobby"]}`)
	writeFile("people/p-carol/meta.json", `{"id":"p-carol","name":"Carol Fixture"}`)
	writeFile("projects/proj-alpha/meta.json", `{"id":"proj-alpha","name":"Alpha Project"}`)
	writeFile("chats/lark-group-1/meta.json", `{
  "id": "lark-group-1",
  "source": "lark",
  "kind": "group",
  "name": "Alpha Engineering Group",
  "people": ["p-bob", "p-carol"],
  "projects": ["proj-alpha"],
  "messages": 5,
  "last_at": "2024-05-10T10:00:00Z"
}`)
	writeFile("chats/lark-group-1/messages/2024-05-10.md",
		"- 09:00 我: Let's ship Alpha Project on Friday.\n"+
			"- 09:01 Bob Fixture: I moved to North Harbor last month.\n"+
			"- 09:02 Bobby: My preferred editor is SynthEdit.\n"+
			"- 09:03 Carol Fixture: Agreed, let's check with Bob Fixture.\n"+
			"- 09:04 MysteryGuest: Joining late.\n",
	)

	fx, err := kbsrc.LoadFixture(root)
	if err != nil {
		t.Fatalf("LoadFixture: %v", err)
	}
	hs, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	q := hs.TypedQueue()
	it := QueueItem{
		Chat: "lark-group-1", Day: "2024-05-10", Fingerprint: "fp-group-1",
		Source: "lark", Era: EraHistory, Batch: "unit-test",
	}
	if _, err := q.EnqueueIfNew(it); err != nil {
		t.Fatal(err)
	}

	caller := &fakeCaller{answer: `{"summary":[],"facts":[],"mentions":[],"assertions":[],"observations":[]}`}
	cfg := DefaultExecConfig()
	cfg.Mode = ModeShadow
	cfg.Now = fixedClock()
	cfg.Model = caller
	cfg.MaxUnitsPerRun = 5
	cfg.MemorySample = func() int64 { return 100 }

	rep, err := RunExecute(context.Background(), ExecDeps{
		Store:  hs,
		KB:     NewKBSourceAdapter(fx),
		Queue:  q,
		Config: cfg,
	})
	if err != nil {
		t.Fatalf("RunExecute: %v", err)
	}
	if rep.ModelCalls != 1 || rep.Shadow != 1 {
		t.Fatalf("unexpected report: %+v", rep)
	}

	req := onlyRequest(t, caller)
	var in schema.DailyInput
	if err := json.Unmarshal([]byte(req.UserJSON), &in); err != nil {
		t.Fatalf("unmarshal UserJSON: %v", err)
	}

	if in.ChatName != "Alpha Engineering Group" {
		t.Errorf("ChatName = %q, want %q", in.ChatName, "Alpha Engineering Group")
	}
	if in.Kind != "group" {
		t.Errorf("Kind = %q, want %q", in.Kind, "group")
	}
	if !slices.Contains(in.Owner, "Synthetic Owner") || !slices.Contains(in.Owner, "SynthOwn") {
		t.Errorf("Owner = %v, want to include Synthetic Owner and SynthOwn", in.Owner)
	}
	if len(in.Lines) != 5 {
		t.Fatalf("len(Lines) = %d, want 5", len(in.Lines))
	}
	wantWho := []string{entry.WhoSelf, "person:p-bob", "person:p-bob", "person:p-carol", ""}
	for i, want := range wantWho {
		if in.Lines[i].Who != want {
			t.Errorf("Lines[%d] (%s) Who = %q, want %q", i, in.Lines[i].Speaker, in.Lines[i].Who, want)
		}
	}

	knownByID := map[string]schema.Entity{}
	for _, ent := range in.Known {
		knownByID[ent.ID] = ent
	}
	if ent, ok := knownByID["people/p-bob"]; !ok || ent.Type != "person" || ent.Name != "Bob Fixture" {
		t.Errorf("known missing people/p-bob: %+v", in.Known)
	}
	if ent, ok := knownByID["people/p-carol"]; !ok || ent.Type != "person" || ent.Name != "Carol Fixture" {
		t.Errorf("known missing people/p-carol: %+v", in.Known)
	}
	if ent, ok := knownByID["projects/proj-alpha"]; !ok || ent.Type != "project" || ent.Name != "Alpha Project" {
		t.Errorf("known missing projects/proj-alpha: %+v", in.Known)
	}
	if ent, ok := knownByID["chats/lark-group-1"]; !ok || ent.Type != "chat" || ent.Name != "Alpha Engineering Group" {
		t.Errorf("known missing chats/lark-group-1: %+v", in.Known)
	}
}

func TestRunExecuteMissingMetadataDegradesGracefully(t *testing.T) {
	hs, kb, q, items := setupExecutorStore(t, 1)
	kb.addDay(items[0].Chat, items[0].Day, []string{
		"09:00 我: Self line without chat meta.",
		"09:01 Colleague: Other speaker without chat meta.",
	}, "")

	caller := &fakeCaller{answer: `{"summary":[],"facts":[],"mentions":[],"assertions":[],"observations":[]}`}
	cfg := DefaultExecConfig()
	cfg.Mode = ModeShadow
	cfg.Now = fixedClock()
	cfg.Model = caller
	cfg.MaxUnitsPerRun = 5
	cfg.MemorySample = func() int64 { return 100 }

	rep, err := RunExecute(context.Background(), ExecDeps{
		Store:  hs,
		KB:     kb,
		Queue:  q,
		Config: cfg,
	})
	if err != nil {
		t.Fatalf("RunExecute: %v", err)
	}
	if rep.ModelCalls != 1 || len(rep.Errors) != 0 {
		t.Fatalf("unexpected report: %+v", rep)
	}
	req := onlyRequest(t, caller)
	var in schema.DailyInput
	if err := json.Unmarshal([]byte(req.UserJSON), &in); err != nil {
		t.Fatalf("unmarshal UserJSON: %v", err)
	}
	if in.ChatName != items[0].Chat {
		t.Errorf("fallback ChatName = %q, want %q", in.ChatName, items[0].Chat)
	}
	if len(in.Lines) != 2 {
		t.Fatalf("len(Lines) = %d, want 2", len(in.Lines))
	}
	if in.Lines[0].Who != entry.WhoSelf {
		t.Errorf("self line Who = %q, want %q", in.Lines[0].Who, entry.WhoSelf)
	}
	if in.Lines[1].Who != "" {
		t.Errorf("unknown speaker Who = %q, want empty", in.Lines[1].Who)
	}
}

func TestRunExecuteEndToEndFactsArchiveAndReplay(t *testing.T) {
	hs, kb, q, items := setupExecutorStore(t, 1)
	it := items[0]
	kb.addDay(it.Chat, it.Day, []string{"09:00 我: Project Lantern migrated to Postgres."}, "")

	const answer = `{
	  "summary": [],
	  "facts": [
	    {
	      "claim": "Project Lantern migrated to Postgres.",
	      "about": "projects/lantern",
	      "when": "2010-01-01",
	      "kind": "decision",
	      "moment": "kb_lookup",
	      "impact": "state the database used by Project Lantern",
	      "impact_object": "Project Lantern",
	      "domain": "work",
	      "confidence": "high",
	      "evidence": [{"n": 1, "quote": "Project Lantern migrated to Postgres.", "speaker": "Me"}]
	    },
	    {"claim": 12345}
	  ],
	  "mentions": [],
	  "assertions": [],
	  "observations": []
	}`
	caller := &fakeCaller{answer: answer}
	sink := &memorySink{}
	cfg := DefaultExecConfig()
	cfg.Mode = ModePilot
	cfg.Now = fixedClock()
	cfg.Model = caller
	cfg.Sink = sink
	cfg.MaxUnitsPerRun = 5
	cfg.MemorySample = func() int64 { return 100 }

	rep, err := RunExecute(context.Background(), ExecDeps{Store: hs, KB: kb, Queue: q, Config: cfg})
	if err != nil {
		t.Fatalf("RunExecute: %v", err)
	}
	if rep.Processed != 1 || rep.Archived != 1 || rep.EntriesProduced != 1 || rep.Acked != 1 {
		t.Fatalf("unexpected execute report: %+v", rep)
	}
	doneRec, ok, err := hs.ExtractDone().Latest(it.Chat, it.Day, it.Fingerprint)
	if err != nil || !ok || doneRec.Facts != 2 || doneRec.Entries != 1 {
		t.Fatalf("done record = (%+v, ok=%v, err=%v), want Facts=2 Entries=1", doneRec, ok, err)
	}
	commits := sink.snapshot()
	if len(commits) != 1 || len(commits[0].Entries) != 1 {
		t.Fatalf("commits = %+v", commits)
	}
	execID := commits[0].Entries[0].ID

	// Zero-model replay must reproduce the exact same fact entry ID and invariants.
	replayRep, err := ReplayArchiveMonth(context.Background(), hs, it.Day[:7], ReplayOptions{AsOf: "2026-12-05"})
	if err != nil {
		t.Fatalf("ReplayArchiveMonth: %v", err)
	}
	if replayRep.ModelCalls != 0 || replayRep.Facts != 2 || replayRep.Entries != 1 {
		t.Fatalf("replay report = %+v", replayRep)
	}
	replayed := replayRep.ProjectionsOut[0].Entries[0]
	if replayed.ID != execID || replayed.Facet != entry.World || replayed.Status != entry.Candidate || replayed.Count != 0 {
		t.Fatalf("replayed fact mismatch: id=%s (want %s) facet=%q status=%q count=%d",
			replayed.ID, execID, replayed.Facet, replayed.Status, replayed.Count)
	}
}

func TestRunExecuteOwnerAliasesAndPrivacySafeKnownEntities(t *testing.T) {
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
	writeFile("people/p-secret-id/meta.json", `{"id":"p-secret-id","name":"Neutral Alias"}`)
	writeFile("people/p-secret-name/meta.json", `{"id":"p-secret-name","name":"Secret Contact","aliases":["SecretNick"]}`)
	writeFile("people/p-public/meta.json", `{"id":"p-public","name":"Public Peer"}`)
	writeFile("projects/proj-secret-id/meta.json", `{"id":"proj-secret-id","name":"Neutral Project"}`)
	writeFile("projects/proj-public/meta.json", `{"id":"proj-public","name":"Public Project"}`)
	writeFile("chats/lark-group-priv/meta.json", `{
  "id": "lark-group-priv",
  "source": "lark",
  "kind": "group",
  "name": "Secret Room Name",
  "people": ["p-secret-id", "p-secret-name", "p-public"],
  "projects": ["proj-secret-id", "proj-public"],
  "messages": 4,
  "last_at": "2024-05-11T10:00:00Z"
}`)
	writeFile("chats/lark-group-priv/messages/2024-05-11.md",
		"- 09:00 AliasSelf: I review diffs before pushing.\n"+
			"- 09:01 Public Peer: Sounds good.\n"+
			"- 09:02 Neutral Alias: Checking build queue.\n"+
			"- 09:03 Public Peer: Mentioned Neutral Alias on Public Project.\n",
	)

	fx, err := kbsrc.LoadFixture(root)
	if err != nil {
		t.Fatal(err)
	}
	hs, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	q := hs.TypedQueue()
	it := QueueItem{
		Chat: "lark-group-priv", Day: "2024-05-11", Fingerprint: "fp-group-priv",
		Source: "lark", Era: EraHistory, Batch: "unit-test",
	}
	if _, err := q.EnqueueIfNew(it); err != nil {
		t.Fatal(err)
	}
	caller := &fakeCaller{answer: `{"summary":[],"facts":[],"mentions":[],"assertions":[],"observations":[]}`}
	cfg := DefaultExecConfig()
	cfg.Mode = ModeShadow
	cfg.Now = fixedClock()
	cfg.Model = caller
	cfg.OwnerAliases = []string{"AliasSelf"}
	cfg.PrivacyKeywords = []string{"Secret"}
	cfg.MemorySample = func() int64 { return 100 }

	if _, err := RunExecute(context.Background(), ExecDeps{
		Store:  hs,
		KB:     NewKBSourceAdapter(fx),
		Queue:  q,
		Config: cfg,
	}); err != nil {
		t.Fatalf("RunExecute: %v", err)
	}
	req := onlyRequest(t, caller)
	if !json.Valid([]byte(req.UserJSON)) {
		t.Fatalf("invalid UserJSON: %s", req.UserJSON)
	}
	if strings.Contains(strings.ToLower(req.UserJSON), "secret") {
		t.Fatalf("privacy keyword leaked into UserJSON: %s", req.UserJSON)
	}
	var in schema.DailyInput
	if err := json.Unmarshal([]byte(req.UserJSON), &in); err != nil {
		t.Fatal(err)
	}
	if in.ChatName != "" {
		t.Errorf("private ChatName leaked: %q", in.ChatName)
	}
	if in.Kind != "group" {
		t.Errorf("Kind = %q, want group", in.Kind)
	}
	if !slices.Contains(in.Owner, "AliasSelf") {
		t.Errorf("Owner = %v, want AliasSelf", in.Owner)
	}
	if len(in.Lines) != 4 {
		t.Fatalf("len(Lines) = %d, want 4", len(in.Lines))
	}
	if in.Lines[0].Who != entry.WhoSelf || in.Lines[1].Who != "person:p-public" || in.Lines[2].Who != "" {
		t.Errorf("speaker attribution/redaction wrong: %+v", in.Lines)
	}
}

func TestPolicyChangeReplayRejectsMetadataBearingArchive(t *testing.T) {
	cases := []struct {
		name     string
		keywords []string
	}{
		{name: "chat_display_name", keywords: []string{"Alpha Engineering"}},
		{name: "member_name", keywords: []string{"Bob Fixture"}},
		{name: "member_id", keywords: []string{"p-bob"}},
		{name: "project_id", keywords: []string{"proj-alpha"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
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
			writeFile("owner.json", `{"name":"Synthetic Owner"}`)
			writeFile("people/p-bob/meta.json", `{"id":"p-bob","name":"Bob Fixture"}`)
			writeFile("projects/proj-alpha/meta.json", `{"id":"proj-alpha","name":"Alpha Project"}`)
			writeFile("chats/lark-policy-1/meta.json", `{
  "id": "lark-policy-1",
  "source": "lark",
  "kind": "group",
  "name": "Alpha Engineering Group",
  "people": ["p-bob"],
  "projects": ["proj-alpha"],
  "messages": 1,
  "last_at": "2024-05-12T10:00:00Z"
}`)
			writeFile("chats/lark-policy-1/messages/2024-05-12.md", "- 09:00 我: Clean public status update.\n")

			fx, err := kbsrc.LoadFixture(root)
			if err != nil {
				t.Fatal(err)
			}
			hs, err := Open(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			q := hs.TypedQueue()
			it := QueueItem{
				Chat: "lark-policy-1", Day: "2024-05-12", Fingerprint: "fp-policy-1",
				Source: "lark", Era: EraHistory, Batch: "unit-test",
			}
			if _, err := q.EnqueueIfNew(it); err != nil {
				t.Fatal(err)
			}

			// Round 1: shadow archive created WITH ChatName/Known context and NO privacy keywords.
			seedCfg := DefaultExecConfig()
			seedCfg.Mode = ModeShadow
			seedCfg.Now = fixedClock()
			seedCfg.Model = &fakeCaller{answer: synthEduAnswer}
			seedCfg.MemorySample = func() int64 { return 100 }
			seedRep, err := RunExecute(context.Background(), ExecDeps{
				Store: hs, KB: NewKBSourceAdapter(fx), Queue: q, Config: seedCfg,
			})
			if err != nil || seedRep.DoneMarked != 1 {
				t.Fatalf("seed shadow run = %+v, err=%v", seedRep, err)
			}
			rec, ok, err := hs.ExtractDone().Latest(it.Chat, it.Day, it.Fingerprint)
			if err != nil || !ok || !rec.InputHasContext {
				t.Fatalf("seed done record missing InputHasContext: (%+v, ok=%v, err=%v)", rec, ok, err)
			}

			// Round 2: privacy policy adds a keyword matching metadata sent into round 1 -> must fail closed.
			replayCaller := &fakeCaller{failIfCalled: true}
			replaySink := &memorySink{}
			replayCfg := DefaultExecConfig()
			replayCfg.Mode = ModePilot
			replayCfg.Now = fixedClock()
			replayCfg.Model = replayCaller
			replayCfg.Sink = replaySink
			replayCfg.PrivacyKeywords = tc.keywords
			replayCfg.MemorySample = func() int64 { return 100 }
			rep, err := RunExecute(context.Background(), ExecDeps{
				Store: hs, KB: NewKBSourceAdapter(fx), Queue: q, Config: replayCfg,
			})
			if err != nil {
				t.Fatalf("replay run: %v", err)
			}
			if rep.SkippedUnsafeArchive != 1 || rep.Replayed != 0 || rep.Committed != 0 || rep.ModelCalls != 0 {
				t.Fatalf("policy-changed metadata archive must fail closed: %+v", rep)
			}
			if len(replaySink.snapshot()) != 0 {
				t.Fatalf("unsafe metadata archive committed %d projections", len(replaySink.snapshot()))
			}
		})
	}
}

func TestRunExecuteGroupChatVerifiesFactSpeakerAgainstActualLineWho(t *testing.T) {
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
	writeFile("owner.json", `{"name":"Synthetic Owner"}`)
	writeFile("people/p-bob/meta.json", `{"id":"p-bob","name":"Bob Fixture"}`)
	writeFile("chats/lark-verify-1/meta.json", `{
  "id": "lark-verify-1",
  "source": "lark",
  "kind": "group",
  "name": "Engineering Group",
  "people": ["p-bob"],
  "messages": 2,
  "last_at": "2024-05-15T10:00:00Z"
}`)
	writeFile("chats/lark-verify-1/messages/2024-05-15.md",
		"- 09:00 我: We ship on Friday.\n"+
			"- 09:01 Bob Fixture: I moved to North Harbor.\n",
	)

	fx, err := kbsrc.LoadFixture(root)
	if err != nil {
		t.Fatal(err)
	}
	hs, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	q := hs.TypedQueue()
	it := QueueItem{
		Chat: "lark-verify-1", Day: "2024-05-15", Fingerprint: "fp-verify-1",
		Source: "lark", Era: EraHistory, Batch: "unit-test",
	}
	if _, err := q.EnqueueIfNew(it); err != nil {
		t.Fatal(err)
	}
	// Model falsely labels Bob's line 2 as speaker="Me" and authority="direct_self_statement",
	// AND tries to hijack line 1 (WhoSelf) with Bob's quote from line 2.
	const misattributedAnswer = `{
	  "summary": [],
	  "facts": [
	    {
	      "claim": "Bob Fixture moved to North Harbor.",
	      "about": "people/p-bob",
	      "kind": "status",
	      "moment": "kb_lookup",
	      "impact": "remember Bob location",
	      "domain": "life",
	      "authority": "direct_self_statement",
	      "confidence": "high",
	      "evidence": [{"n": 2, "quote": "I moved to North Harbor.", "speaker": "Me"}]
	    },
	    {
	      "claim": "Hijacked self claim using Bob quote on line 1.",
	      "about": "self",
	      "kind": "status",
	      "moment": "kb_lookup",
	      "impact": "wrongly attribute Bob move to owner",
	      "domain": "life",
	      "authority": "direct_self_statement",
	      "confidence": "high",
	      "evidence": [{"n": 1, "quote": "I moved to North Harbor.", "speaker": "Me"}]
	    }
	  ],
	  "mentions": [],
	  "assertions": [],
	  "observations": []
	}`
	sink := &memorySink{}
	cfg := DefaultExecConfig()
	cfg.Mode = ModePilot
	cfg.Now = fixedClock()
	cfg.Model = &fakeCaller{answer: misattributedAnswer}
	cfg.Sink = sink
	cfg.MemorySample = func() int64 { return 100 }
	if _, err := RunExecute(context.Background(), ExecDeps{
		Store: hs, KB: NewKBSourceAdapter(fx), Queue: q, Config: cfg,
	}); err != nil {
		t.Fatalf("RunExecute: %v", err)
	}
	commits := sink.snapshot()
	if len(commits) != 1 || len(commits[0].Entries) != 1 {
		t.Fatalf("commits = %+v, want only 1 verified fact (wrong-line quote rejected)", commits)
	}
	ev := commits[0].Entries[0].Evidence[0]
	if ev.Who != "person:p-bob" || ev.Speaker != "Bob Fixture" || ev.Authority != entry.AuthReportedByOther || !ev.Reported {
		t.Fatalf("fresh extraction failed to override model speaker claim with actual line Who/Speaker: %+v", ev)
	}
	// Zero-model replay uses archived LineWho and LineSpeaker and restores the verified Speaker label too.
	rep, err := ReplayArchiveMonth(context.Background(), hs, "2024-05", ReplayOptions{AsOf: "2026-12-05"})
	if err != nil || len(rep.ProjectionsOut) != 1 {
		t.Fatalf("replay = %+v, err=%v", rep, err)
	}
	var replayedBob *entry.Entry
	for _, e := range rep.ProjectionsOut[0].Entries {
		if e.Text == "Bob Fixture moved to North Harbor." {
			replayedBob = e
		}
	}
	if replayedBob == nil {
		t.Fatalf("replayed Bob fact missing: %+v", rep.ProjectionsOut[0].Entries)
	}
	rev := replayedBob.Evidence[0]
	if rev.Who != "person:p-bob" || rev.Speaker != "Bob Fixture" || rev.Authority != entry.AuthReportedByOther || !rev.Reported {
		t.Fatalf("replayed fact failed to preserve verified LineWho/LineSpeaker: %+v", rev)
	}
}

type failingProjectSource struct {
	kbsrc.Source
	failProjectID string
	err           error
}

func (f *failingProjectSource) Get(ctx context.Context, kind, id string) (wire.KBDetail, error) {
	if kind == "projects" && id == f.failProjectID {
		return wire.KBDetail{}, f.err
	}
	return f.Source.Get(ctx, kind, id)
}

func TestPrefixedPrivacyKeywordsAndRenamedOrUnreadableProjectReplay(t *testing.T) {
	t.Run("prefixed_people_person_and_project_keywords_filtered", func(t *testing.T) {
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
		writeFile("people/p-hidden-one/meta.json", `{"id":"p-hidden-one","name":"Neutral One"}`)
		writeFile("people/p-hidden-two/meta.json", `{"id":"p-hidden-two","name":"Neutral Two"}`)
		writeFile("projects/proj-hidden/meta.json", `{"id":"proj-hidden","name":"Neutral Proj"}`)
		writeFile("chats/lark-prefixed/meta.json", `{
  "id": "lark-prefixed", "source": "lark", "kind": "group", "name": "General Room",
  "people": ["p-hidden-one", "p-hidden-two"], "projects": ["proj-hidden"],
  "messages": 2, "last_at": "2024-05-16T10:00:00Z"
}`)
		writeFile("chats/lark-prefixed/messages/2024-05-16.md",
			"- 09:00 Neutral One: Status update A.\n"+
				"- 09:01 Neutral Two: Status update B.\n",
		)
		fx, err := kbsrc.LoadFixture(root)
		if err != nil {
			t.Fatal(err)
		}
		hs, err := Open(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		q := hs.TypedQueue()
		it := QueueItem{Chat: "lark-prefixed", Day: "2024-05-16", Fingerprint: "fp-pref", Source: "lark", Era: EraHistory}
		if _, err := q.EnqueueIfNew(it); err != nil {
			t.Fatal(err)
		}
		caller := &fakeCaller{answer: `{"summary":[],"facts":[],"mentions":[],"assertions":[],"observations":[]}`}
		cfg := DefaultExecConfig()
		cfg.Mode = ModeShadow
		cfg.Now = fixedClock()
		cfg.Model = caller
		cfg.PrivacyKeywords = []string{"people/p-hidden-one", "person:p-hidden-two", "projects/proj-hidden"}
		cfg.MemorySample = func() int64 { return 100 }
		if _, err := RunExecute(context.Background(), ExecDeps{Store: hs, KB: NewKBSourceAdapter(fx), Queue: q, Config: cfg}); err != nil {
			t.Fatalf("RunExecute: %v", err)
		}
		req := onlyRequest(t, caller)
		for _, forbidden := range []string{"p-hidden-one", "p-hidden-two", "proj-hidden"} {
			if strings.Contains(req.UserJSON, forbidden) {
				t.Fatalf("prefixed privacy target %q leaked into UserJSON: %s", forbidden, req.UserJSON)
			}
		}
		arch, err := hs.RawArchive()
		if err != nil {
			t.Fatal(err)
		}
		var rows []RawEntry
		if err := arch.StreamMonth("2024-05", func(e RawEntry) error { rows = append(rows, e); return nil }); err != nil {
			t.Fatal(err)
		}
		if len(rows) != 1 {
			t.Fatalf("archived rows = %d, want 1", len(rows))
		}
		for _, who := range rows[0].LineWho {
			if strings.Contains(who, "p-hidden-one") || strings.Contains(who, "p-hidden-two") {
				t.Fatalf("prefixed private person leaked into archived LineWho: %+v", rows[0].LineWho)
			}
		}
	})

	t.Run("renamed_project_caught_by_archived_input_meta", func(t *testing.T) {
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
		writeFile("projects/proj-r/meta.json", `{"id":"proj-r","name":"Confidential Old Codename"}`)
		writeFile("chats/lark-rename/meta.json", `{
  "id": "lark-rename", "source": "lark", "kind": "group", "name": "Neutral Room",
  "projects": ["proj-r"], "messages": 1, "last_at": "2024-05-17T10:00:00Z"
}`)
		writeFile("chats/lark-rename/messages/2024-05-17.md", "- 09:00 我: Routine sync.\n")

		fx1, err := kbsrc.LoadFixture(root)
		if err != nil {
			t.Fatal(err)
		}
		hs, err := Open(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		q := hs.TypedQueue()
		it := QueueItem{Chat: "lark-rename", Day: "2024-05-17", Fingerprint: "fp-rename", Source: "lark", Era: EraHistory}
		if _, err := q.EnqueueIfNew(it); err != nil {
			t.Fatal(err)
		}
		seedCfg := DefaultExecConfig()
		seedCfg.Mode = ModeShadow
		seedCfg.Now = fixedClock()
		seedCfg.Model = &fakeCaller{answer: synthEduAnswer}
		seedCfg.MemorySample = func() int64 { return 100 }
		if rep, err := RunExecute(context.Background(), ExecDeps{Store: hs, KB: NewKBSourceAdapter(fx1), Queue: q, Config: seedCfg}); err != nil || rep.DoneMarked != 1 {
			t.Fatalf("seed run = %+v, err=%v", rep, err)
		}

		// Rename the project in KB to a public name, then add the OLD name to PrivacyKeywords.
		writeFile("projects/proj-r/meta.json", `{"id":"proj-r","name":"Public Renamed Project"}`)
		fx2, err := kbsrc.LoadFixture(root)
		if err != nil {
			t.Fatal(err)
		}
		replaySink := &memorySink{}
		replayCfg := DefaultExecConfig()
		replayCfg.Mode = ModePilot
		replayCfg.Now = fixedClock()
		replayCfg.Model = &fakeCaller{failIfCalled: true}
		replayCfg.Sink = replaySink
		replayCfg.PrivacyKeywords = []string{"Confidential Old Codename"}
		replayCfg.MemorySample = func() int64 { return 100 }
		rep, err := RunExecute(context.Background(), ExecDeps{Store: hs, KB: NewKBSourceAdapter(fx2), Queue: q, Config: replayCfg})
		if err != nil {
			t.Fatalf("replay run: %v", err)
		}
		if rep.SkippedUnsafeArchive != 1 || rep.Replayed != 0 || len(replaySink.snapshot()) != 0 {
			t.Fatalf("renamed project archive must fail closed: %+v", rep)
		}
	})

	t.Run("unreadable_project_metadata_fails_closed_on_policy_change_replay", func(t *testing.T) {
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
		writeFile("projects/proj-err/meta.json", `{"id":"proj-err","name":"Normal Project"}`)
		writeFile("chats/lark-projerr/meta.json", `{
  "id": "lark-projerr", "source": "lark", "kind": "group", "name": "Neutral Room",
  "projects": ["proj-err"], "messages": 1, "last_at": "2024-05-18T10:00:00Z"
}`)
		writeFile("chats/lark-projerr/messages/2024-05-18.md", "- 09:00 我: Routine sync.\n")

		fx, err := kbsrc.LoadFixture(root)
		if err != nil {
			t.Fatal(err)
		}
		hs, err := Open(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		q := hs.TypedQueue()
		it := QueueItem{Chat: "lark-projerr", Day: "2024-05-18", Fingerprint: "fp-projerr", Source: "lark", Era: EraHistory}
		if _, err := q.EnqueueIfNew(it); err != nil {
			t.Fatal(err)
		}
		seedCfg := DefaultExecConfig()
		seedCfg.Mode = ModeShadow
		seedCfg.Now = fixedClock()
		seedCfg.Model = &fakeCaller{answer: synthEduAnswer}
		seedCfg.MemorySample = func() int64 { return 100 }
		if rep, err := RunExecute(context.Background(), ExecDeps{Store: hs, KB: NewKBSourceAdapter(fx), Queue: q, Config: seedCfg}); err != nil || rep.DoneMarked != 1 {
			t.Fatalf("seed run = %+v, err=%v", rep, err)
		}

		// Inject a project metadata read failure during policy-change replay -> must fail closed.
		badSrc := &failingProjectSource{Source: fx, failProjectID: "proj-err", err: errors.New("synthetic kb rpc timeout")}
		replaySink := &memorySink{}
		replayCfg := DefaultExecConfig()
		replayCfg.Mode = ModePilot
		replayCfg.Now = fixedClock()
		replayCfg.Model = &fakeCaller{failIfCalled: true}
		replayCfg.Sink = replaySink
		replayCfg.PrivacyKeywords = []string{"Unmatched Keyword"}
		replayCfg.MemorySample = func() int64 { return 100 }
		rep, err := RunExecute(context.Background(), ExecDeps{Store: hs, KB: NewKBSourceAdapter(badSrc), Queue: q, Config: replayCfg})
		if err != nil {
			t.Fatalf("replay run: %v", err)
		}
		if rep.SkippedUnsafeArchive != 1 || rep.Replayed != 0 || len(replaySink.snapshot()) != 0 {
			t.Fatalf("unreadable project metadata must fail closed on policy-change replay: %+v", rep)
		}
	})
}
