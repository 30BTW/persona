package program

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2/imapclient"
	"pgregory.net/rapid"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/server/extensions/mail/program/internal/i18n"
)

func writePipeFetchRow(peer net.Conn, uid int, subject, snippet string) {
	fmt.Fprintf(peer, `* %d FETCH (UID %d FLAGS () ENVELOPE ("Mon, 02 Jan 2006 15:04:05 -0700" %q (("Bob" NIL "bob" "example.com")) NIL NIL (("Me" NIL "me" "example.com")) NIL NIL NIL "<m%d@example.com>") BODY[TEXT]<0> {%d}`+"\r\n%s)\r\n",
		uid, uid, subject, uid, len(snippet), snippet)
}

// startPipeIMAP routes IMAP commands to a fake server on net.Pipe. searchReply
// is the untagged SEARCH line; fetch writes the FETCH rows for one command.
func startPipeIMAP(t *testing.T, s *Service, searchReply string, fetch func(peer net.Conn, line string, fields []string)) {
	t.Helper()
	done := make(chan struct{})
	var once sync.Once
	s.imapDial = func(a *MailAccount) (*imapclient.Client, error) {
		client, peer := net.Pipe()
		go func() {
			defer once.Do(func() { close(done) })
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
					fmt.Fprint(peer, "* 3 EXISTS\r\n* OK [UIDVALIDITY 61] ok\r\n")
				case "UID":
					switch fields[2] {
					case "SEARCH":
						fmt.Fprint(peer, searchReply)
					case "FETCH":
						fetch(peer, line, fields)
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
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Errorf("fake IMAP server did not exit")
		}
	})
}

func TestHTTPListOversizedRowReturnsLocalized413(t *testing.T) {
	srv := newTestIMAP(t)
	s := newServiceWithAccount(t, srv)
	srv.appendMessage(t, "INBOX", rawMessage(strings.Repeat("a", 300<<10), "sender@example.com", "small body"))

	for _, lang := range []string{"en", "zh-Hans", "ja"} {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/mail/messages?account_id=acc_test&mailbox=INBOX", nil)
		req.Header.Set("Accept-Language", lang)
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, req)
		if w.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("lang=%s status = %d (body len=%d), want 413", lang, w.Code, w.Body.Len())
		}
		var out map[string]string
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatalf("lang=%s invalid JSON: %v", lang, err)
		}
		want := i18n.T(i18n.Lang(lang), "mail-errors.list_too_large")
		if out["code"] != "mail_list_too_large" || out["error"] != want || want == "" {
			t.Fatalf("lang=%s body = %v, want code=mail_list_too_large error=%q", lang, out, want)
		}
	}
}

func TestListMissingRequestedUIDReturnsExplicitError(t *testing.T) {
	srv := newTestIMAP(t)
	s := newServiceWithAccount(t, srv)
	startPipeIMAP(t, s, "* SEARCH 1 2 3\r\n", func(peer net.Conn, _ string, _ []string) {
		writePipeFetchRow(peer, 1, "Msg 1", "snippet 1")
		writePipeFetchRow(peer, 3, "Msg 3", "snippet 3")
	})

	for _, lang := range []string{"en", "zh-Hans", "ja"} {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/mail/messages?account_id=acc_test&mailbox=INBOX&limit=3", nil)
		req.Header.Set("Accept-Language", lang)
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, req)
		if w.Code != http.StatusBadGateway {
			t.Fatalf("lang=%s status = %d (body len=%d), want 502", lang, w.Code, w.Body.Len())
		}
		var out map[string]string
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatalf("lang=%s invalid JSON: %v", lang, err)
		}
		want := i18n.T(i18n.Lang(lang), "mail-errors.list_incomplete")
		if out["code"] != "mail_list_incomplete" || out["error"] != want || want == "" {
			t.Fatalf("lang=%s body = %v, want code=mail_list_incomplete error=%q", lang, out, want)
		}
	}

	run := s.Methods()
	params := json.RawMessage(`{"AccountID":"acc_test","Mailbox":"INBOX","Limit":3}`)
	if _, err := run(context.Background(), "mail.list", params); err == nil {
		t.Fatal("mail.list succeeded with a missing requested UID")
	} else {
		var extErr *ext.Error
		if !errors.As(err, &extErr) || extErr.Code != "mail_list_incomplete" {
			t.Fatalf("mail.list err = %v, want ext.Error code mail_list_incomplete", err)
		}
	}

	args := json.RawMessage(`{"account_id":"acc_test","limit":3}`)
	for _, lang := range []string{"en", "zh-Hans", "ja"} {
		res := s.Call(i18n.With(context.Background(), lang), ToolSearch, args, nil)
		want := i18n.T(lang, "mail-errors.list_incomplete")
		if !res.IsError || len(res.Content) == 0 || res.Content[0].Text != want || want == "" {
			t.Fatalf("lang=%s search tool = %+v, want error=%q", lang, res, want)
		}
	}
}

