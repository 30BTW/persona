package github

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	gh "github.com/nwverse/persona/server/extensions/github"
)

func cursorSaveFixture(t *testing.T) (*fakeNotifications, *Connector) {
	t.Helper()
	f, c := newestMessageFixture(t)
	f.mu.Lock()
	f.prs[api7] = `{"title":"Synthetic issue","state":"open","comments":1}`
	f.comments["/repos/example-org/example-repo/issues/12/comments"] =
		`[{"id":101,"user":{"login":"alex"},"created_at":"` + t1 + `"}]`
	f.comments[api7+"/comments"] = `[{"id":102,"user":{"login":"blair"},"created_at":"` + t1 + `"}]`
	f.notifications = "[" + note("1", "author", "PullRequest", "https://api.github.com"+api12, t1) + "," +
		note("2", "author", "Issue", "https://api.github.com"+api7, t1) + "]"
	f.mu.Unlock()
	return f, c
}

func TestPollBatchesMessageCursorSaves(t *testing.T) {
	ctx := context.Background()
	_, c := cursorSaveFixture(t)
	store := &gatedSecrets{
		data: []byte(`{"account":{"login":"me","epoch":2}}`),
		onSave: func(_ int, _ []byte) error {
			if got := things(t, c); len(got) != 0 || len(c.inbox.seen) != 0 || len(c.inbox.marks) != 0 {
				t.Errorf("poll published state before saving the batch: %+v", got)
			}
			return nil
		},
	}
	c.UseSecrets(store)
	c.check(ctx)
	if _, moved, err := c.poll(ctx); err != nil || !moved || store.saves != 1 {
		t.Fatalf("poll: moved=%t, saves=%d, err=%v, want a change and one save", moved, store.saves, err)
	}
	var saved deviceLogin
	if err := json.Unmarshal(store.data, &saved); err != nil {
		t.Fatal(err)
	}
	got := things(t, c)
	if len(got) != 2 || len(saved.InboxMessages) != 2 {
		t.Fatalf("published %d items and saved %d cursors, want two of each", len(got), len(saved.InboxMessages))
	}
	for thread, thing := range got {
		record := saved.InboxMessages[thread]
		if record.Last != thing.Last || gh.LastEpoch(record.Last) != 2 || !record.Seen.Equal(thing.At) {
			t.Fatalf("saved cursor for %s does not match its item and epoch: %+v", thread, record)
		}
	}
}

func TestPollUnchangedMessageCursorsSkipSave(t *testing.T) {
	ctx := context.Background()
	f, c := cursorSaveFixture(t)
	store := &gatedSecrets{data: []byte(`{"account":{"login":"me"}}`)}
	c.UseSecrets(store)
	if _, _, err := c.poll(ctx); err != nil {
		t.Fatal(err)
	}
	if _, moved, err := c.poll(ctx); err != nil || moved || store.saves != 1 {
		t.Fatalf("unchanged poll: moved=%t, saves=%d, err=%v, want one total save", moved, store.saves, err)
	}
	before := things(t, c)[newestMessageThread]
	// A notification can move without a new message. Its item is updated while the cursor stays the same.
	replaceNewestMessageData(t, f, c, func() {
		f.notifications = "[" + note("1", "author", "PullRequest", "https://api.github.com"+api12, t2) + "]"
	})
	if got := things(t, c)[newestMessageThread]; !got.At.After(before.At) || got.Last != before.Last || store.saves != 1 {
		t.Fatalf("updated notification: at=%v, cursor=%q, saves=%d, want updated time and the original cursor", got.At, got.Last, store.saves)
	}
}

func TestPollReplayedMessageCursorsSkipSaveAfterRestart(t *testing.T) {
	ctx := context.Background()
	f, c := cursorSaveFixture(t)
	store := &gatedSecrets{data: []byte(`{"account":{"login":"me","epoch":2}}`)}
	c.UseSecrets(store)
	c.check(ctx)
	if _, _, err := c.poll(ctx); err != nil {
		t.Fatal(err)
	}
	before := things(t, c)

	restarted := f.server(t)
	restarted.UseSecrets(store)
	restarted.check(ctx)
	if _, moved, err := restarted.poll(ctx); err != nil || !moved || store.saves != 1 {
		t.Fatalf("first poll after restart: moved=%t, saves=%d, err=%v, want no additional save", moved, store.saves, err)
	}
	got := things(t, restarted)
	if len(got) != 2 {
		t.Fatalf("restart did not reconstruct both items: %+v", got)
	}
	for thread, thing := range got {
		if thing.Last != before[thread].Last || gh.LastEpoch(thing.Last) != 2 {
			t.Fatalf("restart lost the cursor for %s: %q -> %q", thread, before[thread].Last, thing.Last)
		}
	}
}

