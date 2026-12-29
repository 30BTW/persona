package main

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/wire"
)

func doAction(t *testing.T, a *app, action, locale string, version int, values map[string]string, st pageState) *wire.ActionResult {
	t.Helper()
	res, err := a.action(context.Background(), uiReq(action, locale, version, values, st))
	if err != nil {
		t.Fatal(err)
	}
	checkView(t, res.View)
	return res
}

func stateFromView(t *testing.T, v *wire.View) pageState {
	t.Helper()
	var st pageState
	if err := json.Unmarshal([]byte(v.State), &st); err != nil {
		t.Fatalf("view state %q: %v", v.State, err)
	}
	return st
}

func TestCustomArticleSubmitAndBothModes(t *testing.T) {
	tr := &staticTranslator{text: "译文段落"}
	a := testApp(t, tr)
	ctx := context.Background()
	passage := "The resilient merchant carried a lantern along the quay.\nA second resilient lantern glowed near the harbor."

	res, err := a.action(ctx, uiReq("set-custom", "zh-Hans", 6, map[string]string{"custom_text": passage}, pageState{}))
	if err != nil {
		t.Fatal(err)
	}
	checkView(t, res.View)
	if got := a.store.snapshot().CustomText; got != passage {
		t.Fatalf("stored custom text = %q, want %q", got, passage)
	}
	if tr.calls != 2 {
		t.Fatalf("translation calls = %d, want 2 (one per paragraph)", tr.calls)
	}
	text := viewText(res.View)
	for _, want := range []string{"The resilient merchant carried a lantern", "译文段落", "恢复示例短文", "正在读你粘贴的文章"} {
		if !strings.Contains(text, want) {
			t.Fatalf("translation view missing %q:\n%s", want, text)
		}
	}
	for _, forbidden := range []string{"A morning in the harbor", "再显示一段", "释义来自 ECDICT"} {
		if strings.Contains(text, forbidden) {
			t.Fatalf("custom translation view kept sample chrome %q:\n%s", forbidden, text)
		}
	}

	res = doAction(t, a, "mode", "zh-Hans", 6, map[string]string{"mode": modeVocabulary}, pageState{})
	text = viewText(res.View)
	for _, want := range []string{"The resilient merchant carried a lantern", "出现 2 次", "lantern", "恢复示例短文"} {
		if !strings.Contains(text, want) {
			t.Fatalf("vocabulary view missing %q:\n%s", want, text)
		}
	}
	for _, forbidden := range []string{"译文段落", "A morning in the harbor", "再显示一段", "释义来自 ECDICT"} {
		if strings.Contains(text, forbidden) {
			t.Fatalf("custom vocabulary view kept %q:\n%s", forbidden, text)
		}
	}

	reopened := openStore(filepath.Dir(a.store.path), t.Logf)
	if got := reopened.snapshot().CustomText; got != passage {
		t.Fatalf("reopened custom text = %q, want %q", got, passage)
	}
}

func TestCustomArticleSanitizesControlAndBidi(t *testing.T) {
	a := testApp(t, &staticTranslator{text: "译"})
	raw := string([]byte{0xff, 0xfe}) + "Hello\x00 \x07world\x1b\r\n\r\nSecond\u202eline\u2066with\u200fbidi\ufeff and\u200bzero"
	res := doAction(t, a, "set-custom", "zh-Hans", 6, map[string]string{"custom_text": raw}, pageState{})
	got := a.store.snapshot().CustomText
	want := "Hello world\n\nSecondlinewithbidi andzero"
	if got != want {
		t.Fatalf("sanitized custom text = %q, want %q", got, want)
	}
	if !utf8.ValidString(got) {
		t.Fatalf("stored custom text is not valid UTF-8: %q", got)
	}
	for _, bad := range []string{"\u202e", "\u2066", "\u200f", "\ufeff", "\u200b", "\x00", "\x07", "\x1b", "\r"} {
		if strings.Contains(got, bad) {
			t.Fatalf("stored custom text kept %q: %q", bad, got)
		}
	}
	text := viewText(res.View)
	if !strings.Contains(text, "Hello world") || !strings.Contains(text, "Secondlinewithbidi andzero") {
		t.Fatalf("cleaned text not rendered:\n%s", text)
	}
}

