package localops_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// Moved verbatim in behavior from the node root package: the cleanup RPC
// shell rejects a target outside its allowlist. Enter through the public
// manager RPC rather than the unexported handle.
func TestNodeHandleMachineStorageCleanupDispatch(t *testing.T) {
	h := newHarness(t)
	_, err := h.call(proto.MethodMachineStorageCleanup, map[string]any{"targets": []string{"/"}})
	if err == nil {
		t.Fatal("expected bad_request for non-allowlisted target via RPC")
	}
}
