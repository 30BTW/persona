package dispatchmatch

import (
	"strings"
	"testing"
)

func TestMissing(t *testing.T) {
	reasons := map[string]string{
		"todo_one": "  independent validation  ",
		"todo_two": " \n\t ",
	}
	got := Missing([]string{"todo_one", "todo_two", "todo_three", "todo_one", " "}, reasons)
	want := []string{"todo_two", "todo_three"}
	if len(got) != len(want) {
		t.Fatalf("Missing() = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("Missing() = %v, want %v", got, want)
		}
	}
	if !Covered(" todo_one ", reasons) {
		t.Fatal("a trimmed id with a reason should be covered")
	}
	if Covered("todo_two", reasons) || Covered("todo_absent", reasons) {
		t.Fatal("empty and absent reasons are not coverage")
	}
	if got := Missing(nil, reasons); len(got) != 0 {
		t.Fatalf("no candidates produced %v", got)
	}
}

func TestTitleAndSessionMatching(t *testing.T) {
	if !SameTitle("  Fix   login crash\n", "fix login crash") {
		t.Fatal("normalized titles should match")
	}
	if SameTitle(" ", "") || SameTitle("fix login", "fix billing") {
		t.Fatal("different or empty titles matched")
	}
	if !SessionIDPrefix("01a2b3c4", "01a2b3c4-session") {
		t.Fatal("valid eight-hex prefix should match")
	}
	if SessionIDPrefix("not-hex!", "not-hex!session") || SessionIDPrefix("01a2", "01a2-session") {
		t.Fatal("invalid or short prefix matched")
	}
}

func TestNeedsReason(t *testing.T) {
	if got := NeedsReason(nil); got != "" {
		t.Fatalf("NeedsReason(nil) = %q", got)
	}
	got := NeedsReason([]string{"todo_one", "todo_two"})
	for _, want := range []string{"distinct_from", "todo_one", "todo_two", "nonempty reason"} {
		if !strings.Contains(got, want) {
			t.Fatalf("NeedsReason() = %q, missing %q", got, want)
		}
	}
}
