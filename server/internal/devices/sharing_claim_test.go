package devices

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/transcript"
	"github.com/nwverse/persona/server/internal/wireids"
)

type fakeDelegationHub struct {
	mu      sync.Mutex
	calls   int
	lastReq devicewire.ShareVerifyDelegationParams
	reply   devicewire.ShareVerifyDelegationResult
	err     error
}

func (f *fakeDelegationHub) Notify(string, any) error { return nil }
func (f *fakeDelegationHub) Call(_ context.Context, method string, params, out any) error {
	if method != devicewire.MethodShareVerifyDelegation {
		return nil
	}
	f.mu.Lock()
	f.calls++
	raw, _ := json.Marshal(params)
	_ = json.Unmarshal(raw, &f.lastReq)
	reply, err := f.reply, f.err
	f.mu.Unlock()
	if err != nil {
		return err
	}
	if out != nil {
		b, _ := json.Marshal(reply)
		return json.Unmarshal(b, out)
	}
	return nil
}

func openClaimTestDB(t *testing.T) *db.DB {
	t.Helper()
	dsn := os.Getenv(dbtest.Env)
	if dsn == "" {
		t.Skip("test database is required")
	}
	store, err := db.Open(context.Background(), dsn, db.AllSets)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	return store
}

func TestPrepareShareCallCandidateModeLegacyCompatAndForgery(t *testing.T) {
	ctx := context.Background()
	store := openClaimTestDB(t)

	issuer := "issuer-" + rand.Text()
	machineNew := "m-new-" + rand.Text()
	machineOld := "m-old-" + rand.Text()
	gen := "gen-" + rand.Text()
	subjectA := "10000000-0000-4000-8000-000000000101"
	authNew := devicewire.ShareAuthority{Issuer: issuer, Machine: machineNew, Generation: gen}
	authOld := devicewire.ShareAuthority{Issuer: issuer, Machine: machineOld, Generation: gen}
	callerA := devicewire.Caller{
		Kind:            devicewire.CallerKindDevice,
		Issuer:          issuer,
		CredentialID:    "cred-a",
		OwnerSubject:    subjectA,
		BindingRevision: 1,
		AdmissionID:     "adm-a",
	}

	d := New(Options{Store: store})
	d.cfg = devicewire.Config{
		ShareAuthorities: map[string]devicewire.ShareAuthority{
			machineNew: authNew,
			machineOld: authOld,
		},
	}
	// Connect mock peers so NodeAnnounced works accurately.
	mNewConn, nNewConn := net.Pipe()
	mOldConn, nOldConn := net.Pipe()
	t.Cleanup(func() {
		_ = mNewConn.Close()
		_ = nNewConn.Close()
		_ = mOldConn.Close()
		_ = nOldConn.Close()
	})
	mNew := &Machine{
		d:      d,
		cfg:    MachineConfig{ID: machineNew},
		peer:   rpc.New("mgr-new", mNewConn),
		online: true,
		info:   proto.NodeInfo{Protocol: 1, Capabilities: []string{devicewire.CreationCapability, nodeproto.TodoCreationID}},
	}
	mOld := &Machine{
		d:      d,
		cfg:    MachineConfig{ID: machineOld},
		peer:   rpc.New("mgr-old", mOldConn),
		online: true,
		info:   proto.NodeInfo{Protocol: 1, Capabilities: []string{devicewire.CreationCapability}},
	}
	d.byID[machineNew] = mNew
	d.byID[machineOld] = mOld

	// 1. Candidate mode on new node: writes session_share_claim_intents (NOT session_share_ownership),
	// preserves valid todo_creation_id, strips forged reserved fields, writes ZERO share_submission_receipts.
	rawParams := json.RawMessage(`{"cwd":"/work","prompt":"assistant synthesized prompt","todo_creation_id":"todo_123","creation_id":"forged","incarnation":"forged","share_mode":"direct","share_delegation":{"token":"fake"},"owner_subject":"10000000-0000-4000-8000-000000000999"}`)
	prepared, receipt, res, err := d.prepareShareCall(ctx, devicewire.NodeCall{
		MachineID:           machineNew,
		Method:              "session.start",
		Caller:              &callerA,
		Authority:           &authNew,
		ShareMode:           devicewire.ShareCreationCandidate,
		AllowTodoCreationID: true,
		// Even if someone erroneously attached a Submission in candidate mode, delegated prompt MUST NOT enter share_submission_receipts!
		Submission: &devicewire.Submission{ID: "sub-must-not-write", Kind: devicewire.SubmissionKindHumanInput, OriginalText: "assistant prompt"},
	}, rawParams)
	if err != nil {
		t.Fatalf("prepareShareCall candidate: %v", err)
	}
	if res != "candidate_intent_created" {
		t.Fatalf("prepare result = %q, want candidate_intent_created", res)
	}
	if receipt != "" {
		t.Fatalf("candidate mode must never write share_submission_receipts, got receipt=%q", receipt)
	}
	var got map[string]any
	if err := json.Unmarshal(prepared, &got); err != nil {
		t.Fatal(err)
	}
	if got["todo_creation_id"] != "todo_123" {
		t.Fatalf("todo_creation_id = %v, want todo_123", got["todo_creation_id"])
	}
	if got["creation_id"] == "" || got["creation_id"] == "forged" || got["incarnation"] == "" || got["incarnation"] == "forged" {
		t.Fatalf("expected opaque intent creation_id/incarnation, got %+v", got)
	}
	for _, stripped := range []string{"share_mode", "share_delegation", "owner_subject"} {
		if _, exists := got[stripped]; exists {
			t.Fatalf("forged field %q was not stripped: %+v", stripped, got)
		}
	}
	// Simulate node state.put -> DB trigger should create candidate only, zero ownership, zero submission receipts.
	sidNew := "sess-new-" + rand.Text()
	if err := store.PutNodeSession(ctx, machineNew, sidNew, db.NodeSession{
		Launcher: "claude", Cwd: "/work", StartedAt: time.Now().UTC(),
		CreationID: got["creation_id"].(string), Incarnation: got["incarnation"].(string), TodoCreationID: "todo_123",
	}); err != nil {
		t.Fatalf("PutNodeSession: %v", err)
	}
	if owner, _ := store.SessionShareOwner(ctx, machineNew, sidNew); owner != nil {
		t.Fatalf("candidate start must not create direct ownership: %+v", owner)
	}
	if cand, _ := store.SessionShareClaimCandidate(ctx, machineNew, sidNew); cand == nil || cand.CandidateSubject != subjectA {
		t.Fatalf("expected candidate for subject A, got %+v", cand)
	}
	if subs, _ := store.ShareSubmissions(ctx, machineNew, sidNew, got["incarnation"].(string)); len(subs) != 0 {
		t.Fatalf("expected 0 share_submission_receipts for delegated start, got %d", len(subs))
	}

	// 2. External client (AllowTodoCreationID=false) forging todo_creation_id -> stripped!
	preparedClient, _, _, err := d.prepareShareCall(ctx, devicewire.NodeCall{
		MachineID: machineNew,
		Method:    "session.start",
		Caller:    &callerA,
		Authority: &authNew,
	}, json.RawMessage(`{"cwd":"/work","todo_creation_id":"todo_forged","TODO_CREATION_ID":"todo_case"}`))
	if err == nil {
		// Case-folded duplicate must fail decodeUniqueFoldedObject.
		t.Fatalf("expected duplicate case-folded todo_creation_id to fail, got %s", preparedClient)
	}
	preparedClient, _, _, err = d.prepareShareCall(ctx, devicewire.NodeCall{
		MachineID: machineNew,
		Method:    "session.start",
		Caller:    &callerA,
		Authority: &authNew,
	}, json.RawMessage(`{"cwd":"/work","todo_creation_id":"todo_forged"}`))
	if err != nil {
		t.Fatalf("prepareShareCall client single todo_creation_id: %v", err)
	}
	var gotClient map[string]any
	_ = json.Unmarshal(preparedClient, &gotClient)
	if _, exists := gotClient["todo_creation_id"]; exists {
		t.Fatalf("external client forged todo_creation_id was not stripped: %+v", gotClient)
	}

	// 3. Path B old-node LegacyTodoStart: preserves todo_ creation_id + start_ incarnation for system caller,
	// strips non-todo creation_id and all other reserved fields, creates no intent/candidate.
	sysCaller := devicewire.Caller{Kind: devicewire.CallerKindSystem}
	preparedOld, _, _, err := d.prepareShareCall(ctx, devicewire.NodeCall{
		MachineID:       machineOld,
		Method:          "session.start",
		Caller:          &sysCaller,
		LegacyTodoStart: true,
	}, json.RawMessage(`{"cwd":"/work","creation_id":"todo_legacy42","incarnation":"start_1234abcd","owner_subject":"forged","share_mode":"direct"}`))
	if err != nil {
		t.Fatalf("prepareShareCall old-node legacy: %v", err)
	}
	var gotOld map[string]any
	_ = json.Unmarshal(preparedOld, &gotOld)
	if gotOld["creation_id"] != "todo_legacy42" || gotOld["incarnation"] != "start_1234abcd" {
		t.Fatalf("old-node legacy todo correlation lost on Path B: %+v", gotOld)
	}
	if _, exists := gotOld["owner_subject"]; exists {
		t.Fatalf("old-node legacy failed to strip owner_subject: %+v", gotOld)
	}
	// Non-todo creation_id on LegacyTodoStart must STILL be stripped!
	preparedOldBad, _, _, err := d.prepareShareCall(ctx, devicewire.NodeCall{
		MachineID:       machineOld,
		Method:          "session.start",
		Caller:          &sysCaller,
		LegacyTodoStart: true,
	}, json.RawMessage(`{"cwd":"/work","creation_id":"not-a-todo","incarnation":"not-a-start"}`))
	if err != nil {
		t.Fatalf("prepareShareCall old-node bad prefix: %v", err)
	}
	var gotOldBad map[string]any
	_ = json.Unmarshal(preparedOldBad, &gotOldBad)
	if _, exists := gotOldBad["creation_id"]; exists {
		t.Fatalf("non-todo creation_id was not stripped on LegacyTodoStart: %+v", gotOldBad)
	}

	// 4. Resume on new node with candidate mode: skips intent creation!
	preparedResume, _, resResume, err := d.prepareShareCall(ctx, devicewire.NodeCall{
		MachineID:           machineNew,
		Method:              "session.start",
		Caller:              &callerA,
		Authority:           &authNew,
		ShareMode:           devicewire.ShareCreationCandidate,
		AllowTodoCreationID: true,
	}, json.RawMessage(`{"cwd":"/work","resume_session_id":"old-sess","todo_creation_id":"todo_123"}`))
	if err != nil {
		t.Fatalf("prepareShareCall resume: %v", err)
	}
	if resResume != "resume_skipped" {
		t.Fatalf("resume result = %q, want resume_skipped", resResume)
	}
	var gotResume map[string]any
	_ = json.Unmarshal(preparedResume, &gotResume)
	if _, exists := gotResume["creation_id"]; exists {
		t.Fatalf("resume must not get creation_id: %+v", gotResume)
	}
}

