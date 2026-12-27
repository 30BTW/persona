package sourcesubs

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/subscriptions"
)

// Routes answers /api/v1/subscriptions. Reading is for every device; changing anything needs full access.
func (h Sources) Routes(mux *http.ServeMux) {
	api := subscriptionMux{mux, h}
	api.HandleFunc("GET /api/v1/subscriptions", func(w http.ResponseWriter, r *http.Request) {
		list, features, err := h.subs.Service().List(r.Context(), subscriptions.Filter{Connector: r.URL.Query().Get("connector"),
			Extension: r.URL.Query().Get("extension")})
		if err != nil {
			writeSubscriptionErr(w, err)
			return
		}
		apierr.WriteJSON(w, map[string]any{"subscriptions": list, "features": features})
	})
	api.HandleFunc("GET /api/v1/subscriptions/summary", func(w http.ResponseWriter, r *http.Request) {
		lines, err := h.subs.Service().Summary(r.Context())
		if err != nil {
			writeSubscriptionErr(w, err)
			return
		}
		apierr.WriteJSON(w, map[string]any{"connectors": lines})
	})
	api.HandleFunc("GET /api/v1/subscriptions/catalog", func(w http.ResponseWriter, r *http.Request) {
		id := r.URL.Query().Get("connector")
		if id == "" { // every connector's, from what was read before: never a call to a connector
			list, err := h.subs.Service().Catalogs(r.Context())
			if err != nil {
				writeSubscriptionErr(w, err)
				return
			}
			apierr.WriteJSON(w, map[string]any{"catalogs": list})
			return
		}
		c, err := h.subs.Service().Catalog(r.Context(), id)
		if err != nil {
			writeSubscriptionErr(w, err)
			return
		}
		apierr.WriteJSON(w, c)
	})
	api.HandleFunc("GET /api/v1/subscriptions/{id}", func(w http.ResponseWriter, r *http.Request) {
		s, runs, err := h.subs.Service().Get(r.Context(), r.PathValue("id"))
		if err != nil {
			writeSubscriptionErr(w, err)
			return
		}
		apierr.WriteJSON(w, map[string]any{"subscription": s, "runs": runs})
	})
	// The pages (#2041): every device may draw them; the actions they carry check full access themselves.
	api.HandleFunc("POST /api/v1/subscriptions/-/ui", h.subscriptionUI)
	api.HandleFunc("GET /api/v1/subscriptions/-/graph", h.subscriptionGraph)
	api.HandleFunc("POST /api/v1/subscriptions/-/dry-run", h.subscriptionChange(func(w http.ResponseWriter, r *http.Request, _ subscriptions.Actor) {
		var in subscriptions.DryRunRequest
		if !readSubscriptionJSON(w, r, &in) {
			return
		}
		dr, err := h.subs.Service().DryRun(r.Context(), in)
		if err != nil {
			writeSubscriptionErr(w, err)
			return
		}
		apierr.WriteJSON(w, dr)
	}))
	api.HandleFunc("POST /api/v1/subscriptions", h.subscriptionChange(func(w http.ResponseWriter, r *http.Request, by subscriptions.Actor) {
		var in subscriptions.CreateRequest
		if !readSubscriptionJSON(w, r, &in) {
			return
		}
		s, err := h.subs.Service().Create(r.Context(), in, by)
		if err != nil {
			writeSubscriptionErr(w, err)
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(s)
	}))
	api.HandleFunc("PUT /api/v1/subscriptions/{id}", h.subscriptionChange(func(w http.ResponseWriter, r *http.Request, by subscriptions.Actor) {
		var in subscriptions.Patch
		if !readSubscriptionJSON(w, r, &in) {
			return
		}
		s, err := h.subs.Service().Update(r.Context(), r.PathValue("id"), in, by)
		if err != nil {
			writeSubscriptionErr(w, err)
			return
		}
		apierr.WriteJSON(w, s)
	}))
	// Drafting a recipe with the model (#2040): {id} regenerates and saves the subscription; "-" drafts for
	// {connector, source} and writes nothing.
	api.HandleFunc("POST /api/v1/subscriptions/{id}/generate", h.subscriptionChange(func(w http.ResponseWriter, r *http.Request, by subscriptions.Actor) {
		in := subscriptions.GenerateRequest{}
		if err := json.NewDecoder(io.LimitReader(r.Body, 256<<10)).Decode(&in); err != nil && !errors.Is(err, io.EOF) { // a body is optional
			apierr.WriteCode(w, http.StatusBadRequest, subscriptions.CodeBadRequest, err)
			return
		}
		if id := r.PathValue("id"); id != "-" {
			in.ID, in.Connector, in.Source = id, "", ""
		}
		out, err := h.subs.Service().Generate(r.Context(), in, by)
		if err != nil {
			writeSubscriptionErr(w, err)
			return
		}
		apierr.WriteJSON(w, out)
	}))
	api.HandleFunc("POST /api/v1/subscriptions/{id}/run", h.subscriptionChange(func(w http.ResponseWriter, r *http.Request, by subscriptions.Actor) {
		s, err := h.subs.Service().RunNow(r.Context(), r.PathValue("id"), by)
		if err != nil {
			writeSubscriptionErr(w, err)
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusAccepted)
		_ = json.NewEncoder(w).Encode(s)
	}))
	// A device's own items (#3848): the iOS Shortcuts action hands them in, and its push source is made on the first
	// push (no items: only the source, added by hand).
	api.HandleFunc("POST /api/v1/subscriptions/-/push", h.subscriptionChange(func(w http.ResponseWriter, r *http.Request, by subscriptions.Actor) {
		if _, device, _ := h.host.Caller(r.Context()); !device {
			apierr.WriteCode(w, http.StatusBadRequest, subscriptions.CodeBadRequest, errors.New("a push comes from a paired device"))
			return
		}
		var in subscriptions.PushRequest
		if !readSubscriptionJSON(w, r, &in) {
			return
		}
		out, err := h.subs.Service().Push(r.Context(), by, in)
		if err != nil {
			writeSubscriptionErr(w, err)
			return
		}
		apierr.WriteJSON(w, out)
	}))
	api.HandleFunc("DELETE /api/v1/subscriptions/{id}", h.subscriptionChange(func(w http.ResponseWriter, r *http.Request, by subscriptions.Actor) {
		data, _ := strconv.ParseBool(r.URL.Query().Get("data"))
		if err := h.subs.Service().Delete(r.Context(), r.PathValue("id"), data, by); err != nil {
			writeSubscriptionErr(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
}

// subscriptionChange lets only full-access devices through; the others can read but not change (or dry-run, which
// calls the source).
func (h Sources) subscriptionChange(fn func(http.ResponseWriter, *http.Request, subscriptions.Actor)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		by, _, full := h.host.Caller(r.Context())
		if !full {
			apierr.WriteCode(w, http.StatusForbidden, subscriptions.CodeReadOnlyDevice, errors.New("this device can read subscriptions but not change them"))
			return
		}
		fn(w, r, by)
	}
}

func readSubscriptionJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	if err := json.NewDecoder(io.LimitReader(r.Body, 256<<10)).Decode(v); err != nil {
		apierr.WriteCode(w, http.StatusBadRequest, subscriptions.CodeBadRequest, err)
		return false
	}
	return true
}

// writeSubscriptionErr writes the service's error as the API's usual body ({error, code}) with what it carries: the
// dry run that refused a recipe, the subscription as it is now on a conflict, how long to wait on rate_limited.
func writeSubscriptionErr(w http.ResponseWriter, err error) {
	var e *subscriptions.Error
	if !errors.As(err, &e) {
		apierr.Write(w, http.StatusInternalServerError, err)
		return
	}
	body := map[string]any{"error": e.Message, "code": e.Code}
	if e.DryRun != nil {
		body["dry_run"] = e.DryRun
	}
	if e.Current != nil {
		body["subscription"] = e.Current
	}
	if e.RetryAfter > 0 {
		body["retry_after"] = e.RetryAfter
	}
	if e.Draft != nil {
		body["recipe"] = e.Draft
	}
	apierr.WriteBody(w, e.Status, body)
}

// subscriptionMux answers 503 while the service is not made yet (a manager that is starting, or handlers in tests
// registered without Run).
type subscriptionMux struct {
	mux *http.ServeMux
	h   Sources
}

func (m subscriptionMux) HandleFunc(pattern string, fn http.HandlerFunc) {
	m.mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
		if !m.h.subs.Running() {
			apierr.WriteCode(w, http.StatusServiceUnavailable, "unavailable", errors.New("subscriptions are not running yet"))
			return
		}
		fn(w, r)
	})
}
