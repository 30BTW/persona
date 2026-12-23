package lookupload

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// ChooseRequest is PUT /api/v1/looks/current's body.
type ChooseRequest = chooseRequest

type chooseRequest struct {
	ID      string `json:"id"`
	IfUnset bool   `json:"if_unset"`
}

// CurrentOf is what the apps are told is chosen and shown, given the looks there are. defaultID is the built-in
// effective look when nothing valid is chosen.
func CurrentOf(c *Choice, looks []View, defaultID string) Current {
	cur := Current{Effective: defaultID}
	if c == nil {
		return cur
	}
	id, at := c.ID, c.UpdatedAt
	cur.ID, cur.UpdatedAt = &id, &at
	if slices.ContainsFunc(looks, func(v View) bool { return v.ID == c.ID }) {
		cur.Effective = c.ID
	}
	return cur
}

func registerChoiceRoutes(api *http.ServeMux, deps Deps) {
	api.HandleFunc("GET /api/v1/looks", func(w http.ResponseWriter, r *http.Request) {
		chosen, err := deps.Choice(r.Context())
		if err != nil {
			if writeClientClosedRequest(w, r) {
				return
			}
			deps.Logf("look: read choice: %v", err)
			apierr.Write(w, http.StatusInternalServerError, i18n.Err("http-status.internal"))
			return
		}
		looks := deps.Looks()
		// Field order matches the former map encoder, which sorts map keys: current before looks.
		apierr.WriteJSON(w, struct {
			Current Current `json:"current"`
			Looks   []View  `json:"looks"`
		}{Current: CurrentOf(chosen, looks, deps.DefaultLook), Looks: looks})
	})
	api.HandleFunc("PUT /api/v1/looks/current", func(w http.ResponseWriter, r *http.Request) {
		var body ChooseRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&body); err != nil {
			writeChoiceBodyErr(w, err)
			return
		}
		if !deps.HasStore() {
			apierr.Write(w, http.StatusServiceUnavailable, fmt.Errorf("this hub has no database"))
			return
		}
		looks := deps.Looks()
		if body.IfUnset {
			c, err := deps.Choice(r.Context())
			if err != nil {
				deps.Logf("look: read choice before migration: %v", err)
				apierr.Write(w, http.StatusInternalServerError, i18n.Err("http-status.internal"))
				return
			}
			if c != nil {
				apierr.WriteJSON(w, CurrentOf(c, looks, deps.DefaultLook))
				return
			}
		}
		body.ID = compat.Looks(body.ID)
		if !slices.ContainsFunc(looks, func(v View) bool { return v.ID == body.ID }) {
			apierr.Write(w, http.StatusNotFound, fmt.Errorf("no look %q", body.ID))
			return
		}
		cur, err := deps.Choose(r.Context(), body.ID, looks)
		if err != nil {
			apierr.Write(w, http.StatusInternalServerError, err)
			return
		}
		apierr.WriteJSON(w, cur)
	})
}

func writeChoiceBodyErr(w http.ResponseWriter, err error) {
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		apierr.WriteCode(w, http.StatusRequestEntityTooLarge, proto.CodeTooLarge,
			fmt.Errorf("request body is larger than %d bytes", tooLarge.Limit))
		return
	}
	apierr.Write(w, http.StatusBadRequest, err)
}

// writeClientClosedRequest mirrors the root: a canceled original request is a 499 without a JSON body.
func writeClientClosedRequest(w http.ResponseWriter, r *http.Request) bool {
	if r != nil && errors.Is(r.Context().Err(), context.Canceled) {
		w.WriteHeader(499)
		return true
	}
	return false
}
