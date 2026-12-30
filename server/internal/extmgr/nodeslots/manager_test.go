package nodeslots_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/builtinext"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extension/serve"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/extmgr/nodeslots"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/i18n"
	_ "github.com/nwverse/persona/server/internal/modules/all"
	"github.com/nwverse/persona/server/internal/node/localext/program"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
)

// The tests run a real manager on PostgreSQL against the real program host of a computer's node, in one process.

const (
	box     = "box"
	example = "example-tool"
)

func TestMain(m *testing.M) {
	if os.Getenv("NODESLOTS_TEST_PROGRAM") != "" { // its version: this binary as an extension's program on the computer
		runProgram()
		os.Exit(0)
	}
	if len(os.Args) > 1 { // the manager starts a built-in as personad does: this binary with its subcommand
		if run, ok := builtinext.LookupProgram(os.Args[1]); ok {
			if err := run(context.Background(), "test"); err != nil {
				panic(err)
			}
			return
		}
	}
	os.Exit(dbtest.Main(m))
}

// runProgram notes what an earlier installation left in its data directory, as an extension that opens its files does.
func runProgram() {
	data := os.Getenv("PERSONA_EXTENSION_DATA")
	found, err := os.ReadFile(filepath.Join(data, "work"))
	if err != nil {
		found = []byte("nothing")
	}
	_ = os.WriteFile(filepath.Join(data, "found"), found, 0o600)
	_ = serve.Serve(context.Background(), os.Stdin, os.Stdout, serve.Program{ID: os.Getenv("PERSONA_EXTENSION_ID"), Version: os.Getenv("NODESLOTS_TEST_PROGRAM")})
}

type noBuiltins struct{}

func (noBuiltins) Call(context.Context, string, string, json.RawMessage) (json.RawMessage, error) {
	return nil, errors.New("no built-in programs here")
}
func (noBuiltins) Privacy() (string, string) { return "", "" }

// computer is one computer as the manager reaches it: its node's program host, and whether it is connected.
type computer struct {
	t    *testing.T
	dir  string
	host *program.Host

	mu      sync.Mutex
	online  bool
	older   bool          // a node from before owned_slots and retained
	sent    int           // plugin.node.sync requests, answered or not
	asked   int           // answered requests
	syncs   int           // answered plugin.node.sync
	changed chan struct{} // closed and replaced after every answer
}

func newComputer(t *testing.T, older bool) *computer {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "ns") // short: a program's socket lives under it
	if err != nil {
		t.Fatal(err)
	}
	c := &computer{t: t, dir: dir, older: older, online: true, changed: make(chan struct{})}
	c.host = program.Acquire(dir, func(string, ...any) {}, nil, noBuiltins{})
	t.Cleanup(func() {
		for _, st := range c.running() {
			_, _ = c.host.Handle(context.Background(), "plugin.node.stop", json.RawMessage(fmt.Sprintf(`{"id":%q}`, st.ID)), nil)
		}
		_ = os.RemoveAll(dir)
	})
	return c
}

func (c *computer) Has(id string) bool { return id == box }

func (c *computer) Views() []devices.View {
	c.mu.Lock()
	defer c.mu.Unlock()
	return []devices.View{{Summary: devices.Summary{ID: box, Name: "Box", Online: c.online, Reachable: c.online},
		Info: proto.NodeInfo{OS: runtime.GOOS, Arch: runtime.GOARCH}}}
}

func (c *computer) CallNode(ctx context.Context, _, method string, params json.RawMessage) (json.RawMessage, error) {
	c.mu.Lock()
	online, older := c.online, c.older
	if method == "plugin.node.sync" {
		c.sent++
	}
	c.mu.Unlock()
	if !online {
		return nil, errors.New("offline")
	}
	if !strings.HasPrefix(method, "plugin.node.") {
		return nil, errors.New("unknown method " + method)
	}
	if older {
		params = without(params, "retained")
	}
	out, err := c.host.Handle(ctx, method, params, nil)
	c.mu.Lock()
	c.asked++
	if method == "plugin.node.sync" && err == nil {
		c.syncs++
	}
	close(c.changed)
	c.changed = make(chan struct{})
	c.mu.Unlock()
	if err != nil {
		return nil, err
	}
	raw, err := json.Marshal(out)
	if older && method == "plugin.node.identity" {
		raw = without(raw, "owned_slots")
	}
	return raw, err
}

func without(raw json.RawMessage, field string) json.RawMessage {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return raw
	}
	delete(fields, field)
	out, _ := json.Marshal(fields)
	return out
}

func (c *computer) upgrade() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.older = false
}

func (c *computer) sentCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.sent
}

func (c *computer) setOnline(on bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.online = on
}

func (c *computer) syncCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.syncs
}

func (c *computer) askedCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.asked
}

func (c *computer) running() []proto.PluginNodeState {
	out, err := c.host.Handle(context.Background(), "plugin.node.status", nil, nil)
	if err != nil {
		c.t.Fatal(err)
	}
	return out.(proto.PluginNodeStates).Programs
}

func (c *computer) runs(id string) bool {
	for _, st := range c.running() {
		if st.ID.String() == id && st.State == "running" {
			return true
		}
	}
	return false
}

func (c *computer) path(parts ...string) string {
	return filepath.Join(append([]string{c.dir, program.DirName}, parts...)...)
}

// read is a file of slot's data on the computer; "" when it is not there.
func (c *computer) read(slot, name string) string {
	raw, err := os.ReadFile(c.path(slot, "data", name))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		c.t.Fatal(err)
	}
	return string(raw)
}

func (c *computer) hasPackage(slot, version string) bool {
	_, err := os.Stat(c.path(slot, version))
	return err == nil
}

// until waits for ok, looking again after each of the node's answers.
func (c *computer) until(what string, ok func() bool) {
	c.t.Helper()
	deadline := time.After(30 * time.Second)
	for {
		c.mu.Lock()
		changed := c.changed
		c.mu.Unlock()
		if ok() {
			return
		}
		select {
		case <-changed:
		case <-deadline:
			c.t.Fatalf("timed out waiting for %s; programs: %+v", what, c.running())
		}
	}
}

