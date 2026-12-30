package codexlivetools

import (
	"bytes"
	"fmt"
	"io"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
)

type midScanShrinkReader struct {
	upper  []byte
	lower  []byte
	upper0 int64
}

func (r *midScanShrinkReader) ReadAt(p []byte, off int64) (int, error) {
	if off >= r.upper0 {
		n := copy(p, r.upper)
		if n < len(p) {
			return n, io.EOF
		}
		return n, nil
	}
	n := copy(p, r.lower)
	return n, io.EOF
}

// linesBackWant is what BackwardLines must give for data[lo:hi]: its complete lines shorter than maxLine (with their
// newline), trimmed, the last one first, and where the complete lines end.
func linesBackWant(data []byte, lo, hi int64, maxLine int) ([]string, int64) {
	part := data[lo:hi]
	k := bytes.LastIndexByte(part, '\n')
	if k < 0 {
		return nil, lo
	}
	var out []string
	for _, l := range strings.SplitAfter(string(part[:k+1]), "\n") {
		if l != "" && len(l) <= maxLine {
			out = append(out, strings.TrimSpace(l))
		}
	}
	slices.Reverse(out)
	return out, lo + int64(k) + 1
}

// Read backward in chunks, the lines and where they end are the same as reading the range forward: lines that span
// chunks, lines longer than the limit, a line still being written at the end, a range starting mid-file.
func TestBackwardLines(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	for i := range 300 {
		var b bytes.Buffer
		lines := rng.IntN(12)
		for j := range lines {
			n := rng.IntN(3 * BackChunk / 2)
			if rng.IntN(4) == 0 {
				n = rng.IntN(40)
			}
			fmt.Fprintf(&b, "%d:%d:%s", i, j, strings.Repeat("x", n))
			if j < lines-1 || rng.IntN(2) == 0 {
				b.WriteByte('\n')
			}
		}
		data := b.Bytes()
		hi := int64(len(data))
		lo := int64(0)
		if k := bytes.IndexByte(data, '\n'); k >= 0 && rng.IntN(3) == 0 {
			lo = int64(k) + 1 // a later read starts where the last one's lines ended
		}
		maxLine := BackChunk + rng.IntN(BackChunk)
		want, wantEnd := linesBackWant(data, lo, hi, maxLine)
		var got []string
		end := BackwardLines(bytes.NewReader(data), lo, hi, maxLine, func(line []byte) bool {
			got = append(got, string(line))
			return true
		})
		if end != wantEnd || !slices.Equal(got, want) {
			t.Fatalf("case %d [%d, %d) max %d: end %d (want %d), %d lines (want %d)", i, lo, hi, maxLine, end, wantEnd, len(got), len(want))
		}
		// It ends as the forward reader does.
		if fwd := lo + ScanLines(bytes.NewReader(data[lo:hi]), func([]byte, int64, int64) bool { return true }); fwd != end {
			t.Fatalf("case %d: forward ends at %d, backward at %d", i, fwd, end)
		}
	}
}

// fn returning false stops it: the lines before are not read.
func TestBackwardLinesStops(t *testing.T) {
	data := []byte("one\ntwo\nthree\nfour\npartial")
	var got []string
	end := BackwardLines(bytes.NewReader(data), 0, int64(len(data)), MaxLine, func(line []byte) bool {
		got = append(got, string(line))
		return string(line) != "three"
	})
	if end != int64(len(data)-len("partial")) || !slices.Equal(got, []string{"four", "three"}) {
		t.Fatalf("end %d, lines %q", end, got)
	}
	if end := BackwardLines(bytes.NewReader(data), 0, 3, MaxLine, func([]byte) bool { t.Fatal("a line without its newline"); return true }); end != 0 {
		t.Fatalf("no complete line: end %d", end)
	}
}

func TestBackwardLinesShortReadAt(t *testing.T) {
	// Prime backBufs with stale lines from a larger file, then scan a shorter file with stale hi.
	stale := []byte("alpha\nstale-secret-line-1\nstale-secret-line-2\nstale-secret-line-3\n")
	BackwardLines(bytes.NewReader(stale), 0, int64(len(stale)), MaxLine, func([]byte) bool { return true })

	short := []byte("real-one\nreal-two\npart")
	var got []string
	end := BackwardLines(bytes.NewReader(short), 0, int64(len(stale)), MaxLine, func(line []byte) bool {
		got = append(got, string(line))
		return true
	})
	wantEnd := int64(len("real-one\nreal-two\n"))
	if end != wantEnd || !slices.Equal(got, []string{"real-two", "real-one"}) {
		t.Fatalf("short ReadAt leaked stale pool bytes: end=%d (want %d), lines=%q", end, wantEnd, got)
	}

	// File shrinks across chunk boundaries (hi > actualSize across multiple BackChunk blocks).
	multi := []byte("first\nsecond\n")
	got = nil
	end = BackwardLines(bytes.NewReader(multi), 0, int64(2*BackChunk+128), MaxLine, func(line []byte) bool {
		got = append(got, string(line))
		return true
	})
	if end != int64(len(multi)) || !slices.Equal(got, []string{"second", "first"}) {
		t.Fatalf("multi-chunk shrink: end=%d (want %d), lines=%q", end, len(multi), got)
	}

	// File shrinks mid-scan after an upper chunk already delivered lines: stop without splicing stale pool bytes.
	upper := make([]byte, BackChunk)
	copy(upper, "carry-tail\ntop-line\n")
	shrinking := &midScanShrinkReader{
		upper:  upper,
		lower:  []byte("lower-partial"),
		upper0: BackChunk,
	}
	got = nil
	end = BackwardLines(shrinking, 0, int64(2*BackChunk), MaxLine, func(line []byte) bool {
		got = append(got, string(line))
		return true
	})
	wantMidEnd := int64(BackChunk + len("carry-tail\ntop-line\n"))
	if end != wantMidEnd || !slices.Equal(got, []string{"top-line"}) {
		t.Fatalf("mid-scan shrink: end=%d (want %d), lines=%q", end, wantMidEnd, got)
	}
}
