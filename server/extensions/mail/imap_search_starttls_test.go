package mail

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
)

func closeWithin(t *testing.T, timeout time.Duration, label string, fn func()) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		fn()
	}()
	select {
	case <-done:
	case <-time.After(timeout):
		t.Errorf("%s did not finish within %v", label, timeout)
	}
}

func closeClientBounded(t *testing.T, c *imapclient.Client, timeout time.Duration) {
	t.Helper()
	if c == nil {
		return
	}
	closeWithin(t, timeout, "client close", func() {
		_ = c.Close()
	})
}

func closeFixture(t *testing.T, c *imapclient.Client, closePeers func(), wg *sync.WaitGroup, label string, wait time.Duration) {
	t.Helper()
	closeWithin(t, 5*time.Second, label+" close", func() {
		if closePeers != nil {
			closePeers()
		}
		if c != nil {
			_ = c.Close()
		}
	})
	waitGroupBounded(t, wg, wait, label)
}

func TestIMAPListMissingUIDWithoutSearchReplyFailsClosed(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	srv := newFakeListServer(t, 0, func(n int32, _ string) (string, string) {
		if n == 1 {
			return "* SEARCH 1 2\r\n", ""
		}
		// Tagged OK with no SEARCH data must not look like an explicit empty result.
		return "", ""
	}, func(n int32, _ string) string {
		if n == 1 {
			return listRow(2)
		}
		return ""
	})
	res, err := srv.imap.ListMessages(ctx, ListOptions{AccountID: srv.account.ID, Mailbox: "INBOX", Limit: 2})
	var missing *MissingFetchUIDError
	if !errors.As(err, &missing) || missing.Missing != 1 {
		t.Fatalf("ListMessages = %+v, %v; want MissingFetchUIDError with 1 missing", res, err)
	}
	if res != nil {
		t.Fatalf("ListMessages returned partial page %+v with missing SEARCH reply", res)
	}
	if srv.dials.Load() != 1 || srv.searches.Load() != 2 {
		t.Fatalf("dials=%d searches=%d, want 1/2", srv.dials.Load(), srv.searches.Load())
	}
}

func TestReadBudgetConnOverrunLatchedAcrossWrites(t *testing.T) {
	conn := newReadBudgetConn(&budgetMemConn{r: *bytes.NewReader(bytes.Repeat([]byte("x"), 32))}, 10)
	buf := make([]byte, 11)
	if n, err := conn.Read(buf); n != 0 || !errors.Is(err, ErrResponseTooLarge) {
		t.Fatalf("over-budget read = (%d, %v), want ErrResponseTooLarge", n, err)
	}
	if n, err := conn.Write([]byte("A1 NOOP\r\n")); n != 0 || !errors.Is(err, ErrResponseTooLarge) {
		t.Fatalf("write after over-budget = (%d, %v), want ErrResponseTooLarge", n, err)
	}
	if n, err := conn.Read(make([]byte, 1)); n != 0 || !errors.Is(err, ErrResponseTooLarge) {
		t.Fatalf("read after write = (%d, %v), want latched ErrResponseTooLarge", n, err)
	}
}

