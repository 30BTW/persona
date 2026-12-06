package hub

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
)

const (
	shareDelegationTurnTTL   = 30 * time.Minute
	shareDelegationMaxClaims = 16
	turnStartProofTTL        = 60 * time.Second
	turnStartProofMaxEntries = 2048
)

type shareDelegationStore interface {
	PutShareDelegationTurn(ctx context.Context, rawToken string, turn db.ShareDelegationTurn) error
	RevokeShareDelegationTurn(ctx context.Context, rawToken string) error
	VerifyShareDelegationTurn(ctx context.Context, rawToken, managerID, convMachine, convSession, clientMsgID, issuer string) (db.ShareDelegationTurnIdentity, bool, error)
}

func (h *Hub) shareDelegationStore() shareDelegationStore {
	s, _ := h.store.(shareDelegationStore)
	return s
}

type shareTurnTokenKey struct{}
type shareTurnStartProofKey struct{}
type verifiedDelegatedShareKey struct{}
type legacyTodoStartKey struct{}
type allowTodoCreationIDKey struct{}

type verifiedDelegatedShare struct {
	Caller    devicewire.Caller
	Authority devicewire.ShareAuthority
	Mode      devicewire.ShareCreationMode
}

func withShareTurnToken(ctx context.Context, token string) context.Context {
	return context.WithValue(ctx, shareTurnTokenKey{}, token)
}

func shareTurnTokenOf(ctx context.Context) string {
	tok, _ := ctx.Value(shareTurnTokenKey{}).(string)
	return tok
}

func withShareTurnStartProof(r *http.Request, proof string) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), shareTurnStartProofKey{}, proof))
}

func shareTurnStartProofOf(ctx context.Context) string {
	proof, _ := ctx.Value(shareTurnStartProofKey{}).(string)
	return proof
}

func withVerifiedDelegatedShare(ctx context.Context, res devicewire.ShareVerifyDelegationResult) context.Context {
	return context.WithValue(ctx, verifiedDelegatedShareKey{}, verifiedDelegatedShare{
		Caller:    res.Caller,
		Authority: res.Authority,
		Mode:      res.Mode,
	})
}

func verifiedDelegatedShareOf(ctx context.Context) (verifiedDelegatedShare, bool) {
	v, ok := ctx.Value(verifiedDelegatedShareKey{}).(verifiedDelegatedShare)
	return v, ok
}

func withLegacyTodoStart(ctx context.Context) context.Context {
	return context.WithValue(ctx, legacyTodoStartKey{}, true)
}

func isLegacyTodoStart(ctx context.Context) bool {
	v, _ := ctx.Value(legacyTodoStartKey{}).(bool)
	return v
}

func withAllowTodoCreationID(ctx context.Context) context.Context {
	return context.WithValue(ctx, allowTodoCreationIDKey{}, true)
}

func isAllowTodoCreationID(ctx context.Context) bool {
	v, _ := ctx.Value(allowTodoCreationIDKey{}).(bool)
	return v
}

type turnStartProofEntry struct {
	managerID string
	tokenHash string
	caller    devicewire.Caller
	expiresAt time.Time
}

type turnStartProofBook struct {
	mu      sync.Mutex
	entries map[string]turnStartProofEntry
}

func (b *turnStartProofBook) mint(managerID, tokenHash string, caller devicewire.Caller) string {
	if managerID == "" || tokenHash == "" || caller.Kind != devicewire.CallerKindDevice || caller.OwnerSubject == "" {
		return ""
	}
	now := time.Now()
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.entries == nil {
		b.entries = map[string]turnStartProofEntry{}
	}
	for k, e := range b.entries {
		if !e.expiresAt.After(now) {
			delete(b.entries, k)
		}
	}
	if len(b.entries) >= turnStartProofMaxEntries {
		oldestKey := ""
		var oldestAt time.Time
		for k, e := range b.entries {
			if oldestKey == "" || e.expiresAt.Before(oldestAt) {
				oldestKey, oldestAt = k, e.expiresAt
			}
		}
		if oldestKey != "" {
			delete(b.entries, oldestKey)
		}
	}
	token := rand.Text() + rand.Text()
	b.entries[token] = turnStartProofEntry{
		managerID: managerID,
		tokenHash: tokenHash,
		caller:    caller,
		expiresAt: now.Add(turnStartProofTTL),
	}
	return token
}

