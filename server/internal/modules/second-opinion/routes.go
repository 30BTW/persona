package secondopinion

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modapi"
)

const (
	maxReviewBodyBytes = 512 << 10
	maxPolicyBodyBytes = 64 << 10
)

func isFullRole(r *http.Request) bool {
	vals := r.Header.Values(assistantwire.RoleHeader)
	if len(vals) == 0 {
		return true
	}
	return len(vals) == 1 && strings.TrimSpace(vals[0]) == "full"
}

func (s service) handleReview(w http.ResponseWriter, r *http.Request) {
	if !isFullRole(r) {
		apierr.Write(w, http.StatusForbidden, errors.New("read-only role cannot request second opinions"))
		return
	}
	if s.port == nil {
		writeSecondOpinionErr(w, &modapi.SecondOpinionError{
			Code:       modapi.SecondOpinionErrReviewerUnavailable,
			Message:    "second opinion service is unavailable",
			HTTPStatus: http.StatusServiceUnavailable,
		})
		return
	}
	var req modapi.SecondOpinionRequest
	if err := decodeStrictJSON(w, r.Body, maxReviewBodyBytes, &req); err != nil {
		writeSecondOpinionErr(w, &modapi.SecondOpinionError{
			Code:       modapi.SecondOpinionErrInvalidRequest,
			Message:    err.Error(),
			HTTPStatus: http.StatusBadRequest,
		})
		return
	}
	if len(req.ContextFiles) > 0 {
		writeSecondOpinionErr(w, &modapi.SecondOpinionError{
			Code:       modapi.SecondOpinionErrWorktreeRequired,
			Message:    "HTTP card reviews cannot attach context_files; call second_opinion from a git worktree session",
			HTTPStatus: http.StatusBadRequest,
		})
		return
	}
	if req.Lang == "" {
		req.Lang = strings.TrimSpace(r.Header.Get("Accept-Language"))
	}
	res, err := s.port.Review(r.Context(), modapi.SecondOpinionCaller{FromHTTP: true}, req)
	if err != nil {
		writePortErr(w, err)
		return
	}
	apierr.WriteJSON(w, res)
}

func (s service) handleStatus(w http.ResponseWriter, r *http.Request) {
	if s.port == nil {
		apierr.WriteJSON(w, modapi.SecondOpinionStatus{})
		return
	}
	st, err := s.port.Status(r.Context())
	if err != nil {
		writePortErr(w, err)
		return
	}
	apierr.WriteJSON(w, st)
}

func (s service) handlePolicyGet(w http.ResponseWriter, r *http.Request) {
	if s.port == nil {
		apierr.WriteJSON(w, modapi.SecondOpinionPolicy{DailyLimit: 10, ProviderRepoAllowlist: map[string][]string{}})
		return
	}
	pol, err := s.port.Policy(r.Context())
	if err != nil {
		writePortErr(w, err)
		return
	}
	apierr.WriteJSON(w, pol)
}

func (s service) handlePolicyPut(w http.ResponseWriter, r *http.Request) {
	if !isFullRole(r) {
		apierr.Write(w, http.StatusForbidden, errors.New("read-only role cannot change second-opinion policy"))
		return
	}
	if s.port == nil {
		writeSecondOpinionErr(w, &modapi.SecondOpinionError{
			Code:       modapi.SecondOpinionErrReviewerUnavailable,
			Message:    "second opinion service is unavailable",
			HTTPStatus: http.StatusServiceUnavailable,
		})
		return
	}
	var in modapi.SecondOpinionPolicy
	if err := decodeStrictJSON(w, r.Body, maxPolicyBodyBytes, &in); err != nil {
		writeSecondOpinionErr(w, &modapi.SecondOpinionError{
			Code:       modapi.SecondOpinionErrInvalidRequest,
			Message:    err.Error(),
			HTTPStatus: http.StatusBadRequest,
		})
		return
	}
	saved, err := s.port.UpdatePolicy(r.Context(), in)
	if err != nil {
		writePortErr(w, err)
		return
	}
	apierr.WriteJSON(w, saved)
}

func decodeStrictJSON(w http.ResponseWriter, body io.ReadCloser, maxBytes int64, dst any) error {
	dec := json.NewDecoder(http.MaxBytesReader(w, body, maxBytes))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return errors.New("unexpected trailing JSON content")
	}
	return nil
}

func writePortErr(w http.ResponseWriter, err error) {
	var se *modapi.SecondOpinionError
	if errors.As(err, &se) {
		writeSecondOpinionErr(w, se)
		return
	}
	apierr.Write(w, http.StatusInternalServerError, err)
}

func writeSecondOpinionErr(w http.ResponseWriter, se *modapi.SecondOpinionError) {
	status := se.HTTPStatus
	if status < 400 {
		status = http.StatusBadRequest
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(se)
}
