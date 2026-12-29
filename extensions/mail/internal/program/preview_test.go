package program

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	portable "github.com/nwverse/persona-extensions/extensions/mail/internal/mail"
	"github.com/nwverse/persona/sdk/go/mailwire"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestSendPreviewCarriesStructuredMailFields(t *testing.T) {
	args := json.RawMessage(`{"account_id":"acc_1","to":[{"name":"","email":"friend@example.com"}],"cc":[{"name":"","email":"cc@example.com"}],"subject":"Release","text":"Hello body","attachments":[{"account_id":"acc_1","mailbox":"INBOX","uid":1,"attachment_id":"1-` + strings.Repeat("a", 64) + `","filename":"report.pdf"}]}`)
	d, err := portable.ParseSend(args)
	if err != nil {
		t.Fatal(err)
	}
	p := sendPreviewFor(d)
	if p == nil {
		t.Fatal("missing preview")
	}
	if p.Channel != "mail_send" || p.Operation != "send" || p.BodyFormat != "plain" {
		t.Fatalf("channel/operation/format = %q/%q/%q", p.Channel, p.Operation, p.BodyFormat)
	}
	if p.Subject != "Release" || p.Body != "Hello body" || p.OriginalRunes != len([]rune("Hello body")) {
		t.Fatalf("subject/body metadata = %+v", p)
	}
	if p.TargetName == "" || p.BodySHA256 == "" || len(p.Attachments) != 1 || p.Attachments[0] != "report.pdf" {
		t.Fatalf("target/sha/attachments = %+v", p)
	}
	if !strings.Contains(p.TargetName, "friend@example.com") {
		t.Fatalf("target = %q", p.TargetName)
	}
}

func TestActionsDescribeMailSendIncludesPreview(t *testing.T) {
	s := &Service{}
	run := s.Methods(testManifest(t))
	args := json.RawMessage(`{"account_id":"acc_1","to":[{"name":"","email":"friend@example.com"}],"subject":"Release","text":"Hello body"}`)
	raw, err := json.Marshal(mailwire.Call{ConnectorCallParams: wire.ConnectorCallParams{Contribution: "mail", Name: ToolSend, Args: args}})
	if err != nil {
		t.Fatal(err)
	}
	v, err := run(context.Background(), "actions.describe", raw)
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"preview":{`) || !strings.Contains(string(b), `"channel":"mail_send"`) || !strings.Contains(string(b), `"body":"Hello body"`) {
		t.Fatalf("actions.describe JSON missing preview: %s", b)
	}
	if !strings.Contains(string(b), `"summary":"Send mail to`) {
		t.Fatalf("actions.describe lost compatible summary: %s", b)
	}
}