func (b *turnStartProofBook) consume(token, managerID string) (turnStartProofEntry, bool) {
	if token == "" || managerID == "" {
		return turnStartProofEntry{}, false
	}
	now := time.Now()
	b.mu.Lock()
	defer b.mu.Unlock()
	e, ok := b.entries[token]
	if !ok {
		return turnStartProofEntry{}, false
	}
	if !e.expiresAt.After(now) {
		delete(b.entries, token)
		return turnStartProofEntry{}, false
	}
	if e.managerID != managerID {
		return turnStartProofEntry{}, false
	}
	delete(b.entries, token)
	return e, true
}

func (b *turnStartProofBook) delete(token string) {
	if token == "" {
		return
	}
	b.mu.Lock()
	delete(b.entries, token)
	b.mu.Unlock()
}

func (h *Hub) mintTurnStartProof(managerID, tokenHash string, caller devicewire.Caller) string {
	return h.shareTurnProofs.mint(managerID, tokenHash, caller)
}

func (h *Hub) deleteTurnStartProof(token string) {
	h.shareTurnProofs.delete(token)
}

func isShareClaimRoute(r *http.Request) bool {
	if r == nil {
		return false
	}
	rest, ok := strings.CutPrefix(r.URL.Path, "/api/v1/sessions/")
	if !ok {
		return false
	}
	rest, ok = strings.CutSuffix(rest, "/ownership-claim")
	if !ok || rest == "" {
		return false
	}
	parts := strings.Split(rest, "/")
	return len(parts) == 2 && parts[0] != "" && parts[1] != ""
}

func (h *Hub) admitOwnerDevice(r *http.Request) (devicewire.Caller, string, bool) {
	p, ok := r.Context().Value(principalKey{}).(principal)
	if !ok || p.ID == "" || p.Role != roleFull || h.store == nil || h.isMember() {
		return devicewire.Caller{}, "", false
	}
	auth := r.Header.Get("Authorization")
	if !strings.HasPrefix(auth, "Bearer ") || len(r.Header.Values("Authorization")) != 1 {
		return devicewire.Caller{}, "", false
	}
	hash := hashToken(strings.TrimPrefix(auth, "Bearer "))
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	token, err := h.store.DeviceTokenByHash(ctx, hash)
	if err != nil || token == nil || token.ID != p.ID || token.Role != roleFull || token.Kind == "link" {
		return devicewire.Caller{}, "", false
	}
	s := h.ownerAuthStore()
	if s == nil {
		return devicewire.Caller{}, "", false
	}
	binding, release, err := s.AdmitOwner(ctx, h.hubID(), hash)
	if err != nil || binding.Subject == nil || *binding.Subject == "" || binding.Revision < 1 {
		if release != nil {
			release()
		}
		return devicewire.Caller{}, "", false
	}
	release()
	return devicewire.Caller{
		Kind:            devicewire.CallerKindDevice,
		Issuer:          h.hubID(),
		CredentialID:    devicewire.CredentialID(binding.CredentialID),
		OwnerSubject:    *binding.Subject,
		BindingRevision: binding.Revision,
		AdmissionID:     devicewire.AdmissionID(rand.Text()),
	}, hash, true
}

func (h *Hub) verifyShareDelegation(ctx context.Context, managerID, machineID string, req devicewire.ShareDelegationRequest) devicewire.ShareVerifyDelegationResult {
	var zero devicewire.ShareVerifyDelegationResult
	if h.isMember() || managerID == "" || machineID == "" || h.machineOwner(machineID) != managerID || h.machineUntrusted(machineID) || h.localMachine(machineID) == nil {
		return zero
	}
	if req.Kind != devicewire.ShareDelegationTurnCandidate || req.Token == "" || req.ConversationMachine == "" || req.ConversationSession == "" || req.ClientMsgID == "" {
		return zero
	}
	delStore := h.shareDelegationStore()
	routeStore := h.shareRoutingStore()
	issuer := h.hubID()
	if delStore == nil || routeStore == nil || issuer == "" {
		return zero
	}
	ident, ok, err := delStore.VerifyShareDelegationTurn(
		ctx,
		req.Token,
		managerID,
		string(req.ConversationMachine),
		string(req.ConversationSession),
		string(req.ClientMsgID),
		issuer,
	)
	if err != nil || !ok {
		return zero
	}
	route, err := routeStore.ShareRouting(ctx, issuer, machineID, managerID)
	if err != nil {
		return zero
	}
	return devicewire.ShareVerifyDelegationResult{
		Verified: true,
		Caller: devicewire.Caller{
			Kind:            devicewire.CallerKindDevice,
			Issuer:          ident.Issuer,
			CredentialID:    devicewire.CredentialID(ident.CredentialID),
			OwnerSubject:    ident.OwnerSubject,
			BindingRevision: ident.BindingRevision,
			AdmissionID:     devicewire.AdmissionID(ident.AdmissionID),
		},
		Authority: route.Authority,
		Mode:      devicewire.ShareCreationCandidate,
	}
}

