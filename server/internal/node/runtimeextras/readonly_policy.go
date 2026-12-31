package runtimeextras

import (
	"github.com/nwverse/persona/server/internal/proto"
)

// CollectReadonlySessionIDs aggregates a call session with its child parent, persisted state parent, row parent and
// asking/assistant context.
func CollectReadonlySessionIDs(id string, row proto.Session, hasRow, stateAvailable bool, stateParent string,
	rowOf func(string) (proto.Session, bool), isAssistant func(string) bool, validID func(string) bool,
) []string {
	if id == "" {
		return nil
	}
	ids := make([]string, 0, 6)
	add := func(value string) {
		if value == "" {
			return
		}
		for _, existing := range ids {
			if existing == value {
				return
			}
		}
		ids = append(ids, value)
	}
	add(id)
	if parent, _, ok := SplitChild(id, validID); ok {
		add(parent)
	}
	if stateAvailable {
		add(stateParent)
	}
	if hasRow {
		add(row.ParentSessionID)
		add(row.AskingParentSessionID())
	}
	if rowOf != nil && isAssistant != nil {
		assistantSID, _, _, _, parentSID := ResolveAskAssistantContext(
			id, row, hasRow, stateAvailable, validID, rowOf, isAssistant,
		)
		add(parentSID)
		add(assistantSID)
	}
	return ids
}

// CollectTrustedSandboxSessionIDs returns only IDs whose OS-sandbox evidence may be inherited: the session itself,
// the node-verifiable parent encoded by a "<parent>@<child>" id, and the parent persisted in durable state. A
// runtime-reported row parent or asking parent is deliberately excluded because the runtime can attach an unrelated
// standalone row to a protected session; its claim must not reuse that session's sandbox exemption.
func CollectTrustedSandboxSessionIDs(id string, stateAvailable bool, stateParent string,
	validID func(string) bool,
) []string {
	if id == "" {
		return nil
	}
	ids := []string{id}
	add := func(value string) {
		if value == "" {
			return
		}
		for _, existing := range ids {
			if existing == value {
				return
			}
		}
		ids = append(ids, value)
	}
	if parent, _, ok := SplitChild(id, validID); ok {
		add(parent)
	}
	if stateAvailable {
		add(stateParent)
	}
	return ids
}

// AggregateReadonlyBindings merges the sticky runtime bindings, dispatch marks and working directories of a session
// and its parent/assistant aliases.
func AggregateReadonlyBindings(ids []string, lookup func(id string) (runtimeID string, sandbox, dispatch bool, cwd string, ok bool),
) (runtimeID string, persistedSandbox bool, dispatch bool, cwd string, conflict bool) {
	seen := map[string]bool{}
	for _, id := range ids {
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		boundID, sandbox, boundDispatch, boundCwd, ok := lookup(id)
		if !ok {
			continue
		}
		if boundID != "" {
			switch {
			case runtimeID == "":
				runtimeID = boundID
				persistedSandbox = sandbox
			case runtimeID != boundID:
				conflict = true
			default:
				persistedSandbox = persistedSandbox && sandbox
			}
		}
		if boundDispatch {
			dispatch = true
		}
		if cwd == "" {
			cwd = boundCwd
		}
	}
	return runtimeID, persistedSandbox, dispatch, cwd, conflict
}

// FirstReadonlyLauncher returns the first non-empty launcher among the ids.
func FirstReadonlyLauncher(ids []string, lookup func(id string) (string, bool)) string {
	for _, id := range ids {
		if launcher, ok := lookup(id); ok && launcher != "" {
			return launcher
		}
	}
	return ""
}

// ReadonlyResumeBindingAllowed checks a sticky binding against the connection that currently owns or hosts it.
func ReadonlyResumeBindingAllowed(enforcedRuntime, currentRuntime, currentAgent, ownerRuntime string, ownerKnown bool,
	persistedSandbox, connSandboxSent, launcherSupported, engine, agyPane bool,
) bool {
	if enforcedRuntime == "" {
		return true
	}
	if agyPane {
		return false
	}
	if ownerKnown && ownerRuntime != enforcedRuntime {
		return false
	}
	if !ownerKnown && currentRuntime != enforcedRuntime {
		return false
	}
	if engine {
		return false
	}
	if persistedSandbox != (currentAgent == agyAgentID) {
		return false
	}
	if persistedSandbox && (!connSandboxSent || !launcherSupported) {
		return false
	}
	return launcherSupported
}

// ReadonlyResumeStartAllowed checks the launcher and current binding immediately before resume dispatch.
func ReadonlyResumeStartAllowed(launcherKnown, canStart, engine, hasBinding, bindingMatches,
	sandboxConsistent, launcherSupported bool,
) bool {
	if !launcherKnown || !canStart {
		return false
	}
	if engine && !hasBinding {
		return true
	}
	if hasBinding {
		return bindingMatches && sandboxConsistent && launcherSupported
	}
	return launcherSupported
}

// VerifyReadonlyCallDecision evaluates the current connection and persisted binding for a send or modes call.
func VerifyReadonlyCallDecision(pending, generationStale bool, hasBinding, bindingMatches, sandboxBound,
	currentAgy, connSandboxSent, launcherSupported bool,
) bool {
	if pending || generationStale {
		return false
	}
	if hasBinding {
		if !bindingMatches {
			return false
		}
		if sandboxBound {
			return currentAgy && connSandboxSent && launcherSupported
		}
		if currentAgy {
			return false
		}
	}
	return launcherSupported
}

