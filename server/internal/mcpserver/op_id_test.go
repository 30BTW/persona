package mcpserver

import (
	"context"
	"fmt"
	"regexp"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/nodeclient"
)

var uuidV4 = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

// Each tool call carries an operation id of its own: a UUID, the same on every try while the call waits out a hub
// switch (the node's socket gone), and another for the next call.
func TestToolsCallCarriesOneOpIDAcrossItsTries(t *testing.T) {
	oldDial, oldEvery := dialNode, retryEvery
	t.Cleanup(func() { dialNode, retryEvery = oldDial, oldEvery })
	retryEvery = time.Millisecond
	var ids []string
	dials := 0
	dialNode = func(_ context.Context, req any) ([]byte, error) {
		dials++
		call, _ := req.(map[string]any)
		id, _ := call["op_id"].(string)
		ids = append(ids, id)
		if dials == 2 { // the socket is gone for the first try of the second call only
			return nil, fmt.Errorf("%w: dial unix node.sock: no such file or directory", nodeclient.ErrNoNode)
		}
		return []byte(`{"content":[{"type":"text","text":"ok"}]}`), nil
	}
	for range 2 {
		if _, rerr := handle(context.Background(), "test", callRequest()); rerr != nil {
			t.Fatal(rerr)
		}
	}
	// ids: the first call's one try, the second call's two tries.
	if len(ids) != 3 {
		t.Fatalf("dialed %d times: %v", len(ids), ids)
	}
	for _, id := range ids {
		if !uuidV4.MatchString(id) {
			t.Fatalf("op id %q is not a UUID", id)
		}
	}
	if ids[1] != ids[2] {
		t.Fatalf("a call's tries carry different op ids: %q, %q", ids[1], ids[2])
	}
	if ids[0] == ids[1] {
		t.Fatalf("two calls carry the same op id %q", ids[0])
	}
}

// The wait for the node's socket covers a whole hub switch, as long as the node waits for the hub.
func TestToolsCallWaitsOutAHubSwitch(t *testing.T) {
	if callRedialFor < 30*time.Second {
		t.Fatalf("callRedialFor %s: a call made during a hub switch fails before the hub's 30 s window ends", callRedialFor)
	}
}
