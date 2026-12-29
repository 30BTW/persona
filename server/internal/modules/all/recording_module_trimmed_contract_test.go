//go:build persona_without_recording || persona_core_only

package all

// Wave C1a compile-time contract for the trimmed builds. The recording module's composition-root registration
// (recording.go) is excluded by either tag, so the recordinghost port has no provider and Builtin() omits the module.
// These assertions run ONLY under -tags persona_without_recording or -tags persona_core_only; the matching full-build
// behavior is locked by the untagged and !persona_* suites. They pin that a build without the program has
// recording only from the official package.

import (
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/meetingbook"
)

// The recording module id must not be in the linked built-in list in either trimmed build.
func TestWaveC1aRecordingAbsentFromBuiltinUnderTrimTags(t *testing.T) {
	ids := make([]string, 0, len(Builtin()))
	for _, m := range Builtin() {
		ids = append(ids, m.Info().ID)
	}
	if slices.Contains(ids, "recording") {
		t.Fatalf("recording module linked under a trimmed build: %v", ids)
	}
}

// Left out of the build, recording is there only while the module is on and the official package is installed: a build
// without the program no longer means recording is off.
func TestRecordingC5dTrimmed(t *testing.T) {
	off := meetingbook.NewRecordingRuntime(false, meetingbook.RecordingCompiled(), nil)
	off.SetPackaged(true)
	if off.Enabled() || off.Ready() {
		t.Fatalf("the module is off: enabled=%v ready=%v", off.Enabled(), off.Ready())
	}
	on := meetingbook.NewRecordingRuntime(true, meetingbook.RecordingCompiled(), nil)
	if on.Enabled() || on.Capture() != nil {
		t.Fatalf("no package: enabled=%v capture=%v", on.Enabled(), on.Capture())
	}
	on.SetPackaged(true)
	if !on.Enabled() || on.Ready() {
		t.Fatalf("the package is installed: enabled=%v ready=%v", on.Enabled(), on.Ready())
	}
	on.SetPackaged(false)
	if on.Enabled() {
		t.Fatal("recording outlived its package")
	}
}

func TestWaveC1aRecordingHostSeamAbsentUnderTrimTags(t *testing.T) {
	if meetingbook.RecordingCompiled() {
		t.Fatal("meetingbook.RecordingCompiled is true in a trimmed build")
	}
}
