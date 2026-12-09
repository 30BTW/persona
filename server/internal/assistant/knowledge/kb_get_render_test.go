package knowledge

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kb"
)

func TestKBGetRecentCharsBudget(t *testing.T) {
	zero := 0
	huge := 999999
	cases := []struct {
		name    string
		section string
		recent  *int
		wantSec string
		wantCh  int
		wantErr bool
	}{
		{"default", "", nil, "", kbGetDefaultRecentChars, false},
		{"all", "ALL", nil, "all", kbGetDefaultRecentChars, false},
		{"compact omits messages by default", "compact", nil, "compact", 0, false},
		{"meta omits messages", "meta", nil, "meta", 0, false},
		{"summary omits messages", "summary", nil, "summary", 0, false},
		{"log omits messages", "log", nil, "log", 0, false},
		{"messages uses default budget", "messages", nil, "messages", kbGetDefaultRecentChars, false},
		{"explicit zero recent_chars", "all", &zero, "all", 0, false},
		{"explicit huge recent_chars capped", "messages", &huge, "messages", kbGetMaxRecentChars, false},
		{"invalid section errors", "bogus", nil, "", 0, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sec, ch, err := KBGetRecentChars(tc.section, tc.recent)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error for section %q", tc.section)
				}
				return
			}
			if err != nil || sec != tc.wantSec || ch != tc.wantCh {
				t.Fatalf("KBGetRecentChars(%q, %v) = (%q, %d, %v), want (%q, %d, nil)", tc.section, tc.recent, sec, ch, err, tc.wantSec, tc.wantCh)
			}
		})
	}
}

