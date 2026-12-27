package sources

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/hubapi"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/relay"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func TestSeenOfCopiesCwdAndStrongReason(t *testing.T) {
	now := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	se := hubapi.Session{
		ID:        "ses-1",
		Machine:   "host-a",
		Title:     "Synthetic worker run",
		Agent:     "agent-cli",
		Project:   "demo-repo",
		Cwd:       "/workspace/_worktrees/task-todo_0001",
		Updated:   now,
		ByPersona: true,
	}
	got := seenOf(se, time.UTC)
	if got.Cwd != se.Cwd {
		t.Fatalf("Cwd = %q, want %q", got.Cwd, se.Cwd)
	}
	if got.SessionClass != entry.SessionDispatchedTask || got.SessionClassReason != ReasonByPersona {
		t.Fatalf("SessionClass/Reason = (%q, %q), want (%q, %q)", got.SessionClass, got.SessionClassReason, entry.SessionDispatchedTask, ReasonByPersona)
	}
}

func TestClassifyAgentSessionDetailedStrongVsWeak(t *testing.T) {
	se := hubapi.Session{ID: "ses-weak", Machine: "host-a", Title: "Human review"}
	items := []hubapi.Item{
		{Seq: 1, Kind: hubapi.KindUser, Text: "Please check how report_to_supervisor handles done_when fields."},
		{Seq: 2, Kind: hubapi.KindAgent, Text: "Checking now."},
		{Seq: 3, Kind: hubapi.KindUser, Text: "Also make sure we keep the schema backward compatible across versions."},
	}
	det := ClassifyAgentSessionDetailed(se, items)
	if det.Class == entry.SessionDispatchedTask || det.Class == entry.SessionScheduled {
		t.Fatalf("weak relay wording must not classify session as dispatched/scheduled: %+v", det)
	}
	if det.FirstMsgOrigin != "user" || det.FirstMsgRelay != relay.RelayPersonaWeak {
		t.Fatalf("FirstMsgOrigin/Relay = (%q, %q), want (user, persona_weak)", det.FirstMsgOrigin, det.FirstMsgRelay)
	}

	// Strong envelope on first user message triggers dispatched_task with strong reason.
	itemsStrong := []hubapi.Item{
		{Seq: 1, Kind: hubapi.KindUser, Text: "<persona-context kind=\"task\">brief</persona-context>\nRun tests"},
	}
	detStrong := ClassifyAgentSessionDetailed(se, itemsStrong)
	if detStrong.Class != entry.SessionDispatchedTask || detStrong.Reason != ReasonFirstMsgRelayStrong || detStrong.FirstMsgRelay != relay.RelayPersonaStrong {
		t.Fatalf("strong first message classification = %+v", detStrong)
	}
}

func TestMergeSessionClassStickinessAndCorrectionExits(t *testing.T) {
	// 1. Strong sticky class survives incremental non-strong reads.
	prevStrong := store.SeenSession{
		SessionClass:       entry.SessionDispatchedTask,
		SessionClassReason: ReasonFirstMsgRelayStrong,
		FirstMsgOrigin:     "user",
		FirstMsgRelay:      relay.RelayPersonaStrong,
	}
	nextInc := store.SeenSession{
		SessionClass:       entry.SessionDirectHuman,
		SessionClassReason: ReasonDirectHuman,
	}
	merged, audit := MergeSessionClass(prevStrong, nextInc, SessionMergeMeta{SessionID: "host-a/ses-1", FromStart: false})
	if audit != nil {
		t.Fatalf("unexpected audit on sticky keep: %+v", audit)
	}
	if merged.SessionClass != entry.SessionDispatchedTask || merged.SessionClassReason != ReasonFirstMsgRelayStrong {
		t.Fatalf("strong sticky class was overwritten: %+v", merged)
	}

	// 2. Weak signal never sticks and never overwrites an existing class.
	prevHuman := store.SeenSession{
		SessionClass:       entry.SessionDirectHuman,
		SessionClassReason: ReasonDirectHuman,
	}
	nextWeak := store.SeenSession{
		SessionClass:       entry.SessionDispatchedTask,
		SessionClassReason: ReasonWeakRelay,
	}
	mergedWeak, audit := MergeSessionClass(prevHuman, nextWeak, SessionMergeMeta{SessionID: "host-a/ses-2", FromStart: true})
	if audit != nil || mergedWeak.SessionClass != entry.SessionDirectHuman {
		t.Fatalf("weak signal overwrote existing class: merged=%+v audit=%+v", mergedWeak, audit)
	}
	mergedWeakEmpty, _ := MergeSessionClass(store.SeenSession{}, nextWeak, SessionMergeMeta{SessionID: "host-a/ses-2b", FromStart: true})
	if mergedWeakEmpty.SessionClass != "" {
		t.Fatalf("weak signal stuck on empty prev: %+v", mergedWeakEmpty)
	}

	// 3. Correction exit 1: explicit override revokes sticky dispatched/ByPersona with content-free audit.
	prevByPersona := store.SeenSession{
		ByPersona:          true,
		SessionClass:       entry.SessionDispatchedTask,
		SessionClassReason: ReasonByPersona,
	}
	overridden, audit := MergeSessionClass(prevByPersona, store.SeenSession{
		ByPersona:    false,
		SessionClass: entry.SessionDirectHuman,
	}, SessionMergeMeta{
		SessionID:        "host-a/ses-3",
		ExplicitOverride: true,
		ExplicitReason:   "operator_verified_human",
	})
	if audit == nil || overridden.ByPersona || overridden.SessionClass != entry.SessionDirectHuman {
		t.Fatalf("explicit override failed: merged=%+v audit=%+v", overridden, audit)
	}
	if audit.OldClass != entry.SessionDispatchedTask || audit.NewClass != entry.SessionDirectHuman || !audit.OldByPersona || audit.NewByPersona {
		t.Fatalf("unexpected explicit override audit: %+v", audit)
	}

	// 4. Correction exit 2: authoritative platform origin started_by_persona=false + first_msg_origin=user.
	corrected, audit := MergeSessionClass(prevByPersona, store.SeenSession{
		SessionClass:   entry.SessionDirectHuman,
		FirstMsgOrigin: "user",
	}, SessionMergeMeta{
		SessionID:              "host-a/ses-4",
		HasAuthoritativeOrigin: true,
		StartedByPersona:       false,
		FirstMsgOrigin:         "user",
		FromStart:              true,
	})
	if audit == nil || corrected.ByPersona || corrected.SessionClass != entry.SessionDirectHuman {
		t.Fatalf("authoritative platform correction failed: merged=%+v audit=%+v", corrected, audit)
	}
	if audit.Reason != ReasonPlatformAuthoritativeUser || strings.Contains(audit.Reason, "quote") {
		t.Fatalf("unexpected authoritative audit reason: %+v", audit)
	}
}

