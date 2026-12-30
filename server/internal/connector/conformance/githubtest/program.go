package githubtest

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/builtinext"
	"github.com/nwverse/persona/server/internal/connector/proc"
	"github.com/nwverse/persona/server/internal/connector/serve"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extension/host"
	"github.com/nwverse/persona/server/internal/moduleswitch"
	"github.com/nwverse/persona/server/internal/proto"
)

// RunChild serves the registered program in a test process. Only this
// process redirects GitHub traffic to the synthetic upstream.
func RunChild() {
	if len(os.Args) != 4 || os.Args[1] != "github-fixture" {
		return
	}
	run, ok := builtinext.LookupProgram("github")
	http.DefaultTransport = upstream{os.Args[2], os.Args[3] == "inbox"}
	if !ok || run(context.Background(), "1.0.0") != nil {
		os.Exit(1)
	}
	os.Exit(0)
}

type upstream struct {
	address string
	inbox   bool
}

func (u upstream) RoundTrip(r *http.Request) (*http.Response, error) {
	if !u.inbox && r.URL.Path == "/notifications" {
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("[]"))}, nil
	}
	if r.URL.Host != "api.github.com" || !strings.HasPrefix(u.address, "127.0.0.1:") {
		return nil, errors.New("unexpected GitHub fixture destination")
	}
	req := r.Clone(r.Context())
	req.URL.Scheme, req.URL.Host = "http", u.address
	return (&http.Transport{DisableKeepAlives: true}).RoundTrip(req)
}

type memory struct {
	mu   sync.Mutex
	data []byte
}

func (s *memory) Load(context.Context) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.data, nil
}

func (s *memory) Save(_ context.Context, data []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.data = data
	return nil
}

func (s *memory) Delete(ctx context.Context) error { return s.Save(ctx, nil) }

