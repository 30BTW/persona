//go:build !assistant_shard || assistant_inbox

package assistant

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// A transient read gets background recovery rounds before the apps show a notice.
// Only mail rounds count; one good read starts a fresh episode for that account.
func TestInboxTransientMailNoticeRecovery(t *testing.T) {
	b := newInbox()
	names := map[string]string{"mail": "Mail"}
	failed := func(code string) assistantwire.InboxRound {
		return assistantwire.InboxRound{Names: names, Mail: &assistantwire.InboxMailRead{Failed: []assistantwire.InboxMailFailed{
			{ID: "work", Email: "work@example.com", ReadError: code},
		}}}
	}
	for i, code := range []string{assistantwire.ReadTimeout, assistantwire.ReadFailed, assistantwire.ReadRateLimited} {
		changed := b.sources.RecordReads(failed(code))
		want := 0
		if i == 2 {
			want = 1
		}
		if got := len(mailErrsOf(b)); got != want || changed != (i == 2) {
			t.Fatalf("failure %d: notices=%d changed=%v", i+1, got, changed)
		}
		if b.sources.RecordReads(assistantwire.InboxRound{Names: names}) {
			t.Fatal("a non-mail round changed the mail notice")
		}
	}
	if mailErrsOf(b)["work"].ReadError != assistantwire.ReadRateLimited {
		t.Fatal("the notice does not carry the latest failure")
	}
	if !b.sources.RecordReads(assistantwire.InboxRound{Names: names, Mail: &assistantwire.InboxMailRead{}}) || len(mailErrsOf(b)) != 0 {
		t.Fatal("recovery did not immediately clear the notice")
	}
	if b.sources.RecordReads(failed(assistantwire.ReadTimeout)) || len(mailErrsOf(b)) != 0 {
		t.Fatal("a fresh episode immediately showed a notice")
	}
	if !b.sources.RecordReads(failed(assistantwire.ReadLoginRefused)) || mailErrsOf(b)["work"].ReadError != assistantwire.ReadLoginRefused {
		t.Fatal("a refused login was not shown immediately")
	}
	b.sources.RecordReads(failed(assistantwire.ReadTimeout))
	if len(mailErrsOf(b)) != 1 {
		t.Fatal("another failed read cleared an already visible notice")
	}
}

func TestInboxTransientMailNoticeAccountsAndRemoval(t *testing.T) {
	b := newInbox()
	r := assistantwire.InboxRound{Names: map[string]string{"mail": "Mail"}, Mail: &assistantwire.InboxMailRead{Failed: []assistantwire.InboxMailFailed{
		{ID: "first", ReadError: assistantwire.ReadTimeout},
	}}}
	b.sources.RecordReads(r)
	b.sources.RecordReads(r)
	r.Mail.Failed = append(r.Mail.Failed, assistantwire.InboxMailFailed{ID: "second", ReadError: assistantwire.ReadTimeout})
	b.sources.RecordReads(r)
	if len(mailErrsOf(b)) != 1 || mailErrsOf(b)["first"].ID != "first" {
		t.Fatalf("failure counts leaked between accounts: %+v", mailErrsOf(b))
	}
	// Removing an account from a complete mail round resets its pending failures.
	r.Mail.Failed = r.Mail.Failed[:1]
	b.sources.RecordReads(r)
	r.Mail.Failed = r.Mail.Failed[0:0]
	r.Mail.Failed = append(r.Mail.Failed, assistantwire.InboxMailFailed{ID: "second", ReadError: assistantwire.ReadTimeout})
	b.sources.RecordReads(r)
	if len(mailErrsOf(b)) != 0 {
		t.Fatal("a removed account retained its pending failures")
	}
	b.sources.RecordReads(r)
	b.sources.RecordReads(assistantwire.InboxRound{Names: map[string]string{}})
	if b.sources.RecordReads(r) || len(mailErrsOf(b)) != 0 {
		t.Fatal("removing mail did not reset its pending failures")
	}
}

