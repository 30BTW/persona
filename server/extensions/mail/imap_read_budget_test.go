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

	t.Run("write resets budget for next exchange", func(t *testing.T) {
		c := newReadBudgetConn(&budgetMemConn{r: *bytes.NewReader(bytes.Repeat([]byte("y"), 32))}, 10)
		buf := make([]byte, 10)
		if n, err := c.Read(buf); n != 10 || err != nil {
			t.Fatalf("first read = (%d, %v)", n, err)
		}
		if n, err := c.Write([]byte("A1 NOOP\r\n")); n != 9 || err != nil {
			t.Fatalf("write = (%d, %v)", n, err)
		}
		if n, err := c.Read(buf); n != 10 || err != nil {
			t.Fatalf("read after write = (%d, %v)", n, err)
		}
		if n, err := c.Read(buf[:1]); n != 0 || !errors.Is(err, ErrResponseTooLarge) {
			t.Fatalf("second over-budget read = (%d, %v), want ErrResponseTooLarge", n, err)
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

func TestReadBudgetConnRapidModel(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		limit := int64(rapid.IntRange(1, 48).Draw(rt, "limit"))
		total := rapid.IntRange(0, 96).Draw(rt, "total")
		data := make([]byte, total)
		for i := range data {
			data[i] = byte('a' + i%26)
		}
		conn := newReadBudgetConn(&budgetMemConn{r: *bytes.NewReader(data)}, limit)
		used := int64(0)
		over := false
		pos := 0
		steps := rapid.IntRange(1, 40).Draw(rt, "steps")
		for step := range steps {
			if rapid.IntRange(0, 3).Draw(rt, fmt.Sprintf("op_%d", step)) == 0 {
				if n, err := conn.Write([]byte("A1 NOOP\r\n")); n != 9 || err != nil {
					rt.Fatalf("step %d write = (%d, %v)", step, n, err)
				}
				used = 0
				over = false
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
		done := make(chan struct{})
		var once sync.Once
		var wg sync.WaitGroup
		dial := func(context.Context, string) (net.Conn, error) {
			client, peer := net.Pipe()
			wg.Add(1)
			go func() {
				defer wg.Done()
				defer once.Do(func() { close(done) })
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
			if host.cached.client != nil {
				host.cached.client.Close()
			}
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Errorf("fake IMAP server did not exit")
			}
			wg.Wait()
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
