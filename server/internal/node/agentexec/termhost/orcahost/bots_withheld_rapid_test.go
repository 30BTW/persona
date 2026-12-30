package orcahost

// Property test for whom a node tells of a bot whose Home Chat an endpoint in manager.json binds by its session, while folders
// are blocked and lifted, the bot gets another Home Chat, and the node and managers of either kind start again:
//   - the bot is never found beside its endpoint, not even for one read;
//   - a bot that nothing binds is found, at the latest once an older manager had its time;
//   - no Home Chat is named in a blocked folder but the one that is bound.

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/agents"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func TestRapidAHandBoundBotIsFoundOnce(t *testing.T) {
	const bound = proto.OrcaRef("orca-1")
	endpoints := []agents.BotRegistration{{ID: "mine", MachineID: "studio", SessionID: string(bound)}, {ID: "there", MachineID: "laptop", SessionID: "orca-2"}}
	rapid.Check(t, func(rt *rapid.T) {
		node, now := new(managerBinds), time.Unix(1000, 0)
		older, epochs, epoch := rapid.Bool().Draw(rt, "older"), rapid.Bool().Draw(rt, "with epochs"), int64(0)
		reads := time.Duration(rapid.IntRange(0, 59).Draw(rt, "phase")) * time.Second // how long until an older manager reads the chats it binds
		home, blocked, started, named := bound, rapid.Bool().Draw(rt, "blocked"), now, false
		call := func(params any) boundChats {
			raw, _ := json.Marshal(params)
			return node.asked(epoch, raw, now)
		}
		for range rapid.IntRange(1, 40).Draw(rt, "turns") {
			switch rapid.SampledFrom([]string{"", "", "", "", "", "node", "manager", "home", "rule"}).Draw(rt, "what happens") {
			case "node":
				node, started, named = new(managerBinds), now, false
			case "manager":
				if older && epoch == 0 && !named {
					break // two older ones that say no epoch are one to the node: the next has to come after the first has read its chats
				}
				older, reads, started = rapid.Bool().Draw(rt, "older"), time.Minute, now
				if named = false; epochs {
					epoch++
				}
			case "home":
				home = rapid.SampledFrom([]proto.OrcaRef{bound, "orca-2", "orca-3"}).Draw(rt, "Home Chat")
			case "rule":
				blocked = !blocked
			}
			var c boundChats
			if older {
				c = call(struct{}{})
			} else {
				c = call(proto.OrcaBotRosterRequest{Bound: agents.BoundChats(endpoints, "studio")})
			}
			found := map[proto.OrcaRef]bool{}
			for _, b := range []proto.OrcaBot{{BotID: "a", HomeSessionID: home}, {BotID: "b", HomeSessionID: "orca-b"}} {
				without := b
				if blocked {
					without.HomeSessionID = proto.OrcaHomeWithheld
				}
				told, ok := c.tell(b, without)
				if ok && blocked && told.HomeSessionID != proto.OrcaHomeWithheld && told.HomeSessionID != bound {
					rt.Fatalf("named %q of a blocked folder", told.HomeSessionID)
				}
				found[b.BotID] = ok && agents.BoundByHand(endpoints, "studio", told) == ""
			}
			at := fmt.Sprintf("older %t, epoch %d, blocked %t, Home Chat %s, %s after a start", older, epoch, blocked, home, now.Sub(started))
			if home == bound && found["a"] {
				rt.Fatalf("listed twice: %s", at)
			}
			if settled := !older || !blocked || now.Sub(started) >= olderManagerNames; settled && (!found["b"] || home != bound && !found["a"]) {
				rt.Fatalf("not listed: %s", at)
			}
			for now, reads = now.Add(30*time.Second), reads-30*time.Second; older && reads <= 0; reads += time.Minute {
				call(agents.BotHistoryRequest{SessionID: string(bound), Limit: 1})
				named = true
			}
		}
	})
}

// An older manager that comes after one that says what it binds, as when a version is taken back, is a manager that starts: what
// an older one named before, and the time it had, are not its own.
func TestAnOlderManagerAfterACurrentOne(t *testing.T) {
	node, now := new(managerBinds), time.Unix(1000, 0)
	ask := func(params string) boundChats { return node.asked(0, json.RawMessage(params), now) }
	ask(`{"session_id":"orca-1"}`)
	if c := ask(`{}`); c.said || c.late || len(c.chats) != 1 {
		t.Fatalf("an older one that has just started: %+v", c)
	}
	now = now.Add(olderManagerNames)
	if c := ask(`{}`); !c.late || len(c.chats) != 1 {
		t.Fatalf("once it had its time: %+v", c)
	}
	if c := ask(`{"bound":["orca-2"]}`); !c.said || len(c.chats) != 1 || c.chats[0] != "orca-2" {
		t.Fatalf("one that says them: %+v", c)
	}
	if c := ask(`{}`); c.said || c.late || len(c.chats) != 0 {
		t.Errorf("the older one after it: %+v", c)
	}
}