// slotsStore is the database, whose reads of what is kept can fail. It tells the computer's waiters of each.
type slotsStore struct {
	*db.DB
	computer *computer
	failing  atomic.Bool
	failed   atomic.Int64
	sent     int // plugin.node.sync requests before the first read that failed; the computer's lock guards it
}

func (s *slotsStore) ExtensionNodeSlots(ctx context.Context) (map[string]db.ExtensionNodeSlot, error) {
	if !s.failing.Load() {
		return s.DB.ExtensionNodeSlots(ctx)
	}
	s.computer.mu.Lock()
	defer s.computer.mu.Unlock()
	if s.failed.Add(1) == 1 {
		s.sent = s.computer.sent
	}
	close(s.computer.changed)
	s.computer.changed = make(chan struct{})
	return nil, errors.New("the database is away")
}

// hub is a running extension manager with one computer.
type hub struct {
	t        *testing.T
	store    *db.DB
	reads    *slotsStore // the manager's store instead, in the test of failing reads
	url      string
	dir      string
	computer *computer
	manager  *extmgr.Manager
	stop     func()
}

// template is the database every test's own is a copy of, migrated by the first.
var template struct {
	sync.Mutex
	name string
}

func migrated(t *testing.T, base string) string {
	t.Helper()
	template.Lock()
	defer template.Unlock()
	if template.name == "" {
		url, err := dbtest.Template(t.Context(), base)
		if err != nil {
			t.Fatal(err)
		}
		store, err := db.Open(t.Context(), url, db.ManagerSet)
		if err != nil {
			t.Fatal(err)
		}
		store.Close()
		template.name = db.DatabaseName(url)
	}
	return template.name
}

// newDatabase is a database of the test's own, where the manager may write.
func newDatabase(t *testing.T) *db.DB {
	t.Helper()
	store, _ := newDatabaseAt(t)
	return store
}

func newDatabaseAt(t *testing.T) (*db.DB, string) {
	t.Helper()
	base := os.Getenv(dbtest.Env)
	if base == "" {
		t.Skip(dbtest.Env + " not set")
	}
	url, err := dbtest.Copy(t.Context(), base, migrated(t, base))
	if err != nil {
		t.Fatal(err)
	}
	store, err := db.Open(t.Context(), url, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		store.Close()
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		if err := dbtest.Return(dbtest.ForTest(ctx, t.Name()), base, url); err != nil {
			t.Logf("dbtest: database not reused: %v", err)
		}
	})
	lease, err := store.AcquireManagerWriterLease(t.Context(), "nodeslots-test", 30*time.Minute)
	if err != nil || lease == nil {
		t.Fatalf("writer lease: %v", err)
	}
	store.SetWriterLease(lease)
	return store, url
}

func newHub(t *testing.T, older bool) *hub {
	t.Helper()
	store, url := newDatabaseAt(t)
	dir, err := os.MkdirTemp("/tmp", "nh")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	h := &hub{t: t, store: store, url: url, dir: dir, computer: newComputer(t, older)}
	h.start()
	t.Cleanup(func() { h.stop() })
	return h
}

func (h *hub) start() {
	h.t.Helper()
	var store extmgr.Store = h.store
	if h.reads != nil {
		store = h.reads
	}
	h.manager = extmgr.New(extmgr.Options{Dir: filepath.Join(h.dir, "home"), Store: store, Devices: h.computer,
		Lang:   func() i18n.Lang { return i18n.En },
		Config: &extmgr.Config{Listen: ":18660", Token: "synthetic", PublicURL: "http://hub.example:18660"}, Logf: func(string, ...any) {}})
	run, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- h.manager.Run(run) }()
	h.stop = sync.OnceFunc(func() { cancel(); <-done })
	select {
	case <-h.manager.Started():
	case <-time.After(30 * time.Second):
		h.t.Fatal("the manager did not start")
	}
}

func (h *hub) send(method, path string, body any) (int, map[string]any) {
	h.t.Helper()
	raw, _ := json.Marshal(body)
	r := httptest.NewRequestWithContext(h.t.Context(), method, path, strings.NewReader(string(raw)))
	r.Header.Set(extwire.HeaderRole, "full")
	r.Header.Set(extwire.HeaderOwner, "1")
	r.Header.Set(extwire.HeaderAdmin, "1")
	w := httptest.NewRecorder()
	h.manager.ServeHTTP(w, r)
	var out map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return w.Code, out
}

func (h *hub) do(method, path string, body any) map[string]any {
	h.t.Helper()
	code, out := h.send(method, path, body)
	if code != http.StatusOK {
		h.t.Fatalf("%s %s: %d %v", method, path, code, out)
	}
	return out
}

func (h *hub) exec(sql string) {
	h.t.Helper()
	conn, err := pgx.Connect(context.Background(), h.url)
	if err != nil {
		h.t.Fatal(err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	if _, err := conn.Exec(context.Background(), sql); err != nil {
		h.t.Fatal(err)
	}
}

// files is a package whose only program runs on computers: this test binary.
func files(t *testing.T, id, version, readme string) map[string]string {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return map[string]string{
		"node/run": "#!/bin/sh\nexec " + osproc.ShellQuote(self) + "\n",
		"README":   readme,
		extension.ManifestFile: fmt.Sprintf(`{"manifest_version": 1, "id": %q, "name": "Example", "version": %q, "engines": {"extension_protocol": 1},
			"node": {"command": {%q: "node/run"}, "machines": "computers", "env": {"NODESLOTS_TEST_PROGRAM": %q}},
			"contributes": {"providers": [{"id": "example-ai", "name": "Example AI", "base_url": "https://api.example.com"}]},
			"configuration": {"type": "object", "properties": {"computers": {"type": "array", "title": "Computers",
				"items": {"type": "string", "format": "machine", "x-os": [%q]}}}}}`, id, version, runtime.GOOS+"-"+runtime.GOARCH, version, runtime.GOOS)}
}

func (h *hub) write(name string, files map[string]string) string {
	h.t.Helper()
	dir := filepath.Join(h.dir, name)
	for name, body := range files {
		path := filepath.Join(dir, name)
		if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o755), os.WriteFile(path, []byte(body), 0o755)); err != nil {
			h.t.Fatal(err)
		}
	}
	return dir
}

