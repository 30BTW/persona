package main

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"
)

func parseDigestHeader(t *testing.T, out string) map[string]string {
	t.Helper()
	line, _, _ := strings.Cut(out, "\n")
	parts := strings.Split(line, " | ")
	if len(parts) != 13 || parts[0] != "Readwise digest" {
		t.Fatalf("unexpected digest header: %q", line)
	}
	fields := map[string]string{}
	for _, part := range parts[1:] {
		key, value, ok := strings.Cut(part, ": ")
		if !ok {
			t.Fatalf("bad header field %q", part)
		}
		fields[key] = value
	}
	return fields
}

func TestDigestPropertyHeaderCountsDedupeAndLimits(t *testing.T) {
	const seeds = 20
	var (
		queryCases, limit50Cases, truncatedCases, matchedCases, zeroMatchCases int
		morePagesCases, secretCases, duplicateCases, redactedCases             int
		statusCases                                                            = map[string]int{}
	)
	for seed := uint64(1); seed <= seeds; seed++ {
		rng := rand.New(rand.NewPCG(seed, seed*0x9e3779b97f4a7c15))
		statuses := []string{"all", "unread", "in_progress", "finished"}
		status := statuses[seed%4]
		if seed == 2 {
			status = "unread"
		}
		query := ""
		queryClean := ""
		if seed%5 == 0 {
			queryClean = "alpha"
			query = queryClean
			if seed%10 == 5 {
				query = "al\u200bpha\u202e"
			}
		}
		chosenPages := 1 + int(seed%3)
		nPages := 1 + int((seed+1)%3)
		limit := 1 + rng.IntN(5)
		if seed%5 == 0 {
			limit = maxDigestLimit
		}
		if seed%7 == 0 || (seed%4 == 0 && seed%5 != 0) {
			limit = 1
		}
		progressPool := []float64{-0.5, 0, 0.01, 0.25, 0.5, 0.75, 0.99, 1, 1.5}
		words := []string{"alpha", "beta", "gamma"}
		pages := map[string]listPage{}
		var allDocs []document
		secret := testToken
		seedHasSecret := seed%3 == 0
		if seedHasSecret {
			secretCases++
		}
		expectedPages := min(chosenPages, nPages)
		for p := 0; p < nPages; p++ {
			cursor := ""
			if p < nPages-1 {
				cursor = fmt.Sprintf("c%d", p+1)
			}
			var docs []document
			count := 3 + rng.IntN(6)
			for i := 0; i < count; i++ {
				id := fmt.Sprintf("doc-%d-%d", p, i)
				if seed == 2 && p == 0 && i == 0 {
					docs = append(docs, document{ID: id + "-dup", Title: "alpha first", ReadingProgress: 0.5, Notes: "note alpha"})
					if p < expectedPages {
						allDocs = append(allDocs, docs[len(docs)-1])
					}
					continue
				}
				progress := progressPool[rng.IntN(len(progressPool))]
				if seedHasSecret {
					switch status {
					case "unread":
						progress = 0
					case "finished":
						progress = 1
					default:
						progress = 0.5
					}
				} else if seed == 2 || seed%7 == 0 {
					progress = 0.5
				}
				word := words[rng.IntN(len(words))]
				title := strings.ToUpper(word[:1]) + word[1:] + " article " + strconv.Itoa(i)
				if p == 0 && i == 0 && queryClean != "" {
					title = "alpha " + title
				}
				if seedHasSecret {
					title = "alpha " + secret + " " + title
				}
				doc := document{
					ID:              id,
					Title:           title,
					Author:          words[rng.IntN(len(words))],
					SiteName:        "Site " + words[rng.IntN(len(words))],
					ReadingProgress: progress,
					SavedAt:         fmt.Sprintf("2026-12-%02dT00:00:00Z", 1+rng.IntN(20)),
					LastMovedAt:     fmt.Sprintf("2026-11-%02dT00:00:00Z", 1+rng.IntN(20)),
				}
				if rng.IntN(2) == 0 {
					doc.Notes = "note " + words[rng.IntN(len(words))]
				}
				if seed%2 == 0 && i == 1 && len(allDocs) > 0 {
					doc.ID = allDocs[len(allDocs)-1].ID
					duplicateCases++
				}
				docs = append(docs, doc)
				if p < expectedPages {
					allDocs = append(allDocs, doc)
				}
			}
			key := ""
			if p > 0 {
				key = fmt.Sprintf("c%d", p)
			}
			pages[key] = listPage{Count: len(docs), Cursor: cursor, Results: docs}
		}
		f := newDigestFixture(t, pages)
		args := fmt.Sprintf(`{"location":"new","status":%q,"pages":%d,"limit":%d}`, status, chosenPages, limit)
		if query != "" {
			args = fmt.Sprintf(`{"location":"new","query":%q,"status":%q,"pages":%d,"limit":%d}`, query, status, chosenPages, limit)
		}
		out, err := f.app().callTool(t.Context(), "readwise_digest", json.RawMessage(args))
		if err != nil {
			t.Fatalf("seed %d: %v", seed, err)
		}
		if utf8.RuneCountInString(out) > maxDigestOutputRunes || len(out) > maxDigestOutputBytes {
			t.Fatalf("seed %d: output bounds exceeded: %d runes %d bytes", seed, utf8.RuneCountInString(out), len(out))
		}
		if strings.Contains(out, testToken) {
			t.Fatalf("seed %d: output leaked access token", seed)
		}
		if strings.Contains(out, "[REDACTED]") {
			redactedCases++
		}
		again, err := f.app().callTool(t.Context(), "readwise_digest", json.RawMessage(args))
		if err != nil || again != out {
			t.Fatalf("seed %d: output not deterministic: err=%v", seed, err)
		}
		if limit == maxDigestLimit {
			limit50Cases++
			if strings.Contains(strings.ToLower(out), "raise limit") {
				t.Fatalf("seed %d: limit 50 output suggested raising limit", seed)
			}
		}

		// Oracle over the generated documents.
		seen := map[string]bool{}
		var scanned []document
		for _, doc := range allDocs {
			if seen[doc.ID] || strings.TrimSpace(doc.ID) == "" || redactSecrets(doc.ID, secret) != doc.ID {
				continue
			}
			seen[doc.ID] = true
			scanned = append(scanned, doc)
		}
		var scoped []document
		for _, doc := range scanned {
			if queryClean != "" && !strings.Contains(strings.ToLower(doc.Title+" "+doc.Author+" "+doc.SiteName+" "+doc.Notes), strings.ToLower(queryClean)) {
				continue
			}
			scoped = append(scoped, doc)
		}
		unread, inProgress, finished, withNotes := 0, 0, 0, 0
		for _, doc := range scoped {
			switch {
			case doc.ReadingProgress <= 0:
				unread++
			case doc.ReadingProgress >= 1:
				finished++
			default:
				inProgress++
			}
			if strings.TrimSpace(cleanMultilineText(doc.Notes)) != "" {
				withNotes++
			}
		}
		matched := 0
		for _, doc := range scoped {
			class := "in_progress"
			if doc.ReadingProgress <= 0 {
				class = "unread"
			} else if doc.ReadingProgress >= 1 {
				class = "finished"
			}
			if status == "all" || status == class {
				matched++
			}
		}
		expectedPages = min(chosenPages, nPages)
		expectedMore := chosenPages < nPages
		header := parseDigestHeader(t, out)
		checks := map[string]string{
			"location":          "new",
			"category":          "any",
			"status":            status,
			"pages scanned":     strconv.Itoa(expectedPages),
			"documents scanned": strconv.Itoa(len(scanned)),
			"in scope":          strconv.Itoa(len(scoped)),
			"with notes":        strconv.Itoa(withNotes),
			"matched":           strconv.Itoa(matched),
			"more pages":        digestYesNo(expectedMore),
		}
		for key, want := range checks {
			if header[key] != want {
				t.Fatalf("seed %d: header %s = %q, want %q (out=%q)", seed, key, header[key], want, out)
			}
		}
		wantProgress := fmt.Sprintf("unread %d, in progress %d, finished %d, unknown 0", unread, inProgress, finished)
		if header["progress"] != wantProgress {
			t.Fatalf("seed %d: progress = %q, want %q", seed, header["progress"], wantProgress)
		}
		if unread+inProgress+finished != len(scoped) || matched > len(scoped) {
			t.Fatalf("seed %d: inconsistent counts", seed)
		}
		if queryClean != "" {
			queryCases++
			if header["query"] != `"`+queryClean+`"` {
				t.Fatalf("seed %d: query header = %q", seed, header["query"])
			}
		} else if header["query"] != "none" {
			t.Fatalf("seed %d: query header = %q, want none", seed, header["query"])
		}
		shown := min(matched, limit)
		if header["showing"] != strconv.Itoa(shown) {
			t.Fatalf("seed %d: header showing = %q, want %d", seed, header["showing"], shown)
		}
		if got := strings.Count(out, "\n- "); got != shown {
			t.Fatalf("seed %d: shown documents = %d, want %d\n%s", seed, got, shown, out)
		}
		if matched > shown {
			truncatedCases++
			if limit == maxDigestLimit && strings.Contains(strings.ToLower(out), "raise limit") {
				t.Fatalf("seed %d: truncated limit 50 suggested raise limit", seed)
			}
			if limit < maxDigestLimit && !strings.Contains(out, "raise limit") {
				t.Fatalf("seed %d: truncated output missing raise limit hint:\n%s", seed, out)
			}
		}
		if matched > 0 {
			matchedCases++
		} else {
			zeroMatchCases++
			if !strings.Contains(out, "No documents match the filters") {
				t.Fatalf("seed %d: zero-match output missing notice:\n%s", seed, out)
			}
		}
		if expectedMore {
			morePagesCases++
			if !strings.Contains(out, "More pages remain unscanned") {
				t.Fatalf("seed %d: more-pages output missing footer:\n%s", seed, out)
			}
		}
		statusCases[status]++
	}
	if queryCases < 3 || limit50Cases < 3 || truncatedCases < 3 || matchedCases < 10 || zeroMatchCases < 1 ||
		morePagesCases < 5 || secretCases < 5 || duplicateCases < 5 || redactedCases < 5 {
		t.Fatalf("property coverage too low: query=%d limit50=%d truncated=%d matched=%d zero=%d more=%d secret=%d dup=%d redacted=%d",
			queryCases, limit50Cases, truncatedCases, matchedCases, zeroMatchCases, morePagesCases, secretCases, duplicateCases, redactedCases)
	}
	for _, status := range []string{"all", "unread", "in_progress", "finished"} {
		if statusCases[status] < 4 {
			t.Fatalf("status %s covered %d times, want >= 4", status, statusCases[status])
		}
	}
}
