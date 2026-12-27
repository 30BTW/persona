package sessioncache

import (
	"encoding/json"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// placeMemory is how long a session is remembered where it was once no list has it there.
const placeMemory = 30 * 24 * time.Hour

// SpaceBook knows which workspace each computer's sessions are in, and what that was called, as the last list that showed
// the workspace had it. Pins, mutes and to-do links know a workspace by "machine/name", so one renamed at its computer (in
// herdr, Orca or another host) loses them unless somebody notices: Take does, and CarryOver has them carried over.
//
// The zero SpaceBook is empty and ready to use. As JSON it goes to the next hub process.
type SpaceBook struct {
	mu       sync.Mutex
	machines map[string]*placedSessions
	carried  chan struct{} // closed once the renames handed to CarryOver last are done; nil before any
}

// placedSessions are one computer's, by id.
type placedSessions struct {
	at         map[string]place
	listed     int       // how many of them the last list had in a workspace; the others are remembered
	nextExpiry time.Time // earliest Gone+placeMemory among remembered gone sessions; zero when none
}

// place is a session's workspace. Kind is what the session runs in: a workspace (an ID) can hold sessions of several
// kinds, and two hosts of a computer can use one ID.
type place struct {
	Kind string    `json:"kind,omitempty"`
	ID   string    `json:"id"`
	Name string    `json:"name"`
	Home bool      `json:"home,omitempty"` // the computer's home space, which has no name people chose
	Gone time.Time `json:"gone,omitzero"`  // since when no list has the session there; zero while the last one did
	Left bool      `json:"left,omitempty"` // and one with others of its Kind did not: not only a host that says nothing
}

// placeOf is false for a row that names no workspace, and for an archived one, which says where its session was then.
func placeOf(row *proto.Session) (place, bool) {
	return place{Kind: row.SpaceKind, ID: row.SpaceID, Name: row.SpaceName, Home: row.SpaceRole == proto.SessionSpaceHome},
		row.SpaceID != "" && row.SpaceName != "" && !row.Archived
}

// Take keeps machine's new list and says which of its workspaces were renamed since the last list that showed them, in
// the list's order.
//
// A workspace was renamed when a session is in it, by its id, now as then but under another name, and no other workspace
// goes by the old name or the new one. The id alone proves nothing, as a host may give it to another workspace. While
// another one has the old name, that is whose people chose it is; with the new one it would get what they chose for this
// one. A list may lack a host that has not answered since the node started: its workspaces still have their names. One
// that its host had left out has no claim to a name that another one had in the last list.
func (b *SpaceBook) Take(machine string, list []proto.Session, now time.Time) (renamed []assistantwire.TodoSpaceRenamed) {
	b.mu.Lock()
	defer b.mu.Unlock()
	last := b.machines[machine]
	if last == nil {
		last = &placedSessions{}
	} else if last.holds(list) {
		if !last.nextExpiry.IsZero() && now.After(last.nextExpiry) {
			maps.DeleteFunc(last.at, func(_ string, was place) bool { return !was.Gone.IsZero() && now.Sub(was.Gone) > placeMemory })
			last.nextExpiry = earliestExpiry(last.at)
		}
		return nil // as nearly every list
	}
	maps.DeleteFunc(last.at, func(_ string, was place) bool { return !was.Gone.IsZero() && now.Sub(was.Gone) > placeMemory })
	next := placedSessions{at: make(map[string]place, len(list))}
	answered := map[string]bool{}                                 // the kinds the list has a session of
	names, spaces := map[string][]string{}, map[string][]string{} // the names of each workspace, the workspaces of each name
	for i := range list {                                         // by index: a range value copies every (large) session it passes
		p, ok := placeOf(&list[i])
		if !ok {
			continue
		}
		next.at[list[i].SessionID], answered[p.Kind] = p, true
		if !slices.Contains(names[p.ID], p.Name) {
			names[p.ID], spaces[p.Name] = append(names[p.ID], p.Name), append(spaces[p.Name], p.ID)
		}
	}
	next.listed = len(next.at)
	for id, was := range last.at {
		if _, listed := next.at[id]; !listed && !was.Left && !answered[was.Kind] && names[was.ID] == nil && !slices.Contains(spaces[was.Name], was.ID) {
			spaces[was.Name] = append(spaces[was.Name], was.ID)
		}
	}
	alone := func(id, name string) bool {
		return !slices.ContainsFunc(spaces[name], func(other string) bool { return other != id })
	}
	taken := func(id, name string) bool { // another workspace had name in the last list
		for _, was := range last.at {
			if was.Name == name && was.ID != id && !was.Left {
				return true
			}
		}
		return false
	}
	called := map[place]string{} // what the workspace of a session that is still in it is called now, by its ID and Name then
	for i := range list {
		id := list[i].SessionID
		p, ok := placeOf(&list[i])
		if !ok {
			continue
		}
		if was := last.at[id]; was.ID == p.ID && was.Kind == p.Kind && !was.Home && !p.Home {
			r := assistantwire.TodoSpaceRenamed{MachineID: machine, Old: was.Name, New: p.Name}
			if slices.Contains(names[p.ID], was.Name) {
				p.Name = was.Name // as it was, or a part of what the node lists is behind: not renamed until nothing in it has the old name
			} else if alone(p.ID, r.Old) && alone(p.ID, r.New) && !(was.Left && taken(p.ID, r.Old)) && !slices.Contains(renamed, r) {
				renamed = append(renamed, r)
			}
			next.at[id], called[place{ID: was.ID, Name: was.Name}] = p, p.Name
		}
	}
	for id, was := range last.at {
		if _, listed := next.at[id]; listed || answered[was.Kind] && names[was.ID] != nil {
			continue // the list says where it is, or that it is not where it was
		}
		if name, ok := called[place{ID: was.ID, Name: was.Name}]; ok {
			was.Name = name
		}
		if was.Left = was.Left || answered[was.Kind]; was.Gone.IsZero() {
			was.Gone = now
		}
		if exp := was.Gone.Add(placeMemory); next.nextExpiry.IsZero() || exp.Before(next.nextExpiry) {
			next.nextExpiry = exp
		}
		next.at[id] = was
	}
	if b.machines == nil {
		b.machines = map[string]*placedSessions{}
	}
	b.machines[machine] = &next
	return renamed
}

// holds: list has the sessions in a workspace that the last one had, each where it was, and no other.
func (s *placedSessions) holds(list []proto.Session) bool {
	n := 0
	for i := range list {
		if p, ok := placeOf(&list[i]); ok {
			if s.at[list[i].SessionID] != p {
				return false
			}
			n++
		}
	}
	return n == s.listed
}

func earliestExpiry(at map[string]place) time.Time {
	var earliest time.Time
	for _, p := range at {
		if p.Gone.IsZero() {
			continue
		}
		exp := p.Gone.Add(placeMemory)
		if earliest.IsZero() || exp.Before(earliest) {
			earliest = exp
		}
	}
	return earliest
}

// CarryOver calls carry for each of renamed, off the caller's goroutine and after those of the calls before. One that
// carry could not do (false) is tried again every so often, tries times in all, and the others wait for it.
func (b *SpaceBook) CarryOver(renamed []assistantwire.TodoSpaceRenamed, carry func(assistantwire.TodoSpaceRenamed) bool, every time.Duration, tries int) {
	if len(renamed) == 0 || carry == nil {
		return
	}
	renamed = slices.Clone(renamed)
	done := make(chan struct{})
	b.mu.Lock()
	before := b.carried
	b.carried = done
	b.mu.Unlock()
	go func() {
		defer close(done)
		if before != nil {
			<-before
		}
		for _, r := range renamed {
			for try := 1; !carry(r) && try < tries; try++ {
				time.Sleep(every)
			}
		}
	}()
}

// SpaceNameOf is what workspace id is called by the sessions of list in it, "" when there is none. A runtime session's
// workspace stands for the space it is in (Paseo's project, which Android names that way).
func SpaceNameOf(list []proto.Session, id string) string {
	inWorkspace := ""
	for i := range list {
		if s := &list[i]; s.SpaceName == "" {
			continue
		} else if s.SpaceID == id {
			return s.SpaceName
		} else if inWorkspace == "" && s.SourceKind == "runtime" && s.WorkspaceID == id {
			inWorkspace = s.SpaceName
		}
	}
	return inWorkspace
}

// MarshalJSON is each computer's sessions by id, with their places.
func (b *SpaceBook) MarshalJSON() ([]byte, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make(map[string]map[string]place, len(b.machines))
	for machine, s := range b.machines {
		out[machine] = s.at
	}
	return json.Marshal(out)
}

// UnmarshalJSON takes up what MarshalJSON wrote. The book stays as it is when raw does not read.
func (b *SpaceBook) UnmarshalJSON(raw []byte) error {
	var in map[string]map[string]place
	if err := json.Unmarshal(raw, &in); err != nil {
		return err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.machines = make(map[string]*placedSessions, len(in))
	for machine, at := range in {
		b.machines[machine] = &placedSessions{at: at, listed: -1} // as no list yet: the first one is news, an empty one too
	}
	return nil
}
