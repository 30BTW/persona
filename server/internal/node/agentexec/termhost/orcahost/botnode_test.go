package orcahost_test

import (
	"encoding/json"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost/orcaisotest"
	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/proto"
)

// nodeOfBridge is a node around the bridge: its session list is what the bridge pushed last, folded as the node folds it.
type nodeOfBridge struct {
	t    *testing.T
	h    *rpcBridge
	o    *orcaisotest.Bots
	bots *orcahost.NodeBots
}

func (n *nodeOfBridge) list() ([]proto.Session, time.Time) {
	return n.h.folded(), time.Now()
}

func (n *nodeOfBridge) call(method string, req proto.OrcaBotChatRequest, out any) error {
	n.t.Helper()
	raw, _ := json.Marshal(req)
	pushed := func() <-chan struct{} {
		done := make(chan struct{})
		close(done)
		return done
	}
	got, err := n.bots.Handle(n.t.Context(), method, raw, func() *orcahost.Runtime { return &orcart.Client{MetaPath: n.o.Fake.MetaPath} }, nil, nil, n.list, pushed, nil)
	if err != nil {
		return err
	}
	b, _ := json.Marshal(got)
	return json.Unmarshal(b, out)
}

// While a bridge runs the roster says that the bots' chats can be read, and once it has ended they cannot. A chat started
// through the node is a row of its own by the time the call is answered, and was one in every list before that had it: the
// bot's own run beside it stays folded under the Home Chat.
func TestNodeBotsListsAStartedChatApart(t *testing.T) {
	h, o := startBotsBridge(t, nil, func(o *orcaisotest.Bots) { o.Question, o.Status = "", "working" })
	n := &nodeOfBridge{t: t, h: h, o: o, bots: new(orcahost.NodeBots)}
	ended := n.bots.Runs(h.bridge)
	parent := func(session string) (under string, listed bool) {
		rows, _ := n.list()
		i := slices.IndexFunc(rows, func(s proto.Session) bool { return s.SessionID == session })
		if i < 0 {
			return "", false
		}
		return rows[i].ParentAgentID(), true
	}
	waitUntil(t, "the run folded", func() bool { under, _ := parent(orcaisotest.BotRunUUID); return under == orcaisotest.BotHomeUUID })
	var roster proto.OrcaBotRoster
	if err := n.call("agentbot.roster", proto.OrcaBotChatRequest{}, &roster); err != nil || !roster.Chats {
		t.Fatalf("roster %+v %v", roster, err)
	}
	var folded, named sync.Map
	h.onRows(func(rows []proto.Session) {
		for _, s := range rows {
			if s.ParentAgentID() != "" {
				folded.Store(s.SessionID, true)
			}
			if s.Bot() != nil && !s.Bot().Untitled {
				named.Store(s.SessionID, s.Title)
			}
		}
	})
	var opened proto.OrcaBotChatOpened
	if err := n.call("agentbot.chat.start", proto.OrcaBotChatRequest{BotID: orcaisotest.BotID, OperationID: "op-1"}, &opened); err != nil {
		t.Fatal(err)
	}
	if under, listed := parent(opened.SessionID.String()); !listed || under != "" {
		t.Errorf("answered with a chat listed %v under %q", listed, under)
	}
	if _, was := folded.Load(opened.SessionID.String()); was {
		t.Error("a list before the answer folded it as a run")
	}
	if title, was := named.Load(opened.SessionID.String()); was {
		t.Errorf("a list had %q for a name somebody gave it", title)
	}
	var chats proto.OrcaBotChats
	if err := n.call("agentbot.chats", proto.OrcaBotChatRequest{BotID: orcaisotest.BotID}, &chats); err != nil ||
		!slices.ContainsFunc(chats.Chats, func(c proto.OrcaBotChat) bool { return c.Automatic && c.SessionID == orcaisotest.BotRunUUID }) {
		t.Errorf("chats %+v %v", chats, err)
	}
	ended()
	roster = proto.OrcaBotRoster{}
	if err := n.call("agentbot.roster", proto.OrcaBotChatRequest{}, &roster); err != nil || roster.Chats || !roster.Running {
		t.Errorf("the roster without a bridge %+v %v", roster, err)
	}
	if err := n.call("agentbot.chats", proto.OrcaBotChatRequest{BotID: orcaisotest.BotID}, &chats); rpcErrCode(err) != "unsupported" {
		t.Errorf("chats without a bridge: %v", err)
	}
}
