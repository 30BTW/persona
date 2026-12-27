package transcript

import (
	"encoding/json"
	"os"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/timelinewire"
)

// TestFoldBackgroundSharedCases reads the cases the web client reads too (web/src/lib/background-fold-cases.test.ts):
// the hub and a client that classifies a raw round must agree on which rounds stay on the timeline (#45094).
func TestFoldBackgroundSharedCases(t *testing.T) {
	raw, err := os.ReadFile("../../../spec/fixtures/background-fold/cases.json")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Cases []struct {
			Name   string                          `json:"name"`
			Folds  bool                            `json:"folds"`
			Lock   timelinewire.TimelineLockReason `json:"lock"`
			Marked string                          `json:"marked"`
			Items  []proto.Item                    `json:"items"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Cases) == 0 {
		t.Fatal("no shared cases")
	}
	every := map[timelinewire.TimelineEntryClass]bool{}
	for _, class := range timelinewire.TimelineEntryClasses {
		every[class] = true
	}
	folded := func(items []proto.Item) bool { return len(items) == 1 && items[0].Kind == proto.KindFold }
	for _, tc := range doc.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			if got := folded(FoldBackground(tc.Items, BackgroundFoldOptions{})); got != tc.Folds {
				t.Errorf("default fold = %v, want %v", got, tc.Folds)
			}
			if got := folded(FoldBackgroundSelected(tc.Items, BackgroundFoldOptions{}, every)); got != tc.Folds {
				t.Errorf("fold with every class selected = %v, want %v", got, tc.Folds)
			}
			// Pushes, cached pages and older apps have no timeline_entries: a failure carries the mark they obey.
			marked := ""
			for _, it := range MarkFormalReplies(tc.Items, true) {
				if it.SupervisionUser {
					marked = it.ID
				}
			}
			if marked != tc.Marked {
				t.Errorf("marked %q for the owner, want %q", marked, tc.Marked)
			}
			if tc.Lock == "" {
				return
			}
			// The owner's next message settles the round: until then its lock may be that it still runs.
			settled := append(slices.Clone(tc.Items), proto.Item{ID: "u99#0", Seq: 99, TS: tc.Items[0].TS, Role: "user", Kind: proto.KindText, Text: "Next question"})
			entries := TimelineEntries(settled, NewBackgroundFoldOptions(nil, TailRoundLive(settled)))
			if len(entries) == 0 || entries[0].Anchor.Seq != int64(tc.Items[0].Seq) || entries[0].LockReason != tc.Lock {
				t.Errorf("timeline entries = %+v, want the round locked by %q", entries, tc.Lock)
			}
		})
	}
}
