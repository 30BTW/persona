package deepseekspeech

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
	"pgregory.net/rapid"
)

func TestSpeakFencesStatusBoardByGeneration(t *testing.T) {
	origTTS := deepSeekTTSURL
	t.Cleanup(func() { deepSeekTTSURL = origTTS })

	const (
		oldKey = "sk-deepseek-old-key-0123456789"
		newKey = "sk-deepseek-new-key-9876543210"
	)

	entered := make(chan struct{})
	release := make(chan struct{})
	var enterOnce sync.Once

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "Bearer "+oldKey {
			enterOnce.Do(func() { close(entered) })
			<-release
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"message":"invalid api key"}}`))
			return
		}
		w.Header().Set("Content-Type", "audio/pcm")
		_, _ = w.Write([]byte{1, 2, 3, 4})
	}))
	defer srv.Close()
	deepSeekTTSURL = srv.URL + "/v1/tools/tts"

	dataDir := t.TempDir()
	form := settingsForm{Voice: voiceStella}
	pl := newPlugin(form, oldKey, "en", nil)
	pl.replaceClient(srv.Client())
	pl.board.load(dataDir, fingerprint(oldKey, form))

	done := make(chan int, 1)
	go func() {
		req := httptest.NewRequest(http.MethodPost, "/speech/deepseek/speak", strings.NewReader(`{"text":"hello"}`))
		rec := httptest.NewRecorder()
		pl.Handler().ServeHTTP(rec, req)
		done <- rec.Code
	}()

	<-entered

	// Rotate to the new key while the old speak call is still in flight.
	pl.configure(form, newKey, "en", nil)
	pl.board.load(dataDir, fingerprint(newKey, form))
	if res := pl.checkSettings(t.Context(), form, newKey, srv.Client()); !res.Ok {
		t.Fatalf("new key checkSettings failed: %+v", res)
	}

	close(release)
	if code := <-done; code != http.StatusBadGateway && code != http.StatusUnauthorized && code != http.StatusServiceUnavailable && code != http.StatusForbidden {
		t.Fatalf("unexpected old speak status code: %d", code)
	}

	_, tts := pl.board.get()
	if tts == nil || !tts.OK {
		t.Fatalf("stale speak failure clobbered new generation board in memory: %+v", tts)
	}
	var reloaded board
	reloaded.load(dataDir, fingerprint(newKey, form))
	_, diskTTS := reloaded.get()
	if diskTTS == nil || !diskTTS.OK {
		t.Fatalf("stale speak failure clobbered new generation status.json: %+v", diskTTS)
	}
}

func TestTranscriptionFencesStatusBoardByGeneration(t *testing.T) {
	origASR := deepSeekASRURL
	origRetries := retryDelays
	t.Cleanup(func() {
		deepSeekASRURL = origASR
		retryDelays = origRetries
	})
	retryDelays = []time.Duration{0}

	const (
		oldKey = "sk-deepseek-old-asr-0123456789"
		newKey = "sk-deepseek-new-asr-9876543210"
	)

	entered := make(chan struct{})
	release := make(chan struct{})
	var enterOnce sync.Once

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "Bearer "+oldKey {
			enterOnce.Do(func() { close(entered) })
			<-release
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"message":"invalid api key"}}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"request_id":  "req-new",
			"text":        "ok",
			"duration_ms": 500,
		})
	}))
	defer srv.Close()
	deepSeekASRURL = srv.URL + "/v1/tools/asr"

	dataDir := t.TempDir()
	form := settingsForm{Advanced: advancedSettings{VADSilenceMS: 400, LiveWindowS: 10}}
	pl := newPlugin(form, oldKey, "en", nil)
	pl.replaceClient(srv.Client())
	pl.board.load(dataDir, fingerprint(oldKey, form))

	conn, closeWS := dialTestWS(t, pl)
	defer closeWS()

	sendFrame(t, conn, wire.TranscriptionFrame{Type: wire.TFStart, Mode: wire.TranscriptionLive})
	if ready := readFrame(t, conn); ready.Type != wire.TFReady {
		t.Fatalf("first frame = %+v, want ready", ready)
	}
	sendAudio(t, conn, makeTonePCM(500*time.Millisecond, 2500))
	sendAudio(t, conn, makeSilencePCM(500*time.Millisecond))

	<-entered

	// Rotate to the new key and record a healthy ASR state while the old ASR request is blocked.
	newPrint := fingerprint(newKey, form)
	pl.configure(form, newKey, "en", nil)
	pl.board.load(dataDir, newPrint)
	pl.board.put(newPrint, serviceASR, &serviceState{OK: true, Source: sourceUse})

	close(release)

	errFrame := readFrame(t, conn)
	if errFrame.Type != wire.TFError || !errFrame.Fatal {
		t.Fatalf("expected fatal error frame for rejected old key, got %+v", errFrame)
	}

	asr, _ := pl.board.get()
	if asr == nil || !asr.OK {
		t.Fatalf("stale transcription failure clobbered new generation board in memory: %+v", asr)
	}
	var reloaded board
	reloaded.load(dataDir, newPrint)
	diskASR, _ := reloaded.get()
	if diskASR == nil || !diskASR.OK {
		t.Fatalf("stale transcription failure clobbered new generation status.json: %+v", diskASR)
	}
}

func TestStatusActionFencesGenerationAndHandlesCancellation(t *testing.T) {
	origTTS := deepSeekTTSURL
	origInterval := testInterval
	t.Cleanup(func() {
		deepSeekTTSURL = origTTS
		testInterval = origInterval
	})
	testInterval = time.Hour

	t.Run("stale statusAction probe does not overwrite rotated generation", func(t *testing.T) {
		const (
			oldKey = "sk-deepseek-old-ui-0123456789"
			newKey = "sk-deepseek-new-ui-9876543210"
		)
		entered := make(chan struct{})
		release := make(chan struct{})
		var enterOnce sync.Once

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") == "Bearer "+oldKey {
				enterOnce.Do(func() { close(entered) })
				<-release
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"error":{"message":"invalid api key"}}`))
				return
			}
			w.Header().Set("Content-Type", "audio/pcm")
			_, _ = w.Write([]byte{1, 2, 3, 4})
		}))
		defer srv.Close()
		deepSeekTTSURL = srv.URL + "/v1/tools/tts"

		dataDir := t.TempDir()
		form := settingsForm{Voice: voiceStella}
		pl := newPlugin(form, oldKey, "en", nil)
		pl.replaceClient(srv.Client())
		pl.board.load(dataDir, fingerprint(oldKey, form))

		done := make(chan error, 1)
		go func() {
			_, err := pl.statusAction(t.Context(), &ext.UIRequest{Locale: "en", Action: "test"})
			done <- err
		}()

		<-entered

		newPrint := fingerprint(newKey, form)
		pl.configure(form, newKey, "en", nil)
		pl.board.load(dataDir, newPrint)
		pl.board.put(newPrint, serviceTTS, &serviceState{OK: true, Source: sourceTest})

		close(release)
		if err := <-done; err != nil {
			t.Fatalf("statusAction returned unexpected error: %v", err)
		}

		_, tts := pl.board.get()
		if tts == nil || !tts.OK {
			t.Fatalf("stale statusAction clobbered rotated generation board: %+v", tts)
		}
		var reloaded board
		reloaded.load(dataDir, newPrint)
		_, diskTTS := reloaded.get()
		if diskTTS == nil || !diskTTS.OK {
			t.Fatalf("stale statusAction clobbered rotated status.json: %+v", diskTTS)
		}
	})

	t.Run("canceled statusAction and checkSettings do not poison board or consume cooldown", func(t *testing.T) {
		const key = "sk-deepseek-cancel-key-012345"
		entered := make(chan struct{})
		stopSrv := make(chan struct{})
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if calls.Add(1) == 1 {
				close(entered)
				select {
				case <-r.Context().Done():
				case <-stopSrv:
				}
				return
			}
			w.Header().Set("Content-Type", "audio/pcm")
			_, _ = w.Write([]byte{1, 2, 3, 4})
		}))
		defer func() {
			close(stopSrv)
			srv.Close()
		}()
		deepSeekTTSURL = srv.URL + "/v1/tools/tts"

		dataDir := t.TempDir()
		form := settingsForm{Voice: voiceStella}
		pl := newPlugin(form, key, "en", nil)
		pl.replaceClient(srv.Client())
		pl.board.load(dataDir, fingerprint(key, form))
		pl.board.put(fingerprint(key, form), serviceTTS, &serviceState{OK: true, Source: sourceTest})

		ctx, cancel := context.WithCancel(t.Context())
		errCh := make(chan error, 1)
		go func() {
			_, err := pl.statusAction(ctx, &ext.UIRequest{Locale: "en", Action: "test"})
			errCh <- err
		}()
		<-entered
		cancel()
		if err := <-errCh; !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled statusAction error = %v, want context.Canceled", err)
		}

		_, tts := pl.board.get()
		if tts == nil || !tts.OK {
			t.Fatalf("canceled statusAction overwrote healthy board state: %+v", tts)
		}

		// Cooldown must have been rolled back so an immediate retry runs a real probe.
		act, err := pl.statusAction(t.Context(), &ext.UIRequest{Locale: "en", Action: "test"})
		if err != nil {
			t.Fatalf("follow-up statusAction failed: %v", err)
		}
		if pl.tests.Load() != 1 || act.Toast != message("en", "toast_ok") {
			t.Fatalf("canceled statusAction consumed test cooldown: tests=%d toast=%q", pl.tests.Load(), act.Toast)
		}

		// Canceled checkSettings against the active generation must not record a failure either.
		entered2 := make(chan struct{})
		stopSrv2 := make(chan struct{})
		srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			close(entered2)
			select {
			case <-r.Context().Done():
			case <-stopSrv2:
			}
		}))
		defer func() {
			close(stopSrv2)
			srv2.Close()
		}()
		deepSeekTTSURL = srv2.URL + "/v1/tools/tts"

		pl2 := newPlugin(form, key, "en", nil)
		pl2.board.load(t.TempDir(), fingerprint(key, form))
		ctx2, cancel2 := context.WithCancel(t.Context())
		done2 := make(chan wire.SettingsCheckResult, 1)
		go func() {
			done2 <- pl2.checkSettings(ctx2, form, key, srv2.Client())
		}()
		<-entered2
		cancel2()
		<-done2
		if _, tts2 := pl2.board.get(); tts2 != nil {
			t.Fatalf("canceled checkSettings recorded stale failure: %+v", tts2)
		}
	})
}

