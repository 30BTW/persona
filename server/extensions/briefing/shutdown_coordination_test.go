package briefing

import (
	"context"
	"errors"
	"io"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const coordinationWaitTimeout = 10 * time.Second

func awaitSignal(t *testing.T, ch <-chan struct{}, label string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(coordinationWaitTimeout):
		t.Fatalf("timed out waiting for %s", label)
	}
}

func awaitError(t *testing.T, ch <-chan error, label string) error {
	t.Helper()
	select {
	case err := <-ch:
		return err
	case <-time.After(coordinationWaitTimeout):
		t.Fatalf("timed out waiting for %s", label)
		return nil
	}
}

func awaitDone(t *testing.T, ctx context.Context, label string) {
	t.Helper()
	select {
	case <-ctx.Done():
	case <-time.After(coordinationWaitTimeout):
		t.Fatalf("timed out waiting for %s", label)
	}
}

func TestRunPreflightValidation(test *testing.T) {
	dir := test.TempDir()
	regular := filepath.Join(dir, "socket-file")
	if err := os.WriteFile(regular, []byte("keep"), 0o600); err != nil {
		test.Fatal(err)
	}

	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if err := run(canceled, strings.NewReader(""), io.Discard, regular, Program()); !errors.Is(err, context.Canceled) {
		test.Fatalf("canceled run = %v, want context.Canceled", err)
	}
	if data, err := os.ReadFile(regular); err != nil || string(data) != "keep" {
		test.Fatalf("canceled run touched socket path: %q, %v", data, err)
	}

	expired, stop := context.WithDeadline(context.Background(), time.Unix(1, 0))
	defer stop()
	if err := run(expired, strings.NewReader(""), io.Discard, regular, Program()); !errors.Is(err, context.DeadlineExceeded) {
		test.Fatalf("expired run = %v, want context.DeadlineExceeded", err)
	}

	var nilCtx context.Context
	for _, socket := range []string{"", "   ", "\t\n"} {
		if err := run(nilCtx, strings.NewReader(""), io.Discard, socket, Program()); err == nil || !strings.Contains(err.Error(), "missing extension HTTP socket") {
			test.Fatalf("run(nil, %q) = %v, want missing socket", socket, err)
		}
	}

	if err := run(context.Background(), strings.NewReader(""), io.Discard, regular, Program()); err == nil {
		test.Fatal("regular file socket path was accepted")
	}
	if data, err := os.ReadFile(regular); err != nil || string(data) != "keep" {
		test.Fatalf("regular file socket path was modified: %q, %v", data, err)
	}
	subDir := filepath.Join(dir, "subdir")
	if err := os.Mkdir(subDir, 0o700); err != nil {
		test.Fatal(err)
	}
	if err := run(context.Background(), strings.NewReader(""), io.Discard, subDir, Program()); err == nil {
		test.Fatal("directory socket path was accepted")
	}
	if info, err := os.Stat(subDir); err != nil || !info.IsDir() {
		test.Fatalf("directory socket path was modified: %v", err)
	}
}