func TestDialIMAPSTARTTLSCapabilityOverrunNotMasked(t *testing.T) {
	srvTLS, cliTLS := testTLSConfigs(t)
	account := &MailAccount{
		ID: "starttls-dial-caps", Email: "me@example.com", Username: "me", Password: "pw",
		IMAPHost: "example.test", IMAPPort: 143, IMAPSecurity: "starttls",
	}
	const budget = 8192
	huge := "* CAPABILITY " + strings.Repeat("Z", 16384) + "\r\n"
	var mu sync.Mutex
	var peers []net.Conn
	var wg sync.WaitGroup
	dial := func(ctx context.Context, _ string) (net.Conn, error) {
		client, peer := net.Pipe()
		mu.Lock()
		peers = append(peers, peer)
		mu.Unlock()
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer peer.Close()
			fmt.Fprint(peer, "* OK ready\r\n")
			br := bufio.NewReader(peer)
			line, err := br.ReadString('\n')
			if err != nil {
				return
			}
			tag, _, _ := strings.Cut(line, " ")
			fmt.Fprintf(peer, "%s OK Begin TLS\r\n", tag)
			tc := tls.Server(peer, srvTLS)
			if err := tc.HandshakeContext(ctx); err != nil {
				return
			}
			sc := bufio.NewScanner(tc)
			for sc.Scan() {
				fields := strings.Fields(sc.Text())
				if len(fields) < 2 {
					continue
				}
				switch fields[1] {
				case "CAPABILITY":
					fmt.Fprint(tc, huge)
				case "LOGIN":
				}
				if _, err := fmt.Fprintf(tc, "%s OK done\r\n", fields[0]); err != nil {
					return
				}
			}
		}()
		return client, nil
	}
	host := newReaderHost(t, account)
	host.dial = func(ctx context.Context, a *MailAccount) (*imapclient.Client, error) {
		return dialIMAP(ctx, a, dial, func() (string, error) { return "", nil }, nil, cliTLS, WithReadBudget(budget))
	}
	t.Cleanup(func() {
		closeFixture(t, nil, func() {
			mu.Lock()
			for _, peer := range peers {
				peer.Close()
			}
			mu.Unlock()
		}, &wg, "fake STARTTLS server", 5*time.Second)
	})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		c, err := host.dial(ctx, account)
		if c != nil {
			closeClientBounded(t, c, 2*time.Second)
		}
		done <- err
	}()
	select {
	case err := <-done:
		var tooLarge *ResponseTooLargeError
		var unreachable *UnreachableError
		if !errors.As(err, &tooLarge) || !errors.Is(err, ErrResponseTooLarge) {
			t.Fatalf("DialIMAP err = %v, want ResponseTooLargeError", err)
		}
		if errors.As(err, &unreachable) {
			t.Fatalf("DialIMAP err = %v, must not be UnreachableError", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("DialIMAP hung on post-STARTTLS capability budget overrun")
	}
}

func runSTARTTLSCapabilityProbe(t *testing.T, preCaps, postCaps string) ([]string, error) {
	t.Helper()
	srvTLS, cliTLS := testTLSConfigs(t)
	account := &MailAccount{
		ID: "starttls-caps", Email: "me@example.com", Username: "me", Password: "pw",
		IMAPHost: "example.test", IMAPPort: 143, IMAPSecurity: "starttls",
	}
	var mu sync.Mutex
	var peers []net.Conn
	var commands []string
	var wg sync.WaitGroup
	dial := func(ctx context.Context, _ string) (net.Conn, error) {
		client, peer := net.Pipe()
		mu.Lock()
		peers = append(peers, peer)
		mu.Unlock()
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer peer.Close()
			fmt.Fprintf(peer, "* OK [CAPABILITY %s] ready\r\n", preCaps)
			br := bufio.NewReader(peer)
			line, err := br.ReadString('\n')
			if err != nil {
				return
			}
			tag, _, _ := strings.Cut(line, " ")
			fmt.Fprintf(peer, "%s OK Begin TLS\r\n", tag)
			tc := tls.Server(peer, srvTLS)
			if err := tc.HandshakeContext(ctx); err != nil {
				return
			}
			sc := bufio.NewScanner(tc)
			for sc.Scan() {
				line := sc.Text()
				mu.Lock()
				commands = append(commands, line)
				mu.Unlock()
				fields := strings.Fields(line)
				if len(fields) < 2 {
					continue
				}
				switch fields[1] {
				case "CAPABILITY":
					fmt.Fprintf(tc, "* CAPABILITY %s\r\n", postCaps)
				case "ID":
					fmt.Fprint(tc, "* ID NIL\r\n")
				case "LOGIN":
				}
				if _, err := fmt.Fprintf(tc, "%s OK done\r\n", fields[0]); err != nil {
					return
				}
			}
		}()
		return client, nil
	}
	host := newReaderHost(t, account)
	host.dial = func(ctx context.Context, a *MailAccount) (*imapclient.Client, error) {
		return dialIMAP(ctx, a, dial, func() (string, error) { return "", nil }, nil, cliTLS, WithReadBudget(65536))
	}
	t.Cleanup(func() {
		closeFixture(t, nil, func() {
			mu.Lock()
			for _, peer := range peers {
				peer.Close()
			}
			mu.Unlock()
		}, &wg, "fake STARTTLS caps server", 5*time.Second)
	})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	c, err := host.dial(ctx, account)
	if err == nil {
		closeClientBounded(t, c, 2*time.Second)
	}
	mu.Lock()
	defer mu.Unlock()
	return append([]string(nil), commands...), err
}

