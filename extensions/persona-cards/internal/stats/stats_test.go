package stats

import (
	"strings"
	"testing"
)

func TestCompute(t *testing.T) {
	lines := []Line{
		{Text: "好的我看下哈", Date: "2026-12-01", Lang: "zh", Kind: "dm"},
		{Text: "行吧", Date: "2026-12-01", Lang: "zh", Kind: "dm"},
		{Text: "登录联调完了，支付还差回调。", Date: "2026-12-02", Lang: "zh", Kind: "group"},
		{Text: "PR 我晚点看", Date: "2026-12-03", Lang: "zh", Kind: "group"},
		{Text: "Thanks, merged.", Date: "2026-12-03", Lang: "en", Kind: "group"},
		{Text: "sounds good!", Date: "2026-12-04", Lang: "en", Kind: "dm"},
	}
	p := Compute(lines)
	if p.Lines != 6 || p.Days != 4 || p.ZhLines != 4 || p.EnLines != 2 {
		t.Fatalf("counts: %+v", p)
	}
	if p.Particles["哈"] != 0.25 || p.Particles["吧"] != 0.25 {
		t.Errorf("final particles: %v", p.Particles)
	}
	if p.EndPeriod != 0.25 {
		t.Errorf("end with 。: %v", p.EndPeriod)
	}
	if p.MixedEnglish != 0.25 {
		t.Errorf("mixed English: %v", p.MixedEnglish)
	}
	if p.EnCapital != 0.5 {
		t.Errorf("English capitalized: %v", p.EnCapital)
	}
	if !strings.Contains(p.Summary(), "lines=6") {
		t.Errorf("summary: %s", p.Summary())
	}
	if Compute(nil).Summary() != "no lines" {
		t.Error("empty")
	}
}

func TestComputeBoundaryEmptyDateBlankLineAndPlaceholderBrackets(t *testing.T) {
	lines := []Line{
		{Text: "   ", Date: "", Lang: "zh", Kind: "dm"},
		{Text: "[someone] 笑了。", Date: "2026-12-01", Lang: "zh", Kind: "dm"},
		{Text: "太好了[捂脸]", Date: "2026-12-02", Lang: "zh", Kind: "dm"},
	}
	p := Compute(lines)
	if p.Days != 2 {
		t.Fatalf("Days = %d, want 2 (empty date must not count as a day)", p.Days)
	}
	if p.NoEndPunct != 0 {
		t.Fatalf("NoEndPunct = %v, want 0 (blank line must not count as missing end punctuation)", p.NoEndPunct)
	}
	// Only the third line has a bracketed emoji ([捂脸]); "[someone] 笑了。" must not trigger hasEmoji.
	if p.Emoji != 0.33 {
		t.Fatalf("Emoji = %v, want 0.33", p.Emoji)
	}
}