func (h *hub) tryInstall(dir, query string) (int, map[string]any) {
	h.t.Helper()
	pv := h.do("POST", "/api/v1/extensions/-/preview", map[string]any{"source": "dir:" + dir})
	return h.send("POST", "/api/v1/extensions/-/install"+query, map[string]any{"preview_id": pv["preview_id"], "permissions_digest": pv["permissions_digest"]})
}

func (h *hub) install(dir, query string) {
	h.t.Helper()
	if code, out := h.tryInstall(dir, query); code != http.StatusOK {
		h.t.Fatalf("install: %d %v", code, out)
	}
}

func (h *hub) pick(id string) {
	h.t.Helper()
	h.do("PUT", "/api/v1/extensions/"+id+"/-/config", map[string]any{"config": map[string]any{"computers": []string{box}}})
}

// running installs id's package, runs it on the computer and has it keep something there.
func (h *hub) running(id string) string {
	h.t.Helper()
	dir := h.write("pkg-"+id, files(h.t, id, "1.0.0", "first"))
	h.install(dir, "")
	h.pick(id)
	h.computer.until("the program to run", func() bool { return h.computer.runs(id) && h.computer.read(id, "found") != "" })
	h.keepWork(id)
	return dir
}

func (h *hub) keepWork(slot string) {
	h.t.Helper()
	if err := os.WriteFile(h.computer.path(slot, "data", "work"), []byte("kept"), 0o600); err != nil {
		h.t.Fatal(err)
	}
	_ = os.Remove(h.computer.path(slot, "data", "found"))
}

func (h *hub) uninstall(id, query string) {
	h.t.Helper()
	h.do("DELETE", "/api/v1/extensions/"+id+"/-/"+query, nil)
}

func (h *hub) disconnect() { h.computer.setOnline(false) }

// connect brings the computer back and waits for the sync that its connection starts.
func (h *hub) connect() {
	h.t.Helper()
	before := h.computer.syncCount()
	h.computer.setOnline(true)
	h.manager.NodeConnected(box)
	h.computer.until("the computer's sync", func() bool { return h.computer.syncCount() > before })
}

// away runs change while the computer is offline, when it is to be, and has it synced afterwards.
func (h *hub) away(offline bool, change func()) {
	h.t.Helper()
	if offline {
		h.disconnect()
	}
	change()
	h.connect()
}

func eachWay(t *testing.T, test func(t *testing.T, older, offline bool)) {
	for _, older := range []bool{false, true} {
		for _, offline := range []bool{false, true} {
			t.Run(fmt.Sprintf("older=%v/offline=%v", older, offline), func(t *testing.T) { test(t, older, offline) })
		}
	}
}

func (h *hub) wantKept(slot, public string) {
	h.t.Helper()
	if h.computer.runs(public) {
		h.t.Fatal("the program still runs")
	}
	if got := h.computer.read(slot, "work"); got != "kept" {
		h.t.Fatalf("kept data on the computer: %q", got)
	}
}

func (h *hub) wantGone(slot string) {
	h.t.Helper()
	h.computer.until("the data to go", func() bool {
		_, err := os.Stat(h.computer.path(slot))
		return errors.Is(err, os.ErrNotExist)
	})
}

// wantFound has the installed program run and says what it found in its data directory.
func (h *hub) wantFound(slot, public, want string) {
	h.t.Helper()
	h.pick(public)
	h.computer.until("the program to run again", func() bool { return h.computer.runs(public) && h.computer.read(slot, "found") != "" })
	if got := h.computer.read(slot, "found"); got != want {
		h.t.Fatalf("the program found %q, want %q", got, want)
	}
}

func TestUninstallKeepingDataKeepsItOnTheComputer(t *testing.T) {
	eachWay(t, func(t *testing.T, older, offline bool) {
		h := newHub(t, older)
		dir := h.running(example)
		h.away(offline, func() { h.uninstall(example, "?keep_data=1") })
		h.wantKept(example, example)
		// An older node keeps the packages of every installation it has bound, until it is updated.
		h.computer.upgrade()
		h.connect()
		if h.computer.hasPackage(example, "1.0.0") {
			t.Fatal("the package is still on the computer")
		}
		h.wantKept(example, example)

		h.away(offline, func() { h.install(dir, "") })
		h.wantFound(example, example, "kept")
	})
}

func TestReinstallMissedByTheComputerKeepsItsData(t *testing.T) {
	for _, older := range []bool{false, true} {
		t.Run(fmt.Sprintf("older=%v", older), func(t *testing.T) {
			h := newHub(t, older)
			dir := h.running(example)
			h.away(true, func() {
				h.uninstall(example, "")
				h.install(dir, "")
			})
			h.wantFound(example, example, "kept")
		})
	}
}

func TestSwitchingOffKeepsData(t *testing.T) {
	eachWay(t, func(t *testing.T, older, offline bool) {
		h := newHub(t, older)
		h.running(example)
		h.away(offline, func() { h.do("PUT", "/api/v1/extensions/"+example+"/-/enabled", map[string]any{"enabled": false}) })
		h.wantKept(example, example)
	})
}

func TestUninstallingAPackKeepsItsMembersData(t *testing.T) {
	eachWay(t, func(t *testing.T, older, offline bool) {
		h := newHub(t, older)
		h.running(example)
		h.install(h.write("pack", map[string]string{extension.ManifestFile: `{"manifest_version": 1, "id": "example-pack", "name": "Pack", "version": "1.0.0",
			"extension_pack": [{"id": "` + example + `"}]}`}), "")
		h.away(offline, func() { h.uninstall("example-pack", "?members=1") })
		if code, _ := h.send("GET", "/api/v1/extensions/"+example+"/-/", nil); code != http.StatusNotFound {
			t.Fatalf("the member is still installed: %d", code)
		}
		h.wantKept(example, example)
	})
}