func TestBoardSaveRefusesExistingSymlinkAtTarget(t *testing.T) {
	dir := t.TempDir()
	victim := filepath.Join(dir, "victim.json")
	if err := os.WriteFile(victim, []byte("KEEP"), 0o600); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(dir, statusFile)
	if err := os.Symlink(victim, target); err != nil {
		t.Fatal(err)
	}

	b := &board{path: target, print: "fp"}
	b.save("fp", map[string]*serviceState{serviceTTS: {OK: true, Source: sourceTest}})

	fi, err := os.Lstat(target)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("board.save replaced existing symlink at %s", target)
	}
	got, err := os.ReadFile(victim)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "KEEP" {
		t.Fatalf("victim modified: %q", got)
	}
}

func TestRapidBoardGenerationFencingInvariants(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		dir := t.TempDir()
		var b board
		generations := []string{"gen-a", "gen-b", "gen-c"}
		active := rapid.SampledFrom(generations).Draw(rt, "init_gen")
		b.load(dir, active)

		type modelState struct {
			asrOK *bool
			ttsOK *bool
		}
		diskPrint := ""
		var diskState modelState
		memModel := modelState{}
		hasDir := true

		steps := rapid.IntRange(5, 25).Draw(rt, "steps")
		for i := 0; i < steps; i++ {
			op := rapid.IntRange(0, 3).Draw(rt, "op")
			switch op {
			case 0: // recordIfCurrent from any generation (current or stale)
				gen := rapid.SampledFrom(generations).Draw(rt, "gen")
				svc := rapid.SampledFrom([]string{serviceASR, serviceTTS}).Draw(rt, "svc")
				ok := rapid.Bool().Draw(rt, "ok")
				var err error
				if !ok {
					err = &failure{service: svc, kind: failForbidden}
				}
				b.recordIfCurrent(gen, svc, err, 10*time.Millisecond, sourceUse)
				if gen == active {
					v := ok
					if svc == serviceASR {
						memModel.asrOK = &v
					} else {
						memModel.ttsOK = &v
					}
					if hasDir {
						diskPrint = active
						diskState = memModel
					}
				}
			case 1: // rotate generation via load
				next := rapid.SampledFrom(generations).Draw(rt, "next_gen")
				active = next
				hasDir = true
				b.load(dir, active)
				if diskPrint == active {
					memModel = diskState
				} else {
					memModel = modelState{}
				}
				asr, tts := b.get()
				assertServiceOK(rt, "load asr", asr, memModel.asrOK)
				assertServiceOK(rt, "load tts", tts, memModel.ttsOK)
			case 2: // failed init clears board
				active = ""
				hasDir = false
				b.load("", "")
				memModel = modelState{}
			case 3: // verify current in-memory state matches oracle
				asr, tts := b.get()
				assertServiceOK(rt, "get asr", asr, memModel.asrOK)
				assertServiceOK(rt, "get tts", tts, memModel.ttsOK)
			}
		}

		// Final consistency check between memory and on-disk reload.
		asr, tts := b.get()
		assertServiceOK(rt, "final asr", asr, memModel.asrOK)
		assertServiceOK(rt, "final tts", tts, memModel.ttsOK)
		if diskPrint != "" {
			var reloaded board
			reloaded.load(dir, diskPrint)
			rASR, rTTS := reloaded.get()
			assertServiceOK(rt, "disk asr", rASR, diskState.asrOK)
			assertServiceOK(rt, "disk tts", rTTS, diskState.ttsOK)
		}
	})
}