func TestRenderKBGetSectionsAndCompactView(t *testing.T) {
	dir := t.TempDir()
	st, err := kb.NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	e := &kb.Engine{Store: st}
	now := time.Now().UTC()

	people := make([]string, 300)
	for i := range people {
		people[i] = fmt.Sprintf("lark-%06d", i)
	}
	if err := st.PutProject(&kb.Project{
		Slug:    "alpha",
		Name:    "Alpha Platform",
		Kind:    "long",
		Status:  "active",
		Goal:    "Unify search",
		People:  people,
		Created: now,
		Updated: now,
	}); err != nil {
		t.Fatal(err)
	}
	var sumLines []string
	for i := 1; i <= 20; i++ {
		sumLines = append(sumLines, fmt.Sprintf("Summary line %02d: detailed milestone update.", i))
	}
	if err := st.PutSummary(kb.KindProject, "alpha", strings.Join(sumLines, "\n")+"\n"); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 40; i++ {
		if err := st.AppendLog("alpha", now.Add(time.Duration(i)*time.Minute), "chat", fmt.Sprintf("entry-%02d", i)); err != nil {
			t.Fatal(err)
		}
	}

	d, err := e.Get(kb.KindProject, "alpha", 0)
	if err != nil {
		t.Fatal(err)
	}

	t.Run("compact view folds people and caps log tail", func(t *testing.T) {
		out := RenderKBGet(e, kb.KindProject, d, "compact", 0, 0, time.UTC, i18n.En, "", nil, nil, nil)
		if !strings.Contains(out, "meta.json (compact):") || !strings.Contains(out, "[people folded: 8 of 300 shown") {
			t.Fatalf("compact view did not fold people:\n%s", out)
		}
		if !strings.Contains(out, "log.md (latest 8):") || !strings.Contains(out, "entry-40") || strings.Contains(out, "entry-01") {
			t.Fatalf("compact view log tail wrong:\n%s", out)
		}
		if !strings.Contains(out, "[compact view; pass section=meta|summary|log|messages|all") {
			t.Fatalf("compact view missing guidance footer:\n%s", out)
		}
		if EstTokens(out) > 2500 {
			t.Fatalf("compact view too large: %d est tokens", EstTokens(out))
		}
	})

	t.Run("meta section omits summary and log", func(t *testing.T) {
		out := RenderKBGet(e, kb.KindProject, d, "meta", 0, 0, time.UTC, i18n.En, "", nil, nil, nil)
		if !strings.Contains(out, "meta.json:") || strings.Contains(out, "summary.md:") || strings.Contains(out, "log.md") {
			t.Fatalf("meta section leaked other sections:\n%s", out)
		}
	})

	t.Run("summary section paginates with limit and offset", func(t *testing.T) {
		out := RenderKBGet(e, kb.KindProject, d, "summary", 5, 5, time.UTC, i18n.En, "", nil, nil, nil)
		if strings.Contains(out, "meta.json:") || !strings.Contains(out, "Summary line 06") || !strings.Contains(out, "Summary line 10") || strings.Contains(out, "Summary line 05") || strings.Contains(out, "Summary line 11") {
			t.Fatalf("summary pagination mismatch:\n%s", out)
		}
		if !strings.Contains(out, "[showing lines 6-10 of 20; pass offset=10, limit=5 for more]") {
			t.Fatalf("summary pagination missing notice:\n%s", out)
		}
	})

	t.Run("log section paginates backward from latest", func(t *testing.T) {
		p1 := RenderKBGet(e, kb.KindProject, d, "log", 5, 0, time.UTC, i18n.En, "", nil, nil, nil)
		if !strings.Contains(p1, "entry-40") || !strings.Contains(p1, "entry-36") || strings.Contains(p1, "entry-35") || !strings.Contains(p1, "offset=5, limit=5") {
			t.Fatalf("log page 1 mismatch:\n%s", p1)
		}
		p2 := RenderKBGet(e, kb.KindProject, d, "log", 5, 5, time.UTC, i18n.En, "", nil, nil, nil)
		if !strings.Contains(p2, "entry-35") || !strings.Contains(p2, "entry-31") || strings.Contains(p2, "entry-36") || strings.Contains(p2, "entry-30") {
			t.Fatalf("log page 2 mismatch:\n%s", p2)
		}
	})

	t.Run("messages section paginates chat messages", func(t *testing.T) {
		chat := &kb.Chat{ID: "lark-c1", Source: "lark", SourceID: "c1", Kind: "group", Name: "Ops", Created: now}
		if err := st.PutChat(chat); err != nil {
			t.Fatal(err)
		}
		var lines []kb.Line
		for i := 1; i <= 12; i++ {
			lines = append(lines, kb.Line{At: now.Add(time.Duration(i) * time.Minute), Sender: "Ada", Text: fmt.Sprintf("msg-%02d", i)})
		}
		if err := st.AppendMessages(chat, lines); err != nil {
			t.Fatal(err)
		}
		cd, err := e.Get(kb.KindChat, "lark-c1", 12000)
		if err != nil {
			t.Fatal(err)
		}
		out := RenderKBGet(e, kb.KindChat, cd, "messages", 4, 2, time.UTC, i18n.En, "", nil, nil, nil)
		if strings.Contains(out, "meta.json:") || !strings.Contains(out, "Messages, last 7 days:") || !strings.Contains(out, "[showing lines 3-6") {
			t.Fatalf("messages pagination mismatch:\n%s", out)
		}
	})

	t.Run("bounded default uses head+tail and byte offset while sectioned keeps line offset", func(t *testing.T) {
		bigChat := &kb.Chat{ID: "lark-huge", Source: "lark", SourceID: "huge", Kind: "group", Name: "Huge", People: people, Created: now}
		if err := st.PutChat(bigChat); err != nil {
			t.Fatal(err)
		}
		var msgs []kb.Line
		for i := 1; i <= 200; i++ {
			msgs = append(msgs, kb.Line{At: now.Add(time.Duration(i) * time.Minute), Sender: "Bob", Text: fmt.Sprintf("bulk-msg-%03d %s", i, strings.Repeat("x", 60))})
		}
		if err := st.AppendMessages(bigChat, msgs); err != nil {
			t.Fatal(err)
		}
		hd, err := e.Get(kb.KindChat, "lark-huge", 24000)
		if err != nil {
			t.Fatal(err)
		}
		// Default full view: head+tail bounded to DefaultKBGetMaxBytes, offset is byte offset.
		fullBounded := RenderKBGetBounded(e, kb.KindChat, hd, "", 0, 0, 0, time.UTC, i18n.En, "", nil, nil, nil)
		if len(fullBounded) > DefaultKBGetMaxBytes || !strings.Contains(fullBounded, "[kb_get omitted ") || !strings.Contains(fullBounded, "bulk-msg-200") {
			t.Fatalf("bounded default mismatch (len=%d):\n%s", len(fullBounded), fullBounded)
		}
		bytePage := RenderKBGetBounded(e, kb.KindChat, hd, "", 0, 2048, 200, time.UTC, i18n.En, "", nil, nil, nil)
		if len(bytePage) > 2048 || !strings.Contains(bytePage, "[kb_get page offset=") {
			t.Fatalf("byte-offset page mismatch (len=%d):\n%s", len(bytePage), bytePage)
		}
		// Sectioned view: offset is line offset; explicit maxBytes caps the section without double-offsetting.
		secPage := RenderKBGetBounded(e, kb.KindProject, d, "summary", 5, 0, 5, time.UTC, i18n.En, "", nil, nil, nil)
		if !strings.Contains(secPage, "Summary line 06") || !strings.Contains(secPage, "[showing lines 6-10 of 20") {
			t.Fatalf("sectioned line-offset mismatch:\n%s", secPage)
		}
		secCapped := RenderKBGetBounded(e, kb.KindChat, hd, "messages", 100, 1500, 2, time.UTC, i18n.En, "", nil, nil, nil)
		if len(secCapped) > 1500 || !strings.Contains(secCapped, "[kb_get omitted ") {
			t.Fatalf("sectioned max_bytes cap mismatch (len=%d):\n%s", len(secCapped), secCapped)
		}
	})
}
