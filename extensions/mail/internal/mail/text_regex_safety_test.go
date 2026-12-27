package mail

import "testing"

// TestRegexSafetyLazyReference ensures the lazy regexp helper compiles a
// static pattern through regexp.Compile and the reference trimming still
// behaves.
func TestRegexSafetyLazyReference(t *testing.T) {
	rx := lazyRegexp(`a(b|c)`)()
	if !rx.MatchString("ab") || rx.MatchString("ad") {
		t.Fatalf("unexpected match behavior for %q", rx.String())
	}

	if got := dropSplitReference("hello &amp"); got != "hello " {
		t.Fatalf("dropSplitReference = %q, want %q", got, "hello ")
	}
	if got := dropSplitReference("hello"); got != "hello" {
		t.Fatalf("dropSplitReference changed text without an ampersand: %q", got)
	}
}

// TestRegexSafetyLazyReferenceInvalidPattern documents that an invalid static
// pattern fails fast with the compile error rather than being silently
// accepted.
func TestRegexSafetyLazyReferenceInvalidPattern(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("expected panic for invalid regexp pattern")
		}
	}()
	_ = lazyRegexp("[")()
}
