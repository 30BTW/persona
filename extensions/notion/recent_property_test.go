package main

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"sort"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/wire"
)

func propertySeeds() []uint64 {
	return []uint64{1, 7, 42, 99, 1337, 20261229, 9001, 314159, 11, 22, 33, 44, 55, 66, 77, 88, 123, 456, 789, 1024}
}

func propertyModelScan(responses map[string]notionList[notionPage], pages int) (scanned, seen, duplicates, invalid int, items []notionPage, hasMore bool) {
	seenIDs := map[string]bool{}
	seenCursors := map[string]bool{}
	cursor := ""
	for page := 0; page < pages; page++ {
		batch := responses[cursor]
		scanned++
		seen += len(batch.Results)
		if len(batch.Results) == 0 {
			hasMore = false
			break
		}
		for _, item := range batch.Results {
			if validNotionID(item.ID) != nil {
				invalid++
				continue
			}
			if seenIDs[item.ID] {
				duplicates++
				continue
			}
			seenIDs[item.ID] = true
			items = append(items, item)
		}
		if !batch.HasMore {
			hasMore = false
			break
		}
		next := ""
		if batch.NextCursor != nil {
			next = *batch.NextCursor
		}
		if next == "" || validCursor(next) != nil {
			hasMore = false
			break
		}
		if next == cursor || seenCursors[next] {
			hasMore = false
			break
		}
		seenCursors[next] = true
		hasMore = true
		cursor = next
	}
	return
}

type propertyModelEntry struct {
	id        string
	rawEdited string
	parsed    bool
	at        time.Time
}

func propertyModelEntries(items []notionPage, days int, now time.Time) (entries []propertyModelEntry, unparseable int) {
	var cutoff time.Time
	if days > 0 {
		cutoff = now.Add(-time.Duration(days) * 24 * time.Hour)
	}
	for _, item := range items {
		edited := cleanInlineText(item.LastEditedTime)
		at, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(edited))
		parsed := err == nil
		if !parsed {
			unparseable++
		}
		if days > 0 && (!parsed || !at.UTC().After(cutoff)) {
			continue
		}
		entries = append(entries, propertyModelEntry{id: item.ID, rawEdited: item.LastEditedTime, parsed: parsed, at: at.UTC()})
	}
	sort.SliceStable(entries, func(i, j int) bool {
		a, b := entries[i], entries[j]
		if a.parsed != b.parsed {
			return a.parsed
		}
		if a.parsed {
			if !a.at.Equal(b.at) {
				return a.at.After(b.at)
			}
		} else if a.rawEdited != b.rawEdited {
			return a.rawEdited > b.rawEdited
		}
		return a.id < b.id
	})
	return entries, unparseable
}

func extractRecentIDs(out string) []string {
	var ids []string
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "  ID: ") {
			ids = append(ids, strings.TrimPrefix(line, "  ID: "))
		}
	}
	return ids
}

