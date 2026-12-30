//go:build !assistant_shard || assistant_inbox

package assistant

import (
	"encoding/json"
	"fmt"
	"runtime"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/connector"
)

// A collection looks each thing's thread up in an index of the inbox, not by going over the whole inbox for each:
// a Feishu collection of a few hundred chats against a week's inbox made a thread name of every item for every chat.
func TestApplyMigratedCost(t *testing.T) {
	now := time.Now()
	b := benchInbox(2000, now)
	var chats []connector.InboxThing
	for i := range 300 {
		block, _ := json.Marshal(InboxLark{AccountID: 2, FeedID: fmt.Sprintf("feed%d", i)})
		chats = append(chats, connector.InboxThing{Thread: fmt.Sprintf("chat:2:feed%d", i), Last: "m1", At: now,
			Extra: &connector.ThingExtra{Lark: block}})
	}
	b.bare().ApplyMigrated("lark", chats, now) // warm
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	b.bare().ApplyMigrated("lark", chats, now)
	runtime.ReadMemStats(&after)
	// A name for each item once, and each chat's own work (its blocks compared): linear, not items × chats.
	items, most := len(b.look().Items()), uint64(4*len(b.look().Items())+100*len(chats))
	if allocs := after.Mallocs - before.Mallocs; allocs > most {
		t.Fatalf("a collection of %d chats against %d items allocates %d times, want at most %d", len(chats), items, allocs, most)
	}
}