func TestCustomArticleRejectsEmptyAndTooLong(t *testing.T) {
	for _, locale := range []string{"zh-Hans", "en", "ja"} {
		t.Run(locale, func(t *testing.T) {
			tr := &staticTranslator{text: "译"}
			a := testApp(t, tr)
			tx := textsFor(locale)
			res := doAction(t, a, "set-custom", locale, 6, map[string]string{"custom_text": " \n\t\u202e\u200b "}, pageState{})
			if got := a.store.snapshot().CustomText; got != "" {
				t.Fatalf("empty input stored %q", got)
			}
			text := viewText(res.View)
			if !strings.Contains(text, tx.noticeCustomEmpty) {
				t.Fatalf("missing empty notice %q:\n%s", tx.noticeCustomEmpty, text)
			}
			if strings.Contains(text, tx.customActive) {
				t.Fatalf("empty input activated custom reading:\n%s", text)
			}

			long := strings.Repeat("a", maxCustomTextRunes+1)
			res = doAction(t, a, "set-custom", locale, 6, map[string]string{"custom_text": long}, pageState{})
			if got := a.store.snapshot().CustomText; got != "" {
				t.Fatalf("too-long input stored %d runes", utf8.RuneCountInString(got))
			}
			text = viewText(res.View)
			if !strings.Contains(text, tx.noticeCustomTooLong) {
				t.Fatalf("missing too-long notice %q:\n%s", tx.noticeCustomTooLong, text)
			}

			exact := strings.Repeat("b", maxCustomTextRunes)
			res = doAction(t, a, "set-custom", locale, 6, map[string]string{"custom_text": exact}, pageState{})
			if got := a.store.snapshot().CustomText; got != exact {
				t.Fatalf("exact %d-rune input stored %d runes", maxCustomTextRunes, utf8.RuneCountInString(got))
			}
			text = viewText(res.View)
			if !strings.Contains(text, tx.customActive) {
				t.Fatalf("accepted input did not activate custom reading:\n%s", text)
			}
			if strings.Contains(text, tx.noticeCustomEmpty) || strings.Contains(text, tx.noticeCustomTooLong) {
				t.Fatalf("accepted input showed a rejection notice:\n%s", text)
			}
		})
	}
}

