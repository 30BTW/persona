package assistant

import (
	"errors"
	"net/http"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// sessionCheckpointRoutes lists a session's turn checkpoints from its computer (Labs:
// workspace_checkpoint_rewind). A full device only, like the rewind that uses them; nothing is captured or restored
// here.
func (s *Service) sessionCheckpointRoutes() {
	s.handle(assistantwire.RouteSessionCheckpoints, s.handleSessionCheckpoints)
}

func (s *Service) handleSessionCheckpoints(w http.ResponseWriter, r *http.Request) {
	if !fullRole(r) {
		apierr.Write(w, http.StatusForbidden, errors.New("read-only role cannot list checkpoints"))
		return
	}
	ctx := r.Context()
	mid, sid := r.PathValue("mid"), r.PathValue("sid")
	if mid == "" || sid == "" {
		apierr.Write(w, http.StatusBadRequest, errors.New("machine_id and session_id are required"))
		return
	}
	if s.devs != nil {
		mid = s.devs.Canonical(mid)
	}
	var out assistantwire.CheckpointsResponse
	if err := s.call(ctx, mid, assistantwire.DeviceCheckpointList, map[string]any{"session_id": sid}, &out); err != nil {
		apierr.Call(w, err)
		return
	}
	apierr.WriteJSON(w, out)
}
