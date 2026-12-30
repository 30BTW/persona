package historyadapt

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
)

func TestHistoryAnchorsCacheEntryLimitEvictsLRUAndReloadsByIndex(t *testing.T) {
	data := t.TempDir()
	since := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	until := time.Date(2026, 12, 31, 23, 59, 59, 0, time.UTC)
	at := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

	seed := &historyAnchorsCache{
		Source: testSource,
		Since:  since,
		Done:   true,
		Years: []historyAnchorYear{{
			Year: 2026, Since: since, Until: until, Done: true,
			Periods: []historyAnchorPeriod{{Since: since, Until: until, Done: true, Hits: 12}},
		}},
	}
	// Seed 4 chats × 3 anchors = 12 anchors total.
	for chatIdx := range 4 {
		chatID := fmt.Sprintf("chat-%d", chatIdx)
		for pos := range 3 {
			p := strconv.Itoa(pos + 1)
			msg := history.SourceMessage{
				ID:       fmt.Sprintf("%s-%s", chatID, p),
				Position: p,
				At:       at.Add(time.Duration(chatIdx*10+pos) * time.Minute),
				Mine:     true,
				Text:     fmt.Sprintf("synthetic-message-%s-%s", chatID, p),
			}
			seed.Anchors = append(seed.Anchors, history.HistoryAnchor{
				Chat:     chatID,
				Source:   "archive-a",
				Position: p,
				At:       msg.At,
				Mine:     true,
				Message:  &msg,
			})
		}
	}
	saveAnchorJournalTestCache(t, data, seed, 0)

	// Load with a tight entry budget (6 entries = at most 2 chats resident out of 4).
	// After streaming chat-0..chat-3, chat-2 (older) and chat-3 (newest) are resident.
	c, err := loadHistoryAnchorsWithLimits(data, testSource, 6, 1<<20)
	if err != nil {
		t.Fatalf("load with limits: %v", err)
	}
	if !c.evicted || !c.diskIndexValid {
		t.Fatalf("expected evicted cache with valid disk index: evicted=%v index=%v", c.evicted, c.diskIndexValid)
	}
	if len(c.Anchors) != 0 || c.anchorIndex != nil {
		t.Fatalf("evicted cache retained flat Anchors (%d) or anchorIndex", len(c.Anchors))
	}
	if got := c.residentAnchorCount(); got > 6 {
		t.Fatalf("resident entries = %d, want <= 6", got)
	}
	if c.lru == nil || c.lru.evictedEntries == 0 {
		t.Fatalf("expected LRU eviction metrics > 0, got %+v", c.lru)
	}

	// Genuine LRU vs FIFO check: touch chat-2 (older resident) so chat-2 becomes MRU and
	// chat-3 becomes LRU. Loading evicted chat-0 MUST evict chat-3 while keeping chat-2 hot
	// (a FIFO cache would evict chat-2 instead).
	reloadsBeforeTouch := c.reloadCount
	got2, err := c.anchorsForChat("chat-2")
	if err != nil || len(got2) != 3 || c.reloadCount != reloadsBeforeTouch {
		t.Fatalf("expected resident hit for chat-2: len=%d reloads=%d->%d err=%v", len(got2), reloadsBeforeTouch, c.reloadCount, err)
	}

	got0, err := c.anchorsForChat("chat-0")
	if err != nil {
		t.Fatalf("anchorsForChat(chat-0): %v", err)
	}
	if c.reloadCount != reloadsBeforeTouch+1 || c.fullScanReloads != 0 {
		t.Fatalf("expected 1 indexed reload and 0 full scans for chat-0: reloads=%d fullScans=%d", c.reloadCount, c.fullScanReloads)
	}
	if len(got0) != 3 || got0[0].Message == nil || got0[0].Message.Text != "synthetic-message-chat-0-1" {
		t.Fatalf("unexpected chat-0 anchors after miss reload: %+v", got0)
	}
	if got := c.residentAnchorCount(); got > 6 {
		t.Fatalf("resident entries after miss reload = %d, want <= 6", got)
	}

	// chat-2 MUST still be a zero-reload hit (proving LRU promotion worked).
	reloadsAfter0 := c.reloadCount
	if got2Again, err := c.anchorsForChat("chat-2"); err != nil || len(got2Again) != 3 || c.reloadCount != reloadsAfter0 {
		t.Fatalf("LRU failed: chat-2 should still be resident (reloads %d->%d, len=%d, err=%v)", reloadsAfter0, c.reloadCount, len(got2Again), err)
	}
	// chat-3 MUST have been evicted (miss -> 1 indexed reload, still 0 full scans).
	if got3, err := c.anchorsForChat("chat-3"); err != nil || len(got3) != 3 || c.reloadCount != reloadsAfter0+1 || c.fullScanReloads != 0 {
		t.Fatalf("LRU failed: chat-3 should have been evicted and reloaded by index (reloads %d->%d, fullScans=%d, err=%v)",
			reloadsAfter0, c.reloadCount, c.fullScanReloads, err)
	}
	if len(c.chatOrder) != 4 {
		t.Fatalf("tracked chat count = %d, want 4", len(c.chatOrder))
	}
}

