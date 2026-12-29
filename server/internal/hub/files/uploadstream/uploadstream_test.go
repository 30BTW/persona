package uploadstream_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/hub/files/uploadstream"
)

type traceKey struct{}

func TestStepPropagatesCancelAndShortCircuits(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	var called atomic.Bool
	err := uploadstream.Step(ctx, time.Minute, func(context.Context) error {
		called.Store(true)
		return nil
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Step(canceled) = %v, want context.Canceled", err)
	}
	if called.Load() {
		t.Fatal("Step invoked call on an already-cancelled context")
	}

	liveCtx, liveCancel := context.WithCancel(context.Background())
	started := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- uploadstream.Step(liveCtx, time.Minute, func(c context.Context) error {
			if _, ok := c.Deadline(); !ok {
				return errors.New("missing step deadline")
			}
			close(started)
			<-c.Done()
			return c.Err()
		})
	}()
	<-started
	liveCancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Step(in-flight cancel) = %v, want context.Canceled", err)
		}
	case <-time.After(time.Second):
		t.Fatal("Step did not unblock promptly on cancellation")
	}
}

func TestStreamChunksStopsImmediatelyOnCancelMidChunk(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	data := bytes.Repeat([]byte("a"), 32)
	entered := make(chan struct{})
	var sends atomic.Int32
	done := make(chan error, 1)
	go func() {
		_, err := uploadstream.StreamChunks(ctx, nil, bytes.NewReader(data), int64(len(data)), 8, func(c context.Context, offset int64, chunk []byte) error {
			n := sends.Add(1)
			if n == 2 {
				close(entered)
				<-c.Done()
				return c.Err()
			}
			return nil
		})
		done <- err
	}()

	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("second chunk was not reached")
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("StreamChunks = %v, want context.Canceled", err)
		}
		if uploadstream.IsBodyReadError(err) {
			t.Fatalf("cancelled chunk misclassified as body read error: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("StreamChunks did not stop immediately on cancellation")
	}
	if got := sends.Load(); got != 2 {
		t.Fatalf("chunk sends = %d, want 2", got)
	}
}

