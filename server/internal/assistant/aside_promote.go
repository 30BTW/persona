package assistant

import (
	"context"
	"errors"
	"net/http"

	"github.com/nwverse/persona/server/internal/apierr"
)

func (s *Service) asidePromoteRoute() {
	s.handle("POST /api/v1/assistant/conversations/{id}/aside/promote", func(w http.ResponseWriter, r *http.Request) {
		if !fullRole(r) {
			apierr.Write(w, http.StatusForbidden, errors.New("only a full device can promote a side question"))
			return
		}
		ctx := r.Context()
		id := r.PathValue("id")
		machine := s.directionMachine(ctx, s.settings(ctx), id)
		// The node checks its durable promotion marker on retries; ordinary sessions cannot acquire one here.
		if _, _, known, _ := s.asideParent(ctx, machine, id); !known {
			apierr.Write(w, http.StatusConflict, errors.New("side question origin is unavailable"))
			return
		}
		var result map[string]string
		if err := s.call(ctx, machine, "assistant.aside_promote", map[string]string{"session_id": id}, &result); err != nil {
			apierr.Call(w, err)
			return
		}
		if result["session_id"] != id {
			apierr.Write(w, http.StatusConflict, errors.New("the node returned a different conversation"))
			return
		}
		if err := s.promotedAsideOrigin(ctx, machine, id); err != nil {
			apierr.Call(w, err)
			return
		}
		apierr.WriteJSON(w, result)
	})
}

// Persist before acknowledging. If saving fails, the manager retains its read-only origin and the owner can retry.
func (s *Service) promotedAsideOrigin(ctx context.Context, machine, id string) error {
	b := &s.origins
	b.mu.Lock()
	if !s.originsLocked(ctx) {
		b.mu.Unlock()
		return errors.New("side question origin is unavailable")
	}
	previous := b.m[id]
	if previous == nil || (previous.Origin != OriginAside && previous.Origin != OriginUser) || (previous.MachineID != "" && !s.sameMachine(machine, previous.MachineID)) {
		b.mu.Unlock()
		return errors.New("that conversation is not a side question")
	}
	next := *previous
	next.Origin, next.Ref = OriginUser, ""
	b.m[id] = &next
	err := s.saveOriginsLocked(ctx)
	if err != nil {
		b.m[id] = previous
	}
	b.mu.Unlock()
	if err == nil {
		s.publish(ctx)
	}
	return err
}