func TestListAllRequestedUIDsReturnedSucceeds(t *testing.T) {
	srv := newTestIMAP(t)
	s := newServiceWithAccount(t, srv)
	startPipeIMAP(t, s, "* SEARCH 1 2 3\r\n", func(peer net.Conn, _ string, _ []string) {
		for _, uid := range []int{1, 2, 3} {
			writePipeFetchRow(peer, uid, fmt.Sprintf("Msg %d", uid), fmt.Sprintf("snippet %d", uid))
		}
	})

	res, err := s.ListMessages(context.Background(), ListOptions{AccountID: "acc_test", Mailbox: "INBOX", Limit: 3})
	if err != nil {
		t.Fatalf("ListMessages: %v", err)
	}
	if len(res.Messages) != 3 {
		t.Fatalf("len = %d, want 3", len(res.Messages))
	}
}

func TestListEarlyPageStopDoesNotReportUnfetchedUIDs(t *testing.T) {
	srv := newTestIMAP(t)
	s := newServiceWithAccount(t, srv)
	s.fetch = pageFetch{batch: 1, reserve: time.Hour}
	startPipeIMAP(t, s, "* SEARCH 1 2 3\r\n", func(peer net.Conn, _ string, fields []string) {
		for _, uid := range parseUIDSetForTest(fields[3]) {
			writePipeFetchRow(peer, int(uid), fmt.Sprintf("Msg %d", uid), fmt.Sprintf("snippet %d", uid))
		}
	})

	res, err := s.ListMessages(context.Background(), ListOptions{AccountID: "acc_test", Mailbox: "INBOX", Limit: 3})
	if err != nil {
		t.Fatalf("ListMessages: %v", err)
	}
	if len(res.Messages) != 1 || !res.HasMore || res.NextBeforeUID != 3 {
		t.Fatalf("page = len %d HasMore=%v NextBeforeUID=%d, want 1/true/3", len(res.Messages), res.HasMore, res.NextBeforeUID)
	}
}

func TestListRPCRejectsOversizedRow(t *testing.T) {
	srv := newTestIMAP(t)
	s := newServiceWithAccount(t, srv)
	startPipeIMAP(t, s, "* SEARCH 1\r\n", func(peer net.Conn, _ string, _ []string) {
		writePipeFetchRow(peer, 1, strings.Repeat("a", 300<<10), "snippet")
	})

	run := s.Methods()
	params := json.RawMessage(`{"AccountID":"acc_test","Mailbox":"INBOX","Limit":1}`)
	_, err := run(context.Background(), "mail.list", params)
	var extErr *ext.Error
	if !errors.As(err, &extErr) || extErr.Code != "mail_list_too_large" {
		t.Fatalf("mail.list err = %v, want ext.Error code mail_list_too_large", err)
	}

	res := s.Call(context.Background(), ToolSearch, json.RawMessage(`{"account_id":"acc_test","limit":1}`), nil)
	want := i18n.T(i18n.En, "mail-errors.list_too_large")
	if !res.IsError || len(res.Content) == 0 || res.Content[0].Text != want {
		t.Fatalf("search tool = %+v, want error=%q", res, want)
	}
}

