package mail

import (
	"github.com/emersion/go-imap/v2/imapclient"

	portable "github.com/nwverse/persona/server/extensions/mail"
)

var bodyStructureHasAttachments = portable.BodyStructureHasAttachments

func parseMessage(raw []byte, msg *MailMessage) { portable.ParseMessage(raw, msg, messageAttachments) }

func messageFrom(a *MailAccount, mailbox string, m *imapclient.FetchMessageBuffer) *MailMessage {
	return portable.MessageFrom(a, mailbox, m, messageAttachments)
}

func (*Service) summaryFrom(a *MailAccount, mailbox string, m *imapclient.FetchMessageBuffer) MailSummary {
	return portable.SummaryFrom(a, mailbox, m)
}
