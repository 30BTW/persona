package scheduletest

import (
	"context"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/proto"
)

// CheckConnectorSources submits each message through the real SendParams path.
// The transcript alone looks interactive in every case. Leave a verified app
// message in place for the caller's routing and live activity checks.
func CheckConnectorSources(t *testing.T, session string, channels []string, send func(context.Context, assistantwire.SendParams) (map[string]any, error),
	items func(...proto.Item), roles func(context.Context, string, string, string, bool) []string, want ...string) {
	t.Helper()
	ctx := t.Context()
	const text = "Update the list"
	type source struct {
		name, id, via              string
		human, channelOwner, reply bool
	}
	cases := []source{
		{name: "unknown plugin", id: channel.ClientMsgID("sample", "message")},
		{name: "built-in channel", id: channel.ClientMsgID(channel.Feishu, "topic"), channelOwner: true},
		{name: "share sheet", id: "app-share", via: "share", human: true},
		{name: "app intent", id: "app-intent", via: "intent", human: true},
		{name: "reply only", id: "app-legacy", reply: true},
		{name: "hub wake", id: "wait_sample"},
		{name: "build notification", id: "ci-sample"},
		{name: "non-human", id: "other"},
	}
	for _, name := range channels {
		cases = append(cases,
			source{name: name + " group mention", id: channel.ClientMsgID(name, "mention"), channelOwner: true},
			source{name: name + " request", id: channel.ClientMsgID(name, "request")},
		)
	}
	for _, tc := range cases {
		params := map[string]any{"client_msg_id": tc.id, "text": text}
		if tc.via != "" {
			params["via"] = tc.via
		}
		if _, err := send(ctx, assistantwire.SendParams{MachineID: "server", SessionID: session, Params: params, Human: tc.human, ChannelOwner: tc.channelOwner, ReplyInput: tc.reply}); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		items(proto.Item{ID: tc.id + "#0", Role: "user", Kind: proto.KindText, ClientMsgID: tc.id, Text: text})
		if got := roles(ctx, "server", session, "", true); len(got) != 0 {
			t.Fatalf("%s in %s received %v", tc.name, session, got)
		}
	}
	id := "direct-" + session
	owner := proto.Item{ID: "local#0", Role: "user", Kind: proto.KindText, ClientMsgID: id, Text: text}
	items(owner)
	if got := roles(ctx, "server", session, "", true); len(got) != 0 {
		t.Fatalf("unregistered transcript received %v", got)
	}
	if _, err := send(ctx, assistantwire.SendParams{MachineID: "server", SessionID: session, Human: true, Params: map[string]any{"client_msg_id": id, "text": text}}); err != nil {
		t.Fatal(err)
	}
	if got := roles(ctx, "server", session, "", true); !slices.Equal(got, want) {
		t.Fatalf("direct app turn in %s received %v, want %v", session, got, want)
	}
	items(owner, proto.Item{ID: "second#0", Role: "user", Kind: proto.KindText, Text: text, ClientMsgID: "app-share", Queued: true})
	if got := roles(ctx, "server", session, "", true); len(got) != 0 {
		t.Fatalf("mixed turn in %s received %v", session, got)
	}
	items(owner)
}
