package integration_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modapi"
)

const rawMailPreview = "--part_example Content-Transfer-Encoding: quoted-printable Content-Type: text/plain; charset=utf-8 Act=20now"

func TestInboxMailStoredMultipartPreview(t *testing.T) {
	for _, tc := range []struct{ preview, want string }{
		{rawMailPreview, ""},
		{"--=_example_1 cOnTeNt-tYpE: text/html; charset=utf-8", ""},
		{"--part_example Content-Transfer-Encoding: quoted-pr", ""},
		{"Release --notes Content-Type: text/plain", "Release --notes Content-Type: text/plain"},
		{"--release The plan", "--release The plan"},
		{"Content-Type: text/plain", "Content-Type: text/plain"},
	} {
		it := assistant.InboxItem{Source: "mail", Kind: assistant.KindMail, Mail: &assistant.InboxMail{}, Preview: tc.preview,
			Chain: []assistant.InboxChainEntry{{Kind: assistant.ChainReceived, Via: "mail", Messages: []assistant.InboxChainMessage{{Text: tc.preview}, {Text: "Keep"}}}}}
		c := it.Listed()
		if c.Preview != tc.want || c.Chain[0].Messages[0].Text != tc.want || c.Chain[0].Messages[1].Text != "Keep" {
			t.Errorf("listed %q, received %q, want %q", c.Preview, c.Chain[0].Messages[0].Text, tc.want)
		}
		if it.Preview != tc.preview || it.Chain[0].Messages[0].Text != tc.preview {
			t.Error("listing changed stored mail")
		}
		it.Source, it.Kind, it.Mail = "chat", assistant.KindDM, nil
		if c := it.Listed(); c.Preview != tc.preview || c.Chain[0].Messages[0].Text != tc.preview {
			t.Error("listing changed a non-mail preview")
		}
	}
}

func TestInboxMailArchivedMultipartPreview(t *testing.T) {
	st := openStore(t)
	at := time.Now().UTC().Add(-10 * 24 * time.Hour)
	it := assistant.InboxItem{ID: "mail:old", Source: "mail", Kind: assistant.KindMail, Mail: &assistant.InboxMail{UIDs: []uint32{1}},
		UpdatedAt: at, DoneAt: &at, Last: "1", BodyOf: "1", Preview: rawMailPreview, Title: "Saved subject"}
	seedItems(t, st, it)
	s := newService(st)
	page := request[struct{ Items []assistant.InboxItem }](t, s, "GET", "/api/v1/inbox/done", "", "", 200)
	if len(page.Items) != 1 || page.Items[0].ID != it.ID || page.Items[0].Preview != "" {
		t.Errorf("history must show the stored item without its MIME preview: %+v", page.Items)
	}
	got := request[assistant.InboxItem](t, s, "GET", "/api/v1/inbox/"+it.ID, "", "", 200)
	if got.Title != it.Title || got.Preview != "" {
		t.Fatalf("stored mail: preview=%q title=%q", got.Preview, got.Title)
	}
	rows, err := st.DoneInboxItemsByID(t.Context(), []string{it.ID})
	if err != nil || len(rows) != 1 || json.Unmarshal(rows[0], &got) != nil || got.Preview != it.Preview {
		t.Fatalf("history changed stored mail: %v", err)
	}
}

type mailPreviewHub struct {
	testHub
	reads []uint32
}

func (h *mailPreviewHub) AppCall(ctx context.Context, call assistant.AppCall) (json.RawMessage, error) {
	if call.Method != w.InboxMailBody {
		return h.testHub.AppCall(ctx, call)
	}
	var ref w.InboxMailRef
	if err := json.Unmarshal(call.Params, &ref); err != nil {
		return nil, err
	}
	h.reads = append(h.reads, ref.UID)
	text := "Readable body"
	if ref.UID == 3 {
		text = rawMailPreview
	}
	return json.Marshal(w.InboxMailMessage{Text: text})
}

func TestInboxMailMultipartPreviewCollection(t *testing.T) {
	st := openStore(t)
	h := &mailPreviewHub{}
	s := assistant.New(assistant.Options{Hub: h, Store: func() assistant.Store { return st }, Modules: []modapi.Module{}})
	summary := func(uid uint32, ago time.Duration, snippet string) w.InboxMailSummary {
		return w.InboxMailSummary{Mailbox: "INBOX", UID: uid, Subject: "Notice",
			From: w.MailAddress{Name: "Example Sender", Email: "sender@example.com"}, To: []w.MailAddress{{Email: "me@example.com"}},
			Date: time.Now().Add(-ago).UTC().Format(time.RFC3339), Snippet: snippet}
	}
	a := w.InboxMailAccount{ID: "a1", Email: "me@example.com", Messages: []w.InboxMailSummary{
		summary(1, time.Hour, "Notice"), summary(2, time.Minute, rawMailPreview),
	}}
	collect := func() assistant.InboxItem {
		t.Helper()
		collectInbox(t, s, w.InboxRound{Round: w.RoundFull, Mail: &w.InboxMailRead{Accounts: []w.InboxMailAccount{a}}})
		page := request[struct{ Items []assistant.InboxItem }](t, s, "GET", "/api/v1/inbox", "", "", 200)
		for _, item := range page.Items {
			if item.Mail == nil || item.DoneAt != nil {
				continue
			}
			raw, ok := s.InboxItemJSON(t.Context(), item.ID)
			var got assistant.InboxItem
			if !ok || json.Unmarshal(raw, &got) != nil || got.Preview != item.Preview {
				t.Fatalf("stored and visible previews differ: stored=%q listed=%q", got.Preview, item.Preview)
			}
			return got
		}
		t.Fatal("no open mail in the inbox")
		return assistant.InboxItem{}
	}
	it := collect()
	if it.Preview != "Readable body" || it.BodyOf != it.Last {
		t.Fatalf("missing preview from the full message: %q reads=%v", it.Preview, h.reads)
	}
	if len(it.Chain) == 0 || len(it.Chain[0].Messages) != 2 || it.Chain[0].Messages[1].Text != "" {
		t.Errorf("incorrect received entry: %+v", it.Chain)
	}
	// The unread count changes but the newest UID stays the same.
	a.Messages[0].Seen = true
	it = collect()
	if it.Count != 1 || it.Preview != "Readable body" || len(h.reads) != 1 || h.reads[0] != 2 {
		t.Errorf("same latest mail: count=%d preview=%q body reads=%v", it.Count, it.Preview, h.reads)
	}
	if strings.Contains(it.Context, "Content-Transfer-Encoding:") {
		t.Error("mail context kept the raw snippet")
	}
	// An older extension's raw body must not replace the new list preview.
	a.Messages = append(a.Messages, summary(3, time.Second, "New summary"))
	it = collect()
	if it.Preview != "New summary" || it.MailBodyTruncated != nil || !strings.Contains(it.Context, it.Preview) || len(h.reads) != 2 || h.reads[1] != 3 {
		t.Errorf("malformed body displaced the new summary: preview=%q reads=%v", it.Preview, h.reads)
	}
}
