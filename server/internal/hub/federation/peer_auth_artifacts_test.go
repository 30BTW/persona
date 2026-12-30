package federation

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/rpc"
)

func registerArtifactTestHandlers(p *peer, host Host) {
	switch h := host.(type) {
	case *artifactCenterBoundaryHost:
		p.RegisterMeshHandler(MeshMethodArtifactsBus, h.MeshHandleArtifactsBus, 30*time.Second)
		p.RegisterMeshHandler(MeshMethodArtifactsCardRaise, h.MeshHandleArtifactsCardRaise, 0)
		p.RegisterMeshHandler(MeshMethodArtifactsCardResolve, h.MeshHandleArtifactsCardResolve, 0)
	case *artifactMemberBoundaryHost:
		p.RegisterMeshHandler(MeshMethodArtifactsDraftSettled, h.MeshHandleArtifactsDraftSettled, 0)
		p.RegisterMeshHandler(MeshMethodArtifactsStateSettled, h.MeshHandleArtifactsStateSettled, 0)
	}
}

type artifactCenterBoundaryHost struct {
	Host
	selfID           string
	centerID         string
	records          map[string]*Record
	busState         map[string]map[string]string
	cards            map[string]string
	busCalls         int
	cardRaiseCalls   int
	cardResolveCalls int
	lastFrom         string
	lastNamespace    string
}

func newArtifactCenterBoundaryHost(selfID, centerID string, members ...string) *artifactCenterBoundaryHost {
	recs := make(map[string]*Record, len(members))
	for _, m := range members {
		recs[m] = &Record{HubID: m, Center: centerID}
	}
	return &artifactCenterBoundaryHost{
		selfID:   selfID,
		centerID: centerID,
		records:  recs,
		busState: make(map[string]map[string]string),
		cards:    make(map[string]string),
	}
}

func (h *artifactCenterBoundaryHost) HubID() string    { return h.selfID }
func (h *artifactCenterBoundaryHost) CenterID() string { return h.centerID }
func (h *artifactCenterBoundaryHost) IsCenter() bool   { return h.selfID != "" && h.selfID == h.centerID }
func (h *artifactCenterBoundaryHost) CenterStore() CenterStore {
	return &noopRelayedCenterStore{}
}

func (h *artifactCenterBoundaryHost) verifyMember(from string) error {
	if !h.IsCenter() || from == "" || from == h.selfID {
		return errors.New("web publishing is temporarily unavailable")
	}
	rec := h.records[from]
	if rec == nil || rec.Center != h.selfID {
		return errors.New("sender is not authorized for web publishing relay")
	}
	return nil
}

func (h *artifactCenterBoundaryHost) MeshHandleArtifactsBus(_ context.Context, from string, params json.RawMessage) (any, error) {
	h.busCalls++
	h.lastFrom = from
	if err := h.verifyMember(from); err != nil {
		return nil, err
	}
	var req struct {
		Method    string `json:"method"`
		ManagerID string `json:"manager_id"`
		Key       string `json:"key"`
		Value     string `json:"value"`
	}
	if err := json.Unmarshal(params, &req); err != nil || req.ManagerID == "" || strings.HasPrefix(req.ManagerID, "mesh:") {
		return nil, errors.New("invalid relayed web publishing request")
	}
	ns := "mesh:" + from + ":" + req.ManagerID
	h.lastNamespace = ns
	bucket := h.busState[ns]
	if bucket == nil {
		bucket = make(map[string]string)
		h.busState[ns] = bucket
	}
	switch req.Method {
	case "set":
		bucket[req.Key] = req.Value
		return map[string]any{"ok": true, "namespace": ns}, nil
	case "get":
		v, ok := bucket[req.Key]
		if !ok {
			return nil, errors.New("not_found")
		}
		return map[string]any{"value": v, "namespace": ns}, nil
	case "delete":
		delete(bucket, req.Key)
		return map[string]any{"deleted": true, "namespace": ns}, nil
	default:
		return nil, errors.New("unknown web publishing method")
	}
}

func (h *artifactCenterBoundaryHost) MeshHandleArtifactsCardRaise(_ context.Context, from string, params json.RawMessage) (any, error) {
	h.cardRaiseCalls++
	h.lastFrom = from
	if err := h.verifyMember(from); err != nil {
		return nil, err
	}
	var req struct {
		ManagerID string `json:"manager_id"`
		ID        string `json:"id"`
	}
	if err := json.Unmarshal(params, &req); err != nil || req.ManagerID == "" || strings.HasPrefix(req.ManagerID, "mesh:") || req.ID == "" {
		return nil, errors.New("invalid web publishing confirmation card")
	}
	ns := "mesh:" + from + ":" + req.ManagerID
	h.lastNamespace = ns
	if owner, exists := h.cards[req.ID]; exists && owner != ns {
		return nil, errors.New("confirmation card belongs to another manager")
	}
	h.cards[req.ID] = ns
	return map[string]any{"ok": true, "namespace": ns}, nil
}

