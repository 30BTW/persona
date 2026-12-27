package provenance

import (
	"context"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/memorycontrols/purge"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/wireids"
)

var memoryPurgeName = lazyre.New(`^[A-Za-z0-9][A-Za-z0-9._-]{0,100}\.md$`)

type eraseHistoryStore interface {
	EraseArtifactHistory(context.Context, assistantwire.ProvenanceArtifactID) error
}

func (s *Service) forgetArtifact(ctx context.Context, id assistantwire.PurgeID, a assistantwire.PurgeArtifact) (assistantwire.PurgeIntent, error) {
	st := memorypurge.StoreOf(s.host.Store())
	intent, err := memorypurge.Accept(ctx, st, id, assistantwire.PurgeSelector{Artifact: &a}, nil)
	if err != nil || intent.ArtifactDone {
		return intent, err
	}
	result, err := s.resumeArtifactPurge(ctx, st, intent)
	if err != nil {
		_ = memorypurge.Failed(ctx, st, intent.Tombstone)
	}
	return result, err
}

// resumeArtifactPurge erases the recoverable DB snapshots even if the
// target node is offline. The local step settles only after the exact
// node scope and receipt have been read back.
func (s *Service) resumeArtifactPurge(ctx context.Context, st memorypurge.Store, i assistantwire.PurgeIntent) (assistantwire.PurgeIntent, error) {
	t := i.Tombstone
	a := t.Selector.Artifact
	if a == nil || i.ArtifactDone {
		return i, nil
	}
	eraser, ok := s.store().(eraseHistoryStore)
	if !ok {
		return i, ErrUnavailable
	}
	if err := eraser.EraseArtifactHistory(ctx, a.ID); err != nil {
		return i, err
	}
	space := spaceForScope(a.Scope)
	machine, cwd, err := s.host.ResolveMemoryTarget(ctx, a.Machine, space)
	if err != nil {
		return i, err
	}
	if machine != a.Machine || assistantwire.MachineArtifactScope(wireids.MachineID(machine), cwd, space) != a.Scope {
		return i, ErrConflict
	}
	op := map[string]any{
		"op": "delete", "name": a.Name, "space": space, "machine_id": machine,
		"purge_id": t.ID, "policy_epoch": t.Epoch,
	}
	var receipt struct {
		Verified bool                      `json:"verified"`
		ID       assistantwire.PurgeID     `json:"purge_id"`
		Epoch    assistantwire.PolicyEpoch `json:"policy_epoch"`
	}
	if err := s.host.MemoryOp(ctx, op, &receipt); err != nil {
		return i, err
	}
	if !receipt.Verified || receipt.ID != t.ID || receipt.Epoch != t.Epoch {
		// A legacy node still deletes its live copy through the old
		// operation, but cannot attest that recoverable copies are gone.
		return i, nil
	}
	var readback struct {
		Files []struct {
			Name string `json:"name"`
		} `json:"files"`
	}
	if err := s.host.MemoryOp(context.WithValue(ctx, purgeReadbackKey{}, true), map[string]any{
		"op": "list", "names": []string{a.Name}, "space": space, "machine_id": machine,
	}, &readback); err != nil {
		return i, err
	}
	for _, f := range readback.Files {
		if f.Name == a.Name {
			return i, memorypurge.ErrReadback
		}
	}
	return memorypurge.ArtifactDone(ctx, st, t)
}

type purgeReadbackKey struct{}

// RunPurges is owned by the assistant's run context, independently of
// whether memory dreaming is enabled.
func (s *Service) RunPurges(ctx context.Context) {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		st := memorypurge.StoreOf(s.host.Store())
		if st != nil && !s.host.Hello(ctx).Assistant.Standby {
			if l, err := memorypurge.Load(ctx, st); err == nil {
				for _, i := range l.Intents {
					if a := i.Tombstone.Selector.Artifact; a != nil && !i.ArtifactDone {
						round, cancel := context.WithTimeout(ctx, time.Minute)
						unlock := s.lockArtifact(a.ID)
						// A concurrent explicit delete may have finished.
						if fresh, err := memorypurge.Load(round, st); err == nil {
							_, err = s.resumeArtifactPurge(round, st, fresh.Intents[i.Tombstone.ID])
							if err != nil {
								_ = memorypurge.Failed(round, st, i.Tombstone)
							}
						}
						unlock()
						cancel()
					}
				}
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func checkArtifactFence(ctx context.Context, raw any, id assistantwire.ProvenanceArtifactID, autonomous bool) error {
	if err := memorypurge.CheckWork(ctx); err != nil {
		return err
	}
	st := memorypurge.StoreOf(raw)
	if st == nil {
		return nil
	}
	l, err := memorypurge.Load(ctx, st)
	if err != nil {
		return err
	}
	if memorypurge.ArtifactPending(l, id) || autonomous && memorypurge.ArtifactRevoked(l, id) {
		return errors.Join(ErrConflict, memorypurge.ErrRevoked)
	}
	return nil
}
