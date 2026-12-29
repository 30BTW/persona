package inboxsend

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/cliwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/mailwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type codedError struct {
	code   string
	status int
	msg    string
}

func (e codedError) Error() string   { return e.msg }
func (e codedError) Code() string    { return e.code }
func (e codedError) HTTPStatus() int { return e.status }

type statusOnlyError struct {
	status int
	msg    string
}

func (e statusOnlyError) Error() string   { return e.msg }
func (e statusOnlyError) HTTPStatus() int { return e.status }

func TestMailCodeAndStatus(t *testing.T) {
	cases := []struct {
		name      string
		err       error
		code      string
		status    int
		tooLarge  bool
		largeCode string
	}{
		{"coded oversize", codedError{code: CodeMailMessageTooLarge, status: http.StatusRequestEntityTooLarge, msg: "large"},
			CodeMailMessageTooLarge, http.StatusRequestEntityTooLarge, true, CodeMailMessageTooLarge},
		{"rpc attachment", &rpc.Error{Code: CodeMailAttachmentTooLarge, Message: "large"},
			CodeMailAttachmentTooLarge, http.StatusRequestEntityTooLarge, true, CodeMailAttachmentTooLarge},
		{"wrapped rpc response", fmt.Errorf("wrapped: %w", &rpc.Error{Code: CodeMailResponseTooLarge, Message: "large"}),
			CodeMailResponseTooLarge, http.StatusRequestEntityTooLarge, true, CodeMailResponseTooLarge},
		{"rpc too large", &rpc.Error{Code: CodeTooLarge, Message: "large"},
			CodeTooLarge, http.StatusRequestEntityTooLarge, true, CodeTooLarge},
		{"status only", statusOnlyError{status: http.StatusRequestEntityTooLarge, msg: "large"},
			"", http.StatusRequestEntityTooLarge, true, CodeMailMessageTooLarge},
		{"rpc frame limit", rpc.ErrMessageTooLarge,
			"", http.StatusRequestEntityTooLarge, true, CodeMailMessageTooLarge},
		{"no account sentinel", mailwire.ErrNoAccount, "", http.StatusNotFound, false, CodeMailMessageTooLarge},
		{"account exists sentinel", mailwire.ErrAccountExists, "", http.StatusConflict, false, CodeMailMessageTooLarge},
		{"unknown account", &rpc.Error{Code: "mail_account_unknown"}, "mail_account_unknown", http.StatusNotFound, false, CodeMailMessageTooLarge},
		{"uid validity", &rpc.Error{Code: "mail_uid_validity_changed"}, "mail_uid_validity_changed", http.StatusConflict, false, CodeMailMessageTooLarge},
		{"rate limited", &rpc.Error{Code: "rate_limited"}, "rate_limited", http.StatusTooManyRequests, false, CodeMailMessageTooLarge},
		{"generic", errors.New("boom"), "", http.StatusBadGateway, false, CodeMailMessageTooLarge},
		{"nil", nil, "", http.StatusBadGateway, false, CodeMailMessageTooLarge},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := MailCode(tc.err); got != tc.code {
				t.Errorf("MailCode = %q, want %q", got, tc.code)
			}
			if got := MailStatus(tc.err); got != tc.status {
				t.Errorf("MailStatus = %d, want %d", got, tc.status)
			}
			if got := MailTooLarge(tc.err); got != tc.tooLarge {
				t.Errorf("MailTooLarge = %v, want %v", got, tc.tooLarge)
			}
			if tc.tooLarge {
				if got := MailTooLargeCode(tc.err); got != tc.largeCode {
					t.Errorf("MailTooLargeCode = %q, want %q", got, tc.largeCode)
				}
			}
		})
	}
}

