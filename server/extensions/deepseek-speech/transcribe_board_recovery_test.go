package deepseekspeech

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"pgregory.net/rapid"
)

func TestTranscriptionBoardRecoversAfterMidSessionTransientFailure(t *testing.T) {
	origASR := deepSeekASRURL
	origDelays := retryDelays
	origWin, origMost, origPause := replayWindow, replayWindowMost, replayPause
	t.Cleanup(func() {
		deepSeekASRURL = origASR
		retryDelays = origDelays
		replayWindow, replayWindowMost, replayPause = origWin, origMost, origPause
	})
	retryDelays = []time.Duration{0, 0, 0}
	replayWindow = 400 * time.Millisecond
	replayWindowMost = 600 * time.Millisecond
	replayPause = 200 * time.Millisecond

	for _, mode := range []string{wire.TranscriptionLive, wire.TranscriptionReplay} {
		t.Run(mode, func(t *testing.T) {
			var calls atomic.Int32
			// Live retries a transient chunk twice (1 initial + 1 retry);
			// replay without refs retries replayGapTries (3) times before warning.
			failEnd := int32(3)
			if mode == wire.TranscriptionReplay {
				failEnd = 4
			}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				n := calls.Add(1)
				if n >= 2 && n <= failEnd {
					w.WriteHeader(http.StatusServiceUnavailable)
					_, _ = w.Write([]byte(`overloaded`))
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{
					"request_id":  "req",
					"text":        "healthy speech",
					"duration_ms": 500,
				})
			}))
			defer srv.Close()
			deepSeekASRURL = srv.URL + "/v1/tools/asr"

			dataDir := t.TempDir()
			const key = "sk-deepseek-recover-key-012345"
			form := settingsForm{Advanced: advancedSettings{VADSilenceMS: 400, LiveWindowS: 10}}
			pl := newPlugin(form, key, "en", nil)
			pl.replaceClient(srv.Client())
			pl.board.load(dataDir, fingerprint(key, form))

			conn, closeWS := dialTestWS(t, pl)
			defer closeWS()

			sendFrame(t, conn, wire.TranscriptionFrame{Type: wire.TFStart, Mode: mode})
			if ready := readFrame(t, conn); ready.Type != wire.TFReady {
				t.Fatalf("first frame = %+v, want ready", ready)
			}

			emitChunk := func() {
				sendAudio(t, conn, makeTonePCM(500*time.Millisecond, 2500))
				sendAudio(t, conn, makeSilencePCM(500*time.Millisecond))
			}

			// Chunk 1 succeeds -> board becomes OK.
			emitChunk()
			for {
				f := readFrame(t, conn)
				if f.Type == wire.TFAck {
					break
				}
			}
			asr1, _ := pl.board.get()
			if asr1 == nil || !asr1.OK {
				t.Fatalf("after chunk 1: asr=%+v, want OK", asr1)
			}

			// Chunk 2 hits transient 503 on all retries -> warning + board becomes Failed.
			emitChunk()
			sawWarn := false
			for {
				f := readFrame(t, conn)
				if f.Type == wire.TFWarning {
					sawWarn = true
				}
				if f.Type == wire.TFAck {
					break
				}
			}
			if !sawWarn {
				t.Fatal("expected warning frame for transient mid-session failure")
			}
			asr2, _ := pl.board.get()
			if asr2 == nil || asr2.OK {
				t.Fatalf("after chunk 2 transient failure: asr=%+v, want Failed", asr2)
			}

			// Chunk 3 succeeds -> board MUST recover back to OK in memory and on disk.
			emitChunk()
			sendFrame(t, conn, wire.TranscriptionFrame{Type: wire.TFEnd})
			for {
				f := readFrame(t, conn)
				if f.Type == wire.TFDone {
					break
				}
			}

			asr3, _ := pl.board.get()
			if asr3 == nil || !asr3.OK {
				t.Fatalf("ASR board stayed failed after subsequent chunk succeeded: %+v", asr3)
			}
			var reloaded board
			reloaded.load(dataDir, fingerprint(key, form))
			diskASR, _ := reloaded.get()
			if diskASR == nil || !diskASR.OK {
				t.Fatalf("ASR board on disk stayed failed after recovery: %+v", diskASR)
			}
		})
	}
}

