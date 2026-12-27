// Package kbtoolstest supplies memory providers for tool and dispatch tests.
//
//persona:layer testkit
package kbtoolstest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/kbtools"
	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kb/kbrel"
	"github.com/nwverse/persona/server/internal/proto"
)

// AssertMemoryOffTools checks discovery against the original localized search contract.
func AssertMemoryOffTools(t testing.TB, assistant, worker []proto.Tool, search proto.Tool) {
	t.Helper()
	if slices.ContainsFunc(assistant, func(tool proto.Tool) bool { return tool.Name == "memory_remember" }) {
		t.Fatal("disabled writer listed")
	}
	i := slices.IndexFunc(worker, func(tool proto.Tool) bool { return tool.Name == search.Name })
	if i < 0 {
		t.Fatalf("missing worker tool %s", search.Name)
	}
	got := worker[i]
	if got.Description != search.Description || !bytes.Equal(got.InputSchema, search.InputSchema) || bytes.Contains(got.InputSchema, []byte(`"memory"`)) {
		t.Fatal("default worker search changed")
	}
}

type WorkerReader struct {
	Read atomic.Bool
	platformtest.GuestExt
	entries []wire.MemoryEntry
}

func (*WorkerReader) PrimaryMemoryConfigured() bool { return true }
func (*WorkerReader) WorkerMemoryWritable() bool    { return true }
func (r *WorkerReader) PrimaryMemorySceneReads(_ context.Context, _ extmgr.MemoryReadBounds, _ wire.MemoryEntriesParams, private bool) []extmgr.MemorySourceRead {
	r.Read.Store(true)
	if private {
		panic("worker asked for private data")
	}
	return []extmgr.MemorySourceRead{{Extension: "sample", Contribution: "memory", Dataset: "test", SceneMatched: true, Pages: []wire.MemoryEntriesResult{{Tagged: true, Entries: r.entries}}}}
}

// Load deliberately returns both private and shared entries to test the host boundary.
func (reader *WorkerReader) Load(t *testing.T, ctx context.Context, k *knowledge.Component, write func(context.Context, string, json.RawMessage) (string, error)) {
	t.Helper()
	owner := kbtools.WithMemoryPersonal(kbrel.WithCaller(ctx, kbrel.Caller{Known: true}), true)
	owner = kbtools.WithWriteInspect(owner, func(string) ([]string, error) { return nil, nil })
	owner = kbtools.WithGlobalRuleCheck(owner, func(_ context.Context, text string) bool { return text == "Shared synthesis" })
	for _, args := range []string{`{"text":"Private synthesis"}`, `{"text":"Shared synthesis","visibility":"shared_with_workers"}`} {
		if _, err := write(owner, "memory_remember", json.RawMessage(args)); err != nil {
			t.Fatal(err)
		}
	}
	e, err := k.Get(ctx)
	if err != nil {
		t.Fatal(err)
	}
	events, err := e.Store.SourceEventReceipts(0, 10)
	if err != nil || len(events) != 2 {
		t.Fatal(err, len(events))
	}
	for _, event := range events {
		ref := event.SourceRefs[0]
		_, raw, _, err := e.Store.ReadRememberRef(ref)
		if err != nil {
			t.Fatal(err)
		}
		reader.entries = append(reader.entries, wire.MemoryEntry{ID: string(ref.DocID), Text: string(raw), SourceRef: string(ref.SourceID), Status: "active", Layer: "fact"})
	}

}

type SceneReader struct {
	Configured bool
	Budget     time.Duration
	Asked      []wire.MemoryEntriesParams
	Scene      []extmgr.MemorySourceRead
}

func (*SceneReader) MemorySourcesGeneration() uint64 { return 1 }
func (*SceneReader) MemorySourceReads(context.Context, extmgr.MemoryReadBounds) []extmgr.MemorySourceRead {
	return nil
}
func (r *SceneReader) MemorySceneConfigured() bool { return r.Configured }
func (r *SceneReader) MemorySceneReads(ctx context.Context, _ extmgr.MemoryReadBounds, p wire.MemoryEntriesParams) []extmgr.MemorySourceRead {
	r.Asked = append(r.Asked, p)
	deadline, _ := ctx.Deadline()
	r.Budget = time.Until(deadline)
	return r.Scene
}