func commandIndex(cmds []string, verb string) int {
	for i, line := range cmds {
		fields := strings.Fields(line)
		if len(fields) >= 2 && fields[1] == verb {
			return i
		}
	}
	return -1
}

func TestIMAPSTARTTLSRevalidatesCapabilitiesOverTLS(t *testing.T) {
	t.Run("pre-tls ID capability not trusted", func(t *testing.T) {
		cmds, err := runSTARTTLSCapabilityProbe(t, "IMAP4rev1 ID", "IMAP4rev1")
		if err != nil {
			t.Fatalf("DialIMAP: %v", err)
		}
		capIdx, loginIdx, idIdx := commandIndex(cmds, "CAPABILITY"), commandIndex(cmds, "LOGIN"), commandIndex(cmds, "ID")
		if capIdx < 0 || loginIdx < 0 || capIdx > loginIdx {
			t.Fatalf("commands = %v, want CAPABILITY over TLS before LOGIN", cmds)
		}
		if idIdx >= 0 {
			t.Fatalf("commands = %v, pre-TLS ID capability was trusted", cmds)
		}
	})
	t.Run("post-tls ID capability used after re-query", func(t *testing.T) {
		cmds, err := runSTARTTLSCapabilityProbe(t, "IMAP4rev1", "IMAP4rev1 ID")
		if err != nil {
			t.Fatalf("DialIMAP: %v", err)
		}
		capIdx, idIdx, loginIdx := commandIndex(cmds, "CAPABILITY"), commandIndex(cmds, "ID"), commandIndex(cmds, "LOGIN")
		if capIdx < 0 || idIdx < 0 || loginIdx < 0 || !(capIdx < idIdx && idIdx < loginIdx) {
			t.Fatalf("commands = %v, want CAPABILITY, ID, LOGIN over TLS in order", cmds)
		}
	})
}

type fakeSTARTTLSMoveServer struct {
	account *MailAccount
	host    *readerHost
	imap    *IMAP
	moves   *Moves
	dials   atomic.Int32

	mu       sync.Mutex
	peers    []net.Conn
	commands []string
	wg       sync.WaitGroup
}

