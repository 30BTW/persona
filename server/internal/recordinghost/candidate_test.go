package recordinghost

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"testing"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/assistant/meetingbook"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extension/host"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Only a built-in or officially signed local package in its own slot may write recordings, and whether it took a
// built-in over changes nothing.
func TestTrustedSourceProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		rec := extension.Record{ID: moduleID,
			Source: rapid.SampledFrom([]string{extension.SourceBuiltin, extension.SourceInstalled, extension.SourceDev,
				extension.SourceHubJSON, "", "other"}).Draw(rt, "source"),
			StorageID:          rapid.SampledFrom([]string{"", moduleID, "other"}).Draw(rt, "storage"),
			BuiltinPredecessor: rapid.Bool().Draw(rt, "tookOver"),
		}
		if rapid.Bool().Draw(rt, "remote") {
			rec.Remote = &extension.Remote{HTTPSocket: "/tmp/remote.sock"}
		}
		signed := rapid.Bool().Draw(rt, "signed")
		want := rec.Remote == nil && rec.StorageID != "other" &&
			(rec.Source == extension.SourceBuiltin || rec.Source == extension.SourceInstalled && signed)
		got := trustedSource(moduleID, rec, func() bool { return signed })
		if got != want {
			rt.Fatalf("%+v signed %v: trusted %v, want %v", rec, signed, got, want)
		}
		rec.BuiltinPredecessor = !rec.BuiltinPredecessor
		if trustedSource(moduleID, rec, func() bool { return signed }) != got {
			rt.Fatalf("taking a built-in over changed the answer for %+v", rec)
		}
	})
}

func candidateService(t *testing.T) (*Service, *fakeHost) {
	t.Helper()
	h := &fakeHost{program: &fakeProgram{socket: programSocket(t)}, pkg: recordingPackage(t, extension.SourceBuiltin)}
	svc := New(moduleID, t.TempDir(), WithInstances(h), WithLogf(t.Logf),
		WithWriter(meetingbook.NewRecordingRuntime(true, true, recordingPorts(t))))
	return svc, h
}

// startRun starts the program as the manager does, up to the point where it asks to be activated.
func startRun(t *testing.T, svc *Service, h *fakeHost) (runID, token string) {
	t.Helper()
	h.spec = host.Spec{}
	svc.BindRun(moduleID, &h.spec)
	return h.comeUp(t)
}

// comeUp starts the program once more with what it was started with, as its supervisor does after a crash.
func (h *fakeHost) comeUp(t *testing.T) (runID, token string) {
	t.Helper()
	env := h.spec.StartEnv()
	h.program.up()
	if tokenFromEnv(env, c5dPausedEnv) != "1" {
		t.Fatal("the program was started without being told to wait")
	}
	return tokenFromEnv(env, c5dRunEnv), tokenFromEnv(env, captureTokenEnv)
}

func TestActivationOpensRecordingForItsRunOnly(t *testing.T) {
	svc, h := candidateService(t)
	writer := svc.deps.Writer
	runID, _ := startRun(t, svc, h)
	svc.activate(moduleID, runID)
	if gotRun, gotGeneration := writer.RunIdentity(); !writer.Ready() || gotRun != runID || gotGeneration != 1 || h.changed != 1 {
		t.Fatalf("ready %v for run %q generation %d, told %d times", writer.Ready(), gotRun, gotGeneration, h.changed)
	}
	h.program.down()
	if writer.Ready() || h.changed != 2 {
		t.Fatalf("ready %v after the run ended, told %d times", writer.Ready(), h.changed)
	}
	next, _ := startRun(t, svc, h)
	if svc.activate(moduleID, runID); writer.Ready() || h.program.writes() {
		t.Fatal("the first run's late activation opened recording for the second")
	}
	if svc.activate(moduleID, next); !writer.Ready() {
		t.Fatal("the second run was not activated")
	}
}

