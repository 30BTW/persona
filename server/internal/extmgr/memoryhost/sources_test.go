package memoryhost

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extension/host"
	"github.com/nwverse/persona/server/internal/rpc"
)

type testRuntime struct {
	id      string
	signals Signals
}

func (r *testRuntime) MemoryProcess() *host.Proc { return nil }
func (r *testRuntime) MemoryEpoch() *uint64      { return nil }
func (r *testRuntime) MemorySignals() *Signals   { return &r.signals }

type testHost struct{ *Service }

func testService(t *testing.T) testHost {
	t.Helper()
	hp := &testRuntime{id: "qa-memory"}
	reg := memorySourceRegistry(t, map[string]string{"qa-memory": `{"memory_sources":[{"id":"memory","name":"Memory"}]}`})
	return testHost{&Service{started: func() bool { return true }, member: func() bool { return false },
		sources: &Sources{registry: reg, tracker: &Tracker{}, logf: t.Logf, lookup: func(id string) Runtime {
			if id == hp.id {
				return hp
			}
			return nil
		},
			sameRevision: func(a, b *extension.Extension) bool {
				return a != nil && b != nil && a.Record.ID == b.Record.ID && a.Manifest == b.Manifest
			}}}}
}

// memorySourceRegistry is an extension registry holding manifests, each a fake extension's contributes.
func memorySourceRegistry(t *testing.T, contributes map[string]string) *extension.Registry {
	t.Helper()
	reg := extension.NewRegistry(t.TempDir(), nil, nil, 0)
	for id, c := range contributes {
		m := &extension.Manifest{ManifestVersion: extension.ManifestVersion, ID: id, Name: id, Version: "1.0.0",
			Engines: extension.Engines{ExtensionProtocol: extension.Protocol}, Runtime: &extension.Runtime{Command: extension.Command{Path: id}}}
		if err := json.Unmarshal([]byte(c), &m.Contributes); err != nil {
			t.Fatal(err)
		}
		if err := m.Validate(); err != nil {
			t.Fatal(err)
		}
		if err := reg.AddBuiltin(m, "/opt/"+id, true); err != nil {
			t.Fatal(err)
		}
	}
	if err := reg.Load(context.Background()); err != nil {
		t.Fatal(err)
	}
	return reg
}

type fakeMemoryCaller struct {
	pages   map[string]json.RawMessage
	err     error
	asked   []string
	contrib string
}

func (f *fakeMemoryCaller) Call(ctx context.Context, method string, params, out any) error {
	p := params.(wire.MemoryEntriesParams)
	f.asked = append(f.asked, p.After)
	wantContrib := f.contrib
	if wantContrib == "" {
		wantContrib = "memory"
	}
	if method != "memory.entries" || p.Contribution != wantContrib || p.Limit != 200 {
		return fmt.Errorf("asked %s %+v", method, p)
	}
	if f.err != nil {
		if errors.Is(f.err, context.DeadlineExceeded) {
			<-ctx.Done()
			return ctx.Err()
		}
		return f.err
	}
	*(out.(*json.RawMessage)) = f.pages[p.After]
	return nil
}

func memoryTestBounds() MemoryReadBounds {
	return MemoryReadBounds{PageLimit: 200, ReadTimeout: 2 * time.Minute, TotalMost: 128 << 20, CallTimeout: 50 * time.Millisecond, AnswerMost: 1 << 20}
}

// Existing plugins still receive only contribution, limit and after. Short pages are followed too, through pools
// larger than the old five-page limit, without treating a full prefix as the complete source.
func TestMemoryPagesComplete(t *testing.T) {
	f := &fakeMemoryCaller{pages: map[string]json.RawMessage{}}
	const count = 24001
	for start := 0; start < count; start += 137 {
		page := wire.MemoryEntriesResult{Tagged: true}
		for i := start; i < min(start+137, count); i++ {
			page.Entries = append(page.Entries, wire.MemoryEntry{ID: fmt.Sprintf("qa-%d", i), Text: "qa: entry", Status: "active"})
		}
		if start+137 < count {
			page.HasMore, page.After = true, fmt.Sprintf("cursor-%d", start+137)
		}
		after := ""
		if start > 0 {
			after = fmt.Sprintf("cursor-%d", start)
		}
		f.pages[after], _ = json.Marshal(page)
	}
	pages, err := readMemoryPages(t.Context(), f, "memory", memoryTestBounds())
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, p := range pages {
		n += len(p.Entries)
	}
	if n != count || len(f.asked) != len(f.pages) || pages[len(pages)-1].Entries[0].ID != "qa-23975" {
		t.Fatalf("read %d entries in %d pages, asked %d", n, len(pages), len(f.asked))
	}
}