func newFakeSTARTTLSMoveServer(t *testing.T, budget int64, beforeChunk func(int, *imapclient.Client), handle func(conn int32, peer net.Conn, line string, fields []string) string) *fakeSTARTTLSMoveServer {
	t.Helper()
	srvTLS, cliTLS := testTLSConfigs(t)
	account := &MailAccount{
		ID: "move-starttls", Email: "me@example.com", Username: "me", Password: "pw",
		IMAPHost: "example.test", IMAPPort: 143, IMAPSecurity: "starttls",
	}
	srv := &fakeSTARTTLSMoveServer{account: account}
	dial := func(ctx context.Context, _ string) (net.Conn, error) {
		client, peer := net.Pipe()
		conn := srv.dials.Add(1)
		srv.mu.Lock()
		srv.peers = append(srv.peers, peer)
		srv.mu.Unlock()
		srv.wg.Add(1)
		go func() {
			defer srv.wg.Done()
			defer peer.Close()
			fmt.Fprint(peer, "* OK ready\r\n")
			br := bufio.NewReader(peer)
			line, err := br.ReadString('\n')
			if err != nil {
				return
			}
			tag, _, _ := strings.Cut(line, " ")
			fmt.Fprintf(peer, "%s OK Begin TLS\r\n", tag)
			tc := tls.Server(peer, srvTLS)
			if err := tc.HandshakeContext(ctx); err != nil {
				return
			}
			sc := bufio.NewScanner(tc)
			for sc.Scan() {
				line := sc.Text()
				srv.mu.Lock()
				srv.commands = append(srv.commands, line)
				srv.mu.Unlock()
				fields := strings.Fields(line)
				if len(fields) < 2 {
					continue
				}
				status := "OK done"
				switch fields[1] {
				case "CAPABILITY":
					if out := handle(conn, tc, line, fields); out != "" {
						fmt.Fprint(tc, out)
					} else {
						fmt.Fprint(tc, "* CAPABILITY IMAP4rev1 UIDPLUS MOVE\r\n")
					}
				case "ID":
					if out := handle(conn, tc, line, fields); out != "" {
						fmt.Fprint(tc, out)
					} else {
						fmt.Fprint(tc, "* ID NIL\r\n")
					}
				case "LOGIN":
				case "LIST":
					if out := handle(conn, tc, line, fields); out != "" {
						fmt.Fprint(tc, out)
					} else {
						fmt.Fprint(tc, "* LIST (\\HasNoChildren) \"/\" \"INBOX\"\r\n* LIST (\\Archive) \"/\" \"Archive\"\r\n")
					}
				case "SELECT", "EXAMINE":
					fmt.Fprint(tc, "* 1 EXISTS\r\n* OK [UIDVALIDITY 7] ok\r\n")
				case "UID":
					if out := handle(conn, tc, line, fields); out != "" {
						fmt.Fprint(tc, out)
					}
				default:
					status = "BAD unexpected command"
				}
				if _, err := fmt.Fprintf(tc, "%s %s\r\n", fields[0], status); err != nil {
					return
				}
			}
		}()
		return client, nil
	}
	host := newReaderHost(t, account)
	host.dial = func(ctx context.Context, a *MailAccount) (*imapclient.Client, error) {
		return dialIMAP(ctx, a, dial, func() (string, error) { return "", nil }, nil, cliTLS, WithReadBudget(budget))
	}
	srv.host = host
	srv.imap = NewIMAP(host, IMAPLimits{MaxAge: time.Hour, IdleTimeout: 10 * time.Minute, ProbeAfter: time.Minute, ProbeWait: time.Second})
	srv.moves = srv.imap.Moves(func(key string, _ map[string]any) string { return key }, beforeChunk)
	t.Cleanup(func() {
		closeFixture(t, host.cached.client, func() {
			srv.mu.Lock()
			for _, peer := range srv.peers {
				peer.Close()
			}
			srv.mu.Unlock()
		}, &srv.wg, "fake STARTTLS move server", 5*time.Second)
	})
	return srv
}

func (s *fakeSTARTTLSMoveServer) commandLines() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.commands...)
}

func TestBatchMoveSTARTTLSCapabilityOverrunFirstPrecheck(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	const budget = 8192
	huge := "* CAPABILITY " + strings.Repeat("Z", 16384) + "\r\n"
	var mu sync.Mutex
	capsCalls := map[int32]int32{}
	nextCaps := func(conn int32) int32 {
		mu.Lock()
		defer mu.Unlock()
		capsCalls[conn]++
		return capsCalls[conn]
	}
	srv := newFakeSTARTTLSMoveServer(t, budget, nil, func(conn int32, _ net.Conn, line string, fields []string) string {
		if len(fields) >= 2 && fields[1] == "CAPABILITY" {
			nextCaps(conn)
			return huge
		}
		if len(fields) >= 3 && fields[1] == "UID" && fields[2] == "FETCH" {
			return "* 1 FETCH (UID 1)\r\n"
		}
		return ""
	})
	_, err := srv.moves.MoveMessages(ctx, srv.account.ID.String(), BatchMoveRequest{
		MoveRequest: MoveRequest{Mailbox: "INBOX", UIDValidity: 7, To: string(RoleArchive)},
		UIDs:        []uint32{1},
	})
	var tooLarge *ResponseTooLargeError
	var unreachable *UnreachableError
	if !errors.As(err, &tooLarge) || !errors.Is(err, ErrResponseTooLarge) {
		t.Fatalf("MoveMessages err = %v, want ResponseTooLargeError", err)
	}
	if errors.As(err, &unreachable) {
		t.Fatalf("MoveMessages err = %v, must not be UnreachableError", err)
	}
	if srv.dials.Load() != 1 {
		t.Fatalf("dials = %d, want 1", srv.dials.Load())
	}
	if srv.host.cached.client != nil {
		t.Fatal("capability budget-failed STARTTLS connection remained cached")
	}
	assertNoMoveWrites(t, srv.commandLines())
}

