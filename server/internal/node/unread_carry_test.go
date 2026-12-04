package node

import (
	"context"
	"io"
	"log"
	"testing"

	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// A connection with nothing a next manager could ask for carries nothing; a carry is taken once, and none is
// something a manager's point finds nothing in.
func TestUnreadCarryTakenOnce(t *testing.T) {
	if c := (&attached{}).unreadOf(); c != nil {
		t.Fatal("a connection without a peer carried unread events")
	}
	if c := (&attached{peer: rpc.New("n", io.Discard)}).unreadOf(); c != nil {
		t.Fatal("a connection never agreed resumable carried unread events")
	}
	var none *unreadCarry
	if _, ok := none.take("t", 1); ok {
		t.Fatal("no carry: took events")
	}
	c := &unreadCarry{u: &rpc.Unread{}}
	if _, ok := c.take("t", 1); ok {
		t.Fatal("events for a token this connection never had")
	}
	if c.u != nil {
		t.Fatal("a carry asked for once is still held")
	}
	c = &unreadCarry{u: &rpc.Unread{}}
	c.drop()
	if _, ok := c.take("t", 1); ok || c.u != nil {
		t.Fatal("a dropped carry still answers")
	}
	// A manager's point with nothing carried: logged, nothing written (n.peer is never touched).
	n := &Node{logger: log.New(io.Discard, "", 0)}
	n.writeUnread(context.Background(), &nodeproto.ReplayPoint{Token: "t", Read: 1})
	n.writeUnread(context.Background(), nil)
}
