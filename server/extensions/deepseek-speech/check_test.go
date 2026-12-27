package deepseekspeech

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestSettingsCheckAndStatusPage(t *testing.T) {
	origTTS := deepSeekTTSURL
	t.Cleanup(func() { deepSeekTTSURL = origTTS })

	t.Run("empty key passes without network calls", func(t *testing.T) {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			w.WriteHeader(http.StatusInternalServerError)
		}))
		defer srv.Close()
		deepSeekTTSURL = srv.URL
		pl := newPlugin(settingsForm{}, "", "en", nil)
		res := pl.checkSettings(t.Context(), settingsForm{}, "", srv.Client())
		if !res.Ok || res.Error != "" || calls.Load() != 0 {
			t.Fatalf("empty key check: %+v calls=%d", res, calls.Load())
		}
	})

	t.Run("saving a key probes one short synthesis and reuses an ok result", func(t *testing.T) {
		const key = "sk-deepseek-test-key-0123456789"
		var calls atomic.Int32
		var gotAuth string
		var gotBody map[string]any
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			gotAuth = r.Header.Get("Authorization")
			_ = json.NewDecoder(r.Body).Decode(&gotBody)
			w.Header().Set("Content-Type", "audio/pcm")
			_, _ = w.Write([]byte{1, 2, 3, 4})
		}))
		defer srv.Close()
		deepSeekTTSURL = srv.URL + "/v1/tools/tts"

		pl := newPlugin(settingsForm{Voice: "tide"}, key, "en", nil)
		pl.board.load(t.TempDir(), fingerprint(key, pl.form))
		res := pl.checkSettings(t.Context(), settingsForm{Voice: "tide"}, key, srv.Client())
		if !res.Ok || res.Error != "" {
			t.Fatalf("checkSettings failed: %+v", res)
		}
		if calls.Load() != 1 || gotAuth != "Bearer "+key {
			t.Fatalf("calls=%d auth=%q", calls.Load(), gotAuth)
		}
		if gotBody["text"] != probeText || gotBody["voice_id"] != "tide" || gotBody["format"] != "pcm" {
			t.Fatalf("probe request=%v", gotBody)
		}
		_, tts := pl.board.get()
		if tts == nil || !tts.OK {
			t.Fatalf("board state=%+v", tts)
		}
		// Same key and voice already succeeded: no new request.
		res = pl.checkSettings(t.Context(), settingsForm{Voice: "tide"}, key, srv.Client())
		if !res.Ok || calls.Load() != 1 {
			t.Fatalf("second check: %+v calls=%d", res, calls.Load())
		}
	})

	t.Run("rejected candidate check does not overwrite active status and voice change keeps ASR", func(t *testing.T) {
		const (
			goodKey = "sk-deepseek-good-key-0123456789"
			badKey  = "sk-deepseek-bad-key-0123456789"
		)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "Bearer "+goodKey {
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
		activeForm := settingsForm{Voice: "stella"}
		pl := newPlugin(activeForm, goodKey, "en", nil)
		pl.board.load(dataDir, fingerprint(goodKey, activeForm))
		pl.board.set(serviceASR, nil, 15*time.Millisecond, sourceUse)
		if res := pl.checkSettings(t.Context(), activeForm, goodKey, srv.Client()); !res.Ok {
			t.Fatalf("initial check failed: %+v", res)
		}

		// A rejected candidate with a different key must not clobber active status.json.
		badRes := pl.checkSettings(t.Context(), activeForm, badKey, srv.Client())
		if badRes.Ok {
			t.Fatalf("expected bad key check to fail: %+v", badRes)
		}
		var reloaded board
		reloaded.load(dataDir, fingerprint(goodKey, activeForm))
		asr, tts := reloaded.get()
		if asr == nil || !asr.OK || tts == nil || !tts.OK {
			t.Fatalf("rejected candidate overwrote active status on disk: asr=%+v tts=%+v", asr, tts)
		}

		// Changing voice with the same key succeeds and preserves verified ASR state under the new fingerprint.
		nextForm := settingsForm{Voice: "tide"}
		if res := pl.checkSettings(t.Context(), nextForm, goodKey, srv.Client()); !res.Ok {
			t.Fatalf("voice change check failed: %+v", res)
		}
		var nextBoard board
		nextBoard.load(dataDir, fingerprint(goodKey, nextForm))
		asr2, tts2 := nextBoard.get()
		if asr2 == nil || !asr2.OK || tts2 == nil || !tts2.OK {
			t.Fatalf("voice change with same key lost ASR or TTS state: asr=%+v tts=%+v", asr2, tts2)
		}
	})

	t.Run("401 refusal returns localized message in en, zh-Hans and ja without the key", func(t *testing.T) {
		const key = "sk-secret-do-not-leak-0123456789"
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"message":"invalid api key"}}`))
		}))
		defer srv.Close()
		deepSeekTTSURL = srv.URL + "/v1/tools/tts"

		for _, tc := range []struct {
			lang string
			want string
		}{
			{"en", "refused this API Key"},
			{"zh-Hans", "拒绝了这个 API Key"},
			{"ja", "拒否されました"},
		} {
			pl := newPlugin(settingsForm{}, "", tc.lang, nil)
			res := pl.checkSettings(t.Context(), settingsForm{}, key, srv.Client())
			if res.Ok || !strings.Contains(res.Error, tc.want) {
				t.Errorf("lang %s: got %+v, want substring %q", tc.lang, res, tc.want)
			}
			if strings.Contains(res.Error, key) {
				t.Errorf("lang %s: error leaked the key: %q", tc.lang, res.Error)
			}
		}
	})

	t.Run("status page renders unconfigured and tested states and rate-limits test button", func(t *testing.T) {
		origInterval := testInterval
		testInterval = time.Hour
		t.Cleanup(func() { testInterval = origInterval })

		unconfigured := newPlugin(settingsForm{}, "", "en", nil)
		v, err := unconfigured.renderStatus(t.Context(), &ext.UIRequest{Locale: "en"})
		if err != nil || len(v.Sections) != 1 || v.Sections[0].Items[0].Key != "need_key" {
			t.Fatalf("unconfigured view=%+v err=%v", v, err)
		}

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "audio/pcm")
			_, _ = w.Write([]byte{1, 2, 3, 4})
		}))
		defer srv.Close()
		deepSeekTTSURL = srv.URL + "/v1/tools/tts"

		pl := newPlugin(settingsForm{}, "sk-deepseek-test-key", "en", nil)
		pl.client = srv.Client()
		pl.board.load(t.TempDir(), fingerprint("sk-deepseek-test-key", pl.form))

		act, err := pl.statusAction(t.Context(), &ext.UIRequest{Locale: "en", Action: "test"})
		if err != nil {
			t.Fatal(err)
		}
		if act.Toast != message("en", "toast_ok") || pl.tests.Load() != 1 {
			t.Fatalf("first test action: toast=%q tests=%d", act.Toast, pl.tests.Load())
		}
		if len(act.View.Sections) != 1 || act.View.Sections[0].Items[1].Badge == nil || act.View.Sections[0].Items[1].Badge.Tone != "positive" {
			t.Fatalf("unexpected connected view: %+v", act.View)
		}

		// Immediate second press is rate-limited (no extra probe).
		act2, err := pl.statusAction(t.Context(), &ext.UIRequest{Locale: "en", Action: "test"})
		if err != nil || pl.tests.Load() != 1 || act2.Toast != "" {
			t.Fatalf("rate-limited press: tests=%d toast=%q err=%v", pl.tests.Load(), act2.Toast, err)
		}

		// Verify settings RPC handler handles settings.check.
		rawParams, _ := json.Marshal(wire.SettingsCheckParams{
			Config:  json.RawMessage(`{"voice":"stella"}`),
			Secrets: map[string]string{SecretKey: "sk-deepseek-test-key"},
		})
		rpcRes, err := pl.settings(t.Context(), "check", rawParams)
		if err != nil {
			t.Fatal(err)
		}
		checkRes, ok := rpcRes.(wire.SettingsCheckResult)
		if !ok || !checkRes.Ok {
			t.Fatalf("rpc check result=%+v", rpcRes)
		}
	})
}

func TestBoardSaveDoesNotFollowSymlink(t *testing.T) {
	dir := t.TempDir()
	victim := filepath.Join(dir, "victim")
	if err := os.WriteFile(victim, []byte("VICTIM-DATA"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "status.json.tmp")
	if err := os.Symlink(victim, link); err != nil {
		t.Fatal(err)
	}

	b := &board{path: filepath.Join(dir, "status.json"), print: "fingerprint"}
	b.save("fingerprint", map[string]*serviceState{
		serviceTTS: {OK: true, Source: sourceTest},
	})

	got, err := os.ReadFile(victim)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "VICTIM-DATA" {
		t.Fatalf("symlink target was overwritten: %q", got)
	}
}

func TestReadStatusFileRejectsSymlinkAndOversized(t *testing.T) {
	dir := t.TempDir()
	victim := filepath.Join(dir, "victim.json")
	payload := []byte(`{"print":"fp","tts":{"ok":true,"source":"test"}}`)
	if err := os.WriteFile(victim, payload, 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, statusFile)
	if err := os.Symlink(victim, link); err != nil {
		t.Fatal(err)
	}
	if _, err := readStatusFile(link); err == nil {
		t.Fatal("readStatusFile followed a symlink")
	}
	b := &board{}
	b.load(dir, "fp")
	if b.tts != nil {
		t.Fatalf("load adopted symlinked status state: %+v", b.tts)
	}

	big := filepath.Join(t.TempDir(), statusFile)
	if err := os.WriteFile(big, make([]byte, maxStatusFileBytes+1), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readStatusFile(big); err == nil {
		t.Fatal("readStatusFile accepted an oversized file")
	}
	b2 := &board{}
	b2.load(filepath.Dir(big), "fp")
	if b2.tts != nil {
		t.Fatalf("load adopted oversized status state: %+v", b2.tts)
	}
}

func TestBoardLoadResetsPreviousGeneration(t *testing.T) {
	dir := t.TempDir()
	b := &board{}
	b.load(dir, "old-print")
	b.put("old-print", serviceTTS, &serviceState{OK: true, Source: sourceTest})
	if _, tts := b.get(); tts == nil {
		t.Fatal("setup: expected persisted old-generation TTS state")
	}

	// Failed init: empty directory and fingerprint clear every in-memory state.
	b.load("", "")
	if asr, tts := b.get(); asr != nil || tts != nil {
		t.Fatalf("load(\"\") kept stale states: asr=%+v tts=%+v", asr, tts)
	}
	if b.path != "" {
		t.Fatalf("load(\"\") kept path %q", b.path)
	}

	// A changed key/fingerprint must not adopt the previous generation's file.
	b.load(dir, "new-print")
	if asr, tts := b.get(); asr != nil || tts != nil {
		t.Fatalf("new fingerprint adopted old state: asr=%+v tts=%+v", asr, tts)
	}

	// The matching fingerprint still reloads the persisted generation.
	b.load(dir, "old-print")
	if _, tts := b.get(); tts == nil || !tts.OK {
		t.Fatalf("matching fingerprint did not reload state: %+v", tts)
	}
}

func TestBoardSaveRefusesSymlinkedDirectory(t *testing.T) {
	realDir := t.TempDir()
	linkDir := filepath.Join(t.TempDir(), "data-link")
	if err := os.Symlink(realDir, linkDir); err != nil {
		t.Fatal(err)
	}
	b := &board{path: filepath.Join(linkDir, statusFile), print: "fp"}
	b.save("fp", map[string]*serviceState{serviceTTS: {OK: true}})
	entries, err := os.ReadDir(realDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("write escaped into symlinked directory: %v", entries)
	}
}
