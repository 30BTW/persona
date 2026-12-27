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

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	syncRowsMost  = 60
	syncPicksMost = 25
)

// syncView is the To-do sync tab: what needs the owner first, then the settings, the links and
// what can be picked.
func (a *app) syncView(ctx context.Context, r *ext.UIRequest, st pageState) (*wire.View, error) {
	t := textsFor(r.Locale)
	s := a.todoSync()
	cur, broken := s.store.snapshot()
	v := &wire.View{Title: t.s("page"), State: encodeState(st), RefreshAfter: 120, Tabs: tabsFor(t, st, "")}
	if broken {
		v.Sections = []wire.Section{{Items: []wire.Component{{Type: wire.ComponentEmpty, Title: t.s("sync.e.record"), Icon: "warning"}}}}
		return v, nil
	}
	teams, err := a.teamsRead(ctx)
	if err != nil {
		return nil, err
	}
	links := make([]syncLink, 0, len(cur.Links))
	for _, l := range cur.Links {
		links = append(links, l)
	}
	slices.SortFunc(links, func(x, y syncLink) int {
		return cmp.Or(y.CreatedAt.Compare(x.CreatedAt), cmp.Compare(x.IssueID, y.IssueID))
	})
	actionBudget := wire.RowsWithActionsMost
	if cur.Mode != syncOff {
		attnBudget := max(0, actionBudget-min(len(cur.Bindings), bindMost))
		if sec := attentionSection(t, cur, links, &attnBudget); len(sec.Items) > 0 {
			for _, item := range sec.Items {
				if len(item.Actions) > 0 && actionBudget > 0 {
					actionBudget--
				}
			}
			v.Sections = append(v.Sections, sec)
		}
	}
	v.Sections = append(v.Sections, syncSettings(t, cur, teams))
	if cur.Mode == syncOff {
		return v, nil
	}
	v.Sections = append(v.Sections, a.bindSections(ctx, t, s, cur, &actionBudget)...)
	linked := wire.Section{Key: "sync-links", Title: t.s("sync.links")}
	for _, l := range links {
		if len(linked.Items) == syncRowsMost {
			break
		}
		if !l.Ended && l.Identifier != "" && l.TodoID != "" {
			linked.Items = append(linked.Items, linkRow(t, st, l, &actionBudget))
		}
	}
	if len(linked.Items) > 0 {
		v.Sections = append(v.Sections, linked)
	}
	if picks := a.pickSection(ctx, t, s, cur); len(picks.Items) > 0 {
		v.Sections = append(v.Sections, picks)
	}
	return v, nil
}

func syncSettings(t *texts, cur syncState, teams []team) wire.Section {
	var modes []wire.Choice
	for _, m := range []string{syncOff, syncManual, syncAuto} {
		modes = append(modes, wire.Choice{Value: m, Title: t.s("sync.m." + m)})
	}
	choices := teamChoices(teams, false)
	team := cur.TeamID
	if team == "" && len(choices) == 1 {
		team = choices[0].Value
	}
	if team == "" {
		choices = append([]wire.Choice{{Value: "", Title: t.s("sync.pickTeam")}}, choices...)
	}
	sec := wire.Section{Key: "sync-settings", Title: t.s("sync.settings"), Footer: t.s("sync.footer"), Items: []wire.Component{
		field(wire.FieldKindChoice, "sync_mode", t.s("sync.mode"), cur.Mode, modes),
		field(wire.FieldKindChoice, "sync_team", t.s("team"), team, ensureChoice(choices, team, cur.Team)),
		field(wire.FieldKindToggle, "sync_checklist", t.s("sync.checklist"), fmt.Sprint(cur.Checklist), nil),
		field(wire.FieldKindToggle, "sync_notes", t.s("sync.notes"), fmt.Sprint(cur.Notes), nil),
		{Type: wire.ComponentButton, Title: t.s("save"), Action: &wire.Action{ID: "sync-save", Submit: true, Confirm: t.s("sync.confirm")}},
	}}
	if cur.Mode == syncOff {
		return sec
	}
	status := t.s("sync.never")
	if !cur.LastRun.IsZero() {
		status = t.f("sync.last", cur.LastRun.UTC().Format("2006-01-02 15:04")+" UTC")
	}
	sec.Items = append(sec.Items, wire.Component{Type: wire.ComponentRow, Key: "sync-now", Title: t.s("sync.now"), Subtitle: status, Icon: "refresh", Action: &wire.Action{ID: "sync-now"}})
	return sec
}

