package mail

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
	"github.com/emersion/go-smtp"
)

func TestReadAttachmentBoundsAndAbort(t *testing.T) {
	const (
		smallRaw = "From: a@example.com\r\nTo: me@example.com\r\nSubject: Attach\r\nMIME-Version: 1.0\r\n" +
			"Content-Type: multipart/mixed; boundary=p\r\n\r\n" +
			"--p\r\nContent-Type: text/plain\r\n\r\nhi\r\n" +
			"--p\r\nContent-Type: application/pdf\r\nContent-Disposition: attachment; filename=test.pdf\r\nContent-Transfer-Encoding: base64\r\n\r\nYWJj\r\n" +
			"--p--\r\n"
		smallAttID = "1-3bd1aca0ade7ef3d43d756d7297b1c7e47490af7a19959ac72b4cd74b4689d4d"
	)

	t.Run("negative limit rejected before dialing or creating spool", func(t *testing.T) {
		dir := t.TempDir()
		t.Setenv("TMPDIR", dir)
		a := &MailAccount{ID: "neg-lim", Email: "me@example.com", Username: "me", Password: "pw", IMAPHost: "example.test", IMAPPort: 143, IMAPSecurity: "none"}
		var dials atomic.Int32
		host := newReaderHost(t, a)
		host.dial = func(context.Context, *MailAccount) (*imapclient.Client, error) {
			dials.Add(1)
			return nil, errors.New("should not dial")
		}
		s := NewIMAP(host, IMAPLimits{})
		if _, _, err := s.FetchAttachment(t.Context(), "neg-lim", 1, "INBOX", smallAttID, -1); err == nil || !strings.Contains(err.Error(), "invalid attachment limit") {
			t.Fatalf("FetchAttachment(-1) err = %v, want invalid attachment limit", err)
		}
		if dials.Load() != 0 {
			t.Fatalf("dials = %d, want 0", dials.Load())
		}
		if files, err := os.ReadDir(dir); err != nil || len(files) != 0 {
			t.Fatalf("spool dir has %d files (err=%v), want 0", len(files), err)
		}
	})

	t.Run("phase 1 oversized RFC822.SIZE rejects without BODY.PEEK and keeps conn reusable", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		a := &MailAccount{ID: "att-p1", Email: "me@example.com", Username: "me", Password: "pw", IMAPHost: "example.test", IMAPPort: 143, IMAPSecurity: "none"}
		const oversizedBytes = 60 << 20
		var dials, bodyFetchesUID1 atomic.Int32
		var wg sync.WaitGroup
		dial := func(context.Context, string) (net.Conn, error) {
			client, peer := net.Pipe()
			dials.Add(1)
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
						fmt.Fprint(peer, "* 2 EXISTS\r\n* OK [UIDVALIDITY 5] ok\r\n")
					case "UID":
						uid := fields[3]
						hasBody := strings.Contains(line, "BODY.PEEK")
						switch uid {
						case "1":
							if hasBody {
								bodyFetchesUID1.Add(1)
							}
							fmt.Fprintf(peer, "* 1 FETCH (UID 1 RFC822.SIZE %d)\r\n", oversizedBytes)
						case "2":
							if !hasBody {
								fmt.Fprintf(peer, "* 2 FETCH (UID 2 RFC822.SIZE %d)\r\n", len(smallRaw))
							} else {
								// Also verify unsolicited UID 99 before UID 2 is safely drained & ignored.
								const extra = "From: x@example.com\r\n\r\nunsolicited"
								fmt.Fprintf(peer, "* 99 FETCH (UID 99 BODY[] {%d}\r\n%s)\r\n", len(extra), extra)
								fmt.Fprintf(peer, "* 2 FETCH (UID 2 RFC822.SIZE %d BODY[] {%d}\r\n%s)\r\n", len(smallRaw), len(smallRaw), smallRaw)
							}
						}
					}
					fmt.Fprintf(peer, "%s OK done\r\n", fields[0])
				}
			}()
			return client, nil
		}
		host := newReaderHost(t, a)
		host.dial = func(ctx context.Context, a *MailAccount) (*imapclient.Client, error) {
			return DialIMAP(ctx, a, dial, func() (string, error) { return "", nil }, nil)
		}
		s := NewIMAP(host, IMAPLimits{MaxAge: time.Hour, IdleTimeout: 10 * time.Minute, ProbeAfter: time.Minute, ProbeWait: time.Second})
		t.Cleanup(func() {
			if host.cached.client != nil {
				host.cached.client.Close()
			}
			wg.Wait()
		})

		_, data, err := s.FetchAttachment(ctx, "att-p1", 1, "INBOX", smallAttID, MaxAttachmentBytes)
		var tooLarge *MessageTooLargeError
		if !errors.As(err, &tooLarge) || tooLarge.Size != oversizedBytes || tooLarge.Limit != MaxMessageBytes || tooLarge.HTTPStatus() != http.StatusRequestEntityTooLarge || data != nil {
			t.Fatalf("oversized FetchAttachment = %v (%#v) data=%d, want 413 MessageTooLargeError", err, tooLarge, len(data))
		}
		if bodyFetchesUID1.Load() != 0 {
			t.Fatalf("oversized UID 1 issued %d BODY.PEEK fetches, want 0", bodyFetchesUID1.Load())
		}
		// Follow-up valid attachment reuses the same connection cleanly.
		meta, data, err := s.FetchAttachment(ctx, "att-p1", 2, "INBOX", smallAttID, MaxAttachmentBytes)
		if err != nil || string(data) != "abc" || meta.Filename != "test.pdf" {
			t.Fatalf("follow-up FetchAttachment = %+v %q %v", meta, data, err)
		}
		if dials.Load() != 1 {
			t.Fatalf("dials = %d, want 1", dials.Load())
		}
	})

	t.Run("phase 2 lying size literal and binary section abort promptly without retry", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		dir := t.TempDir()
		t.Setenv("TMPDIR", dir)
		a := &MailAccount{ID: "att-p2", Email: "me@example.com", Username: "me", Password: "pw", IMAPHost: "example.test", IMAPPort: 143, IMAPSecurity: "none"}
		const giantLiteral = 52 << 20
		var dials atomic.Int32
		var bytesWritten atomic.Int64
		var wg sync.WaitGroup
		chunk := make([]byte, 32<<10)
		for i := range chunk {
			chunk[i] = 'Z'
		}
		dial := func(context.Context, string) (net.Conn, error) {
			client, peer := net.Pipe()
			n := dials.Add(1)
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
						fmt.Fprint(peer, "* 3 EXISTS\r\n* OK [UIDVALIDITY 6] ok\r\n")
					case "UID":
						uid := fields[3]
						hasBody := strings.Contains(line, "BODY.PEEK")
						switch uid {
						case "1":
							if !hasBody {
								fmt.Fprint(peer, "* 1 FETCH (UID 1 RFC822.SIZE 100)\r\n")
							} else {
								fmt.Fprintf(peer, "* 1 FETCH (UID 1 BODY[] {%d}\r\n", giantLiteral)
								rem := giantLiteral
								for rem > 0 {
									w, err := peer.Write(chunk[:min(len(chunk), rem)])
									bytesWritten.Add(int64(w))
									if err != nil {
										return
									}
									rem -= w
								}
								return
							}
						case "2":
							if !hasBody {
								fmt.Fprint(peer, "* 2 FETCH (UID 2 RFC822.SIZE 100)\r\n")
							} else {
								// Unexpected oversized BINARY[] section.
								fmt.Fprintf(peer, "* 2 FETCH (UID 2 BINARY[] {%d}\r\n", giantLiteral)
								_, _ = peer.Write(chunk)
								return
							}
						case "3":
							if !hasBody {
								fmt.Fprintf(peer, "* 3 FETCH (UID 3 RFC822.SIZE %d)\r\n", len(smallRaw))
							} else if n == 3 {
								// Mid-literal drop triggers clean retry on dial 4.
								fmt.Fprintf(peer, "* 3 FETCH (UID 3 BODY[] {%d}\r\n%s", len(smallRaw), smallRaw[:20])
								return
							} else {
								fmt.Fprintf(peer, "* 3 FETCH (UID 3 BODY[] {%d}\r\n%s)\r\n", len(smallRaw), smallRaw)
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
		host := newReaderHost(t, a)
		host.dial = func(ctx context.Context, a *MailAccount) (*imapclient.Client, error) {
			return DialIMAP(ctx, a, dial, func() (string, error) { return "", nil }, nil)
		}
		s := NewIMAP(host, IMAPLimits{MaxAge: time.Hour, IdleTimeout: 10 * time.Minute, ProbeAfter: time.Minute, ProbeWait: time.Second})
		t.Cleanup(func() {
			if host.cached.client != nil {
				host.cached.client.Close()
			}
			wg.Wait()
		})

		// 1) Lying size BODY[] aborts immediately without retry.
		if _, _, err := s.FetchAttachment(ctx, "att-p2", 1, "INBOX", smallAttID, MaxAttachmentBytes); !errors.Is(err, ErrMessageTooLarge) {
			t.Fatalf("lying size err = %v, want ErrMessageTooLarge", err)
		}
		if got := bytesWritten.Load(); got > 512<<10 {
			t.Fatalf("streamed %d bytes before aborting lying attachment literal, want <= 512 KiB", got)
		}
		if dials.Load() != 1 || host.cached.client != nil {
			t.Fatalf("after lying abort: dials=%d cached=%v", dials.Load(), host.cached.client != nil)
		}

		// 2) Unexpected oversized BINARY[] aborts immediately without retry.
		if _, _, err := s.FetchAttachment(ctx, "att-p2", 2, "INBOX", smallAttID, MaxAttachmentBytes); !errors.Is(err, ErrMessageTooLarge) {
			t.Fatalf("binary section overflow err = %v, want ErrMessageTooLarge", err)
		}
		if dials.Load() != 2 || host.cached.client != nil {
			t.Fatalf("after binary abort: dials=%d cached=%v", dials.Load(), host.cached.client != nil)
		}

		// 3) Mid-literal drop retries cleanly and succeeds on dial 4.
		_, data, err := s.FetchAttachment(ctx, "att-p2", 3, "INBOX", smallAttID, MaxAttachmentBytes)
		if err != nil || string(data) != "abc" {
			t.Fatalf("mid-literal drop recovery = %q %v, want abc nil", data, err)
		}
		if dials.Load() != 4 {
			t.Fatalf("dials = %d, want 4", dials.Load())
		}
		if files, err := os.ReadDir(dir); err != nil || len(files) != 0 {
			t.Fatalf("spool dir retained %d files (err=%v)", len(files), err)
		}
	})

	t.Run("phase 1 unexpected literal returns ErrUnexpectedFetchResponse", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		a := &MailAccount{ID: "att-probe", Email: "me@example.com", Username: "me", Password: "pw", IMAPHost: "example.test", IMAPPort: 143, IMAPSecurity: "none"}
		var dials atomic.Int32
		var wg sync.WaitGroup
		dial := func(context.Context, string) (net.Conn, error) {
			client, peer := net.Pipe()
			dials.Add(1)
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
						part := strings.Repeat("x", 8<<10)
						_, _ = fmt.Fprintf(peer, "* 1 FETCH (UID 1 RFC822.SIZE 100 BODY[] {%d}\r\n%s)\r\n", len(part), part)
						return
					}
					fmt.Fprintf(peer, "%s OK done\r\n", fields[0])
				}
			}()
			return client, nil
		}
		host := newReaderHost(t, a)
		host.dial = func(ctx context.Context, a *MailAccount) (*imapclient.Client, error) {
			return DialIMAP(ctx, a, dial, func() (string, error) { return "", nil }, nil)
		}
		s := NewIMAP(host, IMAPLimits{})
		t.Cleanup(func() {
			if host.cached.client != nil {
				host.cached.client.Close()
			}
			wg.Wait()
		})

		_, _, err := s.FetchAttachment(ctx, "att-probe", 1, "INBOX", smallAttID, MaxAttachmentBytes)
		if !errors.Is(err, ErrUnexpectedFetchResponse) || errors.Is(err, ErrMessageTooLarge) || dials.Load() != 1 {
			t.Fatalf("unexpected probe literal err=%v dials=%d, want ErrUnexpectedFetchResponse (1 dial)", err, dials.Load())
		}
	})
}