func TestBatchMoveSTARTTLSSecondChunkCapabilityOverrunKeepsReceipts(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	const budget = 8192
	huge := "* CAPABILITY " + strings.Repeat("Z", 16384) + "\r\n"
	var mu sync.Mutex
	capsCalls := map[int32]int32{}
	nextCaps := func(conn int32) int32 {
		mu.Lock()
		defer mu.Unlock()
		capsCalls[conn]++
		return capsCalls[conn]
	}
	var closed atomic.Bool
	srv := newFakeSTARTTLSMoveServer(t, budget, func(chunk int, c *imapclient.Client) {
		if chunk == 1 && closed.CompareAndSwap(false, true) {
			closeClientBounded(t, c, 2*time.Second)
		}
	}, func(conn int32, _ net.Conn, line string, fields []string) string {
		if len(fields) >= 2 && fields[1] == "CAPABILITY" {
			n := nextCaps(conn)
			if conn == 2 && n == 1 {
				return huge
			}
			return "* CAPABILITY IMAP4rev1 UIDPLUS MOVE\r\n"
		}
		if conn == 1 && len(fields) >= 3 && fields[1] == "UID" && fields[2] == "FETCH" {
			var out strings.Builder
			for uid := 1; uid <= 60; uid++ {
				fmt.Fprintf(&out, "* %d FETCH (UID %d)\r\n", uid, uid)
			}
			return out.String()
		}
		return ""
	})
	uids := make([]uint32, 60)
	for i := range uids {
		uids[i] = uint32(i + 1)
	}
	res, err := srv.moves.MoveMessages(ctx, srv.account.ID.String(), BatchMoveRequest{
		MoveRequest: MoveRequest{Mailbox: "INBOX", UIDValidity: 7, To: string(RoleArchive)},
		UIDs:        uids,
	})
	if err != nil {
		t.Fatalf("MoveMessages: %v", err)
	}
	if res.Moved != 50 || res.Skipped != 10 || len(res.Results) != 60 {
		t.Fatalf("result moved=%d skipped=%d len=%d, want 50/10/60", res.Moved, res.Skipped, len(res.Results))
	}
	for i := 0; i < 50; i++ {
		if res.Results[i].UID != uids[i] || res.Results[i].Status != BatchMoveMoved {
			t.Fatalf("result[%d] = %+v, want moved UID %d", i, res.Results[i], uids[i])
		}
	}
	for i := 50; i < 60; i++ {
		item := res.Results[i]
		if item.UID != uids[i] || item.Status != BatchMoveSkipped || item.Code != "mail_response_too_large" || item.Message != "mail-errors.response_too_large" {
			t.Fatalf("result[%d] = %+v, want skipped UID %d with mail_response_too_large", i, item, uids[i])
		}
	}
	if srv.dials.Load() != 2 {
		t.Fatalf("dials = %d, want 2", srv.dials.Load())
	}
	if srv.host.cached.client != nil {
		t.Fatal("capability budget-failed STARTTLS connection remained cached")
	}
}

