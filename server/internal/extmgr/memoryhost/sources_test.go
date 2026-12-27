package memoryhost

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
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

func (h testHost) onChange(fn func(context.Context)) {
	h.sources.notify = func() { fn(context.Background()) }
}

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

func TestMemorySceneTimeoutBorrowsPoolReadOnly(t *testing.T) {
	h := testService(t)

	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	m := h.sources.tracker
	m.now = func() time.Time { return now }
	c := &sceneCaller{}
	m.openCaller = func(string) Caller { return c }
	b := memoryTestBounds()
	if r := h.MemorySourceReads(t.Context(), b); len(r) != 1 || r[0].Err != nil {
		t.Fatal(r)
	}
	key := memorySourceKey{extension: "qa-memory", contribution: "memory"}
	now = now.Add(memorySourceCacheFresh + time.Second)
	expired, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer cancel()
	for _, age := range []time.Duration{0, 16 * time.Minute} {
		now = now.Add(age)
		r := h.MemorySceneReads(expired, b, wire.MemoryEntriesParams{Query: "demo"})
		if len(r) != 1 || r[0].SceneMatched || (r[0].Err == nil) != (age == 0) || len(c.requests) != 1 {
			t.Fatalf("invalid fallback at %v: %+v", age, r)
		}
		m.mu.Lock()
		ok := m.entries[key].cachedOK
		m.mu.Unlock()
		if !ok {
			t.Fatal("scene invalidated the pool")
		}
	}
}

type hookMemoryCaller struct {
	call func(ctx context.Context, method string, params, out any) error
}

func (c hookMemoryCaller) Call(ctx context.Context, method string, params, out any) error {
	return c.call(ctx, method, params, out)
}

