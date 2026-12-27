//go:build !hub_shard || hub_update

package hub

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/nwverse/persona/server/internal/hub/updateprogram"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/update"
)

type updateCheckTransport func(*http.Request) (*http.Response, error)

func (f updateCheckTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// Check both writes made by a manual check, including an install starting while the request is in flight.
func TestUpdateCheckPreservesInstall(t *testing.T) {
	for _, phase := range []string{"downloading", "waiting_idle", "restarting", "confirming", "before_confirm"} {
		for _, result := range []string{"newer", "current", "error"} {
			for _, inFlight := range []bool{false, true} {
				name := phase + "/" + result
				if inFlight {
					name += "/starts_during_check"
				}
				t.Run(name, func(t *testing.T) {
					build := int64(202611021700)
					if result == "current" {
						build = 202611021500
					}
					p := newPublisher(t, "release", build)
					h, _, _, _ := updatingHub(t, p, update.Release)
					u := h.upd
					previous := &update.Published{Manifest: &update.Manifest{Version: "previous", Build: 202611021400}}
					u.Release = previous
					u.LastCheck = time.Now().Add(-time.Hour)
					beforeCheck := u.LastCheck
					activate := func() {
						u.Mu.Lock()
						defer u.Mu.Unlock()
						u.State, u.Progress, u.ErrText = phase, "hub", "existing install error"
						u.Running = phase != "confirming" && phase != "before_confirm"
						u.Confirmed.Store(u.Running)
						if phase == "before_confirm" {
							u.State = "idle" // boot has run, but confirm has not started yet.
						}
						u.Busy = []busyItem{{MachineID: "box", SessionID: "s1", Title: "working"}}
					}
					var active updateView
					if !inFlight {
						activate()
						active = u.View()
					}
					app := appClient(h)
					transport := p.srv.Client().Transport
					u.Client = &http.Client{Transport: updateCheckTransport(func(r *http.Request) (*http.Response, error) {
						if inFlight {
							if v := u.View(); v.State != "checking" {
								t.Errorf("inactive check state = %q", v.State)
							}
							broadcasts(app, "hub_update") // The initial checking event precedes the install.
							activate()
							active = u.View()
						} else {
							assertUpdateInstallView(t, u.View(), active)
						}
						if result == "error" {
							return nil, errors.New("publisher unavailable")
						}
						return transport.RoundTrip(r)
					})}
					api := updateTestMux(u)
					w := httptest.NewRecorder()
					api.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/v1/hub/update/check", nil))
					wantCode := http.StatusOK
					if result == "error" {
						wantCode = http.StatusBadGateway
					}
					if w.Code != wantCode {
						t.Fatalf("check status = %d, want %d: %s", w.Code, wantCode, w.Body.String())
					}
					v := u.View()
					assertUpdateInstallView(t, v, active)
					if len(u.Settings.History) != 0 {
						t.Fatal("check recorded a held release during an active update")
					}
					if v.LastCheck == nil || !v.LastCheck.After(beforeCheck) {
						t.Fatalf("last_check was not refreshed: %+v", v.LastCheck)
					}
					if result == "error" {
						if u.Release != previous {
							t.Fatal("failed check replaced the cached release")
						}
					} else if v.Latest == nil || v.Latest.Build != build {
						t.Fatalf("latest was not refreshed: %+v", v.Latest)
					}
					if result != "error" {
						var response updateView
						if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
							t.Fatal(err)
						}
						assertUpdateInstallView(t, response, active)
					}
					if len(app.out) == 0 {
						t.Fatal("check did not broadcast the refreshed view")
					}
					publicActive := updateprogram.PublicUpdateView(active, h.userLang())
					for len(app.out) > 0 {
						var event struct{ Update updateView }
						if err := json.Unmarshal(<-app.out, &event); err != nil {
							t.Fatal(err)
						}
						assertUpdateInstallView(t, event.Update, publicActive)
					}
				})
			}
		}
	}
}

func assertUpdateInstallView(t *testing.T, got, want updateView) {
	t.Helper()
	if got.State != want.State || got.Progress != want.Progress || got.Error != want.Error ||
		got.Confirmed != want.Confirmed || !reflect.DeepEqual(got.Busy, want.Busy) {
		t.Fatalf("check changed the install view: got %+v, want %+v", got, want)
	}
}

