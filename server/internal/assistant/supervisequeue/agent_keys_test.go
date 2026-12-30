package supervisequeue

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"
)

func TestScopeAgentSlotAndReportID(t *testing.T) {
	// Distinct agents on the same task get distinct ReportIDs for the same report kind.
	idA := ReportID("todo_1", "blocked", "k1", "", "", "server", "agent-a", nil)
	idB := ReportID("todo_1", "blocked", "k2", "", "", "server", "agent-b", nil)
	idC := ReportID("todo_1", "blocked", "k3", "", "", "node-2", "agent-a", nil)
	if idA == idB || idA == idC || idB == idC {
		t.Fatalf("expected distinct per-agent report slots, got A=%q B=%q C=%q", idA, idB, idC)
	}
	if idA != "todo_1|report:blocked@agent:server/agent-a" {
		t.Fatalf("unexpected idA = %q", idA)
	}

	// Unattributed or partial source stays task-level.
	taskLevel := ReportID("todo_1", "blocked", "k1", "", "", "", "", nil)
	if taskLevel != "todo_1|report:blocked" {
		t.Fatalf("unattributed ReportID = %q, want task-level", taskLevel)
	}
	if got := ReportID("todo_1", "blocked", "k1", "", "", "server", "", nil); got != taskLevel {
		t.Fatalf("machine-only ReportID = %q, want %q", got, taskLevel)
	}
	if got := ReportID("todo_1", "blocked", "k1", "", "", "", "agent-a", nil); got != taskLevel {
		t.Fatalf("session-only ReportID = %q, want %q", got, taskLevel)
	}

	// Whitespace trimming normalizes identical agents to the same slot.
	if trimmed := ReportID("todo_1", "blocked", "k1", "", "", " server ", " agent-a ", nil); trimmed != idA {
		t.Fatalf("whitespace-padded ReportID = %q, want %q", trimmed, idA)
	}

	// Successor generations append @after:<gen> after @agent:<m>/<s>, keep AgentSlotScope,
	// and strip back to the pre-upgrade task-level generation slot.
	genA := ReportID("todo_1", "blocked", "k1", "", "gen42", "server", "agent-a", nil)
	if genA != idA+"@after:gen42" {
		t.Fatalf("generation ReportID = %q, want %q", genA, idA+"@after:gen42")
	}
	if scope := AgentSlotScope(genA); scope != "server/agent-a" {
		t.Fatalf("AgentSlotScope(%q) = %q, want server/agent-a", genA, scope)
	}
	legacyGen := ReportID("todo_1", "blocked", "k1", "", "gen42", "", "", nil)
	if legacy := LegacyPendingSlot(genA); legacy != legacyGen {
		t.Fatalf("LegacyPendingSlot(%q) = %q, want %q", genA, legacy, legacyGen)
	}
	if !IsLegacySlotFor(legacyGen, genA) {
		t.Fatalf("IsLegacySlotFor(%q, %q) = false, want true", legacyGen, genA)
	}
	if !ShouldMigratePendingSlot(legacyGen, genA, "report", "k1", "", false) {
		t.Fatalf("ShouldMigratePendingSlot(%q, %q) = false, want true", legacyGen, genA)
	}
	if legacy := LegacyPendingSlot(idA); legacy != taskLevel {
		t.Fatalf("LegacyPendingSlot(%q) = %q, want %q", idA, legacy, taskLevel)
	}

	// Suffix variants (readonly-stop, delivery-association, missing-delivery-pr, promise, wait-until-dialog)
	// with and without @after:<gen> strip and migrate cleanly.
	variants := []struct {
		name, key, assoc, gen string
	}{
		{name: "readonly_stop", key: ReadonlyStopKey + "edit", gen: ""},
		{name: "readonly_stop_gen", key: ReadonlyStopKey + "edit", gen: "gen9"},
		{name: "delivery_assoc_gen", key: "k2", assoc: "https://example.com/org/repo/pull/1", gen: "gen10"},
		{name: "missing_pr_gen", key: "missing-delivery-pr:k3", gen: "gen11"},
		{name: "promise_gen", key: "promise:p1", gen: "gen12"},
		{name: "wait_dialog_gen", key: "wait-until-dialog@d1", gen: "gen13"},
	}
	for _, tc := range variants {
		oldTask := ReportID("todo_1", "blocked", tc.key, tc.assoc, tc.gen, "", "", nil)
		newScoped := ReportID("todo_1", "blocked", tc.key, tc.assoc, tc.gen, "server", "agent-a", nil)
		aliasScoped := ReportID("todo_1", "blocked", tc.key, tc.assoc, tc.gen, "box-alias", "agent-a", nil)
		if got := LegacyPendingSlot(newScoped); got != oldTask {
			t.Fatalf("%s: LegacyPendingSlot(%q) = %q, want %q", tc.name, newScoped, got, oldTask)
		}
		if !IsLegacySlotFor(oldTask, newScoped) {
			t.Fatalf("%s: IsLegacySlotFor(%q, %q) = false", tc.name, oldTask, newScoped)
		}
		if !IsLegacySlotFor(aliasScoped, newScoped) {
			t.Fatalf("%s: IsLegacySlotFor(%q, %q) = false", tc.name, aliasScoped, newScoped)
		}
		if !ShouldMigratePendingSlot(oldTask, newScoped, "report", tc.key, tc.assoc, false) {
			t.Fatalf("%s: ShouldMigratePendingSlot(%q, %q) = false", tc.name, oldTask, newScoped)
		}
		if !MatchesPendingSlot(newScoped, oldTask) {
			t.Fatalf("%s: MatchesPendingSlot(%q, %q) = false", tc.name, newScoped, oldTask)
		}
	}

	// Embedded-machine slots (foreground_stalled, leader_down) recognize machine alias rekeying
	// only when the session matches.
	if !IsLegacySlotFor("todo_1|foreground_stalled@box-alias/sA", "todo_1|foreground_stalled@server/sA") {
		t.Fatal("expected foreground_stalled alias slot to match canonical slot")
	}
	if IsLegacySlotFor("todo_1|foreground_stalled@box-alias/sB", "todo_1|foreground_stalled@server/sA") {
		t.Fatal("foreground_stalled slots for different sessions must not match")
	}
	if !IsLegacySlotFor("leader_down@box-alias/lead-1", "leader_down@server/lead-1") {
		t.Fatal("expected leader_down alias slot to match canonical slot")
	}
	if IsLegacySlotFor("leader_down@box-alias/lead-2", "leader_down@server/lead-1") {
		t.Fatal("leader_down slots for different sessions must not match")
	}
}