func TestCustomArticleParagraphCapAndChunking(t *testing.T) {
	t.Run("many paragraphs capped at forty", func(t *testing.T) {
		const wantCap = 40
		var lines []string
		for i := 1; i <= wantCap+5; i++ {
			lines = append(lines, fmt.Sprintf("Paragraph %d talks about a resilient lantern.", i))
		}
		passage := strings.Join(lines, "\n")
		tr := &staticTranslator{text: "译"}
		a := testApp(t, tr)
		res := doAction(t, a, "set-custom", "zh-Hans", 6, map[string]string{"custom_text": passage}, pageState{})
		if got := a.store.snapshot().CustomText; got != passage {
			t.Fatalf("stored full passage was changed: %d runes", utf8.RuneCountInString(got))
		}
		if tr.calls != wantCap {
			t.Fatalf("translation calls = %d, want %d", tr.calls, wantCap)
		}
		if !strings.Contains(viewText(res.View), textsFor("zh-Hans").customTruncated) {
			t.Fatalf("truncation note missing:\n%s", viewText(res.View))
		}
		src, custom, truncated := articleFor(a.store.snapshot())
		if !custom || !truncated {
			t.Fatalf("article flags custom=%v truncated=%v", custom, truncated)
		}
		paras, err := blocks(src)
		if err != nil {
			t.Fatal(err)
		}
		if len(paras) != wantCap {
			t.Fatalf("paragraphs = %d, want %d", len(paras), wantCap)
		}
		for i, para := range paras {
			want := fmt.Sprintf("Paragraph %d talks about a resilient lantern.", i+1)
			if para != want {
				t.Fatalf("paragraph %d = %q, want %q", i, para, want)
			}
		}
	})

	t.Run("blank-line separated long paragraphs are never truncated", func(t *testing.T) {
		const wantCap = 40
		for _, count := range []int{11, 17} {
			var lines []string
			for i := range count {
				lines = append(lines, fmt.Sprintf("%s%c", strings.Repeat("ab ", 150), 'A'+i))
			}
			passage := strings.Join(lines, "\n\n")
			if n := utf8.RuneCountInString(passage); n > maxCustomTextRunes {
				t.Fatalf("%d-line fixture has %d runes, want <= %d", count, n, maxCustomTextRunes)
			}
			paras, truncated := customParagraphs(passage)
			if truncated {
				t.Fatalf("%d blank-line paragraphs were reported truncated into %d paragraphs", count, len(paras))
			}
			if len(paras) != 2*count {
				t.Fatalf("%d blank-line paragraphs yielded %d pieces, want %d", count, len(paras), 2*count)
			}
			if len(paras) > wantCap {
				t.Fatalf("%d blank-line paragraphs yielded %d pieces, want <= %d", count, len(paras), wantCap)
			}
			letters := 0
			for i, para := range paras {
				if n := utf8.RuneCountInString(para); n > maxCustomParaRunes {
					t.Fatalf("paragraph has %d runes, want <= %d", n, maxCustomParaRunes)
				}
				if i%2 == 0 {
					if strings.ContainsAny(para, "ABCDEFGHIJKLMNOPQRSTUVWXYZ") {
						t.Fatalf("long piece %d contains another line's marker: %q", i, para)
					}
				} else {
					want := string(rune('A' + i/2))
					if para != want {
						t.Fatalf("tail piece %d = %q, want %q (blank line glued a carried tail)", i, para, want)
					}
				}
				for _, r := range para {
					if r != ' ' && r != '\n' && r != '\t' {
						letters++
					}
				}
			}
			wantLetters := 0
			for _, r := range passage {
				if r != ' ' && r != '\n' && r != '\t' {
					wantLetters++
				}
			}
			if letters != wantLetters {
				t.Fatalf("%d-line letters = %d, want %d", count, letters, wantLetters)
			}
			if count == 17 {
				tr := &staticTranslator{text: "译"}
				a := testApp(t, tr)
				res := doAction(t, a, "set-custom", "zh-Hans", 6, map[string]string{"custom_text": passage}, pageState{})
				if tr.calls > wantCap {
					t.Fatalf("translation calls = %d, want <= %d", tr.calls, wantCap)
				}
				if strings.Contains(viewText(res.View), textsFor("zh-Hans").customTruncated) {
					t.Fatalf("17 blank-line paragraphs were reported truncated on the page:\n%s", viewText(res.View))
				}
			}
		}
	})

	t.Run("truncation notice names forty in every locale", func(t *testing.T) {
		var lines []string
		for i := 1; i <= 45; i++ {
			lines = append(lines, fmt.Sprintf("Short paragraph %d.", i))
		}
		passage := strings.Join(lines, "\n")
		for _, locale := range []string{"zh-Hans", "en", "ja"} {
			a := testApp(t, &staticTranslator{text: "译"})
			if !a.store.setCustomText(passage) {
				t.Fatal("setCustomText failed")
			}
			v, err := a.render(context.Background(), uiReq("", locale, 6, nil, pageState{}))
			if err != nil {
				t.Fatal(err)
			}
			checkView(t, v)
			tx := textsFor(locale)
			if !strings.Contains(tx.customTruncated, "40") || strings.Contains(tx.customTruncated, "20") {
				t.Fatalf("%s truncation notice does not name 40: %q", locale, tx.customTruncated)
			}
			if !strings.Contains(viewText(v), tx.customTruncated) {
				t.Fatalf("%s truncation notice missing:\n%s", locale, viewText(v))
			}
		}
	})

	t.Run("multi-line long passage keeps every line", func(t *testing.T) {
		var lines []string
		for i := range 11 {
			lines = append(lines, fmt.Sprintf("%s%c", strings.Repeat("ab ", 150), 'a'+i))
		}
		passage := strings.Join(lines, "\n")
		if n := utf8.RuneCountInString(passage); n != 11*451+10 {
			t.Fatalf("fixture has %d runes", n)
		}
		paras, truncated := customParagraphs(passage)
		if truncated {
			t.Fatalf("11 long lines were reported truncated into %d paragraphs", len(paras))
		}
		if len(paras) == 0 || len(paras) > maxCustomParas {
			t.Fatalf("paragraphs = %d, want 1..%d", len(paras), maxCustomParas)
		}
		letters := func(s string) int {
			n := 0
			for _, r := range s {
				if r != ' ' && r != '\n' && r != '\t' {
					n++
				}
			}
			return n
		}
		var joined strings.Builder
		for _, p := range paras {
			if n := utf8.RuneCountInString(p); n > maxCustomParaRunes {
				t.Fatalf("paragraph has %d runes, want <= %d", n, maxCustomParaRunes)
			}
			joined.WriteString(p)
		}
		if letters(joined.String()) != letters(passage) {
			t.Fatalf("carrying tails lost letters: got %d want %d", letters(joined.String()), letters(passage))
		}
		tr := &staticTranslator{text: "译"}
		a := testApp(t, tr)
		res := doAction(t, a, "set-custom", "zh-Hans", 6, map[string]string{"custom_text": passage}, pageState{})
		if tr.calls > maxCustomParas {
			t.Fatalf("translation calls = %d, want <= %d", tr.calls, maxCustomParas)
		}
		if strings.Contains(viewText(res.View), textsFor("zh-Hans").customTruncated) {
			t.Fatalf("11 long lines were reported truncated on the page:\n%s", viewText(res.View))
		}
	})

	t.Run("blank line settles a carried tail", func(t *testing.T) {
		longLine := strings.TrimSpace(strings.Repeat("word ", 100))
		passage := longLine + "\n\nA short second paragraph."
		paras, truncated := customParagraphs(passage)
		if truncated {
			t.Fatalf("passage was reported truncated: %v", paras)
		}
		if len(paras) != 3 {
			t.Fatalf("paragraphs = %d, want 3: %q", len(paras), paras)
		}
		if n := utf8.RuneCountInString(paras[0]); n < minCustomParaRunes || n > maxCustomParaRunes {
			t.Fatalf("first paragraph has %d runes, want %d..%d", n, minCustomParaRunes, maxCustomParaRunes)
		}
		if strings.Contains(paras[1], "second") || strings.Contains(paras[2], "word") {
			t.Fatalf("blank line did not separate the paragraphs: %q", paras)
		}
		if paras[2] != "A short second paragraph." {
			t.Fatalf("second paragraph = %q", paras[2])
		}
		letters := func(s string) int {
			n := 0
			for _, r := range s {
				if r != ' ' && r != '\n' && r != '\t' {
					n++
				}
			}
			return n
		}
		var joined strings.Builder
		for _, p := range paras {
			joined.WriteString(p)
		}
		if letters(joined.String()) != letters(passage) {
			t.Fatalf("letters lost across blank line: got %d want %d", letters(joined.String()), letters(passage))
		}
	})

	t.Run("longest single paragraph is covered in bounded chunks", func(t *testing.T) {
		base := strings.Repeat("The resilient merchant carried a lantern. ", 400)
		passage := clipRunes(base, maxCustomTextRunes)
		if n := utf8.RuneCountInString(passage); n != maxCustomTextRunes {
			t.Fatalf("fixture has %d runes", n)
		}
		tr := &staticTranslator{text: "译"}
		a := testApp(t, tr)
		res := doAction(t, a, "set-custom", "zh-Hans", 6, map[string]string{"custom_text": passage}, pageState{})
		if tr.calls > maxCustomParas {
			t.Fatalf("translation calls = %d, want <= %d", tr.calls, maxCustomParas)
		}
		src, custom, truncated := articleFor(a.store.snapshot())
		if !custom || truncated {
			t.Fatalf("longest passage flags custom=%v truncated=%v", custom, truncated)
		}
		paras, err := blocks(src)
		if err != nil {
			t.Fatal(err)
		}
		if len(paras) == 0 || len(paras) > maxCustomParas {
			t.Fatalf("paragraphs = %d, want 1..%d", len(paras), maxCustomParas)
		}
		letters := func(s string) int {
			n := 0
			for _, r := range s {
				if r != ' ' && r != '\n' && r != '\t' {
					n++
				}
			}
			return n
		}
		var joined strings.Builder
		for _, p := range paras {
			if n := utf8.RuneCountInString(p); n > maxCustomParaRunes {
				t.Fatalf("paragraph has %d runes, want <= %d", n, maxCustomParaRunes)
			}
			joined.WriteString(p)
		}
		if letters(joined.String()) != letters(passage) {
			t.Fatalf("chunking lost letters: got %d want %d", letters(joined.String()), letters(passage))
		}
		if strings.Contains(viewText(res.View), textsFor("zh-Hans").customTruncated) {
			t.Fatalf("full 8000-rune passage was reported truncated:\n%s", viewText(res.View))
		}
	})
}