func assertServiceOK(rt *rapid.T, label string, got *serviceState, want *bool) {
	if want == nil {
		if got != nil {
			rt.Fatalf("%s: got %+v, want nil", label, got)
		}
		return
	}
	if got == nil || got.OK != *want {
		rt.Fatalf("%s: got %+v, want ok=%v", label, got, *want)
	}
}

func TestCheckSettingsFencesStaleCandidateAndParentDeadline(t *testing.T) {
	origTTS := deepSeekTTSURL
	origCheckMost := checkMost
	origInterval := testInterval
	t.Cleanup(func() {
		deepSeekTTSURL = origTTS
		checkMost = origCheckMost
		testInterval = origInterval
	})

	t.Run("stale candidate checkSettings does not clobber rotated generation on disk", func(t *testing.T) {
		const (
			initKey      = "sk-deepseek-gen1-key-0123456789"
			candidateKey = "sk-deepseek-cand-key-0123456789"
			rotatedKey   = "sk-deepseek-gen2-key-0123456789"
		)
		entered := make(chan struct{})
		release := make(chan struct{})
		var enterOnce sync.Once

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") == "Bearer "+candidateKey {
				enterOnce.Do(func() { close(entered) })
				<-release
			}
			w.Header().Set("Content-Type", "audio/pcm")
			_, _ = w.Write([]byte{1, 2, 3, 4})
		}))
		defer srv.Close()
		deepSeekTTSURL = srv.URL + "/v1/tools/tts"

		dataDir := t.TempDir()
		form := settingsForm{Voice: voiceStella}
		pl := newPlugin(form, initKey, "en", nil)
		pl.replaceClient(srv.Client())
		pl.board.load(dataDir, fingerprint(initKey, form))

		done := make(chan wire.SettingsCheckResult, 1)
		go func() {
			done <- pl.checkSettings(t.Context(), form, candidateKey, srv.Client())
		}()
		<-entered

		// Rotate to rotatedKey and persist a healthy TTS status while candidateKey check is in flight.
		rotPrint := fingerprint(rotatedKey, form)
		pl.configure(form, rotatedKey, "en", nil)
		pl.board.load(dataDir, rotPrint)
		pl.board.put(rotPrint, serviceTTS, &serviceState{OK: true, Source: sourceTest})

		close(release)
		res := <-done
		if !res.Ok {
			t.Fatalf("candidate checkSettings failed unexpectedly: %+v", res)
		}

		// status.json on disk must still belong to rotatedKey, not stale candidateKey.
		var reloaded board
		reloaded.load(dataDir, rotPrint)
		_, diskTTS := reloaded.get()
		if diskTTS == nil || !diskTTS.OK {
			t.Fatalf("stale candidate checkSettings clobbered rotated generation status.json: %+v", diskTTS)
		}
	})

	t.Run("parent deadline aborts checkSettings and statusAction without poisoning board or cooldown", func(t *testing.T) {
		const key = "sk-deepseek-deadline-key-012345"
		testInterval = time.Hour
		checkMost = 5 * time.Second

		var calls atomic.Int32
		stopSrv := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if calls.Add(1) <= 2 {
				select {
				case <-r.Context().Done():
				case <-stopSrv:
				}
				return
			}
			w.Header().Set("Content-Type", "audio/pcm")
			_, _ = w.Write([]byte{1, 2, 3, 4})
		}))
		defer func() {
			close(stopSrv)
			srv.Close()
		}()
		deepSeekTTSURL = srv.URL + "/v1/tools/tts"

		form := settingsForm{Voice: voiceStella}
		pl := newPlugin(form, key, "en", nil)
		pl.replaceClient(srv.Client())
		pl.board.load(t.TempDir(), fingerprint(key, form))
		pl.board.put(fingerprint(key, form), serviceTTS, &serviceState{OK: true, Source: sourceTest})

		// 1. Parent deadline on checkSettings must NOT overwrite healthy board.
		dlCtx1, cancel1 := context.WithTimeout(t.Context(), 25*time.Millisecond)
		defer cancel1()
		_ = pl.checkSettings(dlCtx1, settingsForm{Voice: voiceStella}, key, srv.Client())
		// Force a probe by changing voice or clearing tts first on a second plugin.
		plCheck := newPlugin(form, key, "en", nil)
		plCheck.replaceClient(srv.Client())
		plCheck.board.load(t.TempDir(), fingerprint(key, form))
		dlCtx2, cancel2 := context.WithTimeout(t.Context(), 25*time.Millisecond)
		defer cancel2()
		_ = plCheck.checkSettings(dlCtx2, form, key, srv.Client())
		if _, tts := plCheck.board.get(); tts != nil {
			t.Fatalf("parent deadline in checkSettings recorded failure on board: %+v", tts)
		}

		// 2. Parent deadline on statusAction must NOT overwrite healthy board or consume cooldown.
		dlCtx3, cancel3 := context.WithTimeout(t.Context(), 25*time.Millisecond)
		defer cancel3()
		_, err := pl.statusAction(dlCtx3, &ext.UIRequest{Locale: "en", Action: "test"})
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("parent deadline statusAction err=%v, want DeadlineExceeded", err)
		}
		if _, tts := pl.board.get(); tts == nil || !tts.OK {
			t.Fatalf("parent deadline in statusAction poisoned healthy board: %+v", tts)
		}
		// Cooldown was rolled back so an immediate retry probes and succeeds.
		act, err := pl.statusAction(t.Context(), &ext.UIRequest{Locale: "en", Action: "test"})
		if err != nil || pl.tests.Load() != 1 || act.Toast != message("en", "toast_ok") {
			t.Fatalf("parent deadline consumed cooldown: err=%v tests=%d toast=%q", err, pl.tests.Load(), act.Toast)
		}
	})

	t.Run("settings RPC records genuine upstream checkMost timeout", func(t *testing.T) {
		const key = "sk-deepseek-timeout-key-012345"
		checkMost = 40 * time.Millisecond
		stopSrv := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-r.Context().Done():
			case <-stopSrv:
			}
		}))
		defer func() {
			close(stopSrv)
			srv.Close()
		}()
		deepSeekTTSURL = srv.URL + "/v1/tools/tts"

		form := settingsForm{Voice: voiceStella}
		pl := newPlugin(form, key, "en", nil)
		pl.replaceClient(srv.Client())
		pl.board.load(t.TempDir(), fingerprint(key, form))

		rawParams, _ := json.Marshal(wire.SettingsCheckParams{
			Config:  json.RawMessage(`{"voice":"stella"}`),
			Secrets: map[string]string{SecretKey: key},
		})
		resAny, err := pl.settings(t.Context(), "check", rawParams)
		if err != nil {
			t.Fatalf("settings RPC returned unexpected error: %v", err)
		}
		res := resAny.(wire.SettingsCheckResult)
		if res.Ok {
			t.Fatalf("expected timeout failure, got Ok=true")
		}
		_, tts := pl.board.get()
		if tts == nil || tts.OK || tts.Kind != failNetwork {
			t.Fatalf("genuine upstream checkMost timeout was not recorded on board: %+v", tts)
		}
	})

	t.Run("voice change checkSettings preserves concurrent ASR update", func(t *testing.T) {
		const key = "sk-deepseek-asr-keep-key-012345"
		entered := make(chan struct{})
		release := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			close(entered)
			<-release
			w.Header().Set("Content-Type", "audio/pcm")
			_, _ = w.Write([]byte{1, 2, 3, 4})
		}))
		defer srv.Close()
		deepSeekTTSURL = srv.URL + "/v1/tools/tts"

		dataDir := t.TempDir()
		form := settingsForm{Voice: voiceStella}
		pl := newPlugin(form, key, "en", nil)
		pl.replaceClient(srv.Client())
		pl.board.load(dataDir, fingerprint(key, form))

		nextForm := settingsForm{Voice: voiceTide}
		done := make(chan wire.SettingsCheckResult, 1)
		go func() {
			done <- pl.checkSettings(t.Context(), nextForm, key, srv.Client())
		}()
		<-entered

		// Concurrent ASR success lands while the voice-change TTS probe is in flight.
		pl.board.recordIfCurrent(fingerprint(key, form), serviceASR, nil, 12*time.Millisecond, sourceUse)
		close(release)
		if res := <-done; !res.Ok {
			t.Fatalf("voice change check failed: %+v", res)
		}

		var reloaded board
		reloaded.load(dataDir, fingerprint(key, nextForm))
		diskASR, diskTTS := reloaded.get()
		if diskASR == nil || !diskASR.OK || diskTTS == nil || !diskTTS.OK {
			t.Fatalf("concurrent ASR update lost during voice change check: asr=%+v tts=%+v", diskASR, diskTTS)
		}
	})
}