func TestMemoryPagesIncomplete(t *testing.T) {
	first := json.RawMessage(`{"entries": [], "tagged": true, "has_more": true, "after": "next"}`)
	last := json.RawMessage(`{"entries": [], "tagged": true, "has_more": false}`)
	for _, name := range []string{"cursor cycle", "total bytes", "total timeout", "late page failure"} {
		t.Run(name, func(t *testing.T) {
			b := memoryTestBounds()
			f := &fakeMemoryCaller{pages: map[string]json.RawMessage{"": first, "next": last}}
			switch name {
			case "cursor cycle":
				f.pages["next"] = first
			case "total bytes":
				b.TotalMost = len(first) + len(last) - 1
			case "total timeout":
				b.ReadTimeout = time.Nanosecond
			case "late page failure":
				f.pages["next"] = json.RawMessage(`{"entries": []}`)
			}
			if pages, err := readMemoryPages(t.Context(), f, "memory", b); err == nil || pages != nil {
				t.Fatalf("incomplete source cached: %d pages, error %v", len(pages), err)
			}
		})
	}
	// Retain the protocol's compatibility rule: has_more with no cursor means end of source.
	f := &fakeMemoryCaller{pages: map[string]json.RawMessage{"": json.RawMessage(`{"entries": [], "tagged": true, "has_more": true}`)}}
	if pages, err := readMemoryPages(t.Context(), f, "memory", memoryTestBounds()); err != nil || len(pages) != 1 {
		t.Fatalf("legacy end: %d pages, %v", len(pages), err)
	}
}

// A page whose own fields break the schema, an answer over the bound, an error and a timeout each fail the whole read;
// an entry that is not an entry object is dropped alone.
func TestMemoryPagesRefused(t *testing.T) {
	ctx := context.Background()
	for name, raw := range map[string]string{
		"null":                    `null`,
		"no entries":              `{"tagged": true, "has_more": false}`,
		"entries null":            `{"entries": null, "tagged": true, "has_more": false}`,
		"entries a string":        `{"entries": "qa", "tagged": true, "has_more": false}`,
		"no tagged":               `{"entries": [], "has_more": false}`,
		"tagged a string":         `{"entries": [], "tagged": "yes", "has_more": false}`,
		"no has_more":             `{"entries": [], "tagged": true}`,
		"after a number":          `{"entries": [], "tagged": true, "has_more": false, "after": 2}`,
		"after too long":          `{"entries": [], "tagged": true, "has_more": false, "after": "` + strings.Repeat("a", memoryAfterMost+1) + `"}`,
		"too many":                `{"entries": [` + strings.TrimSuffix(strings.Repeat(`{},`, memoryPageEntriesMost+1), ",") + `], "tagged": true, "has_more": false}`,
		"standing_bytes negative": `{"entries": [], "tagged": true, "has_more": false, "standing_bytes": -1}`,
		"standing_bytes a string": `{"entries": [], "tagged": true, "has_more": false, "standing_bytes": "4096"}`,
	} {
		f := &fakeMemoryCaller{pages: map[string]json.RawMessage{"": json.RawMessage(raw)}}
		if pages, err := readMemoryPages(ctx, f, "memory", memoryTestBounds()); err == nil {
			t.Errorf("%s: read %+v", name, pages)
		}
	}
	big := &fakeMemoryCaller{pages: map[string]json.RawMessage{"": json.RawMessage(`{"entries": [], "tagged": true, "has_more": false}`)}}
	b := memoryTestBounds()
	b.AnswerMost = 10
	if _, err := readMemoryPages(ctx, big, "memory", b); err == nil || !strings.Contains(err.Error(), "over 10") {
		t.Errorf("an answer over the bound: %v", err)
	}
	for name, err := range map[string]error{
		"not ready": &rpc.Error{Code: wire.MemoryErrorCodeNotReady, Message: "loading\nstill"},
		"timeout":   context.DeadlineExceeded,
	} {
		f := &fakeMemoryCaller{err: err}
		if _, got := readMemoryPages(ctx, f, "memory", memoryTestBounds()); got == nil || strings.Contains(got.Error(), "\n") {
			t.Errorf("%s: %v", name, got)
		}
	}
	mixed := &fakeMemoryCaller{pages: map[string]json.RawMessage{"": json.RawMessage(`{"entries": [3, {"id": "qa-ok", "text": "qa: ok", "status": "active"},
		{"id": "qa-rank", "text": "qa: rank", "status": "active", "rank": "high"}], "tagged": true, "has_more": false}`)}}
	pages, err := readMemoryPages(ctx, mixed, "memory", memoryTestBounds())
	if err != nil || len(pages) != 1 || len(pages[0].Entries) != 1 || pages[0].Entries[0].ID != "qa-ok" {
		t.Errorf("single entries dropped alone: %+v %v", pages, err)
	}
}

