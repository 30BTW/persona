package extmgr

import (
	"net/http"

	"github.com/nwverse/persona/server/internal/extension/host"
)

// RuntimeSeams is the private local runtime a module's host package contributes
// (per-run sockets, credentials and revocation). The manager calls it at the
// same process timings for every extension id; the implementation decides
// whether it serves that id. The manager itself never names the module.
//
// RevokeRun is generation-aware: a nonzero generation revokes only that run,
// so a late stop of an old process cannot erase a newer run's credential.
// Generation 0 revokes every run of the id.
//
// Start returns the writer-lease admission gate for a migratable audio socket,
// when the module provides one. ChoiceChanged ends live transcription jobs when
// the chosen contribution changes.
type RuntimeSeams interface {
	Start() (audioAdmission func() (func(), bool))
	Close()
	BindRun(id string, spec *host.Spec)
	// SandboxSockets returns the exact started bridge socket files the id may connect to.
	SandboxSockets(id string) []string
	RevokeRun(id string, generation uint64)
	RunCredential(id string, generation uint64) (runID, token string, ok bool)
	ChoiceChanged()
	// ServeExtension is the one entry of every request, plain or WebSocket,
	// that the manager routed to extension id. It runs admit before any work
	// of its own but the per-item upload lock, and calls next to continue the
	// generic proxy.
	ServeExtension(w http.ResponseWriter, r *http.Request, id string, caller host.Caller, admit host.Admission, next func(*http.Request))
}

// TranscriptionChoiceChanged is the external entry the assistant's
// exttranscribe capability calls; the module-owned runtime ends its jobs.
func (h *Manager) TranscriptionChoiceChanged() {
	if h != nil && h.opts.Runtime != nil {
		h.opts.Runtime.ChoiceChanged()
	}
}

func (h *Manager) sandboxSockets(id string) []string {
	if h == nil || h.opts.Runtime == nil {
		return nil
	}
	return h.opts.Runtime.SandboxSockets(id)
}