func rawParamsHaveResume(raw json.RawMessage) bool {
	if len(raw) == 0 {
		return false
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	tok, err := dec.Token()
	if err != nil {
		return true
	}
	delim, ok := tok.(json.Delim)
	if !ok || delim != '{' {
		return true
	}
	for dec.More() {
		ktok, err := dec.Token()
		if err != nil {
			return true
		}
		key, ok := ktok.(string)
		if !ok {
			return true
		}
		var val json.RawMessage
		if err := dec.Decode(&val); err != nil {
			return true
		}
		if strings.EqualFold(key, "resume_session_id") {
			var resume string
			if err := json.Unmarshal(val, &resume); err != nil || resume != "" {
				return true
			}
		}
	}
	return false
}

func (h *Hub) busShareBindTurn(ctx context.Context, c *busConn, p assistantwire.ShareBindTurnParams) (assistantwire.ShareBindTurnResult, error) {
	var zero assistantwire.ShareBindTurnResult
	if h.isMember() || c == nil || c.ident.ID == "" || p.Proof == "" || p.ConversationMachine == "" || p.ConversationSession == "" || p.ClientMsgID == "" {
		return zero, nil
	}
	entry, ok := h.shareTurnProofs.consume(p.Proof, c.ident.ID)
	if !ok {
		return zero, nil
	}
	authStore := h.ownerAuthStore()
	delStore := h.shareDelegationStore()
	issuer := h.hubID()
	if authStore == nil || delStore == nil || issuer == "" || entry.caller.Issuer != issuer {
		return zero, nil
	}
	binding, release, err := authStore.AdmitOwner(ctx, issuer, entry.tokenHash)
	if err != nil {
		return zero, nil
	}
	release()
	if binding.Subject == nil || binding.CredentialID != string(entry.caller.CredentialID) ||
		*binding.Subject != entry.caller.OwnerSubject || binding.Revision != entry.caller.BindingRevision {
		return zero, nil
	}
	rawTok := rand.Text() + rand.Text()
	err = delStore.PutShareDelegationTurn(ctx, rawTok, db.ShareDelegationTurn{
		ManagerID:           c.ident.ID,
		ConversationMachine: string(p.ConversationMachine),
		ConversationSession: string(p.ConversationSession),
		ClientMsgID:         string(p.ClientMsgID),
		Issuer:              entry.caller.Issuer,
		CredentialID:        string(entry.caller.CredentialID),
		OwnerSubject:        entry.caller.OwnerSubject,
		BindingRevision:     entry.caller.BindingRevision,
		AdmissionID:         string(entry.caller.AdmissionID),
		MaxClaims:           shareDelegationMaxClaims,
		ExpiresAt:           time.Now().UTC().Add(shareDelegationTurnTTL),
	})
	if err != nil {
		return zero, nil
	}
	return assistantwire.ShareBindTurnResult{
		Bound:  true,
		Token:  rawTok,
		Caller: entry.caller,
	}, nil
}

func (h *Hub) busShareVerifyDelegation(ctx context.Context, c *busConn, p devicewire.ShareVerifyDelegationParams) (devicewire.ShareVerifyDelegationResult, error) {
	if c == nil || c.ident.ID == "" {
		return devicewire.ShareVerifyDelegationResult{}, nil
	}
	return h.verifyShareDelegation(ctx, c.ident.ID, string(p.MachineID), p.Delegation), nil
}

func init() {
	handleTypedBus(assistantwire.ShareBindTurnMethod, "invalid share turn bind: ", (*Hub).busShareBindTurn)
	handleTypedBus(devicewire.ShareVerifyDelegationMethod, "invalid share delegation verify: ", (*Hub).busShareVerifyDelegation)
}
