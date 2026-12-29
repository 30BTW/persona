package program

import (
	"crypto/sha256"
	"encoding/hex"
	"unicode/utf8"

	portable "github.com/nwverse/persona-extensions/extensions/mail/internal/mail"
	"github.com/nwverse/persona/sdk/go/mailwire"
)

// sendPreview is the additive canonical message preview carried by actions.describe for mail_send.
type sendPreview struct {
	Channel        string   `json:"channel,omitempty"`
	Operation      string   `json:"operation,omitempty"`
	TargetName     string   `json:"target_name,omitempty"`
	TargetID       string   `json:"target_id,omitempty"`
	Subject        string   `json:"subject,omitempty"`
	ReplyTo        string   `json:"reply_to,omitempty"`
	Attachments    []string `json:"attachments,omitempty"`
	SenderIdentity string   `json:"sender_identity,omitempty"`
	BodyFormat     string   `json:"body_format,omitempty"`
	Body           string   `json:"body,omitempty"`
	BodySHA256     string   `json:"body_sha256,omitempty"`
	OriginalRunes  int      `json:"original_runes,omitempty"`
}

// describeApproval extends the released describe answer with the optional additive preview.
type describeApproval struct {
	mailwire.Approval
	Preview *sendPreview `json:"preview,omitempty"`
}

func sendPreviewFor(d portable.Draft) *sendPreview {
	body := d.Text
	sum := sha256.Sum256([]byte(body))
	p := &sendPreview{
		Channel:        "mail_send",
		Operation:      "send",
		TargetName:     portable.SendRecipients(d.SendRequest),
		TargetID:       string(d.AccountID),
		Subject:        d.Subject,
		ReplyTo:        d.InReplyTo,
		SenderIdentity: "user",
		BodyFormat:     "plain",
		Body:           body,
		BodySHA256:     hex.EncodeToString(sum[:]),
		OriginalRunes:  utf8.RuneCountInString(body),
	}
	if len(d.Attachments) > 0 {
		p.Attachments = make([]string, 0, len(d.Attachments))
		for _, a := range d.Attachments {
			p.Attachments = append(p.Attachments, a.Filename)
		}
	}
	return p
}
