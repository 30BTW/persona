package outboundcomposeadapt

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/outboundcompose"
	"github.com/nwverse/persona/server/internal/outboundhookwire"
	"pgregory.net/rapid"
)

// bridgeOwnershipState is the independent per-domain oracle for one sequence.
type bridgeOwnershipState struct {
	publicID   string
	storageKey string
	granted    bool
	switchOn   bool
	mode       outboundcompose.Mode
	legacyPin  bool
	userSlot   bool
	done       bool
}

func (s bridgeOwnershipState) targetKey() string {
	return modeBridgeModelKey(assistantwire.ExtensionPurposePrefix + s.storageKey)
}

func (s bridgeOwnershipState) eligible() bool {
	return s.granted && s.switchOn && modeBridgeActive(s.mode.String())
}

// TestModeBridgeOwnershipRapid randomizes public ids, stable storage keys,
// model grants, runtime switches, modes, explicit legacy pins, user slots,
// transient read/apply faults and process restart. It asserts that only the
// owner's own model slot and its independent domain sentinel can change, that
// grants and switches gate migration, and that a completed domain is never
// rewritten after restart.
func TestModeBridgeOwnershipRapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		// The legacy model record is one shared key read by both domains, so
		// its explicit/inherited nature is drawn once per iteration.
		legacyPin := rapid.Bool().Draw(rt, "legacy-pin")
		domains := []string{ModeBridgeDomainCompose, ModeBridgeDomainDoc}
		states := map[string]*bridgeOwnershipState{}
		contributors := make([]outboundhookwire.Contributor, 0, len(domains))
		switchOn := map[string]bool{}

		for _, domain := range domains {
			id := rapid.StringMatching(`[a-z0-9-]{3,16}`).Draw(rt, "id-"+domain)
			storage := id
			if rapid.Bool().Draw(rt, "renamed-"+domain) {
				storage = rapid.StringMatching(`[a-z0-9-]{3,16}`).Draw(rt, "storage-"+domain)
			}
			granted := rapid.Bool().Draw(rt, "granted-"+domain)
			switchOn[id] = rapid.Bool().Draw(rt, "switch-"+domain)
			mode := []outboundcompose.Mode{
				outboundcompose.ModeOff, outboundcompose.ModeShadow, outboundcompose.ModeEnforce,
			}[rapid.IntRange(0, 2).Draw(rt, "mode-"+domain)]
			userSlot := rapid.Bool().Draw(rt, "user-slot-"+domain)
			states[domain] = &bridgeOwnershipState{
				publicID: id, storageKey: storage, granted: granted, switchOn: switchOn[id],
				mode: mode, legacyPin: legacyPin, userSlot: userSlot,
			}
			contributors = append(contributors, outboundhookwire.Contributor{
				ID:            outboundhookwire.ContributorID(id),
				StorageKey:    outboundhookwire.ContributorID(storage),
				Surfaces:      []outboundhookwire.Surface{modeBridgeSurface(domain)},
				ModelsGranted: granted,
			})
		}

		kv := newBridgeKV()
		legacyRaw := json.RawMessage(`{"revision":1,"binding":{"provider":"launcher.x","model":"m-x","effort":"high"}}`)
		if legacyPin {
			if err := kv.PutSettingIfUnset(context.Background(), legacyComposeModelKey, legacyRaw); err != nil {
				t.Fatal(err)
			}
		} else {
			// An inherited binding record: present but without explicit pin.
			inherited := json.RawMessage(`{"revision":1,"binding":{}}`)
			if err := kv.PutSettingIfUnset(context.Background(), legacyComposeModelKey, inherited); err != nil {
				t.Fatal(err)
			}
		}
		userValue := json.RawMessage(`{"revision":9,"binding":{"model":"user-model"}}`)
		for _, domain := range domains {
			s := states[domain]
			if s.userSlot {
				if err := kv.PutSettingIfUnset(context.Background(), s.targetKey(), userValue); err != nil {
					t.Fatal(err)
				}
			}
		}

		src := &bridgeContributorSource{contributors: contributors}
		predicate := func(id string) bool { return switchOn[id] }
		build := func() *Component {
			sh := newStubHost(t)
			sh.mode = states[ModeBridgeDomainCompose].mode
			host := &bridgeHost{stubHost: sh, kv: kv, docMode: states[ModeBridgeDomainDoc].mode}
			return New(host, WithDocPolicy(host), WithHookProviders(src), WithModuleSwitchOn(predicate))
		}
		comp := build()

		snapshotKeys := func() map[string]json.RawMessage {
			out := map[string]json.RawMessage{}
			for key := range kv.settings {
				out[key] = append(json.RawMessage(nil), kv.settings[key]...)
			}
			return out
		}
		assertState := func(label string) {
			t.Helper()
			for _, domain := range domains {
				s := states[domain]
				sentinel := modeBridgeSentinelKey(domain)
				wantSentinel := s.done
				if got := kv.raw(sentinel) != nil; got != wantSentinel {
					rt.Fatalf("%s: domain %s sentinel present=%v want %v", label, domain, got, wantSentinel)
				}
				_, hasSlot := kv.settings[s.targetKey()]
				wantSlot := s.userSlot || (s.done && s.legacyPin)
				if hasSlot != wantSlot {
					rt.Fatalf("%s: domain %s slot present=%v want %v (done=%v user=%v legacy=%v)",
						label, domain, hasSlot, wantSlot, s.done, s.userSlot, s.legacyPin)
				}
				if s.userSlot {
					if got := kv.raw(s.targetKey()); string(got) != string(userValue) {
						rt.Fatalf("%s: user slot overwritten: %s", label, got)
					}
				} else if s.done && s.legacyPin {
					if got := kv.raw(s.targetKey()); string(got) != string(legacyRaw) {
						rt.Fatalf("%s: seeded slot = %s, want legacy pin", label, got)
					}
				}
			}
		}
		markEligible := func() {
			for _, domain := range domains {
				s := states[domain]
				if s.eligible() {
					s.done = true
				}
			}
		}

		// Phase 1: transient sentinel read faults for every domain must stop
		// writes and leave both markers incomplete.
		kv.readFailKeys = map[string]bool{
			modeBridgeSentinelKey(ModeBridgeDomainCompose): true,
			modeBridgeSentinelKey(ModeBridgeDomainDoc):     true,
		}
		before := kv.putCount()
		comp.runModeBridge(context.Background())
		if kv.putCount() != before {
			rt.Fatal("sentinel read faults must stop all bridge writes")
		}
		kv.readFailKeys = nil
		assertState("after read fault")

		// Phase 2: a transient apply fault completes neither domain.
		kv.putErr = errors.New("transient apply failure")
		comp.runModeBridge(context.Background())
		kv.putErr = nil
		assertState("after apply fault")

		// Phase 3: a clean run migrates every currently eligible domain.
		comp.runModeBridge(context.Background())
		markEligible()
		assertState("after clean run")

		// Phase 4: random mode/switch changes. Completed domains must not be
		// rewritten; newly eligible ones may complete.
		for _, domain := range domains {
			s := states[domain]
			s.mode = []outboundcompose.Mode{
				outboundcompose.ModeOff, outboundcompose.ModeShadow, outboundcompose.ModeEnforce,
			}[rapid.IntRange(0, 2).Draw(rt, "mode2-"+domain)]
			s.switchOn = rapid.Bool().Draw(rt, "switch2-"+domain)
			switchOn[s.publicID] = s.switchOn
		}
		comp2 := build()
		comp2.runModeBridge(context.Background())
		markEligible()
		assertState("after mutation run")

		// Phase 5: restart with a fresh component (in-memory markers reset) but
		// the same durable store. Completed domains produce no new writes and
		// their values stay identical; only incomplete eligible domains may
		// write.
		beforeRestart := snapshotKeys()
		comp3 := build()
		comp3.runModeBridge(context.Background())
		markEligible()
		assertState("after restart")
		for key, value := range beforeRestart {
			if got := kv.raw(key); string(got) != string(value) {
				rt.Fatalf("restart changed existing key %s", key)
			}
		}

		// Every created key belongs to one of the two owners or their sentinels;
		// the legacy pin is never rewritten by the bridge.
		allowed := map[string]bool{legacyComposeModelKey: true}
		for _, domain := range domains {
			s := states[domain]
			allowed[s.targetKey()] = true
			allowed[modeBridgeSentinelKey(domain)] = true
		}
		for key := range kv.settings {
			if !allowed[key] {
				rt.Fatalf("bridge touched unexpected key %q", key)
			}
		}
	})
}

func modeBridgeSurface(domain string) outboundhookwire.Surface {
	if domain == ModeBridgeDomainDoc {
		return outboundhookwire.SurfaceDocument
	}
	return outboundhookwire.SurfaceMessage
}