func TestMailReplyBuildsThreadingHeaders(t *testing.T) {
	orig := &mailwire.MailMessage{
		MailSummary: mailwire.MailSummary{
			Subject:   "Weekly report",
			MessageID: "<m2@example.com>",
			From:      mailwire.Address{Name: "HR", Email: "hr@example.com"},
			Date:      "2026-12-01T03:00:00Z",
		},
		Text:       "Please confirm\nThanks",
		References: []string{"<m1@example.com>"},
	}
	req := MailReply(i18n.En, "acc1", orig, "Received")
	if req.AccountID != "acc1" || req.Subject != "Re: Weekly report" || req.InReplyTo != "<m2@example.com>" ||
		req.References != "<m1@example.com> <m2@example.com>" || len(req.To) != 1 || req.To[0].Email != "hr@example.com" {
		t.Fatalf("reply = %+v", req)
	}
	attribution := i18n.T(i18n.En, "hub-inbox.reply_attribution", i18n.Args{"date": orig.Date, "from": "HR"})
	if !strings.HasPrefix(req.Text, "Received\n\n"+attribution+"\n") || !strings.Contains(req.Text, "> Please confirm\n> Thanks") {
		t.Fatalf("body = %q", req.Text)
	}
	kept := MailReply(i18n.En, "acc1", &mailwire.MailMessage{MailSummary: mailwire.MailSummary{Subject: "RE: x"}}, "y")
	if kept.Subject != "RE: x" {
		t.Fatal("kept an existing Re:")
	}
	var lines []string
	for i := 0; i < 50; i++ {
		lines = append(lines, fmt.Sprintf("line %d", i))
	}
	capped := MailReply(i18n.En, "acc1", &mailwire.MailMessage{MailSummary: mailwire.MailSummary{Subject: "Many"}, Text: strings.Join(lines, "\n")}, "ok")
	if !strings.Contains(capped.Text, "> line 39") || strings.Contains(capped.Text, "> line 40") {
		t.Fatal("quote was not capped at 40 lines")
	}
	if nilReq := MailReply(i18n.En, "acc1", nil, "text"); nilReq.AccountID != "acc1" || nilReq.Text != "text" {
		t.Fatalf("nil original reply = %+v", nilReq)
	}
}

type fakeMail struct {
	mu       sync.Mutex
	orig     *mailwire.MailMessage
	getErr   error
	listRes  *mailwire.ListResult
	listErr  error
	sendErr  error
	listOpts []mailwire.ListOptions
	sends    []mailwire.SendRequest
	hook     func(context.Context) error
}

func (m *fakeMail) GetMessage(context.Context, string, uint32, string) (*mailwire.MailMessage, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.getErr != nil {
		return nil, m.getErr
	}
	return m.orig, nil
}

func (m *fakeMail) ListMessages(ctx context.Context, opts mailwire.ListOptions) (*mailwire.ListResult, error) {
	m.mu.Lock()
	m.listOpts = append(m.listOpts, opts)
	hook := m.hook
	res, err := m.listRes, m.listErr
	m.mu.Unlock()
	if hook != nil {
		if hookErr := hook(ctx); hookErr != nil {
			return nil, hookErr
		}
	}
	return res, err
}

func (m *fakeMail) Send(_ context.Context, req mailwire.SendRequest) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.sendErr != nil {
		return m.sendErr
	}
	m.sends = append(m.sends, req)
	return nil
}

func TestReplyMailFullMessage(t *testing.T) {
	mail := &fakeMail{orig: &mailwire.MailMessage{
		MailSummary: mailwire.MailSummary{
			Subject:   "Question",
			MessageID: "<q1@example.com>",
			From:      mailwire.Address{Email: "sender@example.com"},
		},
		Text: "When?",
	}}
	if err := ReplyMail(context.Background(), mail, i18n.En, "acc", 7, "INBOX", "Now"); err != nil {
		t.Fatal(err)
	}
	if len(mail.listOpts) != 0 || len(mail.sends) != 1 {
		t.Fatalf("list calls = %d, sends = %d", len(mail.listOpts), len(mail.sends))
	}
	sent := mail.sends[0]
	if sent.InReplyTo != "<q1@example.com>" || sent.Subject != "Re: Question" || !strings.HasPrefix(sent.Text, "Now\n\n") {
		t.Fatalf("sent = %+v", sent)
	}
}

