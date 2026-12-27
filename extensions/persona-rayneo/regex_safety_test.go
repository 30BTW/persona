package main

import (
	"regexp"
	"testing"
)

// TestRegexSafetyContextAlternations exercises the generated, QuoteMeta-escaped
// verb/event alternations after they are compiled with regexp.Compile.
func TestRegexSafetyContextAlternations(t *testing.T) {
	if ctxVerbRe == nil || !ctxVerbRe.MatchString("跟进") {
		t.Fatal("ctxVerbRe did not match a known verb")
	}
	if ctxEventRe == nil || !ctxEventRe.MatchString("参加例会") {
		t.Fatal("ctxEventRe did not match a known event")
	}

	// QuoteMeta-escaped words must match literally, including metacharacters.
	re := compileCtxAlternation([]string{regexp.QuoteMeta("a.b")})
	if !re.MatchString("a.b") {
		t.Fatal("escaped literal did not match itself")
	}
	if re.MatchString("axb") {
		t.Fatal("escaped literal matched an unescaped metacharacter")
	}
}