func TestUpdateCheckWhileWaitingForIdle(t *testing.T) {
	p := newPublisher(t, "v2-202611021700", 202611021700)
	h, m, _, _ := updatingHub(t, p, update.Release)
	u := h.upd
	u.IdleEvery = time.Hour // A later install tick must not hide a check that reset the state.
	setSessions(m, proto.Session{SessionID: "s1", Title: "working", Status: proto.StatusWorking})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if _, err := u.Check(ctx); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { defer close(done); u.Install(ctx, false) }()
	defer func() {
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("install did not stop")
		}
	}()
	waitFor(t, "waiting for idle", func() bool { return u.View().State == "waiting_idle" })
	before := u.View()
	if _, err := u.Check(ctx); err != nil {
		t.Fatal(err)
	}
	assertUpdateInstallView(t, u.View(), before)
}

// Install scripts refresh published checksums independently of the settings
// screen. A response that arrives after a channel switch or install must not
// take over that newer selection or the install's progress.
func TestInstallScriptRefreshPreservesNewerOperation(t *testing.T) {
	for _, next := range []string{"development", "install"} {
		t.Run(next, func(t *testing.T) {
			p := newPublisher(t, "v2-202611021700", 202611021700)
			h, _, _, _ := updatingHub(t, p, update.Release)
			u := h.upd
			h.cfg.Update.Development = &update.DevelopmentConfig{}
			ctx := context.Background()
			if err := u.Load(ctx); err != nil {
				t.Fatal(err)
			}
			candidate := &update.Published{Manifest: &update.Manifest{Version: "web-dev-selected", Build: 202611021800},
				Development: &update.DevelopmentCandidate{Branch: "main", Commit: gitA}}
			transport := p.srv.Client().Transport
			interleaved := false
			u.Client = &http.Client{Transport: updateCheckTransport(func(r *http.Request) (*http.Response, error) {
				if !interleaved {
					interleaved = true
					if next == "development" {
						w := nodePolicyRequest(t, u, http.MethodPut, `{"source":"web-dev"}`)
						if w.Code != http.StatusOK {
							t.Fatalf("channel switch failed: %d", w.Code)
						}
						u.Mu.Lock()
						u.Release = candidate
						u.Mu.Unlock()
					} else {
						u.Mu.Lock()
						u.Running = true // begin reserved the install before its first progress event
						u.Progress, u.ErrText = "hub", "retained install detail"
						u.Mu.Unlock()
					}
				}
				return transport.RoundTrip(r)
			})}
			u.freshRelease(ctx)
			if !interleaved {
				t.Fatal("fixture did not reach the publisher")
			}
			if next == "development" {
				if u.Release != candidate || !u.LastCheck.IsZero() || u.State != "idle" {
					t.Fatal("late published release replaced the development selection")
				}
			} else if u.State != "idle" || u.Progress != "hub" || u.ErrText != "retained install detail" {
				t.Fatal("late published release replaced the reserved install state")
			}
		})
	}
}

func TestInstallScriptRefreshLoadsSelectedChannel(t *testing.T) {
	for _, unavailable := range []bool{false, true} {
		t.Run(map[bool]string{false: "stored development", true: "settings unavailable"}[unavailable], func(t *testing.T) {
			u, st, settings := updaterWithStoredSettings(t)
			settings.Source = "web-dev"
			if err := st.PutSetting(context.Background(), updateSettingsKey, settings); err != nil {
				t.Fatal(err)
			}
			u.h.build = update.Make("v1", update.Release, "1", "https://example.com/releases")
			if unavailable {
				st.readErr = errors.New("settings unavailable")
			}
			requested := false
			u.Client = &http.Client{Transport: updateCheckTransport(func(r *http.Request) (*http.Response, error) {
				requested = true
				return nil, errors.New("unexpected release request")
			})}
			u.freshRelease(context.Background())
			if requested || st.reads != 1 || u.Release != nil {
				t.Fatal("install script refreshed a release without a loaded release selection")
			}
		})
	}
}
