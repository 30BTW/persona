package mail

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"fmt"
	"math/big"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2/imapclient"
	"pgregory.net/rapid"
)

func testTLSConfigs(t *testing.T) (*tls.Config, *tls.Config) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "example.test"},
		DNSNames:     []string{"example.test"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("CreateCertificate: %v", err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatalf("ParseCertificate: %v", err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(cert)
	srv := &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}}
	cli := &tls.Config{MinVersion: tls.VersionTLS12, ServerName: "example.test", RootCAs: roots}
	return srv, cli
}

func TestReadBudgetTLSPlaintextAccountingRapidModel(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		limit := int64(rapid.IntRange(1, 128).Draw(rt, "limit"))
		total := rapid.IntRange(0, 256).Draw(rt, "total")
		data := make([]byte, total)
		for i := range data {
			data[i] = byte('a' + i%26)
		}
		conn := newReadBudgetConn(&budgetMemConn{r: *bytes.NewReader(data)}, limit)
		pos := 0
		for pos < total {
			want := rapid.IntRange(1, 17).Draw(rt, fmt.Sprintf("want_%d", pos))
			buf := make([]byte, want)
			n, err := conn.Read(buf)
			take := min(want, total-pos)
			pos += take
			if int64(pos) > limit {
				if n != 0 || !errors.Is(err, ErrResponseTooLarge) {
					rt.Fatalf("pos=%d over limit=%d read = (%d, %v), want ErrResponseTooLarge", pos, limit, n, err)
				}
				return
			}
			if n != take || err != nil || !bytes.Equal(buf[:n], data[pos-take:pos]) {
				rt.Fatalf("pos=%d read = (%d, %v), want (%d, nil)", pos, n, err, take)
			}
		}
	})
}

