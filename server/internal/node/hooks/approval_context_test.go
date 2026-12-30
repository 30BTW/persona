package hooks

import (
	"strings"
	"testing"
)

func TestApprovalContextText(t *testing.T) {
	if got := ApprovalContextText(""); got != "" {
		t.Fatalf("empty context must stay empty, got %q", got)
	}
	got := ApprovalContextText("先定位重启明细表并读记录。")
	if got != "先定位重启明细表并读记录。" {
		t.Fatalf("short context changed: %q", got)
	}
	long := strings.Repeat("界", approvalContextMaxRunes+50)
	got = ApprovalContextText(long)
	if r := []rune(got); len(r) != approvalContextMaxRunes+1 || r[len(r)-1] != '…' {
		t.Fatalf("context must cut at %d runes plus ellipsis, got %d runes", approvalContextMaxRunes, len(r))
	}
	if got := ApprovalContextText("a\n\n  b\t c"); got != "a b c" {
		t.Fatalf("whitespace not normalized: %q", got)
	}
}
