package textfmt

import (
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestClipHandoffSummaryBytesPrioritizesXMLSummaryOverLargeUserRequests(t *testing.T) {
	var reqs strings.Builder
	reqs.WriteString("# Resuming from a compaction\n\n")
	reqs.WriteString("You are continuing work on the task described above.\n\n")
	reqs.WriteString("# User Requests\n")
	reqs.WriteString("The following were user requests from the truncated conversation in chronological order:\n")
	for i := 1; i <= 10; i++ {
		fmt.Fprintf(&reqs, "%d. Request %d %s\n", i, i, strings.Repeat("context payload ", 55))
	}
	// ~9.5 KB of leading user requests before the real summary.
	if reqs.Len() < 8500 {
		t.Fatalf("test fixture user requests too small: %d bytes", reqs.Len())
	}

	summaryBlock := "<summary>\n## Decisions\n" +
		strings.Repeat("- Keep the existing wire format compatible across upgrades.\n", 55) +
		"\n## Active Tasks\n- Task A is verifying migration step 2.\n\n" +
		"## Constraints\n- Never modify production state without approval.\n\n" +
		"## Next Steps\n- Finish regression tests and open the pull request.\n</summary>"

	full := reqs.String() + "\n" + summaryBlock + "\n\n# Conversation Logs\n- /tmp/example/transcript.jsonl\n"
	if len(full) <= 12000 {
		t.Fatalf("test fixture must exceed 12000 bytes, got %d", len(full))
	}
	got := ClipHandoffSummaryBytes(full, 12000)

	if len(got) > 12000 || !utf8.ValidString(got) {
		t.Fatalf("invalid output: bytes=%d valid=%v", len(got), utf8.ValidString(got))
	}
	if !strings.HasPrefix(got, summaryBlock) {
		t.Fatalf("expected core <summary> block intact at the start, got prefix %q", got[:min(120, len(got))])
	}
	for _, want := range []string{"## Decisions", "## Active Tasks", "## Constraints", "## Next Steps", "Finish regression tests"} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing critical summary section %q in output", want)
		}
	}
	if !strings.Contains(got, "# User Requests\n") || !strings.Contains(got, "10. Request 10") {
		t.Fatalf("expected remaining budget to retain recent user requests, got tail %q", got[max(0, len(got)-200):])
	}
	if strings.Contains(got, "# Conversation Logs") {
		t.Fatalf("trailing conversation logs should be dropped before core summary")
	}
}

func TestClipHandoffSummaryBytesPreviousSessionSummaryWithoutXMLTags(t *testing.T) {
	var b strings.Builder
	b.WriteString("# User Requests\n")
	for i := 1; i <= 10; i++ {
		fmt.Fprintf(&b, "%d. %s\n", i, strings.Repeat("verbose user request ", 45))
	}
	core := "# Previous Session Summary:\n## Decisions\n" +
		strings.Repeat("- Selected approach B for retry backoff under high load.\n", 55) +
		"\n## Open Todos\n- Validate edge cases on reconnect."

	full := b.String() + "\n" + core + "\n\n# Artifacts\n- notes.md\n\n# Conversation Logs\n- log.jsonl\n"
	if len(full) <= 12000 {
		t.Fatalf("test fixture must exceed 12000 bytes, got %d", len(full))
	}
	got := ClipHandoffSummaryBytes(full, 12000)

	if len(got) > 12000 || !utf8.ValidString(got) {
		t.Fatalf("invalid output: bytes=%d valid=%v", len(got), utf8.ValidString(got))
	}
	if !strings.HasPrefix(got, core) {
		t.Fatalf("expected # Previous Session Summary section first and intact, got %q", got[:min(120, len(got))])
	}
	if strings.Contains(got, "# Artifacts") || strings.Contains(got, "# Conversation Logs") {
		t.Fatalf("expected trailing metadata sections to be excluded from core summary")
	}
}