func TestReplyMailOversizeFallsBackToBoundedSummary(t *testing.T) {
	oversize := &rpc.Error{Code: CodeMailMessageTooLarge, Message: "message too large: 60 bytes, the limit is 50"}
	for _, getErr := range []error{
		oversize,
		codedError{code: CodeMailMessageTooLarge, status: http.StatusRequestEntityTooLarge, msg: "too large"},
	} {
		mail := &fakeMail{
			getErr: getErr,
			listRes: &mailwire.ListResult{Messages: []mailwire.MailSummary{{
				AccountID: "acc", Mailbox: "INBOX", UID: 7,
				MessageID: "<m7@example.com>", Subject: "Big report",
				From:    mailwire.Address{Name: "Sender", Email: "sender@example.com"},
				Date:    "2026-12-01T00:00:00Z",
				Snippet: "bounded summary",
			}}},
		}
		if err := ReplyMail(context.Background(), mail, i18n.En, "acc", 7, "INBOX", "Thanks"); err != nil {
			t.Fatalf("ReplyMail: %v", err)
		}
		if len(mail.listOpts) != 1 {
			t.Fatalf("list calls = %d, want 1", len(mail.listOpts))
		}
		got := mail.listOpts[0]
		if got.AccountID != "acc" || got.Mailbox != "INBOX" || got.Limit != 1 || got.BeforeUID != 8 {
			t.Fatalf("list options = %+v", got)
		}
		if len(mail.sends) != 1 {
			t.Fatalf("sends = %d, want 1", len(mail.sends))
		}
		sent := mail.sends[0]
		if len(sent.To) != 1 || sent.To[0].Email != "sender@example.com" || sent.Subject != "Re: Big report" ||
			sent.InReplyTo != "<m7@example.com>" || sent.References != "<m7@example.com>" {
			t.Fatalf("sent = %+v", sent)
		}
		if !strings.HasPrefix(sent.Text, "Thanks\n\n") || !strings.Contains(sent.Text, "> bounded summary") {
			t.Fatalf("sent text = %q", sent.Text)
		}
	}
}

func TestReplyMailOversizeWithoutUsableSummaryReturnsOversizeError(t *testing.T) {
	oversize := &rpc.Error{Code: CodeMailMessageTooLarge, Message: "message too large"}
	cases := []struct {
		name      string
		uid       uint32
		listRes   *mailwire.ListResult
		listErr   error
		listCalls int
	}{
		{"list fails", 7, nil, errors.New("list failed"), 1},
		{"nil result", 7, nil, nil, 1},
		{"empty result", 7, &mailwire.ListResult{}, nil, 1},
		{"two unmatched summaries", 7, &mailwire.ListResult{Messages: []mailwire.MailSummary{
			{UID: 8, From: mailwire.Address{Email: "a@example.com"}},
			{UID: 9, From: mailwire.Address{Email: "b@example.com"}},
		}}, nil, 1},
		{"uid mismatch", 7, &mailwire.ListResult{Messages: []mailwire.MailSummary{
			{UID: 8, From: mailwire.Address{Email: "a@example.com"}},
		}}, nil, 1},
		{"missing sender", 7, &mailwire.ListResult{Messages: []mailwire.MailSummary{
			{UID: 7, MessageID: "<m7@example.com>", From: mailwire.Address{Name: "Only Name"}},
		}}, nil, 1},
		{"zero uid older summary", 7, &mailwire.ListResult{Messages: []mailwire.MailSummary{
			{UID: 0, MessageID: "<older@example.com>", From: mailwire.Address{Email: "older@example.com"}, Snippet: "older mail"},
		}}, nil, 1},
		{"missing message id", 7, &mailwire.ListResult{Messages: []mailwire.MailSummary{
			{UID: 7, From: mailwire.Address{Email: "a@example.com"}, Snippet: "summary"},
		}}, nil, 1},
		{"blank message id", 7, &mailwire.ListResult{Messages: []mailwire.MailSummary{
			{UID: 7, MessageID: " \t ", From: mailwire.Address{Email: "a@example.com"}, Snippet: "summary"},
		}}, nil, 1},
		{"zero uid", 0, &mailwire.ListResult{Messages: []mailwire.MailSummary{
			{UID: 0, MessageID: "<m0@example.com>", From: mailwire.Address{Email: "a@example.com"}},
		}}, nil, 0},
		{"max uid", math.MaxUint32, &mailwire.ListResult{Messages: []mailwire.MailSummary{
			{UID: math.MaxUint32, MessageID: "<max@example.com>", From: mailwire.Address{Email: "a@example.com"}},
		}}, nil, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mail := &fakeMail{getErr: oversize, listRes: tc.listRes, listErr: tc.listErr}
			err := ReplyMail(context.Background(), mail, i18n.En, "acc", tc.uid, "INBOX", "Thanks")
			if err != oversize {
				t.Fatalf("error = %v, want original oversize error", err)
			}
			if len(mail.listOpts) != tc.listCalls || len(mail.sends) != 0 {
				t.Fatalf("list calls = %d, sends = %d; want %d, 0", len(mail.listOpts), len(mail.sends), tc.listCalls)
			}
		})
	}
}

