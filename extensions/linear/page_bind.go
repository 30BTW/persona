package main

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	bindNew  = "+"
	bindMost = 50
)

// placeRow shows a place both sides changed, or one the other side cannot follow.
func placeRow(t *texts, cur syncState, l syncLink, answer func(syncLink, string, string) wire.RowAction) (wire.Component, bool) {
	d, conflict := l.Conflicts[fieldPlace]
	if !conflict {
		var hint bool
		if d, hint = l.Hints[fieldPlace]; !hint {
			return wire.Component{}, false
		}
	}
	where := func(id string, name func(syncBinding) string) string {
		switch b, ok := cur.Bindings[id]; {
		case id == "":
			return t.s("bind.none")
		case ok:
			return "“" + clipText(name(b), 200) + "”"
		}
		return t.s("bind.outside")
	}
	text := t.f("bind.moved", where(d.Persona, func(b syncBinding) string { return b.DirectionNow }), where(d.Linear, func(b syncBinding) string { return b.ProjectNow }))
	outside, refused := d.Persona == placeOutside || d.Linear == placeOutside, l.Refused != nil && *l.Refused == d
	var actions []wire.RowAction
	if !outside {
		mine := "sync.keepPersona"
		if d.Persona == "" {
			mine = "bind.moveOut"
			text += " " + t.s("bind.stays")
		}
		if refused {
			text += " " + t.s("bind.refused")
		}
		actions = append(actions, answer(l, choicePersona+":"+fieldPlace, mine))
		if !l.Task && !l.Working {
			actions = append(actions, answer(l, choiceLinear+":"+fieldPlace, "sync.keepLinear"))
		} else {
			text += " " + t.s("sync.hintTask")
		}
	}
	if outside || refused || d.Persona == "" {
		actions = append(actions, answer(l, choiceKeep+":"+fieldPlace, "bind.leave"))
	}
	if cur.Choices[l.IssueID] != "" {
		text, actions = t.s("sync.working"), nil
	}
	return wire.Component{Type: wire.ComponentRow, Key: boundedKey("sync-place-", l.IssueID), Title: linkTitle(t, l), Subtitle: clipText(text, 2000),
		Icon: "warning", IconColor: "orange", Actions: actions}, true
}

func (a *app) bindSections(ctx context.Context, t *texts, s *todoSync, cur syncState, actionBudget *int) []wire.Section {
	list := wire.Section{Key: "bind-list", Title: t.s("bind.title"), Footer: t.s("bind.footer")}
	all := make([]syncBinding, 0, len(cur.Bindings))
	for _, b := range cur.Bindings {
		all = append(all, b)
	}
	slices.SortFunc(all, func(x, y syncBinding) int { return y.CreatedAt.Compare(x.CreatedAt) })
	for _, b := range all {
		row := bindRow(t, b)
		if len(row.Actions) > 0 && actionBudget != nil {
			if *actionBudget <= 0 {
				row.Actions = nil
			} else {
				*actionBudget--
			}
		}
		list.Items = append(list.Items, row)
	}
	add, err := a.bindForm(ctx, t, s, cur)
	if err != nil {
		list.Items = append(list.Items, wire.Component{Type: wire.ComponentText, Text: t.s("bind.unread"), Style: wire.TextStyleSecondary})
		return []wire.Section{list}
	}
	if len(list.Items) == 0 {
		add.Footer = list.Footer
		return []wire.Section{add}
	}
	return []wire.Section{list, add}
}

func bindRow(t *texts, b syncBinding) wire.Component {
	project, direction := cmpOr(b.ProjectNow, b.Project, t.s("untitled")), cmpOr(b.DirectionNow, b.Direction, t.s("untitled"))
	act := func(id, title, confirm string) wire.RowAction {
		return wire.RowAction{Title: t.s(title), Action: wire.Action{ID: id, Confirm: confirm, Values: map[string]string{"id": b.ProjectID}}}
	}
	row := wire.Component{Type: wire.ComponentRow, Key: boundedKey("bind-", b.ProjectID), Title: clipText(project+" ↔ "+direction, 2000), Icon: "link", IconColor: "gray"}
	var text []string
	switch {
	case b.Notice != "":
		text = append(text, t.s("bind.n."+b.Notice))
		row.Icon, row.IconColor = "warning", "orange"
	case b.Make != "":
		text = append(text, t.s("sync.working"))
	case b.On:
		text = append(text, t.s("bind.on"))
		row.IconColor = "green"
	default:
		text = append(text, t.s("bind.off"))
	}
	if b.Make != "" && (b.Notice == noticeRefused || b.Notice == noticeUnknown || b.Notice == noticeHeld) {
		row.Actions = append(row.Actions, act("bind-retry", "sync.retry", ""))
	}
	if b.Make == "" && b.ProjectNow != b.Project && b.ProjectNow != b.DirectionNow {
		text = append(text, t.f("bind.renamed", clipText(b.ProjectNow, 200)))
		row.Actions = append(row.Actions, act("bind-name", "bind.useName", ""), act("bind-seen", "bind.leave", ""))
	}
	row.Subtitle = clipText(strings.Join(text, " "), 2000)
	if b.On {
		row.Actions = append(row.Actions, act("bind-off", "bind.turnOff", ""))
	} else {
		row.Actions = append(row.Actions, act("bind-on", "bind.turnOn", t.f("bind.confirmOn", clipText(project, 200), clipText(direction, 200))))
	}
	end := act("bind-end", "bind.end", t.s("bind.confirmEnd"))
	end.Role = "destructive"
	row.Actions = append(row.Actions, end)
	return row
}

