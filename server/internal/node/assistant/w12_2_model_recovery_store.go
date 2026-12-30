package assistant

import "github.com/nwverse/persona/server/internal/proto"

// W122PutMarker stores r for id in the marker map, initializing a nil map.
// A nil r deletes the entry. The caller supplies the map and writes the
// returned map back to the node field.
func W122PutMarker(marks map[string]*proto.ModelRecovery, id string, r *proto.ModelRecovery) map[string]*proto.ModelRecovery {
	if r == nil {
		delete(marks, id)
		return marks
	}
	if marks == nil {
		marks = map[string]*proto.ModelRecovery{}
	}
	marks[id] = r
	return marks
}

// W122ProtectedState is the owner predicate for the main and leader/supervisor
// conversations.
func W122ProtectedState(found, main, followsSetting bool) bool {
	return found && (main || followsSetting)
}

// w122ReleaseDeps is the unlocked release wrapper.
type w122ReleaseDeps interface {
	W122Lock()
	W122Unlock()
	w122ReleaseLockedDeps
	W122Persist(id string)
	W122Notify()
}

// W122Release takes the node lock, drops all release bookkeeping for id and
// persists/notifies when a marker was dropped.
func W122Release(d w122ReleaseDeps, id, configured string) {
	d.W122Lock()
	had := W122ReleaseLocked(d, id, configured)
	d.W122Unlock()
	if had {
		d.W122Persist(id)
		d.W122Notify()
	}
}