// The connectors of an extension that declares memory_sources are the ones whose read tools are withheld from the
// assistant's conversations; another extension's are not.
func TestMemoryPageStandingBytes(t *testing.T) {
	ctx := context.Background()
	for raw, want := range map[string]int{
		`{"entries": [], "tagged": true, "has_more": false, "standing_bytes": 6144}`:        6144,
		`{"entries": [], "tagged": true, "has_more": false, "standing_bytes": 99999999999}`: 1 << 30,
		`{"entries": [], "tagged": true, "has_more": false}`:                                0,
	} {
		f := &fakeMemoryCaller{pages: map[string]json.RawMessage{"": json.RawMessage(raw)}}
		pages, err := readMemoryPages(ctx, f, "memory", memoryTestBounds())
		if err != nil || len(pages) != 1 || pages[0].StandingBytes != want {
			t.Errorf("%s: %+v, %v; want standing_bytes %d", raw, pages, err, want)
		}
	}
}

func TestReadMemoryPagesMaxPagesBound(t *testing.T) {
	ctx := context.Background()
	f := &fakeMemoryCaller{pages: map[string]json.RawMessage{
		"":   json.RawMessage(`{"entries": [], "tagged": true, "has_more": true, "after": "p2"}`),
		"p2": json.RawMessage(`{"entries": [], "tagged": true, "has_more": false}`),
	}}
	b := memoryTestBounds()
	b.MaxPages = 1
	if _, err := readMemoryPages(ctx, f, "memory", b); err == nil || !strings.Contains(err.Error(), "over 1 pages") {
		t.Fatalf("MaxPages=1: err=%v", err)
	}
	b.MaxPages = 2
	pages, err := readMemoryPages(ctx, f, "memory", b)
	if err != nil || len(pages) != 2 {
		t.Fatalf("MaxPages=2: pages=%d err=%v", len(pages), err)
	}
}

type sceneCaller struct {
	requests []wire.MemoryEntriesParams
	reject   error
	paginate bool
}