func TestRapidASRBoardRecoveryFSM(t *testing.T) {
	origASR := deepSeekASRURL
	origDelays := retryDelays
	t.Cleanup(func() {
		deepSeekASRURL = origASR
		retryDelays = origDelays
	})
	retryDelays = []time.Duration{0, 0, 0}

	var (
		totalCases    int
		totalWarnings int
		totalRecovers int
	)

	rapid.Check(t, func(rt *rapid.T) {
		// Always start with a success so live mode can experience mid-session transient failures.
		nRest := rapid.IntRange(2, 6).Draw(rt, "rest_chunks")
		outcomes := make([]bool, 1+nRest)
		outcomes[0] = true
		for i := 1; i < len(outcomes); i++ {
			outcomes[i] = rapid.Bool().Draw(rt, "chunk_ok")
		}

		var (
			mu       sync.Mutex
			chunkIdx int
			attempt  int
		)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			ok := true
			if chunkIdx < len(outcomes) {
				ok = outcomes[chunkIdx]
			}
			if ok {
				chunkIdx++
				attempt = 0
			} else {
				attempt++
				if attempt >= 2 { // live mode maxTries == 2
					chunkIdx++
					attempt = 0
				}
			}
			mu.Unlock()

			if !ok {
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte(`busy`))
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"request_id":  "req",
				"text":        "ok",
				"duration_ms": 500,
			})
		}))
		defer srv.Close()
		deepSeekASRURL = srv.URL + "/v1/tools/asr"

		form := settingsForm{Advanced: advancedSettings{VADSilenceMS: 400, LiveWindowS: 10}}
		const key = "sk-deepseek-rapid-asr-key"
		pl := newPlugin(form, key, "en", nil)
		pl.replaceClient(srv.Client())
		pl.board.load(t.TempDir(), fingerprint(key, form))

		conn, closeWS := dialTestWS(t, pl)
		defer closeWS()

		sendFrame(t, conn, wire.TranscriptionFrame{Type: wire.TFStart, Mode: wire.TranscriptionLive})
		if f := readFrame(t, conn); f.Type != wire.TFReady {
			rt.Fatalf("first frame = %+v, want ready", f)
		}

		consecFails := 0
		prevFailed := false
		for idx, wantOK := range outcomes {
			sendAudio(t, conn, makeTonePCM(500*time.Millisecond, 2500))
			sendAudio(t, conn, makeSilencePCM(500*time.Millisecond))

			if !wantOK {
				consecFails++
				if consecFails >= maxConsecFails {
					for {
						f := readFrame(t, conn)
						if f.Type == wire.TFError && f.Fatal {
							break
						}
					}
					asr, _ := pl.board.get()
					if asr == nil || asr.OK {
						rt.Fatalf("chunk %d fatal fail: asr=%+v, want failed", idx, asr)
					}
					totalCases++
					return
				}
				totalWarnings++
				prevFailed = true
			} else {
				if prevFailed {
					totalRecovers++
				}
				prevFailed = false
				consecFails = 0
			}

			for {
				f := readFrame(t, conn)
				if f.Type == wire.TFAck {
					break
				}
			}
			asr, _ := pl.board.get()
			if asr == nil || asr.OK != wantOK {
				rt.Fatalf("chunk %d (outcomes=%v): board asr=%+v, want ok=%v", idx, outcomes, asr, wantOK)
			}
		}

		sendFrame(t, conn, wire.TranscriptionFrame{Type: wire.TFEnd})
		for {
			f := readFrame(t, conn)
			if f.Type == wire.TFDone {
				break
			}
		}
		totalCases++
	})

	if totalCases == 0 || totalWarnings == 0 || totalRecovers == 0 {
		t.Fatalf("anti-vacuity: cases=%d warnings=%d recovers=%d, all must be > 0", totalCases, totalWarnings, totalRecovers)
	}
}