type literalReader struct {
	*strings.Reader
	size int64
}

func (l *literalReader) Size() int64 { return l.size }

func newTestLiteral(s string) imap.LiteralReader {
	return &literalReader{Reader: strings.NewReader(s), size: int64(len(s))}
}

type fakeFetchMessage struct {
	items []imapclient.FetchItemData
	idx   int
}

func (m *fakeFetchMessage) Next() imapclient.FetchItemData {
	if m.idx >= len(m.items) {
		return nil
	}
	item := m.items[m.idx]
	m.idx++
	return item
}

type fakeFetchStream struct {
	msgs    []*fakeFetchMessage
	idx     int
	aborted int
	closed  bool
}

func (s *fakeFetchStream) next() fetchMessage {
	if s.idx >= len(s.msgs) {
		return nil
	}
	msg := s.msgs[s.idx]
	s.idx++
	return msg
}

func (s *fakeFetchStream) close() error {
	s.closed = true
	return nil
}

func (s *fakeFetchStream) abort(fetchMessage, io.Reader, int64) {
	s.aborted++
}

func (s *fakeFetchStream) waitClosed() {}

func TestReadAttachmentUnsolicitedBodyBeforeUID(t *testing.T) {
	const (
		targetRaw = "From: a@example.com\r\nTo: me@example.com\r\nSubject: Target\r\nMIME-Version: 1.0\r\n" +
			"Content-Type: multipart/mixed; boundary=t\r\n\r\n" +
			"--t\r\nContent-Type: text/plain\r\n\r\nhi\r\n" +
			"--t\r\nContent-Type: application/pdf\r\nContent-Disposition: attachment; filename=test.pdf\r\nContent-Transfer-Encoding: base64\r\n\r\nYWJj\r\n" +
			"--t--\r\n"
		targetAttID = "1-3bd1aca0ade7ef3d43d756d7297b1c7e47490af7a19959ac72b4cd74b4689d4d"
		// Unsolicited message carries a longer attachment ("UNSOLICITED-PAYLOAD-1234567890", 30 bytes)
		// so failing to truncate/seek/restore cappedSpool.left leaves dirty bytes or truncates target.
		unsolicitedRaw = "From: other@example.com\r\nTo: me@example.com\r\nSubject: Unsolicited\r\nMIME-Version: 1.0\r\n" +
			"Content-Type: multipart/mixed; boundary=u\r\n\r\n" +
			"--u\r\nContent-Type: application/octet-stream\r\nContent-Disposition: attachment; filename=wrong.bin\r\nContent-Transfer-Encoding: base64\r\n\r\nVU5TT0xJQ0lURUQtUEFZTE9BRC0xMjM0NTY3ODkw\r\n" +
			"--u--\r\n"
	)

	newSpoolFile := func(t *testing.T) *os.File {
		t.Helper()
		f, err := os.CreateTemp(t.TempDir(), "spool-*")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = f.Close() })
		return f
	}

	readFileAll := func(t *testing.T, f *os.File) string {
		t.Helper()
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			t.Fatal(err)
		}
		b, err := io.ReadAll(f)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}

	t.Run("unsolicited BODY before UID resets spool and serves subsequent target UID", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			msgs []*fakeFetchMessage
		}{
			{
				name: "unsolicited BODY-before-UID then target UID-before-BODY",
				msgs: []*fakeFetchMessage{
					{items: []imapclient.FetchItemData{
						imapclient.FetchItemDataBodySection{Literal: newTestLiteral(unsolicitedRaw)},
						imapclient.FetchItemDataUID{UID: 99},
					}},
					{items: []imapclient.FetchItemData{
						imapclient.FetchItemDataUID{UID: 1},
						imapclient.FetchItemDataRFC822Size{Size: int64(len(targetRaw))},
						imapclient.FetchItemDataBodySection{Literal: newTestLiteral(targetRaw)},
					}},
				},
			},
			{
				name: "unsolicited BODY-before-UID then target BODY-before-UID",
				msgs: []*fakeFetchMessage{
					{items: []imapclient.FetchItemData{
						imapclient.FetchItemDataBodySection{Literal: newTestLiteral(unsolicitedRaw)},
						imapclient.FetchItemDataUID{UID: 98},
					}},
					{items: []imapclient.FetchItemData{
						imapclient.FetchItemDataBodySection{Literal: newTestLiteral(targetRaw)},
						imapclient.FetchItemDataUID{UID: 1},
					}},
				},
			},
			{
				name: "target UID followed by unsolicited BODY-before-UID preserves target",
				msgs: []*fakeFetchMessage{
					{items: []imapclient.FetchItemData{
						imapclient.FetchItemDataUID{UID: 1},
						imapclient.FetchItemDataBodySection{Literal: newTestLiteral(targetRaw)},
					}},
					{items: []imapclient.FetchItemData{
						imapclient.FetchItemDataBodySection{Literal: newTestLiteral(unsolicitedRaw)},
						imapclient.FetchItemDataUID{UID: 97},
					}},
				},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				f := newSpoolFile(t)
				// limit == 3 matches target size ("abc") while smaller than unsolicited's 30 bytes,
				// proving Truncate(0), Seek(0), and cappedSpool.left restoration all took effect.
				dst := newFileSpool(f, 3)
				stream := &fakeFetchStream{msgs: tc.msgs}
				meta, err := fetchPartFromStream(stream, 1, 1, MaxMessageBytes, dst)
				if err != nil {
					t.Fatalf("fetchPartFromStream err = %v, want nil", err)
				}
				if meta.ID != targetAttID || meta.Filename != "test.pdf" || meta.Size != 3 {
					t.Fatalf("meta = %+v, want id=%s filename=test.pdf size=3", meta, targetAttID)
				}
				if got := readFileAll(t, f); got != "abc" {
					t.Fatalf("spooled bytes = %q, want \"abc\"", got)
				}
				if !stream.closed || stream.aborted != 0 {
					t.Fatalf("stream closed=%v aborted=%d, want true 0", stream.closed, stream.aborted)
				}
			})
		}
	})

	t.Run("only unsolicited BODY before UID fails closed with errAttachmentNotFound and empties spool", func(t *testing.T) {
		f := newSpoolFile(t)
		dst := newFileSpool(f, 100)
		stream := &fakeFetchStream{
			msgs: []*fakeFetchMessage{
				{items: []imapclient.FetchItemData{
					imapclient.FetchItemDataBodySection{Literal: newTestLiteral(unsolicitedRaw)},
					imapclient.FetchItemDataUID{UID: 99},
				}},
			},
		}
		meta, err := fetchPartFromStream(stream, 1, 1, MaxMessageBytes, dst)
		if !errors.Is(err, errAttachmentNotFound) || meta.ID != "" {
			t.Fatalf("got meta=%+v err=%v, want errAttachmentNotFound", meta, err)
		}
		if got := readFileAll(t, f); got != "" {
			t.Fatalf("spool retained %q after unsolicited reset, want empty", got)
		}
	})

	t.Run("total stream byte budget remains enforced across unsolicited resets", func(t *testing.T) {
		f := newSpoolFile(t)
		dst := newFileSpool(f, 100)
		budget := int64(len(unsolicitedRaw) + len(targetRaw) - 10)
		stream := &fakeFetchStream{
			msgs: []*fakeFetchMessage{
				{items: []imapclient.FetchItemData{
					imapclient.FetchItemDataBodySection{Literal: newTestLiteral(unsolicitedRaw)},
					imapclient.FetchItemDataUID{UID: 99},
				}},
				{items: []imapclient.FetchItemData{
					imapclient.FetchItemDataUID{UID: 1},
					imapclient.FetchItemDataBodySection{Literal: newTestLiteral(targetRaw)},
				}},
			},
		}
		_, err := fetchPartFromStream(stream, 1, 1, budget, dst)
		var tooLarge *MessageTooLargeError
		if !errors.As(err, &tooLarge) || !errors.Is(err, ErrMessageTooLarge) || tooLarge.Limit != budget {
			t.Fatalf("exceeded combined budget err = %v, want MessageTooLargeError(limit=%d)", err, budget)
		}
		if stream.aborted != 1 {
			t.Fatalf("stream.aborted = %d, want 1", stream.aborted)
		}
	})

	t.Run("spool reset failure fails closed and aborts stream", func(t *testing.T) {
		resetErr := errors.New("spool truncate failed")
		dst := &cappedSpool{
			file:    io.Discard,
			left:    100,
			limit:   100,
			resetFn: func() error { return resetErr },
		}
		stream := &fakeFetchStream{
			msgs: []*fakeFetchMessage{
				{items: []imapclient.FetchItemData{
					imapclient.FetchItemDataBodySection{Literal: newTestLiteral(unsolicitedRaw)},
					imapclient.FetchItemDataUID{UID: 99},
				}},
				{items: []imapclient.FetchItemData{
					imapclient.FetchItemDataUID{UID: 1},
					imapclient.FetchItemDataBodySection{Literal: newTestLiteral(targetRaw)},
				}},
			},
		}
		meta, err := fetchPartFromStream(stream, 1, 1, MaxMessageBytes, dst)
		if !errors.Is(err, resetErr) || meta.ID != "" {
			t.Fatalf("got meta=%+v err=%v, want %v", meta, err, resetErr)
		}
		if stream.aborted != 1 || stream.closed {
			t.Fatalf("stream aborted=%d closed=%v, want 1 false", stream.aborted, stream.closed)
		}
	})

	t.Run("live IMAP trailing UID mismatch resets spool and keeps connection reusable", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		a := &MailAccount{ID: "att-live-uid", Email: "me@example.com", Username: "me", Password: "pw", IMAPHost: "example.test", IMAPPort: 143, IMAPSecurity: "none"}
		var dials atomic.Int32
		var wg sync.WaitGroup
		dial := func(context.Context, string) (net.Conn, error) {
			client, peer := net.Pipe()
			dials.Add(1)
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
						fmt.Fprint(peer, "* 2 EXISTS\r\n* OK [UIDVALIDITY 10] ok\r\n")
					case "UID":
						uid := fields[3]
						if !strings.Contains(line, "BODY.PEEK") {
							fmt.Fprintf(peer, "* %s FETCH (UID %s RFC822.SIZE %d)\r\n", uid, uid, len(targetRaw))
						} else if uid == "1" {
							// Trailing UID 99 contradicts leading UID 1 after BODY[] was spooled.
							fmt.Fprintf(peer, "* 1 FETCH (UID 1 BODY[] {%d}\r\n%s UID 99)\r\n", len(unsolicitedRaw), unsolicitedRaw)
						} else {
							fmt.Fprintf(peer, "* 2 FETCH (UID 2 RFC822.SIZE %d BODY[] {%d}\r\n%s)\r\n", len(targetRaw), len(targetRaw), targetRaw)
						}
					}
					if _, err := fmt.Fprintf(peer, "%s OK done\r\n", fields[0]); err != nil {
						return
					}
				}
			}()
			return client, nil
		}
		host := newReaderHost(t, a)
		host.dial = func(ctx context.Context, a *MailAccount) (*imapclient.Client, error) {
			return DialIMAP(ctx, a, dial, func() (string, error) { return "", nil }, nil)
		}
		s := NewIMAP(host, IMAPLimits{MaxAge: time.Hour, IdleTimeout: 10 * time.Minute, ProbeAfter: time.Minute, ProbeWait: time.Second})
		t.Cleanup(func() {
			if host.cached.client != nil {
				host.cached.client.Close()
			}
			wg.Wait()
		})

		if meta, data, err := s.FetchAttachment(ctx, "att-live-uid", 1, "INBOX", targetAttID, 3); !errors.Is(err, errAttachmentNotFound) || meta.ID != "" || data != nil {
			t.Fatalf("uid 1 trailing UID mismatch: meta=%+v data=%q err=%v, want errAttachmentNotFound", meta, string(data), err)
		}
		meta, data, err := s.FetchAttachment(ctx, "att-live-uid", 2, "INBOX", targetAttID, 3)
		if err != nil || meta.ID != targetAttID || string(data) != "abc" || dials.Load() != 1 {
			t.Fatalf("follow-up uid 2: meta=%+v data=%q err=%v dials=%d", meta, string(data), err, dials.Load())
		}
	})
}

