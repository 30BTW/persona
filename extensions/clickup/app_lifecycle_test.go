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

	"pgregory.net/rapid"
)

type idleTrackingTransport struct {
	closed atomic.Int32
}

func (tr *idleTrackingTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("unexpected network call")
}

func (tr *idleTrackingTransport) CloseIdleConnections() {
	tr.closed.Add(1)
}

func makeBrokenDataDir(t *testing.T) string {
	t.Helper()
	filePath := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(filePath, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	return filePath
}

func TestInitFailClosedOnStoreErrorAndNilInit(t *testing.T) {
	cases := []struct {
		name string
		fail func(t *testing.T, a *app) error
	}{
		{
			name: "broken data directory",
			fail: func(t *testing.T, a *app) error {
				bad := clickUpInit("pk_next_token", makeBrokenDataDir(t))
				bad.Hub.Timezone = "UTC"
				_, err := a.init(t.Context(), bad, nil)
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
			okInit := clickUpInit(testToken, t.TempDir())
			okInit.Hub.Timezone = "Asia/Shanghai"
			if _, err := a.init(t.Context(), okInit, nil); err != nil {
				t.Fatalf("initial init failed: %v", err)
			}
			oldClient := a.api()
			tr := &idleTrackingTransport{}
			oldClient.http = &http.Client{Transport: tr}
			a.mu.Lock()
			a.hub = &zoneHub{zone: "UTC"}
			a.mu.Unlock()
			a.recordFor(oldClient, nil)

			if err := tc.fail(t, a); err == nil {
				t.Fatal("expected init failure")
			}

			c, hub, store := a.snapshot()
			if c != nil && c.token != "" {
				t.Fatalf("failed re-init retained previous token %q", c.token)
			}
			if c == oldClient {
				t.Fatal("failed re-init retained previous client pointer")
			}
			if hub != nil {
				t.Fatalf("failed re-init retained previous hub: %#v", hub)
			}
			if store != nil {
				t.Fatal("failed re-init retained previous write receipt store")
			}
			if got := a.zone(t.Context()); got != "" {
				t.Fatalf("failed re-init retained previous timezone %q", got)
			}
			if tr.closed.Load() != 1 {
				t.Fatalf("displaced client CloseIdleConnections count = %d, want 1", tr.closed.Load())
			}

			st := a.status()
			if st["state"] != "not_configured" {
				t.Fatalf("status state after failed re-init = %v, want not_configured", st["state"])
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

			// Subsequent writes must fail closed because the receipt store was cleared.
			if _, err := a.doAction(t.Context(), "after-fail-1", "clickup_update_status", []byte(`{"task_id":"task-1","status":"done"}`)); err == nil {
				t.Fatal("doAction succeeded after failed re-init")
			}
		})
	}
}

func TestInitClosesDisplacedClientIdleConnections(t *testing.T) {
	a := newApp()
	if _, err := a.init(t.Context(), clickUpInit(testToken, ""), nil); err != nil {
		t.Fatal(err)
	}
	first := a.api()
	tr := &idleTrackingTransport{}
	first.http = &http.Client{Transport: tr}

	if _, err := a.init(t.Context(), clickUpInit("pk_second_token", ""), nil); err != nil {
		t.Fatal(err)
	}
	if tr.closed.Load() != 1 {
		t.Fatalf("displaced client CloseIdleConnections count = %d, want 1", tr.closed.Load())
	}
	if a.api() == first || a.api().token != "pk_second_token" {
		t.Fatalf("expected replaced client with second token, got %+v", a.api())
	}
}

func TestZoneFallsBackToStartupTimezoneWhenHubReturnsBlank(t *testing.T) {
	for _, blank := range []string{"", "   \t\n"} {
		a := newApp()
		in := clickUpInit(testToken, "")
		in.Hub.Timezone = "  Asia/Shanghai  "
		if _, err := a.init(t.Context(), in, nil); err != nil {
			t.Fatal(err)
		}
		a.mu.Lock()
		a.hub = &zoneHub{zone: blank}
		a.mu.Unlock()

		if got := a.zone(t.Context()); got != "Asia/Shanghai" {
			t.Fatalf("hub zone %q: zone() = %q, want Asia/Shanghai", blank, got)
		}
	}

	a := newApp()
	a.timezone = "Asia/Shanghai"
	a.hub = &zoneHub{zone: "  America/New_York  "}
	if got := a.zone(t.Context()); got != "America/New_York" {
		t.Fatalf("trimmed hub zone = %q, want America/New_York", got)
	}
}

func TestStatusRedactsURLUserinfoWithNilClient(t *testing.T) {
	a := &app{lastErr: errors.New("dial http://alice:proxy-secret@proxy.example:8080 failed")}
	st := a.status()
	msg, _ := st["error"].(string)
	if strings.Contains(msg, "proxy-secret") || strings.Contains(msg, "alice:") {
		t.Fatalf("status leaked proxy userinfo when client is nil: %q", msg)
	}
	if !strings.Contains(msg, "[redacted]@proxy.example:8080") {
		t.Fatalf("expected redacted proxy URL, got %q", msg)
	}
}

func TestAppLifecycleRapid(t *testing.T) {
	badDir := makeBrokenDataDir(t)
	rapid.Check(t, func(rt *rapid.T) {
		a := newApp()
		type tracked struct {
			c  *client
			tr *idleTrackingTransport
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
			case 0: // successful init
				tok := rapid.SampledFrom([]string{"", "pk_alpha", "pk_beta"}).Draw(rt, "tok")
				tz := rapid.SampledFrom([]string{"", "UTC", "  Asia/Shanghai  "}).Draw(rt, "tz")
				in := clickUpInit(tok, "")
				in.Hub.Timezone = tz
				if _, err := a.init(context.Background(), in, nil); err != nil {
					rt.Fatalf("step %d: valid init failed: %v", i, err)
				}
				if current != nil && current.tr.closed.Load() != 1 {
					rt.Fatalf("step %d: displaced transport closed=%d, want 1", i, current.tr.closed.Load())
				}
				tr := &idleTrackingTransport{}
				c := a.api()
				c.http = &http.Client{Transport: tr}
				rec := tracked{c: c, tr: tr}
				history = append(history, rec)
				current = &history[len(history)-1]
				activeToken = tok
				activeZone = strings.TrimSpace(tz)
				haveOK = false
				wantErr = c.err
				active = true
				failedInit = false

			case 1, 2: // failed init (store error or nil init)
				var err error
				if op == 1 {
					in := clickUpInit("pk_unapplied", badDir)
					in.Hub.Timezone = "Europe/Berlin"
					_, err = a.init(context.Background(), in, nil)
				} else {
					_, err = a.init(context.Background(), nil, nil)
				}
				if err == nil {
					rt.Fatalf("step %d: expected failed init", i)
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

			case 3: // recordFor on either current or any historical client
				if len(history) == 0 {
					continue
				}
				idx := rapid.IntRange(0, len(history)-1).Draw(rt, "histIdx")
				target := history[idx].c
				outcome := rapid.IntRange(0, 2).Draw(rt, "outcome")
				var err error
				switch outcome {
				case 1:
					err = errUnavailable
				case 2:
					err = context.Canceled
				}
				a.recordFor(target, err)
				if current != nil && target == current.c {
					if err == nil {
						haveOK = true
						wantErr = nil
					} else if !errors.Is(err, context.Canceled) {
						wantErr = err
					}
				}

			case 4: // hub zone override with empty/non-empty/error responses
				hubTZ := rapid.SampledFrom([]string{"", "  ", "UTC", "  Asia/Tokyo "}).Draw(rt, "hubTZ")
				hubErr := rapid.Bool().Draw(rt, "hubErr")
				if active {
					a.mu.Lock()
					if hubErr {
						a.hub = &zoneHub{zone: hubTZ, err: errors.New("hub offline")}
					} else {
						a.hub = &zoneHub{zone: hubTZ}
					}
					a.mu.Unlock()
				}
				wantZone := activeZone
				if active && !hubErr && strings.TrimSpace(hubTZ) != "" {
					wantZone = strings.TrimSpace(hubTZ)
				}
				if got := a.zone(context.Background()); got != wantZone {
					rt.Fatalf("step %d: zone() = %q, want %q", i, got, wantZone)
				}
			}

			// Verify invariants after every step.
			c, _, store := a.snapshot()
			if active {
				if c == nil || c.token != activeToken || store == nil {
					rt.Fatalf("step %d: active state mismatch: c=%+v store=%v wantToken=%q", i, c, store, activeToken)
				}
			} else if failedInit {
				if (c != nil && c.token != "") || store != nil {
					rt.Fatalf("step %d: failed init left active state: c=%+v store=%v", i, c, store)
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
