package ui

import (
	"context"
	"encoding/csv"
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/persona-extensions/extensions/token-usage/internal/budget"
	"github.com/nwverse/persona-extensions/extensions/token-usage/internal/hub"
	"github.com/nwverse/persona-extensions/extensions/token-usage/internal/store"
)

func TestCSVSafeCellNeutralizesFormulaPrefixesAndPreservesNormalText(t *testing.T) {
	for _, tc := range []struct {
		name string
		in   string
		want string
	}{
		{"empty", "", ""},
		{"ordinary ascii", "m-a", "m-a"},
		{"ordinary model with punctuation", "google/gemini-2.5-pro", "google/gemini-2.5-pro"},
		{"at-sign mid-string", "qwen3:32b@2026", "qwen3:32b@2026"},
		{"operators mid-string", "a+b-c=d", "a+b-c=d"},
		{"chinese fallback", "终端直接打开", "终端直接打开"},
		{"english fallback", "Direct terminal", "Direct terminal"},
		{"leading spaces with safe text", "  desk  ", "  desk  "},
		{"already single-quoted", "'=SUM(A1:A2)", "'=SUM(A1:A2)"},

		{"leading equals", `=HYPERLINK("https://example.com","click")`, `'=HYPERLINK("https://example.com","click")`},
		{"leading plus", `+cmd|' /C calc'!A0`, `'+cmd|' /C calc'!A0`},
		{"leading minus", `-2+3+cmd|' /C calc'!A0`, `'-2+3+cmd|' /C calc'!A0`},
		{"leading at", `@SUM(1+1)*cmd|' /C calc'!A0`, `'@SUM(1+1)*cmd|' /C calc'!A0`},
		{"leading tab", "\talpha", "'\talpha"},
		{"leading tab before formula", "\t=1+1", "'\t=1+1"},
		{"leading carriage return", "\ralpha", "'\ralpha"},
		{"leading line feed", "\n=1+1", "'\n=1+1"},
		{"leading spaces before equals", "   =1+1", "'   =1+1"},
		{"leading ideographic space before plus", "\u3000+1+1", "'\u3000+1+1"},
		{"leading nbsp before minus", "\u00a0-1+1", "'\u00a0-1+1"},
		{"leading nul control before equals", "\x00=1+1", "'\x00=1+1"},
		{"leading vertical tab before at", "\v@SUM(1,2)", "'\v@SUM(1,2)"},
		{"leading bom before equals", "\uFEFF=1+1", "'\uFEFF=1+1"},
		{"leading zwsp before plus", "\u200B+1+1", "'\u200B+1+1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := csvSafeCell(tc.in)
			if got != tc.want {
				t.Fatalf("csvSafeCell(%q) = %q, want %q", tc.in, got, tc.want)
			}
			// Neutralization must be idempotent.
			if again := csvSafeCell(got); again != got {
				t.Fatalf("csvSafeCell is not idempotent on %q: got %q then %q", tc.in, got, again)
			}
		})
	}
}

func TestDetailCSVExportNeutralizesInjectionsAndPreservesRFC4180AndNumbers(t *testing.T) {
	st := store.Open("")
	t0, err := time.ParseInLocation("2006-01-02 15", "2026-11-13 09", loc)
	if err != nil {
		t.Fatal(err)
	}
	// Mix formula-bearing names (with commas, quotes, newlines, leading spaces/controls) and ordinary names.
	if _, err := st.Merge(`=cmd|' /C calc'!A0`, []store.Bucket{
		{
			Minute:     t0.Unix(),
			Model:      `  +SUM(1,2),"quoted"`,
			Launcher:   "\t@IMPORTXML(\"https://example.com\",\"//a\")",
			Input:      1200,
			CacheWrite: 30,
			CacheRead:  400,
			Output:     50,
			Requests:   3,
		},
	}, loc); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Merge("-workstation\nline2", []store.Bucket{
		{
			Minute:   t0.Unix() + 60,
			Model:    "\uFEFF=1+1",
			Launcher: "\rlauncher",
			Input:    -500, // Numeric columns must stay raw numbers, never quote-prefixed.
			Output:   25,
			Requests: 1,
		},
	}, loc); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Merge("desk", []store.Bucket{
		{
			Minute:   t0.Unix() + 120,
			Model:    "claude-sonnet-4-5",
			Launcher: "",
			Input:    100,
			Output:   20,
			Requests: 1,
		},
	}, loc); err != nil {
		t.Fatal(err)
	}

	a := New(st, budget.Open(""), hub.New("http://hub.example", "tok", nil), fixedNow, func() *time.Location { return loc })

	for _, locale := range []string{"zh-Hans", "en"} {
		t.Run(locale, func(t *testing.T) {
			res, err := a.Act(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{
				Locale: locale,
				Action: "export",
				State:  `{"tab":"detail","days":7}`,
			}})
			if err != nil {
				t.Fatal(err)
			}
			if res.View == nil {
				t.Fatal("export returned nil view")
			}
			if err := wire.CheckView(res.View); err != nil {
				t.Fatalf("view rejected: %v", err)
			}
			code, ok := csvOf(res.View)
			if !ok {
				t.Fatal("missing CSV component")
			}
			if !utf8.ValidString(code.Text) {
				t.Fatal("CSV text is not valid UTF-8")
			}

			// Parse back with standard RFC-4180 csv.Reader to ensure escaping stays valid and unambiguous.
			parsed, err := csv.NewReader(strings.NewReader(code.Text)).ReadAll()
			if err != nil {
				t.Fatalf("exported CSV failed RFC-4180 parse: %v\n%s", err, code.Text)
			}
			if len(parsed) != 4 { // 1 header + 3 data rows
				t.Fatalf("parsed %d CSV rows, want 4:\n%s", len(parsed), code.Text)
			}

			// Keys sort lexicographically by raw machine name: "-workstation\nline2", "=cmd|...", "desk".
			row0 := parsed[1]
			if row0[1] != "'-workstation\nline2" || row0[2] != "'\uFEFF=1+1" || row0[3] != "'\rlauncher" {
				t.Errorf("row 0 text cells not neutralized properly: %q", row0)
			}
			if row0[4] != "-500" || row0[7] != "25" || row0[8] != "1" {
				t.Errorf("row 0 numeric cells altered: %q", row0)
			}

			row1 := parsed[2]
			if row1[1] != `'=cmd|' /C calc'!A0` || row1[2] != `'  +SUM(1,2),"quoted"` || row1[3] != "'\t@IMPORTXML(\"https://example.com\",\"//a\")" {
				t.Errorf("row 1 text cells not neutralized properly: %q", row1)
			}
			if row1[4] != "1200" || row1[5] != "30" || row1[6] != "400" || row1[7] != "50" || row1[8] != "3" {
				t.Errorf("row 1 numeric cells altered: %q", row1)
			}

			row2 := parsed[3]
			wantLauncher := "终端直接打开"
			if locale == "en" {
				wantLauncher = "Direct terminal"
			}
			if row2[1] != "desk" || row2[2] != "claude-sonnet-4-5" || row2[3] != wantLauncher {
				t.Errorf("row 2 normal text cells altered: %q", row2)
			}
		})
	}
}