func TestAgentScopedSlotIDDistinguishesPerAgentAndTaskLevelKinds(t *testing.T) {
	perAgentKinds := []string{"idle", "interrupted", "unjudged", "review"}
	for _, kind := range perAgentKinds {
		a := AgentScopedSlotID("todo_1", kind, "m1", "s1")
		b := AgentScopedSlotID("todo_1", kind, "m1", "s2")
		task := AgentScopedSlotID("todo_1", kind, "", "")
		if a == b || a == task || b == task {
			t.Fatalf("kind %s did not isolate agents: a=%q b=%q task=%q", kind, a, b, task)
		}
		if LegacyPendingSlot(a) != task {
			t.Fatalf("LegacyPendingSlot(%q) = %q, want %q", a, LegacyPendingSlot(a), task)
		}
		if !MatchesPendingSlot(a, task) || !MatchesPendingSlot(task, task) {
			t.Fatalf("MatchesPendingSlot failed for %s: a=%q task=%q", kind, a, task)
		}
	}

	taskOnlyKinds := []string{"all_stopped", "outage_recovery", "stalled", "no_progress", "needs_you", "loop_noop", "orphaned", "recovered", "decision_reply", "failed", "started", "overdue", "estimate_due", "stale_todo", "todo_ready", "parked_due"}
	for _, kind := range taskOnlyKinds {
		a := AgentScopedSlotID("todo_1", kind, "m1", "s1")
		task := "todo_1|" + kind
		if a != task {
			t.Fatalf("task-level kind %s must not be agent-scoped: got %q, want %q", kind, a, task)
		}
	}
}

func TestCompactSignalsIsolatesSameKindPerAgentAndSupersedingTransients(t *testing.T) {
	base := time.Date(2026, 12, 30, 5, 0, 0, 0, time.UTC)
	type agentSig struct {
		todo, kind, report, key, machine, session, detail string
		at                                                time.Time
	}
	idOf := func(s agentSig) string {
		if s.kind == "report" {
			return ReportID(s.todo, s.report, s.key, "", "", s.machine, s.session, nil)
		}
		return AgentScopedSlotID(s.todo, s.kind, s.machine, s.session)
	}
	metaOf := func(s agentSig) SignalMeta {
		return DescribeSignal(s.todo, idOf(s), s.kind, s.report, false, s.at)
	}
	merge := func(older, newer agentSig) agentSig {
		if newer.kind == "report" && older.key != newer.key {
			newer.detail = JoinReportDetail(older.detail, newer.detail)
		}
		return newer
	}

	in := []agentSig{
		// Two agents both emit blocked reports -> must stay separate.
		{todo: "todo_1", kind: "report", report: "blocked", key: "a1", machine: "m1", session: "sA", detail: "A blocked 1", at: base},
		{todo: "todo_1", kind: "report", report: "blocked", key: "b1", machine: "m1", session: "sB", detail: "B blocked 1", at: base.Add(time.Second)},
		// Same agent A emits a second blocked report -> folds into A's slot only.
		{todo: "todo_1", kind: "report", report: "blocked", key: "a2", machine: "m1", session: "sA", detail: "A blocked 2", at: base.Add(2 * time.Second)},
		// Agent A and Agent B both have idle stop snapshots; Agent A then sends report:done.
		// Agent A's report:done must prune ONLY Agent A's idle snapshot, never Agent B's!
		{todo: "todo_1", kind: "idle", key: "stA", machine: "m1", session: "sA", detail: "A stopped", at: base.Add(3 * time.Second)},
		{todo: "todo_1", kind: "idle", key: "stB", machine: "m1", session: "sB", detail: "B stopped", at: base.Add(4 * time.Second)},
		{todo: "todo_1", kind: "report", report: "done", key: "doneA", machine: "m1", session: "sA", detail: "A done", at: base.Add(5 * time.Second)},
	}

	got, stats := CompactSignals(in, metaOf, merge)
	if stats.FoldedDuplicates() != 1 || stats.PrunedSuperseded() != 1 {
		t.Fatalf("unexpected stats: folded=%d pruned=%d, want 1/1; got=%+v", stats.FoldedDuplicates(), stats.PrunedSuperseded(), got)
	}
	if len(got) != 4 {
		t.Fatalf("expected 4 surviving signals (blocked A, blocked B, idle B, done A), got %d: %+v", len(got), got)
	}
	byID := map[string]agentSig{}
	for _, s := range got {
		byID[idOf(s)] = s
	}
	if a := byID[ReportID("todo_1", "blocked", "", "", "", "m1", "sA", nil)]; !strings.Contains(a.detail, "A blocked 1") || !strings.Contains(a.detail, "A blocked 2") || strings.Contains(a.detail, "B blocked") {
		t.Fatalf("agent A blocked detail corrupted: %+v", a)
	}
	if b := byID[ReportID("todo_1", "blocked", "", "", "", "m1", "sB", nil)]; b.detail != "B blocked 1" {
		t.Fatalf("agent B blocked detail corrupted: %+v", b)
	}
	if _, ok := byID[AgentScopedSlotID("todo_1", "idle", "m1", "sA")]; ok {
		t.Fatal("agent A's own idle transient was not pruned by agent A's newer done report")
	}
	if _, ok := byID[AgentScopedSlotID("todo_1", "idle", "m1", "sB")]; !ok {
		t.Fatal("agent B's idle transient was wrongly pruned by agent A's done report")
	}

	// A task-level superseding signal (review without agent scope) prunes earlier transients across all agents.
	withTaskReview := append(slices.Clone(in), agentSig{todo: "todo_1", kind: "review", key: "rev1", at: base.Add(6 * time.Second)})
	got2, stats2 := CompactSignals(withTaskReview, metaOf, merge)
	if stats2.PrunedSuperseded() != 2 {
		t.Fatalf("task-level review should prune both agents' earlier idle transients, pruned=%d got=%+v", stats2.PrunedSuperseded(), got2)
	}
}

