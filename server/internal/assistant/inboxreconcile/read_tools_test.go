package inboxreconcile

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"
)

func TestParseListRequest(t *testing.T) {
	req, err := ParseListRequest(nil)
	if err != nil {
		t.Fatalf("empty args: %v", err)
	}
	if req.status != "open" || req.limit != defaultReadListLimit {
		t.Fatalf("defaults = %+v", req)
	}

	req, err = ParseListRequest(json.RawMessage(`{"status":"all","source":"Lark","folder":" work / alerts ","query":"Deploy","limit":999}`))
	if err != nil {
		t.Fatalf("valid args: %v", err)
	}
	if req.status != "all" || req.source != "lark" || req.folder != "work/alerts" || req.query != "deploy" || req.limit != maxReadListLimit {
		t.Fatalf("parsed = %+v", req)
	}

	req, err = ParseListRequest(json.RawMessage(`{"folder":"Unfiled"}`))
	if err != nil || req.folder != "unfiled" {
		t.Fatalf("unfiled = %+v, err=%v", req, err)
	}

	for _, raw := range []string{`{"status":"invalid"}`, `{"limit":0}`, `{"folder":"///"}`, `{bad`} {
		if _, err := ParseListRequest(json.RawMessage(raw)); err == nil {
			t.Errorf("expected error for %s", raw)
		}
	}
}

func TestParseGetRequest(t *testing.T) {
	id, err := ParseGetRequest(json.RawMessage(`{"id":" item-1 "}`))
	if err != nil || id != "item-1" {
		t.Fatalf("got id=%q err=%v", id, err)
	}
	for _, raw := range []string{``, `{}`, `{"id":"   "}`, `{bad`} {
		if _, err := ParseGetRequest(json.RawMessage(raw)); err == nil {
			t.Errorf("expected error for %s", raw)
		}
	}
}

func TestFormatListOrderingFilteringAndDetail(t *testing.T) {
	now := time.Date(2026, 12, 20, 1, 0, 0, 0, time.UTC)
	doneAt := now.Add(-10 * time.Minute)
	items := []ReadItem{
		NewReadItem("old-open", "mail", "Mail", "", "Weekly invoice", "billing@example.com", "", "finance/bills", "fyi", "", "", "").
			WithFlags(true, false, false, false, 0).
			WithLifecycle("", nil, time.Time{}, now.Add(-2*time.Hour)).
			WithText("Invoice summary", "", "", "", ""),
		NewReadItem("urgent-open", "lark", "Feishu", "", "Production alert", "Alice", "", "work/alerts", "action", "", "", "").
			WithFlags(true, true, false, false, 0).
			WithLifecycle("", nil, time.Time{}, now.Add(-1*time.Hour)).
			WithText("", "Database latency spike", "", "", "").
			WithHandling("waiting", "").
			WithSuggestion("reply", "Acknowledge alert", "Investigating now.").
			WithLinks("Confirm mitigation", "todo", "td-1"),
		NewReadItem("done-item", "github", "GitHub", "", "Merged PR #42", "Bob", "", "", "action", "", "", "").
			WithFlags(false, false, false, false, 0).
			WithLifecycle("user", &doneAt, time.Time{}, now.Add(-5*time.Minute)).
			WithText("", "", "Looks good", "Full PR thread body", ""),
	}

	out := FormatList(items, ListRequest{status: "open", limit: 20})
	if !strings.Contains(out, "Inbox items (open): showing 2 of 2") {
		t.Fatalf("unexpected header: %s", out)
	}
	if strings.Index(out, "id=urgent-open") > strings.Index(out, "id=old-open") {
		t.Fatalf("urgent item should sort before older non-urgent open item:\n%s", out)
	}
	if strings.Contains(out, "id=done-item") {
		t.Fatalf("open filter leaked done item:\n%s", out)
	}

	unfiled := FormatList(items, ListRequest{status: "all", folder: "unfiled", limit: 20})
	if !strings.Contains(unfiled, "id=done-item") || strings.Contains(unfiled, "id=old-open") {
		t.Fatalf("unfiled filter mismatch:\n%s", unfiled)
	}

	byQuery := FormatList(items, ListRequest{status: "all", source: "mail", query: "invoice", limit: 20})
	if !strings.Contains(byQuery, "id=old-open") || strings.Contains(byQuery, "id=urgent-open") {
		t.Fatalf("source+query filter mismatch:\n%s", byQuery)
	}

	detail := FormatDetail(items[1])
	for _, want := range []string{
		"id: urgent-open", "status: open", "source: Feishu (lark)", "title: Production alert",
		"sender: Alice", "folder: work/alerts", "tier: action", "flags: urgent",
		"handling: waiting", "follow_next: Confirm mitigation", "parent: todo td-1",
		"recap:\nDatabase latency spike", "suggestion: kind=reply · Acknowledge alert", "Investigating now.",
	} {
		if !strings.Contains(detail, want) {
			t.Errorf("detail missing %q:\n%s", want, detail)
		}
	}
}

