//go:build !persona_without_recording && !persona_without_openai_speech && !persona_without_task_workspace && !persona_core_only

package all

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/kb"
)

// A restart in the middle of a sentence keeps the words said until then: the extension finishes its live job while it
// still has the speech extension and the store, and the recorder's open connection does not hold it up.
func TestARestartKeepsAMeetingsLastWords(t *testing.T) {
	t.Parallel()
	h := newRecordingHub(t)
	h.speaking()
	if got := h.liveText(); got != "" {
		t.Fatalf("live text before the restart = %q, want none yet", got)
	}
	from := time.Now()
	h.ok("POST", "/api/v1/extensions/recording/-/restart", `{}`)
	if took := time.Since(from); took > 8*time.Second {
		t.Errorf("the restart took %v: it waited for the recorder", took)
	}
	if got := h.liveText(); got != "the last words" {
		t.Fatalf("live text after the restart = %q, want the last words", got)
	}
	h.eventually("the new run", func() bool {
		status, _ := h.call("GET", "/api/v1/recordings/"+hubMeeting+"/live?parts=lines&from=0", "")
		return status == http.StatusOK
	})
}

// Recording is activated once per start, over the extension's socket: every start has to find it listening.
func TestEveryStartOfTheExtensionActivatesRecording(t *testing.T) {
	t.Parallel()
	h := newRecordingHub(t)
	for i := range 10 {
		h.ok("POST", "/api/v1/extensions/recording/-/restart", `{}`)
		h.eventually(fmt.Sprintf("recording after restart %d", i+1), h.recordingReady)
	}
}

// Switched off, the extension stops at once, and with it what it may reach: it is not given time to finish.
func TestSwitchingRecordingOffDoesNotWait(t *testing.T) {
	t.Parallel()
	h := newRecordingHub(t)
	c := h.speaking()
	h.ok("PUT", "/api/v1/extensions/recording/-/enabled", `{"enabled":false}`)
	if got := h.liveText(); got != "" {
		t.Fatalf("live text after switching it off = %q: it was let finish", got)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	for {
		if _, _, err := c.Read(ctx); err != nil {
			break
		}
	}
	if ctx.Err() != nil {
		t.Fatal("the recorder is still connected")
	}

	// The audio is stored: the final transcript has the words the live text lost.
	h.ok("PUT", "/api/v1/extensions/recording/-/enabled", `{"enabled":true}`)
	h.eventually("the end of the meeting", func() bool {
		status, _ := h.call("PUT", "/api/v1/recordings/"+hubMeeting, fmt.Sprintf(`{"revision":2,"started_at":%q,"duration":2,"language":"en-US",
			"device":"phone","title":"Hub","bookmarks":[],"segments":[],"complete":true,"kind":"meeting","room":{"attendance":"off"},
			"private":false,"transcription":"hub","timeline":{"roles":[],"speaking":[]}}`, time.Now().UTC().Format(time.RFC3339)))
		return status == http.StatusOK
	})
	h.eventually("the final transcript", func() bool {
		raw, _ := os.ReadFile(filepath.Join(h.kb, kb.KindRecording, hubMeeting, "hub_segments.json"))
		return strings.Contains(string(raw), `"pass":"final"`) && strings.Contains(string(raw), "the last words")
	})
}
