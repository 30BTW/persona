package github

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"strconv"
	"strings"
	"time"
)

const messageLastPrefix = "gh-message:"

type messageHead struct {
	At  time.Time `json:"at"`
	IDs []string  `json:"ids"`
}

type inboxMessageRecord struct {
	Last string    `json:"last"`
	Seen time.Time `json:"seen"`
}

func unmarkedLast(last string) string {
	if i := strings.LastIndexByte(last, '#'); i >= 0 {
		if _, err := strconv.ParseUint(last[i+1:], 10, 64); err == nil {
			return last[:i]
		}
	}
	return last
}

// Keep the IDs at the newest message time, including ones subsequently deleted. A timestamp alone loses same-second
// messages; recomputing from only surviving messages replays older ones. IDs are scoped by kind, not compared across APIs.
func newestMessageLast(messages []move, previous string) (last, newestID string) {
	previous = unmarkedLast(previous)
	var head messageHead
	if strings.HasPrefix(previous, messageLastPrefix) {
		_ = json.Unmarshal([]byte(strings.TrimPrefix(previous, messageLastPrefix)), &head)
	}
	known := make(map[string]bool, len(head.IDs))
	for _, id := range head.IDs {
		known[id] = true
	}
	for _, message := range messages {
		if message.at.IsZero() || message.at.Before(head.At) {
			continue
		}
		if message.at.After(head.At) {
			head.At, known = message.at, map[string]bool{}
		}
		if !known[message.id] {
			newestID = message.id
		}
		known[message.id] = true
	}
	if head.At.IsZero() {
		return "", ""
	}
	head.IDs = make([]string, 0, len(known))
	for id := range known {
		head.IDs = append(head.IDs, id)
	}
	sort.Strings(head.IDs)
	raw, _ := json.Marshal(head)
	return messageLastPrefix + string(raw), newestID
}

func (c *Connector) previousMessageLast(ctx context.Context, thread string) string {
	st := &c.inbox
	ctx, epoch := st.bind(ctx)
	if !st.enter(epoch) {
		return ""
	}
	if previous := st.things[thread]; previous != nil {
		last := previous.Last
		st.mu.Unlock()
		return last
	}
	st.mu.Unlock()
	c.deviceState(ctx)
	c.mu.Lock()
	defer c.mu.Unlock()
	if record, ok := c.dev.InboxMessages[thread]; ok && lastEpoch(record.Last) == epoch {
		return record.Last
	}
	return ""
}

// Save the round's cursors together so deleting a message during a restart cannot replay an older one.
func (c *Connector) saveMessageCursors(ctx context.Context, updates map[string]inboxMessageRecord, epoch uint64, now time.Time) error {
	if len(updates) == 0 {
		return nil
	}
	c.deviceState(ctx)
	c.mu.Lock()
	none := c.secrets == nil
	c.mu.Unlock()
	if none {
		return nil
	}
	cutoff := now.Add(-forgetAfter)
	return c.updateDevice(ctx, func(d *deviceLogin) error {
		if c.acct.epoch != epoch {
			return errAccountChanged
		}
		if !c.devLoaded {
			return errors.New("the GitHub message cursor store could not be read")
		}
		if d.InboxMessages == nil {
			d.InboxMessages = make(map[string]inboxMessageRecord, len(updates))
		}
		for thread, record := range updates {
			d.InboxMessages[thread] = record
		}
		for key, record := range d.InboxMessages {
			if lastEpoch(record.Last) != epoch || record.Seen.Before(cutoff) {
				delete(d.InboxMessages, key)
			}
		}
		return nil
	})
}