func TestSendAndSMTPAddressAndHeaderHardening(t *testing.T) {
	badEmails := []string{
		"victim@example.com> NOTIFY=SUCCESS ORCPT=rfc822;evil@attacker.com",
		"victim@example.com>, <evil@attacker.com",
		"victim@example.com\x00",
		"victim@example.com\r\nRCPT TO:<evil@attacker.com>",
		"victim@example.com\nX-Injected: 1",
		"bad space@example.com",
		"no-at-sign",
		"<wrapped@example.com>",
		"Alice <alice@example.com>",
	}
	for _, bad := range badEmails {
		if _, err := RenderMessage(SendRequest{
			To:      []Address{{Email: bad}},
			Subject: "ok",
			Text:    "body",
		}, Address{Email: "me@example.com"}); err == nil {
			t.Errorf("RenderMessage accepted invalid recipient %q", bad)
		}
		if _, err := RenderMessage(SendRequest{
			To:      []Address{{Email: "ok@example.com"}},
			Subject: "ok",
			Text:    "body",
		}, Address{Email: bad}); err == nil {
			t.Errorf("RenderMessage accepted invalid sender %q", bad)
		}
		if _, err := GmailSendBody([]Address{{Email: bad}}, []byte("Subject: ok\r\n\r\nhi")); err == nil {
			t.Errorf("GmailSendBody accepted invalid Bcc %q", bad)
		}
	}

	// Control characters in display name and subject must be rejected on RenderMessage as well as ParseSend.
	for _, badSubj := range []string{"ok\r\nBcc: evil@example.com", "ok\nBcc: evil@example.com", "ok\x00nul", "ok\x1fctrl", "ok\x7fdel"} {
		if _, err := RenderMessage(SendRequest{
			To:      []Address{{Email: "ok@example.com"}},
			Subject: badSubj,
			Text:    "body",
		}, Address{Email: "me@example.com"}); err == nil {
			t.Errorf("RenderMessage accepted invalid subject %q", badSubj)
		}
	}
	if _, err := RenderMessage(SendRequest{
		To:      []Address{{Name: "Bob\x00Evil", Email: "ok@example.com"}},
		Subject: "ok",
		Text:    "body",
	}, Address{Email: "me@example.com"}); err == nil {
		t.Error("RenderMessage accepted NUL in display name")
	}

	// Valid RFC 6532 UTF-8 addresses must still render cleanly.
	if _, err := RenderMessage(SendRequest{
		To:      []Address{{Name: "测试", Email: "用户@例子.测试"}},
		Subject: "ok",
		Text:    "body",
	}, Address{Email: "me@example.com"}); err != nil {
		t.Fatalf("RenderMessage rejected valid UTF-8 email: %v", err)
	}

	// SMTP.Send rejects invalid envelope addresses and pre-canceled ctx before dialing.
	t.Run("SMTP.Send and SMTP.Check fail closed on bad addresses, pre-cancel, nil auth, and blocked dial", func(t *testing.T) {
		var dials atomic.Int32
		a := &MailAccount{ID: "smtp-h", Email: "me@example.com", SMTPHost: "smtp.example.test", SMTPPort: 587}
		s := NewSMTP(
			func(context.Context, string, string, *tls.Config) (*smtp.Client, error) {
				dials.Add(1)
				return nil, errors.New("should not dial")
			},
			func(context.Context, *MailAccount) (*SMTPClient, error) { return nil, nil },
			func(_ *MailAccount, err error) error { return err },
			func(string, ...any) {},
		)
		if err := s.Send(t.Context(), a, "me@example.com", []string{"victim@example.com> NOTIFY=FAILURE"}, []byte("hi")); err == nil {
			t.Fatal("SMTP.Send accepted ESMTP parameter injection in rcpt")
		}
		if err := s.Send(t.Context(), a, "me@example.com> BODY=8BITMIME", []string{"ok@example.com"}, []byte("hi")); err == nil {
			t.Fatal("SMTP.Send accepted ESMTP parameter injection in from")
		}
		canceled, cancel := context.WithCancel(t.Context())
		cancel()
		if err := s.Send(canceled, a, "me@example.com", []string{"ok@example.com"}, []byte("hi")); !errors.Is(err, context.Canceled) {
			t.Fatalf("SMTP.Send(canceled) = %v, want context.Canceled", err)
		}
		if err := s.Check(canceled, a); !errors.Is(err, context.Canceled) {
			t.Fatalf("SMTP.Check(canceled) = %v, want context.Canceled", err)
		}
		if dials.Load() != 0 {
			t.Fatalf("dials = %d, want 0", dials.Load())
		}

		// SMTP.Check with nil auth must not panic.
		sNilAuth := NewSMTP(
			func(context.Context, string, string, *tls.Config) (*smtp.Client, error) {
				client, peer := net.Pipe()
				go func() {
					defer peer.Close()
					fmt.Fprint(peer, "220 example.test ESMTP\r\n")
					sc := bufio.NewScanner(peer)
					for sc.Scan() {
						if strings.HasPrefix(sc.Text(), "QUIT") {
							fmt.Fprint(peer, "221 bye\r\n")
							return
						}
						fmt.Fprint(peer, "250 OK\r\n")
					}
				}()
				return smtp.NewClient(client), nil
			},
			func(context.Context, *MailAccount) (*SMTPClient, error) { return nil, nil },
			func(_ *MailAccount, err error) error { return err },
			func(string, ...any) {},
		)
		if err := sNilAuth.Check(t.Context(), a); err != nil {
			t.Fatalf("SMTP.Check(nil auth) = %v, want nil", err)
		}

		// SMTP.Check cancels a hung dial and closes the late-arriving client.
		dialStarted := make(chan struct{})
		releaseDial := make(chan struct{})
		lateClosed := make(chan struct{})
		sBlocked := NewSMTP(
			func(context.Context, string, string, *tls.Config) (*smtp.Client, error) {
				close(dialStarted)
				<-releaseDial
				client, peer := net.Pipe()
				go func() {
					defer peer.Close()
					_, _ = io.Copy(io.Discard, peer)
					close(lateClosed)
				}()
				return smtp.NewClient(client), nil
			},
			func(context.Context, *MailAccount) (*SMTPClient, error) { return nil, nil },
			func(_ *MailAccount, err error) error { return err },
			func(string, ...any) {},
		)
		checkCtx, cancelCheck := context.WithCancel(t.Context())
		errCh := make(chan error, 1)
		go func() { errCh <- sBlocked.Check(checkCtx, a) }()
		<-dialStarted
		cancelCheck()
		if err := <-errCh; !errors.Is(err, context.Canceled) {
			t.Fatalf("SMTP.Check(blocked dial cancel) = %v, want context.Canceled", err)
		}
		close(releaseDial)
		select {
		case <-lateClosed:
		case <-time.After(2 * time.Second):
			t.Fatal("SMTP.Check did not close late-arriving client after cancel")
		}
	})
}

