package agents

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func readBotFixture(t *testing.T, name string, out any) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "spec", "fixtures", "agent-bots", name))
	if err == nil {
		err = json.Unmarshal(raw, out)
	}
	if err != nil {
		t.Fatal(err)
	}
}

// The order every client keeps to (spec/fixtures/agent-bots/order.json), whichever way the rows come.
func TestBotOrderFixtures(t *testing.T) {
	var cases []struct {
		Name string   `json:"name"`
		Pins []string `json:"pins"`
		Rows []struct {
			ID         string          `json:"id"`
			Status     proto.BotStatus `json:"status"`
			RankTimeMs int64           `json:"rankTimeMs"`
		} `json:"rows"`
		Order    []string `json:"order"`
		NeedsYou int      `json:"needsYou"`
	}
	readBotFixture(t, "order.json", &cases)
	for _, c := range cases {
		var rows []Session
		for _, r := range c.Rows {
			rows = append(rows, Session{ID: r.ID, AgentSession: AgentSession{RankTimeMs: r.RankTimeMs}, Bot: &proto.SessionBot{Status: r.Status}})
		}
		for range 2 {
			orderBots(rows, c.Pins)
			var got []string
			waiting := 0
			for _, r := range rows {
				got = append(got, r.ID)
				if botLead(r, nil)&botWaits != 0 {
					waiting++
				}
			}
			if !slices.Equal(got, c.Order) || waiting != c.NeedsYou {
				t.Errorf("%s: %v, %d wait; want %v, %d", c.Name, got, waiting, c.Order, c.NeedsYou)
			}
			slices.Reverse(rows)
		}
	}
}

// What the apps get of a bot's chats (spec/fixtures/agent-bots/chats.json).
func TestBotChatFixtures(t *testing.T) {
	var cases []struct {
		Name      string             `json:"name"`
		MayCreate bool               `json:"mayCreate"`
		Node      proto.OrcaBotChats `json:"node"`
		Response  map[string]any     `json:"response"`
	}
	readBotFixture(t, "chats.json", &cases)
	for _, c := range cases {
		svc, helper, _ := chatService(t, nil, &chatComputer{chats: c.Node})
		chats, err := svc.BotChats(t.Context(), helper, c.MayCreate)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal(chats)
		var got map[string]any
		if err := json.Unmarshal(raw, &got); err != nil || !reflect.DeepEqual(got, c.Response) {
			want, _ := json.Marshal(c.Response)
			t.Errorf("%s:\n%s\nwant\n%s", c.Name, raw, want)
		}
	}
}
