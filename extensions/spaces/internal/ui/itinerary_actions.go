package ui

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/spaces/internal/travel"
	"github.com/nwverse/persona/sdk/go/wire"
)

// Page switches, pagination and previews need only a snapshot. In
// particular they must not take the write lock or serialize the whole base.
func (a *App) navigateTrip(ctx context.Context, c *ctx, arg string) (*wire.ActionResult, error) {
	if err := checkCtx(ctx); err != nil {
		return nil, err
	}
	if arg == "open" {
		c.st.J = &journeyState{Tab: "days"}
	}
	j := c.st.J
	if j == nil {
		return &wire.ActionResult{Toast: c.tr("missing")}, nil
	}
	choice := c.pick(arg, "trip_tab")
	switch {
	case slices.Contains(tripTabs, choice):
		j.Tab, j.Page = choice, 0
		j.Moving, j.Draft, j.Preview = false, "", ""
	case choice == "prev":
		j.Page--
	case choice == "next":
		j.Page++
	case choice == "move":
		j.Moving, j.Page, j.Draft, j.Preview = true, 0, "", ""
	case choice == "cancel":
		j.Moving, j.Page, j.Draft, j.Preview = false, 0, "", ""
	case choice == "preview" && j.Moving:
		j.Page, j.Draft, j.Preview = 0, strings.TrimSpace(c.r.Values["departure"]), ""
		if j.Draft == "" {
			return &wire.ActionResult{Toast: c.tr("bad_dates")}, nil
		}
	case choice != "open":
		return &wire.ActionResult{Toast: c.tr("missing")}, nil
	}
	v, err := a.render(ctx, c)
	if err != nil {
		return nil, err
	}
	return &wire.ActionResult{View: v}, nil
}

func (c *ctx) movePage(v *wire.View, t *travel.Trip) *wire.View {
	j := c.st.J
	v.Title = c.tr("move")
	kind := wire.FieldKindText
	_, dateErr := time.Parse(time.DateOnly, j.Draft)
	if c.r.UIVersion >= 6 && (j.Draft == "" || dateErr == nil) {
		kind = wire.FieldKindDate
	}
	form := wire.Section{Title: c.e.Title, Footer: c.tr("move_notice"), Items: []wire.Component{
		{Type: wire.ComponentField, Name: "departure", Label: c.tr("depart"), Kind: kind, Value: j.Draft, Placeholder: "YYYY-MM-DD"},
		button(c.tr("preview"), &wire.Action{ID: "itinerary:preview", Submit: true}, wire.ButtonRoleNormal),
		button(c.tr("cancel"), &wire.Action{ID: "itinerary:cancel"}, wire.ButtonRoleNormal),
	}}
	v.Sections = append(v.Sections, form)
	if j.Draft == "" {
		return v
	}
	change, err := t.Preview(j.Draft)
	// A previously proposed day can now be the saved day. Report the
	// superseded preview before validating a fresh request for that day.
	if j.Preview != "" && j.Preview != change.Token {
		v.Sections[0].Items = append(v.Sections[0].Items, caption(c.tr("stale")))
		return v
	}
	if err != nil {
		v.Sections[0].Items = append(v.Sections[0].Items, caption(c.tripError(err).Error()))
		return v
	}
	summary := wire.Section{Title: c.tr("changes"), Items: []wire.Component{
		{Type: wire.ComponentText, Style: wire.TextStyleBody, Text: change.From + " → " + dateRange(change.To, change.NewEnd)},
		caption(c.tr("move_detail", change.Moved, change.Unchanged)),
		caption(c.tr("move_issues", change.Before.Overlaps, change.After.Overlaps, change.Before.Tight, change.After.Tight)),
	}}
	if change.CanApply {
		j.Preview = change.Token
		summary.Items = append(summary.Items, button(c.tr("apply"), &wire.Action{
			ID: "trip_apply:" + change.Token, Confirm: c.tr("move_confirm", change.To, change.Moved), Submit: true,
		}, wire.ButtonRoleNormal))
	} else {
		summary.Items = append(summary.Items, caption(c.tr("unsafe")))
	}
	v.Sections = append(v.Sections, summary)
	c.days(v, change.Plans)
	return v
}

func actMove(c *ctx, guard string) (*wire.ActionResult, error) {
	t, err := c.trip()
	if err != nil {
		return nil, c.tripError(err)
	}
	j := c.st.J
	to, expected := j.Draft, j.Preview
	undo := strings.HasPrefix(c.r.Action, "trip_undo:")
	if undo {
		if j.Moving {
			return nil, c.tripError(travel.ErrStale)
		}
		to, expected = j.UndoStart, j.Undo
	} else {
		submitted, present := c.r.Values["departure"]
		if !j.Moving || (present && strings.TrimSpace(submitted) != j.Draft) {
			return nil, c.tripError(travel.ErrStale)
		}
	}
	if expected == "" || guard != expected {
		return nil, c.tripError(travel.ErrStale)
	}
	receipt, err := t.Apply(c.now, to, guard)
	if err != nil {
		return nil, c.tripError(err)
	}
	c.st.J = &journeyState{Tab: "days"}
	if undo {
		return &wire.ActionResult{Toast: c.tr("undone")}, nil
	}
	c.st.J.UndoStart, c.st.J.Undo = receipt.UndoStart, receipt.UndoToken
	return &wire.ActionResult{Toast: c.tr("saved")}, nil
}

func actPack(c *ctx, arg string) (*wire.ActionResult, error) {
	t, err := c.trip()
	if err != nil {
		return nil, c.tripError(err)
	}
	if c.st.J.Moving || c.st.J.Tab != "packing" {
		return nil, c.tripError(travel.ErrItem)
	}
	id, rest, _ := strings.Cut(arg, ":")
	revision, legacy, _ := strings.Cut(rest, ":")
	value := c.pick(legacy, "pack_"+id)
	if value != "true" && value != "false" {
		return nil, c.tripError(travel.ErrItem)
	}
	if err := t.SetPacked(c.now, id, revision, value == "true"); err != nil {
		return nil, c.tripError(err)
	}
	c.st.J.Undo, c.st.J.UndoStart = "", ""
	return nil, nil
}

func (c *ctx) tripError(err error) error {
	key := "failed"
	switch err {
	case travel.ErrStale, travel.ErrItem:
		key = "stale"
	case travel.ErrDates:
		key = "bad_dates"
	case travel.ErrUnsafe:
		key = "unsafe"
	case travel.ErrDisabled, travel.ErrTrip, travel.ErrShape:
		key = "missing"
	}
	return errors.New(c.tr(key))
}
