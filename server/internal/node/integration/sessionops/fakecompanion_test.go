package sessionops_test

import (
	"bufio"
	"encoding/json"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/testhome"
	"github.com/nwverse/persona/server/internal/testkit/fakeexe"
)

// relayTo is the environment variable that makes the test's program the process of the built-in plugin. A node trusts
// that plugin with visitors only when it started the process, so the process has to be a real one: it passes the bytes
// between the node and the fake plugin in the test, at the socket the variable names.
const relayTo = "PERSONA_TEST_RELAY_TO"

// relayed is what the process says first: the name the node gave it, and a process of its own, as its worker.
type relayed struct {
	Instance string `json:"instance"`
	Worker   int    `json:"worker"`
}

func relay(to string, args []string) int {
	after := func(flag string) string {
		if i := slices.Index(args, flag); i >= 0 && i+1 < len(args) {
			return args[i+1]
		}
		return ""
	}
	worker := exec.Command("/bin/sh", "-c", "read -r line")
	hold, err := worker.StdinPipe() // ends the worker with this process
	if err != nil || worker.Start() != nil {
		return 1
	}
	defer func() { _ = hold.Close(); _ = worker.Wait() }()
	node, err := net.Dial("unix", after("--socket"))
	if err != nil {
		return 1
	}
	test, err := net.Dial("unix", to)
	if err != nil {
		return 1
	}
	if json.NewEncoder(test).Encode(relayed{Instance: after("--instance"), Worker: worker.Process.Pid}) != nil {
		return 1
	}
	ended := make(chan struct{}, 2)
	pass := func(dst, src net.Conn) { _, _ = io.Copy(dst, src); ended <- struct{}{} }
	go pass(node, test)
	go pass(test, node)
	<-ended
	return 0
}

// buffered is a connection some of whose bytes were read already.
type buffered struct {
	net.Conn
	r *bufio.Reader
}

func (c buffered) Read(b []byte) (int, error) { return c.r.Read(b) }

// builtin prepares this computer so that the node starts its built-in Antigravity plugin, before the node starts. What it
// returns connects p as that plugin once the node did, and tells the worker's process.
func builtin(t *testing.T) func(n *testNode, p plugin) (*pluginConn, int) {
	t.Helper()
	dir := t.TempDir()
	files := filepath.Join(dir, "persona-antigravity-runtime", "antigravity")
	if err := os.MkdirAll(files, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(files, "companion.mjs"), []byte("// fixture\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "persona-antigravity-runtime", "package.json"), []byte(`{"name":"persona-antigravity-runtime","version":"1.0.0"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	program, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	socket := filepath.Join(testhome.ShortTempDir(t), "relay.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	js := filepath.Join(dir, "node")
	fakeexe.WriteMode(t, js, "#!/bin/sh\ncase \"$1\" in -e|-v|--version) echo 22.14.0; exit 0 ;; esac\n"+
		relayTo+"="+strconv.Quote(socket)+" exec "+strconv.Quote(program)+" \"$@\"\n", 0o700)
	t.Setenv("PERSONA_RUNTIME_PACKAGES", dir)
	t.Setenv("PERSONA_NODEJS", js)
	return func(n *testNode, p plugin) (*pluginConn, int) {
		n.t.Helper()
		conn, err := listener.Accept()
		if err != nil {
			n.t.Fatal(err)
		}
		r := bufio.NewReader(conn)
		line, err := r.ReadString('\n')
		var said relayed
		if err != nil || json.Unmarshal([]byte(strings.TrimSpace(line)), &said) != nil || said.Instance == "" {
			n.t.Fatalf("the built-in plugin said %q: %v", line, err)
		}
		p.instance = said.Instance
		return n.attach(p, buffered{conn, r}), said.Worker
	}
}
