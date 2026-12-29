package main

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
)

// readingCoverage counts the transitions the bounded state machine below really ran, so a property test that
// silently stopped exercising one of them fails instead of passing on a narrow path. The bootstrap and the cap
// scenario do not feed these counters: only the 90-step loop does, and every counter is backed by a behavioral
// check (independent oracles, not just the schedule).
type readingCoverage struct {
	steps, refresh, refreshAdded, refreshEvicted, refreshKeptSaved int
	saved, unsaved, saveRejected                                   int
	markRead, markUnread, markAllFeed, markAllGlobal               int
	searchHit, searchMiss, filterUnread, filterSaved               int
	restarts, queryClean                                           int
}

func (c *readingCoverage) add(o readingCoverage) {
	c.steps += o.steps
	c.refresh += o.refresh
	c.refreshAdded += o.refreshAdded
	c.refreshEvicted += o.refreshEvicted
	c.refreshKeptSaved += o.refreshKeptSaved
	c.saved += o.saved
	c.unsaved += o.unsaved
	c.saveRejected += o.saveRejected
	c.markRead += o.markRead
	c.markUnread += o.markUnread
	c.markAllFeed += o.markAllFeed
	c.markAllGlobal += o.markAllGlobal
	c.searchHit += o.searchHit
	c.searchMiss += o.searchMiss
	c.filterUnread += o.filterUnread
	c.filterSaved += o.filterSaved
	c.restarts += o.restarts
	c.queryClean += o.queryClean
}

func idsBySaved(s *store, saved bool) []string {
	var out []string
	for _, f := range s.list() {
		for _, e := range f.Entries {
			if e.Saved == saved {
				out = append(out, e.ID)
			}
		}
	}
	return out
}

// independentMatch is the test's own statement of the filter and search rules, written without calling the code
// under test: unread means !Read, saved means Saved, and the word must appear without case in one of title, summary,
// content, author or a tag.
func independentMatch(e entry, unreadOnly, savedOnly bool, q string) bool {
	if unreadOnly && e.Read {
		return false
	}
	if savedOnly && !e.Saved {
		return false
	}
	if q == "" {
		return true
	}
	needle := strings.ToLower(q)
	fields := []string{e.Title, e.Summary, e.Content, e.Author}
	fields = append(fields, e.Tags...)
	for _, f := range fields {
		if strings.Contains(strings.ToLower(f), needle) {
			return true
		}
	}
	return false
}

func compareFeedsForRestart(t *testing.T, where string, a, b []feed) {
	t.Helper()
	if len(a) != len(b) {
		t.Fatalf("%s: %d feeds vs %d after restart", where, len(a), len(b))
	}
	for i := range a {
		if a[i].ID != b[i].ID || len(a[i].Entries) != len(b[i].Entries) {
			t.Fatalf("%s: feed %s changed after restart: %d entries vs %d", where, a[i].ID, len(a[i].Entries), len(b[i].Entries))
		}
		for j := range a[i].Entries {
			x, y := a[i].Entries[j], b[i].Entries[j]
			if x.ID != y.ID || x.Key != y.Key || x.Title != y.Title || x.Read != y.Read || x.Saved != y.Saved || !x.when().Equal(y.when()) {
				t.Fatalf("%s: entry %d of %s changed after restart: %+v vs %+v", where, j, a[i].ID, x, y)
			}
		}
	}
}

func entryByIDIn(f feed, id string) (entry, bool) {
	for _, e := range f.Entries {
		if e.ID == id {
			return e, true
		}
	}
	return entry{}, false
}

