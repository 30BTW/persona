package ledger

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
)

func TestInboxActivityRestartAndMirror(t *testing.T) {
	for _, mode := range []string{"muted", "extension-unavailable", "mirror", "managed"} {
		t.Run(mode, func(t *testing.T) {
			b, _, st := loaded(t)
			ctx := t.Context()
			at := time.Now().UTC()
			activity := func(id string) *item {
				return &item{ID: id, Source: "github", Kind: "ci_failed", Last: id, StartedAt: at, UpdatedAt: at, Tier: "action", Connector: &assistantwire.InboxConnector{Thread: "ci:example/app@feature", Tags: []connector.Tag{{Key: connector.TagRepo, Value: "example/app", Name: "example/app"}}}}
			}
			if mode == "mirror" {
				if _, err := b.RecordActivity(ctx, activity("notification"), false); err != nil {
					t.Fatal(err)
				}
			}
			if mode == "muted" || mode == "extension-unavailable" {
				rule := InboxMute{Source: "github", Tag: "repo", Value: "example/app", Name: "app"}
				if mode == "extension-unavailable" {
					rule.CreatedByExtension = "example"
				}
				if _, _, err := b.AddMute(ctx, rule); err != nil {
					t.Fatal(err)
				}
			}
			for range 2 {
				muted, err := b.RecordActivity(ctx, activity("observed"), true)
				if err != nil || muted != (mode == "muted") {
					t.Fatalf("mute=%t err=%v", muted, err)
				}
				b, _ = newBook(t, st)
				if err := b.Ready(ctx); err != nil {
					t.Fatal(err)
				}
				if len(b.items) != 1 {
					t.Fatalf("stored rows=%d", len(b.items))
				}
				for _, it := range b.items {
					if it.Open() || it.Last != "observed" {
						t.Fatalf("open=%t last=%s", it.Open(), it.Last)
					}
				}
			}
		})
	}
}

func TestInboxActivitySettlesOnlyOlderFailures(t *testing.T) {
	b, _, _ := loaded(t)
	ctx := t.Context()
	at := time.Now().UTC()
	const url = "https://github.com/example/app/pull/1"
	it := &item{ID: "pending", Kind: "ci_failed", Last: "pr-ci:one", UpdatedAt: at, StartedAt: at, Connector: &assistantwire.InboxConnector{URL: url}}
	if _, err := b.RecordActivity(ctx, it, false); err != nil {
		t.Fatal(err)
	}
	for _, when := range []time.Time{at.Add(-time.Second), at.Add(time.Second)} {
		if err := b.SettleActivity(ctx, it.Kind, url, "pr-ci:", "", when); err != nil || it.Open() != when.Before(at) {
			t.Fatalf("open=%t err=%v", it.Open(), err)
		}
	}
}

func TestInboxActivitySameBranchDifferentPR(t *testing.T) {
	b, _, st := loaded(t)
	ctx := t.Context()
	at := time.Now().UTC()
	const thread = "ci:example/app@feature"
	const other = "https://github.com/example/app/pull/13"
	notice := &item{ID: "notification", Last: "notice", Source: "github", Kind: "ci_failed", StartedAt: at, UpdatedAt: at,
		Connector: &assistantwire.InboxConnector{Thread: thread, Tags: []connector.Tag{{Key: connector.TagExternalObject, Value: other}}}}
	failure := &item{ID: "poll", Last: "pr-ci:unit", Source: "github", Kind: "ci_failed", StartedAt: at, UpdatedAt: at,
		Connector: &assistantwire.InboxConnector{Thread: thread, URL: "https://github.com/example/app/pull/12"}}
	for _, it := range []*item{notice, failure} {
		if _, err := b.RecordActivity(ctx, it, it == failure); err != nil {
			t.Fatal(err)
		}
	}
	b, _ = newBook(t, st)
	if err := b.Ready(ctx); err != nil {
		t.Fatal(err)
	}
	if got := b.items[notice.ID]; len(b.items) != 2 || got == nil || !got.Open() || got.Last != "notice" || got.Connector.Tags[0].Value != other {
		t.Fatal("another PR lost its open notification")
	}
}

// A recorded activity never joins, or lends its content to, an item of a source with another trust marker, and a
// collected move is an alias only of an activity with its source's marker.
func TestInboxActivityKeepsTrustApart(t *testing.T) {
	const url = "https://github.com/example/app/pull/12"
	for _, trusted := range []bool{true, false} {
		b, _, _ := loaded(t)
		ctx, at := t.Context(), time.Now().UTC()
		row := func(id string, trust bool) *item {
			return &item{ID: id, Last: id, Source: "github", Kind: "ci_failed", StartedAt: at, UpdatedAt: at, SourceTrusted: &trust,
				Connector: &assistantwire.InboxConnector{Thread: "ci:example/app@feature", URL: url}}
		}
		prior, failure := row("notice", trusted), row("pr-ci:unit", false)
		for _, it := range []*item{prior, failure} {
			if _, err := b.RecordActivity(ctx, it, it == failure); err != nil {
				t.Fatal(err)
			}
		}
		if joined := prior.Last == failure.Last; joined == trusted || prior.FromTrustedSource() != trusted || joined != (len(b.items) == 1) {
			t.Fatalf("trusted=%t: notice at %s, trusted now %t, %d items", trusted, prior.Last, prior.FromTrustedSource(), len(b.items))
		}
		asked := false
		b.AliasActivityMoves(ctx, assistantwire.InboxSource{ID: "github", Trusted: trusted, Things: []connector.InboxThing{
			{Kind: "ci_failed", Thread: "ci:example/app@feature", URL: url, Last: "next", At: at.Add(time.Second)}}},
			func(context.Context, string, string) bool { asked = true; return true })
		if asked == trusted {
			t.Fatalf("trusted=%t: the move was matched to an activity: %t", trusted, asked)
		}
	}
}

// Two tasks follow one pull request. The one that polls the new commit later leaves the other's row of it open.
func TestInboxActivitySettleKeepsTheCurrentCommit(t *testing.T) {
	b, _, _ := loaded(t)
	ctx, at := t.Context(), time.Now().UTC()
	const url = "https://github.com/example/app/pull/12"
	old := &item{ID: "old", Kind: "ci_failed", Last: "pr-ci:old", UpdatedAt: at, StartedAt: at, Connector: &assistantwire.InboxConnector{URL: url, Thread: "a", HeadOID: "one"}}
	now := &item{ID: "now", Kind: "ci_failed", Last: "pr-ci:now", UpdatedAt: at, StartedAt: at, Connector: &assistantwire.InboxConnector{URL: url, Thread: "b", HeadOID: "two"}}
	for _, it := range []*item{old, now} {
		if _, err := b.RecordActivity(ctx, it, false); err != nil {
			t.Fatal(err)
		}
	}
	if err := b.SettleActivity(ctx, "ci_failed", url, "pr-ci:", "two", at.Add(time.Second)); err != nil || old.Open() || !now.Open() {
		t.Fatalf("old open=%t, current open=%t, err=%v", old.Open(), now.Open(), err)
	}
}
