package main

import (
	"encoding/base64"
	"fmt"
	"math/rand/v2"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func randomDigestItem(rng *rand.Rand, idx int, password string) fileEntry {
	kinds := []struct {
		ct     string
		suffix string
	}{
		{"text/markdown", "md"},
		{"text/x-markdown", "markdown"},
		{"text/plain", "txt"},
		{"application/json", "json"},
		{"text/csv", "csv"},
		{"image/png", "png"},
		{"application/pdf", "pdf"},
		{"application/octet-stream", "md"},
		{"application/octet-stream", "txt"},
		{"application/octet-stream", "bin"},
		{"", "md"},
		{"", "txt"},
		{"", ""},
		{"text/markdown; charset=utf-8", "md"},
		{"text/markdown\nforged", "md"},
		{"TEXT/PLAIN", "txt"},
	}
	k := kinds[rng.IntN(len(kinds))]
	baseName := fmt.Sprintf("file-%02d", idx)
	if rng.IntN(4) == 0 {
		baseName = fmt.Sprintf("file-%02d", rng.IntN(6)) // duplicate paths
	}
	rel := "Notes/" + baseName
	if k.suffix != "" {
		rel += "." + k.suffix
	}
	display := "name-" + baseName
	basic := base64.StdEncoding.EncodeToString([]byte(testUsername + ":" + password))
	switch rng.IntN(11) {
	case 0:
		display += " " + password
	case 1:
		display += " " + strings.ReplaceAll(url.QueryEscape(password), "%2F", "%2f")
	case 2:
		display += " " + password[:4] + "\u200b" + password[4:]
	case 3:
		display += " Authorization: Bearer abc123456"
	case 4:
		display += " Basic dXNlcjpwYXNz"
	case 5:
		display += " Basic setup instructions"
	case 6:
		display += " see https://user:secretpass@example.com/a"
	case 7:
		display += " \u202e\u200b\nforged"
	case 8:
		display += " " + basic
	case 9:
		display += " " + strings.ReplaceAll(url.PathEscape(password), "%2F", "%2f")
	case 10:
		display += " " + url.PathEscape(password)
	}
	base := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	var modified string
	switch rng.IntN(8) {
	case 0:
		modified = ""
	case 1:
		modified = "not a date"
	default:
		offset := time.Duration(rng.IntN(31)-20) * 24 * time.Hour
		modified = base.Add(offset).Format("Mon, 02 Jan 2006 15:04:05 GMT")
	}
	return fileEntry{
		Href:          "/remote.php/dav/files/" + testUsername + "/" + rel,
		DisplayName:   display,
		ContentType:   k.ct,
		ContentLength: int64(rng.IntN(100000)),
		LastModified:  modified,
		FileID:        int64(idx + 1),
	}
}

var digestHeaderNumber = regexp.MustCompile(`\| (scanned|markdown|text|other|matched|limit): ([0-9]+)`)

func parseDigestHeaderNumbers(t *testing.T, out string) map[string]int {
	t.Helper()
	line, _, _ := strings.Cut(out, "\n")
	values := map[string]int{}
	for _, m := range digestHeaderNumber.FindAllStringSubmatch(line, -1) {
		n, err := strconv.Atoi(m[2])
		if err != nil {
			t.Fatalf("header number %q: %v", m[2], err)
		}
		values[m[1]] = n
	}
	for _, name := range []string{"scanned", "markdown", "text", "other", "matched", "limit"} {
		if _, ok := values[name]; !ok {
			t.Fatalf("header missing %s: %q", name, line)
		}
	}
	return values
}

func TestDigestDeterministicBoundedProperty(t *testing.T) {
	clearProxyEnv(t)
	password := "p@ss/w d"
	basic := base64.StdEncoding.EncodeToString([]byte(testUsername + ":" + password))
	queryEncoded := strings.ReplaceAll(url.QueryEscape(password), "%2F", "%2f")
	pathEncoded := strings.ReplaceAll(url.PathEscape(password), "%2F", "%2f")
	secrets := []string{
		strings.ToLower(password), strings.ToLower(basic), queryEncoded, pathEncoded,
		"abc123456", "dxnlcjpwyxnz", "secretpass", "user:secretpass",
	}

	coverage := map[string]int{}
	inc := func(name string) { coverage[name]++ }

	const seeds = 20
	for seed := range seeds {
		rng := rand.New(rand.NewPCG(uint64(1000+seed), uint64(7000+seed)))
		for step := range 30 {
			count := rng.IntN(26)
			if step%10 == 9 {
				count = 55 + rng.IntN(5)
			}
			items := make([]fileEntry, 0, count)
			for i := range count {
				items = append(items, randomDigestItem(rng, i, password))
			}
			entries := collectDigestEntries(items, testUsername)
			// Dedupe must yield unique relative paths and never exceed raw items.
			seen := map[string]bool{}
			for _, e := range entries {
				if seen[e.Path] {
					t.Fatalf("seed %d step %d: duplicate path %q", seed, step, e.Path)
				}
				seen[e.Path] = true
			}
			if len(entries) < len(items) {
				inc("duplicatesDeduped")
			}
			kinds := []string{"all", "markdown", "text", "other"}
			kind := kinds[rng.IntN(len(kinds))]
			limit := 1 + rng.IntN(maxDigestLimit)
			if step%10 == 9 {
				kind = "all"
				limit = maxDigestLimit
			}
			days := 0
			daysSet := rng.IntN(2) == 0
			if daysSet {
				days = 1 + rng.IntN(maxDigestDays)
				inc("daysSet")
			}
			now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC).Add(time.Duration(rng.IntN(48)-24) * time.Hour)
			args := digestArgs{Query: "notes", Kind: kind, Days: days, DaysSet: daysSet, Limit: limit}
			inc("kind:" + kind)

			// Independently compute expected matched paths and order.
			expected := append([]digestEntry(nil), entries...)
			sortDigestEntries(expected)
			var matched []digestEntry
			for _, e := range expected {
				if kind != "all" && e.Kind != kind {
					continue
				}
				if daysSet {
					cutoff := now.UTC().Add(-time.Duration(days) * 24 * time.Hour)
					if !e.HasModified || e.Modified.Before(cutoff) {
						continue
					}
				}
				matched = append(matched, e)
			}
			wantShown := len(matched)
			if wantShown > limit {
				wantShown = limit
			}

			out := buildDigestReport(entries, args, now, testUsername, password)
			if len(out) > maxDigestOutputBytes || utf8.RuneCountInString(out) > maxDigestOutputRunes {
				t.Fatalf("seed %d step %d: output %d bytes %d runes", seed, step, len(out), utf8.RuneCountInString(out))
			}
			if strings.ContainsAny(out, "\u202e\u200b\u2060\ufeff") {
				t.Fatalf("seed %d step %d: output kept invisible chars: %q", seed, step, out)
			}
			for _, secret := range secrets {
				if strings.Contains(strings.ToLower(out), strings.ToLower(secret)) {
					t.Fatalf("seed %d step %d: output leaked %q: %q", seed, step, secret, out)
				}
			}
			if strings.Contains(out, "[REDACTED]") {
				inc("secretRedacted")
			}
			if strings.Contains(out, "Basic setup instructions") {
				inc("prosePreserved")
			}

			nums := parseDigestHeaderNumbers(t, out)
			if nums["scanned"] != len(entries) || nums["markdown"]+nums["text"]+nums["other"] != len(entries) {
				t.Fatalf("seed %d step %d: header counts %v for %d entries", seed, step, nums, len(entries))
			}
			if nums["matched"] != len(matched) || nums["limit"] != limit {
				t.Fatalf("seed %d step %d: header matched/limit %v want %d/%d", seed, step, nums, len(matched), limit)
			}
			paths := digestOutputPaths(out)
			if len(paths) != wantShown {
				t.Fatalf("seed %d step %d: shown %d want %d", seed, step, len(paths), wantShown)
			}
			for i, e := range matched[:wantShown] {
				if paths[i] != e.Path {
					t.Fatalf("seed %d step %d: path %d = %q want %q", seed, step, i, paths[i], e.Path)
				}
			}
			if len(matched) > wantShown {
				if limit < maxDigestLimit {
					if !strings.Contains(out, "raise limit to see more.") || strings.Contains(out, "narrow query") {
						t.Fatalf("seed %d step %d: missing raise hint: %q", seed, step, out)
					}
					inc("truncatedBelowMax")
				} else {
					if strings.Contains(out, "raise limit") || !strings.Contains(out, "narrow query, kind or days to see more.") {
						t.Fatalf("seed %d step %d: wrong max-limit hint: %q", seed, step, out)
					}
					inc("truncatedAtMax")
				}
			} else if strings.Contains(out, "Showing first") {
				t.Fatalf("seed %d step %d: unexpected hint: %q", seed, step, out)
			}
			if len(matched) == 0 {
				if !strings.Contains(out, "No files matched.") {
					t.Fatalf("seed %d step %d: missing empty message: %q", seed, step, out)
				}
				inc("emptyMatched")
			}
			// Strict argument parsing agrees with generated valid and invalid JSON.
			raw := fmt.Sprintf(`{"query":"notes","kind":%q,"limit":%d`, kind, limit)
			if daysSet {
				raw += fmt.Sprintf(`,"days":%d}`, days)
			} else {
				raw += `}`
			}
			parsed, err := parseDigestArgs([]byte(raw))
			if err != nil || parsed.Query != "notes" || parsed.Kind != kind || parsed.Limit != limit || parsed.DaysSet != daysSet || parsed.Days != days {
				t.Fatalf("seed %d step %d: valid args %s -> %+v %v", seed, step, raw, parsed, err)
			}
			bad := []string{
				`{"query":"notes","unknown":1}`,
				`{"query":"notes","query":"again"}`,
				`{"query":"notes","Query":"again"}`,
				`{"query":null}`,
				`{"query":""}`,
				`{"query":"notes","days":null}`,
				`{"query":"notes","days":0}`,
				`{"query":"notes","days":366}`,
				`{"query":"notes","days":1.5}`,
				`{"query":"notes","days":1e2}`,
				`{"query":"notes","limit":51}`,
				`{"query":"notes","limit":0}`,
				`{"query":"\ud800"}`,
				`{"query":"notes","kind":""}`,
				`{"query":"notes","kind":"bad"}`,
				`{"query":"` + strings.Repeat("x", 201) + `"}`,
			}
			if _, err := parseDigestArgs([]byte(bad[step%len(bad)])); err == nil {
				t.Fatalf("seed %d step %d: malformed args accepted", seed, step)
			}
			inc("malformedRejected")
		}
	}
	for _, name := range []string{
		"duplicatesDeduped", "daysSet", "kind:all", "kind:markdown", "kind:text", "kind:other",
		"secretRedacted", "prosePreserved", "truncatedBelowMax", "truncatedAtMax", "emptyMatched",
		"malformedRejected",
	} {
		if coverage[name] == 0 {
			t.Fatalf("anti-vacuity failure: coverage %q is zero (all=%v)", name, coverage)
		}
	}
}