func TestIMAPImplicitTLSReadBudgetExcludesHandshakeAndEvictsOversized(t *testing.T) {
	srvTLS, cliTLS := testTLSConfigs(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	account := &MailAccount{
		ID: "tls-budget", Email: "me@example.com", Username: "me", Password: "pw",
		IMAPHost: "example.test", IMAPPort: 993, IMAPSecurity: "tls",
	}
	const budget = 300
	const row = `* 1 FETCH (UID 1 ENVELOPE ("Mon, 02 Jan 2006 15:04:05 -0700" "Hi" (("A" NIL "a" "example.com")) NIL NIL (("B" NIL "b" "example.com")) NIL NIL NIL "<m1@example.com>") BODY[TEXT]<0> {2}` + "\r\nhi)\r\n"
	var oversized atomic.Bool
	var handshakes atomic.Int32
	var dials atomic.Int32
	var mu sync.Mutex
	var peers []net.Conn
	var wg sync.WaitGroup
	dial := func(ctx context.Context, _ string) (net.Conn, error) {
		client, peer := net.Pipe()
		dials.Add(1)
		mu.Lock()
		peers = append(peers, peer)
		mu.Unlock()
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer peer.Close()
			tc := tls.Server(peer, srvTLS)
			if err := tc.HandshakeContext(ctx); err != nil {
				return
			}
			handshakes.Add(1)
			fmt.Fprint(tc, "* OK [CAPABILITY IMAP4rev1] ready\r\n")
			sc := bufio.NewScanner(tc)
			for sc.Scan() {
				fields := strings.Fields(sc.Text())
				if len(fields) < 2 {
					continue
				}
				switch fields[1] {
				case "CAPABILITY":
					fmt.Fprint(tc, "* CAPABILITY IMAP4rev1\r\n")
				case "LOGIN":
				case "EXAMINE", "SELECT":
					fmt.Fprint(tc, "* 1 EXISTS\r\n* OK [UIDVALIDITY 7] ok\r\n")
				case "UID":
					if len(fields) >= 3 {
						switch fields[2] {
						case "SEARCH":
							fmt.Fprint(tc, "* SEARCH 1\r\n")
						case "FETCH":
							if oversized.Load() {
								fmt.Fprintf(tc, `* 1 FETCH (UID 1 ENVELOPE ("Mon, 02 Jan 2006 15:04:05 -0700" %q NIL NIL NIL NIL NIL NIL NIL NIL NIL) BODY[TEXT]<0> {2}`+"\r\nhi)\r\n", strings.Repeat("z", 2048))
							} else {
								fmt.Fprint(tc, row)
							}
						}
					}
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
	s := NewIMAP(host, IMAPLimits{MaxAge: time.Hour, IdleTimeout: 10 * time.Minute, ProbeAfter: time.Minute, ProbeWait: time.Second})
	t.Cleanup(func() {
		closeWithin(t, 5*time.Second, "TLS client and peer close", func() {
			mu.Lock()
			for _, peer := range peers {
				peer.Close()
			}
			mu.Unlock()
			if host.cached.client != nil {
				_ = host.cached.client.Close()
			}
		})
		waitGroupBounded(t, &wg, 10*time.Second, "fake TLS IMAP server")
	})

	res, err := s.ListMessages(ctx, ListOptions{AccountID: account.ID, Mailbox: "INBOX", Limit: 1})
	if err != nil {
		t.Fatalf("ListMessages over implicit TLS: %v", err)
	}
	if len(res.Messages) != 1 || res.Messages[0].UID != 1 {
		t.Fatalf("messages = %+v, want UID 1", res.Messages)
	}
	if handshakes.Load() != 1 {
		t.Fatalf("handshakes = %d, want 1", handshakes.Load())
	}

	oversized.Store(true)
	_, err = s.ListMessages(ctx, ListOptions{AccountID: account.ID, Mailbox: "INBOX", Limit: 1})
	var tooLarge *ResponseTooLargeError
	var unreachable *UnreachableError
	if !errors.As(err, &tooLarge) || !errors.Is(err, ErrResponseTooLarge) {
		t.Fatalf("oversized TLS ListMessages err = %v, want ResponseTooLargeError", err)
	}
	if errors.As(err, &unreachable) {
		t.Fatalf("oversized TLS ListMessages err = %v, must not be UnreachableError", err)
	}
	if host.cached.client != nil {
		t.Fatal("oversized TLS response connection was not discarded")
	}
	if dials.Load() != 1 {
		t.Fatalf("dials = %d, want 1 (budget abort must not retry)", dials.Load())
	}
}

func TestIMAPSTARTTLSUpgradeReplyEOFDoesNotHang(t *testing.T) {
	_, cliTLS := testTLSConfigs(t)
	account := &MailAccount{
		ID: "starttls-eof", Email: "me@example.com", Username: "me", Password: "pw",
		IMAPHost: "example.test", IMAPPort: 143, IMAPSecurity: "starttls",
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
			fmt.Fprint(peer, "* OK [CAPABILITY IMAP4rev1] ready\r\n")
			br := bufio.NewReader(peer)
			line, err := br.ReadString('\n')
			if err != nil {
				return
			}
			tag, _, _ := strings.Cut(line, " ")
			fmt.Fprintf(peer, "%s OK Begin TLS\r", tag)
		}()
		return client, nil
	}
	host := newReaderHost(t, account)
	host.dial = func(ctx context.Context, a *MailAccount) (*imapclient.Client, error) {
		return dialIMAP(ctx, a, dial, func() (string, error) { return "", nil }, nil, cliTLS, WithReadBudget(4096))
	}
	t.Cleanup(func() {
		closeFixture(t, nil, func() {
			mu.Lock()
			for _, peer := range peers {
				peer.Close()
			}
			mu.Unlock()
		}, &wg, "fake STARTTLS EOF server", 5*time.Second)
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
			t.Fatal("DialIMAP succeeded on truncated STARTTLS upgrade reply")
		}
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
			t.Fatalf("DialIMAP err = %v, want protocol error before context deadline", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("DialIMAP hung on truncated STARTTLS upgrade reply")
	}
}

func TestIMAPSTARTTLSUpgradeReplyBudgetOverrunDoesNotHang(t *testing.T) {
	_, cliTLS := testTLSConfigs(t)
	const greeting = "* OK [CAPABILITY IMAP4rev1] ready\r\n"
	budget := int64(len(greeting))
	account := &MailAccount{
		ID: "starttls-overrun", Email: "me@example.com", Username: "me", Password: "pw",
		IMAPHost: "example.test", IMAPPort: 143, IMAPSecurity: "starttls",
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
			fmt.Fprint(peer, greeting)
			br := bufio.NewReader(peer)
			line, err := br.ReadString('\n')
			if err != nil {
				return
			}
			tag, _, _ := strings.Cut(line, " ")
			base := fmt.Sprintf("%s OK Begin TLS\r", tag)
			if int64(len(base)) > budget {
				return
			}
			first := base + strings.Repeat(" ", int(budget)-len(base))
			fmt.Fprint(peer, first)
			fmt.Fprint(peer, "\n")
			_, _ = peer.Read(make([]byte, 1))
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
		}, &wg, "fake STARTTLS overrun server", 5*time.Second)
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
	case <-time.After(3 * time.Second):
		t.Fatal("DialIMAP hung on oversized STARTTLS upgrade reply")
	}
}

func TestIMAPSTARTTLSReadBudgetEvictsOversized(t *testing.T) {
	srvTLS, cliTLS := testTLSConfigs(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	account := &MailAccount{
		ID: "starttls-budget", Email: "me@example.com", Username: "me", Password: "pw",
		IMAPHost: "example.test", IMAPPort: 143, IMAPSecurity: "starttls",
	}
	const budget = 8 << 10
	const row = `* 1 FETCH (UID 1 ENVELOPE ("Mon, 02 Jan 2006 15:04:05 -0700" "Hi" (("A" NIL "a" "example.com")) NIL NIL (("B" NIL "b" "example.com")) NIL NIL NIL "<m1@example.com>") BODY[TEXT]<0> {2}` + "\r\nhi)\r\n"
	var oversized atomic.Bool
	var handshakes atomic.Int32
	var dials atomic.Int32
	var mu sync.Mutex
	var peers []net.Conn
	var wg sync.WaitGroup
	dial := func(ctx context.Context, _ string) (net.Conn, error) {
		client, peer := net.Pipe()
		dials.Add(1)
		mu.Lock()
		peers = append(peers, peer)
		mu.Unlock()
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer peer.Close()
			fmt.Fprint(peer, "* OK [CAPABILITY IMAP4rev1] ready\r\n")
			br := bufio.NewReader(peer)
			for {
				line, err := br.ReadString('\n')
				if err != nil {
					return
				}
				fields := strings.Fields(strings.TrimRight(line, "\r\n"))
				if len(fields) < 2 {
					continue
				}
				if fields[1] == "CAPABILITY" {
					fmt.Fprint(peer, "* CAPABILITY IMAP4rev1\r\n")
					fmt.Fprintf(peer, "%s OK done\r\n", fields[0])
					continue
				}
				if fields[1] != "STARTTLS" {
					fmt.Fprintf(peer, "%s BAD unexpected\r\n", fields[0])
					return
				}
				fmt.Fprintf(peer, "%s OK Begin TLS\r\n", fields[0])
				break
			}
			tc := tls.Server(peer, srvTLS)
			if err := tc.HandshakeContext(ctx); err != nil {
				return
			}
			handshakes.Add(1)
			sc := bufio.NewScanner(tc)
			for sc.Scan() {
				fields := strings.Fields(sc.Text())
				if len(fields) < 2 {
					continue
				}
				switch fields[1] {
				case "CAPABILITY":
					fmt.Fprint(tc, "* CAPABILITY IMAP4rev1\r\n")
				case "LOGIN":
				case "EXAMINE", "SELECT":
					fmt.Fprint(tc, "* 1 EXISTS\r\n* OK [UIDVALIDITY 7] ok\r\n")
				case "UID":
					if len(fields) >= 3 {
						switch fields[2] {
						case "SEARCH":
							fmt.Fprint(tc, "* SEARCH 1\r\n")
						case "FETCH":
							if oversized.Load() {
								fmt.Fprintf(tc, `* 1 FETCH (UID 1 ENVELOPE ("Mon, 02 Jan 2006 15:04:05 -0700" %q NIL NIL NIL NIL NIL NIL NIL NIL NIL) BODY[TEXT]<0> {2}`+"\r\nhi)\r\n", strings.Repeat("z", 12<<10))
							} else {
								fmt.Fprint(tc, row)
							}
						}
					}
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
	s := NewIMAP(host, IMAPLimits{MaxAge: time.Hour, IdleTimeout: 10 * time.Minute, ProbeAfter: time.Minute, ProbeWait: time.Second})
	t.Cleanup(func() {
		closeWithin(t, 5*time.Second, "STARTTLS client and peer close", func() {
			mu.Lock()
			for _, peer := range peers {
				peer.Close()
			}
			mu.Unlock()
			if host.cached.client != nil {
				_ = host.cached.client.Close()
			}
		})
		waitGroupBounded(t, &wg, 10*time.Second, "fake STARTTLS IMAP server")
	})

	res, err := s.ListMessages(ctx, ListOptions{AccountID: account.ID, Mailbox: "INBOX", Limit: 1})
	if err != nil {
		t.Fatalf("ListMessages over STARTTLS: %v", err)
	}
	if len(res.Messages) != 1 || res.Messages[0].UID != 1 {
		t.Fatalf("messages = %+v, want UID 1", res.Messages)
	}
	if handshakes.Load() != 1 {
		t.Fatalf("handshakes = %d, want 1", handshakes.Load())
	}

	oversized.Store(true)
	_, err = s.ListMessages(ctx, ListOptions{AccountID: account.ID, Mailbox: "INBOX", Limit: 1})
	var tooLarge *ResponseTooLargeError
	var unreachable *UnreachableError
	if !errors.As(err, &tooLarge) || !errors.Is(err, ErrResponseTooLarge) {
		t.Fatalf("oversized STARTTLS ListMessages err = %v, want ResponseTooLargeError", err)
	}
	if errors.As(err, &unreachable) {
		t.Fatalf("oversized STARTTLS ListMessages err = %v, must not be UnreachableError", err)
	}
	if host.cached.client != nil {
		t.Fatal("oversized STARTTLS response connection was not discarded")
	}
	if dials.Load() != 1 {
		t.Fatalf("dials = %d, want 1 (budget abort must not retry)", dials.Load())
	}
}
