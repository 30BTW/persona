package imessage

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/extensions/imessage/reader"
)

func toolArgsRemote(t *testing.T) *Remote {
	t.Helper()
	return NewRemote("mac-1", "Mac", func(_ context.Context, method string, _ any, out any) error {
		if method != "connector.chats" {
			t.Fatalf("unexpected method %q", method)
		}
		raw, _ := json.Marshal(reader.ChatsPage{Chats: []reader.Chat{}})
		return json.Unmarshal(raw, out)
	})
}

func TestToolArgsStrictPerToolSchema(t *testing.T) {
	c := toolArgsRemote(t)
	ctx := context.Background()

	for _, tc := range []struct {
		name string
		tool string
		args string
	}{
		{"duplicate key", "imessage_read", `{"chat":"imessage-000000000001","chat":"imessage-000000000002"}`},
		{"folded key", "imessage_read", `{"chat":"imessage-000000000001","CHAT":"x"}`},
		{"non object", "imessage_chats", `[1]`},
		{"trailing token", "imessage_search", `{"query":"x"} {}`},
		{"cross tool field", "imessage_chats", `{"chat":"imessage-000000000001"}`},
		{"unknown field", "imessage_read", `{"chat":"imessage-000000000001","extra":true}`},
		{"malformed", "imessage_search", `{`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := c.answer(ctx, tc.tool, json.RawMessage(tc.args)); err == nil {
				t.Fatalf("%s args %s unexpectedly accepted", tc.tool, tc.args)
			}
		})
	}
}

func TestToolArgsAllowEmptyObjectAndNull(t *testing.T) {
	c := toolArgsRemote(t)
	for _, args := range []json.RawMessage{nil, json.RawMessage(""), json.RawMessage("{}")} {
		v, err := c.answer(context.Background(), "imessage_chats", args)
		if err != nil {
			t.Fatalf("empty args %q rejected: %v", string(args), err)
		}
		if _, ok := v.(reader.ChatsPage); !ok {
			t.Fatalf("got %T, want ChatsPage", v)
		}
	}
}
