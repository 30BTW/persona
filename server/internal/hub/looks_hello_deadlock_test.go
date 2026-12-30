package hub

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/rpc"
)

type lookHelloTestStore struct {
	*signInTestStore
	mu     sync.Mutex
	byHash map[string]string
}

func newLookHelloTestStore() *lookHelloTestStore {
	return &lookHelloTestStore{
		signInTestStore: newSignInTestStore(),
		byHash:          map[string]string{},
	}
}

func (s *lookHelloTestStore) SaveBusIdentity(ctx context.Context, b db.BusIdentity, tokenHash string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.signInTestStore.SaveBusIdentity(ctx, b, tokenHash); err != nil {
		return err
	}
	s.byHash[tokenHash] = b.ID
	return nil
}

func (s *lookHelloTestStore) BusIdentityByHash(_ context.Context, hash string) (*db.BusIdentity, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id, ok := s.byHash[hash]
	if !ok {
		return nil, nil
	}
	b, ok := s.idents[id]
	if !ok {
		return nil, nil
	}
	return &b, nil
}

// TestManagerHelloWithColdExtensionLookRefDoesNotDeadlock reproduces the startup handshake deadlock:
// a hub restarts with a persisted extension LookRef (cold LookCache) and the chosen look set to that extension look.
// When the assistant manager sends manager.hello, BusHub.request() blocks on waitHello until manager.hello returns.
// managerHello must never synchronously call extensions.hub_call back into the connecting manager, and must still
// resolve Hello.AssistantName quickly and update it when a subsequent extensions.report changes look metadata.
func TestManagerHelloWithColdExtensionLookRefDoesNotDeadlock(t *testing.T) {
	ctx := t.Context()
	h := newTestHub(t)
	st := newLookHelloTestStore()
	h.store = st
	h.bus.idents = st

	tok, err := h.createBusToken(ctx, assistantwire.AssistantID, defaultBuiltinMgrName)
	if err != nil {
		t.Fatal(err)
	}

	// Build a LookRef from the example-looks aurora package (with localized name) and persist it as
	// hub.extensions_report, leaving h.ext.looks cold as after a hub restart / slot switch.
	auroraPkgs := lookReport(t, exampleLooksDir(t), "aurora")
	if len(auroraPkgs) != 1 {
		t.Fatalf("expected 1 aurora look package, got %d", len(auroraPkgs))
	}
	lp := auroraPkgs[0]
	digest := extension.LookPackageDigest(lp.Files)
	ref := extwire.LookRef{
		Extension:     lp.Extension,
		ExtensionName: lp.ExtensionName,
		Version:       lp.Version,
		Item:          lp.Item,
		Digest:        digest,
	}
	bundle := extwire.LookBundle{
		Extension:     lp.Extension,
		ExtensionName: lp.ExtensionName,
		Version:       lp.Version,
		Item:          lp.Item,
		Digest:        digest,
		Files:         lp.Files,
	}
	if err := st.PutSetting(ctx, extReportKey, extwire.Report{LookRefs: []extwire.LookRef{ref}}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutSetting(ctx, lookKey, lookChoice{ID: "aurora", UpdatedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	h.loadExtReport(ctx)

	srv := serveTestBusHub(t, h)

	// Simulate BusHub's exact request gating: any request arriving before OnHello completes blocks on helloed,
	// matching assistant.BusHub.waitHello (which previously caused a deterministic 10s self-deadlock).
	helloed := make(chan struct{})
	var helloOnce sync.Once
	var hubCallsDuringHello atomic.Int32
	var totalBundleCalls atomic.Int32
	hellos := make(chan busHelloReply, 4)
	updates := make(chan assistantwire.Hello, 8)

	client := &bus.Client{
		Hub:         srv.URL,
		Token:       tok,
		HelloMethod: assistantwire.MethodHello,
		HelloParams: func() any {
			return map[string]any{
				"id":           assistantwire.AssistantID,
				"host":         "devbox",
				"os":           "linux",
				"arch":         "amd64",
				"deploy":       "service",
				"version":      "test",
				"capabilities": []string{assistantwire.CapabilityConfigOwn},
			}
		},
		OnHello: func(res json.RawMessage) error {
			var reply busHelloReply
			if err := json.Unmarshal(res, &reply); err != nil {
				return err
			}
			helloOnce.Do(func() { close(helloed) })
			hellos <- reply
			return nil
		},
		OnRequest: func(reqCtx context.Context, method string, params json.RawMessage) (any, error) {
			if method == extwire.MethodHubCall {
				select {
				case <-helloed:
				default:
					hubCallsDuringHello.Add(1)
					// Mirror BusHub.waitHello: block until OnHello finishes or reqCtx expires.
					select {
					case <-helloed:
					case <-reqCtx.Done():
						return nil, reqCtx.Err()
					}
				}
				var hc extwire.HubCall
				if err := json.Unmarshal(params, &hc); err != nil {
					return nil, err
				}
				if hc.Method == extwire.HubLookBundle {
					totalBundleCalls.Add(1)
					return bundle, nil
				}
			}
			if method == assistantwire.MethodTools {
				select {
				case <-helloed:
				case <-reqCtx.Done():
					return nil, reqCtx.Err()
				}
				return assistantwire.ToolsResult{}, nil
			}
			return nil, &rpc.Error{Code: bus.CodeUnknownMethod, Message: method}
		},
		OnEvent: func(event string, params json.RawMessage) {
			if event == assistantwire.EventUpdated {
				var u assistantwire.Hello
				if json.Unmarshal(params, &u) == nil {
					updates <- u
				}
			}
		},
		Backoff:    20 * time.Millisecond,
		MaxBackoff: 100 * time.Millisecond,
	}

	runCtx, cancel := context.WithCancel(ctx)
	runDone := make(chan struct{})
	start := time.Now()
	go func() {
		_ = client.Run(runCtx)
		close(runDone)
	}()
	t.Cleanup(func() {
		cancel()
		<-runDone
	})

	var reply busHelloReply
	select {
	case reply = <-hellos:
	case <-time.After(2 * time.Second):
		t.Fatalf("manager.hello deadlocked or took too long (hubCallsDuringHello=%d)", hubCallsDuringHello.Load())
	}
	elapsed := time.Since(start)
	if elapsed > 1*time.Second {
		t.Fatalf("manager.hello took %v, want fast handshake without waitHello stall", elapsed)
	}
	if got := hubCallsDuringHello.Load(); got != 0 {
		t.Fatalf("received %d extensions.hub_call requests before manager.hello completed, want 0", got)
	}

	// Hello.AssistantName resolves immediately from LookRef metadata without fetching the bundle.
	var item extension.LookItem
	if err := json.Unmarshal(lp.Item, &item); err != nil {
		t.Fatal(err)
	}
	wantInitial := localizedLookName(item.Name, item.Names, h.userLang())
	if reply.Hello.AssistantName != wantInitial {
		t.Fatalf("hello AssistantName = %q, want %q", reply.Hello.AssistantName, wantInitial)
	}
	if got := totalBundleCalls.Load(); got != 0 {
		t.Fatalf("manager.hello fetched %d look bundles over bus, want 0", got)
	}

	// A subsequent extensions.report updating the look's localized name pushes manager.updated with the new name.
	renamedItem := item
	renamedItem.Name = "极光新版"
	renamedItem.Names = map[string]string{"en": "Aurora Next", "ja": "オーロラ新"}
	rawRenamed, err := json.Marshal(renamedItem)
	if err != nil {
		t.Fatal(err)
	}
	updatedRef := ref
	updatedRef.Item = rawRenamed
	if err := client.Notify(extwire.EventReport, extwire.Report{LookRefs: []extwire.LookRef{updatedRef}}); err != nil {
		t.Fatalf("send extensions.report: %v", err)
	}
	wantUpdated := localizedLookName(renamedItem.Name, renamedItem.Names, h.userLang())
	deadline := time.After(3 * time.Second)
	for {
		select {
		case u := <-updates:
			if u.AssistantName == wantUpdated {
				goto updatedOK
			}
		case <-deadline:
			t.Fatalf("did not receive manager.updated with AssistantName=%q after extensions.report", wantUpdated)
		}
	}
updatedOK:

	// And once handshake is complete, on-demand sign-in branding / look bundle fetch works normally.
	res := h.resolveSignInIdentity(ctx, i18n.En, "")
	if res.identity.LookID != "aurora" || res.identity.AssistantName != "Aurora Next" {
		t.Fatalf("post-hello resolveSignInIdentity = %+v", res.identity)
	}
	if got := totalBundleCalls.Load(); got != 1 {
		t.Fatalf("post-hello bundle fetches = %d, want 1", got)
	}
}

// TestFetchExtensionLookBundleSkipsConnectingManager verifies that even a concurrent caller invoking
// resolveSignInIdentity while manager.hello is mid-flight on the connecting manager does not synchronously stall on
// extensions.hub_call against that manager.
func TestFetchExtensionLookBundleSkipsConnectingManager(t *testing.T) {
	ctx := t.Context()
	h := newTestHub(t)
	st := newSignInTestStore()
	h.store = st
	h.bus.idents = st

	auroraPkgs := lookReport(t, exampleLooksDir(t), "aurora")
	lp := auroraPkgs[0]
	ref := extwire.LookRef{
		Extension:     lp.Extension,
		ExtensionName: lp.ExtensionName,
		Version:       lp.Version,
		Item:          lp.Item,
		Digest:        extension.LookPackageDigest(lp.Files),
	}
	h.keepExtReport(assistantwire.AssistantID, &extwire.Report{LookRefs: []extwire.LookRef{ref}})
	if err := st.PutSetting(ctx, lookKey, lookChoice{ID: "aurora", UpdatedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}

	// Simulate a manager accepted into bus.current whose managerHello reply is still pending.
	c := &busConn{
		ident:   db.BusIdentity{ID: assistantwire.AssistantID, Role: bus.RoleManager, Name: defaultBuiltinMgrName},
		helloed: make(chan struct{}),
	}
	c.helloReplyPending.Store(1)
	h.bus.mu.Lock()
	putEntry(&h.bus.current, assistantwire.AssistantID, c)
	h.bus.mu.Unlock()

	start := time.Now()
	_, err := h.fetchExtensionLookBundle(assistantwire.AssistantID, ref, "aurora")
	if err == nil || !strings.Contains(err.Error(), errLookManagerHandshakePending.Error()) {
		t.Fatalf("fetchExtensionLookBundle during pending hello = %v, want %v", err, errLookManagerHandshakePending)
	}
	if time.Since(start) > 200*time.Millisecond {
		t.Fatalf("fetchExtensionLookBundle stalled for %v during pending hello", time.Since(start))
	}
	// resolveSignInIdentity returns promptly with default branding instead of deadlocking.
	res := h.resolveSignInIdentity(ctx, i18n.En, "")
	if res.identity.LookID != extension.DefaultLook {
		t.Fatalf("resolveSignInIdentity during pending hello = %+v, want default fallback", res.identity)
	}
}