// Each way the owner can ask for the data to go, on a computer that heard of it and on one that was away.
func TestExplicitRemovalDeletesDataOnTheComputer(t *testing.T) {
	retained := func(h *hub) map[string]any {
		items, _ := h.do("GET", "/api/v1/extensions/"+example+"/-/storage/retained", nil)["items"].([]any)
		if len(items) != 1 {
			h.t.Fatalf("retained: %v", items)
		}
		return items[0].(map[string]any)
	}
	for name, remove := range map[string]func(h *hub){
		"uninstall": func(h *hub) { h.uninstall(example, "?keep_data=0") },
		"admin uninstall": func(h *hub) {
			h.do("DELETE", "/api/v1/admin/extensions/"+example, map[string]any{"keep_data": false})
		},
		"purge one": func(h *hub) {
			h.uninstall(example, "")
			h.connectIfOnline()
			item := retained(h)
			h.do("POST", "/api/v1/extensions/"+example+"/-/storage/purge", map[string]any{"source": item["id"], "generation": item["generation"]})
		},
		"purge all": func(h *hub) {
			h.uninstall(example, "")
			h.connectIfOnline()
			h.uninstall(example, "?keep_data=0")
		},
	} {
		t.Run(name, func(t *testing.T) {
			eachWay(t, func(t *testing.T, older, offline bool) {
				h := newHub(t, older)
				dir := h.running(example)
				if offline {
					h.disconnect()
				}
				remove(h)
				if !offline { // no reconnection needed
					h.wantGone(example)
				}
				h.install(dir, "") // and what is installed next does not see it either
				h.connect()
				h.wantFound(example, example, "nothing")
				h.keepWork(example)
				h.connect()
				if got := h.computer.read(example, "work"); got != "kept" {
					t.Fatalf("the new installation's data: %q", got)
				}
			})
		})
	}
}

func TestExplicitRemovalReachesAComputerThatWasAway(t *testing.T) {
	for _, older := range []bool{false, true} {
		t.Run(fmt.Sprintf("older=%v", older), func(t *testing.T) {
			h := newHub(t, older)
			h.running(example)
			h.away(true, func() { h.uninstall(example, "?keep_data=0") })
			h.wantGone(example)
		})
	}
}

// connectIfOnline syncs the computer unless it is away.
func (h *hub) connectIfOnline() {
	if h.computer.Views()[0].Online {
		h.connect()
	}
}

// A package from another source, or an incompatible one, is installed only when the owner discards the kept data.
func TestAnotherPackageDoesNotReadKeptData(t *testing.T) {
	eachWay(t, func(t *testing.T, older, offline bool) {
		h := newHub(t, older)
		h.running(example)
		other := h.write("other", files(t, example, "1.0.0", "another package"))
		if offline {
			h.disconnect()
		}
		h.uninstall(example, "")
		h.connectIfOnline()
		if code, _ := h.tryInstall(other, ""); code == http.StatusOK {
			t.Fatal("another package took over the kept data")
		}
		h.install(other, "?discard_retained=1")
		h.connect()
		h.wantFound(example, example, "nothing")

		// Its own data is kept like any other's, through the same steps.
		h.keepWork(example)
		h.away(offline, func() { h.uninstall(example, "") })
		h.wantKept(example, example)
		if !older && h.computer.hasPackage(example, "1.0.0") {
			t.Fatal("the package is still on the computer")
		}
		h.away(offline, func() { h.install(other, "") })
		h.wantFound(example, example, "kept")
	})
}

// A sync that cannot read what is kept is not sent, but a program that was uninstalled stops. The next sync that can
// read does its work.
func TestUnreadableRetentionStopsWithoutRemoving(t *testing.T) {
	h := newHub(t, false)
	h.stop()
	h.reads = &slotsStore{DB: h.store, computer: h.computer}
	h.start()
	h.running(example)
	h.reads.failing.Store(true)
	h.uninstall(example, "")
	h.computer.until("the read to fail", func() bool { return h.reads.failed.Load() > 0 })
	h.computer.until("the program to stop", func() bool { return !h.computer.runs(example) })
	// A computer has one sync at a time: one sent before the first failed read had read what is kept.
	h.computer.mu.Lock()
	sent := h.reads.sent
	h.computer.mu.Unlock()
	if got := h.computer.sentCount(); got != sent || !h.computer.hasPackage(example, "1.0.0") {
		t.Fatalf("%d syncs were sent without knowing what is kept", got-sent)
	}
	h.wantKept(example, example)
	h.reads.failing.Store(false)
	h.connect()
	h.wantKept(example, example)
	if h.computer.hasPackage(example, "1.0.0") {
		t.Fatal("the package is still on the computer")
	}
}

type plain struct{}

func (plain) Seal(s string) (string, error) { return s, nil }
func (plain) Open(s string) (string, error) { return s, nil }

// renaming is a private market whose extension old-name is new-name from 2.0.0 on. A manager installs from a market
// only over a certificate it trusts, so the installations are made by the same registry code while it is stopped.
type renaming struct{ h *hub }

const (
	oldName = "old-name" // also the storage slot, before and after
	newName = "new-name"
)

func (r renaming) install(id, version, replaces, upgrade string) {
	r.h.t.Helper()
	r.h.stop()
	r.installWith(r.h.registry(), id, version, replaces, upgrade)
	r.h.start()
}

// registry is the stopped manager's.
func (h *hub) registry() *extension.Registry {
	h.t.Helper()
	reg := extension.NewRegistry(filepath.Join(h.dir, "home", "extensions"), h.store, plain{}, 0)
	if err := reg.Load(h.t.Context()); err != nil {
		h.t.Fatal(err)
	}
	return reg
}