func runSTARTTLSFrameCase(t *testing.T, greeting, response string) (error, bool) {
	t.Helper()
	_, cliTLS := testTLSConfigs(t)
	account := &MailAccount{
		ID: "starttls-frame", Email: "me@example.com", Username: "me", Password: "pw",
		IMAPHost: "example.test", IMAPPort: 143, IMAPSecurity: "starttls",
	}
	var mu sync.Mutex
	var peers []net.Conn
	var wg sync.WaitGroup
	var tlsStarted atomic.Bool
	dial := func(ctx context.Context, _ string) (net.Conn, error) {
		client, peer := net.Pipe()
		mu.Lock()
		peers = append(peers, peer)
		mu.Unlock()
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer peer.Close()
			fmt.Fprint(peer, greeting)
			if response != "" {
				br := bufio.NewReader(peer)
				line, err := br.ReadString('\n')
				if err != nil {
					return
				}
				tag, _, _ := strings.Cut(line, " ")
				fmt.Fprint(peer, strings.ReplaceAll(response, "{TAG}", tag))
				var b [1]byte
				if n, _ := peer.Read(b[:]); n > 0 {
					tlsStarted.Store(true)
				}
				return
			}
			_, _ = peer.Read(make([]byte, 1))
		}()
		return client, nil
	}
	host := newReaderHost(t, account)
	host.dial = func(ctx context.Context, a *MailAccount) (*imapclient.Client, error) {
		return dialIMAP(ctx, a, dial, func() (string, error) { return "", nil }, nil, cliTLS, WithReadBudget(8192))
	}
	t.Cleanup(func() {
		closeFixture(t, nil, func() {
			mu.Lock()
			for _, peer := range peers {
				peer.Close()
			}
			mu.Unlock()
		}, &wg, "fake STARTTLS frame server", 5*time.Second)
	})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		c, err := host.dial(ctx, account)
		if c != nil {
			closeClientBounded(t, c, 2*time.Second)
		}
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("DialIMAP succeeded on malformed STARTTLS frame")
		}
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
			t.Fatalf("DialIMAP err = %v, want framing error before deadline", err)
		}
		return err, tlsStarted.Load()
	case <-time.After(2 * time.Second):
		t.Fatal("DialIMAP hung on malformed STARTTLS frame")
		return nil, tlsStarted.Load()
	}
}

func TestIMAPSTARTTLSRejectsMalformedFrames(t *testing.T) {
	const greeting = "* OK [CAPABILITY IMAP4rev1] ready\r\n"
	tests := []struct {
		name     string
		greeting string
		response string
	}{
		{"buffered data after greeting", greeting + "* CAPABILITY IMAP4rev1\r\n", ""},
		{"greeting lone LF", "* OK ready\n", ""},
		{"greeting embedded CR", "* OK re\rady\r\n", ""},
		{"greeting leading space", " * OK ready\r\n", ""},
		{"response lone LF", greeting, "{TAG} OK Begin TLS\n"},
		{"response embedded CR", greeting, "{TAG} OK Be\rin TLS\r\n"},
		{"response NUL", greeting, "{TAG} OK Begin\x00TLS\r\n"},
		{"response DEL", greeting, "{TAG} OK Begin\x7fTLS\r\n"},
		{"response leading space", greeting, " {TAG} OK Begin TLS\r\n"},
		{"unexpected tag", greeting, "OTHER OK Begin TLS\r\n"},
		{"continuation frame", greeting, "+ ready\r\n"},
		{"garbage frame", greeting, "garbage\r\n"},
		{"unknown untagged", greeting, "* WEIRD data\r\n"},
		{"bad status", greeting, "{TAG} MAYBE Begin TLS\r\n"},
		{"double space after tag", greeting, "{TAG}  OK Begin TLS\r\n"},
		{"tab after tag", greeting, "{TAG}\tOK Begin TLS\r\n"},
		{"status token glued to text", greeting, "{TAG} OK[TEXT]\r\n"},
		{"status boundary bad", greeting, "{TAG} OKAY Begin TLS\r\n"},
		{"greeting double space", "*  OK ready\r\n", ""},
		{"trailing data after OK", greeting, "{TAG} OK Begin TLS\r\nEXTRA\r\n"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err, tlsStarted := runSTARTTLSFrameCase(t, tc.greeting, tc.response)
			if tlsStarted {
				t.Fatal("malformed STARTTLS frame still started TLS handshake")
			}
			if tc.name == "buffered data after greeting" && !strings.Contains(err.Error(), "buffered data") {
				t.Fatalf("err = %v, want buffered data error", err)
			}
		})
	}
}

