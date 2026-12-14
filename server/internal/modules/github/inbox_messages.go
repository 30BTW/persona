package github

import (
	"context"
	"errors"
	"time"

	gh "github.com/nwverse/persona/server/extensions/github"
)

type inboxMessageRecord = gh.MessageRecord

func (c *Connector) previousMessageLast(ctx context.Context, thread string) string {
	ctx, epoch := c.inbox.Bind(ctx)
	if last, ok := c.inbox.Last(thread, epoch); ok {
		return last
	}
	c.deviceState(ctx)
	c.mu.Lock()
	defer c.mu.Unlock()
	if record, ok := c.dev.InboxMessages[thread]; ok && c.acct.Epoch() == epoch && gh.LastEpoch(record.Last) == epoch {
		return record.Last
	}
	return ""
}

// Save the round's cursors together so deleting a message during a restart cannot replay an older one.
func (c *Connector) saveMessageCursors(ctx context.Context, updates map[string]inboxMessageRecord, epoch uint64, now time.Time) error {
	c.deviceState(ctx)
	c.mu.Lock()
	none := c.secrets == nil
	c.mu.Unlock()
	if none {
		return nil
	}
	return c.updateDevice(ctx, func(d *deviceLogin) error {
		if c.acct.Epoch() != epoch {
			return errAccountChanged
		}
		if !c.devLoaded {
			return errors.New("the GitHub message cursor store could not be read")
		}
		d.InboxMessages = gh.MergeCursors(d.InboxMessages, updates, epoch, now)
		return nil
	})
}