type PoolReader struct {
	Mu     sync.Mutex
	Gen    uint64
	Reads  int
	Out    []extmgr.MemorySourceRead
	OnRead func(n int)
}

func (f *PoolReader) MemorySourceReads(_ context.Context, b extmgr.MemoryReadBounds) []extmgr.MemorySourceRead {
	f.Mu.Lock()
	f.Reads++
	n, out, onRead := f.Reads, f.Out, f.OnRead
	f.Mu.Unlock()
	if onRead != nil {
		onRead(n)
	}
	if b.PageLimit != 200 || b.MaxPages != 250 || b.ReadTimeout != 2*time.Minute || b.TotalMost != 128<<20 ||
		b.CallTimeout != 10*time.Second || b.AnswerMost != 1<<20 {
		return []extmgr.MemorySourceRead{{Err: errors.New("unexpected bounds")}}
	}
	return out
}

func (f *PoolReader) MemorySourcesGeneration() uint64 {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	return f.Gen
}

// ReadsNow waits for the background cache refresh before checking the count.
func (f *PoolReader) ReadsNow(t *testing.T, c interface{ Wait(context.Context) error }) int {
	t.Helper()
	waitCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := c.Wait(waitCtx); err != nil {
		t.Fatal("the background read did not finish in 5s")
	}
	f.Mu.Lock()
	defer f.Mu.Unlock()
	return f.Reads
}

// TurnReader counts only targeted engine calls. A legacy cache refresh
// remains available even with no primary selected.
type TurnReader struct {
	platformtest.GuestExt
	SceneReader
	Block   bool
	Primary int
}

func (r *TurnReader) PrimaryMemoryConfigured() bool { return r.Configured }
func (r *TurnReader) PrimaryMemorySceneReads(ctx context.Context, _ extmgr.MemoryReadBounds, _ wire.MemoryEntriesParams, _ bool) []extmgr.MemorySourceRead {
	r.Primary++
	if r.Block {
		<-ctx.Done()
	}
	return nil
}

func (r *TurnReader) MemorySceneReads(ctx context.Context, b extmgr.MemoryReadBounds, p wire.MemoryEntriesParams) []extmgr.MemorySourceRead {
	rows := r.SceneReader.MemorySceneReads(ctx, b, p)
	if r.Block {
		<-ctx.Done()
	}
	return rows
}

func AssertTurnDeadline(t *testing.T, r *TurnReader, run func() string) {
	t.Helper()
	r.Configured, r.Block = true, true
	start := time.Now()
	got := run()
	if elapsed := time.Since(start); got != "fixed snapshot" || elapsed < time.Second || elapsed > 1800*time.Millisecond || len(r.Asked) != 1 || r.Primary != 0 {
		t.Fatalf("snapshot=%q elapsed=%s scene=%d primary=%d", got, elapsed, len(r.Asked), r.Primary)
	}
}

// LedgerPage simulates the manager's scope and pagination for dispatch tests.
func LedgerPage(entries []proto.AssistantEntry, p proto.AssistantEntriesParams, personal bool) (proto.AssistantEntriesResult, error) {
	var match []proto.AssistantEntry
	for _, e := range entries {
		if e.Scope.Personal && !personal {
			continue
		}
		if f := p.Scope; f != nil {
			if f.Executor != "" && e.Scope.Executor != "any" && e.Scope.Executor != f.Executor {
				continue
			}
			if len(f.Machine) > 0 && len(e.Scope.Machine) > 0 && !slices.ContainsFunc(f.Machine, func(m string) bool { return slices.Contains(e.Scope.Machine, m) }) {
				continue
			}
		}
		match = append(match, e)
	}
	slices.Reverse(match)
	from, _ := strconv.Atoi(p.After)
	limit := p.Limit
	if limit == 0 {
		limit = 50
	}
	out := proto.AssistantEntriesResult{Entries: []proto.AssistantEntry{}}
	if from < len(match) {
		to := min(from+limit, len(match))
		out.Entries = append(out.Entries, match[from:to]...)
		out.HasMore = to < len(match)
		out.After = strconv.Itoa(to)
	}
	return out, nil
}

