package schedule

import (
	"testing"

	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestCallerRolesUnreadableSchedule(t *testing.T) {
	st := newSettingsFaultStore()
	st.setFailRead(TasksKey)
	c := newServiceOnST(t, newFakeHubST().withMachine(), st)
	if c.InteractiveConnectorTurn(t.Context(), "box", "main") || st.readCount(TasksKey) == 0 {
		t.Fatal("an unreadable schedule cannot establish an interactive turn")
	}
	st.setFailRead("")
	setTasks(c, Task{ID: "sample", RunSessionID: "main"})
	if c.InteractiveConnectorTurn(t.Context(), "box", "main") {
		t.Fatal("task-owned conversation was trusted")
	}
}

func TestCallerRolesChannelInOwnerConversation(t *testing.T) {
	user := ownerItem("u1", proto.KindText, "c-words")
	remote := user
	remote.ClientMsgID = channel.ClientMsgID(channel.Feishu, "topic")
	masquerading := remote
	masquerading.ToolUseID = "tool-call"
	page := proto.TurnOriginPage{Items: []proto.Item{user}}
	host := &turnOriginTestHost{page: page, sent: map[string]string{user.ClientMsgID: user.Text}}
	c := New(host)
	c.sched.Loaded = true
	if !c.InteractiveConnectorTurn(t.Context(), "box", "main") {
		t.Fatal("ordinary user turn refused")
	}
	for _, bad := range []proto.TurnOriginPage{
		{}, {Items: page.Items, Partial: true}, {Items: page.Items, Fallback: true},
		{Items: []proto.Item{remote}}, {Items: []proto.Item{user, masquerading}},
		{Items: page.Items, TurnOrigin: &proto.TurnOrigin{Complete: true, Opening: &remote, UserItems: []proto.Item{user}}},
		{Items: page.Items, TurnOrigin: &proto.TurnOrigin{Complete: true, UserItems: []proto.Item{user}}},
		{Items: page.Items, TurnOrigin: &proto.TurnOrigin{Complete: true, Opening: &user, UserItems: []proto.Item{user, remote}}},
	} {
		host.page = bad
		if c.InteractiveConnectorTurn(t.Context(), "box", "main") {
			t.Fatalf("accepted untrusted turn %+v", bad)
		}
	}
}

func TestCallerRolesRecheckCachedTurn(t *testing.T) {
	host := &anchorReadHost{}
	c := New(host)
	c.sched.Loaded = true
	ctx := t.Context()
	owner := ownerItem("u1", proto.KindText, "c-words")
	host.sent = map[string]string{owner.ClientMsgID: owner.Text}
	unknown, _ := c.WithTurn(ctx, "box", "main")
	host.page.Items = []proto.Item{owner}
	if c.InteractiveConnectorTurn(unknown, "box", "main") || host.reads != 1 {
		t.Fatal("a cached unknown turn must stay untrusted")
	}
	interactive, _ := c.WithTurn(ctx, "box", "main")
	if !c.InteractiveConnectorTurn(interactive, "box", "main") || host.reads != 3 {
		t.Fatal("an interactive turn requires one fresh check of the channel markers")
	}
	host.page.Items[0].ClientMsgID = channel.ClientMsgID(channel.Feishu, "topic")
	if c.InteractiveConnectorTurn(interactive, "box", "main") {
		t.Fatal("a cached interactive turn cannot authorize a channel message")
	}
	host.page.Items = []proto.Item{owner}
	c.NoteCleanRound("main", "task")
	if c.InteractiveConnectorTurn(interactive, "box", "main") {
		t.Fatal("a cached interactive turn cannot authorize a scheduled round")
	}
	scheduled, _ := c.WithTurn(ctx, "box", "main")
	c.EndRound("box", "main", "task")
	if c.InteractiveConnectorTurn(scheduled, "box", "main") {
		t.Fatal("ending a scheduled round must not upgrade its cached provenance")
	}
}

func TestCallerRolesRejectHubDispatchAndUnverifiedInputs(t *testing.T) {
	for _, id := range []string{"ci-example", "wait_example", "task-start:sample", "leader-note:sample", "model-retry:sample", proto.A2ADeliveryPrefix + "sample"} {
		host := newOwnerTurnHost(ownerItem("u1", proto.KindText, id))
		host.sent[id] = ownerTurnWords
		c := New(host)
		c.sched.Loaded = true
		if c.InteractiveConnectorTurn(t.Context(), "box", "main") {
			t.Errorf("accepted reserved dispatch ID %q", id)
		}
	}
	owner := ownerItem("u1", proto.KindText, "c-words")
	host := newOwnerTurnHost(owner)
	c := New(host)
	c.sched.Loaded = true
	host.afterRead = func(h *ownerTurnHost) { h.handedOver = true }
	if c.InteractiveConnectorTurn(t.Context(), "box", "main") {
		t.Error("accepted handover during the transcript read")
	}
	host.handedOver, host.afterRead, host.sent = false, nil, nil
	if c.InteractiveConnectorTurn(t.Context(), "box", "main") {
		t.Error("accepted an old transcript without a live send record after restart")
	}
}