func attentionSection(t *texts, cur syncState, links []syncLink, actionBudget *int) wire.Section {
	sec := wire.Section{Key: "sync-attention", Title: t.s("sync.attention")}
	if cur.LastErr != "" {
		sec.Items = append(sec.Items, wire.Component{Type: wire.ComponentRow, Key: "sync-error", Title: t.s("sync.e." + cur.LastErr), Icon: "warning", IconColor: "orange"})
	}
	answer := func(l syncLink, choice, title string) wire.RowAction {
		return wire.RowAction{Title: t.s(title), Action: wire.Action{ID: "sync-choose", Values: map[string]string{"id": l.IssueID, "choice": choice}}}
	}
	addItem := func(item wire.Component) bool {
		if len(sec.Items) >= syncRowsMost {
			return false
		}
		if len(item.Actions) > 0 && actionBudget != nil {
			if *actionBudget <= 0 {
				item.Actions = nil
			} else {
				*actionBudget--
			}
		}
		sec.Items = append(sec.Items, item)
		return true
	}
	row := func(l syncLink, key, text string, actions ...wire.RowAction) {
		if cur.Choices[l.IssueID] != "" {
			text, actions = t.s("sync.working"), nil
		}
		addItem(wire.Component{Type: wire.ComponentRow, Key: boundedKey("sync-"+key+"-", l.IssueID), Title: linkTitle(t, l),
			Subtitle: clipText(text, 2000), Icon: "warning", IconColor: "orange", Actions: actions})
	}
	for _, l := range links {
		if len(sec.Items) >= syncRowsMost {
			break
		}
		if l.Ended {
			if l.Notice != noticeUnlinked && time.Since(l.CreatedAt) < 30*24*time.Hour {
				row(l, "end", t.s("sync.n."+l.Notice))
			}
			continue
		}
		switch {
		case l.Notice == noticeHeld:
			row(l, "held", t.s("sync.n.held"))
		case l.Notice == noticeRefused:
			row(l, "refused", t.s("sync.n.refused"), answer(l, choiceRetry, "sync.retry"), answer(l, choiceUnlink, "sync.unlink"))
		case l.Pending != nil && l.TodoID == "":
			text := t.s("sync.n.unknownTodo")
			if l.Unsure {
				text = t.s("sync.n.unsure")
			}
			row(l, "unknown", text, answer(l, choiceUnlink, "sync.unlink"))
		case l.Pending != nil:
			row(l, "unknown", t.s("sync.n.unknown"))
		}
		for _, f := range []string{fieldTitle, fieldStatus, fieldPlace} {
			if len(sec.Items) >= syncRowsMost {
				break
			}
			if pr, ok := placeRow(t, cur, l, answer); f == fieldPlace {
				if ok {
					addItem(pr)
				}
				continue
			}
			keep := answer(l, choicePersona+":"+f, "sync.keepPersona")
			if d, ok := l.Conflicts[f]; ok {
				actions := []wire.RowAction{keep}
				if !l.Task && !l.Working {
					actions = append(actions, answer(l, choiceLinear+":"+f, "sync.keepLinear"))
				}
				row(l, "conflict-"+f, t.f("sync.conflict", differ(t, f, d.Persona), differ(t, f, d.Linear)), actions...)
			}
			if d, ok := l.Hints[f]; ok {
				text, actions := t.f("sync.hint", differ(t, f, d.Linear)), []wire.RowAction{keep}
				if !l.Task && !l.Working {
					actions = append(actions, answer(l, choiceLinear+":"+f, "sync.keepLinear"))
				} else {
					text += " " + t.s("sync.hintTask")
				}
				row(l, "hint-"+f, text, actions...)
			}
		}
	}
	for _, id := range slices.Sorted(maps.Keys(cur.Alike)) {
		if !addItem(wire.Component{Type: wire.ComponentRow, Key: boundedKey("sync-alike-", id), Title: clipText(cmpOr(cur.Alike[id], t.s("untitled")), 2000),
			Subtitle: t.s("sync.n.alike"), Icon: "warning", IconColor: "orange", Action: &wire.Action{ID: "open-todo", Open: todoLink(id)}}) {
			break
		}
	}
	held := make([]string, 0, len(cur.Held))
	for id := range cur.Held {
		held = append(held, id)
	}
	slices.Sort(held)
	for _, id := range held {
		if !addItem(wire.Component{Type: wire.ComponentRow, Key: boundedKey("sync-heldtodo-", id), Title: clipText(cmpOr(cur.Held[id], t.s("untitled")), 2000),
			Subtitle: t.s("sync.n.held"), Icon: "warning", IconColor: "orange", Action: &wire.Action{ID: "open-todo", Open: todoLink(id)}}) {
			break
		}
	}
	return sec
}