func fillSummarySubjectToSize(m MailSummary, target int64, escapeHTML bool) MailSummary {
	m.Subject = ""
	diff := target - encodedSummaryResponseLen(m, escapeHTML)
	if diff < 0 {
		panic("target smaller than empty summary")
	}
	m.Subject = strings.Repeat("\x01", int(diff/6)) + strings.Repeat("a", int(diff%6))
	return m
}

func TestListResponseBudgetBoundaries(t *testing.T) {
	base := MailSummary{AccountID: "acc_test", Mailbox: "INBOX", UID: 1}
	for _, escapeHTML := range []bool{false, true} {
		row := fillSummarySubjectToSize(base, maxListSummaryBytes, escapeHTML)
		if got := encodedSummaryResponseLen(row, escapeHTML); got != maxListSummaryBytes {
			t.Fatalf("escapeHTML=%v row len = %d, want %d", escapeHTML, got, maxListSummaryBytes)
		}
		if err := listResponseBudgetError(&ListResult{Messages: []MailSummary{row}}, escapeHTML); err != nil {
			t.Fatalf("escapeHTML=%v row at exact limit rejected: %v", escapeHTML, err)
		}
		over := row
		over.Subject += "a"
		err := listResponseBudgetError(&ListResult{Messages: []MailSummary{over}}, escapeHTML)
		var tooLarge *ListTooLargeError
		if !errors.As(err, &tooLarge) || !tooLarge.Row || tooLarge.Size != maxListSummaryBytes+1 || tooLarge.Limit != maxListSummaryBytes {
			t.Fatalf("escapeHTML=%v over row err = %#v, want row limit %d", escapeHTML, err, maxListSummaryBytes)
		}
	}

	page := &ListResult{Messages: make([]MailSummary, 64)}
	for i := range page.Messages {
		row := base
		row.UID = uint32(i + 1)
		page.Messages[i] = fillSummarySubjectToSize(row, maxListSummaryBytes, false)
	}
	page.Messages[63] = base
	page.Messages[63].UID = 64
	lastTarget := maxListResponseBytes - encodedListResponseLen(page, false) + encodedSummaryResponseLen(page.Messages[63], false)
	page.Messages[63] = fillSummarySubjectToSize(page.Messages[63], lastTarget, false)
	if got := encodedListResponseLen(page, false); got != maxListResponseBytes {
		t.Fatalf("page len = %d, want %d", got, maxListResponseBytes)
	}
	if err := listResponseBudgetError(page, false); err != nil {
		t.Fatalf("page at exact limit rejected: %v", err)
	}
	page.Messages[63].Subject += "a"
	err := listResponseBudgetError(page, false)
	var tooLarge *ListTooLargeError
	if !errors.As(err, &tooLarge) || tooLarge.Row || tooLarge.Size != maxListResponseBytes+1 || tooLarge.Limit != maxListResponseBytes {
		t.Fatalf("over page err = %#v, want page limit %d", err, maxListResponseBytes)
	}
}

func TestListResponseBudgetRapidProperty(t *testing.T) {
	randStr := func(rt *rapid.T, label string) string {
		return string(rapid.SliceOfN(rapid.Byte(), 0, 24).Draw(rt, label))
	}
	rapid.Check(t, func(rt *rapid.T) {
		rowLimit := int64(rapid.IntRange(1, 400).Draw(rt, "row_limit"))
		pageLimit := int64(rapid.IntRange(1, 1200).Draw(rt, "page_limit"))
		n := rapid.IntRange(0, 6).Draw(rt, "n")
		res := &ListResult{Messages: make([]MailSummary, n)}
		for i := range res.Messages {
			p := fmt.Sprintf("m%d", i)
			res.Messages[i] = MailSummary{
				AccountID: "acc_test", Mailbox: "INBOX", UID: uint32(i + 1),
				Subject: randStr(rt, p+"_subj"), Snippet: randStr(rt, p+"_snip"),
			}
		}
		for _, escapeHTML := range []bool{false, true} {
			rowOver, rowSize := false, int64(0)
			for _, m := range res.Messages {
				size := encodedSummaryResponseLen(m, escapeHTML)
				if size > rowLimit {
					rowOver, rowSize = true, size
					break
				}
			}
			pageSize := encodedListResponseLen(res, escapeHTML)
			err := listResponseBudgetErrorWithin(res, escapeHTML, rowLimit, pageLimit)
			var tooLarge *ListTooLargeError
			switch {
			case rowOver:
				if !errors.As(err, &tooLarge) || !tooLarge.Row || tooLarge.Size != rowSize || tooLarge.Limit != rowLimit {
					rt.Fatalf("escapeHTML=%v row over: err=%#v, want row size %d limit %d", escapeHTML, err, rowSize, rowLimit)
				}
			case pageSize > pageLimit:
				if !errors.As(err, &tooLarge) || tooLarge.Row || tooLarge.Size != pageSize || tooLarge.Limit != pageLimit {
					rt.Fatalf("escapeHTML=%v page over: err=%#v, want page size %d limit %d", escapeHTML, err, pageSize, pageLimit)
				}
			case err != nil:
				rt.Fatalf("escapeHTML=%v unexpected error: %v", escapeHTML, err)
			}
		}
	})
}

