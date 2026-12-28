package main

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
	"pgregory.net/rapid"
)

type todoistIdleTrackingTransport struct {
	closed atomic.Int32
}

func (tr *todoistIdleTrackingTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("unexpected network call")
}

func (tr *todoistIdleTrackingTransport) CloseIdleConnections() {
	tr.closed.Add(1)
}

type stubHubNotifier struct{}

func (stubHubNotifier) Invalidate(string) error { return nil }

func todoistInitParams(token, dir, tz string) *ext.Init {
	return &ext.Init{InitializeParams: wire.InitializeParams{
		Secrets:   map[string]string{"api_token": token},
		Extension: &wire.ExtensionInfo{ID: connectorID, DataDir: dir},
		Hub:       wire.HubInfo{Timezone: tz},
	}}
}

func makeBrokenTodoistDataDir(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestInitFailClosedClearsCredentialsCacheStoreAndFencesStaleClient(t *testing.T) {
	cases := []struct {
		name string
		fail func(t *testing.T, a *app) error
	}{
		{
			name: "broken data directory",
			fail: func(t *testing.T, a *app) error {
				_, err := a.init(t.Context(), todoistInitParams("next-token", makeBrokenTodoistDataDir(t), "UTC"), nil)
				return err
			},
		},
		{
			name: "nil init parameters",
			fail: func(t *testing.T, a *app) error {
				_, err := a.init(t.Context(), nil, nil)
				return err
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a := newApp()
			if _, err := a.init(t.Context(), todoistInitParams(testToken, t.TempDir(), "Asia/Shanghai"), nil); err != nil {
				t.Fatalf("initial init failed: %v", err)
			}
			oldClient := a.api()
			tr := &todoistIdleTrackingTransport{}
			oldClient.http = &http.Client{Transport: tr}
			a.mu.Lock()
			a.hub = stubHubNotifier{}
			a.context = contextData{Projects: map[string]project{"proj-1": {ID: "proj-1", Name: "Secret Project"}}}
			a.at = time.Now()
			a.mu.Unlock()
			a.recordFor(oldClient, nil)

			if err := tc.fail(t, a); err == nil {
				t.Fatal("expected init failure")
			}

			c := a.api()
			if c != nil && c.token != "" {
				t.Fatalf("failed re-init retained previous token %q", c.token)
			}
			if c == oldClient {
				t.Fatal("failed re-init retained previous client pointer")
			}
			if a.store() != nil {
				t.Fatal("failed re-init retained previous write receipt store")
			}
			if a.tz() != "" {
				t.Fatalf("failed re-init retained previous timezone %q", a.tz())
			}
			a.mu.RLock()
			hub := a.hub
			cachedAt := a.at
			cachedProjects := len(a.context.Projects)
			a.mu.RUnlock()
			if hub != nil {
				t.Fatalf("failed re-init retained previous hub: %#v", hub)
			}
			if !cachedAt.IsZero() || cachedProjects != 0 {
				t.Fatalf("failed re-init retained cached context: at=%v projects=%d", cachedAt, cachedProjects)
			}
			if tr.closed.Load() != 1 {
				t.Fatalf("displaced client CloseIdleConnections count = %d, want 1", tr.closed.Load())
			}

			if _, err := a.contextRead(t.Context()); !errors.Is(err, errNoToken) {
				t.Fatalf("contextRead after failed re-init returned err=%v, want errNoToken", err)
			}

			st := a.status()
			if st["state"] != "not_configured" {
				t.Fatalf("status state = %v, want not_configured", st["state"])
			}
			if st["last_sync"] != nil {
				t.Fatalf("failed re-init retained last_sync = %v", st["last_sync"])
			}
			if st["error"] == nil {
				t.Fatalf("failed re-init omitted status error: %v", st)
			}

			// Superseded in-flight completions for the previous client must be ignored.
			a.recordFor(oldClient, nil)
			if st := a.status(); st["last_sync"] != nil || st["error"] == nil {
				t.Fatalf("superseded client clobbered status after failed re-init: %v", st)
			}
			a.recordFor(oldClient, errToken)
			if st := a.status(); st["state"] != "not_configured" {
				t.Fatalf("superseded client error clobbered state after failed re-init: %v", st)
			}

			// Writes must fail closed with an uninitialized store.
			if _, err := a.doAction(t.Context(), "after-fail-1", "todoist_complete", []byte(`{"id":"task-1"}`)); err == nil {
				t.Fatal("doAction succeeded after failed re-init")
			}
		})
	}
}

func TestInitClosesDisplacedClientIdleConnections(t *testing.T) {
	a := newApp()
	if _, err := a.init(t.Context(), todoistInitParams(testToken, "", "  UTC  "), nil); err != nil {
		t.Fatal(err)
	}
	if a.tz() != "UTC" {
		t.Fatalf("tz() = %q, want UTC", a.tz())
	}
	first := a.api()
	tr := &todoistIdleTrackingTransport{}
	first.http = &http.Client{Transport: tr}

	if _, err := a.init(t.Context(), todoistInitParams("second-token", "", "Asia/Tokyo"), nil); err != nil {
		t.Fatal(err)
	}
	if tr.closed.Load() != 1 {
		t.Fatalf("displaced client CloseIdleConnections count = %d, want 1", tr.closed.Load())
	}
	if a.api() == first || a.api().token != "second-token" {
		t.Fatalf("expected replaced client with second token, got %+v", a.api())
	}
}

func TestInitNilReceiverReturnsError(t *testing.T) {
	var a *app
	if _, err := a.init(t.Context(), todoistInitParams(testToken, "", ""), nil); err == nil {
		t.Fatal("expected error on nil app receiver")
	}
}

func TestTodoistAppLifecycleRapid(t *testing.T) {
	badDir := makeBrokenTodoistDataDir(t)
	rapid.Check(t, func(rt *rapid.T) {
		a := newApp()
		type tracked struct {
			c  *client
			tr *todoistIdleTrackingTransport
		}
		var history []tracked
		var current *tracked
		activeToken := ""
		activeZone := ""
		haveOK := false
		var wantErr error
		active := false
		failedInit := false

		steps := rapid.IntRange(1, 20).Draw(rt, "steps")
		for i := range steps {
			op := rapid.IntRange(0, 4).Draw(rt, "op")
			switch op {
			case 0: // valid init
				tok := rapid.SampledFrom([]string{"", "tok-alpha", "tok-beta"}).Draw(rt, "tok")
				tz := rapid.SampledFrom([]string{"", "UTC", "  Asia/Shanghai  "}).Draw(rt, "tz")
				if _, err := a.init(context.Background(), todoistInitParams(tok, "", tz), nil); err != nil {
					rt.Fatalf("step %d: valid init failed: %v", i, err)
				}
				if current != nil && current.tr.closed.Load() != 1 {
					rt.Fatalf("step %d: displaced transport closed=%d, want 1", i, current.tr.closed.Load())
				}
				tr := &todoistIdleTrackingTransport{}
				c := a.api()
				c.http = &http.Client{Transport: tr}
				history = append(history, tracked{c: c, tr: tr})
				current = &history[len(history)-1]
				activeToken = tok
				activeZone = strings.TrimSpace(tz)
				haveOK = false
				wantErr = c.err
				active = true
				failedInit = false

			case 1, 2: // failed init
				var err error
				if op == 1 {
					_, err = a.init(context.Background(), todoistInitParams("unapplied", badDir, "Europe/Berlin"), nil)
				} else {
					_, err = a.init(context.Background(), nil, nil)
				}
				if err == nil {
					rt.Fatalf("step %d: expected init failure", i)
				}
				if current != nil && current.tr.closed.Load() != 1 {
					rt.Fatalf("step %d: displaced transport on failed init closed=%d, want 1", i, current.tr.closed.Load())
				}
				current = nil
				activeToken = ""
				activeZone = ""
				haveOK = false
				wantErr = err
				active = false
				failedInit = true

			case 3: // recordFor against any seen client
				if len(history) == 0 {
					continue
				}
				idx := rapid.IntRange(0, len(history)-1).Draw(rt, "histIdx")
				target := history[idx].c
				outcome := rapid.IntRange(0, 3).Draw(rt, "outcome")
				var err error
				switch outcome {
				case 1:
					err = errUnavailable
				case 2:
					err = context.Canceled
				case 3:
					err = errNotFound
				}
				a.recordFor(target, err)
				if current != nil && target == current.c {
					if err == nil {
						haveOK = true
						wantErr = nil
					} else if !requestOnly(err) && !errors.Is(err, context.Canceled) {
						wantErr = err
					}
				}

			case 4: // seed context cache when active and ensure subsequent failed init clears it
				if active {
					a.mu.Lock()
					a.context = contextData{Projects: map[string]project{"p1": {ID: "p1", Name: "Work"}}}
					a.at = time.Now()
					a.mu.Unlock()
				}
			}

			c := a.api()
			if active {
				if c == nil || c.token != activeToken || a.store() == nil || a.tz() != activeZone {
					rt.Fatalf("step %d: active mismatch: c=%+v store=%v tz=%q wantToken=%q wantZone=%q", i, c, a.store(), a.tz(), activeToken, activeZone)
				}
			} else if failedInit {
				a.mu.RLock()
				at := a.at
				projCount := len(a.context.Projects)
				a.mu.RUnlock()
				if (c != nil && c.token != "") || a.store() != nil || a.tz() != "" || !at.IsZero() || projCount != 0 {
					rt.Fatalf("step %d: failed init leaked state: c=%+v store=%v tz=%q at=%v projects=%d", i, c, a.store(), a.tz(), at, projCount)
				}
			}
			st := a.status()
			if _, ok := st["last_sync"].(time.Time); ok != haveOK {
				rt.Fatalf("step %d: last_sync present=%v, want %v (status=%v)", i, ok, haveOK, st)
			}
			if (st["error"] != nil) != (wantErr != nil) {
				rt.Fatalf("step %d: status error present=%v, want %v (status=%v)", i, st["error"] != nil, wantErr != nil, st)
			}
		}
	})
}
