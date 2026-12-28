package main

import (
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
	"pgregory.net/rapid"
)

func TestTagExtractionSeededDeterministicAndBoundedProperty(t *testing.T) {
	const seeds = 20
	var withTags, withFences, withInline, withURLs, withHeadings, withControls, skippedLong int
	for seed := range seeds {
		rng := rand.New(rand.NewPCG(uint64(seed)+1, uint64(seed)*0x9e3779b97f4a7c15+7))
		var b strings.Builder
		var safe []string
		lines := 14 + rng.IntN(10)
		for i := range lines {
			switch rng.IntN(8) {
			case 0:
				tag := fmt.Sprintf("tag%d_%d", seed, i)
				switch i % 4 {
				case 1:
					tag = fmt.Sprintf("工作%d/复盘%d", seed, i)
				case 2:
					tag = "x" + strings.Repeat("y", maxTagRunes-1)
				}
				b.WriteString("prefix #" + tag + " suffix\n")
				safe = append(safe, tag)
			case 1:
				b.WriteString(fmt.Sprintf("```go\n#trap-fence-%d-%d\n```\n", seed, i))
				withFences++
			case 2:
				b.WriteString(fmt.Sprintf("~~~md\n#trap-tilde-%d-%d\n~~~\n", seed, i))
				withFences++
			case 3:
				ok := fmt.Sprintf("ok%d_%d", seed, i)
				b.WriteString(fmt.Sprintf("text `#trap-inline-%d-%d` and #%s\n", seed, i, ok))
				safe = append(safe, ok)
				withInline++
			case 4:
				b.WriteString(fmt.Sprintf("see https://example.com/p#trap-url-%d-%d and foo#bar\n", seed, i))
				withURLs++
			case 5:
				b.WriteString(fmt.Sprintf("# Heading %d %d\n", seed, i))
				withHeadings++
			case 6:
				tag := fmt.Sprintf("bidi%d_%d", seed, i)
				b.WriteString("\u202e#" + tag + "\u2066 tail\n")
				safe = append(safe, tag)
				withControls++
			case 7:
				b.WriteString("#" + strings.Repeat("长", maxTagRunes+1) + "\n")
				skippedLong++
			}
		}
		content := b.String()
		got1 := extractNoteTags(content, nil, maxTagsPerNote)
		got2 := extractNoteTags(content, nil, maxTagsPerNote)
		if !slices.Equal(got1, got2) {
			t.Fatalf("seed %d not deterministic: %v vs %v", seed, got1, got2)
		}
		if len(got1) > maxTagsPerNote {
			t.Fatalf("seed %d tags=%d > %d", seed, len(got1), maxTagsPerNote)
		}
		want := slices.Compact(sortedStrings(safe))
		if !slices.Equal(got1, want) {
			t.Fatalf("seed %d tags=%v want=%v", seed, got1, want)
		}
		for _, tag := range got1 {
			canonical, ok := normalizeTagBody(tag)
			if !ok || canonical != tag {
				t.Fatalf("seed %d non-canonical tag %q", seed, tag)
			}
			if n := utf8.RuneCountInString(tag); n == 0 || n > maxTagRunes {
				t.Fatalf("seed %d tag %q has %d runes", seed, tag, n)
			}
			for _, r := range tag {
				if unicode.IsControl(r) || unicode.IsSpace(r) || isBiDiControl(r) || isLineSeparator(r) {
					t.Fatalf("seed %d tag %q kept unsafe rune %U", seed, tag, r)
				}
			}
		}
		for _, tag := range got1 {
			if strings.HasPrefix(tag, "trap") {
				t.Fatalf("seed %d extracted trap tag %q", seed, tag)
			}
		}
		if len(got1) > 0 {
			withTags++
		}
	}
	if withTags < 15 || withFences < 10 || withInline < 10 || withURLs < 10 || withHeadings < 10 || withControls < 10 || skippedLong < 10 {
		t.Fatalf("anti-vacuity gate failed: tags=%d fences=%d inline=%d urls=%d headings=%d controls=%d long=%d",
			withTags, withFences, withInline, withURLs, withHeadings, withControls, skippedLong)
	}
}