func TestAckAndMigrateLegacyPendingSlots(t *testing.T) {
	type sig struct {
		todo, kind, report, key, gen, machine, session, detail string
		at                                                     time.Time
	}
	idOf := func(s sig) string {
		switch s.kind {
		case "report":
			return ReportID(s.todo, s.report, s.key, "", s.gen, s.machine, s.session, nil)
		case "foreground_stalled":
			return s.todo + "|foreground_stalled@" + s.machine + "/" + s.session
		case "leader_down":
			return "leader_down@" + s.machine + "/" + s.session
		default:
			return AgentScopedSlotID(s.todo, s.kind, s.machine, s.session)
		}
	}
	identity := func(s sig) (string, string) { return idOf(s), s.key }
	same := func(a, b sig) bool { return a.key == b.key }
	noopRemove := func(s sig, _ []string) sig { return s }

	// Direct Ack on an unmigrated legacy task-level slot (including @after:<gen>) removes
	// the matching agent's entry while leaving another agent's or an unattributed entry untouched.
	sigA := sig{todo: "todo_1", kind: "report", report: "blocked", key: "kA", machine: "server", session: "sA"}
	sigB := sig{todo: "todo_1", kind: "report", report: "blocked", key: "kA", machine: "server", session: "sB"}
	sigUnattr := sig{todo: "todo_1", kind: "report", report: "blocked", key: "kA"}
	sigGenA := sig{todo: "todo_1", kind: "report", report: "blocked", key: "kGenA", gen: "gen42", machine: "server", session: "sA"}
	sigGenB := sig{todo: "todo_1", kind: "report", report: "blocked", key: "kGenA", gen: "gen42", machine: "server", session: "sB"}

	pendingMatch := map[string]sig{"todo_1|report:blocked": sigA}
	Ack(pendingMatch, []sig{sigA}, identity, same, noopRemove)
	if len(pendingMatch) != 0 {
		t.Fatalf("legacy slot matching agent A was not acknowledged: %+v", pendingMatch)
	}

	pendingGenMatch := map[string]sig{"todo_1|report:blocked@after:gen42": sigGenA}
	Ack(pendingGenMatch, []sig{sigGenA}, identity, same, noopRemove)
	if len(pendingGenMatch) != 0 {
		t.Fatalf("legacy @after:<gen> slot matching agent A was not acknowledged: %+v", pendingGenMatch)
	}

	pendingGenOther := map[string]sig{"todo_1|report:blocked@after:gen42": sigGenB}
	Ack(pendingGenOther, []sig{sigGenA}, identity, same, noopRemove)
	if len(pendingGenOther) != 1 {
		t.Fatalf("ack for agent A wrongly deleted legacy @after:<gen> slot owned by agent B: %+v", pendingGenOther)
	}

	pendingOtherAgent := map[string]sig{"todo_1|report:blocked": sigB}
	Ack(pendingOtherAgent, []sig{sigA}, identity, same, noopRemove)
	if len(pendingOtherAgent) != 1 {
		t.Fatalf("ack for agent A wrongly deleted legacy slot owned by agent B: %+v", pendingOtherAgent)
	}

	pendingUnattr := map[string]sig{"todo_1|report:blocked": sigUnattr}
	Ack(pendingUnattr, []sig{sigA}, identity, same, noopRemove)
	if len(pendingUnattr) != 1 {
		t.Fatalf("ack for agent A wrongly deleted unattributed legacy slot: %+v", pendingUnattr)
	}
	Ack(pendingUnattr, []sig{sigUnattr}, identity, same, noopRemove)
	if len(pendingUnattr) != 0 {
		t.Fatalf("ack for unattributed signal failed to delete its legacy slot: %+v", pendingUnattr)
	}

	// MigratePendingSlots normalizes aliases, moves legacy attributed slots (including @after:<gen>,
	// readonly-stop, foreground_stalled, and leader_down), merges duplicates keeping earliest time
	// and newest payload, preserves unattributed slots, and is idempotent on a second pass.
	base := time.Date(2026, 12, 30, 5, 0, 0, 0, time.UTC)
	pending := map[string]sig{
		"todo_1|report:blocked":                          {todo: "todo_1", kind: "report", report: "blocked", key: "k1", machine: "alias-box", session: "sA", detail: "old", at: base},
		"todo_1|report:blocked@agent:server/sA":          {todo: "todo_1", kind: "report", report: "blocked", key: "k2", machine: "server", session: "sA", detail: "new", at: base.Add(time.Second)},
		"todo_1|report:blocked@after:gen42":              {todo: "todo_1", kind: "report", report: "blocked", key: "kg1", gen: "gen42", machine: "alias-box", session: "sA", detail: "gen-old", at: base},
		"todo_1|report:blocked@readonly-stop@after:gen7": {todo: "todo_1", kind: "report", report: "blocked", key: ReadonlyStopKey + "edit", gen: "gen7", machine: "server", session: "sB", detail: "ro-gen", at: base},
		"todo_1|report:question":                         {todo: "todo_1", kind: "report", report: "question", key: "q1", detail: "task-level", at: base},
		"todo_1|idle":                                    {todo: "todo_1", kind: "idle", key: "i1", machine: "alias-box", session: "sB", at: base},
		"todo_1|foreground_stalled@alias-box/sA":         {todo: "todo_1", kind: "foreground_stalled", key: "fs1", machine: "alias-box", session: "sA", detail: "older-stall", at: base},
		"todo_1|foreground_stalled@server/sA":            {todo: "todo_1", kind: "foreground_stalled", key: "fs2", machine: "server", session: "sA", detail: "newer-stall", at: base.Add(5 * time.Second)},
		"todo_1|foreground_stalled@alias-box/sB":         {todo: "todo_1", kind: "foreground_stalled", key: "fsB", machine: "server", session: "sB", detail: "already-norm-value", at: base.Add(2 * time.Second)},
		"leader_down@alias-box/lead-1":                   {kind: "leader_down", key: "ld1", machine: "alias-box", session: "lead-1", detail: "lead-alias", at: base.Add(3 * time.Second)},
	}
	normalize := func(s sig) (sig, bool) {
		if s.machine == "alias-box" {
			s.machine = "server"
			return s, true
		}
		return s, false
	}
	shouldMigrate := func(oldID, newID string, s sig) bool {
		return ShouldMigratePendingSlot(oldID, newID, s.kind, s.key, "", false)
	}
	merge := func(existing, incoming sig) sig {
		return MergeMigratedSlot(existing, incoming, func(s sig) time.Time { return s.at }, func(s sig, at time.Time) sig { s.at = at; return s }, func(older, newer sig) sig {
			if newer.kind == "report" && older.key != newer.key {
				newer.detail = JoinReportDetail(older.detail, newer.detail)
			}
			return newer
		})
	}

	if !MigratePendingSlots(pending, normalize, idOf, shouldMigrate, merge) {
		t.Fatal("expected first migration pass to report changes")
	}
	if MigratePendingSlots(pending, normalize, idOf, shouldMigrate, merge) {
		t.Fatal("expected second migration pass to be an idempotent no-op")
	}
	for id, s := range pending {
		if want := idOf(s); id != want {
			t.Fatalf("after migration slot %q != canonical id %q (%+v)", id, want, s)
		}
	}
	if _, hasOld := pending["todo_1|report:blocked"]; hasOld {
		t.Fatalf("legacy attributed report key remained: %+v", pending)
	}
	if _, hasOldGen := pending["todo_1|report:blocked@after:gen42"]; hasOldGen {
		t.Fatalf("legacy @after:<gen> report key remained: %+v", pending)
	}
	if _, hasOldRO := pending["todo_1|report:blocked@readonly-stop@after:gen7"]; hasOldRO {
		t.Fatalf("legacy readonly-stop @after:<gen> report key remained: %+v", pending)
	}
	if _, hasOldIdle := pending["todo_1|idle"]; hasOldIdle {
		t.Fatalf("legacy attributed idle key remained: %+v", pending)
	}
	if _, hasOldFS := pending["todo_1|foreground_stalled@alias-box/sA"]; hasOldFS {
		t.Fatalf("legacy foreground_stalled alias key remained: %+v", pending)
	}
	if _, hasOldFSB := pending["todo_1|foreground_stalled@alias-box/sB"]; hasOldFSB {
		t.Fatalf("mismatched foreground_stalled alias key remained: %+v", pending)
	}
	if _, hasOldLD := pending["leader_down@alias-box/lead-1"]; hasOldLD {
		t.Fatalf("legacy leader_down alias key remained: %+v", pending)
	}
	if got := pending["todo_1|report:blocked@agent:server/sA"]; got.detail != "old\n\u2014\nnew" || got.key != "k2" || !got.at.Equal(base) {
		t.Fatalf("migrated+merged report slot mismatch: %+v", got)
	}
	if got, ok := pending["todo_1|report:blocked@agent:server/sA@after:gen42"]; !ok || got.machine != "server" || got.detail != "gen-old" {
		t.Fatalf("migrated @after:<gen> report slot mismatch: ok=%v got=%+v", ok, got)
	}
	if got, ok := pending["todo_1|report:blocked@readonly-stop@agent:server/sB@after:gen7"]; !ok || got.detail != "ro-gen" {
		t.Fatalf("migrated readonly-stop @after:<gen> slot mismatch: ok=%v got=%+v", ok, got)
	}
	if got, ok := pending["todo_1|foreground_stalled@server/sA"]; !ok || got.key != "fs2" || got.detail != "newer-stall" || !got.at.Equal(base) {
		t.Fatalf("merged foreground_stalled slot did not preserve earliest time + newest payload: ok=%v got=%+v", ok, got)
	}
	if got, ok := pending["todo_1|foreground_stalled@server/sB"]; !ok || got.detail != "already-norm-value" {
		t.Fatalf("rekeyed foreground_stalled slot mismatch: ok=%v got=%+v", ok, got)
	}
	if got, ok := pending["leader_down@server/lead-1"]; !ok || got.machine != "server" || got.detail != "lead-alias" {
		t.Fatalf("rekeyed leader_down slot mismatch: ok=%v got=%+v", ok, got)
	}
	if got, ok := pending["todo_1|report:question"]; !ok || got.detail != "task-level" {
		t.Fatalf("unattributed task-level question lost during migration: %+v", pending)
	}
	if got, ok := pending["todo_1|idle@agent:server/sB"]; !ok || got.machine != "server" {
		t.Fatalf("migrated idle slot mismatch: %+v", pending)
	}

	// Canonical Ack removes migrated @after:<gen>, foreground_stalled, and leader_down with zero residue.
	Ack(pending, []sig{
		pending["todo_1|report:blocked@agent:server/sA@after:gen42"],
		pending["todo_1|foreground_stalled@server/sA"],
		pending["leader_down@server/lead-1"],
	}, identity, same, noopRemove)
	for _, gone := range []string{
		"todo_1|report:blocked@agent:server/sA@after:gen42",
		"todo_1|foreground_stalled@server/sA",
		"leader_down@server/lead-1",
	} {
		if _, still := pending[gone]; still {
			t.Fatalf("canonical Ack left %q in pending: %+v", gone, pending)
		}
	}

	// DeletePendingSlots clears both exact task-level and all @agent: derivatives,
	// without touching decision-handback slots (@undelivered|...).
	pending["todo_1|idle@undelivered|2026-12-30T05:00:00Z"] = sig{todo: "todo_1", kind: "idle", key: "undelivered|2026-12-30T05:00:00Z"}
	DeletePendingSlots(pending, "todo_1|idle", "todo_1|report:question")
	if _, ok := pending["todo_1|idle@agent:server/sB"]; ok {
		t.Fatal("DeletePendingSlots missed per-agent idle slot")
	}
	if _, ok := pending["todo_1|report:question"]; ok {
		t.Fatal("DeletePendingSlots missed task-level question slot")
	}
	if _, ok := pending["todo_1|idle@undelivered|2026-12-30T05:00:00Z"]; !ok {
		t.Fatal("DeletePendingSlots wrongly deleted decision-handback slot")
	}
}