// distinct names a choice, adding a piece of the ID where two have the same name.
func distinct(names map[string]int, name, id string) string {
	if names[name] > 1 {
		return choiceTitle(clipText(name, 180) + " · " + tailRunes(id, 4))
	}
	return choiceTitle(name)
}

func (a *app) bindForm(ctx context.Context, t *texts, s *todoSync, cur syncState) (wire.Section, error) {
	sec := wire.Section{Key: "bind-add", Title: t.s("bind.add"), Collapsible: wire.SectionFoldFlagTrue}
	projects, directions, err := a.bindEnds(ctx, s, cur)
	if err != nil {
		return sec, err
	}
	count := map[string]int{}
	for _, p := range projects {
		count["p"+oneLine(p.Name)]++
	}
	for _, d := range directions {
		count["d"+oneLine(d.Name)]++
	}
	pc := []wire.Choice{{Value: "", Title: t.s("bind.pickProject")}, {Value: bindNew, Title: t.s("bind.newProject")}}
	for _, p := range projects {
		if _, taken := cur.Bindings[p.ID]; !taken {
			pc = append(pc, wire.Choice{Value: p.ID, Title: distinct(map[string]int{oneLine(p.Name): count["p"+oneLine(p.Name)]}, cmpOr(oneLine(p.Name), p.ID), p.ID)})
		}
	}
	taken := map[string]bool{}
	for _, b := range cur.Bindings {
		taken[b.DirectionID] = true
	}
	dc := []wire.Choice{{Value: "", Title: t.s("bind.pickDirection")}}
	under := underChoices(directions)
	if len(under) > 0 {
		dc = append(dc, wire.Choice{Value: bindNew, Title: t.s("bind.newDirection")})
	}
	for _, d := range directions {
		if !d.Ended && !taken[d.ID] {
			dc = append(dc, wire.Choice{Value: d.ID, Title: distinct(map[string]int{oneLine(d.Name): count["d"+oneLine(d.Name)]}, cmpOr(oneLine(d.Name), d.ID), d.ID)})
		}
	}
	sec.Items = []wire.Component{field(wire.FieldKindChoice, "bind_project", t.s("bind.project"), "", pc), field(wire.FieldKindChoice, "bind_direction", t.s("bind.direction"), "", dc)}
	if len(under) > 0 {
		sec.Items = append(sec.Items, field(wire.FieldKindChoice, "bind_under", t.s("bind.under"), under[0].Value, under))
	}
	sec.Items = append(sec.Items, wire.Component{Type: wire.ComponentButton, Title: t.s("bind.add"), Action: &wire.Action{ID: "bind-add", Submit: true, Confirm: t.s("bind.confirmAdd")}})
	return sec, nil
}

// underChoices are the knowledge-base projects a new direction can be filed under: the hub lists
// them to no extension, so those of the directions there are.
func underChoices(directions []syncDirection) []wire.Choice {
	var out []wire.Choice
	for _, d := range directions {
		if d.Project != "" && !slices.ContainsFunc(out, func(c wire.Choice) bool { return c.Value == d.Project }) {
			out = append(out, wire.Choice{Value: d.Project, Title: choiceTitle(d.Project)})
		}
	}
	slices.SortFunc(out, func(x, y wire.Choice) int { return strings.Compare(x.Value, y.Value) })
	return out
}