// unfitPackages are what makes a package one that may not write recordings.
var unfitPackages = map[string]func(*fakeHost){
	"broken":                    func(h *fakeHost) { h.pkg.Problem = "broken" },
	"switched off":              func(h *fakeHost) { h.pkg.Record.Enabled = false },
	"an upgrade to be approved": func(h *fakeHost) { h.pkg.PendingBuiltin = h.pkg.Manifest },
	"installed unsigned":        func(h *fakeHost) { h.pkg.Record.Source = extension.SourceInstalled },
	"from a developer":          func(h *fakeHost) { h.pkg.Record.Source, h.signed = extension.SourceDev, true },
	"another storage slot":      func(h *fakeHost) { h.pkg.Record.StorageID = "other" },
	"permissions ungiven":       func(h *fakeHost) { h.pkg.Record.Granted = extension.Permissions{} },
	"a route is missing":        func(h *fakeHost) { h.pkg.Manifest = h.pkg.Manifest.Without([]string{"api/recording"}) },
}

// A build with the built-in program, and in the slot a package that may not write: it is not started.
func TestWithheldJudgesThePackageInTheSlot(t *testing.T) {
	for name, change := range unfitPackages {
		svc, h := candidateService(t)
		if err := svc.Withheld(moduleID); err != nil {
			t.Fatalf("the built-in is withheld: %v", err)
		}
		change(h)
		if why := new(i18n.Message); !errors.As(svc.Withheld(moduleID), &why) || why.Key != "extension-identity.recording_not_supplied" {
			t.Errorf("%s: %v", name, svc.Withheld(moduleID))
		}
	}
	svc, h := candidateService(t)
	h.pkg.Record.Source, h.signed = extension.SourceInstalled, true
	if err := svc.Withheld(moduleID); err != nil {
		t.Errorf("the official package is withheld: %v", err)
	}
}

// Every start is asked for anew: what the program was prepared with may have left the slot, or lost its trust, since.
func TestEveryStartAsksForThePackageAgain(t *testing.T) {
	start := func(change func(h *fakeHost, spec *host.Spec)) error {
		svc, h := candidateService(t)
		spec := host.Spec{Moved: func() bool { return false }}
		change(h, &spec)
		svc.BindRun(moduleID, &spec)
		return spec.Check(t.Context())
	}
	if err := start(func(*fakeHost, *host.Spec) {}); err != nil {
		t.Errorf("the built-in is refused: %v", err)
	}
	refused := maps.Clone(unfitPackages)
	refused["no package"] = func(h *fakeHost) { h.pkg = nil }
	for name, unfit := range refused {
		if err := start(func(h *fakeHost, _ *host.Spec) { unfit(h) }); err == nil {
			t.Errorf("%s: it was started", name)
		}
	}
	if err := start(func(_ *fakeHost, spec *host.Spec) { spec.Moved = func() bool { return true } }); !errors.Is(err, extension.ErrSettingsMoved) {
		t.Errorf("another package took the slot: %v", err)
	}
	own := errors.New("its own reason")
	if err := start(func(_ *fakeHost, spec *host.Spec) { spec.Check = func(context.Context) error { return own } }); !errors.Is(err, own) {
		t.Errorf("the check it had: %v", err)
	}
}

// The same rule once more before a run is told to write: the package may have changed since it was started.
func TestActivationRefusesAPackageThatMayNotWrite(t *testing.T) {
	refused := maps.Clone(unfitPackages)
	refused["no package"] = func(h *fakeHost) { h.pkg = nil }
	refused["it does not resume"] = func(h *fakeHost) { h.program.refuses = true }
	refused["it has already ended"] = func(h *fakeHost) { h.program.down() }
	for name, change := range refused {
		t.Run(name, func(t *testing.T) {
			svc, h := candidateService(t)
			runID, _ := startRun(t, svc, h)
			change(h)
			if svc.activate(moduleID, runID); svc.deps.Writer.Ready() || h.program.writes() {
				t.Fatal("recording was opened")
			}
		})
	}
	t.Run("installed and signed", func(t *testing.T) {
		svc, h := candidateService(t)
		h.pkg.Record.Source, h.signed = extension.SourceInstalled, true
		runID, _ := startRun(t, svc, h)
		if svc.activate(moduleID, runID); !svc.deps.Writer.Ready() {
			t.Fatal("the official package was not activated")
		}
	})
}