// The real collection/API path suppresses the first two notices, tells clients at
// the threshold without new mail, and clears immediately when the account recovers.
func TestInboxTransientMailNoticeCollection(t *testing.T) {
	h := newInboxHub(t)
	failed := `{"epoch":"current","seq":1,"round":"full","sources":[],"names":{"mail":"Mail"},` +
		`"mail":{"accounts":[],"failed":[{"id":"work","email":"work@example.com","read_error":"timeout"}]}}`
	for range 3 {
		collectedJSON(t, h, failed) // Replayed rounds must not advance the failure count.
	}
	if _, tr := inboxTriageOf(t, h); len(tr.Sources) != 0 {
		t.Fatal("a single failed round, replayed, showed a notice")
	}
	collectedJSON(t, h, `{"epoch":"current","seq":2,"round":"full","sources":[],"names":{"mail":"Mail"},`+
		`"mail":{"accounts":[],"failed":[{"id":"work","email":"work@example.com","read_error":"timeout"}]}}`)
	if _, tr := inboxTriageOf(t, h); len(tr.Sources) != 0 {
		t.Fatal("the second failed round showed a notice")
	}
	h.in.mu.Lock()
	before := len(h.in.changed)
	h.in.mu.Unlock()
	collectedJSON(t, h, `{"epoch":"current","seq":3,"round":"full","sources":[],"names":{"mail":"Mail"},`+
		`"mail":{"accounts":[],"failed":[{"id":"work","email":"work@example.com","read_error":"timeout"}]}}`)
	if _, tr := inboxTriageOf(t, h); len(tr.Sources) != 1 || tr.Sources[0].ReadError != assistantwire.ReadTimeout {
		t.Fatalf("the third failed round did not show its notice: %+v", tr)
	}
	h.in.mu.Lock()
	after := len(h.in.changed)
	h.in.mu.Unlock()
	if after == before {
		t.Fatal("clients were not told the notice appeared")
	}
	collectedJSON(t, h, `{"epoch":"current","seq":4,"round":"full","sources":[],"names":{"mail":"Mail"},`+
		`"mail":{"accounts":[{"id":"work","email":"work@example.com","messages":[]}]}}`)
	if _, tr := inboxTriageOf(t, h); len(tr.Sources) != 0 {
		t.Fatalf("a successful read did not clear the API notice: %+v", tr)
	}
	h.in.mu.Lock()
	cleared := len(h.in.changed)
	h.in.mu.Unlock()
	if cleared == after {
		t.Fatal("clients were not told the notice cleared")
	}
}

func TestSourceSyncInboxReadErrorsKeepTriageSemantics(t *testing.T) {
	h := newInboxHub(t)
	collectedJSON(t, h, `{"round":"full","sources":[],"names":{"mail":"Mail"},"mail":{"accounts":[],"failed":[{"id":"work","email":"work@example.com","read_error":"timeout","notice":"visible"}]}}`)
	if _, tr := inboxTriageOf(t, h); tr.State != "ok" || len(tr.Sources) != 1 || tr.Sources[0].ReadError != assistantwire.ReadTimeout {
		t.Fatalf("a durable notice did not apply without local grace rounds: %+v", tr)
	}
	collectedJSON(t, h, `{"round":"full","sources":[],"names":{"mail":"Mail"},"mail_read_error":"failed"}`)
	if _, tr := inboxTriageOf(t, h); tr.State != "ok" || len(tr.Sources) != 2 || tr.Sources[0].Source != "mail" || tr.Sources[0].ReadError != assistantwire.ReadFailed {
		t.Fatalf("account discovery failure overwrote triage or existing read errors: %+v", tr)
	}
	collectedJSON(t, h, `{"round":"poll","sources":[],"names":{"mail":"Mail"}}`)
	if _, tr := inboxTriageOf(t, h); len(tr.Sources) != 2 {
		t.Fatalf("non-mail poll cleared mail failure: %+v", tr)
	}
	collectedJSON(t, h, `{"round":"full","sources":[],"names":{"mail":"Mail"},"mail":{"accounts":[]}}`)
	if _, tr := inboxTriageOf(t, h); tr.State != "ok" || len(tr.Sources) != 0 {
		t.Fatalf("empty successful list did not recover: %+v", tr)
	}
}