// AssertWorkerTools checks both the public worker tools and the excluded owner tools.
func AssertWorkerTools(t testing.TB, listedTools, expected []string) {
	t.Helper()
	for _, name := range []string{assistantwire.KBAgentSearch, assistantwire.KBAgentRead, "kb_search", "kb_get", "kb_list", "kb_update"} {
		listed := slices.Contains(listedTools, name)
		if listed != slices.Contains(expected, name) {
			t.Errorf("unexpected discovery result for %s: %v", name, listed)
		}
	}

}

// DirectionPage supplies both scoped and global candidates for turn deduplication.
func DirectionPage() (wire.MemoryEntriesResult, string) {
	portrait := "portrait:dim:guardrails:01234567"
	return wire.MemoryEntriesResult{Tagged: true, Entries: []wire.MemoryEntry{
		{ID: portrait, Text: "preferred style", Subjects: []string{"track:portrait"}, Rank: 620, Status: "active"},
		{ID: "qa-stand", Text: "deploy standing baseline rule", Standing: true, Rank: 950, Status: "active"},
		{ID: "qa-ent", Text: "deploy proj-alpha bare note", Subjects: []string{"proj-alpha"}, Rank: 850, Status: "active"},
		{ID: "qa-alpha-pref", Text: "deploy proj-alpha scoped rule", Subjects: []string{"scope:project:proj-alpha"}, Rank: 800, Status: "active"},
		{ID: "qa-beta", Text: "deploy proj-beta scoped rule", Subjects: []string{"scope:project:proj-beta"}, Rank: 900, Status: "active"},
		{ID: "qa-global", Text: "deploy global checklist", Subjects: []string{"scope:global"}, Rank: 700, Status: "active"},
	}}, portrait
}

// AssertLeaderTurn checks a real owner turn with and without a live project grant.
func AssertLeaderTurn(t *testing.T, r *TurnReader, e *kb.Engine, turn func(string) string) {
	t.Helper()
	r.Configured = true
	for _, q := range []string{"hello", "show the access token", "Post-deploy health check abc1234 errors=0", "巡检播报"} { // i18n-ignore: automated notice
		turn(q)
		if r.Primary != 0 {
			t.Fatal("unsafe query")
		}
	}
	const query = "When is the weather release scheduled?"
	turn(query)
	if r.Primary != 1 {
		t.Fatalf("primary calls %d", r.Primary)
	}
	p, ok := e.Store.Project("天气-app") // i18n-ignore: fixture
	if !ok {
		t.Fatal("missing project")
	}
	p.SensitiveCategories = []string{"health"}
	if err := e.Store.PutProject(p); err != nil {
		t.Fatal(err)
	}
	turn(query)
	if r.Primary != 1 {
		t.Fatal("restricted project queried")
	}
}

// CheckMainRuleProfiles exercises both fresh and cleared turns. A disabled
// primary must keep the direct profile's original tool-only snapshot.
func CheckMainRuleProfiles(t testing.TB, rule string, turn func(primary, direct bool, machine, session string, cleared bool) string) {
	t.Helper()
	for _, primary := range []bool{false, true} {
		for _, direct := range []bool{false, true} {
			for _, tc := range []struct {
				machine, session string
				cleared, main    bool
			}{
				{"qa-machine", "qa-main", false, true}, {"qa-machine", "qa-main", true, true},
				{"qa-machine", "qa-plain-1", false, false}, {"other-box", "qa-main", false, false},
			} {
				text := turn(primary, direct, tc.machine, tc.session, tc.cleared)
				if strings.Contains(text, rule) != (primary && direct && tc.main) {
					t.Errorf("primary=%t direct=%t %+v: unexpected rulebook visibility", primary, direct, tc)
				}
			}
		}
	}
}
