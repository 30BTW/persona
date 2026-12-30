package fleetcountadapt

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/fleetcount"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/domainkit/opt"
	"github.com/nwverse/persona/server/internal/domainkit/outcome"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestSessionHiddenExcludedFromFleetCounts(t *testing.T) {
	visibleWorking := proto.Session{
		MachineID: "mac",
		SessionID: "visible-working",
		Title:     "Visible Working",
		State:     proto.StateWorking,
	}
	hiddenWorking := proto.Session{
		MachineID: "mac",
		SessionID: "hidden-working",
		Title:     "Hidden Working",
		State:     proto.StateWorking,
	}
	hiddenWorking.SetSessionHidden(true)

	hiddenNeedsYou := proto.Session{
		MachineID: "mac",
		SessionID: "hidden-needs-you",
		Title:     "Hidden Needs You",
		State:     proto.StateNeedsYou,
	}
	hiddenNeedsYou.SetSessionHidden(true)

	if got := Visibility(&visibleWorking); got.LeftOut() {
		t.Fatalf("Visibility(visible) = %v, want listed", got)
	}
	if got := Visibility(&hiddenWorking); got != fleetcount.VisibilityHiddenByDirectory() || !got.LeftOut() {
		t.Fatalf("Visibility(session_hidden) = %v, want LeftOut VisibilityHiddenByDirectory", got)
	}

	var f Fleet
	for _, s := range []*proto.Session{&visibleWorking, &hiddenWorking, &hiddenNeedsYou} {
		if _, failed := outcome.Unpack(f.Agent("Mac", s, false)); failed != nil {
			t.Fatalf("add %s: %s", s.SessionID, Log(failed))
		}
	}

	var st assistantwire.FleetState
	var waiting []*proto.Session
	f.LiveActivity("en", &st, &waiting, func(s *proto.Session) string { return s.Title })
	if st.NeedsYou != 0 || len(st.Items) != 0 || len(waiting) != 0 {
		t.Fatalf("LiveActivity leaked session_hidden row: state=%+v waiting=%d", st, len(waiting))
	}

	link := f.Link("en", func(s *proto.Session) string { return s.Title })
	if link.NeedsYou != 0 || len(link.Items) != 0 {
		t.Fatalf("Link tray leaked session_hidden row: %+v", link)
	}

	view := f.View(
		fleetcount.AgentsNeedsYou(fleetcount.SurfaceBadge(), f.Agents(), f.Cards()),
		opt.None[assistantwire.TodoCounts](),
	)
	if view.Totals == nil || view.Totals.AgentsNeedsYou == nil || *view.Totals.AgentsNeedsYou != 0 {
		t.Fatalf("CountsView leaked session_hidden row: %+v", view.Totals)
	}
}
