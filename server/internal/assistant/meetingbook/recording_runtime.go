package meetingbook

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"

	"github.com/nwverse/persona/server/internal/builtinext"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

var ErrRecordingWriterUnavailable = errors.New("the recording writer is unavailable")

// Connections reads the open phone and Capture connections of one run of the recording program.
type Connections interface {
	ConnectionIDs(context.Context) (map[string]bool, error)
}

// CandidateRun is what the host asks of one run of the recording program.
type CandidateRun interface {
	Connections
	CandidateEnhancementTransport
	CandidateRoomToolTransport
}

// RecordingRuntime is the only process-wide answer to "is recording present, and which run of its program may write".
// One run may, once it was activated, and only until it ends.
type RecordingRuntime struct {
	mu sync.Mutex

	on            bool        // the module was on when the manager started
	compiled      bool        // this build has the built-in program
	packaged      atomic.Bool // the official package is installed and on (SetPackaged)
	ports         *Ports
	captureFacade *candidateCaptureFacade
	connections   Connections
	enhancement   CandidateEnhancementTransport
	roomTools     CandidateRoomToolTransport
	runID         string
	generation    uint64
	ready         bool

	// captureBarrier is set only by tests to pause after the identity check; it is nil in production.
	captureBarrier func()
}

// NewRecordingRuntime is the recording of a manager that started with the module on or off. compiled is
// RecordingCompiled in production.
func NewRecordingRuntime(on, compiled bool, ports *Ports) *RecordingRuntime {
	r := &RecordingRuntime{on: on, compiled: compiled, ports: ports}
	r.captureFacade = newCandidateCaptureFacade(r)
	return r
}

// RecordingCompiled reports whether this build has the built-in recording program.
func RecordingCompiled() bool {
	_, compiled := builtinext.LookupProgram("recording")
	return compiled
}

// recordingSupplied is the one rule for whether recording is present: the module is on, and the built-in program or the
// official package supplies it.
func recordingSupplied(on, compiled, packaged bool) bool { return on && (compiled || packaged) }

// Enabled reports whether recording is present now. A build without the built-in program learns it from SetPackaged,
// after the assistant started: ask when it is needed and never keep the answer.
func (r *RecordingRuntime) Enabled() bool {
	return r != nil && recordingSupplied(r.on, r.compiled, r.packaged.Load())
}

// ModuleOn reports whether the module was on when the manager started, whoever supplies it.
func (r *RecordingRuntime) ModuleOn() bool { return r != nil && r.on }

// Compiled reports whether the built-in program could supply recording.
func (r *RecordingRuntime) Compiled() bool { return r != nil && r.compiled }

// SetPackaged tells whether the recording slot holds the complete official package, switched on. Only the extension
// manager, which owns the slot, calls it.
func (r *RecordingRuntime) SetPackaged(packaged bool) {
	if r != nil {
		r.packaged.Store(packaged)
	}
}

func (r *RecordingRuntime) Ports() *Ports {
	if r == nil {
		return nil
	}
	return r.ports
}

// SetCandidateReady is called only by the generation-bound Manager coordinator after verification. Changing run id
// always revokes readiness first; a stale callback cannot mark the replacement ready.
func (r *RecordingRuntime) SetCandidateReady(runID string, generation uint64, ready bool) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if runID != r.runID || generation != r.generation || runID == "" {
		// A stale callback cannot rebind the runtime to its own identity. The coordinator installs a new identity
		// separately through BindCandidateRun after observing the new process generation.
		return
	}
	r.ready = ready
}

// BindCandidateRun makes run the current one, without opening admission, if it is live. live is asked under the lock that
// binds: an activation that comes late takes nothing from the run after it.
func (r *RecordingRuntime) BindCandidateRun(runID string, generation uint64, run CandidateRun, live func() bool) bool {
	if r == nil {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if !live() {
		return false
	}
	r.runID, r.generation, r.ready = runID, generation, false
	r.connections, r.enhancement, r.roomTools = run, run, run
	return true
}

func (r *RecordingRuntime) RunIdentity() (runID string, generation uint64) {
	if r == nil {
		return "", 0
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.runID, r.generation
}

// BindCandidateCapture attaches the bridge built for exactly the current run. A stale bridge is closed and rejected.
// The identity check and the exchange run in one critical section: the runtime lock is taken first, then the capture
// lock in the same order everywhere, and the retired bridge is closed only after both are released.
func (r *RecordingRuntime) BindCandidateCapture(runID string, generation uint64, bridge CaptureBridgePort) error {
	if r == nil || bridge == nil {
		return errors.New("candidate capture bridge is unavailable")
	}
	r.mu.Lock()
	facade := r.captureFacade
	facade.mu.Lock()
	match := r.runID == runID && runID != "" && r.generation == generation
	var retired *candidateCaptureBridge
	if match {
		if r.captureBarrier != nil {
			r.captureBarrier()
		}
		retired = facade.swapLocked(bridge)
	}
	facade.mu.Unlock()
	r.mu.Unlock()
	if !match {
		closeCaptureBridge(bridge)
		return errors.New("candidate capture run identity does not match the current generation")
	}
	if retired != nil {
		closeCaptureBridge(retired.port)
	}
	return nil
}

// ClearCandidateCapture detaches a matching exited run. A late old exit cannot clear the replacement's bridge: the
// identity check and the detach are one critical section with BindCandidateRun and BindCandidateCapture.
func (r *RecordingRuntime) ClearCandidateCapture(runID string, generation uint64) {
	if r == nil {
		return
	}
	r.mu.Lock()
	facade := r.captureFacade
	facade.mu.Lock()
	match := r.runID == runID && r.generation == generation
	var retired *candidateCaptureBridge
	if match {
		if r.captureBarrier != nil {
			r.captureBarrier()
		}
		retired = facade.clearLocked()
	}
	facade.mu.Unlock()
	r.mu.Unlock()
	if retired != nil {
		closeCaptureBridge(retired.port)
	}
}

// CloseCandidateCapture closes current and retired bridges at Manager shutdown, including residual feeds.
func (r *RecordingRuntime) CloseCandidateCapture() {
	if r != nil {
		r.captureFacade.closeAll()
	}
}

// RecordingConnectionIDs returns the current run's real open phone/Capture connection ids.
func (r *RecordingRuntime) RecordingConnectionIDs(ctx context.Context) (map[string]bool, error) {
	if r == nil {
		return nil, errors.New("recording runtime is unavailable")
	}
	r.mu.Lock()
	connections := r.connections
	r.mu.Unlock()
	if connections == nil {
		return nil, errors.New("active recording connection state is unavailable")
	}
	return connections.ConnectionIDs(ctx)
}

func (r *RecordingRuntime) Ready() bool {
	if !r.Enabled() {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.ready
}

// Enter admits one production write or stream and names the run it is admitted to. The check and the run are one critical
// section with BindCandidateRun and SetCandidateReady: a caller that uses the returned run cannot reach the one after it.
func (r *RecordingRuntime) Enter(ctx context.Context) (runID string, generation uint64, err error) {
	if !r.Enabled() {
		return "", 0, ErrRecordingWriterUnavailable
	}
	if err := ctx.Err(); err != nil {
		return "", 0, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.ready {
		return "", 0, ErrRecordingWriterUnavailable
	}
	return r.runID, r.generation, nil
}

// Capture is the recording program's capture as the host may use it, nil while recording is not there.
func (r *RecordingRuntime) Capture() recordingwire.Capture {
	if !r.Enabled() {
		return nil
	}
	return r.captureFacade
}
