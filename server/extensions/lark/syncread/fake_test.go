package syncread

import (
	"context"
	"encoding/json"
	"net/url"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/extensions/lark/internal/wire"
	"github.com/nwverse/persona/server/extensions/lark/syncread/syncreadtest"
)

// testOwner is the owner's open id; testAccount carries it as its last part.
const (
	testOwner   = "ou_owner"
	testAccount = "feishu:tenant_x:" + testOwner
)

// testSyncer is a Syncer on the fake clock whose waits move the clock instead of sleeping (recorded in sleeps), with
// no jitter and rate limits high enough that the limiter never waits.
type testSyncer struct {
	*Syncer
	clk *syncreadtest.Clock

	mu     sync.Mutex
	sleeps []time.Duration
}

func newTestSyncer(t *testing.T, clk *syncreadtest.Clock) *testSyncer {
	t.Helper()
	site, err := url.Parse(sharedLink)
	if err != nil {
		t.Fatal(err)
	}
	_, cloud, _ := strings.Cut(site.Hostname(), ".")
	hosts := []string{"tenant." + cloud, site.Hostname(), "personal.example.test"}
	raw, err := json.Marshal(map[string][]string{"primary~a1": hosts, "primary~docs": hosts, "sync2~a2": hosts})
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PERSONA_LARKSYNC_SITES", string(raw))
	t.Setenv("PERSONA_LARKSYNC_DENY_HOSTS", "")
	ts := &testSyncer{clk: clk}
	ts.Syncer = NewSyncer(nil, clk.Now)
	ts.sleep = func(ctx context.Context, d time.Duration) error {
		ts.mu.Lock()
		ts.sleeps = append(ts.sleeps, d)
		ts.mu.Unlock()
		clk.Advance(d)
		return ctx.Err()
	}
	ts.jitter = func(time.Duration) time.Duration { return 0 }
	rates := map[string]float64{}
	for fam := range familyRates {
		rates[fam] = 1e6
	}
	ts.lim.rates = rates
	return ts
}

func (ts *testSyncer) slept() []time.Duration {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	return append([]time.Duration(nil), ts.sleeps...)
}

func binding(f *syncreadtest.Open, key, tier string) wire.Binding {
	return wire.Binding{
		Key:       key,
		BotID:     "primary",
		AccountID: testAccount,
		Label:     "Work",
		Tier:      tier,
		App:       wire.App{AppID: "cli_test", Domain: f.URL},
		Backfill:  48 * time.Hour,
	}
}

// staticToken is a token func that always gives tok.
func staticToken(tok string) func(context.Context) (string, error) {
	return func(context.Context) (string, error) { return tok, nil }
}

// memIndex is the dedup index in memory. It writes with Put (it cannot stage).
type memIndex struct {
	mu      sync.Mutex
	recs    map[string]wire.IndexRecord
	lookups int
	puts    int
}

func newMemIndex() *memIndex { return &memIndex{recs: map[string]wire.IndexRecord{}} }

func (m *memIndex) Lookup(_ context.Context, keys []string) (map[string]wire.IndexRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.lookups++
	out := map[string]wire.IndexRecord{}
	for _, k := range keys {
		if r, ok := m.recs[k]; ok {
			out[k] = r
		}
	}
	return out, nil
}

func (m *memIndex) Put(_ context.Context, recs []wire.IndexRecord) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.puts++
	for _, r := range recs {
		m.recs[r.Key] = r
	}
	return nil
}

func (m *memIndex) get(key string) (wire.IndexRecord, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.recs[key]
	return r, ok
}

// stagingIndex is the manager's kind of index: it stages what a run hands over, and Put must not be called.
type stagingIndex struct {
	*memIndex
	t      *testing.T
	staged []wire.IndexRecord
}

func (s *stagingIndex) Put(context.Context, []wire.IndexRecord) error {
	s.t.Error("Put called on an index that stages")
	return nil
}

func (s *stagingIndex) Stage(recs []wire.IndexRecord) { s.staged = append(s.staged, recs...) }

// entries is the sorted Entry of each source.
func entries(refs []wire.SourceRef) []string {
	var out []string
	for _, r := range refs {
		out = append(out, r.Binding+"/"+r.Entry)
	}
	sort.Strings(out)
	return out
}

// textMsg is an im/v1 message item.
func textMsg(id, chat, sender, text string, at time.Time) map[string]any {
	content, _ := json.Marshal(map[string]string{"text": text})
	return map[string]any{
		"message_id":  id,
		"chat_id":     chat,
		"msg_type":    "text",
		"create_time": syncreadtest.MsgTime(at),
		"sender":      map[string]string{"id": sender, "sender_type": "user"},
		"body":        map[string]string{"content": string(content)},
	}
}

// emptySearch answers message search with nothing.
func emptySearch(f *syncreadtest.Open) {
	f.Data("/open-apis/search/v2/message", map[string]any{"items": []any{}})
}

func queueForBinding(b wire.Binding, epoch string, items []pendingLink) (string, error) {
	for i := range items {
		items[i].Binding = b.Key
	}
	return marshalPendingLinksState(epoch, items)
}

func mergeForBinding(s *Syncer, b wire.Binding, add []wire.PendingLinkCandidate) (string, int) {
	for i := range add {
		add[i].Binding = b.Key
	}
	return s.MergePendingLinks("", add)
}