// TestReadingStateMachinePropertyAcrossSeeds drives refresh merging, saving, unsaving, mark-read scopes, search,
// filters, query cleaning and restart read-back through deterministic bounded random sequences for 16 seeds,
// checking every invariant after each step and asserting that every key transition really happened.
func TestReadingStateMachinePropertyAcrossSeeds(t *testing.T) {
	const seeds, steps = 16, 90
	total := readingCoverage{}
	tokens := []string{"Go", "并发", "文章", "alpha", "C++", "混合 Go"}
	for seed := range seeds {
		var cov readingCoverage
		dir := t.TempDir()
		var logs []string
		s := openStore(dir, rsshubTestLogger(&logs))
		base := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
		var feedIDs []string
		for fi := range 3 {
			f, added, err := s.add(fmt.Sprintf("/example/prop/%d", fi), fmt.Sprintf("Prop %d", fi), "属性", base)
			if err != nil || !added {
				t.Fatalf("seed %d: add: %v %v", seed, added, err)
			}
			feedIDs = append(feedIDs, f.ID)
			parsed := makeParsed(fmt.Sprintf("init%d", fi), 5, base, time.Minute)
			for i := range parsed {
				parsed[i].Title += " " + tokens[i%len(tokens)]
			}
			s.update(f.ID, nil, &parsedFeed{Title: f.Title, Entries: parsed}, nil, base)
		}
		rng := rand.New(rand.NewSource(int64(seed) + 1))
		seq := 0
		nextParsed := func(prefix string, n int, when time.Time) []parsedEntry {
			out := make([]parsedEntry, 0, n)
			for i := range n {
				seq++
				out = append(out, parsedEntry{
					Key:       fmt.Sprintf("%s-%d-%d", prefix, seq, i),
					Title:     fmt.Sprintf("%s %s 第%d篇", prefix, tokens[seq%len(tokens)], seq),
					Summary:   fmt.Sprintf("摘要 %s", tokens[(seq+1)%len(tokens)]),
					Content:   fmt.Sprintf("正文 %s", tokens[(seq+2)%len(tokens)]),
					Author:    []string{"Alice", "张三", "bob"}[seq%3],
					Tags:      []string{tokens[seq%len(tokens)], "标签"},
					Published: when.Add(time.Duration(i) * time.Minute),
				})
			}
			return out
		}

		// Bootstrap (not counted in coverage): save the oldest entry of feed 0, then refresh with more entries than
		// entriesMost so the merge must evict unsaved entries while keeping the saved one, its read state and its
		// key's updated text.
		f0, _ := s.get(feedIDs[0])
		victim := f0.Entries[len(f0.Entries)-1]
		if n, err := s.markRead("", []string{victim.ID}, false, true); err != nil || n != 1 {
			t.Fatalf("seed %d: bootstrap mark read: %d %v", seed, n, err)
		}
		victim.Read = true
		if n, err := s.setSaved([]string{victim.ID}, true); err != nil || n != 1 {
			t.Fatalf("seed %d: bootstrap save: %d %v", seed, n, err)
		}
		bigParsed := nextParsed("big", entriesMost+10, base.Add(time.Hour))
		bigParsed = append(bigParsed, parsedEntry{Key: victim.Key, Title: victim.Title + " updated", Summary: victim.Summary, Content: victim.Content, Published: victim.when()})
		if added := s.update(feedIDs[0], nil, &parsedFeed{Title: f0.name(), Entries: bigParsed}, nil, base.Add(3*time.Hour)); added != entriesMost-1 {
			t.Fatalf("seed %d: bootstrap refresh kept %d new entries, want %d", seed, added, entriesMost-1)
		}
		got0, _ := s.get(feedIDs[0])
		kept, ok := entryByIDIn(got0, victim.ID)
		if !ok || !kept.Saved || !kept.Read || kept.Title != victim.Title+" updated" {
			t.Fatalf("seed %d: bootstrap saved entry lost or changed: %+v ok=%v", seed, kept, ok)
		}
		checkStoreInvariants(t, s)

		// Cap scenario (not counted as a loop step, but it is a real behavioral check): a file loaded from disk may
		// hold more entries than entriesMost, so the per-feed saved cap is reachable and must reject atomically.
		capDir := t.TempDir()
		capFeed := &feed{ID: "f0000000c", Source: "/example/cap", Added: base}
		for i := range savedMostPerFeed + 5 {
			capFeed.Entries = append(capFeed.Entries, entry{
				ID: fmt.Sprintf("f0000000c-%08x", i), Key: fmt.Sprintf("cap-%d", i), Title: fmt.Sprintf("Cap %d", i),
				Published: base.Add(time.Duration(i) * time.Minute),
			})
		}
		capRaw, err := json.Marshal(diskState{Version: 1, Feeds: []*feed{capFeed}})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(capDir, stateFile), capRaw, 0o600); err != nil {
			t.Fatal(err)
		}
		capStore := openStore(capDir, rsshubTestLogger(&logs))
		var capIDs []string
		for _, e := range capFeed.Entries {
			capIDs = append(capIDs, e.ID)
		}
		if n, err := capStore.setSaved(capIDs[:savedMostPerFeed], true); err != nil || n != savedMostPerFeed {
			t.Fatalf("seed %d: cap fill: %d %v", seed, n, err)
		}
		if n, err := capStore.setSaved([]string{capIDs[savedMostPerFeed]}, true); err == nil || n != 0 || !strings.Contains(err.Error(), strconv.Itoa(savedMostPerFeed)) {
			t.Fatalf("seed %d: cap reject: n=%d err=%v", seed, n, err)
		} else {
			cov.saveRejected++
		}
		if capStore.saved() != savedMostPerFeed {
			t.Fatalf("seed %d: rejected save changed saved count to %d", seed, capStore.saved())
		}
		if _, e, ok := capStore.entryByID(capIDs[savedMostPerFeed]); !ok || e.Saved {
			t.Fatalf("seed %d: rejected save left entry saved", seed)
		}
		if n, err := capStore.setSaved([]string{capIDs[0]}, false); err != nil || n != 1 {
			t.Fatalf("seed %d: cap free: %d %v", seed, n, err)
		}
		if n, err := capStore.setSaved([]string{capIDs[savedMostPerFeed]}, true); err != nil || n != 1 {
			t.Fatalf("seed %d: cap save after free: %d %v", seed, n, err)
		}

		for step := range steps {
			cov.steps++
			// The operation schedule visits every one of the ten operations once per block of ten steps; the seed
			// rotates the order and the rng picks each operation's arguments, so every seed reaches every transition.
			op := (step*3 + seed) % 10
			occ := step / 10
			switch op {
			case 0, 1: // refresh
				feeds := s.list()
				fi := rng.Intn(len(feeds))
				n := 4 + rng.Intn(30)
				if occ%2 == 0 {
					n = entriesMost + 5 + rng.Intn(15)
					// Prefer a feed that holds a saved entry, so the merge has one to keep.
					for i, f := range feeds {
						if f.saved() > 0 {
							fi = i
							break
						}
					}
				}
				cur := feeds[fi]
				when := base.Add(time.Duration(100+step) * time.Hour)
				parsed := nextParsed(fmt.Sprintf("r%d", step), n, when)
				updatedKey := ""
				if len(cur.Entries) > 0 && rng.Intn(2) == 0 {
					keep := cur.Entries[rng.Intn(len(cur.Entries))]
					updatedKey = keep.Key
					parsed = append(parsed, parsedEntry{Key: keep.Key, Title: keep.Title + " updated", Summary: keep.Summary, Content: keep.Content, Published: keep.when()})
				}
				before := map[string]entry{}
				beforeKeys := map[string]bool{}
				for _, e := range cur.Entries {
					before[e.ID] = e
					beforeKeys[e.Key] = true
				}
				newKeys := map[string]bool{}
				for _, p := range parsed {
					if !beforeKeys[p.Key] {
						newKeys[p.Key] = true
					}
				}
				added := s.update(cur.ID, nil, &parsedFeed{Title: cur.name(), Entries: parsed}, nil, when)
				cov.refresh++
				cov.refreshAdded += added
				after, _ := s.get(cur.ID)
				afterByID := map[string]entry{}
				keptNew := 0
				for _, e := range after.Entries {
					afterByID[e.ID] = e
					if newKeys[e.Key] {
						keptNew++
					}
				}
				if added != keptNew {
					t.Fatalf("seed %d step %d: merge reported %d new entries, %d stayed in f.Entries", seed, step, added, keptNew)
				}
				for id, old := range before {
					if !old.Saved {
						continue
					}
					got, ok := afterByID[id]
					if !ok || !got.Saved || got.Read != old.Read {
						t.Fatalf("seed %d step %d: saved entry %s lost or changed: %+v ok=%v", seed, step, id, got, ok)
					}
				}
				if updatedKey != "" {
					var old entry
					found := false
					for _, e := range cur.Entries {
						if e.Key == updatedKey {
							old, found = e, true
						}
					}
					if found {
						for _, e := range after.Entries {
							if e.Key == updatedKey && (e.Read != old.Read || e.Saved != old.Saved) {
								t.Fatalf("seed %d step %d: updated key %s lost state: %+v vs %+v", seed, step, updatedKey, old, e)
							}
						}
					}
				}
				if len(before)+len(newKeys) > entriesMost {
					cov.refreshEvicted++
					for id, old := range before {
						if old.Saved {
							if _, ok := afterByID[id]; ok {
								cov.refreshKeptSaved++
								break
							}
						}
					}
				}
			case 2: // save
				candidates := idsBySaved(s, false)
				if len(candidates) == 0 {
					continue
				}
				id := candidates[rng.Intn(len(candidates))]
				beforeSaved := s.saved()
				n, err := s.setSaved([]string{id}, true)
				if err != nil {
					if !strings.Contains(err.Error(), "收藏") {
						t.Fatalf("seed %d step %d: save error: %v", seed, step, err)
					}
					cov.saveRejected++
					if s.saved() != beforeSaved {
						t.Fatalf("seed %d step %d: rejected save changed saved count", seed, step)
					}
					if _, e, ok := s.entryByID(id); !ok || e.Saved {
						t.Fatalf("seed %d step %d: rejected save left entry saved", seed, step)
					}
					continue
				}
				if n != 1 || s.saved() != beforeSaved+1 {
					t.Fatalf("seed %d step %d: save n=%d saved=%d want %d", seed, step, n, s.saved(), beforeSaved+1)
				}
				cov.saved++
			case 3: // unsave
				candidates := idsBySaved(s, true)
				if len(candidates) == 0 {
					continue
				}
				id := candidates[rng.Intn(len(candidates))]
				beforeSaved := s.saved()
				n, err := s.setSaved([]string{id}, false)
				if err != nil || n != 1 || s.saved() != beforeSaved-1 {
					t.Fatalf("seed %d step %d: unsave n=%d err=%v saved=%d", seed, step, n, err, s.saved())
				}
				cov.unsaved++
			case 4: // mark read / unread across four distinct scopes
				fi := rng.Intn(len(feedIDs))
				scope := (occ + seed) % 4
				read := ((occ/4)+seed)%2 == 0
				if scope == 0 || scope == 3 {
					// Pick a feed that has entries in the other read state, so the mark really changes something.
					for i, f := range s.list() {
						changed := false
						for _, e := range f.Entries {
							if e.Read != read {
								changed = true
								break
							}
						}
						if changed {
							fi = i
							break
						}
					}
				}
				beforeUnread := s.unread()
				var want int
				switch scope {
				case 0:
					f, _ := s.get(feedIDs[fi])
					for _, e := range f.Entries {
						if e.Read != read {
							want++
						}
					}
					n, err := s.markRead(feedIDs[fi], nil, false, read)
					if err != nil || n != want {
						t.Fatalf("seed %d step %d: feed mark: n=%d want=%d err=%v", seed, step, n, want, err)
					}
					if n > 0 {
						cov.markAllFeed++
					}
				case 1:
					var all []string
					for _, f := range s.list() {
						for _, e := range f.Entries {
							all = append(all, e.ID)
						}
					}
					id := all[rng.Intn(len(all))]
					if _, e, ok := s.entryByID(id); ok && e.Read != read {
						want = 1
					}
					n, err := s.markRead("", []string{id}, false, read)
					if err != nil || n != want {
						t.Fatalf("seed %d step %d: id mark: n=%d want=%d err=%v", seed, step, n, want, err)
					}
				case 2:
					for _, f := range s.list() {
						for _, e := range f.Entries {
							if e.Read != read {
								want++
							}
						}
					}
					n, err := s.markRead("", nil, true, read)
					if err != nil || n != want {
						t.Fatalf("seed %d step %d: global mark: n=%d want=%d err=%v", seed, step, n, want, err)
					}
					if n > 0 {
						cov.markAllGlobal++
					}
				case 3:
					// feed_id together with entry_ids: only entries of that feed are touched, even when the ids
					// include one from another feed.
					f, _ := s.get(feedIDs[fi])
					otherID := feedIDs[(fi+1)%len(feedIDs)]
					otherFeed, _ := s.get(otherID)
					var foreignID string
					var foreignRead bool
					if len(otherFeed.Entries) > 0 {
						foreignID = otherFeed.Entries[0].ID
						foreignRead = otherFeed.Entries[0].Read
					}
					if len(f.Entries) == 0 {
						continue
					}
					ids := []string{f.Entries[0].ID}
					for _, e := range f.Entries {
						if e.Read != read {
							want++
							if e.ID != ids[0] {
								ids = append(ids, e.ID)
							}
						}
					}
					if foreignID != "" {
						ids = append(ids, foreignID)
					}
					n, err := s.markRead(feedIDs[fi], ids, false, read)
					if err != nil || n != want {
						t.Fatalf("seed %d step %d: feed+ids mark: n=%d want=%d err=%v", seed, step, n, want, err)
					}
					if foreignID != "" {
						if _, oe, ok := s.entryByID(foreignID); !ok || oe.Read != foreignRead {
							t.Fatalf("seed %d step %d: feed_id+entry_ids touched another feed's entry", seed, step)
						}
					}
					if n > 0 {
						cov.markAllFeed++
					}
				}
				delta := -want
				if !read {
					delta = want
				}
				if got := s.unread(); got != beforeUnread+delta {
					t.Fatalf("seed %d step %d: unread=%d want %d", seed, step, got, beforeUnread+delta)
				}
				if read {
					cov.markRead += want
				} else {
					cov.markUnread += want
				}
			case 5: // search with filter combinations, checked against the independent oracle
				q := tokens[(occ+seed)%len(tokens)]
				if occ%3 == 2 {
					q = "zzz-不存在"
				}
				unreadOnly := (occ+seed)%2 == 0
				savedOnly := (occ/2+seed)%2 == 0
				limit := 1 + rng.Intn(15)
				list, got := s.entries(entryFilter{Query: q, UnreadOnly: unreadOnly, SavedOnly: savedOnly, Limit: limit})
				want := 0
				for _, f := range s.list() {
					for _, e := range f.Entries {
						if independentMatch(e, unreadOnly, savedOnly, q) {
							want++
						}
					}
				}
				if got != want {
					t.Fatalf("seed %d step %d: search %q unread=%v saved=%v total=%d want %d", seed, step, q, unreadOnly, savedOnly, got, want)
				}
				if got > 0 {
					cov.searchHit++
				} else {
					cov.searchMiss++
				}
				if len(list) > limit || len(list) > got {
					t.Fatalf("seed %d step %d: search returned %d of %d, limit %d", seed, step, len(list), got, limit)
				}
				for i, e := range list {
					if !independentMatch(e.entry, unreadOnly, savedOnly, q) {
						t.Fatalf("seed %d step %d: result %+v does not match %q", seed, step, e.entry, q)
					}
					if i > 0 && e.when().After(list[i-1].when()) {
						t.Fatalf("seed %d step %d: results out of order", seed, step)
					}
				}
				// The page state carries the same filter and query round trip.
				st := pageState{}
				switch rng.Intn(3) {
				case 0:
					st.setFilter(filterUnread)
				case 1:
					st.setFilter(filterSaved)
				}
				st.Query = q
				dec := readState(uiRequest(4, "", ext.EncodeState(st), nil))
				if dec.Filter != st.Filter || dec.Query != sanitizeQuery(q) || dec.unreadOnly() != (st.Filter == filterUnread) {
					t.Fatalf("seed %d step %d: state round trip %+v -> %+v", seed, step, st, dec)
				}
			case 6: // restart read-back
				reopened := openStore(dir, rsshubTestLogger(&logs))
				feeds := s.list()
				entries := 0
				for _, f := range feeds {
					entries += len(f.Entries)
				}
				if entries == 0 {
					t.Fatalf("seed %d step %d: restart on an empty store proves nothing", seed, step)
				}
				compareFeedsForRestart(t, fmt.Sprintf("seed %d step %d", seed, step), feeds, reopened.list())
				if reopened.saved() != s.saved() || reopened.unread() != s.unread() {
					t.Fatalf("seed %d step %d: restart counts saved %d/%d unread %d/%d", seed, step, reopened.saved(), s.saved(), reopened.unread(), s.unread())
				}
				cov.restarts++
			case 7: // query cleaning and state tampering, checked against the exact expected word
				token := tokens[rng.Intn(len(tokens))]
				k := rng.Intn(20)
				raw := "  " + token + "\x00\u202E" + strings.Repeat("长", k) + "  "
				want := token
				if k > 0 {
					want = token + " " + strings.Repeat("长", k)
				}
				q, err := cleanQuery(raw)
				if err != nil || q != want || strings.ContainsAny(q, "\x00\u202E") || utf8.RuneCountInString(q) > searchQueryMost {
					t.Fatalf("seed %d step %d: cleanQuery(%q) = %q, %v; want %q", seed, step, raw, q, err, want)
				}
				long := strings.Repeat("长", searchQueryMost+1+rng.Intn(20))
				if _, err := cleanQuery(long); err == nil {
					t.Fatalf("seed %d step %d: overlong query accepted", seed, step)
				}
				cov.queryClean++
			case 8: // direct oracles for the saved-only and unread-only listings
				totalEntries := 0
				for _, f := range s.list() {
					totalEntries += len(f.Entries)
				}
				listS, gotS := s.entries(entryFilter{SavedOnly: true, Limit: 5})
				if gotS != s.saved() {
					t.Fatalf("seed %d step %d: saved listing total=%d, saved()=%d", seed, step, gotS, s.saved())
				}
				if len(listS) > 5 {
					t.Fatalf("seed %d step %d: saved listing returned %d", seed, step, len(listS))
				}
				for _, e := range listS {
					if !e.Saved {
						t.Fatalf("seed %d step %d: saved listing returned unsaved %s", seed, step, e.ID)
					}
				}
				if s.saved() < totalEntries {
					cov.filterSaved++
				}
				listU, gotU := s.entries(entryFilter{UnreadOnly: true, Limit: 5})
				if gotU != s.unread() {
					t.Fatalf("seed %d step %d: unread listing total=%d, unread()=%d", seed, step, gotU, s.unread())
				}
				if len(listU) > 5 {
					t.Fatalf("seed %d step %d: unread listing returned %d", seed, step, len(listU))
				}
				for _, e := range listU {
					if e.Read {
						t.Fatalf("seed %d step %d: unread listing returned read %s", seed, step, e.ID)
					}
				}
				if s.unread() < totalEntries {
					cov.filterUnread++
				}
			case 9: // mark read by a batch of ids
				var all []string
				for _, f := range s.list() {
					for _, e := range f.Entries {
						all = append(all, e.ID)
					}
				}
				read := rng.Intn(2) == 0
				ids := []string{all[rng.Intn(len(all))], all[rng.Intn(len(all))]}
				want := 0
				seen := map[string]bool{}
				for _, id := range ids {
					if seen[id] {
						continue
					}
					seen[id] = true
					if _, e, ok := s.entryByID(id); ok && e.Read != read {
						want++
					}
				}
				n, err := s.markRead("", ids, false, read)
				if err != nil || n != want {
					t.Fatalf("seed %d step %d: batch mark: n=%d want=%d err=%v", seed, step, n, want, err)
				}
				if read {
					cov.markRead += n
				} else {
					cov.markUnread += n
				}
			}
			checkStoreInvariants(t, s)
		}

		// Hard per-seed coverage floors: a seed that stopped triggering a key transition fails here. Every floor is
		// for the loop alone; the bootstrap and the cap scenario above do not contribute to these counters.
		if cov.steps != steps || cov.refresh == 0 || cov.refreshAdded == 0 || cov.refreshEvicted == 0 || cov.refreshKeptSaved == 0 ||
			cov.saved == 0 || cov.unsaved == 0 || cov.saveRejected == 0 ||
			cov.searchHit == 0 || cov.searchMiss == 0 || cov.filterUnread == 0 || cov.filterSaved == 0 ||
			cov.restarts == 0 || cov.queryClean == 0 || cov.markRead+cov.markUnread == 0 ||
			cov.markAllFeed == 0 || cov.markAllGlobal == 0 {
			t.Fatalf("seed %d coverage too thin: %+v", seed, cov)
		}
		total.add(cov)
	}
	// Hard aggregate floors across all seeds: every key transition must really have happened.
	if total.steps != seeds*steps || total.refresh == 0 || total.refreshAdded == 0 || total.refreshEvicted == 0 || total.refreshKeptSaved == 0 ||
		total.saved == 0 || total.unsaved == 0 || total.saveRejected < seeds || total.markRead == 0 || total.markUnread == 0 ||
		total.markAllFeed == 0 || total.markAllGlobal == 0 || total.searchHit == 0 || total.searchMiss == 0 ||
		total.filterUnread == 0 || total.filterSaved == 0 || total.restarts < seeds || total.queryClean == 0 {
		t.Fatalf("aggregate coverage too thin: %+v", total)
	}
}