func TestFormatReadToolsCleanHistoricalMailMIME(t *testing.T) {
	const (
		quotedPrintable = "--=_quoted_printable\nContent-Type: text/plain; charset=utf-8\nContent-Transfer-Encoding: quoted-printable\n\nAct=20now"
		base64MIME      = "--=_base64\nContent-Type: text/plain; charset=utf-8\nContent-Transfer-Encoding: base64\n\nQWN0IG5vdw=="
		inlineMIME      = "--=_inline Content-Type: text/plain; charset=utf-8 Content-Transfer-Encoding: quoted-printable Act=20now"
		plainText       = "Act now"
	)
	mail := NewReadItem("mail:legacy", "mail", "Mail", "mail", "Notice", "sender@example.com", "", "", "", "", "", "").
		WithFlags(true, false, false, false, 1).
		WithText("", "", quotedPrintable, base64MIME, "")
	mailMIME := mail
	list := FormatList([]ReadItem{mail}, ListRequest{status: "open", limit: 20})
	if strings.Contains(list, "Content-Type:") || strings.Contains(list, "quoted-printable") || strings.Contains(list, "base64") {
		t.Fatalf("list exposed historical MIME framing:\n%s", list)
	}
	detail := FormatDetail(mail)
	if strings.Contains(detail, "Content-Type:") || strings.Contains(detail, "quoted-printable") || strings.Contains(detail, "base64") {
		t.Fatalf("detail exposed historical MIME framing:\n%s", detail)
	}

	mail = mail.WithText("", "", plainText, plainText, "")
	if got := FormatList([]ReadItem{mail}, ListRequest{status: "open", limit: 20}); !strings.Contains(got, plainText) {
		t.Fatalf("plain mail preview was lost from list:\n%s", got)
	}
	if got := FormatDetail(mail); !strings.Contains(got, "preview:\n"+plainText) || strings.Contains(got, "body:\n") {
		t.Fatalf("plain mail text was not preserved:\n%s", got)
	}
	longText := strings.Repeat("x", maxReadBodyRunes+1)
	if got := FormatDetail(mail.WithText("", "", longText, longText, "")); !strings.Contains(got, "preview:\n"+strings.Repeat("x", maxReadBodyRunes)+"…") {
		t.Fatalf("mail body length limit changed:\n%s", got)
	}
	if got := FormatDetail(mail.WithText("", "", "", "", "")); strings.Contains(got, "\npreview:\n") || strings.Contains(got, "\nbody:\n") {
		t.Fatalf("empty mail text produced an empty section:\n%s", got)
	}
	prefixedBody := "邮箱 me@example.com 收到的邮件：\n主题：Notice\n\n" + quotedPrintable
	if got := FormatDetail(mail.WithMailText(true).WithMailBody(true).WithText("", "", "", prefixedBody, "")); strings.Contains(got, "Content-Type:") || !strings.Contains(got, "主题：Notice") {
		t.Fatalf("header-prefixed mail MIME was not cleaned:\n%s", got)
	}
	inlineBody := "邮箱 me@example.com 收到的邮件：\n" + inlineMIME + "\n后续正文"
	if got := FormatDetail(mail.WithMailText(true).WithMailBody(true).WithText("", "", "", inlineBody, "")); strings.Contains(got, "Content-Type:") || !strings.Contains(got, "后续正文") {
		t.Fatalf("inline MIME cleanup dropped surrounding text:\n%s", got)
	}

	chat := NewReadItem("chat:quoted", "chat", "Chat", "dm", "Quoted example", "Alice", "", "", "", "", "", "").
		WithFlags(true, false, false, false, 1).
		WithText("", "", quotedPrintable, quotedPrintable, "")
	if got := FormatDetail(chat); !strings.Contains(got, "Content-Type: text/plain") {
		t.Fatalf("non-mail MIME-looking text changed:\n%s", got)
	}
	if got := FormatDetail(mailMIME.WithMailText(false)); !strings.Contains(got, "Content-Type: text/plain") {
		t.Fatalf("chat text on a mail survivor was changed:\n%s", got)
	}
	if got := FormatDetail(chat.WithMailText(true).WithMailBody(true)); strings.Contains(got, "Content-Type:") {
		t.Fatalf("mail text on a chat survivor was not cleaned:\n%s", got)
	}
}