func (r renaming) installWith(reg *extension.Registry, id, version, replaces, upgrade string) {
	h, ctx := r.h, r.h.t.Context()
	h.t.Helper()
	files := files(h.t, id, version, "market")
	archive := tarGz(h.t, files)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(archive) }))
	defer srv.Close()
	spec, err := extension.ParseMarket("https://market.example.com/index.json")
	if err != nil {
		h.t.Fatal(err)
	}
	m, err := extension.Parse([]byte(files[extension.ManifestFile]))
	if err != nil {
		h.t.Fatal(err)
	}
	sum := sha256.Sum256(archive)
	pv, err := reg.PreviewMarket(ctx, &extension.Market{Spec: spec, Client: srv.Client()}, "example-market", &extension.MarketEntry{
		Manifest: []byte(files[extension.ManifestFile]), Parsed: m, Replaces: replaces,
		Packages: []extension.MarketPackage{{URL: srv.URL + "/pkg.tar.gz", SHA256: hex.EncodeToString(sum[:])}}}, upgrade)
	if err != nil {
		h.t.Fatal(err)
	}
	if upgrade == "" {
		_, err = reg.InstallPlan(ctx, pv.ID, pv.Digest, nil, "test")
	} else {
		_, err = reg.UpgradePlan(ctx, upgrade, pv.ID, pv.Digest, nil, "test")
	}
	if err != nil {
		h.t.Fatal(err)
	}
}

func tarGz(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var out bytes.Buffer
	zip := gzip.NewWriter(&out)
	tw := tar.NewWriter(zip)
	for name, body := range files {
		err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o755, Size: int64(len(body))})
		if err == nil {
			_, err = tw.Write([]byte(body))
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := errors.Join(tw.Close(), zip.Close()); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

// After a rename the computer has the slot under its first name, bound to the installation.
func TestRenamedExtensionKeepsItsDataOnTheComputer(t *testing.T) {
	eachWay(t, func(t *testing.T, older, offline bool) {
		h := newHub(t, older)
		market := renaming{h}
		market.install(oldName, "1.0.0", "", "")
		h.wantFound(oldName, oldName, "nothing")
		h.keepWork(oldName)
		market.install(newName, "1.1.0", oldName, oldName)
		h.connect()
		h.computer.until("the renamed program to run", func() bool { return h.computer.runs(newName) && h.computer.read(oldName, "found") != "" })
		if got := h.computer.read(oldName, "found"); got != "kept" {
			t.Fatalf("after the rename the program found %q", got)
		}

		h.keepWork(oldName)
		h.away(offline, func() { h.uninstall(newName, "") })
		h.wantKept(oldName, newName)
		if !older && (h.computer.hasPackage(oldName, "1.0.0") || h.computer.hasPackage(oldName, "1.1.0")) {
			t.Fatal("a package is still on the computer")
		}
		h.away(offline, func() { market.install(newName, "1.1.0", "", "") })
		h.wantFound(oldName, newName, "kept")

		// The computer misses both the uninstall and the reinstall.
		h.keepWork(oldName)
		h.away(true, func() {
			h.uninstall(newName, "")
			market.install(newName, "1.1.0", "", "")
		})
		h.wantFound(oldName, newName, "kept")

		h.away(offline, func() { h.uninstall(newName, "?keep_data=0") })
		h.wantGone(oldName)
	})
}

// older runs change as a manager from before node_data_since: its statements leave the column empty, and it records
// no removal. The computer is synced by it only through olderRuns.
func (h *hub) older(change func(reg *extension.Registry)) {
	h.t.Helper()
	h.stop()
	ctx := h.t.Context()
	before, err := h.store.Extensions(ctx)
	if err != nil {
		h.t.Fatal(err)
	}
	change(h.registry())
	after, err := h.store.Extensions(ctx)
	if err != nil {
		h.t.Fatal(err)
	}
	for _, r := range after {
		if !slices.ContainsFunc(before, func(b extension.Record) bool {
			return b.StorageKey() == r.StorageKey() && b.InstalledAt.Equal(r.InstalledAt)
		}) {
			h.exec(`UPDATE plugins SET node_data_since = NULL WHERE id = '` + r.StorageKey() + `'`)
		}
	}
	h.start()
}

func (h *hub) olderInstall(reg *extension.Registry, dir string) {
	h.t.Helper()
	pv, err := reg.Preview(h.t.Context(), "dir:"+dir, "")
	if err != nil {
		h.t.Fatal(err)
	}
	if _, err := reg.InstallPlan(h.t.Context(), pv.ID, pv.Digest, nil, "test"); err != nil {
		h.t.Fatal(err)
	}
}

// olderRuns is what a sync of the older manager leaves on the computer: it binds an installation only when the node
// has the slot or the name bound already, in one step, and the program then writes to its data directory.
func (h *hub) olderRuns(slot string) {
	h.t.Helper()
	call := func(params, out any) {
		raw, _ := json.Marshal(params)
		reply, err := h.computer.host.Handle(h.t.Context(), "plugin.node.identity", raw, nil)
		if err != nil {
			h.t.Fatal(err)
		}
		raw, _ = json.Marshal(reply)
		_ = json.Unmarshal(raw, out)
	}
	all, err := h.store.Extensions(h.t.Context())
	if err != nil {
		h.t.Fatal(err)
	}
	for _, r := range all {
		if r.StorageKey() != slot {
			continue
		}
		var node proto.PluginNodeIdentityReply
		call(proto.PluginNodeIdentityRequest{}, &node)
		for _, has := range node.Slots {
			if has.StorageID.String() == slot || has.ID.String() == r.ID {
				call(proto.PluginNodeIdentityRequest{Slots: []proto.PluginNodeIdentity{{ID: proto.PluginNodeExtensionID(r.ID), StorageID: proto.PluginNodeStorageID(slot),
					Revision: r.UpdatedAt.UnixNano(), InstalledAt: r.InstalledAt.UnixNano()}}}, &node)
				break
			}
		}
		for name, body := range map[string]string{".persona-node": "", "1.0.0/README": "", "data/work": "kept"} {
			path := h.computer.path(slot, name)
			if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o700), os.WriteFile(path, []byte(body), 0o600)); err != nil {
				h.t.Fatal(err)
			}
		}
		return
	}
	h.t.Fatalf("%s is not installed", slot)
}