func (h *artifactCenterBoundaryHost) MeshHandleArtifactsCardResolve(_ context.Context, from string, params json.RawMessage) (any, error) {
	h.cardResolveCalls++
	h.lastFrom = from
	if err := h.verifyMember(from); err != nil {
		return nil, err
	}
	var req struct {
		ManagerID string `json:"manager_id"`
		ID        string `json:"id"`
	}
	if err := json.Unmarshal(params, &req); err != nil || req.ManagerID == "" || req.ID == "" {
		return nil, errors.New("invalid confirmation card resolution")
	}
	ns := "mesh:" + from + ":" + req.ManagerID
	h.lastNamespace = ns
	if owner, exists := h.cards[req.ID]; exists && owner == ns {
		delete(h.cards, req.ID)
	}
	return map[string]any{"ok": true, "namespace": ns}, nil
}

type artifactMemberBoundaryHost struct {
	Host
	selfID            string
	centerID          string
	view              *TopologyView
	draftSettledCalls int
	stateSettledCalls int
	draftEvents       []string
	stateEvents       []string
	lastFrom          string
}

func (h *artifactMemberBoundaryHost) HubID() string       { return h.selfID }
func (h *artifactMemberBoundaryHost) CenterID() string    { return h.centerID }
func (h *artifactMemberBoundaryHost) IsCenter() bool      { return h.selfID != "" && h.selfID == h.centerID }
func (h *artifactMemberBoundaryHost) View() *TopologyView { return h.view }
func (h *artifactMemberBoundaryHost) CenterStore() CenterStore {
	return &noopRelayedCenterStore{}
}

func (h *artifactMemberBoundaryHost) isMemberOfCenter(from string) bool {
	return h.centerID != "" && h.selfID != h.centerID && from != "" && from == h.centerID
}

func (h *artifactMemberBoundaryHost) MeshHandleArtifactsDraftSettled(_ context.Context, from string, params json.RawMessage) (any, error) {
	h.draftSettledCalls++
	h.lastFrom = from
	if !h.isMemberOfCenter(from) {
		return nil, errors.New("unauthorized draft settlement")
	}
	var req struct {
		ManagerID string `json:"manager_id"`
		EventID   string `json:"event_id"`
	}
	if err := json.Unmarshal(params, &req); err != nil || req.ManagerID == "" {
		return nil, errors.New("invalid draft settlement payload")
	}
	h.draftEvents = append(h.draftEvents, req.ManagerID+":"+req.EventID)
	return map[string]any{"ok": true}, nil
}

func (h *artifactMemberBoundaryHost) MeshHandleArtifactsStateSettled(_ context.Context, from string, params json.RawMessage) (any, error) {
	h.stateSettledCalls++
	h.lastFrom = from
	if !h.isMemberOfCenter(from) {
		return nil, errors.New("unauthorized state settlement")
	}
	var req struct {
		ManagerID string `json:"manager_id"`
		EventID   string `json:"event_id"`
	}
	if err := json.Unmarshal(params, &req); err != nil || req.ManagerID == "" {
		return nil, errors.New("invalid state settlement payload")
	}
	h.stateEvents = append(h.stateEvents, req.ManagerID+":"+req.EventID)
	return map[string]any{"ok": true}, nil
}

type noopRelayedCenterStore struct {
	CenterStore
	revokedCalls int
}

func (s *noopRelayedCenterStore) ApplyRevokedTokens(_ context.Context, _ []db.ExportedToken) ([]string, error) {
	s.revokedCalls++
	return nil, nil
}

