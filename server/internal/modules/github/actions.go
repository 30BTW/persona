package github

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	gh "github.com/nwverse/persona/server/extensions/github"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func (c *Connector) Actions() []proto.Tool {
	if !gh.CanWrite(c.Scopes()) {
		return nil
	}
	return toolDefinitions(gh.ActionNames())
}

func (c *Connector) Describe(ctx context.Context, name string, args json.RawMessage) (connectorwire.Action, string, error) {
	visible, summary := gh.Request(c.syncRequest).Describe(ctx, name, args, ValidRepo)
	act := connectorwire.Action{Name: name, Visible: visible}
	if visible != "" {
		act.Format = connectorwire.FormatMarkdown
	}
	return act, summary, nil
}

// Do posts it (only once the gate let it through).
func (c *Connector) Do(ctx context.Context, name string, args json.RawMessage) (string, error) {
	done, err := c.DoRef(ctx, name, args)
	return done.Text, err
}

var _ connectorwire.RefActions = (*Connector)(nil)

// DoRef is reached only through the host's write gate.
func (c *Connector) DoRef(ctx context.Context, name string, args json.RawMessage) (connectorwire.DoResult, error) {
	post := gh.Post(func(ctx context.Context, path string, body []byte, out any) error {
		_, _, err := c.request(ctx, http.MethodPost, path, nil, body, out)
		return err
	})
	done, err := post.DoRef(ctx, name, args, ValidRepo)
	if err != nil {
		return connectorwire.DoResult{}, err
	}
	c.forget(done.Repo, done.Number)
	return connectorwire.DoResult{Text: done.Text, MessageRef: done.MessageRef}, nil
}

// Recheck the credential and its grants together just before sending.
func (c *Connector) checkWrite(current gh.Account) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if current.Generation() != c.acct.Generation() {
		return errAccountChanged
	}
	if !gh.CanWrite(c.scopes, c.scopesKnown) {
		return errors.New("read-only GitHub source")
	}
	return nil
}