// TestMemorySceneReadOnlyPreservesRestartNotificationAndReconfigured verifies that
// MemorySceneReads keeps Tracker strictly read-only:
//   - a scene read arriving between a process generation increment and async memorySourceUp
//     does not advance st.procGen or clear st.cachedOK (even on unfiltered scene fallback),
//     so memorySourceUp still notifies downstream caches and the next full pull logs reason=plugin_restart;
//   - a scene read after dropExtension does not create t.entries[key] or consume t.reconfigured[key],
//     so the next full pull still logs reason=generation_changed.
func TestMemorySceneReadOnlyPreservesRestartNotificationAndReconfigured(t *testing.T) {
	ctx := context.Background()
	h := testService(t)

	p := h.sources.registry.SnapshotExact("qa-memory")
	hp := h.sources.get("qa-memory")
	key := memorySourceKey{extension: "qa-memory", contribution: "memory"}

	var logMu sync.Mutex
	var logs []string
	h.sources.logf = func(format string, args ...any) {
		logMu.Lock()
		logs = append(logs, fmt.Sprintf(format, args...))
		logMu.Unlock()
	}
	takeLogs := func() []string {
		logMu.Lock()
		defer logMu.Unlock()
		out := slices.Clone(logs)
		logs = nil
		return out
	}

	var genMu sync.Mutex
	curGen := uint64(1)
	h.sources.tracker.generationOf = func(Runtime) uint64 {
		genMu.Lock()
		defer genMu.Unlock()
		return curGen
	}
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	h.sources.tracker.now = func() time.Time { return now }

	var bodyMu sync.Mutex
	body := "v1-before-restart"
	rejectQuery := true
	h.sources.tracker.openCaller = func(string) Caller {
		return hookMemoryCaller{call: func(_ context.Context, _ string, params, out any) error {
			req := params.(wire.MemoryEntriesParams)
			bodyMu.Lock()
			txt, rq := body, rejectQuery
			bodyMu.Unlock()
			if rq && req.Query != "" {
				return errors.New("json: unknown field query")
			}
			*(out.(*json.RawMessage)) = json.RawMessage(fmt.Sprintf(`{"entries": [{"id": "m1", "text": %q, "status": "active"}], "tagged": true, "has_more": false}`, txt))
			return nil
		}}
	}

	notified := 0
	h.onChange(func(context.Context) { notified++ })

	// 1. Prime shared pool at procGen=1.
	reads := h.MemorySourceReads(ctx, memoryTestBounds())
	if len(reads) != 1 || reads[0].Err != nil {
		t.Fatalf("cold pull failed: %+v", reads)
	}
	_ = takeLogs()

	// 2. Simulate in-place restart: host.Proc bumps generation to 2 BEFORE async OnUp runs.
	genMu.Lock()
	curGen = 2
	genMu.Unlock()
	bodyMu.Lock()
	body = "v2-after-restart"
	bodyMu.Unlock()

	// Interleave MemorySceneReads (including unfiltered fallback) before memorySourceUp;
	// shared tracker state must remain untouched.
	sceneReads := h.MemorySceneReads(ctx, memoryTestBounds(), wire.MemoryEntriesParams{Query: "demo"})
	if len(sceneReads) != 1 || sceneReads[0].Err != nil || sceneReads[0].Pages[0].Entries[0].Text != "v2-after-restart" {
		t.Fatalf("scene read failed: %+v", sceneReads)
	}
	sceneFallbackLogs := takeLogs()
	if len(sceneFallbackLogs) != 1 || !strings.Contains(sceneFallbackLogs[0], "contribution=memory reason=plugin_restart") {
		t.Fatalf("unexpected scene fallback logs: %v", sceneFallbackLogs)
	}
	h.sources.tracker.mu.Lock()
	st := h.sources.tracker.entries[key]
	gotProcGen, gotCachedOK := st.procGen, st.cachedOK
	h.sources.tracker.mu.Unlock()
	if gotProcGen != 1 || !gotCachedOK {
		t.Fatalf("MemorySceneReads mutated shared state: procGen=%d cachedOK=%t, want procGen=1 cachedOK=true", gotProcGen, gotCachedOK)
	}
	if notified != 0 {
		t.Fatalf("scene read unexpectedly notified=%d", notified)
	}

	// 3. Async memorySourceUp runs now: it must still detect 1 -> 2 and notify downstream caches.
	h.sources.SourceUp(hp, p)
	if notified != 1 {
		t.Fatalf("memorySourceUp after interleaved scene read notified=%d, want 1", notified)
	}
	_ = takeLogs()
	reads = h.MemorySourceReads(ctx, memoryTestBounds())
	if len(reads) != 1 || reads[0].Err != nil || reads[0].Pages[0].Entries[0].Text != "v2-after-restart" {
		t.Fatalf("post-restart read = %+v", reads)
	}
	restartLogs := takeLogs()
	if len(restartLogs) != 1 || !strings.Contains(restartLogs[0], "contribution=memory reason=plugin_restart") {
		t.Fatalf("unexpected restart logs: %v", restartLogs)
	}

	// 4. After dropExtension, MemorySceneReads must neither recreate t.entries[key] nor delete t.reconfigured[key].
	h.sources.tracker.DropExtension("qa-memory")
	_ = h.MemorySceneReads(ctx, memoryTestBounds(), wire.MemoryEntriesParams{Query: "demo"})
	h.sources.tracker.mu.Lock()
	_, hasEntry := h.sources.tracker.entries[key]
	stillReconfigured := h.sources.tracker.reconfigured[key]
	h.sources.tracker.mu.Unlock()
	if hasEntry || !stillReconfigured {
		t.Fatalf("MemorySceneReads mutated drop state: hasEntry=%t reconfigured=%t, want false true", hasEntry, stillReconfigured)
	}
	_ = takeLogs()
	reads = h.MemorySourceReads(ctx, memoryTestBounds())
	if len(reads) != 1 || reads[0].Err != nil {
		t.Fatalf("post-drop read = %+v", reads)
	}
	reconfigLogs := takeLogs()
	if len(reconfigLogs) != 1 || !strings.Contains(reconfigLogs[0], "contribution=memory reason=generation_changed") {
		t.Fatalf("unexpected post-drop logs: %v", reconfigLogs)
	}
}

