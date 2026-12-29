package program

import (
	"context"
	"encoding/json"
	"errors"
	"mime"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/mailwire"
)

func TestHandleAttachmentSanitizesTraversalAndControlFilenames(t *testing.T) {
	srv := newTestIMAP(t)
	s := newServiceWithAccount(t, srv)
	ctx := t.Context()

	for _, tc := range []struct {
		name      string
		rawHeader string
		wantName  string
	}{
		{"posix traversal", "Content-Disposition: attachment; filename=\"../../etc/passwd\"\r\n", "passwd"},
		{"windows traversal", "Content-Disposition: attachment; filename=\"..\\\\..\\\\evil.exe\"\r\n", "evil.exe"},
		{"nested path", "Content-Disposition: attachment; filename=\"a/b/report.pdf\"\r\n", "report.pdf"},
		{"dotdot only", "Content-Disposition: attachment; filename=\"..\"\r\n", "attachment"},
		{"crlf in rfc2231", "Content-Disposition: attachment; filename*=utf-8''evil%0D%0A.html\r\n", "evil.html"},
		{"nul in rfc2231", "Content-Disposition: attachment; filename*=utf-8''bad%00name.txt\r\n", "badname.txt"},
		{"cjk preserved", "Content-Disposition: attachment; filename=\"" + cjkName + "\"\r\n", cjkName},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := namedAttachmentMessage("Content-Type: application/octet-stream\r\n" + tc.rawHeader)
			uid := uint32(srv.appendMessage(t, "INBOX", raw))
			msg, err := s.GetMessage(ctx, "acc_test", uid, "INBOX")
			if err != nil || len(msg.Attachments) != 1 {
				t.Fatalf("GetMessage = %+v, %v", msg, err)
			}
			att := msg.Attachments[0]
			rec := httptest.NewRecorder()
			s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/mail/messages/acc_test/"+itoa(uid)+"/attachments/"+att.ID.String(), nil))
			if rec.Code != http.StatusOK || rec.Body.String() != "abc" {
				t.Fatalf("download = %d %q", rec.Code, rec.Body.String())
			}
			disp := rec.Header().Get("Content-Disposition")
			mt, params, err := mime.ParseMediaType(disp)
			if err != nil || mt != "attachment" {
				t.Fatalf("Content-Disposition = %q (err=%v), want attachment", disp, err)
			}
			got := params["filename"]
			if got != tc.wantName {
				t.Fatalf("sanitized filename = %q, want %q (header=%q)", got, tc.wantName, disp)
			}
			if strings.ContainsAny(got, "/\\\r\n\x00") || got == "." || got == ".." {
				t.Fatalf("unsafe filename leaked into Content-Disposition: %q", got)
			}
		})
	}
}

func TestMailFileRPCRejectsNegativeLimit(t *testing.T) {
	srv := newTestIMAP(t)
	s := newServiceWithAccount(t, srv)
	run := s.Methods(testManifest(t))

	raw, _ := json.Marshal(mailwire.MessageRef{
		Account:    "acc_test",
		Mailbox:    "INBOX",
		UID:        1,
		Attachment: MailAttachmentID("1-" + strings.Repeat("0", 64)),
		Max:        -1,
	})
	_, err := run(t.Context(), "mail.file", raw)
	var extErr *ext.Error
	if !errors.As(err, &extErr) || extErr.Code != "invalid_params" {
		t.Fatalf("mail.file(Max=-1) err = %#v, want invalid_params", err)
	}
}

