package sessioncache

import (
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// What is kept of a bot's chat goes when its computer lists it no more. Any other chat's pages stay, for a computer that is away.
func TestBotChatsGone(t *testing.T) {
	bot := func(id string) proto.Session {
		return proto.Session{SessionID: id, Hierarchy: &proto.SessionHierarchy{Bot: &proto.BotRef{ID: "b1"}}}
	}
	plain := func(id string) proto.Session { return proto.Session{SessionID: id} }
	before := []proto.Session{bot("home"), plain("chat"), bot("side")}
	for _, c := range []struct {
		what string
		now  []proto.Session
		want []string
	}{
		{"the same", before, nil}, {"one less", []proto.Session{bot("side"), plain("chat")}, []string{"home"}}, {"none", nil, []string{"home", "side"}},
		{"a row that is no longer the bot's", []proto.Session{plain("home"), bot("side")}, nil},
	} {
		if got := BotChatsGone(before, c.now); !slices.Equal(got, c.want) {
			t.Errorf("%s: %v, want %v", c.what, got, c.want)
		}
	}
}

// A computer that refuses to read a blocked bot's chat has answered: no kept page stands in for it.
func TestABlockedBotIsNoComputerThatIsAway(t *testing.T) {
	if NodeUnavailable(proto.BotBlockedRefusal("no")) || !NodeUnavailable(&rpc.Error{Code: "timeout"}) {
		t.Error("a refusal is taken for a computer that is away")
	}
}

// The row of a deleted conversation stands in for its own, and is there where the computer lists none.
func TestOverlayDeleted(t *testing.T) {
	list := []proto.Session{{SessionID: "a", Title: "A"}, {SessionID: "b", Title: "B"}}
	got := OverlayDeleted(list, map[string]proto.Session{"b": {SessionID: "b", Title: "gone"}, "d": {SessionID: "d"}, "c": {SessionID: "c"}})
	var ids string
	for _, s := range got {
		ids += s.SessionID
	}
	if ids != "abcd" || got[1].Title != "gone" || list[1].Title != "B" {
		t.Errorf("%s %+v, from %+v", ids, got, list)
	}
}