func TestMergeSessionClassProtectedCorrectionSurvivesResyncAndClearsStaleFields(t *testing.T) {
	polluted := store.SeenSession{
		ByPersona:          true,
		SessionClass:       entry.SessionDispatchedTask,
		SessionClassReason: ReasonFirstMsgRelayStrong,
		FirstMsgOrigin:     "notice",
		FirstMsgRelay:      relay.RelayPersonaStrong,
	}

	// Path A: Correction exit 1 (explicit override) clears stale automated first-message
	// markers and survives a subsequent sync carrying ByPersona=true.
	overridden, audit := MergeSessionClass(polluted, store.SeenSession{
		ByPersona:    false,
		SessionClass: entry.SessionDirectHuman,
	}, SessionMergeMeta{
		SessionID:        "host-a/ses-e2e-1",
		ExplicitOverride: true,
		ExplicitReason:   "operator_verified_human",
	})
	if audit == nil || overridden.ByPersona || overridden.SessionClass != entry.SessionDirectHuman {
		t.Fatalf("exit 1 override failed: merged=%+v audit=%+v", overridden, audit)
	}
	if overridden.FirstMsgOrigin != "" || overridden.FirstMsgRelay != "" {
		t.Fatalf("exit 1 left stale automated first-message markers: origin=%q relay=%q", overridden.FirstMsgOrigin, overridden.FirstMsgRelay)
	}
	if !IsProtectedCorrectionReason(overridden.SessionClassReason) {
		t.Fatalf("exit 1 reason not protected: %q", overridden.SessionClassReason)
	}

	resynced1, audit1 := MergeSessionClass(overridden, store.SeenSession{
		ByPersona:          true,
		SessionClass:       entry.SessionDispatchedTask,
		SessionClassReason: ReasonByPersona,
		FirstMsgOrigin:     "notice",
		FirstMsgRelay:      relay.RelayPersonaStrong,
	}, SessionMergeMeta{
		SessionID: "host-a/ses-e2e-1",
		FromStart: false,
	})
	if audit1 != nil {
		t.Fatalf("subsequent non-override sync emitted unexpected audit: %+v", audit1)
	}
	if resynced1.ByPersona || resynced1.SessionClass != entry.SessionDirectHuman {
		t.Fatalf("subsequent sync reverted exit 1 correction: %+v", resynced1)
	}
	if resynced1.FirstMsgOrigin != "" || resynced1.FirstMsgRelay != "" {
		t.Fatalf("subsequent sync re-injected stale automated markers: %+v", resynced1)
	}

	st1 := &store.State{
		SeenSessions: map[string]*store.SeenSession{"host-a/ses-e2e-1": &resynced1},
	}
	ev1 := entry.Evidence{
		Source:       entry.SrcAgent,
		Ref:          "agents/host-a/ses-e2e-1",
		Day:          "2026-12-12",
		Who:          entry.WhoSelf,
		Role:         "user",
		Authority:    entry.AuthDirectSelfStatement,
		SessionClass: entry.SessionDirectHuman,
		Quote:        "Keep migrations idempotent",
	}
	if got := entry.ClassifyOwnerQuote(ev1, st1.QuoteHint(ev1.Ref), entry.ProfileDefault); got != entry.OwnerQuoteDirect {
		t.Fatalf("ClassifyOwnerQuote(default) after exit 1 resync = %q, want %q", got, entry.OwnerQuoteDirect)
	}
	if got := entry.ClassifyOwnerQuote(ev1, st1.QuoteHint(ev1.Ref), entry.ProfileStrict); got != entry.OwnerQuoteDirect {
		t.Fatalf("ClassifyOwnerQuote(strict) after exit 1 resync = %q, want %q", got, entry.OwnerQuoteDirect)
	}

	// Path B: Correction exit 2 (authoritative started_by_persona=false + FromStart user message
	// with RelayNone) clears stale FirstMsgOrigin="notice" and FirstMsgRelay="persona_strong",
	// then survives a subsequent sync carrying ByPersona=true.
	corrected, audit2 := MergeSessionClass(polluted, store.SeenSession{
		SessionClass:   entry.SessionDirectHuman,
		FirstMsgOrigin: "user",
		FirstMsgRelay:  relay.RelayNone,
	}, SessionMergeMeta{
		SessionID:              "host-a/ses-e2e-2",
		HasAuthoritativeOrigin: true,
		StartedByPersona:       false,
		FirstMsgOrigin:         "user",
		FirstMsgRelay:          relay.RelayNone,
		FromStart:              true,
	})
	if audit2 == nil || corrected.ByPersona || corrected.SessionClass != entry.SessionDirectHuman {
		t.Fatalf("exit 2 correction deadlocked or failed: merged=%+v audit=%+v", corrected, audit2)
	}
	if corrected.FirstMsgOrigin != "user" || corrected.FirstMsgRelay != "" {
		t.Fatalf("exit 2 failed to clear stale markers: origin=%q relay=%q", corrected.FirstMsgOrigin, corrected.FirstMsgRelay)
	}

	resynced2, audit2b := MergeSessionClass(corrected, store.SeenSession{
		ByPersona:          true,
		SessionClass:       entry.SessionDispatchedTask,
		SessionClassReason: ReasonByPersona,
	}, SessionMergeMeta{
		SessionID: "host-a/ses-e2e-2",
		FromStart: false,
	})
	if audit2b != nil || resynced2.ByPersona || resynced2.SessionClass != entry.SessionDirectHuman {
		t.Fatalf("subsequent sync reverted exit 2 correction: merged=%+v audit=%+v", resynced2, audit2b)
	}

	st2 := &store.State{
		SeenSessions: map[string]*store.SeenSession{"host-a/ses-e2e-2": &resynced2},
	}
	ev2 := entry.Evidence{
		Source:       entry.SrcAgent,
		Ref:          "agents/host-a/ses-e2e-2",
		Day:          "2026-12-12",
		Who:          entry.WhoSelf,
		Role:         "user",
		Authority:    entry.AuthDirectSelfStatement,
		SessionClass: entry.SessionDirectHuman,
		Quote:        "Always verify backups before pruning",
	}
	if got := entry.ClassifyOwnerQuote(ev2, st2.QuoteHint(ev2.Ref), entry.ProfileDefault); got != entry.OwnerQuoteDirect {
		t.Fatalf("ClassifyOwnerQuote(default) after exit 2 resync = %q, want %q", got, entry.OwnerQuoteDirect)
	}
	if got := entry.ClassifyOwnerQuote(ev2, st2.QuoteHint(ev2.Ref), entry.ProfileStrict); got != entry.OwnerQuoteDirect {
		t.Fatalf("ClassifyOwnerQuote(strict) after exit 2 resync = %q, want %q", got, entry.OwnerQuoteDirect)
	}
}