func differ(t *texts, field, value string) string {
	if field == fieldStatus && value != "" {
		return t.s("sync.s." + value)
	}
	return "“" + clipText(cmpOr(value, t.s("untitled")), 300) + "”"
}

func linkTitle(t *texts, l syncLink) string {
	return clipText(cmpOr(strings.TrimSpace(l.Identifier+" "+cmpOr(l.Persona.Title, l.Linear.Title)), t.s("untitled")), 2000)
}

func linkRow(t *texts, st pageState, l syncLink, actionBudget *int) wire.Component {
	ps := pushState(st, modeIssue)
	ps.IssueID = l.IssueID
	icon, color := "list", "gray"
	if l.Persona.Status == statusDone {
		icon, color = "check", "green"
	}
	parts := []string{t.s("sync.s." + cmpOr(l.Persona.Status, statusOpen))}
	if l.Task {
		parts = append(parts, t.s("sync.task"))
	}
	row := wire.Component{Type: wire.ComponentRow, Key: boundedKey("sync-link-", l.IssueID), Title: linkTitle(t, l), Subtitle: strings.Join(parts, " · "), Icon: icon, IconColor: color,
		Action: &wire.Action{ID: "detail", Values: map[string]string{"id": l.IssueID}, Push: &wire.Push{State: encodeState(ps), Title: clipText(l.Identifier, 200)}}}
	if actionBudget == nil || *actionBudget > 0 {
		row.Actions = []wire.RowAction{
			{Title: t.s("sync.openTodo"), Action: wire.Action{ID: "open-todo", Open: todoLink(l.TodoID)}},
			{Title: t.s("sync.unlink"), Role: "destructive", Action: wire.Action{ID: "sync-choose", Confirm: t.s("sync.unlinkConfirm"), Values: map[string]string{"id": l.IssueID, "choice": choiceUnlink}}},
		}
		if actionBudget != nil {
			*actionBudget--
		}
	}
	return row
}

// pickSection offers open to-dos that are not linked. The titles stay in Persona until one is
// picked.
func (a *app) pickSection(ctx context.Context, t *texts, s *todoSync, cur syncState) wire.Section {
	sec := wire.Section{Key: "sync-picks", Title: t.s("sync.picks"), Collapsible: wire.SectionFoldFlagTrue}
	if s.hub == nil {
		return sec
	}
	rows, err := cachedTodos(ctx, a, s.hub)
	if err != nil {
		sec.Items = append(sec.Items, wire.Component{Type: wire.ComponentText, Text: t.s("sync.e.persona"), Style: wire.TextStyleSecondary})
		return sec
	}
	linked := map[string]bool{}
	for _, l := range cur.Links {
		linked[l.TodoID] = linked[l.TodoID] || !l.Ended
	}
	rows = slices.Clone(rows)
	slices.SortStableFunc(rows, func(x, y todoRow) int { return y.CreatedAt.Compare(x.CreatedAt) })
	for _, row := range rows {
		if len(sec.Items) == syncPicksMost {
			break
		}
		if side := row.side(); linked[row.ID] || side.Status != statusOpen || side.Title == "" {
			continue
		}
		item := wire.Component{Type: wire.ComponentRow, Key: boundedKey("sync-pick-", row.ID), Title: row.side().Title, Icon: "plus",
			Action: &wire.Action{ID: "sync-pick", Confirm: t.f("sync.pickConfirm", clipText(row.side().Title, 200)), Values: map[string]string{"id": row.ID}}}
		if slices.Contains(cur.Picks, row.ID) {
			item.Subtitle, item.Action = t.s("sync.working"), nil
		}
		sec.Items = append(sec.Items, item)
	}
	return sec
}

