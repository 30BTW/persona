package mail

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2/imapclient"
)

func writeRepeat(w io.Writer, ch byte, n int64) error {
	if n <= 0 {
		return nil
	}
	chunk := make([]byte, 32<<10)
	for i := range chunk {
		chunk[i] = ch
	}
	for n > 0 {
		take := int64(len(chunk))
		if take > n {
			take = n
		}
		if _, err := w.Write(chunk[:take]); err != nil {
			return err
		}
		n -= take
	}
	return nil
}

func writeBase64Zeros(w io.Writer, encodedLen int64) error {
	if err := writeRepeat(w, 'A', encodedLen-4); err != nil {
		return err
	}
	_, err := io.WriteString(w, "AA==")
	return err
}

func TestDefaultIMAPReadBudgetCoversNearLimitEnvelope(t *testing.T) {
	if defaultIMAPReadBudget != 128<<20 {
		t.Fatalf("defaultIMAPReadBudget = %d, want 128 MiB", defaultIMAPReadBudget)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	account := &MailAccount{
		ID: "large-envelope", Email: "me@example.com", Username: "me", Password: "pw",
		IMAPHost: "example.com", IMAPPort: 143, IMAPSecurity: "none",
	}
	const subjectBytes = 16 << 20
	const rawSize = MaxMessageBytes - 4096
	const rawHeader = "From: alice@example.com\r\nTo: me@example.com\r\nSubject: NearLimit\r\nDate: Mon, 02 Jan 2006 15:04:05 -0700\r\n\r\n"
	if int64(len(rawHeader)) >= rawSize {
		t.Fatal("raw header exceeds test message size")
	}

	var mu sync.Mutex
	var peers []net.Conn
	var commands []string
	var wg sync.WaitGroup
	var dials atomic.Int32
	dial := func(context.Context, string) (net.Conn, error) {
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
			sc := bufio.NewScanner(peer)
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
					fmt.Fprint(peer, "* CAPABILITY IMAP4rev1\r\n")
				case "LOGIN":
				case "EXAMINE", "SELECT":
					fmt.Fprint(peer, "* 1 EXISTS\r\n* OK [UIDVALIDITY 7] ok\r\n")
				case "UID":
					hasBody := strings.Contains(line, "BODY.PEEK")
					wantsEnvelope := strings.Contains(line, "ENVELOPE")
					if !hasBody {
						if wantsEnvelope {
							if _, err := fmt.Fprintf(peer, "* 1 FETCH (UID 1 RFC822.SIZE %d ENVELOPE (\"Mon, 02 Jan 2006 15:04:05 -0700\" {%d}\r\n", rawSize, subjectBytes); err != nil {
								return
							}
							if err := writeRepeat(peer, 's', subjectBytes); err != nil {
								return
							}
							if _, err := io.WriteString(peer, ` (("A" NIL "a" "example.com")) NIL NIL (("B" NIL "b" "example.com")) NIL NIL NIL "<m1@example.com>"))`+"\r\n"); err != nil {
								return
							}
						} else if _, err := fmt.Fprintf(peer, "* 1 FETCH (UID 1 RFC822.SIZE %d)\r\n", rawSize); err != nil {
							return
						}
					} else {
						if wantsEnvelope {
							if _, err := fmt.Fprintf(peer, "* 1 FETCH (UID 1 ENVELOPE (\"Mon, 02 Jan 2006 15:04:05 -0700\" {%d}\r\n", subjectBytes); err != nil {
								return
							}
							if err := writeRepeat(peer, 's', subjectBytes); err != nil {
								return
							}
							if _, err := io.WriteString(peer, ` (("A" NIL "a" "example.com")) NIL NIL (("B" NIL "b" "example.com")) NIL NIL NIL "<m1@example.com>") FLAGS () BODY[] {`+fmt.Sprint(rawSize)+"}\r\n"); err != nil {
								return
							}
						} else if _, err := fmt.Fprintf(peer, "* 1 FETCH (UID 1 FLAGS () BODY[] {%d}\r\n", rawSize); err != nil {
							return
						}
						if _, err := io.WriteString(peer, rawHeader); err != nil {
							return
						}
						if err := writeRepeat(peer, 'a', rawSize-int64(len(rawHeader))); err != nil {
							return
						}
						if _, err := io.WriteString(peer, ")\r\n"); err != nil {
							return
						}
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
		return DialIMAP(ctx, a, dial, func() (string, error) { return "", nil }, nil)
	}
	s := NewIMAP(host, IMAPLimits{MaxAge: time.Hour, IdleTimeout: 10 * time.Minute, ProbeAfter: time.Minute, ProbeWait: time.Second})
	t.Cleanup(func() {
		closeFixture(t, host.cached.client, func() {
			mu.Lock()
			for _, peer := range peers {
				peer.Close()
			}
			mu.Unlock()
		}, &wg, "fake IMAP server", 10*time.Second)
	})

	msg, err := s.GetMessage(ctx, account.ID.String(), 1, "INBOX", 0)
	if err != nil {
		t.Fatalf("GetMessage near-limit envelope: %v", err)
	}
	if msg.UID != 1 || len(msg.Subject) != subjectBytes || msg.Text == "" {
		t.Fatalf("GetMessage result UID=%d subjectLen=%d textLen=%d", msg.UID, len(msg.Subject), len(msg.Text))
	}
	if dials.Load() != 1 {
		t.Fatalf("dials = %d, want 1", dials.Load())
	}
	mu.Lock()
	cmdCopy := append([]string(nil), commands...)
	mu.Unlock()
	var fetches []string
	for _, line := range cmdCopy {
		fields := strings.Fields(line)
		if len(fields) >= 3 && fields[1] == "UID" && fields[2] == "FETCH" {
			fetches = append(fetches, line)
		}
	}
	if len(fetches) != 2 {
		t.Fatalf("fetches = %v, want phase 1 and phase 2", fetches)
	}
	if !strings.Contains(fetches[0], "ENVELOPE") || strings.Contains(fetches[0], "BODY.PEEK") {
		t.Fatalf("phase 1 fetch = %q, want metadata with ENVELOPE and no BODY.PEEK", fetches[0])
	}
	if !strings.Contains(fetches[1], "BODY.PEEK") || strings.Contains(fetches[1], "ENVELOPE") {
		t.Fatalf("phase 2 fetch = %q, want BODY.PEEK without ENVELOPE", fetches[1])
	}
}

func TestDefaultIMAPReadBudgetStreamingBoundaryEvictsConnection(t *testing.T) {
	const rawLen = defaultIMAPReadBudget + 4096
	const rawPrefix = "Content-Type: multipart/mixed; boundary=b\r\n\r\n--b\r\nContent-Type: application/octet-stream\r\nContent-Disposition: attachment; filename=a.bin\r\nContent-Transfer-Encoding: base64\r\n\r\n"
	const rawSuffix = "\r\n--b--\r\n"
	fillerLen := int64(rawLen - len(rawPrefix) - len(rawSuffix))
	attachmentID := "1-" + strings.Repeat("0", 64)

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	account := &MailAccount{
		ID: "default-boundary", Email: "me@example.com", Username: "me", Password: "pw",
		IMAPHost: "example.com", IMAPPort: 143, IMAPSecurity: "none",
	}
	var mu sync.Mutex
	var peers []net.Conn
	var wg sync.WaitGroup
	var dials atomic.Int32
	var bytesWritten atomic.Int64
	dial := func(context.Context, string) (net.Conn, error) {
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
					if len(fields) >= 3 && fields[2] == "FETCH" {
						if _, err := fmt.Fprintf(peer, "* 1 FETCH (UID 1 BODY[] {%d}\r\n", rawLen); err != nil {
							return
						}
						if _, err := io.WriteString(peer, rawPrefix); err != nil {
							return
						}
						chunk := make([]byte, 64<<10)
						for i := range chunk {
							chunk[i] = 'A'
						}
						for rem := fillerLen; rem > 0; {
							n := int64(len(chunk))
							if n > rem {
								n = rem
							}
							w, err := peer.Write(chunk[:n])
							bytesWritten.Add(int64(w))
							if err != nil {
								return
							}
							rem -= int64(w)
						}
						if _, err := io.WriteString(peer, rawSuffix+")\r\n"); err != nil {
							return
						}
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
		return DialIMAP(ctx, a, dial, func() (string, error) { return "", nil }, nil)
	}
	s := NewIMAP(host, IMAPLimits{MaxAge: time.Hour, IdleTimeout: 10 * time.Minute, ProbeAfter: time.Minute, ProbeWait: time.Second})
	t.Cleanup(func() {
		closeFixture(t, host.cached.client, func() {
			mu.Lock()
			for _, peer := range peers {
				peer.Close()
			}
			mu.Unlock()
		}, &wg, "fake IMAP server", 10*time.Second)
	})

	_, err := s.ReadAttachmentWithValidity(ctx, account.ID.String(), 1, "INBOX", 0, attachmentID, MaxAttachmentBytes, func(Attachment, io.ReadSeeker) error {
		return nil
	})
	var tooLarge *ResponseTooLargeError
	var unreachable *UnreachableError
	if !errors.As(err, &tooLarge) || !errors.Is(err, ErrResponseTooLarge) {
		t.Fatalf("ReadAttachment err = %v, want ResponseTooLargeError at default budget", err)
	}
	if errors.As(err, &unreachable) {
		t.Fatalf("ReadAttachment err = %v, must not be UnreachableError", err)
	}
	if dials.Load() != 1 {
		t.Fatalf("dials = %d, want 1 (budget abort must not retry)", dials.Load())
	}
	if host.cached.client != nil {
		t.Fatal("over-budget default response connection remained cached")
	}
	if got := bytesWritten.Load(); got < defaultIMAPReadBudget-(1<<20) {
		t.Fatalf("server streamed %d bytes, want near default budget %d", got, defaultIMAPReadBudget)
	}
}

func TestSplitEnvelopeAndBodyFitsSmallBudgetWhenCombinedWouldExceed(t *testing.T) {
	const budget = 4096
	const envelopeBytes = 3000
	const bodyBytes = 3000
	raw := "From: alice@example.com\r\nSubject: Small Budget\r\n\r\n" + strings.Repeat("b", bodyBytes)
	if envelopeBytes+len(raw) <= budget {
		t.Fatalf("test sizes envelope %d + body %d must exceed budget %d", envelopeBytes, len(raw), budget)
	}
	envelopeFields := fmt.Sprintf("ENVELOPE (\"Mon, 02 Jan 2006 15:04:05 -0700\" {%d}\r\n%s ((\"A\" NIL \"a\" \"example.com\")) NIL NIL ((\"B\" NIL \"b\" \"example.com\")) NIL NIL NIL \"<m1@example.com>\")",
		envelopeBytes, strings.Repeat("e", envelopeBytes))
	envelope := func() string {
		return fmt.Sprintf("* 1 FETCH (UID 1 RFC822.SIZE %d %s)\r\n", len(raw), envelopeFields)
	}
	run := func(t *testing.T, stacked bool) (*MailMessage, error, *readerHost, *atomic.Int32) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		account := &MailAccount{
			ID: "small-budget-split", Email: "me@example.com", Username: "me", Password: "pw",
			IMAPHost: "example.com", IMAPPort: 143, IMAPSecurity: "none",
		}
		var mu sync.Mutex
		var peers []net.Conn
		var wg sync.WaitGroup
		var dials atomic.Int32
		dial := func(context.Context, string) (net.Conn, error) {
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
				sc := bufio.NewScanner(peer)
				for sc.Scan() {
					line := sc.Text()
					fields := strings.Fields(line)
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
						if len(fields) >= 3 && fields[2] == "FETCH" {
							if strings.Contains(line, "BODY.PEEK") {
								if stacked {
									fmt.Fprintf(peer, "* 1 FETCH (UID 1 %s FLAGS () BODY[] {%d}\r\n%s)\r\n", envelopeFields, len(raw), raw)
								} else {
									fmt.Fprintf(peer, "* 1 FETCH (UID 1 FLAGS () BODY[] {%d}\r\n%s)\r\n", len(raw), raw)
								}
							} else {
								fmt.Fprint(peer, envelope())
							}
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
				mu.Lock()
				for _, peer := range peers {
					peer.Close()
				}
				mu.Unlock()
			}, &wg, "fake IMAP server", 5*time.Second)
		})
		msg, err := s.GetMessage(ctx, account.ID.String(), 1, "INBOX", 0)
		return msg, err, host, &dials
	}

	t.Run("split envelope and body succeeds", func(t *testing.T) {
		msg, err, _, dials := run(t, false)
		if err != nil {
			t.Fatalf("GetMessage split phases: %v", err)
		}
		if len(msg.Subject) != envelopeBytes || len(msg.Text) != bodyBytes {
			t.Fatalf("subject len %d text len %d, want %d/%d", len(msg.Subject), len(msg.Text), envelopeBytes, bodyBytes)
		}
		if dials.Load() != 1 {
			t.Fatalf("dials = %d, want 1", dials.Load())
		}
	})

	t.Run("stacked envelope and body exceeds small budget", func(t *testing.T) {
		_, err, host, dials := run(t, true)
		var tooLarge *ResponseTooLargeError
		var unreachable *UnreachableError
		if !errors.As(err, &tooLarge) || !errors.Is(err, ErrResponseTooLarge) {
			t.Fatalf("GetMessage stacked phases err = %v, want ResponseTooLargeError", err)
		}
		if errors.As(err, &unreachable) {
			t.Fatalf("GetMessage stacked phases err = %v, must not be UnreachableError", err)
		}
		if host.cached.client != nil {
			t.Fatal("over-budget stacked connection remained cached")
		}
		if dials.Load() != 1 {
			t.Fatalf("dials = %d, want 1", dials.Load())
		}
	})
}

func TestDefaultIMAPReadBudgetAllowsMultiAttachmentStreaming(t *testing.T) {
	if defaultIMAPReadBudget != 128<<20 {
		t.Fatalf("defaultIMAPReadBudget = %d, want 128 MiB", defaultIMAPReadBudget)
	}
	const attachmentBytes = MaxAttachmentBytes
	const encodedLen = ((attachmentBytes + 2) / 3) * 4
	const prefix = "Content-Type: multipart/mixed; boundary=b\r\n\r\n--b\r\nContent-Type: application/octet-stream\r\nContent-Disposition: attachment; filename=first.bin\r\nContent-Transfer-Encoding: base64\r\n\r\n"
	const middle = "\r\n--b\r\nContent-Type: application/octet-stream\r\nContent-Disposition: attachment; filename=second.bin\r\nContent-Transfer-Encoding: base64\r\n\r\n"
	const suffix = "\r\n--b--\r\n"
	const rawLen = int64(len(prefix)) + encodedLen + int64(len(middle)) + encodedLen + int64(len(suffix))
	if rawLen <= 64<<20 {
		t.Fatalf("test raw message is %d bytes, want above the old 64 MiB budget", rawLen)
	}

	hash := sha256.New()
	fmt.Fprintf(hash, "%d\x00%s\x00%s\x00", 1, "first.bin", "application/octet-stream")
	zeros := make([]byte, 32<<10)
	for rem := attachmentBytes; rem > 0; {
		n := min(len(zeros), rem)
		hash.Write(zeros[:n])
		rem -= n
	}
	attachmentID := "1-" + hex.EncodeToString(hash.Sum(nil))

	run := func(t *testing.T, budget int64) (Attachment, error, *readerHost, *atomic.Int32, *atomic.Bool) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		account := &MailAccount{
			ID: "multi-attachment", Email: "me@example.com", Username: "me", Password: "pw",
			IMAPHost: "example.com", IMAPPort: 143, IMAPSecurity: "none",
		}
		var mu sync.Mutex
		var peers []net.Conn
		var wg sync.WaitGroup
		var dials atomic.Int32
		dial := func(context.Context, string) (net.Conn, error) {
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
						if len(fields) >= 3 && fields[2] == "FETCH" {
							if _, err := fmt.Fprintf(peer, "* 1 FETCH (UID 1 BODY[] {%d}\r\n", rawLen); err != nil {
								return
							}
							if _, err := io.WriteString(peer, prefix); err != nil {
								return
							}
							if err := writeBase64Zeros(peer, encodedLen); err != nil {
								return
							}
							if _, err := io.WriteString(peer, middle); err != nil {
								return
							}
							if err := writeBase64Zeros(peer, encodedLen); err != nil {
								return
							}
							if _, err := io.WriteString(peer, suffix+")\r\n"); err != nil {
								return
							}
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
				mu.Lock()
				for _, peer := range peers {
					peer.Close()
				}
				mu.Unlock()
			}, &wg, "fake IMAP server", 10*time.Second)
		})
		var got Attachment
		var callbackCalled atomic.Bool
		err := func() error {
			var rerr error
			got, rerr = s.ReadAttachmentWithValidity(ctx, account.ID.String(), 1, "INBOX", 0, attachmentID, MaxAttachmentBytes, func(meta Attachment, r io.ReadSeeker) error {
				callbackCalled.Store(true)
				n, err := io.Copy(io.Discard, r)
				if err != nil {
					return err
				}
				if n != attachmentBytes {
					return fmt.Errorf("attachment streamed %d bytes, want %d", n, attachmentBytes)
				}
				return nil
			})
			return rerr
		}()
		return got, err, host, &dials, &callbackCalled
	}

	t.Run("default budget streams 25 MiB attachment from over-64 MiB message", func(t *testing.T) {
		got, err, _, dials, _ := run(t, 0)
		if err != nil {
			t.Fatalf("ReadAttachment default budget: %v", err)
		}
		if got.Filename != "first.bin" || got.Size != attachmentBytes {
			t.Fatalf("attachment = %+v, want first.bin size %d", got, attachmentBytes)
		}
		if dials.Load() != 1 {
			t.Fatalf("dials = %d, want 1", dials.Load())
		}
	})

	t.Run("true over-limit response aborts and discards connection", func(t *testing.T) {
		_, err, host, dials, callbackCalled := run(t, 32<<20)
		var tooLarge *ResponseTooLargeError
		var unreachable *UnreachableError
		if !errors.As(err, &tooLarge) || !errors.Is(err, ErrResponseTooLarge) {
			t.Fatalf("ReadAttachment err = %v, want ResponseTooLargeError", err)
		}
		if errors.As(err, &unreachable) {
			t.Fatalf("ReadAttachment err = %v, must not be UnreachableError", err)
		}
		if host.cached.client != nil {
			t.Fatal("over-budget attachment connection remained cached")
		}
		if dials.Load() != 1 {
			t.Fatalf("dials = %d, want 1", dials.Load())
		}
		if callbackCalled.Load() {
			t.Fatal("over-budget attachment was delivered before full read")
		}
	})

	t.Run("trailing content budget overrun keeps original error and does not retry", func(t *testing.T) {
		_, err, host, dials, callbackCalled := run(t, 40<<20)
		var tooLarge *ResponseTooLargeError
		var unreachable *UnreachableError
		if !errors.As(err, &tooLarge) || !errors.Is(err, ErrResponseTooLarge) {
			t.Fatalf("ReadAttachment tail err = %v, want ResponseTooLargeError", err)
		}
		if errors.As(err, &unreachable) {
			t.Fatalf("ReadAttachment tail err = %v, must not be UnreachableError", err)
		}
		if host.cached.client != nil {
			t.Fatal("tail over-budget attachment connection remained cached")
		}
		if dials.Load() != 1 {
			t.Fatalf("dials = %d, want 1 (must not reconnect and re-download)", dials.Load())
		}
		if callbackCalled.Load() {
			t.Fatal("attachment delivered before trailing content was fully read")
		}
	})
}