// Unconditional property-based tests (short-adapted step bounds, zero time.Sleep, zero -short skip).
func TestRapidPerAgentKeyInjectivityAndRoundTrip(t *testing.T) {
	adversarial := []string{
		"", " ", "server", "box-alias", "m/1", "m@after:x", "m|pipe", "m:colon", "m%2F", "  trim  ", "node.01", "\xe4\xb8\xad",
	}
	todos := []string{"todo_1", "todo_2", "todo_a|b"}
	reports := []string{"blocked", "question", "done", "progress"}
	reportKeys := []string{"k", ReadonlyStopKey + "edit", "missing-delivery-pr:k", "promise:p1", "wait-until-dialog@d1"}
	kinds := []string{"idle", "interrupted", "unjudged", "review", "needs_you", "stalled", "no_progress", "loop_noop", "all_stopped", "outage_recovery", "failed"}

	rapid.Check(t, func(rt *rapid.T) {
		todo := rapid.SampledFrom(todos).Draw(rt, "todo")
		rep := rapid.SampledFrom(reports).Draw(rt, "report")
		rkey := rapid.SampledFrom(reportKeys).Draw(rt, "rkey")
		assoc := ""
		if rkey == "k" && rapid.Bool().Draw(rt, "hasAssoc") {
			assoc = "https://example.com/org/repo/pull/7"
		}
		m1 := rapid.SampledFrom(adversarial).Draw(rt, "m1")
		s1 := rapid.SampledFrom(adversarial).Draw(rt, "s1")
		m2 := rapid.SampledFrom(adversarial).Draw(rt, "m2")
		s2 := rapid.SampledFrom(adversarial).Draw(rt, "s2")
		gen1 := rapid.SampledFrom([]string{"", "g1", "g2"}).Draw(rt, "gen1")
		gen2 := rapid.SampledFrom([]string{"", "g1", "g2"}).Draw(rt, "gen2")

		id1 := ReportID(todo, rep, rkey, assoc, gen1, m1, s1, nil)
		id2 := ReportID(todo, rep, rkey, assoc, gen2, m2, s2, nil)

		tm1, ts1 := strings.TrimSpace(m1), strings.TrimSpace(s1)
		tm2, ts2 := strings.TrimSpace(m2), strings.TrimSpace(s2)
		comp1 := tm1 != "" && ts1 != ""
		comp2 := tm2 != "" && ts2 != ""

		// Invariant 1: injectivity -- distinct (complete-agent, generation) tuples never collide.
		sameAgent := (!comp1 && !comp2) || (comp1 && comp2 && tm1 == tm2 && ts1 == ts2)
		if (id1 == id2) != (sameAgent && gen1 == gen2) {
			rt.Fatalf("ReportID collision/mismatch: (%q,%q,%q)->%q vs (%q,%q,%q)->%q", m1, s1, gen1, id1, m2, s2, gen2, id2)
		}

		// Invariant 2: legacy slot round-trip (including @after:<gen> and suffix variants) and scope extraction.
		baseNoGen := ReportID(todo, rep, rkey, assoc, "", "", "", nil)
		baseWithGen := ReportID(todo, rep, rkey, assoc, gen1, "", "", nil)
		if comp1 {
			if AgentSlotScope(id1) == "" {
				rt.Fatalf("complete agent report %q lost AgentSlotScope", id1)
			}
			if got := LegacyPendingSlot(id1); got != baseWithGen {
				rt.Fatalf("LegacyPendingSlot(%q) = %q, want %q", id1, got, baseWithGen)
			}
			if !IsLegacySlotFor(baseWithGen, id1) {
				rt.Fatalf("IsLegacySlotFor(%q, %q) = false", baseWithGen, id1)
			}
			if !ShouldMigratePendingSlot(baseWithGen, id1, "report", rkey, assoc, false) {
				rt.Fatalf("ShouldMigratePendingSlot(%q, %q) = false", baseWithGen, id1)
			}
			if !MatchesPendingSlot(id1, baseNoGen) || !MatchesPendingSlot(id1, baseWithGen) {
				rt.Fatalf("MatchesPendingSlot(%q, %q/%q) = false", id1, baseNoGen, baseWithGen)
			}
		} else {
			if id1 != baseWithGen {
				rt.Fatalf("incomplete source (%q,%q) did not stay task-level: %q != %q", m1, s1, id1, baseWithGen)
			}
			if AgentSlotScope(id1) != "" || LegacyPendingSlot(id1) != "" {
				rt.Fatalf("task-level slot %q reported non-empty scope/legacy", id1)
			}
		}

		// Invariant 3: AgentScopedSlotID honors AgentScopedKind strictly.
		kind := rapid.SampledFrom(kinds).Draw(rt, "kind")
		k1 := AgentScopedSlotID(todo, kind, m1, s1)
		k2 := AgentScopedSlotID(todo, kind, m2, s2)
		if AgentScopedKind(kind) {
			if (k1 == k2) != sameAgent {
				rt.Fatalf("AgentScopedSlotID(%s) collision/mismatch: %q vs %q", kind, k1, k2)
			}
		} else {
			want := todo + "|" + kind
			if k1 != want || k2 != want {
				rt.Fatalf("task-level kind %s got scoped: k1=%q k2=%q want=%q", kind, k1, k2, want)
			}
		}
	})
}

