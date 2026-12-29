package main

import (
	"encoding/base64"
	"fmt"
	"math/rand/v2"
	"net/url"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/wire"
)

func randomExportContent(rng *rand.Rand, password string, step int) string {
	pieces := []string{"plain text", "汉字内容", "a", "", " ", "Basic setup instructions", "line", "🙂"}
	basic := base64.StdEncoding.EncodeToString([]byte(testUsername + ":" + password))
	switch step % 6 {
	case 0:
		return ""
	case 1:
		return strings.Repeat("x", 2100)
	case 2:
		return strings.Repeat("字", 600) + "\n" + strings.Repeat("字", 600)
	case 3:
		lines := []string{
			"secret " + password,
			"encoded " + strings.ReplaceAll(url.QueryEscape(password), "%2F", "%2f"),
			"path " + strings.ReplaceAll(url.PathEscape(password), "%2F", "%2f"),
			"upper " + url.PathEscape(password),
			"configured basic " + basic,
			"split " + password[:4] + "\u200b" + password[4:],
			"auth Bearer abc123456",
			"basic dXNlcjpwYXNz",
			"url https://user:secretpass@example.com/a",
			"Basic setup instructions",
			"control \u202e\u200b\x07",
		}
		return strings.Join(lines, "\r\n")
	case 4:
		var lines []string
		for i := range rng.IntN(8) {
			line := pieces[rng.IntN(len(pieces))] + fmt.Sprintf(" %d ", i)
			if rng.IntN(4) == 0 {
				line += password
			}
			if rng.IntN(5) == 0 {
				line += "\u202e\u200b"
			}
			if rng.IntN(6) == 0 {
				line += strings.Repeat("字", 400)
			}
			lines = append(lines, line)
		}
		return strings.Join(lines, "\n")
	default:
		var lines []string
		for i := range 30 + rng.IntN(40) {
			line := fmt.Sprintf("line-%02d %s", i, pieces[rng.IntN(len(pieces))])
			if rng.IntN(7) == 0 {
				line += " " + password[:6] + "\u200d" + password[6:]
			}
			lines = append(lines, line)
		}
		return strings.Join(lines, "\n")
	}
}

