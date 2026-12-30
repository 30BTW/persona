package codexdesktop

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"io"
	"net"
	"testing"
	"time"
)

type busTestFrame struct {
	Type       string          `json:"type"`
	RequestID  string          `json:"requestId,omitempty"`
	Method     string          `json:"method,omitempty"`
	ResultType string          `json:"resultType,omitempty"`
	Error      string          `json:"error,omitempty"`
	Params     json.RawMessage `json:"params,omitempty"`
}

func writeBusTestFrame(conn net.Conn, f busTestFrame) error {
	payload, err := json.Marshal(f)
	if err != nil {
		return err
	}
	head := make([]byte, 4)
	binary.LittleEndian.PutUint32(head, uint32(len(payload)))
	_, err = conn.Write(append(head, payload...))
	return err
}

func readBusTestFrame(conn net.Conn) (busTestFrame, error) {
	var head [4]byte
	if _, err := io.ReadFull(conn, head[:]); err != nil {
		return busTestFrame{}, err
	}
	n := binary.LittleEndian.Uint32(head[:])
	buf := make([]byte, n)
	if _, err := io.ReadFull(conn, buf); err != nil {
		return busTestFrame{}, err
	}
	var f busTestFrame
	err := json.Unmarshal(buf, &f)
	return f, err
}

func TestBusHandshakeAndOwnerDiscovery(t *testing.T) {
	client, server := net.Pipe()
	defer client.Close()
	defer server.Close()

	serverErr := make(chan error, 4)
	go func() {
		init, err := readBusTestFrame(server)
		if err != nil {
			serverErr <- err
			return
		}
		if init.Method != "initialize" {
			serverErr <- nil
			t.Errorf("initialize method = %q", init.Method)
			return
		}
		if err := writeBusTestFrame(server, busTestFrame{Type: "response", RequestID: init.RequestID, ResultType: "success"}); err != nil {
			serverErr <- err
			return
		}
		req, err := readBusTestFrame(server)
		if err != nil {
			serverErr <- err
			return
		}
		if req.Method != "thread-owner-discovery" {
			t.Errorf("request method = %q", req.Method)
		}
		var params map[string]any
		if err := json.Unmarshal(req.Params, &params); err != nil {
			serverErr <- err
			return
		}
		if params["hostId"] != "local" || params["conversationId"] != "t1" {
			t.Errorf("params = %s", req.Params)
		}
		if err := writeBusTestFrame(server, busTestFrame{Type: "client-discovery-request", RequestID: "disc-1"}); err != nil {
			serverErr <- err
			return
		}
		reply, err := readBusTestFrame(server)
		if err != nil {
			serverErr <- err
			return
		}
		if reply.Type != "client-discovery-response" || reply.RequestID != "disc-1" {
			t.Errorf("discovery reply = %+v", reply)
		}
		if err := writeBusTestFrame(server, busTestFrame{Type: "response", RequestID: req.RequestID, ResultType: "success"}); err != nil {
			serverErr <- err
			return
		}
		serverErr <- nil
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	bus, err := joinCodexDesktopBus(ctx, client)
	if err != nil {
		t.Fatalf("join the bus: %v", err)
	}
	defer bus.close()
	f, err := bus.request("thread-owner-discovery", codexOwnerDiscoveryParams{HostID: "local", ConversationID: "t1"}, "")
	if err != nil {
		t.Fatalf("owner discovery: %v", err)
	}
	if f.Type != "response" || f.RequestID == "" {
		t.Fatalf("unexpected frame %+v", f)
	}
	select {
	case err := <-serverErr:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("server did not finish")
	}
}

func TestBusOwnerDiscoveryRPCError(t *testing.T) {
	client, server := net.Pipe()
	defer client.Close()
	defer server.Close()
	go func() {
		init, err := readBusTestFrame(server)
		if err != nil {
			return
		}
		_ = writeBusTestFrame(server, busTestFrame{Type: "response", RequestID: init.RequestID, ResultType: "success"})
		req, err := readBusTestFrame(server)
		if err != nil {
			return
		}
		_ = writeBusTestFrame(server, busTestFrame{Type: "response", RequestID: req.RequestID, ResultType: "error", Error: "no-client-found"})
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	bus, err := joinCodexDesktopBus(ctx, client)
	if err != nil {
		t.Fatal(err)
	}
	defer bus.close()
	if _, err := bus.request("thread-owner-discovery", codexOwnerDiscoveryParams{HostID: "local", ConversationID: "t1"}, ""); err == nil {
		t.Fatal("want RPC error")
	}
}
