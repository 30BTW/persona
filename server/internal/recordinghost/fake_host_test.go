package recordinghost

import (
	"context"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/meetingbook"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extension/host"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/meetingsession/meetingsessionapp"
)

// fakeProgram is a recording program that keeps no recordings, only the account of what it was let to do.
type fakeProgram struct {
	socket string

	mu         sync.Mutex
	last       uint64 // the last generation; they only go up
	generation uint64 // 0 while it does not run
	resumed    bool   // this run was told to write
	refuses    bool   // it does not resume
	detail     string // what its drain receipt says
	ended      context.Context
	end        context.CancelFunc
	watched    []chan struct{} // closed once a watcher of the run has finished
	afterRead  func()          // what happens once, right after somebody read the generation
}

func (p *fakeProgram) up() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.last++
	p.generation, p.resumed = p.last, false
	p.ended, p.end = context.WithCancel(context.Background())
}

// down ends the run and waits until everyone who watched it has acted.
func (p *fakeProgram) down() {
	p.mu.Lock()
	watched := p.watched
	p.generation, p.resumed, p.watched = 0, false, nil
	if p.end != nil {
		p.end()
	}
	p.mu.Unlock()
	for _, done := range watched {
		<-done
	}
}

func (p *fakeProgram) writes() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.generation != 0 && p.resumed
}

func (p *fakeProgram) Generation() uint64 {
	p.mu.Lock()
	generation, then := p.generation, p.afterRead
	p.afterRead = nil
	p.mu.Unlock()
	if then != nil {
		then()
	}
	return generation
}

func (p *fakeProgram) Spec() host.Spec { return host.Spec{Socket: p.socket} }

func (p *fakeProgram) Client() *http.Client { return http.DefaultClient }

func (p *fakeProgram) BindRun(ctx context.Context) (context.Context, context.CancelFunc, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.generation == 0 {
		return nil, nil, false
	}
	done := make(chan struct{})
	p.watched = append(p.watched, done)
	return p.ended, sync.OnceFunc(func() { close(done) }), true
}

func (p *fakeProgram) Drain(_ context.Context, params extension.DrainParams) (extension.DrainResult, bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.generation == 0 {
		return extension.DrainResult{}, false, host.ErrNotRunning
	}
	if params.Action == extension.DrainActionResume {
		p.resumed = !p.refuses
		return extension.DrainResult{Resumed: p.resumed}, true, nil
	}
	return extension.DrainResult{Detail: p.detail}, true, nil
}

// fakeHost is the extension host with only the recording extension in it.
type fakeHost struct {
	program *fakeProgram
	spec    host.Spec // what the program was started with; its supervisor starts it again with the same

	beforePackage func() // what happens once, as somebody asks for the package

	mu       sync.Mutex
	pkg      *extension.Extension
	signed   bool
	supplies bool
	changed  int
}

func (h *fakeHost) Instance(string) host.Instance { return h }

func (h *fakeHost) Program() host.Program {
	if h.program == nil {
		return nil
	}
	return h.program
}

func (h *fakeHost) Package() *extension.Extension {
	if then := h.beforePackage; then != nil {
		h.beforePackage = nil
		then()
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.pkg == nil {
		return nil
	}
	p := *h.pkg
	return &p
}

func (h *fakeHost) StorageKey() string       { return moduleID }
func (h *fakeHost) ScopeGranted(string) bool { return false }
func (h *fakeHost) SignedOfficial() bool     { return h.signed }
func (h *fakeHost) SuppliesModule() bool     { return h.supplies }

func (h *fakeHost) InstanceChanged() {
	h.mu.Lock()
	h.changed++
	h.mu.Unlock()
}

// runningHost is a host whose recording program runs generation 1.
func runningHost() *fakeHost {
	h := &fakeHost{program: &fakeProgram{}}
	h.program.up()
	return h
}

// openWriter opens recording for the host's current run, without an activation, and returns its token.
func openWriter(svc *Service, program *fakeProgram) (token string) {
	svc.storeCredential(moduleID, "run", "run-token")
	svc.deps.Writer.BindCandidateRun("run", program.Generation(), nil, func() bool { return true })
	svc.deps.Writer.SetCandidateReady("run", program.Generation(), true)
	return "run-token"
}

// recordingPackage is the published recording package, installed and switched on.
func recordingPackage(t testing.TB, source string) *extension.Extension {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("../../../extensions/recording/persona-extension.json"))
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := extension.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return &extension.Extension{Manifest: manifest, Full: manifest,
		Record: extension.Record{ID: moduleID, Source: source, Enabled: true, Granted: manifest.Permissions}}
}

type knowledgeFake struct{ engine *kb.Engine }

func (k knowledgeFake) Get(context.Context) (*kb.Engine, error) { return k.engine, nil }
func (k knowledgeFake) Dir() string                             { return k.engine.Store.Dir }

// recordingPorts are the assistant's real ports over an empty knowledge base.
func recordingPorts(t testing.TB) *meetingbook.Ports {
	t.Helper()
	store, err := kb.NewStore(filepath.Join(t.TempDir(), "kb"))
	if err != nil {
		t.Fatal(err)
	}
	sessions := meetingsessionapp.NewService(nil)
	return meetingbook.NewRecordingBridgeProvider(func() *meetingsessionapp.Service { return sessions },
		knowledgeFake{engine: &kb.Engine{Store: store}}, context.Background, nil, nil, nil)
}

// programSocket answers the host's private reads as a program without recordings does.
func programSocket(t testing.TB) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "rp-") // a socket needs a short path
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "p.sock")
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"active":[]}`))
	})}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close(); _ = os.RemoveAll(dir) })
	return path
}
