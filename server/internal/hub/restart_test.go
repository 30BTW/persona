package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/update"
)

func TestHelloResumes(t *testing.T) {
	h := newTestHub(t)
	h.broadcast(map[string]any{"type": "todos"})
	h.broadcast(map[string]any{"type": "inbox"})
	h.broadcast(map[string]any{"type": "interaction", "interaction": proto.Interaction{ID: "f", Kind: proto.IxElicitation}})
	h.broadcast(map[string]any{"type": "lark"})
	read := func(c *client) []map[string]any {
		var out []map[string]any
		for {
			select {
			case b := <-c.out:
				var m map[string]any
				_ = json.Unmarshal(b, &m)
				out = append(out, m)
			default:
				return out
			}
		}
	}
	h.mu.Lock()
	stream, _, _, _ := h.replay.Resume("", 0, false, randomHex)
	c := &client{out: make(chan []byte, 512)}
	h.helloLocked(c, wsHello{Type: "hello"}, stream, 1, true)
	h.mu.Unlock()
	got := read(c)
	if len(got) != 3 || got[0]["type"] != "hello" || got[0]["resumed"] != true || got[0]["event_seq"] != float64(4) ||
		got[1]["type"] != "inbox" || got[1]["event_seq"] != float64(2) || got[2]["type"] != "lark" {
		t.Fatalf("resumed hello and replay (the form held back): %v", got)
	}
	c = &client{out: make(chan []byte, 512)}
	h.mu.Lock()
	h.helloLocked(c, wsHello{Type: "hello"}, "another", 1, true)
	h.mu.Unlock()
	if got := read(c); len(got) != 1 || got[0]["resumed"] != false || got[0]["event_stream"] != stream {
		t.Fatalf("another stream: %v", got)
	}
}

func TestEventLogHandOver(t *testing.T) {
	url := os.Getenv("PERSONA_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("PERSONA_TEST_DATABASE_URL not set")
	}
	database, err := db.Open(context.Background(), url, db.HubSet)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	ctx := context.Background()
	a := newTestHub(t)
	a.store = database
	a.loadEventLog(ctx)
	a.mu.Lock()
	aStream, _, _, _ := a.replay.Resume("", 0, false, randomHex)
	a.mu.Unlock()
	a.broadcast(map[string]any{"type": "todos"})
	a.broadcast(map[string]any{"type": "inbox"})
	if err := a.saveEventLog(ctx); err != nil {
		t.Fatal(err)
	}

	b := newTestHub(t)
	b.store = database
	b.loadEventLog(ctx)
	b.mu.Lock()
	bStream, bSeq, _, _ := b.replay.Resume("", 0, false, randomHex)
	b.mu.Unlock()
	if bStream != aStream || bSeq != 2 {
		t.Fatalf("not continued: %s/%d after %s/2", bStream, bSeq, aStream)
	}
	b.broadcast(map[string]any{"type": "lark"})
	b.mu.Lock()
	_, _, resumed, missed := b.replay.Resume(aStream, 1, true, randomHex)
	b.mu.Unlock()
	if !resumed || len(missed) != 2 || missed[1].Seq != 3 {
		t.Fatalf("the next hub replays across the restart: %v %v", missed, resumed)
	}
	// Taken once: a hub that crashes later must not continue numbers it may have handed out since.
	c := newTestHub(t)
	c.store = database
	c.loadEventLog(ctx)
	c.mu.Lock()
	cStream, _, _, _ := c.replay.Resume("", 0, false, randomHex)
	c.mu.Unlock()
	if cStream == aStream {
		t.Fatal("the hand-over was read twice")
	}
}

