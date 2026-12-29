package larkgateport

import (
	"testing"

	"pgregory.net/rapid"
)

func TestStaticReadRequestRejectsURLQueryFileSyntax(t *testing.T) {
	refused := [][]string{
		{"GET", "/items", "--url-query", "@/etc/passwd"},
		{"GET", "/items", "--url-query=@/etc/passwd"},
		{"GET", "/items", "--url-query", "+@/etc/passwd"},
		{"GET", "/items", "--url-query=+@/etc/passwd"},
		{"GET", "/items", "--url-query", "data@/etc/passwd"},
		{"GET", "/items", "--url-query=data@/etc/passwd"},
		{"GET", "/items", "--url-query", "+data@/etc/passwd"},
		{"GET", "/items", "--url-query=+data@/etc/passwd"},
		{"GET", "/items", "--url-query", "k@file=1"},
		{"HEAD", "/items", "--url-query", "secret@.env"},
	}
	for _, args := range refused {
		if StaticReadRequest(args) {
			t.Errorf("StaticReadRequest(%q) = true, want false (file-reading --url-query)", args)
		}
	}

	allowed := [][]string{
		{"GET", "/items", "--url-query", "page=1"},
		{"GET", "/items", "--url-query=page=1"},
		{"GET", "/items", "--url-query", "email=user@example.com"},
		{"GET", "/items", "--url-query=email=user@example.com"},
		{"GET", "/items", "--url-query", "+email=user@example.com"},
		{"GET", "/items", "--url-query", "=user@example.com"},
		{"GET", "/items", "--url-query", "+=user@example.com"},
	}
	for _, args := range allowed {
		if !StaticReadRequest(args) {
			t.Errorf("StaticReadRequest(%q) = false, want true (literal --url-query)", args)
		}
	}
}

func TestRapidStaticReadRequestURLQueryFileGuard(t *testing.T) {
	t.Setenv("RAPID_CHECKS", "120")
	rapid.Check(t, func(rt *rapid.T) {
		method := rapid.SampledFrom([]string{"GET", "HEAD"}).Draw(rt, "method")
		inline := rapid.Bool().Draw(rt, "inline")
		plus := rapid.SampledFrom([]string{"", "+"}).Draw(rt, "plus")
		name := rapid.StringMatching(`[a-zA-Z0-9_-]{0,8}`).Draw(rt, "name")
		filePath := rapid.SampledFrom([]string{"/etc/passwd", ".env", "secret.key", "a=b"}).Draw(rt, "file")
		readsFile := rapid.Bool().Draw(rt, "reads_file")

		var val string
		if readsFile {
			val = plus + name + "@" + filePath
		} else {
			rhs := rapid.SampledFrom([]string{"1", "user@example.com", "a@b@c", "plain"}).Draw(rt, "rhs")
			val = plus + name + "=" + rhs
		}
		var args []string
		if inline {
			args = []string{method, "/items", "--url-query=" + val}
		} else {
			args = []string{method, "/items", "--url-query", val}
		}
		got := StaticReadRequest(args)
		want := !readsFile
		if got != want {
			rt.Fatalf("StaticReadRequest(%q) = %v, want %v (readsFile=%v)", args, got, want, readsFile)
		}
	})
}