// The owner removed the data, went back to an older manager, installed and used the extension there, and upgraded
// again: what was written since the removal is current data.
func TestDataWrittenAfterADowngradeIsKept(t *testing.T) {
	eachWay(t, func(t *testing.T, older, offline bool) {
		h := newHub(t, older)
		dir := h.running(example)
		h.away(false, func() { h.uninstall(example, "?keep_data=0") })
		h.wantGone(example)
		h.disconnect()
		h.older(func(reg *extension.Registry) { h.olderInstall(reg, dir) })
		h.olderRuns(example)
		if !offline {
			h.connect()
			h.wantFound(example, example, "kept")
			h.keepWork(example)
		}
		h.away(offline, func() { h.uninstall(example, "") })
		h.wantKept(example, example)
	})
}

// An older manager removed a renamed extension and installed another source's package under its first name while the
// computer was away. Nothing recorded that, so the new package does not get the files, and they stay.
func TestAnotherSourceDoesNotReadFilesOfUnknownOrigin(t *testing.T) {
	for _, older := range []bool{false, true} {
		t.Run(fmt.Sprintf("older=%v", older), func(t *testing.T) {
			h := newHub(t, older)
			market := renaming{h}
			market.install(oldName, "1.0.0", "", "")
			h.wantFound(oldName, oldName, "nothing")
			market.install(newName, "1.1.0", oldName, oldName)
			h.connect()
			h.computer.until("the renamed program to run", func() bool { return h.computer.runs(newName) })
			h.keepWork(oldName)
			h.disconnect()
			other := h.write("another", files(t, oldName, "1.0.0", "another source"))
			h.older(func(reg *extension.Registry) {
				if err := reg.Uninstall(t.Context(), newName, false, "test"); err != nil {
					t.Fatal(err)
				}
				h.olderInstall(reg, other)
			})
			h.pick(oldName)
			h.connect()
			h.connect() // the second one starts after the first has done all it does
			if found := h.computer.read(oldName, "found"); h.computer.runs(oldName) || found != "" {
				t.Fatalf("the new package ran on the old files and found %q", found)
			}
			if got := h.computer.read(oldName, "work"); got != "kept" {
				t.Fatalf("the old files: %q", got)
			}
			if got, want := h.nodeError(oldName), i18n.T(i18n.En, "extension-identity.files_unknown"); got != want {
				t.Fatalf("the owner is told %q", got)
			}

			// What the notice says to do.
			h.uninstall(oldName, "?keep_data=0")
			h.wantGone(oldName)
			h.install(other, "")
			h.wantFound(oldName, oldName, "nothing")
		})
	}
}

// A computer that never bound the installation is away while the manager is upgraded and the extension goes and comes
// back with its data kept.
func TestReinstallAcrossAnUpgradeMissedByTheComputerKeepsItsData(t *testing.T) {
	for _, older := range []bool{false, true} {
		t.Run(fmt.Sprintf("older=%v", older), func(t *testing.T) {
			h := newHub(t, older)
			h.disconnect()
			dir := h.write("pkg", files(t, example, "1.0.0", "first"))
			h.older(func(reg *extension.Registry) { h.olderInstall(reg, dir) })
			h.olderRuns(example)
			for range 2 {
				h.uninstall(example, "")
				h.install(dir, "")
			}
			h.connect()
			h.wantFound(example, example, "kept")
		})
	}
}

// nodeError is what the owner is told of id's program on the computer.
func (h *hub) nodeError(id string) string {
	h.t.Helper()
	nodes, _ := h.do("GET", "/api/v1/extensions/"+id+"/-/", nil)["nodes"].([]any)
	if len(nodes) != 1 {
		h.t.Fatalf("nodes: %v", nodes)
	}
	text, _ := nodes[0].(map[string]any)["error"].(string)
	return text
}

// An extension that was in use before installations were bound goes on as it was, and is bound from then on.
func TestInstallationFromBeforeTheUpgradeGoesOn(t *testing.T) {
	eachWay(t, func(t *testing.T, older, offline bool) {
		h := newHub(t, older)
		h.disconnect()
		dir := h.write("pkg", files(t, example, "1.0.0", "first"))
		h.older(func(reg *extension.Registry) { h.olderInstall(reg, dir) })
		h.olderRuns(example)
		h.connect()
		h.wantFound(example, example, "kept")

		h.keepWork(example)
		other := h.write("other", files(t, example, "1.0.0", "another package"))
		h.away(offline, func() {
			h.uninstall(example, "")
			h.install(other, "?discard_retained=1")
		})
		h.wantFound(example, example, "nothing")
	})
}

// develop runs id's package from its directory, as "personad extension dev" does.
func (h *hub) develop(dir string) {
	h.t.Helper()
	h.do("POST", "/api/v1/extensions/-/dev", map[string]any{"dir": dir, "config": map[string]any{"computers": []string{box}}})
}

func (h *hub) stopDeveloping(id string) {
	h.t.Helper()
	h.do("DELETE", "/api/v1/extensions/"+id+"/-/dev", nil)
}

// developed waits for the program under development, checks what it found and has it write a file of its own.
func (h *hub) developed(id, want string) {
	h.t.Helper()
	h.computer.until("the program under development to run", func() bool { return h.computer.runs(id) && h.computer.read(id, "found") != "" })
	if got := h.computer.read(id, "found"); got != want {
		h.t.Fatalf("the program under development found %q, want %q", got, want)
	}
	if err := os.WriteFile(h.computer.path(id, "data", "dev"), []byte("dev"), 0o600); err != nil {
		h.t.Fatal(err)
	}
	_ = os.Remove(h.computer.path(id, "data", "found"))
}