func TestLoginErrorRedactionAndNoRetryOnRefusalOrRetired(t *testing.T) {
	t.Run("redacts raw, base64, and IMAP-escaped passwords", func(t *testing.T) {
		pw := `sec"ret\pass`
		escaped := `sec\"ret\\pass`
		b64 := base64.StdEncoding.EncodeToString([]byte(pw))
		a := &MailAccount{Auth: AuthPassword, Username: "alice", Password: pw}
		for _, raw := range []string{
			"imap: NO invalid " + pw,
			"imap: BAD command LOGIN \"alice\" \"" + escaped + "\"",
			"smtp: 535 failed " + b64,
		} {
			got := LoginError(a, "", errors.New(raw))
			if !IsUserError(got) || strings.Contains(got.Error(), pw) || strings.Contains(got.Error(), escaped) || strings.Contains(got.Error(), b64) {
				t.Fatalf("LoginError(%q) leaked secret or lost UserError: %v", raw, got)
			}
		}

		// OAuth bearer token and refresh token base64 forms are also redacted.
		oauthAcct := &MailAccount{Auth: AuthOAuth2, Username: "alice", OAuth: &OAuthCreds{RefreshToken: "refresh-token-secret"}}
		tok := "bearer-token-secret"
		for _, raw := range []string{
			"imap: NO " + base64.StdEncoding.EncodeToString([]byte(tok)),
			"imap: NO " + base64.StdEncoding.EncodeToString([]byte("refresh-token-secret")),
		} {
			got := LoginError(oauthAcct, tok, errors.New(raw))
			if !IsUserError(got) || strings.Contains(got.Error(), "secret") || strings.Contains(got.Error(), base64.StdEncoding.EncodeToString([]byte(tok))) {
				t.Fatalf("LoginError OAuth(%q) leaked secret: %v", raw, got)
			}
		}
	})

	t.Run("IsConnError and WithConnTimeoutRetry never retry redacted refusal, revoked OAuth, or retired grant", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			err  error
		}{
			{"redacted password refusal", userErr("mail: authentication failed")},
			{"google revoked", ErrGoogleRevoked},
			{"retired grant", ErrRetired},
		} {
			t.Run(tc.name, func(t *testing.T) {
				if IsConnError(tc.err) {
					t.Fatalf("IsConnError(%v) = true, want false", tc.err)
				}
				a := &MailAccount{ID: "no-retry", Email: "me@example.com", Username: "me", Password: "pw", IMAPHost: "example.test", IMAPPort: 143, IMAPSecurity: "none"}
				var dials atomic.Int32
				host := newReaderHost(t, a)
				host.dial = func(context.Context, *MailAccount) (*imapclient.Client, error) {
					dials.Add(1)
					return nil, tc.err
				}
				s := NewIMAP(host, IMAPLimits{})
				err := s.withConn(t.Context(), a, "probe", func(*imapclient.Client) error { return nil })
				if !errors.Is(err, tc.err) {
					t.Fatalf("withConn err = %v, want %v", err, tc.err)
				}
				if dials.Load() != 1 {
					t.Fatalf("dials = %d, want 1 (must not retry non-connection error)", dials.Load())
				}
			})
		}
	})

	t.Run("getConnGrant fails fast on pre-canceled ctx without returning cached conn or dialing", func(t *testing.T) {
		a := &MailAccount{ID: "precancel", Email: "me@example.com"}
		client, peer := net.Pipe()
		defer client.Close()
		defer peer.Close()
		go func() { fmt.Fprint(peer, "* PREAUTH [CAPABILITY IMAP4rev1] ready\r\n") }()
		cachedClient := imapclient.New(client, nil)
		if err := cachedClient.WaitGreeting(); err != nil {
			t.Fatal(err)
		}
		defer cachedClient.Close()

		var dials atomic.Int32
		host := newReaderHost(t, a)
		host.cached = RestoreSession(cachedClient, host.Now(), host.Now())
		host.dial = func(context.Context, *MailAccount) (*imapclient.Client, error) {
			dials.Add(1)
			return nil, errors.New("should not dial")
		}
		s := NewIMAP(host, IMAPLimits{MaxAge: time.Hour, IdleTimeout: time.Hour, ProbeAfter: time.Hour})
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if got, err := s.GetConn(ctx, a); got != nil || !errors.Is(err, context.Canceled) {
			t.Fatalf("GetConn(canceled) = %v, %v; want nil, context.Canceled", got, err)
		}
		if dials.Load() != 0 {
			t.Fatalf("dials = %d, want 0", dials.Load())
		}
	})
}

