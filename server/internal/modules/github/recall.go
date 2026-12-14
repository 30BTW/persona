package github

import (
	"context"
	"errors"
	"time"

	gh "github.com/nwverse/persona/server/extensions/github"
	"github.com/nwverse/persona/server/internal/connectorwire"
)

// Taking back what the assistant wrote (connectorwire.Recaller, docs/extensions/connectors.md "Sent as the user"): a comment can be
// deleted, a review cannot. GitHub's REST API deletes only a review that was never submitted ("Submitted reviews
// cannot be deleted"), and dismissing one leaves it on the page; there is nothing to call for a review that went out.

var _ connectorwire.Recaller = (*Connector)(nil)

// How long a recall may take: all of it (the delete and the lookups after a 404), and one lookup. Variables so that
// tests can shorten them.
var (
	recallTimeout      = 30 * time.Second
	recallProbeTimeout = 5 * time.Second
)

func (c *Connector) CanRecall(action string, _ time.Duration) bool { return gh.CanRecall(action) }

func (c *Connector) Recall(ctx context.Context, m connectorwire.SentMessage) error {
	return gh.Request(c.syncRequest).Recall(ctx, m.Action, m.Ref, m.Target, gh.RecallOptions{
		Timeout: recallTimeout, ProbeTimeout: recallProbeTimeout,
		ValidRepo: ValidRepo, BeforeSending: beforeSending,
		ErrCannotRecall: connectorwire.ErrCannotRecall, ErrRecallUnknown: connectorwire.ErrRecallUnknown,
		ErrRecallUnavailable: connectorwire.ErrRecallUnavailable,
	})
}

// beforeSending says whether err is one that stopped a request before it went out: the token could not be had (the
// sources' errors, a device login that is gone) or the proxy is malformed.
func beforeSending(err error) bool {
	for _, e := range []error{ErrNoMachine, ErrOffline, ErrNodeTooOld, ErrNoGh, ErrNotSignedIn, errNoDeviceLogin, errBadProxy} {
		if errors.Is(err, e) {
			return true
		}
	}
	return false
}
