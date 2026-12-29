package recordinghost

import (
	"slices"
	"testing"
)

func TestSandboxSocketsOnlyStartedAuthorizedBridges(t *testing.T) {
	service := &Service{deps: config{ID: "recording"}}
	if got := service.SandboxSockets("recording"); len(got) != 0 {
		t.Fatalf("unstarted bridges exposed: %v", got)
	}

	consumers := newBridgeConsumers("recording")
	service.session = &sessionBridge{path: "session-bridge.sock", consumers: consumers}
	service.audio = &audioBridge{path: "audio-bridge.sock", consumers: consumers}
	service.transcription = &transcriptionBridge{path: "transcription-bridge.sock", consumers: consumers}

	want := []string{"session-bridge.sock", "audio-bridge.sock", "transcription-bridge.sock"}
	if got := service.SandboxSockets("recording"); !slices.Equal(got, want) {
		t.Fatalf("SandboxSockets = %v, want %v", got, want)
	}
	if got := service.SandboxSockets("other"); len(got) != 0 {
		t.Fatalf("unauthorized extension saw sockets: %v", got)
	}
}
