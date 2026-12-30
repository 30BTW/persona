package syncrun

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/extensions/lark/syncalgo"
	"github.com/nwverse/persona/server/extensions/lark/syncread"
)

type emptyLinkStore struct{ Store }

func (emptyLinkStore) Index(context.Context, []string) (map[string]syncread.IndexRecord, error) {
	return nil, nil
}

func TestStubNeedsExactSourceAndSite(t *testing.T) {
	t.Setenv("PERSONA_LARKSYNC_SITES", `{"primary":["personal.example.test"]}`)
	t.Setenv("PERSONA_LARKSYNC_DENY_HOSTS", "")
	b := syncread.Binding{Key: "primary", AccountID: "owner"}
	own := syncread.SourceRef{Channel: syncread.ConnectorID, Binding: b.Key, Account: b.AccountID}
	const link = "https://personal.example.test/docx/abcdefghijklmnopqrstuvwxyz1"
	stubs := []LinkStub{
		{URL: link},
		{URL: link, Source: syncread.SourceRef{Channel: "external", Binding: b.Key, Account: b.AccountID}},
		{URL: link, Source: syncread.SourceRef{Channel: own.Channel, Binding: "other", Account: b.AccountID}},
		{URL: link, Source: syncread.SourceRef{Channel: own.Channel, Binding: b.Key, Account: "other"}},
		{URL: "https://other.example.test/docx/abcdefghijklmnopqrstuvwxyz1", Source: own},
	}
	r := run{job: Job{Binding: b}, env: Env{
		Store: emptyLinkStore{}, Now: time.Now,
		Stubs: func(context.Context, int) ([]LinkStub, error) { return stubs, nil },
	}}
	if raw := r.prepareExternalLinksBackfill(t.Context(), nil); raw != "" {
		t.Fatalf("foreign entries queued: %s", raw)
	}
	stubs = append(stubs, LinkStub{URL: link, Source: own})
	state := syncalgo.ParsePendingLinksState(r.prepareExternalLinksBackfill(t.Context(), nil))
	if len(state.Items) != 1 || state.Items[0].Binding != b.Key || state.Items[0].URL != link {
		t.Fatalf("verified personal stub: %+v", state.Items)
	}
}