func TestMergeSessionClassExplicitAutomatedOverrideNotRevertedByPlatformExit2(t *testing.T) {
	// Session explicitly overridden to an automated dispatched class by an operator/supervisor.
	prev, auditInit := MergeSessionClass(store.SeenSession{
		SessionClass: entry.SessionDirectHuman,
		ByPersona:    false,
	}, store.SeenSession{
		SessionClass: entry.SessionDispatchedTask,
		ByPersona:    true,
	}, SessionMergeMeta{
		SessionID:        "host-a/ses-explicit-auto",
		ExplicitOverride: true,
		ExplicitReason:   "operator_marked_automated",
	})
	if auditInit == nil || !IsExplicitOverrideReason(prev.SessionClassReason) {
		t.Fatalf("expected explicit override to record explicit_override reason, got prev=%+v audit=%+v", prev, auditInit)
	}

	// Subsequent ordinary platform sync claiming started_by_persona=false + user first message
	// must NOT overwrite an explicit automated override via correction exit 2.
	merged, audit := MergeSessionClass(prev, store.SeenSession{
		SessionClass:   entry.SessionDirectHuman,
		FirstMsgOrigin: "user",
		FirstMsgRelay:  relay.RelayNone,
	}, SessionMergeMeta{
		SessionID:              "host-a/ses-explicit-auto",
		HasAuthoritativeOrigin: true,
		StartedByPersona:       false,
		FirstMsgOrigin:         "user",
		FirstMsgRelay:          relay.RelayNone,
		FromStart:              true,
	})
	if audit != nil {
		t.Fatalf("platform exit 2 must not override explicit automated override: audit=%+v", audit)
	}
	if !merged.ByPersona || merged.SessionClass != entry.SessionDispatchedTask || !IsExplicitOverrideReason(merged.SessionClassReason) {
		t.Fatalf("explicit automated override was reverted by platform exit 2: %+v", merged)
	}
}

