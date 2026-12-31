package archiveread

import (
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func archiveRec(machine, session string, archived bool, changed time.Time) Record {
	return Record{
		Session:   storedSession{MachineID: machine, SessionID: session, Status: proto.StatusOffline, State: proto.StateOffline},
		Archived:  archived,
		ChangedAt: changed,
	}
}

func TestRowAndRowOf(t *testing.T) {
	changed := time.Date(2026, 12, 19, 1, 0, 0, 0, time.UTC)
	rec := archiveRec("mac", "s1", true, changed)
	row := Row(rec)
	if !row.Archived || row.ArchiveChangedAt == nil || !row.ArchiveChangedAt.Equal(changed) {
		t.Fatalf("Row did not settle archive marks: %+v", row)
	}
	if row.Status != proto.StatusOffline {
		t.Fatalf("Row changed status unexpectedly: %s", row.Status)
	}

	key := RuntimeListID("mac", "s1")
	records := map[string]Record{key: rec}
	got, ok := RowOf("mac", "s1", records)
	if !ok || got.SessionID != "s1" || !got.Archived {
		t.Fatalf("RowOf = (%+v, %v), want the record row", got, ok)
	}
	if _, ok := RowOf("mac", "missing", records); ok {
		t.Fatal("RowOf found a missing session")
	}
	// A key can exist under the machine's id but carry another machine's snapshot; RowOf must reject it.
	foreign := rec
	foreign.Session.MachineID = "box"
	records[key] = foreign
	if _, ok := RowOf("mac", "s1", records); ok {
		t.Fatal("RowOf returned a record whose snapshot belongs to another machine")
	}
}

func TestMarkSessionsMarksRowsAndListsKeys(t *testing.T) {
	now := time.Now().UTC()
	changed := now.Add(-24 * time.Hour)
	list := []proto.Session{{
		MachineID: "mac", SessionID: "live", Agent: "claude",
		Status: proto.StatusOffline, State: proto.StateOffline, UpdatedAt: now.Add(-48 * time.Hour),
	}}
	rec := archiveRec("mac", "live", true, changed)
	records := map[string]Record{RuntimeListID("mac", "live"): rec}

	listed := MarkSessions("mac", list, records, nil, 0)
	if !list[0].Archived {
		t.Fatal("MarkSessions did not archive the idle row")
	}
	if want := RuntimeListID("mac", "live") + "\n"; listed != want {
		t.Fatalf("listed keys = %q, want %q", listed, want)
	}

	// A pending durable restore keeps the row visible even though the record is archived.
	pending := map[string]bool{RuntimeListID("mac", "live"): true}
	visible := []proto.Session{{MachineID: "mac", SessionID: "live", Status: proto.StatusOffline, State: proto.StateOffline,
		UpdatedAt: now.Add(-48 * time.Hour)}}
	MarkSessions("mac", visible, records, pending, 0)
	if visible[0].Archived {
		t.Fatal("pending restore was hidden before its write succeeded")
	}
}

func TestRowRecordUsesAliasesAndNewestWins(t *testing.T) {
	older := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	newer := older.Add(10 * 24 * time.Hour)
	s := proto.Session{MachineID: "mac", SessionID: "new-id"}
	s.SetAliases([]string{"old-id"})
	records := map[string]Record{
		RuntimeListID("mac", "old-id"): archiveRec("mac", "old-id", true, older),
		RuntimeListID("mac", "new-id"): archiveRec("mac", "new-id", true, newer),
	}
	var listed strings.Builder
	rec, ok := RowRecord("mac", &s, records, &listed)
	if !ok || rec.ChangedAt != newer {
		t.Fatalf("RowRecord = %v ok=%v, want the newer own-id record", rec.ChangedAt, ok)
	}
	// Alias keys are listed first, then the own id.
	wantListed := RuntimeListID("mac", "old-id") + "\n" + RuntimeListID("mac", "new-id") + "\n"
	if listed.String() != wantListed {
		t.Fatalf("listed = %q, want %q", listed.String(), wantListed)
	}

	// A strictly newer alias record wins over the own-id record.
	records[RuntimeListID("mac", "old-id")] = archiveRec("mac", "old-id", true, newer.Add(time.Hour))
	rec, ok = RowRecord("mac", &s, records, nil)
	if !ok || !rec.ChangedAt.Equal(newer.Add(time.Hour)) {
		t.Fatalf("newer alias did not win: %v ok=%v", rec.ChangedAt, ok)
	}
}

func TestLookupKeyWritesEveryFoundKey(t *testing.T) {
	records := map[string]Record{
		RuntimeListID("mac", "a"): archiveRec("mac", "a", true, time.Now()),
	}
	var listed strings.Builder
	if _, ok := LookupKey("mac", "a", records, &listed); !ok {
		t.Fatal("LookupKey missed the ASCII fast path")
	}
	if listed.String() != RuntimeListID("mac", "a")+"\n" {
		t.Fatalf("listed = %q", listed.String())
	}
	// A non-ASCII id falls back to JSON marshalling and still round-trips.
	unicode := "会话-😀"
	records[RuntimeListID("mac", unicode)] = archiveRec("mac", unicode, false, time.Now())
	if _, ok := LookupKey("mac", unicode, records, nil); !ok {
		t.Fatal("LookupKey missed the escaped fallback key")
	}
}

func TestTailKeysSortedBoundaryAndMachineFilter(t *testing.T) {
	records := map[string]Record{
		RuntimeListID("mac", "c"): archiveRec("mac", "c", true, time.Now()),
		RuntimeListID("mac", "a"): archiveRec("mac", "a", false, time.Now()),
		RuntimeListID("mac", "b"): archiveRec("mac", "b", true, time.Now()),
		RuntimeListID("box", "d"): archiveRec("box", "d", true, time.Now()),
	}
	// Nothing listed: every mac key, sorted; the other machine is excluded.
	keys := TailKeys("mac", records, "")
	if strings.Join(keys, ",") != strings.Join([]string{
		RuntimeListID("mac", "a"), RuntimeListID("mac", "b"), RuntimeListID("mac", "c"),
	}, ",") {
		t.Fatalf("TailKeys = %v, want sorted mac keys", keys)
	}
	// One listed key is removed from the tail.
	listed := RuntimeListID("mac", "a") + "\n"
	keys = TailKeys("mac", records, listed)
	if strings.Join(keys, ",") != strings.Join([]string{
		RuntimeListID("mac", "b"), RuntimeListID("mac", "c"),
	}, ",") {
		t.Fatalf("TailKeys with listed = %v", keys)
	}
	// A trailing newline / empty lines do not create phantom seen keys.
	keys = TailKeys("mac", records, listed+"\n")
	if len(keys) != 2 {
		t.Fatalf("double newline changed tail: %v", keys)
	}
}

func TestNewTailSplitsInSortedOrder(t *testing.T) {
	records := map[string]Record{
		RuntimeListID("mac", "z-arch"): archiveRec("mac", "z-arch", true, time.Now()),
		RuntimeListID("mac", "a-rest"): archiveRec("mac", "a-rest", false, time.Now()),
		RuntimeListID("mac", "m-arch"): archiveRec("mac", "m-arch", true, time.Now()),
	}
	tail := NewTail("mac", &records, records, "")
	if len(tail.Keys) != 3 {
		t.Fatalf("Keys = %v", tail.Keys)
	}
	if strings.Join(tail.Restored, ",") != RuntimeListID("mac", "a-rest") {
		t.Fatalf("Restored = %v", tail.Restored)
	}
	wantArchived := []string{RuntimeListID("mac", "m-arch"), RuntimeListID("mac", "z-arch")}
	if strings.Join(tail.Archived, ",") != strings.Join(wantArchived, ",") {
		t.Fatalf("Archived = %v, want %v", tail.Archived, wantArchived)
	}
}

func TestAppliedWholeAndApart(t *testing.T) {
	records := map[string]Record{
		RuntimeListID("mac", "tail-rest"): archiveRec("mac", "tail-rest", false, time.Now()),
		RuntimeListID("mac", "tail-arch"): archiveRec("mac", "tail-arch", true, time.Now()),
	}
	applied := Applied{
		List: []proto.Session{
			{SessionID: "visible"},
			{SessionID: "listed-arch", Archived: true},
		},
		Records:  records,
		Tail:     []string{RuntimeListID("mac", "tail-rest"), RuntimeListID("mac", "tail-arch")},
		Restored: []string{RuntimeListID("mac", "tail-rest")},
		Archived: []string{RuntimeListID("mac", "tail-arch")},
	}

	whole := applied.Whole()
	wantWhole := []string{"visible", "listed-arch", "tail-rest", "tail-arch"}
	if got := sessionIDs(whole); strings.Join(got, ",") != strings.Join(wantWhole, ",") {
		t.Fatalf("Whole order = %v, want %v", got, wantWhole)
	}
	// Whole with no tail returns the same underlying list.
	if noTail := (Applied{List: applied.List}).Whole(); len(noTail) != 2 {
		t.Fatalf("empty Tail should return List unchanged, got %d", len(noTail))
	}

	shown, part := applied.Apart()
	if got := sessionIDs(shown); strings.Join(got, ",") != "visible,tail-rest" {
		t.Fatalf("Apart shown = %v, want visible,tail-rest", got)
	}
	if got := sessionIDs(part.Rows); strings.Join(got, ",") != "listed-arch" {
		t.Fatalf("Apart part.Rows = %v, want listed-arch", got)
	}
	if strings.Join(part.Keys, ",") != RuntimeListID("mac", "tail-arch") {
		t.Fatalf("Part.Keys = %v", part.Keys)
	}
	if part.Records == nil || len(part.Records) != 2 {
		t.Fatalf("Part did not carry the record set: %+v", part.Records)
	}
}

func sessionIDs(rows []proto.Session) []string {
	out := make([]string, 0, len(rows))
	for _, r := range rows {
		out = append(out, r.SessionID)
	}
	return out
}

// The ledger says when it archived a session, and nothing about a session it restored, one it has no record of, the
// same id on another computer, or before it was read.
func TestArchivedAtReportsWhenTheSessionWasArchived(t *testing.T) {
	archivedAt := time.Date(2026, 12, 19, 1, 0, 0, 0, time.UTC)
	var ledger Publication
	if _, ok := ledger.ArchivedAt("mac", "s1"); ok {
		t.Fatal("a ledger that was not read reported an archive")
	}
	records := map[string]Record{
		RuntimeListID("mac", "s1"): archiveRec("mac", "s1", true, archivedAt),
		RuntimeListID("mac", "s2"): archiveRec("mac", "s2", false, archivedAt),
	}
	ledger.Store(&records)
	for _, tc := range []struct {
		name, machine, session string
		want                   bool
	}{
		{"archived", "mac", "s1", true},
		{"restored", "mac", "s2", false},
		{"no record", "mac", "s3", false},
		{"the same id on another computer", "box", "s1", false},
	} {
		at, got := ledger.ArchivedAt(tc.machine, tc.session)
		if got != tc.want || got && !at.Equal(archivedAt) || !got && !at.IsZero() {
			t.Errorf("%s: ArchivedAt = %v, %t, want archived=%t at %v", tc.name, at, got, tc.want, archivedAt)
		}
	}
}

func TestArchivedAtSessionMatchesAliasesAndNewestRestore(t *testing.T) {
	t1 := time.Date(2026, 12, 19, 1, 0, 0, 0, time.UTC)
	t2 := t1.Add(time.Minute)
	var ledger Publication
	if _, ok := ledger.ArchivedAtSession("mac", "s1"); ok {
		t.Fatal("unloaded ledger reported archived")
	}
	aliasedArchived := archiveRec("mac", "canon-1", true, t1)
	aliasedArchived.Session.Hierarchy = &proto.SessionHierarchy{Aliases: []string{"pane-1"}}
	overriddenArchived := archiveRec("mac", "canon-2", true, t1)
	overriddenArchived.Session.Hierarchy = &proto.SessionHierarchy{Aliases: []string{"pane-2"}}
	records := map[string]Record{
		RuntimeListID("mac", "canon-1"): aliasedArchived,
		RuntimeListID("mac", "canon-2"): overriddenArchived,
		RuntimeListID("mac", "pane-2"):  archiveRec("mac", "pane-2", false, t2),
		RuntimeListID("mac", "old-3"):   archiveRec("mac", "old-3", true, t1),
	}
	ledger.Store(&records)
	for _, tc := range []struct {
		name, machine, session string
		aliases                []string
		want                   bool
		wantAt                 time.Time
	}{
		{"direct id", "mac", "canon-1", nil, true, t1},
		{"saved record alias", "mac", "pane-1", nil, true, t1},
		{"live alias to archived key", "mac", "new-3", []string{"old-3"}, true, t1},
		{"newer restore beats older alias archive", "mac", "pane-2", nil, false, time.Time{}},
		{"other machine ignored", "box", "pane-1", nil, false, time.Time{}},
		{"empty session ignored", "mac", "", nil, false, time.Time{}},
	} {
		at, got := ledger.ArchivedAtSession(tc.machine, tc.session, tc.aliases...)
		if got != tc.want || !at.Equal(tc.wantAt) {
			t.Errorf("%s: ArchivedAtSession = (%v, %t), want (%v, %t)", tc.name, at, got, tc.wantAt, tc.want)
		}
	}
}

func TestReadOnlyActivityDoesNotPlanARestore(t *testing.T) {
	at := time.Unix(100, 0).UTC()
	key := RuntimeListID("box", "chat")
	ledger := map[string]Record{key: archiveRec("box", "chat", true, at)}
	pending := map[string]bool{}
	rows := []proto.Session{{SessionID: "chat", UpdatedAt: at.Add(time.Minute)}}
	MarkSessions("box", rows, ledger, pending, 0)
	if rows[0].Archived || !ledger[key].Archived || len(pending) != 0 {
		t.Fatal("a read must reflect activity without changing the archive or scheduling a write")
	}
	var snapshot Publication
	snapshot.Store(&ledger)
	if got := snapshot.Project("box", nil, 0, true).Whole(); len(got) != 1 || !got[0].Archived {
		t.Fatal("the stored row should remain archived")
	}
	next, _ := PlanRestores("box", rows, ledger, pending, 0, func() time.Time { return at.Add(2 * time.Minute) })
	if rec, ok := next[key]; !ok || rec.Archived || !pending[key] || !ledger[key].Archived || rec.Source == nil || rec.Source.Action != proto.ArchiveActionActivityRestore {
		t.Fatal("publication should plan a restore in a separate ledger")
	}
}

// What is kept of a bot's chat says whose it is: the row made of it is told from an ordinary session's by that alone, once the
// computer lists the chat no more. A record from before says it with the next list that has the chat, and changes in nothing else.
func TestARecordSaysWhoseChatItIs(t *testing.T) {
	chat := proto.Session{MachineID: "mac", SessionID: "chat", Title: "Release notes", Status: proto.StatusIdle, UpdatedAt: time.Now().Add(-time.Hour).UTC()}
	chat.SetBot(&proto.BotRef{ID: "b1", Name: "Helper", Home: true, Untitled: true})
	want := proto.BotRef{ID: "b1", Name: "Helper", Untitled: true} // which is the open Home Chat is for the computer to say
	plain := chat
	plain.SetBot(nil)
	if kept := Snapshot(chat); kept.Bot() == nil || *kept.Bot() != want || !chat.Bot().Home {
		t.Fatalf("kept as %+v, the row itself %+v", kept.Bot(), chat.Bot())
	}
	if kept := Snapshot(plain); kept.IsBot() || kept.Hierarchy != nil {
		t.Fatalf("a session of nobody's kept as %+v", kept.Hierarchy)
	}
	at := time.Now().UTC()
	for _, archived := range []bool{true, false} {
		key := RuntimeListID("mac", "chat")
		old := map[string]Record{key: {Session: KeepSession(Snapshot(plain)), Archived: archived, ChangedAt: at}, "other": archiveRec("mac", "other", true, at)}
		if next, _ := PlanRestores("mac", []proto.Session{plain}, old, map[string]bool{}, 0, time.Now); next != nil {
			t.Errorf("archived %t: written for a session of nobody's", archived)
		}
		next, _ := PlanRestores("mac", []proto.Session{chat}, old, map[string]bool{}, 0, time.Now)
		rec, stays := next[key], old[key]
		if !rec.OfBot() || *rec.Session.Hierarchy.Bot != want || stays.OfBot() || len(next) != 2 {
			t.Fatalf("archived %t: the record is %+v, it was %+v", archived, rec, stays)
		}
		if rec.Archived != archived || !rec.ChangedAt.Equal(at) || rec.Session.Title != "Release notes" || !rec.Session.UpdatedAt.Equal(stays.Session.UpdatedAt) {
			t.Errorf("archived %t: more of it changed: %+v", archived, rec)
		}
		if row := Row(rec); row.Bot() == nil || *row.Bot() != want || row.Archived != archived {
			t.Errorf("archived %t: its row is %+v", archived, row)
		}
		if again, _ := PlanRestores("mac", []proto.Session{chat}, next, map[string]bool{}, 0, time.Now); again != nil {
			t.Errorf("archived %t: written again", archived)
		}
	}
}
