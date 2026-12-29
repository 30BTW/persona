package mail

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2/imapclient"
	"pgregory.net/rapid"
)

type budgetMemConn struct {
	r      bytes.Reader
	writes int
}

func (c *budgetMemConn) Read(p []byte) (int, error)       { return c.r.Read(p) }
func (c *budgetMemConn) Write(p []byte) (int, error)      { c.writes++; return len(p), nil }
func (c *budgetMemConn) Close() error                     { return nil }
func (c *budgetMemConn) LocalAddr() net.Addr              { return nil }
func (c *budgetMemConn) RemoteAddr() net.Addr             { return nil }
func (c *budgetMemConn) SetDeadline(time.Time) error      { return nil }
func (c *budgetMemConn) SetReadDeadline(time.Time) error  { return nil }
func (c *budgetMemConn) SetWriteDeadline(time.Time) error { return nil }

func waitBounded(done <-chan struct{}, timeout <-chan time.Time) bool {
	select {
	case <-done:
		return true
	case <-timeout:
		return false
	}
}

func waitGroupBounded(t *testing.T, wg *sync.WaitGroup, timeout time.Duration, label string) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	if !waitBounded(done, time.After(timeout)) {
		t.Errorf("%s did not finish within %v", label, timeout)
	}
}

func TestReadBudgetConnPerExchangeAccounting(t *testing.T) {
	t.Run("exact boundary allowed and crossing rejected", func(t *testing.T) {
		c := newReadBudgetConn(&budgetMemConn{r: *bytes.NewReader(bytes.Repeat([]byte("x"), 32))}, 10)
		buf := make([]byte, 4)
		for i := range 2 {
			n, err := c.Read(buf)
			if n != 4 || err != nil {
				t.Fatalf("read %d = (%d, %v), want (4, nil)", i, n, err)
			}
		}
		n, err := c.Read(buf[:2])
		if n != 2 || err != nil {
			t.Fatalf("boundary read = (%d, %v), want (2, nil)", n, err)
		}
		n, err = c.Read(buf[:1])
		if n != 0 || !errors.Is(err, ErrResponseTooLarge) {
			t.Fatalf("over-budget read = (%d, %v), want (0, ErrResponseTooLarge)", n, err)
		}
	})

	t.Run("command wrapper resets budget but raw write does not", func(t *testing.T) {
		raw := newReadBudgetConn(&budgetMemConn{r: *bytes.NewReader(bytes.Repeat([]byte("y"), 32))}, 10)
		buf := make([]byte, 10)
		if n, err := raw.Read(buf); n != 10 || err != nil {
			t.Fatalf("raw first read = (%d, %v)", n, err)
		}
		if n, err := raw.Write([]byte("tls-internal")); n != len("tls-internal") || err != nil {
			t.Fatalf("raw internal write = (%d, %v)", n, err)
		}
		if n, err := raw.Read(buf[:1]); n != 0 || !errors.Is(err, ErrResponseTooLarge) {
			t.Fatalf("raw read after internal write = (%d, %v), want ErrResponseTooLarge", n, err)
		}

		budget := newReadBudgetConn(&budgetMemConn{r: *bytes.NewReader(bytes.Repeat([]byte("z"), 32))}, 10)
		cmd := newBudgetResetConn(budget, budget)
		if n, err := cmd.Read(buf); n != 10 || err != nil {
			t.Fatalf("command first read = (%d, %v)", n, err)
		}
		if n, err := cmd.Write([]byte("A1 NOOP\r\n")); n != 9 || err != nil {
			t.Fatalf("command write = (%d, %v)", n, err)
		}
		if n, err := cmd.Read(buf); n != 10 || err != nil {
			t.Fatalf("command read after write = (%d, %v)", n, err)
		}
		if n, err := cmd.Read(buf[:1]); n != 0 || !errors.Is(err, ErrResponseTooLarge) {
			t.Fatalf("command second over-budget read = (%d, %v), want ErrResponseTooLarge", n, err)
		}
	})

	t.Run("eof and non-positive limit default", func(t *testing.T) {
		c := newReadBudgetConn(&budgetMemConn{r: *bytes.NewReader(nil)}, 0)
		if c.limit != defaultIMAPReadBudget {
			t.Fatalf("limit = %d, want default %d", c.limit, defaultIMAPReadBudget)
		}
		if n, err := c.Read(make([]byte, 4)); n != 0 || !errors.Is(err, io.EOF) {
			t.Fatalf("empty read = (%d, %v), want io.EOF", n, err)
		}
	})
}

