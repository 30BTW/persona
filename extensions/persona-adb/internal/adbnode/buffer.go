package adbnode

import "bytes"

// boundedBuffer captures command output up to Limit bytes; writes beyond the
// limit are discarded, Truncated is set, and onTrunc (if configured) is invoked
// once when truncation first occurs. It is safe for single-writer use (exec
// writes stdout/stderr to distinct buffers).
type boundedBuffer struct {
	buf       bytes.Buffer
	Limit     int
	written   int
	Truncated bool
	onTrunc   func()
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	n := len(p)
	if n == 0 {
		return 0, nil
	}
	if b.Limit <= 0 {
		b.Limit = DefaultMaxOutputBytes
	}
	remaining := b.Limit - b.written
	if remaining > 0 {
		if n <= remaining {
			_, _ = b.buf.Write(p)
			b.written += n
			return n, nil
		}
		_, _ = b.buf.Write(p[:remaining])
		b.written = b.Limit
	}
	if !b.Truncated {
		b.Truncated = true
		if b.onTrunc != nil {
			b.onTrunc()
		}
	}
	return n, nil
}

func (b *boundedBuffer) Bytes() []byte {
	return b.buf.Bytes()
}

func (b *boundedBuffer) String() string {
	return b.buf.String()
}