func TestMeshRelayArtifactsCenterBlocksMemberImpersonation(t *testing.T) {
	host := newArtifactCenterBoundaryHost("center-a", "center-a", "member-a", "member-b")
	victimNS := "mesh:member-a:assistant"
	host.busState[victimNS] = map[string]string{"k1": "victim-secret"}
	host.cards["ix-victim"] = victimNS

	p := &peer{Host: host}
	registerArtifactTestHandlers(p, host)
	victimLink := &peerLink{HubID: "member-a"}
	attackerLink := &peerLink{HubID: "member-b"}
	strangerLink := &peerLink{HubID: "stranger-c"}

	busRead := json.RawMessage(`{"method":"get","manager_id":"assistant","key":"k1"}`)
	busOverwrite := json.RawMessage(`{"method":"set","manager_id":"assistant","key":"k1","value":"tampered"}`)
	busDelete := json.RawMessage(`{"method":"delete","manager_id":"assistant","key":"k1"}`)
	cardRaiseForged := json.RawMessage(`{"manager_id":"assistant","id":"ix-forged"}`)
	cardResolveVictim := json.RawMessage(`{"manager_id":"assistant","id":"ix-victim"}`)

	// 1. Empty caller or self-addressed caller is rejected on all three center callbacks.
	for _, method := range []string{MeshMethodArtifactsBus, MeshMethodArtifactsCardRaise, MeshMethodArtifactsCardResolve} {
		for _, fromID := range []string{"", "center-a"} {
			if _, err := p.meshRelay(t.Context(), attackerLink, meshRelayReq{
				To: "center-a", From: fromID, TTL: meshTTL, Method: method, Params: busOverwrite,
			}); err == nil {
				t.Fatalf("expected invalid caller error for method=%s from=%q", method, fromID)
			}
		}
	}

	// 2. First-hop mismatch (TTL == meshTTL, From=member-a over member-b link) is rejected.
	for _, tc := range []struct {
		method string
		params json.RawMessage
	}{
		{MeshMethodArtifactsBus, busOverwrite},
		{MeshMethodArtifactsCardRaise, cardRaiseForged},
		{MeshMethodArtifactsCardResolve, cardResolveVictim},
	} {
		if _, err := p.meshRelay(t.Context(), attackerLink, meshRelayReq{
			To: "center-a", From: "member-a", TTL: meshTTL, Method: tc.method, Params: tc.params,
		}); err == nil {
			t.Fatalf("expected first-hop mismatch rejected for %s", tc.method)
		}
	}

	// 3. Decremented-TTL spoofing by member-b impersonating member-a MUST be rejected across all 3 callbacks.
	for _, ttl := range []int{meshTTL - 1, 2, 1} {
		for _, tc := range []struct {
			name   string
			method string
			params json.RawMessage
		}{
			{"bus-read", MeshMethodArtifactsBus, busRead},
			{"bus-overwrite", MeshMethodArtifactsBus, busOverwrite},
			{"bus-delete", MeshMethodArtifactsBus, busDelete},
			{"card-raise", MeshMethodArtifactsCardRaise, cardRaiseForged},
			{"card-resolve", MeshMethodArtifactsCardResolve, cardResolveVictim},
		} {
			if _, err := p.meshRelay(t.Context(), attackerLink, meshRelayReq{
				To: "center-a", From: "member-a", TTL: ttl, Method: tc.method, Params: tc.params,
			}); err == nil {
				t.Fatalf("expected spoofed %s (method=%s) rejected at ttl=%d", tc.name, tc.method, ttl)
			}
		}
	}

	// 4. Unknown direct link (nil or empty HubID) with TTL < meshTTL claiming From=member-a MUST be rejected.
	for _, link := range []*peerLink{nil, {HubID: ""}} {
		for _, tc := range []struct {
			method string
			params json.RawMessage
		}{
			{MeshMethodArtifactsBus, busOverwrite},
			{MeshMethodArtifactsCardRaise, cardRaiseForged},
			{MeshMethodArtifactsCardResolve, cardResolveVictim},
		} {
			if _, err := p.meshRelay(t.Context(), link, meshRelayReq{
				To: "center-a", From: "member-a", TTL: meshTTL - 1, Method: tc.method, Params: tc.params,
			}); err == nil {
				t.Fatalf("expected missing direct link (%+v) rejected for %s", link, tc.method)
			}
		}
	}

	if host.busCalls != 0 || host.cardRaiseCalls != 0 || host.cardResolveCalls != 0 {
		t.Fatalf("spoofed calls reached center handlers: bus=%d raise=%d resolve=%d, want 0/0/0",
			host.busCalls, host.cardRaiseCalls, host.cardResolveCalls)
	}
	if got := host.busState[victimNS]["k1"]; got != "victim-secret" {
		t.Fatalf("victim state mutated: got %q, want victim-secret", got)
	}
	if _, leaked := host.cards["ix-forged"]; leaked {
		t.Fatal("forged card was published under victim namespace")
	}
	if owner := host.cards["ix-victim"]; owner != victimNS {
		t.Fatalf("victim card was cleared or reassigned: owner=%q, want %q", owner, victimNS)
	}

	// 5. Direct call from a non-member passes authenticated directFrom and is rejected by center member check.
	if _, err := p.meshRelay(t.Context(), strangerLink, meshRelayReq{
		To: "center-a", From: "stranger-c", TTL: meshTTL, Method: MeshMethodArtifactsBus, Params: busOverwrite,
	}); err == nil {
		t.Fatal("expected non-member direct call rejected by center member boundary")
	}
	if host.busCalls != 1 || host.lastFrom != "stranger-c" {
		t.Fatalf("non-member direct call: busCalls=%d lastFrom=%q, want 1 stranger-c", host.busCalls, host.lastFrom)
	}

	// 6. Direct call by member-b under its own identity is isolated to mesh:member-b:assistant.
	if _, err := p.meshRelay(t.Context(), attackerLink, meshRelayReq{
		To: "center-a", From: "member-b", TTL: meshTTL, Method: MeshMethodArtifactsBus, Params: busOverwrite,
	}); err != nil {
		t.Fatalf("direct member-b call to its own namespace failed: %v", err)
	}
	if host.lastNamespace != "mesh:member-b:assistant" || host.busState[victimNS]["k1"] != "victim-secret" {
		t.Fatalf("namespace isolation violated: lastNS=%q victimVal=%q", host.lastNamespace, host.busState[victimNS]["k1"])
	}
	// member-b resolving ix-victim under its own identity cannot clear victim's card.
	if _, err := p.meshRelay(t.Context(), attackerLink, meshRelayReq{
		To: "center-a", From: "member-b", TTL: meshTTL, Method: MeshMethodArtifactsCardResolve, Params: cardResolveVictim,
	}); err != nil {
		t.Fatalf("direct member-b card resolve failed: %v", err)
	}
	if host.cards["ix-victim"] != victimNS {
		t.Fatal("member-b cleared member-a card under its own identity")
	}

	// 7. Legitimate direct calls from member-a succeed on all 3 callbacks in mesh:member-a:assistant.
	if _, err := p.meshRelay(t.Context(), victimLink, meshRelayReq{
		To: "center-a", From: "member-a", TTL: meshTTL, Method: MeshMethodArtifactsBus,
		Params: json.RawMessage(`{"method":"set","manager_id":"assistant","key":"k1","value":"legit-update"}`),
	}); err != nil {
		t.Fatalf("direct member-a artifacts.bus failed: %v", err)
	}
	if got := host.busState[victimNS]["k1"]; got != "legit-update" {
		t.Fatalf("member-a legitimate update: got %q, want legit-update", got)
	}
	if _, err := p.meshRelay(t.Context(), victimLink, meshRelayReq{
		To: "center-a", From: "member-a", TTL: meshTTL, Method: MeshMethodArtifactsCardRaise,
		Params: json.RawMessage(`{"manager_id":"assistant","id":"ix-legit"}`),
	}); err != nil {
		t.Fatalf("direct member-a artifacts.card.raise failed: %v", err)
	}
	if host.cards["ix-legit"] != victimNS {
		t.Fatalf("member-a legitimate card raise: owner=%q, want %q", host.cards["ix-legit"], victimNS)
	}
	if _, err := p.meshRelay(t.Context(), victimLink, meshRelayReq{
		To: "center-a", From: "member-a", TTL: meshTTL, Method: MeshMethodArtifactsCardResolve, Params: cardResolveVictim,
	}); err != nil {
		t.Fatalf("direct member-a artifacts.card.resolve failed: %v", err)
	}
	if _, exists := host.cards["ix-victim"]; exists {
		t.Fatal("member-a legitimate card resolve did not clear ix-victim")
	}
}