func TestTagToolSeededScanDeterministicAndBoundedProperty(t *testing.T) {
	const seeds = 20
	var leaderboardTags, matchedNotes, pinnedScans, leaderboardRuns int
	for seed := range seeds {
		rng := rand.New(rand.NewPCG(uint64(seed)+11, uint64(seed)*0x9e3779b97f4a7c15+13))
		notes := make([]memo, 0, 12)
		for i := range 12 {
			var b strings.Builder
			b.WriteString(fmt.Sprintf("#工作/%d #shared\n", i%3))
			if i%4 == 0 {
				b.WriteString("```\n#trap\n```\n")
			}
			if rng.IntN(2) == 0 {
				b.WriteString(fmt.Sprintf("`#inline` #extra%d_%d\n", seed, i))
			}
			notes = append(notes, memo{
				Name:       fmt.Sprintf("memos/s%d-%d", seed, i),
				Creator:    "users/reader",
				State:      "NORMAL",
				Content:    b.String(),
				Snippet:    fmt.Sprintf("note %d", i),
				Pinned:     i%5 == 0,
				CreateTime: fmt.Sprintf("2026-11-%02dT10:00:00+08:00", 1+i),
			})
		}
		a := tagsFixture(t, func(path string, q url.Values) (int, string) {
			if path != "/api/memos" || !strings.Contains(q.Get("filter"), `creator == "users/reader"`) {
				t.Fatalf("seed %d unexpected query %s %v", seed, path, q)
			}
			selected := notes
			if strings.Contains(q.Get("filter"), "pinned == true") {
				selected = make([]memo, 0, len(notes))
				for _, item := range notes {
					if item.Pinned {
						selected = append(selected, item)
					}
				}
			}
			body, _ := json.Marshal(memoPage{Memos: selected, NextPageToken: "next-page"})
			return 200, string(body)
		})
		for _, tc := range []struct {
			input       string
			wantNotes   int
			wantMatch   int
			leaderboard bool
		}{
			{`{"pages":1,"limit":50}`, 12, 0, true},
			{`{"tag":"工作/","pages":1,"limit":50}`, 12, 12, false},
			{`{"pinned_only":true,"pages":1}`, 3, 0, true},
		} {
			first, err := a.callTool(t.Context(), tagsTool, []byte(tc.input))
			if err != nil {
				t.Fatalf("seed %d %s: %v", seed, tc.input, err)
			}
			second, err := a.callTool(t.Context(), tagsTool, []byte(tc.input))
			if err != nil || first != second || len(first) == 0 || len(first) > maxTagAnswerBytes {
				t.Fatalf("seed %d %s not deterministic or unbounded: len=%d err=%v", seed, tc.input, len(first), err)
			}
			var summary struct {
				Pages     int `json:"source_pages"`
				Notes     int `json:"notes_scanned"`
				Returned  int `json:"returned"`
				Matches   int `json:"matches"`
				TotalTags int `json:"total_tags"`
			}
			if err := json.Unmarshal([]byte(first), &summary); err != nil {
				t.Fatalf("seed %d invalid answer: %v", seed, err)
			}
			if summary.Pages != 1 || summary.Notes != tc.wantNotes || summary.Returned > maxTagLimit {
				t.Fatalf("seed %d %s unexpected summary: %+v", seed, tc.input, summary)
			}
			if tc.leaderboard {
				if summary.TotalTags < 4 || summary.Returned != summary.TotalTags {
					t.Fatalf("seed %d leaderboard: %+v", seed, summary)
				}
				leaderboardTags += summary.TotalTags
				leaderboardRuns++
				if tc.wantNotes == 3 {
					pinnedScans++
				}
			} else if summary.Matches != tc.wantMatch || summary.Returned != tc.wantMatch {
				t.Fatalf("seed %d tag matches: %+v", seed, summary)
			} else {
				matchedNotes += summary.Matches
			}
		}
	}
	if leaderboardRuns < seeds || leaderboardTags < 4*seeds || matchedNotes < 12*seeds || pinnedScans < seeds {
		t.Fatalf("anti-vacuity gate failed: runs=%d tags=%d matches=%d pinned=%d", leaderboardRuns, leaderboardTags, matchedNotes, pinnedScans)
	}
}