// TestMemorySourceInitialReadyNoDuplicatePull verifies that when an onCall or starting
// extension has procGen==0 at beginRead and becomes ready (procGen=1) during the pull,
// finishRead commits the fetched snapshot and advances st.procGen without triggering a
// back-to-back duplicate pull on OnUp—regardless of whether OnUp runs before or after finishRead.
func TestMemorySourceInitialReadyNoDuplicatePull(t *testing.T) {
	ctx := context.Background()
	key := memorySourceKey{extension: "qa-memory", contribution: "memory"}

	for _, tc := range []struct {
		name           string
		onUpDuringCall bool
	}{
		{name: "finishRead_before_OnUp", onUpDuringCall: false},
		{name: "OnUp_before_finishRead", onUpDuringCall: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := testService(t)

			p := h.sources.registry.SnapshotExact("qa-memory")
			hp := h.sources.get("qa-memory")

			var genMu sync.Mutex
			curGen := uint64(0)
			h.sources.tracker.generationOf = func(Runtime) uint64 {
				genMu.Lock()
				defer genMu.Unlock()
				return curGen
			}
			now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
			h.sources.tracker.now = func() time.Time { return now }

			var notifyMu sync.Mutex
			notified := 0
			h.onChange(func(context.Context) {
				notifyMu.Lock()
				notified++
				notifyMu.Unlock()
			})

			calls := 0
			h.sources.tracker.openCaller = func(string) Caller {
				return hookMemoryCaller{call: func(_ context.Context, _ string, _ any, out any) error {
					calls++
					genMu.Lock()
					curGen = 1
					genMu.Unlock()
					if tc.onUpDuringCall {
						h.sources.SourceUp(hp, p)
					}
					*(out.(*json.RawMessage)) = json.RawMessage(`{"entries": [{"id": "m1", "text": "initial-ready", "status": "active"}], "tagged": true, "has_more": false}`)
					return nil
				}}
			}

			reads := h.MemorySourceReads(ctx, memoryTestBounds())
			if len(reads) != 1 || reads[0].Err != nil || reads[0].Pages[0].Entries[0].Text != "initial-ready" {
				t.Fatalf("initial read failed: %+v", reads)
			}
			if !tc.onUpDuringCall {
				h.sources.SourceUp(hp, p)
			}

			notifyMu.Lock()
			gotNotified := notified
			notifyMu.Unlock()
			if gotNotified != 0 {
				t.Fatalf("initial startup fired spurious OnUp notification=%d, want 0", gotNotified)
			}
			h.sources.tracker.mu.Lock()
			st := h.sources.tracker.entries[key]
			gotProcGen, gotCachedOK, gotDirty := st.procGen, st.cachedOK, st.dirty
			h.sources.tracker.mu.Unlock()
			if gotProcGen != 1 || !gotCachedOK || gotDirty {
				t.Fatalf("state after initial ready: procGen=%d cachedOK=%t dirty=%t, want 1 true false", gotProcGen, gotCachedOK, gotDirty)
			}
			if calls != 1 {
				t.Fatalf("initial read calls=%d, want 1", calls)
			}

			// A real subsequent in-place restart (1 -> 2) must still fire OnUp notification.
			genMu.Lock()
			curGen = 2
			genMu.Unlock()
			h.sources.SourceUp(hp, p)
			notifyMu.Lock()
			gotNotified = notified
			notifyMu.Unlock()
			if gotNotified != 1 {
				t.Fatalf("subsequent restart notified=%d, want 1", gotNotified)
			}
		})
	}

	// If a cold procGen==0 read fails before the process comes up, a subsequent OnUp must notify to recover immediately.
	t.Run("failed_cold_read_notifies_on_late_OnUp", func(t *testing.T) {
		h := testService(t)

		p := h.sources.registry.SnapshotExact("qa-memory")
		hp := h.sources.get("qa-memory")

		var genMu sync.Mutex
		curGen := uint64(0)
		h.sources.tracker.generationOf = func(Runtime) uint64 {
			genMu.Lock()
			defer genMu.Unlock()
			return curGen
		}
		h.sources.tracker.openCaller = func(string) Caller {
			return hookMemoryCaller{call: func(context.Context, string, any, any) error {
				return errors.New("still starting")
			}}
		}
		notified := 0
		h.onChange(func(context.Context) { notified++ })

		reads := h.MemorySourceReads(ctx, memoryTestBounds())
		if len(reads) != 1 || reads[0].Err == nil {
			t.Fatalf("expected cold startup failure, got %+v", reads)
		}
		genMu.Lock()
		curGen = 1
		genMu.Unlock()
		h.sources.SourceUp(hp, p)
		if notified != 1 {
			t.Fatalf("late OnUp after failed cold read notified=%d, want 1", notified)
		}
	})
}

