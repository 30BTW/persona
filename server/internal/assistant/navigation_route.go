package assistant

import (
	"errors"
	"net/http"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/navprefs"
)

// The user's navigation choices (#9071, docs/protocol/protocol.md "Navigation"): the page the apps open on, how the
// sidebar's pages are arranged (their order, the ones put away, the groups) and how Overview is (its extension cards'
// order, the ones hidden, their widths: #9745; its own sections among them: #10905). The default
// manager keeps them for the hub, and a hub has one owner, so they are the user's: every device of theirs follows. Kept
// in the settings table under navigationKey (a key of its own: no migration). A field never stored is left out of the
// answer, so an app tells "never chosen" from "the default chosen" (an empty start) and may hand over a choice it kept
// while there was no record (docs/web/web.md "Start page").
const navigationKey = "navigation"

func (s *Service) navigationRoutes() {
	s.handle("GET /api/v1/navigation", s.getNavigation)
	s.handle("PUT /api/v1/navigation", s.putNavigation)
}

func (s *Service) getNavigation(w http.ResponseWriter, r *http.Request) {
	var n navprefs.Record
	if st := s.store(); st != nil {
		if _, err := st.Setting(r.Context(), navigationKey, &n); err != nil {
			apierr.Write(w, http.StatusServiceUnavailable, err)
			return
		}
	}
	apierr.WriteJSON(w, n)
}

func (s *Service) putNavigation(w http.ResponseWriter, r *http.Request) {
	if !fullRole(r) {
		apierr.Write(w, http.StatusForbidden, errors.New("only a device with full access may change the start page"))
		return
	}
	var body navprefs.Record
	if err := decodeBody(w, r, &body, 64<<10); err != nil || (body.Start == nil && body.Pages == nil && body.Overview == nil) {
		writeBodyErr(w, err, errors.New("start, pages or overview is required"))
		return
	}
	if body.Start != nil && !navprefs.ValidStartPage(*body.Start) {
		apierr.Write(w, http.StatusBadRequest, errors.New("start must be empty, a page's key or p:<extension>/<page>"))
		return
	}
	if body.Pages != nil {
		if err := body.Pages.Check(); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
	}
	if body.Overview != nil {
		if err := navprefs.CheckOverview(*body.Overview); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
	}
	st := s.store()
	if st == nil {
		apierr.Write(w, http.StatusServiceUnavailable, errors.New("the start page needs a database"))
		return
	}
	s.navMu.Lock()
	defer s.navMu.Unlock()
	var n navprefs.Record
	if _, err := st.Setting(r.Context(), navigationKey, &n); err != nil {
		apierr.Write(w, http.StatusServiceUnavailable, err)
		return
	}
	ev := map[string]any{"type": "navigation"}
	if body.Start != nil {
		n.Start = body.Start
		ev["start"] = *n.Start
	}
	if body.Pages != nil {
		n.Pages = body.Pages
		ev["pages"] = n.Pages
	}
	if body.Overview != nil {
		var stored []navprefs.OverviewPlace
		if n.Overview != nil {
			stored = *n.Overview
		}
		kept := navprefs.KeepSections(stored, *body.Overview)
		n.Overview = &kept
		ev["overview"] = kept
	}
	if err := st.PutSetting(r.Context(), navigationKey, n); err != nil {
		apierr.Write(w, http.StatusServiceUnavailable, err)
		return
	}
	// every app follows at once: its copy decides the next opening and draws the sidebar and Overview before the hub
	// answers. Only what changed goes out, so an app holding a change of another field it has not sent yet keeps it.
	s.event(r.Context(), ev)
	apierr.WriteJSON(w, n)
}
