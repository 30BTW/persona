//go:build !persona_core_only && !persona_without_github

package subscriptions_test

import (
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/extmgr/githubport"
	"github.com/nwverse/persona/server/internal/githubwire"
	_ "github.com/nwverse/persona/server/internal/modules/all"
	"github.com/nwverse/persona/server/internal/modules/github/githubtest"
	"github.com/nwverse/persona/server/internal/moduleswitch"
	"github.com/nwverse/persona/server/internal/subscriptions"
)

func githubInboxRecipe() subscriptions.Recipe {
	return subscriptions.Recipe{Mode: wire.ConnectorSubscriptionModeThings, Tool: subscriptions.InboxThingsTool, ItemsPath: "$.things",
		Kind: wire.ConnectorSubscriptionKindSubNotice, GroupBy: wire.ConnectorSubscriptionGroupThread}
}

// GitHub's Inbox feed switched to its default subscription hands the Inbox, under GitHub's own id, exactly the rows its
// Collect does (#6404, G1 of the migration): the same fixtures, through the real subscription service and the generic
// inbox_things (#6381), which answers GitHub's Collect. Collect has no side effects: read again, before and after the
// subscription read it, it has the same rows.
func TestTheSwitchedGitHubFeedHandsCollectsRows(t *testing.T) {
	ctx := t.Context()
	c := githubtest.OpenInbox(t, githubport.Factory(moduleswitch.Set{}))
	want, err := c.Collect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(want) != 2 {
		t.Fatalf("want the review request and assignment, got %+v", want)
	}
	again, err := c.Collect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	sameRows(t, "Collect read again", again, want)
	svc := subscriptions.New(subscriptions.Options{Store: subscriptions.NewMemStore(), Connectors: oneConnector{c},
		Location: func() *time.Location { return time.UTC }})
	if _, err := svc.Migrate(ctx, subscriptions.Migration{Connector: githubwire.ID, Source: githubwire.ID, Label: c.Name(), Recipe: githubInboxRecipe()}, true,
		subscriptions.Actor{ID: "device:phone"}); err != nil {
		t.Fatal(err)
	}
	svc.RunDue(ctx)
	sameRows(t, "the switched feed", switchedRows(t, svc, githubwire.ID), want)
	after, err := c.Collect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	sameRows(t, "Collect after the subscription read it", after, want)
}

// The latest answer kept (#13637) changes nothing GitHub's switched feed hands the Inbox: with one row a thread, it
// is each thread's newest stored, what the feed handed before, after the first run and after another.
func TestTheKeptAnswerHandsWhatGitHubsFeedHandedBefore(t *testing.T) {
	ctx := t.Context()
	c := githubtest.OpenInbox(t, githubport.Factory(moduleswitch.Set{}))
	store, clock := subscriptions.NewMemStore(), &stepClock{t: time.Date(2026, 11, 23, 9, 0, 0, 0, time.UTC)}
	svc := subscriptions.New(subscriptions.Options{Store: store, Connectors: oneConnector{c}, Clock: clock,
		Location: func() *time.Location { return time.UTC }})
	sub, err := svc.Migrate(ctx, subscriptions.Migration{Connector: githubwire.ID, Source: githubwire.ID, Label: c.Name(), Recipe: githubInboxRecipe()}, true,
		subscriptions.Actor{ID: "device:phone"})
	if err != nil {
		t.Fatal(err)
	}
	for run := 1; run <= 2; run++ {
		clock.step(time.Hour)
		svc.RunDue(ctx)
		after := switchedRows(t, svc, githubwire.ID)
		cur, err := store.GetSubscription(ctx, sub.ID)
		if err != nil {
			t.Fatal(err)
		}
		if cur == nil || cur.AnswerAt == nil || !cur.AnswerAt.Equal(clock.Now()) {
			t.Fatalf("run %d kept no answer: %+v", run, cur)
		}
		old := *cur
		old.Answer, old.AnswerAt = nil, nil // as a build before #13637 hands it
		if ok, err := store.UpdateSubscription(ctx, old, cur.Revision); !ok || err != nil {
			t.Fatal(ok, err)
		}
		sameRows(t, "the kept answer against each thread's newest stored", after, switchedRows(t, svc, githubwire.ID))
	}
}
