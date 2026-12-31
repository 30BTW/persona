package sessionspatch_test

import (
	"errors"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/archiveread"
	"github.com/nwverse/persona/server/internal/assistant/sessionspatch"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/hub/sessioncache"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

func archivedRow(id, title string) proto.Session {
	return proto.Session{
		MachineID: "m1",
		SessionID: id,
		Title:     title,
		Archived:  true,
		Status:    proto.StatusIdle,
	}
}

func sameArchivedSet(a, b []proto.Session) bool {
	if len(a) != len(b) {
		return false
	}
	ma := make(map[string]proto.Session, len(a))
	for _, r := range a {
		ma[r.SessionID] = r
	}
	for _, r := range b {
		got, ok := ma[r.SessionID]
		if !ok || got.Title != r.Title || got.MachineID != r.MachineID || got.Archived != r.Archived {
			return false
		}
	}
	return true
}

func TestArchivedPatchIncrementalEquivalence(t *testing.T) {
	var hist sessionspatch.History
	var hubState sessioncache.ArchivedList
	epoch := new(byte)
	var hubRows []proto.Session
	var hubAt map[string]int

	type sentEvent struct {
		name  string
		full  *assistantwire.FleetArchived
		patch *assistantwire.FleetArchivedPatch
	}
	var events []sentEvent
	tell := func(event string, params any) error {
		switch event {
		case assistantwire.EventFleetArchived:
			p := params.(assistantwire.FleetArchived)
			events = append(events, sentEvent{name: event, full: &p})
			hubRows = slices.Clone(p.Sessions)
			hubAt = sessioncache.ArchivedIndex(hubRows)
			hubState.Take(epoch, "assistant", p.Incomplete)
		case assistantwire.EventFleetArchivedPatch:
			p := params.(assistantwire.FleetArchivedPatch)
			events = append(events, sentEvent{name: event, patch: &p})
			next, nextAt, ok := hubState.Apply(epoch, "assistant", hubRows, hubAt, p)
			if !ok {
				t.Fatalf("hub rejected patch base=%v upsert=%d remove=%d", p.Base, len(p.Upsert), len(p.Remove))
			}
			hubRows, hubAt = next, nextAt
		default:
			t.Fatalf("unexpected event %q", event)
		}
		return nil
	}
	attach := func(string, []proto.Session) {}

	steps := []struct {
		name       string
		rows       []proto.Session
		hide       map[[2]string]bool
		reset      bool
		forget     bool
		wantEvent  string
		wantUpsert int
		wantRemove int
	}{
		{
			name:      "initial full baseline",
			rows:      []proto.Session{archivedRow("s1", "One"), archivedRow("s2", "Two"), archivedRow("s3", "Three")},
			wantEvent: assistantwire.EventFleetArchived,
		},
		{
			name:      "no-op skips send",
			rows:      []proto.Session{archivedRow("s1", "One"), archivedRow("s2", "Two"), archivedRow("s3", "Three")},
			wantEvent: "",
		},
		{
			name:       "add one row sends incremental patch",
			rows:       []proto.Session{archivedRow("s1", "One"), archivedRow("s2", "Two"), archivedRow("s3", "Three"), archivedRow("s4", "Four")},
			wantEvent:  assistantwire.EventFleetArchivedPatch,
			wantUpsert: 1,
		},
		{
			name:       "update one row sends single upsert",
			rows:       []proto.Session{archivedRow("s1", "One"), archivedRow("s2", "Two-Updated"), archivedRow("s3", "Three"), archivedRow("s4", "Four")},
			wantEvent:  assistantwire.EventFleetArchivedPatch,
			wantUpsert: 1,
		},
		{
			name:       "delete two rows sends removals only",
			rows:       []proto.Session{archivedRow("s2", "Two-Updated"), archivedRow("s4", "Four")},
			wantEvent:  assistantwire.EventFleetArchivedPatch,
			wantRemove: 2,
		},
		{
			name:       "hide filter removes hidden row incrementally",
			rows:       []proto.Session{archivedRow("s2", "Two-Updated"), archivedRow("s4", "Four")},
			hide:       map[[2]string]bool{{"m1", "s4"}: true},
			wantEvent:  assistantwire.EventFleetArchivedPatch,
			wantRemove: 1,
		},
		{
			name:       "simultaneous add update delete",
			rows:       []proto.Session{archivedRow("s2", "Two-Final"), archivedRow("s5", "Five")},
			wantEvent:  assistantwire.EventFleetArchivedPatch,
			wantUpsert: 2,
		},
		{
			name:      "ResetArchived forces full baseline on reconnect",
			rows:      []proto.Session{archivedRow("s2", "Two-Final"), archivedRow("s5", "Five")},
			reset:     true,
			wantEvent: assistantwire.EventFleetArchived,
		},
		{
			name:       "post-reconnect patch resumes from base 0",
			rows:       []proto.Session{archivedRow("s2", "Two-Final"), archivedRow("s5", "Five"), archivedRow("s6", "Six")},
			wantEvent:  assistantwire.EventFleetArchivedPatch,
			wantUpsert: 1,
		},
		{
			name:      "ForgetArchived forces full baseline after resync",
			rows:      []proto.Session{archivedRow("s2", "Two-Final"), archivedRow("s5", "Five"), archivedRow("s6", "Six")},
			forget:    true,
			wantEvent: assistantwire.EventFleetArchived,
		},
	}

	for _, tc := range steps {
		t.Run(tc.name, func(t *testing.T) {
			if tc.reset {
				epoch = new(byte)
				hist.ResetArchived()
			}
			if tc.forget {
				hist.ForgetArchived("m1")
			}
			before := len(events)
			ok := hist.TellArchivedPatch("m1", archiveread.Part{Rows: tc.rows}, tc.hide, true, attach, tell)
			if !ok {
				t.Fatal("TellArchivedPatch returned false")
			}
			if tc.wantEvent == "" {
				if len(events) != before {
					t.Fatalf("expected no event, got %+v", events[before:])
				}
			} else {
				if len(events) != before+1 {
					t.Fatalf("expected 1 event, got %d", len(events)-before)
				}
				ev := events[before]
				if ev.name != tc.wantEvent {
					t.Fatalf("event = %q, want %q", ev.name, tc.wantEvent)
				}
				if ev.patch != nil {
					if len(ev.patch.Upsert) != tc.wantUpsert || len(ev.patch.Remove) != tc.wantRemove {
						t.Fatalf("patch upsert=%d remove=%d, want (%d,%d)", len(ev.patch.Upsert), len(ev.patch.Remove), tc.wantUpsert, tc.wantRemove)
					}
				}
			}
			var expected []proto.Session
			for _, r := range tc.rows {
				if !tc.hide[[2]string{"m1", r.SessionID}] {
					expected = append(expected, r)
				}
			}
			if !sameArchivedSet(hubRows, expected) {
				t.Fatalf("hub archived mismatch:\ngot:  %+v\nwant: %+v", hubRows, expected)
			}
		})
	}
}

func TestArchivedPatchOldHubFallback(t *testing.T) {
	var hist sessionspatch.History
	var gotEvents []string
	tell := func(event string, _ any) error {
		gotEvents = append(gotEvents, event)
		return nil
	}
	attach := func(string, []proto.Session) {}

	if !hist.TellArchivedPatch("m1", archiveread.Part{Rows: []proto.Session{archivedRow("s1", "One")}}, nil, false, attach, tell) {
		t.Fatal("first old-hub tell failed")
	}
	if !hist.TellArchivedPatch("m1", archiveread.Part{Rows: []proto.Session{archivedRow("s1", "One"), archivedRow("s2", "Two")}}, nil, false, attach, tell) {
		t.Fatal("second old-hub tell failed")
	}
	if len(gotEvents) != 2 || gotEvents[0] != assistantwire.EventFleetArchived || gotEvents[1] != assistantwire.EventFleetArchived {
		t.Fatalf("old hub received unexpected events: %v", gotEvents)
	}
}

func TestArchivedPatchIncompleteAndSendFailureFallback(t *testing.T) {
	var hist sessionspatch.History
	gen := new(byte)
	var events []string
	failNext := false
	tell := func(event string, _ any) error {
		if failNext {
			failNext = false
			return errors.New("write failed")
		}
		events = append(events, event)
		return nil
	}
	attach := func(string, []proto.Session) {}

	// 1. Complete baseline -> full EventFleetArchived.
	d, ok := hist.Delivery("m1", gen, sessionspatch.SourceComplete(), nil, true)
	if !ok || !d.Begin(gen) {
		t.Fatal("complete delivery rejected")
	}
	if !d.TellArchivedPatch(archiveread.Part{Rows: []proto.Session{archivedRow("s1", "One")}}, nil, true, attach, tell) {
		t.Fatal("baseline failed")
	}
	d.Finish(true)

	// 2. Partial (incomplete) delivery -> full EventFleetArchived with Incomplete=true, invalidates patch baseline.
	d, ok = hist.Delivery("m1", gen, sessionspatch.SourcePartial(), nil, true)
	if !ok || !d.Begin(gen) {
		t.Fatal("partial delivery rejected")
	}
	if !d.TellArchivedPatch(archiveread.Part{Rows: []proto.Session{archivedRow("s1", "One"), archivedRow("s2", "Two")}}, nil, true, attach, tell) {
		t.Fatal("partial tell failed")
	}
	d.Finish(true)

	// 3. Recovery to complete -> must send fresh full EventFleetArchived baseline, then patches resume.
	d, ok = hist.Delivery("m1", gen, sessionspatch.SourceComplete(), nil, true)
	if !ok || !d.Begin(gen) {
		t.Fatal("recovery delivery rejected")
	}
	if !d.TellArchivedPatch(archiveread.Part{Rows: []proto.Session{archivedRow("s1", "One"), archivedRow("s2", "Two")}}, nil, true, attach, tell) {
		t.Fatal("recovery tell failed")
	}
	d.Finish(true)

	// 4. Next mutation -> incremental patch.
	d, ok = hist.Delivery("m1", gen, sessionspatch.SourceComplete(), nil, true)
	if !ok || !d.Begin(gen) {
		t.Fatal("patch delivery rejected")
	}
	if !d.TellArchivedPatch(archiveread.Part{Rows: []proto.Session{archivedRow("s1", "One"), archivedRow("s2", "Two"), archivedRow("s3", "Three")}}, nil, true, attach, tell) {
		t.Fatal("patch tell failed")
	}
	d.Finish(true)

	// 5. Failed patch write clears baseline so next publish sends full EventFleetArchived.
	failNext = true
	d, ok = hist.Delivery("m1", gen, sessionspatch.SourceComplete(), nil, true)
	if !ok || !d.Begin(gen) {
		t.Fatal("failing delivery rejected")
	}
	if d.TellArchivedPatch(archiveread.Part{Rows: []proto.Session{archivedRow("s1", "One")}}, nil, true, attach, tell) {
		t.Fatal("expected failed tell to return false")
	}
	d.Finish(false)

	d, ok = hist.Delivery("m1", gen, sessionspatch.SourceComplete(), nil, true)
	if !ok || !d.Begin(gen) {
		t.Fatal("post-error delivery rejected")
	}
	if !d.TellArchivedPatch(archiveread.Part{Rows: []proto.Session{archivedRow("s1", "One")}}, nil, true, attach, tell) {
		t.Fatal("post-error tell failed")
	}
	d.Finish(true)

	want := []string{
		assistantwire.EventFleetArchived,
		assistantwire.EventFleetArchived,
		assistantwire.EventFleetArchived,
		assistantwire.EventFleetArchivedPatch,
		assistantwire.EventFleetArchived,
	}
	if !slices.Equal(events, want) {
		t.Fatalf("events = %v, want %v", events, want)
	}
}

// The hub is told which sessions nobody is given a row of: all of them with each whole list, and with a patch when they changed, also when
// no archived row did. An older hub reads none of it.
func TestArchivedTellsWhatIsWithheld(t *testing.T) {
	h, hide := &sessionspatch.History{}, map[[2]string]bool{{"m1", "s2"}: true, {"m2", "elsewhere"}: true}
	part := archiveread.Part{Rows: []proto.Session{archivedRow("s1", "One"), archivedRow("s2", "Two")}}
	var event string
	var withheld *[]wireids.SessionID
	var rows int
	tell := func(what string, patch bool, wantEvent string, wantRows int, want ...wireids.SessionID) {
		t.Helper()
		event, withheld, rows = "", nil, 0
		h.TellArchivedPatch("m1", part, hide, patch, func(string, []proto.Session) {}, func(e string, params any) error {
			event = e
			switch p := params.(type) {
			case assistantwire.FleetArchived:
				withheld, rows = p.Withheld, len(p.Sessions)
			case assistantwire.FleetArchivedPatch:
				withheld, rows = p.Withheld, len(p.Upsert)+len(p.Remove)
			}
			return nil
		})
		if event != wantEvent || rows != wantRows || (withheld == nil) != (want == nil) || withheld != nil && !slices.Equal(*withheld, want) {
			t.Errorf("%s: %q with %d rows and %v, want %q, %d and %v", what, event, rows, withheld, wantEvent, wantRows, want)
		}
	}
	tell("the whole list", true, assistantwire.EventFleetArchived, 1, "s2")
	tell("nothing new", true, "", 0)
	hide[[2]string{"m1", "live"}] = true
	tell("a session that is not archived", true, assistantwire.EventFleetArchivedPatch, 0, "live", "s2")
	part.Rows[0].Title = "Another"
	tell("a row alone", true, assistantwire.EventFleetArchivedPatch, 1)
	delete(hide, [2]string{"m1", "s2"})
	delete(hide, [2]string{"m1", "live"})
	tell("lifted", true, assistantwire.EventFleetArchivedPatch, 1, []wireids.SessionID{}...)
	h.ResetArchived()
	tell("a hub without patches", false, assistantwire.EventFleetArchived, 2, []wireids.SessionID{}...)
}
