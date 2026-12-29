// Package uploadstream streams an HTTP upload body into chunked node RPC calls with prompt
// request-context cancellation and bounded best-effort abort cleanup.
//
//persona:layer application
package uploadstream

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"
)

const (
	defaultStepTimeout  = time.Minute
	defaultAbortTimeout = 10 * time.Second
)

type bodyReadError struct {
	err error
}

func (e bodyReadError) Error() string { return e.err.Error() }
func (e bodyReadError) Unwrap() error { return e.err }

// IsBodyReadError reports whether err came from reading or validating the HTTP request body
// rather than from context cancellation or a node RPC call.
func IsBodyReadError(err error) bool {
	var target bodyReadError
	return errors.As(err, &target)
}

// Step runs one upload RPC bound to ctx with a per-step timeout (defaulting to one minute).
// If ctx is already done, call is not invoked.
func Step(ctx context.Context, timeout time.Duration, call func(context.Context) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if timeout <= 0 {
		timeout = defaultStepTimeout
	}
	c, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	return call(c)
}

// Abort runs file.upload.abort cleanup using a bounded context detached from ctx cancellation
// so partial uploads on the node are still cleaned up after a client disconnects.
// When ctx is already cancelled, cleanup runs asynchronously so the cancelled HTTP handler
// returns immediately; otherwise Abort waits until cleanup finishes or ctx cancels.
func Abort(ctx context.Context, timeout time.Duration, call func(context.Context) error) {
	if timeout <= 0 {
		timeout = defaultAbortTimeout
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		c, cancel := context.WithTimeout(context.WithoutCancel(ctx), timeout)
		defer cancel()
		_ = call(c)
	}()
	if ctx.Err() != nil {
		return
	}
	select {
	case <-done:
	case <-ctx.Done():
	}
}

// StreamChunks reads body in chunkBytes pieces and invokes sendChunk for each chunk while
// propagating ctx cancellation to both the HTTP body reader and chunk sends.
func StreamChunks(
	ctx context.Context,
	w http.ResponseWriter,
	body io.Reader,
	size int64,
	chunkBytes int,
	sendChunk func(ctx context.Context, offset int64, data []byte) error,
) (int64, error) {
	if w != nil {
		rc := http.NewResponseController(w)
		var mu sync.Mutex
		active := true
		stop := context.AfterFunc(ctx, func() {
			mu.Lock()
			defer mu.Unlock()
			if active {
				_ = rc.SetReadDeadline(time.Now())
			}
		})
		defer func() {
			mu.Lock()
			active = false
			mu.Unlock()
			stop()
		}()
	}
	buf := make([]byte, chunkBytes)
	var off int64
	for {
		if err := ctx.Err(); err != nil {
			return off, err
		}
		n, err := io.ReadFull(body, buf)
		if n > 0 {
			if cerr := ctx.Err(); cerr != nil {
				return off, cerr
			}
			if cerr := sendChunk(ctx, off, buf[:n]); cerr != nil {
				return off, cerr
			}
			off += int64(n)
		}
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			if cerr := ctx.Err(); cerr != nil {
				return off, cerr
			}
			break
		}
		if err != nil {
			if cerr := ctx.Err(); cerr != nil {
				return off, cerr
			}
			return off, bodyReadError{err: err}
		}
	}
	if err := ctx.Err(); err != nil {
		return off, err
	}
	if off != size {
		return off, bodyReadError{err: fmt.Errorf("upload cut short: %d of %d bytes", off, size)}
	}
	return off, nil
}
