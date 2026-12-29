package extmgr

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/meetingbook"
	"github.com/nwverse/persona/server/internal/extension/host"
)

func TestRecordingC5dCandidateSelectionKeepsLegacySeal(t *testing.T) {
	if recordingRuntimeEnabled(recordingExtensionID, true) {
		t.Fatal("legacy selection must keep the candidate sealed")
	}
	if !recordingRuntimeEnabledFor(recordingExtensionID, true, true) {
		t.Fatal("explicit candidate selection must allow the stored enabled row")
	}
	if recordingRuntimeEnabledFor(recordingExtensionID, false, true) {
		t.Fatal("candidate selection must not override an owner-disabled extension")
	}
	if !recordingRuntimeEnabledFor("mail", true, false) {
		t.Fatal("the recording seal changed another extension")
	}
}

func TestRecordingC5dCandidateOfflineNoFallback(t *testing.T) {
	runtime := meetingbook.NewRecordingRuntime(true, meetingbook.WriterCandidate, nil)
	h := &Manager{opts: Options{RecordingRuntime: runtime}}
	if run, ok := h.recordingRequestRun(nil); ok || run.runID != "" {
		t.Fatalf("offline candidate admitted run %+v", run)
	}
	nativeCalled := false
	next := http.HandlerFunc(func(http.ResponseWriter, *http.Request) { nativeCalled = true })
	handler := h.extensionAPIs(next, http.NewServeMux())
	req := httptest.NewRequest(http.MethodPut, "/api/v1/recordings/11111111-1111-4111-8111-111111111111", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable || nativeCalled {
		t.Fatalf("offline candidate: status=%d nativeCalled=%t, want 503 and no native fallback", rec.Code, nativeCalled)
	}
}

// The process ends after it was checked and before it is watched: there is no run to bind, and recording closes again.
func TestRecordingClosesWhenTheRunEndedBeforeItWasWatched(t *testing.T) {
	runtime := meetingbook.NewRecordingRuntime(true, meetingbook.WriterCandidate, nil)
	runtime.BindCandidateRun("run", 1)
	runtime.SetCandidateReady("run", 1, true)
	if !runtime.Ready() {
		t.Fatal("recording did not open")
	}
	told, transcription := 0, 0
	h := &Manager{opts: Options{RecordingRuntime: runtime, ModuleAliasesChanged: func() { told++ },
		TranscriptionChanged: func() { transcription++ }}} // a meeting can be transcribed only while recording runs
	h.closeRecordingWithRun(new(host.Proc), runtime, "run", 1) // a process without a run
	if runtime.Ready() || told != 1 || transcription != 1 {
		t.Fatalf("recording open %v with no process behind it, told %d and %d times", runtime.Ready(), told, transcription)
	}
}

func TestRecordingC5dTrialCLIRequiresExplicitManagerAndRecording(t *testing.T) {
	if _, err := checkExtensionArgs([]string{"drain", "--recording-writer", "candidate", "--id", "recording", "--manager", "m1"}); err != nil {
		t.Fatalf("valid trial arguments: %v", err)
	}
	if _, err := checkExtensionArgs([]string{"drain", "--recording-writer", "candidate", "--id", "recording"}); err == nil {
		t.Fatal("trial without an explicit Manager was accepted")
	}
	if _, err := checkExtensionArgs([]string{"drain", "--recording-writer", "candidate", "--id", "mail", "--manager", "m1"}); err == nil {
		t.Fatal("trial for a non-recording extension was accepted")
	}
}