func TestTLSInternalWriteDoesNotResetReadBudget(t *testing.T) {
	budget := newReadBudgetConn(&budgetMemConn{r: *bytes.NewReader(bytes.Repeat([]byte("x"), 32))}, 10)
	buf := make([]byte, 6)
	if n, err := budget.Read(buf); n != 6 || err != nil {
		t.Fatalf("first read = (%d, %v)", n, err)
	}
	// TLS handshake, alert or close_notify traffic writes through the transport
	// budget conn and must not restart the read count for the current reply.
	if n, err := budget.Write([]byte("tls-internal-write")); n != len("tls-internal-write") || err != nil {
		t.Fatalf("internal write = (%d, %v)", n, err)
	}
	if n, err := budget.Read(buf[:5]); n != 0 || !errors.Is(err, ErrResponseTooLarge) {
		t.Fatalf("read after internal write = (%d, %v), want ErrResponseTooLarge", n, err)
	}

	cmdBudget := newReadBudgetConn(&budgetMemConn{r: *bytes.NewReader(bytes.Repeat([]byte("y"), 32))}, 10)
	cmd := newBudgetResetConn(cmdBudget, cmdBudget)
	if n, err := cmd.Read(buf); n != 6 || err != nil {
		t.Fatalf("command first read = (%d, %v)", n, err)
	}
	if n, err := cmd.Write([]byte("A1 NOOP\r\n")); n != 9 || err != nil {
		t.Fatalf("command write = (%d, %v)", n, err)
	}
	if n, err := cmd.Read(buf); n != 6 || err != nil {
		t.Fatalf("command read after write = (%d, %v)", n, err)
	}
}

func TestReadBudgetConnRapidModel(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		limit := int64(rapid.IntRange(1, 48).Draw(rt, "limit"))
		total := rapid.IntRange(0, 96).Draw(rt, "total")
		data := make([]byte, total)
		for i := range data {
			data[i] = byte('a' + i%26)
		}
		conn := newReadBudgetConn(&budgetMemConn{r: *bytes.NewReader(data)}, limit)
		cmd := newBudgetResetConn(conn, conn)
		used := int64(0)
		over := false
		pos := 0
		steps := rapid.IntRange(1, 40).Draw(rt, "steps")
		for step := range steps {
			if rapid.IntRange(0, 3).Draw(rt, fmt.Sprintf("op_%d", step)) == 0 {
				n, err := cmd.Write([]byte("A1 NOOP\r\n"))
				if over {
					if n != 0 || !errors.Is(err, ErrResponseTooLarge) {
						rt.Fatalf("step %d write after over-budget = (%d, %v), want ErrResponseTooLarge", step, n, err)
					}
					continue
				}
				if n != 9 || err != nil {
					rt.Fatalf("step %d write = (%d, %v)", step, n, err)
				}
				used = 0
				continue
			}
			want := rapid.IntRange(1, 16).Draw(rt, fmt.Sprintf("want_%d", step))
			buf := make([]byte, want)
			if over {
				if n, err := conn.Read(buf); n != 0 || !errors.Is(err, ErrResponseTooLarge) {
					rt.Fatalf("step %d sticky over-budget read = (%d, %v), want ErrResponseTooLarge", step, n, err)
				}
				continue
			}
			avail := total - pos
			take := min(want, avail)
			if take == 0 {
				if n, err := conn.Read(buf); n != 0 || !errors.Is(err, io.EOF) {
					rt.Fatalf("step %d empty read = (%d, %v), want io.EOF", step, n, err)
				}
				continue
			}
			n, err := conn.Read(buf)
			pos += take
			used += int64(take)
			if used > limit {
				over = true
				if n != 0 || !errors.Is(err, ErrResponseTooLarge) {
					rt.Fatalf("step %d over budget read = (%d, %v), want ErrResponseTooLarge", step, n, err)
				}
				continue
			}
			if n != take || err != nil || !bytes.Equal(buf[:n], data[pos-take:pos]) {
				rt.Fatalf("step %d read = (%d, %v), want (%d, nil)", step, n, err, take)
			}
		}
	})
}