// Start runs the real stdio program with the given owner store. The caller
// selects the source before starting the connector, just as the Manager does.
func Start(t *testing.T, apiRoot string, secrets connectorwire.Secrets, inbox bool) *proc.Conn {
	t.Helper()
	var m serve.Manifest
	for _, desc := range builtinext.StandardExtensions(moduleswitch.Set{}) {
		if desc.Module != "github" {
			continue
		}
		var manifest struct {
			Contributes struct{ Connectors []serve.Manifest }
		}
		if err := json.Unmarshal(desc.Manifest, &manifest); err != nil {
			t.Fatal(err)
		}
		if len(manifest.Contributes.Connectors) != 1 {
			t.Fatal("expected one GitHub connector")
		}
		m = manifest.Contributes.Connectors[0]
	}
	if m.ID != "github" {
		t.Fatal("GitHub program is not registered")
	}
	if secrets == nil {
		secrets = &memory{}
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	link := &proc.Link{ID: m.ID}
	c := proc.New(proc.Config{ID: m.ID, Name: m.Name, Manifest: m.Of(), Link: link, Secrets: secrets,
		Identity: &connectorwire.ExtensionIdentity{Extension: m.ID, Source: extension.SourceBuiltin, Version: "1.0.0"},
		GhToken: func(_ context.Context, machine, host string) (string, error) {
			if machine == "read-only" {
				return "read-only", nil
			}
			return "example-token", nil
		}})
	mode := "read"
	if inbox {
		mode = "inbox"
	}
	link.Proc = host.Start(t.Context(), host.Spec{ID: m.ID, Command: self, Args: []string{"github-fixture", strings.TrimPrefix(apiRoot, "http://"), mode}, RPC: true, Startup: true,
		Init: func(context.Context) (extension.InitializeParams, error) {
			return extension.InitializeParams{Extension: extension.ExtensionInfo{ID: m.ID, Version: "1.0.0"}, Granted: extension.Permissions{GhLogin: true}, Active: map[string][]string{"connectors": {m.ID}}}, nil
		},
		Handle: func(ctx context.Context, method string, raw json.RawMessage) (any, error) {
			return c.Handle(ctx, strings.TrimPrefix(method, "connector."), raw)
		},
		OnEvent: func(event string, params json.RawMessage) { c.Event(strings.TrimPrefix(event, "connector."), params) },
	})
	t.Cleanup(link.Proc.Stop)
	return c
}

// Open starts the registered program with a synthetic machine login.
func Open(t *testing.T, apiRoot string) *proc.Conn {
	t.Helper()
	return open(t, apiRoot, false)
}

// OpenHandler serves h on loopback HTTP and runs the built-in program against it.
func OpenHandler(t *testing.T, h http.Handler) *proc.Conn {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return Open(t, srv.URL)
}

func open(t *testing.T, apiRoot string, inbox bool) *proc.Conn {
	t.Helper()
	c := Start(t, apiRoot, nil, inbox)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if _, err := c.SetAuth(ctx, serve.AuthSource{Source: "machine", Machine: "mac"}); err != nil {
		t.Fatal(err)
	}
	go c.Run(t.Context())
	go c.Watch(t.Context(), func(connectorwire.Scope) {})
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	for {
		if c.Status(ctx).State == connectorwire.StateOK && len(c.Actions()) == 2 {
			if !inbox {
				return c
			}
			if rows, err := c.Collect(ctx); err == nil && len(rows) > 0 {
				return c
			}
		}
		select {
		case <-ctx.Done():
			t.Fatalf("GitHub sign-in: %+v", c.Status(ctx))
		case <-tick.C:
		}
	}
}

// Marketplace builds the official marketplace extension (the separate module under extensions/github) and runs
// that real binary against the loopback GitHub fixture through a CONNECT proxy, keeping the connector's default
// github.com host so the snapshot's host validation is the real one. The fixture certificate is trusted through
// SSL_CERT_FILE for the child only.
func Marketplace(t *testing.T, handler http.Handler) *proc.Conn {
	t.Helper()
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go is required to compile the marketplace GitHub extension")
	}
	root := repoRoot(t)
	extDir := filepath.Join(root, "extensions", "github")
	buildDir := t.TempDir()
	binary := filepath.Join(buildDir, "github")
	buildCtx, cancelBuild := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancelBuild()
	build := exec.CommandContext(buildCtx, "go", "build", "-buildvcs=false", "-trimpath", "-o", binary, ".")
	build.Dir = extDir
	build.Env = append(os.Environ(), "GOWORK=off", "GOPROXY=off", "CGO_ENABLED=0")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build marketplace github extension: %v\n%s", err, out)
	}
	manifestRaw, err := os.ReadFile(filepath.Join(extDir, "persona-extension.json"))
	if err != nil {
		t.Fatal(err)
	}
	var manifest struct {
		Version     string `json:"version"`
		Contributes struct {
			Connectors []serve.Manifest `json:"connectors"`
		} `json:"contributes"`
	}
	if err := json.Unmarshal(manifestRaw, &manifest); err != nil || len(manifest.Contributes.Connectors) != 1 {
		t.Fatalf("marketplace github manifest: %v", err)
	}
	m := manifest.Contributes.Connectors[0]
	proxyURL, certPath := marketplaceProxy(t, handler)
	link := &proc.Link{ID: m.ID}
	c := proc.New(proc.Config{ID: m.ID, Name: m.Name, Manifest: m.Of(), Link: link, Secrets: &memory{}, Logf: t.Logf,
		Identity: &connectorwire.ExtensionIdentity{Extension: m.ID, Source: extension.SourceInstalled, Version: manifest.Version},
		GhToken: func(_ context.Context, machine, host string) (string, error) {
			if machine == "read-only" {
				return "read-only", nil
			}
			return "example-token", nil
		}})
	link.Proc = host.Start(t.Context(), host.Spec{ID: m.ID, Command: binary, Dir: buildDir, RPC: true, Startup: true, Logf: t.Logf,
		Env: []string{"SSL_CERT_FILE=" + certPath, "NO_PROXY=127.0.0.1,localhost", "no_proxy=127.0.0.1,localhost",
			"HTTP_PROXY=" + proxyURL, "HTTPS_PROXY=" + proxyURL, "http_proxy=" + proxyURL, "https_proxy=" + proxyURL,
			"ALL_PROXY=" + proxyURL, "all_proxy=" + proxyURL},
		Init: func(context.Context) (extension.InitializeParams, error) {
			return extension.InitializeParams{Extension: extension.ExtensionInfo{ID: m.ID, Version: manifest.Version},
				Granted: extension.Permissions{GhLogin: true},
				Active:  map[string][]string{"connectors": {m.ID}}}, nil
		},
		Handle: func(ctx context.Context, method string, raw json.RawMessage) (any, error) {
			return c.Handle(ctx, strings.TrimPrefix(method, "connector."), raw)
		},
		OnEvent: func(event string, params json.RawMessage) { c.Event(strings.TrimPrefix(event, "connector."), params) },
	})
	t.Cleanup(link.Proc.Stop)

	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	if _, err := c.SetAuth(ctx, serve.AuthSource{Source: "machine", Machine: "mac"}); err != nil {
		t.Fatal(err)
	}
	go c.Run(t.Context())
	go c.Watch(t.Context(), func(connectorwire.Scope) {})
	// The marketplace connector polls status on the hub's 30s interval and does not emit a status-change event after
	// its asynchronous sign-in check; a changed event wakes the same refresh the hub uses in production.
	changed, _ := json.Marshal(serve.ChangedEvent{Contribution: m.ID, Scope: "inbox"})
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for {
		c.Event(serve.EChanged, changed)
		st := c.Status(ctx)
		if st.State == connectorwire.StateOK && slices.ContainsFunc(c.Tools(), func(tool proto.Tool) bool {
			return tool.Name == "github_ci_snapshot_v1"
		}) {
			return c
		}
		select {
		case <-ctx.Done():
			t.Fatalf("marketplace GitHub sign-in: %+v tools=%v", st, c.Tools())
		case <-tick.C:
		}
	}
}

// WaitRateLimited nudges the program's status refresh with changed events until the cached status is rate-limited.
// The connector polls on a 30s interval and does not always emit a status event itself; the event is the same
// refresh wake the hub's Watch uses in production.
func WaitRateLimited(t *testing.T, c *proc.Conn) {
	t.Helper()
	event, _ := json.Marshal(serve.ChangedEvent{Contribution: mID, Scope: "inbox"})
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		c.Event(serve.EChanged, event)
		if c.Status(t.Context()).State == connectorwire.StateRateLimited {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("connector never reported rate limited: %+v", c.Status(t.Context()))
}

const mID = "github"

// repoRoot finds the repository root from the test working directory. Tests run with the package under test as
// cwd, which can be extmgr or this helper package; the top-level marketplace module is identified by its go.mod
// (server/extensions/github is the built-in program's separate module and must not be selected).
func repoRoot(t *testing.T) string {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for dir := wd; ; dir = filepath.Dir(dir) {
		modFile := filepath.Join(dir, "extensions", "github", "go.mod")
		if data, err := os.ReadFile(modFile); err == nil &&
			strings.HasPrefix(string(data), "module github.com/nwverse/persona-extensions/extensions/github") {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatalf("marketplace github module not found above %s", wd)
		}
	}
}