func TestCustomArticleRestoreSample(t *testing.T) {
	tr := &staticTranslator{text: "译"}
	a := testApp(t, tr)
	doAction(t, a, "set-custom", "zh-Hans", 6, map[string]string{"custom_text": "Custom passage with a resilient merchant."}, pageState{})
	res := doAction(t, a, "reset-custom", "zh-Hans", 6, nil, pageState{})
	if got := a.store.snapshot().CustomText; got != "" {
		t.Fatalf("custom text after restore = %q", got)
	}
	text := viewText(res.View)
	for _, want := range []string{"A morning in the harbor", "再显示一段", "释义来自 ECDICT"} {
		if !strings.Contains(text, want) {
			t.Fatalf("restored page missing %q:\n%s", want, text)
		}
	}
	for _, forbidden := range []string{"恢复示例短文", "Custom passage with a resilient merchant"} {
		if strings.Contains(text, forbidden) {
			t.Fatalf("restored page kept %q:\n%s", forbidden, text)
		}
	}
	reopened := openStore(filepath.Dir(a.store.path), t.Logf)
	if got := reopened.snapshot().CustomText; got != "" {
		t.Fatalf("reopened custom text = %q, want empty", got)
	}
	// Restoring when no custom passage exists is a harmless no-op.
	doAction(t, a, "reset-custom", "zh-Hans", 6, nil, pageState{})
}