func TestHistoryAnchorsCacheByteLimitEvictsLargePayloads(t *testing.T) {
	data := t.TempDir()
	since := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	until := time.Date(2026, 12, 31, 23, 59, 59, 0, time.UTC)
	at := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

	seed := &historyAnchorsCache{
		Source: testSource,
		Since:  since,
		Done:   true,
		Years: []historyAnchorYear{{
			Year: 2026, Since: since, Until: until, Done: true,
			Periods: []historyAnchorPeriod{{Since: since, Until: until, Done: true, Hits: 6}},
		}},
	}
	// 6 chats with ~2 KiB message payloads each (entry count is tiny, byte budget is tight).
	for i := range 6 {
		chatID := fmt.Sprintf("heavy-%d", i)
		msg := history.SourceMessage{
			ID:       fmt.Sprintf("m-%d", i),
			Position: "10",
			At:       at.Add(time.Duration(i) * time.Minute),
			Mine:     true,
			Text:     strings.Repeat("a", 2048),
		}
		seed.Anchors = append(seed.Anchors, history.HistoryAnchor{
			Chat:     chatID,
			Position: "10",
			At:       msg.At,
			Mine:     true,
			Message:  &msg,
		})
	}
	saveAnchorJournalTestCache(t, data, seed, 0)

	const byteBudget int64 = 5500 // fits ~2 heavy chats, well below entry cap 100
	c, err := loadHistoryAnchorsWithLimits(data, testSource, 100, byteBudget)
	if err != nil {
		t.Fatalf("load with byte budget: %v", err)
	}
	if !c.evicted {
		t.Fatal("expected byte-budget eviction even when entry count < maxEntries")
	}
	if got := c.residentAnchorBytes(); got > byteBudget {
		t.Fatalf("resident bytes = %d, want <= %d", got, byteBudget)
	}

	got, err := c.anchorsForChat("heavy-0")
	if err != nil {
		t.Fatalf("anchorsForChat(heavy-0): %v", err)
	}
	if len(got) != 1 || got[0].Message == nil || len(got[0].Message.Text) != 2048 || c.fullScanReloads != 0 {
		t.Fatalf("reloaded heavy-0 payload mismatch: %+v fullScans=%d", got, c.fullScanReloads)
	}
	if b := c.residentAnchorBytes(); b > byteBudget {
		t.Fatalf("resident bytes after reload = %d, want <= %d", b, byteBudget)
	}
}