func TestCSVTruncationRespectsByteBoundWholeRowsAndValidUTF8(t *testing.T) {
	t.Run("oversized single record truncates to header cleanly", func(t *testing.T) {
		st := store.Open("")
		t0, _ := time.ParseInLocation("2006-01-02", "2026-11-13", loc)
		huge := "=" + strings.Repeat("汉", 70_000) // > 210 KB in UTF-8, exceeds csvMost
		if _, err := st.Merge("desk", []store.Bucket{
			{Minute: t0.Unix(), Model: huge, Input: 42, Requests: 1},
		}, loc); err != nil {
			t.Fatal(err)
		}
		a := New(st, budget.Open(""), hub.New("http://hub.example", "tok", nil), fixedNow, func() *time.Location { return loc })
		v := renderLocale(t, a, "en", `{"tab":"detail","days":7,"csv":true}`)
		code, ok := csvOf(v)
		if !ok || !code.Truncated {
			t.Fatalf("expected truncated CSV component, got ok=%v truncated=%v", ok, code.Truncated)
		}
		if len(code.Text) > csvMost || !utf8.ValidString(code.Text) {
			t.Fatalf("CSV length=%d validUTF8=%v exceeds bound %d", len(code.Text), utf8.ValidString(code.Text), csvMost)
		}
		rows, err := csv.NewReader(strings.NewReader(code.Text)).ReadAll()
		if err != nil || len(rows) != 1 {
			t.Fatalf("expected header-only valid CSV, got len=%d err=%v", len(rows), err)
		}
		if !strings.Contains(flatten(v), "showing the first 0 of 1 rows") {
			t.Fatalf("missing truncation count notice:\n%s", flatten(v))
		}
	})

	t.Run("multi-byte UTF-8 and neutralized formula rows cut cleanly on whole record boundary", func(t *testing.T) {
		records := make([][]string, 0, 500)
		for i := 0; i < 500; i++ {
			model := csvSafeCell(fmt.Sprintf("=模型-%04d-%s", i, strings.Repeat("字", 150)))
			records = append(records, []string{"2026-11-13", "desk", model, "cli", "10", "0", "0", "5", "1"})
		}
		text, shown := csvText(records, enTexts.csvHeader)
		if shown <= 0 || shown >= len(records) {
			t.Fatalf("shown = %d out of %d, want partial truncation", shown, len(records))
		}
		if len(text) > csvMost || !utf8.ValidString(text) {
			t.Fatalf("truncated CSV len=%d validUTF8=%v exceeds %d", len(text), utf8.ValidString(text), csvMost)
		}
		parsed, err := csv.NewReader(strings.NewReader(text)).ReadAll()
		if err != nil {
			t.Fatalf("truncated CSV failed RFC-4180 parse: %v", err)
		}
		if len(parsed) != shown+1 {
			t.Fatalf("parsed %d rows (including header), want %d", len(parsed), shown+1)
		}
		for i, row := range parsed[1:] {
			if !strings.HasPrefix(row[2], "'=") {
				t.Fatalf("row %d lost formula neutralization: %q", i, row[2])
			}
		}
	})
}
