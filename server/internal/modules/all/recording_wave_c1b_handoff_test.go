//go:build !persona_without_recording && !persona_core_only

package all

import (
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/builtinext"
	"github.com/nwverse/persona/server/internal/moduleswitch"
	"github.com/nwverse/persona/server/internal/recordinghost"
)

// TestRecordingC5eHandoffSealedAndLegacyRollbackLinked pins the Wave C5e default-flip state (Tracking #36339): the
// bundled recording standard extension is enabled by default as the candidate writer, while market handoff remains
// sealed and the legacy recordinghost writer stays linked for an explicit same-directory rollback.
func TestRecordingC5eHandoffSealedAndLegacyRollbackLinked(t *testing.T) {
	set := moduleswitch.Set{} // zero set: every linked module on

	var desc builtinext.StandardExtension
	found := false
	for _, candidate := range builtinext.StandardExtensions(set) {
		if candidate.Subcommand == recordinghost.ModuleID {
			desc = candidate
			found = true
			break
		}
	}
	if !found {
		t.Fatal("recording standard extension is not registered in the full build")
	}
	if !desc.EnabledByDefault {
		t.Error("recording standard extension must be EnabledByDefault=true after the Wave C5e default flip")
	}
	if !desc.DisableBuiltinHandoff {
		t.Error("recording must keep DisableBuiltinHandoff=true so no market package can take the slot during rollback")
	}
	if desc.AutoHandoff {
		t.Error("recording must keep AutoHandoff=false")
	}

	// The old writer seam and module remain linked for explicit legacy mode. Candidate mode must not construct them.
	if !recordinghost.InBuild(set) {
		t.Fatal("recordinghost.InBuild is false: the legacy rollback writer seam is no longer provided")
	}
	ids := make([]string, 0, len(Builtin()))
	for _, m := range Builtin() {
		ids = append(ids, m.Info().ID)
	}
	if !slices.Contains(ids, recordinghost.ModuleID) {
		t.Fatalf("recording module missing from the linked built-in modules: %v", ids)
	}
}