func TestStreamChunksUnblocksBlockedHTTPBodyOnCancel(t *testing.T) {
	handlerDone := make(chan error, 1)
	firstChunkSent := make(chan struct{})
	var sends atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body := http.MaxBytesReader(w, r.Body, r.ContentLength)
		_, err := uploadstream.StreamChunks(r.Context(), w, body, r.ContentLength, 8, func(c context.Context, offset int64, chunk []byte) error {
			if sends.Add(1) == 1 {
				close(firstChunkSent)
			}
			return nil
		})
		handlerDone <- err
		if errors.Is(r.Context().Err(), context.Canceled) {
			w.WriteHeader(499)
			return
		}
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer srv.Close()

	pr, pw := io.Pipe()
	reqCtx, cancel := context.WithCancel(context.Background())
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, srv.URL, pr)
	if err != nil {
		t.Fatal(err)
	}
	req.ContentLength = 64

	clientDone := make(chan error, 1)
	go func() {
		resp, err := srv.Client().Do(req)
		if resp != nil {
			_ = resp.Body.Close()
		}
		clientDone <- err
	}()

	if _, err := pw.Write([]byte("12345678")); err != nil {
		t.Fatal(err)
	}
	select {
	case <-firstChunkSent:
	case <-time.After(2 * time.Second):
		t.Fatal("first chunk did not reach handler")
	}

	// Cancel the HTTP request while the server is blocked reading the remaining body bytes.
	cancel()
	_ = pw.Close()

	select {
	case err := <-handlerDone:
		if err == nil {
			t.Fatal("handler unexpectedly succeeded after client disconnect")
		}
		if errors.Is(err, context.Canceled) && uploadstream.IsBodyReadError(err) {
			t.Fatalf("cancelled body read misclassified as body read error: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("handler stayed blocked in body read after client cancelled")
	}
	select {
	case <-clientDone:
	case <-time.After(2 * time.Second):
		t.Fatal("HTTP client call did not return")
	}
}

type failingReader struct {
	remaining int
}

func (r *failingReader) Read(p []byte) (int, error) {
	if r.remaining <= 0 {
		return 0, errors.New("connection reset")
	}
	n := min(len(p), r.remaining)
	r.remaining -= n
	return n, nil
}

func TestStreamChunksClassifiesBodyErrorsAndShortBody(t *testing.T) {
	_, err := uploadstream.StreamChunks(context.Background(), nil, &failingReader{remaining: 5}, 16, 4, func(context.Context, int64, []byte) error {
		return nil
	})
	if err == nil || !uploadstream.IsBodyReadError(err) {
		t.Fatalf("failingReader err = %v, want body read error", err)
	}

	_, err = uploadstream.StreamChunks(context.Background(), nil, bytes.NewReader([]byte("short")), 16, 8, func(context.Context, int64, []byte) error {
		return nil
	})
	if err == nil || !uploadstream.IsBodyReadError(err) {
		t.Fatalf("short body err = %v, want body read error", err)
	}
}

func TestAbortNonBlockingWhenCancelledUsesBoundedDetachedContext(t *testing.T) {
	base := context.WithValue(context.Background(), traceKey{}, "trace-123")
	ctx, cancel := context.WithCancel(base)
	cancel()

	entered := make(chan struct{})
	release := make(chan struct{})
	defer close(release)

	var gotErr error
	var gotTrace any
	var gotDeadline time.Time
	var hasDeadline bool
	finished := make(chan struct{})

	start := time.Now()
	uploadstream.Abort(ctx, 2*time.Second, func(c context.Context) error {
		gotErr = c.Err()
		gotTrace = c.Value(traceKey{})
		gotDeadline, hasDeadline = c.Deadline()
		close(entered)
		<-release
		close(finished)
		return nil
	})
	if elapsed := time.Since(start); elapsed > 200*time.Millisecond {
		t.Fatalf("Abort blocked cancelled caller for %v", elapsed)
	}

	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("background abort cleanup was not invoked")
	}
	if gotErr != nil {
		t.Fatalf("abort context inherited cancellation: %v", gotErr)
	}
	if gotTrace != "trace-123" {
		t.Fatalf("abort context lost values: got %v", gotTrace)
	}
	if !hasDeadline {
		t.Fatal("abort context missing bounded deadline")
	}
	if until := time.Until(gotDeadline); until <= 0 || until > 3*time.Second {
		t.Fatalf("abort deadline out of expected bound: %v", until)
	}
}

func TestAbortWaitsWhenLiveAndUnblocksOnMidAbortCancel(t *testing.T) {
	// Live context: waits synchronously for fast cleanup.
	var ran atomic.Bool
	uploadstream.Abort(context.Background(), time.Second, func(c context.Context) error {
		if c.Err() != nil {
			t.Errorf("live abort received cancelled ctx: %v", c.Err())
		}
		ran.Store(true)
		return nil
	})
	if !ran.Load() {
		t.Fatal("Abort returned before synchronous cleanup finished on live context")
	}

	// Context cancelled while abort is in flight: caller unblocks immediately while cleanup keeps running.
	ctx, cancel := context.WithCancel(context.Background())
	entered := make(chan struct{})
	release := make(chan struct{})
	cleanupDone := make(chan error, 1)
	callerDone := make(chan struct{})

	go func() {
		uploadstream.Abort(ctx, 2*time.Second, func(c context.Context) error {
			close(entered)
			<-release
			cleanupDone <- c.Err()
			return nil
		})
		close(callerDone)
	}()

	<-entered
	cancel()
	select {
	case <-callerDone:
	case <-time.After(time.Second):
		t.Fatal("Abort did not unblock when caller context cancelled mid-abort")
	}
	close(release)
	select {
	case err := <-cleanupDone:
		if err != nil {
			t.Fatalf("in-flight abort context cancelled when caller disconnected: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("background abort did not finish after release")
	}
}
