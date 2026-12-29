package record

import (
	"fmt"

	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistant/inboxview"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
)

func (it *InboxItem) EntityContext() inboxview.EntityContext {
	return inboxview.NewEntityContext(it.Title, it.Where, it.Sender, it.AccountName, it.Preview)
}

type InboxMailTarget struct {
	UID     uint32 `json:"uid"`
	Version string `json:"version"`
}

func MailTargetOf(mail *InboxMail) *InboxMailTarget {
	if mail == nil {
		return nil
	}
	if uid, version, ok := inboxreconcile.ComputeMailTargetVersion(mail, mail.UIDs); ok {
		return &InboxMailTarget{UID: uid, Version: version}
	}
	return nil
}

func (m *InboxMail) FolderKey() string { return assistantwire.MailFolderKey(m.AccountID, m.Mailbox) }

func (m InboxMail) Item(thread string, first uint32) *InboxItem {
	scope := m.FolderKey()
	if m.Generation != 0 {
		scope += fmt.Sprintf(":e:%d", m.Generation)
	}
	m.Thread = thread
	return &InboxItem{ID: fmt.Sprintf("mail:%s:%s:%d", scope, thread, first), Source: "mail", Kind: KindMail,
		Account: m.AccountID, Mail: &m}
}

// followMerged replaces the preview only for a strictly newer member.
func (it *InboxItem) SourcePreview() string {
	return inboxview.SourcePreview(it.Preview, it.SourcePreviewFromMail)
}

// mailMedium reports the item's own display medium. An explicit channel or
// kind is authoritative over the historical source id: renaming a source does
// not change how its content is displayed. Only rows stored before any medium
// field existed fall back to the historical source name.
func (it *InboxItem) mailMedium() bool {
	if it.Connector != nil && it.Connector.Channel != nil && it.Connector.Channel.Kind != "" {
		return it.Connector.Channel.Kind == connectorwire.ChannelMail
	}
	if it.Kind != "" {
		return it.Kind == KindMail
	}
	if it.Mail != nil {
		return true
	}
	return it.Source == "mail"
}

func (it *InboxItem) SourcePreviewFromMail() bool {
	for i := range it.Chain {
		e := &it.Chain[i]
		if e.Kind == ChainReceived && !e.At.IsZero() && e.At.Equal(it.UpdatedAt) {
			return it.ReceivedMail(e)
		}
	}
	return it.mailMedium()
}
