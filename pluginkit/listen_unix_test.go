//go:build unix

package pluginkit

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

func TestListenUnixSocketMode(t *testing.T) {
	// Force a permissive umask to prove listenUnix overrides it at socket birth.
	saved := syscall.Umask(0o022)
	defer syscall.Umask(saved)

	path := filepath.Join(shortSocketDir(t), "test.sock")
	ln, err := listenUnix(path)
	if err != nil {
		t.Fatalf("listenUnix: %v", err)
	}
	defer ln.Close()

	fi, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat socket: %v", err)
	}
	// umask 0077 must strip every group/other bit at birth; ServeHTTP's Chmod
	// then narrows the owner bits from 7 to 6 as defense in depth.
	if mode := fi.Mode().Perm(); mode&0o077 != 0 {
		t.Errorf("socket mode = %o, want no group/other bits", mode)
	}
}

func TestServeHTTPUnixSocket(t *testing.T) {
	sock := filepath.Join(shortSocketDir(t), "http.sock")
	// Pre-create a stale file to verify ServeHTTP replaces it cleanly.
	if err := os.WriteFile(sock, []byte("stale"), 0o644); err != nil {
		t.Fatalf("write stale file: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	done := make(chan error, 1)
	go func() {
		done <- ServeHTTP(ctx, sock, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("hello:" + r.URL.Path))
		}))
	}()

	client := &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, "unix", sock)
			},
		},
		Timeout: 2 * time.Second,
	}

	var resp *http.Response
	var err error
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		resp, err = client.Get("http://unix/healthz")
		if err == nil {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if err != nil {
		t.Fatalf("HTTP over unix socket failed: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || string(body) != "hello:/healthz" {
		t.Fatalf("got status=%d body=%q", resp.StatusCode, string(body))
	}

	fi, err := os.Stat(sock)
	if err != nil {
		t.Fatalf("stat socket: %v", err)
	}
	if mode := fi.Mode().Perm(); mode != 0o600 {
		t.Errorf("socket mode = %o, want 600", mode)
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("ServeHTTP returned %v on cancel, want nil", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("ServeHTTP did not shut down after context cancellation")
	}

	// Missing parent directory returns listen error.
	missing := filepath.Join(t.TempDir(), "no-such-dir", "bad.sock")
	if err := ServeHTTP(context.Background(), missing, http.NotFoundHandler()); err == nil {
		t.Fatal("expected error when socket parent directory does not exist")
	}
}

func TestServeHTTPWaitsForInFlightRequestOnCancel(t *testing.T) {
	sock := filepath.Join(shortSocketDir(t), "drain.sock")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	defer unblock()

	done := make(chan error, 1)
	go func() {
		done <- ServeHTTP(ctx, sock, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/ready" {
				w.WriteHeader(http.StatusOK)
				return
			}
			select {
			case entered <- struct{}{}:
			default:
			}
			<-release
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("drained"))
		}))
	}()

	client := &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, "unix", sock)
			},
		},
		Timeout: 5 * time.Second,
	}

	deadline := time.Now().Add(3 * time.Second)
	for {
		resp, err := client.Get("http://unix/ready")
		if err == nil {
			_ = resp.Body.Close()
			break
		}
		if !time.Now().Before(deadline) {
			t.Fatalf("server did not become ready: %v", err)
		}
		timer := time.NewTimer(10 * time.Millisecond)
		<-timer.C
	}

	type httpRes struct {
		status int
		body   string
		err    error
	}
	reqDone := make(chan httpRes, 1)
	go func() {
		resp, err := client.Get("http://unix/slow")
		if err != nil {
			reqDone <- httpRes{err: err}
			return
		}
		b, readErr := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		reqDone <- httpRes{status: resp.StatusCode, body: string(b), err: readErr}
	}()

	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("in-flight request never reached handler")
	}

	cancel()

	// ServeHTTP must wait for srv.Shutdown to drain the active request before returning.
	hold := time.NewTimer(150 * time.Millisecond)
	select {
	case err := <-done:
		hold.Stop()
		t.Fatalf("ServeHTTP returned early (%v) while an HTTP request was still in flight", err)
	case <-hold.C:
	}

	unblock()

	select {
	case res := <-reqDone:
		if res.err != nil || res.status != http.StatusOK || res.body != "drained" {
			t.Fatalf("in-flight request did not finish cleanly: %+v", res)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("in-flight request did not finish after unblock")
	}

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("ServeHTTP returned %v after graceful drain, want nil", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("ServeHTTP did not return after in-flight request drained")
	}
}

func shortSocketDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "pk-*")
	if err != nil || len(dir) > 64 {
		if err == nil {
			_ = os.RemoveAll(dir)
		}
		dir, err = os.MkdirTemp("/tmp", "pk-*")
		if err != nil {
			t.Fatalf("MkdirTemp: %v", err)
		}
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func TestListenUnixSerializesConcurrentUmaskAndRestoresProcessMask(t *testing.T) {
	saved := syscall.Umask(0o022)
	t.Cleanup(func() { syscall.Umask(saved) })

	var inFlight atomic.Int32
	var overlapDetected atomic.Bool
	firstEntered := make(chan struct{}, 1)
	releaseFirst := make(chan struct{})
	var firstOnce sync.Once

	prevHook := listenUnixAfterUmask
	listenUnixAfterUmask = func() {
		if inFlight.Add(1) > 1 {
			overlapDetected.Store(true)
		}
		defer inFlight.Add(-1)
		firstOnce.Do(func() {
			close(firstEntered)
			<-releaseFirst
		})
	}
	t.Cleanup(func() { listenUnixAfterUmask = prevHook })

	dir := shortSocketDir(t)
	const workers = 6
	errCh := make(chan error, workers)
	lnCh := make(chan net.Listener, workers)

	var wg sync.WaitGroup
	// Start worker 0 first so it deterministically holds listenUnixMu at the
	// after-umask point while the remaining workers contend for the lock.
	wg.Add(1)
	go func() {
		defer wg.Done()
		sock := filepath.Join(dir, "w0.sock")
		ln, err := listenUnix(sock)
		if err != nil {
			errCh <- err
			return
		}
		lnCh <- ln
	}()

	select {
	case <-firstEntered:
	case <-time.After(3 * time.Second):
		t.Fatal("first listenUnix call did not reach post-umask section")
	}

	for i := 1; i < workers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			sock := filepath.Join(dir, fmt.Sprintf("w%d.sock", idx))
			ln, err := listenUnix(sock)
			if err != nil {
				errCh <- err
				return
			}
			lnCh <- ln
		}(i)
	}

	close(releaseFirst)
	wg.Wait()
	close(errCh)
	close(lnCh)

	for err := range errCh {
		t.Fatalf("concurrent listenUnix failed: %v", err)
	}
	for ln := range lnCh {
		fi, err := os.Stat(ln.Addr().String())
		if err != nil {
			_ = ln.Close()
			t.Fatalf("stat %s: %v", ln.Addr().String(), err)
		}
		if mode := fi.Mode().Perm(); mode != 0o600 {
			_ = ln.Close()
			t.Fatalf("socket %s mode = %o, want 0600", ln.Addr().String(), mode)
		}
		_ = ln.Close()
	}

	if overlapDetected.Load() {
		t.Fatal("concurrent listenUnix calls overlapped inside the syscall.Umask critical section")
	}

	// Verify the process umask was restored to 0o022 rather than permanently
	// corrupted to 0o077 by interleaved defer restorations.
	after := syscall.Umask(0o022)
	if after != 0o022 {
		t.Fatalf("process umask after concurrent listenUnix = %#o, want 0o022", after)
	}
}

