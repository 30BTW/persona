package kb

import (
	"fmt"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// sourceCatalogFixture writes n pull-request chats with a source URL and one project linking the first of them.
func sourceCatalogFixture(t testing.TB, n int) *Engine {
	t.Helper()
	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	e := &Engine{Store: st, Logf: func(string, ...any) {}}
	now := time.Now().UTC().Truncate(time.Second)
	for i := range n {
		cid := fmt.Sprintf("chat-%d", i)
		c := &Chat{ID: cid, Source: "chat", SourceID: cid, Kind: "pr", Name: fmt.Sprintf("PR %d", i),
			SourceURL: fmt.Sprintf("https://example.com/org/repo/pull/%d", i+1), State: "open", StateAt: now,
			LastAt: now, OneLine: strings.Repeat("n", 512), People: []string{"alice", "bob"}}
		if err := st.PutChat(c); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.PutProject(&Project{Slug: "example", Name: "Example", Chats: []string{"chat-0"},
		SourceURLs: []string{"https://example.com/org/repo/pull/2"}}); err != nil {
		t.Fatal(err)
	}
	return e
}

// A scan of every chat larger than the metadata cache's byte budget neither reads the files again nor evicts the
// cache on the next scan: the regression behind #39854's 32 MiB cap, where every scan decoded every meta.json.
func TestChatFactsScanDoesNotThrashMetaCache(t *testing.T) {
	e := sourceCatalogFixture(t, 300)
	st := e.Store
	st.SetMetaCacheBytes(4096) // far below the 300 chats' working set
	if p, ok := st.Project("example"); !ok || p.Slug != "example" {
		t.Fatal("project missing")
	}
	st.meta.mu.Lock()
	residentBefore := len(st.meta.entries)
	st.meta.mu.Unlock()
	if got := len(st.allChatSourceFacts()); got != 300 {
		t.Fatalf("first scan = %d facts, want 300", got)
	}
	reads, metaMisses := st.chatFactsIdx.misses.Load(), st.meta.misses.Load()
	for range 3 {
		if got := len(st.allChatSourceFacts()); got != 300 {
			t.Fatalf("repeat scan = %d facts, want 300", got)
		}
	}
	if got := st.chatFactsIdx.misses.Load(); got != reads {
		t.Fatalf("repeat scans decoded %d meta.json files, want 0", got-reads)
	}
	if got := st.meta.misses.Load(); got != metaMisses {
		t.Fatalf("repeat scans missed metaCache %d times, want 0", got-metaMisses)
	}
	st.meta.mu.Lock()
	residentAfter := len(st.meta.entries)
	st.meta.mu.Unlock()
	if residentAfter > residentBefore {
		t.Fatalf("chat scan inserted into metaCache: %d -> %d entries", residentBefore, residentAfter)
	}
	// The project read before the scan is still a hit: the scan did not push it out.
	misses := st.meta.misses.Load()
	if _, ok := st.Project("example"); !ok {
		t.Fatal("project missing after scan")
	}
	if got := st.meta.misses.Load(); got != misses {
		t.Fatal("chat scan evicted the project's metaCache entry")
	}

	// A changed chat file is read again; a removed one leaves the scan.
	c, _ := st.Chat("chat-1")
	c.State = "merged"
	if err := st.PutChat(c); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(st.path(KindChat, "chat-2")); err != nil {
		t.Fatal(err)
	}
	facts := st.allChatSourceFacts()
	if len(facts) != 299 {
		t.Fatalf("after delete = %d facts, want 299", len(facts))
	}
	for _, f := range facts {
		if f.id == "chat-1" && f.state != "merged" {
			t.Fatalf("chat-1 state = %q, want merged", f.state)
		}
	}
}

// The source catalog is built once across calls, rebuilt at once after an in-process write or delete, and within the
// TTL after a file changed behind the store's back.
func TestSourceCatalogCacheHitAndInvalidation(t *testing.T) {
	e := sourceCatalogFixture(t, 50)
	st := e.Store
	var clock atomic.Int64
	clock.Store(time.Now().UnixNano())
	st.sources.now = func() time.Time { return time.Unix(0, clock.Load()) }
	state := func(id string) string { return e.sourceCatalog()[id].DeliveryState }
	const pr2 = "https://example.com/org/repo/pull/2"
	key, _ := canonicalSourceURL(pr2)

	if got := state(key); got != "open" {
		t.Fatalf("state = %q, want open", got)
	}
	for range 10 {
		_ = e.sourceCatalog()
		project, _ := st.Project("example")
		if sources := e.projectSources(project, e.projectSourceLookup()); len(sources) != 2 {
			t.Fatalf("sources = %+v", sources)
		}
	}
	if got := st.sources.builds.Load(); got != 1 {
		t.Fatalf("catalog built %d times across calls, want 1", got)
	}
	if allocs := testing.AllocsPerRun(100, func() { _ = e.sourceCatalog() }); allocs > 0 {
		t.Fatalf("cached catalog read allocates %.0f times, want 0", allocs)
	}

	// An in-process write invalidates at once.
	c, _ := st.Chat("chat-1")
	c.State = "merged"
	if err := st.PutChat(c); err != nil {
		t.Fatal(err)
	}
	if got := state(key); got != "merged" {
		t.Fatalf("after write state = %q, want merged", got)
	}
	if got := st.sources.builds.Load(); got != 2 {
		t.Fatalf("builds after write = %d, want 2", got)
	}

	// A file written behind the store's back is seen once the TTL passes, and not rebuilt before.
	c.State = "closed"
	if err := writeJSON(st.path(KindChat, "chat-1", "meta.json"), c); err != nil {
		t.Fatal(err)
	}
	clock.Add(int64(sourceCatalogTTL / 2))
	if got := state(key); got != "merged" {
		t.Fatalf("within TTL state = %q, want the cached merged", got)
	}
	clock.Add(int64(sourceCatalogTTL))
	if got := state(key); got != "closed" {
		t.Fatalf("after TTL state = %q, want closed", got)
	}

	// A forgotten chat leaves the catalog at once.
	if err := os.RemoveAll(st.path(KindChat, "chat-1")); err != nil {
		t.Fatal(err)
	}
	st.bumpMutationVersion()
	if _, ok := e.sourceCatalog()[key]; ok {
		t.Fatal("removed chat still in the catalog")
	}

	// Readers get their own DeliveryAt: changing it never reaches the shared catalog.
	project, _ := st.Project("example")
	k0, _ := canonicalSourceURL("https://example.com/org/repo/pull/1")
	before := *e.sourceCatalog()[k0].DeliveryAt
	for _, s := range e.projectSources(project, e.projectSourceLookup()) {
		if s.DeliveryAt != nil {
			*s.DeliveryAt = s.DeliveryAt.Add(time.Hour)
		}
	}
	if got := *e.sourceCatalog()[k0].DeliveryAt; !got.Equal(before) {
		t.Fatalf("shared catalog DeliveryAt changed to %v", got)
	}
}

// Repeated project reads over a large archive reuse the catalog and read no chat file again.
func TestProjectGetRepeatedReadsNoChatRereads(t *testing.T) {
	e := sourceCatalogFixture(t, 400)
	e.Store.SetMetaCacheBytes(4096)
	if _, err := e.Get(KindProject, "example", 0); err != nil {
		t.Fatal(err)
	}
	reads, builds := e.Store.chatFactsIdx.misses.Load(), e.Store.sources.builds.Load()
	for range 20 {
		d, err := e.Get(KindProject, "example", 0)
		if err != nil || len(d.Sources) != 2 {
			t.Fatalf("get: %+v %v", d, err)
		}
	}
	if got := e.Store.chatFactsIdx.misses.Load(); got != reads {
		t.Fatalf("repeated Get decoded %d chat files, want 0", got-reads)
	}
	if got := e.Store.sources.builds.Load(); got != builds {
		t.Fatalf("repeated Get rebuilt the catalog %d times, want 0", got-builds)
	}
}

// EntryCounts agrees with every kind's List.
func TestEntryCountsMatchList(t *testing.T) {
	e := sourceCatalogFixture(t, 7)
	st := e.Store
	if err := st.PutPerson(&Person{ID: "alice", Name: "Alice"}); err != nil {
		t.Fatal(err)
	}
	for i, title := range []string{"Plan", "", "Notes"} {
		for _, kind := range []string{KindDoc, KindMeeting, KindEvent} {
			if err := st.PutItem(&Item{Kind: kind, ID: fmt.Sprintf("%s-%d", kind, i), Title: title}); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := os.WriteFile(st.path(KindChat, "broken", "meta.json"), []byte("{"), 0o600); err != nil {
		if err := os.MkdirAll(st.path(KindChat, "broken"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(st.path(KindChat, "broken", "meta.json"), []byte("{"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	counts, err := e.EntryCounts(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{KindProject, KindTopic, KindChat, KindPerson, KindDoc, KindMeeting, KindEvent, KindRecording} {
		if want := len(e.List(kind, "")); counts[kind] != want {
			t.Fatalf("%s: EntryCounts = %d, List = %d", kind, counts[kind], want)
		}
	}
	if counts[KindChat] != 7 || counts[KindDoc] != 2 {
		t.Fatalf("counts = %v", counts)
	}
}

// projectListState returns the delivery state the project list shows for the example project's source key.
func projectListState(t *testing.T, e *Engine, key string) string {
	t.Helper()
	for _, en := range e.List(KindProject, "") {
		if en.ID != "example" {
			continue
		}
		for _, src := range en.Sources {
			if src.ID == key {
				return src.DeliveryState
			}
		}
		t.Fatalf("project list sources = %+v, want %s", en.Sources, key)
	}
	t.Fatal("example project missing from the list")
	return ""
}

// A chat file that changes while the cached catalog is still inside its version and TTL window (an edit by another
// process, or an in-process write before MutationVersion advances) is read again by the project list, and the old
// facts are never kept under the new file stamps.
func TestProjectListRefreshesCatalogAfterChatEditWithinTTL(t *testing.T) {
	e := sourceCatalogFixture(t, 5)
	st := e.Store
	var clock atomic.Int64
	clock.Store(time.Now().UnixNano())
	st.sources.now = func() time.Time { return time.Unix(0, clock.Load()) }
	key, _ := canonicalSourceURL("https://example.com/org/repo/pull/2")

	if got := projectListState(t, e, key); got != "open" {
		t.Fatalf("state = %q, want open", got)
	}
	if _, err := e.Get(KindProject, "example", 0); err != nil { // warm the cross-call catalog as kb.get does
		t.Fatal(err)
	}
	version := st.MutationVersion()
	c, _ := st.Chat("chat-1")
	c.State = "merged"
	if err := writeJSON(st.path(KindChat, "chat-1", "meta.json"), c); err != nil {
		t.Fatal(err)
	}
	if st.MutationVersion() != version {
		t.Fatal("a write behind the store's back changed MutationVersion")
	}
	clock.Add(int64(sourceCatalogTTL / 5))
	for i := range 3 {
		if got := projectListState(t, e, key); got != "merged" {
			t.Fatalf("list %d within TTL: state = %q, want merged", i, got)
		}
	}
	clock.Add(int64(2 * sourceCatalogTTL))
	if got := projectListState(t, e, key); got != "merged" {
		t.Fatalf("list after TTL: state = %q, want merged", got)
	}
	// The fresh build replaced the shared catalog, so kb.get agrees without waiting for the TTL.
	d, err := e.Get(KindProject, "example", 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, src := range d.Sources {
		if src.ID == key && src.DeliveryState != "merged" {
			t.Fatalf("get state = %q, want merged", src.DeliveryState)
		}
	}
	counts, err := e.EntryCounts(t.Context())
	if err != nil || counts[KindProject] != 1 {
		t.Fatalf("counts = %v, %v", counts, err)
	}
}

// Forgetting a chat advances MutationVersion, drops its facts from the index, and leaves both the catalog and the
// project list at once.
func TestForgetChatInvalidatesSourceCatalogAndFactsIndex(t *testing.T) {
	e := sourceCatalogFixture(t, 5)
	st := e.Store
	key, _ := canonicalSourceURL("https://example.com/org/repo/pull/2")
	later := time.Now().UTC().Truncate(time.Second).Add(time.Hour)
	if err := st.PutChat(&Chat{ID: "gh-1", Source: "gh", SourceID: "gh-1", Kind: "pr", Name: "PR 2 mirror",
		SourceURL: "https://example.com/org/repo/pull/2", State: "merged", StateAt: later, LastAt: later}); err != nil {
		t.Fatal(err)
	}
	if got := projectListState(t, e, key); got != "merged" {
		t.Fatalf("state = %q, want the newer merged", got)
	}
	if got := e.sourceCatalog()[key].DeliveryState; got != "merged" {
		t.Fatalf("catalog state = %q, want merged", got)
	}
	gh := st.path(KindChat, "gh-1", "meta.json")
	if _, ok := st.chatFactsIdx.entries[gh]; !ok {
		t.Fatal("gh-1 facts not indexed")
	}
	version := st.MutationVersion()
	if _, err := e.ForgetSource("gh"); err != nil {
		t.Fatal(err)
	}
	if st.MutationVersion() == version {
		t.Fatal("forget did not advance MutationVersion")
	}
	if st.chatFactsIdx.size() != 5 {
		t.Fatalf("facts index holds %d chats after forget, want 5", st.chatFactsIdx.size())
	}
	if _, ok := st.chatFactsIdx.entries[gh]; ok {
		t.Fatal("forgotten chat still in the facts index")
	}
	if got := e.sourceCatalog()[key].DeliveryState; got != "open" {
		t.Fatalf("catalog state after forget = %q, want open", got)
	}
	if got := projectListState(t, e, key); got != "open" {
		t.Fatalf("list state after forget = %q, want open", got)
	}
}

// A chat directory removed outside forget leaves the facts index at the next full scan.
func TestChatFactsIndexPrunesRemovedChats(t *testing.T) {
	e := sourceCatalogFixture(t, 20)
	st := e.Store
	if got := len(st.allChatSourceFacts()); got != 20 {
		t.Fatalf("scan = %d facts, want 20", got)
	}
	for i := range 5 {
		if err := os.RemoveAll(st.path(KindChat, fmt.Sprintf("chat-%d", i+10))); err != nil {
			t.Fatal(err)
		}
	}
	if got := len(st.allChatSourceFacts()); got != 15 {
		t.Fatalf("scan after removal = %d facts, want 15", got)
	}
	if got := st.chatFactsIdx.size(); got != 15 {
		t.Fatalf("facts index holds %d chats, want 15", got)
	}
	for i := range 5 {
		if _, ok := st.chatFactsIdx.entries[st.path(KindChat, fmt.Sprintf("chat-%d", i+10), "meta.json")]; ok {
			t.Fatalf("removed chat-%d still indexed", i+10)
		}
	}
	reads := st.chatFactsIdx.misses.Load()
	if got := len(st.allChatSourceFacts()); got != 15 || st.chatFactsIdx.misses.Load() != reads {
		t.Fatalf("scan after prune = %d facts, %d reads; want 15 and 0", got, st.chatFactsIdx.misses.Load()-reads)
	}
}
