package federation

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"strings"
	"testing"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/hub/machineremove"
	"github.com/nwverse/persona/server/internal/rpc"
)

type privilegedRelayHost struct {
	Host
	selfID             string
	centerID           string
	view               *TopologyView
	removeCalled       int
	revokeCalled       int
	unrevokeCalled     int
	artifactsBusCalled int
	draftSettledCalled int
	stateSettledCalled int
	lastMethod         string
	lastFrom           string
}

func (h *privilegedRelayHost) HubID() string       { return h.selfID }
func (h *privilegedRelayHost) CenterID() string    { return h.centerID }
func (h *privilegedRelayHost) IsCenter() bool      { return h.selfID == h.centerID }
func (h *privilegedRelayHost) View() *TopologyView { return h.view }

func (h *privilegedRelayHost) isDirectPrimary(from string) bool {
	return from != "" && h.centerID != "" && h.selfID != h.centerID && from == h.centerID
}

func (h *privilegedRelayHost) MachineRemove(_ context.Context, from string, _ json.RawMessage) (any, error) {
	h.removeCalled++
	h.lastMethod = machineremove.Method
	h.lastFrom = from
	if !h.isDirectPrimary(from) {
		return nil, errors.New("only this hub's primary removes its computers")
	}
	return map[string]bool{"removed": true}, nil
}

func (h *privilegedRelayHost) MachineRevoke(_ context.Context, from string, _ json.RawMessage) (any, error) {
	h.revokeCalled++
	h.lastMethod = machineremove.RevokeMethod
	h.lastFrom = from
	if !h.isDirectPrimary(from) {
		return nil, errors.New("only this hub's primary may revoke its computers")
	}
	return map[string]bool{"revoked": true}, nil
}

func (h *privilegedRelayHost) MachineUnrevoke(_ context.Context, from string, _ json.RawMessage) (any, error) {
	h.unrevokeCalled++
	h.lastMethod = machineremove.UnrevokeMethod
	h.lastFrom = from
	if !h.isDirectPrimary(from) {
		return nil, errors.New("only this hub's primary may unrevoke its computers")
	}
	return map[string]bool{"unrevoked": true}, nil
}

func (h *privilegedRelayHost) MeshHandleArtifactsBus(_ context.Context, from string, _ json.RawMessage) (any, error) {
	h.artifactsBusCalled++
	h.lastMethod = meshMethodArtifactsBus
	h.lastFrom = from
	return map[string]bool{"ok": true}, nil
}

func (h *privilegedRelayHost) MeshHandleArtifactsDraftSettled(_ context.Context, from string, _ json.RawMessage) (any, error) {
	h.draftSettledCalled++
	h.lastMethod = meshMethodArtifactsDraftSettled
	h.lastFrom = from
	return map[string]bool{"ok": true}, nil
}

func (h *privilegedRelayHost) MeshHandleArtifactsStateSettled(_ context.Context, from string, _ json.RawMessage) (any, error) {
	h.stateSettledCalled++
	h.lastMethod = meshMethodArtifactsStateSettled
	h.lastFrom = from
	return map[string]bool{"ok": true}, nil
}

