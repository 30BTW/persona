package curate

import (
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/people"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/speaker"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestChatActorClassReachesPersonAttributionAndCounting(t *testing.T) {
	c, _ := newCurator(t, nil, "review")
	const day = "2026-11-02"
	meta := kbsrc.Meta{ID: "example-dm", Kind: "dm", People: []string{"opaque-1"}}
	lines := parseChatDayLines(meta, []wire.KBDayMessage{
		{N: 1, Text: "09:00 我: Can you send the summary?"},
		{N: 2, Text: "09:01 Alice Chen: Here is the summary.", AuthorType: wire.KBAuthorTypeApp},
		{N: 3, Text: "09:02 Alice Chen: The summary is ready.", AuthorType: wire.KBAuthorTypeBot},
	})
	u := Unit{Entity: "chats", Meta: meta, Lines: lines}
	su := speakerUnit(&u)
	su.Members = []speaker.Person{{ID: "opaque-1", Name: "Alice Chen"}}
	u.Who = speaker.Resolve(su, speaker.Owner{}).Who
	if len(u.Lines) != 3 || u.Who[1] != entry.WhoSelf || u.Who[2] != "" || u.Who[3] != "" {
		t.Fatalf("automation should stay readable without being attributed to a person: %+v", u.Who)
	}
	cache := c.whoC()
	cache.names = map[string]string{"opaque-1": "Alice Chen"}
	list := map[string]*entry.Contact{}
	people.Observe(list, day, c.contactUnits([]Unit{u}), nil)
	if len(list) != 0 {
		t.Fatal("an owner reply in a bot or app conversation should not count as a human dealing")
	}
}