func TestSendHTTPAndRPCRoutesRejectSubjectControlAndEnvelopeInjection(t *testing.T) {
	srv := newTestIMAP(t)
	s := newServiceWithAccount(t, srv)
	var sends atomic.Int32
	s.sendMail = func(context.Context, *MailAccount, string, []string, []byte) error {
		sends.Add(1)
		return nil
	}
	run := s.Methods(testManifest(t))

	for _, tc := range []struct {
		name string
		body string
	}{
		{"subject crlf", `{"account_id":"acc_test","to":[{"email":"ok@example.com"}],"subject":"hi\r\nBcc: evil@example.com","text":"body"}`},
		{"subject nul", `{"account_id":"acc_test","to":[{"email":"ok@example.com"}],"subject":"hi\u0000nul","text":"body"}`},
		{"rcpt esmtp param injection", `{"account_id":"acc_test","to":[{"email":"ok@example.com> NOTIFY=FAILURE"}],"subject":"hi","text":"body"}`},
		{"rcpt multi-address injection", `{"account_id":"acc_test","to":[{"email":"ok@example.com>, <evil@example.com"}],"subject":"hi","text":"body"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, _ := doJSON(t, s, http.MethodPost, "/api/v1/mail/send", tc.body)
			if code != http.StatusBadRequest {
				t.Fatalf("HTTP /api/v1/mail/send = %d, want 400", code)
			}
			if _, err := run(t.Context(), "mail.reply", json.RawMessage(tc.body)); err == nil {
				t.Fatalf("RPC mail.reply accepted %s", tc.name)
			}
		})
	}
	if sends.Load() != 0 {
		t.Fatalf("rejected send payloads triggered %d transport calls, want 0", sends.Load())
	}
}

func TestCachedIntakePanicDoesNotDeadlockWaiters(t *testing.T) {
	s, err := newTestService(t.TempDir(), newMemRecords())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	leaderStarted := make(chan struct{})
	releasePanic := make(chan struct{})
	leaderDone := make(chan any, 1)
	go func() {
		defer func() { leaderDone <- recover() }()
		_, _ = s.cachedIntake(t.Context(), "acc_panic", func() ([]string, error) {
			close(leaderStarted)
			<-releasePanic
			panic("boom")
		})
	}()

	<-leaderStarted
	waiterDone := make(chan error, 1)
	go func() {
		boxes, err := s.cachedIntake(t.Context(), "acc_panic", func() ([]string, error) {
			return []string{"INBOX", "Recovered"}, nil
		})
		if err != nil || len(boxes) != 2 || boxes[1] != "Recovered" {
			waiterDone <- errors.New("waiter did not recover cleanly")
			return
		}
		waiterDone <- nil
	}()

	// Wait until waiter is queued on e.ready? Trigger panic; whether waiter entered
	// before or after panic, it MUST complete without deadlocking.
	close(releasePanic)
	if r := <-leaderDone; r != "boom" {
		t.Fatalf("leader recover = %v, want boom", r)
	}
	select {
	case err := <-waiterDone:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("waiter deadlocked after leader panic in cachedIntake")
	}
}

func TestPendingMovesTableBounded(t *testing.T) {
	var m moves
	noop := func(context.Context) (MoveOutcome, error) { return MoveOutcome{}, nil }
	tokens := make([]string, 0, maxPendingMoves+40)
	for i := range maxPendingMoves + 40 {
		args := json.RawMessage(`{"uid":` + itoa(uint32(i+1)) + `}`)
		tokens = append(tokens, m.add(args, noop))
	}
	m.mu.Lock()
	gotLen := len(m.pending)
	m.mu.Unlock()
	if gotLen != maxPendingMoves {
		t.Fatalf("len(pending) = %d, want %d", gotLen, maxPendingMoves)
	}
	// Oldest tokens were evicted; newest token remains valid.
	oldestArgs := json.RawMessage(`{"uid":1}`)
	if fn := m.take(tokens[0], oldestArgs); fn != nil {
		t.Fatal("evicted oldest token was still redeemable")
	}
	newestIdx := len(tokens) - 1
	newestArgs := json.RawMessage(`{"uid":` + itoa(uint32(newestIdx+1)) + `}`)
	if fn := m.take(tokens[newestIdx], newestArgs); fn == nil {
		t.Fatal("newest token was unexpectedly evicted")
	}
}