func TestCallNodePathAOldVsNewNodeDelegation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	store := openClaimTestDB(t)

	issuer := "issuer-" + rand.Text()
	machineNew := "m-pa-new-" + rand.Text()
	machineOld := "m-pa-old-" + rand.Text()
	gen := "gen-" + rand.Text()
	subjectA := "10000000-0000-4000-8000-000000000201"
	authNew := devicewire.ShareAuthority{Issuer: issuer, Machine: machineNew, Generation: gen}
	callerA := devicewire.Caller{
		Kind: devicewire.CallerKindDevice, Issuer: issuer, CredentialID: "cred-a",
		OwnerSubject: subjectA, BindingRevision: 1, AdmissionID: "adm-a",
	}

	hub := &fakeDelegationHub{
		reply: devicewire.ShareVerifyDelegationResult{
			Verified:  true,
			Caller:    callerA,
			Authority: authNew,
			Mode:      devicewire.ShareCreationCandidate,
		},
	}
	d := New(Options{Store: store, Hub: hub})
	d.cfg = devicewire.Config{
		ShareAuthorities: map[string]devicewire.ShareAuthority{
			machineNew: authNew,
			machineOld: {Issuer: issuer, Machine: machineOld, Generation: gen},
		},
	}

	var mu sync.Mutex
	seenParams := map[string]map[string]any{}
	attachNode := func(id string, caps []string) {
		mgrConn, nodeConn := net.Pipe()
		mgrPeer := rpc.New("mgr-"+id, mgrConn)
		nodePeer := rpc.New("node-"+id, nodeConn)
		nodePeer.OnRequest = func(_ context.Context, method string, params json.RawMessage) (any, error) {
			var p map[string]any
			_ = json.Unmarshal(params, &p)
			mu.Lock()
			seenParams[id] = p
			mu.Unlock()
			out := map[string]any{"session": proto.Session{SessionID: "sess-" + id}}
			if cid, ok := p["creation_id"].(string); ok && cid != "" {
				out["creation_id"] = cid
			}
			if inc, ok := p["incarnation"].(string); ok && inc != "" {
				out["incarnation"] = inc
			}
			return out, nil
		}
		go mgrPeer.Serve(ctx, mgrConn)
		go nodePeer.Serve(ctx, nodeConn)
		t.Cleanup(func() {
			mgrPeer.Close(nil)
			nodePeer.Close(nil)
			_ = mgrConn.Close()
			_ = nodeConn.Close()
		})
		d.byID[id] = &Machine{
			d:      d,
			cfg:    MachineConfig{ID: id},
			peer:   mgrPeer,
			online: true,
			info:   proto.NodeInfo{Protocol: 1, Capabilities: caps},
		}
	}
	attachNode(machineNew, []string{nodeproto.Sessions, devicewire.CreationCapability, nodeproto.TodoCreationID})
	attachNode(machineOld, []string{nodeproto.Sessions, devicewire.CreationCapability})

	delReq := devicewire.ShareDelegationRequest{
		Kind:                devicewire.ShareDelegationTurnCandidate,
		Token:               "turn-token-1",
		ConversationMachine: wireids.MachineID(machineNew),
		ConversationSession: wireids.SessionID("conv-1"),
		ClientMsgID:         wireids.ClientMsgID("msg-1"),
	}

	// 1. Old node via Path A: skips Hub verification and prepareShareCall, preserves legacy creation_id=todo_old1!
	if _, err := d.CallNode(devicewire.WithShareDelegation(ctx, delReq), machineOld, "session.start", json.RawMessage(`{"cwd":"/w","creation_id":"todo_old1","incarnation":"start_old1"}`)); err != nil {
		t.Fatalf("CallNode old: %v", err)
	}
	if hub.calls != 0 {
		t.Fatalf("old node must not call sharing.verify_delegation, got %d calls", hub.calls)
	}
	mu.Lock()
	oldP := seenParams[machineOld]
	mu.Unlock()
	if oldP["creation_id"] != "todo_old1" || oldP["incarnation"] != "start_old1" {
		t.Fatalf("old node lost legacy todo creation_id/incarnation: %+v", oldP)
	}

	// 2. New node via Path A: verifies with Center Hub, strips forged fields, injects candidate creation_id/incarnation, keeps todo_creation_id!
	if _, err := d.CallNode(devicewire.WithShareDelegation(ctx, delReq), machineNew, "session.start", json.RawMessage(`{"cwd":"/w","prompt":"synthesized","todo_creation_id":"todo_new1","creation_id":"forged"}`)); err != nil {
		t.Fatalf("CallNode new: %v", err)
	}
	if hub.calls != 1 {
		t.Fatalf("new node expected 1 sharing.verify_delegation call, got %d", hub.calls)
	}
	mu.Lock()
	newP := seenParams[machineNew]
	mu.Unlock()
	if newP["todo_creation_id"] != "todo_new1" {
		t.Fatalf("new node lost todo_creation_id: %+v", newP)
	}
	cid, _ := newP["creation_id"].(string)
	inc, _ := newP["incarnation"].(string)
	if cid == "" || cid == "forged" || cid == "todo_new1" || inc == "" {
		t.Fatalf("new node expected opaque sharing creation_id/incarnation, got %+v", newP)
	}
	// Persist node receipt and confirm candidate exists (not direct ownership, zero submission receipts).
	if err := store.PutNodeSession(ctx, machineNew, "sess-"+machineNew, db.NodeSession{
		Launcher: "claude", Cwd: "/w", StartedAt: time.Now().UTC(),
		CreationID: cid, Incarnation: inc, TodoCreationID: "todo_new1",
	}); err != nil {
		t.Fatal(err)
	}
	if o, _ := store.SessionShareOwner(ctx, machineNew, "sess-"+machineNew); o != nil {
		t.Fatalf("Path A candidate created direct ownership: %+v", o)
	}
	if c, _ := store.SessionShareClaimCandidate(ctx, machineNew, "sess-"+machineNew); c == nil || c.CandidateSubject != subjectA {
		t.Fatalf("Path A candidate missing: %+v", c)
	}
	if subs, _ := store.ShareSubmissions(ctx, machineNew, "sess-"+machineNew, inc); len(subs) != 0 {
		t.Fatalf("Path A delegated prompt polluted share_submission_receipts: %+v", subs)
	}

	// 3. Step 2 plan_start via Path A on new node: Center Hub returns ShareCreationDirect -> BeginSessionCreation ->
	//    direct session_share_ownership, zero candidates, zero share_submission_receipts!
	hub.reply.Mode = devicewire.ShareCreationDirect
	planDel := devicewire.ShareDelegationRequest{
		Kind:      devicewire.ShareDelegationPlanStart,
		Token:     "plan-grant-token-1",
		PlanID:    "plan-direct-1",
		TaskIndex: 0,
		TodoID:    "todo_direct1",
	}
	if _, err := d.CallNode(devicewire.WithShareDelegation(ctx, planDel), machineNew, "session.start", json.RawMessage(`{"cwd":"/w","prompt":"plan prompt","todo_creation_id":"todo_direct1"}`)); err != nil {
		t.Fatalf("CallNode direct plan_start: %v", err)
	}
	mu.Lock()
	directP := seenParams[machineNew]
	mu.Unlock()
	cidDirect, _ := directP["creation_id"].(string)
	incDirect, _ := directP["incarnation"].(string)
	if cidDirect == "" || incDirect == "" || directP["todo_creation_id"] != "todo_direct1" {
		t.Fatalf("Path A direct plan_start params = %+v", directP)
	}
	directSID := "sess-direct-" + machineNew
	if err := store.PutNodeSession(ctx, machineNew, directSID, db.NodeSession{
		Launcher: "claude", Cwd: "/w", StartedAt: time.Now().UTC(),
		CreationID: cidDirect, Incarnation: incDirect, TodoCreationID: "todo_direct1",
	}); err != nil {
		t.Fatal(err)
	}
	if o, _ := store.SessionShareOwner(ctx, machineNew, directSID); o == nil || o.Subject != subjectA || o.Incarnation != incDirect {
		t.Fatalf("Path A plan_start expected direct session_share_ownership for %s, got %+v", subjectA, o)
	}
	if c, _ := store.SessionShareClaimCandidate(ctx, machineNew, directSID); c != nil {
		t.Fatalf("Path A direct plan_start must NOT write candidate, got %+v", c)
	}
	if subs, _ := store.ShareSubmissions(ctx, machineNew, directSID, incDirect); len(subs) != 0 {
		t.Fatalf("Path A direct plan_start polluted share_submission_receipts: %+v", subs)
	}
}