func TestPageKindFilterAndMarkdownExportProperty(t *testing.T) {
	clearProxyEnv(t)
	password := "p@ss/w d"
	basic := base64.StdEncoding.EncodeToString([]byte(testUsername + ":" + password))
	queryEncoded := strings.ReplaceAll(url.QueryEscape(password), "%2F", "%2f")
	pathEncoded := strings.ReplaceAll(url.PathEscape(password), "%2F", "%2f")
	secrets := []string{strings.ToLower(password), strings.ToLower(basic), queryEncoded, pathEncoded, "abc123456", "dxnlcjpwyxnz", "secretpass", "user:secretpass"}

	coverage := map[string]int{}
	inc := func(name string) { coverage[name]++ }

	const seeds = 18
	for seed := range seeds {
		rng := rand.New(rand.NewPCG(uint64(2000+seed), uint64(9000+seed)))
		f := newPageFixtureServer(t, nil, nil)
		a := f.app()
		for step := range 12 {
			locale := []string{"en", "zh-Hans", "ja"}[step%3]
			version := 1 + (step+seed)%6
			tx := textsFor(locale)
			content := randomExportContent(rng, password, step)
			item := sampleEntry()
			item.ContentType = "text/markdown"

			md := buildFileMarkdownExport(content, testUsername, password)
			if len(md.Text) > maxMarkdownBytes || utf8.RuneCountInString(md.Text) > maxMarkdownRunes {
				t.Fatalf("seed %d step %d: export %d bytes %d runes", seed, step, len(md.Text), utf8.RuneCountInString(md.Text))
			}
			if md.Shown > md.Total || md.Truncated != (md.Shown < md.Total) {
				t.Fatalf("seed %d step %d: export summary %+v", seed, step, md)
			}
			if strings.ContainsAny(md.Text, "\u202e\u200b\u2060\ufeff\x00\x07") {
				t.Fatalf("seed %d step %d: export kept invisible chars: %q", seed, step, md.Text)
			}
			for _, secret := range secrets {
				if strings.Contains(strings.ToLower(md.Text), secret) {
					t.Fatalf("seed %d step %d: export leaked %q: %q", seed, step, secret, md.Text)
				}
			}

			cleaned := redactMultiline(sanitizeMultilineText(content), testUsername, password)
			empty := strings.TrimSpace(cleaned) == ""
			if md.HasContent == empty {
				t.Fatalf("seed %d step %d: HasContent=%v for cleaned=%q", seed, step, md.HasContent, cleaned)
			}
			if empty {
				if md.Text != "" || md.Shown != 0 || md.Total != 0 || md.Truncated {
					t.Fatalf("seed %d step %d: empty export %+v", seed, step, md)
				}
				inc("exportEmpty")
			} else {
				lines := splitExportLines(cleaned)
				var want strings.Builder
				shown := 0
				usedRunes, usedBytes := 0, 0
				for _, line := range lines {
					addRunes, addBytes := utf8.RuneCountInString(line), len(line)
					if shown > 0 {
						addRunes++
						addBytes++
					}
					if usedRunes+addRunes > maxMarkdownRunes || usedBytes+addBytes > maxMarkdownBytes {
						break
					}
					if shown > 0 {
						want.WriteByte('\n')
					}
					want.WriteString(line)
					usedRunes += addRunes
					usedBytes += addBytes
					shown++
				}
				if md.Text != want.String() || md.Shown != shown || md.Total != len(lines) || md.Truncated != (shown < len(lines)) {
					t.Fatalf("seed %d step %d: export mismatch got %+v want shown=%d total=%d", seed, step, md, shown, len(lines))
				}
				if md.Truncated {
					inc("exportTruncated")
				} else {
					inc("exportComplete")
				}
				if md.Shown == 0 {
					inc("exportZeroShown")
				}
				if len(md.Text) > 2*utf8.RuneCountInString(md.Text) {
					inc("cjkBytes")
				}
			}

			req := pageUIRequest(locale, version)
			open := detailViewWithCredentials(req, pageState{Mode: "detail", Path: "Notes/reading.md", ShowMarkdown: true}, item, []byte(content), testUsername, password)
			if err := wire.CheckView(open); err != nil {
				t.Fatalf("seed %d step %d: open CheckView: %v", seed, step, err)
			}
			if n := countPageComponents(open); n > 300 {
				t.Fatalf("seed %d step %d: %d components", seed, step, n)
			}
			if len(open.State) > wire.StateMost {
				t.Fatalf("seed %d step %d: state %d bytes", seed, step, len(open.State))
			}
			code := findPageComponent(open, func(c wire.Component) bool { return c.Type == wire.ComponentCode })
			styled := findPageComponent(open, func(c wire.Component) bool {
				return c.Type == wire.ComponentText && c.Style == wire.TextStyleCode
			})
			if version >= minCodeUIVersion {
				if md.Text != "" && (code == nil || code.Language != "markdown" || code.Text != md.Text) {
					t.Fatalf("seed %d step %d: code component mismatch", seed, step)
				}
				if styled != nil {
					t.Fatalf("seed %d step %d: styled text on modern UI", seed, step)
				}
				inc("codeVersion")
			} else {
				if code != nil {
					t.Fatalf("seed %d step %d: code component below UI version 4", seed, step)
				}
				if md.Text != "" && (styled == nil || styled.Text != md.Text) {
					t.Fatalf("seed %d step %d: styled text mismatch", seed, step)
				}
				inc("textVersion")
			}
			sec := markdownSectionOf(open, tx.markdownTitle)
			if md.HasContent {
				if sec == nil {
					t.Fatalf("seed %d step %d: markdown section missing", seed, step)
				}
				if md.Truncated {
					want := fmt.Sprintf(tx.markdownTruncated, md.Shown, md.Total)
					notice := findPageComponent(open, func(c wire.Component) bool {
						return c.Type == wire.ComponentText && c.Style == wire.TextStyleSecondary && c.Text == want
					})
					if notice == nil {
						t.Fatalf("seed %d step %d: notice %q missing", seed, step, want)
					}
				} else if len(sec.Items) != 1 {
					t.Fatalf("seed %d step %d: complete export items %+v", seed, step, sec.Items)
				}
				toggle := findPageComponent(open, func(c wire.Component) bool {
					return c.Type == wire.ComponentButton && c.Action != nil && c.Action.ID == "markdown"
				})
				if toggle == nil || toggle.Title != tx.hideMarkdown {
					t.Fatalf("seed %d step %d: hide toggle %+v", seed, step, toggle)
				}
			} else {
				if sec != nil || findPageComponent(open, func(c wire.Component) bool {
					return c.Action != nil && c.Action.ID == "markdown"
				}) != nil {
					t.Fatalf("seed %d step %d: empty content exposed export", seed, step)
				}
				if decodePageViewState(t, open).ShowMarkdown {
					t.Fatalf("seed %d step %d: empty content kept toggle state", seed, step)
				}
			}
			closed := detailViewWithCredentials(req, pageState{Mode: "detail", Path: "Notes/reading.md"}, item, []byte(content), testUsername, password)
			if err := wire.CheckView(closed); err != nil {
				t.Fatalf("seed %d step %d: closed CheckView: %v", seed, step, err)
			}
			if markdownSectionOf(closed, tx.markdownTitle) != nil {
				t.Fatalf("seed %d step %d: closed view shows excerpt", seed, step)
			}

			// Page kind filter over loaded results.
			entries := make([]fileEntry, 0, 8)
			for i := range 8 {
				ct := []string{"text/markdown", "text/plain", "image/png", "application/octet-stream", ""}[rng.IntN(5)]
				suffix := []string{"md", "txt", "png", "bin"}[rng.IntN(4)]
				rel := fmt.Sprintf("Notes/f-%d-%d.%s", seed, i, suffix)
				entries = append(entries, digestItem(rel, rel, ct, "Tue, 10 Nov 2026 10:00:00 GMT", int64(i+1), 10))
			}
			kind := []string{"", "markdown", "text"}[(step+seed)%3]
			if step%5 == 4 {
				entries = entries[:0]
				for i := range 4 {
					rel := fmt.Sprintf("Notes/other-%d-%d.png", seed, i)
					entries = append(entries, digestItem(rel, rel, "image/png", "Tue, 10 Nov 2026 10:00:00 GMT", int64(i+1), 10))
				}
				kind = "markdown"
			}
			if step%6 == 5 {
				entries = entries[:0]
				for i := range 260 {
					rel := fmt.Sprintf("Notes/many-%d-%03d.md", seed, i)
					entries = append(entries, digestItem(rel, rel, "text/markdown", "Tue, 10 Nov 2026 10:00:00 GMT", int64(i+1), 10))
				}
				kind = ""
			}
			f.mu.Lock()
			f.entries = entries
			f.contents = nil
			f.mu.Unlock()
			v, err := a.page(t.Context(), req, pageState{Query: "notes", Kind: kind})
			if err != nil {
				t.Fatalf("seed %d step %d: page: %v", seed, step, err)
			}
			if err := wire.CheckView(v); err != nil {
				t.Fatalf("seed %d step %d: page CheckView: %v", seed, step, err)
			}
			if len(v.State) > wire.StateMost {
				t.Fatalf("seed %d step %d: page state %d bytes", seed, step, len(v.State))
			}
			wantRows := 0
			for _, e := range entries {
				if kind == "" || classifyFileKind(e.ContentType, strings.TrimPrefix(e.Href, "/remote.php/dav/files/"+testUsername+"/")) == kind {
					wantRows++
				}
			}
			if wantRows > maxViewRecords {
				wantRows = maxViewRecords
			}
			rows := len(pageRowPaths(v.Sections[0]))
			if rows != wantRows {
				t.Fatalf("seed %d step %d: kind %q rows %d want %d", seed, step, kind, rows, wantRows)
			}
			if len(entries) > maxViewRecords {
				if v.Sections[0].Footer == "" {
					t.Fatalf("seed %d step %d: truncated loaded list missing footer", seed, step)
				}
				inc("footerTruncated")
			} else if v.Sections[0].Footer != "" {
				t.Fatalf("seed %d step %d: filtered small list reported truncation", seed, step)
			} else if kind != "" {
				inc("noFooterFiltered")
			}
			seg := findPageComponent(v, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented })
			if version >= minSegmentedUIVersion {
				if seg == nil || seg.Name != "kind" {
					t.Fatalf("seed %d step %d: segmented missing", seed, step)
				}
				inc("segmentedVersion")
			} else {
				if seg != nil {
					t.Fatalf("seed %d step %d: segmented on v1", seed, step)
				}
				inc("buttonVersion")
			}
			switch kind {
			case "":
				inc("kindAllRows")
			case "markdown":
				inc("kindMarkdownRows")
			case "text":
				inc("kindTextRows")
			}
			if rows == 0 && kind != "" {
				inc("emptyKindMatch")
			}
			if kind != "" {
				clear := findPageComponent(v, func(c wire.Component) bool {
					return c.Action != nil && c.Action.ID == clearKindAction
				})
				if clear == nil {
					t.Fatalf("seed %d step %d: clear kind action missing", seed, step)
				}
				inc("clearAction")
			}
		}
	}
	for _, name := range []string{
		"exportEmpty", "exportTruncated", "exportComplete", "exportZeroShown", "cjkBytes",
		"codeVersion", "textVersion", "segmentedVersion", "buttonVersion",
		"kindAllRows", "kindMarkdownRows", "kindTextRows", "emptyKindMatch", "clearAction",
		"footerTruncated", "noFooterFiltered",
	} {
		if coverage[name] == 0 {
			t.Fatalf("anti-vacuity failure: coverage %q is zero (all=%v)", name, coverage)
		}
	}
}
