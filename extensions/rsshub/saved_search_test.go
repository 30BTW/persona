package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	_ "time/tzdata"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
)

// --- helpers ---

func newTestStore(t *testing.T) (*store, string) {
	t.Helper()
	dir := t.TempDir()
	var logs []string
	return openStore(dir, rsshubTestLogger(&logs)), dir
}

func makeParsed(prefix string, n int, start time.Time, step time.Duration) []parsedEntry {
	out := make([]parsedEntry, 0, n)
	for i := range n {
		out = append(out, parsedEntry{
			Key:       fmt.Sprintf("%s-%d", prefix, i),
			Title:     fmt.Sprintf("%s 文章 %d", prefix, i),
			Summary:   fmt.Sprintf("%s summary %d", prefix, i),
			Content:   fmt.Sprintf("%s body %d", prefix, i),
			Published: start.Add(time.Duration(i) * step),
		})
	}
	return out
}

func entryByKey(f feed, key string) (entry, bool) {
	for _, e := range f.Entries {
		if e.Key == key {
			return e, true
		}
	}
	return entry{}, false
}

// totalRequests counts the requests the extension itself sent. Other local processes may probe an ephemeral test
// port (the environment's port scanner sends its own User-Agent); those are not the extension's network traffic.
func totalRequests(f *fakeHub) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, r := range f.requests {
		if strings.HasPrefix(r.Header.Get("User-Agent"), userAgent) {
			n++
		}
	}
	return n
}

func findButton(v *wire.View, title string) (wire.Component, bool) {
	for _, s := range v.Sections {
		for _, c := range s.Items {
			if c.Type == wire.ComponentButton && c.Title == title {
				return c, true
			}
		}
	}
	return wire.Component{}, false
}

func decodePageState(t *testing.T, raw string) pageState {
	t.Helper()
	var st pageState
	if err := json.Unmarshal([]byte(raw), &st); err != nil {
		t.Fatalf("state %q: %v", raw, err)
	}
	return st
}

func checkStoreInvariants(t *testing.T, s *store) {
	t.Helper()
	total := 0
	for _, f := range s.list() {
		if len(f.Entries) > entriesMost {
			t.Fatalf("feed %s has %d entries, over %d", f.ID, len(f.Entries), entriesMost)
		}
		if n := f.saved(); n > savedMostPerFeed {
			t.Fatalf("feed %s has %d saved entries, over %d", f.ID, n, savedMostPerFeed)
		}
		total += f.saved()
		seenKeys := map[string]bool{}
		seenIDs := map[string]bool{}
		for i, e := range f.Entries {
			if seenKeys[e.Key] || seenIDs[e.ID] {
				t.Fatalf("feed %s repeats key %q or id %q", f.ID, e.Key, e.ID)
			}
			seenKeys[e.Key], seenIDs[e.ID] = true, true
			if i > 0 && e.when().After(f.Entries[i-1].when()) {
				t.Fatalf("feed %s entries out of order at %d", f.ID, i)
			}
		}
	}
	if total > savedMostTotal {
		t.Fatalf("store has %d saved entries, over %d", total, savedMostTotal)
	}
	if got := s.saved(); got != total {
		t.Fatalf("store.saved() = %d, want %d", got, total)
	}
}

// --- saved entries in the store ---

func TestSavedEntriesSurviveRefreshEvictionAndKeepReadState(t *testing.T) {
	s, dir := newTestStore(t)
	now := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	f, added, err := s.add("/example/saved", "Saved Site", "测试", now)
	if err != nil || !added {
		t.Fatalf("add: %v %v", added, err)
	}
	initial := makeParsed("old", 5, now.Add(-10*time.Hour), time.Hour)
	if n := s.update(f.ID, nil, &parsedFeed{Title: "Saved Site", Entries: initial}, nil, now); n != 5 {
		t.Fatalf("initial update added %d", n)
	}
	got, _ := s.get(f.ID)
	oldest, ok := entryByKey(got, "old-0")
	if !ok {
		t.Fatal("old-0 missing")
	}
	if n, err := s.markRead("", []string{oldest.ID}, false, true); err != nil || n != 1 {
		t.Fatalf("markRead: %d %v", n, err)
	}
	if n, err := s.setSaved([]string{oldest.ID}, true); err != nil || n != 1 {
		t.Fatalf("setSaved: %d %v", n, err)
	}

	// A refresh brings 130 newer entries and a new title for the saved key. The saved entry must stay, read and
	// saved, while the four old unsaved entries go.
	fresh := makeParsed("new", 130, now.Add(time.Hour), time.Minute)
	updated := append([]parsedEntry{{
		Key: "old-0", Title: "old-0 updated", Summary: "fresh text", Content: "fresh body",
		Published: now.Add(-10 * time.Hour),
	}}, fresh...)
	if n := s.update(f.ID, nil, &parsedFeed{Title: "Saved Site", Entries: updated}, nil, now.Add(2*time.Hour)); n != entriesMost-1 {
		t.Fatalf("refresh kept %d new entries, want %d", n, entriesMost-1)
	}
	got, _ = s.get(f.ID)
	if len(got.Entries) != entriesMost {
		t.Fatalf("entries %d, want %d", len(got.Entries), entriesMost)
	}
	saved, ok := entryByKey(got, "old-0")
	if !ok || !saved.Saved || !saved.Read || saved.Title != "old-0 updated" {
		t.Fatalf("saved entry after refresh: %+v ok=%v", saved, ok)
	}
	for i := 1; i < 5; i++ {
		if _, ok := entryByKey(got, fmt.Sprintf("old-%d", i)); ok {
			t.Fatalf("old unsaved entry old-%d survived eviction", i)
		}
	}
	if _, ok := entryByKey(got, "new-30"); ok {
		t.Fatal("new-30 should be the oldest evicted new entry")
	}
	if _, ok := entryByKey(got, "new-31"); !ok {
		t.Fatal("new-31 should be the oldest kept new entry")
	}
	if got.Entries[0].Key != "new-129" {
		t.Fatalf("newest entry = %s, want new-129", got.Entries[0].Key)
	}
	if got.unread() != entriesMost-1 {
		t.Fatalf("unread = %d, want %d (the saved entry stays read)", got.unread(), entriesMost-1)
	}
	checkStoreInvariants(t, s)

	again := openStore(dir, t.Logf)
	g, _ := again.get(f.ID)
	rs, ok := entryByKey(g, "old-0")
	if !ok || !rs.Saved || !rs.Read || len(g.Entries) != entriesMost {
		t.Fatalf("reopened: %+v ok=%v len=%d", rs, ok, len(g.Entries))
	}
}