func TestOwnershipClaimHTTPFlowAndProtections(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	store := openClaimTestDB(t)

	issuer := "issuer-" + rand.Text()
	machine := "m-claim-" + rand.Text()
	sid := "sess-claim-" + rand.Text()
	gen := "gen-" + rand.Text()
	subjectA := "10000000-0000-4000-8000-000000000301"
	subjectB := "10000000-0000-4000-8000-000000000302"
	auth := devicewire.ShareAuthority{Issuer: issuer, Machine: machine, Generation: gen}
	callerA := devicewire.Caller{Kind: devicewire.CallerKindDevice, Issuer: issuer, CredentialID: "cred-a1", OwnerSubject: subjectA, BindingRevision: 1, AdmissionID: "adm-a1"}
	callerA2 := devicewire.Caller{Kind: devicewire.CallerKindDevice, Issuer: issuer, CredentialID: "cred-a2", OwnerSubject: subjectA, BindingRevision: 1, AdmissionID: "adm-a2"}
	callerB := devicewire.Caller{Kind: devicewire.CallerKindDevice, Issuer: issuer, CredentialID: "cred-b1", OwnerSubject: subjectB, BindingRevision: 1, AdmissionID: "adm-b1"}

	intent, err := store.BeginSessionCreationCandidate(ctx, machine, callerA, auth)
	if err != nil {
		t.Fatalf("BeginSessionCreationCandidate: %v", err)
	}
	if err := store.PutNodeSession(ctx, machine, sid, db.NodeSession{
		Launcher: "claude", Cwd: "/work", StartedAt: time.Now().UTC(),
		CreationID: intent.CreationID, Incarnation: intent.Incarnation,
	}); err != nil {
		t.Fatalf("PutNodeSession: %v", err)
	}

	var mu sync.Mutex
	nodeIncarnation := intent.Incarnation
	transcriptData := []byte(`{"type":"assistant","uuid":"a1","message":{"role":"assistant","content":"Delegated work result"}}
{"type":"system","subtype":"turn_duration","uuid":"a1-end","parentUuid":"a1"}
`)
	var sawInspect bool

	mgrConn, nodeConn := net.Pipe()
	mgrPeer := rpc.New("mgr-claim", mgrConn)
	nodePeer := rpc.New("node-claim", nodeConn)
	nodePeer.OnRequest = func(ctx context.Context, method string, params json.RawMessage) (any, error) {
		var req devicewire.ShareProjectionRequest
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, err
		}
		mu.Lock()
		curInc := nodeIncarnation
		data := append([]byte(nil), transcriptData...)
		sawInspect = req.Inspect
		mu.Unlock()
		if !req.Inspect && req.Incarnation != curInc {
			return devicewire.ShareProjection{Complete: false, Reason: "source_changed", Messages: []devicewire.ShareProjectionMessage{}}, nil
		}
		return transcript.ProjectShareBytes(ctx, data, "src-claim", curInc, req.Previous)
	}
	go mgrPeer.Serve(ctx, mgrConn)
	go nodePeer.Serve(ctx, nodeConn)
	t.Cleanup(func() {
		mgrPeer.Close(nil)
		nodePeer.Close(nil)
		_ = mgrConn.Close()
		_ = nodeConn.Close()
	})

	d := New(Options{Store: store})
	d.cfg = devicewire.Config{
		ShareAuthorities: map[string]devicewire.ShareAuthority{machine: auth},
	}
	d.byID[machine] = &Machine{
		d:      d,
		cfg:    MachineConfig{ID: machine},
		peer:   mgrPeer,
		online: true,
		info:   proto.NodeInfo{Protocol: 1, Capabilities: []string{nodeproto.Sessions, devicewire.ProjectionCapability, devicewire.CreationCapability, nodeproto.TodoCreationID}},
	}

	mux := d.Handler(http.NotFoundHandler())
	call := func(c devicewire.Caller, a devicewire.ShareAuthority, method, path string, body any) (int, map[string]any) {
		t.Helper()
		var raw []byte
		if body != nil {
			raw, _ = json.Marshal(body)
		}
		r := httptest.NewRequest(method, path, bytes.NewReader(raw))
		r.Header.Set("Content-Type", "application/json")
		ctx := devicewire.WithCaller(r.Context(), c)
		ctx = devicewire.WithShareAuthority(ctx, a)
		r = r.WithContext(ctx)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		var out map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatalf("%s %s: status=%d invalid JSON %q", method, path, w.Code, w.Body.String())
		}
		return w.Code, out
	}

	base := "/api/v1/sessions/" + machine + "/" + sid

	// 1. Cross-owner B does NOT see can_claim in share-catalog and gets 404 on GET/POST ownership-claim.
	code, catB := call(callerB, auth, "GET", base+"/share-catalog", nil)
	if code != 200 || catB["can_share"] != false || catB["reason"] != "ownership_unbound" {
		t.Fatalf("B catalog: %d %+v", code, catB)
	}
	if _, leaked := catB["can_claim"]; leaked {
		t.Fatalf("B catalog leaked can_claim: %+v", catB)
	}
	code, _ = call(callerB, auth, "GET", base+"/ownership-claim", nil)
	if code != 404 {
		t.Fatalf("B GET ownership-claim = %d, want 404", code)
	}
	code, _ = call(callerB, auth, "POST", base+"/ownership-claim", map[string]any{"verification_id": "v", "verification_version": "v", "confirmed": true})
	if code != 404 {
		t.Fatalf("B POST ownership-claim = %d, want 404", code)
	}

	// 2. Candidate A sees can_claim: true in share-catalog.
	code, catA := call(callerA, auth, "GET", base+"/share-catalog", nil)
	if code != 200 || catA["can_share"] != false || catA["reason"] != "ownership_unbound" || catA["can_claim"] != true {
		t.Fatalf("A catalog = %d %+v, want can_claim=true", code, catA)
	}

	// 3. Candidate A inspects preview (strict Inspect=false verifying incarnation).
	code, insp := call(callerA, auth, "GET", base+"/ownership-claim", nil)
	if code != 200 {
		t.Fatalf("A GET ownership-claim = %d %+v", code, insp)
	}
	mu.Lock()
	wasInspect := sawInspect
	mu.Unlock()
	if wasInspect {
		t.Fatal("ownership-claim preview must pass Inspect=false to strictly verify candidate incarnation")
	}
	vid, _ := insp["verification_id"].(string)
	vver, _ := insp["verification_version"].(string)
	if vid == "" || vver == "" || insp["incarnation"] != intent.Incarnation || insp["expires_at"] == "" {
		t.Fatalf("incomplete inspection response: %+v", insp)
	}

	// 4. Client supplying forged owner_subject in POST body -> 400 invalid_request.
	code, out := call(callerA, auth, "POST", base+"/ownership-claim", map[string]any{
		"verification_id": vid, "verification_version": vver, "confirmed": true, "owner_subject": subjectB,
	})
	if code != 400 || out["code"] != "invalid_request" {
		t.Fatalf("forged owner_subject = %d %+v, want 400 invalid_request", code, out)
	}

	// 5. Different device (callerA2) cannot confirm callerA's inspection (bound to shareActor).
	code, out = call(callerA2, auth, "POST", base+"/ownership-claim", map[string]any{
		"verification_id": vid, "verification_version": vver, "confirmed": true,
	})
	if code != 409 || out["code"] != "inspection_changed" {
		t.Fatalf("other device confirm = %d %+v, want 409 inspection_changed", code, out)
	}

	// 6. Incarnation change on node between GET and POST -> refused (409 source_changed).
	mu.Lock()
	nodeIncarnation = "tampered-incarnation"
	mu.Unlock()
	code, out = call(callerA, auth, "POST", base+"/ownership-claim", map[string]any{
		"verification_id": vid, "verification_version": vver, "confirmed": true,
	})
	if code != 409 || (out["code"] != "source_changed" && out["code"] != "inspection_changed") {
		t.Fatalf("changed incarnation confirm = %d %+v, want 409", code, out)
	}
	mu.Lock()
	nodeIncarnation = intent.Incarnation
	mu.Unlock()

	// 7. Rotated assignment_generation -> refused (409 authority_unavailable).
	rotatedAuth := auth
	rotatedAuth.Generation = "gen-rotated"
	d.cfg.ShareAuthorities[machine] = rotatedAuth
	code, out = call(callerA, rotatedAuth, "POST", base+"/ownership-claim", map[string]any{
		"verification_id": vid, "verification_version": vver, "confirmed": true,
	})
	if code != 409 || out["code"] != "authority_unavailable" {
		t.Fatalf("rotated generation confirm = %d %+v, want 409 authority_unavailable", code, out)
	}
	d.cfg.ShareAuthorities[machine] = auth

	// 8. Valid confirmation by candidate A -> 200, immutable ownership bound, catalog now can_share=true.
	code, confirmed := call(callerA, auth, "POST", base+"/ownership-claim", map[string]any{
		"verification_id": vid, "verification_version": vver, "confirmed": true,
	})
	if code != 200 || confirmed["owner_subject"] != subjectA || confirmed["audit_id"] == "" {
		t.Fatalf("valid confirm = %d %+v", code, confirmed)
	}
	// Second confirm or inspect on already owned session -> 409 ownership_conflict.
	code, out = call(callerA, auth, "GET", base+"/ownership-claim", nil)
	if code != 409 || out["code"] != "ownership_conflict" {
		t.Fatalf("already-owned GET = %d %+v, want 409 ownership_conflict", code, out)
	}
	code, out = call(callerA, auth, "POST", base+"/ownership-claim", map[string]any{
		"verification_id": vid, "verification_version": vver, "confirmed": true,
	})
	if code != 409 || out["code"] != "ownership_conflict" {
		t.Fatalf("already-owned POST = %d %+v, want 409 ownership_conflict", code, out)
	}
}
