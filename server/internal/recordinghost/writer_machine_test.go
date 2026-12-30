package recordinghost

import (
	"errors"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/assistant/meetingbook"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extension/host"
	"github.com/nwverse/persona/server/internal/i18n"
)

const uploadRoute = "PUT /api/v1/recordings/11111111-1111-4111-8111-111111111111/title"

// writerMachine drives the real Service and RecordingRuntime through what an owner, a crash and a supervisor can do, in
// any order. The program and the assistant's own route are accounts only: who was let to write, and when.
type writerMachine struct {
	host     *fakeHost
	ports    *meetingbook.Ports
	packages map[string]*extension.Extension
	dir      string
	svc      *Service

	// what the owner chose, and what is installed
	moduleOn, enabled bool
	trusted           bool
	compiled          bool // this build has the built-in program
	// this manager
	spec    host.Spec
	runID   string // the program's current run, "" when none
	token   string
	open    bool // that run was activated
	oldRuns []string
}

// supplied: recording is on, and the built-in program or the official package is there for it.
func (m *writerMachine) supplied() bool {
	return m.moduleOn && (m.compiled || m.host.supplies)
}

// mayRun: and the package in the slot, switched on, is one that may write.
func (m *writerMachine) mayRun() bool { return m.supplied() && m.enabled && m.trusted }

func (m *writerMachine) start(t *rapid.T) {
	m.svc = New(moduleID, m.dir, WithInstances(m.host), WithWriter(meetingbook.NewRecordingRuntime(m.moduleOn, m.compiled, m.ports)))
	m.host.program = &fakeProgram{socket: m.host.program.socket}
	m.oldRuns = nil
	m.apply(t)
}

// apply is what the manager does for the recording extension whenever its installation or switch changes.
func (m *writerMachine) apply(t *rapid.T) {
	m.host.program.down()
	m.svc.RevokeRun(moduleID, 0)
	m.svc.PackageChanged(moduleID)
	m.open, m.runID, m.token = false, "", ""
	withheld := m.svc.Withheld(moduleID) != nil
	if want := !m.mayRun(); withheld != want {
		t.Fatalf("withheld %v, want %v", withheld, want)
	}
	if !withheld {
		m.spec = host.Spec{}
		m.svc.BindRun(moduleID, &m.spec)
		m.run()
	}
}

func (m *writerMachine) run() {
	env := m.spec.StartEnv()
	m.host.program.up()
	m.runID, m.token, m.open = tokenFromEnv(env, c5dRunEnv), tokenFromEnv(env, captureTokenEnv), false
	m.oldRuns = append(m.oldRuns, m.runID)
}

func (m *writerMachine) Restart(t *rapid.T) {
	m.host.program.down()
	m.svc.Close()
	m.moduleOn = rapid.IntRange(0, 4).Draw(t, "module") > 0
	m.compiled = rapid.Bool().Draw(t, "compiled")
	m.start(t)
}

func (m *writerMachine) SwitchExtension(t *rapid.T) {
	m.enabled = !m.enabled
	m.setPackage(m.host.pkg.Record.Source)
	m.apply(t)
}

func (m *writerMachine) ReplacePackage(t *rapid.T) {
	source := rapid.SampledFrom([]string{extension.SourceBuiltin, extension.SourceInstalled, extension.SourceDev}).Draw(t, "source")
	m.host.signed = rapid.Bool().Draw(t, "signed")
	m.setPackage(source)
	m.apply(t)
}

func (m *writerMachine) setPackage(source string) {
	p := *m.packages[source]
	p.Record.Enabled = m.enabled
	m.host.mu.Lock()
	m.host.pkg = &p
	m.host.mu.Unlock()
	official := source == extension.SourceInstalled && m.host.signed
	m.trusted, m.host.supplies = source == extension.SourceBuiltin || official, official && m.enabled
}

// Activate answers a run that came up. The answer to an earlier run may come late.
func (m *writerMachine) Activate(t *rapid.T) {
	if len(m.oldRuns) == 0 {
		t.Skip("nothing ran")
	}
	runID := rapid.OneOf(rapid.Just(m.oldRuns[len(m.oldRuns)-1]), rapid.SampledFrom(m.oldRuns)).Draw(t, "run")
	m.svc.activate(moduleID, runID)
	m.open = m.open || runID == m.runID && m.runID != ""
}

func (m *writerMachine) Crash(t *rapid.T) {
	if m.runID == "" {
		t.Skip("nothing runs")
	}
	m.host.program.down()
	m.run() // its supervisor
}

