package openaispeech

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/sdk/go/wire"
)

func runTranscribeSequence(t testing.TB, mode string, failPattern []bool) (*Plugin, []string) {
	t.Helper()

	origRetryDelays := retryDelays
	origReplayWindow := replayWindow
	origReplayWindowMost := replayWindowMost
	origReplayPause := replayPause
	retryDelays = []time.Duration{0}
	replayWindow = 400 * time.Millisecond
	replayWindowMost = 600 * time.Millisecond
	replayPause = 200 * time.Millisecond
	defer func() {
		retryDelays = origRetryDelays
		replayWindow = origReplayWindow
		replayWindowMost = origReplayWindowMost
		replayPause = origReplayPause
	}()

	// Each workChunk retries up to 2 times in live mode or replayGapTries in
	// replay mode without refs. Map each chunk index to fail/succeed across all
	// its attempts by advancing the chunk index once a chunk succeeds or exhausts
	// its per-chunk retry budget.
	maxTriesPerChunk := 2
	if mode == wire.TranscriptionReplay {
		maxTriesPerChunk = replayGapTries
	}
	var (
		mu       sync.Mutex
		chunkIdx int
		attempt  int
	)
	sttSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		idx := chunkIdx
		fail := idx < len(failPattern) && failPattern[idx]
		attempt++
		if !fail || attempt >= maxTriesPerChunk {
			chunkIdx++
			attempt = 0
		}
		mu.Unlock()
		if fail {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"error":{"message":"temporary upstream overload"}}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"text":     "hello",
			"duration": 0.5,
			"segments": []map[string]any{{"start": 0.0, "end": 0.5, "text": "hello"}},
		})
	}))
	defer sttSrv.Close()

	pl := newPlugin(settingsForm{
		STTURL:   sttSrv.URL + "/v1",
		STTModel: "whisper-1",
		Advanced: advancedSettings{VADSilenceMS: 300, LiveWindowS: 10},
	}, "", "en", nil)

	conn, closeWS := dialTestWS(t.(*testing.T), pl)
	defer closeWS()

	sendFrame(t.(*testing.T), conn, wire.TranscriptionFrame{Type: wire.TFStart, Mode: mode})
	if ready := readFrame(t.(*testing.T), conn); ready.Type != wire.TFReady {
		t.Fatalf("first frame = %+v, want ready", ready)
	}

	speech := makeTonePCM(400*time.Millisecond, 12000)
	pause := makeSilencePCM(400 * time.Millisecond)

	var frameTypes []string
	for range failPattern {
		sendAudio(t.(*testing.T), conn, speech)
		sendAudio(t.(*testing.T), conn, pause)
		for {
			f := readFrame(t.(*testing.T), conn)
			frameTypes = append(frameTypes, f.Type)
			if f.Type == wire.TFAck || f.Type == wire.TFError {
				break
			}
		}
	}
	sendFrame(t.(*testing.T), conn, wire.TranscriptionFrame{Type: wire.TFEnd})
	for {
		f := readFrame(t.(*testing.T), conn)
		frameTypes = append(frameTypes, f.Type)
		if f.Type == wire.TFDone || f.Type == wire.TFError {
			break
		}
	}
	return pl, frameTypes
}

// TestTranscriptionBoardRecoversAfterMidSessionTransientFailure verifies that
// after an initial successful chunk and a mid-session transient ASR failure, a
// subsequent successful chunk restores the ASR status board from failed back to
// OK in both live and replay modes.
func TestTranscriptionBoardRecoversAfterMidSessionTransientFailure(t *testing.T) {
	for _, mode := range []string{wire.TranscriptionLive, wire.TranscriptionReplay} {
		t.Run(mode, func(t *testing.T) {
			pl, _ := runTranscribeSequence(t, mode, []bool{false, true, false})
			asr, _ := pl.board.get()
			if asr == nil {
				t.Fatal("expected ASR board state to be recorded")
			}
			if !asr.OK {
				t.Fatalf("ASR board stayed failed after subsequent chunk succeeded: %+v", asr)
			}
		})
	}
}

// TestTranscriptionBoardStateFollowsLatestChunkProperty verifies across bounded
// randomized pass/fail sequences (staying below maxConsecFails) that the ASR
// status board reflects the outcome of the final chunk rather than staying
// permanently stuck on a mid-session transient error.
func TestTranscriptionBoardStateFollowsLatestChunkProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		replay := rapid.Bool().Draw(rt, "replay")
		n := rapid.IntRange(2, 6).Draw(rt, "chunks")
		pattern := make([]bool, n)
		// In live mode chunk 0 must succeed (otherwise failure on chunk 0 is fatal).
		pattern[0] = false
		consec := 0
		for i := 1; i < n; i++ {
			fail := rapid.Bool().Draw(rt, "fail")
			if fail && consec+1 >= maxConsecFails {
				fail = false
			}
			pattern[i] = fail
			if fail {
				consec++
			} else {
				consec = 0
			}
		}
		mode := wire.TranscriptionLive
		if replay {
			mode = wire.TranscriptionReplay
		}
		pl, _ := runTranscribeSequence(t, mode, pattern)
		asr, _ := pl.board.get()
		if asr == nil {
			rt.Fatalf("pattern %v (%s): missing ASR board state", pattern, mode)
		}
		wantOK := !pattern[len(pattern)-1]
		if asr.OK != wantOK {
			rt.Fatalf("pattern %v (%s): board OK=%v (kind=%q), want %v", pattern, mode, asr.OK, asr.Kind, wantOK)
		}
	})
}
