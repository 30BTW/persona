package extmgr

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
	memorypurge "github.com/nwverse/persona/server/internal/assistant/memorycontrols/purge"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extmgr/memoryhost"
	"github.com/nwverse/persona/server/internal/kbwire"
	"github.com/nwverse/persona/server/internal/rpc"
)

type retainTrustTestStore struct {
	*extensionStore
	trusts map[string]db.ExtensionTrust
}

func (s *retainTrustTestStore) ExtensionTrusts(context.Context) (map[string]db.ExtensionTrust, error) {
	return s.trusts, nil
}

func retainTestManager(t *testing.T) (*Manager, *retainTrustTestStore, memoryhost.Binding) {
	t.Helper()
	h := newTestManager(t)
	store := &retainTrustTestStore{extensionStore: newExtensionStore()}
	h.store = store
	startTestExtensions(t, h)
	const id = "qa-primary"
	installForTest(t, h, memoryEnginePackage(t, id, "retain"))
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := h.extensions.get(id).proc.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	binding := memoryTestBinding(t, h, id)
	binding.Write, binding.OwnerID = true, "example-owner"
	binding.WriteVisibility = []string{kbwire.RetainArchiveVisibility}
	return h, store, binding
}

func retainConfig(binding memoryhost.Binding) *memoryhost.Config {
	return &memoryhost.Config{Primary: &binding, MaxBytes: binding.MaxBytes}
}

func retainEvent(position kbwire.EventPosition, revision, content string) (kbwire.DurableEvent, kbwire.RetainMaterial) {
	ref := kbwire.DurableSourceRef{
		SourceID: "opaque-source", SourceEpoch: "source-generation", SourceRevision: kbwire.SourceRevision(revision),
		ChatID: "example-chat", Day: "2026-01-01", Digest: fmt.Sprintf("%x", sha256.Sum256([]byte(content))),
		ObservedAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
	}
	event := kbwire.DurableEvent{StreamID: "archive-stream", Position: position, EventID: kbwire.SourceEventID(revision), Kind: kbwire.SourceUpdated,
		SourceRefs: []kbwire.DurableSourceRef{ref}, ObservedAt: ref.ObservedAt}
	return event, kbwire.RetainMaterial{Ref: ref, ArchiveSource: "example", Categories: []string{}, Content: content}
}

func reserveTestRetain() (func(), error) { return func() {}, nil }

func TestMemoryRetainProcessRPC(t *testing.T) {
	h, _, binding := retainTestManager(t)
	h.extensions.memory.ReplaceEngines(retainConfig(binding))
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := h.extensions.get(binding.Extension).proc.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	consumer := h.MemoryRetainConsumer()
	if !h.MemoryRetainConfigured() || consumer == "" {
		t.Fatal("configured declared primary was unavailable")
	}
	event, material := retainEvent(1, "event-1", "synthetic archived text")
	if err := h.RetainMemorySource(ctx, consumer, event, material, reserveTestRetain); err != nil {
		t.Fatalf("retain RPC: %v", err)
	}
}