func TestIMAPSTARTTLSRefusalPreservesCodeAndIsNotLoginRefused(t *testing.T) {
	for _, tc := range []struct {
		name     string
		response string
		wantType imap.StatusResponseType
		wantCode imap.ResponseCode
	}{
		{"unavailable", "{TAG} NO [UNAVAILABLE] try later\r\n", imap.StatusResponseTypeNo, imap.ResponseCodeUnavailable},
		{"alert bad", "{TAG} BAD [ALERT] upgrade refused\r\n", imap.StatusResponseTypeBad, imap.ResponseCodeAlert},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, cliTLS := testTLSConfigs(t)
			account := &MailAccount{
				ID: "starttls-refusal", Email: "me@example.com", Username: "me", Password: "pw",
				IMAPHost: "example.test", IMAPPort: 143, IMAPSecurity: "starttls",
			}
			var mu sync.Mutex
			var peers []net.Conn
			var wg sync.WaitGroup
			dial := func(ctx context.Context, _ string) (net.Conn, error) {
				client, peer := net.Pipe()
				mu.Lock()
				peers = append(peers, peer)
				mu.Unlock()
				wg.Add(1)
				go func() {
					defer wg.Done()
					defer peer.Close()
					fmt.Fprint(peer, "* OK ready\r\n")
					br := bufio.NewReader(peer)
					line, err := br.ReadString('\n')
					if err != nil {
						return
					}
					tag, _, _ := strings.Cut(line, " ")
					fmt.Fprint(peer, strings.ReplaceAll(tc.response, "{TAG}", tag))
					_, _ = peer.Read(make([]byte, 1))
				}()
				return client, nil
			}
			host := newReaderHost(t, account)
			host.dial = func(ctx context.Context, a *MailAccount) (*imapclient.Client, error) {
				return dialIMAP(ctx, a, dial, func() (string, error) { return "", nil }, nil, cliTLS, WithReadBudget(8192))
			}
			t.Cleanup(func() {
				closeFixture(t, nil, func() {
					mu.Lock()
					for _, peer := range peers {
						peer.Close()
					}
					mu.Unlock()
				}, &wg, "fake STARTTLS refusal server", 5*time.Second)
			})
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			done := make(chan error, 1)
			go func() {
				c, err := host.dial(ctx, account)
				if c != nil {
					closeClientBounded(t, c, 2*time.Second)
				}
				done <- err
			}()
			var err error
			select {
			case err = <-done:
			case <-time.After(2 * time.Second):
				t.Fatal("DialIMAP hung on STARTTLS refusal")
			}
			var ie *imap.Error
			if !errors.As(err, &ie) {
				t.Fatalf("DialIMAP err = %v, want *imap.Error", err)
			}
			if ie.Type != tc.wantType || ie.Code != tc.wantCode {
				t.Fatalf("imap.Error = type %q code %q, want %q %q", ie.Type, ie.Code, tc.wantType, tc.wantCode)
			}
			if LoginRefused(err) {
				t.Fatalf("LoginRefused(%v) = true, STARTTLS refusal is not a credential failure", err)
			}
			health := map[string]string{}
			if RecordLogin(health, account.ID.String(), err) || len(health) != 0 {
				t.Fatalf("RecordLogin marked account broken: %v", health)
			}
		})
	}
	if !LoginRefused(&imap.Error{Type: imap.StatusResponseTypeNo, Text: "bad credentials"}) {
		t.Fatal("direct login NO should still count as LoginRefused")
	}
}