func TestCleanMailContextCleansKnownMailSegmentsOnly(t *testing.T) {
	mailContext := "mail header\n--=_mail Content-Type: text/mail Content-Transfer-Encoding: base64 Qm9keQ=="
	chatContext := "chat quote\n--=_chat Content-Type: text/chat Content-Transfer-Encoding: base64 Qm9keQ=="
	separator := "\n\n"
	chatMemberThenMail := chatContext + separator + mailContext
	mailThenChatMember := mailContext + separator + chatContext
	for _, tc := range []struct {
		name     string
		text     string
		segments []MailContextSegment
		want     string
	}{
		{"chat member then mail survivor", chatMemberThenMail, []MailContextSegment{NewMailContextSegment(chatContext, false)}, "chat quote\n--=_chat Content-Type: text/chat Content-Transfer-Encoding: base64 Qm9keQ==" + separator + "mail header"},
		{"mail survivor then chat member", mailThenChatMember, []MailContextSegment{NewMailContextSegment(chatContext, false)}, "mail header" + separator + "chat quote\n--=_chat Content-Type: text/chat Content-Transfer-Encoding: base64 Qm9keQ=="},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := CleanMailContext(tc.text, tc.segments, true); got != tc.want {
				t.Fatalf("context cleaning = %q, want %q", got, tc.want)
			}
		})
	}
	mailContext2 := "second mail\n--=_mail2 Content-Type: text/mail Content-Transfer-Encoding: base64 Qm9keQ=="
	multi := mailContext + separator + chatContext + separator + mailContext2
	wantMulti := "mail header" + separator + chatContext + separator + "second mail"
	if got := CleanMailContext(multi, []MailContextSegment{NewMailContextSegment(chatContext, false)}, true); got != wantMulti {
		t.Fatalf("multi-gap context cleaning = %q, want %q", got, wantMulti)
	}
	rawMail := "--=_raw Content-Type: text/mail Content-Transfer-Encoding: base64 Qm9keQ=="
	if got := CleanMailContext(chatContext+separator+rawMail, []MailContextSegment{NewMailContextSegment(chatContext, false)}, true); got != chatContext+separator {
		t.Fatalf("empty mail cleanup changed trailing separator = %q, want %q", got, chatContext+separator)
	}
}

// Frozen samples for TestReadMailFieldIndependenceRapid. The expected cleaned
// forms follow the stored-MIME rule (boundary plus MIME header/encoded body
// are framing; a leading human header stays), not the helper under test.
const (
	rapidMailPart = "--=_rapidboundary\n" +
		"Content-Type: text/plain; charset=utf-8\n" +
		"Content-Transfer-Encoding: base64\n\n" +
		"QWN0IG5vdw=="
	rapidPreviewText  = "Preview header\n" + rapidMailPart
	rapidBodyText     = "Body header\n" + rapidMailPart
	rapidPreviewClean = "Preview header"
	rapidBodyClean    = "Body header"
	// rapidChatQuote is a chat message quoting another one: the quoted MIME
	// lines are prefixed by ">", so they are quoted text, not a mail segment.
	rapidChatQuote = "Alice wrote:\n> --=_quote\n> Content-Type: text/plain\n> Act now"
)

func rapidDetailSection(out, label string) string {
	header := label + ":\n"
	start := strings.Index(out, header)
	if start < 0 {
		return ""
	}
	start += len(header)
	if label == "preview" {
		if bodyAt := strings.Index(out[start:], "\nbody:\n"); bodyAt >= 0 {
			return out[start : start+bodyAt]
		}
	}
	return out[start:]
}