func TestRecentToolPropertyDeterministicBounded(t *testing.T) {
	now := time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC)
	splitSecret := testSecret[:6] + "\u200b" + testSecret[6:]
	timePool := []string{
		now.Add(-1 * time.Hour).Format(time.RFC3339),
		now.Add(-2 * 24 * time.Hour).Format(time.RFC3339),
		now.Add(-6 * 24 * time.Hour).Format(time.RFC3339),
		now.Add(-8 * 24 * time.Hour).Format(time.RFC3339),
		now.Add(-29 * 24 * time.Hour).Format(time.RFC3339),
		now.Add(-31 * 24 * time.Hour).Format(time.RFC3339),
		now.Add(-100 * 24 * time.Hour).Format(time.RFC3339),
		now.Add(-400 * 24 * time.Hour).Format(time.RFC3339),
		"zzz", "aaa", "not-a-time",
	}
	var duplicates, invalidIDs, unparseableTotal, filteredOut, truncatedLimits int
	var moreYes, moreNo, redactedOutputs, credentialURLs, daysZero, daysPositive, cleanedQueries int

	for _, seed := range propertySeeds() {
		rng := rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))
		chainLen := 2 + rng.IntN(3)
		responses := map[string]notionList[notionPage]{}
		for pageIdx := 0; pageIdx < chainLen; pageIdx++ {
			key := ""
			if pageIdx > 0 {
				key = fmt.Sprintf("c%d", pageIdx)
			}
			var results []notionPage
			if pageIdx == 0 {
				results = []notionPage{
					testPage("p-0", "Secret "+splitSecret+"\u202e", timePool[0], "https://user:pass@www.notion.so/p0"),
					testPage("p-0", "Duplicate", timePool[1], "https://www.notion.so/dup"),
					testPage("../bad", "Traversal", timePool[0], "https://www.notion.so/bad"),
					testPage("p-old", "Old", timePool[7], "https://www.notion.so/old"),
					testPage("p-bad", "Undated", "zzz", "https://www.notion.so/undated"),
					testPage("p-invis", "Invisible time", timePool[1]+"\u200b", "https://www.notion.so/invis"),
					testPage("p-token", "Token URL", timePool[2], "https://www.notion.so/p?token="+splitSecret),
				}
			} else {
				n := 3 + rng.IntN(4)
				for j := 0; j < n; j++ {
					id := fmt.Sprintf("p-%d", rng.IntN(8))
					edited := timePool[rng.IntN(len(timePool))]
					if rng.IntN(4) == 0 {
						edited += "\u200b"
					}
					results = append(results, testPage(id, fmt.Sprintf("Page %d-%d", pageIdx, j), edited, fmt.Sprintf("https://www.notion.so/p-%d", j)))
				}
			}
			hasMore := pageIdx < chainLen-1
			var next *string
			if hasMore {
				s := fmt.Sprintf("c%d", pageIdx+1)
				next = &s
			}
			responses[key] = notionList[notionPage]{Results: results, HasMore: hasMore, NextCursor: next}
		}
		if seed%4 == 3 && chainLen >= 2 {
			responses["c1"] = notionList[notionPage]{
				Results:    responses["c1"].Results,
				HasMore:    true,
				NextCursor: ptrString("c1"),
			}
		}

		f := newRecentFake(t, responses)
		days := []int{0, 7, 30, 365}[seed%4]
		limit := 1 + rng.IntN(6)
		pages := 1 + rng.IntN(5)
		rawQuery := ""
		if seed%2 == 0 {
			rawQuery = "week\u200bly\u202e"
			cleanedQueries++
		}
		f.hasExpect, f.expectQ = true, "weekly"
		if rawQuery == "" {
			f.expectQ = ""
		}
		a := f.app()
		a.now = func() time.Time { return now }

		args := map[string]any{"pages": pages, "limit": limit}
		if days > 0 {
			args["days"] = days
		}
		if rawQuery != "" {
			args["query"] = rawQuery
		}
		rawArgs, _ := json.Marshal(args)
		out, err := a.callTool(t.Context(), "notion_recent", rawArgs)
		if err != nil {
			t.Fatalf("seed %d: %v", seed, err)
		}
		outAgain, err := a.callTool(t.Context(), "notion_recent", rawArgs)
		if err != nil {
			t.Fatalf("seed %d second call: %v", seed, err)
		}
		if out != outAgain {
			t.Fatalf("seed %d output not deterministic", seed)
		}
		if len(out) > maxRecentOutputBytes || utf8.RuneCountInString(out) > maxRecentOutputRunes {
			t.Fatalf("seed %d output exceeds caps: bytes=%d runes=%d", seed, len(out), utf8.RuneCountInString(out))
		}

		scanned, seen, dup, invalid, items, hasMore := propertyModelScan(responses, pages)
		entries, unparseable := propertyModelEntries(items, days, now)
		duplicates += dup
		invalidIDs += invalid
		unparseableTotal += unparseable
		filteredOut += len(items) - len(entries)
		if len(entries) > limit {
			truncatedLimits++
		}
		if hasMore {
			moreYes++
		} else {
			moreNo++
		}
		if days == 0 {
			daysZero++
		} else {
			daysPositive++
		}

		header := fmt.Sprintf("pages scanned: %d | pages seen: %d | matched: %d | more pages: %s",
			scanned, seen, len(entries), yesNo(hasMore))
		if !strings.Contains(out, header) {
			t.Fatalf("seed %d header missing %q:\n%s", seed, header, out)
		}
		daysDisplay := "any"
		if days > 0 {
			daysDisplay = fmt.Sprintf("%d", days)
		}
		if !strings.Contains(out, fmt.Sprintf("| days: %s | limit: %d |", daysDisplay, limit)) {
			t.Fatalf("seed %d filter header wrong:\n%s", seed, out)
		}
		if rawQuery == "" && !strings.Contains(out, "query: none") {
			t.Fatalf("seed %d missing query: none:\n%s", seed, out)
		}
		if rawQuery != "" && !strings.Contains(out, `query: "weekly"`) {
			t.Fatalf("seed %d cleaned query missing:\n%s", seed, out)
		}

		wantIDs := make([]string, 0, min(limit, len(entries)))
		for i := 0; i < min(limit, len(entries)); i++ {
			wantIDs = append(wantIDs, entries[i].id)
		}
		gotIDs := extractRecentIDs(out)
		if strings.Join(gotIDs, ",") != strings.Join(wantIDs, ",") {
			t.Fatalf("seed %d ids = %v, want %v\n%s", seed, gotIDs, wantIDs, out)
		}
		if len(entries) > limit && !strings.Contains(out, fmt.Sprintf("Showing first %d of %d matched pages", limit, len(entries))) {
			t.Fatalf("seed %d missing limit notice:\n%s", seed, out)
		}
		for _, leak := range []string{testSecret, "synthetic", "tic-notion", "\u200b", "\u202e", "user:pass"} {
			if strings.Contains(out, leak) {
				t.Fatalf("seed %d leaked %q:\n%s", seed, leak, out)
			}
		}
		if strings.Contains(out, "[REDACTED]") {
			redactedOutputs++
		}
		if strings.Contains(out, "URL: none") {
			credentialURLs++
		}
	}

	if duplicates == 0 || invalidIDs == 0 || unparseableTotal == 0 || filteredOut == 0 ||
		truncatedLimits == 0 || moreYes == 0 || moreNo == 0 || redactedOutputs == 0 ||
		credentialURLs == 0 || daysZero == 0 || daysPositive == 0 || cleanedQueries == 0 {
		t.Fatalf("property coverage missed: duplicates=%d invalid=%d unparseable=%d filteredOut=%d truncatedLimits=%d moreYes=%d moreNo=%d redacted=%d credentialURLs=%d daysZero=%d daysPositive=%d cleanedQueries=%d",
			duplicates, invalidIDs, unparseableTotal, filteredOut, truncatedLimits, moreYes, moreNo, redactedOutputs, credentialURLs, daysZero, daysPositive, cleanedQueries)
	}
}

