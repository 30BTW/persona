package deepseekspeech

import (
	"bytes"
	"encoding/json"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
)

type countingIdleTransport struct {
	base  http.RoundTripper
	idles atomic.Int32
}

func (t *countingIdleTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return t.base.RoundTrip(req)
}

func (t *countingIdleTransport) CloseIdleConnections() { t.idles.Add(1) }

func TestConfigureClearsCredentialAndAdvancesGeneration(t *testing.T) {
	pl := newPlugin(settingsForm{}, "sk-start", "en", nil)
	tr := &countingIdleTransport{base: http.DefaultTransport}
	pl.client = &http.Client{Transport: tr}

	gen1 := pl.configure(settingsForm{Voice: voiceTide}, "sk-alpha", "en", nil)
	if gen1 == 0 {
		t.Fatal("generation did not advance from configure")
	}
	if got := pl.snapshot().key; got != "sk-alpha" {
		t.Fatalf("key=%q, want sk-alpha", got)
	}

	gen2 := pl.configure(settingsForm{}, "", "en", nil)
	if gen2 <= gen1 {
		t.Fatalf("generation not monotonic: %d -> %d", gen1, gen2)
	}
	if got := pl.snapshot().key; got != "" {
		t.Fatalf("credential survived clear: %q", got)
	}
	if tr.idles.Load() == 0 {
		t.Fatal("old client idle connections were not closed on key change/clear")
	}

	other := &http.Client{Transport: &countingIdleTransport{base: http.DefaultTransport}}
	pl.replaceClient(other)
	if got := pl.snapshot().client; got != other {
		t.Fatal("client was not atomically replaced")
	}
}

