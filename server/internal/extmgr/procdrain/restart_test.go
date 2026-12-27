package procdrain_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/extmgr/procdrain"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/moduleswitch"
)

// These tests run a real manager with an extension whose program is this test binary: it notes when it starts and when
// it is asked to drain, and with "hangs" beside its notes it never finishes.
const notesEnv = "PERSONA_TEST_RESTART_NOTES"

func TestMain(m *testing.M) {
	dir := os.Getenv(notesEnv)
	if dir == "" {
		os.Exit(m.Run())
	}
	note := func(what string) {
		f, err := os.OpenFile(filepath.Join(dir, "notes"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			panic(err)
		}
		_, _ = fmt.Fprintln(f, what)
		_ = f.Close()
	}
	_ = ext.Serve(context.Background(), os.Stdin, os.Stdout, ext.Program{ID: os.Getenv(notesEnv + "_ID"), Version: "1.0.0",
		Init: func(context.Context, *ext.Init, *ext.Hub) (map[string]any, error) { note("start"); return nil, nil },
		Drain: func(ctx context.Context, req wire.DrainParams) (wire.DrainResult, error) {
			note(string(req.Action) + " " + req.Reason)
			if _, err := os.Stat(filepath.Join(dir, "hangs")); err == nil {
				<-ctx.Done()
				return wire.DrainResult{}, ctx.Err()
			}
			return wire.DrainResult{Drained: true, SafeToCutover: true}, nil
		}})
}

type host struct {
	t   *testing.T
	srv *httptest.Server
}

func newHost(t *testing.T) *host {
	t.Helper()
	dir, err := os.MkdirTemp("", "drain-") // sockets need a short path
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	m := extmgr.New(extmgr.Options{Dir: dir, Config: &extmgr.Config{Listen: ":18660", Token: "test"}, Modules: moduleswitch.Set{},
		Lang: func() i18n.Lang { return i18n.En }, Logf: func(string, ...any) {}})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- m.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	select {
	case <-m.Started():
	case <-time.After(30 * time.Second):
		t.Fatal("the manager did not start")
	}
	h := &host{t: t, srv: httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Header.Set(extwire.HeaderRole, "full")
		r.Header.Set(extwire.HeaderOwner, "1")
		m.ServeHTTP(w, r)
	}))}
	t.Cleanup(h.srv.Close)
	return h
}

func (h *host) call(method, path, body string) error {
	req, err := http.NewRequest(method, h.srv.URL+path, strings.NewReader(body))
	if err != nil {
		return err
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if raw, _ := io.ReadAll(res.Body); res.StatusCode != http.StatusOK {
		return fmt.Errorf("%s %s: %d %s", method, path, res.StatusCode, raw)
	}
	return nil
}

func (h *host) ok(method, path, body string) {
	h.t.Helper()
	if err := h.call(method, path, body); err != nil {
		h.t.Fatal(err)
	}
}

// run installs and starts extension id, whose program keeps its notes in the directory returned.
func (h *host) run(id string, hangs bool) string {
	h.t.Helper()
	pkg, notes := h.t.TempDir(), h.t.TempDir()
	self, err := os.Executable()
	if err != nil {
		h.t.Fatal(err)
	}
	files := map[string]string{
		filepath.Join(pkg, "run"): fmt.Sprintf("#!/bin/sh\n%s='%s' %s_ID='%s' exec '%s'\n", notesEnv, notes, notesEnv, id, self),
		filepath.Join(pkg, extension.ManifestFile): fmt.Sprintf(`{"manifest_version":1,"id":%q,"name":%q,"version":"1.0.0","engines":{"plugin_protocol":1},
			"runtime":{"command":{%q:"run"}},"activation_events":["on_startup"],"upgrade":{"writer_drain":true},
			"contributes":{"connectors":[{"id":%q,"name":%q,"capabilities":["status"]}]}}`, id, id, runtime.GOOS+"-"+runtime.GOARCH, id, id),
	}
	if hangs {
		files[filepath.Join(notes, "hangs")] = ""
	}
	for path, text := range files {
		if err := os.WriteFile(path, []byte(text), 0o700); err != nil {
			h.t.Fatal(err)
		}
	}
	h.ok("POST", "/api/v1/extensions/-/dev", fmt.Sprintf(`{"dir":%q}`, pkg))
	h.noted(notes, "start")
	return notes
}

func notesIn(dir string) string {
	raw, _ := os.ReadFile(filepath.Join(dir, "notes"))
	return strings.Join(strings.Fields(strings.ReplaceAll(string(raw), " ", ":")), " ")
}

func (h *host) noted(dir, want string) {
	h.t.Helper()
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for deadline := time.After(30 * time.Second); notesIn(dir) != want; {
		select {
		case <-tick.C:
		case <-deadline:
			h.t.Fatalf("the program noted %q, want %q", notesIn(dir), want)
		}
	}
}

func setWait(t *testing.T, wait time.Duration) {
	was := procdrain.RestartWait
	procdrain.RestartWait = wait
	t.Cleanup(func() { procdrain.RestartWait = was })
}

// A program that does not finish is replaced all the same once its time is over.
func TestAProgramThatDoesNotFinishIsRestarted(t *testing.T) {
	setWait(t, 300*time.Millisecond)
	h := newHost(t)
	notes := h.run("slow", true)
	h.ok("POST", "/api/v1/extensions/slow/-/restart", `{}`)
	h.noted(notes, "start drain:restart start")
}

// An extension taken away is stopped at once: its program is not asked to finish.
func TestAnUninstalledProgramIsNotWaitedFor(t *testing.T) {
	setWait(t, time.Minute)
	h := newHost(t)
	notes := h.run("gone", true)
	from := time.Now()
	h.ok("DELETE", "/api/v1/extensions/gone/-/dev", ``)
	if took := time.Since(from); took > 20*time.Second || notesIn(notes) != "start" {
		t.Fatalf("taking it away took %v, notes %q", took, notesIn(notes))
	}
}

// While one program finishes, another extension restarts, and the one that finishes can be taken away at once.
func TestAProgramThatFinishesHoldsNobodyUp(t *testing.T) {
	setWait(t, time.Minute)
	h := newHost(t)
	slow, other := h.run("slow", true), h.run("other", false)
	from := time.Now()
	restarted := make(chan error, 1)
	go func() { restarted <- h.call("POST", "/api/v1/extensions/slow/-/restart", `{}`) }()
	h.noted(slow, "start drain:restart")
	h.ok("POST", "/api/v1/extensions/other/-/restart", `{}`)
	h.noted(other, "start drain:restart start")
	h.ok("DELETE", "/api/v1/extensions/slow/-/dev", ``)
	<-restarted // what a restart of an extension that is gone answers is not the point here
	if took := time.Since(from); took > 40*time.Second || notesIn(slow) != "start drain:restart" {
		t.Fatalf("took %v, notes %q", took, notesIn(slow))
	}
}
