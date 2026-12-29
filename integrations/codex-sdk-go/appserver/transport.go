package appserver

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"sync"
	"sync/atomic"
)

// defaultMaxFrameBytes bounds a single inbound line. App-server frames can
// carry large tool outputs; 64 MiB matches the sibling runtime SDK.
const defaultMaxFrameBytes = 64 * 1024 * 1024

// Transport is a line-delimited JSON-RPC byte channel. It is io.Closer-safe
// for concurrent use: writes are serialized. The default implementation is
// StdioTransport over a subprocess's stdin/stdout.
type Transport interface {
	ReadFrame() ([]byte, error)
	WriteFrame(line []byte) error
	Close() error
}

// MaxFrameConfigurer is an optional Transport capability: the client applies
// WithMaxFrameBytes through SetMaxFrameBytes during construction, before the
// read loop starts.
type MaxFrameConfigurer interface {
	SetMaxFrameBytes(n int)
}

// stdioTransport reads newline-delimited JSON from r and writes lines to w.
type stdioTransport struct {
	r         *bufio.Reader
	w         io.Writer
	maxLine   int
	writeMu   sync.Mutex
	closed    atomic.Bool
	closeOnce sync.Once
	closeErr  error
}

// NewStdioTransport wraps stdout/stdin-style streams. Typically pass
// cmd.StdoutPipe() as r and cmd.Stdin as w.
func NewStdioTransport(r io.Reader, w io.Writer) Transport {
	return &stdioTransport{
		r:       bufio.NewReaderSize(r, 64*1024),
		w:       w,
		maxLine: defaultMaxFrameBytes,
	}
}

// SetMaxFrameBytes overrides the inbound/outbound line limit. It must be
// called before ReadFrame/WriteFrame traffic starts (NewClient does this from
// WithMaxFrameBytes during construction).
func (t *stdioTransport) SetMaxFrameBytes(n int) {
	if n > 0 {
		t.maxLine = n
	}
}

// ReadFrame returns one trimmed JSON line. Blank lines are skipped. A line
// exceeding the limit returns an error.
func (t *stdioTransport) ReadFrame() ([]byte, error) {
	for {
		line, err := readLineLimited(t.r, t.maxLine)
		if err != nil {
			return nil, err
		}
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) == 0 {
			continue
		}
		return trimmed, nil
	}
}

// frameTooLargeError reports a frame exceeding the configured byte limit.
// Outbound frame-limit rejections happen before any bytes reach the underlying
// writer, so the connection remains healthy.
type frameTooLargeError struct {
	limit int
}

func (e frameTooLargeError) Error() string {
	return fmt.Sprintf("appserver: frame exceeds %d bytes", e.limit)
}

// ErrInvalidFrame reports an outbound frame that contains a raw CR or LF
// character and would corrupt the line-delimited wire framing.
var ErrInvalidFrame = errors.New("appserver: frame contains line terminator")

// WriteFrame appends a newline and writes the frame atomically under the write
// lock.
func (t *stdioTransport) WriteFrame(line []byte) error {
	if len(line) > t.maxLine {
		return frameTooLargeError{limit: t.maxLine}
	}
	if bytes.IndexByte(line, '\n') >= 0 || bytes.IndexByte(line, '\r') >= 0 {
		return ErrInvalidFrame
	}
	data := append(append([]byte(nil), line...), '\n')
	t.writeMu.Lock()
	defer t.writeMu.Unlock()
	if t.closed.Load() {
		return ErrClosed
	}
	n, err := t.w.Write(data)
	if err != nil {
		return err
	}
	if n != len(data) {
		return io.ErrShortWrite
	}
	return nil
}

func isConcurrentCloseSafe(w io.Writer) bool {
	switch w.(type) {
	case *os.File, *io.PipeWriter, net.Conn:
		return true
	default:
		return false
	}
}

// Close closes the outbound writer when it implements io.Closer so a connected
// peer observes EOF on client Close or fatal protocol shutdown. The inbound
// reader is left open so ReadFrame can drain until peer EOF (or owner close).
func (t *stdioTransport) Close() error {
	t.closeOnce.Do(func() {
		t.closed.Store(true)
		c, ok := t.w.(io.Closer)
		if !ok {
			return
		}
		var err error
		if isConcurrentCloseSafe(t.w) {
			// File, pipe, and net.Conn writers tolerate concurrent Close to
			// interrupt a blocked Write without waiting on writeMu.
			err = c.Close()
		} else {
			// Generic io.WriteCloser implementations do not guarantee
			// concurrent Write/Close safety; serialize Close with WriteFrame.
			t.writeMu.Lock()
			err = c.Close()
			t.writeMu.Unlock()
		}
		if errors.Is(err, os.ErrClosed) || errors.Is(err, io.ErrClosedPipe) || errors.Is(err, net.ErrClosed) {
			err = nil
		}
		t.closeErr = err
	})
	return t.closeErr
}

func readLineLimited(r *bufio.Reader, limit int) ([]byte, error) {
	var buf []byte
	for {
		frag, err := r.ReadSlice('\n')
		if err == nil {
			line := frag[:len(frag)-1]
			if len(line) > 0 && line[len(line)-1] == '\r' {
				line = line[:len(line)-1]
			} else if len(line) == 0 && len(buf) > 0 && buf[len(buf)-1] == '\r' {
				buf = buf[:len(buf)-1]
			}
			if len(buf) > limit || len(line) > limit-len(buf) {
				return nil, frameTooLargeError{limit: limit}
			}
			return append(buf, line...), nil
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			if len(buf) > limit {
				return nil, frameTooLargeError{limit: limit}
			}
			remaining := limit - len(buf)
			if len(frag) > remaining {
				// Allow one extra byte while scanning only when it is a
				// trailing '\r' that may be immediately followed by '\n'.
				if len(frag)-remaining != 1 || frag[len(frag)-1] != '\r' {
					return nil, frameTooLargeError{limit: limit}
				}
			}
			buf = append(buf, frag...)
			continue
		}
		if errors.Is(err, io.EOF) {
			if len(buf) > limit || len(frag) > limit-len(buf) {
				return nil, frameTooLargeError{limit: limit}
			}
			buf = append(buf, frag...)
			if len(buf) > 0 {
				return buf, nil
			}
			return nil, io.EOF
		}
		return nil, err
	}
}

// encodeFrame marshals v as one JSON line.
func encodeFrame(v any) ([]byte, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return b, nil
}
