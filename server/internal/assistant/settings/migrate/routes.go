package migrate

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/reqbody"
	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

const maxMigrationRequestBytes = 32 << 10

type routeHandler struct {
	service *Service
}

// Routes binds the manager-owned migration endpoints. The authenticated role and owner context come from the host;
// no owner or machine permission is accepted from the request body.
func Routes(bind func(string, http.HandlerFunc), service *Service) {
	h := routeHandler{service: service}
	bind("POST "+assistantwire.RouteAssistantMigrationBatches, h.create)
	bind("GET "+assistantwire.RouteAssistantMigrationBatches, h.list)
	bind("GET "+assistantwire.RouteAssistantMigrationBatch, h.get)
	bind("POST "+assistantwire.RouteAssistantMigrationRetry, h.retry)
	bind("POST "+assistantwire.RouteAssistantMigrationUndo, h.undo)
}

func (h routeHandler) identify(w http.ResponseWriter, r *http.Request) bool {
	w.Header().Set("Cache-Control", "private, no-store")
	if !requestrole.Full(r) {
		apierr.Write(w, http.StatusForbidden, requestrole.ErrAnswerOnly)
		return false
	}
	if h.service == nil {
		apierr.Write(w, http.StatusServiceUnavailable, errors.New("assistant migration is unavailable"))
		return false
	}
	return true
}

func (h routeHandler) create(w http.ResponseWriter, r *http.Request) {
	if !h.identify(w, r) {
		return
	}
	var req assistantwire.AssistantMigrationCreateRequest
	if err := decodeMigrationBody(w, r, &req); err != nil {
		reqbody.WriteErr(w, err, errors.New("invalid assistant migration request"))
		return
	}
	reply, err := h.service.Create(r.Context(), req)
	writeMigrationResult(w, reply, err)
}

func (h routeHandler) list(w http.ResponseWriter, r *http.Request) {
	if !h.identify(w, r) {
		return
	}
	reply, err := h.service.List(r.Context())
	if err != nil {
		writeMigrationError(w, err)
		return
	}
	apierr.WriteJSON(w, reply)
}

func (h routeHandler) get(w http.ResponseWriter, r *http.Request) {
	if !h.identify(w, r) {
		return
	}
	reply, err := h.service.Get(r.Context(), r.PathValue("id"))
	writeMigrationResult(w, reply, err)
}

func (h routeHandler) retry(w http.ResponseWriter, r *http.Request) {
	if !h.identify(w, r) {
		return
	}
	if !decodeAction(w, r) {
		return
	}
	reply, err := h.service.Retry(r.Context(), r.PathValue("id"))
	writeMigrationResult(w, reply, err)
}

func (h routeHandler) undo(w http.ResponseWriter, r *http.Request) {
	if !h.identify(w, r) {
		return
	}
	req, ok := decodeActionRequest(w, r)
	if !ok {
		return
	}
	reply, err := h.service.Undo(r.Context(), r.PathValue("id"), string(req.RequestID))
	writeMigrationResult(w, reply, err)
}

func decodeAction(w http.ResponseWriter, r *http.Request) bool {
	_, ok := decodeActionRequest(w, r)
	return ok
}

func decodeActionRequest(w http.ResponseWriter, r *http.Request) (
	assistantwire.AssistantMigrationActionRequest, bool) {
	var req assistantwire.AssistantMigrationActionRequest
	if r.ContentLength == 0 {
		return req, true
	}
	if err := decodeMigrationBody(w, r, &req); err != nil {
		reqbody.WriteErr(w, err, errors.New("invalid assistant migration action request"))
		return req, false
	}
	return req, true
}

func decodeMigrationBody(w http.ResponseWriter, r *http.Request, target any) error {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxMigrationRequestBytes))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return err
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return errors.New("one JSON object is required")
	}
	return nil
}

func writeMigrationResult(w http.ResponseWriter, reply assistantwire.AssistantMigrationReply, err error) {
	if err == nil {
		apierr.WriteJSON(w, reply)
		return
	}
	if reply.Batch != nil && errors.Is(err, ErrBatchActive) {
		// Keep the error authoritative; clients can refresh the active batch through the list endpoint.
		_ = reply
	}
	writeMigrationError(w, err)
}

func writeMigrationError(w http.ResponseWriter, err error) {
	status := http.StatusServiceUnavailable
	switch {
	case errors.Is(err, ErrInvalidRequest):
		status = http.StatusBadRequest
	case errors.Is(err, ErrNotFound):
		status = http.StatusNotFound
	case errors.Is(err, ErrPlanDigest), errors.Is(err, ErrRequestConflict), errors.Is(err, ErrBatchActive),
		errors.Is(err, ErrNotRetryable), errors.Is(err, ErrUndoUnavailable):
		status = http.StatusConflict
	case errors.Is(err, ErrTargetBlocked):
		status = http.StatusUnprocessableEntity
	}
	apierr.Write(w, status, err)
}