func (c *sceneCaller) Call(_ context.Context, _ string, params, out any) error {
	p := params.(wire.MemoryEntriesParams)
	c.requests = append(c.requests, p)
	if p.Query != "" && c.paginate && p.After == "" {
		*(out.(*json.RawMessage)) = json.RawMessage(`{"entries":[],"tagged":true,"has_more":true,"after":"next"}`)
		return nil
	}
	if p.Query != "" && c.reject != nil {
		return c.reject
	}
	*(out.(*json.RawMessage)) = json.RawMessage(`{"entries":[{"id":"a","text":"a","status":"active","speaker_verified":false,"where":{"mode":"limited","places":[{"kind":"project","id":"demo"}]},"layer":"stance","domain":"work","topic":"demo","source_ref":"doc:a","updated_at":"2026-01-01T00:00:00Z"}],"tagged":true,"has_more":false}`)
	return nil
}
func TestMemorySceneStrictFallbackAndRestart(t *testing.T) {
	for _, err := range []error{&rpc.Error{Code: "invalid", Message: "invalid arguments: json: unknown field space"}, errors.New("json: unknown field query")} {
		gen := uint64(1)
		tracker := Tracker{generationOf: func(Runtime) uint64 { return gen }}
		hp := &testRuntime{}
		c := &sceneCaller{reject: err}
		p := wire.MemoryEntriesParams{Space: "team", Domain: "work", Projects: []string{"demo"}, Layers: []string{"stance"}, Query: "demo"}
		read := func() MemorySourceRead {
			r := MemorySourceRead{Contribution: "memory"}
			if !tracker.readScene(t.Context(), hp, gen, c, memoryTestBounds(), p, &r) {
				r.Pages, r.Err = readMemoryPages(t.Context(), c, r.Contribution, memoryTestBounds())
			}
			if r.Err != nil || len(r.Pages) != 1 {
				t.Fatal(r.Err)
			}
			return r
		}
		read()
		read()
		if len(c.requests) != 3 || c.requests[0].Space != "team" || len(c.requests[0].Layers) != 1 || len(c.requests[0].Projects) != 1 || c.requests[0].Domain != "work" {
			t.Fatal(c.requests)
		}
		for _, req := range c.requests[1:] {
			b, _ := json.Marshal(req)
			if string(b) != `{"contribution":"memory","limit":200}` {
				t.Fatal(string(b))
			}
		}
		gen++
		c.reject = nil
		e := read().Pages[0].Entries[0]
		if c.requests[3].Query != "demo" || e.SpeakerVerified == nil || *e.SpeakerVerified || e.Where.Places[0].ID != "demo" || e.Domain != "work" || e.Layer != "stance" || e.Topic != "demo" || e.SourceRef != "doc:a" || e.UpdatedAt == "" {
			t.Fatal(e)
		}
	}
}

func TestMemorySceneTransientFailureKeepsCapability(t *testing.T) {
	for _, tc := range []struct {
		page    bool
		message string
	}{
		{false, "invalid search"}, {true, "bad after"}, {true, "unknown field in cursor"},
	} {
		tracker, hp := Tracker{}, &testRuntime{}
		c := &sceneCaller{reject: &rpc.Error{Code: "invalid", Message: tc.message}, paginate: tc.page}
		p := wire.MemoryEntriesParams{Query: "roadmap"}
		r := MemorySourceRead{Contribution: "memory"}
		if tracker.readScene(t.Context(), hp, 0, c, memoryTestBounds(), p, &r) || hp.signals.legacy.Load() != nil || r.SceneMatched || len(r.Pages) != 0 {
			t.Fatalf("failed scene must use local matching this turn: %+v", tc)
		}
		c.reject = nil
		if !tracker.readScene(t.Context(), hp, 0, c, memoryTestBounds(), p, &r) || !r.SceneMatched || r.Err != nil {
			t.Fatalf("lost scene support: %+v", r)
		}
	}
}

type hookMemoryCaller struct {
	call func(ctx context.Context, method string, params, out any) error
}

func (c hookMemoryCaller) Call(ctx context.Context, method string, params, out any) error {
	return c.call(ctx, method, params, out)
}

func TestMemoryWritesDoNotInterruptReads(t *testing.T) {
	h := testService(t)
	p := h.sources.registry.SnapshotExact("qa-memory")
	hp := h.sources.get("qa-memory")
	h.sources.tracker.generationOf = func(Runtime) uint64 { return 1 }
	calls := 0
	h.sources.tracker.openCaller = func(string) Caller {
		return hookMemoryCaller{call: func(ctx context.Context, _ string, _ any, out any) error {
			calls++
			h.sources.Changed(hp, p, json.RawMessage(`{"contribution":"memory","reason":"delta"}`))
			*(out.(*json.RawMessage)) = json.RawMessage(`{"entries":[{"id":"visible","text":"current","status":"active"}],"tagged":true,"has_more":false}`)
			return ctx.Err()
		}}
	}
	for i := 1; i <= 3; i++ {
		got := h.MemorySceneReads(t.Context(), memoryTestBounds(), wire.MemoryEntriesParams{Query: "example"})
		if len(got) != 1 || got[0].Err != nil || !got[0].SceneMatched || len(got[0].Pages) != 1 || len(got[0].Pages[0].Entries) != 1 || calls != i {
			t.Fatalf("read %d interrupted or reused, calls=%d result=%+v", i, calls, got)
		}
	}
}
