package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/domainkit/instant"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kb/historyconsent/historyconsentadapt"
	"github.com/nwverse/persona/server/internal/knowledgeuihost"
	"github.com/nwverse/persona/server/internal/rpc"
)

// kbProviderUIFake is a non-nil module seam that answers no methods: the K2 markers handler only needs the module
// present (its fresh checkpoint recheck is core-owned).
type kbProviderUIFake struct{ knowledgeuihost.Layer }

// kbCheckpointHarness wires an assistant service, the sent-ledger store and a bound provider to a real plan on disk.
type kbCheckpointHarness struct {
	t      *testing.T
	s      *Service
	f      *fakeHub
	ledger *kbSentLedgerStore
	data   string
	e      *kb.Engine
	b      assistantwire.KBImportProvider
	caller assistantwire.KBProviderRequest
}

// requireKBProviderRPCError fails the test unless a call answered no result and the RPC error code: message.
func requireKBProviderRPCError(t *testing.T, result any, err error, code, message string) {
	t.Helper()
	var re *rpc.Error
	if result != nil || !errors.As(err, &re) || re.Code != code || re.Message != message {
		t.Fatalf("got (%+v, %v), want nil result and %s: %s", result, err, code, message)
	}
}

func newKBCheckpointHarness(t *testing.T) *kbCheckpointHarness {
	t.Helper()
	f := newFakeHub()
	ledger := &kbSentLedgerStore{kbStore: newKBStore()}
	data := t.TempDir()
	s := kbServiceOn(t, f, ledger, data, nil)
	b := assistantwire.KBImportProvider{
		Extension: "knowledge-provider", StorageID: "old-install",
		InstalledAt: time.Date(2026, 11, 1, 12, 1, 2, 123000, time.UTC),
		Connector:   "example", SourceID: "thread", FiledAs: "example",
	}
	f.mu.Lock()
	f.hello.KB = &KBSettings{ImportProvider: &b, History: &assistantwire.KBHistory{
		Enabled: true, Sources: []assistantwire.KBHistorySource{{Name: b.Connector.String()}},
	}}
	f.mu.Unlock()
	e := kbEng(t, s)
	caller := assistantwire.KBProviderRequest{
		Extension: b.Extension, StorageID: b.StorageID, InstalledAt: b.InstalledAt.Format(time.RFC3339Nano),
	}
	return &kbCheckpointHarness{t: t, s: s, f: f, ledger: ledger, data: data, e: e, b: b, caller: caller}
}

// writeApprovedPlan writes an approved plan listing the bound chat with the selection's current reads.
func (h *kbCheckpointHarness) writeApprovedPlan(chats []connectorwire.HistoryChat, at time.Time) {
	h.t.Helper()
	rec := historyconsentadapt.Record{Source: h.b.Connector.String()}
	rec, err := historyconsentadapt.Apply(rec, historyconsentadapt.RegenerateCommand(chats, instant.At(at)))
	if err != nil {
		h.t.Fatal(err)
	}
	sel, ret := knowledge.ConsentSelection(h.e)
	reads := knowledge.ConsentCurrentReads(rec, sel, ret, h.b.Connector.String())
	rec, err = historyconsentadapt.Apply(rec, historyconsentadapt.ApproveCommand(reads, instant.At(at)))
	if err != nil {
		h.t.Fatal(err)
	}
	if err := historyconsentadapt.SaveRecord(h.data, rec); err != nil {
		h.t.Fatal(err)
	}
}

func (h *kbCheckpointHarness) rpc(method string, params string) (any, error) {
	h.t.Helper()
	who := h.caller
	if err := json.Unmarshal([]byte(params), &who.Params); err != nil {
		h.t.Fatal(err)
	}
	raw, err := json.Marshal(who)
	if err != nil {
		h.t.Fatal(err)
	}
	out, handled, err := h.s.knowledge.RPCRequest(context.Background(), method, raw)
	if !handled {
		h.t.Fatalf("unhandled %s", method)
	}
	return out, err
}