func TestMemoryRetainWriteAndCategoryGrants(t *testing.T) {
	h, store, binding := retainTestManager(t)
	installForTest(t, h, memoryEnginePackage(t, "qa-overlay", "v1"))
	h.extensions.memory.ReplaceEngines(retainConfig(binding))
	consumer := h.MemoryRetainConsumer()
	event, material := retainEvent(1, "event-1", "synthetic material")
	var calls int
	h.extensions.memory.BindCaller(func(id string) memoryhost.Caller {
		return memoryEngineCaller(func(_ context.Context, method string, params, out any) error {
			calls++
			if id != binding.Extension || method != ext.MemoryRetainMethod {
				t.Fatalf("unexpected writer: %s %s", id, method)
			}
			p := params.(memoryhost.RetainParams)
			*out.(*json.RawMessage) = json.RawMessage(fmt.Sprintf(`{"operation_id":%q,"status":"complete","document_id":"doc","revision":%d}`, p.OperationID, p.SourceRef.Revision))
			return nil
		})
	})
	for _, tc := range []struct {
		name string
		edit func(*memoryhost.Binding)
	}{
		{"read-only", func(b *memoryhost.Binding) { b.Write = false }},
		{"ungranted-space", func(b *memoryhost.Binding) { b.Spaces = []string{"other"} }},
		{"ungranted-visibility", func(b *memoryhost.Binding) { b.WriteVisibility = []string{"shared"} }},
		{"missing-owner", func(b *memoryhost.Binding) { b.OwnerID = "" }},
		{"moved-installation", func(b *memoryhost.Binding) { b.InstalledAt = b.InstalledAt.Add(time.Second) }},
		{"changed-permissions", func(b *memoryhost.Binding) { b.PermissionDigest = "obsolete" }},
		{"legacy-provider", func(b *memoryhost.Binding) {
			*b = memoryTestBinding(t, h, "qa-overlay")
			b.Write, b.OwnerID, b.WriteVisibility = true, "example-owner", []string{"assistant_only"}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wrong := binding
			tc.edit(&wrong)
			h.extensions.memory.ReplaceEngines(retainConfig(wrong))
			if h.MemoryRetainConsumer() != "" || h.RetainMemorySource(t.Context(), consumer, event, material, reserveTestRetain) == nil || calls != 0 {
				t.Fatal("ungranted writer dispatched")
			}
		})
	}
	h.extensions.memory.ReplaceEngines(nil)
	if h.MemoryRetainConfigured() || h.MemoryRetainConsumer() != "" || h.RetainMemorySource(t.Context(), consumer, event, material, reserveTestRetain) == nil || calls != 0 {
		t.Fatal("implicit legacy discovery dispatched a retain")
	}
	h.extensions.memory.ReplaceEngines(retainConfig(binding))
	material.Categories = []string{"health", "finance"}
	store.trusts = map[string]db.ExtensionTrust{binding.Extension: {Categories: []string{"health"}}}
	if allowed, err := h.MemoryRetainAllowed(t.Context(), consumer, material.Categories); err != nil || allowed {
		t.Fatalf("incomplete category grant: %t %v", allowed, err)
	}
	if err := h.RetainMemorySource(t.Context(), consumer, event, material, reserveTestRetain); err == nil || calls != 0 {
		t.Fatal("restricted material reached the process")
	}
	ledger, err := memorypurge.Load(t.Context(), memorypurge.StoreOf(store))
	if err != nil || len(ledger.Installations) != 0 {
		t.Fatal("rejected write registered a purge obligation", err)
	}
	store.trusts[binding.Extension] = db.ExtensionTrust{Categories: []string{"health", "finance"}}
	if allowed, err := h.MemoryRetainAllowed(t.Context(), consumer, material.Categories); err != nil || !allowed {
		t.Fatalf("complete category grant: %t %v", allowed, err)
	}
	if err := h.RetainMemorySource(t.Context(), consumer, event, material, reserveTestRetain); err != nil || calls != 1 {
		t.Fatalf("authorized retain: calls=%d %v", calls, err)
	}
	material.Categories = nil
	if err := h.RetainMemorySource(t.Context(), consumer, event, material, reserveTestRetain); err == nil || calls != 1 {
		t.Fatal("unclassified material reached the process")
	}
}