func TestReadBudgetDefaultCoversLegitimatePayloadsRapidModel(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		if defaultIMAPReadBudget != 128<<20 {
			rt.Fatalf("default budget = %d, want 128 MiB", defaultIMAPReadBudget)
		}
		body := int64(rapid.IntRange(0, MaxMessageBytes).Draw(rt, "body"))
		envelope := int64(rapid.IntRange(0, 16<<20).Draw(rt, "envelope"))
		attachment := int64(rapid.IntRange(0, MaxAttachmentBytes).Draw(rt, "attachment"))
		if body+envelope > defaultIMAPReadBudget {
			rt.Fatalf("body %d + envelope %d exceeds default budget %d", body, envelope, defaultIMAPReadBudget)
		}
		if body+attachment > defaultIMAPReadBudget {
			rt.Fatalf("body %d + attachment %d exceeds default budget %d", body, attachment, defaultIMAPReadBudget)
		}
	})
}

func TestWaitBoundedRapidModel(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		doneFirst := rapid.Bool().Draw(rt, "done_first")
		done := make(chan struct{})
		timeout := make(chan time.Time)
		if doneFirst {
			close(done)
		} else {
			close(timeout)
		}
		if got := waitBounded(done, timeout); got != doneFirst {
			rt.Fatalf("waitBounded(doneFirst=%v) = %v", doneFirst, got)
		}
	})
}

func TestDialIMAPInitialCapabilityBudgetErrorNotMasked(t *testing.T) {
	account := &MailAccount{
		ID: "dial-capability", Email: "me@example.com", Username: "me", Password: "pw",
		IMAPHost: "example.com", IMAPPort: 143, IMAPSecurity: "none",
	}
	var mu sync.Mutex
	var peers []net.Conn
	var wg sync.WaitGroup
	dial := func(context.Context, string) (net.Conn, error) {
		client, peer := net.Pipe()
		mu.Lock()
		peers = append(peers, peer)
		mu.Unlock()
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer peer.Close()
			fmt.Fprint(peer, "* OK ready\r\n")
			sc := bufio.NewScanner(peer)
			for sc.Scan() {
				fields := strings.Fields(sc.Text())
				if len(fields) < 2 {
					continue
				}
				if fields[1] == "CAPABILITY" {
					fmt.Fprintf(peer, "* CAPABILITY %s\r\n", strings.Repeat("Z", 2048))
				}
				if _, err := fmt.Fprintf(peer, "%s OK done\r\n", fields[0]); err != nil {
					return
				}
			}
		}()
		return client, nil
	}
	host := newReaderHost(t, account)
	host.dial = func(ctx context.Context, a *MailAccount) (*imapclient.Client, error) {
		return DialIMAP(ctx, a, dial, func() (string, error) { return "", nil }, nil, WithReadBudget(300))
	}
	t.Cleanup(func() {
		closeFixture(t, nil, func() {
			mu.Lock()
			for _, peer := range peers {
				peer.Close()
			}
			mu.Unlock()
		}, &wg, "fake IMAP server", 5*time.Second)
	})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		c, err := host.dial(ctx, account)
		if c != nil {
			_ = c.Close()
		}
		done <- err
	}()
	select {
	case err := <-done:
		var tooLarge *ResponseTooLargeError
		if !errors.As(err, &tooLarge) || !errors.Is(err, ErrResponseTooLarge) {
			t.Fatalf("DialIMAP err = %v, want ResponseTooLargeError", err)
		}
	case <-time.After(time.Second):
		t.Fatal("DialIMAP hung on initial CAPABILITY budget overrun")
	}
}