func TestProgramInitValidationAndSymlinkDirLoad(t *testing.T) {
	t.Run("nil init fails closed without panicking", func(t *testing.T) {
		prog := Program()
		_, err := prog.Init(t.Context(), nil, nil)
		if err == nil {
			t.Fatal("Program().Init(nil) succeeded, want invalid_params error")
		}
	})

	t.Run("invalid secret in Init fails closed and clears previous key", func(t *testing.T) {
		prog := Program()
		if _, err := prog.Init(t.Context(), &ext.Init{
			InitializeParams: wire.InitializeParams{
				Config:  json.RawMessage(`{"voice":"tide"}`),
				Secrets: map[string]string{SecretKey: "sk-valid-key-123"},
			},
		}, nil); err != nil {
			t.Fatalf("valid init failed: %v", err)
		}

		_, err := prog.Init(t.Context(), &ext.Init{
			InitializeParams: wire.InitializeParams{
				Config:  json.RawMessage(`{"voice":"stella"}`),
				Secrets: map[string]string{SecretKey: "sk-bad\nX-Inject: 1"},
			},
		}, nil)
		if err == nil {
			t.Fatal("Init accepted invalid secret with newline")
		}
		var pe *ext.Error
		if !errors.As(err, &pe) || pe.Code != "invalid_params" {
			t.Fatalf("Init invalid secret error=%v, want invalid_params", err)
		}
		// Previous credential must be cleared: speech info must report setup=key.
		rec := httptest.NewRecorder()
		prog.HTTP.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/speech/deepseek/info", nil))
		var info wire.SpeechInfo
		if err := json.Unmarshal(rec.Body.Bytes(), &info); err != nil {
			t.Fatal(err)
		}
		if info.Setup != setupKey {
			t.Fatalf("after rejected Init, previous key survived: info=%+v", info)
		}
	})

	t.Run("board.load refuses symlinked data directory", func(t *testing.T) {
		realDir := t.TempDir()
		payload := []byte(`{"print":"fp","tts":{"ok":true,"source":"test"}}`)
		if err := os.WriteFile(filepath.Join(realDir, statusFile), payload, 0o600); err != nil {
			t.Fatal(err)
		}
		linkDir := filepath.Join(t.TempDir(), "data-link")
		if err := os.Symlink(realDir, linkDir); err != nil {
			t.Fatal(err)
		}
		var b board
		b.load(linkDir, "fp")
		if asr, tts := b.get(); asr != nil || tts != nil {
			t.Fatalf("board.load followed symlinked data dir: asr=%+v tts=%+v", asr, tts)
		}
		if b.path != "" {
			t.Fatalf("board.load retained path inside symlinked dir: %q", b.path)
		}
	})
}

