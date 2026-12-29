package x

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/x/internal/connector"
	"pgregory.net/rapid"
)

type flakySecrets struct {
	mu    sync.Mutex
	raw   []byte
	err   error
	calls int
	onReq func(call int) ([]byte, error)
}

func (f *flakySecrets) Load(ctx context.Context) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	f.mu.Lock()
	f.calls++
	call := f.calls
	fn := f.onReq
	raw, err := f.raw, f.err
	f.mu.Unlock()
	if fn != nil {
		return fn(call)
	}
	return raw, err
}

func (f *flakySecrets) Save(ctx context.Context, data []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	f.mu.Lock()
	f.raw = append([]byte(nil), data...)
	f.err = nil
	f.mu.Unlock()
	return nil
}

func (f *flakySecrets) Delete(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	f.mu.Lock()
	f.raw = nil
	f.err = nil
	f.mu.Unlock()
	return nil
}

func sampleSignInRaw(t testing.TB) []byte {
	t.Helper()
	raw, err := json.Marshal(signIn{
		Keys: Keys{
			APIKey:            "ak-test",
			APISecret:         "as-test",
			AccessToken:       "at-test",
			AccessTokenSecret: "ats-test",
		},
		UserID:   "1000",
		Username: "alice",
		Name:     "Alice",
	})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestLoadTransientSecretErrorRetriesAndRecoversCredentials(t *testing.T) {
	saved := sampleSignInRaw(t)
	sec := &flakySecrets{
		onReq: func(call int) ([]byte, error) {
			if call == 1 {
				return nil, errors.New("hub secret store temporarily unavailable")
			}
			return saved, nil
		},
	}

	c := New(Settings{Source: SourceXAPI, AuthMode: "oauth1"}, Options{
		DataDir:  t.TempDir(),
		FindGrok: func(string) string { return "" },
	})
	c.UseSecrets(sec)

	c.Load(t.Context())
	if c.signedIn() {
		t.Fatal("expected not signed in after failed secret load")
	}
	if st := c.Status(t.Context()); st.State != connector.StateError {
		t.Fatalf("status after secret load failure = %+v, want StateError", st)
	}

	// Once the secret store recovers, a retry must load credentials rather than stay wedged.
	c.Load(t.Context())
	if !c.signedIn() {
		t.Fatal("credentials were permanently lost after transient secret load failure")
	}
	st := c.Status(t.Context())
	if st.State != connector.StateOK || st.Account != "@alice" {
		t.Fatalf("status after retry = %+v, want StateOK @alice", st)
	}
}

func TestLoadPreCanceledContextDoesNotPoisonLoadedFlag(t *testing.T) {
	sec := &flakySecrets{raw: sampleSignInRaw(t)}
	c := New(Settings{Source: SourceXAPI, AuthMode: "oauth1"}, Options{
		DataDir:  t.TempDir(),
		FindGrok: func(string) string { return "" },
	})
	c.UseSecrets(sec)

	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	c.Load(canceled)
	if c.signedIn() {
		t.Fatal("canceled Load should not have loaded credentials")
	}

	c.Load(t.Context())
	if !c.signedIn() {
		t.Fatal("canceled Load permanently poisoned loaded flag and dropped saved credentials")
	}
}

func TestRunRetriesTransientSecretLoadAndSyncsWhenRecovered(t *testing.T) {
	oldRetry := retryFirst
	retryFirst = 20 * time.Millisecond
	t.Cleanup(func() { retryFirst = oldRetry })

	var synced atomic.Int32
	syncedCh := make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if synced.Add(1) == 1 {
			select {
			case syncedCh <- struct{}{}:
			default:
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[]}`))
	}))
	t.Cleanup(srv.Close)

	saved := sampleSignInRaw(t)
	sec := &flakySecrets{
		onReq: func(call int) ([]byte, error) {
			if call == 1 {
				return nil, errors.New("hub unavailable during startup")
			}
			return saved, nil
		},
	}

	budget := 0
	c := New(Settings{
		Source:          SourceXAPI,
		AuthMode:        "oauth1",
		FeedSource:      FeedOff,
		DailyPostBudget: &budget,
	}, Options{
		Base:       srv.URL,
		DataDir:    t.TempDir(),
		HTTPClient: srv.Client(),
		FindGrok:   func(string) string { return "" },
	})
	c.UseSecrets(sec)

	runCtx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		c.Run(runCtx)
	}()

	select {
	case <-syncedCh:
	case <-time.After(3 * time.Second):
		cancel()
		<-done
		t.Fatalf("Run did not retry transient secret load and sync (calls=%d status=%+v)", sec.calls, c.Status(t.Context()))
	}
	cancel()
	<-done
}

func TestLoadSecretStateMachineRapid(t *testing.T) {
	saved := sampleSignInRaw(t)
	rapid.Check(t, func(rt *rapid.T) {
		sec := &flakySecrets{}
		c := New(Settings{Source: SourceXAPI, AuthMode: "oauth1"}, Options{
			FindGrok: func(string) string { return "" },
		})
		c.UseSecrets(sec)

		haveStored := false
		loaded := false
		signedIn := false
		loadErrActive := false

		steps := rapid.IntRange(1, 20).Draw(rt, "steps")
		for i := range steps {
			op := rapid.IntRange(0, 5).Draw(rt, "op")
			switch op {
			case 0: // Load with transient error
				sec.mu.Lock()
				sec.err = errors.New("transient secret error")
				sec.mu.Unlock()
				c.Load(context.Background())
				if !loaded {
					loadErrActive = true
				}
			case 1: // Load with canceled context
				sec.mu.Lock()
				sec.err = nil
				if haveStored {
					sec.raw = saved
				} else {
					sec.raw = nil
				}
				sec.mu.Unlock()
				cctx, cancel := context.WithCancel(context.Background())
				cancel()
				c.Load(cctx)
				// Canceled load must not set loaded=true or overwrite error state.
			case 2: // Load succeeding (either empty or with stored credentials)
				sec.mu.Lock()
				sec.err = nil
				if haveStored {
					sec.raw = saved
				} else {
					sec.raw = nil
				}
				sec.mu.Unlock()
				c.Load(context.Background())
				if !loaded {
					loaded = true
					loadErrActive = false
					if haveStored {
						signedIn = true
					}
				}
			case 3: // Toggle stored credentials on hub
				haveStored = rapid.Bool().Draw(rt, "haveStored")
			case 4: // Explicit sign-in via keepSignIn
				sec.mu.Lock()
				sec.err = nil
				sec.mu.Unlock()
				var in signIn
				_ = json.Unmarshal(saved, &in)
				if _, err := c.keepSignIn(context.Background(), in); err != nil {
					rt.Fatalf("step %d: keepSignIn failed: %v", i, err)
				}
				haveStored = true
				loaded = true
				signedIn = true
				loadErrActive = false
			case 5: // Explicit Logout
				sec.mu.Lock()
				sec.err = nil
				sec.mu.Unlock()
				if err := c.Logout(context.Background()); err != nil {
					rt.Fatalf("step %d: Logout failed: %v", i, err)
				}
				haveStored = false
				signedIn = false
				loadErrActive = false
			}

			if c.signedIn() != signedIn {
				rt.Fatalf("step %d: signedIn()=%v, want %v", i, c.signedIn(), signedIn)
			}
			st := c.Status(context.Background())
			switch {
			case signedIn:
				if st.State != connector.StateOK || st.Account != "@alice" {
					rt.Fatalf("step %d: signedIn status=%+v, want StateOK @alice", i, st)
				}
			case loadErrActive:
				if st.State != connector.StateError {
					rt.Fatalf("step %d: loadErrActive status=%+v, want StateError", i, st)
				}
			default:
				if st.State != connector.StateNotSignedIn {
					rt.Fatalf("step %d: default status=%+v, want StateNotSignedIn", i, st)
				}
			}
		}
	})
}