func TestCoordinateRunCancellationAndErrorJoin(test *testing.T) {
	errHTTP := errors.New("http failure")
	errRPC := errors.New("rpc failure")

	test.Run("rpcEOF_drainsHTTP", func(t *testing.T) {
		sigCtx, stopSig := context.WithCancel(context.Background())
		defer stopSig()
		runCtx, cancelRun := context.WithCancel(sigCtx)
		httpStarted := make(chan struct{})
		httpFinished := make(chan struct{})
		rpcStarted := make(chan struct{})
		rpcFinished := make(chan struct{})
		serveHTTP := func() error {
			close(httpStarted)
			defer close(httpFinished)
			<-runCtx.Done()
			return nil
		}
		serveRPC := func(context.Context) error {
			close(rpcStarted)
			defer close(rpcFinished)
			return io.EOF
		}
		done := make(chan error, 1)
		go func() { done <- coordinateRun(runCtx, cancelRun, serveHTTP, serveRPC) }()
		awaitSignal(t, httpStarted, "http start")
		awaitSignal(t, rpcStarted, "rpc start")
		if err := awaitError(t, done, "coordinateRun"); err != nil {
			t.Fatalf("clean EOF drain returned %v", err)
		}
		awaitSignal(t, httpFinished, "http drain")
		awaitSignal(t, rpcFinished, "rpc exit")
		if runCtx.Err() == nil {
			t.Fatal("runCtx was not canceled")
		}
		if sigCtx.Err() != nil {
			t.Fatal("coordinateRun canceled the parent signal context")
		}
	})

	test.Run("rpcError_preservedWhileHTTPDrains", func(t *testing.T) {
		sigCtx, stopSig := context.WithCancel(context.Background())
		defer stopSig()
		runCtx, cancelRun := context.WithCancel(sigCtx)
		httpStarted := make(chan struct{})
		httpFinished := make(chan struct{})
		rpcStarted := make(chan struct{})
		rpcFinished := make(chan struct{})
		serveHTTP := func() error {
			close(httpStarted)
			defer close(httpFinished)
			<-runCtx.Done()
			return nil
		}
		serveRPC := func(context.Context) error {
			close(rpcStarted)
			defer close(rpcFinished)
			return errRPC
		}
		done := make(chan error, 1)
		go func() { done <- coordinateRun(runCtx, cancelRun, serveHTTP, serveRPC) }()
		awaitSignal(t, httpStarted, "http start")
		awaitSignal(t, rpcStarted, "rpc start")
		err := awaitError(t, done, "coordinateRun")
		awaitSignal(t, httpFinished, "http drain")
		awaitSignal(t, rpcFinished, "rpc exit")
		if !errors.Is(err, errRPC) || errors.Is(err, errHTTP) {
			t.Fatalf("error = %v, want only rpc failure", err)
		}
		if sigCtx.Err() != nil {
			t.Fatal("coordinateRun canceled the parent signal context")
		}
	})

	test.Run("bothErrorsJoined", func(t *testing.T) {
		sigCtx, stopSig := context.WithCancel(context.Background())
		defer stopSig()
		runCtx, cancelRun := context.WithCancel(sigCtx)
		httpStarted := make(chan struct{})
		httpFinished := make(chan struct{})
		rpcStarted := make(chan struct{})
		rpcFinished := make(chan struct{})
		serveHTTP := func() error {
			close(httpStarted)
			defer close(httpFinished)
			<-runCtx.Done()
			return errHTTP
		}
		serveRPC := func(context.Context) error {
			close(rpcStarted)
			defer close(rpcFinished)
			return errRPC
		}
		done := make(chan error, 1)
		go func() { done <- coordinateRun(runCtx, cancelRun, serveHTTP, serveRPC) }()
		awaitSignal(t, httpStarted, "http start")
		awaitSignal(t, rpcStarted, "rpc start")
		err := awaitError(t, done, "coordinateRun")
		awaitSignal(t, httpFinished, "http drain")
		awaitSignal(t, rpcFinished, "rpc exit")
		if !errors.Is(err, errRPC) || !errors.Is(err, errHTTP) {
			t.Fatalf("error = %v, want both failures", err)
		}
		if sigCtx.Err() != nil {
			t.Fatal("coordinateRun canceled the parent signal context")
		}
	})

	test.Run("externalCancel_propagatesAndDrains", func(t *testing.T) {
		sigCtx, stopSig := context.WithCancel(context.Background())
		runCtx, cancelRun := context.WithCancel(sigCtx)
		httpStarted := make(chan struct{})
		httpFinished := make(chan struct{})
		rpcStarted := make(chan struct{})
		rpcFinished := make(chan struct{})
		releaseDrain := make(chan struct{})
		serveHTTP := func() error {
			close(httpStarted)
			defer close(httpFinished)
			<-runCtx.Done()
			<-releaseDrain
			return nil
		}
		serveRPC := func(ctx context.Context) error {
			close(rpcStarted)
			defer close(rpcFinished)
			<-ctx.Done()
			return io.EOF
		}
		done := make(chan error, 1)
		go func() { done <- coordinateRun(runCtx, cancelRun, serveHTTP, serveRPC) }()
		awaitSignal(t, httpStarted, "http start")
		awaitSignal(t, rpcStarted, "rpc start")
		stopSig()
		awaitDone(t, runCtx, "run context cancellation")
		select {
		case err := <-done:
			t.Fatalf("coordinateRun returned before HTTP drain: %v", err)
		default:
		}
		close(releaseDrain)
		if err := awaitError(t, done, "coordinateRun"); err != nil {
			t.Fatalf("external cancel drain returned %v", err)
		}
		awaitSignal(t, httpFinished, "http drain")
		awaitSignal(t, rpcFinished, "rpc exit")
		if !errors.Is(sigCtx.Err(), context.Canceled) {
			t.Fatalf("external cancel did not propagate: %v", sigCtx.Err())
		}
	})

	test.Run("externalCancel_rpcIgnoresContextDoesNotHang", func(t *testing.T) {
		sigCtx, stopSig := context.WithCancel(context.Background())
		runCtx, cancelRun := context.WithCancel(sigCtx)
		httpStarted := make(chan struct{})
		httpFinished := make(chan struct{})
		rpcStarted := make(chan struct{})
		rpcFinished := make(chan struct{})
		releaseRPC := make(chan struct{})
		serveHTTP := func() error {
			close(httpStarted)
			defer close(httpFinished)
			<-runCtx.Done()
			return nil
		}
		serveRPC := func(context.Context) error {
			close(rpcStarted)
			defer close(rpcFinished)
			<-releaseRPC
			return nil
		}
		done := make(chan error, 1)
		go func() { done <- coordinateRun(runCtx, cancelRun, serveHTTP, serveRPC) }()
		awaitSignal(t, httpStarted, "http start")
		awaitSignal(t, rpcStarted, "rpc start")
		stopSig()
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("returned error = %v", err)
			}
		case <-rpcFinished:
			t.Fatal("serveRPC finished before release")
		case <-time.After(coordinationWaitTimeout):
			t.Fatal("coordinateRun did not return after HTTP drain")
		}
		awaitSignal(t, httpFinished, "http drain")
		select {
		case <-rpcFinished:
			t.Fatal("serveRPC finished before release")
		default:
		}
		close(releaseRPC)
		awaitSignal(t, rpcFinished, "rpc exit")
	})

	test.Run("httpEarlyError_cancelsRPC", func(t *testing.T) {
		sigCtx, stopSig := context.WithCancel(context.Background())
		defer stopSig()
		runCtx, cancelRun := context.WithCancel(sigCtx)
		httpStarted := make(chan struct{})
		httpFinished := make(chan struct{})
		rpcStarted := make(chan struct{})
		rpcFinished := make(chan struct{})
		serveHTTP := func() error {
			close(httpStarted)
			defer close(httpFinished)
			return errHTTP
		}
		serveRPC := func(ctx context.Context) error {
			close(rpcStarted)
			defer close(rpcFinished)
			<-ctx.Done()
			return io.EOF
		}
		done := make(chan error, 1)
		go func() { done <- coordinateRun(runCtx, cancelRun, serveHTTP, serveRPC) }()
		awaitSignal(t, httpStarted, "http start")
		awaitSignal(t, rpcStarted, "rpc start")
		err := awaitError(t, done, "coordinateRun")
		awaitSignal(t, httpFinished, "http drain")
		awaitSignal(t, rpcFinished, "rpc exit")
		if !errors.Is(err, errHTTP) || errors.Is(err, io.EOF) {
			t.Fatalf("error = %v, want only http failure", err)
		}
		if runCtx.Err() == nil {
			t.Fatal("runCtx was not canceled after HTTP error")
		}
		if sigCtx.Err() != nil {
			t.Fatal("coordinateRun canceled the parent signal context")
		}
	})
}

