package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
)

// Bindings tie a Linear project to a Persona direction by ID. A pair of to-do and issue has a
// place on each side: the bound project it is in, or none. Places go through the same
// three-way comparison as titles, against the raw IDs last seen, so making, pausing or ending a
// binding moves nothing by itself: only a move made since then is carried over. A to-do that is
// under no direction any more is only shown, because ending a direction does that to all of its.

const (
	bindProject   = "project"   // the project is yet to be made in Linear
	bindDirection = "direction" // the direction is yet to be made in Persona

	noticeEnded   = "ended"   // the direction is over, or not shown to extensions
	noticeClosed  = "closed"  // the project is archived or deleted
	noticeUnseen  = "unseen"  // the key cannot see the project
	noticeTeam    = "team"    // the project is not in the team the sync uses
	noticeUnknown = "unknown" // no answer to making the direction, and none found

	directionNameMost = 40 // the hub cuts a direction's name here
)

type syncBinding struct {
	ProjectID   string `json:"project_id"` // chosen here before a project is made
	DirectionID string `json:"direction_id,omitempty"`
	On          bool   `json:"on,omitempty"` // off until the owner turns this one on

	// The names as they were last settled, and as last seen. Names are only shown and carried
	// from Persona to Linear; what belongs together is decided by the IDs.
	Project      string `json:"project"`
	Direction    string `json:"direction"`
	ProjectNow   string `json:"project_now,omitempty"`
	DirectionNow string `json:"direction_now,omitempty"`
	UseName      bool   `json:"use_name,omitempty"` // the owner wants Persona's name in Linear

	Make      string    `json:"make,omitempty"`
	Under     string    `json:"under,omitempty"` // the knowledge-base project a new direction is filed under
	Sent      time.Time `json:"sent,omitzero"`
	Known     []string  `json:"known,omitempty"` // the directions there were before one was asked for
	Notice    string    `json:"notice,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

// syncPlaces is what this run may do with places.
type syncPlaces struct {
	direction map[string]string // by bound project
	project   map[string]string // by bound direction
	name      map[string]string // of the bound project
	frozen    bool              // projects or directions could not be read: no place is touched
	unseen    map[string]bool   // projects and directions of a binding that waits for access
	held      map[string]bool   // directions whose new to-dos wait instead of going in without a project
}

// placeOutside is a direction or project no binding in force knows. It has no counterpart, so
// nothing is moved to it or out of it.
const placeOutside = "?"

func (p syncPlaces) ofDirection(id string) string {
	if project, ok := p.project[id]; ok || id == "" {
		return project
	}
	return placeOutside
}

func (p syncPlaces) ofProject(id string) string {
	if _, ok := p.direction[id]; ok || id == "" {
		return id
	}
	return placeOutside
}

func (c *syncRun) linearSide(it syncIssue) syncSide {
	s := issueSide(it)
	s.Place = c.places.ofProject(it.projectID())
	return s
}

func (c *syncRun) personaSide(row todoRow) syncSide {
	s := row.side()
	s.Place = c.places.ofDirection(row.DirectionID)
	return s
}

// placed sets what each side's place was, from the IDs last seen and the bindings as they are
// now. It reports false while the place cannot be judged.
func (c *syncRun) placed(l *syncLink, row todoRow, it syncIssue) bool {
	if !l.Placed { // linked before places were kept: where it is now is where it starts
		l.Placed, l.Dir, l.Project = true, row.DirectionID, it.projectID()
	}
	l.Persona.Place, l.Linear.Place = c.places.ofDirection(l.Dir), c.places.ofProject(l.Project)
	for _, id := range []string{l.Dir, l.Project, row.DirectionID, it.projectID()} {
		if c.places.unseen[id] {
			return false
		}
	}
	return !c.places.frozen
}

// seen keeps the IDs behind the places settled in this run.
func (c *syncRun) seen(l *syncLink, row todoRow, it syncIssue) {
	if l.Persona.Place == c.places.ofDirection(row.DirectionID) {
		l.Dir = row.DirectionID
	} else if l.Persona.Place != c.places.ofDirection(l.Dir) {
		l.Dir = c.places.direction[l.Persona.Place]
	}
	if l.Linear.Place == c.places.ofProject(it.projectID()) {
		l.Project = it.projectID()
	} else if l.Linear.Place != c.places.ofProject(l.Project) {
		l.Project = l.Linear.Place
	}
}

// bind reads both ends of every binding and finds which are in force. It runs after the to-dos
// and issues were read, so an end or an archive that cleared them is known by now.
func (c *syncRun) bind(ctx context.Context) error {
	c.places = syncPlaces{direction: map[string]string{}, project: map[string]string{}, name: map[string]string{}, unseen: map[string]bool{}, held: map[string]bool{}}
	if len(c.st.Bindings) == 0 {
		return nil
	}
	ids := slices.Sorted(maps.Keys(c.st.Bindings))
	projects, org, err := c.s.client().syncProjects(ctx, ids)
	if err := cmp.Or(err, c.sameWorkspace(org)); errors.Is(err, errRateLimited) || errors.Is(err, errToken) || errors.Is(err, errSyncWorkspace) || isCanceled(err) {
		return err
	} else if err != nil {
		return c.freeze(err)
	}
	directions, err := c.s.hub.Directions(ctx)
	if isCanceled(err) {
		return err
	}
	if err != nil {
		return c.freeze(err)
	}
	for _, id := range ids {
		b := c.st.Bindings[id]
		if b.Make != "" {
			if b, err = c.make(ctx, b, projects, directions); err != nil {
				if err := c.stepOver(err); err != nil && !errors.Is(err, errSyncFailing) {
					return err
				}
			}
			if b.Make != "" {
				c.places.held[b.DirectionID] = b.DirectionID != "" && b.On
				continue
			}
		}
		p, inLinear := projects[id]
		d, inPersona := directions[b.DirectionID]
		notice := ""
		switch {
		case !inPersona || d.Ended:
			notice = noticeEnded
		case !inLinear:
			notice = noticeUnseen
		case p.closed():
			notice = noticeClosed
		case !p.in(c.st.TeamID):
			notice = noticeTeam
		}
		usable := notice == "" && b.On
		renamed := ""
		if notice == "" {
			b.ProjectNow, b.DirectionNow = oneLine(p.Name), oneLine(d.Name)
			if usable {
				if notice, renamed, err = c.names(ctx, &b); err != nil {
					if err := c.stepOver(err); err != nil && !errors.Is(err, errSyncFailing) {
						return err
					}
				}
			}
		}
		b.Notice = notice
		if err := c.saveBinding(b); err != nil {
			return err
		}
		if renamed != "" {
			c.s.record(ctx, syncLink{IssueID: b.ProjectID}, "project name", renamed)
		}
		switch {
		case usable:
			c.places.direction[id], c.places.project[b.DirectionID], c.places.name[id] = b.DirectionID, id, b.ProjectNow
		case b.On && notice != "" && notice != noticeEnded:
			c.places.held[b.DirectionID] = true
			if notice == noticeUnseen {
				c.places.unseen[id], c.places.unseen[b.DirectionID] = true, true
			}
		}
	}
	c.failed = 0
	return nil
}

func (c *syncRun) freeze(err error) error {
	c.places.frozen, c.soft = true, err
	for _, b := range c.st.Bindings {
		if b.On && b.DirectionID != "" {
			c.places.held[b.DirectionID] = true
		}
	}
	return nil
}

// saveBinding writes what a run finds out. On, UseName and the binding's existence are the
// owner's; a run that began before they changed is refused by its generation.
func (c *syncRun) saveBinding(b syncBinding) error {
	if c.st.Bindings[b.ProjectID].same(b) {
		return nil
	}
	c.st.Bindings[b.ProjectID] = b
	return c.update(func(st *syncState) { st.Bindings[b.ProjectID] = b })
}

func (b syncBinding) same(o syncBinding) bool { return string(mustJSON(b)) == string(mustJSON(o)) }

// names carries a direction's new name to its project. The other way there is no route for an
// extension, so a project's new name is only shown.
func (c *syncRun) names(ctx context.Context, b *syncBinding) (notice, renamed string, err error) {
	mine, theirs := b.DirectionNow != b.Direction, b.ProjectNow != b.Project
	switch {
	case b.DirectionNow == b.ProjectNow || !mine && !theirs && !b.UseName:
		b.Direction, b.Project, b.UseName = b.DirectionNow, b.ProjectNow, false
		return "", "", nil
	case theirs && !b.UseName:
		return "", "", nil // shown on the tab until the owner says which
	case b.DirectionNow == "" || !mayLeave(b.DirectionNow):
		return noticeHeld, "", nil
	}
	if err := c.current(ctx); err != nil {
		return "", "", err
	}
	name := clipText(b.DirectionNow, projectNameMost)
	if !mayLeave(name) {
		return noticeHeld, "", nil
	}
	if err := c.s.client().renameProject(ctx, b.ProjectID, name); err != nil {
		if notApplied(err) && !errors.Is(err, errRateLimited) && !errors.Is(err, errToken) {
			b.UseName = false
			return noticeRefused, "", nil
		}
		return "", "", err // setting a name twice changes nothing: compared again in the next run
	}
	b.Direction, b.Project, b.ProjectNow, b.UseName = b.DirectionNow, name, name, false
	return "", name, nil
}

// current refuses a write of a run whose settings have changed.
func (c *syncRun) current(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("%w: %w", errUnavailable, err)
	}
	if c.s.store.generation() != c.gen {
		return errSyncStopped
	}
	return nil
}

// make creates the end a binding lacks, once.
func (c *syncRun) make(ctx context.Context, b syncBinding, projects map[string]syncProject, directions map[string]syncDirection) (syncBinding, error) {
	fresh := c.now.Sub(b.Sent) < syncSettle
	if b.Make == bindProject {
		if p, ok := projects[b.ProjectID]; ok {
			b.Make, b.Notice, b.Project, b.ProjectNow = "", "", oneLine(p.Name), oneLine(p.Name)
			return b, c.saveBinding(b)
		}
		if fresh || b.Notice == noticeRefused {
			return b, nil
		}
		name := clipText(b.Direction, projectNameMost)
		if name == "" || !mayLeave(b.Direction) || !mayLeave(name) {
			b.Notice = noticeHeld
			return b, c.saveBinding(b)
		}
		if err := c.current(ctx); err != nil {
			return b, err
		}
		if err := c.asking(&b, nil); err != nil {
			return b, err
		}
		err := c.s.client().createProject(ctx, b.ProjectID, name, c.st.TeamID)
		if notApplied(err) {
			b.Sent = time.Time{}
			if !errors.Is(err, errRateLimited) && !errors.Is(err, errToken) {
				b.Notice, err = noticeRefused, nil
			}
			return b, cmp.Or(c.saveBinding(b), err)
		}
		if err != nil {
			return b, err // looked up under its ID in the next run
		}
		b.Make, b.Notice, b.Project, b.ProjectNow = "", "", name, name
		projects[b.ProjectID] = syncProject{ID: b.ProjectID, Name: name, Teams: connection[named]{Nodes: []named{{ID: c.st.TeamID}}}}
		if err := c.saveBinding(b); err != nil {
			return b, err
		}
		c.s.record(ctx, syncLink{IssueID: b.ProjectID}, "project", name)
		return b, nil
	}

	// The hub has no key by which it would make a direction only once. After a lost answer the
	// new one is looked for; it is never asked for again unless the owner says so.
	name := clipText(oneLine(b.Project), directionNameMost)
	if !b.Sent.IsZero() {
		var found []syncDirection
		for _, d := range directions {
			if d.External && !d.Ended && oneLine(d.Name) == strings.TrimSpace(name) && !slices.Contains(b.Known, d.ID) && !bound(c.st, "", d.ID) {
				found = append(found, d)
			}
		}
		if len(found) == 1 {
			err := c.gotDirection(&b, found[0])
			return b, err
		}
		if !fresh && b.Notice == "" {
			b.Notice = noticeUnknown
			return b, c.saveBinding(b)
		}
		return b, nil
	}
	if b.Notice == noticeRefused {
		return b, nil
	}
	if err := c.current(ctx); err != nil {
		return b, err
	}
	if err := c.asking(&b, slices.Sorted(maps.Keys(directions))); err != nil {
		return b, err
	}
	d, err := c.s.hub.CreateDirection(ctx, name, b.Under)
	if errors.Is(err, errTodoRefused) {
		b.Sent, b.Known, b.Notice = time.Time{}, nil, noticeRefused
		return b, c.saveBinding(b)
	}
	if err != nil {
		return b, err
	}
	directions[d.ID] = d
	err = c.gotDirection(&b, d)
	return b, err
}

func (c *syncRun) asking(b *syncBinding, known []string) error {
	b.Sent, b.Known, b.Notice = c.s.now().UTC(), known, ""
	return c.saveBinding(*b)
}

func (c *syncRun) gotDirection(b *syncBinding, d syncDirection) error {
	b.DirectionID, b.Direction, b.DirectionNow = d.ID, oneLine(d.Name), oneLine(d.Name)
	b.Make, b.Notice, b.Known = "", "", nil
	return c.saveBinding(*b)
}

// heardDirection is a direction's change: only a bound one is worth a run.
func (s *todoSync) heardDirection(id string) {
	if st, broken := s.store.snapshot(); !broken && st.Mode != syncOff && bound(st, "", id) {
		s.kick(3 * time.Second)
	}
}