// RestartDuringActivation restarts the program while the current run's activation is between its credential check and
// BindCandidateRun: the package ask is the pause point. The new run may already be activated when the old one goes on.
func (m *writerMachine) RestartDuringActivation(t *rapid.T) {
	if m.runID == "" {
		t.Skip("nothing runs")
	}
	runID := m.runID
	activateNew := rapid.Bool().Draw(t, "activate-new-run")
	m.host.beforePackage = func() {
		m.host.beforePackage = nil
		m.host.program.down()
		m.run()
		if activateNew {
			m.svc.activate(moduleID, m.runID)
			m.open = true
		}
	}
	m.svc.activate(moduleID, runID)
	m.host.beforePackage = nil
}

// RestartAfterRequestRead restarts the program right after a request read the generation, the point where the
// credentials lock decides whether the read stays valid. The new run may be activated once the request is over, or left
// waiting; Check then asks for exactly that state.
func (m *writerMachine) RestartAfterRequestRead(t *rapid.T) {
	if !m.open {
		t.Skip("no open run to request")
	}
	oldToken := m.token
	activateNew := rapid.Bool().Draw(t, "activate-new-run")
	restarted := make(chan struct{})
	restart := func() {
		defer close(restarted)
		m.host.program.down()
		m.run()
	}
	m.host.program.afterRead = func() {
		// On the fixed code the credentials lock is held across the generation read, so the restart waits for the
		// request; without that lock the restart completes before the credential is read.
		if m.svc.mu.TryLock() {
			m.svc.mu.Unlock()
			restart()
			return
		}
		go restart()
	}
	reached, gotToken := false, ""
	request(m.svc, moduleID, uploadRoute, func(r *http.Request) {
		reached = true
		gotToken, _ = host.ProxyCredential(r.Context())
	})
	<-restarted
	m.host.program.afterRead = nil
	if reached && gotToken != oldToken {
		t.Fatalf("a request admitted after the generation read carried token %q, want %q", gotToken, oldToken)
	}
	if activateNew {
		// Activated after the request, as the supervisor does once the new process is up.
		m.svc.activate(moduleID, m.runID)
		m.open = true
	}
}

// Check asks both ways in after every step.
func (m *writerMachine) Check(t *rapid.T) {
	writes := m.host.program.writes()
	if writes != m.open || writes && !m.mayRun() {
		t.Fatalf("the program writes %v: %+v", writes, m)
	}
	if !m.mayRun() && (m.host.program.Generation() != 0 || m.token != "") {
		t.Fatalf("a program that may not write runs with token %q", m.token)
	}
	if m.svc.deps.Writer.Ready() != m.open {
		t.Fatalf("ready %v, want %v", !m.open, m.open)
	}
	ask := func(id string) (reached bool, token string) {
		w := request(m.svc, id, uploadRoute, func(r *http.Request) {
			reached = true
			token, _ = host.ProxyCredential(r.Context())
		})
		if reached == (w.Code == http.StatusServiceUnavailable) {
			t.Fatalf("reached %v and answered %d", reached, w.Code)
		}
		return reached, token
	}
	if reached, token := ask(moduleID); reached != m.open || token != m.token && reached {
		t.Fatalf("the program was reached %v with token %q, want %v with %q", reached, token, m.open, m.token)
	}
	assistant, _ := ask("")
	if want := !m.supplied(); assistant != want {
		t.Fatalf("the assistant's own route was reached %v, want %v", assistant, want)
	}
	if assistant && writes {
		t.Fatal("two writers")
	}
}

// At any moment at most one run may write recordings, and only one that was activated, whatever happens to the program,
// the package, the owner's switches and the manager.
func TestAtMostOneRecordingWriter(t *testing.T) {
	packages := map[string]*extension.Extension{}
	for _, source := range []string{extension.SourceBuiltin, extension.SourceInstalled, extension.SourceDev} {
		packages[source] = recordingPackage(t, source)
	}
	socket, ports, dir := programSocket(t), recordingPorts(t), t.TempDir()
	rapid.Check(t, func(rt *rapid.T) {
		m := &writerMachine{host: &fakeHost{program: &fakeProgram{socket: socket}}, ports: ports,
			packages: packages, dir: dir, moduleOn: true, compiled: true, enabled: true}
		m.setPackage(extension.SourceBuiltin)
		m.start(rt)
		defer func() {
			m.host.program.down()
			m.svc.Close()
		}()
		rt.Repeat(rapid.StateMachineActions(m))
	})
}

