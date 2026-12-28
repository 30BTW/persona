package program

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/emersion/go-imap/v2/imapclient"

	"github.com/nwverse/persona/sdk/go/mailwire"
)

// streamingSpyWriter observes Header/WriteHeader/Write synchronously as they occur.
type streamingSpyWriter struct {
	header      http.Header
	code        int
	wroteHeader bool
	flushed     bool
	buf         bytes.Buffer
}

func newStreamingSpyWriter() *streamingSpyWriter {
	return &streamingSpyWriter{header: make(http.Header)}
}

func (w *streamingSpyWriter) Header() http.Header { return w.header }
func (w *streamingSpyWriter) WriteHeader(code int) {
	if code >= 100 && code <= 199 && code != http.StatusSwitchingProtocols {
		return
	}
	if !w.wroteHeader {
		w.wroteHeader = true
		w.code = code
	}
}
func (w *streamingSpyWriter) Write(p []byte) (int, error) {
	if !w.wroteHeader {
		w.WriteHeader(http.StatusOK)
	}
	return w.buf.Write(p)
}
func (w *streamingSpyWriter) Flush() { w.flushed = true }

func TestJSONErrorsStreamsSuccessAndJSONErrorsWithoutBuffering(t *testing.T) {
	t.Run("200 JSON streams directly before inner handler returns", func(t *testing.T) {
		spy := newStreamingSpyWriter()
		var observedWrittenBeforeReturn int
		var observedHeaderBeforeReturn bool

		h := jsonErrors{http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			writeJSON(w, http.StatusOK, map[string]string{"ok": "yes"})
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			observedHeaderBeforeReturn = spy.wroteHeader
			observedWrittenBeforeReturn = spy.buf.Len()
		})}
		h.ServeHTTP(spy, httptest.NewRequest(http.MethodGet, "/api/v1/mail/accounts", nil))

		if !observedHeaderBeforeReturn || observedWrittenBeforeReturn == 0 || !spy.flushed {
			t.Fatalf("200 JSON was buffered until ServeHTTP returned (wroteHeader=%v bytes=%d flushed=%v)", observedHeaderBeforeReturn, observedWrittenBeforeReturn, spy.flushed)
		}
		if spy.code != http.StatusOK {
			t.Fatalf("status = %d, want 200", spy.code)
		}
		var out map[string]string
		if err := json.Unmarshal(spy.buf.Bytes(), &out); err != nil || out["ok"] != "yes" {
			t.Fatalf("body = %q, err = %v", spy.buf.String(), err)
		}
	})

	t.Run("implicit 200 Write and case-insensitive JSON errors stream directly", func(t *testing.T) {
		spy := newStreamingSpyWriter()
		var writtenBeforeReturn int
		h := jsonErrors{http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte("raw"))
			writtenBeforeReturn = spy.buf.Len()
		})}
		h.ServeHTTP(spy, httptest.NewRequest(http.MethodGet, "/ok", nil))
		if writtenBeforeReturn != 3 || spy.code != http.StatusOK {
			t.Fatalf("implicit 200 buffered: written=%d code=%d", writtenBeforeReturn, spy.code)
		}

		for _, ct := range []string{"application/json; charset=utf-8", "Application/JSON", "application/problem+json"} {
			spyErr := newStreamingSpyWriter()
			var errBytesBefore int
			hErr := jsonErrors{http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", ct)
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":"bad"}`))
				errBytesBefore = spyErr.buf.Len()
			})}
			hErr.ServeHTTP(spyErr, httptest.NewRequest(http.MethodPost, "/api/v1/mail/send", nil))
			if errBytesBefore == 0 || spyErr.code != http.StatusBadRequest {
				t.Fatalf("Content-Type %q was buffered (bytes=%d code=%d)", ct, errBytesBefore, spyErr.code)
			}
		}
	})

	t.Run("empty-body error and oversized plain-text error rewrite safely", func(t *testing.T) {
		spyEmpty := newStreamingSpyWriter()
		jsonErrors{http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusBadRequest)
		})}.ServeHTTP(spyEmpty, httptest.NewRequest(http.MethodGet, "/empty", nil))
		if spyEmpty.code != http.StatusBadRequest || spyEmpty.buf.Len() != 0 {
			t.Fatalf("empty 400 = code %d len %d, want 400 len 0", spyEmpty.code, spyEmpty.buf.Len())
		}

		spyHuge := newStreamingSpyWriter()
		jsonErrors{http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			w.Header().Set("Content-Length", "65536")
			w.WriteHeader(http.StatusInternalServerError)
			n, err := w.Write(bytes.Repeat([]byte("E"), 64<<10))
			if err != nil || n != 64<<10 {
				t.Errorf("Write returned (%d, %v), want (%d, nil)", n, err, 64<<10)
			}
		})}.ServeHTTP(spyHuge, httptest.NewRequest(http.MethodGet, "/huge-err", nil))
		if spyHuge.code != http.StatusInternalServerError {
			t.Fatalf("huge plain error status = %d, want 500", spyHuge.code)
		}
		if spyHuge.header.Get("Content-Length") != "" {
			t.Fatalf("stale Content-Length remained: %q", spyHuge.header.Get("Content-Length"))
		}
		var out map[string]string
		if err := json.Unmarshal(spyHuge.buf.Bytes(), &out); err != nil {
			t.Fatalf("rewritten error not valid JSON: %v", err)
		}
		if len(out["error"]) != maxErrorRewriteBytes {
			t.Fatalf("rewritten error length = %d, want capped %d", len(out["error"]), maxErrorRewriteBytes)
		}
	})

	t.Run("404 and 405 plain-text ServeMux replies rewrite to JSON preserving Allow and encoded-path safety", func(t *testing.T) {
		s := newServiceWithAccount(t, newTestIMAP(t))

		w404 := httptest.NewRecorder()
		s.Handler().ServeHTTP(w404, httptest.NewRequest(http.MethodGet, "/api/v1/mail/does-not-exist", nil))
		if w404.Code != http.StatusNotFound {
			t.Fatalf("404 status = %d", w404.Code)
		}
		if !strings.Contains(w404.Header().Get("Content-Type"), "application/json") {
			t.Fatalf("404 Content-Type = %q", w404.Header().Get("Content-Type"))
		}
		var body404 map[string]string
		if err := json.Unmarshal(w404.Body.Bytes(), &body404); err != nil || body404["error"] == "" {
			t.Fatalf("404 body = %q, err = %v", w404.Body.String(), err)
		}

		w405 := httptest.NewRecorder()
		s.Handler().ServeHTTP(w405, httptest.NewRequest(http.MethodPut, "/api/v1/mail/accounts", nil))
		if w405.Code != http.StatusMethodNotAllowed {
			t.Fatalf("405 status = %d", w405.Code)
		}
		if allow := w405.Header().Get("Allow"); !strings.Contains(allow, "GET") || !strings.Contains(allow, "POST") {
			t.Fatalf("405 Allow = %q, want GET and POST", allow)
		}
		var body405 map[string]string
		if err := json.Unmarshal(w405.Body.Bytes(), &body405); err != nil || body405["error"] == "" {
			t.Fatalf("405 body = %q, err = %v", w405.Body.String(), err)
		}

		// HEAD on 404 must not emit a response body.
		wHead := httptest.NewRecorder()
		s.Handler().ServeHTTP(wHead, httptest.NewRequest(http.MethodHead, "/api/v1/mail/does-not-exist", nil))
		if wHead.Code != http.StatusNotFound || wHead.Body.Len() != 0 {
			t.Fatalf("HEAD 404 = %d len=%d, want 404 len=0", wHead.Code, wHead.Body.Len())
		}

		// Encoded /attachments/ inside an account segment, standalone %2F wildcard,
		// and dot segments must NOT bypass jsonErrors; percent-encoded literal segments
		// that ServeMux matches (such as %61ttachments) MUST match isAttachmentRequest.
		for _, tc := range []struct {
			path string
			want bool
		}{
			{"/api/v1/mail/messages/acc_test/1/attachments/att1", true},
			{"/api/v1/mail/messages/acc_test/1/%61ttachments/att1", true},
			{"/api/v1/mail/messages/acc%2Fattachments%2Fx/1/extra", false},
			{"/api/v1/mail/messages/%2F/1/attachments/att1", false},
			{"/api/v1/mail/messages/./1/attachments/att1", false},
			{"/api/v1/mail/messages/../1/attachments/att1", false},
			{"/api/v1/mail/messages/acc_test/1/attachments/att1/", false},
		} {
			req := httptest.NewRequest(http.MethodGet, tc.path, nil)
			if got := isAttachmentRequest(req); got != tc.want {
				t.Errorf("isAttachmentRequest(%q) = %v, want %v", tc.path, got, tc.want)
			}
		}

		for _, path := range []string{
			"/api/v1/mail/messages/acc%2Fattachments%2Fx/1/extra",
			"/api/v1/mail/messages/%2F/1/attachments/att1",
		} {
			wEnc := httptest.NewRecorder()
			s.Handler().ServeHTTP(wEnc, httptest.NewRequest(http.MethodGet, path, nil))
			if wEnc.Code != http.StatusNotFound {
				t.Fatalf("path %q status = %d, want 404", path, wEnc.Code)
			}
			var encBody map[string]string
			if err := json.Unmarshal(wEnc.Body.Bytes(), &encBody); err != nil || encBody["error"] == "" {
				t.Fatalf("path %q 404 was not rewritten to JSON: %q", path, wEnc.Body.String())
			}
		}
	})
}