func TestReplyMailRejectsZeroUIDOlderSummaryAndMissingMessageID(t *testing.T) {
	oversize := &rpc.Error{Code: CodeMailMessageTooLarge, Message: "message too large"}
	cases := []struct {
		name    string
		summary mailwire.MailSummary
	}{
		{"older summary with zero uid", mailwire.MailSummary{
			UID: 0, MessageID: "<older@example.com>", From: mailwire.Address{Email: "older@example.com"}, Snippet: "older mail",
		}},
		{"matching uid without message id", mailwire.MailSummary{
			UID: 7, From: mailwire.Address{Email: "sender@example.com"}, Snippet: "summary",
		}},
		{"matching uid with blank message id", mailwire.MailSummary{
			UID: 7, MessageID: " \t ", From: mailwire.Address{Email: "sender@example.com"}, Snippet: "summary",
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mail := &fakeMail{
				getErr:  oversize,
				listRes: &mailwire.ListResult{Messages: []mailwire.MailSummary{tc.summary}},
			}
			err := ReplyMail(context.Background(), mail, i18n.En, "acc", 7, "INBOX", "Thanks")
			if err != oversize {
				t.Fatalf("error = %v, want original oversize error", err)
			}
			if len(mail.listOpts) != 1 || len(mail.sends) != 0 {
				t.Fatalf("list calls = %d, sends = %d; want 1, 0", len(mail.listOpts), len(mail.sends))
			}
		})
	}
}

func TestReplyMailNonOversizeErrorDoesNotFallBack(t *testing.T) {
	missing := &rpc.Error{Code: "mail_account_unknown", Message: "missing"}
	mail := &fakeMail{getErr: missing}
	err := ReplyMail(context.Background(), mail, i18n.En, "acc", 7, "INBOX", "Thanks")
	if err != missing || len(mail.listOpts) != 0 || len(mail.sends) != 0 {
		t.Fatalf("error = %v, list calls = %d, sends = %d", err, len(mail.listOpts), len(mail.sends))
	}
}

func TestReplyMailSendErrorReturned(t *testing.T) {
	sendErr := &rpc.Error{Code: CodeMailMessageTooLarge, Message: "reply too large"}
	mail := &fakeMail{
		orig:    &mailwire.MailMessage{MailSummary: mailwire.MailSummary{Subject: "S", From: mailwire.Address{Email: "a@example.com"}}},
		sendErr: sendErr,
	}
	if err := ReplyMail(context.Background(), mail, i18n.En, "acc", 7, "INBOX", "Thanks"); err != sendErr {
		t.Fatalf("error = %v, want send error", err)
	}
	if len(mail.listOpts) != 0 || len(mail.sends) != 0 {
		t.Fatalf("list calls = %d, sends = %d", len(mail.listOpts), len(mail.sends))
	}
}

