package kb

import (
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/recordingwire"
)

// A meeting a connected app lists once per join (#28748). Feishu's meeting history keeps an entry each time someone
// joins: leaving and joining again, or joining from a second device, gives one meeting two `meetings` items, with ids
// and start times of their own. A recording carries one imported meeting, the one starting closest to it
// (writers.matchCalendar), and the Meetings list shows that one as the recording's row (#8872); the meeting's other
// entries would stay rows of their own beside it. The items carry no meeting number, so they cannot be told apart
// when they are imported without merging two meetings in a row that share a title. A recording can: it was running
// all along, so every entry of that title from that app starting within it is one of its joins.
//
// Every reader that shows meetings as entries leaves the folded ones out, from the one set meetingFold reads: List
// (the apps' list and its tags, the stats, kb.list, kb.recent, kb_list, and Find's entries), the searches
// (searcher.scanAll and collectTiered, through foldedMeetingFiles), a title kb_get resolves (resolveItemID) and the
// recording module's calendar items (CalendarItem.Folded, for the all-day recap's meetings; its matching reads them
// all, as before). A folded entry stays
// stored and readable by its id, and RecordingsAt names the recordings whose row stands for it.

// meetingFold is the imported meetings folded into recordings' rows, by stored ID (SafeID): for each, the recordings
// whose row stands for it.
type meetingFold map[string][]recordingwire.ID

// meetingFold reads the fold from meetings (the stored `meetings` items) and the recordings: an entry is folded into a
// recording's row when it is another entry of the meeting the recording carries as its imported meeting, from the same
// app (Source), with the same title, starting in the window the recording was matched in (recordingwire.MatchWindow).
// A recurring meeting's other occurrences share the title, not the window, and stay; an entry a recording carries as
// its own imported meeting is never folded, so every recording keeps the row it stands for. Read from what is stored
// each time, so entries imported before this, or after the recording was matched, fold too. Nil when none are.
//
// Each item's ID is made safe once, each app-and-title group is sorted by start, and each recording looks its window
// up in its group by binary search: a long recurring series costs a sort, not every recording times every occurrence.
func (e *Engine) meetingFold(meetings []*Item) meetingFold {
	recs := e.Store.recordingWindows()
	if len(recs) == 0 {
		return nil
	}
	carried := map[string]bool{}
	for _, r := range recs {
		carried[SafeID(string(r.ImportedMeeting.ID))] = true
	}
	type meeting struct{ source, title string }
	type entry struct {
		id string
		at time.Time
	}
	carrier := map[string]meeting{} // a carried item's group, by stored ID
	groups := map[meeting][]entry{}
	for _, it := range meetings {
		id, k := SafeID(it.ID), meeting{it.Source, strings.TrimSpace(it.Title)}
		switch {
		case k.title == "":
		case carried[id]:
			carrier[id] = k
		case !it.At.IsZero():
			groups[k] = append(groups[k], entry{id, it.At})
		}
	}
	for _, g := range groups {
		slices.SortFunc(g, func(a, b entry) int { return a.at.Compare(b.at) })
	}
	var fold meetingFold
	for _, r := range recs {
		k, ok := carrier[SafeID(string(r.ImportedMeeting.ID))]
		from, to, inTime := recordingwire.MatchWindow(r)
		if !ok || !inTime {
			continue
		}
		g := groups[k]
		i, _ := slices.BinarySearchFunc(g, from, func(x entry, t time.Time) int { return x.at.Compare(t) })
		for ; i < len(g) && g[i].at.Before(to); i++ {
			if fold == nil {
				fold = meetingFold{}
			}
			fold[g[i].id] = append(fold[g[i].id], r.ID)
		}
	}
	return fold
}

// recordingWindows are the recordings that carry an imported meeting, with what the fold reads of them: their id,
// start, end and imported meeting, from meta.json alone (as an upload's undo journal has it), not the room's
// meeting.json Recordings reads too.
func (s *Store) recordingWindows() []*Recording {
	var out []*Recording
	for _, id := range s.IDs(KindRecording) {
		if strings.HasPrefix(id, ".") {
			continue
		}
		var r struct {
			ID              recordingwire.ID          `json:"id"`
			StartedAt       time.Time                 `json:"started_at"`
			EndedAt         *time.Time                `json:"ended_at,omitempty"`
			Duration        float64                   `json:"duration"`
			ImportedMeeting *recordingwire.MeetingRef `json:"imported_meeting,omitempty"`
		}
		if ok, err := s.readEntityJSON(KindRecording, id, &r); !ok || err != nil {
			continue
		}
		if m := r.ImportedMeeting; m != nil && m.Kind == recordingwire.MeetingRefMeetings {
			out = append(out, &Recording{ID: r.ID, StartedAt: r.StartedAt, EndedAt: r.EndedAt, Duration: r.Duration, ImportedMeeting: m})
		}
	}
	return out
}

// foldedMeetingFiles reports whether a file of the data dir (rel, slash-separated) is a folded meeting's item: the
// searches pass over it as List leaves it out. The fold is read once, when the first meetings file is asked about, so
// a search that reaches none pays nothing; safe to ask from several goroutines.
func (e *Engine) foldedMeetingFiles() func(rel string) bool {
	fold := sync.OnceValue(func() meetingFold { return e.meetingFold(e.Store.Items(KindMeeting)) })
	return func(rel string) bool {
		kind, id, ok := entryOf(rel)
		return ok && kind == KindMeeting && len(fold()[id]) > 0
	}
}

// RecordingsAt are the recordings matched to calendar item kind/id (meetings or events; id as stored, or as the source
// gave it, made safe the way it is stored): as their calendar item, their imported meeting (#8872), or, for a meeting
// its app listed once per join, as the recording whose row stands for that entry too (#28748). kb_get names them under
// the item, as what holds its minutes.
func (e *Engine) RecordingsAt(kind, id string) []*Recording {
	id = SafeID(id)
	var folded []recordingwire.ID
	if kind == KindMeeting {
		folded = e.meetingFold(e.Store.Items(KindMeeting))[id]
	}
	names := func(ref *recordingwire.MeetingRef) bool {
		return ref != nil && ref.Kind == recordingwire.MeetingRefKind(kind) && SafeID(string(ref.ID)) == id
	}
	var out []*Recording
	for _, r := range e.Store.Recordings() {
		if names(r.Meeting) || names(r.ImportedMeeting) || slices.Contains(folded, r.ID) {
			out = append(out, r)
		}
	}
	return out
}
