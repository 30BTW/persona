package extmgr

import (
	"errors"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/meetingbook"
	"github.com/nwverse/persona/server/internal/builtinext"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/moduleswitch"
)

// TestWaveC1bRecordingHandoffSealed drives the real standard-builtin registration
// path (Manager.addStandardBuiltin) for the recording descriptor registered by
// the composition root (linked by modules_link_test.go). After the Wave C5e default flip the descriptor is enabled,
// but a Manager with no candidate selection (the explicit legacy state) still keeps the runtime seal. Market handoff
// remains disabled in either mode. The modules/all test pins the descriptor flags and the retained legacy rollback
// seam; this test pins the resulting registry policy.
func TestWaveC1bRecordingHandoffSealed(t *testing.T) {
	standards := builtinext.StandardExtensions(moduleswitch.Set{})
	index := slices.IndexFunc(standards, func(desc builtinext.StandardExtension) bool {
		return desc.Subcommand == "recording"
	})
	if index < 0 {
		// Trimmed builds exclude internal/modules/all/recording.go; the trimmed
		// contract suite in internal/modules/all covers that absence.
		t.Skip("recording standard built-in absent from this build")
	}
	desc := standards[index]
	if !desc.EnabledByDefault {
		t.Fatal("recording must be enabled by default after the Wave C5e flip")
	}
	if !desc.DisableBuiltinHandoff || desc.AutoHandoff {
		t.Fatalf("recording handoff flags changed: DisableBuiltinHandoff=%v AutoHandoff=%v",
			desc.DisableBuiltinHandoff, desc.AutoHandoff)
	}

	manager := newTestManagerWithModules(t, moduleswitch.Set{})
	registry := extension.NewRegistry(t.TempDir(), nil, nil, 0)
	if err := manager.addStandardBuiltin(registry, desc); err != nil {
		t.Fatalf("addStandardBuiltin(recording): %v", err)
	}

	installed := registry.Get("recording")
	if installed == nil {
		t.Fatal("recording built-in was not registered")
	}
	if installed.Record.Enabled {
		t.Fatal("legacy selection must keep the recording candidate sealed even though its compiled default is on")
	}
	if err := registry.CheckEnable(t.Context(), recordingExtensionID, true); !errors.Is(err, errRecordingCandidateOff) {
		t.Fatalf("enabling the candidate = %v, want the legacy-selection hard-off reason", err)
	}
	if registry.CanHandoffBuiltin("recording") {
		t.Error("CanHandoffBuiltin(recording) must be false while the legacy rollback writer is linked")
	}
	if registry.AutoBuiltinHandoffOptedIn("recording") {
		t.Error("AutoBuiltinHandoffOptedIn(recording) must be false")
	}
}

func TestRecordingC5eCandidateSelectionKeepsBuiltinEnabled(t *testing.T) {
	standards := builtinext.StandardExtensions(moduleswitch.Set{})
	index := slices.IndexFunc(standards, func(desc builtinext.StandardExtension) bool {
		return desc.Subcommand == "recording"
	})
	if index < 0 {
		t.Skip("recording standard built-in absent from this build")
	}
	manager := newTestManagerWithModules(t, moduleswitch.Set{})
	manager.opts.RecordingRuntime = meetingbook.NewRecordingRuntime(true, meetingbook.WriterCandidate, nil)
	registry := extension.NewRegistry(t.TempDir(), nil, nil, 0)
	if err := manager.addStandardBuiltin(registry, standards[index]); err != nil {
		t.Fatalf("addStandardBuiltin(recording): %v", err)
	}
	installed := registry.Get("recording")
	if installed == nil || !installed.Record.Enabled {
		t.Fatalf("candidate selection left the default built-in disabled: %+v", installed)
	}
	if !recordingRuntimeEnabled("mail", true) || recordingRuntimeEnabled("mail", false) {
		t.Fatal("the recording-only seal changed another extension's enabled state")
	}
}
