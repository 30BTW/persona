package record

import "testing"

// The messages counted use the item's Count as the watermark: every message of an item linked just now, those after
// the last count for one counted before, and only the newest received entry when nothing was counted in this run.
func TestReceivedSince(t *testing.T) {
	it := &InboxItem{Count: 6, Chain: []InboxChainEntry{{ID: "c1", Kind: ChainReceived, Count: 2}, {ID: "c2", Kind: ChainTriaged},
		{ID: "c3", Kind: ChainReceived, Count: 3}, {ID: "c4", Kind: ChainReceived}}}
	for _, c := range []struct {
		name          string
		since         int
		linked        bool
		wantN, wantAt int
	}{
		{"linked now", 0, true, 6, 6},
		{"unknown", 0, false, 1, 6},
		{"after count 2", 2, false, 4, 6},
		{"after count 6", 6, false, 1, 6},
	} {
		if n, at := it.ReceivedSince(c.since, c.linked); n != c.wantN || at != c.wantAt {
			t.Errorf("%s: %d, %d; want %d, %d", c.name, n, at, c.wantN, c.wantAt)
		}
	}
}
