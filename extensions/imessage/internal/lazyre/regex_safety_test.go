package lazyre

import "testing"

// TestCompileReturnsErrorForInvalidPattern guards the error-returning compile
// path: a bad source must be reported as an error instead of crashing inside
// regexp.MustCompile.
func TestCompileReturnsErrorForInvalidPattern(t *testing.T) {
	r := &Regexp{src: "["}
	rx, err := r.Compile()
	if err == nil {
		t.Fatalf("expected compile error for invalid pattern, got %v", rx)
	}
	if rx != nil {
		t.Fatalf("expected nil regexp on compile error, got %v", rx)
	}
}

// TestCompileValidPattern compiles a static pattern and keeps the convenience
// MatchString behavior.
func TestCompileValidPattern(t *testing.T) {
	r := New(`a\d+b`)
	rx, err := r.Compile()
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	if rx == nil {
		t.Fatal("nil regexp")
	}
	if !r.MatchString("a12b") {
		t.Fatal("expected MatchString to match")
	}
	if r.MatchString("axb") {
		t.Fatal("did not expect MatchString to match")
	}
}