func TestRapidMultiAgentPendingLifecycleAndLegacyMigration(t *testing.T) {
	maxSteps := 20
	if testing.Short() {
		maxSteps = 8
	}
	machines := []string{"server", "box-alias", "node-2"}
	canonical := func(m string) string {
		if m == "box-alias" {
			return "server"
		}
		return m
	}
	sessions := []string{"sA", "sB", "sC"}
	reports := []string{"blocked", "question", "done"}
	gens := []string{"", "gen1"}

	type item struct {
		todo, kind, report, key, gen, machine, session, detail string
		at, notBefore                                          time.Time
	}
	idOf := func(x item) string {
		switch x.kind {
		case "report":
			return ReportID(x.todo, x.report, x.key, "", x.gen, x.machine, x.session, nil)
		case "foreground_stalled":
			return x.todo + "|foreground_stalled@" + x.machine + "/" + x.session
		case "leader_down":
			return "leader_down@" + x.machine + "/" + x.session
		default:
			return AgentScopedSlotID(x.todo, x.kind, x.machine, x.session)
		}
	}
	identity := func(x item) (string, string) { return idOf(x), x.key }
	same := func(a, b item) bool { return a.key == b.key }
	noopRemove := func(x item, _ []string) item { return x }
	inspect := func(x item) (bool, string, string, string, time.Time) {
		return x.kind == "report", x.todo, canonical(x.machine), x.session, x.notBefore
	}
	clearHold := func(x item) item { x.notBefore = time.Time{}; return x }
	mergeItem := func(existing, incoming item) item {
		return MergeMigratedSlot(existing, incoming, func(x item) time.Time { return x.at }, func(x item, at time.Time) item { x.at = at; return x }, func(older, newer item) item {
			if newer.kind == "report" && older.key != newer.key {
				newer.detail = JoinReportDetail(older.detail, newer.detail)
			}
			return newer
		})
	}

	rapid.Check(t, func(rt *rapid.T) {
		base := time.Date(2026, 12, 30, 5, 0, 0, 0, time.UTC)
		pending := map[string]item{}
		// Seed 0..3 legacy entries: task-level reports (with or without @after:<gen> / readonly-stop)
		// and embedded-machine slots (foreground_stalled, leader_down) with possible machine aliases.
		legacyCount := rapid.IntRange(0, 3).Draw(rt, "legacyCount")
		for i := range legacyCount {
			at := base.Add(time.Duration(i) * time.Second)
			switch rapid.IntRange(0, 2).Draw(rt, fmt.Sprintf("leg_type_%d", i)) {
			case 0:
				rep := rapid.SampledFrom(reports).Draw(rt, fmt.Sprintf("leg_rep_%d", i))
				gen := rapid.SampledFrom(gens).Draw(rt, fmt.Sprintf("leg_gen_%d", i))
				ro := rapid.Bool().Draw(rt, fmt.Sprintf("leg_ro_%d", i))
				attributed := rapid.Bool().Draw(rt, fmt.Sprintf("leg_attr_%d", i))
				m, s := "", ""
				if attributed {
					m = rapid.SampledFrom(machines).Draw(rt, fmt.Sprintf("leg_m_%d", i))
					s = rapid.SampledFrom(sessions).Draw(rt, fmt.Sprintf("leg_s_%d", i))
				}
				key := fmt.Sprintf("legacy-%d", i)
				if ro {
					key = ReadonlyStopKey + key
				}
				legacyID := ReportID("todo_1", rep, key, "", gen, "", "", nil)
				pending[legacyID] = item{
					todo: "todo_1", kind: "report", report: rep, key: key, gen: gen,
					machine: m, session: s, detail: key,
					at:        at,
					notBefore: base.Add(2 * time.Minute),
				}
			case 1:
				m := rapid.SampledFrom(machines).Draw(rt, fmt.Sprintf("leg_fsm_%d", i))
				s := rapid.SampledFrom(sessions).Draw(rt, fmt.Sprintf("leg_fss_%d", i))
				key := fmt.Sprintf("fs-%d", i)
				pending["todo_1|foreground_stalled@"+m+"/"+s] = item{
					todo: "todo_1", kind: "foreground_stalled", key: key,
					machine: m, session: s, detail: key, at: at,
				}
			case 2:
				m := rapid.SampledFrom(machines).Draw(rt, fmt.Sprintf("leg_ldm_%d", i))
				s := rapid.SampledFrom(sessions).Draw(rt, fmt.Sprintf("leg_lds_%d", i))
				key := fmt.Sprintf("ld-%d", i)
				pending["leader_down@"+m+"/"+s] = item{
					kind: "leader_down", key: key,
					machine: m, session: s, detail: key, at: at,
				}
			}
		}

		scope := NewReportReleaseScope(true, 3, "", "")
		steps := rapid.IntRange(1, maxSteps).Draw(rt, "steps")
		for step := range steps {
			at := base.Add(time.Duration(step+10) * time.Second)
			switch rapid.IntRange(0, 4).Draw(rt, fmt.Sprintf("op_%d", step)) {
			case 0: // Migrate (restart recovery)
				beforeReportKeys := map[string]bool{}
				earliestByCanon := map[string]time.Time{}
				for _, x := range pending {
					if x.kind == "report" {
						beforeReportKeys[x.key] = true
					}
					norm := x
					norm.machine = canonical(norm.machine)
					cid := idOf(norm)
					if prev, ok := earliestByCanon[cid]; !ok || (!norm.at.IsZero() && norm.at.Before(prev)) {
						earliestByCanon[cid] = norm.at
					}
				}
				MigratePendingSlots(pending, func(x item) (item, bool) {
					c := canonical(x.machine)
					changed := c != x.machine
					x.machine = c
					return x, changed
				}, idOf, func(oldID, newID string, x item) bool {
					return ShouldMigratePendingSlot(oldID, newID, x.kind, x.key, "", false)
				}, mergeItem)
				// Every migrated entry's key must equal its canonical ID and preserve earliest At.
				for id, x := range pending {
					if want := idOf(x); id != want {
						rt.Fatalf("after migrate slot %q != canonical %q", id, want)
					}
					if wantAt, ok := earliestByCanon[id]; ok && !wantAt.IsZero() && !x.at.Equal(wantAt) {
						rt.Fatalf("after migrate slot %q lost earliest At: got %v want %v", id, x.at, wantAt)
					}
				}
				if MigratePendingSlots(pending, func(x item) (item, bool) {
					c := canonical(x.machine)
					changed := c != x.machine
					x.machine = c
					return x, changed
				}, idOf, func(oldID, newID string, x item) bool {
					return ShouldMigratePendingSlot(oldID, newID, x.kind, x.key, "", false)
				}, mergeItem) {
					rt.Fatal("MigratePendingSlots was not idempotent")
				}
				// No distinct agent's report detail was lost during migration.
				allDetails := ""
				for _, x := range pending {
					if x.kind == "report" {
						allDetails += "\n" + x.detail
					}
				}
				for k := range beforeReportKeys {
					if !strings.Contains(allDetails, k) {
						rt.Fatalf("migration lost report key %q: pending=%+v", k, pending)
					}
				}

			case 1: // New attributed mid-turn report from an agent
				m := canonical(rapid.SampledFrom(machines).Draw(rt, fmt.Sprintf("rep_m_%d", step)))
				s := rapid.SampledFrom(sessions).Draw(rt, fmt.Sprintf("rep_s_%d", step))
				rep := rapid.SampledFrom(reports).Draw(rt, fmt.Sprintf("rep_k_%d", step))
				gen := rapid.SampledFrom(gens).Draw(rt, fmt.Sprintf("rep_g_%d", step))
				x := item{
					todo: "todo_1", kind: "report", report: rep, key: fmt.Sprintf("r-%d", step), gen: gen,
					machine: m, session: s, detail: fmt.Sprintf("r-%d", step),
					at: at, notBefore: at.Add(2 * time.Minute),
				}
				id := idOf(x)
				snapshot := maps.Clone(pending)
				if cur, ok := pending[id]; ok {
					// Must only merge with the exact same canonical agent!
					if canonical(cur.machine) != m || cur.session != s {
						rt.Fatalf("cross-agent slot collision at %q: cur=(%q,%q) new=(%q,%q)", id, cur.machine, cur.session, m, s)
					}
					x.detail = JoinReportDetail(cur.detail, x.detail)
					if cur.notBefore.Before(x.notBefore) {
						x.notBefore = cur.notBefore
					}
				}
				pending[id] = x
				// Every other slot in pending must be completely untouched.
				for otherID, orig := range snapshot {
					if otherID != id && pending[otherID] != orig {
						rt.Fatalf("inserting %q mutated unrelated slot %q", id, otherID)
					}
				}

			case 2: // One agent stops -> only its own held reports release
				m := canonical(rapid.SampledFrom(machines).Draw(rt, fmt.Sprintf("stop_m_%d", step)))
				s := rapid.SampledFrom(sessions).Draw(rt, fmt.Sprintf("stop_s_%d", step))
				before := maps.Clone(pending)
				released := ReleaseHeldReports(pending, "todo_1", true, scope, m, s, inspect, clearHold)
				releasedSet := map[string]bool{}
				for _, id := range released {
					releasedSet[id] = true
				}
				for id, orig := range before {
					cur := pending[id]
					sameSrc := orig.kind == "report" && canonical(orig.machine) == m && orig.session == s
					if sameSrc && !orig.notBefore.IsZero() {
						if !releasedSet[id] || !cur.notBefore.IsZero() {
							rt.Fatalf("stopping (%s,%s) failed to release own held report %q", m, s, id)
						}
					} else {
						if releasedSet[id] || !cur.notBefore.Equal(orig.notBefore) {
							rt.Fatalf("stopping (%s,%s) wrongly released/mutated other report %q (%+v)", m, s, id, orig)
						}
					}
				}

			case 3: // Compact all current pending items -> distinct agents never fold into one another
				list := slices.Collect(maps.Values(pending))
				compacted, _ := CompactSignals(list, func(x item) SignalMeta {
					return DescribeSignal(x.todo, idOf(x), x.kind, x.report, false, x.at)
				}, func(older, newer item) item {
					if newer.kind == "report" && older.key != newer.key {
						newer.detail = JoinReportDetail(older.detail, newer.detail)
					}
					return newer
				})
				// Every non-superseded report (blocked/question/done) in pending must still be represented by agent.
				seenAfter := map[string]bool{}
				for _, x := range compacted {
					seenAfter[idOf(x)] = true
				}
				for _, x := range list {
					if x.kind == "report" && !seenAfter[idOf(x)] {
						rt.Fatalf("CompactSignals dropped report %q", idOf(x))
					}
				}

			case 4: // Ack one currently pending entry (normalized) -> must remove it without touching other agents
				if len(pending) == 0 {
					continue
				}
				keys := slices.Sorted(maps.Keys(pending))
				pickID := keys[rapid.IntRange(0, len(keys)-1).Draw(rt, fmt.Sprintf("ack_idx_%d", step))]
				target := pending[pickID]
				// Only test ack when machine is already canonical (mirrors post-normalization delivery ack).
				if canonical(target.machine) != target.machine {
					continue
				}
				before := maps.Clone(pending)
				Ack(pending, []item{target}, identity, same, noopRemove)
				if _, still := pending[pickID]; still {
					rt.Fatalf("Ack failed to remove %q (canonical id %q)", pickID, idOf(target))
				}
				for otherID, orig := range before {
					if otherID == pickID {
						continue
					}
					if _, ok := pending[otherID]; !ok {
						// Only allowed if otherID was the exact same canonical agent+key in a legacy/new duplicate pair.
						if idOf(orig) != idOf(target) || orig.key != target.key {
							rt.Fatalf("Ack of %q wrongly removed unrelated slot %q (%+v)", pickID, otherID, orig)
						}
					}
				}
			}
		}
	})
}
