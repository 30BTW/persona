package memorydream

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

func Serve(
	handle func(string, http.HandlerFunc),
	owner func(*http.Request) bool,
	read func(http.ResponseWriter, *http.Request, int),
	undo func(context.Context, string) (assistantwire.MemoryDreamUndo, error),
) {
	handle(assistantwire.RouteGetMemoryDreams, func(w http.ResponseWriter, r *http.Request) {
		if !owner(r) {
			apierr.Write(w, http.StatusForbidden, errors.New(http.StatusText(http.StatusForbidden)))
			return
		}
		read(w, r, http.StatusOK)
	})
	handle(assistantwire.RouteUndoMemoryDream, func(w http.ResponseWriter, r *http.Request) {
		if !owner(r) {
			apierr.Write(w, http.StatusForbidden, errors.New(http.StatusText(http.StatusForbidden)))
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
		defer cancel()
		state, err := undo(ctx, r.PathValue("id"))
		switch {
		case errors.Is(err, ErrMissing):
			apierr.Write(w, http.StatusNotFound, errors.New(http.StatusText(http.StatusNotFound)))
		case err != nil:
			apierr.Write(w, http.StatusServiceUnavailable, errors.New(http.StatusText(http.StatusServiceUnavailable)))
		case state == assistantwire.MemoryDreamUndoConflict || state == assistantwire.MemoryDreamUndoExpired:
			read(w, r, http.StatusConflict)
		case state == assistantwire.MemoryDreamUndoPending:
			read(w, r, http.StatusAccepted)
		default:
			read(w, r, http.StatusOK)
		}
	})
}

func WriteStatus(w http.ResponseWriter, code int, status assistantwire.MemoryDreamStatus, err error) {
	w.Header().Set("Cache-Control", "no-store")
	if err != nil {
		apierr.Write(w, http.StatusServiceUnavailable, errors.New(http.StatusText(http.StatusServiceUnavailable)))
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(status)
}
