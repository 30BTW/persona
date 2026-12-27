package telegram

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
	"github.com/nwverse/persona-extensions/extensions/telegram/internal/connector"
)

const (
	exampleID2   = "7654321"
	exampleHash2 = "fedcba9876543210fedcba9876543210"
)

// TestFencedSessionBlocksStaleStoreAndLoadAcrossCredentialSwitch reproduces
// cross-credential session corruption where an old connection's late
// StoreSession or LoadSession operates on newly replaced credentials.
func TestFencedSessionBlocksStaleStoreAndLoadAcrossCredentialSwitch(t *testing.T) {
	quickPace(t)
	sec := &memSecrets{}
	f := &fakeTelegram{}

	var (
		mu     sync.Mutex
		stores []sessionStore
		dialed = make(chan int, 4)
	)
	f2 := &fakeTelegram{}
	dial := func(ctx context.Context, cr creds, store sessionStore, g *gate, updated func()) (client, error) {
		target := f
		if cr.hash == exampleHash2 {
			target = f2
		}
		cl, err := target.dial(ctx, creds{cr.id, exampleHash}, store, g, updated)
		if err != nil {
			return nil, err
		}
		// Record non-probe session stores (Run's session, not stepCredentials' memSession).
		if _, isProbe := store.(*memSession); !isProbe {
			mu.Lock()
			stores = append(stores, store)
			n := len(stores)
			mu.Unlock()
			dialed <- n
		}
		return cl, nil
	}

	raw, _ := json.Marshal(stored{APIID: 1234567, APIHash: exampleHash, Session: []byte("example session")})
	sec.data = raw

	ctx, cancel := context.WithCancel(context.Background())
	c := newConn(sec, dial)
	done := make(chan struct{})
	go func() { defer close(done); c.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })

	select {
	case <-dialed:
	case <-time.After(3 * time.Second):
		t.Fatal("initial Run dial did not happen")
	}

	// Replace credentials with account 2.
	p, err := c.LoginStep(ctx, stepCredentials, map[string]string{"api_id": exampleID2, "api_hash": exampleHash2})
	if err != nil || p.Step != stepPhone {
		t.Fatalf("stepCredentials(account 2): %+v err=%v", p, err)
	}
	select {
	case <-dialed:
	case <-time.After(3 * time.Second):
		t.Fatal("second Run dial did not happen")
	}

	mu.Lock()
	staleStore := stores[0]
	freshStore := stores[1]
	mu.Unlock()

	// A late StoreSession from account 1 must NOT overwrite account 2's session.
	if err := staleStore.StoreSession(ctx, []byte("account-1-session")); err != nil {
		t.Fatalf("stale StoreSession error: %v", err)
	}
	if got := sec.stored(t); len(got.Session) != 0 || got.APIHash != exampleHash2 {
		t.Fatalf("stale StoreSession corrupted new credentials: %+v", got)
	}

	// After account 2 saves its own session, account 1's stale store must NOT read it.
	if err := freshStore.StoreSession(ctx, []byte("account-2-session")); err != nil {
		t.Fatalf("fresh StoreSession error: %v", err)
	}
	if data, err := staleStore.LoadSession(ctx); err == nil || len(data) != 0 {
		t.Fatalf("stale LoadSession read new account session: %q err=%v", data, err)
	}
}

// TestRunAbortsInFlightDialOnLogoutAndCredentialSwitch reproduces the hang
// where Run stays blocked inside an in-flight dial when Logout or
// stepCredentials arrives, and ensures a buffered wake never tears down a
// brand-new connection.
func TestRunAbortsInFlightDialOnLogoutAndCredentialSwitch(t *testing.T) {
	quickPace(t)
	raw, _ := json.Marshal(stored{APIID: 1234567, APIHash: exampleHash})
	sec := &memSecrets{data: raw}

	dial1Started := make(chan struct{})
	dial1Canceled := make(chan struct{})
	dial2Connected := make(chan struct{}, 2)
	var dial2Count atomic.Int32
	f := &fakeTelegram{}

	dial := func(ctx context.Context, cr creds, store sessionStore, g *gate, updated func()) (client, error) {
		if _, isProbe := store.(*memSession); isProbe {
			return f.dial(ctx, creds{cr.id, exampleHash}, store, g, updated)
		}
		if cr.hash == exampleHash {
			select {
			case <-dial1Started:
			default:
				close(dial1Started)
			}
			<-ctx.Done()
			select {
			case <-dial1Canceled:
			default:
				close(dial1Canceled)
			}
			return nil, ctx.Err()
		}
		dial2Count.Add(1)
		cl, err := f.dial(ctx, creds{cr.id, exampleHash}, store, g, updated)
		if err == nil {
			select {
			case dial2Connected <- struct{}{}:
			default:
			}
		}
		return cl, err
	}

	ctx, cancel := context.WithCancel(context.Background())
	c := newConn(sec, dial)
	done := make(chan struct{})
	go func() { defer close(done); c.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })

	select {
	case <-dial1Started:
	case <-time.After(3 * time.Second):
		t.Fatal("dial 1 never started")
	}

	// Switch credentials while dial 1 is blocked. dial 1's ctx must cancel immediately
	// and Run must immediately connect with credentials 2 (without backoff sleep).
	p, err := c.LoginStep(ctx, stepCredentials, map[string]string{"api_id": exampleID2, "api_hash": exampleHash2})
	if err != nil || p.Step != stepPhone {
		t.Fatalf("stepCredentials: %+v err=%v", p, err)
	}

	select {
	case <-dial1Canceled:
	case <-time.After(2 * time.Second):
		t.Fatal("in-flight dial 1 was not canceled by stepCredentials")
	}

	select {
	case <-dial2Connected:
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not promptly connect credentials 2 after aborting stale dial 1")
	}

	// Verify waitClient finds the new connection promptly and dial 2 was NOT
	// torn down and redialed by a stale wake token.
	p, err = c.LoginStep(ctx, stepPhone, map[string]string{"phone": "+1 555 0100"})
	if err != nil || p.Step != stepCode {
		t.Fatalf("stepPhone on new credentials: %+v err=%v", p, err)
	}
	if n := dial2Count.Load(); n != 1 {
		t.Fatalf("credentials 2 dialed %d times, want 1 (stale wake tore down connection)", n)
	}
}

