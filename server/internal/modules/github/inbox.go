package github

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"time"

	gh "github.com/nwverse/persona/server/extensions/github"
	"github.com/nwverse/persona/server/internal/connectorwire"
)

var (
	maxDetails = gh.DefaultMaxDetails
	ciRecheck  = gh.DefaultCIRecheck
)

func (c *Connector) poller() *gh.Poller {
	return c.inbox.Poller(c.syncRequest, rulesFor(c.options()), gh.InboxIO{
		Account:  func(ctx context.Context) string { return c.Status(ctx).Account },
		RatesLow: c.ratesLow, PauseLeft: c.pauseLeft, AvatarRef: c.avatarRef,
		PreviousLast: c.previousMessageLast, SaveCursors: c.saveMessageCursors,
		MaxDetails: maxDetails, CIRecheck: ciRecheck,
	})
}

func (c *Connector) poll(ctx context.Context) (time.Duration, bool, error) {
	return c.poller().Poll(ctx)
}

// Watch polls the notifications until ctx ends, saying ScopeInbox when a thing changed.
func (c *Connector) Watch(ctx context.Context, changed func(connectorwire.Scope)) error {
	for {
		wait, moved := gh.PollDefault, false
		if c.signedIn() {
			w, m, err := c.poll(ctx)
			if err != nil {
				return err
			}
			wait, moved = max(w, gh.PollDefault), m
		}
		// Another account's things left since the last look (retire): the hub closes their items.
		if c.inbox.TakeLeft() || moved {
			changed(connectorwire.ScopeInbox)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-c.repoll:
		case <-time.After(wait):
		}
	}
}

// Collect serves both the direct Inbox and the default subscription from the same snapshot.
func (c *Connector) Collect(context.Context) ([]connectorwire.InboxThing, error) {
	things := c.inbox.Collect()
	out := make([]connectorwire.InboxThing, len(things))
	for i, t := range things {
		out[i] = connectorwire.InboxThing{
			Thread: t.Thread, Kind: string(t.Kind), Label: t.Label, Title: t.Title, Sender: t.Sender,
			Preview: t.Preview, Context: t.Context, At: t.At, Last: t.Last, URL: t.URL,
			ThreadState: string(t.ThreadState), HeadOID: connectorwire.ConnectorCommitOID(t.HeadOID),
			ReplyTo: t.ReplyTo, CanReply: t.CanReply, Avatar: t.Avatar, Tier: connectorwire.Tier(t.Tier),
			Why: t.Why, Done: t.Done, Read: t.Read,
		}
		for _, tag := range t.Tags {
			out[i].Tags = append(out[i].Tags, connectorwire.Tag(tag))
		}
	}
	return out, nil
}

// Reply comments the text on the PR / issue (the user pressed send on it).
func (c *Connector) Reply(ctx context.Context, r connectorwire.InboxReply) error {
	thread, text := r.Thread, r.Text
	repo, number, ok := gh.ParseThread(thread, ValidRepo)
	if !ok {
		return fmt.Errorf("%s cannot be replied to", thread)
	}
	// The reply goes out as the account its item was read as, or not at all. The item's move says which that was
	// (gh.MarkLast), with or without the thing still held here, so the thread alone is never taken for it: both
	// accounts may have it. Then the request is bound to the epoch (asEpoch): an account that changes before it
	// is sent refuses it.
	c.restore(ctx)
	ctx, epoch := c.inbox.Bind(ctx)
	if gh.LastEpoch(r.Last) != epoch {
		return fmt.Errorf("%s was read as another GitHub account than the one in use: open it on GitHub", thread)
	}
	body, _ := json.Marshal(map[string]string{"body": text})
	if _, _, err := c.request(ctx, http.MethodPost, fmt.Sprintf("/repos/%s/issues/%s/comments", repo, number), nil, body, nil); err != nil {
		return err
	}
	n, _ := strconv.Atoi(number)
	c.forget(repo, n)
	c.inbox.Replied(thread, epoch)
	return nil
}