func TestCoordinateRunSeededInterleavings(test *testing.T) {
	type httpMode int
	const (
		httpEarlyErr httpMode = iota
		httpEarlyNil
		httpDrainNil
		httpDrainErr
	)
	type rpcMode int
	const (
		rpcEOF rpcMode = iota
		rpcErr
		rpcBlockCancel
		rpcBlockErr
	)
	type combo struct {
		http     httpMode
		rpc      rpcMode
		external bool
	}
	var combos []combo
	for h := httpMode(0); h <= httpDrainErr; h++ {
		for r := rpcMode(0); r <= rpcBlockErr; r++ {
			for _, external := range []bool{false, true} {
				if !external && (h == httpDrainNil || h == httpDrainErr) && (r == rpcBlockCancel || r == rpcBlockErr) {
					continue // no event would ever cancel the blocked RPC
				}
				combos = append(combos, combo{http: h, rpc: r, external: external})
			}
		}
	}
	if len(combos) != 28 {
		test.Fatalf("valid combinations = %d, want 28", len(combos))
	}

	errHTTP := errors.New("http failure")
	errRPC := errors.New("rpc failure")
	const seeds = 16

	var (
		trials       int
		httpModeSeen [4]int
		rpcModeSeen  [4]int
		comboSeen    = map[combo]int{}
		externalSeen int
		cleanNil     int
		httpErrSeen  int
		rpcErrSeen   int
		bothErrSeen  int
		parentKept   int
	)
	for seed := uint64(1); seed <= seeds; seed++ {
		rng := rand.New(rand.NewPCG(seed, 0x5EEDC00D))
		order := rng.Perm(len(combos))
		for _, index := range order {
			c := combos[index]
			trials++

			sigCtx, stopSig := context.WithCancel(context.Background())
			runCtx, cancelRun := context.WithCancel(sigCtx)
			httpStarted := make(chan struct{})
			httpFinished := make(chan struct{})
			rpcStarted := make(chan struct{})
			rpcFinished := make(chan struct{})
			releaseDrain := make(chan struct{})

			serveHTTP := func() error {
				close(httpStarted)
				defer close(httpFinished)
				switch c.http {
				case httpEarlyErr:
					return errHTTP
				case httpEarlyNil:
					return nil
				case httpDrainNil:
					<-runCtx.Done()
					<-releaseDrain
					return nil
				case httpDrainErr:
					<-runCtx.Done()
					<-releaseDrain
					return errHTTP
				default:
					return nil
				}
			}
			serveRPC := func(ctx context.Context) error {
				close(rpcStarted)
				defer close(rpcFinished)
				switch c.rpc {
				case rpcEOF:
					return io.EOF
				case rpcErr:
					return errRPC
				case rpcBlockCancel:
					<-ctx.Done()
					return io.EOF
				case rpcBlockErr:
					<-ctx.Done()
					return errRPC
				default:
					return io.EOF
				}
			}
			done := make(chan error, 1)
			go func() { done <- coordinateRun(runCtx, cancelRun, serveHTTP, serveRPC) }()
			awaitSignal(test, httpStarted, "http start")
			awaitSignal(test, rpcStarted, "rpc start")
			if c.external {
				stopSig()
			}
			if c.http == httpDrainNil || c.http == httpDrainErr {
				awaitDone(test, runCtx, "run context cancellation")
				if !c.external && sigCtx.Err() != nil {
					test.Fatalf("seed %d combo %+v: coordinateRun canceled the parent signal context", seed, c)
				}
				select {
				case err := <-done:
					test.Fatalf("seed %d combo %+v: returned before HTTP drain: %v", seed, c, err)
				default:
				}
				close(releaseDrain)
			}
			err := awaitError(test, done, "coordinateRun")
			awaitSignal(test, httpFinished, "http drain")
			awaitSignal(test, rpcFinished, "rpc exit")
			if runCtx.Err() == nil {
				test.Fatalf("seed %d combo %+v: runCtx still active after return", seed, c)
			}
			if c.external {
				if !errors.Is(sigCtx.Err(), context.Canceled) {
					test.Fatalf("seed %d combo %+v: external cancel not observed", seed, c)
				}
			} else {
				if sigCtx.Err() != nil {
					test.Fatalf("seed %d combo %+v: parent signal context canceled without signal", seed, c)
				}
				parentKept++
			}
			stopSig()

			if errors.Is(err, io.EOF) {
				test.Fatalf("seed %d combo %+v: io.EOF leaked: %v", seed, c, err)
			}
			wantHTTP := c.http == httpEarlyErr || c.http == httpDrainErr
			if errors.Is(err, errHTTP) != wantHTTP {
				test.Fatalf("seed %d combo %+v: http error present=%t, want %t (err=%v)", seed, c, errors.Is(err, errHTTP), wantHTTP, err)
			}
			if !wantHTTP && err != nil && !errors.Is(err, errRPC) {
				test.Fatalf("seed %d combo %+v: unexpected error %v", seed, c, err)
			}
			// A non-EOF RPC error that is ready before the run context ends must be preserved.
			if c.rpc == rpcErr && !c.external && (c.http == httpDrainNil || c.http == httpDrainErr) {
				if !errors.Is(err, errRPC) {
					test.Fatalf("seed %d combo %+v: rpc error dropped: %v", seed, c, err)
				}
			}
			// When neither side reports an error, the joined result must be nil.
			if !wantHTTP && (c.rpc == rpcEOF || c.rpc == rpcBlockCancel) && err != nil {
				test.Fatalf("seed %d combo %+v: expected nil error, got %v", seed, c, err)
			}
			if errors.Is(err, errRPC) && c.rpc != rpcErr && c.rpc != rpcBlockErr {
				test.Fatalf("seed %d combo %+v: rpc error appeared from rpcEOF/blockCancel: %v", seed, c, err)
			}

			httpModeSeen[c.http]++
			rpcModeSeen[c.rpc]++
			comboSeen[c]++
			if c.external {
				externalSeen++
			}
			if err == nil {
				cleanNil++
			}
			if errors.Is(err, errHTTP) {
				httpErrSeen++
			}
			if errors.Is(err, errRPC) {
				rpcErrSeen++
			}
			if errors.Is(err, errHTTP) && errors.Is(err, errRPC) {
				bothErrSeen++
			}
		}
	}

	if trials != seeds*len(combos) {
		test.Fatalf("trials = %d, want %d", trials, seeds*len(combos))
	}
	for index, count := range httpModeSeen {
		if count < seeds {
			test.Fatalf("anti-vacuity: http mode %d seen %d times", index, count)
		}
	}
	for index, count := range rpcModeSeen {
		if count < seeds {
			test.Fatalf("anti-vacuity: rpc mode %d seen %d times", index, count)
		}
	}
	for c, count := range comboSeen {
		if count != seeds {
			test.Fatalf("anti-vacuity: combo %+v seen %d times, want %d", c, count, seeds)
		}
	}
	for name, count := range map[string]int{
		"external_cancel": externalSeen,
		"clean_nil":       cleanNil,
		"http_error":      httpErrSeen,
		"rpc_error":       rpcErrSeen,
		"both_errors":     bothErrSeen,
		"parent_kept":     parentKept,
	} {
		if count < seeds {
			test.Fatalf("anti-vacuity: %s observed %d times, want at least %d", name, count, seeds)
		}
	}
}