func TestMeshRelayArtifactsMemberBlocksCenterSpoof(t *testing.T) {
	host := &artifactMemberBoundaryHost{selfID: "member-a", centerID: "center-a"}
	p := &peer{Host: host}
	registerArtifactTestHandlers(p, host)
	rogueLink := &peerLink{HubID: "member-b"}
	centerLink := &peerLink{HubID: "center-a"}

	draftPayload := json.RawMessage(`{"manager_id":"assistant","event_id":"draft-1"}`)
	statePayload := json.RawMessage(`{"manager_id":"assistant","event_id":"state-1"}`)

	// 1. Empty caller or self-addressed caller is rejected on both settlement callbacks.
	for _, tc := range []struct {
		method string
		params json.RawMessage
	}{
		{MeshMethodArtifactsDraftSettled, draftPayload},
		{MeshMethodArtifactsStateSettled, statePayload},
	} {
		for _, fromID := range []string{"", "member-a"} {
			if _, err := p.meshRelay(t.Context(), rogueLink, meshRelayReq{
				To: "member-a", From: fromID, TTL: meshTTL, Method: tc.method, Params: tc.params,
			}); err == nil {
				t.Fatalf("expected invalid caller error for method=%s from=%q", tc.method, fromID)
			}
		}
	}

	// 2. First-hop mismatch (TTL == meshTTL, From=center-a over member-b link) is rejected.
	for _, tc := range []struct {
		method string
		params json.RawMessage
	}{
		{MeshMethodArtifactsDraftSettled, draftPayload},
		{MeshMethodArtifactsStateSettled, statePayload},
	} {
		if _, err := p.meshRelay(t.Context(), rogueLink, meshRelayReq{
			To: "member-a", From: "center-a", TTL: meshTTL, Method: tc.method, Params: tc.params,
		}); err == nil {
			t.Fatalf("expected first-hop mismatch rejected for %s", tc.method)
		}
	}

	// 3. Decremented-TTL center spoofing by member-b MUST be rejected on both settlement callbacks.
	for _, ttl := range []int{meshTTL - 1, 2, 1} {
		for _, tc := range []struct {
			method string
			params json.RawMessage
		}{
			{MeshMethodArtifactsDraftSettled, draftPayload},
			{MeshMethodArtifactsStateSettled, statePayload},
		} {
			if _, err := p.meshRelay(t.Context(), rogueLink, meshRelayReq{
				To: "member-a", From: "center-a", TTL: ttl, Method: tc.method, Params: tc.params,
			}); err == nil {
				t.Fatalf("expected spoofed center settlement %s rejected at ttl=%d", tc.method, ttl)
			}
		}
	}

	// 4. Unknown direct link (nil or empty HubID) with TTL < meshTTL claiming From=center-a MUST be rejected.
	for _, link := range []*peerLink{nil, {HubID: ""}} {
		for _, tc := range []struct {
			method string
			params json.RawMessage
		}{
			{MeshMethodArtifactsDraftSettled, draftPayload},
			{MeshMethodArtifactsStateSettled, statePayload},
		} {
			if _, err := p.meshRelay(t.Context(), link, meshRelayReq{
				To: "member-a", From: "center-a", TTL: meshTTL - 1, Method: tc.method, Params: tc.params,
			}); err == nil {
				t.Fatalf("expected missing direct link (%+v) rejected for %s", link, tc.method)
			}
		}
	}

	if host.draftSettledCalls != 0 || host.stateSettledCalls != 0 || len(host.draftEvents) != 0 || len(host.stateEvents) != 0 {
		t.Fatalf("spoofed settlements reached member handler: calls=(%d,%d) events=(%v,%v)",
			host.draftSettledCalls, host.stateSettledCalls, host.draftEvents, host.stateEvents)
	}

	// 5. Direct non-center member call reaches handler with authenticated directFrom and is rejected by center check.
	for _, tc := range []struct {
		method string
		params json.RawMessage
	}{
		{MeshMethodArtifactsDraftSettled, draftPayload},
		{MeshMethodArtifactsStateSettled, statePayload},
	} {
		if _, err := p.meshRelay(t.Context(), rogueLink, meshRelayReq{
			To: "member-a", From: "member-b", TTL: meshTTL, Method: tc.method, Params: tc.params,
		}); err == nil {
			t.Fatalf("expected direct non-center settlement %s rejected", tc.method)
		}
		if host.lastFrom != "member-b" {
			t.Fatalf("direct non-center %s saw from=%q, want member-b", tc.method, host.lastFrom)
		}
	}
	if len(host.draftEvents) != 0 || len(host.stateEvents) != 0 {
		t.Fatalf("non-center settlement injected events: draft=%v state=%v", host.draftEvents, host.stateEvents)
	}

	// 6. Center refuses to reflect a forwarded settlement claiming From == center's own HubID.
	c1, c2 := net.Pipe()
	defer c1.Close()
	defer c2.Close()
	centerView := NewTopologyView("center-a", map[string]*ViewHub{
		"member-a": {Reachable: true, Next: "member-a"},
	})
	centerHost := &artifactMemberBoundaryHost{selfID: "center-a", centerID: "center-a", view: centerView}
	centerPeer := &peer{Host: centerHost}
	registerArtifactTestHandlers(centerPeer, centerHost)
	centerPeer.SetLink("member-a", &peerLink{
		HubID: "member-a",
		Ctx:   t.Context(),
		RPC:   rpc.New("p", c1),
	})
	for _, tc := range []struct {
		method string
		params json.RawMessage
	}{
		{MeshMethodArtifactsDraftSettled, draftPayload},
		{MeshMethodArtifactsStateSettled, statePayload},
	} {
		_, err := centerPeer.meshRelay(t.Context(), rogueLink, meshRelayReq{
			To: "member-a", From: "center-a", TTL: meshTTL - 1, Method: tc.method, Params: tc.params,
		})
		if err == nil || !strings.Contains(err.Error(), "invalid caller") {
			t.Fatalf("expected center reflection block for %s, got %v", tc.method, err)
		}
	}

	// 7. Direct authenticated center link succeeds for both settlement callbacks.
	if _, err := p.meshRelay(t.Context(), centerLink, meshRelayReq{
		To: "member-a", From: "center-a", TTL: meshTTL, Method: MeshMethodArtifactsDraftSettled, Params: draftPayload,
	}); err != nil {
		t.Fatalf("direct center artifacts.draft.settled failed: %v", err)
	}
	if _, err := p.meshRelay(t.Context(), centerLink, meshRelayReq{
		To: "member-a", From: "center-a", TTL: meshTTL, Method: MeshMethodArtifactsStateSettled, Params: statePayload,
	}); err != nil {
		t.Fatalf("direct center artifacts.state.settled failed: %v", err)
	}
	if len(host.draftEvents) != 1 || host.draftEvents[0] != "assistant:draft-1" {
		t.Fatalf("draftEvents = %v, want [assistant:draft-1]", host.draftEvents)
	}
	if len(host.stateEvents) != 1 || host.stateEvents[0] != "assistant:state-1" {
		t.Fatalf("stateEvents = %v, want [assistant:state-1]", host.stateEvents)
	}
}