// The run ends after it was checked and before it is watched: there is no run to bind, and recording closes again.
func TestRecordingClosesWhenTheRunEndedBeforeItWasWatched(t *testing.T) {
	svc, h := candidateService(t)
	writer := svc.deps.Writer
	writer.BindCandidateRun("run", 1, nil, func() bool { return true })
	writer.SetCandidateReady("run", 1, true)
	(&candidateRun{s: svc, id: moduleID, program: new(host.Proc), runID: "run", generation: 1}).closeWithRun()
	if writer.Ready() || h.changed != 1 {
		t.Fatalf("recording open %v with no program behind it, told %d times", writer.Ready(), h.changed)
	}
}

// What the host asks through a run fails once another run took its place.
func TestARunIsNotAskedForTheNextOne(t *testing.T) {
	svc, h := candidateService(t)
	runID, token := startRun(t, svc, h)
	run := &candidateRun{s: svc, id: moduleID, program: h.program, runID: runID, generation: 1, token: token}
	h.program.mu.Lock()
	h.program.detail = `{"phone_ids":["phone"],"capture_ids":["lark"],"active_captures":2}`
	h.program.mu.Unlock()
	if ids, err := run.ConnectionIDs(t.Context()); err != nil || !maps.Equal(ids, map[string]bool{"phone": true, "lark": true}) {
		t.Fatalf("its open connections: %v, %v", ids, err)
	}
	h.program.down()
	startRun(t, svc, h)
	if _, err := run.ConnectionIDs(t.Context()); err == nil {
		t.Error("the next run answered for the old one")
	}
	if _, _, _, err := run.RoomToolCall(t.Context(), "r1", "meeting_now", nil); err == nil {
		t.Error("a private call for the old run went on")
	}
}

// The next run already has its token while the writer still names the one before: a request gets neither.
func TestARequestIsNotHandedToTheNextRun(t *testing.T) {
	h := runningHost()
	svc := New(moduleID, t.TempDir(), WithInstances(h), WithWriter(meetingbook.NewRecordingRuntime(true, true, nil)))
	openWriter(svc, h.program)
	h.program.up()
	svc.storeCredential(moduleID, "next", "next-token")
	w := request(svc, moduleID, "GET /api/v1/recordings/r1/live", func(*http.Request) { t.Error("the next run was reached") })
	if w.Code != http.StatusServiceUnavailable {
		t.Errorf("answered %d, want 503", w.Code)
	}
}

// The program restarts right after a request read the generation of the run before: the request does not take the next
// run's credential for the old one, so the next run is activated and served.
func TestARequestDuringARestartLeavesTheNextRunItsCredential(t *testing.T) {
	svc, h := candidateService(t)
	first, token := startRun(t, svc, h)
	if svc.activate(moduleID, first); !svc.deps.Writer.Ready() {
		t.Fatal("the first run was not activated")
	}
	var next, nextToken string
	restarted := make(chan struct{})
	restart := func() {
		defer close(restarted)
		h.program.down()
		next, nextToken = h.comeUp(t)
	}
	h.program.mu.Lock()
	h.program.afterRead = func() {
		if !svc.mu.TryLock() { // the reader holds the credentials: the restart has to wait for it
			go restart()
			return
		}
		svc.mu.Unlock()
		restart()
	}
	h.program.mu.Unlock()
	request(svc, moduleID, uploadRoute, func(r *http.Request) {
		if got, _ := host.ProxyCredential(r.Context()); got != token {
			t.Errorf("a request let in to the first run carries token %q, want that run's", got)
		}
	})
	<-restarted
	if svc.activate(moduleID, next); !svc.deps.Writer.Ready() {
		t.Fatal("the next run was not activated")
	}
	sent := ""
	if w := request(svc, moduleID, uploadRoute, func(r *http.Request) { sent, _ = host.ProxyCredential(r.Context()) }); sent != nextToken {
		t.Errorf("answered %d with token %q, want the next run's", w.Code, sent)
	}
}