func TestTagExtractionRapidInvariants(t *testing.T) {
	alphabet := []rune("#abcXYZ019/_-`~\\ \n\t工作复盘阅读，。()[]:;?&=\u202e\u2066\u2028")
	rapid.Check(t, func(rt *rapid.T) {
		content := rapid.StringOfN(rapid.RuneFrom(alphabet), 0, 160, 400).Draw(rt, "content")
		api := rapid.SliceOfN(rapid.StringOfN(rapid.RuneFrom([]rune("#abc/_- 工作\u202e\n")), 0, 16, 32), 0, 5).Draw(rt, "api")
		first := extractNoteTags(content, api, maxTagsPerNote)
		second := extractNoteTags(content, api, maxTagsPerNote)
		if !slices.Equal(first, second) {
			rt.Fatalf("not deterministic: %v vs %v", first, second)
		}
		if len(first) > maxTagsPerNote {
			rt.Fatalf("too many tags: %d", len(first))
		}
		for _, tag := range first {
			canonical, ok := normalizeTagBody(tag)
			if !ok || canonical != tag {
				rt.Fatalf("non-canonical tag %q", tag)
			}
			if utf8.RuneCountInString(tag) > maxTagRunes {
				rt.Fatalf("tag %q too long", tag)
			}
			for _, r := range tag {
				if unicode.IsControl(r) || unicode.IsSpace(r) || isBiDiControl(r) || isLineSeparator(r) {
					rt.Fatalf("tag %q kept unsafe rune %U", tag, r)
				}
			}
		}
	})
}

func TestTagScanConcurrentCallsAndPageRenders(t *testing.T) {
	notes := pageTagNotes()
	own := make([]memo, 0, len(notes))
	for _, item := range notes {
		if item.Creator == "users/reader" && item.State == "NORMAL" {
			own = append(own, item)
		}
	}
	raw, _ := json.Marshal(memoPage{Memos: own})
	a := &app{client: newClient("https://memos.example.com", testToken), username: "reader", creator: "users/reader", receipts: newWriteStore("")}
	a.client.http.Transport = checklistTransport(func(r *http.Request) (*http.Response, error) {
		status, body := 400, ""
		if r.Method == http.MethodGet && r.Header.Get("Authorization") == "Bearer "+testToken && r.URL.Host == "memos.example.com" {
			if r.URL.Path == "/api/memos" && strings.Contains(r.URL.Query().Get("filter"), `creator == "users/reader"`) {
				status, body = 200, string(raw)
			} else if strings.HasPrefix(r.URL.Path, "/api/memos/") {
				id := strings.TrimPrefix(r.URL.Path, "/api/memos/")
				for _, item := range notes {
					if memoID(item.Name) == id {
						data, _ := json.Marshal(item)
						status, body = 200, string(data)
					}
				}
			}
		}
		return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	var wg sync.WaitGroup
	errCh := make(chan error, 64)
	for worker := range 8 {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for iter := range 8 {
				version := 1 + (worker+iter)%6
				switch (worker + iter) % 3 {
				case 0:
					if _, err := a.callTool(t.Context(), tagsTool, []byte(`{}`)); err != nil {
						errCh <- err
						return
					}
				case 1:
					if _, err := a.callTool(t.Context(), tagsTool, []byte(`{"tag":"工作/"}`)); err != nil {
						errCh <- err
						return
					}
				case 2:
					req := &ext.UIRequest{UIParams: wire.UIParams{Locale: []string{"en", "ja", "zh-Hans"}[worker%3], UIVersion: version}}
					v, err := a.render(t.Context(), req)
					if err != nil {
						errCh <- err
						return
					}
					if err := wire.CheckView(v); err != nil {
						errCh <- err
						return
					}
					res, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
						Locale: req.Locale, UIVersion: version, Action: "tag", State: v.State, Values: map[string]string{"tag": "阅读"},
					}})
					if err != nil || res.View == nil {
						errCh <- fmt.Errorf("tag action: %v", err)
						return
					}
					if err := wire.CheckView(res.View); err != nil {
						errCh <- err
						return
					}
				}
			}
		}(worker)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}
}