// TestConfigLifecycleProperty drives concurrent configure (initialization /
// rotation / clear) against request readers for many seeds. Every snapshot is
// coherent, generations only move forward, and request outcomes match the
// configuration that served them. Explicit phases make coverage non-vacuous.
func TestConfigLifecycleProperty(t *testing.T) {
	orig := deepSeekTTSURL
	t.Cleanup(func() { deepSeekTTSURL = orig })

	var authMu sync.Mutex
	authSeen := map[string]int{}
	var upstreamCalls atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The node's port scanner probes a listening test port at "/" with the
		// persona-ports agent; it is not an upstream speech request.
		if r.URL.Path != "/v1/tools/tts" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		auth := r.Header.Get("Authorization")
		authMu.Lock()
		authSeen[auth]++
		authMu.Unlock()
		upstreamCalls.Add(1)
		w.Header().Set("Content-Type", "audio/pcm")
		_, _ = w.Write([]byte{1, 2, 3, 4})
	}))
	defer srv.Close()
	deepSeekTTSURL = srv.URL + "/v1/tools/tts"

	const (
		seeds       = 16
		writerSteps = 40
		readers     = 6
		readerIters = 80
	)
	keys := []string{"", "sk-alpha", "sk-beta"}

	for seed := uint64(1); seed <= seeds; seed++ {
		pl := newPlugin(settingsForm{}, "sk-start", "en", nil)
		h := pl.Handler()

		var writes atomic.Int64
		var reads atomic.Int64
		var speakOK atomic.Int64
		var speakUnavailable atomic.Int64

		var wg sync.WaitGroup
		for w := 0; w < 2; w++ {
			wg.Add(1)
			go func(w int) {
				defer wg.Done()
				wrng := rand.New(rand.NewPCG(seed*1000+uint64(w)+1, seed*0x9e3779b97f4a7c15))
				for range writerSteps {
					key := keys[wrng.IntN(len(keys))]
					voice := voiceStella
					if wrng.IntN(2) == 1 {
						voice = voiceTide
					}
					pl.configure(settingsForm{Voice: voice}, key, "en", nil)
					writes.Add(1)
				}
			}(w)
		}
		for range readers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				lastGen := uint64(0)
				for range readerIters {
					snap := pl.snapshot()
					if snap.gen < lastGen {
						t.Errorf("seed %d: generation went backwards %d -> %d", seed, lastGen, snap.gen)
						return
					}
					lastGen = snap.gen
					if snap.key != "" && snap.key != "sk-alpha" && snap.key != "sk-beta" && snap.key != "sk-start" {
						t.Errorf("seed %d: incoherent key %q", seed, snap.key)
						return
					}
					if snap.form.voice() != voiceStella && snap.form.voice() != voiceTide {
						t.Errorf("seed %d: incoherent voice %q", seed, snap.form.voice())
						return
					}
					_ = pl.statusView(snap.lang)

					rec := httptest.NewRecorder()
					h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/speech/deepseek/info", nil))
					if rec.Code != http.StatusOK {
						t.Errorf("seed %d: info status %d", seed, rec.Code)
						return
					}

					post := httptest.NewRecorder()
					h.ServeHTTP(post, httptest.NewRequest(http.MethodPost, "/speech/deepseek/speak",
						bytes.NewBufferString(`{"text":"hello"}`)))
					switch post.Code {
					case http.StatusOK:
						speakOK.Add(1)
					case http.StatusServiceUnavailable:
						speakUnavailable.Add(1)
					default:
						t.Errorf("seed %d: unexpected speak status %d body=%s", seed, post.Code, post.Body.String())
						return
					}
					reads.Add(1)
				}
			}()
		}
		wg.Wait()

		// Deterministic phases guarantee both lifecycle outcomes regardless of
		// how the concurrent burst was scheduled.
		pl.configure(settingsForm{}, "", "en", nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/speech/deepseek/info", nil))
		var info wire.SpeechInfo
		if err := json.Unmarshal(rec.Body.Bytes(), &info); err != nil || info.Setup != setupKey {
			t.Fatalf("seed %d: unconfigured info=%+v err=%v", seed, info, err)
		}
		post := httptest.NewRecorder()
		h.ServeHTTP(post, httptest.NewRequest(http.MethodPost, "/speech/deepseek/speak", bytes.NewBufferString(`{"text":"hi"}`)))
		if post.Code != http.StatusServiceUnavailable {
			t.Fatalf("seed %d: cleared key speak=%d, want 503", seed, post.Code)
		}

		pl.configure(settingsForm{Voice: voiceTide}, "sk-alpha", "en", nil)
		post = httptest.NewRecorder()
		h.ServeHTTP(post, httptest.NewRequest(http.MethodPost, "/speech/deepseek/speak", bytes.NewBufferString(`{"text":"hi"}`)))
		if post.Code != http.StatusOK {
			t.Fatalf("seed %d: keyed speak=%d body=%s", seed, post.Code, post.Body.String())
		}

		pl.configure(settingsForm{Voice: voiceStella}, "sk-beta", "en", nil)
		post = httptest.NewRecorder()
		h.ServeHTTP(post, httptest.NewRequest(http.MethodPost, "/speech/deepseek/speak", bytes.NewBufferString(`{"text":"hi"}`)))
		if post.Code != http.StatusOK {
			t.Fatalf("seed %d: rotated key speak=%d body=%s", seed, post.Code, post.Body.String())
		}

		if writes.Load() != 2*writerSteps {
			t.Fatalf("seed %d: writes=%d, want %d", seed, writes.Load(), 2*writerSteps)
		}
		if reads.Load() != readers*readerIters {
			t.Fatalf("seed %d: reads=%d, want %d", seed, reads.Load(), readers*readerIters)
		}
		if speakOK.Load()+speakUnavailable.Load() != reads.Load() {
			t.Fatalf("seed %d: speak outcomes %d+%d do not match reads %d",
				seed, speakOK.Load(), speakUnavailable.Load(), reads.Load())
		}
	}

	// Every Authorization the upstream saw must be one of the coherent keys.
	authMu.Lock()
	for auth, n := range authSeen {
		if auth != "Bearer sk-alpha" && auth != "Bearer sk-beta" && auth != "Bearer sk-start" {
			authMu.Unlock()
			t.Fatalf("upstream saw unexpected Authorization %q (%d calls); all=%v", auth, n, authSeen)
		}
	}
	if authSeen["Bearer sk-alpha"] == 0 || authSeen["Bearer sk-beta"] == 0 {
		authMu.Unlock()
		t.Fatalf("anti-vacuity: key rotation did not reach upstream for both keys: %v", authSeen)
	}
	authMu.Unlock()
	if upstreamCalls.Load() == 0 {
		t.Fatal("anti-vacuity: no upstream synthesis calls were observed")
	}
}
