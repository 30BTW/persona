package extmgr

// Generic read-only facts about a running extension instance, used by a
// module-owned runtime to bind its per-run grants and routes. They name no
// module; any extension id is queried through the same path.

// InstanceGeneration is the current process generation (0 when it is not running).
func (h *Manager) InstanceGeneration(id string) uint64 {
	if h == nil || h.extensions == nil {
		return 0
	}
	hp := h.extensions.get(id)
	if hp == nil || hp.proc == nil {
		return 0
	}
	return hp.proc.Generation()
}

// InstanceStorageKey is the installed extension's durable storage key.
func (h *Manager) InstanceStorageKey(id string) string {
	if h == nil || h.extensions == nil {
		return id
	}
	h.extensions.mu.Lock()
	reg := h.extensions.reg
	h.extensions.mu.Unlock()
	if reg == nil {
		return id
	}
	if snap := reg.Snapshot(id); snap != nil {
		return snap.Record.StorageKey()
	}
	return id
}

// InstanceScopeGranted reports whether the live install grants a hub scope.
func (h *Manager) InstanceScopeGranted(id, scope string) bool {
	if h == nil || h.extensions == nil {
		return false
	}
	h.extensions.mu.Lock()
	reg := h.extensions.reg
	h.extensions.mu.Unlock()
	return reg != nil && reg.HubScopeGranted(id, scope)
}

// WriterSelectionActive reports the C5d candidate writer seal. It is the
// composition entry the module runtime uses for run environment; it moves
// into the recording package with the writer-switch work.
func (h *Manager) WriterSelectionActive() bool {
	return h.recordingCandidateSelected()
}

// ActivateWriterRun starts candidate activation for a live run.
func (h *Manager) ActivateWriterRun(id, runID string) {
	if h == nil || h.extensions == nil {
		return
	}
	if hp := h.extensions.get(id); hp != nil {
		h.activateRecordingRun(hp, runID)
	}
}