func TestHistoryAnchorsCacheEvictedStreamingCompactionAndErrorSafety(t *testing.T) {
	data := t.TempDir()
	since := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	until := time.Date(2026, 12, 31, 23, 59, 59, 0, time.UTC)
	at := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

	seed := &historyAnchorsCache{
		Source: testSource,
		Since:  since,
		Years: []historyAnchorYear{{
			Year: 2026, Since: since, Until: until,
			Periods: []historyAnchorPeriod{{Since: since, Until: until}},
		}},
	}
	for i := range 5 {
		msg := history.SourceMessage{
			ID:       fmt.Sprintf("msg-%d", i),
			Position: "1",
			At:       at.Add(time.Duration(i) * time.Minute),
			Mine:     true,
			Text:     fmt.Sprintf("payload-%d", i),
		}
		seed.Anchors = append(seed.Anchors, history.HistoryAnchor{
			Chat:     fmt.Sprintf("c-%d", i),
			Position: "1",
			At:       msg.At,
			Mine:     true,
			Message:  &msg,
		})
	}
	saveAnchorJournalTestCache(t, data, seed, 0)

	// Load with entry cap 2 so c-0..c-2 are evicted on load.
	c, err := loadHistoryAnchorsWithLimits(data, testSource, 2, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if !c.evicted || c.residentAnchorCount() > 2 {
		t.Fatalf("expected evicted cache bounded to <=2, evicted=%v count=%d", c.evicted, c.residentAnchorCount())
	}

	// Add an upgrade to evicted chat c-0 (adding Mention: true) and a brand-new position "2".
	if add, up := c.addAnchor(history.HistoryAnchor{Chat: "c-0", Position: "1", At: at, Mention: true}); add || !up {
		t.Fatalf("upgrade evicted c-0/1 = (add=%v, up=%v), want (false, true)", add, up)
	}
	if add, up := c.addAnchor(history.HistoryAnchor{Chat: "c-0", Position: "2", At: at.Add(time.Hour), Mine: true}); !add || up {
		t.Fatalf("add evicted c-0/2 = (add=%v, up=%v), want (true, false)", add, up)
	}

	// Before saving, anchorsForChat(c-0) must see disk + uncommitted pending merges.
	preSave, err := c.anchorsForChat("c-0")
	if err != nil {
		t.Fatalf("pre-save anchorsForChat(c-0): %v", err)
	}
	if len(preSave) != 2 || !preSave[0].Mine || !preSave[0].Mention || preSave[0].Message == nil || preSave[0].Message.Text != "payload-0" || preSave[1].Position != "2" {
		t.Fatalf("pre-save merge for evicted chat failed: %+v", preSave)
	}

	// Force streaming compaction while evicted; evicted chats c-1..c-4 and their Message bodies
	// must all survive on disk and the fresh disk offset index must remain valid.
	c.needsCompact = true
	saveAnchorJournalTestCache(t, data, c, 1)
	if c.residentAnchorCount() > 2 || !c.diskIndexValid {
		t.Fatalf("post-compaction state: resident=%d indexValid=%v", c.residentAnchorCount(), c.diskIndexValid)
	}

	// Reloading an evicted chat immediately after streaming compaction must use the rebuilt index (0 full scans).
	got4, err := c.anchorsForChat("c-4")
	if err != nil || len(got4) != 1 || got4[0].Message == nil || got4[0].Message.Text != "payload-4" || c.fullScanReloads != 0 {
		t.Fatalf("post-compaction indexed reload c-4 failed: got=%+v fullScans=%d err=%v", got4, c.fullScanReloads, err)
	}

	// Recount year hits while evicted must match exact deduplicated total (6 unique anchors).
	rescanJournal(t, data, c)
	if c.Years[0].Hits != 6 {
		t.Fatalf("recountYearHits while evicted = %d, want 6", c.Years[0].Hits)
	}

	// Reload with unbounded defaults and confirm zero anchors or payloads were lost.
	full, err := loadHistoryAnchors(data, testSource)
	if err != nil {
		t.Fatal(err)
	}
	if len(full.Anchors) != 6 {
		t.Fatalf("reloaded total anchors after evicted compaction = %d, want 6", len(full.Anchors))
	}
	var c0Pos1 *history.HistoryAnchor
	for i := range full.Anchors {
		if full.Anchors[i].Chat == "c-0" && full.Anchors[i].Position == "1" {
			c0Pos1 = &full.Anchors[i]
		}
	}
	if c0Pos1 == nil || !c0Pos1.Mine || !c0Pos1.Mention || c0Pos1.Message == nil || c0Pos1.Message.Text != "payload-0" {
		t.Fatalf("upgraded evicted anchor lost across streaming compaction: %+v", c0Pos1)
	}

	// Corrupt backing file on disk: recountYearHits must return an error and MUST NOT zero Hits.
	if err := os.WriteFile(historyAnchorsPath(data, testSource), []byte("{corrupt"), 0o600); err != nil {
		t.Fatal(err)
	}
	err = searchJournal(t, data, c.Years[0], c, func(history.HistoryAnchorsQuery) (history.HistoryAnchors, error) {
		t.Fatal("read after corruption")
		return history.HistoryAnchors{}, nil
	}, func(*historyAnchorsCache, engineOp) bool { return false })
	if err == nil {
		t.Fatal("accepted corrupt index")
	}
	if c.Years[0].Hits != 6 || c.Years[0].Periods[0].Hits != 6 {
		t.Fatalf("recountYearHits clobbered Hits on read error: year=%d period=%d, want 6", c.Years[0].Hits, c.Years[0].Periods[0].Hits)
	}
}

func TestHistoryAnchorsOversizedSingleChatActivePinAndRelease(t *testing.T) {
	data := t.TempDir()
	since := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	until := time.Date(2026, 12, 31, 23, 59, 59, 0, time.UTC)
	at := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

	seed := &historyAnchorsCache{
		Source: testSource,
		Since:  since,
		Done:   true,
		Years: []historyAnchorYear{{
			Year: 2026, Since: since, Until: until, Done: true,
			Periods: []historyAnchorPeriod{{Since: since, Until: until, Done: true, Hits: 11}},
		}},
	}
	for i := range 10 {
		seed.Anchors = append(seed.Anchors, history.HistoryAnchor{
			Chat:     "mega-chat",
			Position: strconv.Itoa(i + 1),
			At:       at.Add(time.Duration(i) * time.Minute),
			Mine:     true,
		})
	}
	seed.Anchors = append(seed.Anchors, history.HistoryAnchor{
		Chat:     "small-chat",
		Position: "1",
		At:       at.Add(time.Hour),
		Mine:     true,
	})
	saveAnchorJournalTestCache(t, data, seed, 0)

	// Budget of 4 entries is smaller than mega-chat alone (10 entries).
	c, err := loadHistoryAnchorsWithLimits(data, testSource, 4, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if !c.evicted || c.residentAnchorCount() > 4 {
		t.Fatalf("oversized chat pinned LRU: evicted=%v resident=%d", c.evicted, c.residentAnchorCount())
	}

	// Repeated lookups of mega-chat within one active turn must only reload ONCE (not per page)
	// and never overflow the long-lived LRU budget.
	for step := range 5 {
		got, err := c.anchorsForChat("mega-chat")
		if err != nil {
			t.Fatalf("step %d anchorsForChat(mega-chat): %v", step, err)
		}
		if len(got) != 10 {
			t.Fatalf("step %d returned %d anchors, want 10", step, len(got))
		}
	}
	if c.reloadCount != 1 || c.fullScanReloads != 0 {
		t.Fatalf("oversized chat re-read disk on repeated turn lookups: reloads=%d fullScans=%d, want 1 and 0",
			c.reloadCount, c.fullScanReloads)
	}
	if c.residentAnchorCount() > 4 {
		t.Fatalf("oversized chat overflowed LRU budget: resident=%d", c.residentAnchorCount())
	}

	// Releasing the active turn drops the transient oversized slot immediately.
	c.releaseActiveChat()
	if c.activeOversized != nil {
		t.Fatal("releaseActiveChat did not drop activeOversized slot")
	}

	// Loading another chat also clears any previously pinned oversized slot.
	if _, err := c.anchorsForChat("mega-chat"); err != nil {
		t.Fatal(err)
	}
	if c.activeOversized == nil {
		t.Fatal("expected mega-chat in activeOversized after miss")
	}
	if _, err := c.anchorsForChat("small-chat"); err != nil {
		t.Fatal(err)
	}
	if c.activeOversized != nil {
		t.Fatal("LRU hit for another chat kept the old oversized slot pinned")
	}
	// Accessing an evicted chat clears it too.
	c.releaseActiveChat()
	if c.activeOversized != nil {
		t.Fatal("expected activeOversized cleared")
	}
}

// This fixture has a single period. Verify the distinct keys visible to
// the plugin, including upgrades replayed out of an evicted bucket.