func TestRapidMeshRelayArtifactsDirectOrigin(t *testing.T) {
	centerMethods := []string{
		MeshMethodArtifactsBus,
		MeshMethodArtifactsCardRaise,
		MeshMethodArtifactsCardResolve,
	}
	memberMethods := []string{
		MeshMethodArtifactsDraftSettled,
		MeshMethodArtifactsStateSettled,
	}
	allArtifactMethods := append(append([]string{}, centerMethods...), memberMethods...)
	allMethods := append(append([]string{}, allArtifactMethods...), "creds.revoked")

	peerHubIDs := []string{"", "center-a", "member-a", "member-b", "stranger-c"}

	isCenterMethod := func(m string) bool {
		return m == MeshMethodArtifactsBus || m == MeshMethodArtifactsCardRaise || m == MeshMethodArtifactsCardResolve
	}
	isMemberMethod := func(m string) bool {
		return m == MeshMethodArtifactsDraftSettled || m == MeshMethodArtifactsStateSettled
	}

	var (
		centerImpersonationBlocked  int
		centerDirectNonMemberDenied int
		centerDirectMemberOK        int
		memberCenterSpoofBlocked    int
		memberDirectNonCenterDenied int
		memberDirectCenterOK        int
		credsRevokedRelayedOK       int
	)
	spoofBlockedByMethod := make(map[string]int, len(allArtifactMethods))
	allowedByMethod := make(map[string]int, len(allArtifactMethods))

	stepsPerCheck := 80
	if testing.Short() {
		stepsPerCheck = 160
	}

	rapid.Check(t, func(rt *rapid.T) {
		for range stepsPerCheck {
			hostIsCenter := rapid.Bool().Draw(rt, "hostIsCenter")
			directFrom := rapid.SampledFrom(peerHubIDs).Draw(rt, "directFrom")
			claimedFrom := rapid.SampledFrom(peerHubIDs).Draw(rt, "claimedFrom")
			ttl := rapid.IntRange(0, meshTTL+1).Draw(rt, "ttl")
			method := rapid.SampledFrom(allMethods).Draw(rt, "method")

			var link *peerLink
			if directFrom != "" {
				link = &peerLink{HubID: directFrom}
			}

			if hostIsCenter {
				const selfID = "center-a"
				host := newArtifactCenterBoundaryHost(selfID, selfID, "member-a", "member-b")
				host.busState["mesh:member-a:assistant"] = map[string]string{"k1": "orig-a"}
				host.cards["ix-a"] = "mesh:member-a:assistant"
				p := &peer{Host: host}
				registerArtifactTestHandlers(p, host)

				var params json.RawMessage
				switch method {
				case MeshMethodArtifactsBus:
					params = json.RawMessage(`{"method":"set","manager_id":"assistant","key":"k1","value":"new-val"}`)
				case MeshMethodArtifactsCardRaise:
					params = json.RawMessage(`{"manager_id":"assistant","id":"ix-new"}`)
				case MeshMethodArtifactsCardResolve:
					params = json.RawMessage(`{"manager_id":"assistant","id":"ix-a"}`)
				case "creds.revoked":
					params = json.RawMessage(`{"tokens":[]}`)
				default:
					params = json.RawMessage(`{"manager_id":"assistant","event_id":"ev-1"}`)
				}

				// On center, member-only settlement callbacks must always fail and never reach the host without direct match.
				if isMemberMethod(method) {
					memberHost := &artifactMemberBoundaryHost{selfID: selfID, centerID: selfID}
					mp := &peer{Host: memberHost}
					registerArtifactTestHandlers(mp, memberHost)
					_, err := mp.meshRelay(t.Context(), link, meshRelayReq{
						To: selfID, From: claimedFrom, TTL: ttl, Method: method, Params: params,
					})
					if err == nil {
						rt.Fatalf("center host accepted member settlement method=%s direct=%q claimed=%q ttl=%d",
							method, directFrom, claimedFrom, ttl)
					}
					if directFrom == "" || directFrom != claimedFrom {
						if memberHost.draftSettledCalls+memberHost.stateSettledCalls != 0 {
							rt.Fatalf("center host reached settlement handler without direct match: method=%s", method)
						}
					}
					continue
				}

				_, err := p.meshRelay(t.Context(), link, meshRelayReq{
					To: selfID, From: claimedFrom, TTL: ttl, Method: method, Params: params,
				})

				validTTL := ttl >= 1 && ttl <= meshTTL
				validCaller := claimedFrom != "" && claimedFrom != selfID
				firstHopOK := ttl != meshTTL || (directFrom != "" && claimedFrom == directFrom)
				passesEnvelope := validTTL && validCaller && firstHopOK

				if method == "creds.revoked" {
					if (err == nil) != passesEnvelope {
						rt.Fatalf("center creds.revoked direct=%q claimed=%q ttl=%d: err=%v wantOK=%t",
							directFrom, claimedFrom, ttl, err, passesEnvelope)
					}
					if passesEnvelope && ttl < meshTTL && directFrom != claimedFrom {
						credsRevokedRelayedOK++
					}
					continue
				}

				directMatch := directFrom != "" && directFrom == claimedFrom
				wantReachHost := passesEnvelope && directMatch
				isRegisteredMember := directFrom == "member-a" || directFrom == "member-b"
				wantSuccess := wantReachHost && isRegisteredMember

				gotCalls := host.busCalls + host.cardRaiseCalls + host.cardResolveCalls
				if wantReachHost {
					if gotCalls != 1 {
						rt.Fatalf("center method=%s direct=%q claimed=%q ttl=%d: calls=%d want 1 (err=%v)",
							method, directFrom, claimedFrom, ttl, gotCalls, err)
					}
					if host.lastFrom != directFrom {
						rt.Fatalf("center method=%s saw from=%q, want directFrom=%q", method, host.lastFrom, directFrom)
					}
				} else if gotCalls != 0 {
					rt.Fatalf("center method=%s direct=%q claimed=%q ttl=%d: blocked call reached host (%d)",
						method, directFrom, claimedFrom, ttl, gotCalls)
				}
				if (err == nil) != wantSuccess {
					rt.Fatalf("center method=%s direct=%q claimed=%q ttl=%d: err=%v wantSuccess=%t",
						method, directFrom, claimedFrom, ttl, err, wantSuccess)
				}
				// Victim namespace mesh:member-a:assistant must never be mutated unless directFrom == "member-a".
				if directFrom != "member-a" {
					if host.busState["mesh:member-a:assistant"]["k1"] != "orig-a" {
						rt.Fatalf("victim state mutated by direct=%q claimed=%q method=%s", directFrom, claimedFrom, method)
					}
					if host.cards["ix-a"] != "mesh:member-a:assistant" {
						rt.Fatalf("victim card altered by direct=%q claimed=%q method=%s", directFrom, claimedFrom, method)
					}
				}
				if passesEnvelope && !directMatch && (claimedFrom == "member-a" || claimedFrom == "member-b") {
					centerImpersonationBlocked++
					spoofBlockedByMethod[method]++
				}
				if wantReachHost && !isRegisteredMember {
					centerDirectNonMemberDenied++
				}
				if wantSuccess {
					centerDirectMemberOK++
					allowedByMethod[method]++
				}
				continue
			}

			// Member host branch.
			const selfID = "member-a"
			const centerID = "center-a"
			if isCenterMethod(method) {
				chost := newArtifactCenterBoundaryHost(selfID, centerID, "member-b")
				cp := &peer{Host: chost}
				registerArtifactTestHandlers(cp, chost)
				_, err := cp.meshRelay(t.Context(), link, meshRelayReq{
					To: selfID, From: claimedFrom, TTL: ttl, Method: method,
					Params: json.RawMessage(`{"method":"set","manager_id":"assistant","key":"k1","value":"v"}`),
				})
				if err == nil {
					rt.Fatalf("member host accepted center callback method=%s direct=%q claimed=%q ttl=%d",
						method, directFrom, claimedFrom, ttl)
				}
				if directFrom == "" || directFrom != claimedFrom {
					if chost.busCalls+chost.cardRaiseCalls+chost.cardResolveCalls != 0 {
						rt.Fatalf("member host reached center handler without direct match: method=%s", method)
					}
				}
				continue
			}

			mhost := &artifactMemberBoundaryHost{selfID: selfID, centerID: centerID}
			mp := &peer{Host: mhost}
			registerArtifactTestHandlers(mp, mhost)
			params := json.RawMessage(`{"manager_id":"assistant","event_id":"ev-1"}`)
			if method == "creds.revoked" {
				params = json.RawMessage(`{"tokens":[]}`)
			}

			_, err := mp.meshRelay(t.Context(), link, meshRelayReq{
				To: selfID, From: claimedFrom, TTL: ttl, Method: method, Params: params,
			})

			validTTL := ttl >= 1 && ttl <= meshTTL
			validCaller := claimedFrom != "" && claimedFrom != selfID
			firstHopOK := ttl != meshTTL || (directFrom != "" && claimedFrom == directFrom)
			passesEnvelope := validTTL && validCaller && firstHopOK

			if method == "creds.revoked" {
				if (err == nil) != passesEnvelope {
					rt.Fatalf("member creds.revoked direct=%q claimed=%q ttl=%d: err=%v wantOK=%t",
						directFrom, claimedFrom, ttl, err, passesEnvelope)
				}
				if passesEnvelope && ttl < meshTTL && directFrom != claimedFrom {
					credsRevokedRelayedOK++
				}
				continue
			}

			directMatch := directFrom != "" && directFrom == claimedFrom
			wantReachHost := passesEnvelope && directMatch
			wantSuccess := wantReachHost && directFrom == centerID

			gotCalls := mhost.draftSettledCalls + mhost.stateSettledCalls
			if wantReachHost {
				if gotCalls != 1 {
					rt.Fatalf("member method=%s direct=%q claimed=%q ttl=%d: calls=%d want 1 (err=%v)",
						method, directFrom, claimedFrom, ttl, gotCalls, err)
				}
				if mhost.lastFrom != directFrom {
					rt.Fatalf("member method=%s saw from=%q, want directFrom=%q", method, mhost.lastFrom, directFrom)
				}
			} else if gotCalls != 0 {
				rt.Fatalf("member method=%s direct=%q claimed=%q ttl=%d: blocked call reached host (%d)",
					method, directFrom, claimedFrom, ttl, gotCalls)
			}
			if (err == nil) != wantSuccess {
				rt.Fatalf("member method=%s direct=%q claimed=%q ttl=%d: err=%v wantSuccess=%t",
					method, directFrom, claimedFrom, ttl, err, wantSuccess)
			}
			gotEvents := len(mhost.draftEvents) + len(mhost.stateEvents)
			if wantSuccess && gotEvents != 1 {
				rt.Fatalf("member method=%s succeeded but delivered %d events, want 1", method, gotEvents)
			}
			if !wantSuccess && gotEvents != 0 {
				rt.Fatalf("member method=%s failed but delivered %d events, want 0", method, gotEvents)
			}

			if passesEnvelope && !directMatch && claimedFrom == centerID {
				memberCenterSpoofBlocked++
				spoofBlockedByMethod[method]++
			}
			if wantReachHost && !wantSuccess {
				memberDirectNonCenterDenied++
			}
			if wantSuccess {
				memberDirectCenterOK++
				allowedByMethod[method]++
			}
		}
	})

	minBound := 5
	if testing.Short() {
		minBound = 1
	}
	if centerImpersonationBlocked < minBound || centerDirectNonMemberDenied < minBound || centerDirectMemberOK < minBound ||
		memberCenterSpoofBlocked < minBound || memberDirectNonCenterDenied < minBound || memberDirectCenterOK < minBound ||
		credsRevokedRelayedOK < minBound {
		t.Fatalf("insufficient property coverage (min=%d): centerImp=%d centerNonMem=%d centerOK=%d memberSpoof=%d memberNonCtr=%d memberOK=%d credsRevoked=%d",
			minBound, centerImpersonationBlocked, centerDirectNonMemberDenied, centerDirectMemberOK,
			memberCenterSpoofBlocked, memberDirectNonCenterDenied, memberDirectCenterOK, credsRevokedRelayedOK)
	}
	for _, m := range allArtifactMethods {
		if spoofBlockedByMethod[m] < minBound || allowedByMethod[m] < minBound {
			t.Fatalf("insufficient per-method property coverage for %s (min=%d): spoofBlocked=%d allowed=%d",
				m, minBound, spoofBlockedByMethod[m], allowedByMethod[m])
		}
	}
}
