package node

import (
	"bytes"
	"fmt"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexlivetools"
)

// ScanLines tells where each line is, as withLineAt reads it again.
func TestScanLinesAt(t *testing.T) {
	r := bytes.NewReader([]byte("first\n  second  \n\nfourth\nhalf"))
	var got []string
	n := codexlivetools.ScanLines(r, func(line []byte, at, size int64) bool {
		again := []byte("not read")
		withLineAt(r, at, size, func(b []byte) { again = bytes.Clone(b) })
		if !bytes.Equal(again, line) {
			t.Fatalf("line at %d+%d reads %q again, was %q", at, size, again, line)
		}
		got = append(got, fmt.Sprintf("%d+%d %s", at, size, line))
		return true
	})
	if want := []string{"0+6 first", "6+11 second", "17+1 ", "18+7 fourth"}; n != 25 || !slices.Equal(got, want) {
		t.Fatalf("read %d: %q, want 25: %q", n, got, want)
	}
}

func TestLRU(t *testing.T) {
	c := newLRU[string, int](3)
	for i, k := range []string{"a", "b", "c"} {
		c.put(k, i)
	}
	c.get("a")     // a is used again: b is now the oldest
	c.put("d", 3)  // drops b
	c.put("c", 20) // an update, not an addition
	c.put("e", 4)  // drops a: c and d were used since
	c.peek("d")    // peeking does not count as a use
	c.put("f", 5)  // drops d
	if c.len() != 3 {
		t.Fatalf("len %d", c.len())
	}
	for k, want := range map[string]int{"c": 20, "e": 4, "f": 5} {
		if v, ok := c.peek(k); !ok || v != want {
			t.Fatalf("%s = %d %v, want %d", k, v, ok, want)
		}
	}
	for _, k := range []string{"a", "b", "d"} {
		if _, ok := c.get(k); ok {
			t.Fatalf("%s is still there", k)
		}
	}
}