func TestSetSavedPersistsAcrossRestartAndTogglesState(t *testing.T) {
	s, dir := newTestStore(t)
	now := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	f, _, err := s.add("/example/toggle", "Toggle", "", now)
	if err != nil {
		t.Fatal(err)
	}
	s.update(f.ID, nil, &parsedFeed{Entries: makeParsed("k", 3, now, time.Minute)}, nil, now)
	got, _ := s.get(f.ID)
	a, b := got.Entries[0].ID, got.Entries[1].ID

	if n, err := s.setSaved([]string{a}, true); err != nil || n != 1 {
		t.Fatalf("save a: %d %v", n, err)
	}
	if n, err := s.setSaved([]string{" " + a + " "}, true); err != nil || n != 0 {
		t.Fatalf("save a again: %d %v", n, err)
	}
	if n, err := s.setSaved([]string{a, b}, true); err != nil || n != 1 {
		t.Fatalf("save a,b: %d %v", n, err)
	}
	if s.saved() != 2 {
		t.Fatalf("saved = %d, want 2", s.saved())
	}

	again := openStore(dir, t.Logf)
	g, _ := again.get(f.ID)
	restarted := map[string]entry{}
	for _, e := range g.Entries {
		restarted[e.ID] = e
	}
	if !restarted[a].Saved || !restarted[b].Saved || restarted[g.Entries[2].ID].Saved || again.saved() != 2 {
		t.Fatalf("after restart: a=%v b=%v third=%v total=%d", restarted[a].Saved, restarted[b].Saved, restarted[g.Entries[2].ID].Saved, again.saved())
	}
	raw, err := os.ReadFile(filepath.Join(dir, stateFile))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"saved":true`) {
		t.Fatalf("state file has no saved flag: %s", raw)
	}

	if n, err := again.setSaved([]string{a}, false); err != nil || n != 1 {
		t.Fatalf("unsave a: %d %v", n, err)
	}
	third := openStore(dir, t.Logf)
	g, _ = third.get(f.ID)
	byID := map[string]entry{}
	for _, e := range g.Entries {
		byID[e.ID] = e
	}
	if byID[a].Saved || !byID[b].Saved || third.saved() != 1 {
		t.Fatalf("after unsave and restart: a=%v b=%v total=%d", byID[a].Saved, byID[b].Saved, third.saved())
	}
	if _, err := third.setSaved([]string{"f00000000-00000000"}, true); err == nil || !strings.Contains(err.Error(), "没有找到这些条目") {
		t.Fatalf("unknown id error: %v", err)
	}
	if _, err := third.setSaved(nil, true); err == nil || !strings.Contains(err.Error(), "entry_ids") {
		t.Fatalf("empty ids error: %v", err)
	}
	// An unsaved entry keeps the legacy shape: omitempty leaves no "saved" field on it.
	if n, err := third.setSaved([]string{b}, false); err != nil || n != 1 {
		t.Fatalf("unsave b: %d %v", n, err)
	}
	raw, _ = os.ReadFile(filepath.Join(dir, stateFile))
	if strings.Contains(string(raw), `"saved"`) {
		t.Fatalf("state file still carries a saved field after unsaving everything: %s", raw)
	}
}

func TestSavedCapsPerFeedAndTotalRejectWithoutMutation(t *testing.T) {
	s, dir := newTestStore(t)
	now := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	f, _, err := s.add("/example/cap", "Cap", "", now)
	if err != nil {
		t.Fatal(err)
	}
	// A file loaded from disk may carry more than entriesMost entries for a feed; the per-feed cap still holds.
	entries := make([]entry, 0, savedMostPerFeed+5)
	for i := range savedMostPerFeed + 5 {
		entries = append(entries, entry{
			ID: fmt.Sprintf("%s-%08x", f.ID, i), Key: fmt.Sprintf("cap-%d", i), Title: fmt.Sprintf("Cap %d", i),
			Seen: now.Add(time.Duration(i) * time.Second), Published: now.Add(time.Duration(i) * time.Minute),
		})
	}
	s.mu.Lock()
	s.feeds[0].Entries = entries
	s.mu.Unlock()
	s.flush()

	ids := make([]string, len(entries))
	for i, e := range entries {
		ids[i] = e.ID
	}
	if n, err := s.setSaved(ids[:savedMostPerFeed], true); err != nil || n != savedMostPerFeed {
		t.Fatalf("save %d: %d %v", savedMostPerFeed, n, err)
	}
	before, err := os.ReadFile(filepath.Join(dir, stateFile))
	if err != nil {
		t.Fatal(err)
	}
	n, err := s.setSaved(ids[savedMostPerFeed:], true)
	if err == nil || !strings.Contains(err.Error(), strconv.Itoa(savedMostPerFeed)) {
		t.Fatalf("over per-feed cap: n=%d err=%v", n, err)
	}
	got, _ := s.get(f.ID)
	if got.saved() != savedMostPerFeed {
		t.Fatalf("saved = %d after rejection, want %d", got.saved(), savedMostPerFeed)
	}
	after, _ := os.ReadFile(filepath.Join(dir, stateFile))
	if string(after) != string(before) {
		t.Fatal("rejected save changed the state file")
	}
	if n, err := s.setSaved([]string{ids[savedMostPerFeed]}, true); err == nil || n != 0 {
		t.Fatalf("partial over-cap batch: n=%d err=%v", n, err)
	}
	if n, err := s.setSaved([]string{ids[0]}, false); err != nil || n != 1 {
		t.Fatalf("unsave one: %d %v", n, err)
	}
	if n, err := s.setSaved([]string{ids[savedMostPerFeed]}, true); err != nil || n != 1 {
		t.Fatalf("save after freeing a slot: %d %v", n, err)
	}

	// Global cap: 11 feeds of 100 entries each; the 1001st save is refused and changes nothing.
	big, _ := newTestStore(t)
	var all []string
	for fi := range 11 {
		fd, added, err := big.add(fmt.Sprintf("/example/g%d", fi), fmt.Sprintf("G%d", fi), "", now)
		if err != nil || !added {
			t.Fatalf("add %d: %v %v", fi, added, err)
		}
		big.update(fd.ID, nil, &parsedFeed{Entries: makeParsed(fmt.Sprintf("g%d", fi), 100, now, time.Minute)}, nil, now)
		g, _ := big.get(fd.ID)
		for _, e := range g.Entries {
			all = append(all, e.ID)
		}
	}
	if len(all) != 1100 {
		t.Fatalf("built %d entries", len(all))
	}
	if n, err := big.setSaved(all[:savedMostTotal], true); err != nil || n != savedMostTotal {
		t.Fatalf("save %d: %d %v", savedMostTotal, n, err)
	}
	if big.saved() != savedMostTotal {
		t.Fatalf("saved = %d", big.saved())
	}
	if n, err := big.setSaved(all[savedMostTotal:], true); err == nil || n != 0 || !strings.Contains(err.Error(), strconv.Itoa(savedMostTotal)) {
		t.Fatalf("over global cap: n=%d err=%v", n, err)
	}
	if big.saved() != savedMostTotal {
		t.Fatalf("saved changed to %d after rejection", big.saved())
	}
	checkStoreInvariants(t, big)
	if n, err := big.setSaved([]string{all[0]}, false); err != nil || n != 1 {
		t.Fatalf("free one: %d %v", n, err)
	}
	if n, err := big.setSaved([]string{all[savedMostTotal]}, true); err != nil || n != 1 {
		t.Fatalf("save after freeing global slot: %d %v", n, err)
	}
	checkStoreInvariants(t, big)
}

func TestSavedCapsSymmetricOnLoadAndFlush(t *testing.T) {
	dir := t.TempDir()
	base := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	feedA := &feed{ID: "f0000000a", Source: "/example/a", Added: base}
	for i := range 120 {
		feedA.Entries = append(feedA.Entries, entry{
			ID: fmt.Sprintf("%s-%08x", feedA.ID, i), Key: fmt.Sprintf("a-%d", i), Title: fmt.Sprintf("A %d", i),
			Published: base.Add(time.Duration(i) * time.Minute), Saved: true,
		})
	}
	feeds := []*feed{feedA}
	for b := range 10 {
		fb := &feed{ID: fmt.Sprintf("f000000b%02d", b), Source: fmt.Sprintf("/example/b%d", b), Added: base}
		for i := range 100 {
			fb.Entries = append(fb.Entries, entry{
				ID: fmt.Sprintf("%s-%08x", fb.ID, i), Key: fmt.Sprintf("b%d-%d", b, i), Title: fmt.Sprintf("B%d %d", b, i),
				Published: base.Add(-1000*time.Hour + time.Duration(b*100+i)*time.Minute), Saved: true,
			})
		}
		feeds = append(feeds, fb)
	}
	raw, err := json.Marshal(diskState{Version: 1, Feeds: feeds})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, stateFile)
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}

	s := openStore(dir, t.Logf)
	if got := len(s.feeds); got != 11 {
		t.Fatalf("feeds = %d", got)
	}
	ga, _ := s.get(feedA.ID)
	if len(ga.Entries) != 120 {
		t.Fatalf("load dropped entries: a=%d", len(ga.Entries))
	}
	if ga.saved() != 100 || s.saved() != savedMostTotal {
		t.Fatalf("load normalization: a=%d total=%d, want 100/%d", ga.saved(), s.saved(), savedMostTotal)
	}
	// Per-feed cap keeps feed A's newest 100; the global cap then drops the oldest 100 of the 1000 older feed-B
	// saved entries, which is feed B0.
	cutoff := base.Add(20 * time.Minute)
	for _, e := range ga.Entries {
		want := !e.Published.Before(cutoff)
		if e.Saved != want {
			t.Fatalf("feed A entry %s saved=%v, want %v", e.Key, e.Saved, want)
		}
	}
	for b := range 10 {
		fb, _ := s.get(fmt.Sprintf("f000000b%02d", b))
		if len(fb.Entries) != 100 {
			t.Fatalf("feed B%d dropped entries: %d", b, len(fb.Entries))
		}
		wantSaved := 100
		if b == 0 {
			wantSaved = 0
		}
		if fb.saved() != wantSaved {
			t.Fatalf("feed B%d saved=%d, want %d", b, fb.saved(), wantSaved)
		}
	}
	if onDisk, _ := os.ReadFile(path); string(onDisk) != string(raw) {
		t.Fatal("openStore rewrote the file on load")
	}
	// Loading twice gives the same state.
	again := openStore(dir, t.Logf)
	ga2, _ := again.get(feedA.ID)
	if ga2.saved() != 100 || again.saved() != savedMostTotal {
		t.Fatalf("second load: a=%d total=%d", ga2.saved(), again.saved())
	}
	// The normalized state writes cleanly and reloads the same.
	if err := s.flush(); err != nil {
		t.Fatalf("flush normalized state: %v", err)
	}
	third := openStore(dir, t.Logf)
	if third.saved() != savedMostTotal {
		t.Fatalf("reload after flush: saved=%d", third.saved())
	}
	thirdA, _ := third.get(feedA.ID)
	if thirdA.saved() != 100 {
		t.Fatalf("reload after flush: feed A saved=%d", thirdA.saved())
	}
	thirdB0, _ := third.get("f000000b00")
	if thirdB0.saved() != 0 {
		t.Fatalf("reload after flush: feed B0 saved=%d", thirdB0.saved())
	}

	// Save path symmetry: flush refuses an over-cap state and leaves the readable file alone.
	before, _ := os.ReadFile(path)
	bad := openStore(dir, func(string, ...any) {})
	bad.mu.Lock()
	bad.feeds = []*feed{{
		ID: "f0000000c", Source: "/example/c",
		Entries: func() []entry {
			var es []entry
			for i := range savedMostPerFeed + 1 {
				es = append(es, entry{ID: fmt.Sprintf("f0000000c-%08x", i), Key: fmt.Sprint(i), Title: "x", Saved: true})
			}
			return es
		}(),
	}}
	bad.mu.Unlock()
	if err := bad.flush(); err == nil || !strings.Contains(err.Error(), strconv.Itoa(savedMostPerFeed)) {
		t.Fatalf("flush over per-feed cap: %v", err)
	}
	if after, _ := os.ReadFile(path); string(after) != string(before) {
		t.Fatal("refused flush changed the file")
	}
	var many []*feed
	for fi := range 11 {
		f := &feed{ID: fmt.Sprintf("f000000%02d", fi), Source: fmt.Sprintf("/example/t%d", fi)}
		for i := range 100 {
			f.Entries = append(f.Entries, entry{ID: fmt.Sprintf("%s-%08x", f.ID, i), Key: fmt.Sprint(i), Title: "x", Saved: true})
		}
		many = append(many, f)
	}
	bad.mu.Lock()
	bad.feeds = many
	bad.mu.Unlock()
	if err := bad.flush(); err == nil || !strings.Contains(err.Error(), strconv.Itoa(savedMostTotal)) {
		t.Fatalf("flush over global cap: %v", err)
	}
	if after, _ := os.ReadFile(path); string(after) != string(before) {
		t.Fatal("refused global flush changed the file")
	}
}

func TestLegacyFeedsJSONWithoutSavedFieldLoadsAndSaves(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)
	legacy := fmt.Sprintf(`{"version":1,"feeds":[{"id":"f0000000a","source":"/example/legacy","title":"Legacy","added":%q,"entries":[`+
		`{"id":"f0000000a-11111111","key":"k1","title":"Old one","seen":%q,"read":true},`+
		`{"id":"f0000000a-22222222","key":"k2","title":"Old two","seen":%q}]}]}`,
		now.Format(time.RFC3339), now.Add(-time.Hour).Format(time.RFC3339), now.Format(time.RFC3339))
	path := filepath.Join(dir, stateFile)
	if err := os.WriteFile(path, []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}
	s := openStore(dir, t.Logf)
	f, ok := s.get("f0000000a")
	if !ok || len(f.Entries) != 2 || f.unread() != 1 || s.saved() != 0 {
		t.Fatalf("legacy load: ok=%v entries=%d unread=%d saved=%d", ok, len(f.Entries), f.unread(), s.saved())
	}
	for _, e := range f.Entries {
		if e.Saved {
			t.Fatalf("legacy entry %s came back saved", e.ID)
		}
	}
	if f.Entries[0].ID != "f0000000a-11111111" || !f.Entries[0].Read {
		t.Fatalf("legacy entry state lost: %+v", f.Entries[0])
	}
	if n, err := s.setSaved([]string{"f0000000a-22222222"}, true); err != nil || n != 1 {
		t.Fatalf("save legacy entry: %d %v", n, err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var d diskState
	if err := json.Unmarshal(raw, &d); err != nil {
		t.Fatalf("state after save is not valid JSON: %v: %s", err, raw)
	}
	if len(d.Feeds) != 1 || len(d.Feeds[0].Entries) != 2 {
		t.Fatalf("state after save: %+v", d)
	}
	if d.Feeds[0].Entries[0].Saved || !d.Feeds[0].Entries[1].Saved {
		t.Fatalf("saved flags after save: %+v", d.Feeds[0].Entries)
	}
	if strings.Count(string(raw), `"saved"`) != 1 {
		t.Fatalf("unsaved entry should omit the saved field: %s", raw)
	}
	reopened := openStore(dir, t.Logf)
	if g, _ := reopened.get("f0000000a"); g.saved() != 1 || len(g.Entries) != 2 || g.unread() != 1 {
		t.Fatalf("reopened legacy state: saved=%d len=%d unread=%d", g.saved(), len(g.Entries), g.unread())
	}
}

func TestSetSavedRollsBackMemoryWhenWriteFails(t *testing.T) {
	dir := t.TempDir()
	var logs []string
	s := openStore(dir, rsshubTestLogger(&logs))
	now := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	f, _, err := s.add("/example/rollback", "Rollback", "", now)
	if err != nil {
		t.Fatal(err)
	}
	s.update(f.ID, nil, &parsedFeed{Entries: makeParsed("r", 2, now, time.Minute)}, nil, now)
	got, _ := s.get(f.ID)
	id := got.Entries[0].ID
	good := filepath.Join(dir, stateFile)
	original, err := os.ReadFile(good)
	if err != nil {
		t.Fatal(err)
	}
	blocker := filepath.Join(dir, "blocked")
	if err := os.WriteFile(blocker, []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	s.path = filepath.Join(blocker, stateFile)
	s.mu.Unlock()

	n, err := s.setSaved([]string{id}, true)
	if err == nil || n != 0 {
		t.Fatalf("setSaved on unwritable path: n=%d err=%v", n, err)
	}
	if strings.Contains(err.Error(), dir) || strings.Contains(err.Error(), blocker) {
		t.Fatalf("error leaks a host path: %v", err)
	}
	if !strings.Contains(err.Error(), "收藏没保存上") {
		t.Fatalf("error is not the plain message: %v", err)
	}
	after, _ := s.get(f.ID)
	for _, e := range after.Entries {
		if e.Saved {
			t.Fatalf("entry %s stayed saved after a failed write", e.ID)
		}
	}
	if s.saved() != 0 {
		t.Fatalf("saved = %d after rollback", s.saved())
	}
	if onDisk, _ := os.ReadFile(good); string(onDisk) != string(original) {
		t.Fatal("failed write changed the existing state file")
	}
	if len(logs) == 0 {
		t.Fatal("failed write was not logged")
	}

	s.mu.Lock()
	s.path = good
	s.mu.Unlock()
	if n, err := s.setSaved([]string{id}, true); err != nil || n != 1 {
		t.Fatalf("save after restoring the path: %d %v", n, err)
	}
	if reopened := openStore(dir, t.Logf); reopened.saved() != 1 {
		t.Fatalf("reopened saved = %d", reopened.saved())
	}
}

// --- search ---

func TestSearchMatchesFieldsAcrossScriptsAndCase(t *testing.T) {
	s, _ := newTestStore(t)
	now := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	f, _, err := s.add("/example/search", "Search", "", now)
	if err != nil {
		t.Fatal(err)
	}
	entries := []entry{
		{ID: f.ID + "-00000001", Key: "1", Title: "Go 并发模式", Summary: "goroutine 入门", Content: "详细讲讲 channel", Author: "Alice",
			Tags: []string{"后端", "GoLang"}, Published: now.Add(4 * time.Minute), Seen: now},
		{ID: f.ID + "-00000002", Key: "2", Title: "Python 数据清洗", Summary: "pandas 教程", Content: "表格处理", Author: "张三",
			Tags: []string{"数据"}, Published: now.Add(3 * time.Minute), Seen: now},
		{ID: f.ID + "-00000003", Key: "3", Title: "Weekly News", Summary: "C++ & Rust 对比", Content: "编译器那些事", Author: "bob",
			Tags: []string{"c++", "systems"}, Published: now.Add(2 * time.Minute), Seen: now},
		{ID: f.ID + "-00000004", Key: "4", Title: "发布说明", Summary: "版本更新", Content: "支持 Go 1.27 与 中文 混合", Author: "李四",
			Tags: []string{"更新"}, Published: now.Add(time.Minute), Seen: now},
	}
	s.mu.Lock()
	s.feeds[0].Entries = entries
	s.mu.Unlock()

	cases := []struct {
		q    string
		want []string
	}{
		{"go", []string{"1", "4"}},
		{"GO", []string{"1", "4"}},
		{"并发", []string{"1"}},
		{"Go 并发", []string{"1"}},
		{"alice", []string{"1"}},
		{"GOLANG", []string{"1"}},
		{"c++", []string{"3"}},
		{"C++ & Rust", []string{"3"}},
		{"pandas", []string{"2"}},
		{"张三", []string{"2"}},
		{"李四", []string{"4"}},
		{"版本更新", []string{"4"}},
		{"goroutine", []string{"1"}},
		{"channel", []string{"1"}},
		{"zzz-not-there", nil},
	}
	for _, tc := range cases {
		list, total := s.entries(entryFilter{Query: tc.q, Limit: 10})
		var keys []string
		for _, e := range list {
			keys = append(keys, e.Key)
		}
		if total != len(tc.want) || strings.Join(keys, ",") != strings.Join(tc.want, ",") {
			t.Errorf("query %q: total=%d keys=%v, want %v", tc.q, total, keys, tc.want)
		}
	}
	// The filter combinations narrow the same search.
	if list, total := s.entries(entryFilter{Query: "go", UnreadOnly: true, Limit: 10}); total != 2 || len(list) != 2 {
		t.Fatalf("unread search: total=%d len=%d", total, len(list))
	}
	if _, err := s.setSaved([]string{entries[0].ID}, true); err != nil {
		t.Fatal(err)
	}
	list, total := s.entries(entryFilter{Query: "go", SavedOnly: true})
	if total != 1 || len(list) != 1 || list[0].Key != "1" {
		t.Fatalf("saved search: total=%d %+v", total, list)
	}
	list, total = s.entries(entryFilter{SavedOnly: true})
	if total != 1 || len(list) != 1 || list[0].Key != "1" {
		t.Fatalf("saved only: total=%d %+v", total, list)
	}
	if _, total := s.entries(entryFilter{Query: "zzz-not-there", SavedOnly: true}); total != 0 {
		t.Fatalf("saved miss total=%d", total)
	}
}

func TestSearchQueryCleaningLengthAndStateSanitization(t *testing.T) {
	if q, err := cleanQuery(""); err != nil || q != "" {
		t.Fatalf("empty: %q %v", q, err)
	}
	if q, err := cleanQuery(" \t\n　 "); err != nil || q != "" {
		t.Fatalf("blank: %q %v", q, err)
	}
	if q, err := cleanQuery("  Go   并发 \n"); err != nil || q != "Go 并发" {
		t.Fatalf("whitespace: %q %v", q, err)
	}
	if q, err := cleanQuery("Go\xff!\xfe"); err != nil || q != "Go!" {
		t.Fatalf("invalid UTF-8: %q %v", q, err)
	}
	if q, err := cleanQuery("a\x00b\x07c"); err != nil || q != "a b c" {
		t.Fatalf("control chars: %q %v", q, err)
	}
	if q, err := cleanQuery("abc\u202Edef\u2066ghi\u061Cj\u200Ek"); err != nil || q != "abc def ghi j k" {
		t.Fatalf("bidi: %q %v", q, err)
	}
	if q, err := cleanQuery("ab\uFFFDcd"); err != nil || q != "abcd" {
		t.Fatalf("replacement rune: %q %v", q, err)
	}
	if q, err := cleanQuery("开\u200B源\uFEFF\u00AD\u2060\u200D"); err != nil || q != "开源" {
		t.Fatalf("zero-width format chars: %q %v", q, err)
	}
	long := strings.Repeat("字", searchQueryMost)
	if q, err := cleanQuery(long); err != nil || utf8.RuneCountInString(q) != searchQueryMost {
		t.Fatalf("exact limit: len=%d err=%v", utf8.RuneCountInString(q), err)
	}
	if _, err := cleanQuery(long + "字"); err == nil || !strings.Contains(err.Error(), strconv.Itoa(searchQueryMost)) {
		t.Fatalf("over limit: %v", err)
	}
	if q, err := cleanQuery(strings.Repeat("\x01", 200) + "ok"); err != nil || q != "ok" {
		t.Fatalf("controls cleaned before counting: %q %v", q, err)
	}
	if got := sanitizeQuery("  " + strings.Repeat("长", 200) + "\u202E "); utf8.RuneCountInString(got) != searchQueryMost || strings.ContainsRune(got, '\u202E') {
		t.Fatalf("sanitizeQuery: len=%d %q", utf8.RuneCountInString(got), got)
	}

	// State from an older build carries only u: true; it must still mean 未读.
	old := readState(uiRequest(4, "", `{"u":true}`, nil))
	if !old.unreadOnly() || old.Filter != filterUnread || !old.Unread {
		t.Fatalf("old state: %+v", old)
	}
	// A tampered state with an overlong, bidi-carrying query is cleaned to the limit.
	tampered := pageState{Filter: filterSaved, Query: "  go\u202E " + strings.Repeat("x", 200)}
	decoded := readState(uiRequest(4, "", ext.EncodeState(tampered), nil))
	if decoded.Filter != filterSaved || decoded.Unread || strings.ContainsRune(decoded.Query, '\u202E') || utf8.RuneCountInString(decoded.Query) != searchQueryMost || strings.HasPrefix(decoded.Query, " ") {
		t.Fatalf("tampered state: %+v len=%d", decoded, utf8.RuneCountInString(decoded.Query))
	}
	bad := readState(uiRequest(4, "", `{"k":"bogus"}`, nil))
	if bad.Filter != "" || bad.Unread {
		t.Fatalf("bogus filter: %+v", bad)
	}

	// Through the page: overlong search is refused with a clear toast and leaves the state alone.
	a, _, _ := testApp(t, nil, config{}, "")
	ctx := context.Background()
	res, err := a.action(ctx, uiRequest(4, "search", "", map[string]string{"q": "Go 并发"}))
	if err != nil || decodePageState(t, res.View.State).Query != "Go 并发" || res.Toast != "" {
		t.Fatalf("search action: %q %q %v", res.Toast, res.View.State, err)
	}
	res, _ = a.action(ctx, uiRequest(4, "search", res.View.State, map[string]string{"q": strings.Repeat("长", searchQueryMost+1)}))
	if !strings.Contains(res.Toast, strconv.Itoa(searchQueryMost)) || decodePageState(t, res.View.State).Query != "Go 并发" {
		t.Fatalf("overlong search: toast=%q state=%s", res.Toast, res.View.State)
	}
	res, _ = a.action(ctx, uiRequest(4, "search", res.View.State, map[string]string{"q": "   "}))
	if res.Toast != "已清除搜索" || decodePageState(t, res.View.State).Query != "" {
		t.Fatalf("blank search: toast=%q state=%s", res.Toast, res.View.State)
	}
	checkView(t, res.View)
}

// --- page flows ---

func TestPageSavedSearchFilterAndMarkAllReadFlow(t *testing.T) {
	f := newFakeHub(t)
	a, hub, dir := testApp(t, f, config{}, "")
	ctx := context.Background()
	for _, src := range []string{"/github/issue/example/repo", "/example/atom"} {
		if _, _, _, err := a.subscribe(ctx, src, "", ""); err != nil {
			t.Fatal(err)
		}
	}
	gh, _ := a.feeds().bySource("/github/issue/example/repo")
	atom, _ := a.feeds().bySource("/example/atom")
	savedID := gh.Entries[0].ID // Second issue & more
	requestsBefore := totalRequests(f)

	// The home page offers the three-way filter, the search box and the confirmed mark-all button.
	v, err := a.render(ctx, uiRequest(4, "", "", nil))
	if err != nil {
		t.Fatal(err)
	}
	raw := checkView(t, v)
	for _, want := range []string{`"type":"segmented"`, `"title":"全部"`, `"title":"未读"`, `"title":"已收藏"`, `"name":"q"`, `"title":"搜索"`} {
		if !strings.Contains(raw, want) {
			t.Fatalf("home page lacks %s: %s", want, raw)
		}
	}
	if btn, ok := findButton(v, "全部标已读"); !ok || btn.Action == nil || btn.Action.Confirm == "" {
		t.Fatalf("home mark-all button: %+v ok=%v", btn, ok)
	}

	// Opening an entry marks it read; the detail page has a 收藏 button and no 取消收藏 yet.
	res, err := a.action(ctx, uiRequest(4, "entry:"+savedID, v.State, nil))
	if err != nil {
		t.Fatal(err)
	}
	raw = checkView(t, res.View)
	if _, ok := findButton(res.View, "收藏"); !ok || strings.Contains(raw, "取消收藏") {
		t.Fatalf("detail before save lacks 收藏: %s", raw)
	}
	res, _ = a.action(ctx, uiRequest(4, "save:"+savedID, res.View.State, nil))
	raw = checkView(t, res.View)
	if res.Toast != "收藏了" || !strings.Contains(raw, "取消收藏") || !strings.Contains(raw, "已收藏") {
		t.Fatalf("save detail: toast=%q %s", res.Toast, raw)
	}
	if _, e, ok := a.feeds().entryByID(savedID); !ok || !e.Saved {
		t.Fatal("entry not saved")
	}
	res, _ = a.action(ctx, uiRequest(4, "unsave:"+savedID, res.View.State, nil))
	raw = checkView(t, res.View)
	if res.Toast != "取消收藏了" || !strings.Contains(raw, `"title":"收藏"`) || strings.Contains(raw, "取消收藏") {
		t.Fatalf("unsave detail: toast=%q %s", res.Toast, raw)
	}
	res, _ = a.action(ctx, uiRequest(4, "save:"+savedID, res.View.State, nil))
	if res.Toast != "收藏了" {
		t.Fatalf("save again: %q", res.Toast)
	}

	// Back to the list: the saved entry is marked, and the 已收藏 filter shows only it.
	res, _ = a.action(ctx, uiRequest(4, "back", res.View.State, nil))
	raw = checkView(t, res.View)
	if !strings.Contains(raw, "已收藏") || !strings.Contains(raw, `"title":"Second issue \u0026 more"`) {
		t.Fatalf("list after save: %s", raw)
	}
	res, _ = a.action(ctx, uiRequest(4, "only_unread", res.View.State, map[string]string{"filter": filterSaved}))
	raw = checkView(t, res.View)
	if !strings.Contains(raw, `"value":"saved"`) || !strings.Contains(raw, "Second issue \\u0026 more") || strings.Contains(raw, "A first post") || strings.Contains(raw, `"title":"Second"`) {
		t.Fatalf("saved filter: %s", raw)
	}
	if st := decodePageState(t, res.View.State); st.Filter != filterSaved || st.Unread {
		t.Fatalf("saved filter state: %+v", st)
	}

	// Search on top of the filter: case-insensitive and whitespace-cleaned; the query survives opening an entry and
	// coming back.
	res, _ = a.action(ctx, uiRequest(4, "search", res.View.State, map[string]string{"q": "  SECOND  "}))
	raw = checkView(t, res.View)
	if !strings.Contains(raw, `"value":"SECOND"`) || !strings.Contains(raw, "Second issue \\u0026 more") || !strings.Contains(raw, "找到 1 篇") || !strings.Contains(raw, `"title":"清除"`) {
		t.Fatalf("search with saved filter: %s", raw)
	}
	if st := decodePageState(t, res.View.State); st.Query != "SECOND" || st.Filter != filterSaved {
		t.Fatalf("search state: %+v", st)
	}
	searchState := res.View.State
	res, _ = a.action(ctx, uiRequest(4, "entry:"+savedID, searchState, nil))
	checkView(t, res.View)
	res, _ = a.action(ctx, uiRequest(4, "back", res.View.State, nil))
	raw = checkView(t, res.View)
	if !strings.Contains(raw, `"value":"SECOND"`) || decodePageState(t, res.View.State).Query != "SECOND" || decodePageState(t, res.View.State).Filter != filterSaved {
		t.Fatalf("query/filter lost after entry and back: %s", raw)
	}

	// A search with no hit says so and keeps the box and its 清除 button.
	res, _ = a.action(ctx, uiRequest(4, "search", res.View.State, map[string]string{"q": "没有这个词"}))
	raw = checkView(t, res.View)
	if !strings.Contains(raw, "没有找到相关的文章") || !strings.Contains(raw, `"title":"清除"`) {
		t.Fatalf("search miss: %s", raw)
	}
	res, _ = a.action(ctx, uiRequest(4, "search", res.View.State, map[string]string{"q": "second"}))
	if decodePageState(t, res.View.State).Query != "second" {
		t.Fatalf("search state: %s", res.View.State)
	}
	res, _ = a.action(ctx, uiRequest(4, "clear_search", res.View.State, nil))
	raw = checkView(t, res.View)
	if res.Toast != "已清除搜索" || decodePageState(t, res.View.State).Query != "" || strings.Contains(raw, `"title":"清除"`) {
		t.Fatalf("clear search: toast=%q state=%s", res.Toast, res.View.State)
	}

	// Single feed page: 本源全部标已读 with confirmation, filter and search controls, unread count and badge follow.
	res, _ = a.action(ctx, uiRequest(4, "only_unread", res.View.State, map[string]string{"filter": filterUnread}))
	checkView(t, res.View)
	res, _ = a.action(ctx, uiRequest(4, "feed:"+gh.ID, res.View.State, nil))
	raw = checkView(t, res.View)
	if !strings.Contains(raw, `"name":"q"`) || !strings.Contains(raw, `"type":"segmented"`) {
		t.Fatalf("feed page controls: %s", raw)
	}
	btn, ok := findButton(res.View, "本源全部标已读")
	if !ok || btn.Action == nil || btn.Action.Confirm == "" {
		t.Fatalf("feed mark-all button: %+v ok=%v", btn, ok)
	}
	ghBefore, _ := a.feeds().get(gh.ID)
	wantChanged := ghBefore.unread()
	af, _ := a.feeds().get(atom.ID)
	atomUnread := af.unread()
	res, _ = a.action(ctx, uiRequest(4, "read:"+gh.ID, res.View.State, nil))
	raw = checkView(t, res.View)
	if res.Toast != fmt.Sprintf("%d 篇标为已读", wantChanged) {
		t.Fatalf("feed mark read toast %q, want %d", res.Toast, wantChanged)
	}
	if ghAfter, _ := a.feeds().get(gh.ID); ghAfter.unread() != 0 {
		t.Fatalf("feed unread after mark all = %d", ghAfter.unread())
	}
	if hub.lastBadge() != strconv.Itoa(atomUnread) {
		t.Fatalf("badge after feed mark read = %q, want %q", hub.lastBadge(), strconv.Itoa(atomUnread))
	}
	if !strings.Contains(raw, "没有未读的了") || !strings.Contains(raw, "未读 0 篇") {
		t.Fatalf("feed page after mark read: %s", raw)
	}
	if _, ok := findButton(res.View, "本源全部标已读"); ok {
		t.Fatal("feed mark-all button stayed after reading everything")
	}

	// Home overview: 全部标已读 with confirmation clears the rest and updates the badge and stats.
	res, _ = a.action(ctx, uiRequest(4, "back", res.View.State, nil))
	btn, ok = findButton(res.View, "全部标已读")
	if !ok || btn.Action == nil || btn.Action.Confirm == "" {
		t.Fatalf("home mark-all button after feed read: %+v ok=%v", btn, ok)
	}
	res, _ = a.action(ctx, uiRequest(4, "read", res.View.State, nil))
	raw = checkView(t, res.View)
	if res.Toast != fmt.Sprintf("%d 篇标为已读", atomUnread) {
		t.Fatalf("home mark read toast %q, want %d", res.Toast, atomUnread)
	}
	if a.feeds().unread() != 0 || hub.lastBadge() != "" {
		t.Fatalf("after mark all: unread=%d badge=%q", a.feeds().unread(), hub.lastBadge())
	}
	if !strings.Contains(raw, `"label":"未读文章","value":"0"`) || !strings.Contains(raw, "没有未读的了") {
		t.Fatalf("home after mark all: %s", raw)
	}
	if got := totalRequests(f); got != requestsBefore {
		f.mu.Lock()
		var all []string
		for _, r := range f.requests {
			if strings.HasPrefix(r.Header.Get("User-Agent"), userAgent) {
				all = append(all, r.Method+" "+r.URL.String())
			}
		}
		f.mu.Unlock()
		t.Fatalf("save/search/mark-read made %d network requests, want 0: %v", got-requestsBefore, all)
	}
	if strings.Contains(raw, dir) || strings.Contains(res.Toast, dir) {
		t.Fatal("page or toast leaked the host data directory")
	}

	// An older app still gets a cycling button and no segmented control, and old u:true states still mean 未读.
	oldView, _ := a.render(ctx, uiRequest(1, "", `{"u":true}`, nil))
	oldRaw := checkView(t, oldView)
	if strings.Contains(oldRaw, "segmented") || !strings.Contains(oldRaw, "未读文章") {
		t.Fatalf("old app view: %s", oldRaw)
	}
}

func TestWorstCaseViewStaysWithinComponentBudget(t *testing.T) {
	a, _, dir := testApp(t, nil, config{}, "")
	st := a.feeds()
	now := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	var ids []string
	firstFeed := "f00000001"
	st.mu.Lock()
	for i := range 280 {
		f := &feed{ID: fmt.Sprintf("f%08x", i+1), Source: fmt.Sprintf("/example/load/%d", i),
			Title: fmt.Sprintf("网站 %d %s", i, strings.Repeat("长", 20)), Tag: fmt.Sprintf("分组%d", i%10), Added: now}
		n := 1
		if i == 0 {
			n = entriesMost
		}
		for j := range n {
			e := entry{
				ID: fmt.Sprintf("%s-%08x", f.ID, j), Key: fmt.Sprintf("k-%d-%d", i, j),
				Title:   fmt.Sprintf("文章 %d %d %s", i, j, strings.Repeat("标题", 60)),
				Summary: strings.Repeat("摘要 ", 80), Content: strings.Repeat("正文 ", 600), Author: "作者",
				Tags: []string{"测试", "Go"}, Published: now.Add(time.Duration(j) * time.Minute), Seen: now,
			}
			f.Entries = append(f.Entries, e)
			if i < 20 && j < 5 {
				ids = append(ids, e.ID)
			}
		}
		st.feeds = append(st.feeds, f)
	}
	st.mu.Unlock()
	if n, err := st.setSaved(ids, true); err != nil || n != len(ids) {
		t.Fatalf("save load entries: %d/%d %v", n, len(ids), err)
	}
	states := []pageState{
		{},
		{Filter: filterUnread},
		{Filter: filterSaved},
		{Query: "文章"},
		{Filter: filterSaved, Query: "标题"},
		{Query: strings.Repeat("x", 200)},
		{Filter: filterUnread, Query: "Go"},
	}
	for _, version := range []int{1, 2, 3, 4} {
		for _, state := range states {
			v := a.page(uiRequest(version, "", "", nil), state)
			raw := checkView(t, v)
			if n := viewItemCount(v); n > wire.ItemsMost {
				t.Fatalf("v%d state %+v: %d components, over %d", version, state, n, wire.ItemsMost)
			}
			if strings.Contains(raw, dir) {
				t.Fatalf("v%d state %+v leaked the data dir", version, state)
			}
		}
	}
	// Single feed, entry and preview pages at full load, on every UI version.
	f, _ := st.get(firstFeed)
	a.keepPreview(&preview{Source: "/example/long-preview", Link: "https://example.com/", At: now,
		Feed: &parsedFeed{Title: "Preview", Entries: makeParsed("pv", 30, now, time.Minute)}})
	for _, version := range []int{1, 2, 3, 4} {
		for _, state := range []pageState{
			{Feed: firstFeed, Filter: filterSaved, Query: "文章"},
			{Feed: firstFeed, Filter: filterUnread, Query: strings.Repeat("长", searchQueryMost)},
			{Entry: f.Entries[0].ID, Filter: filterSaved, Query: "文章"},
			{Preview: "/example/long-preview"},
			{Preview: "/example/long-preview", Query: "文章"},
		} {
			v := a.page(uiRequest(version, "", "", nil), state)
			raw := checkView(t, v)
			if n := viewItemCount(v); n > wire.ItemsMost {
				t.Fatalf("v%d page %+v has %d components", version, state, n)
			}
			if strings.Contains(raw, dir) {
				t.Fatalf("v%d page %+v leaked the data dir", version, state)
			}
		}
	}
}

// --- connector ---

func TestConnectorSavedOnlyAndSaveActionContract(t *testing.T) {
	f := newFakeHub(t)
	a, _, _ := testApp(t, f, config{}, "")
	seq := 0
	p := func(name string, args any) map[string]any {
		seq++
		return map[string]any{"contribution": connectorID, "name": name, "args": args, "request_id": fmt.Sprintf("req-%s-%d", name, seq)}
	}
	for _, src := range []string{"/example/atom", "/example/json"} {
		if _, _, _, err := a.subscribe(context.Background(), src, "", ""); err != nil {
			t.Fatal(err)
		}
	}
	atom, _ := a.feeds().bySource("/example/atom")
	jsonFeed, _ := a.feeds().bySource("/example/json")
	atomID := atom.Entries[0].ID
	otherAtomID := atom.Entries[1].ID
	jsonID := jsonFeed.Entries[0].ID
	requestsBefore := totalRequests(f)

	// Schema: the existing tool keeps every parameter and adds saved_only; rsshub_save is listed.
	res, err := call(t, a, "tools.list", p("", nil))
	if err != nil {
		t.Fatal(err)
	}
	var entriesTool map[string]any
	for _, raw := range res["tools"].([]any) {
		tl := raw.(map[string]any)
		if tl["name"] == toolEntries {
			entriesTool = tl
		}
	}
	if entriesTool == nil {
		t.Fatal("rsshub_entries missing")
	}
	props := entriesTool["input_schema"].(map[string]any)["properties"].(map[string]any)
	for _, key := range []string{"feed_id", "tag", "unread_only", "saved_only", "query", "limit", "content", "entry_id"} {
		if _, ok := props[key]; !ok {
			t.Errorf("rsshub_entries lost parameter %s", key)
		}
	}
	if props["saved_only"].(map[string]any)["type"] != "boolean" {
		t.Fatalf("saved_only schema: %+v", props["saved_only"])
	}
	res, _ = call(t, a, "actions.list", p("", nil))
	var saveAction map[string]any
	for _, raw := range res["tools"].([]any) {
		act := raw.(map[string]any)
		if act["name"] == actSave {
			saveAction = act
		}
	}
	if saveAction == nil {
		t.Fatal("rsshub_save missing from actions.list")
	}
	saveProps := saveAction["input_schema"].(map[string]any)["properties"].(map[string]any)
	if _, ok := saveProps["entry_ids"]; !ok {
		t.Error("rsshub_save lacks entry_ids")
	}
	if _, ok := saveProps["saved"]; !ok {
		t.Error("rsshub_save lacks saved")
	}

	// Every entry line carries its saved state; before saving everything reads 未收藏.
	res, _ = call(t, a, "tools.call", p(toolEntries, map[string]any{"limit": 50}))
	text := res["text"].(string)
	if !strings.Contains(text, "未收藏") || strings.Contains(text, "已收藏") {
		t.Fatalf("fresh entries: %s", text)
	}

	// describe is local: no request, a plain summary; it also checks the ids exist locally.
	res, err = call(t, a, "actions.describe", p(actSave, map[string]any{"entry_ids": []string{atomID}}))
	if err != nil || !strings.Contains(res["summary"].(string), "收藏 1 条条目") {
		t.Fatalf("describe save: %v %v", res, err)
	}
	res, err = call(t, a, "actions.describe", p(actSave, map[string]any{"entry_ids": []string{atomID, jsonID}}))
	if err != nil || !strings.Contains(res["summary"].(string), "收藏 2 条条目") {
		t.Fatalf("describe two ids: %v %v", res, err)
	}
	if _, err := call(t, a, "actions.describe", p(actSave, map[string]any{"entry_ids": []string{"f00000000-00000000"}})); err == nil || !strings.Contains(err.Error(), "没有条目") {
		t.Fatalf("describe unknown id: %v", err)
	}
	if totalRequests(f) != requestsBefore {
		t.Fatal("actions.describe reached the network")
	}

	// do saves once per request id, replays the same answer, and refuses different args on the same id.
	save := p(actSave, map[string]any{"entry_ids": []string{atomID}})
	res, err = call(t, a, "actions.do", save)
	if err != nil || !strings.Contains(res["text"].(string), "1 条标为已收藏") || !strings.Contains(res["text"].(string), "现在共 1 条收藏") {
		t.Fatalf("save do: %v %v", res, err)
	}
	again, err := call(t, a, "actions.do", save)
	if err != nil || again["text"] != res["text"] {
		t.Fatalf("save replay: %v %v vs %v", again, err, res)
	}
	diff := map[string]any{"contribution": connectorID, "name": actSave, "args": map[string]any{"entry_ids": []string{otherAtomID}}, "request_id": save["request_id"]}
	if _, err := call(t, a, "actions.do", diff); err == nil {
		t.Fatal("same request id with different entry_ids succeeded")
	}
	// A batch with one unknown id is refused whole: nothing is saved, and the count stays at one.
	if _, err := call(t, a, "actions.do", p(actSave, map[string]any{"entry_ids": []string{otherAtomID, "f00000000-00000000"}})); err == nil || !strings.Contains(err.Error(), "没找到") {
		t.Fatalf("mixed unknown batch: %v", err)
	}
	if a.feeds().saved() != 1 {
		t.Fatalf("mixed unknown batch changed saved count to %d", a.feeds().saved())
	}

	// saved_only filters; each entry still says 已收藏 / 未收藏.
	res, _ = call(t, a, "tools.call", p(toolEntries, map[string]any{"saved_only": true}))
	text = res["text"].(string)
	if !strings.Contains(text, "已收藏条目") || !strings.Contains(text, "：1 条") {
		t.Fatalf("saved_only entries: %s", text)
	}
	if !strings.Contains(text, atomID) || strings.Contains(text, otherAtomID) || strings.Contains(text, jsonID) {
		t.Fatalf("saved_only returned wrong entries: %s", text)
	}
	if !strings.Contains(text, "已收藏") || strings.Contains(text, "未收藏") {
		t.Fatalf("saved_only line lacks saved marker: %s", text)
	}
	res, _ = call(t, a, "tools.call", p(toolEntries, map[string]any{"entry_id": atomID}))
	if text = res["text"].(string); !strings.Contains(text, "已收藏") {
		t.Fatalf("single saved entry: %s", text)
	}
	res, _ = call(t, a, "tools.call", p(toolEntries, map[string]any{"feed_id": atom.ID, "limit": 50}))
	text = res["text"].(string)
	if !strings.Contains(text, "已收藏") || !strings.Contains(text, "未收藏") {
		t.Fatalf("feed entries should show both markers: %s", text)
	}

	// saved: false unsaves; saving a second entry updates the total.
	res, err = call(t, a, "actions.do", p(actSave, map[string]any{"entry_ids": []string{jsonID}}))
	if err != nil || !strings.Contains(res["text"].(string), "现在共 2 条收藏") {
		t.Fatalf("save second: %v %v", res, err)
	}
	res, err = call(t, a, "actions.do", p(actSave, map[string]any{"entry_ids": []string{atomID}, "saved": false}))
	if err != nil || !strings.Contains(res["text"].(string), "1 条取消收藏") || !strings.Contains(res["text"].(string), "现在共 1 条收藏") {
		t.Fatalf("unsave: %v %v", res, err)
	}
	res, _ = call(t, a, "tools.call", p(toolEntries, map[string]any{"saved_only": true}))
	if text = res["text"].(string); !strings.Contains(text, jsonID) || strings.Contains(text, atomID) {
		t.Fatalf("saved_only after unsave: %s", text)
	}

	// Strict validation.
	for name, args := range map[string]any{
		"missing ids":  map[string]any{},
		"empty ids":    map[string]any{"entry_ids": []string{}},
		"blank id":     map[string]any{"entry_ids": []string{" "}},
		"too many":     map[string]any{"entry_ids": make([]string, 201)},
		"bad saved":    map[string]any{"entry_ids": []string{atomID}, "saved": "yes"},
		"bad ids type": map[string]any{"entry_ids": "not-an-array"},
	} {
		if _, err := call(t, a, "actions.describe", p(actSave, args)); err == nil {
			t.Errorf("describe accepted %s", name)
		}
		if _, err := call(t, a, "actions.do", p(actSave, args)); err == nil {
			t.Errorf("do accepted %s", name)
		}
	}
	if _, err := call(t, a, "actions.do", p(actSave, map[string]any{"entry_ids": []string{"f00000000-00000000"}})); err == nil || !strings.Contains(err.Error(), "没有找到这些条目") {
		t.Fatalf("unknown id: %v", err)
	}
	if totalRequests(f) != requestsBefore {
		t.Fatalf("rsshub_save or describe made %d network requests", totalRequests(f)-requestsBefore)
	}
}

func TestConnectorSaveEndToEndOverProtocol(t *testing.T) {
	f := newFakeHub(t)
	cfg, _ := json.Marshal(config{InstanceURL: f.srv.URL, RefreshMinutes: 60})
	app := newApp(t.Logf)
	t.Cleanup(func() {
		app.mu.Lock()
		if app.cancel != nil {
			app.cancel()
		}
		app.mu.Unlock()
	})
	h := exttest.CheckConnectors(t, manifest, exttest.Serve(t, program(app)), cfg)
	callHost := func(method string, params map[string]any) (map[string]any, error) {
		var out map[string]any
		err := h.Call(method, params, &out)
		return out, err
	}
	p := func(name string, args any, req string) map[string]any {
		m := map[string]any{"contribution": connectorID, "name": name, "args": args}
		if req != "" {
			m["request_id"] = req
		}
		return m
	}

	// Subscribe over the connector protocol, then read the feed id and an entry id from the tools' own text.
	res, err := callHost("connector.actions.do", p(actSubscribe, map[string]any{"route": "/example/atom", "tag": "新闻"}, "e2e-sub"))
	if err != nil || !strings.Contains(res["text"].(string), "订阅了") {
		t.Fatalf("subscribe over protocol: %v %v", res, err)
	}
	res, err = callHost("connector.tools.call", p(toolFeeds, map[string]any{}, ""))
	if err != nil {
		t.Fatal(err)
	}
	feedMatch := regexp.MustCompile(`id (f[0-9a-f]{8})`).FindStringSubmatch(res["text"].(string))
	if len(feedMatch) != 2 {
		t.Fatalf("feed id not found in: %s", res["text"])
	}
	feedID := feedMatch[1]

	res, err = callHost("connector.tools.call", p(toolEntries, map[string]any{"feed_id": feedID, "limit": 5}, ""))
	if err != nil {
		t.Fatal(err)
	}
	entriesText := res["text"].(string)
	entryIDs := regexp.MustCompile(`（id (f[0-9a-f]{8}-[0-9a-f]{8})，未读，未收藏）`).FindAllStringSubmatch(entriesText, -1)
	if len(entryIDs) == 0 {
		t.Fatalf("no unsaved entry id in: %s", entriesText)
	}
	entryID := entryIDs[0][1]

	// Describe and do the local save; the hub's connector check runs the schema on list/describe answers.
	res, err = callHost("connector.actions.describe", p(actSave, map[string]any{"entry_ids": []string{entryID}}, ""))
	if err != nil || !strings.Contains(res["summary"].(string), "收藏 1 条条目") {
		t.Fatalf("describe over protocol: %v %v", res, err)
	}
	res, err = callHost("connector.actions.do", p(actSave, map[string]any{"entry_ids": []string{entryID}}, "e2e-save"))
	if err != nil || !strings.Contains(res["text"].(string), "1 条标为已收藏") || !strings.Contains(res["text"].(string), "现在共 1 条收藏") {
		t.Fatalf("save over protocol: %v %v", res, err)
	}

	res, err = callHost("connector.tools.call", p(toolEntries, map[string]any{"saved_only": true}, ""))
	if err != nil {
		t.Fatal(err)
	}
	text := res["text"].(string)
	if !strings.Contains(text, "已收藏条目") || !strings.Contains(text, entryID) || !strings.Contains(text, "已收藏") || strings.Contains(text, "未收藏") {
		t.Fatalf("saved_only over protocol: %s", text)
	}
	res, err = callHost("connector.tools.call", p(toolEntries, map[string]any{"feed_id": feedID, "limit": 5}, ""))
	if err != nil {
		t.Fatal(err)
	}
	text = res["text"].(string)
	if !strings.Contains(text, "已收藏") || !strings.Contains(text, "未收藏") {
		t.Fatalf("all entries over protocol: %s", text)
	}

	res, err = callHost("connector.actions.do", p(actSave, map[string]any{"entry_ids": []string{entryID}, "saved": false}, "e2e-unsave"))
	if err != nil || !strings.Contains(res["text"].(string), "1 条取消收藏") || !strings.Contains(res["text"].(string), "现在共 0 条收藏") {
		t.Fatalf("unsave over protocol: %v %v", res, err)
	}
	if _, err := callHost("connector.actions.do", p(actSave, map[string]any{}, "e2e-bad")); err == nil || !strings.Contains(err.Error(), "entry_ids") {
		t.Fatalf("invalid save over protocol: %v", err)
	}
}

// --- concurrency ---

func TestConcurrentSavedSearchAndMarkReadAreRaceFree(t *testing.T) {
	s, dir := newTestStore(t)
	now := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	var feedIDs []string
	for i := range 2 {
		f, _, err := s.add(fmt.Sprintf("/example/race/%d", i), fmt.Sprintf("Race %d", i), "", now)
		if err != nil {
			t.Fatal(err)
		}
		feedIDs = append(feedIDs, f.ID)
		parsed := makeParsed(fmt.Sprintf("r%d", i), 20, now, time.Minute)
		for j := range parsed {
			parsed[j].Title += " Go 并发"
		}
		s.update(f.ID, nil, &parsedFeed{Entries: parsed}, nil, now)
	}
	var ids []string
	for _, f := range s.list() {
		for _, e := range f.Entries {
			ids = append(ids, e.ID)
		}
	}
	var wg sync.WaitGroup
	start := make(chan struct{})
	errs := make(chan error, 8)
	for g := range 8 {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			<-start
			rng := rand.New(rand.NewSource(int64(g) + 1))
			for i := range 40 {
				switch rng.Intn(6) {
				case 0:
					if _, err := s.setSaved([]string{ids[rng.Intn(len(ids))]}, rng.Intn(2) == 0); err != nil && !strings.Contains(err.Error(), "没有找到这些条目") {
						errs <- err
						return
					}
				case 1:
					if _, err := s.markRead("", []string{ids[rng.Intn(len(ids))]}, false, rng.Intn(2) == 0); err != nil && !strings.Contains(err.Error(), "没有找到这些条目") {
						errs <- err
						return
					}
				case 2:
					if _, err := s.markRead(feedIDs[rng.Intn(len(feedIDs))], nil, false, rng.Intn(2) == 0); err != nil {
						errs <- err
						return
					}
				case 3:
					_, _ = s.entries(entryFilter{Query: "go 并发", SavedOnly: rng.Intn(2) == 0, UnreadOnly: rng.Intn(2) == 0, Limit: 10})
				case 4:
					_ = s.update(feedIDs[rng.Intn(len(feedIDs))], nil, &parsedFeed{Entries: makeParsed(fmt.Sprintf("u%d-%d", g, i), 5, now.Add(time.Duration(i)*time.Second), time.Second)}, nil, now)
				case 5:
					_ = s.list()
					_, _ = s.get(feedIDs[0])
					_ = s.saved()
					_ = s.unread()
				}
			}
		}(g)
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent store op: %v", err)
	}
	checkStoreInvariants(t, s)
	reopened := openStore(dir, t.Logf)
	checkStoreInvariants(t, reopened)
	if reopened.saved() != s.saved() || reopened.unread() != s.unread() {
		t.Fatalf("reopened differs: saved %d/%d unread %d/%d", reopened.saved(), s.saved(), reopened.unread(), s.unread())
	}

	// Concurrent page actions: every returned view still passes the view check, and no store race is reported.
	a, _, _ := testApp(t, nil, config{}, "")
	st := a.feeds()
	for i := range 2 {
		f, _, err := st.add(fmt.Sprintf("/example/page/%d", i), fmt.Sprintf("Page %d", i), "分组", now)
		if err != nil {
			t.Fatal(err)
		}
		st.update(f.ID, nil, &parsedFeed{Entries: makeParsed(fmt.Sprintf("p%d", i), 15, now, time.Minute)}, nil, now)
	}
	pageFeeds := st.list()
	var pageIDs []string
	for _, f := range pageFeeds {
		for _, e := range f.Entries {
			pageIDs = append(pageIDs, e.ID)
		}
	}
	type pageResult struct {
		view  *wire.View
		toast string
	}
	results := make(chan pageResult, 8*20)
	pageStart := make(chan struct{})
	var pageWG sync.WaitGroup
	for g := range 8 {
		pageWG.Add(1)
		go func(g int) {
			defer pageWG.Done()
			<-pageStart
			rng := rand.New(rand.NewSource(int64(g) + 100))
			state := ""
			for i := range 20 {
				var req *ext.UIRequest
				switch (g + i) % 6 {
				case 0:
					req = uiRequest(4, "search", state, map[string]string{"q": "Go 并发"})
				case 1:
					req = uiRequest(4, "only_unread", state, map[string]string{"filter": []string{"all", filterUnread, filterSaved}[rng.Intn(3)]})
				case 2:
					req = uiRequest(4, "save:"+pageIDs[rng.Intn(len(pageIDs))], state, nil)
				case 3:
					req = uiRequest(4, "unsave:"+pageIDs[rng.Intn(len(pageIDs))], state, nil)
				case 4:
					req = uiRequest(4, "read:"+pageFeeds[rng.Intn(len(pageFeeds))].ID, state, nil)
				case 5:
					req = uiRequest(4, "", state, nil)
				}
				var res *wire.ActionResult
				var err error
				if req.Action == "" {
					v, rerr := a.render(context.Background(), req)
					if rerr != nil {
						results <- pageResult{}
						continue
					}
					res, err = &wire.ActionResult{View: v}, nil
				} else {
					res, err = a.action(context.Background(), req)
				}
				if err != nil || res == nil || res.View == nil {
					results <- pageResult{}
					continue
				}
				if req.Action != "" {
					state = res.View.State
				}
				results <- pageResult{view: res.View, toast: res.Toast}
			}
		}(g)
	}
	close(pageStart)
	pageWG.Wait()
	close(results)
	seen := 0
	for r := range results {
		if r.view == nil {
			t.Fatal("page render or action failed concurrently")
		}
		checkView(t, r.view)
		if n := viewItemCount(r.view); n > wire.ItemsMost {
			t.Fatalf("concurrent view has %d components", n)
		}
		seen++
	}
	if seen != 8*20 {
		t.Fatalf("got %d page results, want %d", seen, 8*20)
	}
	checkStoreInvariants(t, st)
}

func TestTamperedPageStateStaysBoundedAndPassesCheckView(t *testing.T) {
	f := newFakeHub(t)
	a, _, dir := testApp(t, f, config{}, "")
	ctx := context.Background()
	if _, _, _, err := a.subscribe(ctx, "/github/issue/example/repo", "", ""); err != nil {
		t.Fatal(err)
	}
	gh, _ := a.feeds().bySource("/github/issue/example/repo")
	entryID := gh.Entries[0].ID
	huge := strings.Repeat("x", 20000)

	// A tampered state pairing a real entry with an oversized feed id must not push the encoded state over the
	// view limit.
	v, err := a.render(ctx, uiRequest(4, "", `{"e":"`+entryID+`","f":"`+huge+`"}`, nil))
	if err != nil {
		t.Fatal(err)
	}
	raw := checkView(t, v)
	if len(v.State) > 4096 || strings.Contains(raw, huge) || strings.Contains(raw, dir) {
		t.Fatalf("entry state not bounded: %d bytes", len(v.State))
	}

	// The same with a preview cached in memory: the huge feed id would otherwise ride along with p.
	prev := &preview{Source: "/example/atom", Link: f.srv.URL + "/example/atom",
		At: time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC), Feed: &parsedFeed{Title: "Preview"}}
	a.keepPreview(prev)
	v, err = a.render(ctx, uiRequest(4, "", `{"p":"/example/atom","f":"`+huge+`"}`, nil))
	if err != nil {
		t.Fatal(err)
	}
	raw = checkView(t, v)
	if len(v.State) > 4096 || strings.Contains(raw, huge) || strings.Contains(raw, dir) {
		t.Fatalf("preview state not bounded: %d bytes", len(v.State))
	}
}

func TestLegacyOnlyUnreadStateAndCyclingButton(t *testing.T) {
	f := newFakeHub(t)
	a, _, _ := testApp(t, f, config{}, "")
	ctx := context.Background()
	for _, src := range []string{"/github/issue/example/repo", "/example/atom"} {
		if _, _, _, err := a.subscribe(ctx, src, "", ""); err != nil {
			t.Fatal(err)
		}
	}
	// UI version 1 has no segmented control: one button cycles 全部 -> 未读 -> 已收藏 -> 全部.
	state := ""
	wantFilters := []string{filterUnread, filterSaved, ""}
	wantTitles := []string{"只看已收藏", "看全部", "只看未读"}
	for i := range 3 {
		res, err := a.action(ctx, uiRequest(1, "only_unread", state, nil))
		if err != nil {
			t.Fatal(err)
		}
		checkView(t, res.View)
		st := decodePageState(t, res.View.State)
		if st.Filter != wantFilters[i] || st.Unread != (wantFilters[i] == filterUnread) {
			t.Fatalf("cycle %d: state %+v, want filter %q", i, st, wantFilters[i])
		}
		if _, ok := findButton(res.View, wantTitles[i]); !ok {
			t.Fatalf("cycle %d: no button %q", i, wantTitles[i])
		}
		state = res.View.State
	}
	// A state saved by an older build ({"u":true}) still opens as 未读, and a no-values toggle moves on to 已收藏.
	v, err := a.render(ctx, uiRequest(4, "", `{"u":true}`, nil))
	if err != nil {
		t.Fatal(err)
	}
	raw := checkView(t, v)
	if !strings.Contains(raw, `"value":"unread"`) || !strings.Contains(raw, "未读文章") {
		t.Fatalf("old u:true state: %s", raw)
	}
	res, _ := a.action(ctx, uiRequest(4, "only_unread", `{"u":true}`, nil))
	checkView(t, res.View)
	if st := decodePageState(t, res.View.State); st.Filter != filterSaved {
		t.Fatalf("legacy toggle from unread: %+v", st)
	}
}

func TestFeedPageSearchFilterAndBackState(t *testing.T) {
	f := newFakeHub(t)
	a, _, _ := testApp(t, f, config{}, "")
	ctx := context.Background()
	for _, src := range []string{"/github/issue/example/repo", "/example/atom"} {
		if _, _, _, err := a.subscribe(ctx, src, "", ""); err != nil {
			t.Fatal(err)
		}
	}
	gh, _ := a.feeds().bySource("/github/issue/example/repo")
	savedID := gh.Entries[0].ID
	res, _ := a.action(ctx, uiRequest(4, "save:"+savedID, "", nil))
	if res.Toast != "收藏了" {
		t.Fatalf("save toast %q", res.Toast)
	}
	res, _ = a.action(ctx, uiRequest(4, "feed:"+gh.ID, "", nil))
	raw := checkView(t, res.View)
	if !strings.Contains(raw, "Second issue") || !strings.Contains(raw, "First issue") {
		t.Fatalf("feed all: %s", raw)
	}

	// Search inside one feed: case-insensitive, with a footer for the match count.
	res, _ = a.action(ctx, uiRequest(4, "search", res.View.State, map[string]string{"q": "FIRST"}))
	raw = checkView(t, res.View)
	if !strings.Contains(raw, "First issue") || strings.Contains(raw, "Second issue") || !strings.Contains(raw, "找到 1 篇") {
		t.Fatalf("feed search hit: %s", raw)
	}
	if st := decodePageState(t, res.View.State); st.Query != "FIRST" || st.Feed != gh.ID {
		t.Fatalf("feed search state: %+v", st)
	}

	// A miss under the 已收藏 filter: the empty state says clearing removes the word, not the filter.
	res, _ = a.action(ctx, uiRequest(4, "only_unread", res.View.State, map[string]string{"filter": filterSaved}))
	res, _ = a.action(ctx, uiRequest(4, "search", res.View.State, map[string]string{"q": "no-such"}))
	raw = checkView(t, res.View)
	if !strings.Contains(raw, "没有找到相关的文章") || !strings.Contains(raw, "去掉搜索词") {
		t.Fatalf("feed search miss: %s", raw)
	}

	// Saved filter with a hit, then open the entry and come back: query and filter stay on the feed page.
	res, _ = a.action(ctx, uiRequest(4, "search", res.View.State, map[string]string{"q": "second"}))
	raw = checkView(t, res.View)
	if !strings.Contains(raw, "Second issue") || strings.Contains(raw, "First issue") || !strings.Contains(raw, `"value":"saved"`) {
		t.Fatalf("feed saved search: %s", raw)
	}
	res, _ = a.action(ctx, uiRequest(4, "entry:"+savedID, res.View.State, nil))
	checkView(t, res.View)
	res, _ = a.action(ctx, uiRequest(4, "back", res.View.State, nil))
	raw = checkView(t, res.View)
	st := decodePageState(t, res.View.State)
	if st.Feed != gh.ID || st.Filter != filterSaved || st.Query != "second" || !strings.Contains(raw, `"value":"second"`) {
		t.Fatalf("feed back state: %+v %s", st, raw)
	}

	// Clearing the word leaves the saved filter; unsaving empties the saved list with its own message.
	res, _ = a.action(ctx, uiRequest(4, "clear_search", res.View.State, nil))
	raw = checkView(t, res.View)
	if !strings.Contains(raw, "Second issue") || strings.Contains(raw, "First issue") || !strings.Contains(raw, "收藏 1 篇") {
		t.Fatalf("feed saved filter: %s", raw)
	}
	res, _ = a.action(ctx, uiRequest(4, "unsave:"+savedID, res.View.State, nil))
	raw = checkView(t, res.View)
	if !strings.Contains(raw, "这个网站还没有收藏的文章") || strings.Contains(raw, "Second issue") {
		t.Fatalf("feed saved empty: %s", raw)
	}
	res, _ = a.action(ctx, uiRequest(4, "clear_search", res.View.State, nil))
	if res.Toast != "" {
		t.Fatalf("clear with no query toast %q", res.Toast)
	}
	checkView(t, res.View)
}

func TestPageSaveToastsAndCapError(t *testing.T) {
	f := newFakeHub(t)
	a, _, dir := testApp(t, f, config{}, "")
	ctx := context.Background()
	if _, _, _, err := a.subscribe(ctx, "/github/issue/example/repo", "", ""); err != nil {
		t.Fatal(err)
	}
	gh, _ := a.feeds().bySource("/github/issue/example/repo")
	id := gh.Entries[0].ID

	res, _ := a.action(ctx, uiRequest(4, "save:"+id, "", nil))
	if res.Toast != "收藏了" {
		t.Fatalf("first save toast %q", res.Toast)
	}
	res, _ = a.action(ctx, uiRequest(4, "save:"+id, res.View.State, nil))
	if res.Toast != "已经在收藏里了" {
		t.Fatalf("second save toast %q", res.Toast)
	}
	res, _ = a.action(ctx, uiRequest(4, "unsave:"+id, res.View.State, nil))
	if res.Toast != "取消收藏了" {
		t.Fatalf("unsave toast %q", res.Toast)
	}
	res, _ = a.action(ctx, uiRequest(4, "unsave:"+id, res.View.State, nil))
	if res.Toast != "本来就没收藏" {
		t.Fatalf("second unsave toast %q", res.Toast)
	}
	for _, act := range []string{"save:f00000000-00000000", "unsave:f00000000-00000000"} {
		res, _ = a.action(ctx, uiRequest(4, act, "", nil))
		if res.Toast != "没有找到这篇文章" {
			t.Fatalf("%s toast %q", act, res.Toast)
		}
		checkView(t, res.View)
	}
	res, _ = a.action(ctx, uiRequest(4, "clear_search", "", nil))
	if res.Toast != "" {
		t.Fatalf("clear empty toast %q", res.Toast)
	}

	// A feed loaded from disk with 100 saved entries and one unsaved entry: saving the extra one hits the per-feed
	// cap with a plain toast, changes nothing, and leaks no host path.
	now := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	capDir := t.TempDir()
	cf := &feed{ID: "f0000000c", Source: "/example/cap", Title: "Cap", Added: now}
	for i := range savedMostPerFeed + 1 {
		cf.Entries = append(cf.Entries, entry{
			ID: fmt.Sprintf("f0000000c-%08x", i), Key: fmt.Sprintf("cap-%d", i), Title: fmt.Sprintf("Cap %d", i),
			Published: now.Add(time.Duration(i) * time.Minute), Saved: i < savedMostPerFeed,
		})
	}
	rawJSON, err := json.Marshal(diskState{Version: 1, Feeds: []*feed{cf}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(capDir, stateFile), rawJSON, 0o600); err != nil {
		t.Fatal(err)
	}
	a.store = openStore(capDir, t.Logf)
	extraID := cf.Entries[savedMostPerFeed].ID
	res, _ = a.action(ctx, uiRequest(4, "save:"+extraID, "", nil))
	raw := checkView(t, res.View)
	if !strings.Contains(res.Toast, strconv.Itoa(savedMostPerFeed)) || !strings.Contains(res.Toast, "收藏") {
		t.Fatalf("cap toast %q", res.Toast)
	}
	if strings.Contains(res.Toast, capDir) || strings.Contains(raw, capDir) || strings.Contains(res.Toast, dir) {
		t.Fatal("cap toast leaked a host path")
	}
	if _, e, ok := a.feeds().entryByID(extraID); !ok || e.Saved {
		t.Fatal("cap rejection still saved the entry")
	}
	if a.feeds().saved() != savedMostPerFeed {
		t.Fatalf("saved = %d", a.feeds().saved())
	}
}

func TestMarkReadWithFeedAndIdsOnlyTouchesThatFeed(t *testing.T) {
	s, _ := newTestStore(t)
	now := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	fa, _, _ := s.add("/example/a", "A", "", now)
	fb, _, _ := s.add("/example/b", "B", "", now)
	s.update(fa.ID, nil, &parsedFeed{Entries: makeParsed("a", 3, now, time.Minute)}, nil, now)
	s.update(fb.ID, nil, &parsedFeed{Entries: makeParsed("b", 3, now, time.Minute)}, nil, now)
	ga, _ := s.get(fa.ID)
	gb, _ := s.get(fb.ID)
	n, err := s.markRead(fa.ID, []string{ga.Entries[0].ID, gb.Entries[0].ID}, false, true)
	if err != nil || n != 1 {
		t.Fatalf("mark: n=%d err=%v", n, err)
	}
	if _, e, _ := s.entryByID(ga.Entries[0].ID); !e.Read {
		t.Fatal("feed A entry not read")
	}
	if _, e, _ := s.entryByID(gb.Entries[0].ID); e.Read {
		t.Fatal("feed B entry changed")
	}
	if _, e, _ := s.entryByID(ga.Entries[1].ID); e.Read {
		t.Fatal("feed A unnamed entry changed")
	}
	if _, err := s.markRead(fa.ID, []string{gb.Entries[1].ID}, false, true); err == nil || !strings.Contains(err.Error(), "没有找到这些条目") {
		t.Fatalf("foreign-only ids: %v", err)
	}
	if _, e, _ := s.entryByID(gb.Entries[1].ID); e.Read {
		t.Fatal("foreign entry changed on error")
	}
}

func TestSetSavedRejectsPartialUnknownBatchAndCapsTieOrder(t *testing.T) {
	s, _ := newTestStore(t)
	now := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	f, _, _ := s.add("/example/partial", "Partial", "", now)
	s.update(f.ID, nil, &parsedFeed{Entries: makeParsed("p", 2, now, time.Minute)}, nil, now)
	g, _ := s.get(f.ID)
	valid := g.Entries[0].ID
	if n, err := s.setSaved([]string{valid, "f00000000-00000000"}, true); err == nil || n != 0 || !strings.Contains(err.Error(), "没找到") {
		t.Fatalf("partial unknown batch: n=%d err=%v", n, err)
	}
	if s.saved() != 0 {
		t.Fatalf("partial batch changed saved count: %d", s.saved())
	}
	if _, e, _ := s.entryByID(valid); e.Saved {
		t.Fatal("partial batch saved a valid id")
	}

	// Load-time cap normalization breaks equal-time ties by stored order, deterministically.
	dir := t.TempDir()
	tie := &feed{ID: "f0000000d", Source: "/example/tie", Added: now}
	for i := range savedMostPerFeed + 1 {
		tie.Entries = append(tie.Entries, entry{
			ID: fmt.Sprintf("f0000000d-%08x", i), Key: fmt.Sprintf("t-%d", i), Title: fmt.Sprintf("T %d", i),
			Published: now, Saved: true,
		})
	}
	raw, err := json.Marshal(diskState{Version: 1, Feeds: []*feed{tie}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, stateFile), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, store := range []*store{openStore(dir, t.Logf), openStore(dir, t.Logf)} {
		got, _ := store.get(tie.ID)
		if got.saved() != savedMostPerFeed {
			t.Fatalf("tie saved = %d", got.saved())
		}
		for i, e := range got.Entries {
			if e.Saved != (i < savedMostPerFeed) {
				t.Fatalf("tie entry %d saved=%v, want %v", i, e.Saved, i < savedMostPerFeed)
			}
		}
	}
}

func TestSavedMarkerSurvivesLongFeedNameClip(t *testing.T) {
	longSource := "https://example.com/" + strings.Repeat("a", 900)
	f := feed{ID: "f0000000e", Source: longSource}
	e := entry{ID: f.ID + "-11111111", Key: "k", Title: "长源文章", Summary: strings.Repeat("摘", 200), Saved: true, Read: true}
	row := entryRow(e, f.name(), time.UTC)
	if !strings.HasPrefix(row.Subtitle, "已收藏") {
		t.Fatalf("row subtitle lost the saved marker: %q", row.Subtitle)
	}
	secs := entrySection(f, e, time.UTC)
	if len(secs) == 0 || len(secs[0].Items) == 0 || !strings.HasPrefix(secs[0].Items[0].Text, "已收藏") {
		t.Fatalf("entry meta lost the saved marker: %+v", secs)
	}
}

func TestFullySavedFeedStaysBoundedAndReportsNewKeys(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	f := &feed{ID: "f0000000f", Source: "/example/full", Title: "Full", Added: now}
	for i := range entriesMost {
		f.Entries = append(f.Entries, entry{
			ID: fmt.Sprintf("%s-%08x", f.ID, i), Key: fmt.Sprintf("k-%d", i), Title: fmt.Sprintf("Saved %d", i),
			Published: now.Add(time.Duration(i) * time.Minute), Saved: true,
		})
	}
	raw, err := json.Marshal(diskState{Version: 1, Feeds: []*feed{f}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, stateFile), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	s := openStore(dir, t.Logf)
	fresh := makeParsed("fresh", 5, now.Add(10*time.Hour), time.Minute)
	if added := s.update(f.ID, nil, &parsedFeed{Title: "Full", Entries: fresh}, nil, now.Add(11*time.Hour)); added != 0 {
		t.Fatalf("fully saved refresh reported %d kept new entries, want 0", added)
	}
	got, _ := s.get(f.ID)
	if len(got.Entries) != entriesMost || got.saved() != entriesMost {
		t.Fatalf("fully saved feed: len=%d saved=%d, want %d/%d", len(got.Entries), got.saved(), entriesMost, entriesMost)
	}
	for _, e := range got.Entries {
		if !e.Saved {
			t.Fatalf("saved entry %s was evicted by new entries", e.ID)
		}
	}
	if _, ok := entryByKey(got, "fresh-4"); ok {
		t.Fatal("a new entry slipped past the entriesMost bound")
	}
	// Once one slot is freed, the next refresh keeps the newest new entry alongside the saved ones.
	if n, err := s.setSaved([]string{got.Entries[0].ID}, false); err != nil || n != 1 {
		t.Fatalf("unsave: %d %v", n, err)
	}
	if added := s.update(f.ID, nil, &parsedFeed{Title: "Full", Entries: fresh}, nil, now.Add(12*time.Hour)); added != 1 {
		t.Fatalf("refresh with one free slot reported %d kept new entries, want 1", added)
	}
	got, _ = s.get(f.ID)
	if len(got.Entries) != entriesMost || got.saved() != entriesMost-1 {
		t.Fatalf("after freeing a slot: len=%d saved=%d", len(got.Entries), got.saved())
	}
	if e, ok := entryByKey(got, "fresh-4"); !ok || e.Saved || e.Read {
		t.Fatalf("newest new entry after freeing a slot: %+v ok=%v", e, ok)
	}
	checkStoreInvariants(t, s)
}

func TestSetSavedNotFoundMapsToPlainPageToast(t *testing.T) {
	s, _ := newTestStore(t)
	_, err := s.setSaved([]string{"f00000000-00000000"}, true)
	if !errors.Is(err, errEntryNotFound) || !strings.Contains(err.Error(), "没有找到这些条目") {
		t.Fatalf("single not-found error: %v", err)
	}
	if got := saveErrorToast(err); got != "没有找到这篇文章" {
		t.Fatalf("single not-found toast %q", got)
	}
	now := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	f, _, err := s.add("/example/notfound", "NF", "", now)
	if err != nil {
		t.Fatal(err)
	}
	s.update(f.ID, nil, &parsedFeed{Entries: makeParsed("nf", 1, now, time.Minute)}, nil, now)
	g, _ := s.get(f.ID)
	_, err = s.setSaved([]string{g.Entries[0].ID, "f00000000-00000000"}, true)
	if !errors.Is(err, errEntryNotFound) || !strings.Contains(err.Error(), "没找到") {
		t.Fatalf("partial not-found error: %v", err)
	}
	if got := saveErrorToast(err); got != "没有找到这篇文章" {
		t.Fatalf("partial not-found toast %q", got)
	}
	// Other save failures keep their own plain words instead of the not-found message.
	if got := saveErrorToast(errors.New("每个网站最多收藏 100 篇，先取消一些收藏")); got != "每个网站最多收藏 100 篇，先取消一些收藏" {
		t.Fatalf("cap error toast %q", got)
	}
	if got := saveErrorToast(errors.New("收藏没保存上，过一会儿再试")); got != "收藏没保存上，过一会儿再试" {
		t.Fatalf("write error toast %q", got)
	}
}

func TestOverlongQueryTruncatesToPurePrefix(t *testing.T) {
	// A pure-prefix cut: no ellipsis is ever added, and a cut that exposes a trailing space trims it.
	if got := truncateRunes("ab cd", 3); got != "ab" {
		t.Fatalf("truncateRunes(ab cd, 3) = %q, want ab", got)
	}
	if got := truncateRunes("中文测试", 2); got != "中文" {
		t.Fatalf("truncateRunes(中文测试, 2) = %q, want 中文", got)
	}
	if got := truncateRunes("ab", 5); got != "ab" {
		t.Fatalf("truncateRunes(ab, 5) = %q, want ab", got)
	}
	if got := truncateRunes("abc", 0); got != "" {
		t.Fatalf("truncateRunes(abc, 0) = %q, want empty", got)
	}

	// 120 runes mixing Chinese, ASCII, and 4-byte UTF-8; the overlong query starts with exactly this prefix.
	prefix := strings.Repeat("中", 40) + strings.Repeat("aB", 20) + "Go并发🚀" + strings.Repeat("字", 35)
	if got := utf8.RuneCountInString(prefix); got != searchQueryMost {
		t.Fatalf("prefix has %d runes, want %d", got, searchQueryMost)
	}
	over := prefix + strings.Repeat("后", 10) + "TAIL"
	if utf8.RuneCountInString(over) <= searchQueryMost {
		t.Fatalf("overlong query has only %d runes", utf8.RuneCountInString(over))
	}

	got := sanitizeQuery(over)
	if got != prefix || strings.ContainsRune(got, '…') || utf8.RuneCountInString(got) != searchQueryMost {
		t.Fatalf("sanitizeQuery(over) = %q (len %d), want the 120-rune prefix without an ellipsis", got, utf8.RuneCountInString(got))
	}

	a, _, _ := testApp(t, nil, config{}, "")
	st := a.feeds()
	now := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	f, _, err := st.add("/example/prefix", "Prefix", "", now)
	if err != nil {
		t.Fatal(err)
	}
	st.update(f.ID, nil, &parsedFeed{Entries: []parsedEntry{{
		Key: "long-prefix", Title: prefix, Summary: "长前缀文章", Content: "正文", Published: now,
	}}}, nil, now)
	g, _ := st.get(f.ID)
	entryID := g.Entries[0].ID

	// The rsshub_entries tool truncates the overlong query to the prefix and still finds the article.
	seq := 0
	p := func(name string, args any) map[string]any {
		seq++
		return map[string]any{"contribution": connectorID, "name": name, "args": args, "request_id": fmt.Sprintf("req-prefix-%d", seq)}
	}
	res, err := call(t, a, "tools.call", p(toolEntries, map[string]any{"query": over, "limit": 5}))
	if err != nil {
		t.Fatal(err)
	}
	text := res["text"].(string)
	if !strings.Contains(text, "：1 条") || !strings.Contains(text, entryID) || !strings.Contains(text, prefix) {
		t.Fatalf("rsshub_entries did not match the prefix article: %s", text)
	}

	// A restored page state with the overlong query is truncated to the same prefix and lists the article.
	state := ext.EncodeState(pageState{Query: over})
	v, err := a.render(context.Background(), uiRequest(4, "", state, nil))
	if err != nil {
		t.Fatal(err)
	}
	raw := checkView(t, v)
	if !strings.Contains(raw, prefix) || !strings.Contains(raw, "找到 1 篇") {
		t.Fatalf("restored overlong query page: %s", raw)
	}
	if st := readState(uiRequest(4, "", state, nil)); st.Query != prefix || strings.ContainsRune(st.Query, '…') {
		t.Fatalf("restored state query = %q", st.Query)
	}
	foundField := false
	for _, sec := range v.Sections {
		for _, c := range sec.Items {
			if c.Type == wire.ComponentField && c.Name == "q" {
				foundField = true
				if c.Value != prefix || strings.ContainsRune(c.Value, '…') {
					t.Fatalf("restored search field = %q, want the exact prefix", c.Value)
				}
			}
			if c.Type == wire.ComponentRow && c.Title == prefix && strings.ContainsRune(c.Title, '…') {
				t.Fatalf("restored row title carries an ellipsis: %q", c.Title)
			}
		}
	}
	if !foundField {
		t.Fatal("restored page has no search field")
	}

	// The page form still refuses an overlong word the user typed, with the same message as before.
	if _, err := cleanQuery(over); err == nil || !strings.Contains(err.Error(), strconv.Itoa(searchQueryMost)) {
		t.Fatalf("cleanQuery(over) error = %v, want the 120-character refusal", err)
	}
}
