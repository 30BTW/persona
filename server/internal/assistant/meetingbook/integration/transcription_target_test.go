package integration_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/coder/websocket"
	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/transcribejob"
)

// speechExtensions are the extensions of an assistant with one transcription contribution, example/text.
type speechExtensions struct {
	assistant.ExtensionTools
	install string
}

func (*speechExtensions) ConnectorTool(string) bool { return false }

func (*speechExtensions) TranscriptionInfo(context.Context, string) (extwire.TranscriptionInfo, error) {
	return extwire.TranscriptionInfo{Protocol: extwire.TranscriptionProtocol,
		Features: []string{extwire.TranscriptionLive, extwire.TranscriptionReplay}}, nil
}

func (*speechExtensions) TranscriptionDial(context.Context, string) (*websocket.Conn, func(), error) {
	return nil, nil, errors.New("not dialed here")
}

func (*speechExtensions) IsTranscriptionContribution(ref string) bool { return ref == "example/text" }

func (e *speechExtensions) TranscriptionInstall(string) string { return e.install }

func (*speechExtensions) TranscriptionChoiceChanged() {}

// The assistant loads its recording bridge while it is made, before the extensions are there (assistant.Main). The
// bridge an extension run is given still reaches the speech extension the owner chose, and the one that replaces it.
func TestRecordingBridgeReachesExtensionsAttachedLater(t *testing.T) {
	store := &platformtest.MemStore{}
	service := assistant.New(assistant.Options{Hub: &roomNode{calls: map[string][]map[string]any{}},
		Store: func() assistant.Store { return store }, Modules: []modapi.Module{}})
	bridge, ok := service.RecordingBridge().(interface {
		HostTranscriptionTarget(ctx context.Context) (ref, pinnedInstall string, err error)
	})
	if !ok {
		t.Fatal("the recording bridge names no transcription target")
	}
	choose := func() {
		t.Helper()
		w := httptest.NewRecorder()
		service.ServeHTTP(w, httptest.NewRequest(http.MethodPut, "/api/v1/assistant",
			strings.NewReader(`{"meeting_transcription_extension":"example/text"}`)))
		if w.Code != http.StatusOK {
			t.Fatalf("choose the speech extension: %d %s", w.Code, w.Body)
		}
	}
	for _, install := range []string{"first", "second"} {
		service.SetExtensions(&speechExtensions{install: install})
		choose()
		ref, pin, err := bridge.HostTranscriptionTarget(t.Context())
		if err != nil || ref != "example/text" || pin != install {
			t.Fatalf("target with installation %s = %q %q %v", install, ref, pin, err)
		}
	}
	// The owner's choice is pinned to an installation: without the extensions there is none to give.
	service.SetExtensions(nil)
	if _, _, err := bridge.HostTranscriptionTarget(t.Context()); err == nil || errors.Is(err, transcribejob.ErrNoTranscribers) {
		t.Fatalf("target without extensions: %v, want the choice refused", err)
	}
}