func TestEncodedMessageResponseLenExactParityAndStructCoverage(t *testing.T) {
	// Guard against future struct fields being added without updating encodedMessageResponseLen.
	if got := reflect.TypeOf(MailMessage{}).NumField(); got != 9 {
		t.Fatalf("MailMessage field count = %d, want 9 (update encodedMessageResponseLen if fields changed)", got)
	}
	if got := reflect.TypeOf(MailSummary{}).NumField(); got != 13 {
		t.Fatalf("MailSummary field count = %d, want 13 (update encodedMessageResponseLen if fields changed)", got)
	}
	if got := reflect.TypeOf(Address{}).NumField(); got != 2 {
		t.Fatalf("Address field count = %d, want 2", got)
	}
	if got := reflect.TypeOf(Attachment{}).NumField(); got != 4 {
		t.Fatalf("Attachment field count = %d, want 4", got)
	}

	cases := []*MailMessage{
		nil,
		{},
		{
			MailSummary: MailSummary{
				AccountID: "acc_test",
				Mailbox:   "INBOX",
				UID:       0,
				To:        []Address{},
			},
			Cc:          []Address{},
			Attachments: []Attachment{},
			References:  []string{},
		},
		{
			MailSummary: MailSummary{
				AccountID: "acc_123456",
				Mailbox:   "Work/2026",
				UID:       math.MaxUint32,
				MessageID: "<id&1@example.com>",
				Subject:   "Re: <tag> \"quote\" \\slash\\ \b\f\n\r\t \x00\x01\x1f \u2028\u2029 \ufffd \xff\xfe 中文 🚀",
				From:      Address{Name: "A<B>&\"C\"", Email: "a@example.com"},
				To:        []Address{{Name: "One", Email: "1@example.com"}, {Name: "", Email: "2@example.com"}},
				Date:      "2026-12-28T04:00:00Z",
				Snippet:   "preview\r\nline2",
				Seen:      true,
				Answered:  true,
				Flagged:   true,
				HasAttach: true,
			},
			Cc:           []Address{{Name: "CC", Email: "cc@example.com"}},
			Text:         "plain\x00\x07\x1f\u2028\u2029\xff",
			HTML:         "<div class=\"x\">&amp;<b>hi</b></div>",
			Attachments:  []Attachment{{ID: "1-abc", Filename: "a\"b.pdf", Mime: "application/pdf", Size: math.MaxInt64}, {ID: "2-def", Filename: "neg", Mime: "", Size: -1}},
			InReplyTo:    "<parent@example.com>",
			References:   []string{"<r1@example.com>", "<r2@example.com>"},
			OpenURL:      "https://mail.example.com/view?a=1&b=2",
			BodyDegraded: true,
		},
	}

	for i, msg := range cases {
		for _, escapeHTML := range []bool{false, true} {
			var buf bytes.Buffer
			enc := json.NewEncoder(&buf)
			enc.SetEscapeHTML(escapeHTML)
			if err := enc.Encode(map[string]any{"message": msg}); err != nil {
				t.Fatalf("case %d escapeHTML=%v encode: %v", i, escapeHTML, err)
			}
			got := encodedMessageResponseLen(msg, escapeHTML)
			want := int64(buf.Len())
			if got != want {
				t.Fatalf("case %d escapeHTML=%v: encodedMessageResponseLen=%d, actual=%d\njson=%s", i, escapeHTML, got, want, buf.String())
			}
		}
	}
}