func TestDevelopingAnExtension(t *testing.T) {
	t.Run("over kept data", func(t *testing.T) {
		eachWay(t, func(t *testing.T, older, offline bool) {
			h := newHub(t, older)
			dir := h.running(example)
			h.away(offline, func() { h.uninstall(example, "") })
			for range 3 { // the first load and two reloads
				h.develop(dir)
				h.developed(example, "kept")
			}
			h.away(offline, func() {
				h.stopDeveloping(example)
				h.install(dir, "")
			})
			h.wantFound(example, example, "kept")
			if got := h.computer.read(example, "dev"); got != "dev" {
				t.Fatalf("what was written under development: %q", got)
			}
		})
	})
	t.Run("then installed new", func(t *testing.T) {
		for _, installed := range []bool{false, true} {
			t.Run(fmt.Sprintf("installed before=%v", installed), func(t *testing.T) {
				eachWay(t, func(t *testing.T, older, offline bool) {
					h := newHub(t, older)
					dir := h.write("pkg-"+example, files(t, example, "1.0.0", "first"))
					if installed {
						h.running(example)
						h.away(offline, func() { h.uninstall(example, "?keep_data=0") })
						if !offline {
							h.wantGone(example)
						}
					}
					h.away(offline, func() { h.develop(dir) })
					h.developed(example, "nothing") // between the two, the computer was synced without the extension
					h.keepWork(example)
					h.away(offline, func() {
						h.stopDeveloping(example)
						h.install(dir, "")
					})
					h.wantFound(example, example, "nothing")
					if got := h.computer.read(example, "dev"); got != "" {
						t.Fatalf("the new installation has what was written under development: %q", got)
					}
				})
			})
		}
	})
	// The data was removed while the computer was away; what is kept is a later installation's.
	t.Run("removed files do not come back", func(t *testing.T) {
		for _, older := range []bool{false, true} {
			t.Run(fmt.Sprintf("older=%v", older), func(t *testing.T) {
				h := newHub(t, older)
				dir := h.running(example)
				h.away(true, func() {
					h.uninstall(example, "?keep_data=0")
					h.install(dir, "")
					h.uninstall(example, "")
					h.develop(dir)
				})
				h.developed(example, "nothing")
				h.stopDeveloping(example)
				h.install(dir, "")
				h.wantFound(example, example, "nothing")
			})
		}
	})
}

// The owner removes the data and develops the extension before the computer is back: what was removed is not used.
func TestDevelopingAfterARemovalTheComputerMissed(t *testing.T) {
	for _, older := range []bool{false, true} {
		t.Run(fmt.Sprintf("older=%v", older), func(t *testing.T) {
			h := newHub(t, older)
			dir := h.running(example)
			h.disconnect()
			h.uninstall(example, "?keep_data=0")
			h.develop(dir)
			h.connect()
			h.developed(example, "nothing")
			if got := h.computer.read(example, "work"); got != "" {
				t.Fatalf("the removed data is still on the computer: %q", got)
			}

			// What is written under development stays through reloads, also ones the computer misses.
			h.keepWork(example)
			for _, offline := range []bool{false, true} {
				h.away(offline, func() { h.develop(dir) })
				h.developed(example, "kept")
			}
			h.stopDeveloping(example)
			h.wantGone(example)
		})
	}
}

// The extension that was renamed is being installed again: the database has it already, the registry not yet. What it
// kept is not taken for removed.
func TestDevelopingWhileAReinstallCommits(t *testing.T) {
	h := newHub(t, false)
	market := renaming{h}
	market.install(oldName, "1.0.0", "", "")
	market.install(newName, "1.1.0", oldName, oldName)
	h.wantFound(oldName, newName, "nothing")
	h.keepWork(oldName)
	h.disconnect()
	h.uninstall(newName, "")
	dev := files(t, oldName, "1.0.0", "dev")
	dev[extension.ManifestFile] = strings.ReplaceAll(dev[extension.ManifestFile], "example-ai", "dev-ai")
	h.develop(h.write("dev", dev))
	market.installWith(h.registry(), newName, "1.1.0", "", "")
	h.connect()
	h.developed(oldName, "kept")
	if got := h.computer.read(oldName, "work"); got != "kept" {
		t.Fatalf("the kept data: %q", got)
	}
}

// only is a manager that has one extension, under development, and nothing kept.
type only struct{ *computer }

func (o only) Call(ctx context.Context, method string, params, out any) error {
	raw, err := json.Marshal(params)
	if err == nil {
		raw, err = o.CallNode(ctx, box, method, raw)
	}
	if err != nil || out == nil {
		return err
	}
	return json.Unmarshal(raw, out)
}
func (only) Current([]*extension.Extension) bool { return true }
func (only) Withdrawn(string) bool               { return false }
func (only) ExtensionNodeSlots(context.Context) (map[string]db.ExtensionNodeSlot, error) {
	return map[string]db.ExtensionNodeSlot{}, nil
}

// Since development began, the renamed extension had its directory back and was removed with its data. The files are
// younger than the development and not its own.
func TestDevelopingAfterItsRenamedExtensionWasRemoved(t *testing.T) {
	began := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	for _, own := range []bool{false, true} {
		t.Run(fmt.Sprintf("own=%v", own), func(t *testing.T) {
			node := only{newComputer(t, false)}
			has := proto.PluginNodeIdentity{ID: newName, StorageID: oldName, Revision: nodeslots.Stamp(began.Add(time.Minute)), InstalledAt: nodeslots.Stamp(began.Add(time.Minute))}
			if own {
				has.ID = oldName
			}
			var now proto.PluginNodeIdentityReply
			err := errors.Join(node.Call(t.Context(), proto.MethodPluginNodeIdentity, proto.PluginNodeIdentityRequest{Slots: []proto.PluginNodeIdentity{has}}, nil),
				os.MkdirAll(node.path(oldName, "data"), 0o700), os.WriteFile(node.path(oldName, ".persona-node"), nil, 0o600),
				os.WriteFile(node.path(oldName, "data", "work"), []byte("kept"), 0o600),
				node.Call(t.Context(), proto.MethodPluginNodeIdentity, proto.PluginNodeIdentityRequest{}, &now))
			if err != nil {
				t.Fatal(err)
			}
			reloaded := began.Add(time.Hour)
			dev := newExtension(extension.Record{ID: oldName, Source: extension.SourceDev, Version: "1.0.0", Enabled: true, InstalledAt: reloaded, UpdatedAt: reloaded})
			dev.DevelopedSince = began
			plan, err := nodeslots.Prepare(t.Context(), node, node, now, []*extension.Extension{dev})
			if err != nil || plan.Held(dev) != nil {
				t.Fatalf("development does not run: %v, %v", err, plan.Held(dev))
			}
			if got := node.read(oldName, "work"); (got == "kept") != own {
				t.Fatalf("development finds %q", got)
			}
		})
	}
}