func TestGetMessageRequiresFullBODYLiteral(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	const raw = "From: alice@example.com\r\nSubject: Body\r\n\r\nhello body"
	const header = "From: alice@example.com\r\nSubject: Body\r\n\r\n"
	invalid := []struct {
		name string
		row  string
	}{
		{"BODY[] NIL", "* 1 FETCH (UID 1 BODY[] NIL)\r\n"},
		{"partial BODY[]", "* 1 FETCH (UID 1 BODY[]<0> {5}\r\nhello)\r\n"},
		{"header only", fmt.Sprintf("* 1 FETCH (UID 1 BODY[HEADER] {%d}\r\n%s)\r\n", len(header), header)},
		{"text only", fmt.Sprintf("* 1 FETCH (UID 1 BODY[TEXT] {%d}\r\n%s)\r\n", len(raw), raw)},
		{"part only", fmt.Sprintf("* 1 FETCH (UID 1 BODY[1] {%d}\r\n%s)\r\n", len(raw), raw)},
	}
	for _, tc := range invalid {
		t.Run(tc.name+": retries until full BODY literal", func(t *testing.T) {
			var phase2Calls atomic.Int32
			s, account, _, _ := newEnvelopeTestServer(t,
				func(peer net.Conn, _ string) { fmt.Fprint(peer, envelopeRow(1, "Body", len(raw))) },
				func(peer net.Conn, _ string) {
					if phase2Calls.Add(1) == 1 {
						fmt.Fprint(peer, tc.row)
					} else {
						fmt.Fprint(peer, bodyRow(1, raw))
					}
				})
			msg, err := s.GetMessage(ctx, account.ID.String(), 1, "INBOX", 0)
			if err != nil {
				t.Fatalf("GetMessage: %v", err)
			}
			if msg.Text != "hello body" || phase2Calls.Load() != 2 {
				t.Fatalf("message text=%q phase2Calls=%d, want body after 2 fetches", msg.Text, phase2Calls.Load())
			}
		})
		t.Run(tc.name+": only invalid fails explicitly", func(t *testing.T) {
			var phase2Calls atomic.Int32
			s, account, _, _ := newEnvelopeTestServer(t,
				func(peer net.Conn, _ string) { fmt.Fprint(peer, envelopeRow(1, "Body", len(raw))) },
				func(peer net.Conn, _ string) {
					phase2Calls.Add(1)
					fmt.Fprint(peer, tc.row)
				})
			msg, err := s.GetMessage(ctx, account.ID.String(), 1, "INBOX", 0)
			if msg != nil || !errors.Is(err, ErrUnexpectedFetchResponse) {
				t.Fatalf("GetMessage = %+v, %v; want ErrUnexpectedFetchResponse", msg, err)
			}
			if phase2Calls.Load() != 2 {
				t.Fatalf("phase2Calls = %d, want 2 attempts", phase2Calls.Load())
			}
		})
	}
}

func TestMessageFromRequiresFullBodySection(t *testing.T) {
	acct := &MailAccount{ID: "acc_message_from", Email: "me@example.com"}
	const raw = "From: alice@example.com\r\nSubject: Full Body Only\r\n\r\nfull body text"
	nonFull := &imapclient.FetchMessageBuffer{
		UID: 7,
		BodySection: []imapclient.FetchBodySectionBuffer{
			{Section: &imap.FetchItemBodySection{Specifier: imap.PartSpecifierHeader, Peek: true}, Bytes: []byte(raw)},
			{Section: &imap.FetchItemBodySection{Specifier: imap.PartSpecifierText, Peek: true}, Bytes: []byte(raw)},
			{Section: &imap.FetchItemBodySection{Part: []int{1}, Partial: &imap.SectionPartial{Offset: 0, Size: 10}, Peek: true}, Bytes: []byte(raw)},
		},
	}
	msg := MessageFrom(acct, "INBOX", nonFull)
	if msg.Subject != "" || msg.Text != "" || msg.Snippet != "" {
		t.Fatalf("non-full sections leaked into message: subject=%q text=%q snippet=%q", msg.Subject, msg.Text, msg.Snippet)
	}
	full := &imapclient.FetchMessageBuffer{
		UID: 7,
		BodySection: []imapclient.FetchBodySectionBuffer{
			{Section: &imap.FetchItemBodySection{Specifier: imap.PartSpecifierText, Peek: true}, Bytes: []byte("Subject: Wrong\r\n\r\nwrong")},
			{Section: &imap.FetchItemBodySection{Peek: true}, Bytes: []byte(raw)},
		},
	}
	msg = MessageFrom(acct, "INBOX", full)
	if msg.Subject != "Full Body Only" || msg.Text != "full body text" {
		t.Fatalf("full section message = subject %q text %q, want parsed full body", msg.Subject, msg.Text)
	}
}