func TestRawIMAPEmptyLineFloodAndStrictResponseMatching(t *testing.T) {
	t.Run("empty line flood bounded by line count and byte overhead", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		client, peer := net.Pipe()
		defer client.Close()
		go func() {
			defer peer.Close()
			br := bufio.NewReader(peer)
			if _, err := br.ReadString('\n'); err != nil {
				return
			}
			chunk := strings.Repeat("\r\n", 1024)
			for range (maxRawIMAPResponseLines / 1024) + 4 {
				if _, err := io.WriteString(peer, chunk); err != nil {
					return
				}
			}
		}()
		rc := &rawConn{conn: client, r: bufio.NewReader(client)}
		if _, err := rc.command(ctx, "NOOP"); err == nil || !strings.Contains(err.Error(), "too large") {
			t.Fatalf("empty line flood err = %v, want too large", err)
		}
	})

	t.Run("tagged OK requires word boundary and SEARCH ignores SEARCHED", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		client, peer := net.Pipe()
		defer client.Close()
		go func() {
			defer peer.Close()
			br := bufio.NewReader(peer)
			if _, err := br.ReadString('\n'); err != nil {
				return
			}
			_, _ = io.WriteString(peer, "J1 OKAY not actually ok\r\n")
		}()
		rc := &rawConn{conn: client, r: bufio.NewReader(client)}
		if _, err := rc.command(ctx, "NOOP"); err == nil {
			t.Fatal("command accepted J1 OKAY as OK")
		}

		a := &MailAccount{ID: "gm-search", Username: "u", Password: "p", IMAPHost: "example.test", IMAPPort: 143, IMAPSecurity: "none"}
		host := newReaderHost(t, a)
		host.dialTCP = func(context.Context, *MailAccount, string) (net.Conn, error) {
			c, p := net.Pipe()
			go func() {
				defer p.Close()
				br := bufio.NewReader(p)
				for {
					line, err := br.ReadString('\n')
					if err != nil {
						return
					}
					tag, cmd, _ := strings.Cut(strings.TrimRight(line, "\r\n"), " ")
					if strings.HasPrefix(cmd, "UID SEARCH ") {
						_, _ = io.WriteString(p, "* SEARCHED 999\r\n* SEARCH 12 34\r\n")
					}
					_, _ = fmt.Fprintf(p, "%s OK\r\n", tag)
				}
			}()
			return c, nil
		}
		uids, err := NewIMAP(host, IMAPLimits{}).GmailSearch(ctx, a, "INBOX", "hello", 0)
		if err != nil || !slices.Equal(uids, []imap.UID{12, 34}) {
			t.Fatalf("GmailSearch = %v, %v; want [12 34]", uids, err)
		}
	})
}