type hookClient struct {
	client
	meFn       func(ctx context.Context) (string, bool, error)
	logOutFn   func(ctx context.Context) error
	sendCodeFn func(ctx context.Context, phone string) (string, string, error)
	signInFn   func(ctx context.Context, phone, code, hash string) (string, error)
	dialogsFn  func(ctx context.Context, limit int) ([]dialog, error)
	pageFn     func(ctx context.Context, d dialog, before, limit int) ([]pageMessage, map[string]peer, error)
	olderFn    func(ctx context.Context, d dialog, before int, until time.Time, limit int) ([]message, error)
	locateFn   func(ctx context.Context, d dialog, id int, thumb bool) (*fileLoc, error)
}

func (h *hookClient) Me(ctx context.Context) (string, bool, error) {
	if h.meFn != nil {
		return h.meFn(ctx)
	}
	return h.client.Me(ctx)
}
func (h *hookClient) LogOut(ctx context.Context) error {
	if h.logOutFn != nil {
		return h.logOutFn(ctx)
	}
	return h.client.LogOut(ctx)
}
func (h *hookClient) SendCode(ctx context.Context, phone string) (string, string, error) {
	if h.sendCodeFn != nil {
		return h.sendCodeFn(ctx, phone)
	}
	return h.client.SendCode(ctx, phone)
}
func (h *hookClient) SignIn(ctx context.Context, phone, code, hash string) (string, error) {
	if h.signInFn != nil {
		return h.signInFn(ctx, phone, code, hash)
	}
	return h.client.SignIn(ctx, phone, code, hash)
}
func (h *hookClient) Dialogs(ctx context.Context, limit int) ([]dialog, error) {
	if h.dialogsFn != nil {
		return h.dialogsFn(ctx, limit)
	}
	return h.client.Dialogs(ctx, limit)
}
func (h *hookClient) Page(ctx context.Context, d dialog, before, limit int) ([]pageMessage, map[string]peer, error) {
	if h.pageFn != nil {
		return h.pageFn(ctx, d, before, limit)
	}
	return h.client.Page(ctx, d, before, limit)
}
func (h *hookClient) Older(ctx context.Context, d dialog, before int, until time.Time, limit int) ([]message, error) {
	if h.olderFn != nil {
		return h.olderFn(ctx, d, before, until, limit)
	}
	return h.client.Older(ctx, d, before, until, limit)
}
func (h *hookClient) Locate(ctx context.Context, d dialog, id int, thumb bool) (*fileLoc, error) {
	if h.locateFn != nil {
		return h.locateFn(ctx, d, id, thumb)
	}
	return h.client.Locate(ctx, d, id, thumb)
}

type blockingSecrets struct {
	memSecrets
	saveStarted chan struct{}
	saveRelease chan struct{}
	saveErr     error
	failOnce    atomic.Bool
}

func (b *blockingSecrets) Save(ctx context.Context, d []byte) error {
	if b.saveStarted != nil {
		select {
		case b.saveStarted <- struct{}{}:
		default:
		}
	}
	if b.saveRelease != nil {
		<-b.saveRelease
	}
	if b.failOnce.Swap(false) {
		return b.saveErr
	}
	return b.memSecrets.Save(ctx, d)
}