// The first run's activation stands still halfway while the program restarts and the next run is activated: as it goes on,
// it takes nothing back from the next run.
func TestALateActivationLeavesTheNextRunOpen(t *testing.T) {
	svc, h := candidateService(t)
	writer := svc.deps.Writer
	first, _ := startRun(t, svc, h)
	var next, nextToken string
	h.beforePackage = func() {
		h.program.down()
		next, nextToken = h.comeUp(t)
		if svc.activate(moduleID, next); !writer.Ready() {
			t.Fatal("the next run was not activated")
		}
	}
	svc.activate(moduleID, first)
	if runID, generation := writer.RunIdentity(); next == "" || runID != next || generation != 2 || !writer.Ready() {
		t.Errorf("run %q generation %d is ready %v, want run %q generation 2 still open", runID, generation, writer.Ready(), next)
	}
	sent := ""
	if w := request(svc, moduleID, uploadRoute, func(r *http.Request) { sent, _ = host.ProxyCredential(r.Context()) }); sent != nextToken {
		t.Errorf("an upload was answered %d with token %q, want the next run's", w.Code, sent)
	}
	h.program.mu.Lock()
	h.program.detail = `{"phone_ids":["phone"]}`
	h.program.mu.Unlock()
	if ids, err := writer.RecordingConnectionIDs(t.Context()); err != nil || !ids["phone"] {
		t.Errorf("the open connections are asked of the first run: %v, %v", ids, err)
	}
}

// Which requests recording may refuse, and which it must leave alone.
func TestWhoMayServeARecordingRequest(t *testing.T) {
	off := meetingbook.NewRecordingRuntime(false, true, nil)
	on := func() *meetingbook.RecordingRuntime { return meetingbook.NewRecordingRuntime(true, true, nil) }
	unsupplied := meetingbook.NewRecordingRuntime(true, false, nil) // on, in a build without the program and with no package
	const upload, title, other = "PUT /api/v1/recordings/r1", "PUT /api/v1/recordings/r1/title", "GET /api/v1/mail/inbox"
	for _, tc := range []struct {
		name    string
		writer  *meetingbook.RecordingRuntime
		open    bool
		id      string
		route   string
		refused bool
	}{
		{"open", on(), true, moduleID, title, false},
		{"starting", on(), false, moduleID, title, true},
		{"starting, no extension serves it", on(), false, "", upload, true},
		{"starting, another extension claims it", on(), false, "mail", upload, true},
		{"starting, another extension's own route", on(), false, "mail", other, false},
		{"starting, a route nobody serves", on(), false, "", other, false},
		{"nothing supplies it, the recording extension", unsupplied, false, moduleID, title, true},
		{"nothing supplies it, the assistant's own route", unsupplied, false, "", upload, false},
		{"nothing supplies it, another extension", unsupplied, false, "mail", other, false},
		{"switched off, the recording extension", off, false, moduleID, title, true},
		{"switched off, the assistant's own route", off, false, "", upload, false},
		{"switched off, another extension", off, false, "mail", other, false},
		{"no recording at all, another extension", nil, false, "mail", other, false},
		{"no recording at all, the recording extension", nil, false, moduleID, title, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := runningHost()
			svc := New(moduleID, t.TempDir(), WithInstances(h), WithWriter(tc.writer))
			var token string
			if tc.open {
				token = openWriter(svc, h.program)
			}
			reached, sent := false, ""
			w := request(svc, tc.id, tc.route, func(r *http.Request) {
				reached = true
				sent, _ = host.ProxyCredential(r.Context())
			})
			if reached == tc.refused || tc.refused != (w.Code == http.StatusServiceUnavailable) || sent != token {
				t.Errorf("reached %v with token %q, answered %d; want refused %v and token %q", reached, sent, w.Code, tc.refused, token)
			}
		})
	}
}