// Requests while the program ends and comes back: each one that is let in carries the token of a run that was open, never
// of one that was not activated yet, and never none.
func TestRequestsFollowARunThatWasOpen(t *testing.T) {
	svc, h := candidateService(t)
	var opened sync.Map // the tokens of the runs that were being opened
	var requests sync.WaitGroup
	var letIn atomic.Int64
	over := make(chan struct{})
	for range 8 {
		requests.Go(func() {
			for {
				select {
				case <-over:
					return
				default:
				}
				request(svc, moduleID, uploadRoute, func(r *http.Request) {
					letIn.Add(1)
					token, _ := host.ProxyCredential(r.Context())
					if _, ok := opened.Load(token); !ok {
						t.Errorf("a request was let in with token %q", token)
					}
				})
			}
		})
	}
	for range 200 {
		runID, token := startRun(t, svc, h)
		request(svc, moduleID, uploadRoute, func(*http.Request) { t.Error("let in before the run was activated") })
		opened.Store(token, true)
		if svc.activate(moduleID, runID); !svc.deps.Writer.Ready() {
			t.Error("a run was not activated")
		}
		request(svc, moduleID, uploadRoute, func(*http.Request) { letIn.Add(1) })
		h.program.down()
	}
	close(over)
	if requests.Wait(); letIn.Load() == 0 {
		t.Error("no request was let in")
	}
}

// A run ends while it is being activated: recording is not left open for it.
func TestAnActivationLosesToTheEndOfItsRun(t *testing.T) {
	for range 50 {
		svc, h := candidateService(t)
		runID, _ := startRun(t, svc, h)
		var both sync.WaitGroup
		both.Go(func() { svc.activate(moduleID, runID) })
		both.Go(h.program.down)
		both.Wait()
		h.program.down() // whoever began to watch it has acted
		if svc.deps.Writer.Ready() {
			t.Fatal("recording is open for a run that has ended")
		}
	}
}

// What the runtime answers for an extension it does not serve.
func TestOtherExtensionsAreLeftToTheManager(t *testing.T) {
	svc := New(moduleID, t.TempDir(), WithInstances(&fakeHost{}))
	if err := svc.Withheld("mail"); err != nil {
		t.Errorf("another extension is withheld: %v", err)
	}
	svc.PackageChanged("mail")
}

// Recording is present on a build without the built-in only while the complete official package supplies it.
func TestPackageChangedSuppliesRecording(t *testing.T) {
	writer := meetingbook.NewRecordingRuntime(true, false, nil)
	h := &fakeHost{}
	svc := New(moduleID, t.TempDir(), WithInstances(h), WithWriter(writer))
	whole := recordingPackage(t, extension.SourceInstalled)
	partial := *whole
	partial.Full = whole.Full.Without([]string{"api/recording"})
	for _, tc := range []struct {
		name     string
		pkg      *extension.Extension
		supplies bool
		want     bool
	}{
		{"nothing installed", nil, true, false},
		{"the package, not approved or switched off", whole, false, false},
		{"an incomplete one", &partial, true, false},
		{"the whole one", whole, true, true},
		{"removed again", nil, false, false},
	} {
		h.pkg, h.supplies, h.signed = tc.pkg, tc.supplies, tc.supplies
		svc.PackageChanged(moduleID)
		if writer.Enabled() != tc.want || (svc.Withheld(moduleID) == nil) != tc.want {
			t.Errorf("%s: recording is present %v, withheld %v", tc.name, writer.Enabled(), svc.Withheld(moduleID))
		}
		refused := request(svc, "", uploadRoute, func(*http.Request) {}).Code == http.StatusServiceUnavailable
		if refused != tc.want { // only for as long as its program starts
			t.Errorf("%s: a recording request was refused %v", tc.name, refused)
		}
	}
}

// The two reasons the program may not run while no package is loaded, each in its own words.
func TestWithheldSaysWhy(t *testing.T) {
	for _, tc := range []struct {
		name   string
		writer *meetingbook.RecordingRuntime
		want   string
	}{
		{"switched off", meetingbook.NewRecordingRuntime(false, true, nil), "extension-identity.recording_off"},
		{"switched off, without the built-in", meetingbook.NewRecordingRuntime(false, false, nil), "extension-identity.recording_off"},
		{"no official package", meetingbook.NewRecordingRuntime(true, false, nil), "extension-identity.recording_not_supplied"},
		{"the built-in is there", meetingbook.NewRecordingRuntime(true, true, nil), ""},
	} {
		err := New(moduleID, t.TempDir(), WithWriter(tc.writer)).Withheld(moduleID)
		why := new(i18n.Message)
		if tc.want == "" && err != nil || tc.want != "" && (!errors.As(err, &why) || why.Key != tc.want) {
			t.Errorf("%s: %v, want %q", tc.name, err, tc.want)
		}
		for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
			if tc.want != "" && (i18n.T(lang, tc.want) == "" || i18n.T(lang, tc.want) == tc.want) {
				t.Errorf("%s: no words in %s", tc.name, lang)
			}
		}
	}
}