// M4: cross-day managed session turn 2+ stays non-owner via s.seen; agentEntries preserves Cwd;
// CloneForFast preserves ProvenanceRules; unknown live S3 persists revoked_unverified_legacy through MergeSessionClass.
func TestLiveCollectionManagedCrossDayCloneAndFailClosedM4(t *testing.T) {
	// M4.5: unknown live S3 session persists revoked_unverified_legacy through MergeSessionClass.
	initSeen := seenOfWithRules(hubapi.Session{Machine: "host-a", ID: "ses-unknown", Title: "Misc chat", Cwd: "/unmapped/dir"}, time.UTC, nil)
	if initSeen.SessionClass != "" || initSeen.SessionClassReason != entry.ReasonRevokedUnverifiedLegacy {
		t.Fatalf("M4.5: initial unknown seen = (%q, %q), want (\"\", %q)", initSeen.SessionClass, initSeen.SessionClassReason, entry.ReasonRevokedUnverifiedLegacy)
	}
	mergedUnknown, _ := MergeSessionClass(store.SeenSession{}, initSeen, SessionMergeMeta{SessionID: "host-a/ses-unknown"})
	if mergedUnknown.SessionClass != "" || mergedUnknown.SessionClassReason != entry.ReasonRevokedUnverifiedLegacy {
		t.Fatalf("M4.5: MergeSessionClass dropped unverified reason: %+v", mergedUnknown)
	}
	unknownEv := entry.Evidence{Source: entry.SrcAgent, Ref: "agents/host-a/ses-unknown", Day: "2026-12-21", Who: entry.WhoSelf, Role: "user", Quote: "Test line"}
	if got := entry.ClassifyOwnerQuote(unknownEv, entry.SessionQuoteHint{SessionClass: mergedUnknown.SessionClass, StickyBy: mergedUnknown.SessionClassReason}, entry.ProfileDefault); got != entry.OwnerQuoteNotOwner {
		t.Fatalf("M4.5: merged unknown live S3 classified as %q, want not_owner", got)
	}

	// M4.3: CloneForFast preserves ProvenanceRules.
	dir := t.TempDir()
	rulesFile := dir + "/" + entry.SessionProvenanceRulesFilename
	if err := os.WriteFile(rulesFile, []byte(`{"version":1,"worktree_ops_path_patterns":["/custom-ops/"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	loader := entry.NewSessionProvenanceRulesLoader(dir, nil)
	day2 := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	hub := &diagHub{
		bySession: map[string]hubapi.ItemsPage{
			"host-a/ses-day2-relay": {Items: []hubapi.Item{{Seq: 1, At: day2, Kind: hubapi.KindUser, Text: "Plain follow-up instruction on day 2"}}},
			"host-a/ses-day2-cwd":   {Items: []hubapi.Item{{Seq: 1, At: day2, Kind: hubapi.KindUser, Text: "Follow-up in custom ops dir"}}},
		},
	}
	src := With(nil, hub, time.UTC)
	src.ProvenanceRules = loader
	fast := src.CloneForFast()
	if fast.ProvenanceRules != loader {
		t.Fatal("M4.3: CloneForFast dropped ProvenanceRules")
	}

	// M4.1 & M4.2: cross-day incremental reads recover managed status from s.seen (both persisted class and Cwd).
	fast.seen["host-a/ses-day2-relay"] = store.SeenSession{
		Last: "2026-12-21", SessionClass: entry.SessionDispatchedTask, SessionClassReason: ReasonFirstMsgRelayStrong,
		FirstMsgRelay: relay.RelayPersonaStrong, Updated: day2,
	}
	fast.seen["host-a/ses-day2-cwd"] = store.SeenSession{
		Last: "2026-12-21", Cwd: "/custom-ops/runner", Updated: day2,
	}
	entries := fast.agentEntries(context.Background(), day2.Add(-time.Hour), day2.Add(time.Hour))
	if len(entries) != 2 {
		t.Fatalf("M4.2: agentEntries = %d, want 2", len(entries))
	}
	if fast.sessions["host-a/ses-day2-cwd"].Cwd != "/custom-ops/runner" {
		t.Fatalf("M4.2: agentEntries dropped Cwd: got %q", fast.sessions["host-a/ses-day2-cwd"].Cwd)
	}
	for _, id := range []string{"host-a/ses-day2-relay", "host-a/ses-day2-cwd"} {
		lines, err := fast.agentDay(context.Background(), id, "2026-12-21")
		if err != nil || len(lines) != 1 {
			t.Fatalf("agentDay(%s) = %+v (err=%v)", id, lines, err)
		}
		if !strings.Contains(lines[0], "Persona:") || strings.Contains(lines[0], "我:") {
			t.Fatalf("M4.1/M4.2/M4.3: managed session %s attributed to owner: %q", id, lines[0])
		}
	}
}

type rewritePagedHub struct {
	hubapi.None
	sessions  []hubapi.Session
	bySession map[string]hubapi.ItemsPage
}

func (h *rewritePagedHub) Sessions(context.Context, time.Time) ([]hubapi.Session, error) {
	return h.sessions, nil
}

func (h *rewritePagedHub) Items(ctx context.Context, machine, session string, q hubapi.ItemsQuery) ([]hubapi.Item, error) {
	p, err := h.ItemsPaged(ctx, machine, session, q)
	return p.Items, err
}

func (h *rewritePagedHub) ItemsPaged(_ context.Context, machine, session string, q hubapi.ItemsQuery) (hubapi.ItemsPage, error) {
	p := h.bySession[machine+"/"+session]
	out := hubapi.ItemsPage{History: p.History, Truncated: p.Truncated}
	for _, it := range p.Items {
		if it.Seq > q.After {
			out.Items = append(out.Items, it)
		}
	}
	return out, nil
}

// Rewritten/shortened transcripts reread from seq 0 must reset cursors downward without dropping
// persisted provenance fields (SessionClass, reason, ByPersona, Cwd, FirstMsgOrigin, FirstMsgRelay)
// or attributing rewritten managed-session turns to the owner.
func TestTranscriptRewritePreservesProvenanceAndManagedTurns(t *testing.T) {
	day2 := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	hub := &rewritePagedHub{
		sessions: []hubapi.Session{
			// Hub re-listing omits Cwd and ByPersona on ses-disp, and keeps generic dev Cwd on ses-meta.
			{Machine: "host-a", ID: "ses-disp", Title: "worker", Updated: day2},
			{Machine: "host-a", ID: "ses-meta", Title: "meta", Cwd: "/repos/app", Updated: day2},
			{Machine: "host-a", ID: "ses-unv", Title: "misc", Updated: day2},
		},
		bySession: map[string]hubapi.ItemsPage{
			"host-a/ses-disp": {
				History: "v2",
				Items: []hubapi.Item{
					{Seq: 1, At: day2, Kind: hubapi.KindUser, Text: "Compacted follow-up turn 1"},
					{Seq: 2, At: day2.Add(time.Minute), Kind: hubapi.KindUser, Text: "Compacted follow-up turn 2"},
				},
			},
			"host-a/ses-meta": {
				History: "v2",
				Items: []hubapi.Item{
					{Seq: 1, At: day2, Kind: hubapi.KindUser, Text: "Compacted meta-dev follow-up"},
				},
			},
			"host-a/ses-unv": {
				History: "v2",
				Items: []hubapi.Item{
					{Seq: 1, At: day2, Kind: hubapi.KindUser, Text: "Compacted unverified message"},
				},
			},
		},
	}
	st := &store.State{
		Cursors: map[string]string{
			cursorKey("host-a/ses-disp"): "10|2026-12-20",
			cursorKey("host-a/ses-meta"): "10|2026-12-20",
			cursorKey("host-a/ses-unv"):  "10|2026-12-20",
		},
		SeenSessions: map[string]*store.SeenSession{
			"host-a/ses-disp": {
				Last: "2026-12-20", Cwd: "/ops/runner", ByPersona: true,
				SessionClass: entry.SessionDispatchedTask, SessionClassReason: ReasonFirstMsgNotice,
				FirstMsgOrigin: "notice", FirstMsgRelay: relay.RelayPersonaStrong,
			},
			"host-a/ses-meta": {
				Last: "2026-12-20", Cwd: "/repos/app",
				SessionClass: entry.SessionMetaDev, SessionClassReason: ReasonMetaDev,
				FirstMsgOrigin: "notice", FirstMsgRelay: relay.RelayPersonaStrong,
			},
			"host-a/ses-unv": {
				Last: "2026-12-20", SessionClass: "", SessionClassReason: entry.ReasonRevokedUnverifiedLegacy,
			},
		},
	}

	src := With(nil, hub, time.UTC)
	src.Begin(st, "2026-12-21")
	_ = src.agentEntries(context.Background(), day2.Add(-time.Hour), day2.Add(time.Hour))

	for _, id := range []string{"host-a/ses-disp", "host-a/ses-meta"} {
		lines, err := src.agentDay(context.Background(), id, "2026-12-21")
		if err != nil || len(lines) == 0 {
			t.Fatalf("agentDay(%s) = %+v (err=%v)", id, lines, err)
		}
		for _, ln := range lines {
			if !strings.Contains(ln, "Persona:") || strings.Contains(ln, "我:") {
				t.Fatalf("rewritten managed session %s attributed turn to owner: %q", id, ln)
			}
		}
	}
	if _, err := src.agentDay(context.Background(), "host-a/ses-unv", "2026-12-21"); err != nil {
		t.Fatalf("agentDay(host-a/ses-unv): %v", err)
	}
	src.End(st, "2026-12-21", 3)

	if st.Cursors[cursorKey("host-a/ses-disp")] != "2|2026-12-21" ||
		st.Cursors[cursorKey("host-a/ses-meta")] != "1|2026-12-21" ||
		st.Cursors[cursorKey("host-a/ses-unv")] != "1|2026-12-21" {
		t.Fatalf("cursors did not reset downward on rewrite: %+v", st.Cursors)
	}
	disp := st.SeenSessions["host-a/ses-disp"]
	if disp.SessionClass != entry.SessionDispatchedTask || disp.SessionClassReason != ReasonFirstMsgNotice ||
		!disp.ByPersona || disp.Cwd != "/ops/runner" ||
		disp.FirstMsgOrigin != "notice" || disp.FirstMsgRelay != relay.RelayPersonaStrong {
		t.Fatalf("ses-disp lost provenance on rewrite: %+v", disp)
	}
	meta := st.SeenSessions["host-a/ses-meta"]
	if meta.SessionClass != entry.SessionMetaDev || meta.SessionClassReason != ReasonMetaDev ||
		meta.Cwd != "/repos/app" || meta.FirstMsgOrigin != "notice" || meta.FirstMsgRelay != relay.RelayPersonaStrong {
		t.Fatalf("ses-meta lost provenance on rewrite: %+v", meta)
	}
	metaEv := entry.Evidence{
		Source: entry.SrcAgent, Ref: "agents/host-a/ses-meta", Day: "2026-12-21",
		Who: entry.WhoSelf, Role: "user", SessionClass: entry.SessionMetaDev, Authority: entry.AuthDirectSelfCorrection,
	}
	if !entry.IsUntrustedAgentEvidenceWithHint(metaEv, st.QuoteHint(metaEv.Ref)) {
		t.Fatalf("dispatched meta_dev self-correction became trusted after rewrite: hint=%+v", st.QuoteHint(metaEv.Ref))
	}
	unv := st.SeenSessions["host-a/ses-unv"]
	if unv.SessionClass != "" || unv.SessionClassReason != entry.ReasonRevokedUnverifiedLegacy {
		t.Fatalf("ses-unv fell back from unverified on rewrite: %+v", unv)
	}
}

// Property-based table-driven verification of MergeSessionClass evidence-strength lattice
// across diverse observation orders (from-start, incremental, rewrite, rerun, restart).
// Uses an independent rank oracle (not production helpers) so any break in the lattice fails.
func TestMergeSessionClassStrengthLatticeProperties(t *testing.T) {
	wantClassRank := func(c entry.SessionClass) int {
		switch c {
		case entry.SessionScheduled:
			return 4
		case entry.SessionDispatchedTask:
			return 3
		case entry.SessionMetaDev:
			return 2
		case entry.SessionDirectHuman, entry.SessionCodingAgent:
			return 1
		default:
			return 0
		}
	}
	wantOriginRank := func(v string) int {
		switch strings.ToLower(strings.TrimSpace(v)) {
		case "notice":
			return 2
		case "":
			return 0
		default:
			return 1
		}
	}
	wantRelayRank := func(v string) int {
		switch strings.ToLower(strings.TrimSpace(v)) {
		case relay.RelayPersonaStrong, relay.Persona:
			return 2
		case relay.RelayPersonaWeak:
			return 1
		default:
			return 0
		}
	}

	type step struct {
		name      string
		next      store.SeenSession
		fromStart bool
		managed   bool
	}
	obsEmpty := step{name: "empty", next: store.SeenSession{SessionClassReason: entry.ReasonRevokedUnverifiedLegacy}, fromStart: true}
	obsPlainUser := step{name: "user_coding", next: store.SeenSession{SessionClass: entry.SessionCodingAgent, SessionClassReason: "dev_repo_path", FirstMsgOrigin: "user"}, fromStart: true}
	obsIncUser := step{name: "inc_user_human", next: store.SeenSession{SessionClass: entry.SessionDirectHuman, SessionClassReason: "legacy_personal_flow_space", FirstMsgOrigin: "user"}, fromStart: false}
	obsFullHuman := step{name: "full_human", next: store.SeenSession{SessionClass: entry.SessionDirectHuman, SessionClassReason: "legacy_personal_flow_space", FirstMsgOrigin: "user"}, fromStart: true}
	obsWeak := step{name: "weak_relay", next: store.SeenSession{SessionClass: entry.SessionDispatchedTask, SessionClassReason: ReasonWeakRelay, FirstMsgOrigin: "user", FirstMsgRelay: relay.RelayPersonaWeak}, fromStart: true}
	obsMeta := step{name: "meta_dev", next: store.SeenSession{SessionClass: entry.SessionMetaDev, SessionClassReason: ReasonMetaDev, FirstMsgOrigin: "user"}, fromStart: false, managed: true}
	obsNotice := step{name: "notice_disp", next: store.SeenSession{SessionClass: entry.SessionDispatchedTask, SessionClassReason: ReasonFirstMsgNotice, FirstMsgOrigin: "notice", FirstMsgRelay: relay.RelayPersonaStrong}, fromStart: false, managed: true}
	obsPersonaRelay := step{name: "persona_disp", next: store.SeenSession{SessionClass: entry.SessionDispatchedTask, SessionClassReason: ReasonFirstMsgRelayStrong, FirstMsgOrigin: "user", FirstMsgRelay: relay.Persona}, fromStart: false, managed: true}
	obsByPersona := step{name: "by_persona", next: store.SeenSession{ByPersona: true, SessionClass: entry.SessionDispatchedTask, SessionClassReason: ReasonByPersona}, fromStart: false, managed: true}
	obsSched := step{name: "scheduled", next: store.SeenSession{SessionClass: entry.SessionScheduled, SessionClassReason: ReasonScheduledTitle, FirstMsgOrigin: "notice"}, fromStart: false, managed: true}

	sequences := []struct {
		name  string
		steps []step
	}{
		{"ascending_coding_to_scheduled", []step{obsEmpty, obsPlainUser, obsWeak, obsMeta, obsNotice, obsSched}},
		{"ascending_human_and_legacy_persona_to_scheduled", []step{obsEmpty, obsFullHuman, obsWeak, obsPersonaRelay, obsSched}},
		{"meta_then_rewritten_rerun_and_human", []step{obsMeta, obsPlainUser, obsFullHuman, obsEmpty, obsWeak}},
		{"coding_then_meta_then_coding", []step{obsPlainUser, obsMeta, obsPlainUser, obsIncUser}},
		{"weak_then_notice_then_user_empty", []step{obsWeak, obsPlainUser, obsNotice, obsPlainUser, obsFullHuman, obsEmpty}},
		{"notice_then_meta_then_user", []step{obsNotice, obsMeta, obsPlainUser}},
		{"scheduled_then_disp_then_meta_then_human", []step{obsSched, obsNotice, obsMeta, obsFullHuman}},
		{"empty_then_by_persona_then_full_human", []step{obsEmpty, obsByPersona, obsFullHuman, obsPlainUser}},
		{"human_coding_tie_non_managed", []step{obsEmpty, obsPlainUser, obsIncUser, obsFullHuman, obsWeak}},
	}

	isManagedState := func(ss store.SeenSession) bool {
		ev := entry.Evidence{
			Source: entry.SrcAgent, Ref: "agents/host-a/ses-prop", Day: "2026-12-21",
			Who: entry.WhoSelf, Role: "user", Authority: entry.AuthDirectSelfStatement, Quote: "Line",
		}
		hint := entry.SessionQuoteHint{
			ByPersona: ss.ByPersona, SessionClass: ss.SessionClass, StickyBy: ss.SessionClassReason,
			FirstMsgOrigin: ss.FirstMsgOrigin, FirstMsgRelay: ss.FirstMsgRelay,
		}
		return entry.ResolveEvidenceSessionProvenance(ev, hint).Managed &&
			entry.ClassifyOwnerQuote(ev, hint, entry.ProfileDefault) == entry.OwnerQuoteAutomated
	}

	for _, seq := range sequences {
		t.Run(seq.name, func(t *testing.T) {
			var cur store.SeenSession
			seenManaged := false
			for i, stp := range seq.steps {
				meta := SessionMergeMeta{
					SessionID:      "host-a/ses-prop",
					FirstMsgOrigin: stp.next.FirstMsgOrigin,
					FirstMsgRelay:  stp.next.FirstMsgRelay,
					FromStart:      stp.fromStart,
				}
				next, _ := MergeSessionClass(cur, stp.next, meta)
				// Invariant 3: repeating the exact same observation is strictly idempotent.
				repeated, _ := MergeSessionClass(next, stp.next, meta)
				if repeated != next {
					t.Fatalf("step %d (%s) not idempotent:\nfirst =%+v\nsecond=%+v", i, stp.name, next, repeated)
				}
				// Invariant 2: once managed, never reverts to non-managed.
				if seenManaged && !isManagedState(next) {
					t.Fatalf("step %d (%s) reverted managed session to non-managed: prev=%+v next=%+v", i, stp.name, cur, next)
				}
				// Independent oracle: result must never be weaker than previous state OR new evidence.
				if wantClassRank(next.SessionClass) < wantClassRank(cur.SessionClass) {
					t.Fatalf("step %d (%s) weakened SessionClass vs prev: %q -> %q", i, stp.name, cur.SessionClass, next.SessionClass)
				}
				if !IsWeakSessionReason(stp.next.SessionClassReason) && wantClassRank(next.SessionClass) < wantClassRank(stp.next.SessionClass) {
					t.Fatalf("step %d (%s) failed to absorb stronger SessionClass: prev=%q input=%q got=%q", i, stp.name, cur.SessionClass, stp.next.SessionClass, next.SessionClass)
				}
				if wantOriginRank(next.FirstMsgOrigin) < wantOriginRank(cur.FirstMsgOrigin) || wantOriginRank(next.FirstMsgOrigin) < wantOriginRank(stp.next.FirstMsgOrigin) {
					t.Fatalf("step %d (%s) FirstMsgOrigin weaker than prev/input: prev=%q input=%q got=%q", i, stp.name, cur.FirstMsgOrigin, stp.next.FirstMsgOrigin, next.FirstMsgOrigin)
				}
				if wantRelayRank(next.FirstMsgRelay) < wantRelayRank(cur.FirstMsgRelay) || wantRelayRank(next.FirstMsgRelay) < wantRelayRank(stp.next.FirstMsgRelay) {
					t.Fatalf("step %d (%s) FirstMsgRelay weaker than prev/input: prev=%q input=%q got=%q", i, stp.name, cur.FirstMsgRelay, stp.next.FirstMsgRelay, next.FirstMsgRelay)
				}
				cur = next
				if stp.managed {
					seenManaged = true
				}
			}
			// Invariant 1: if any step carried managed evidence, final state MUST be managed.
			if seenManaged && !isManagedState(cur) {
				t.Fatalf("sequence had managed evidence but final state is not managed: %+v", cur)
			}
		})
	}

	// Weak reason on an already-revoked unverified session must preserve revoked_unverified_legacy.
	revoked := store.SeenSession{SessionClassReason: entry.ReasonRevokedUnverifiedLegacy}
	gotRevoked, _ := MergeSessionClass(revoked, obsWeak.next, SessionMergeMeta{SessionID: "host-a/revoked", FirstMsgOrigin: "user", FirstMsgRelay: relay.RelayPersonaWeak})
	if gotRevoked.SessionClass != "" || gotRevoked.SessionClassReason != entry.ReasonRevokedUnverifiedLegacy {
		t.Fatalf("weak reason erased revocation marker: %+v", gotRevoked)
	}

	// Same-tier swap (direct_human <-> coding_agent) happens only on FromStart==true.
	dh := store.SeenSession{SessionClass: entry.SessionDirectHuman, SessionClassReason: "legacy_personal_flow_space"}
	ca := store.SeenSession{SessionClass: entry.SessionCodingAgent, SessionClassReason: "dev_repo_path"}
	if got, _ := MergeSessionClass(dh, ca, SessionMergeMeta{SessionID: "host-a/tie", FromStart: false}); got.SessionClass != entry.SessionDirectHuman {
		t.Fatalf("non-FromStart swapped same-tier direct_human -> %q", got.SessionClass)
	}
	if got, _ := MergeSessionClass(dh, ca, SessionMergeMeta{SessionID: "host-a/tie", FromStart: true}); got.SessionClass != entry.SessionCodingAgent {
		t.Fatalf("FromStart did not swap same-tier direct_human -> coding_agent: %+v", got)
	}
}

// End-to-end R4-M1 repro: rewrite (Pass 1) -> same-day rerun after cold restart (Pass 2) ->
// next-day incremental turn (Pass 3) must preserve notice/persona_strong/meta_dev and emit Persona:.
func TestR4M1RewriteRerunColdRestartStaysManaged(t *testing.T) {
	day2 := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	day3 := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	hub := &rewritePagedHub{
		sessions: []hubapi.Session{
			{Machine: "host-a", ID: "ses-disp", Title: "worker", Updated: day2},
			{Machine: "host-a", ID: "ses-meta", Title: "meta", Cwd: "/repos/app", Updated: day2},
		},
		bySession: map[string]hubapi.ItemsPage{
			"host-a/ses-disp": {History: "v2", Items: []hubapi.Item{{Seq: 1, At: day2, Kind: hubapi.KindUser, Text: "Compacted disp turn"}}},
			"host-a/ses-meta": {History: "v2", Items: []hubapi.Item{{Seq: 1, At: day2, Kind: hubapi.KindUser, Text: "Compacted meta turn"}}},
		},
	}
	st := &store.State{
		Cursors: map[string]string{
			cursorKey("host-a/ses-disp"): "10|2026-12-20",
			cursorKey("host-a/ses-meta"): "10|2026-12-20",
		},
		SeenSessions: map[string]*store.SeenSession{
			"host-a/ses-disp": {
				Last: "2026-12-20", Cwd: "/ops/runner", ByPersona: true,
				SessionClass: entry.SessionDispatchedTask, SessionClassReason: ReasonFirstMsgNotice,
				FirstMsgOrigin: "notice", FirstMsgRelay: relay.RelayPersonaStrong,
			},
			"host-a/ses-meta": {
				Last: "2026-12-20", Cwd: "/repos/app",
				SessionClass: entry.SessionMetaDev, SessionClassReason: ReasonMetaDev,
				FirstMsgOrigin: "notice", FirstMsgRelay: relay.RelayPersonaStrong,
			},
		},
	}

	// Pass 1 (rewrite detection) and Pass 2 (cold restart same-day rerun where v.Rewritten==false).
	for pass := 1; pass <= 2; pass++ {
		src := With(nil, hub, time.UTC)
		src.Begin(st, "2026-12-21")
		_ = src.agentEntries(context.Background(), day2.Add(-time.Hour), day2.Add(time.Hour))
		for _, id := range []string{"host-a/ses-disp", "host-a/ses-meta"} {
			if _, err := src.agentDay(context.Background(), id, "2026-12-21"); err != nil {
				t.Fatalf("pass %d agentDay(%s): %v", pass, id, err)
			}
		}
		src.End(st, "2026-12-21", 2)
	}

	// Pass 3: next-day incremental turn on rewritten ses-meta must still be Persona: and automated.
	hub.sessions[1].Updated = day3
	hub.bySession["host-a/ses-meta"] = hubapi.ItemsPage{
		History: "v2",
		Items: []hubapi.Item{
			{Seq: 1, At: day2, Kind: hubapi.KindUser, Text: "Compacted meta turn"},
			{Seq: 2, At: day3, Kind: hubapi.KindUser, Text: "Day 3 follow-up on rewritten meta_dev"},
		},
	}
	src3 := With(nil, hub, time.UTC)
	src3.Begin(st, "2026-12-22")
	_ = src3.agentEntries(context.Background(), day3.Add(-time.Hour), day3.Add(time.Hour))
	lines, err := src3.agentDay(context.Background(), "host-a/ses-meta", "2026-12-22")
	if err != nil || len(lines) != 1 {
		t.Fatalf("pass 3 agentDay(ses-meta) = %+v (err=%v)", lines, err)
	}
	if !strings.Contains(lines[0], "Persona:") || strings.Contains(lines[0], "我:") {
		t.Fatalf("R4-M1: pass 3 attributed managed meta_dev turn to owner: %q", lines[0])
	}
	src3.End(st, "2026-12-22", 1)

	if ss := st.SeenSessions["host-a/ses-disp"]; ss.FirstMsgOrigin != "notice" || ss.FirstMsgRelay != relay.RelayPersonaStrong {
		t.Fatalf("R4-M1: ses-disp lost markers after rerun: %+v", ss)
	}
	if ss := st.SeenSessions["host-a/ses-meta"]; ss.SessionClass != entry.SessionMetaDev || ss.FirstMsgOrigin != "notice" || ss.FirstMsgRelay != relay.RelayPersonaStrong {
		t.Fatalf("R4-M1: ses-meta degraded after rerun: %+v", ss)
	}
	ev := entry.Evidence{
		Source: entry.SrcAgent, Ref: "agents/host-a/ses-meta", Day: "2026-12-22",
		Who: entry.WhoSelf, Role: "user", Authority: entry.AuthDirectSelfStatement, Quote: "Day 3 follow-up",
	}
	if got := entry.ClassifyOwnerQuote(ev, st.QuoteHint(ev.Ref), entry.ProfileDefault); got != entry.OwnerQuoteAutomated {
		t.Fatalf("R4-M1: ClassifyOwnerQuote = %q, want automated", got)
	}
}

// End-to-end R4-M2 repro: misclassified coding_agent session encountering stronger meta_dev
// or notice/persona_strong on rewrite must upgrade and emit Persona: on subsequent reads.
func TestR4M2MisclassifiedUpgradesOnRewrite(t *testing.T) {
	day2 := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	day3 := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	hub := &rewritePagedHub{
		sessions: []hubapi.Session{
			{Machine: "host-a", ID: "ses-upg-meta", Title: "dev", Cwd: "/repos/app", Updated: day2},
			{Machine: "host-a", ID: "ses-upg-relay", Title: "dev2", Cwd: "/repos/app", Updated: day2},
		},
		bySession: map[string]hubapi.ItemsPage{
			"host-a/ses-upg-meta": {
				History: "v2",
				Items: []hubapi.Item{
					{Seq: 1, At: day2, Kind: hubapi.KindUser, Text: "Update CLAUDE.md and SKILL.md rules"},
					{Seq: 2, At: day2.Add(time.Minute), Kind: hubapi.KindFold, Fold: &hubapi.Fold{From: 2, To: 4, Calls: 4, Files: []string{"CLAUDE.md"}}},
				},
			},
			"host-a/ses-upg-relay": {
				History: "v2",
				Items: []hubapi.Item{
					{Seq: 1, At: day2, Kind: hubapi.KindNotice, Notice: "persona", Text: "<persona-context kind=\"task\">brief</persona-context>\nRun automated verification"},
				},
			},
		},
	}
	st := &store.State{
		Cursors: map[string]string{
			cursorKey("host-a/ses-upg-meta"):  "10|2026-12-20",
			cursorKey("host-a/ses-upg-relay"): "10|2026-12-20",
		},
		SeenSessions: map[string]*store.SeenSession{
			"host-a/ses-upg-meta": {
				Last: "2026-12-20", Cwd: "/repos/app",
				SessionClass: entry.SessionCodingAgent, SessionClassReason: "dev_repo_path", FirstMsgOrigin: "user",
			},
			"host-a/ses-upg-relay": {
				Last: "2026-12-20", Cwd: "/repos/app",
				SessionClass: entry.SessionCodingAgent, SessionClassReason: "dev_repo_path",
				FirstMsgOrigin: "user", FirstMsgRelay: relay.RelayPersonaWeak,
			},
		},
	}

	src := With(nil, hub, time.UTC)
	src.Begin(st, "2026-12-21")
	_ = src.agentEntries(context.Background(), day2.Add(-time.Hour), day2.Add(time.Hour))
	for _, id := range []string{"host-a/ses-upg-meta", "host-a/ses-upg-relay"} {
		if _, err := src.agentDay(context.Background(), id, "2026-12-21"); err != nil {
			t.Fatalf("agentDay(%s): %v", id, err)
		}
	}
	src.End(st, "2026-12-21", 2)

	if ss := st.SeenSessions["host-a/ses-upg-meta"]; ss.SessionClass != entry.SessionMetaDev || ss.SessionClassReason != ReasonMetaDev {
		t.Fatalf("R4-M2: ses-upg-meta did not upgrade to meta_dev: %+v", ss)
	}
	if ss := st.SeenSessions["host-a/ses-upg-relay"]; ss.SessionClass != entry.SessionDispatchedTask ||
		ss.FirstMsgOrigin != "notice" || ss.FirstMsgRelay != relay.RelayPersonaStrong {
		t.Fatalf("R4-M2: ses-upg-relay did not upgrade origin/relay: %+v", ss)
	}

	// Pass 2: next-day follow-up turns on both upgraded sessions must emit Persona: and automated.
	hub.sessions[0].Updated, hub.sessions[1].Updated = day3, day3
	hub.bySession["host-a/ses-upg-meta"] = hubapi.ItemsPage{
		History: "v2",
		Items:   append(hub.bySession["host-a/ses-upg-meta"].Items, hubapi.Item{Seq: 5, At: day3, Kind: hubapi.KindUser, Text: "Plain follow-up"}),
	}
	hub.bySession["host-a/ses-upg-relay"] = hubapi.ItemsPage{
		History: "v2",
		Items:   append(hub.bySession["host-a/ses-upg-relay"].Items, hubapi.Item{Seq: 2, At: day3, Kind: hubapi.KindUser, Text: "Plain follow-up"}),
	}
	src2 := With(nil, hub, time.UTC)
	src2.Begin(st, "2026-12-22")
	_ = src2.agentEntries(context.Background(), day3.Add(-time.Hour), day3.Add(time.Hour))
	for _, id := range []string{"host-a/ses-upg-meta", "host-a/ses-upg-relay"} {
		lines, err := src2.agentDay(context.Background(), id, "2026-12-22")
		if err != nil || len(lines) != 1 {
			t.Fatalf("pass 2 agentDay(%s) = %+v (err=%v)", id, lines, err)
		}
		if !strings.Contains(lines[0], "Persona:") || strings.Contains(lines[0], "我:") {
			t.Fatalf("R4-M2: upgraded session %s attributed turn to owner: %q", id, lines[0])
		}
		ev := entry.Evidence{
			Source: entry.SrcAgent, Ref: "agents/" + id, Day: "2026-12-22",
			Who: entry.WhoSelf, Role: "user", Authority: entry.AuthDirectSelfStatement, Quote: "Plain follow-up",
		}
		if got := entry.ClassifyOwnerQuote(ev, st.QuoteHint(ev.Ref), entry.ProfileDefault); got != entry.OwnerQuoteAutomated {
			t.Fatalf("R4-M2: ClassifyOwnerQuote(%s) = %q, want automated", id, got)
		}
	}
}

// Guard agents.go:442: folded() must backfill missing Cwd and ByPersona from s.seen when Hub re-listing omits them.
func TestFoldedFillSessionFromSeenCwdAndByPersona(t *testing.T) {
	day := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	hub := &rewritePagedHub{
		sessions: []hubapi.Session{
			{Machine: "host-a", ID: "ses-cwd-only", Title: "worker", Updated: day}, // Cwd omitted
			{Machine: "host-a", ID: "ses-byp-only", Title: "worker", Updated: day}, // ByPersona omitted
		},
		bySession: map[string]hubapi.ItemsPage{
			"host-a/ses-cwd-only": {Items: []hubapi.Item{{Seq: 1, At: day, Kind: hubapi.KindUser, Text: "Plain prompt"}}},
			"host-a/ses-byp-only": {Items: []hubapi.Item{{Seq: 1, At: day, Kind: hubapi.KindUser, Text: "Plain prompt"}}},
		},
	}
	st := &store.State{
		SeenSessions: map[string]*store.SeenSession{
			"host-a/ses-cwd-only": {Last: "2026-12-20", Cwd: "/worktrees/task-todo-77"},
			"host-a/ses-byp-only": {Last: "2026-12-20", ByPersona: true},
		},
	}
	src := With(nil, hub, time.UTC)
	src.Begin(st, "2026-12-21")
	_ = src.agentEntries(context.Background(), day.Add(-time.Hour), day.Add(time.Hour))
	for _, id := range []string{"host-a/ses-cwd-only", "host-a/ses-byp-only"} {
		lines, err := src.agentDay(context.Background(), id, "2026-12-21")
		if err != nil || len(lines) != 1 || !strings.Contains(lines[0], "Persona:") {
			t.Fatalf("agentDay(%s) = %+v (err=%v), want Persona:", id, lines, err)
		}
		if diagCls := src.diag[id].sessionClass; diagCls != entry.SessionDispatchedTask {
			t.Fatalf("folded() diag[%s].sessionClass = %q, want dispatched_task", id, diagCls)
		}
	}
	src.End(st, "2026-12-21", 2)
	if ss := st.SeenSessions["host-a/ses-cwd-only"]; ss.SessionClass != entry.SessionDispatchedTask || ss.SessionClassReason != "worktree_ops_path" {
		t.Fatalf("ses-cwd-only not classified from persisted Cwd: %+v", ss)
	}
	if ss := st.SeenSessions["host-a/ses-byp-only"]; ss.SessionClass != entry.SessionDispatchedTask || ss.SessionClassReason != "by_persona" || !ss.ByPersona {
		t.Fatalf("ses-byp-only not classified from persisted ByPersona: %+v", ss)
	}
}