// cachedTodos keeps the list out of the shared read cache's error record: that one is Linear's.
func cachedTodos(ctx context.Context, a *app, hub todoHub) ([]todoRow, error) {
	const key = "sync:todos"
	a.mu.RLock()
	c, ok := a.cache[key]
	a.mu.RUnlock()
	if rows, is := c.val.([]todoRow); ok && is && time.Since(c.at) < cacheTTL {
		return rows, nil
	}
	rows, _, err := hub.List(ctx)
	if err != nil {
		return nil, err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.cache == nil || len(a.cache) >= cacheMost {
		a.cache = map[string]cached{}
	}
	a.cache[key] = cached{at: time.Now(), val: rows}
	return rows, nil
}

var syncChoices = []string{choicePersona + ":" + fieldPlace, choiceLinear + ":" + fieldPlace, choiceKeep + ":" + fieldPlace, choicePersona + ":" + fieldTitle, choicePersona + ":" + fieldStatus, choiceLinear + ":" + fieldTitle, choiceLinear + ":" + fieldStatus, choiceUnlink, choiceRetry, choiceAdd}

// syncAction carries out a press on the sync tab, or on an issue's page. The writes follow in
// a run of their own, so the press answers at once.
func (a *app) syncAction(ctx context.Context, r *ext.UIRequest) (string, error) {
	t, s, v := textsFor(r.Locale), a.todoSync(), r.Values
	if r.Action == "sync-save" {
		if err := s.configure(ctx, v["sync_mode"], v["sync_team"], v["sync_notes"] == "true", v["sync_checklist"] == "true"); err != nil {
			return "", err
		}
		if v["sync_mode"] != syncOff {
			s.kick(100 * time.Millisecond)
		}
		return t.s("saved"), nil
	}
	st, broken := s.store.snapshot()
	if broken {
		return "", errSyncRecord
	}
	if st.Mode == syncOff {
		return "", errors.New(t.s("sync.isOff"))
	}
	if strings.HasPrefix(r.Action, "bind-") {
		if err := a.bindAction(ctx, t, s, st, r.Action, v); err != nil {
			return "", err
		}
		s.kick(100 * time.Millisecond)
		return t.s("sync.started"), nil
	}
	var err error
	switch r.Action {
	case "sync-pick":
		if !todoIDPattern.MatchString(v["id"]) {
			return "", errors.New("invalid to-do ID")
		}
		err = s.store.update(func(st *syncState) {
			if !slices.Contains(st.Picks, v["id"]) && len(st.Picks) < 100 {
				st.Picks = append(st.Picks, v["id"])
			}
		})
	case "sync-choose":
		if !slices.Contains(syncChoices, v["choice"]) {
			return "", errors.New("unknown choice")
		}
		if err := validID(v["id"]); err != nil {
			return "", err
		}
		if l, linked := st.Links[v["id"]]; (!linked || l.Ended) && v["choice"] != choiceAdd {
			return "", errors.New("that link is gone")
		}
		err = s.store.update(func(st *syncState) {
			if st.Choices == nil {
				st.Choices = map[string]string{}
			}
			if len(st.Choices) < 100 {
				st.Choices[v["id"]] = v["choice"]
			}
		})
	}
	if err != nil {
		return "", err
	}
	s.kick(100 * time.Millisecond)
	return t.s("sync.started"), nil
}

// issueSyncRow is the to-do's place on an issue's page: open it, or make one.
func (a *app) issueSyncRow(t *texts, item issue) *wire.Component {
	cur, broken := a.todoSync().store.snapshot()
	if broken || cur.Mode == syncOff || item.ID == "" {
		return nil
	}
	l, linked := cur.Links[item.ID]
	if linked && !l.Ended && l.TodoID != "" {
		return &wire.Component{Type: wire.ComponentRow, Key: "sync-todo", Title: t.s("sync.openTodo"), Icon: "check", Action: &wire.Action{ID: "open-todo", Open: todoLink(l.TodoID)}}
	}
	if linked && l.Notice != noticeUnlinked || cur.Choices[item.ID] != "" {
		return nil
	}
	return &wire.Component{Type: wire.ComponentRow, Key: "sync-todo", Title: t.s("sync.addTodo"), Icon: "plus",
		Action: &wire.Action{ID: "sync-choose", Values: map[string]string{"id": item.ID, "choice": choiceAdd}}}
}