func TestClipHandoffSummaryBytesKeepsHeadingImmediatelyBeforeXMLSummary(t *testing.T) {
	req := "# User Requests\n1. " + strings.Repeat("alpha ", 1600) + "\n\n"
	core := "# Previous Session Summary:\n<summary>\nKey decision: keep heading.\n</summary>"
	full := req + core + "\n\n# Conversation Logs\n- log.jsonl"

	got := ClipHandoffSummaryBytes(full, 400)
	if len(got) > 400 || !utf8.ValidString(got) {
		t.Fatalf("invalid output: bytes=%d valid=%v", len(got), utf8.ValidString(got))
	}
	if !strings.HasPrefix(got, core) {
		t.Fatalf("expected heading + <summary> intact at start, got %q", got)
	}
}

func TestClipHandoffSummaryBytesClipsOversizedSummaryUTF8Safely(t *testing.T) {
	req := "# User Requests\n1. " + strings.Repeat("request ", 400) + "\n\n"
	oversized := "<summary>\n" + strings.Repeat("界😀", 2200) + "\n</summary>" // > 15,000 UTF-8 bytes
	full := req + oversized

	got := ClipHandoffSummaryBytes(full, 12000)
	if len(got) == 0 || len(got) > 12000 || !utf8.ValidString(got) {
		t.Fatalf("invalid clipped summary: bytes=%d valid=%v", len(got), utf8.ValidString(got))
	}
	if !strings.HasPrefix(got, "<summary>\n界") {
		t.Fatalf("expected oversized <summary> to start output, got prefix %q", got[:min(40, len(got))])
	}
	if !strings.HasSuffix(got, "…") {
		t.Fatalf("expected trailing ellipsis on clipped oversized summary")
	}
	if strings.Contains(got, "# User Requests") {
		t.Fatalf("oversized <summary> should not spend budget on # User Requests")
	}
}

func TestClipHandoffSummaryBytesSkipsUserRequestsWhenRemainingBudgetTooSmall(t *testing.T) {
	req := "# User Requests\n1. " + strings.Repeat("old request ", 400) + "\n\n"
	core := "<summary>\n" + strings.Repeat("a", 250) + "\n</summary>"
	full := req + core

	// Remaining budget after core (~271 bytes) is < minHandoffUserRequestsBudget.
	got := ClipHandoffSummaryBytes(full, len(core)+40)
	if got != core {
		t.Fatalf("expected clean core without tiny user-request fragment, got len=%d (%q)", len(got), got)
	}
}

func TestClipHandoffSummaryBytesClipsSingleLargeNewestUserRequest(t *testing.T) {
	req := "# User Requests\n1. First short request\n2. " + strings.Repeat("界", 1500) + "\n\n"
	core := "<summary>\nCore summary stays intact.\n</summary>"
	full := req + core

	got := ClipHandoffSummaryBytes(full, 300)
	if len(got) > 300 || !utf8.ValidString(got) {
		t.Fatalf("invalid output: bytes=%d valid=%v", len(got), utf8.ValidString(got))
	}
	if !strings.HasPrefix(got, core+"\n\n# User Requests\n2. ") {
		t.Fatalf("expected core followed by clipped newest request, got %q", got)
	}
	if !strings.HasSuffix(got, "…") {
		t.Fatalf("expected clipped newest request to end with ellipsis, got %q", got)
	}
}

func TestClipHandoffSummaryBytesPlainSummaryUnchangedBehavior(t *testing.T) {
	short := "  Plain short summary without tags.  "
	if got := ClipHandoffSummaryBytes(short, 12000); got != "Plain short summary without tags." {
		t.Fatalf("short summary = %q", got)
	}

	big := strings.Repeat("界", 5000) // 15,000 bytes
	got := ClipHandoffSummaryBytes(big, 12000)
	if len(got) == 0 || len(got) > 12000 || !utf8.ValidString(got) || !strings.HasSuffix(got, "…") {
		t.Fatalf("plain big summary not clipped safely: bytes=%d valid=%v", len(got), utf8.ValidString(got))
	}
	if want := ClipBytes(big, 12000); got != want {
		t.Fatalf("plain summary clipping diverged from ClipBytes: len=%d vs %d", len(got), len(want))
	}
}

