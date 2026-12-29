package mail

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
	"pgregory.net/rapid"
)

func TestAttachmentRequiresRequestedAccount(t *testing.T) {
	// This host deliberately returns the same authorized login for any key.
	// Reject the mismatch before dialing or creating a temporary file.
	h := newReaderHost(t, &MailAccount{ID: "owner"})
	s := NewIMAP(h, IMAPLimits{})
	_, data, err := s.FetchAttachment(t.Context(), "other", 1, "", "1-"+strings.Repeat("0", 64), 10)
	if !errors.Is(err, errAttachmentNotFound) || data != nil {
		t.Fatal("wrong account snapshot accepted")
	}
}

func TestRawBodyAndPhysicalAttachmentOrder(t *testing.T) {
	for charset, encoded := range map[string]string{
		"UTF-16LE": "UABsAGEAbgAgAD3Yztw=",
		"UTF-16BE": "AFAAbABhAG4AINg93M4=",
		"UTF-16":   "//5QAGwAYQBuACAAPdjO3A==",
	} {
		raw := "References: <root> <parent>\r\nContent-Type: multipart/mixed; boundary=p\r\n\r\n" +
			"--p\r\nContent-Type: text/plain; charset=" + charset + "\r\nContent-Transfer-Encoding: base64\r\n\r\n" + encoded + "\r\n" +
			"--p\r\nContent-Type: image/png\r\nContent-Disposition: inline; filename=image.png\r\n\r\nimage\r\n" +
			"--p\r\nContent-Type: application/pdf\r\nContent-Transfer-Encoding: base64\r\n\r\n!!!!\r\n" +
			"--p\r\nContent-Type: application/pdf\r\nContent-Disposition: inline; filename*=utf-8''Q1%20report.pdf\r\n\r\nabc\r\n" +
			"--p\r\nContent-Type: text/plain\r\n\r\nend\r\n--p--\r\n"
		var msg MailMessage
		ParseMessage([]byte(raw), &msg)
		if msg.Text != "Plan 📎\nend" || TextFromRaw([]byte(raw)) != "Plan 📎" || strings.Join(msg.References, ",") != "root,parent" {
			t.Errorf("%s body %q, headers %q", charset, msg.Text, msg.References)
		}
		if len(msg.Attachments) != 1 || msg.Attachments[0].Filename != "Q1 report.pdf" || !strings.HasPrefix(msg.Attachments[0].ID.String(), "2-") {
			t.Fatalf("unexpected parts: %+v", msg.Attachments)
		}
		var out strings.Builder
		got, err := spoolPart(strings.NewReader(raw), 2, &out)
		if err != nil || got != msg.Attachments[0] || out.String() != "abc" {
			t.Fatalf("part 2 differs from listing: %+v, %v", got, err)
		}
	}
}

// Lose authorization or cancel after FETCH has started. Neither path may
// release decoded bytes or leave the temporary file behind.
func TestAttachmentInterruptedFetch(t *testing.T) {
	for _, retire := range []bool{false, true} {
		name, want := "cancel", context.Canceled
		if retire {
			name, want = "retire", ErrRetired
		}
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("TMPDIR", dir)
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			h := newReaderHost(t, &MailAccount{ID: "a"})
			client, peer := net.Pipe()
			defer client.Close()
			done := make(chan struct{})
			go func() {
				defer close(done)
				defer peer.Close()
				fmt.Fprint(peer, "* PREAUTH [CAPABILITY IMAP4rev1] ready\r\n")
				sc := bufio.NewScanner(peer)
				for sc.Scan() {
					tag, cmd, _ := strings.Cut(sc.Text(), " ")
					switch {
					case strings.HasPrefix(cmd, "EXAMINE "):
						fmt.Fprint(peer, "* 1 EXISTS\r\n")
					case strings.HasPrefix(cmd, "UID FETCH 1 ") && strings.Contains(cmd, "BODY.PEEK"):
						const raw = "Content-Type: application/pdf\r\nContent-Disposition: attachment; filename=test.pdf\r\n\r\nabc"
						fmt.Fprintf(peer, "* 1 FETCH (UID 1 BODY[] {%d}\r\n%s", len(raw), raw)
						if !retire {
							cancel()
							io.Copy(io.Discard, peer)
							return
						}
						h.grant.Retire()
						fmt.Fprint(peer, ")\r\n")
					default:
						t.Errorf("unexpected command %s", cmd)
						return
					}
					fmt.Fprintf(peer, "%s OK done\r\n", tag)
				}
			}()
			h.dial = func(context.Context, *MailAccount) (*imapclient.Client, error) {
				c := imapclient.New(client, nil)
				return c, c.WaitGreeting()
			}
			s := NewIMAP(h, IMAPLimits{})
			const id = "1-3bd1aca0ade7ef3d43d756d7297b1c7e47490af7a19959ac72b4cd74b4689d4d"
			_, data, err := s.FetchAttachment(ctx, "a", 1, "", id, 3)
			if !errors.Is(err, want) || data != nil {
				t.Fatalf("read %d bytes, error %v", len(data), err)
			}
			<-done
			if files, err := os.ReadDir(dir); err != nil || len(files) != 0 {
				t.Fatal("spool was not removed")
			}
		})
	}
}