// AnyOtherConnHasSession reports whether a connection other than self that passes skip reports id.
// The has callback takes the connection lock in the registry's b.mu -> conn.mu order.
func AnyOtherConnHasSession[K comparable, C comparable](conns map[K]C, self C, id string,
	skip func(C) bool, has func(C, string) bool,
) bool {
	for _, other := range conns {
		if other == self || skip(other) {
			continue
		}
		if has(other, id) {
			return true
		}
	}
	return false
}

// DesktopClaimPeers counts listed desktop peers other than from and whether the self peer matches expectGen.
func DesktopClaimPeers[P, C any](peers []P, self C, from C, same func(P, C) bool,
	genOf func(P) uint64, expectGen uint64,
) (other int, matched bool) {
	for _, peer := range peers {
		if any(from) != nil && same(peer, from) {
			continue
		}
		other++
		if same(peer, self) && genOf(peer) == expectGen {
			matched = true
		}
	}
	return other, matched
}

// AnyBlockedID reports whether blocked accepts any non-empty id.
func AnyBlockedID(ids []string, blocked func(string) bool) bool {
	for _, id := range ids {
		if id != "" && blocked(id) {
			return true
		}
	}
	return false
}

// ReadonlyStartWindowAllowed is the lock-held recheck performed immediately before registering a read-only start
// window. Every fact is read by the caller while the registry lock is held or through lock-ordered accessors.
func ReadonlyStartWindowAllowed(profileGen, capGen, expectProfile, expectCap uint64, pending, conflict bool,
	boundRT string, runtimeMatch, startSandbox, boundSandbox, wantSandbox, sandboxSent, ownerOther bool,
	curLauncher, requestedLauncher string, launcherSupported bool,
) bool {
	if profileGen != expectProfile || capGen != expectCap || pending || conflict || ownerOther {
		return false
	}
	if boundRT == "" {
		return true
	}
	if !runtimeMatch || boundSandbox != wantSandbox || (wantSandbox && (!sandboxSent || !startSandbox)) {
		return false
	}
	if curLauncher != "" && requestedLauncher != "" && requestedLauncher != curLauncher {
		return false
	}
	return launcherSupported
}

// AppendUniqueNonEmpty copies base and appends non-empty extras that are not already present.
func AppendUniqueNonEmpty(base []string, extra ...string) []string {
	out := append([]string{}, base...)
	for _, id := range extra {
		if id == "" {
			continue
		}
		exists := false
		for _, existing := range out {
			if existing == id {
				exists = true
				break
			}
		}
		if !exists {
			out = append(out, id)
		}
	}
	return out
}

// AppendTrustedSessionIDs appends trusted sandbox IDs collected for each seed.
func AppendTrustedSessionIDs(base []string, collect func(string) []string, seeds ...string) []string {
	out := AppendUniqueNonEmpty(base)
	for _, seed := range seeds {
		out = AppendUniqueNonEmpty(out, collect(seed)...)
	}
	return out
}

// OtherOwner reports whether any ID has an owner different from self.
func OtherOwner[C any](owners map[string]*C, self *C, ids ...string) bool {
	for _, id := range ids {
		if id != "" && owners[id] != nil && owners[id] != self {
			return true
		}
	}
	return false
}

// PlainStartAllowed rechecks a plain start after its registry lock callback starts.
func PlainStartAllowed(profileGen, capGen, expectProfile, expectCap uint64,
	pending func(...string) bool,
	binding func(...string) (string, bool, bool, string, bool),
	ids []string, allowDispatchRO bool,
	collectTrusted func(string) []string, seeds ...string,
) bool {
	trustedIDs := AppendTrustedSessionIDs(nil, collectTrusted, seeds...)
	if profileGen != expectProfile || capGen != expectCap || pending(trustedIDs...) {
		return false
	}
	rt, _, dispatch, _, conflict := binding(ids...)
	trustedRT, _, trustedDispatch, _, trustedConflict := binding(trustedIDs...)
	return !conflict && !trustedConflict && rt == "" && trustedRT == "" &&
		(allowDispatchRO || (!dispatch && !trustedDispatch))
}

// ReadonlyStartWindowForIDs aggregates current trusted IDs and checks a readonly start window.
func ReadonlyStartWindowForIDs(profileGen, capGen, expectProfile, expectCap uint64,
	pending func(...string) bool,
	binding func(...string) (string, bool, bool, string, bool),
	launcherFor func([]string) string,
	collectTrusted func(string) []string,
	baseIDs []string, checkIDs []string,
	selfRuntimeID string, startSandbox, wantSandbox, sandboxSent bool,
	ownerOther bool, requestedLauncher string, launcherSupported bool,
) bool {
	ids := AppendTrustedSessionIDs(baseIDs, collectTrusted, checkIDs...)
	curRT, curSandbox, _, _, conflict := binding(ids...)
	return ReadonlyStartWindowAllowed(
		profileGen, capGen, expectProfile, expectCap, pending(ids...), conflict,
		curRT, curRT == selfRuntimeID, startSandbox, curSandbox, wantSandbox, sandboxSent, ownerOther,
		launcherFor(ids), requestedLauncher, launcherSupported,
	)
}