// TestLoginLogoutRecredentialFencing verifies generation fencing across
// Logout, stepCredentials, stepPhone, stepCode/signedIn, save failure atomicity,
// non-blocking Status during hub secret IPC, unknown login step rejection,
// caller cancellation propagation, and immediate waitClient abort on Logout.
func TestLoginLogoutRecredentialFencing(t *testing.T) {
	t.Run("stepCredentials clears stale StateOK and rolls back on save error", func(t *testing.T) {
		quickPace(t)
		raw, _ := json.Marshal(stored{APIID: 1234567, APIHash: exampleHash, Session: []byte("example session"), Account: "示例用户（@example）"})
		sec := &blockingSecrets{memSecrets: memSecrets{data: raw}, saveErr: errors.New("hub storage unavailable")}

		f := &fakeTelegram{signedIn: true}
		var blockNonProbe atomic.Bool
		blockDial := make(chan struct{})
		t.Cleanup(func() { close(blockDial) })
		dial := func(ctx context.Context, cr creds, store sessionStore, g *gate, updated func()) (client, error) {
			if _, isProbe := store.(*memSession); !isProbe && blockNonProbe.Load() {
				select {
				case <-blockDial:
				case <-ctx.Done():
				}
				return nil, context.Canceled
			}
			return f.dial(ctx, creds{cr.id, exampleHash}, store, g, updated)
		}
		ctx, cancel := context.WithCancel(context.Background())
		c := newConn(sec, dial)
		done := make(chan struct{})
		go func() { defer close(done); c.Run(ctx) }()
		t.Cleanup(func() { cancel(); <-done })
		waitState(t, c, connector.StateOK)

		// Arm save failure AFTER initial startup reaches StateOK.
		// Save failure must NOT destroy active client or in-memory credentials.
		sec.failOnce.Store(true)
		if _, err := c.LoginStep(ctx, stepCredentials, map[string]string{"api_id": exampleID2, "api_hash": exampleHash2}); err == nil {
			t.Fatal("expected save failure")
		}
		if st := c.Status(ctx); st.State != connector.StateOK || !strings.HasSuffix(st.Via, "cd9f") {
			t.Fatalf("failed save corrupted status: %+v", st)
		}
		if c.client() == nil {
			t.Fatal("failed save tore down active client")
		}

		// Now let save succeed while blocking Run's reconnect dial so we can inspect
		// the immediate post-stepCredentials state before checkSignedIn runs.
		blockNonProbe.Store(true)

		p, err := c.LoginStep(ctx, stepCredentials, map[string]string{"api_id": exampleID2, "api_hash": exampleHash2})
		if err != nil || p.Step != stepPhone {
			t.Fatalf("stepCredentials: %+v err=%v", p, err)
		}
		if st := c.Status(ctx); st.State == connector.StateOK {
			t.Fatalf("stepCredentials left stale StateOK from previous account: %+v", st)
		}
		if p0, err := c.LoginStep(ctx, "", nil); err != nil || p0.Done {
			t.Fatalf("LoginStep(\"\") returned Done for previous account after stepCredentials: %+v err=%v", p0, err)
		}
	})

	t.Run("in-flight Logout cannot wipe concurrently replaced credentials", func(t *testing.T) {
		quickPace(t)
		raw, _ := json.Marshal(stored{APIID: 1234567, APIHash: exampleHash, Session: []byte("example session")})
		sec := &memSecrets{data: raw}
		f := &fakeTelegram{signedIn: true}
		logoutStarted := make(chan struct{})
		logoutRelease := make(chan struct{})

		dial := func(ctx context.Context, cr creds, store sessionStore, g *gate, updated func()) (client, error) {
			cl, err := f.dial(ctx, creds{cr.id, exampleHash}, store, g, updated)
			if err != nil {
				return nil, err
			}
			if _, isProbe := store.(*memSession); isProbe || cr.hash == exampleHash2 {
				return cl, nil
			}
			return &hookClient{
				client: cl,
				logOutFn: func(ctx context.Context) error {
					close(logoutStarted)
					<-logoutRelease
					return cl.LogOut(ctx)
				},
			}, nil
		}
		ctx, cancel := context.WithCancel(context.Background())
		c := newConn(sec, dial)
		done := make(chan struct{})
		go func() { defer close(done); c.Run(ctx) }()
		t.Cleanup(func() { cancel(); <-done })
		waitState(t, c, connector.StateOK)

		logoutDone := make(chan error, 1)
		go func() { logoutDone <- c.Logout(ctx) }()

		select {
		case <-logoutStarted:
		case <-time.After(3 * time.Second):
			t.Fatal("Logout never reached remote LogOut")
		}

		// Replace credentials while Logout is in flight.
		p, err := c.LoginStep(ctx, stepCredentials, map[string]string{"api_id": exampleID2, "api_hash": exampleHash2})
		if err != nil || p.Step != stepPhone {
			t.Fatalf("stepCredentials: %+v err=%v", p, err)
		}

		close(logoutRelease)
		if err := <-logoutDone; err != nil {
			t.Fatalf("Logout err: %v", err)
		}

		// New credentials must survive the stale Logout.
		if got := sec.stored(t); got.APIHash != exampleHash2 {
			t.Fatalf("stale Logout wiped new credentials: %+v", got)
		}
	})

	t.Run("in-flight SendCode and SignIn cannot resurrect state after Logout", func(t *testing.T) {
		quickPace(t)
		raw, _ := json.Marshal(stored{APIID: 1234567, APIHash: exampleHash})
		sec := &memSecrets{data: raw}
		f := &fakeTelegram{}

		sendStarted := make(chan struct{})
		sendRelease := make(chan struct{})
		signInStarted := make(chan struct{})
		signInRelease := make(chan struct{})

		dial := func(ctx context.Context, cr creds, store sessionStore, g *gate, updated func()) (client, error) {
			cl, err := f.dial(ctx, cr, store, g, updated)
			if err != nil {
				return nil, err
			}
			return &hookClient{
				client: cl,
				sendCodeFn: func(ctx context.Context, phone string) (string, string, error) {
					close(sendStarted)
					<-sendRelease
					return "hash-stale", "via", nil
				},
				signInFn: func(ctx context.Context, phone, code, hash string) (string, error) {
					close(signInStarted)
					<-signInRelease
					return "Alice", nil
				},
			}, nil
		}
		ctx, cancel := context.WithCancel(context.Background())
		c := newConn(sec, dial)
		done := make(chan struct{})
		go func() { defer close(done); c.Run(ctx) }()
		t.Cleanup(func() { cancel(); <-done })
		waitState(t, c, connector.StateNotSignedIn)

		// 1. SendCode racing with Logout must not resurrect c.pending.
		sendRes := make(chan error, 1)
		go func() {
			_, err := c.LoginStep(ctx, stepPhone, map[string]string{"phone": "+1 555 0100"})
			sendRes <- err
		}()
		<-sendStarted
		if err := c.Logout(ctx); err != nil {
			t.Fatalf("Logout during SendCode: %v", err)
		}
		close(sendRelease)
		if err := <-sendRes; err == nil {
			t.Fatal("stale SendCode after Logout succeeded instead of failing")
		}
		c.mu.Lock()
		pendingHash := c.pending.hash
		c.mu.Unlock()
		if pendingHash != "" {
			t.Fatalf("stale SendCode resurrected pending hash %q after Logout", pendingHash)
		}

		// 2. SignIn racing with Logout must not resurrect StateOK or Account.
		c.mu.Lock()
		c.st = stored{APIID: 1234567, APIHash: exampleHash}
		c.loaded = true
		c.gen++
		c.pending.phone, c.pending.hash = "+1 555 0100", "hash-1"
		c.mu.Unlock()
		c.kick()
		// Wait for Run to attach client, then set pending.gen via a fresh client read.
		for {
			c.mu.Lock()
			cl, gen := c.cl, c.gen
			if cl != nil {
				c.pending.gen = gen
				c.mu.Unlock()
				break
			}
			c.mu.Unlock()
			runtime.Gosched()
		}

		signRes := make(chan struct {
			p   connector.Prompt
			err error
		}, 1)
		go func() {
			p, err := c.LoginStep(ctx, stepCode, map[string]string{"code": "12345"})
			signRes <- struct {
				p   connector.Prompt
				err error
			}{p, err}
		}()
		<-signInStarted
		if err := c.Logout(ctx); err != nil {
			t.Fatalf("Logout during SignIn: %v", err)
		}
		close(signInRelease)
		got := <-signRes
		if got.err == nil || got.p.Done {
			t.Fatalf("stale SignIn after Logout returned %+v err=%v, want error", got.p, got.err)
		}
		if st := c.Status(ctx); st.State != connector.StateNotSignedIn || st.Account != "" {
			t.Fatalf("stale SignIn resurrected status after Logout: %+v", st)
		}
	})

	t.Run("Status does not block behind hub secrets Save", func(t *testing.T) {
		quickPace(t)
		sec := &blockingSecrets{
			saveStarted: make(chan struct{}, 1),
			saveRelease: make(chan struct{}),
		}
		f := &fakeTelegram{}
		c := newConn(sec, f.dial)
		c.loaded = true

		stepDone := make(chan error, 1)
		go func() {
			_, err := c.LoginStep(context.Background(), stepCredentials, map[string]string{"api_id": exampleID, "api_hash": exampleHash})
			stepDone <- err
		}()
		select {
		case <-sec.saveStarted:
		case <-time.After(3 * time.Second):
			t.Fatal("secrets.Save never started")
		}

		statusDone := make(chan connector.Status, 1)
		go func() { statusDone <- c.Status(context.Background()) }()
		select {
		case <-statusDone:
		case <-time.After(500 * time.Millisecond):
			close(sec.saveRelease)
			t.Fatal("Status blocked while secrets.Save was in flight")
		}
		close(sec.saveRelease)
		if err := <-stepDone; err != nil {
			t.Fatalf("stepCredentials: %v", err)
		}
	})

	t.Run("unknown step, canceled ctx, expired code, and waitClient abort on Logout", func(t *testing.T) {
		quickPace(t)
		raw, _ := json.Marshal(stored{APIID: 1234567, APIHash: exampleHash})
		sec := &memSecrets{data: raw}
		c := newConn(sec, func(ctx context.Context, _ creds, _ sessionStore, _ *gate, _ func()) (client, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		})

		// Unknown login step rejected immediately without waiting for waitClient.
		if _, err := c.LoginStep(context.Background(), "bogus_step", nil); err == nil {
			t.Fatal("unknown login step succeeded, want error")
		}

		// Canceled caller ctx is propagated instead of swallowed into a prompt.
		canceledCtx, cancel := context.WithCancel(context.Background())
		cancel()
		if _, err := c.LoginStep(canceledCtx, stepPhone, map[string]string{"phone": "+1 555 0100"}); !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled LoginStep(phone) err = %v, want context.Canceled", err)
		}
		if _, err := c.LoginStep(canceledCtx, stepCredentials, map[string]string{"api_id": exampleID, "api_hash": exampleHash}); !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled LoginStep(credentials) err = %v, want context.Canceled", err)
		}

		// waitClient wakes immediately on Logout instead of waiting connectWait.
		oldWait := connectWait
		connectWait = 30 * time.Second
		t.Cleanup(func() { connectWait = oldWait })

		waitErrCh := make(chan error, 1)
		waitPromptCh := make(chan connector.Prompt, 1)
		go func() {
			p, err := c.LoginStep(context.Background(), stepPhone, map[string]string{"phone": "+1 555 0100"})
			if err != nil {
				waitErrCh <- err
				return
			}
			waitPromptCh <- p
		}()
		// Wait until waitClient registers stateCh or Logout runs.
		for {
			c.mu.Lock()
			waiting := c.stateCh != nil
			c.mu.Unlock()
			if waiting {
				break
			}
			runtime.Gosched()
		}
		if err := c.Logout(context.Background()); err != nil {
			t.Fatalf("Logout: %v", err)
		}
		select {
		case p := <-waitPromptCh:
			if p.Step != stepCredentials {
				t.Fatalf("after Logout during waitClient, prompt = %+v, want credentials", p)
			}
		case err := <-waitErrCh:
			if err == nil {
				t.Fatal("nil error")
			}
		case <-time.After(2 * time.Second):
			t.Fatal("LoginStep hung in waitClient after Logout cleared credentials")
		}

		// PHONE_CODE_EXPIRED clears c.pending so stale hash cannot be reused.
		f := &fakeTelegram{}
		c2 := newConn(&memSecrets{data: raw}, func(ctx context.Context, cr creds, store sessionStore, g *gate, updated func()) (client, error) {
			cl, err := f.dial(ctx, cr, store, g, updated)
			if err != nil {
				return nil, err
			}
			return &hookClient{
				client: cl,
				signInFn: func(context.Context, string, string, string) (string, error) {
					return "", tgerr.New(400, "PHONE_CODE_EXPIRED")
				},
			}, nil
		})
		ctx2, cancel2 := context.WithCancel(context.Background())
		done2 := make(chan struct{})
		go func() { defer close(done2); c2.Run(ctx2) }()
		t.Cleanup(func() { cancel2(); <-done2 })
		waitState(t, c2, connector.StateNotSignedIn)
		if p, err := c2.LoginStep(ctx2, stepPhone, map[string]string{"phone": "+1 555 0100"}); err != nil || p.Step != stepCode {
			t.Fatalf("stepPhone: %+v %v", p, err)
		}
		if p, err := c2.LoginStep(ctx2, stepCode, map[string]string{"code": "12345"}); err != nil || p.Step != stepPhone {
			t.Fatalf("expired stepCode: %+v %v", p, err)
		}
		c2.mu.Lock()
		remHash := c2.pending.hash
		c2.mu.Unlock()
		if remHash != "" {
			t.Fatalf("PHONE_CODE_EXPIRED left stale pending hash %q", remHash)
		}
	})
}

