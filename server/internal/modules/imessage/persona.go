package imessage

import (
	"context"
	"errors"

	"github.com/nwverse/persona/sdk/go/wire"
	standard "github.com/nwverse/persona/server/extensions/imessage"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/kbwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// The in-process connector uses the same payloads as the packaged connector.
// Only the connector SPI types differ. The host assigns the archive source.
func (c *Remote) Changes(ctx context.Context, cursor string, limit int) ([]connectorwire.ChatBatch, string, bool, error) {
	batches, next, more, err := c.Remote.Changes(ctx, cursor, limit)
	if err != nil {
		return nil, cursor, false, err
	}
	if batches == nil {
		return nil, next, more, nil
	}
	out := make([]connectorwire.ChatBatch, 0, len(batches))
	for _, b := range batches {
		batch := connectorwire.ChatBatch{Chat: kbwire.SourceChat{ID: b.Chat.ID, Name: b.Chat.Name, Kind: b.Chat.Kind, UpdatedAt: b.Chat.UpdatedAt}}
		for _, m := range b.Messages {
			msg := kbwire.SourceMessage{
				ID: m.ID, Position: m.Position, SenderID: m.SenderID, SenderName: m.SenderName,
				Mine: m.Mine, Type: m.Type, Text: m.Text, At: m.At,
			}
			for _, h := range m.SenderHandles {
				msg.SenderHandles = append(msg.SenderHandles, kbwire.Handle(h))
			}
			batch.Messages = append(batch.Messages, msg)
		}
		out = append(out, batch)
	}
	return out, next, more, nil
}

func (c *Remote) Collect(ctx context.Context) ([]connectorwire.InboxThing, error) {
	things, err := c.Remote.Collect(ctx)
	var out []connectorwire.InboxThing
	for _, t := range things {
		row := connectorwire.InboxThing{
			Thread: t.Thread, Kind: t.Kind, Label: t.Label, Title: t.Title, Sender: t.Sender,
			Preview: t.Preview, At: t.At, Last: t.Last, Context: t.Context, OpenURL: t.OpenURL,
			ReplyTo: t.ReplyTo, Tier: connectorwire.Tier(t.Tier), Read: t.Read, Done: t.Done,
		}
		for _, tag := range t.Tags {
			row.Tags = append(row.Tags, connectorwire.Tag(tag))
		}
		if t.Extra != nil {
			row.Extra = &connectorwire.ThingExtra{RuleTier: t.Extra.RuleTier}
		}
		out = append(out, row)
	}
	return out, err
}

func (c *Remote) Reply(context.Context, connectorwire.InboxReply) error {
	return errors.New(standard.NoReply)
}

func (c *Remote) Watch(ctx context.Context, changed func(connectorwire.Scope)) error {
	return c.Remote.Watch(ctx, func(scope string) { changed(connectorwire.Scope(scope)) })
}

func (c *Remote) Tools() []proto.Tool {
	var out []proto.Tool
	for _, t := range c.Remote.Tools() {
		out = append(out, proto.Tool{Name: t.Name, Description: t.Description, InputSchema: t.InputSchema})
	}
	return out
}

func (c *Remote) CatalogCall(ctx context.Context, q connectorwire.CatalogQuery) (string, error) {
	return c.Remote.CatalogCall(ctx, wire.ConnectorCatalogCallParams{Contribution: ID, Source: q.Source, Tool: q.Tool, Args: q.Args})
}
