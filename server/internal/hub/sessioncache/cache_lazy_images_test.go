package sessioncache

import (
	"net/url"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func TestStoreLatestFullImagesNotPoisonedByOlderLazyPlaceholders(t *testing.T) {
	var c Cache
	k := keyOf("m", "s")
	s := Session{listed: true, rev: 1}
	lazyImg := proto.Item{ID: "img#2", Seq: 2, Role: "user", Kind: proto.KindImage, Image: &proto.Image{Mime: "image/png", Lazy: true}}
	fullImg := proto.Item{ID: "img#8", Seq: 8, Role: "user", Kind: proto.KindImage, Image: &proto.Image{Mime: "image/png", Data: "aGVsbG8="}}

	// First, a lazy client caches turns 1..3 (seq 1..9) containing an older lazy image placeholder at seq 2.
	c.Store(k, s, Query{turns: 3, lazyImages: true}, latestPage("h", false,
		userItem(1, "u1"), lazyImg, assistantItem(3, "a1"),
		userItem(4, "u2"), assistantItem(5, "a2"),
		userItem(7, "u3"), proto.Item{ID: "img#8", Seq: 8, Role: "user", Kind: proto.KindImage, Image: &proto.Image{Mime: "image/png", Lazy: true}}, assistantItem(9, "a3"),
	))
	if _, ans := c.Answer(k, s, Query{turns: 1}, false); ans != AnswerImages {
		t.Fatalf("expected AnswerImages before full read, got %s", ans)
	}

	// Next, a non-lazy client fetches the latest turn (seq 7..9, hasMore=true) with complete image bytes.
	c.Store(k, s, Query{turns: 1}, latestPage("h", true, userItem(7, "u3"), fullImg, assistantItem(9, "a3")))

	// Subsequent non-lazy and lazy reads for the latest turn must both hit the cache (not AnswerImages).
	got, ans := c.Answer(k, s, Query{turns: 1}, false)
	if ans != AnswerHit || len(got.Items()) != 3 || got.Items()[1].Image == nil || got.Items()[1].Image.Data != "aGVsbG8=" {
		t.Fatalf("non-lazy Answer after full store = (%s, %+v), want AnswerHit with full image", ans, got.Items())
	}
	if _, ans := c.Answer(k, s, Query{turns: 1, lazyImages: true}, false); ans != AnswerHit {
		t.Fatalf("lazy Answer after full store = %s, want AnswerHit", ans)
	}
	if _, ok := c.Stale(k, s, Query{turns: 1}); !ok {
		t.Fatal("offline Stale non-lazy read failed after full store")
	}
}

func TestStoreLatestOlderLazyReadDoesNotPoisonNewerFullCache(t *testing.T) {
	var c Cache
	k := keyOf("m", "s")
	s := Session{listed: true, rev: 2}
	fullImg := proto.Item{ID: "img#2", Seq: 2, Role: "user", Kind: proto.KindImage, Image: &proto.Image{Mime: "image/png", Data: "ZnVsbA=="}}
	lazyImg := proto.Item{ID: "img#2", Seq: 2, Role: "user", Kind: proto.KindImage, Image: &proto.Image{Mime: "image/png", Lazy: true}}

	// Cache holds full images through seq 5.
	c.Store(k, s, Query{turns: 2}, latestPage("h", false,
		userItem(1, "u1"), fullImg, assistantItem(3, "a1"),
		userItem(4, "u2"), assistantItem(5, "a2"),
	))

	// An older in-flight lazy read covering seq 1..3 completes after the cache already advanced to seq 5.
	c.Store(k, s, Query{turns: 1, lazyImages: true}, latestPage("h", false,
		userItem(1, "u1"), lazyImg, assistantItem(3, "a1"),
	))

	// The newer full-image entry must remain unpoisoned and preserve the full image bytes.
	got, ans := c.Answer(k, s, Query{turns: 2}, false)
	if ans != AnswerHit || len(got.Items()) != 5 || got.Items()[1].Image == nil || got.Items()[1].Image.Data != "ZnVsbA==" || got.Items()[1].Image.Lazy {
		t.Fatalf("newer full cache poisoned by older lazy read: ans=%s items=%+v", ans, got.Items())
	}
}

func TestQueryFromOverflowDoesNotProduceNegativeValues(t *testing.T) {
	overflow := "9223372036854775808" // MaxInt64 + 1
	q := QueryFrom(url.Values{
		"after_seq":   {overflow},
		"before_seq":  {overflow},
		"turns":       {overflow},
		"limit":       {overflow},
		"through_seq": {overflow},
	})
	if q.afterSeq != 0 || q.beforeSeq != 0 || q.turns != 0 || q.limit != 0 || q.foldRange {
		t.Fatalf("overflow query wrapped to non-zero/negative: %+v", q)
	}
	params := map[string]any{}
	ApplyItemsRPCParams(params, url.Values{"after_seq": {overflow}})
	if got, ok := params["after_seq"].(int); !ok || got != 0 {
		t.Fatalf("ApplyItemsRPCParams overflow after_seq = %#v, want 0", params["after_seq"])
	}
}

func TestRapidLazyImageNoPoisoningAndAtoiNonNegative(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		var c Cache
		k := keyOf("m", "s")
		s := Session{listed: true, rev: 1}

		olderTurns := rapid.IntRange(1, 3).Draw(rt, "olderTurns")
		recentTurns := rapid.IntRange(1, 2).Draw(rt, "recentTurns")
		totalTurns := olderTurns + recentTurns
		lazyAll := make([]proto.Item, 0, totalTurns*3)
		for turn := 0; turn < totalTurns; turn++ {
			base := turn*3 + 1
			lazyAll = append(lazyAll, userItem(base, "u"))
			if turn == 0 || turn == olderTurns {
				lazyAll = append(lazyAll, proto.Item{
					ID: "img#" + strings.Repeat("x", turn+1), Seq: base + 1, Role: "user", Kind: proto.KindImage,
					Image: &proto.Image{Mime: "image/png", Lazy: true},
				})
			}
			lazyAll = append(lazyAll, assistantItem(base+2, "a"))
		}

		// Seed cache with lazy wide window containing an older lazy image.
		c.Store(k, s, Query{turns: totalTurns, lazyImages: true}, latestPage("h", false, lazyAll...))

		// Store a narrower full-image latest window covering only the recent turns.
		recentMinSeq := olderTurns*3 + 1
		fullRecent := make([]proto.Item, 0, recentTurns*3)
		for _, it := range lazyAll {
			if it.Seq < recentMinSeq {
				continue
			}
			if it.Image != nil {
				it.Image = &proto.Image{Mime: "image/png", Data: "b2s="}
			}
			fullRecent = append(fullRecent, it)
		}
		c.Store(k, s, Query{turns: recentTurns}, latestPage("h", true, fullRecent...))

		// The non-lazy latest query for recentTurns must now be an AnswerHit with complete images.
		got, ans := c.Answer(k, s, Query{turns: recentTurns}, false)
		if ans != AnswerHit {
			rt.Fatalf("non-lazy Answer after full recent store = %s, want AnswerHit (olderTurns=%d recentTurns=%d)", ans, olderTurns, recentTurns)
		}
		if !imagesComplete(got.Items()) {
			rt.Fatalf("served non-lazy page had incomplete images: %+v", got.Items())
		}

		// atoi must never wrap large digit strings into negative values.
		digits := rapid.StringMatching(`[0-9]{1,32}`).Draw(rt, "digits")
		v := atoi(digits)
		if v < 0 {
			rt.Fatalf("atoi(%q) = %d, want >= 0", digits, v)
		}
		if len(strings.TrimLeft(digits, "0")) > 19 && v != 0 {
			rt.Fatalf("atoi(%q) overflowed to %d, want 0", digits, v)
		}
	})
}