// TestBoxEpochPreventsPostLogoutResurrectionAndZeroDialogRead verifies that
// in-flight Changes, Thread, Media, cliCall, and refreshInbox operations
// cannot resurrect dialogs, inbox contexts, peers, media locations, seen chats,
// or lastSync after Logout, and readContexts skips missing dialogs instead of
// issuing RPCs with a zero peer.
func TestBoxEpochPreventsPostLogoutResurrectionAndZeroDialogRead(t *testing.T) {
	t.Run("in-flight Changes cannot resurrect dialogs or lastSync after Logout", func(t *testing.T) {
		quickPace(t)
		now := time.Now()
		f := &fakeTelegram{
			signedIn: true,
			dialogs:  []dialog{{Peer: peer{Kind: 'u', ID: 1, Hash: 11}, Name: "Alice", Kind: "dm", Top: 3, TopAt: now, Unread: 1}},
			history:  map[string][]message{"u1": {{ID: 3, At: now, FromKey: "u1", From: "Alice", Type: "TEXT", Text: "hi"}}},
		}
		dialogsStarted := make(chan struct{})
		dialogsRelease := make(chan struct{})
		raw, _ := json.Marshal(stored{APIID: 1234567, APIHash: exampleHash, Session: []byte("example session")})
		sec := &memSecrets{data: raw}

		ctx, cancel := context.WithCancel(context.Background())
		c := newConn(sec, func(ctx context.Context, cr creds, store sessionStore, g *gate, updated func()) (client, error) {
			cl, err := f.dial(ctx, cr, store, g, updated)
			if err != nil {
				return nil, err
			}
			return &hookClient{
				client: cl,
				dialogsFn: func(ctx context.Context, limit int) ([]dialog, error) {
					close(dialogsStarted)
					<-dialogsRelease
					return cl.Dialogs(ctx, limit)
				},
			}, nil
		})
		done := make(chan struct{})
		go func() { defer close(done); c.Run(ctx) }()
		t.Cleanup(func() { cancel(); <-done })
		waitState(t, c, connector.StateOK)

		changesDone := make(chan struct{})
		go func() {
			defer close(changesDone)
			_, _, _, _ = c.Changes(ctx, "", 10)
		}()
		<-dialogsStarted

		if err := c.Logout(ctx); err != nil {
			t.Fatalf("Logout: %v", err)
		}
		close(dialogsRelease)
		<-changesDone

		if things, _ := c.Collect(ctx); len(things) != 0 {
			t.Fatalf("stale Changes resurrected inbox things after Logout: %+v", things)
		}
		if st := c.Status(ctx); !st.LastSync.IsZero() {
			t.Fatalf("stale Changes resurrected LastSync after Logout: %+v", st)
		}
	})

	t.Run("in-flight Thread cannot resurrect peers, locs, or seen chats after Logout", func(t *testing.T) {
		quickPace(t)
		now := time.Now()
		f := &fakeTelegram{
			signedIn: true,
			dialogs:  []dialog{{Peer: peer{Kind: 'u', ID: 1, Hash: 11}, Name: "Alice", Kind: "dm", Top: 3, TopAt: now}},
			history:  map[string][]message{"u1": {{ID: 3, At: now, FromKey: "u1", From: "Alice", Type: "TEXT", Text: "hi"}}},
			media:    map[string]*pageMedia{"u1/3": {Kind: "image", Mime: "image/jpeg", Full: &fileLoc{key: "p3", mime: "image/jpeg", dc: 2}}},
		}
		pageStarted := make(chan struct{})
		pageRelease := make(chan struct{})
		raw, _ := json.Marshal(stored{APIID: 1234567, APIHash: exampleHash, Session: []byte("example session")})
		sec := &memSecrets{data: raw}

		ctx, cancel := context.WithCancel(context.Background())
		c := newConn(sec, func(ctx context.Context, cr creds, store sessionStore, g *gate, updated func()) (client, error) {
			cl, err := f.dial(ctx, cr, store, g, updated)
			if err != nil {
				return nil, err
			}
			return &hookClient{
				client: cl,
				pageFn: func(ctx context.Context, d dialog, before, limit int) ([]pageMessage, map[string]peer, error) {
					close(pageStarted)
					<-pageRelease
					return cl.Page(ctx, d, before, limit)
				},
			}, nil
		})
		done := make(chan struct{})
		go func() { defer close(done); c.Run(ctx) }()
		t.Cleanup(func() { cancel(); <-done })
		waitState(t, c, connector.StateOK)
		c.noteDialogs(f.dialogs)

		threadDone := make(chan struct{})
		go func() {
			defer close(threadDone)
			_, _ = c.Thread(ctx, "u1", "", 10)
		}()
		<-pageStarted

		if err := c.Logout(ctx); err != nil {
			t.Fatalf("Logout: %v", err)
		}
		close(pageRelease)
		<-threadDone

		c.box.mu.Lock()
		nPeers, nLocs, nSeen, nDCs := len(c.box.peers), len(c.box.locs), len(c.box.seen), len(c.box.photoDCs)
		c.box.mu.Unlock()
		if nPeers != 0 || nLocs != 0 || nSeen != 0 || nDCs != 0 {
			t.Fatalf("stale Thread resurrected caches after Logout: peers=%d locs=%d seen=%d photoDCs=%d", nPeers, nLocs, nSeen, nDCs)
		}
	})

	t.Run("readContexts skips missing dialog instead of issuing zero-peer RPC", func(t *testing.T) {
		quickPace(t)
		now := time.Now()
		f := &fakeTelegram{
			signedIn: true,
			dialogs:  []dialog{{Peer: peer{Kind: 'u', ID: 1, Hash: 11}, Name: "Alice", Kind: "dm", Top: 3, TopAt: now, Unread: 1}},
			history:  map[string][]message{"u1": {{ID: 3, At: now, FromKey: "u1", From: "Alice", Type: "TEXT", Text: "hi"}}},
		}
		var zeroPeerCalls atomic.Int32
		c := newConn(&memSecrets{}, nil)
		baseCl, _ := f.dial(context.Background(), creds{1, exampleHash}, &memSession{}, c.gate, func() {})
		hcl := &hookClient{
			client: baseCl,
			olderFn: func(ctx context.Context, d dialog, before int, until time.Time, limit int) ([]message, error) {
				if d.Peer.ID == 0 || d.Peer.Kind == 0 {
					zeroPeerCalls.Add(1)
				}
				return baseCl.Older(ctx, d, before, until, limit)
			},
		}
		c.mu.Lock()
		c.cl = hcl
		c.mu.Unlock()

		// Populate two unread DMs; while reading context for the first one,
		// remove the second dialog from c.box.dialogs.
		c.noteDialogs([]dialog{
			{Peer: peer{Kind: 'u', ID: 1, Hash: 11}, Name: "Alice", Kind: "dm", Top: 3, TopAt: now, Unread: 1},
			{Peer: peer{Kind: 'u', ID: 2, Hash: 22}, Name: "Bob", Kind: "dm", Top: 4, TopAt: now, Unread: 1},
		})
		hcl.olderFn = func(ctx context.Context, d dialog, before int, until time.Time, limit int) ([]message, error) {
			if d.Peer.ID == 0 || d.Peer.Kind == 0 {
				zeroPeerCalls.Add(1)
			}
			if d.Peer.ID == 1 {
				// Remove Bob's dialog before the next iteration of readContexts.
				c.box.mu.Lock()
				c.box.dialogs = c.box.dialogs[:1]
				c.box.mu.Unlock()
			}
			return baseCl.Older(ctx, d, before, until, limit)
		}

		c.readContexts(context.Background(), hcl)
		if n := zeroPeerCalls.Load(); n != 0 {
			t.Fatalf("readContexts issued %d RPC(s) with zero peer after dialog disappeared", n)
		}
	})
}

