package store

import (
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

// TestLazyMetaTaggedAndMaxDirectOwnerQuoteDaySync verifies O(1) zero-disk-read
// accuracy and synchronization across quote erasure, evidence add/remove,
// member add/remove, merge, malformed/future dates, and e.Last independence.
func TestLazyMetaTaggedAndMaxDirectOwnerQuoteDaySync(t *testing.T) {
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	st.Lock()
	st.S.Entries = map[string]*entry.Entry{
		"e-old-quote-recent-last": {
			ID: "e-old-quote-recent-last", Facet: entry.Work, Grain: entry.Class, Status: entry.Stable,
			Text: "Keep nightly logs rotated", Count: 3, First: "2026-10-01", Last: "2026-12-25",
			Evidence: []entry.Evidence{
				{Source: entry.SrcChat, Ref: "chats/c1", Day: "2026-10-01", Who: entry.WhoSelf, Role: "user", Quote: "rotate nightly"},
				{Source: entry.SrcChat, Ref: "chats/c2", Day: "2026-12-25", Who: entry.WhoSelf, Role: "user"}, // no quote
			},
			MemberSummary: &entry.MemberSummary{Resolved: 2, AllTagged: true},
		},
		"e-no-quote": {
			ID: "e-no-quote", Facet: entry.Work, Grain: entry.Class, Status: entry.Stable,
			Text: "Prefer concise diffs", Count: 2, First: "2026-12-01", Last: "2026-12-25",
			Evidence: []entry.Evidence{
				{Source: entry.SrcChat, Ref: "chats/c1", Day: "2026-12-20", Who: entry.WhoSelf, Role: "user"},
				{Source: entry.SrcChat, Ref: "chats/c2", Day: "2026-12-25", Who: "person:peer", Role: "other", Quote: "peer quote"},
			},
			MemberSummary: &entry.MemberSummary{Resolved: 2, AllTagged: false},
		},
		"e-bad-day": {
			ID: "e-bad-day", Facet: entry.Work, Grain: entry.Class, Status: entry.Stable,
			Text: "Keep fixture dates parseable", Count: 2, First: "2026-12-01", Last: "2026-12-25",
			Evidence: []entry.Evidence{
				{Source: entry.SrcChat, Ref: "chats/c1", Day: "not-a-date", Who: entry.WhoSelf, Role: "user", Quote: "bad date quote"},
				{Source: entry.SrcChat, Ref: "chats/c2", Day: "2026-10-01", Who: entry.WhoSelf, Role: "user", Quote: "old quote"},
			},
			MemberSummary: &entry.MemberSummary{Resolved: 0, AllTagged: true},
		},
		"e-merge-src": {
			ID: "e-merge-src", Facet: entry.Work, Grain: entry.Class, Status: entry.Stable,
			Text: "Secondary source entry", Count: 2, First: "2026-12-22", Last: "2026-12-24",
			Evidence: []entry.Evidence{
				{Source: entry.SrcChat, Ref: "chats/c3", Day: "2026-12-24", Who: entry.WhoSelf, Role: "user", Quote: "recent owner quote"},
				{Source: entry.SrcChat, Ref: "chats/c4", Day: "2026-12-22", Who: entry.WhoSelf, Role: "user"},
			},
		},
	}
	if err := st.Save(); err != nil {
		t.Fatalf("Save: %v", err)
	}
	if _, err := st.MigrateToSplit(SplitMigrateOptions{}); err != nil {
		t.Fatalf("MigrateToSplit: %v", err)
	}
	st.Unlock()
	_ = st.Close()

	st, err = OpenWithOptions(dir, OpenOptions{
		LazyEvidence: true, LazyLedgers: true, LazyMemberSummary: true, SlimServeEntries: true,
	})
	if err != nil {
		t.Fatalf("OpenWithOptions serve: %v", err)
	}
	defer st.Close()

	ev0, ms0 := st.S.EvidenceDiskReads(), st.S.MemberSummaryDiskReads()

	// 1. Verify O(1) metadata with 0 disk reads.
	res, allTag, hasMS := st.S.EntryMemberSummaryTaggedMeta(st.S.Entries["e-old-quote-recent-last"])
	if !hasMS || res != 2 || !allTag {
		t.Fatalf("e-old-quote-recent-last ms meta = (%d,%t,%t), want (2,true,true)", res, allTag, hasMS)
	}
	res, allTag, hasMS = st.S.EntryMemberSummaryTaggedMeta(st.S.Entries["e-no-quote"])
	if !hasMS || res != 2 || allTag {
		t.Fatalf("e-no-quote ms meta = (%d,%t,%t), want (2,false,true)", res, allTag, hasMS)
	}
	res, allTag, hasMS = st.S.EntryMemberSummaryTaggedMeta(st.S.Entries["e-bad-day"])
	if !hasMS || res != 0 || !allTag {
		t.Fatalf("e-bad-day ms meta = (%d,%t,%t), want (0,true,true)", res, allTag, hasMS)
	}

	hasCand, maxDay, known := st.S.EntryMaxDirectOwnerQuoteDay(st.S.Entries["e-old-quote-recent-last"])
	if !known || !hasCand || maxDay != "2026-10-01" {
		t.Fatalf("e-old-quote-recent-last quote meta = (%t,%q,%t), want (true,2026-10-01,true)", hasCand, maxDay, known)
	}
	hasCand, maxDay, known = st.S.EntryMaxDirectOwnerQuoteDay(st.S.Entries["e-no-quote"])
	if !known || hasCand {
		t.Fatalf("e-no-quote quote meta = (%t,%q,%t), want (false,'',true)", hasCand, maxDay, known)
	}
	hasCand, maxDay, known = st.S.EntryMaxDirectOwnerQuoteDay(st.S.Entries["e-bad-day"])
	if !known || !hasCand || maxDay != "" {
		t.Fatalf("e-bad-day quote meta = (%t,%q,%t), want (true,'',true) to force disk fallback", hasCand, maxDay, known)
	}
	if st.S.EvidenceDiskReads() != ev0 || st.S.MemberSummaryDiskReads() != ms0 {
		t.Fatalf("lazy meta queries touched disk: ev=%d ms=%d", st.S.EvidenceDiskReads()-ev0, st.S.MemberSummaryDiskReads()-ms0)
	}

	// 2. Mutation sync: quote erasure -> hasCand becomes false.
	st.Lock()
	e1 := st.MutateEntry("e-old-quote-recent-last")
	for i := range e1.Evidence {
		e1.Evidence[i].Quote = ""
		e1.Evidence[i].QuoteRef = ""
	}
	if err := st.Save(); err != nil {
		t.Fatalf("Save after quote erasure: %v", err)
	}
	st.DehydrateServeEntriesLocked()
	st.Unlock()
	if hasCand, _, known := st.S.EntryMaxDirectOwnerQuoteDay(st.S.Entries["e-old-quote-recent-last"]); !known || hasCand {
		t.Fatalf("after quote erasure: got (hasCand=%t, known=%t), want (false, true)", hasCand, known)
	}

	// 3. Mutation sync: evidence add -> maxDay advances; evidence remove -> reverts.
	st.Lock()
	e1 = st.MutateEntry("e-old-quote-recent-last")
	e1.Evidence = append(e1.Evidence, entry.Evidence{
		Source: entry.SrcChat, Ref: "chats/c9", Day: "2026-12-23", Who: entry.WhoSelf, Role: "user", Quote: "fresh quote",
	})
	if err := st.Save(); err != nil {
		t.Fatalf("Save after evidence add: %v", err)
	}
	st.DehydrateServeEntriesLocked()
	st.Unlock()
	if hasCand, maxDay, known := st.S.EntryMaxDirectOwnerQuoteDay(st.S.Entries["e-old-quote-recent-last"]); !known || !hasCand || maxDay != "2026-12-23" {
		t.Fatalf("after evidence add: got (%t,%q,%t), want (true,2026-12-23,true)", hasCand, maxDay, known)
	}

	st.Lock()
	e1 = st.MutateEntry("e-old-quote-recent-last")
	e1.Evidence = e1.Evidence[:len(e1.Evidence)-1]
	if err := st.Save(); err != nil {
		t.Fatalf("Save after evidence remove: %v", err)
	}
	st.DehydrateServeEntriesLocked()
	st.Unlock()
	if hasCand, _, known := st.S.EntryMaxDirectOwnerQuoteDay(st.S.Entries["e-old-quote-recent-last"]); !known || hasCand {
		t.Fatalf("after evidence remove: got (hasCand=%t, known=%t), want (false, true)", hasCand, known)
	}

	// 4. Mutation sync: member add/remove updates resolved & allTagged.
	st.Lock()
	e1 = st.MutateEntry("e-old-quote-recent-last")
	e1.MemberSummary = &entry.MemberSummary{Resolved: 3, AllTagged: false}
	if err := st.Save(); err != nil {
		t.Fatalf("Save after member update: %v", err)
	}
	st.DehydrateServeEntriesLocked()
	st.Unlock()
	if res, allTag, hasMS := st.S.EntryMemberSummaryTaggedMeta(st.S.Entries["e-old-quote-recent-last"]); !hasMS || res != 3 || allTag {
		t.Fatalf("after member add: got (%d,%t,%t), want (3,false,true)", res, allTag, hasMS)
	}

	// 5. Mutation sync: merge copies evidence & member summary and updates lazy meta.
	st.Lock()
	srcEv := st.S.EntryEvidence(st.S.Entries["e-merge-src"])
	e1 = st.MutateEntry("e-old-quote-recent-last")
	e1.Evidence = append(e1.Evidence, srcEv...)
	e1.MemberSummary = &entry.MemberSummary{Resolved: 1, AllTagged: true}
	delete(st.S.Entries, "e-merge-src")
	if err := st.Save(); err != nil {
		t.Fatalf("Save after merge: %v", err)
	}
	st.DehydrateServeEntriesLocked()
	st.Unlock()
	if hasCand, maxDay, known := st.S.EntryMaxDirectOwnerQuoteDay(st.S.Entries["e-old-quote-recent-last"]); !known || !hasCand || maxDay != "2026-12-24" {
		t.Fatalf("after merge quote meta = (%t,%q,%t), want (true,2026-12-24,true)", hasCand, maxDay, known)
	}
	if res, allTag, hasMS := st.S.EntryMemberSummaryTaggedMeta(st.S.Entries["e-old-quote-recent-last"]); !hasMS || res != 1 || !allTag {
		t.Fatalf("after merge ms meta = (%d,%t,%t), want (1,true,true)", res, allTag, hasMS)
	}
}