// The same on a computer that never bound the installation: whose its files are cannot be told, so they are not used.
func TestDevelopingOverFilesNobodyBound(t *testing.T) {
	h := newHub(t, false)
	h.disconnect()
	dir := h.write("pkg", files(t, example, "1.0.0", "first"))
	h.older(func(reg *extension.Registry) { h.olderInstall(reg, dir) })
	h.olderRuns(example)
	h.uninstall(example, "?keep_data=0")
	for range 2 { // a reload changes nothing
		h.develop(dir)
		h.connect()
		h.connect()
		if h.computer.runs(example) || h.computer.read(example, "found") != "" || h.computer.read(example, "work") != "kept" {
			t.Fatalf("programs: %+v, files: %q", h.computer.running(), h.computer.read(example, "work"))
		}
	}
	h.stopDeveloping(example)
	h.wantGone(example)
	h.develop(dir)
	h.developed(example, "nothing")
}

// Development by a renamed extension's first name does not take the installed one's directory.
func TestDevelopingUnderAnEarlierName(t *testing.T) {
	h := newHub(t, false)
	market := renaming{h}
	market.install(oldName, "1.0.0", "", "")
	market.install(newName, "1.1.0", oldName, oldName)
	h.wantFound(oldName, newName, "nothing")
	h.keepWork(oldName)
	dev := files(t, oldName, "1.0.0", "dev")
	dev[extension.ManifestFile] = strings.ReplaceAll(dev[extension.ManifestFile], "example-ai", "dev-ai")
	h.develop(h.write("dev", dev))
	h.connect()
	h.connect()
	if h.computer.runs(oldName) || !h.computer.runs(newName) {
		t.Fatalf("programs: %+v", h.computer.running())
	}
	h.stopDeveloping(oldName)
	h.connect()
	if got := h.computer.read(oldName, "work"); got != "kept" || !h.computer.runs(newName) {
		t.Fatalf("the renamed extension's data: %q; programs: %+v", got, h.computer.running())
	}
}

// A renamed extension is installed again while its first name is under development over the data it kept: it takes the
// directory over, with what was written under development, and the two never run in it at once.
func TestReinstallOverDevelopmentByItsFirstName(t *testing.T) {
	eachWay(t, func(t *testing.T, older, offline bool) {
		h := newHub(t, older)
		market := renaming{h}
		market.install(oldName, "1.0.0", "", "")
		market.install(newName, "1.1.0", oldName, oldName)
		h.wantFound(oldName, newName, "nothing")
		h.keepWork(oldName)
		h.uninstall(newName, "")
		dev := files(t, oldName, "1.0.0", "dev")
		dev[extension.ManifestFile] = strings.ReplaceAll(dev[extension.ManifestFile], "example-ai", "dev-ai")
		dir := h.write("dev", dev)
		h.develop(dir)
		h.developed(oldName, "kept")

		// The computer still runs the one under development when it is told of the reinstall.
		h.disconnect()
		market.install(newName, "1.1.0", "", "")
		h.develop(dir)
		if !h.computer.runs(oldName) {
			t.Fatal("the program under development stopped by itself")
		}
		h.connect()
		h.wantFound(oldName, newName, "kept")
		if h.computer.runs(oldName) {
			t.Fatalf("both run in one directory: %+v", h.computer.running())
		}
		h.stopDeveloping(oldName)
		h.connect()
		if h.computer.runs(oldName) || !h.computer.runs(newName) {
			t.Fatalf("programs: %+v", h.computer.running())
		}
		if work, dev := h.computer.read(oldName, "work"), h.computer.read(oldName, "dev"); work != "kept" || dev != "dev" {
			t.Fatalf("the kept data: %q, what was written under development: %q", work, dev)
		}

		// Removed after it had the directory: development does not get the files back.
		h.develop(dir)
		h.away(offline, func() {
			h.uninstall(newName, "?keep_data=0")
			h.develop(dir)
		})
		h.developed(oldName, "nothing")
		if work := h.computer.read(oldName, "work"); work != "" {
			t.Fatalf("the removed data is still on the computer: %q", work)
		}
	})
}

// The owner removed the data under a manager that did not record it, the manager was upgraded, and the extension was
// installed new, all while a computer that never bound an installation was away. Its files may be the removed ones.
func TestFilesFromBeforeARemovalNobodyRecordedAreNotUsed(t *testing.T) {
	h := newHub(t, false)
	h.disconnect()
	dir := h.write("pkg", files(t, example, "1.0.0", "first"))
	h.older(func(reg *extension.Registry) { h.olderInstall(reg, dir) })
	h.olderRuns(example)
	h.uninstall(example, "?keep_data=0")
	h.install(dir, "")
	h.pick(example)
	h.connect()
	h.connect()
	if h.computer.runs(example) || h.computer.read(example, "found") != "" || h.computer.read(example, "work") != "kept" {
		t.Fatalf("programs: %+v, files: %q", h.computer.running(), h.computer.read(example, "work"))
	}
	if got, want := h.nodeError(example), i18n.T(i18n.En, "extension-identity.files_unknown"); got != want {
		t.Fatalf("the owner is told %q", got)
	}
}