func TestHTTPGetMessageBoundsJSONSizeAndAvoidsHTMLAmplification(t *testing.T) {
	t.Run("HTML angle brackets do not 6x amplify JSON payload", func(t *testing.T) {
		srv := newTestIMAP(t)
		s := newServiceWithAccount(t, srv)
		// 1 MiB of '<' characters: under SetEscapeHTML(true) this inflates to 6 MiB.
		payload := strings.Repeat("<", 1<<20)
		raw := "From: a@example.com\r\nTo: me@example.com\r\nSubject: Angles\r\nMIME-Version: 1.0\r\nContent-Type: text/html; charset=utf-8\r\n\r\n" + payload
		uid := uint32(srv.appendMessage(t, "INBOX", raw))

		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/mail/messages/acc_test/"+itoa(uid)+"?mailbox=INBOX", nil))
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d, body = %s", w.Code, w.Body.String())
		}
		if w.Body.Len() > 2<<20 {
			t.Fatalf("JSON response inflated to %d bytes for 1 MiB HTML payload, want <= 2 MiB", w.Body.Len())
		}
		var resp struct {
			Message MailMessage `json:"message"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		if resp.Message.HTML != payload {
			t.Fatalf("HTML length = %d, want %d", len(resp.Message.HTML), len(payload))
		}
	})

	t.Run("control-character JSON amplification over cap returns valid 413 JSON", func(t *testing.T) {
		srv := newTestIMAP(t)
		s := newServiceWithAccount(t, srv)
		// 4 MiB of 0x01 expands 6x to 24 MiB in JSON (> 16 MiB response cap),
		// even with SetEscapeHTML(false).
		payload := strings.Repeat("\x01", 4<<20)
		raw := "From: a@example.com\r\nTo: me@example.com\r\nSubject: Ctrl\r\nMIME-Version: 1.0\r\nContent-Type: text/plain; charset=utf-8\r\n\r\n" + payload
		uid := uint32(srv.appendMessage(t, "INBOX", raw))

		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/mail/messages/acc_test/"+itoa(uid)+"?mailbox=INBOX", nil))
		if w.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("status = %d (body len=%d), want 413", w.Code, w.Body.Len())
		}
		var out map[string]string
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatalf("413 body is not valid JSON: %v", err)
		}
		if out["code"] != "mail_message_too_large" || out["error"] == "" {
			t.Fatalf("413 body = %v, want code=mail_message_too_large", out)
		}
	})
}

func TestBoundedResponseRecorderAndMailHTTP(t *testing.T) {
	t.Run("declared oversized Content-Length fails early with clean 413 headers", func(t *testing.T) {
		rec := newBoundedResponseRecorder(100, false)
		rec.Header().Set("Content-Disposition", `attachment; filename="x.bin"`)
		rec.Header().Set("ETag", `"abc"`)
		rec.Header().Set("Content-Length", "101")
		rec.WriteHeader(http.StatusOK)
		if _, err := rec.Write([]byte("x")); !errors.Is(err, errHTTPResponseTooLarge) {
			t.Fatalf("Write err = %v, want errHTTPResponseTooLarge", err)
		}
		resp := rec.response()
		if resp.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("Code = %d, want 413", resp.Code)
		}
		if resp.Header.Get("Content-Disposition") != "" || resp.Header.Get("ETag") != "" || resp.Header.Get("Content-Length") != "" {
			t.Fatalf("stale headers leaked on 413: %v", resp.Header)
		}
		var out map[string]string
		if err := json.Unmarshal(resp.Body, &out); err != nil || out["code"] != "mail_response_too_large" {
			t.Fatalf("413 body = %q, err = %v", string(resp.Body), err)
		}
	})

	t.Run("streaming write past limit aborts with clean 413 JSON", func(t *testing.T) {
		rec := newBoundedResponseRecorder(16, false)
		rec.Header().Set("Content-Type", "application/json; charset=utf-8")
		rec.WriteHeader(http.StatusOK)
		if _, err := rec.Write([]byte("0123456789")); err != nil {
			t.Fatalf("first write: %v", err)
		}
		if _, err := rec.Write([]byte("abcdefg")); !errors.Is(err, errHTTPResponseTooLarge) {
			t.Fatalf("overflow write = %v, want errHTTPResponseTooLarge", err)
		}
		resp := rec.response()
		if resp.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("Code = %d, want 413", resp.Code)
		}
		var out map[string]string
		if err := json.Unmarshal(resp.Body, &out); err != nil || out["code"] != "mail_response_too_large" {
			t.Fatalf("body = %q, err = %v", string(resp.Body), err)
		}
	})

	t.Run("no-op handler defaults to 200 and HEAD omits body", func(t *testing.T) {
		noop := newBoundedResponseRecorder(100, false)
		if got := noop.response().Code; got != http.StatusOK {
			t.Fatalf("noop Code = %d, want 200", got)
		}
		head := newBoundedResponseRecorder(100, true)
		head.Header().Set("Content-Length", "500")
		head.WriteHeader(http.StatusOK)
		resp := head.response()
		if resp.Code != http.StatusOK || len(resp.Body) != 0 || resp.Header.Get("Content-Length") != "500" {
			t.Fatalf("HEAD response = code %d len %d cl=%q", resp.Code, len(resp.Body), resp.Header.Get("Content-Length"))
		}
	})

	t.Run("mail.http preserves 405 Allow and multi-range attachment downloads", func(t *testing.T) {
		srv := newTestIMAP(t)
		s := newServiceWithAccount(t, srv)
		raw := "From: a@example.com\r\nTo: me@example.com\r\nSubject: Att\r\nMIME-Version: 1.0\r\nContent-Type: application/octet-stream\r\nContent-Disposition: attachment; filename=data.bin\r\n\r\n0123456789abcdef"
		uid := uint32(srv.appendMessage(t, "INBOX", raw))
		msg, err := s.GetMessage(t.Context(), "acc_test", uid, "INBOX")
		if err != nil || len(msg.Attachments) != 1 {
			t.Fatalf("GetMessage: %+v, %v", msg, err)
		}
		attID := msg.Attachments[0].ID.String()
		run := s.Methods(testManifest(t))

		// 405 preserves Allow header and JSON error body.
		req405, _ := json.Marshal(mailwire.HTTPRequest{Method: http.MethodPut, URI: "/api/v1/mail/accounts"})
		v, err := run(t.Context(), "mail.http", req405)
		if err != nil {
			t.Fatalf("mail.http 405: %v", err)
		}
		r405 := v.(mailwire.HTTPResponse)
		if r405.Code != http.StatusMethodNotAllowed || !strings.Contains(r405.Header.Get("Allow"), "GET") {
			t.Fatalf("mail.http 405 = %d Allow=%q", r405.Code, r405.Header.Get("Allow"))
		}

		// Multi-range attachment download succeeds via mail.http.
		reqRange, _ := json.Marshal(mailwire.HTTPRequest{
			Method: http.MethodGet,
			URI:    "/api/v1/mail/messages/acc_test/" + itoa(uid) + "/attachments/" + attID,
			Header: http.Header{"Range": []string{"bytes=0-3, 12-15"}},
		})
		v, err = run(t.Context(), "mail.http", reqRange)
		if err != nil {
			t.Fatalf("mail.http multi-range: %v", err)
		}
		rRange := v.(mailwire.HTTPResponse)
		if rRange.Code != http.StatusPartialContent || !strings.Contains(string(rRange.Body), "0123") || !strings.Contains(string(rRange.Body), "cdef") {
			t.Fatalf("mail.http multi-range = %d body=%q", rRange.Code, string(rRange.Body))
		}
	})
}

func TestArchiveDegradesOversizedMessageToSnippetAndContinues(t *testing.T) {
	for _, tc := range []struct {
		name      string
		lyingSize bool
	}{
		{name: "honest oversized RFC822Size rejected before body download", lyingSize: false},
		{name: "lying RFC822Size aborted mid-stream and reconnects for next message", lyingSize: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := newTestIMAP(t)
			s := newServiceWithAccount(t, srv)

			const oversizedBytes = 60 << 20
			const smallRaw = "From: bob@example.com\r\nTo: me@example.com\r\nSubject: Second\r\nDate: Tue, 03 Jan 2006 10:00:00 +0000\r\nMessage-Id: <m2@example.com>\r\n\r\nfull body of uid 2"

			var bodyFetchesUID1 atomic.Int32
			var bytesSentUID1 atomic.Int64
			var wg sync.WaitGroup
			chunk := make([]byte, 32<<10)
			for i := range chunk {
				chunk[i] = 'z'
			}
			s.imapDial = func(a *MailAccount) (*imapclient.Client, error) {
				client, peer := net.Pipe()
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
						case "LIST":
							fmt.Fprint(peer, "* LIST () \"/\" \"INBOX\"\r\n")
						case "STATUS":
							fmt.Fprint(peer, "* STATUS \"INBOX\" (MESSAGES 2 UNSEEN 2)\r\n")
						case "EXAMINE", "SELECT":
							fmt.Fprint(peer, "* 2 EXISTS\r\n* OK [UIDVALIDITY 21] ok\r\n* OK [UIDNEXT 3] ok\r\n")
						case "UID":
							switch fields[2] {
							case "SEARCH":
								fmt.Fprint(peer, "* SEARCH 1 2\r\n")
							case "FETCH":
								set := fields[3]
								if strings.Contains(line, "HEADER.FIELDS") {
									hdr := "Content-Type: text/plain; charset=utf-8\r\n\r\n"
									snip1 := "oversized summary snippet"
									snip2 := "second snippet"
									fmt.Fprintf(peer, `* 1 FETCH (UID 1 RFC822.SIZE %d FLAGS () ENVELOPE ("Mon, 02 Jan 2006 10:00:00 +0000" "Huge Mail" (("Alice" NIL "alice" "example.com")) NIL NIL (("Me" NIL "me" "example.com")) NIL NIL NIL "<m1@example.com>") BODY[HEADER.FIELDS (CONTENT-TYPE CONTENT-TRANSFER-ENCODING)] {%d}`+"\r\n%s BODY[TEXT]<0> {%d}\r\n%s)\r\n", oversizedBytes, len(hdr), hdr, len(snip1), snip1)
									fmt.Fprintf(peer, `* 2 FETCH (UID 2 RFC822.SIZE %d FLAGS () ENVELOPE ("Tue, 03 Jan 2006 10:00:00 +0000" "Second" (("Bob" NIL "bob" "example.com")) NIL NIL (("Me" NIL "me" "example.com")) NIL NIL NIL "<m2@example.com>") BODY[HEADER.FIELDS (CONTENT-TYPE CONTENT-TRANSFER-ENCODING)] {%d}`+"\r\n%s BODY[TEXT]<0> {%d}\r\n%s)\r\n", len(smallRaw), len(hdr), hdr, len(snip2), snip2)
								} else if set == "1" {
									if strings.Contains(line, "BODY.PEEK") {
										bodyFetchesUID1.Add(1)
										if tc.lyingSize {
											fmt.Fprintf(peer, "* 1 FETCH (UID 1 RFC822.SIZE 100 FLAGS () BODY[] {%d}\r\n", oversizedBytes)
											rem := oversizedBytes
											for rem > 0 {
												w, err := peer.Write(chunk[:min(len(chunk), rem)])
												bytesSentUID1.Add(int64(w))
												if err != nil {
													return
												}
												rem -= w
											}
											if _, err := io.WriteString(peer, ")\r\n"); err != nil {
												return
											}
										} else {
											fmt.Fprintf(peer, "* 1 FETCH (UID 1 RFC822.SIZE %d FLAGS () BODY[] {%d}\r\n%s)\r\n", oversizedBytes, len(smallRaw), smallRaw)
										}
									} else if tc.lyingSize {
										fmt.Fprint(peer, "* 1 FETCH (UID 1 RFC822.SIZE 100)\r\n")
									} else {
										fmt.Fprintf(peer, "* 1 FETCH (UID 1 RFC822.SIZE %d)\r\n", oversizedBytes)
									}
								} else if set == "2" {
									if strings.Contains(line, "BODY.PEEK") {
										fmt.Fprintf(peer, "* 2 FETCH (UID 2 RFC822.SIZE %d FLAGS () BODY[] {%d}\r\n%s)\r\n", len(smallRaw), len(smallRaw), smallRaw)
									} else {
										fmt.Fprintf(peer, "* 2 FETCH (UID 2 RFC822.SIZE %d)\r\n", len(smallRaw))
									}
								}
							}
						}
						if _, err := fmt.Fprintf(peer, "%s OK done\r\n", fields[0]); err != nil {
							return
						}
					}
				}()
				c := imapclient.New(client, nil)
				if err := c.WaitGreeting(); err != nil {
					client.Close()
					return nil, err
				}
				if err := c.Login(a.Username, a.Password).Wait(); err != nil {
					c.Close()
					return nil, err
				}
				return c, nil
			}
			t.Cleanup(func() {
				_ = s.Close()
				wg.Wait()
			})

			out, err := CollectArchive(t.Context(), s, "")
			if err != nil {
				t.Fatalf("CollectArchive: %v", err)
			}
			if out.Failure != "" {
				t.Fatalf("out.Failure = %q, want empty", out.Failure)
			}
			if !tc.lyingSize && bodyFetchesUID1.Load() != 0 {
				t.Fatalf("archive downloaded oversized UID 1 body %d times, want 0", bodyFetchesUID1.Load())
			}
			if tc.lyingSize && bytesSentUID1.Load() > 512<<10 {
				t.Fatalf("archive streamed %d bytes for lying oversized UID 1, want <= 512 KiB", bytesSentUID1.Load())
			}
			if len(out.Batches) != 2 {
				t.Fatalf("batches = %d, want 2 (%+v)", len(out.Batches), out.Batches)
			}
			if !strings.Contains(out.Batches[0].Messages[0].Text, "oversized summary snippet") {
				t.Fatalf("batch 0 text = %q, want snippet fallback", out.Batches[0].Messages[0].Text)
			}
			if !strings.Contains(out.Batches[1].Messages[0].Text, "full body of uid 2") {
				t.Fatalf("batch 1 text = %q, want full body of uid 2", out.Batches[1].Messages[0].Text)
			}
			if !slices.Contains(out.Notes, mailwire.SyncNote{Stage: "archive_body", Account: "acc_test", Code: "body_unavailable"}) {
				t.Fatalf("notes = %+v, want archive_body body_unavailable", out.Notes)
			}
			var cursor map[string]uint32
			if err := json.Unmarshal([]byte(out.Next), &cursor); err != nil || cursor["acc_test"] != 2 {
				t.Fatalf("cursor = %q, want acc_test=2", out.Next)
			}

			// Verify HTTP endpoint and mail.http return 413 JSON for UID 1.
			w := httptest.NewRecorder()
			s.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/mail/messages/acc_test/1?mailbox=INBOX", nil))
			if w.Code != http.StatusRequestEntityTooLarge {
				t.Fatalf("HTTP GetMessage oversized status = %d, body = %s, want 413", w.Code, w.Body.String())
			}
			var errBody map[string]string
			if err := json.Unmarshal(w.Body.Bytes(), &errBody); err != nil || errBody["code"] != "mail_message_too_large" {
				t.Fatalf("HTTP 413 body = %s, want code=mail_message_too_large", w.Body.String())
			}

			run := s.Methods(testManifest(t))
			reqRaw, err := json.Marshal(mailwire.HTTPRequest{Method: http.MethodGet, URI: "/api/v1/mail/messages/acc_test/1?mailbox=INBOX"})
			if err != nil {
				t.Fatal(err)
			}
			v, err := run(context.Background(), "mail.http", reqRaw)
			if err != nil {
				t.Fatalf("mail.http: %v", err)
			}
			httpResp := v.(mailwire.HTTPResponse)
			if httpResp.Code != http.StatusRequestEntityTooLarge {
				t.Fatalf("mail.http oversized status = %d, body = %s, want 413", httpResp.Code, string(httpResp.Body))
			}
		})
	}
}