func TestMeshRelayMachineRemoveOriginValidation(t *testing.T) {
	host := &privilegedRelayHost{selfID: "peer-a", centerID: "center-a"}
	p := &peer{Host: host}
	otherMemberLink := &peerLink{HubID: "peer-b"}
	centerLink := &peerLink{HubID: "center-a"}
	params := json.RawMessage(`{"machine_id":"target-1","actor":"actor-a"}`)

	// 1. Empty caller or self-addressed caller is rejected.
	for _, bad := range []meshRelayReq{
		{To: "peer-a", From: "", TTL: meshTTL, Method: machineremove.Method, Params: params},
		{To: "peer-a", From: "peer-a", TTL: meshTTL, Method: machineremove.Method, Params: params},
	} {
		if _, err := p.meshRelay(t.Context(), otherMemberLink, bad); err == nil {
			t.Fatalf("expected invalid caller error for %+v", bad)
		}
	}

	// 2. First-hop mismatch (TTL == meshTTL, From=center-a over non-center link) is rejected.
	if _, err := p.meshRelay(t.Context(), otherMemberLink, meshRelayReq{
		To: "peer-a", From: "center-a", TTL: meshTTL, Method: machineremove.Method, Params: params,
	}); err == nil {
		t.Fatal("expected first-hop origin mismatch rejected for machine.remove")
	}

	// 3. Relayed spoofed From=center-a with TTL < meshTTL over a member link MUST be rejected.
	for _, ttl := range []int{meshTTL - 1, 2, 1} {
		if _, err := p.meshRelay(t.Context(), otherMemberLink, meshRelayReq{
			To: "peer-a", From: "center-a", TTL: ttl, Method: machineremove.Method, Params: params,
		}); err == nil {
			t.Fatalf("expected relayed center origin rejected for machine.remove at ttl=%d", ttl)
		}
	}

	// 4. Unknown direct link (from == nil) with TTL < meshTTL claiming From=center-a MUST be rejected.
	if _, err := p.meshRelay(t.Context(), nil, meshRelayReq{
		To: "peer-a", From: "center-a", TTL: meshTTL - 1, Method: machineremove.Method, Params: params,
	}); err == nil {
		t.Fatal("expected missing direct link rejected for machine.remove")
	}
	if host.removeCalled != 0 {
		t.Fatalf("unauthenticated machine.remove reached host handler %d times, want 0", host.removeCalled)
	}

	// 5. Direct non-center member calling with its own ID passes directFrom and is rejected by Primary check.
	if _, err := p.meshRelay(t.Context(), otherMemberLink, meshRelayReq{
		To: "peer-a", From: "peer-b", TTL: meshTTL, Method: machineremove.Method, Params: params,
	}); err == nil {
		t.Fatal("expected direct non-center machine.remove rejected")
	}
	if host.removeCalled != 1 || host.lastFrom != "peer-b" {
		t.Fatalf("direct non-center call: removeCalled=%d lastFrom=%q, want 1 peer-b", host.removeCalled, host.lastFrom)
	}

	// 6. Direct authenticated center link succeeds.
	if _, err := p.meshRelay(t.Context(), centerLink, meshRelayReq{
		To: "peer-a", From: "center-a", TTL: meshTTL, Method: machineremove.Method, Params: params,
	}); err != nil {
		t.Fatalf("direct center machine.remove failed: %v", err)
	}
	if host.removeCalled != 2 || host.lastFrom != "center-a" {
		t.Fatalf("direct center call: removeCalled=%d lastFrom=%q, want 2 center-a", host.removeCalled, host.lastFrom)
	}

	// 7. Non-privileged relayed calls (TTL < meshTTL, From != directFrom) continue to pass through.
	if _, err := p.meshRelay(t.Context(), otherMemberLink, meshRelayReq{
		To: "peer-a", From: "center-a", TTL: meshTTL - 1, Method: meshMethodArtifactsDraftSettled, Params: json.RawMessage(`{}`),
	}); err != nil {
		t.Fatalf("relayed non-privileged artifacts.draft.settled failed: %v", err)
	}
	if host.draftSettledCalled != 1 || host.lastFrom != "center-a" {
		t.Fatalf("relayed draft.settled: called=%d lastFrom=%q, want 1 center-a", host.draftSettledCalled, host.lastFrom)
	}

	// 8. Center refuses to forward a relay request claiming From == center's own HubID even when a live link exists.
	c1, c2 := net.Pipe()
	defer c1.Close()
	defer c2.Close()
	centerView := NewTopologyView("center-a", map[string]*ViewHub{
		"peer-a": {Reachable: true, Next: "peer-a"},
	})
	centerHost := &privilegedRelayHost{selfID: "center-a", centerID: "center-a", view: centerView}
	centerPeer := &peer{Host: centerHost}
	centerPeer.SetLink("peer-a", &peerLink{
		HubID: "peer-a",
		Ctx:   t.Context(),
		RPC:   rpc.New("p", c1),
	})
	_, err := centerPeer.meshRelay(t.Context(), otherMemberLink, meshRelayReq{
		To: "peer-a", From: "center-a", TTL: meshTTL - 1, Method: machineremove.Method, Params: params,
	})
	if err == nil || !strings.Contains(err.Error(), "invalid caller") {
		t.Fatalf("expected center to reject forwarding From == self with invalid caller, got %v", err)
	}
}