// TestReadMailFieldIndependenceRapid proves preview and body are judged from
// the item's own kind and per-field overrides, never from the source name, and
// that turning one field off leaves the other judgment untouched.
func TestReadMailFieldIndependenceRapid(t *testing.T) {
	sources := []string{"mail", "support", "chat", "lark", ""}
	kinds := []string{"mail", "dm", "group", ""}
	rapid.Check(t, func(rt *rapid.T) {
		kind := rapid.SampledFrom(kinds).Draw(rt, "kind")
		sourceA := rapid.SampledFrom(sources).Draw(rt, "sourceA")
		sourceB := rapid.SampledFrom(sources).Draw(rt, "sourceB")

		// The frozen rule: only the item's own mail kind initializes mail fields.
		kindIsMail := kind == "mail"
		itemA := NewReadItem("id", sourceA, "Display", kind, "Title", "", "", "", "", "", "", "")
		if itemA.mailText != kindIsMail || itemA.mailBody != kindIsMail {
			rt.Fatalf("kind %q source %q defaulted text=%v body=%v, want %v", kind, sourceA, itemA.mailText, itemA.mailBody, kindIsMail)
		}
		itemB := NewReadItem("id", sourceB, "Display", kind, "Title", "", "", "", "", "", "", "")

		for _, previewMail := range []bool{false, true} {
			for _, bodyMail := range []bool{false, true} {
				a := itemA.WithMailText(previewMail).WithMailBody(bodyMail)
				b := itemB.WithMailText(previewMail).WithMailBody(bodyMail)

				wantPreview := rapidPreviewText
				if previewMail {
					wantPreview = rapidPreviewClean
				}
				wantBody := rapidBodyText
				if bodyMail {
					wantBody = rapidBodyClean
				}
				if got := mailReadText(a, rapidPreviewText, false); got != wantPreview {
					rt.Fatalf("preview flags=%v/%v source=%q = %q, want %q", previewMail, bodyMail, sourceA, got, wantPreview)
				}
				if got := mailReadText(a, rapidBodyText, true); got != wantBody {
					rt.Fatalf("body flags=%v/%v source=%q = %q, want %q", previewMail, bodyMail, sourceA, got, wantBody)
				}
				// Renaming the source changes neither judgment.
				if got := mailReadText(b, rapidPreviewText, false); got != wantPreview {
					rt.Fatalf("source rename changed preview: %q vs %q (sources %q/%q)", got, wantPreview, sourceA, sourceB)
				}
				if got := mailReadText(b, rapidBodyText, true); got != wantBody {
					rt.Fatalf("source rename changed body: %q vs %q (sources %q/%q)", got, wantBody, sourceA, sourceB)
				}

				// The rendered detail sections follow the same independent
				// judgments: raw MIME framing appears exactly in a mail-flagged-off field.
				detailA := FormatDetail(a.WithText("", "", rapidPreviewText, rapidBodyText, ""))
				detailB := FormatDetail(b.WithText("", "", rapidPreviewText, rapidBodyText, ""))
				previewSection := rapidDetailSection(detailA, "preview")
				bodySection := rapidDetailSection(detailA, "body")
				for _, tc := range []struct {
					label   string
					section string
					mail    bool
					clean   string
					raw     string
				}{
					{"preview", previewSection, previewMail, rapidPreviewClean, rapidPreviewText},
					{"body", bodySection, bodyMail, rapidBodyClean, rapidBodyText},
				} {
					if tc.mail {
						if !strings.Contains(tc.section, tc.clean) || strings.Contains(tc.section, "Content-Type:") {
							rt.Fatalf("%s section not cleaned for flags=%v/%v: %q", tc.label, previewMail, bodyMail, tc.section)
						}
					} else if !strings.Contains(tc.section, tc.raw) {
						rt.Fatalf("%s section lost raw text for flags=%v/%v: %q", tc.label, previewMail, bodyMail, tc.section)
					}
				}
				if rapidDetailSection(detailB, "preview") != previewSection || rapidDetailSection(detailB, "body") != bodySection {
					rt.Fatalf("source rename changed rendered sections: %q vs %q", detailA, detailB)
				}
			}
		}
	})

	// Explicit false overrides only their own field, even on a mail-kind item.
	mail := NewReadItem("mail:legacy", "mail", "Mail", "mail", "Notice", "", "", "", "", "", "", "")
	textOff := mail.WithMailText(false)
	if got := mailReadText(textOff, rapidPreviewText, false); got != rapidPreviewText {
		t.Fatalf("WithMailText(false) did not disable preview: %q", got)
	}
	if got := mailReadText(textOff, rapidBodyText, true); got != rapidBodyClean {
		t.Fatalf("WithMailText(false) changed body judgment: %q", got)
	}
	bodyOff := mail.WithMailBody(false)
	if got := mailReadText(bodyOff, rapidBodyText, true); got != rapidBodyText {
		t.Fatalf("WithMailBody(false) did not disable body: %q", got)
	}
	if got := mailReadText(bodyOff, rapidPreviewText, false); got != rapidPreviewClean {
		t.Fatalf("WithMailBody(false) changed preview judgment: %q", got)
	}

	// A non-mail kind with a mail source name keeps quoted chat text untouched;
	// the source still drives source filtering.
	chat := NewReadItem("chat:quoted", "mail", "Mail", "dm", "Quoted", "", "", "", "", "", "", "")
	if got := mailReadText(chat, rapidChatQuote, false); got != rapidChatQuote {
		t.Fatalf("non-mail kind cleaned quoted chat despite mail source: %q", got)
	}
	list := FormatList([]ReadItem{chat}, ListRequest{status: "all", source: "mail", limit: 20})
	if !strings.Contains(list, "id=chat:quoted") {
		t.Fatalf("source filter no longer matches the source name:\n%s", list)
	}
}