func TestAttachmentFetchPartUnsolicitedResponses(t *testing.T) {
	const (
		targetRaw = "Content-Type: application/pdf\r\nContent-Disposition: attachment; filename=test.pdf\r\n\r\nabc"
		targetID  = "1-3bd1aca0ade7ef3d43d756d7297b1c7e47490af7a19959ac72b4cd74b4689d4d"
		otherRaw  = "Content-Type: application/pdf\r\nContent-Disposition: attachment; filename=other.pdf\r\n\r\nZZZZZZ"
		plainRaw  = "From: other@example.com\r\nSubject: Plain\r\n\r\nno attachment here"
	)

	tests := []struct {
		name      string
		responses func(w io.Writer)
		wantErr   error
		wantData  string
	}{
		{
			name: "unsolicited flags and body around target",
			responses: func(w io.Writer) {
				fmt.Fprint(w, "* 5 FETCH (FLAGS (\\Seen))\r\n")
				fmt.Fprint(w, "* 6 FETCH (UID 6 FLAGS (\\Flagged))\r\n")
				fmt.Fprintf(w, "* 1 FETCH (UID 1 BODY[] {%d}\r\n%s)\r\n", len(targetRaw), targetRaw)
				fmt.Fprint(w, "* 7 FETCH (FLAGS (\\Seen \\Flagged))\r\n")
				fmt.Fprintf(w, "* 8 FETCH (UID 8 BODY[] {%d}\r\n%s)\r\n", len(otherRaw), otherRaw)
			},
			wantData: "abc",
		},
		{
			name: "uid-first non-target body before target",
			responses: func(w io.Writer) {
				fmt.Fprintf(w, "* 2 FETCH (UID 2 BODY[] {%d}\r\n%s)\r\n", len(otherRaw), otherRaw)
				fmt.Fprintf(w, "* 3 FETCH (UID 3 BODY[] {%d}\r\n%s)\r\n", len(plainRaw), plainRaw)
				fmt.Fprintf(w, "* 1 FETCH (UID 1 BODY[] {%d}\r\n%s)\r\n", len(targetRaw), targetRaw)
			},
			wantData: "abc",
		},
		{
			name: "non-target body before uid resets spool and budget",
			responses: func(w io.Writer) {
				// Non-target response delivers BODY[] before UID and exceeds limit=3,
				// exhausting cappedSpool unless reset restores both file and byte budget.
				fmt.Fprintf(w, "* 2 FETCH (BODY[] {%d}\r\n%s UID 2)\r\n", len(otherRaw), otherRaw)
				// Non-target plain message has no attachment; its missing part must not fail the target fetch.
				fmt.Fprintf(w, "* 3 FETCH (BODY[] {%d}\r\n%s UID 3)\r\n", len(plainRaw), plainRaw)
				// Target attachment response.
				fmt.Fprintf(w, "* 1 FETCH (UID 1 BODY[] {%d}\r\n%s)\r\n", len(targetRaw), targetRaw)
			},
			wantData: "abc",
		},
		{
			name: "only unsolicited responses returns not found",
			responses: func(w io.Writer) {
				fmt.Fprint(w, "* 5 FETCH (FLAGS (\\Seen))\r\n")
				fmt.Fprintf(w, "* 2 FETCH (BODY[] {%d}\r\n%s UID 2)\r\n", len(otherRaw), otherRaw)
			},
			wantErr: errAttachmentNotFound,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			h := newReaderHost(t, &MailAccount{ID: "a"})
			client, peer := net.Pipe()
			done := make(chan struct{})
			go func() {
				defer close(done)
				defer peer.Close()
				fmt.Fprint(peer, "* PREAUTH [CAPABILITY IMAP4rev1] ready\r\n")
				sc := bufio.NewScanner(peer)
				for sc.Scan() {
					tag, cmd, _ := strings.Cut(sc.Text(), " ")
					switch {
					case strings.HasPrefix(cmd, "EXAMINE "):
						fmt.Fprint(peer, "* 8 EXISTS\r\n")
					case strings.HasPrefix(cmd, "UID FETCH 1 ") && strings.Contains(cmd, "BODY.PEEK"):
						tc.responses(peer)
					default:
						t.Errorf("unexpected command %s", cmd)
						return
					}
					fmt.Fprintf(peer, "%s OK done\r\n", tag)
				}
			}()
			h.dial = func(context.Context, *MailAccount) (*imapclient.Client, error) {
				c := imapclient.New(client, nil)
				return c, c.WaitGreeting()
			}
			s := NewIMAP(h, IMAPLimits{})
			got, data, err := s.FetchAttachment(ctx, "a", 1, "", targetID, 3)
			client.Close()
			<-done

			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) || data != nil {
					t.Fatalf("FetchAttachment() = (%+v, %q, %v), want error %v", got, data, err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("FetchAttachment() unexpected error: %v", err)
			}
			if got.ID.String() != targetID || got.Size != int64(len(tc.wantData)) || string(data) != tc.wantData {
				t.Fatalf("FetchAttachment() = (%+v, %q), want ID=%s Size=%d Data=%q", got, data, targetID, len(tc.wantData), tc.wantData)
			}
		})
	}
}