func TestRapidMeshRelayPrivilegedDirectOrigin(t *testing.T) {
	const selfID = "peer-a"

	privilegedMethods := []string{
		machineremove.Method,
		machineremove.RevokeMethod,
		machineremove.UnrevokeMethod,
	}
	relayedMethods := []string{
		meshMethodArtifactsBus,
		meshMethodArtifactsDraftSettled,
		meshMethodArtifactsStateSettled,
	}
	allMethods := append(append([]string{}, privilegedMethods...), relayedMethods...)
	hubIDs := []string{"", selfID, "center-a", "peer-b", "peer-c"}
	centerIDs := []string{"", selfID, "center-a", "peer-b"}

	isPrivileged := func(m string) bool {
		return m == machineremove.Method || m == machineremove.RevokeMethod || m == machineremove.UnrevokeMethod
	}

	var (
		privForgedRelayBlocked int
		privDirectNonCenter    int
		privDirectCenterOK     int
		nonPrivRelayAllowed    int
		removeForgedBlocked    int
	)

	stepsPerCheck := 32
	if testing.Short() {
		stepsPerCheck = 64
	}

	rapid.Check(t, func(rt *rapid.T) {
		for range stepsPerCheck {
			centerID := rapid.SampledFrom(centerIDs).Draw(rt, "centerID")
			directFrom := rapid.SampledFrom(hubIDs).Draw(rt, "directFrom")
			claimedFrom := rapid.SampledFrom(hubIDs).Draw(rt, "claimedFrom")
			ttl := rapid.IntRange(0, meshTTL+1).Draw(rt, "ttl")
			method := rapid.SampledFrom(allMethods).Draw(rt, "method")

			host := &privilegedRelayHost{selfID: selfID, centerID: centerID}
			p := &peer{Host: host}

			var link *peerLink
			if directFrom != "" {
				link = &peerLink{HubID: directFrom}
			}

			req := meshRelayReq{
				To:     selfID,
				From:   claimedFrom,
				TTL:    ttl,
				Method: method,
				Params: json.RawMessage(`{"machine_id":"target-1"}`),
			}
			_, err := p.meshRelay(t.Context(), link, req)

			validTTL := ttl >= 1 && ttl <= meshTTL
			validCaller := claimedFrom != "" && claimedFrom != selfID
			firstHopOK := ttl != meshTTL || (directFrom != "" && claimedFrom == directFrom)
			passesRelayEnvelope := validTTL && validCaller && firstHopOK

			if isPrivileged(method) {
				directMatch := directFrom != "" && directFrom == claimedFrom
				wantReachHost := passesRelayEnvelope && directMatch
				wantSuccess := wantReachHost && centerID != "" && selfID != centerID && directFrom == centerID

				gotCalled := host.removeCalled + host.revokeCalled + host.unrevokeCalled
				if wantReachHost {
					if gotCalled != 1 {
						rt.Fatalf("method=%s center=%q direct=%q claimed=%q ttl=%d: host called=%d, want 1 (err=%v)",
							method, centerID, directFrom, claimedFrom, ttl, gotCalled, err)
					}
					if host.lastFrom != directFrom {
						rt.Fatalf("method=%s host saw from=%q, want directFrom=%q", method, host.lastFrom, directFrom)
					}
				} else if gotCalled != 0 {
					rt.Fatalf("method=%s center=%q direct=%q claimed=%q ttl=%d: blocked call reached host (%d)",
						method, centerID, directFrom, claimedFrom, ttl, gotCalled)
				}

				if (err == nil) != wantSuccess {
					rt.Fatalf("method=%s center=%q direct=%q claimed=%q ttl=%d: err=%v, wantSuccess=%t",
						method, centerID, directFrom, claimedFrom, ttl, err, wantSuccess)
				}

				if passesRelayEnvelope && !directMatch && claimedFrom == centerID && centerID != "" && centerID != selfID {
					privForgedRelayBlocked++
					if method == machineremove.Method {
						removeForgedBlocked++
					}
				}
				if wantReachHost && !wantSuccess {
					privDirectNonCenter++
				}
				if wantSuccess {
					privDirectCenterOK++
				}
				continue
			}

			gotCalled := host.artifactsBusCalled + host.draftSettledCalled + host.stateSettledCalled
			if passesRelayEnvelope {
				if err != nil || gotCalled != 1 {
					rt.Fatalf("non-privileged method=%s direct=%q claimed=%q ttl=%d: err=%v called=%d, want ok/1",
						method, directFrom, claimedFrom, ttl, err, gotCalled)
				}
				if host.lastFrom != claimedFrom {
					rt.Fatalf("non-privileged method=%s host saw from=%q, want claimedFrom=%q", method, host.lastFrom, claimedFrom)
				}
				if ttl < meshTTL && directFrom != claimedFrom {
					nonPrivRelayAllowed++
				}
			} else if err == nil || gotCalled != 0 {
				rt.Fatalf("invalid envelope method=%s direct=%q claimed=%q ttl=%d: err=%v called=%d, want err/0",
					method, directFrom, claimedFrom, ttl, err, gotCalled)
			}
		}
	})

	minBound := 5
	if testing.Short() {
		minBound = 1
	}
	if privForgedRelayBlocked < minBound || removeForgedBlocked < minBound ||
		privDirectNonCenter < minBound || privDirectCenterOK < minBound || nonPrivRelayAllowed < minBound {
		t.Fatalf("insufficient property coverage (min=%d): forgedRelay=%d removeForged=%d directNonCenter=%d directCenterOK=%d nonPrivRelay=%d",
			minBound, privForgedRelayBlocked, removeForgedBlocked, privDirectNonCenter, privDirectCenterOK, nonPrivRelayAllowed)
	}
}