func TestClipHandoffSummaryBytesIgnoresNestedDetailsAndTaskNotificationSummary(t *testing.T) {
	// Nested <summary> tags inside <details> or <task-notification> must not be mistaken
	// for a checkpoint <summary> block.
	plainWithNested := strings.Repeat("Lead text ", 40) + "\n" +
		"<details>\n<summary>More details</summary>\nHidden body.\n</details>\n" +
		"<task-notification>\n<task-id>t1</task-id>\n<summary>Job completed</summary>\n</task-notification>\n" +
		strings.Repeat("Trailing text ", 40)

	got := ClipHandoffSummaryBytes(plainWithNested, 200)
	if want := ClipBytes(plainWithNested, 200); got != want {
		t.Fatalf("nested details/task-notification summary should not trigger reordering:\ngot:  %q\nwant: %q", got, want)
	}
}

func TestClipHandoffSummaryBytesHandlesQuotedSummaryInsideUserRequests(t *testing.T) {
	full := "# Resuming from a compaction\n\n" +
		"# User Requests\n" +
		"1. User pasted an example:\n<summary>\nQuoted example inside user request.\n</summary>\n" +
		"2. " + strings.Repeat("More request detail ", 50) + "\n\n" +
		"<summary>\nReal checkpoint summary decision.\n</summary>\n"

	got := ClipHandoffSummaryBytes(full, 250)
	if !strings.HasPrefix(got, "<summary>\nReal checkpoint summary decision.\n</summary>") {
		t.Fatalf("expected real trailing <summary> to win over quoted example, got %q", got)
	}
}

func TestClipHandoffSummaryBytesHandlesTruncatedContextWrapperBeforeSummary(t *testing.T) {
	full := "# Resuming from a compaction\n\n" +
		"# User Requests\n" +
		"1. <details>\n<summary>Folded</summary>\n" + strings.Repeat("truncated content ", 60) + "\n" +
		"<truncated 2048 bytes>\n\n" +
		"<summary>\nReal summary after truncated user request.\n</summary>\n"

	got := ClipHandoffSummaryBytes(full, 200)
	if !strings.HasPrefix(got, "<summary>\nReal summary after truncated user request.\n</summary>") {
		t.Fatalf("expected real <summary> after truncation marker, got %q", got)
	}
}

func TestClipHandoffSummaryBytesMonotonicAcrossBudgets(t *testing.T) {
	full := "# Resuming from a compaction\n\n" +
		"# User Requests\n" +
		"The following were user requests from the truncated conversation in chronological order:\n" +
		"1. First request " + strings.Repeat("α", 60) + "\n" +
		"2. Second request " + strings.Repeat("界", 50) + "\n" +
		"3. Third request " + strings.Repeat("😀", 40) + "\n\n" +
		"<summary>\n## Decisions\n" + strings.Repeat("keep this ", 25) + "\n</summary>\n\n" +
		"# Conversation Logs\n- log.jsonl"

	prevLen := 0
	for budget := 0; budget <= len(full)+10; budget++ {
		got := ClipHandoffSummaryBytes(full, budget)
		if len(got) > budget {
			t.Fatalf("budget=%d: len(got)=%d exceeds budget", budget, len(got))
		}
		if !utf8.ValidString(got) {
			t.Fatalf("budget=%d: invalid UTF-8", budget)
		}
		if len(got) < prevLen {
			t.Fatalf("non-monotonic output length at budget=%d: len=%d < prev=%d", budget, len(got), prevLen)
		}
		prevLen = len(got)
	}
}