func TestMemoryRetainStableOperationRevisionAndPurgeFence(t *testing.T) {
	h, _, binding := retainTestManager(t)
	h.extensions.memory.ReplaceEngines(retainConfig(binding))
	consumer := h.MemoryRetainConsumer()
	if consumer == "" {
		t.Fatal("primary unavailable")
	}
	var calls []memoryhost.RetainParams
	h.extensions.memory.BindCaller(func(id string) memoryhost.Caller {
		return memoryEngineCaller(func(_ context.Context, _ string, params, out any) error {
			p := params.(memoryhost.RetainParams)
			calls = append(calls, p)
			switch len(calls) {
			case 1:
				return context.DeadlineExceeded
			case 2:
				*out.(*json.RawMessage) = json.RawMessage(fmt.Sprintf(`{"operation_id":%q,"status":"pending"}`, p.OperationID))
			case 3:
				*out.(*json.RawMessage) = json.RawMessage(`{"operation_id":"different-operation","status":"complete","revision":1,"document_id":"doc"}`)
			default:
				*out.(*json.RawMessage) = json.RawMessage(fmt.Sprintf(`{"operation_id":%q,"status":"complete","revision":%d,"document_id":"doc"}`, p.OperationID, p.SourceRef.Revision))
			}
			return nil
		})
	})
	event, material := retainEvent(1, "event-1", "synthetic material")
	for _, want := range []error{context.DeadlineExceeded, memoryhost.ErrRetainPending, ErrMemoryResponseInvalid, nil} {
		if err := h.RetainMemorySource(t.Context(), consumer, event, material, reserveTestRetain); !errors.Is(err, want) {
			t.Fatalf("want %v, got %v", want, err)
		}
	}
	for _, call := range calls[1:] {
		if !reflect.DeepEqual(call, calls[0]) {
			t.Fatal("a retry changed its operation or request")
		}
	}
	updated, material2 := retainEvent(2, "event-2", "new synthetic material")
	if err := h.RetainMemorySource(t.Context(), consumer, updated, material2, reserveTestRetain); err != nil {
		t.Fatal(err)
	}
	last := calls[len(calls)-1]
	if last.SourceRef.ID != calls[0].SourceRef.ID || last.SourceRef.Segment != calls[0].SourceRef.Segment ||
		last.SourceRef.Revision != 2 || calls[0].SourceRef.Revision != 1 || last.OperationID == calls[0].OperationID {
		t.Fatal("source identity or increasing revision was lost")
	}
	target, _ := h.memoryService().ArchiveTarget()
	st := memorypurge.StoreOf(h.store)
	ledger, err := memorypurge.Load(t.Context(), st)
	if err != nil || !slices.Contains(ledger.Installations, target) || target.Dataset != binding.Dataset {
		t.Fatalf("writer dataset missing from deletion inventory: %+v %v", ledger.Installations, err)
	}
	intent, err := memorypurge.Accept(t.Context(), st, "forget", assistantwire.PurgeSelector{Source: "example"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := memorypurge.ArchiveDone(t.Context(), st, intent.Tombstone, assistantwire.KBForgotten{}); err != nil {
		t.Fatal(err)
	}
	if err := h.RetainMemorySource(t.Context(), consumer, updated, material2, reserveTestRetain); !errors.Is(err, memorypurge.ErrRevoked) || len(calls) != 5 {
		t.Fatalf("engine with pending purge received a write: calls=%d %v", len(calls), err)
	}
}

func TestMemoryRetainSettlesOnlyClassifiedProviderConflict(t *testing.T) {
	h, store, binding := retainTestManager(t)
	h.extensions.memory.ReplaceEngines(retainConfig(binding))
	store.trusts = map[string]db.ExtensionTrust{binding.Extension: {Categories: []string{"health"}}}
	conflict := &rpc.Error{Code: "conflict", Message: "The revision, scope, or operation conflicts with the recorded state."}
	var response error = conflict
	h.extensions.memory.BindCaller(func(string) memoryhost.Caller {
		return memoryEngineCaller(func(context.Context, string, any, any) error { return response })
	})
	consumer := h.MemoryRetainConsumer()
	event, material := retainEvent(2, "second", "synthetic archive revision")
	if err := h.RetainMemorySource(t.Context(), consumer, event, material, reserveTestRetain); !errors.Is(err, conflict) {
		t.Fatalf("ordinary conflict was settled: %v", err)
	}
	material.Categories = []string{"health"}
	if err := h.RetainMemorySource(t.Context(), consumer, event, material, reserveTestRetain); !errors.Is(err, kbwire.ErrRetainClassifiedConflict) {
		t.Fatalf("classified conflict was left pending: %v", err)
	}
	response = &rpc.Error{Code: "not_ready"}
	if err := h.RetainMemorySource(t.Context(), consumer, event, material, reserveTestRetain); !errors.Is(err, response) {
		t.Fatalf("transient error was settled: %v", err)
	}
}

func TestWorkerRetainRequiresExplicitVisibilityGrant(t *testing.T) {
	h, _, b := retainTestManager(t)
	h.extensions.memory.ReplaceEngines(retainConfig(b))
	event, m := retainEvent(1, "shared-event", "Use metric units")
	m.SharedWithWorkers = true
	m.Ref.Kind = kbwire.SourceRemember
	m.Ref.SourceID = "shared:0123456789abcdef01234567:remember-example"
	event.SourceRefs[0] = m.Ref
	calls := 0
	h.extensions.memory.BindCaller(func(string) memoryhost.Caller {
		return memoryEngineCaller(func(_ context.Context, method string, params, out any) error {
			calls++
			p := params.(memoryhost.RetainParams)
			if method != ext.MemoryRetainMethod || p.Visibility != kbwire.RetainWorkerVisibility || !p.Async {
				t.Fatal(method, p.Visibility)
			}
			*out.(*json.RawMessage) = json.RawMessage(fmt.Sprintf(`{"operation_id":%q,"status":"complete","document_id":"example","revision":1}`, p.OperationID))
			return nil
		})
	})
	dispatch := func() error {
		return h.RetainMemorySource(t.Context(), h.MemoryRetainConsumer(), event, m, reserveTestRetain)
	}
	deny := func() {
		t.Helper()
		if !errors.Is(dispatch(), memoryhost.ErrReadNotGranted) || calls != 0 {
			t.Fatal("shared without permission")
		}
	}
	deny()
	b.WriteVisibility = []string{kbwire.RetainArchiveVisibility, kbwire.RetainWorkerVisibility}
	h.extensions.memory.ReplaceEngines(retainConfig(b))
	m.Categories = []string{"health"}
	deny()
	m.Categories = []string{}
	m.Ref.Kind = kbwire.SourceSummary
	deny()
	m.Ref.Kind = kbwire.SourceRemember
	if err := dispatch(); err != nil || calls != 1 {
		t.Fatal(err, calls)
	}
}

func TestRetainInFlightDoesNotBlockPolicy(t *testing.T) {
	h, store, binding := retainTestManager(t)
	binding.TimeoutMS = 5000
	h.extensions.memory.ReplaceEngines(retainConfig(binding))
	consumer := h.MemoryRetainConsumer()
	started, release := make(chan struct{}, 2), make(chan struct{})
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	h.extensions.memory.BindCaller(func(string) memoryhost.Caller {
		return memoryEngineCaller(func(ctx context.Context, _ string, params, out any) error {
			p := params.(memoryhost.RetainParams)
			if p.Context != "Conversation: Planning" {
				return errors.New("missing context")
			}
			started <- struct{}{}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-release:
			}
			*out.(*json.RawMessage) = json.RawMessage(fmt.Sprintf(`{"operation_id":%q,"status":"complete","revision":%d,"document_id":"ok"}`, p.OperationID, p.SourceRef.Revision))
			return nil
		})
	})
	result := make(chan error, 2)
	for i := 1; i <= 2; i++ {
		event, m := retainEvent(kbwire.EventPosition(i), fmt.Sprint(i), "note")
		m.Context = "Conversation: Planning"
		go func() { result <- h.RetainMemorySource(t.Context(), consumer, event, m, reserveTestRetain) }()
		select {
		case <-started:
		case err := <-result:
			t.Fatal(err)
		case <-time.After(2 * time.Second):
			t.Fatal("concurrent retain blocked")
		}
	}
	accepted := make(chan error, 1)
	go func() {
		intent, err := memorypurge.Accept(t.Context(), memorypurge.StoreOf(store), "delete", assistantwire.PurgeSelector{Source: "example"}, nil)
		if err == nil && len(intent.Receipts) != 1 {
			err = errors.New("in-flight installation missing")
		}
		accepted <- err
	}()
	select {
	case err := <-accepted:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("policy lock held across RPC")
	}
	close(release)
	for range 2 {
		if err := <-result; !errors.Is(err, memorypurge.ErrRevoked) {
			t.Fatalf("late receipt accepted: %v", err)
		}
	}
}

func TestMemoryLabelRetainAndAliases(t *testing.T) {
	h, _, b := retainTestManager(t)
	for _, private := range []string{"private", "owner_only", "assistant_only"} {
		for _, shared := range []string{"shared", "shared_with_workers"} {
			b.Spaces = []string{"main"}
			b.WriteVisibility = []string{private, shared}
			cfg := retainConfig(b)
			h.extensions.memory.ReplaceEngines(cfg)
			if err := memoryhost.Validate(cfg); err != nil || !h.WorkerMemoryWritable() {
				t.Fatal(private, shared, err)
			}
		}
	}
}
func TestRevisedRememberConflictIsTerminal(t *testing.T) {
	h, _, binding := retainTestManager(t)
	h.extensions.memory.ReplaceEngines(retainConfig(binding))
	response := &rpc.Error{Code: "conflict"}
	h.extensions.memory.BindCaller(func(string) memoryhost.Caller {
		return memoryEngineCaller(func(context.Context, string, any, any) error { return response })
	})
	event, m := retainEvent(2, "second", "relinked note")
	m.Ref.Kind, m.Ref.ChatID, m.Ref.SourceID, m.Ref.Revision = kbwire.SourceRemember, "", "remember-example", 2
	m.Project = "atlas"
	event.SourceRefs[0] = m.Ref
	send := func() error {
		return h.RetainMemorySource(t.Context(), h.MemoryRetainConsumer(), event, m, reserveTestRetain)
	}
	if err := send(); !errors.Is(err, kbwire.ErrRetainRememberConflict) {
		t.Fatal(err)
	}
	response.Code = "not_ready"
	if err := send(); !errors.Is(err, response) {
		t.Fatalf("transient error: %v", err)
	}
}

func TestMemoryPurgeUnrelatedArtifactKeepsPrimaryAvailable(t *testing.T) {
	h, _, binding := retainTestManager(t)
	h.extensions.memory.ReplaceEngines(retainConfig(binding))
	ctx := t.Context()
	consumer := h.MemoryRetainConsumer()
	event, material := retainEvent(1, "event-1", "synthetic archive revision")
	if err := h.RetainMemorySource(ctx, consumer, event, material, reserveTestRetain); err != nil {
		t.Fatal(err)
	}
	read := func() MemorySourceRead {
		reads := h.PrimaryMemorySceneReads(ctx, memoryTestBounds(), wire.MemoryEntriesParams{Query: "examples"}, true)
		if len(reads) != 1 {
			t.Fatalf("expected one primary read, got %+v", reads)
		}
		return reads[0]
	}
	st := memorypurge.StoreOf(h.store)
	intent, err := memorypurge.Accept(ctx, st, "forget-one-note", assistantwire.PurgeSelector{
		Artifact: &assistantwire.PurgeArtifact{ID: "note", Machine: "example", Scope: "default", Name: "note.md"},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, settled := range []bool{false, true, true} {
		if settled {
			if intent, err = memorypurge.ArtifactDone(ctx, st, intent.Tombstone); err != nil || intent.Phase != assistantwire.PurgeComplete {
				t.Fatalf("forgotten note waited for an engine: %+v %v", intent, err)
			}
		}
		h.retryMemoryPurges(ctx, st)
		if got := read(); got.Err != nil || len(got.Pages) == 0 || got.Pages[0].Entries[0].Text != "assistant-only v2 pool" {
			t.Fatalf("primary failed to recall its scoped data: %+v", got)
		}
		if err := h.RetainMemorySource(ctx, consumer, event, material, reserveTestRetain); err != nil {
			t.Fatalf("primary failed to retain: %v", err)
		}
	}
	ledger, err := memorypurge.Load(ctx, st)
	target, _ := h.memoryService().ArchiveTarget()
	legacy := target
	legacy.Dataset = binding.Contribution
	if err != nil || memorypurge.TargetBlocked(ledger, target) || memorypurge.TargetBlocked(ledger, legacy) {
		t.Fatalf("a local memory file fenced an extension dataset: %v %+v", err, ledger.Intents)
	}
}

type archivePurgeTestStore struct {
	*retainTrustTestStore
	candidates []kbwire.RetainPurgeCandidate
}

func (s *archivePurgeTestStore) KBRetainPurgeCandidates(context.Context, kbwire.EventConsumer, []string) ([]kbwire.RetainPurgeCandidate, error) {
	return s.candidates, nil
}

func TestMemoryPurgeArchiveVerifiesTargetBeforeReopen(t *testing.T) {
	h, store, binding := retainTestManager(t)
	selected := kbwire.RetainPurgeChat{ChatID: "example-one", SourceID: "source-one", SourceEpoch: "epoch-one"}
	other := selected
	other.SourceID, other.SourceEpoch = "unrelated-source", "earlier-epoch"
	h.store = &archivePurgeTestStore{retainTrustTestStore: store, candidates: []kbwire.RetainPurgeCandidate{
		{RetainPurgeChat: selected, StreamID: "archive", Day: "2026-01-01", Revision: 12},
		{RetainPurgeChat: other, StreamID: "archive", Day: "2026-01-02", Revision: 15},
	}}
	h.extensions.memory.ReplaceEngines(retainConfig(binding))
	target, _ := h.memoryService().ArchiveTarget()
	segment, _ := json.Marshal([]string{"archive", string(selected.SourceEpoch), "2026-01-01"})
	coord := ext.MemoryRetainSourceRef{ID: string(selected.SourceID), Segment: fmt.Sprintf("%x", sha256.Sum256(segment)), Revision: 12}
	var operation string
	var purgeCalls, inspectCalls int
	var absent bool
	h.extensions.memory.BindCaller(func(string) memoryhost.Caller {
		return memoryEngineCaller(func(_ context.Context, method string, params, out any) error {
			p := params.(ext.MemoryForgetParams)
			if method != ext.MemoryForgetMethod || p.Source != coord || p.DatasetID != binding.Dataset || p.OwnerID != string(binding.OwnerID) || p.Visibility != kbwire.RetainArchiveVisibility {
				t.Fatal("forget escaped its scope")
			}
			if operation != "" && operation != p.PurgeID {
				t.Fatal("operation changed")
			}
			operation = p.PurgeID
			remaining := 0
			if p.Readback {
				inspectCalls++
				if !absent {
					remaining = 1
				}
			} else {
				purgeCalls++
				if purgeCalls == 1 {
					remaining = 1
				}
			}
			raw, err := json.Marshal(ext.MemoryForgetResult{ID: operation, Remaining: &remaining})
			*out.(*json.RawMessage) = raw
			return err
		})
	})
	ctx := t.Context()
	st := memorypurge.StoreOf(h.store)
	i, err := memorypurge.Accept(ctx, st, "forget-archive", assistantwire.PurgeSelector{Source: "example"}, []assistantwire.PurgeTarget{target})
	if err != nil {
		t.Fatal(err)
	}
	if err := memorypurge.PrepareArchive(ctx, st, i.Tombstone, []kbwire.RetainPurgeChat{selected}); err != nil {
		t.Fatal(err)
	}
	if i, err = memorypurge.ArchiveDone(ctx, st, i.Tombstone, assistantwire.KBForgotten{Chats: 1}); err != nil {
		t.Fatal(err)
	}
	for _, verified := range []bool{false, false, true} {
		absent = verified
		i, err = memorypurge.ResumeEngines(ctx, st, i, h.resolvePurgeEngine)
		l, loadErr := memorypurge.Load(ctx, st)
		if err != nil || loadErr != nil || memorypurge.TargetBlocked(l, target) == verified {
			t.Fatalf("want primary verified=%t, receipts=%+v, purge=%v load=%v", verified, i.Receipts, err, loadErr)
		}
	}
	if purgeCalls != 3 || inspectCalls != 2 {
		t.Fatalf("purge calls=%d, inspections=%d, receipts=%+v", purgeCalls, inspectCalls, i.Receipts)
	}
}

// The engine keeps one purge open while the retain queue passes the deleted chat's remaining events. A partial write
// that the engine tracks without a verified copy is still removed.
func TestMemoryPurgeArchiveSettlesAcrossRevisionsAndPartialWrites(t *testing.T) {
	h, store, binding := retainTestManager(t)
	chat := kbwire.RetainPurgeChat{ChatID: "example-one", SourceID: "source-one", SourceEpoch: "epoch-one"}
	candidate := kbwire.RetainPurgeCandidate{RetainPurgeChat: chat, StreamID: "archive", Day: "2026-01-01", Revision: 8}
	partial := candidate
	partial.Day = "2026-01-02"
	candidates := &archivePurgeTestStore{retainTrustTestStore: store, candidates: []kbwire.RetainPurgeCandidate{candidate, partial}}
	h.store = candidates
	h.extensions.memory.ReplaceEngines(retainConfig(binding))
	target, _ := h.memoryService().ArchiveTarget()
	receipts := map[string]string{}
	attempts := map[string]int{}
	h.extensions.memory.BindCaller(func(string) memoryhost.Caller {
		return memoryEngineCaller(func(_ context.Context, method string, params, out any) error {
			p := params.(ext.MemoryForgetParams)
			if method != ext.MemoryForgetMethod {
				t.Fatal(method)
			}
			if previous := receipts[p.Source.Segment]; previous != "" && previous != p.PurgeID {
				t.Fatal("changed operation across revisions")
			}
			receipts[p.Source.Segment] = p.PurgeID
			remaining := 0
			if !p.Readback {
				attempts[p.PurgeID]++
				if len(receipts) == 2 && attempts[p.PurgeID] == 1 {
					remaining = 1
				}
			}
			raw, err := json.Marshal(ext.MemoryForgetResult{ID: p.PurgeID, Remaining: &remaining})
			*out.(*json.RawMessage) = raw
			return err
		})
	})
	ctx := t.Context()
	st := memorypurge.StoreOf(h.store)
	i, err := memorypurge.Accept(ctx, st, "forget-archive", assistantwire.PurgeSelector{Source: "example"}, []assistantwire.PurgeTarget{target})
	if err != nil {
		t.Fatal(err)
	}
	if err := memorypurge.PrepareArchive(ctx, st, i.Tombstone, []kbwire.RetainPurgeChat{chat}); err != nil {
		t.Fatal(err)
	}
	if i, err = memorypurge.ArchiveDone(ctx, st, i.Tombstone, assistantwire.KBForgotten{Chats: 1}); err != nil {
		t.Fatal(err)
	}
	for _, verified := range []bool{false, true} {
		i, err = memorypurge.ResumeEngines(ctx, st, i, h.resolvePurgeEngine)
		l, loadErr := memorypurge.Load(ctx, st)
		if err != nil || loadErr != nil || memorypurge.TargetBlocked(l, target) == verified {
			t.Fatalf("want verified=%t, receipts=%+v, purge=%v load=%v", verified, i.Receipts, err, loadErr)
		}
		for n := range candidates.candidates {
			candidates.candidates[n].Revision = 15
		}
	}
	if len(receipts) != 2 {
		t.Fatalf("purged %d documents, want 2", len(receipts))
	}
}
