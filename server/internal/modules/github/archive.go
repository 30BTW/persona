package github

import (
	"context"
	"net/http"

	gh "github.com/nwverse/persona/server/extensions/github"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/kbwire"
)

var (
	archiveListPages = gh.ArchiveListPages
	archiveForget    = gh.ArchiveForget
)

func (c *Connector) syncRequest(ctx context.Context, method, path string, hdr http.Header, out any) (int, http.Header, error) {
	return c.request(ctx, method, path, hdr, nil, out)
}

func (c *Connector) Changes(ctx context.Context, cursor string, limit int) ([]connectorwire.ChatBatch, string, bool, error) {
	if !c.signedIn() {
		return nil, cursor, false, nil
	}
	ctx, _ = c.inbox.Bind(ctx)
	reader := gh.NewArchive(c.syncRequest, c.ratesLow, c.searchQuotaLow, archiveListPages, archiveForget)
	page, next, more, err := reader.Changes(ctx, cursor, limit, c.Status(ctx).Account)
	var batches []connectorwire.ChatBatch
	for _, b := range page {
		chat := b.Chat
		batch := connectorwire.ChatBatch{Chat: kbwire.SourceChat{
			ID: string(chat.ID), Name: chat.Name, Kind: string(chat.Kind), State: string(chat.State), StateAt: chat.StateAt,
			UpdatedAt: chat.UpdatedAt, SourceURL: chat.SourceURL,
		}}
		for _, m := range b.Messages {
			line := kbwire.SourceMessage{ID: string(m.ID), SenderID: string(m.SenderID), SenderName: m.SenderName, Mine: m.Mine, Type: string(m.Type), Text: m.Text, At: m.At}
			if m.Type == "TEXT" {
				line.SenderHandles = []kbwire.Handle{{Kind: kbwire.HandleGitHub, Value: line.SenderID}}
			}
			batch.Messages = append(batch.Messages, line)
		}
		batches = append(batches, batch)
	}
	return batches, next, more, err
}