func TestMoveMessageAndBatchCopyTimeoutRacePreservesPartial(t *testing.T) {
	t.Run("MoveMessage upgrades moveCopying with recorded CopyData to movePartial", func(t *testing.T) {
		// Exercise the exact race where COPY succeeded (copyData stored) right as
		// context cancellation seals phase before CAS(moveCopying, moveCopied).
		var phase atomic.Uint32
		var copied atomic.Pointer[imap.CopyData]
		phase.Store(moveCopying)
		copied.Store(&imap.CopyData{
			UIDValidity: 9,
			SourceUIDs:  imap.UIDSet{{Start: 1, Stop: 1}},
			DestUIDs:    imap.UIDSet{{Start: 101, Stop: 101}},
		})
		prev := phase.Swap(moveStopped)
		if prev == moveCopying && copied.Load() != nil {
			prev = moveCopied
		}
		status, failure := classifyMoveFailure(prev, ErrTimedOut)
		if status != BatchMovePartial || failure != movePartial {
			t.Fatalf("status=%v failure=%v, want partial/movePartial", status, failure)
		}
	})

	t.Run("live wire MoveMessage and MoveMessages preserve partial on cancel after COPY before STORE", func(t *testing.T) {
		runWire := func(t *testing.T) (*Moves, context.Context) {
			t.Helper()
			ctx, cancel := context.WithCancel(t.Context())
			t.Cleanup(cancel)
			a := &MailAccount{ID: "mv-race", Email: "me@example.com", Username: "me", Password: "pw", IMAPHost: "example.test", IMAPPort: 143, IMAPSecurity: "none"}
			var wg sync.WaitGroup
			dial := func(context.Context, string) (net.Conn, error) {
				client, peer := net.Pipe()
				wg.Add(1)
				go func() {
					defer wg.Done()
					defer peer.Close()
					fmt.Fprint(peer, "* OK [CAPABILITY IMAP4rev1 UIDPLUS] ready\r\n")
					sc := bufio.NewScanner(peer)
					for sc.Scan() {
						line := sc.Text()
						fields := strings.Fields(line)
						if len(fields) < 2 {
							continue
						}
						switch fields[1] {
						case "CAPABILITY":
							fmt.Fprint(peer, "* CAPABILITY IMAP4rev1 UIDPLUS\r\n")
						case "LOGIN":
						case "LIST":
							fmt.Fprint(peer, "* LIST () \"/\" \"INBOX\"\r\n* LIST (\\Archive) \"/\" \"Archive\"\r\n")
						case "SELECT", "EXAMINE":
							fmt.Fprint(peer, "* 1 EXISTS\r\n* OK [UIDVALIDITY 7] ok\r\n")
						case "UID":
							switch fields[2] {
							case "FETCH":
								fmt.Fprint(peer, "* 1 FETCH (UID 1)\r\n")
							case "COPY":
								fmt.Fprintf(peer, "%s OK [COPYUID 88 1 501] copied\r\n", fields[0])
								// Cancel right as COPY succeeds, racing with STORE.
								cancel()
								continue
							case "STORE":
								fmt.Fprintf(peer, "%s NO canceled\r\n", fields[0])
								continue
							}
						}
						fmt.Fprintf(peer, "%s OK done\r\n", fields[0])
					}
				}()
				return client, nil
			}
			host := newReaderHost(t, a)
			host.dial = func(ctx context.Context, a *MailAccount) (*imapclient.Client, error) {
				return DialIMAP(ctx, a, dial, func() (string, error) { return "", nil }, nil)
			}
			s := NewIMAP(host, IMAPLimits{MaxAge: time.Hour, IdleTimeout: 10 * time.Minute, ProbeAfter: time.Minute, ProbeWait: time.Second})
			t.Cleanup(func() {
				if host.cached.client != nil {
					host.cached.client.Close()
				}
				wg.Wait()
			})
			return s.Moves(func(key string, _ map[string]any) string { return key }, nil), ctx
		}

		t.Run("batch", func(t *testing.T) {
			moves, ctx := runWire(t)
			res, err := moves.MoveMessages(ctx, "mv-race", BatchMoveRequest{
				MoveRequest: MoveRequest{Mailbox: "INBOX", UIDValidity: 7, To: string(RoleArchive)},
				UIDs:        []uint32{1},
			})
			if err != nil {
				t.Fatalf("MoveMessages err = %v, want partial BatchMoveResult", err)
			}
			if res.Partial != 1 || res.Unknown != 0 || res.Results[0].Status != BatchMovePartial ||
				res.Results[0].DestUID != 501 || res.Results[0].DestUIDValidity != 88 {
				t.Fatalf("MoveMessages race result = %+v, want partial with DestUID=501 DestUIDValidity=88", res)
			}
		})

		t.Run("single", func(t *testing.T) {
			moves, ctx := runWire(t)
			_, err := moves.MoveMessage(ctx, "mv-race", 1, MoveRequest{Mailbox: "INBOX", UIDValidity: 7, To: string(RoleArchive)})
			if !errors.Is(err, movePartial) {
				t.Fatalf("MoveMessage race err = %v, want movePartial", err)
			}
		})
	})
}

