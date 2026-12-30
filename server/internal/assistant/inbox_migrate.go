package assistant

import (
	"context"
	"crypto/sha1"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/approvaldurable"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxview"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/i18n"
)

// The inbox of a connector a plugin took over from the hub (the hub's connectors_migrate.go): its things carry the
// items' own blocks (connector.ThingExtra), so the items keep the shape the apps know (Feishu's lark / doc / moment
// block, no generic connector block), and the items the hub made itself before the move go on as the same items: a
// thread is found by the block (record.MigratedThread), the same key the plugin uses.

// migratedConnectorID is the connector a migrated item's reply goes through: the plugin's that took Feishu over
// (the hub answers that it cannot be replied to while none did).
const migratedConnectorID = record.MigratedConnectorID

func sameTime(a, b *time.Time) bool { return inboxview.SameJSONTime(a, b) }

// replyMigrated sends the reply (and a document's status moves) of a Feishu item through the plugin. The client id
// is the one the hub would have used itself, so a retry across the move is still dropped by the Lark gateway.
func (s *Service) replyMigrated(ctx context.Context, r inboxReplyReq) (bool, error) {
	it := r.item
	clientID := ""
	if it.Lark != nil {
		clientID = r.clientID
		if !validClientID(clientID) {
			clientID = namedClientID(r.id + "\n" + r.text)
		}
		if s.repeatedReply(ctx, r, clientID) {
			return true, nil
		}
	}
	var changes []connector.StatusChange
	for _, ch := range r.changes {
		changes = append(changes, connector.StatusChange{Ref: ch.Ref, Field: ch.Field, Value: ch.Value})
	}
	if len(changes) > 0 && it.Doc == nil {
		return false, i18n.ErrEnglish("inbox-errors.document_only")
	}
	if err := s.deliverInboxReply(ctx, r, func(ctx context.Context) error {
		if it.Lark != nil {
			inThread := it.Lark.IsTopic || it.Lark.ThreadKind == LarkThreadTopic || it.Lark.ThreadKind == LarkThreadThread
			ctx = approvaldurable.WithInboxReplyScope(ctx, max(it.Lark.AccountID, 1), it.Kind, it.Lark.ReplyTo, inThread)
		}
		_, err := s.ConnectorReply(ctx, migratedConnectorID, connector.InboxReply{Thread: record.MigratedThread(&it), ItemID: it.ID, Last: it.Last,
			Text: r.text, Mentions: r.mentions, ClientID: clientID, Changes: changes}, r.sendID)
		return err
	}); err != nil {
		return false, err
	}
	if clientID != "" {
		r.once.SetClientID(clientID)
	}
	return false, nil
}

// migratedDocStatus moves a document row's status through the plugin; the item's rows come back with its next things.
// was is a copy of the item.
func (s *Service) migratedDocStatus(ctx context.Context, was *record.InboxItem, ch DocChange) (record.InboxItem, error) {
	if _, err := s.ConnectorReply(ctx, migratedConnectorID, connector.InboxReply{Thread: record.MigratedThread(was), ItemID: was.ID, Last: was.Last,
		Changes: []connector.StatusChange{{Ref: ch.Ref, Field: ch.Field, Value: ch.Value}}}, ""); err != nil {
		return record.InboxItem{}, err
	}
	return s.inbox.SnapshotListedOf(was), nil
}

// The client ids a Feishu reply goes with (the same the plugin, and the hub before it, derive): the Lark gateway drops a
// repeat with the same id.
// clientIDNamespace is the UUIDv5 namespace of namedClientID. Fixed forever: changing it would let a retry of an
// already delivered message post again.
var clientIDNamespace = [16]byte{0xa5, 0x1e, 0x3f, 0x21, 0xe1, 0xd7, 0x4c, 0xcd, 0x89, 0xbf, 0xcb, 0x02, 0x7f, 0x8c, 0xb8, 0xdc}

// namedClientID is a UUIDv5 clientId derived from name: the same name always gives the same id, so the same
// message sent again (after a timeout, from another device, after a restart) posts once.
func namedClientID(name string) string {
	h := sha1.New()
	h.Write(clientIDNamespace[:])
	h.Write([]byte(name))
	b := h.Sum(nil)[:16]
	b[6], b[8] = b[6]&0x0f|0x50, b[8]&0x3f|0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// validClientID reports whether s is a UUID the Lark gateway accepts as a clientId (version 1-8, RFC variant, any case).
func validClientID(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i := 0; i < len(s); i++ {
		ch := s[i]
		switch {
		case i == 8 || i == 13 || i == 18 || i == 23:
			if ch != '-' {
				return false
			}
		case !('0' <= ch && ch <= '9' || 'a' <= ch && ch <= 'f' || 'A' <= ch && ch <= 'F'):
			return false
		}
	}
	return '1' <= s[14] && s[14] <= '8' && strings.ContainsRune("89abAB", rune(s[19]))
}