func TestEncodedListResponseLenExactParity(t *testing.T) {
	cases := []*ListResult{
		nil,
		{},
		{Messages: []MailSummary{}},
		{Messages: nil, HasMore: true, NextBeforeUID: 9, UIDValidity: 42, HeadersOnly: true},
		{
			Messages: []MailSummary{
				{},
				{
					AccountID: "acc_123456", Mailbox: "Work/2026", UID: 7, MessageID: "<id&1@example.com>",
					Subject: "Re: <tag> \"quote\" \\slash\\ \b\f\n\r\t \x00\x01\x1f    � \xff\xfe 中文",
					From:    Address{Name: "A<B>&\"C\"", Email: "a@example.com"},
					To:      []Address{{Name: "One", Email: "1@example.com"}, {Name: "", Email: "2@example.com"}},
					Date:    "2026-12-28T04:00:00Z", Snippet: "preview\r\nline2", Seen: true, Answered: true, Flagged: true, HasAttach: true,
				},
			},
			HasMore: true, NextBeforeUID: 4294967295, UIDValidity: 51, HeadersOnly: true,
		},
	}
	for i, res := range cases {
		for _, escapeHTML := range []bool{false, true} {
			var buf bytes.Buffer
			enc := json.NewEncoder(&buf)
			enc.SetEscapeHTML(escapeHTML)
			if err := enc.Encode(res); err != nil {
				t.Fatalf("case %d encode: %v", i, err)
			}
			if got := encodedListResponseLen(res, escapeHTML); got != int64(buf.Len()) {
				t.Fatalf("case %d escapeHTML=%v: encodedListResponseLen=%d, actual=%d\njson=%s", i, escapeHTML, got, buf.Len(), buf.String())
			}
		}
	}
	if got := encodedSummaryResponseLen(cases[4].Messages[1], false); got != int64(len(mustEncodeSummary(t, cases[4].Messages[1], false)))-1 {
		t.Fatalf("summary len = %d, want %d", got, len(mustEncodeSummary(t, cases[4].Messages[1], false))-1)
	}
}

func mustEncodeSummary(t *testing.T, m MailSummary, escapeHTML bool) []byte {
	t.Helper()
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(escapeHTML)
	if err := enc.Encode(m); err != nil {
		t.Fatalf("encode summary: %v", err)
	}
	return buf.Bytes()
}