func TestReplyMailContextCancellationDuringFallbackReturnsOversize(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	oversize := &rpc.Error{Code: CodeMailMessageTooLarge, Message: "message too large"}
	mail := &fakeMail{getErr: oversize, hook: func(ctx context.Context) error { return ctx.Err() }}
	err := ReplyMail(ctx, mail, i18n.En, "acc", 7, "INBOX", "Thanks")
	if err != oversize || len(mail.sends) != 0 {
		t.Fatalf("error = %v, sends = %d; want original oversize error and no send", err, len(mail.sends))
	}
}

type concurrentMail struct {
	mu    sync.Mutex
	sends []mailwire.SendRequest
}

func (m *concurrentMail) GetMessage(_ context.Context, _ string, uid uint32, _ string) (*mailwire.MailMessage, error) {
	if uid%2 == 0 {
		return &mailwire.MailMessage{
			MailSummary: mailwire.MailSummary{UID: uid, Subject: fmt.Sprintf("Subject %d", uid), MessageID: mailwire.MailMessageID(fmt.Sprintf("<%d@example.com>", uid)), From: mailwire.Address{Email: "sender@example.com"}},
			Text:        "body",
		}, nil
	}
	return nil, &rpc.Error{Code: CodeMailMessageTooLarge, Message: "too large"}
}

func (m *concurrentMail) ListMessages(_ context.Context, opts mailwire.ListOptions) (*mailwire.ListResult, error) {
	uid := opts.BeforeUID - 1
	if opts.Limit != 1 || uid == 0 {
		return nil, errors.New("unexpected list options")
	}
	return &mailwire.ListResult{Messages: []mailwire.MailSummary{{
		UID: uid, Subject: fmt.Sprintf("Subject %d", uid), MessageID: mailwire.MailMessageID(fmt.Sprintf("<%d@example.com>", uid)),
		From: mailwire.Address{Email: "sender@example.com"}, Snippet: "summary",
	}}}, nil
}

func (m *concurrentMail) Send(_ context.Context, req mailwire.SendRequest) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sends = append(m.sends, req)
	return nil
}

func TestReplyMailConcurrent(t *testing.T) {
	mail := &concurrentMail{}
	const n = 32
	errs := make(chan error, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			uid := uint32(i + 1)
			err := ReplyMail(context.Background(), mail, i18n.En, "acc", uid, "INBOX", fmt.Sprintf("reply %d", uid))
			if err != nil {
				errs <- fmt.Errorf("uid %d: %w", uid, err)
				return
			}
			errs <- nil
		}(i)
	}
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("concurrent ReplyMail calls did not finish")
	}
	close(errs)
	for err := range errs {
		if err != nil {
			t.Error(err)
		}
	}
	mail.mu.Lock()
	defer mail.mu.Unlock()
	if len(mail.sends) != n {
		t.Fatalf("sends = %d, want %d", len(mail.sends), n)
	}
}

