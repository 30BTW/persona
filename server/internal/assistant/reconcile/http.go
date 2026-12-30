package reconcile

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/db"
)

type FullCredentials func(*http.Request) bool
type RecordDecisionFunc func(context.Context, db.TodoDecisionRow) error
type CloseOwnerFunc func(context.Context, string, string) error

type proposalRequest struct {
	ProposalID string `json:"proposal_id"`
}

// proposalAction is the typed confirm/dismiss response. Changed=false is an idempotent replay and never invokes close.
type proposalAction struct {
	Proposal Proposal `json:"proposal"`
	Changed  bool     `json:"changed"`
}

func decodeProposalRequest(w http.ResponseWriter, r *http.Request) (string, bool) {
	var in proposalRequest
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&in); err != nil {
		apierr.Write(w, http.StatusBadRequest, err)
		return "", false
	}
	id := strings.TrimSpace(in.ProposalID)
	if id == "" {
		apierr.Write(w, http.StatusBadRequest, errors.New("proposal_id is required"))
		return "", false
	}
	return id, true
}

func actionAllowed(w http.ResponseWriter, r *http.Request, store Store, full FullCredentials) (string, bool) {
	if full == nil || !full(r) {
		apierr.Write(w, http.StatusForbidden, errors.New("reconcile decisions require full credentials"))
		return "", false
	}
	if store == nil {
		apierr.Write(w, http.StatusServiceUnavailable, errors.New("reconcile proposals are unavailable"))
		return "", false
	}
	return strings.TrimSpace(r.PathValue("id")), true
}

func writeProposalError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, db.ErrTodoReconcileProposalNotFound), errors.Is(err, db.ErrTodoNotFound):
		apierr.Write(w, http.StatusNotFound, err)
	case errors.Is(err, ErrProposalConflict):
		apierr.Write(w, http.StatusConflict, err)
	case errors.Is(err, db.ErrTodoReconcileDecisionBusy), errors.Is(err, ErrDecisionUnavailable):
		apierr.Write(w, http.StatusServiceUnavailable, err)
	default:
		apierr.Write(w, http.StatusInternalServerError, err)
	}
}

// ConfirmHandler enforces full-role HTTP authorization at the edge and delegates to the shared linearizable Confirm
// operation. Failures after confirmation remain recoverable without exposing a contradictory dismissed state.
func ConfirmHandler(store Store, full FullCredentials, record RecordDecisionFunc, closeOwner CloseOwnerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		todoID, ok := actionAllowed(w, r, store, full)
		if !ok {
			return
		}
		proposalID, ok := decodeProposalRequest(w, r)
		if !ok {
			return
		}
		proposal, changed, err := Confirm(r.Context(), store, todoID, proposalID, record, closeOwner)
		if err != nil {
			writeProposalError(w, err)
			return
		}
		apierr.WriteJSON(w, proposalAction{Proposal: proposal, Changed: changed})
	}
}

// DismissHandler enforces full-role HTTP authorization at the edge and delegates to the shared linearizable Dismiss
// operation. Replayed dismissals make no writes and no close calls.
func DismissHandler(store Store, full FullCredentials) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		todoID, ok := actionAllowed(w, r, store, full)
		if !ok {
			return
		}
		proposalID, ok := decodeProposalRequest(w, r)
		if !ok {
			return
		}
		proposal, changed, err := Dismiss(r.Context(), store, todoID, proposalID)
		if err != nil {
			writeProposalError(w, err)
			return
		}
		apierr.WriteJSON(w, proposalAction{Proposal: proposal, Changed: changed})
	}
}