// K2: kb.import_checkpoint is answered by the core consent slice with the knowledge-history module absent (s.ui nil,
// as persona_core_only / persona_without_knowledge_history and a switched-off module have it), for an import the host
// still holds on disk. The markers call still requires the built-in module seam and reuses the core checkpoint.
func TestKBProviderCheckpointCoreOwnedWithoutModule(t *testing.T) {
	h := newKBCheckpointHarness(t)
	// The sent ledger day gives the markers path its archived lines and ledger row (chat example-thread).
	day := sentLedgerDay(t, h.s, h.ledger)
	h.writeApprovedPlan([]connectorwire.HistoryChat{{ID: "thread", Name: "Example", Kind: "dm"}}, time.Now().UTC())

	// Module absent: the checkpoint RPC still succeeds from the host-held plan.
	h.s.ui = nil
	out, err := h.rpc(assistantwire.MethodKBProviderCheckpoint, `{}`)
	if err != nil {
		t.Fatalf("checkpoint without module: %v", err)
	}
	cp, ok := out.(wire.KBImportCheckpointResult)
	if !ok || cp.State != "pending" || len(cp.Approval) != 64 {
		t.Fatalf("checkpoint %+v ok=%v", out, ok)
	}

	// Binding mismatches and disabled settings still deny before the projection.
	for _, tc := range []struct {
		name string
		edit func(*assistantwire.KBProviderRequest)
	}{
		{"another extension", func(r *assistantwire.KBProviderRequest) { r.Extension = "unselected" }},
		{"different storage", func(r *assistantwire.KBProviderRequest) { r.StorageID = "other" }},
		{"new installation", func(r *assistantwire.KBProviderRequest) {
			r.InstalledAt = h.b.InstalledAt.Add(time.Microsecond).Format(time.RFC3339Nano)
		}},
		{"invalid installation time", func(r *assistantwire.KBProviderRequest) { r.InstalledAt = "unknown" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			other := h.caller
			tc.edit(&other)
			raw, _ := json.Marshal(other)
			result, handled, err := h.s.knowledge.RPCRequest(context.Background(), assistantwire.MethodKBProviderCheckpoint, raw)
			if !handled {
				t.Fatal("unhandled")
			}
			requireKBProviderRPCError(t, result, err, "permission_denied", "knowledge import selection unavailable")
		})
	}
	for _, cfg := range []*KBSettings{
		{Off: true, ImportProvider: &h.b, History: h.f.hello.KB.History},
		{ImportProvider: &h.b},
		{History: h.f.hello.KB.History},
	} {
		h.f.mu.Lock()
		h.f.hello.KB = cfg
		h.f.mu.Unlock()
		_, err := h.rpc(assistantwire.MethodKBProviderCheckpoint, `{}`)
		requireKBProviderRPCError(t, nil, err, "permission_denied", "knowledge import selection unavailable")
	}
	h.f.mu.Lock()
	h.f.hello.KB = &KBSettings{ImportProvider: &h.b, History: h.f.hello.KB.History}
	h.f.mu.Unlock()

	// Markers: the module seam is present (a non-nil fake; no methods are called), the approval matches and the day
	// has the ledger-marked line.
	h.s.ui = kbProviderUIFake{}
	params := fmt.Sprintf(`{"day":%q,"approval":%q,"after":0}`, day.Day, cp.Approval)
	out, err = h.rpc(assistantwire.MethodKBProviderSentMarkers, params)
	if err != nil {
		t.Fatalf("sent markers: %v", err)
	}
	page, ok := out.(wire.KBSentMarkersResult)
	if !ok || len(page.Markers) == 0 || page.Markers[0].SentBy != "assistant" {
		t.Fatalf("markers %+v ok=%v", out, ok)
	}
}

// The projection withholds the checkpoint while STOP is present and for an ambiguous archive identity.
func TestHistoryCheckpointProjectionGates(t *testing.T) {
	h := newKBCheckpointHarness(t)
	h.writeApprovedPlan([]connectorwire.HistoryChat{{ID: "thread", Name: "Example", Kind: "dm"}}, time.Now().UTC())
	cfg := h.f.hello.KB.History
	now := time.Now()
	if cp, ok := knowledge.LookupHistoryCheckpoint(h.e, cfg, h.b, "", now); !ok || cp.State != "pending" || len(cp.Approval) != 64 {
		t.Fatalf("pending projection %+v ok=%v", cp, ok)
	}
	if err := historyconsentadapt.WriteStop(h.data, assistantwire.KBHistoryStop{Code: "asked", By: "tool"}); err != nil {
		t.Fatal(err)
	}
	if _, ok := knowledge.LookupHistoryCheckpoint(h.e, cfg, h.b, "", now); ok {
		t.Fatal("STOP must withdraw the projection")
	}
	if err := historyconsentadapt.RemoveStop(h.data); err != nil {
		t.Fatal(err)
	}
	if _, ok := knowledge.LookupHistoryCheckpoint(h.e, cfg, h.b, "1900-01-01", now); ok {
		t.Fatal("a day outside retention must withhold the projection")
	}
	// A conflicting canonical archive identity withholds it.
	chatID := kb.ChatID(h.b.FiledAs, string(h.b.SourceID))
	if err := h.e.Store.PutChat(&kb.Chat{ID: chatID, Source: h.b.FiledAs, SourceID: "other-thread", Kind: "dm"}); err != nil {
		t.Fatal(err)
	}
	if _, ok := knowledge.LookupHistoryCheckpoint(h.e, cfg, h.b, "", now); ok {
		t.Fatal("ambiguous archive identity must withhold the projection")
	}
}
