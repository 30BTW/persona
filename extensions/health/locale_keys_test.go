package main

import "testing"

// TestRequiredCompatMessageKeysPresent guards the legacy tool list error key
// that is referenced but was missing from every shipped locale.
func TestRequiredCompatMessageKeysPresent(t *testing.T) {
	for _, lang := range []string{"en", "zh-Hans", "ja"} {
		if messages[lang]["compat.error.query"] == "" {
			t.Fatalf("compat.error.query missing for %s", lang)
		}
	}
}
