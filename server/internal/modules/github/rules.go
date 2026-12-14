package github

import (
	"context"
	"encoding/json"
	"fmt"

	gh "github.com/nwverse/persona/server/extensions/github"
	"github.com/nwverse/persona/server/internal/i18n"
)

// What of GitHub's notifications reaches the inbox, and how urgent it is (docs/assistant/inbox.md "Connector: GitHub"): the
// rules decide the tier, the model only what they cannot (a person's ordinary comment on my PR). CI failures are
// one item per repository and branch; branches pushed by automation are left out; the user picks which CI failures
// they want and mutes repositories (Options: Settings › Connectors › GitHub, or hub.json github.inbox).

func rulesFor(o InboxOptions) gh.Rules {
	return gh.NewRules(o.CI, o.MutedRepos, o.IgnoreBranches)
}

func (c *Connector) options() InboxOptions {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.opts
}

// Options are the inbox's choices as the app shows them (defaults filled in).
func (c *Connector) Options() json.RawMessage {
	o := c.options()
	rules := rulesFor(o)
	o.CI = rules.CI()
	o.IgnoreBranches = rules.BranchPatterns()
	if o.MutedRepos == nil {
		o.MutedRepos = []string{}
	}
	b, _ := json.Marshal(o)
	return b
}

// SetOptions takes the user's choices; the notifications are read again under them at the next poll, and the hub
// settles what they leave out (Settle).
func (c *Connector) SetOptions(raw json.RawMessage) error {
	_, publish, err := c.PrepareOptions(raw)
	if err != nil {
		return err
	}
	publish()
	return nil
}

// PrepareOptions validates a settings change and defers its Inbox effects
// until the manager commits the preferences.
func (c *Connector) PrepareOptions(raw json.RawMessage) (json.RawMessage, func(), error) {
	var o InboxOptions
	if err := json.Unmarshal(raw, &o); err != nil {
		return nil, nil, fmt.Errorf("options: %v", err)
	}
	if err := rulesFor(o).Validate(ValidRepo); err != nil {
		return nil, nil, err
	}
	return raw, func() { c.applyOptions(o) }, nil
}

func (c *Connector) applyOptions(o InboxOptions) {
	c.mu.Lock()
	c.opts = o
	c.mu.Unlock()
	c.inbox.ApplyRules(rulesFor(o))
}

func (c *Connector) Settle(ctx context.Context, threads []string) map[string]string {
	c.restore(ctx)
	previous := i18n.T(i18n.From(ctx), "hub-connectors.github_account_before")
	out, closing := c.inbox.Settle(threads, rulesFor(c.options()), previous, func(epoch uint64) bool {
		return c.keepSettled(ctx, epoch)
	})
	if closing {
		c.keepAccount(ctx) // a concurrent save may have written the old unsettled flag
	}
	return out
}