// TestMemorySourceConcurrentChangedRejectsStaleFinishRead verifies under -race that a
// concurrent memory.changed arriving while MemorySourceReads is blocked inside
// readMemoryQueryCounted prevents finishRead from committing the stale snapshot, preserves
// dirty=true, and ensures the next MemorySourceReads pulls the updated entries.
func TestMemorySourceConcurrentChangedRejectsStaleFinishRead(t *testing.T) {
	ctx := context.Background()
	h := testService(t)

	p := h.sources.registry.SnapshotExact("qa-memory")
	hp := h.sources.get("qa-memory")
	key := memorySourceKey{extension: "qa-memory", contribution: "memory"}

	h.sources.tracker.generationOf = func(Runtime) uint64 { return 1 }
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	h.sources.tracker.now = func() time.Time { return now }

	var notifyMu sync.Mutex
	notified := 0
	h.onChange(func(context.Context) {
		notifyMu.Lock()
		notified++
		notifyMu.Unlock()
	})

	started := make(chan struct{})
	release := make(chan struct{})
	var callMu sync.Mutex
	calls := 0
	h.sources.tracker.openCaller = func(string) Caller {
		return hookMemoryCaller{call: func(_ context.Context, _ string, _ any, out any) error {
			callMu.Lock()
			calls++
			n := calls
			callMu.Unlock()
			if n == 1 {
				close(started)
				<-release
				*(out.(*json.RawMessage)) = json.RawMessage(`{"entries": [{"id": "m1", "text": "stale-v1", "status": "active"}], "tagged": true, "has_more": false}`)
				return nil
			}
			*(out.(*json.RawMessage)) = json.RawMessage(`{"entries": [{"id": "m1", "text": "fresh-v2", "status": "active"}], "tagged": true, "has_more": false}`)
			return nil
		}}
	}

	readDone := make(chan []MemorySourceRead, 1)
	go func() {
		readDone <- h.MemorySourceReads(ctx, memoryTestBounds())
	}()

	<-started
	// Fire memory.changed concurrently while the first MemorySourceReads is in flight.
	h.sources.Changed(hp, p, json.RawMessage(`{"contribution": "memory", "data_generation": 1, "reason": "mark_wrong"}`))
	close(release)
	<-readDone

	notifyMu.Lock()
	gotNotified := notified
	notifyMu.Unlock()
	if gotNotified != 1 {
		t.Fatalf("concurrent memory.changed notified=%d, want 1", gotNotified)
	}

	h.sources.tracker.mu.Lock()
	st := h.sources.tracker.entries[key]
	gotDirty, gotCachedOK := st.dirty, st.cachedOK
	h.sources.tracker.mu.Unlock()
	if !gotDirty || gotCachedOK {
		t.Fatalf("stale finishRead must be rejected: dirty=%t cachedOK=%t, want true false", gotDirty, gotCachedOK)
	}

	// Next MemorySourceReads must pull fresh-v2 and populate cache cleanly.
	reads := h.MemorySourceReads(ctx, memoryTestBounds())
	if len(reads) != 1 || reads[0].Err != nil || reads[0].Pages[0].Entries[0].Text != "fresh-v2" {
		t.Fatalf("follow-up pull = %+v, want fresh-v2", reads)
	}
	h.sources.tracker.mu.Lock()
	st = h.sources.tracker.entries[key]
	gotDirty, gotCachedOK = st.dirty, st.cachedOK
	cachedText := st.cached.Pages[0].Entries[0].Text
	h.sources.tracker.mu.Unlock()
	if gotDirty || !gotCachedOK || cachedText != "fresh-v2" {
		t.Fatalf("state after follow-up pull: dirty=%t cachedOK=%t text=%q", gotDirty, gotCachedOK, cachedText)
	}
}
