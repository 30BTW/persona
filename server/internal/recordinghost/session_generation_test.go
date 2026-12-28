package recordinghost

import (
	"testing"

	"github.com/nwverse/persona/server/internal/extension/host"
)

func TestRecordingC5dOldExitCannotRevokeNewRun(t *testing.T) {
	bridge := newSessionBridgeHarness(t).bridge
	spec := host.Spec{}
	bridge.bindRun(moduleID, &spec)
	observer, ok := spec.Observe.(*bridgeRunObserver)
	if !ok {
		t.Fatalf("observer = %T", spec.Observe)
	}

	// Generation 1 starts and then exits normally: its own current grant is revoked.
	_, firstToken := bridge.issue(moduleID)
	observer.RunGeneration(host.RunStart, "first run started", 1)
	observer.RunGeneration(host.RunExit, "first run exited", 1)
	if _, ok := bridge.authenticate("Bearer " + firstToken); ok {
		t.Fatal("the exiting run's grant remained valid")
	}

	// Generation 2 has already started and rotated the grant when the delayed generation-1 exit arrives. That old
	// callback must not revoke the new grant.
	_, secondToken := bridge.issue(moduleID)
	observer.RunGeneration(host.RunStart, "second run started", 2)
	observer.RunGeneration(host.RunExit, "late first-run exit", 1)
	if _, ok := bridge.authenticate("Bearer " + secondToken); !ok {
		t.Fatal("a late old exit revoked the new run's grant")
	}
	observer.RunGeneration(host.RunExit, "current run exited", 2)
	if _, ok := bridge.authenticate("Bearer " + secondToken); ok {
		t.Fatal("the actual current exit did not revoke its grant")
	}
}