func (a *app) bindEnds(ctx context.Context, s *todoSync, cur syncState) ([]syncProject, []syncDirection, error) {
	if s.hub == nil {
		return nil, nil, errTodoLater
	}
	type ends struct {
		projects   []syncProject
		directions []syncDirection
	}
	got, err := cachedRead(a, "sync:ends:"+cur.TeamID, func() (ends, error) {
		projects, err := s.client().openProjects(ctx, cur.TeamID)
		if err != nil {
			return ends{}, err
		}
		found, err := s.hub.Directions(ctx)
		if err != nil {
			return ends{projects: projects}, nil // the hub's trouble is not Linear's
		}
		out := ends{projects: projects, directions: []syncDirection{}}
		for _, d := range found {
			out.directions = append(out.directions, d)
		}
		slices.SortFunc(out.directions, func(x, y syncDirection) int { return strings.Compare(x.Name+"\x00"+x.ID, y.Name+"\x00"+y.ID) })
		return out, nil
	})
	if err == nil && got.directions == nil {
		err = errTodoLater
	}
	return got.projects, got.directions, err
}

func (a *app) bindAction(ctx context.Context, t *texts, s *todoSync, cur syncState, action string, v map[string]string) error {
	if action == "bind-add" {
		b, err := a.newBinding(ctx, t, s, cur, v["bind_project"], v["bind_direction"], v["bind_under"])
		if err != nil {
			return err
		}
		// Both sides were asked in between: another press may have bound either end by now.
		return s.store.settingsIf(func(st syncState) error {
			if st.Org != cur.Org || st.TeamID != cur.TeamID || bound(st, b.ProjectID, b.DirectionID) {
				return errors.New(t.s("bind.taken"))
			}
			if len(st.Bindings) >= bindMost {
				return errors.New(t.s("bind.full"))
			}
			return nil
		}, func(st *syncState) {
			if st.Bindings == nil {
				st.Bindings = map[string]syncBinding{}
			}
			st.Bindings[b.ProjectID] = b
		})
	}
	id := v["id"]
	if _, ok := cur.Bindings[id]; !ok {
		return errors.New(t.s("bind.gone"))
	}
	return s.store.settings(func(st *syncState) {
		b, ok := st.Bindings[id]
		if !ok {
			return
		}
		switch action {
		case "bind-end":
			delete(st.Bindings, id)
			return
		case "bind-on":
			b.On = true
		case "bind-off":
			b.On = false
		case "bind-name":
			b.UseName = true
		case "bind-seen":
			// Both names as they were last seen: only a rename made from here on is one.
			b.Project, b.Direction, b.UseName = b.ProjectNow, b.DirectionNow, false
		case "bind-retry":
			b.Notice, b.Sent, b.Known = "", time.Time{}, nil
		}
		st.Bindings[id] = b
	})
}

// bound reports whether a binding has this project or this direction, whichever is given.
func bound(st syncState, project, direction string) bool {
	for _, b := range st.Bindings {
		if project != "" && b.ProjectID == project || direction != "" && b.DirectionID == direction {
			return true
		}
	}
	return false
}

// newBinding checks what the owner chose against both sides as they are now. It is off.
func (a *app) newBinding(ctx context.Context, t *texts, s *todoSync, cur syncState, project, direction, under string) (syncBinding, error) {
	if project == "" || direction == "" || project == bindNew && direction == bindNew {
		return syncBinding{}, errors.New(t.s("bind.pickBoth"))
	}
	if len(cur.Bindings) >= bindMost {
		return syncBinding{}, errors.New(t.s("bind.full"))
	}
	projects, err := s.client().openProjects(ctx, cur.TeamID)
	if err != nil {
		return syncBinding{}, err
	}
	if s.hub == nil {
		return syncBinding{}, errTodoLater
	}
	directions, err := s.hub.Directions(ctx)
	if err != nil {
		return syncBinding{}, err
	}
	b := syncBinding{ProjectID: project, DirectionID: direction, CreatedAt: s.now().UTC()}
	if project == bindNew {
		b.ProjectID, b.Make = newUUID(), bindProject
	} else {
		i := slices.IndexFunc(projects, func(p syncProject) bool { return p.ID == project })
		if i < 0 || bound(cur, project, "") {
			return syncBinding{}, errors.New(t.s("bind.taken"))
		}
		b.Project = oneLine(projects[i].Name)
	}
	if direction == bindNew {
		known := false
		for _, d := range directions {
			known = known || d.Project == under
		}
		if !known || under == "" {
			return syncBinding{}, errors.New(t.s("bind.pickUnder"))
		}
		b.DirectionID, b.Make, b.Under = "", bindDirection, under
	} else {
		d, ok := directions[direction]
		if !ok || d.Ended || bound(cur, "", direction) {
			return syncBinding{}, errors.New(t.s("bind.taken"))
		}
		b.Direction = oneLine(d.Name)
	}
	b.ProjectNow, b.DirectionNow = b.Project, b.Direction
	return b, nil
}