func TestListenUnixFailClosedOnChmodAndNonSocket(t *testing.T) {
	t.Run("chmod_error_closes_and_unlinks_socket", func(t *testing.T) {
		sock := filepath.Join(shortSocketDir(t), "c.sock")
		prevChmod := listenUnixChmod
		listenUnixChmod = func(string, os.FileMode) error {
			return errors.New("injected chmod error")
		}
		t.Cleanup(func() { listenUnixChmod = prevChmod })

		ln, err := listenUnix(sock)
		if err == nil || !strings.Contains(err.Error(), "injected chmod error") {
			if ln != nil {
				_ = ln.Close()
			}
			t.Fatalf("listenUnix = (%v, %v), want injected chmod error", ln, err)
		}
		if _, statErr := os.Lstat(sock); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("socket path was not unlinked after chmod failure: lstat err = %v", statErr)
		}
	})

	t.Run("chmod_error_preserves_replacement_file_swapped_after_lstat", func(t *testing.T) {
		sock := filepath.Join(shortSocketDir(t), "c-swap.sock")
		prevChmod := listenUnixChmod
		listenUnixChmod = func(p string, _ os.FileMode) error {
			// Substitute a regular file at the socket pathname before failing chmod.
			if err := os.Remove(p); err != nil {
				return err
			}
			if err := os.WriteFile(p, []byte("replacement"), 0o600); err != nil {
				return err
			}
			return errors.New("injected chmod error after swap")
		}
		t.Cleanup(func() { listenUnixChmod = prevChmod })

		ln, err := listenUnix(sock)
		if err == nil || !strings.Contains(err.Error(), "injected chmod error after swap") {
			if ln != nil {
				_ = ln.Close()
			}
			t.Fatalf("listenUnix = (%v, %v), want injected chmod error after swap", ln, err)
		}
		got, readErr := os.ReadFile(sock)
		if readErr != nil || string(got) != "replacement" {
			t.Fatalf("replacement file at swapped path was unexpectedly removed or altered: (%q, %v)", string(got), readErr)
		}
	})

	t.Run("non_socket_lstat_fails_closed_without_unlinking_foreign_file", func(t *testing.T) {
		dir := shortSocketDir(t)
		sock := filepath.Join(dir, "s.sock")
		foreign := filepath.Join(dir, "foreign.txt")
		if err := os.WriteFile(foreign, []byte("keep-me"), 0o600); err != nil {
			t.Fatal(err)
		}
		foreignInfo, err := os.Lstat(foreign)
		if err != nil {
			t.Fatal(err)
		}

		prevLstat := listenUnixLstat
		prevChmod := listenUnixChmod
		chmodCalled := false
		listenUnixLstat = func(string) (os.FileInfo, error) {
			// Simulate the path having been replaced with a regular file.
			_ = os.Remove(sock)
			if err := os.WriteFile(sock, []byte("foreign"), 0o600); err != nil {
				return nil, err
			}
			return foreignInfo, nil
		}
		listenUnixChmod = func(string, os.FileMode) error {
			chmodCalled = true
			return nil
		}
		t.Cleanup(func() {
			listenUnixLstat = prevLstat
			listenUnixChmod = prevChmod
		})

		ln, err := listenUnix(sock)
		if err == nil || !strings.Contains(err.Error(), "not a unix socket") {
			if ln != nil {
				_ = ln.Close()
			}
			t.Fatalf("listenUnix = (%v, %v), want non-socket error", ln, err)
		}
		if chmodCalled {
			t.Fatal("chmod must not be called after non-socket Lstat failure")
		}
		got, readErr := os.ReadFile(sock)
		if readErr != nil || string(got) != "foreign" {
			t.Fatalf("foreign file at swapped path was unexpectedly removed or altered: (%q, %v)", string(got), readErr)
		}
	})

	t.Run("lstat_error_fails_closed_without_calling_chmod", func(t *testing.T) {
		sock := filepath.Join(shortSocketDir(t), "l.sock")
		prevLstat := listenUnixLstat
		prevChmod := listenUnixChmod
		chmodCalled := false
		listenUnixLstat = func(string) (os.FileInfo, error) {
			return nil, errors.New("injected lstat error")
		}
		listenUnixChmod = func(string, os.FileMode) error {
			chmodCalled = true
			return nil
		}
		t.Cleanup(func() {
			listenUnixLstat = prevLstat
			listenUnixChmod = prevChmod
		})

		ln, err := listenUnix(sock)
		if err == nil || !strings.Contains(err.Error(), "injected lstat error") {
			if ln != nil {
				_ = ln.Close()
			}
			t.Fatalf("listenUnix = (%v, %v), want injected lstat error", ln, err)
		}
		if chmodCalled {
			t.Fatal("chmod must not be called after Lstat error")
		}
	})
}

func TestServeHTTPStaleSymlinkRemovesOnlyLinkAndPreservesTarget(t *testing.T) {
	dir := shortSocketDir(t)
	target := filepath.Join(dir, "target.txt")
	if err := os.WriteFile(target, []byte("precious"), 0o600); err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(dir, "link.sock")
	if err := os.Symlink(target, sock); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- ServeHTTP(ctx, sock, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
		}))
	}()

	client := &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, "unix", sock)
			},
		},
		Timeout: 2 * time.Second,
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		resp, err := client.Get("http://unix/")
		if err == nil {
			_ = resp.Body.Close()
			break
		}
		if !time.Now().Before(deadline) {
			t.Fatalf("ServeHTTP did not start on symlink replacement: %v", err)
		}
		timer := time.NewTimer(10 * time.Millisecond)
		<-timer.C
	}

	cancel()
	if err := <-done; err != nil {
		t.Fatalf("ServeHTTP returned %v, want nil", err)
	}
	got, err := os.ReadFile(target)
	if err != nil || string(got) != "precious" {
		t.Fatalf("symlink target was modified or deleted: (%q, %v)", string(got), err)
	}
}