func TestTranscriptionSessionPinnedToStartGeneration(t *testing.T) {
	origASR := deepSeekASRURL
	origRetries := retryDelays
	t.Cleanup(func() {
		deepSeekASRURL = origASR
		retryDelays = origRetries
	})
	retryDelays = []time.Duration{0}

	const startKey = "sk-deepseek-start-gen-key"
	var sawEmptyAuth atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "" {
			sawEmptyAuth.Store(true)
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"message":"missing api key"}}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"request_id":  "req",
			"text":        "pinned ok",
			"duration_ms": 500,
		})
	}))
	defer srv.Close()
	deepSeekASRURL = srv.URL + "/v1/tools/asr"

	dataDir := t.TempDir()
	form := settingsForm{Advanced: advancedSettings{VADSilenceMS: 400, LiveWindowS: 10}}
	pl := newPlugin(form, startKey, "en", nil)
	pl.replaceClient(srv.Client())
	pl.board.load(dataDir, fingerprint(startKey, form))

	conn, closeWS := dialTestWS(t, pl)
	defer closeWS()

	sendFrame(t, conn, wire.TranscriptionFrame{Type: wire.TFStart, Mode: wire.TranscriptionLive})
	if ready := readFrame(t, conn); ready.Type != wire.TFReady {
		t.Fatalf("first frame = %+v, want ready", ready)
	}

	// Clear configuration to empty key while session is active.
	emptyPrint := fingerprint("", form)
	pl.configure(form, "", "en", nil)
	pl.board.load(dataDir, emptyPrint)

	sendAudio(t, conn, makeTonePCM(500*time.Millisecond, 2500))
	sendAudio(t, conn, makeSilencePCM(500*time.Millisecond))
	sendFrame(t, conn, wire.TranscriptionFrame{Type: wire.TFEnd})

	for {
		f := readFrame(t, conn)
		if f.Type == wire.TFDone || (f.Type == wire.TFError && f.Fatal) {
			break
		}
	}
	if sawEmptyAuth.Load() {
		t.Fatal("active transcription worker sent an unauthenticated request after key clear")
	}
	if asr, _ := pl.board.get(); asr != nil {
		t.Fatalf("session from previous generation wrote status onto empty-key generation: %+v", asr)
	}
}