// TestDCPoolsPanicRecoveryAndCloseCancelsOpen verifies that a panic inside
// dcPools.open cleans up the pending slot without deadlocking waiters, and
// dcPools.close cancels in-flight open contexts promptly.
func TestDCPoolsPanicRecoveryAndCloseCancelsOpen(t *testing.T) {
	t.Run("panic in open unblocks waiters and allows retry", func(t *testing.T) {
		started := make(chan struct{})
		release := make(chan struct{})
		var opens atomic.Int32
		inv := &closingInvoker{}

		pools := &dcPools{
			gate: newGate(),
			open: func(context.Context, int) (tg.Invoker, error) {
				if opens.Add(1) == 1 {
					close(started)
					<-release
					panic("boom in dc open")
				}
				return inv, nil
			},
		}

		firstCh := make(chan error, 1)
		go func() {
			defer func() {
				if r := recover(); r != nil {
					firstCh <- fmt.Errorf("uncaught panic: %v", r)
				}
			}()
			_, err := pools.get(context.Background(), 4)
			firstCh <- err
		}()
		<-started

		waiterCh := make(chan error, 1)
		go func() {
			_, err := pools.get(context.Background(), 4)
			waiterCh <- err
		}()
		for {
			pools.mu.Lock()
			p := pools.pools[4]
			attached := p != nil && p.waiters == 1
			pools.mu.Unlock()
			if attached {
				break
			}
			runtime.Gosched()
		}
		close(release)

		select {
		case err := <-firstCh:
			if err == nil || strings.Contains(err.Error(), "uncaught panic") {
				t.Fatalf("first get err = %v, want recovered error", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("first get timed out")
		}
		select {
		case err := <-waiterCh:
			if err == nil {
				t.Fatal("waiter succeeded after open panic")
			}
		case <-time.After(2 * time.Second):
			t.Fatal("waiter deadlocked after open panic")
		}

		// Subsequent call must be able to open a fresh pool.
		got, err := pools.get(context.Background(), 4)
		if err != nil || got == nil {
			t.Fatalf("retry after panic failed: inv=%v err=%v", got, err)
		}
		pools.close()
	})

	t.Run("close cancels in-flight open context", func(t *testing.T) {
		started := make(chan struct{})
		openCanceled := make(chan struct{})

		pools := &dcPools{
			gate: newGate(),
			open: func(ctx context.Context, _ int) (tg.Invoker, error) {
				close(started)
				<-ctx.Done()
				close(openCanceled)
				return nil, ctx.Err()
			},
		}

		errCh := make(chan error, 1)
		go func() {
			_, err := pools.get(context.Background(), 4)
			errCh <- err
		}()
		<-started

		pools.close()
		select {
		case <-openCanceled:
		case <-time.After(2 * time.Second):
			t.Fatal("dcPools.close did not cancel in-flight open context")
		}
		if err := <-errCh; err == nil {
			t.Fatal("expected error from canceled open")
		}
	})
}

// TestWatchDoesNotNotifyAfterCancelDuringRefresh verifies Watch does not fire
// changed(ScopeInbox) after its context is canceled while refreshInbox runs.
func TestWatchDoesNotNotifyAfterCancelDuringRefresh(t *testing.T) {
	quickPace(t)
	oldSettle := newsSettle
	newsSettle = time.Millisecond
	t.Cleanup(func() { newsSettle = oldSettle })

	f := &fakeTelegram{signedIn: true}
	c := newConn(&memSecrets{}, nil)
	ctx, cancel := context.WithCancel(context.Background())

	baseCl, _ := f.dial(ctx, creds{1, exampleHash}, &memSession{}, c.gate, func() {})
	c.cl = &hookClient{
		client: baseCl,
		dialogsFn: func(dctx context.Context, limit int) ([]dialog, error) {
			cancel()
			return nil, dctx.Err()
		},
	}

	var inboxNotified atomic.Bool
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = c.Watch(ctx, func(scope connector.Scope) {
			if scope == connector.ScopeInbox {
				inboxNotified.Store(true)
			}
		})
	}()
	c.updated()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Watch did not exit after cancel")
	}
	if inboxNotified.Load() {
		t.Fatal("Watch called changed(ScopeInbox) after context was canceled")
	}
}