// TestRestartIsPlanned runs a hub, stops it as systemd would and starts the next one: the app hears hub_restarting
// and a 1001 "hub restarting", and resumes its event stream on the next hub.
func TestRestartIsPlanned(t *testing.T) {
	url := os.Getenv("PERSONA_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("PERSONA_TEST_DATABASE_URL not set")
	}
	database, err := db.Open(context.Background(), url, db.HubSet)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	fakeLark := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	}))
	defer fakeLark.Close()
	device, token := "restart-"+randomHex(8), "jd_"+randomHex(24)
	if err := database.CreateDeviceToken(context.Background(), db.DeviceToken{ID: device, Name: "test device", Kind: "phone", Role: roleFull}, hashToken(token)); err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	dir := filepath.Join(home, ".persona")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PERSONA_HOME", "")
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	ln, err := net.Listen("tcp", net.JoinHostPort(netip.AddrFrom4([4]byte{127, 0, 0, 1}).String(), "0"))
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	socket, err := ln.(*net.TCPListener).File()
	if err != nil {
		t.Fatal(err)
	}
	defer socket.Close()
	addr := ln.Addr().String()
	cfg := Config{Listen: addr, PublicURL: "http://" + addr, Token: randomHex(24),
		DatabaseURL: url, Machines: []MachineConfig{}, ShutdownTimeoutSeconds: 4}
	raw, _ := json.Marshal(cfg)
	if err := os.WriteFile(filepath.Join(dir, "hub.json"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	ctx, stopTest := context.WithTimeout(context.Background(), 30*time.Second)
	defer stopTest()
	start := func() func() error {
		// systemd owns this listener across the restart. Give each real Run its own copy,
		// so nobody else can take the app's endpoint between the two generations.
		listener, err := osproc.FileListener(socket)
		if err != nil {
			t.Fatal(err)
		}
		inheritedListeners()
		inherited.mu.Lock()
		inherited.lns = append(inherited.lns, listener)
		inherited.mu.Unlock()
		runCtx, cancel := context.WithCancel(ctx)
		done := make(chan struct{})
		var runErr error
		go func() {
			runErr = Run(runCtx, update.Build{Version: "restart-test"})
			if runErr != nil {
				t.Errorf("Run: %v", runErr)
				stopTest()
			}
			close(done)
		}()
		stop := func() error { cancel(); <-done; return runErr }
		t.Cleanup(func() {
			_ = stop()
			inherited.mu.Lock()
			inherited.lns = slices.DeleteFunc(inherited.lns, func(item net.Listener) bool { return item == listener })
			inherited.mu.Unlock()
			_ = listener.Close()
		})
		return stop
	}
	dial := func(ctx context.Context, query string) (*websocket.Conn, map[string]any) {
		for {
			conn, _, err := websocket.Dial(ctx, "ws://"+addr+"/api/v1/ws"+query, &websocket.DialOptions{
				HTTPHeader: http.Header{"Authorization": {"Bearer " + token}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}},
			})
			if err == nil {
				_, b, err := conn.Read(ctx)
				if err != nil {
					t.Fatal(err)
				}
				var hello map[string]any
				_ = json.Unmarshal(b, &hello)
				return conn, hello
			}
			if ctx.Err() != nil {
				t.Fatalf("dial: %v", err)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	stop := start()
	conn, hello := dial(ctx, "")
	stream, _ := hello["event_stream"].(string)
	seq, _ := hello["event_seq"].(float64)
	if stream == "" || hello["resumed"] != false {
		t.Fatalf("first hello: %v", hello)
	}
	heard := make(chan []string, 1)
	go func() {
		var types []string
		for {
			_, b, err := conn.Read(ctx)
			if err != nil {
				types = append(types, fmt.Sprintf("close %d %s", websocket.CloseStatus(err), closeReason(err)))
				heard <- types
				return
			}
			var m map[string]any
			_ = json.Unmarshal(b, &m)
			if t, _ := m["type"].(string); t == "hub_restarting" {
				types = append(types, t)
			}
		}
	}()
	if err := stop(); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if got := strings.Join(<-heard, ", "); got != "hub_restarting, close 1001 hub restarting" {
		t.Fatalf("the app heard: %s", got)
	}

	start()
	conn, hello = dial(ctx, "?event_stream="+stream+"&event_seq="+strconv.Itoa(int(seq)))
	defer conn.CloseNow()
	if hello["event_stream"] != stream || hello["resumed"] != true {
		t.Fatalf("the next hub did not continue the stream: %v (was %s)", hello, stream)
	}
}

func closeReason(err error) string {
	var ce websocket.CloseError
	if errors.As(err, &ce) {
		return ce.Reason
	}
	return ""
}

// TestListenInherited: a socket passed the way systemd does (fd 3, LISTEN_FDS, LISTEN_PID) is used for its port.
func TestListenInherited(t *testing.T) {
	if os.Getenv("PERSONA_TEST_LISTEN_CHILD") == "1" {
		os.Setenv("LISTEN_PID", strconv.Itoa(os.Getpid()))
		ln, activated, err := listenTCP(os.Getenv("PERSONA_TEST_LISTEN_ADDR"))
		if err != nil {
			fmt.Println("error", err)
			os.Exit(1)
		}
		fmt.Println("activated", activated, ln.Addr(), os.Getenv("LISTEN_FDS") == "")
		os.Exit(0)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	f, err := ln.(*net.TCPListener).File()
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	addr := ln.Addr().String()
	cmd := exec.Command(os.Args[0], "-test.run=^TestListenInherited$")
	cmd.Env = append(os.Environ(), "PERSONA_TEST_LISTEN_CHILD=1", "PERSONA_TEST_LISTEN_ADDR="+addr, "LISTEN_FDS=1")
	cmd.ExtraFiles = []*os.File{f}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("child: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), "activated true "+addr+" true") {
		t.Fatalf("child did not take the passed socket: %s", out)
	}
	// No socket passed: it listens itself.
	l2, activated, err := listenTCP("127.0.0.1:0")
	if err != nil || activated {
		t.Fatalf("plain listen: %v %v", activated, err)
	}
	l2.Close()
}
