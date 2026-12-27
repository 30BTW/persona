package reader

import (
	"context"
	"strings"
	"testing"
)

func TestLimitedBufferCapsWrites(t *testing.T) {
	b := &limitedBuffer{limit: 8}
	n, err := b.Write([]byte("0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	if n != len("0123456789abcdef") {
		t.Fatalf("Write reported %d bytes, want all accepted", n)
	}
	if got := b.String(); len(got) != 8 || got != "01234567" {
		t.Fatalf("buffer = %q (%d bytes), want first 8", got, len(got))
	}
}

func TestQueryRejectsOversizedStdout(t *testing.T) {
	bin := writeFakeSQLite(t, `head -c 4096 /dev/zero | tr '\000' 'a'
exit 0`)
	r := New(t.TempDir(), bin, "test", "")
	r.maxStdout = 256

	var rows []struct{ N int }
	err := r.query(context.Background(), r.chatDB(), "SELECT 1", &rows)
	if err == nil || !strings.Contains(err.Error(), "output exceeds limit") {
		t.Fatalf("err = %v, want output exceeds limit", err)
	}
}

func TestQueryBoundedStderrDoesNotGrowUnbounded(t *testing.T) {
	bin := writeFakeSQLite(t, `head -c 200000 /dev/zero | tr '\000' 'x' >&2
exit 1`)
	r := New(t.TempDir(), bin, "test", "")

	var rows []struct{ N int }
	err := r.query(context.Background(), r.chatDB(), "SELECT 1", &rows)
	if err == nil {
		t.Fatal("failing sqlite was accepted")
	}
	if len(err.Error()) > 400 {
		t.Fatalf("error message retained too much stderr: %d bytes", len(err.Error()))
	}
}