type fakeFetchStream struct {
	messages []*fakeFetchMessage
	idx      int
	closed   bool
}

func (s *fakeFetchStream) nextMessage() fetchPartMessage {
	if s.idx >= len(s.messages) {
		return nil
	}
	msg := s.messages[s.idx]
	s.idx++
	return msg
}

func (s *fakeFetchStream) Close() error {
	s.closed = true
	return nil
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

type stringLiteralReader struct {
	*strings.Reader
	size int64
}

func newStringLiteral(s string) *stringLiteralReader {
	return &stringLiteralReader{Reader: strings.NewReader(s), size: int64(len(s))}
}

func (r *stringLiteralReader) Size() int64 { return r.size }

type countingWriter struct {
	w     io.Writer
	bytes int64
}

func (c *countingWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.bytes += int64(n)
	return n, err
}

func TestAttachmentReadFetchPartSkipsNonFullSections(t *testing.T) {
	const (
		targetRaw = "Content-Type: application/pdf\r\nContent-Disposition: attachment; filename=test.pdf\r\n\r\nabc"
		targetID  = "1-3bd1aca0ade7ef3d43d756d7297b1c7e47490af7a19959ac72b4cd74b4689d4d"
	)
	uidItem := imapclient.FetchItemDataUID{UID: 1}
	full := &imap.FetchItemBodySection{}
	header := &imap.FetchItemBodySection{Specifier: imap.PartSpecifierHeader}
	partial := &imap.FetchItemBodySection{Partial: &imap.SectionPartial{Offset: 0}}
	text := &imap.FetchItemBodySection{Specifier: imap.PartSpecifierText}
	part := &imap.FetchItemBodySection{Part: []int{1}}
	stream := func(items ...imapclient.FetchItemData) *fakeFetchStream {
		return &fakeFetchStream{messages: []*fakeFetchMessage{{items: items}}}
	}
	tests := []struct {
		name  string
		items []imapclient.FetchItemData
	}{
		{"header then full", []imapclient.FetchItemData{
			uidItem,
			imapclient.FetchItemDataBodySection{Section: header, Literal: newStringLiteral("From: x@example.com\r\n\r\n")},
			imapclient.FetchItemDataBodySection{Section: full, Literal: newStringLiteral(targetRaw)},
		}},
		{"nil then full", []imapclient.FetchItemData{
			uidItem,
			imapclient.FetchItemDataBodySection{Section: full, Literal: nil},
			imapclient.FetchItemDataBodySection{Section: full, Literal: newStringLiteral(targetRaw)},
		}},
		{"partial then full", []imapclient.FetchItemData{
			uidItem,
			imapclient.FetchItemDataBodySection{Section: partial, Literal: newStringLiteral("partial")},
			imapclient.FetchItemDataBodySection{Section: full, Literal: newStringLiteral(targetRaw)},
		}},
		{"text and part then full", []imapclient.FetchItemData{
			uidItem,
			imapclient.FetchItemDataBodySection{Section: text, Literal: newStringLiteral("text")},
			imapclient.FetchItemDataBodySection{Section: part, Literal: newStringLiteral("part")},
			imapclient.FetchItemDataBodySection{Section: full, Literal: newStringLiteral(targetRaw)},
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var out strings.Builder
			meta, err := readFetchPart(stream(tc.items...), 1, 1, &out, nil)
			if err != nil {
				t.Fatalf("readFetchPart: %v", err)
			}
			if meta.ID.String() != targetID || out.String() != "abc" {
				t.Fatalf("attachment = %+v data %q, want %s abc", meta, out.String(), targetID)
			}
		})
	}
	t.Run("only non-full sections fail not found", func(t *testing.T) {
		var out strings.Builder
		_, err := readFetchPart(stream(
			uidItem,
			imapclient.FetchItemDataBodySection{Section: header, Literal: newStringLiteral("From: x@example.com\r\n\r\n")},
			imapclient.FetchItemDataBodySection{Section: full, Literal: nil},
		), 1, 1, &out, nil)
		if !errors.Is(err, errAttachmentNotFound) || out.Len() != 0 {
			t.Fatalf("readFetchPart err=%v data=%q, want not found", err, out.String())
		}
	})
}

// TestAttachmentReadFetchPartUnsolicitedAndReset exercises readFetchPart directly so
// unsolicited messages and BODY[]-before-UID spool resets are verified regardless of
// upstream go-imap client-side FETCH routing.
func TestAttachmentReadFetchPartUnsolicitedAndReset(t *testing.T) {
	const (
		targetRaw = "Content-Type: application/pdf\r\nContent-Disposition: attachment; filename=test.pdf\r\n\r\nabc"
		targetID  = "1-3bd1aca0ade7ef3d43d756d7297b1c7e47490af7a19959ac72b4cd74b4689d4d"
		otherRaw  = "Content-Type: application/pdf\r\nContent-Disposition: attachment; filename=other.pdf\r\n\r\nZZZZZZ"
		plainRaw  = "From: other@example.com\r\nSubject: Plain\r\n\r\nno attachment here"
	)

	t.Run("unsolicited flags and body around target", func(t *testing.T) {
		file, err := os.CreateTemp(t.TempDir(), "spool-*")
		if err != nil {
			t.Fatal(err)
		}
		defer file.Close()
		const limit = int64(3)
		dst := &cappedSpool{file: file, left: limit}
		resets := 0
		reset := func() error {
			resets++
			if err := file.Truncate(0); err != nil {
				return err
			}
			if _, err := file.Seek(0, io.SeekStart); err != nil {
				return err
			}
			dst.left = limit
			return nil
		}
		stream := &fakeFetchStream{
			messages: []*fakeFetchMessage{
				{items: []imapclient.FetchItemData{imapclient.FetchItemDataFlags{Flags: []imap.Flag{imap.FlagSeen}}}},
				{items: []imapclient.FetchItemData{
					imapclient.FetchItemDataUID{UID: 1},
					imapclient.FetchItemDataBodySection{Literal: newStringLiteral(targetRaw)},
				}},
				{items: []imapclient.FetchItemData{imapclient.FetchItemDataFlags{Flags: []imap.Flag{imap.FlagFlagged}}}},
				{items: []imapclient.FetchItemData{
					imapclient.FetchItemDataUID{UID: 9},
					imapclient.FetchItemDataBodySection{Literal: newStringLiteral(otherRaw)},
				}},
			},
		}

		got, err := readFetchPart(stream, 1, 1, dst, reset)
		if err != nil {
			t.Fatalf("readFetchPart() error = %v", err)
		}
		if !stream.closed {
			t.Fatal("fetch stream was not closed")
		}
		if resets != 0 {
			t.Fatalf("reset called %d times, want 0", resets)
		}
		if _, err := file.Seek(0, io.SeekStart); err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(file)
		if err != nil {
			t.Fatal(err)
		}
		if got.ID.String() != targetID || got.Size != 3 || string(data) != "abc" || dst.left != 0 {
			t.Fatalf("got (%+v, %q, left=%d), want ID=%s Size=3 Data=\"abc\" left=0", got, data, dst.left, targetID)
		}
	})

	t.Run("non-target body before uid resets file and cappedSpool budget", func(t *testing.T) {
		file, err := os.CreateTemp(t.TempDir(), "spool-*")
		if err != nil {
			t.Fatal(err)
		}
		defer file.Close()
		const limit = int64(3)
		dst := &cappedSpool{file: file, left: limit}
		resets := 0
		reset := func() error {
			resets++
			if err := file.Truncate(0); err != nil {
				return err
			}
			if _, err := file.Seek(0, io.SeekStart); err != nil {
				return err
			}
			dst.left = limit
			return nil
		}
		stream := &fakeFetchStream{
			messages: []*fakeFetchMessage{
				// BODY[] arrives before non-target UID 2 and exhausts cappedSpool.left (6 > 3).
				{items: []imapclient.FetchItemData{
					imapclient.FetchItemDataBodySection{Literal: newStringLiteral(otherRaw)},
					imapclient.FetchItemDataUID{UID: 2},
				}},
				// BODY[] arrives before non-target UID 3 with no attachment part.
				{items: []imapclient.FetchItemData{
					imapclient.FetchItemDataBodySection{Literal: newStringLiteral(plainRaw)},
					imapclient.FetchItemDataUID{UID: 3},
				}},
				// Real target arrives with BODY[] before matching UID 1.
				{items: []imapclient.FetchItemData{
					imapclient.FetchItemDataBodySection{Literal: newStringLiteral(targetRaw)},
					imapclient.FetchItemDataUID{UID: 1},
				}},
			},
		}

		got, err := readFetchPart(stream, 1, 1, dst, reset)
		if err != nil {
			t.Fatalf("readFetchPart() error = %v", err)
		}
		if resets != 2 {
			t.Fatalf("reset called %d times, want 2", resets)
		}
		if _, err := file.Seek(0, io.SeekStart); err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(file)
		if err != nil {
			t.Fatal(err)
		}
		if got.ID.String() != targetID || got.Size != 3 || string(data) != "abc" || dst.left != 0 {
			t.Fatalf("got (%+v, %q, left=%d), want ID=%s Size=3 Data=\"abc\" left=0", got, data, dst.left, targetID)
		}
	})

	t.Run("missing target uid still returns errAttachmentNotFound", func(t *testing.T) {
		file, err := os.CreateTemp(t.TempDir(), "spool-*")
		if err != nil {
			t.Fatal(err)
		}
		defer file.Close()
		dst := &cappedSpool{file: file, left: 3}
		resets := 0
		reset := func() error {
			resets++
			if err := file.Truncate(0); err != nil {
				return err
			}
			if _, err := file.Seek(0, io.SeekStart); err != nil {
				return err
			}
			dst.left = 3
			return nil
		}
		stream := &fakeFetchStream{
			messages: []*fakeFetchMessage{
				{items: []imapclient.FetchItemData{imapclient.FetchItemDataFlags{Flags: []imap.Flag{imap.FlagSeen}}}},
				{items: []imapclient.FetchItemData{
					imapclient.FetchItemDataBodySection{Literal: newStringLiteral(otherRaw)},
					imapclient.FetchItemDataUID{UID: 2},
				}},
			},
		}

		if _, err := readFetchPart(stream, 1, 1, dst, reset); !errors.Is(err, errAttachmentNotFound) {
			t.Fatalf("readFetchPart() error = %v, want %v", err, errAttachmentNotFound)
		}
		if resets != 1 || dst.left != 3 {
			t.Fatalf("resets=%d left=%d, want resets=1 left=3", resets, dst.left)
		}
	})

	t.Run("uid-first non-target body before target drains without touching spool", func(t *testing.T) {
		file, err := os.CreateTemp(t.TempDir(), "spool-*")
		if err != nil {
			t.Fatal(err)
		}
		defer file.Close()
		const limit = int64(3)
		spool := &cappedSpool{file: file, left: limit}
		dst := &countingWriter{w: spool}
		resets := 0
		reset := func() error {
			resets++
			if err := file.Truncate(0); err != nil {
				return err
			}
			if _, err := file.Seek(0, io.SeekStart); err != nil {
				return err
			}
			spool.left = limit
			return nil
		}
		nonTargetAttach := newStringLiteral(otherRaw)
		nonTargetPlain := newStringLiteral(plainRaw)
		stream := &fakeFetchStream{
			messages: []*fakeFetchMessage{
				// UID arrives before BODY[] for non-target UID 2 while meta is still empty.
				{items: []imapclient.FetchItemData{
					imapclient.FetchItemDataUID{UID: 2},
					imapclient.FetchItemDataBodySection{Literal: nonTargetAttach},
				}},
				// UID arrives before BODY[] for non-target UID 3 (no attachment) while meta is still empty.
				{items: []imapclient.FetchItemData{
					imapclient.FetchItemDataUID{UID: 3},
					imapclient.FetchItemDataBodySection{Literal: nonTargetPlain},
				}},
				// Target attachment response.
				{items: []imapclient.FetchItemData{
					imapclient.FetchItemDataUID{UID: 1},
					imapclient.FetchItemDataBodySection{Literal: newStringLiteral(targetRaw)},
				}},
			},
		}

		got, err := readFetchPart(stream, 1, 1, dst, reset)
		if err != nil {
			t.Fatalf("readFetchPart() error = %v", err)
		}
		if !stream.closed {
			t.Fatal("fetch stream was not closed")
		}
		if nonTargetAttach.Len() != 0 || nonTargetPlain.Len() != 0 {
			t.Fatalf("non-target literals not drained: attach=%d plain=%d", nonTargetAttach.Len(), nonTargetPlain.Len())
		}
		if resets != 0 {
			t.Fatalf("reset called %d times, want 0", resets)
		}
		if dst.bytes != 3 {
			t.Fatalf("spool received %d bytes, want only target 3 bytes", dst.bytes)
		}
		if _, err := file.Seek(0, io.SeekStart); err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(file)
		if err != nil {
			t.Fatal(err)
		}
		if got.ID.String() != targetID || got.Size != 3 || string(data) != "abc" || spool.left != 0 {
			t.Fatalf("got (%+v, %q, left=%d), want ID=%s Size=3 Data=\"abc\" left=0", got, data, spool.left, targetID)
		}
	})
}

func TestAttachmentReadFetchPartInterleavingProperty(t *testing.T) {
	dir := t.TempDir()
	rapid.Check(t, func(rt *rapid.T) {
		targetUID := imap.UID(rapid.Uint32Range(1, 50).Draw(rt, "targetUID"))
		targetPayload := rapid.StringMatching("[a-z0-9]{1,24}").Draw(rt, "targetPayload")
		targetRaw := "Content-Type: application/pdf\r\nContent-Disposition: attachment; filename=target.pdf\r\n\r\n" + targetPayload
		wantParts := messageAttachments([]byte(targetRaw))
		if len(wantParts) != 1 {
			rt.Fatalf("expected 1 target attachment, got %d", len(wantParts))
		}
		wantMeta := wantParts[0]

		extraBudget := rapid.Int64Range(0, 16).Draw(rt, "extraBudget")
		limit := int64(len(targetPayload)) + extraBudget
		includeTarget := rapid.Bool().Draw(rt, "includeTarget")

		file, err := os.CreateTemp(dir, "rapid-spool-*")
		if err != nil {
			rt.Fatal(err)
		}
		defer os.Remove(file.Name())
		defer file.Close()

		spool := &cappedSpool{file: file, left: limit}
		dst := &countingWriter{w: spool}
		resets := 0
		reset := func() error {
			resets++
			if err := file.Truncate(0); err != nil {
				return err
			}
			if _, err := file.Seek(0, io.SeekStart); err != nil {
				return err
			}
			spool.left = limit
			return nil
		}

		drawOtherUID := func(label string) imap.UID {
			u := imap.UID(rapid.Uint32Range(1, 50).Draw(rt, label))
			if u == targetUID {
				if targetUID == 50 {
					return 1
				}
				return targetUID + 1
			}
			return u
		}

		drawNoiseRaw := func(label string) string {
			if rapid.Bool().Draw(rt, label+"_hasAttach") {
				// Make non-target attachments often exceed limit to test budget exhaustion and reset.
				n := rapid.IntRange(1, int(limit)+16).Draw(rt, label+"_len")
				payload := strings.Repeat("Z", n)
				return "Content-Type: application/pdf\r\nContent-Disposition: attachment; filename=noise.pdf\r\n\r\n" + payload
			}
			return "From: other@example.com\r\nSubject: Noise\r\n\r\nplain message without attachments"
		}

		var (
			messages         []*fakeFetchMessage
			uidFirstLiterals []*stringLiteralReader
			expectedResets   int
			anyBodyBeforeUID bool
		)

		addUnsolicited := func(prefix string, count int, beforeTarget bool) {
			for i := range count {
				tag := fmt.Sprintf("%s_%d", prefix, i)
				kind := rapid.IntRange(0, 5).Draw(rt, tag+"_kind")
				var items []imapclient.FetchItemData
				switch kind {
				case 0: // flags only (no UID, no BODY)
					items = append(items, imapclient.FetchItemDataFlags{Flags: []imap.Flag{imap.FlagSeen}})
				case 1: // non-target UID + flags
					u := drawOtherUID(tag + "_uid")
					if rapid.Bool().Draw(rt, tag+"_uidFirst") {
						items = append(items, imapclient.FetchItemDataUID{UID: u}, imapclient.FetchItemDataFlags{Flags: []imap.Flag{imap.FlagFlagged}})
					} else {
						items = append(items, imapclient.FetchItemDataFlags{Flags: []imap.Flag{imap.FlagFlagged}}, imapclient.FetchItemDataUID{UID: u})
					}
				case 2: // UID-first non-target BODY[]
					u := drawOtherUID(tag + "_uid")
					lit := newStringLiteral(drawNoiseRaw(tag + "_body"))
					if beforeTarget {
						uidFirstLiterals = append(uidFirstLiterals, lit)
					}
					items = append(items, imapclient.FetchItemDataUID{UID: u})
					if rapid.Bool().Draw(rt, tag+"_flagsBetween") {
						items = append(items, imapclient.FetchItemDataFlags{Flags: []imap.Flag{imap.FlagSeen}})
					}
					items = append(items, imapclient.FetchItemDataBodySection{Literal: lit})
				case 3: // BODY[] before non-target UID
					u := drawOtherUID(tag + "_uid")
					lit := newStringLiteral(drawNoiseRaw(tag + "_body"))
					if beforeTarget {
						expectedResets++
						anyBodyBeforeUID = true
					}
					items = append(items, imapclient.FetchItemDataBodySection{Literal: lit})
					if rapid.Bool().Draw(rt, tag+"_flagsBetween") {
						items = append(items, imapclient.FetchItemDataFlags{Flags: []imap.Flag{imap.FlagSeen}})
					}
					items = append(items, imapclient.FetchItemDataUID{UID: u})
				case 4: // BODY[] with no UID
					lit := newStringLiteral(drawNoiseRaw(tag + "_body"))
					if beforeTarget {
						expectedResets++
						anyBodyBeforeUID = true
					}
					items = append(items, imapclient.FetchItemDataBodySection{Literal: lit})
				case 5: // target UID with FLAGS only (no BODY)
					items = append(items,
						imapclient.FetchItemDataUID{UID: targetUID},
						imapclient.FetchItemDataFlags{Flags: []imap.Flag{imap.FlagSeen}},
					)
				}
				messages = append(messages, &fakeFetchMessage{items: items})
			}
		}

		beforeCount := rapid.IntRange(0, 6).Draw(rt, "beforeCount")
		addUnsolicited("before", beforeCount, true)

		if includeTarget {
			targetLit := newStringLiteral(targetRaw)
			var targetItems []imapclient.FetchItemData
			if rapid.Bool().Draw(rt, "targetUIDFirst") {
				targetItems = append(targetItems, imapclient.FetchItemDataUID{UID: targetUID}, imapclient.FetchItemDataBodySection{Literal: targetLit})
			} else {
				targetItems = append(targetItems, imapclient.FetchItemDataBodySection{Literal: targetLit}, imapclient.FetchItemDataUID{UID: targetUID})
			}
			if rapid.Bool().Draw(rt, "targetFlags") {
				targetItems = append(targetItems, imapclient.FetchItemDataFlags{Flags: []imap.Flag{imap.FlagSeen}})
			}
			messages = append(messages, &fakeFetchMessage{items: targetItems})

			afterCount := rapid.IntRange(0, 4).Draw(rt, "afterCount")
			addUnsolicited("after", afterCount, false)
		}

		stream := &fakeFetchStream{messages: messages}
		got, err := readFetchPart(stream, targetUID, 1, dst, reset)

		if !stream.closed {
			rt.Fatalf("fetch stream was not closed")
		}
		for i, lit := range uidFirstLiterals {
			if lit.Len() != 0 {
				rt.Fatalf("uid-first non-target literal %d was not drained: %d bytes remain", i, lit.Len())
			}
		}
		if resets != expectedResets {
			rt.Fatalf("reset called %d times, want %d", resets, expectedResets)
		}

		if _, seekErr := file.Seek(0, io.SeekStart); seekErr != nil {
			rt.Fatal(seekErr)
		}
		data, readErr := io.ReadAll(file)
		if readErr != nil {
			rt.Fatal(readErr)
		}

		if !includeTarget {
			if !errors.Is(err, errAttachmentNotFound) {
				rt.Fatalf("missing target error = %v, want %v", err, errAttachmentNotFound)
			}
			if len(data) != 0 || spool.left != limit {
				rt.Fatalf("missing target left dirty spool: data=%q left=%d want empty and left=%d", data, spool.left, limit)
			}
			if !anyBodyBeforeUID && dst.bytes != 0 {
				rt.Fatalf("uid-first/flags-only non-target messages wrote %d bytes to spool, want 0", dst.bytes)
			}
			return
		}

		if err != nil {
			rt.Fatalf("readFetchPart() unexpected error: %v", err)
		}
		if got != wantMeta {
			rt.Fatalf("got metadata %+v, want %+v", got, wantMeta)
		}
		if string(data) != targetPayload {
			rt.Fatalf("spooled data = %q, want %q", data, targetPayload)
		}
		wantLeft := limit - int64(len(targetPayload))
		if spool.left != wantLeft {
			rt.Fatalf("spool.left = %d, want %d", spool.left, wantLeft)
		}
		if !anyBodyBeforeUID && dst.bytes != int64(len(targetPayload)) {
			rt.Fatalf("without pre-UID non-target bodies, spool received %d bytes, want only target %d bytes", dst.bytes, len(targetPayload))
		}
	})
}