func TestMarkdownExportPropertyTruncationAndSanitization(t *testing.T) {
	tx := textsFor("en")
	splitSecret := testSecret[:6] + "\u200b" + testSecret[6:]
	var truncatedCases, untruncatedCases, redactedCases, multibyteCases, credentialedCases, emptyContentCases int

	for _, seed := range propertySeeds() {
		rng := rand.New(rand.NewPCG(seed, seed^0x6a09e667f3bcc909))
		title := []string{"", "\u200b\u202e", "Secret " + splitSecret, "Plain title"}[seed%4]
		url := []string{"https://www.notion.so/p", "https://user:pass@www.notion.so/p", ""}[seed%3]
		if seed%5 == 0 {
			title = ""
		}
		page := testPage("page-prop", title, "2026-12-28T00:00:00Z", url)

		var nodes []blockNode
		if seed%5 != 0 {
			blockCount := 1 + rng.IntN(4)
			for b := 0; b < blockCount; b++ {
				kind := []string{"paragraph", "code", "bulleted_list_item", "quote", "heading_2", "to_do"}[rng.IntN(6)]
				lineCount := 1 + rng.IntN(3)
				lineLen := []int{8, 40, 200, 700, 1500}[rng.IntN(5)]
				var lines []string
				for l := 0; l < lineCount; l++ {
					unit := "x"
					if seed%4 < 2 {
						unit = "笔"
					}
					text := strings.Repeat(unit, lineLen)
					if seed%3 == 0 && l == 0 {
						text = "Secret " + splitSecret + " " + text
					}
					lines = append(lines, text)
				}
				node := blockNode{Block: textBlock(fmt.Sprintf("b-%d", b), kind, strings.Join(lines, "\n"))}
				nodes = append(nodes, node)
			}
		}
		lines := linesFromNodes(nodes)
		raw, hasContent := markdownDocument(page, lines, nodes, tx, testSecret)
		md := buildMarkdownExportWithToken(page, lines, nodes, tx, testSecret)

		if utf8.RuneCountInString(md.Text) > maxMarkdownRunes || len(md.Text) > maxMarkdownBytes {
			t.Fatalf("seed %d export exceeds caps: runes=%d bytes=%d", seed, utf8.RuneCountInString(md.Text), len(md.Text))
		}
		if md.Text == "" || !strings.HasPrefix(md.Text, "# ") {
			t.Fatalf("seed %d export missing heading: %q", seed, md.Text)
		}
		full := strings.Split(raw, "\n")
		if md.Total != len(full) || md.Shown < 1 || md.Shown > md.Total {
			t.Fatalf("seed %d line counts wrong: shown=%d total=%d full=%d", seed, md.Shown, md.Total, len(full))
		}
		if md.Text != strings.Join(full[:md.Shown], "\n") {
			t.Fatalf("seed %d export is not a whole-line prefix", seed)
		}
		if md.Truncated != (md.Shown < md.Total) {
			t.Fatalf("seed %d truncated flag wrong: %+v", seed, md)
		}
		if !md.Truncated && md.Text != raw {
			t.Fatalf("seed %d untruncated export differs from document", seed)
		}
		if md.Truncated {
			next := strings.Join(full[:md.Shown+1], "\n")
			if utf8.RuneCountInString(next) <= maxMarkdownRunes && len(next) <= maxMarkdownBytes {
				t.Fatalf("seed %d export truncated before the next whole line exceeded limits", seed)
			}
			truncatedCases++
		} else {
			untruncatedCases++
		}
		if md.HasContent != hasContent {
			t.Fatalf("seed %d HasContent mismatch", seed)
		}
		if !md.HasContent {
			emptyContentCases++
		}
		if len(raw) != utf8.RuneCountInString(raw) {
			multibyteCases++
		}
		for _, text := range []string{raw, md.Text} {
			for _, leak := range []string{testSecret, "synthetic", "tic-notion", "\u200b", "\u202e", "\u200d", "user:pass"} {
				if strings.Contains(text, leak) {
					t.Fatalf("seed %d export leaked %q:\n%s", seed, leak, text)
				}
			}
		}
		if strings.Contains(raw, "[REDACTED]") {
			redactedCases++
		}
		if url != "" && strings.Contains(url, "user:pass") {
			if strings.Contains(raw, "https://user") || strings.Contains(raw, "www.notion.so/p") {
				t.Fatalf("seed %d credentialed URL survived export:\n%s", seed, raw)
			}
			credentialedCases++
		}
	}

	if truncatedCases == 0 || untruncatedCases == 0 || redactedCases == 0 ||
		multibyteCases == 0 || credentialedCases == 0 || emptyContentCases == 0 {
		t.Fatalf("property coverage missed: truncated=%d untruncated=%d redacted=%d multibyte=%d credentialed=%d empty=%d",
			truncatedCases, untruncatedCases, redactedCases, multibyteCases, credentialedCases, emptyContentCases)
	}
}