func TestRefusalMapsOversizeAndExistingReasons(t *testing.T) {
	oversizeMessage := i18n.T(i18n.En, "inbox-errors.send_too_large")
	cannotReply := i18n.ErrEnglish("inbox-errors.cannot_reply")
	cases := []struct {
		name string
		err  error
		code string
		data string
	}{
		{"coded oversize", codedError{code: CodeMailMessageTooLarge, status: http.StatusRequestEntityTooLarge, msg: "large"}, CodeMailMessageTooLarge, ""},
		{"rpc message oversize", &rpc.Error{Code: CodeMailMessageTooLarge}, CodeMailMessageTooLarge, ""},
		{"rpc attachment oversize", &rpc.Error{Code: CodeMailAttachmentTooLarge}, CodeMailAttachmentTooLarge, ""},
		{"rpc response oversize", &rpc.Error{Code: CodeMailResponseTooLarge}, CodeMailResponseTooLarge, ""},
		{"rpc too large", &rpc.Error{Code: CodeTooLarge}, CodeTooLarge, ""},
		{"status only oversize", statusOnlyError{status: http.StatusRequestEntityTooLarge, msg: "large"}, CodeMailMessageTooLarge, ""},
		{"cannot reply", cannotReply, assistantwire.CodeInboxSourceUnavailable, ""},
		{"connector cannot reply", connector.ErrCannotReply, assistantwire.CodeInboxCannotReply, ""},
		{"not installed", &cliwire.Error{Kind: cliwire.KindNotInstalled}, assistantwire.CodeInboxSourceUnavailable, ""},
		{"not logged in", &cliwire.Error{Kind: cliwire.KindNotLoggedIn}, assistantwire.CodeInboxSourceSignedOut, ""},
		{"missing permission", &cliwire.Error{Kind: cliwire.KindMissingPermission}, assistantwire.CodeInboxSendDenied, ""},
		{"bot not in chat", &cliwire.Error{Kind: cliwire.KindBotNotInChat}, assistantwire.CodeInboxBotNotInChat, ""},
		{"cli rate limited", &cliwire.Error{Kind: cliwire.KindRateLimited, RetryAfter: 5 * time.Second}, assistantwire.CodeInboxSendRateLimited, `{"retry_after":5}`},
		{"extension rate limited", &rpc.Error{Code: proto.ToolErrorRateLimited, Data: json.RawMessage(`{"retry_after":29.2}`)}, assistantwire.CodeInboxSendRateLimited, `{"retry_after":30}`},
		{"extension named reason", &rpc.Error{Code: assistantwire.CodeInboxSendDenied, Message: "private"}, assistantwire.CodeInboxSendDenied, ""},
		{"unknown", errors.New("private"), assistantwire.CodeInboxSendFailed, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := Refusal(tc.err, cannotReply)
			if got.Code != tc.code || string(got.Data) != tc.data || got.Message == "" {
				t.Fatalf("Refusal = code %q data %q message %q; want code %q data %q", got.Code, got.Data, got.Message, tc.code, tc.data)
			}
			if strings.HasPrefix(tc.code, "mail_") || tc.code == CodeTooLarge {
				if got.Message != oversizeMessage {
					t.Fatalf("oversize message = %q, want %q", got.Message, oversizeMessage)
				}
			}
		})
	}
}

func TestSendErrorFallsBackForUnknownCode(t *testing.T) {
	got := SendError("unknown_code", 0)
	if got.Code != "unknown_code" || got.Message != i18n.T(i18n.En, "inbox-errors.send_failed") {
		t.Fatalf("SendError = %+v", got)
	}
}

func TestFailuresOversizeEntries(t *testing.T) {
	for _, code := range []string{CodeMailMessageTooLarge, CodeMailAttachmentTooLarge, CodeMailResponseTooLarge, CodeTooLarge} {
		f, ok := Failures[code]
		if !ok || f.Status() != http.StatusRequestEntityTooLarge || f.Retryable() || f.Key() != "inbox-errors.send_too_large" {
			t.Fatalf("Failures[%q] = %+v, ok=%v", code, f, ok)
		}
		if got := CodeOf(&rpc.Error{Code: code}, Sentinels{}); got != code {
			t.Fatalf("CodeOf(%q) = %q", code, got)
		}
	}
}

func TestRefusalConcurrent(t *testing.T) {
	const n = 32
	results := make(chan *rpc.Error, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			var err error
			switch i % 4 {
			case 0:
				err = codedError{code: CodeMailMessageTooLarge, status: http.StatusRequestEntityTooLarge, msg: "large"}
			case 1:
				err = &rpc.Error{Code: CodeMailAttachmentTooLarge}
			case 2:
				err = &cliwire.Error{Kind: cliwire.KindBotNotInChat}
			default:
				err = errors.New("boom")
			}
			results <- Refusal(err, nil)
		}(i)
	}
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("concurrent Refusal calls did not finish")
	}
	close(results)
	want := map[string]bool{
		CodeMailMessageTooLarge: true, CodeMailAttachmentTooLarge: true,
		assistantwire.CodeInboxBotNotInChat: true, assistantwire.CodeInboxSendFailed: true,
	}
	for got := range results {
		if got == nil || !want[got.Code] || got.Message == "" {
			t.Errorf("Refusal = %+v", got)
		}
	}
}