// TestConnLifecycleProperty is a bounded seeded concurrent state-machine
// property test with anti-vacuity transition coverage gates covering
// credentials switching, login steps, logout, disconnects, late session
// flushes, and concurrent box/archive/inbox/thread/send operations.
func TestConnLifecycleProperty(t *testing.T) {
	quickPace(t)

	const (
		numSeeds     = 4
		stepsPerSeed = 40
	)

	var (
		covCredsSwitch    atomic.Int64
		covLoginComplete  atomic.Int64
		covLogout         atomic.Int64
		covStaleStore     atomic.Int64
		covStaleLoad      atomic.Int64
		covDisconnect     atomic.Int64
		covBoxOps         atomic.Int64
		covPostLogoutZero atomic.Int64
	)

	hashes := []string{exampleHash, exampleHash2}
	ids := []string{exampleID, exampleID2}

	for seed := uint64(1); seed <= numSeeds; seed++ {
		rng := rand.New(rand.NewPCG(seed, seed*31+7))

		sec := &memSecrets{}
		var (
			staleMu    sync.Mutex
			oldStores  []sessionStore
			activeCanc context.CancelFunc
		)

		f := &fakeTelegram{
			dialogs: []dialog{
				{Peer: peer{Kind: 'u', ID: 1, Hash: 11}, Name: "Alice", Kind: "dm", Top: 3, TopAt: time.Now(), Unread: 1},
				{Peer: peer{Kind: 'c', ID: 2, Hash: 22}, Name: "Team", Kind: "group", Top: 12, TopAt: time.Now(), Mentions: 1},
			},
			history: map[string][]message{
				"u1": {{ID: 3, At: time.Now(), FromKey: "u1", From: "Alice", Type: "TEXT", Text: "hello"}},
				"c2": {{ID: 12, At: time.Now(), FromKey: "u1", From: "Alice", Type: "TEXT", Text: "@me", Mentioned: true}},
			},
		}

		dial := func(ctx context.Context, cr creds, store sessionStore, g *gate, updated func()) (client, error) {
			// Accept both test API hashes in fakeTelegram's Check.
			dctx, dcancel := context.WithCancel(ctx)
			cl, err := f.dial(dctx, creds{cr.id, exampleHash}, store, g, updated)
			if err != nil {
				dcancel()
				return nil, err
			}
			if _, isProbe := store.(*memSession); !isProbe {
				staleMu.Lock()
				oldStores = append(oldStores, store)
				if len(oldStores) > 8 {
					oldStores = oldStores[len(oldStores)-8:]
				}
				activeCanc = dcancel
				staleMu.Unlock()
			} else {
				go func() { <-ctx.Done(); dcancel() }()
			}
			return cl, nil
		}

		ctx, cancel := context.WithCancel(context.Background())
		c := newConn(sec, dial)
		runDone := make(chan struct{})
		go func() { defer close(runDone); c.Run(ctx) }()

		checkInvariants := func(step int) {
			t.Helper()
			c.mu.Lock()
			st := c.st
			status := c.status
			pending := c.pending
			gen := c.gen
			lastSync := c.lastSync
			c.mu.Unlock()

			// Invariant 1: Never StateOK without valid credentials.
			if status.State == connector.StateOK && !st.hasCredentials() {
				t.Fatalf("seed=%d step=%d: StateOK without credentials: status=%+v st=%+v", seed, step, status, st)
			}
			// Invariant 2: Pending hash must never belong to a stale generation or exist without creds.
			if pending.hash != "" && (!st.hasCredentials() || pending.gen != gen) {
				t.Fatalf("seed=%d step=%d: stale pending hash=%q pendingGen=%d curGen=%d hasCreds=%v",
					seed, step, pending.hash, pending.gen, gen, st.hasCredentials())
			}
			// Invariant 3: When signed out (no credentials), Status.Account, LastSync, and box caches must be empty.
			if !st.hasCredentials() {
				if status.Account != "" || !lastSync.IsZero() {
					t.Fatalf("seed=%d step=%d: residual account/lastSync while signed out: status=%+v lastSync=%v",
						seed, step, status, lastSync)
				}
				c.box.mu.Lock()
				boxCount := len(c.box.dialogs) + len(c.box.contexts) + len(c.box.marks) +
					len(c.box.seen) + len(c.box.peers) + len(c.box.locs) + len(c.box.members) + len(c.box.photoDCs)
				c.box.mu.Unlock()
				if boxCount != 0 {
					t.Fatalf("seed=%d step=%d: non-empty box (%d entries) while signed out", seed, step, boxCount)
				}
				covPostLogoutZero.Add(1)
			}
			// Invariant 4: Persisted secrets APIHash must match in-memory credentials.
			persisted := sec.stored(t)
			if persisted.APIHash != st.APIHash || persisted.APIID != st.APIID {
				t.Fatalf("seed=%d step=%d: memory/storage divergence mem=%+v persisted=%+v", seed, step, st, persisted)
			}
		}

		for step := range stepsPerSeed {
			op := rng.IntN(8)
			switch op {
			case 0: // Switch credentials
				idx := rng.IntN(len(hashes))
				p, err := c.LoginStep(ctx, stepCredentials, map[string]string{"api_id": ids[idx], "api_hash": hashes[idx]})
				if err != nil || p.Step != stepPhone {
					t.Fatalf("seed=%d step=%d stepCredentials: %+v %v", seed, step, p, err)
				}
				covCredsSwitch.Add(1)
			case 1: // Complete phone + code sign-in if credentials exist
				c.mu.Lock()
				hasCreds := c.st.hasCredentials()
				c.mu.Unlock()
				if hasCreds {
					p, err := c.LoginStep(ctx, stepPhone, map[string]string{"phone": "+1 555 0100"})
					if err == nil && p.Step == stepCode {
						p2, err2 := c.LoginStep(ctx, stepCode, map[string]string{"code": "12345"})
						if err2 == nil && p2.Done {
							covLoginComplete.Add(1)
						}
					}
				}
			case 2: // Logout
				if err := c.Logout(ctx); err != nil {
					t.Fatalf("seed=%d step=%d Logout: %v", seed, step, err)
				}
				covLogout.Add(1)
			case 3: // Stale StoreSession from an older generation
				staleMu.Lock()
				var stale sessionStore
				if len(oldStores) > 1 {
					stale = oldStores[0]
				}
				staleMu.Unlock()
				if stale != nil {
					before := sec.stored(t)
					_ = stale.StoreSession(ctx, []byte(fmt.Sprintf("stale-%d-%d", seed, step)))
					after := sec.stored(t)
					if string(after.Session) == fmt.Sprintf("stale-%d-%d", seed, step) && before.APIHash != "" {
						// Verify it did NOT overwrite a newer generation.
						c.mu.Lock()
						fs, ok := stale.(fencedSession)
						genNow := c.gen
						c.mu.Unlock()
						if ok && fs.gen != genNow {
							t.Fatalf("seed=%d step=%d: stale session (gen %d) overwrote gen %d", seed, step, fs.gen, genNow)
						}
					}
					covStaleStore.Add(1)
				}
			case 4: // Stale LoadSession from an older generation
				staleMu.Lock()
				var stale sessionStore
				if len(oldStores) > 1 {
					stale = oldStores[0]
				}
				staleMu.Unlock()
				if stale != nil {
					_, _ = stale.LoadSession(ctx)
					covStaleLoad.Add(1)
				}
			case 5: // Simulate network disconnect of active client
				staleMu.Lock()
				canc := activeCanc
				staleMu.Unlock()
				if canc != nil {
					canc()
					covDisconnect.Add(1)
				}
			case 6: // Concurrent archive + inbox + thread + cli operations racing with Logout
				var wg sync.WaitGroup
				wg.Go(func() { _, _, _, _ = c.Changes(ctx, "", 5) })
				wg.Go(func() { c.refreshInbox(ctx) })
				wg.Go(func() { _, _ = c.Thread(ctx, "u1", "", 10) })
				wg.Go(func() { _, _ = c.Call(ctx, "telegram_list_chats", nil) })
				if rng.IntN(2) == 0 {
					wg.Go(func() { _ = c.Logout(ctx) })
				}
				wg.Wait()
				covBoxOps.Add(1)
			case 7: // Status & Collect read-only queries
				_ = c.Status(ctx)
				_, _ = c.Collect(ctx)
			}
			checkInvariants(step)
		}

		// Final quiescence check after explicit Logout.
		if err := c.Logout(ctx); err != nil {
			t.Fatalf("seed=%d final Logout: %v", seed, err)
		}
		checkInvariants(stepsPerSeed)

		cancel()
		<-runDone
	}

	// Anti-vacuity gates: every critical transition must have executed.
	for _, gateCheck := range []struct {
		name  string
		count int64
	}{
		{"credentials_switch", covCredsSwitch.Load()},
		{"login_complete", covLoginComplete.Load()},
		{"logout", covLogout.Load()},
		{"stale_store", covStaleStore.Load()},
		{"stale_load", covStaleLoad.Load()},
		{"disconnect", covDisconnect.Load()},
		{"concurrent_box_ops", covBoxOps.Load()},
		{"post_logout_empty_check", covPostLogoutZero.Load()},
	} {
		if gateCheck.count == 0 {
			t.Errorf("anti-vacuity failure: transition %q never executed", gateCheck.name)
		}
	}
}