func TestEncodedListResponseLenRapidParity(t *testing.T) {
	randBytes := func(rt *rapid.T, label string) string {
		return string(rapid.SliceOfN(rapid.Byte(), 0, 24).Draw(rt, label))
	}
	randAddresses := func(rt *rapid.T, label string) []Address {
		if rapid.Bool().Draw(rt, label+"_nil") {
			return nil
		}
		n := rapid.IntRange(0, 3).Draw(rt, label+"_n")
		out := make([]Address, n)
		for i := range out {
			out[i] = Address{Name: randBytes(rt, fmt.Sprintf("%s_%d_name", label, i)), Email: randBytes(rt, fmt.Sprintf("%s_%d_email", label, i))}
		}
		return out
	}
	rapid.Check(t, func(rt *rapid.T) {
		res := &ListResult{
			HasMore:       rapid.Bool().Draw(rt, "has_more"),
			NextBeforeUID: uint32(rapid.IntRange(0, 1<<20).Draw(rt, "next")),
			UIDValidity:   uint32(rapid.IntRange(0, 1<<20).Draw(rt, "validity")),
			HeadersOnly:   rapid.Bool().Draw(rt, "headers_only"),
		}
		if rapid.Bool().Draw(rt, "nil_messages") {
			res.Messages = nil
		} else {
			n := rapid.IntRange(0, 6).Draw(rt, "n")
			res.Messages = make([]MailSummary, n)
			for i := range res.Messages {
				p := fmt.Sprintf("m%d", i)
				res.Messages[i] = MailSummary{
					AccountID: MailAccountID(randBytes(rt, p+"_acc")),
					Mailbox:   randBytes(rt, p+"_box"),
					UID:       uint32(rapid.IntRange(0, 1<<30).Draw(rt, p+"_uid")),
					MessageID: MailMessageID(randBytes(rt, p+"_mid")),
					Subject:   randBytes(rt, p+"_subj"),
					From:      Address{Name: randBytes(rt, p+"_fname"), Email: randBytes(rt, p+"_femail")},
					To:        randAddresses(rt, p+"_to"),
					Date:      randBytes(rt, p+"_date"),
					Snippet:   randBytes(rt, p+"_snip"),
					Seen:      rapid.Bool().Draw(rt, p+"_seen"),
					Answered:  rapid.Bool().Draw(rt, p+"_ans"),
					Flagged:   rapid.Bool().Draw(rt, p+"_flag"),
					HasAttach: rapid.Bool().Draw(rt, p+"_att"),
				}
			}
		}
		for _, escapeHTML := range []bool{false, true} {
			var buf bytes.Buffer
			enc := json.NewEncoder(&buf)
			enc.SetEscapeHTML(escapeHTML)
			if err := enc.Encode(res); err != nil {
				rt.Fatalf("encode: %v", err)
			}
			if got := encodedListResponseLen(res, escapeHTML); got != int64(buf.Len()) {
				rt.Fatalf("escapeHTML=%v: len=%d, actual=%d", escapeHTML, got, buf.Len())
			}
		}
	})
}

func TestListErrorsLocalizedAcrossHTTPAndTools(t *testing.T) {
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		for _, tc := range []struct {
			name   string
			err    error
			status int
			code   string
			key    string
		}{
			{"list too large", &ListTooLargeError{Size: 10, Limit: 5}, http.StatusRequestEntityTooLarge, "mail_list_too_large", "mail-errors.list_too_large"},
			{"list incomplete", &IncompleteListError{}, http.StatusBadGateway, "mail_list_incomplete", "mail-errors.list_incomplete"},
			{"response too large", &ResponseTooLargeError{}, http.StatusRequestEntityTooLarge, "mail_response_too_large", "mail-errors.response_too_large"},
			{"attachment too large", fmt.Errorf("%w: 30000000 bytes, the limit is 26214400", ErrAttachmentTooLarge), http.StatusRequestEntityTooLarge, "mail_attachment_too_large", "mail-errors.attachment_too_large"},
		} {
			if got := statusFor(tc.err); got != tc.status {
				t.Fatalf("%s statusFor = %d, want %d", tc.name, got, tc.status)
			}
			w := httptest.NewRecorder()
			writeError(localWriter{w, lang}, tc.status, tc.err)
			var out map[string]string
			if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
				t.Fatalf("%s lang=%s invalid JSON: %v", tc.name, lang, err)
			}
			want := i18n.T(lang, tc.key)
			if out["code"] != tc.code || out["error"] != want || want == "" {
				t.Fatalf("%s lang=%s body = %v, want code=%s error=%q", tc.name, lang, out, tc.code, want)
			}
			if got := toolError(i18n.With(context.Background(), lang), tc.err); got != want {
				t.Fatalf("%s lang=%s toolError = %q, want %q", tc.name, lang, got, want)
			}
		}
	}
}
