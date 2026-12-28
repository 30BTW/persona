package notifylog

import (
	"context"
	"net/http"
	"strconv"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

type metadataReader interface {
	InteractionMetadata(context.Context, string, int) (assistantwire.CardMetadataPage, error)
}

func (c *Component) cardMetadata(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !assistantwire.DeviceRequest(r) || !requestrole.OwnFullDevice(r) {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	reader, ok := c.host.Store().(metadataReader)
	if !ok {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	if limit < 1 || limit > 100 {
		limit = 50
	}
	page, err := reader.InteractionMetadata(r.Context(), q.Get("id"), limit)
	if err != nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	apierr.WriteJSON(w, page)
}