func TestPollFailedMessageCursorBatchRetries(t *testing.T) {
	ctx := context.Background()
	f, c := cursorSaveFixture(t)
	store := &gatedSecrets{data: []byte(`{"account":{"login":"me"}}`)}
	c.UseSecrets(store)
	f.mu.Lock()
	notifications := f.notifications
	f.notifications = "[]"
	f.mu.Unlock()
	if _, _, err := c.poll(ctx); err != nil {
		t.Fatal(err)
	}
	baseline := bytes.Clone(store.data)
	f.mu.Lock()
	f.notifications = notifications
	f.mu.Unlock()
	store.saveErr = errors.New("synthetic cursor batch failure")
	if _, moved, err := c.poll(ctx); err != nil || moved || store.saves != 1 {
		t.Fatalf("failed batch: moved=%t, saves=%d, err=%v, want one failed attempt", moved, store.saves, err)
	}
	if len(things(t, c)) != 0 || len(c.inbox.seen) != 0 || len(c.inbox.marks) != 0 {
		t.Fatal("failed save published inbox state")
	}
	if !bytes.Equal(store.data, baseline) || !bytes.Equal(c.savedDev, baseline) {
		t.Fatal("failed save advanced the persisted baseline")
	}

	// GitHub would answer 304 if the failed round left the conditional request in place.
	f.mu.Lock()
	f.notModified = true
	f.mu.Unlock()
	store.saveErr = nil
	if _, moved, err := c.poll(ctx); err != nil || !moved || store.saves != 2 {
		t.Fatalf("recovered batch: moved=%t, saves=%d, err=%v, want one retry", moved, store.saves, err)
	}
	if len(things(t, c)) != 2 || bytes.Equal(store.data, baseline) || !bytes.Equal(c.savedDev, store.data) {
		t.Fatal("retried batch did not persist and publish both items")
	}
	if len(f.sinceSeen) != 3 || f.sinceSeen[1] == "" || f.sinceSeen[2] != "" {
		t.Fatalf("expected a conditional request followed by an unconditional retry, got %q", f.sinceSeen)
	}
}

func TestPollDiscardsStagedItemsAfterAccountChange(t *testing.T) {
	ctx := context.Background()
	_, c := cursorSaveFixture(t)
	store := &gatedSecrets{
		data: []byte(`{"account":{"login":"me"}}`),
		onSave: func(_ int, _ []byte) error {
			c.mu.Lock()
			defer c.mu.Unlock()
			c.adopt(c.acct.Generation(), "other", nil)
			return nil
		},
	}
	c.UseSecrets(store)
	if _, moved, err := c.poll(ctx); err != nil || moved || store.saves != 1 {
		t.Fatalf("account change during save: moved=%t, saves=%d, err=%v, want one save and no publication", moved, store.saves, err)
	}
	st := &c.inbox
	if st.epoch != 1 || len(things(t, c)) != 0 || len(st.seen) != 0 || len(st.marks) != 0 || st.lastModified != "" || st.polled {
		t.Fatal("a round from the previous epoch repopulated the inbox")
	}
	var saved deviceLogin
	if err := json.Unmarshal(store.data, &saved); err != nil {
		t.Fatal(err)
	}
	if len(saved.InboxMessages) != 2 || c.previousMessageLast(ctx, newestMessageThread) != "" {
		t.Fatal("the new account should not see cursors written for the retired epoch")
	}
	if err := c.saveMessageCursors(ctx, saved.InboxMessages, 0, time.Now()); !errors.Is(err, errAccountChanged) || store.saves != 1 {
		t.Fatalf("stale epoch tried another save: saves=%d, err=%v", store.saves, err)
	}
}

func TestPollSavesMessageCursorPruneOnReplay(t *testing.T) {
	ctx := context.Background()
	f, c := cursorSaveFixture(t)
	store := &gatedSecrets{data: []byte(`{"account":{"login":"me","epoch":2}}`)}
	c.UseSecrets(store)
	c.check(ctx)
	if _, _, err := c.poll(ctx); err != nil {
		t.Fatal(err)
	}
	var saved deviceLogin
	if err := json.Unmarshal(store.data, &saved); err != nil {
		t.Fatal(err)
	}
	const expired, fresh, oldEpoch = "example-org/example-repo#20", "example-org/example-repo#21", "example-org/example-repo#22"
	now := time.Now()
	last := saved.InboxMessages[newestMessageThread].Last
	saved.InboxMessages[expired] = inboxMessageRecord{Last: last, Seen: now.Add(-forgetAfter - time.Hour)}
	saved.InboxMessages[fresh] = inboxMessageRecord{Last: last, Seen: now.Add(-forgetAfter + time.Hour)}
	saved.InboxMessages[oldEpoch] = inboxMessageRecord{Last: gh.MarkLast(gh.UnmarkedLast(last), 1), Seen: now}
	raw, err := json.Marshal(saved)
	if err != nil {
		t.Fatal(err)
	}

	restarted := f.server(t)
	store = &gatedSecrets{data: raw}
	restarted.UseSecrets(store)
	restarted.check(ctx)
	if _, _, err := restarted.poll(ctx); err != nil || store.saves != 1 {
		t.Fatalf("pruning poll: saves=%d, err=%v, want one save", store.saves, err)
	}
	delete(saved.InboxMessages, expired)
	delete(saved.InboxMessages, oldEpoch)
	want, err := json.Marshal(saved)
	if err != nil || !bytes.Equal(store.data, want) {
		t.Fatalf("prune should remove only expired and retired cursors: %s, err=%v", store.data, err)
	}
}