func TestConcurrentInitializeAndSnapshotBoardCoherency(t *testing.T) {
	dataDir := t.TempDir()
	const (
		keyA = "sk-deepseek-coherency-a-012345"
		keyB = "sk-deepseek-coherency-b-012345"
	)
	formA := settingsForm{Voice: voiceStella}
	formB := settingsForm{Voice: voiceTide}
	printA := fingerprint(keyA, formA)
	printB := fingerprint(keyB, formB)

	pl := newPlugin(formA, keyA, "en", nil)
	if err := pl.initialize(&ext.Init{
		InitializeParams: wire.InitializeParams{
			Config:    json.RawMessage(`{"voice":"stella"}`),
			Secrets:   map[string]string{SecretKey: keyA},
			Extension: &wire.ExtensionInfo{DataDir: dataDir},
		},
	}); err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	var initCount, snapCount, sawA, sawB atomic.Int64
	for w := 0; w < 2; w++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 30; i++ {
				if (i+id)%2 == 0 {
					_ = pl.initialize(&ext.Init{
						InitializeParams: wire.InitializeParams{
							Config:    json.RawMessage(`{"voice":"stella"}`),
							Secrets:   map[string]string{SecretKey: keyA},
							Extension: &wire.ExtensionInfo{DataDir: dataDir},
						},
					})
					pl.recordIfCurrent(printA, serviceTTS, nil, 10*time.Millisecond, sourceTest)
				} else {
					_ = pl.initialize(&ext.Init{
						InitializeParams: wire.InitializeParams{
							Config:    json.RawMessage(`{"voice":"tide"}`),
							Secrets:   map[string]string{SecretKey: keyB},
							Extension: &wire.ExtensionInfo{DataDir: dataDir},
						},
					})
					pl.recordIfCurrent(printB, serviceASR, nil, 12*time.Millisecond, sourceUse)
				}
				initCount.Add(1)
			}
		}(w)
	}
	for r := 0; r < 4; r++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 60; i++ {
				snap, asr, tts := pl.snapshotBoard()
				wantPrint := fingerprint(snap.key, snap.form)
				switch wantPrint {
				case printA:
					sawA.Add(1)
					if asr != nil {
						t.Errorf("torn snapshot: gen A config paired with gen B ASR state %+v", asr)
						return
					}
				case printB:
					sawB.Add(1)
					if tts != nil {
						t.Errorf("torn snapshot: gen B config paired with gen A TTS state %+v", tts)
						return
					}
				default:
					t.Errorf("incoherent snapshot key=%q voice=%q", snap.key, snap.form.voice())
					return
				}
				_ = pl.statusView(snap.lang)
				snapCount.Add(1)
			}
		}()
	}
	wg.Wait()
	if initCount.Load() != 60 || snapCount.Load() != 240 || sawA.Load() == 0 || sawB.Load() == 0 {
		t.Fatalf("anti-vacuity: initCount=%d snapCount=%d sawA=%d sawB=%d",
			initCount.Load(), snapCount.Load(), sawA.Load(), sawB.Load())
	}
}
