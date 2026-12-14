package github

import (
	"context"
	"encoding/json"

	gh "github.com/nwverse/persona/server/extensions/github"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/githubwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func toolDefinitions(names []string) []proto.Tool {
	out := make([]proto.Tool, 0, len(names))
	for _, n := range names {
		t := prompts.Tool(n)
		out = append(out, proto.Tool{Name: t.Name, Description: t.Description, InputSchema: t.InputSchema})
	}
	return out
}

func (c *Connector) Tools() []proto.Tool { return toolDefinitions(gh.ReadNames()) }

// ValidRepo reports whether r is a safe GitHub owner/name pair.
func ValidRepo(r string) bool { return githubwire.ValidRepo(r) }

func (c *Connector) Call(ctx context.Context, name string, args json.RawMessage) (string, error) {
	return gh.Request(c.syncRequest).Call(ctx, name, args, ValidRepo)
}

var _ connectorwire.ReadJSON = (*Connector)(nil)

func (c *Connector) CallJSON(ctx context.Context, name string, args json.RawMessage) (json.RawMessage, bool, error) {
	request := gh.Request(c.syncRequest)
	// A structured host read, kept out of model tools and subscriptions.
	if name == gh.SnapshotTool {
		raw, err := request.Snapshot(ctx, c.cfg.Auth.Host, args, ValidRepo, c.ratesLow)
		return raw, true, err
	}
	return request.CallJSON(ctx, name, args, ValidRepo)
}
