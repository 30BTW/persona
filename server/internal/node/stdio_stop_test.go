package node

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"sync"
	"testing"
	"time"
)

// stuckReader hands out its lines, then stays in a read that nothing interrupts, as a blocking stdin does. reading
// is closed when that read starts; end lets it return, for the test to leave nothing behind.
type stuckReader struct {
	lines   bytes.Buffer
	once    sync.Once
	reading chan struct{}
	end     chan struct{}
}

func newStuckReader(t *testing.T, lines string) *stuckReader {
	r := &stuckReader{reading: make(chan struct{}), end: make(chan struct{})}
	r.lines.WriteString(lines)
	t.Cleanup(func() { close(r.end) })
	return r
}

func (r *stuckReader) Read(b []byte) (int, error) {
	if r.lines.Len() > 0 {
		return r.lines.Read(b)
	}
	r.once.Do(func() { close(r.reading) })
	<-r.end
	return 0, io.EOF
}

// What was read before ctx ended arrives whole and in order; then the read that would never return fails with the
// cancellation instead of waiting.
func TestReadUntilDoneEndsAStuckReadWithTheContext(t *testing.T) {
	const sent = "one\ntwo\n"
	in := newStuckReader(t, sent)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r, release := readUntilDone(ctx, in)
	defer release()

	got := make([]byte, len(sent))
	if _, err := io.ReadFull(r, got); err != nil || string(got) != sent {
		t.Fatalf("read %q, %v", got, err)
	}
	<-in.reading // the source is in the read nothing interrupts
	type result struct {
		n   int
		err error
	}
	read := make(chan result, 1)
	go func() { n, err := r.Read(make([]byte, 16)); read <- result{n, err} }()
	cancel()
	select {
	case res := <-read:
		if res.n != 0 || !errors.Is(res.err, context.Canceled) {
			t.Fatalf("read after cancel: %d bytes, %v", res.n, res.err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the read still waits after its context was cancelled")
	}
	if n, err := r.Read(make([]byte, 16)); n != 0 || !errors.Is(err, context.Canceled) {
		t.Fatalf("the next read: %d bytes, %v", n, err)
	}
}

// The hub going away is still io.EOF, the end runNode takes for a clean one, and stays that when ctx ends later.
func TestReadUntilDoneKeepsEOF(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r, release := readUntilDone(ctx, bytes.NewBufferString("last\n"))
	defer release()
	if b, err := io.ReadAll(r); err != nil || string(b) != "last\n" {
		t.Fatalf("read %q, %v", b, err)
	}
	cancel()
	if _, err := r.Read(make([]byte, 16)); err != io.EOF {
		t.Fatalf("read after EOF and cancel: %v", err)
	}
}

// What the extra reader costs a stdio node on the way in: a pipe as sshd's, read direct and through readUntilDone,
// in 32 KiB pieces (file chunks) and in 200-byte lines (events, answers).
func BenchmarkStdioRead(b *testing.B) {
	for _, size := range []struct {
		name string
		n    int
	}{{"32KiB", 32 << 10}, {"200B", 200}} {
		for _, through := range []bool{false, true} {
			name := size.name + "/direct"
			if through {
				name = size.name + "/untilDone"
			}
			b.Run(name, func(b *testing.B) {
				pr, pw, err := os.Pipe()
				if err != nil {
					b.Fatal(err)
				}
				defer pr.Close()
				piece := bytes.Repeat([]byte{'x'}, size.n)
				go func() {
					defer pw.Close()
					for i := 0; i < b.N; i++ {
						if _, err := pw.Write(piece); err != nil {
							return
						}
					}
				}()
				var r io.Reader = pr
				if through {
					var release func() bool
					r, release = readUntilDone(context.Background(), pr)
					defer release()
				}
				b.SetBytes(int64(size.n))
				b.ResetTimer()
				buf, total := make([]byte, 16<<10), 0 // the read loop's buffer (rpc lineStart)
				for {
					n, err := r.Read(buf)
					total += n
					if err == io.EOF {
						break
					}
					if err != nil {
						b.Fatal(err)
					}
				}
				if total != b.N*size.n {
					b.Fatalf("read %d bytes, want %d", total, b.N*size.n)
				}
			})
		}
	}
}