func TestIMAPListResponseBudget(t *testing.T) {
	account := &MailAccount{
		ID: "budget", Email: "me@example.com", Username: "me", Password: "pw",
		IMAPHost: "example.com", IMAPPort: 143, IMAPSecurity: "none",
	}
	const row = `* 1 FETCH (UID 1 ENVELOPE ("Mon, 02 Jan 2006 15:04:05 -0700" "Hi" (("A" NIL "a" "example.com")) NIL NIL (("B" NIL "b" "example.com")) NIL NIL NIL "<m1@example.com>") BODY[TEXT]<0> {2}` + "\r\nhi)\r\n"
	if len(row) >= 300 {
		t.Fatalf("normal row is %d bytes, want under the 300 byte test budget", len(row))
	}
	run := func(t *testing.T, budget int64, fetch func(peer net.Conn, fields []string)) (*ListResult, error, *readerHost) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		t.Cleanup(cancel)
		var peersMu sync.Mutex
		var peers []net.Conn
		var wg sync.WaitGroup
		dial := func(context.Context, string) (net.Conn, error) {
			client, peer := net.Pipe()
			peersMu.Lock()
			peers = append(peers, peer)
			peersMu.Unlock()
			wg.Add(1)
			go func() {
				defer wg.Done()
				defer peer.Close()
				fmt.Fprint(peer, "* OK [CAPABILITY IMAP4rev1] ready\r\n")
				sc := bufio.NewScanner(peer)
				for sc.Scan() {
					fields := strings.Fields(sc.Text())
					if len(fields) < 2 {
						continue
					}
					switch fields[1] {
					case "CAPABILITY":
						fmt.Fprint(peer, "* CAPABILITY IMAP4rev1\r\n")
					case "LOGIN":
					case "EXAMINE", "SELECT":
						fmt.Fprint(peer, "* 1 EXISTS\r\n* OK [UIDVALIDITY 7] ok\r\n")
					case "UID":
						switch fields[2] {
						case "SEARCH":
							fmt.Fprint(peer, "* SEARCH 1\r\n")
						case "FETCH":
							fetch(peer, fields)
						}
					}
					if _, err := fmt.Fprintf(peer, "%s OK done\r\n", fields[0]); err != nil {
						return
					}
				}
			}()
			return client, nil
		}
		host := newReaderHost(t, account)
		host.dial = func(ctx context.Context, a *MailAccount) (*imapclient.Client, error) {
			return DialIMAP(ctx, a, dial, func() (string, error) { return "", nil }, nil, WithReadBudget(budget))
		}
		s := NewIMAP(host, IMAPLimits{MaxAge: time.Hour, IdleTimeout: 10 * time.Minute, ProbeAfter: time.Minute, ProbeWait: time.Second})
		t.Cleanup(func() {
			closeFixture(t, host.cached.client, func() {
				peersMu.Lock()
				for _, peer := range peers {
					peer.Close()
				}
				peersMu.Unlock()
			}, &wg, "fake IMAP server", 5*time.Second)
		})
		res, err := s.ListMessages(ctx, ListOptions{AccountID: account.ID, Mailbox: "INBOX", Limit: 1})
		return res, err, host
	}

	t.Run("responses across several exchanges within per-exchange budget succeed", func(t *testing.T) {
		res, err, _ := run(t, 300, func(peer net.Conn, _ []string) {
			fmt.Fprint(peer, row)
		})
		if err != nil {
			t.Fatalf("ListMessages: %v", err)
		}
		if len(res.Messages) != 1 || res.Messages[0].UID != 1 {
			t.Fatalf("result = %+v, want one UID 1 row", res)
		}
	})

	t.Run("oversized quoted response aborts explicitly and discards connection", func(t *testing.T) {
		_, err, host := run(t, 300, func(peer net.Conn, _ []string) {
			fmt.Fprintf(peer, `* 1 FETCH (UID 1 ENVELOPE ("Mon, 02 Jan 2006 15:04:05 -0700" %q NIL NIL NIL NIL NIL NIL NIL NIL NIL) BODY[TEXT]<0> {2}`+"\r\nhi)\r\n", strings.Repeat("z", 2048))
		})
		var tooLarge *ResponseTooLargeError
		var unreachable *UnreachableError
		if !errors.As(err, &tooLarge) {
			t.Fatalf("ListMessages err = %v, want *ResponseTooLargeError", err)
		}
		if !errors.Is(err, ErrResponseTooLarge) {
			t.Fatalf("ListMessages err = %v, want ErrResponseTooLarge", err)
		}
		if errors.As(err, &unreachable) {
			t.Fatalf("ListMessages err = %v, must not be UnreachableError", err)
		}
		if host.cached.client != nil {
			t.Fatal("oversized response connection was not discarded")
		}
	})
}
