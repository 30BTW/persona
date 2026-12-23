package inboxreconcile

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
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