// TestMoveChunkPhaseAndTimeoutSeededProperty is a bounded multi-seed state
// machine property test with explicit anti-vacuity coverage gates
// (REVIEW.md New-FSM anti-rot [P1]) covering moveChunkOnConn and
// finalizeChunkFailure across native MOVE and UIDPLUS COPY/STORE/EXPUNGE
// transitions, cancellation/timeout race windows, COPYUID preservation,
// and post-seal write safety.
func TestMoveChunkPhaseAndTimeoutSeededProperty(t *testing.T) {
	type coverage struct {
		unwrittenPreWrite                  int
		nativeBadFailed                    int
		nativeNoUnknown                    int
		nativeLateCompleteMoved            int
		uidplusCopyNoFailed                int
		uidplusCopyTimeoutNoDataUnknown    int
		uidplusCopyRaceUpgradedToPartial   int
		uidplusStoreFailPartialWithCopyUID int
		uidplusLateCompleteMoved           int
		malformedCopyUIDOmitted            int
	}
	var cov coverage

	const (
		numSeeds      = 64
		trialsPerSeed = 120
	)
	for seed := uint64(1); seed <= numSeeds; seed++ {
		rng := rand.New(rand.NewPCG(seed, seed*0x9e3779b97f4a7c15))
		for trial := range trialsPerSeed {
			chunkLen := 1 + rng.IntN(5)
			chunk := make([]uint32, chunkLen)
			for i := range chunk {
				chunk[i] = uint32(10 + i)
			}
			validCopy := &imap.CopyData{
				UIDValidity: 77,
				SourceUIDs:  imap.UIDSet{{Start: 10, Stop: imap.UID(10 + chunkLen - 1)}},
				DestUIDs:    imap.UIDSet{{Start: 200, Stop: imap.UID(200 + chunkLen - 1)}},
			}
			malformedCopy := &imap.CopyData{
				UIDValidity: 77,
				SourceUIDs:  imap.UIDSet{{Start: 10, Stop: imap.UID(10 + chunkLen)}}, // count mismatch
				DestUIDs:    imap.UIDSet{{Start: 200, Stop: imap.UID(200 + chunkLen - 1)}},
			}

			scenario := rng.IntN(10)
			switch scenario {
			case 0: // Timeout/cancel sealed before write CAS (movePreparing -> moveStopped).
				var phase atomic.Uint32
				prev := phase.Swap(moveStopped)
				if phase.CompareAndSwap(movePreparing, moveCopying) || phase.CompareAndSwap(movePreparing, moveNative) {
					t.Fatalf("seed %d trial %d: write CAS succeeded after seal", seed, trial)
				}
				f := finalizeChunkFailure(prev, true, false, copyUIDMapping{}, ErrTimedOut, nil, chunk)
				if !f.unwritten || f.completed {
					t.Fatalf("seed %d trial %d: unwritten scenario got %+v", seed, trial, f)
				}
				cov.unwrittenPreWrite++

			case 1: // Native MOVE BAD -> failed (never unknown/partial).
				err := FailedAt("UID MOVE", &imap.Error{Type: imap.StatusResponseTypeBad, Text: "bad"})
				f := finalizeChunkFailure(moveNative, false, false, copyUIDMapping{}, err, nil, chunk)
				if f.completed || f.unwritten || f.status != BatchMoveFailed || f.failure != moveFailed {
					t.Fatalf("seed %d trial %d: native BAD got %+v", seed, trial, f)
				}
				cov.nativeBadFailed++

			case 2: // Native MOVE NO -> unknown (RFC 6851 §3.3).
				err := FailedAt("UID MOVE", &imap.Error{Type: imap.StatusResponseTypeNo, Text: "ambiguous"})
				f := finalizeChunkFailure(moveNative, false, false, copyUIDMapping{}, err, nil, chunk)
				if f.completed || f.unwritten || f.status != BatchMoveUnknown || f.failure != moveUnknown {
					t.Fatalf("seed %d trial %d: native NO got %+v", seed, trial, f)
				}
				cov.nativeNoUnknown++

			case 3: // Native MOVE finished OK right as timeout fired -> completed with mapping preserved.
				m := mapCopyUIDs(chunk, validCopy.UIDValidity, validCopy.SourceUIDs, validCopy.DestUIDs)
				f := finalizeChunkFailure(moveNative, true, true, m, ErrTimedOut, nil, chunk)
				if !f.completed || f.unwritten || f.mapping.validity != 77 || len(f.mapping.uids) != chunkLen {
					t.Fatalf("seed %d trial %d: native late OK got %+v", seed, trial, f)
				}
				cov.nativeLateCompleteMoved++

			case 4: // UIDPLUS COPY NO -> failed without partial.
				err := FailedAt("UID COPY", &imap.Error{Type: imap.StatusResponseTypeNo, Text: "over quota"})
				f := finalizeChunkFailure(moveCopying, false, false, copyUIDMapping{}, err, nil, chunk)
				if f.completed || f.unwritten || f.status != BatchMoveFailed || f.failure != moveFailed {
					t.Fatalf("seed %d trial %d: UIDPLUS COPY NO got %+v", seed, trial, f)
				}
				cov.uidplusCopyNoFailed++

			case 5: // UIDPLUS COPY timed out before reply arrived (copyData == nil) -> unknown.
				f := finalizeChunkFailure(moveCopying, true, false, copyUIDMapping{}, ErrTimedOut, nil, chunk)
				if f.completed || f.unwritten || f.status != BatchMoveUnknown || f.failure != moveUnknown || len(f.mapping.uids) != 0 {
					t.Fatalf("seed %d trial %d: UIDPLUS COPY timeout nil data got %+v", seed, trial, f)
				}
				cov.uidplusCopyTimeoutNoDataUnknown++

			case 6: // EXACT RACE WINDOW: COPY succeeded & stored copyData, seal won before CAS(moveCopying, moveCopied).
				var phase atomic.Uint32
				phase.Store(moveCopying)
				prev := phase.Swap(moveStopped)
				if phase.CompareAndSwap(moveCopying, moveCopied) {
					t.Fatalf("seed %d trial %d: CAS(moveCopying, moveCopied) succeeded after seal", seed, trial)
				}
				f := finalizeChunkFailure(prev, true, false, copyUIDMapping{}, ErrTimedOut, validCopy, chunk)
				if f.completed || f.unwritten || f.status != BatchMovePartial || f.failure != movePartial ||
					f.mapping.validity != 77 || len(f.mapping.uids) != chunkLen || f.mapping.uids[10] != 200 {
					t.Fatalf("seed %d trial %d: COPY race upgrade got %+v", seed, trial, f)
				}
				cov.uidplusCopyRaceUpgradedToPartial++

			case 7: // UIDPLUS STORE/EXPUNGE failure after moveCopied -> partial with COPYUID preserved.
				err := FailedAt("UID STORE", &imap.Error{Type: imap.StatusResponseTypeNo, Text: "store fail"})
				f := finalizeChunkFailure(moveCopied, false, false, copyUIDMapping{}, err, validCopy, chunk)
				if f.completed || f.unwritten || f.status != BatchMovePartial || f.failure != movePartial ||
					f.mapping.validity != 77 || len(f.mapping.uids) != chunkLen {
					t.Fatalf("seed %d trial %d: STORE failure got %+v", seed, trial, f)
				}
				cov.uidplusStoreFailPartialWithCopyUID++

			case 8: // UIDPLUS EXPUNGE finished OK right as timeout fired -> completed with mapping preserved.
				m := mapCopyUIDs(chunk, validCopy.UIDValidity, validCopy.SourceUIDs, validCopy.DestUIDs)
				f := finalizeChunkFailure(moveCopied, true, true, m, ErrTimedOut, validCopy, chunk)
				if !f.completed || f.unwritten || f.mapping.validity != 77 || len(f.mapping.uids) != chunkLen {
					t.Fatalf("seed %d trial %d: UIDPLUS late OK got %+v", seed, trial, f)
				}
				cov.uidplusLateCompleteMoved++

			case 9: // Malformed COPYUID on partial upgrade still classifies partial but safely omits bogus UIDs.
				f := finalizeChunkFailure(moveCopying, true, false, copyUIDMapping{}, ErrTimedOut, malformedCopy, chunk)
				if f.completed || f.unwritten || f.status != BatchMovePartial || f.failure != movePartial ||
					f.mapping.validity != 0 || len(f.mapping.uids) != 0 {
					t.Fatalf("seed %d trial %d: malformed COPYUID partial got %+v", seed, trial, f)
				}
				cov.malformedCopyUIDOmitted++
			}
		}
	}

	// Anti-vacuity coverage gates: every state transition and race window must be
	// exercised substantially across the seeded property suite.
	const minHits = 200
	checks := []struct {
		name string
		hits int
	}{
		{"unwrittenPreWrite", cov.unwrittenPreWrite},
		{"nativeBadFailed", cov.nativeBadFailed},
		{"nativeNoUnknown", cov.nativeNoUnknown},
		{"nativeLateCompleteMoved", cov.nativeLateCompleteMoved},
		{"uidplusCopyNoFailed", cov.uidplusCopyNoFailed},
		{"uidplusCopyTimeoutNoDataUnknown", cov.uidplusCopyTimeoutNoDataUnknown},
		{"uidplusCopyRaceUpgradedToPartial", cov.uidplusCopyRaceUpgradedToPartial},
		{"uidplusStoreFailPartialWithCopyUID", cov.uidplusStoreFailPartialWithCopyUID},
		{"uidplusLateCompleteMoved", cov.uidplusLateCompleteMoved},
		{"malformedCopyUIDOmitted", cov.malformedCopyUIDOmitted},
	}
	for _, c := range checks {
		if c.hits < minHits {
			t.Fatalf("anti-vacuity gate failed: %s exercised %d times, want >= %d", c.name, c.hits, minHits)
		}
	}
}