func TestListTimeFilterPropertyBounded(t *testing.T) {
	nowUTC := time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC)
	times := []string{
		nowUTC.Add(-1 * time.Hour).Format(time.RFC3339),
		nowUTC.Add(-7*24*time.Hour + time.Second).Format(time.RFC3339),
		nowUTC.Add(-7 * 24 * time.Hour).Format(time.RFC3339),
		nowUTC.Add(-29 * 24 * time.Hour).Format(time.RFC3339),
		nowUTC.Add(-30 * 24 * time.Hour).Format(time.RFC3339),
		nowUTC.Add(-40 * 24 * time.Hour).Format(time.RFC3339),
		"not-a-time",
	}
	filters := []string{"", "7d", "30d"}
	locations := []*time.Location{time.UTC, time.FixedZone("behind", -7*3600), time.FixedZone("ahead", 9*3600)}
	var emptyMatches, nonEmptyMatches, zeroMatchLists int
	for _, seed := range propertySeeds()[:16] {
		rng := rand.New(rand.NewPCG(seed, seed^0xbb67ae8584caa73b))
		n := 1 + rng.IntN(12)
		var pages []notionPage
		for i := 0; i < n; i++ {
			pages = append(pages, testPage(fmt.Sprintf("page-%02d", i), fmt.Sprintf("Page %d", i), times[rng.IntN(len(times))], "https://www.notion.so/p"))
		}
		f := newListFake(t, map[string]notionList[notionPage]{"": {Results: pages}})
		a := f.app()
		locNow := nowUTC.In(locations[int(seed%uint64(len(locations)))])
		a.now = func() time.Time { return locNow }
		filter := filters[rng.IntN(len(filters))]
		v, err := a.page(t.Context(), uiRequest("en", 2+rng.IntN(5)), pageState{Mode: "list", TimeFilter: filter})
		if err != nil {
			t.Fatalf("seed %d: %v", seed, err)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("seed %d CheckView: %v", seed, err)
		}
		// Independent oracle: parse the RFC3339 time and apply the strict
		// window cutoff without calling the implementation predicate.
		var cutoff time.Time
		if filter == "7d" {
			cutoff = nowUTC.Add(-7 * 24 * time.Hour)
		} else if filter == "30d" {
			cutoff = nowUTC.Add(-30 * 24 * time.Hour)
		}
		var want []string
		for _, p := range pages {
			if filter == "" {
				want = append(want, "page-"+p.ID)
				continue
			}
			at, parseErr := time.Parse(time.RFC3339Nano, strings.TrimSpace(cleanInlineText(p.LastEditedTime)))
			if parseErr == nil && at.UTC().After(cutoff) {
				want = append(want, "page-"+p.ID)
			}
		}
		got := rowKeys(v.Sections[0])
		if strings.Join(got, ",") != strings.Join(want, ",") {
			t.Fatalf("seed %d filter %q rows = %v, want %v", seed, filter, got, want)
		}
		if v.Sections[0].Title != fmt.Sprintf(textsFor("en").results, len(want)) {
			t.Fatalf("seed %d title = %q", seed, v.Sections[0].Title)
		}
		if len(want) == 0 {
			emptyMatches++
			zeroMatchLists++
			if findComponent(v, func(c wire.Component) bool {
				return c.Type == wire.ComponentEmpty && c.Title == textsFor("en").noTimeFilterPages
			}) == nil && filter != "" {
				t.Fatalf("seed %d filtered empty state missing", seed)
			}
		} else {
			nonEmptyMatches++
		}
		if filter != "" && findComponent(v, func(c wire.Component) bool {
			return c.Action != nil && c.Action.ID == timeFilterClearAction
		}) == nil {
			t.Fatalf("seed %d clear action missing", seed)
		}
	}
	if emptyMatches == 0 || nonEmptyMatches == 0 || zeroMatchLists == 0 {
		t.Fatalf("list filter property coverage missed: empty=%d nonEmpty=%d", emptyMatches, nonEmptyMatches)
	}
}
