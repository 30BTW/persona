package resident

import (
	"bufio"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

type recordingConn struct {
	net.Conn
	buf strings.Builder
}

func (c *recordingConn) Write(p []byte) (int, error) {
	c.buf.Write(p)
	return len(p), nil
}

func (c *recordingConn) String() string { return c.buf.String() }

func TestMCPWaitUpdateHeldAcrossFinishWritesNothing(t *testing.T) {
	waits := &MCPWaits{}
	waits.Enable(true)
	conn := &recordingConn{}
	id, pending := waits.Begin(conn)
	if pending == nil {
		t.Fatal("the opted-in call was not registered")
	}
	// Hold the looked-up pointer across the final write, exactly as an event that lost the race with finish does.
	waits.mu.Lock()
	held := waits.waits[id]
	waits.mu.Unlock()
	if held != pending {
		t.Fatal("the registry did not return the pending call")
	}
	waits.Finish(id, pending, proto.TextResult("done", false))
	held.Update(proto.MCPWaitApproval)

	lines := strings.Split(strings.TrimSpace(conn.String()), "\n")
	if len(lines) != 1 {
		t.Fatalf("a held update followed the final response: %q", conn.String())
	}
	var final map[string]json.RawMessage
	if err := json.Unmarshal([]byte(lines[0]), &final); err != nil || final["content"] == nil || final["wait_kind"] != nil {
		t.Fatalf("the only line is not the final response: %s (%v)", lines[0], err)
	}
}

func TestMCPWaitLocalLinesStopAtFinalResponse(t *testing.T) {
	waits := &MCPWaits{}
	nodeSide, clientSide := net.Pipe()
	defer nodeSide.Close()
	defer clientSide.Close()
	if id, pending := waits.Begin(nodeSide); id != "" || pending != nil {
		t.Fatal("a hub without mcp_wait_v1 must keep the single-response protocol")
	}
	waits.Enable(true)
	id, pending := waits.Begin(nodeSide)
	if id == "" || pending == nil {
		t.Fatal("an opted-in call on a capable hub was not registered")
	}
	lines := make(chan string, 4)
	readDone := make(chan error, 1)
	go func() {
		scanner := bufio.NewScanner(clientSide)
		for scanner.Scan() {
			lines <- scanner.Text()
		}
		readDone <- scanner.Err()
	}()
	next := func() string {
		t.Helper()
		select {
		case line := <-lines:
			return line
		case <-time.After(5 * time.Second):
			t.Fatal("local socket line did not arrive")
			return ""
		}
	}
	for _, invalidID := range []string{"not-a-uuid", strings.Repeat("x", 1<<20)} {
		params, _ := json.Marshal(proto.MCPWaitEvent{CallID: invalidID, Kind: proto.MCPWaitApproval})
		if !waits.HandleEvent(proto.EventMCPWait, params) {
			t.Fatal("mcp.wait was not handled")
		}
		select {
		case line := <-lines:
			t.Fatalf("an invalid peer call id produced a local line: %s", line)
		default:
		}
	}
	writeUpdate := func(kind proto.MCPWaitKind) {
		t.Helper()
		params, _ := json.Marshal(struct {
			proto.MCPWaitEvent
			Question string `json:"question,omitempty"`
		}{MCPWaitEvent: proto.MCPWaitEvent{CallID: id, Kind: kind}, Question: "must not cross the local boundary"})
		if !waits.HandleEvent(proto.EventMCPWait, params) {
			t.Fatal("mcp.wait was not handled")
		}
	}
	writeUpdate(proto.MCPWaitApproval)
	if got := next(); got != `{"wait_kind":"approval"}` {
		t.Fatalf("interim line = %s", got)
	}
	writeUpdate(proto.MCPWaitKind("future"))
	if got := next(); got != `{"wait_kind":"unknown"}` {
		t.Fatalf("unknown interim line = %s", got)
	}
	waits.Finish(id, pending, proto.TextResult("done", false))
	var final map[string]json.RawMessage
	if err := json.Unmarshal([]byte(next()), &final); err != nil || final["wait_kind"] != nil || final["content"] == nil {
		t.Fatalf("final response = %v (%v)", final, err)
	}
	writeUpdate(proto.MCPWaitComputer) // late updates find no registered call and write nothing
	select {
	case line := <-lines:
		t.Fatalf("update followed the final response: %s", line)
	default:
	}
	waits.mu.Lock()
	remaining := len(waits.waits)
	waits.mu.Unlock()
	if remaining != 0 {
		t.Fatalf("%d pending calls remained after the final response", remaining)
	}
}

func TestMCPWaitUpdateDoesNotWaitBehindFinalWrite(t *testing.T) {
	nodeSide, client := mcpWaitSocketPair(t)
	conn := &mcpWaitFinalSignalConn{Conn: nodeSide, entered: make(chan struct{})}
	waits := &MCPWaits{}
	waits.Enable(true)
	id, pending := waits.Begin(conn)
	if pending == nil {
		t.Fatal("the opted-in call was not registered")
	}
	// Keep the pointer from an event lookup that won the race just before finish removed the call.
	waits.mu.Lock()
	held := waits.waits[id]
	waits.mu.Unlock()

	// A large final response blocks until the client reads, as a screenshot-sized result can.
	big := proto.TextResult(string(make([]byte, 4<<20)), false)
	finished := make(chan struct{})
	go func() {
		waits.Finish(id, pending, big)
		close(finished)
	}()
	select {
	case <-conn.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the final write did not start")
	}

	updated := make(chan struct{})
	go func() {
		held.Update(proto.MCPWaitApproval)
		close(updated)
	}()
	blocked := false
	select {
	case <-updated:
	case <-time.After(2 * time.Second):
		blocked = true
	}

	// Drain the client: exactly one complete final line may follow any earlier interim lines.
	lines := 0
	scanner := bufio.NewScanner(client)
	scanner.Buffer(make([]byte, 0, 64<<10), 64<<20)
	_ = client.SetReadDeadline(time.Now().Add(20 * time.Second))
	for scanner.Scan() {
		lines++
		var line map[string]json.RawMessage
		if err := json.Unmarshal(scanner.Bytes(), &line); err != nil {
			t.Fatalf("corrupt local line (%d bytes): %v", len(scanner.Bytes()), err)
		}
		if line["content"] != nil {
			break
		}
	}
	select {
	case <-finished:
	case <-time.After(10 * time.Second):
		t.Fatal("the final response did not complete after the client resumed")
	}
	select {
	case <-updated:
	case <-time.After(10 * time.Second):
		t.Fatal("the held update did not return after the final response completed")
	}
	if lines != 1 {
		t.Fatalf("%d local lines, want only the final response", lines)
	}
	if blocked {
		t.Fatal("an interim update waited behind the final write to a client that was not reading")
	}
}

// mcpWaitFinalSignalConn reports when the final response enters its write, before the real socket can block it.
type mcpWaitFinalSignalConn struct {
	net.Conn
	once    sync.Once
	entered chan struct{}
}

func (c *mcpWaitFinalSignalConn) Write(p []byte) (int, error) {
	var line map[string]json.RawMessage
	if json.Unmarshal(p, &line) == nil && line["content"] != nil {
		c.once.Do(func() { close(c.entered) })
	}
	return c.Conn.Write(p)
}

func mcpWaitSocketPair(t *testing.T) (nodeSide, client *net.UnixConn) {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "pn")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	path := filepath.Join(dir, "n.sock")
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	clientConn, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = clientConn.Close() })
	serverConn, err := listener.Accept()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = serverConn.Close() })
	return serverConn.(*net.UnixConn), clientConn.(*net.UnixConn)
}

func TestHandleEventIgnoresOtherEvents(t *testing.T) {
	waits := &MCPWaits{}
	waits.Enable(true)
	if waits.HandleEvent("terminal.input", json.RawMessage(`{}`)) {
		t.Fatal("a non-MCP-wait event must continue down the dispatch chain")
	}
}