func TestPreviewShowsCustomArticleWithoutSampleChrome(t *testing.T) {
	a := testApp(t, &staticTranslator{text: "译"})
	a.store.setCustomText("The resilient merchant arrived at the quay.")
	h := a.previewHandler()
	body := previewGet(t, h, "/")
	if !strings.Contains(body, "resilient merchant arrived at the quay") || strings.Contains(body, "A morning in the harbor") {
		t.Fatalf("custom preview:\n%s", body)
	}
	if strings.Contains(body, `action="/more"`) || strings.Contains(body, "ECDICT") {
		t.Fatalf("custom preview kept sample chrome:\n%s", body)
	}
	previewPost(t, h, "/mode", "mode=vocabulary")
	body = previewGet(t, h, "/")
	if !strings.Contains(body, "data-lemma") || strings.Contains(body, `action="/more"`) {
		t.Fatalf("custom vocabulary preview:\n%s", body)
	}

	var lines []string
	for i := 1; i <= 45; i++ {
		lines = append(lines, fmt.Sprintf("Preview paragraph %d talks about a resilient lantern.", i))
	}
	a.store.setCustomText(strings.Join(lines, "\n"))
	body = previewGet(t, h, "/")
	if !strings.Contains(body, textsFor("zh-Hans").customTruncated) {
		t.Fatalf("custom preview missing truncation notice:\n%s", body)
	}
}

type blockingTranslator struct {
	calls int
}

func (b *blockingTranslator) Translate(ctx context.Context, _ string, _ string) (string, error) {
	b.calls++
	<-ctx.Done()
	return "", ctx.Err()
}

func TestTranslationBudgetBoundsSlowTranslator(t *testing.T) {
	tr := &blockingTranslator{}
	a := testApp(t, tr)
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancel()
	var lines []string
	for i := 1; i <= 20; i++ {
		lines = append(lines, fmt.Sprintf("Paragraph %d has a resilient lantern.", i))
	}
	a.store.setCustomText(strings.Join(lines, "\n"))
	start := time.Now()
	res, err := a.action(ctx, uiReq("set-custom", "zh-Hans", 6, map[string]string{"custom_text": strings.Join(lines, "\n")}, pageState{}))
	if err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Fatalf("render took %v with a slow translator", elapsed)
	}
	if tr.calls != 1 {
		t.Fatalf("translator calls = %d, want 1 (later paragraphs skip after the budget)", tr.calls)
	}
	if !strings.Contains(viewText(res.View), textsFor("zh-Hans").failedBare) {
		t.Fatalf("slow translation did not show the failure line:\n%s", viewText(res.View))
	}
}

func TestRenderDoesNotReplayActionNotice(t *testing.T) {
	a := testApp(t, &staticTranslator{text: "译"})
	res := doAction(t, a, "set-custom", "zh-Hans", 6, map[string]string{"custom_text": "  "}, pageState{})
	st := stateFromView(t, res.View)
	if st.Notice != noticeCustomEmpty {
		t.Fatalf("action notice = %q", st.Notice)
	}
	v, err := a.render(context.Background(), uiReq("", "zh-Hans", 6, nil, st))
	if err != nil {
		t.Fatal(err)
	}
	checkView(t, v)
	if got := stateFromView(t, v); got.Notice != "" {
		t.Fatalf("render kept notice %q", got.Notice)
	}
	if strings.Contains(viewText(v), textsFor("zh-Hans").noticeCustomEmpty) {
		t.Fatalf("render replayed action notice:\n%s", viewText(v))
	}
}

func TestCustomArticleUsesOlderFieldKindBeforeVersionSix(t *testing.T) {
	a := testApp(t, &staticTranslator{text: "译"})
	v, err := a.render(context.Background(), uiReq("", "zh-Hans", 3, nil, pageState{}))
	if err != nil {
		t.Fatal(err)
	}
	checkView(t, v)
	var found bool
	for _, s := range v.Sections {
		for _, c := range s.Items {
			if c.Type == wire.ComponentField && c.Name == "custom_text" {
				found = true
				if c.Kind != wire.FieldKindText {
					t.Fatalf("v3 custom field kind = %q, want %q", c.Kind, wire.FieldKindText)
				}
			}
		}
	}
	if !found {
		t.Fatal("custom text field missing")
	}
}
