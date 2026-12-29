package app_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/hub/push/app"
	"github.com/nwverse/persona/server/internal/webpush"
	"github.com/nwverse/persona/server/internal/webpush/webpushtest"
)

type webPushMemStore struct {
	mu           sync.Mutex
	values       map[string]json.RawMessage
	writes       map[string]int
	failNextPut  bool
	onPut        func(key string, raw json.RawMessage) error
	blueGreenKey *webpush.Keys // if set, replaces stored VAPID key after first PutSetting
}

func newWebPushMemStore() *webPushMemStore {
	return &webPushMemStore{
		values: map[string]json.RawMessage{},
		writes: map[string]int{},
	}
}

func (s *webPushMemStore) Setting(_ context.Context, key string, out any) (bool, error) {
	s.mu.Lock()
	raw, ok := s.values[key]
	s.mu.Unlock()
	if !ok {
		return false, nil
	}
	return true, json.Unmarshal(raw, out)
}

func (s *webPushMemStore) PutSetting(_ context.Context, key string, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	s.mu.Lock()
	hook := s.onPut
	if s.failNextPut {
		s.failNextPut = false
		s.mu.Unlock()
		return errors.New("synthetic store failure")
	}
	s.mu.Unlock()
	if hook != nil {
		if err := hook(key, raw); err != nil {
			return err
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.writes[key]++
	if key == app.WebPushKeysSetting && s.blueGreenKey != nil {
		winner, err := json.Marshal(*s.blueGreenKey)
		if err != nil {
			return err
		}
		s.values[key] = winner
		return nil
	}
	s.values[key] = raw
	return nil
}

func (s *webPushMemStore) writeCount(key string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.writes[key]
}

type hookQuiescer struct {
	mu          sync.Mutex
	paused      bool
	inflight    int
	onPauseHook func()
}

func (q *hookQuiescer) gate() app.WriteGate {
	return app.NewWriteGate(
		nil,
		func(onPaused func()) bool {
			q.mu.Lock()
			if q.paused {
				hook := q.onPauseHook
				q.mu.Unlock()
				if hook != nil {
					hook()
				}
				q.mu.Lock()
				if onPaused != nil {
					onPaused()
				}
				q.mu.Unlock()
				return false
			}
			q.inflight++
			q.mu.Unlock()
			return true
		},
		func() {
			q.mu.Lock()
			q.inflight--
			q.mu.Unlock()
		},
	)
}

func (q *hookQuiescer) pause() {
	q.mu.Lock()
	q.paused = true
	q.mu.Unlock()
}

func (q *hookQuiescer) resume() {
	q.mu.Lock()
	q.paused = false
	q.mu.Unlock()
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (fn roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return fn(r) }

type recordedPost struct {
	path   string
	body   []byte
	status int
}

type mockTransport struct {
	mu       sync.Mutex
	statuses []int
	holds    map[string]chan struct{}
	got      chan recordedPost
}

func newMockTransport() *mockTransport {
	return &mockTransport{got: make(chan recordedPost, 32)}
}

func (m *mockTransport) answer(statuses ...int) {
	m.mu.Lock()
	m.statuses = append(m.statuses, statuses...)
	m.mu.Unlock()
}

func (m *mockTransport) hold(path string) chan struct{} {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.holds == nil {
		m.holds = map[string]chan struct{}{}
	}
	ch := make(chan struct{})
	m.holds[path] = ch
	return ch
}

func (m *mockTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	status := http.StatusCreated
	if len(m.statuses) > 0 {
		status, m.statuses = m.statuses[0], m.statuses[1:]
	}
	hold := m.holds[r.URL.Path]
	delete(m.holds, r.URL.Path)
	m.mu.Unlock()
	m.got <- recordedPost{path: r.URL.Path, body: body, status: status}
	if hold != nil {
		select {
		case <-hold:
		case <-r.Context().Done():
			return nil, r.Context().Err()
		}
	}
	msg := ""
	if status >= 400 {
		msg = "refused"
	}
	return &http.Response{
		StatusCode: status,
		Body:       io.NopCloser(strings.NewReader(msg)),
		Header:     http.Header{},
		Request:    r,
	}, nil
}

func (m *mockTransport) next(t *testing.T) recordedPost {
	t.Helper()
	select {
	case p := <-m.got:
		return p
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for push POST")
		return recordedPost{}
	}
}

func openTitle(t *testing.T, b *webpushtest.Browser, p recordedPost) string {
	t.Helper()
	plain, err := b.Open(p.body)
	if err != nil {
		t.Fatalf("open push: %v", err)
	}
	var msg map[string]any
	if err := json.Unmarshal(plain, &msg); err != nil {
		t.Fatalf("unmarshal push: %v", err)
	}
	title, _ := msg["title"].(string)
	return title
}

func newBrowser(t *testing.T, path string) *webpushtest.Browser {
	t.Helper()
	b, err := webpushtest.NewBrowser("https://push.example.test" + path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func allowTestEndpoint(endpoint string) (string, error) {
	return "push.example.test", nil
}

func TestWebPusherVAPIDKeyPauseDeferralAndBlueGreenWinner(t *testing.T) {
	t.Run("paused key creation defers first dispatch and replays on resume", func(t *testing.T) {
		store := newWebPushMemStore()
		var q hookQuiescer
		tr := newMockTransport()

		w := app.NewWebPusher(app.WebPusherConfig{
			Store:         func() app.WebPushStore { return store },
			WriteGate:     q.gate,
			Client:        &http.Client{Transport: tr},
			CheckEndpoint: allowTestEndpoint,
			RetryWaits:    []time.Duration{},
		})

		b := newBrowser(t, "/first")
		sub := app.Subscription{Device: "web-1", Endpoint: b.Sub.Endpoint, P256DH: b.Sub.P256DH, Auth: b.Sub.Auth}
		if err := w.Subscribe(sub); err != nil {
			t.Fatal(err)
		}
		sub, _ = w.Get("web-1")

		sentCh := make(chan error, 4)
		w.SetOnSent(func(_ string, _ int, err error) { sentCh <- err })

		// Pause writes: direct Key must fail without writing, and Dispatch must defer cleanly.
		enteredPause := make(chan struct{})
		var once sync.Once
		q.onPauseHook = func() { once.Do(func() { close(enteredPause) }) }
		q.pause()

		if _, err := w.Key(context.Background()); err == nil {
			t.Fatal("Key succeeded while writes were paused")
		}
		if store.writeCount(app.WebPushKeysSetting) != 0 {
			t.Fatalf("VAPID key writes while paused = %d, want 0", store.writeCount(app.WebPushKeysSetting))
		}

		// Reset hook for the deferred dispatch.
		enteredPause = make(chan struct{})
		once = sync.Once{}
		q.onPauseHook = func() { once.Do(func() { close(enteredPause) }) }

		w.Dispatch(sub, []byte(`{"v":1,"title":"first-deferred"}`), webpush.Message{TTL: time.Minute})
		select {
		case <-enteredPause:
		case <-time.After(3 * time.Second):
			t.Fatal("dispatch did not reach paused write gate")
		}

		// Synchronize until the deferred entry is visible in pendingPushes using the quiescer lock.
		q.mu.Lock()
		q.mu.Unlock()
		if got := w.PendingPushCount(); got != 1 {
			t.Fatalf("PendingPushCount = %d, want 1", got)
		}
		if store.writeCount(app.WebPushKeysSetting) != 0 {
			t.Fatalf("VAPID key written while paused: %d", store.writeCount(app.WebPushKeysSetting))
		}
		if d := w.Delivery("web-1"); d.FailedAt != nil || d.Error != "" {
			t.Fatalf("paused deferral recorded failure: %+v", d)
		}

		// Resume writes before ResumeWrites and dispatch a second push to verify FIFO ordering.
		q.onPauseHook = nil
		q.resume()
		w.Dispatch(sub, []byte(`{"v":1,"title":"second-after-resume"}`), webpush.Message{TTL: time.Minute})

		w.ResumeWrites()

		first := openTitle(t, b, tr.next(t))
		second := openTitle(t, b, tr.next(t))
		if first != "first-deferred" || second != "second-after-resume" {
			t.Fatalf("delivery order = [%q, %q], want [first-deferred, second-after-resume]", first, second)
		}
		for range 2 {
			select {
			case err := <-sentCh:
				if err != nil {
					t.Fatalf("sent err = %v, want nil", err)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("timed out waiting for sent callback")
			}
		}
		if store.writeCount(app.WebPushKeysSetting) != 1 {
			t.Fatalf("VAPID key writes = %d, want 1", store.writeCount(app.WebPushKeysSetting))
		}
		if got := w.ActiveQueueCount(); got != 0 {
			t.Fatalf("ActiveQueueCount = %d, want 0", got)
		}
	})

	t.Run("blue-green stored key wins on readback and persists across restart", func(t *testing.T) {
		winner, err := webpush.NewKeys()
		if err != nil {
			t.Fatal(err)
		}
		store := newWebPushMemStore()
		store.blueGreenKey = &winner

		w := app.NewWebPusher(app.WebPusherConfig{
			Store: func() app.WebPushStore { return store },
		})
		got, err := w.Key(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if got != winner {
			t.Fatalf("Key() = %+v, want blue-green stored winner %+v", got, winner)
		}
		if w.CurrentKey() != winner.Public {
			t.Fatalf("CurrentKey() = %q, want %q", w.CurrentKey(), winner.Public)
		}

		reloaded := app.NewWebPusher(app.WebPusherConfig{
			Store: func() app.WebPushStore { return store },
		})
		if reloaded.CurrentKey() != winner.Public {
			t.Fatalf("reloaded CurrentKey() = %q, want %q", reloaded.CurrentKey(), winner.Public)
		}
	})
}

func TestWebPusherSubscribeOverwriteEvictionAndRevocationRollback(t *testing.T) {
	store := newWebPushMemStore()
	var revokedMu sync.Mutex
	revoked := map[string]bool{}
	isRevoked := func(c string) bool {
		revokedMu.Lock()
		defer revokedMu.Unlock()
		return revoked[c]
	}
	markRevoked := func(c string) {
		revokedMu.Lock()
		revoked[c] = true
		revokedMu.Unlock()
	}

	base := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
	w := app.NewWebPusher(app.WebPusherConfig{
		Store:     func() app.WebPushStore { return store },
		IsRevoked: isRevoked,
		Now:       func() time.Time { return base },
	})

	// Seed WebPushMax valid subscriptions.
	for i := range app.WebPushMax {
		ts := base.Add(time.Duration(i) * time.Minute)
		w.SetClock(func() time.Time { return ts })
		if err := w.Subscribe(app.Subscription{
			Device:     fmt.Sprintf("web-%02d", i),
			Credential: fmt.Sprintf("cred-%02d", i),
			Endpoint:   fmt.Sprintf("https://push.example.test/sub-%02d", i),
		}); err != nil {
			t.Fatalf("seed %d: %v", i, err)
		}
	}

	// Ownership guard refuses another credential without presenting the endpoint.
	if err := w.Subscribe(app.Subscription{
		Device:     "web-00",
		Credential: "cred-other",
		Endpoint:   "https://push.example.test/different",
	}); !errors.Is(err, app.ErrWebPushOwned) {
		t.Fatalf("overwrite by another credential err = %v, want ErrWebPushOwned", err)
	}

	// Revocation racing with in-flight PutSetting must roll back and preserve web-00.
	w.SetClock(func() time.Time { return base.Add(time.Hour) })
	putEntered := make(chan struct{})
	releasePut := make(chan struct{})
	var enterOnce sync.Once
	store.mu.Lock()
	store.onPut = func(key string, _ json.RawMessage) error {
		if key == app.WebPushSubsSetting {
			enterOnce.Do(func() { close(putEntered) })
			<-releasePut
		}
		return nil
	}
	store.mu.Unlock()

	errCh := make(chan error, 1)
	go func() {
		errCh <- w.Subscribe(app.Subscription{
			Device:     "web-inflight",
			Credential: "cred-inflight",
			Endpoint:   "https://push.example.test/inflight",
		})
	}()

	select {
	case <-putEntered:
	case <-time.After(3 * time.Second):
		t.Fatal("Subscribe did not enter PutSetting")
	}

	markRevoked("cred-inflight")
	store.mu.Lock()
	store.onPut = nil
	store.mu.Unlock()
	close(releasePut)

	select {
	case err := <-errCh:
		if !errors.Is(err, app.ErrCredentialRevoked) {
			t.Fatalf("in-flight Subscribe err = %v, want ErrCredentialRevoked", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Subscribe did not return")
	}

	if _, ok := w.Get("web-inflight"); ok {
		t.Fatal("revoked subscription leaked into memory")
	}
	if _, ok := w.Get("web-00"); !ok {
		t.Fatal("oldest subscription web-00 lost after rolled-back eviction")
	}
	if got := len(w.List()); got != app.WebPushMax {
		t.Fatalf("len(List) = %d, want %d", got, app.WebPushMax)
	}
	var persisted []app.Subscription
	if ok, err := store.Setting(context.Background(), app.WebPushSubsSetting, &persisted); err != nil || !ok {
		t.Fatalf("read persisted subs: ok=%v err=%v", ok, err)
	}
	if len(persisted) != app.WebPushMax {
		t.Fatalf("persisted count = %d, want %d", len(persisted), app.WebPushMax)
	}
	for _, s := range persisted {
		if s.Device == "web-inflight" {
			t.Fatal("revoked subscription remained in persisted store after rollback")
		}
	}
}

func TestWebPusherQueueReleasesOnPauseDropWithoutDeadlock(t *testing.T) {
	store := newWebPushMemStore()
	var q hookQuiescer
	tr := newMockTransport()

	w := app.NewWebPusher(app.WebPusherConfig{
		Store:         func() app.WebPushStore { return store },
		WriteGate:     q.gate,
		Client:        &http.Client{Transport: tr},
		CheckEndpoint: allowTestEndpoint,
		RetryWaits:    []time.Duration{},
	})

	b := newBrowser(t, "/race-drop")
	sub1 := app.Subscription{Device: "web-race", Credential: "cred-1", Endpoint: b.Sub.Endpoint, P256DH: b.Sub.P256DH, Auth: b.Sub.Auth}
	if err := w.Subscribe(sub1); err != nil {
		t.Fatal(err)
	}
	sub1, _ = w.Get("web-race")

	retired := make(chan struct{}, 2)
	delivered := make(chan error, 2)
	w.SetOnSent(func(_ string, _ int, err error) {
		if errors.Is(err, app.ErrWebPushRetired) {
			retired <- struct{}{}
			return
		}
		delivered <- err
	})

	// Hold the stale dispatch inside the pause gate before onPaused runs, revoke cred-1,
	// and re-subscribe cred-2 at the same endpoint.
	inPause := make(chan struct{})
	releasePause := make(chan struct{})
	var once sync.Once
	q.onPauseHook = func() {
		once.Do(func() {
			close(inPause)
			<-releasePause
		})
	}
	q.pause()

	w.Dispatch(sub1, []byte(`{"v":1,"title":"stale"}`), webpush.Message{TTL: time.Minute})
	select {
	case <-inPause:
	case <-time.After(3 * time.Second):
		t.Fatal("stale dispatch did not enter pause gate")
	}

	w.SignedOut("cred-1")
	sub2 := sub1
	sub2.Credential = "cred-2"
	if err := w.Subscribe(sub2); err != nil {
		t.Fatal(err)
	}
	sub2, _ = w.Get("web-race")

	// Release pause hook: stale dispatch must NOT enqueue into pendingPushes and MUST close
	// its done channel and clear tails so cred-2's dispatch does not deadlock behind it.
	q.onPauseHook = nil
	close(releasePause)

	select {
	case <-retired:
	case <-time.After(3 * time.Second):
		t.Fatal("stale dispatch dropped during pause did not emit ErrWebPushRetired")
	}
	if got := w.PendingPushCount(); got != 0 {
		t.Fatalf("PendingPushCount = %d, want 0", got)
	}
	if store.writeCount(app.WebPushKeysSetting) != 0 {
		t.Fatalf("VAPID key writes = %d, want 0", store.writeCount(app.WebPushKeysSetting))
	}

	q.resume()
	w.ResumeWrites()
	w.Dispatch(sub2, []byte(`{"v":1,"title":"unblocked"}`), webpush.Message{TTL: time.Minute})

	if title := openTitle(t, b, tr.next(t)); title != "unblocked" {
		t.Fatalf("delivered title = %q, want unblocked", title)
	}
	select {
	case err := <-delivered:
		if err != nil {
			t.Fatalf("cred-2 delivery err = %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("cred-2 delivery did not complete (queue head deadlocked)")
	}
	if got := w.ActiveQueueCount(); got != 0 {
		t.Fatalf("ActiveQueueCount = %d, want 0", got)
	}
}

func TestWebPusherGoneDeferredForgetAndSignedOutRace(t *testing.T) {
	t.Run("410 Gone while paused replays on resume and drops unchanged subscription", func(t *testing.T) {
		store := newWebPushMemStore()
		var q hookQuiescer
		tr := newMockTransport()
		w := app.NewWebPusher(app.WebPusherConfig{
			Store:         func() app.WebPushStore { return store },
			WriteGate:     q.gate,
			Client:        &http.Client{Transport: tr},
			CheckEndpoint: allowTestEndpoint,
			RetryWaits:    []time.Duration{},
		})
		keys, err := w.Key(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		b := newBrowser(t, "/gone-deferred")
		if err := w.Subscribe(app.Subscription{
			Device: "web-gone", Credential: "cred-1", Endpoint: b.Sub.Endpoint, P256DH: b.Sub.P256DH, Auth: b.Sub.Auth, Key: keys.Public,
		}); err != nil {
			t.Fatal(err)
		}
		sub, _ := w.Get("web-gone")

		q.pause()
		tr.answer(http.StatusGone)
		status, err := w.Push(context.Background(), sub, []byte(`{"v":1,"title":"bye"}`), webpush.Message{TTL: time.Minute})
		if status != http.StatusGone || err == nil {
			t.Fatalf("Push(410) = (%d, %v), want (410, non-nil)", status, err)
		}
		if got := w.PendingForgetCount(); got != 1 {
			t.Fatalf("PendingForgetCount = %d, want 1", got)
		}
		if _, ok := w.Get("web-gone"); !ok {
			t.Fatal("subscription dropped while writes were paused")
		}

		q.resume()
		w.ResumeWrites()
		w.WaitForgets()
		if _, ok := w.Get("web-gone"); ok {
			t.Fatal("subscription survived deferred 410 forget replay")
		}
		if got := w.PendingForgetCount(); got != 0 {
			t.Fatalf("PendingForgetCount after replay = %d, want 0", got)
		}
	})

	t.Run("404 deferred forget does not clobber resubscribed browser even with identical clock", func(t *testing.T) {
		for _, withSignedOut := range []bool{true, false} {
			name := "overwrite-only"
			if withSignedOut {
				name = "signedout-then-resubscribe"
			}
			t.Run(name, func(t *testing.T) {
				store := newWebPushMemStore()
				var q hookQuiescer
				tr := newMockTransport()
				fixed := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
				w := app.NewWebPusher(app.WebPusherConfig{
					Store:         func() app.WebPushStore { return store },
					WriteGate:     q.gate,
					Client:        &http.Client{Transport: tr},
					CheckEndpoint: allowTestEndpoint,
					RetryWaits:    []time.Duration{},
					Now:           func() time.Time { return fixed },
				})
				keys, err := w.Key(context.Background())
				if err != nil {
					t.Fatal(err)
				}
				b := newBrowser(t, "/gone-race")
				sub1 := app.Subscription{
					Device: "web-race", Credential: "cred-old", Endpoint: b.Sub.Endpoint, P256DH: b.Sub.P256DH, Auth: b.Sub.Auth, Key: keys.Public,
				}
				if err := w.Subscribe(sub1); err != nil {
					t.Fatal(err)
				}
				sub1, _ = w.Get("web-race")

				q.pause()
				tr.answer(http.StatusNotFound)
				status, _ := w.Push(context.Background(), sub1, []byte(`{"v":1,"title":"old"}`), webpush.Message{TTL: time.Minute})
				if status != http.StatusNotFound {
					t.Fatalf("Push(404) status = %d, want 404", status)
				}

				q.resume()
				if withSignedOut {
					w.SignedOut("cred-old")
				}
				sub2 := sub1
				sub2.Credential = "cred-new"
				if err := w.Subscribe(sub2); err != nil {
					t.Fatal(err)
				}

				w.ResumeWrites()
				w.WaitForgets()

				got, ok := w.Get("web-race")
				if !ok || got.Credential != "cred-new" {
					t.Fatalf("after replay: got=%+v ok=%v, want cred-new", got, ok)
				}
			})
		}
	})
}

func TestWebPusherPerSubscriptionConcurrencyAndCancelDuringBackoff(t *testing.T) {
	t.Run("independent subscriptions do not block each other", func(t *testing.T) {
		tr := newMockTransport()
		w := app.NewWebPusher(app.WebPusherConfig{
			Client:        &http.Client{Transport: tr},
			CheckEndpoint: allowTestEndpoint,
			RetryWaits:    []time.Duration{},
		})
		keys, err := w.Key(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		b1 := newBrowser(t, "/sub-a")
		b2 := newBrowser(t, "/sub-b")
		for id, b := range map[string]*webpushtest.Browser{"web-a": b1, "web-b": b2} {
			if err := w.Subscribe(app.Subscription{
				Device: id, Endpoint: b.Sub.Endpoint, P256DH: b.Sub.P256DH, Auth: b.Sub.Auth, Key: keys.Public,
			}); err != nil {
				t.Fatal(err)
			}
		}
		subA, _ := w.Get("web-a")
		subB, _ := w.Get("web-b")

		holdA := tr.hold("/sub-a")
		doneCh := make(chan string, 2)
		w.SetOnSent(func(device string, _ int, err error) {
			if err == nil {
				doneCh <- device
			}
		})

		w.Dispatch(subA, []byte(`{"v":1,"title":"A"}`), webpush.Message{TTL: time.Minute})
		if p := tr.next(t); p.path != "/sub-a" {
			t.Fatalf("first POST = %q, want /sub-a", p.path)
		}
		w.Dispatch(subB, []byte(`{"v":1,"title":"B"}`), webpush.Message{TTL: time.Minute})
		if p := tr.next(t); p.path != "/sub-b" {
			t.Fatalf("second POST = %q, want /sub-b", p.path)
		}
		select {
		case dev := <-doneCh:
			if dev != "web-b" {
				t.Fatalf("completed first = %q, want web-b", dev)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("web-b blocked on web-a")
		}
		close(holdA)
		select {
		case dev := <-doneCh:
			if dev != "web-a" {
				t.Fatalf("completed second = %q, want web-a", dev)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("web-a did not finish after release")
		}
		if got := w.ActiveQueueCount(); got != 0 {
			t.Fatalf("ActiveQueueCount = %d, want 0", got)
		}
	})

	t.Run("cancel during retry backoff skips extra attempt and preserves 503 status", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var rtCalls atomic.Int32
			w := app.NewWebPusher(app.WebPusherConfig{
				CheckEndpoint: allowTestEndpoint,
				RetryWaits:    []time.Duration{5 * time.Second},
				Client: &http.Client{
					Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
						rtCalls.Add(1)
						return &http.Response{
							StatusCode: http.StatusServiceUnavailable,
							Body:       io.NopCloser(strings.NewReader("busy")),
							Header:     http.Header{},
							Request:    r,
						}, nil
					}),
				},
			})
			keys, err := w.Key(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			b := newBrowser(t, "/backoff")
			if err := w.Subscribe(app.Subscription{
				Device: "web-b", Endpoint: b.Sub.Endpoint, P256DH: b.Sub.P256DH, Auth: b.Sub.Auth, Key: keys.Public,
			}); err != nil {
				t.Fatal(err)
			}
			sub, _ := w.Get("web-b")

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			type result struct {
				status int
				err    error
			}
			resCh := make(chan result, 1)
			go func() {
				st, err := w.Push(ctx, sub, []byte(`{"v":1}`), webpush.Message{TTL: time.Minute})
				resCh <- result{st, err}
			}()

			synctest.Wait()
			if rtCalls.Load() != 1 {
				t.Fatalf("attempts before cancel = %d, want 1", rtCalls.Load())
			}
			cancel()
			synctest.Wait()

			got := <-resCh
			if got.status != http.StatusServiceUnavailable || got.err == nil {
				t.Fatalf("Push = (%d, %v), want (503, non-nil)", got.status, got.err)
			}
			if rtCalls.Load() != 1 {
				t.Fatalf("attempts after cancel = %d, want 1", rtCalls.Load())
			}
			if del := w.Delivery("web-b"); del.Status != http.StatusServiceUnavailable {
				t.Fatalf("Delivery.Status = %d, want 503", del.Status)
			}
		})
	})

	t.Run("DR quarantine blocks Push and Dispatch", func(t *testing.T) {
		var quarantined atomic.Bool
		quarantined.Store(true)
		tr := newMockTransport()
		w := app.NewWebPusher(app.WebPusherConfig{
			Client:        &http.Client{Transport: tr},
			CheckEndpoint: allowTestEndpoint,
			DRQuarantined: quarantined.Load,
			RetryWaits:    []time.Duration{},
		})
		keys, err := w.Key(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		b := newBrowser(t, "/dr")
		if err := w.Subscribe(app.Subscription{
			Device: "web-dr", Endpoint: b.Sub.Endpoint, P256DH: b.Sub.P256DH, Auth: b.Sub.Auth, Key: keys.Public,
		}); err != nil {
			t.Fatal(err)
		}
		sub, _ := w.Get("web-dr")
		if _, err := w.Push(context.Background(), sub, []byte(`{"v":1}`), webpush.Message{TTL: time.Minute}); err == nil {
			t.Fatal("Push succeeded during DR quarantine")
		}
		w.Dispatch(sub, []byte(`{"v":1}`), webpush.Message{TTL: time.Minute})
		if w.ActiveQueueCount() != 0 {
			t.Fatalf("Dispatch queued work during DR quarantine: %d", w.ActiveQueueCount())
		}
		if len(tr.got) != 0 {
			t.Fatalf("transport received %d posts during DR quarantine", len(tr.got))
		}
		_ = slices.Clone(w.List())
	})
}

func TestWebPusherStaleDeliveryEpochFencesForgetAndNoted(t *testing.T) {
	t.Run("stale_dispatch_410_does_not_drop_resubscribed_same_tick", func(t *testing.T) {
		store := newWebPushMemStore()
		tr := newMockTransport()
		fixed := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
		w := app.NewWebPusher(app.WebPusherConfig{
			Store:         func() app.WebPushStore { return store },
			Client:        &http.Client{Transport: tr},
			CheckEndpoint: allowTestEndpoint,
			RetryWaits:    []time.Duration{},
			Now:           func() time.Time { return fixed },
		})
		keys, err := w.Key(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		b := newBrowser(t, "/epoch-gone")
		sub := app.Subscription{
			Device: "web-1", Credential: "cred-1", Endpoint: b.Sub.Endpoint, P256DH: b.Sub.P256DH, Auth: b.Sub.Auth, Key: keys.Public,
		}
		if err := w.Subscribe(sub); err != nil {
			t.Fatal(err)
		}
		sub1, _ := w.Get("web-1")

		sentCh := make(chan int, 4)
		w.SetOnSent(func(_ string, status int, _ error) { sentCh <- status })

		hold := tr.hold("/epoch-gone")
		tr.answer(http.StatusGone)
		if !w.DispatchCurrent(sub1, []byte(`{"v":1,"title":"old"}`), webpush.Message{TTL: time.Minute}) {
			t.Fatal("DispatchCurrent returned false for active sub")
		}
		tr.next(t)

		// Unsubscribe and re-subscribe on the same clock tick (advances regEpochs while UpdatedAt stays equal).
		if ok, err := w.Unsubscribe("web-1", "cred-1", ""); err != nil || !ok {
			t.Fatalf("Unsubscribe = (%v, %v)", ok, err)
		}
		if err := w.Subscribe(sub); err != nil {
			t.Fatalf("resubscribe: %v", err)
		}

		// Release the stale epoch-1 410 Gone response.
		close(hold)
		select {
		case st := <-sentCh:
			if st != http.StatusGone {
				t.Fatalf("sent status = %d, want 410", st)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for stale dispatch completion")
		}

		if _, ok := w.Get("web-1"); !ok {
			t.Fatal("stale epoch 410 Gone dropped replacement subscription")
		}
		if d := w.Delivery("web-1"); d.Status != 0 || d.FailedAt != nil || d.Error != "" {
			t.Fatalf("stale epoch 410 Gone polluted replacement Delivery: %+v", d)
		}
	})

	t.Run("stale_dispatch_failure_does_not_overwrite_newer_epoch_delivery", func(t *testing.T) {
		store := newWebPushMemStore()
		tr := newMockTransport()
		fixed := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
		w := app.NewWebPusher(app.WebPusherConfig{
			Store:         func() app.WebPushStore { return store },
			Client:        &http.Client{Transport: tr},
			CheckEndpoint: allowTestEndpoint,
			RetryWaits:    []time.Duration{},
			Now:           func() time.Time { return fixed },
		})
		keys, err := w.Key(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		b := newBrowser(t, "/epoch-noted")
		sub := app.Subscription{
			Device: "web-2", Credential: "cred-1", Endpoint: b.Sub.Endpoint, P256DH: b.Sub.P256DH, Auth: b.Sub.Auth, Key: keys.Public,
		}
		if err := w.Subscribe(sub); err != nil {
			t.Fatal(err)
		}
		sub1, _ := w.Get("web-2")

		sentCh := make(chan int, 4)
		w.SetOnSent(func(_ string, status int, _ error) { sentCh <- status })

		hold := tr.hold("/epoch-noted")
		tr.answer(http.StatusInternalServerError, http.StatusCreated)
		w.Dispatch(sub1, []byte(`{"v":1,"title":"old"}`), webpush.Message{TTL: time.Minute})
		tr.next(t)

		if _, err := w.Unsubscribe("web-2", "cred-1", ""); err != nil {
			t.Fatal(err)
		}
		if err := w.Subscribe(sub); err != nil {
			t.Fatal(err)
		}
		sub2, _ := w.Get("web-2")

		// Synchronous Push for the new epoch succeeds with 201 Created.
		if st, err := w.Push(context.Background(), sub2, []byte(`{"v":1,"title":"new"}`), webpush.Message{TTL: time.Minute}); err != nil || st != http.StatusCreated {
			t.Fatalf("new epoch Push = (%d, %v), want (201, nil)", st, err)
		}
		<-sentCh

		// Now let the stale epoch-1 500 error complete.
		close(hold)
		select {
		case st := <-sentCh:
			if st != http.StatusInternalServerError {
				t.Fatalf("stale sent status = %d, want 500", st)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for stale dispatch")
		}

		d := w.Delivery("web-2")
		if d.Status != http.StatusCreated || d.FailedAt != nil || d.Error != "" || d.OKAt == nil {
			t.Fatalf("stale epoch 500 overwrote newer epoch 201 Delivery: %+v", d)
		}
	})

	t.Run("stale_push_410_does_not_drop_resubscribed_same_tick", func(t *testing.T) {
		store := newWebPushMemStore()
		fixed := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
		var w *app.WebPusher
		var sub app.Subscription
		tr := roundTripFunc(func(r *http.Request) (*http.Response, error) {
			// Simulate Unsubscribe + Subscribe completing while Push POST is in flight on the same tick.
			if _, err := w.Unsubscribe("web-3", "cred-1", ""); err != nil {
				return nil, err
			}
			if err := w.Subscribe(sub); err != nil {
				return nil, err
			}
			return &http.Response{
				StatusCode: http.StatusGone,
				Body:       io.NopCloser(strings.NewReader("gone")),
				Header:     http.Header{},
				Request:    r,
			}, nil
		})
		w = app.NewWebPusher(app.WebPusherConfig{
			Store:         func() app.WebPushStore { return store },
			Client:        &http.Client{Transport: tr},
			CheckEndpoint: allowTestEndpoint,
			RetryWaits:    []time.Duration{},
			Now:           func() time.Time { return fixed },
		})
		keys, err := w.Key(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		b := newBrowser(t, "/epoch-push")
		sub = app.Subscription{
			Device: "web-3", Credential: "cred-1", Endpoint: b.Sub.Endpoint, P256DH: b.Sub.P256DH, Auth: b.Sub.Auth, Key: keys.Public,
		}
		if err := w.Subscribe(sub); err != nil {
			t.Fatal(err)
		}
		sub1, _ := w.Get("web-3")

		st, _ := w.Push(context.Background(), sub1, []byte(`{"v":1,"title":"old"}`), webpush.Message{TTL: time.Minute})
		if st != http.StatusGone {
			t.Fatalf("Push status = %d, want 410", st)
		}
		if _, ok := w.Get("web-3"); !ok {
			t.Fatal("stale Push 410 dropped replacement subscription")
		}
		if d := w.Delivery("web-3"); d.Status != 0 || d.FailedAt != nil {
			t.Fatalf("stale Push 410 polluted replacement Delivery: %+v", d)
		}
	})

	t.Run("deterministic_eviction_on_tied_updated_at", func(t *testing.T) {
		fixed := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
		for iter := range 16 {
			w := app.NewWebPusher(app.WebPusherConfig{
				Now: func() time.Time { return fixed },
			})
			for i := range app.WebPushMax {
				if err := w.Subscribe(app.Subscription{
					Device:   fmt.Sprintf("web-%02d", i),
					Endpoint: fmt.Sprintf("https://push.example.test/e-%02d", i),
				}); err != nil {
					t.Fatalf("iter %d seed %d: %v", iter, i, err)
				}
			}
			if err := w.Subscribe(app.Subscription{
				Device:   "web-overflow",
				Endpoint: "https://push.example.test/overflow",
			}); err != nil {
				t.Fatalf("iter %d overflow: %v", iter, err)
			}
			if _, ok := w.Get("web-00"); ok {
				t.Fatalf("iter %d: expected lexicographically smallest tied device web-00 to be evicted", iter)
			}
			if _, ok := w.Get("web-01"); !ok {
				t.Fatalf("iter %d: expected non-smallest tied device web-01 to remain", iter)
			}
		}
	})
}

func TestWebPusherEpochFencingRapid(t *testing.T) {
	b, err := webpushtest.NewBrowser("https://push.example.test/rapid")
	if err != nil {
		t.Fatal(err)
	}
	rapid.Check(t, func(rt *rapid.T) {
		store := newWebPushMemStore()
		var q hookQuiescer
		var clockMu sync.Mutex
		now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
		getNow := func() time.Time {
			clockMu.Lock()
			defer clockMu.Unlock()
			return now
		}

		var w *app.WebPusher
		var subTemplate app.Subscription
		var nextStatus int
		var supersedeInFlight bool

		tr := roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if supersedeInFlight {
				if _, err := w.Unsubscribe("web-rapid", "cred-1", ""); err != nil {
					return nil, err
				}
				if err := w.Subscribe(subTemplate); err != nil {
					return nil, err
				}
			}
			return &http.Response{
				StatusCode: nextStatus,
				Body:       io.NopCloser(strings.NewReader("resp")),
				Header:     http.Header{},
				Request:    r,
			}, nil
		})

		w = app.NewWebPusher(app.WebPusherConfig{
			Store:         func() app.WebPushStore { return store },
			WriteGate:     q.gate,
			Client:        &http.Client{Transport: tr},
			CheckEndpoint: allowTestEndpoint,
			RetryWaits:    []time.Duration{},
			Now:           getNow,
		})
		keys, err := w.Key(context.Background())
		if err != nil {
			rt.Fatal(err)
		}
		subTemplate = app.Subscription{
			Device:     "web-rapid",
			Credential: "cred-1",
			Endpoint:   b.Sub.Endpoint,
			P256DH:     b.Sub.P256DH,
			Auth:       b.Sub.Auth,
			Key:        keys.Public,
		}

		steps := rapid.IntRange(4, 20).Draw(rt, "steps")
		for i := range steps {
			if rapid.Bool().Draw(rt, "advanceClock") {
				clockMu.Lock()
				now = now.Add(time.Second)
				clockMu.Unlock()
			}
			if _, exists := w.Get("web-rapid"); !exists {
				if err := w.Subscribe(subTemplate); err != nil {
					rt.Fatalf("step %d subscribe: %v", i, err)
				}
			}
			cur, _ := w.Get("web-rapid")

			pause := rapid.Bool().Draw(rt, "pause")
			if pause {
				q.pause()
			}
			statuses := []int{http.StatusCreated, http.StatusGone, http.StatusNotFound, http.StatusInternalServerError}
			nextStatus = statuses[rapid.IntRange(0, len(statuses)-1).Draw(rt, "statusIdx")]
			supersedeInFlight = rapid.Bool().Draw(rt, "supersede")

			_, _ = w.Push(context.Background(), cur, []byte(`{"v":1,"title":"p"}`), webpush.Message{TTL: time.Minute})

			if pause {
				q.resume()
				w.ResumeWrites()
				w.WaitForgets()
			}

			_, stillThere := w.Get("web-rapid")
			del := w.Delivery("web-rapid")
			if supersedeInFlight {
				// Replacement registration must NEVER be dropped or polluted by the superseded POST.
				if !stillThere {
					rt.Fatalf("step %d: superseded status=%d dropped replacement subscription (pause=%v)", i, nextStatus, pause)
				}
				if del.Status != 0 || del.FailedAt != nil || del.OKAt != nil {
					rt.Fatalf("step %d: superseded status=%d polluted replacement Delivery=%+v", i, nextStatus, del)
				}
			} else if nextStatus == http.StatusGone || nextStatus == http.StatusNotFound {
				if stillThere {
					rt.Fatalf("step %d: current-epoch status=%d failed to drop subscription (pause=%v)", i, nextStatus, pause)
				}
			} else {
				if !stillThere {
					rt.Fatalf("step %d: non-gone status=%d unexpectedly dropped subscription", i, nextStatus)
				}
				if del.Status != nextStatus {
					rt.Fatalf("step %d: Delivery.Status=%d, want %d", i, del.Status, nextStatus)
				}
			}
		}
	})
}
