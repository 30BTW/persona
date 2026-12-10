// Package navprefshttp serves the original navigation setting and its partial writes.
//
//persona:layer application
package navprefshttp

import (
	"context"
	"errors"
	"net/http"
	"sync"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/navprefs"
	"github.com/nwverse/persona/server/internal/assistant/reqbody"
	"github.com/nwverse/persona/server/internal/assistant/requestrole"
)

// Key holds start, pages, Overview and phone tabs.
const Key = "navigation"

type Store interface {
	Setting(context.Context, string, any) (bool, error)
	PutSetting(context.Context, string, any) error
}

type handler struct {
	store   func() Store
	mu      *sync.Mutex
	publish func(context.Context, navprefs.Record)
}

// Routes binds the original navigation contract. The mutex also covers the assistant's sidebar updates.
func Routes(bind func(string, http.HandlerFunc), store func() Store, mu *sync.Mutex, publish func(context.Context, navprefs.Record)) {
	h := handler{store: store, mu: mu, publish: publish}
	bind("GET /api/v1/navigation", h.get)
	bind("PUT /api/v1/navigation", h.put)
}

func (h handler) get(w http.ResponseWriter, r *http.Request) {
	var n navprefs.Record
	if st := h.store(); st != nil {
		if _, err := st.Setting(r.Context(), Key, &n); err != nil {
			apierr.Write(w, http.StatusServiceUnavailable, err)
			return
		}
	}
	apierr.WriteJSON(w, n)
}

func (h handler) put(w http.ResponseWriter, r *http.Request) {
	if !requestrole.Full(r) {
		apierr.Write(w, http.StatusForbidden, errors.New("only a device with full access may change the start page"))
		return
	}
	var body navprefs.Record
	if err := reqbody.Decode(w, r, &body, 64<<10); err != nil {
		reqbody.WriteErr(w, err, errors.New("start, pages, overview or tabs is required"))
		return
	}
	if err := body.Check(); err != nil {
		apierr.Write(w, http.StatusBadRequest, err)
		return
	}
	st := h.store()
	if st == nil {
		apierr.Write(w, http.StatusServiceUnavailable, errors.New("the start page needs a database"))
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	var n navprefs.Record
	if _, err := st.Setting(r.Context(), Key, &n); err != nil {
		apierr.Write(w, http.StatusServiceUnavailable, err)
		return
	}
	changed := n.Apply(body)
	if err := st.PutSetting(r.Context(), Key, n); err != nil {
		apierr.Write(w, http.StatusServiceUnavailable, err)
		return
	}
	h.publish(r.Context(), changed)
	apierr.WriteJSON(w, n)
}
