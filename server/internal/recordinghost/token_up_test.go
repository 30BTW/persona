package recordinghost

import (
	"testing"

	"github.com/nwverse/persona/server/internal/extension/host"
)

// TestOnUpAfterCredentialRevokedDoesNotPanic locks the startup race: the
// candidate run's credential can be revoked before the process reports up, so
// OnUp must observe the missing entry and skip activation rather than
// dereference a nil credential.
func TestOnUpAfterCredentialRevokedDoesNotPanic(t *testing.T) {
	var activated []string
	svc := New(moduleID, shortTempDir(t),
		WithCandidateSelected(func() bool { return true }),
		WithActivateRun(func(id, runID string) { activated = append(activated, id+"="+runID) }),
		WithLogf(t.Logf))

	var spec host.Spec
	svc.BindRun(moduleID, &spec)
	if spec.OnUp == nil {
		t.Fatal("candidate run has no OnUp hook")
	}

	// The credential is revoked (disable/stop) before the process reports up.
	svc.clearCredential(moduleID)

	spec.OnUp() // must not panic
	if len(activated) != 0 {
		t.Fatalf("activation after revocation = %v, want none", activated)
	}
}
