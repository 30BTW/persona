package outboundcomposeadapt

// Rapid independent-oracle property tests for the extracted airlock state
// kernel, anonymous FunnelEvent vocabulary, per-domain mode bridge, doc write
// ledger and URL truncation guard privacy boundaries (Refs #40625).
//
// Deterministic witnesses run outside rapid.Check and only touch witnessHits.
// Inside rapid.Check, genHits is incremented only by rapid.Draw choices or
// actual production branch results; both maps are checked fail-hard.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/outboundcompose"
	"github.com/nwverse/persona/server/internal/visiblewrite"
	"pgregory.net/rapid"
)

type rapidTB interface {
	Fatalf(format string, args ...any)
}

func rapidRequireBranchHits(t *testing.T, hits map[string]int, names []string) {
	t.Helper()
	// Under -short rapid runs fewer examples; deterministic witnesses still
	// cover the key branches and the default run stays fail-hard.
	if testing.Short() {
		return
	}
	var missing []string
	for _, name := range names {
		if hits[name] == 0 {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		t.Fatalf("generator branches never executed: %v (all hits: %v)", missing, hits)
	}
}

func rapidRequireWitnessHits(t *testing.T, hits map[string]int, names []string) {
	t.Helper()
	var missing []string
	for _, name := range names {
		if hits[name] == 0 {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		t.Fatalf("deterministic witness branches never executed: %v (all hits: %v)", missing, hits)
	}
}

// --- Independent closed vocabularies ---------------------------------------

func rapidClosedCheckers() map[string]bool {
	return map[string]bool{
		"voice_lint": true, "visible_write": true, "outbound_hook": true, "compose": true,
	}
}

func rapidClosedStages() map[string]bool {
	return map[string]bool{
		"eligible": true, "invoked": true, "applied": true,
		"skipped": true, "failed": true, "platform_receipt": true,
	}
}

func rapidClosedReasons() map[string]bool {
	return map[string]bool{
		"mode_off": true, "bot_identity": true, "owner_authored": true,
		"fast_path_standing": true, "fast_path_composite": true, "fast_path_delegated": true,
		"privacy_blocked": true, "self_chat": true, "no_provider": true,
		"timeout": true, "airlock_rejected": true, "provider_error": true,
		"empty_candidate": true, "already_delivered": true, "refused": true,
		"unavailable": true, "sent": true, "unknown": true,
	}
}

func rapidClosedEvents() map[string]bool {
	return map[string]bool{
		"none":                        true,
		"compose/skipped/no_provider": true, "compose/skipped/owner_authored": true,
		"compose/skipped/bot_identity": true, "compose/skipped/fast_path_standing": true,
		"compose/skipped/fast_path_composite": true, "compose/skipped/fast_path_delegated": true,
		"compose/skipped/privacy_blocked": true, "compose/skipped/self_chat": true,
		"compose/skipped/empty_candidate": true, "compose/skipped/unknown": true,
		"compose/invoked": true, "compose/applied": true,
		"compose/failed/timeout": true, "compose/failed/provider_error": true,
		"compose/failed/airlock_rejected": true, "compose/failed/empty_candidate": true,
	}
}

func rapidClosedChannels() map[string]bool {
	return map[string]bool{
		"generic": true, "im": true, "email": true, "document": true,
		"code_review": true, "reply": true, "web_publish": true,
	}
}

func rapidClosedOrigins() map[string]bool {
	return map[string]bool{"": true, "main": true, "leader": true, "inbox_agent": true, "desktop": true, "api": true}
}

func rapidClosedIdentities() map[string]bool {
	return map[string]bool{"": true, "user": true, "bot": true, "unknown": true}
}

func rapidClosedModes() map[string]bool {
	return map[string]bool{"": true, "off": true, "shadow": true, "enforce": true, "advisory": true, "strict": true}
}

func rapidClosedSanitizedCode(code string) bool {
	if code == "" || len(code) > 80 {
		return false
	}
	hasLetter := false
	for i := 0; i < len(code); i++ {
		c := code[i]
		switch {
		case c >= 'a' && c <= 'z':
			hasLetter = true
		case c >= 'A' && c <= 'Z':
			hasLetter = true
		case c >= '0' && c <= '9':
		case c == '.' || c == '_' || c == '-' || c == ':':
		default:
			return false
		}
	}
	return hasLetter && !strings.HasPrefix(strings.ToLower(code), "obe_")
}

// --- Route kernel transitions ----------------------------------------------

func rapidRouteScenario(t rapidTB, hits map[string]int, scenario string) {
	var sinkRecs []airlockTraceRecord
	sink := func(rec airlockTraceRecord) { sinkRecs = append(sinkRecs, rec) }
	var s airlockRouteState
	var specs []airlockFunnelSpec
	var wantAction, wantLastEvent string
	wantAdopted := false
	wantSpecs := 0

	switch scenario {
	case "off":
		s = newAirlockRouteState(true)
		s, specs = s.nonEnforceSkip(airlockRouteModeOff, sink)
		wantAction = "RouteOffSkip"
		wantLastEvent = "none"
	case "shadow":
		s = newAirlockRouteState(true)
		s, specs = s.nonEnforceSkip(airlockRouteModeShadow, sink)
		wantAction = "RouteShadowSkip"
		wantLastEvent = "none"
	case "dispatcher_missing":
		s = newAirlockRouteState(false)
		s, specs = s.dispatcherMissing(sink)
		wantAction = "DispatcherMissing"
		wantSpecs = 1
		wantLastEvent = "compose/skipped/no_provider"
	case "no_provider":
		s = newAirlockRouteState(true)
		s = s.eligibilityPass(sink)
		s, specs = s.dispatchNoProvider(sink)
		wantAction = "DispatchNoProvider"
		wantSpecs = 2
		wantLastEvent = "compose/skipped/no_provider"
	case "timeout":
		s = newAirlockRouteState(true)
		s = s.eligibilityPass(sink)
		s, specs = s.dispatchTimeout(sink)
		wantAction = "DispatchTimeout"
		wantSpecs = 4
		wantLastEvent = "compose/failed/timeout"
	case "provider_error":
		s = newAirlockRouteState(true)
		s = s.eligibilityPass(sink)
		s, specs = s.dispatchProviderError(sink)
		wantAction = "DispatchProviderError"
		wantSpecs = 4
		wantLastEvent = "compose/failed/provider_error"
	case "screen_empty":
		s = newAirlockRouteState(true)
		s = s.eligibilityPass(sink)
		var dispatchSpecs []airlockFunnelSpec
		s, dispatchSpecs = s.dispatchCandidates(0, sink)
		s, specs = s.screenEmptyCandidate(sink)
		specs = append(dispatchSpecs, specs...)
		wantAction = "ScreenEmptyCandidate"
		wantSpecs = 3
		wantLastEvent = "compose/failed/empty_candidate"
	case "screen_adopt":
		s = newAirlockRouteState(true)
		s = s.eligibilityPass(sink)
		var dispatchSpecs []airlockFunnelSpec
		s, dispatchSpecs = s.dispatchCandidates(1, sink)
		s, specs = s.screenAdopt(sink)
		specs = append(dispatchSpecs, specs...)
		wantAction = "ScreenAdopt"
		wantSpecs = 4
		wantLastEvent = "compose/applied"
		wantAdopted = true
	case "screen_reject":
		s = newAirlockRouteState(true)
		s = s.eligibilityPass(sink)
		var dispatchSpecs []airlockFunnelSpec
		s, dispatchSpecs = s.dispatchCandidates(2, sink)
		s, specs = s.screenReject("raw_native_tag", 1, []string{"raw_native_tag"}, sink)
		specs = append(dispatchSpecs, specs...)
		wantAction = "ScreenReject"
		wantSpecs = 3
		wantLastEvent = "compose/failed/airlock_rejected"
	default:
		t.Fatalf("unknown scenario %q", scenario)
	}

	if len(sinkRecs) == 0 {
		t.Fatalf("%s emitted no trace snapshots", scenario)
	}
	last := sinkRecs[len(sinkRecs)-1]
	if last.Route == nil || last.Action != wantAction {
		t.Fatalf("%s last trace = %+v, want route action %s", scenario, last, wantAction)
	}
	if *last.Route != s.snapshot() {
		t.Fatalf("%s trace snapshot = %+v, state snapshot = %+v", scenario, *last.Route, s.snapshot())
	}
	if s.routeStage != airlockStageTerminal {
		t.Fatalf("%s routeStage = %q, want terminal", scenario, s.routeStage)
	}
	if wantAdopted {
		if !s.adopted || s.frozenBaseline || s.terminal != airlockTerminalAdopted ||
			s.airlock != airlockScreenAdopted || s.candidateCount == 0 {
			t.Fatalf("%s adopted oracle failed: %+v", scenario, s)
		}
	} else {
		if s.adopted || !s.frozenBaseline || s.terminal != airlockTerminalFrozenBaseline {
			t.Fatalf("%s frozen-baseline oracle failed: %+v", scenario, s)
		}
	}
	if s.legacyConsulted {
		t.Fatalf("%s enforced route consulted the legacy model", scenario)
	}
	if s.rawLeak {
		t.Fatalf("%s anonymous event leaked raw data", scenario)
	}
	if s.lastEvent != wantLastEvent || !rapidClosedEvents()[s.lastEvent] {
		t.Fatalf("%s lastEvent = %q, want %q", scenario, s.lastEvent, wantLastEvent)
	}
	if len(specs) != wantSpecs {
		t.Fatalf("%s emitted %d funnel specs, want %d", scenario, len(specs), wantSpecs)
	}
	for _, spec := range specs {
		if !rapidClosedCheckers()[spec.Checker] || !rapidClosedStages()[spec.Stage] {
			t.Fatalf("%s funnel spec has non-closed checker/stage: %+v", scenario, spec)
		}
		if spec.Reason != "" && !rapidClosedReasons()[spec.Reason] {
			t.Fatalf("%s funnel spec has non-closed reason: %+v", scenario, spec)
		}
		for _, code := range spec.FindingsCodes {
			if !rapidClosedSanitizedCode(code) {
				t.Fatalf("%s funnel spec has unsafe finding code %q", scenario, code)
			}
		}
	}
	switch scenario {
	case "screen_empty":
		if s.airlock != airlockScreenEmpty || s.rejectCode != "empty_candidate" || s.candidateCount != 0 {
			t.Fatalf("screen_empty state = %+v", s)
		}
	case "screen_reject":
		if s.airlock != airlockScreenRejected || s.rejectCode != "raw_native_tag" {
			t.Fatalf("screen_reject state = %+v", s)
		}
	}

	hits["scenario:"+scenario]++
	if s.adopted {
		hits["terminal_adopted"]++
	} else {
		hits["terminal_frozen"]++
	}
	if len(specs) > 0 {
		hits["emitted_events"]++
	} else {
		hits["no_events"]++
	}
	switch s.airlock {
	case airlockScreenAdopted:
		hits["screen_adopted"]++
	case airlockScreenRejected:
		hits["screen_rejected"]++
	case airlockScreenEmpty:
		hits["screen_empty"]++
	}
}

func TestRapidAirlockRouteTerminalInvariants(t *testing.T) {
	scenarios := []string{
		"off", "shadow", "dispatcher_missing", "no_provider", "timeout",
		"provider_error", "screen_empty", "screen_adopt", "screen_reject",
	}
	required := []string{
		"scenario:off", "scenario:shadow", "scenario:dispatcher_missing",
		"scenario:no_provider", "scenario:timeout", "scenario:provider_error",
		"scenario:screen_empty", "scenario:screen_adopt", "scenario:screen_reject",
		"terminal_adopted", "terminal_frozen", "emitted_events", "no_events",
		"screen_adopted", "screen_rejected", "screen_empty",
	}
	witnessHits := map[string]int{}
	for _, scenario := range scenarios {
		rapidRouteScenario(t, witnessHits, scenario)
	}
	rapidRequireWitnessHits(t, witnessHits, required)

	genHits := map[string]int{}
	rapid.Check(t, func(rt *rapid.T) {
		reps := rapid.IntRange(1, 3).Draw(rt, "reps")
		for i := 0; i < reps; i++ {
			scenario := scenarios[rapid.IntRange(0, len(scenarios)-1).Draw(rt, fmt.Sprintf("scenario%d", i))]
			rapidRouteScenario(rt, genHits, scenario)
		}
	})
	rapidRequireBranchHits(t, genHits, required)
}

func rapidEligibilityOracle(token string) (state, event string) {
	switch token {
	case "owner_authored":
		return airlockEligibilityOwnerAuthored, "compose/skipped/owner_authored"
	case "bot_identity":
		return airlockEligibilityBotIdentity, "compose/skipped/bot_identity"
	case "fast_path_standing":
		return airlockEligibilityFastPathStanding, "compose/skipped/fast_path_standing"
	case "fast_path_composite":
		return airlockEligibilityFastPathComposite, "compose/skipped/fast_path_composite"
	case "fast_path_delegated":
		return airlockEligibilityFastPathDelegated, "compose/skipped/fast_path_delegated"
	case "privacy_blocked":
		return airlockEligibilityPrivacyBlocked, "compose/skipped/privacy_blocked"
	case "self_chat":
		return airlockEligibilitySelfChat, "compose/skipped/self_chat"
	case "empty_candidate":
		return airlockEligibilityEmptyCandidate, "compose/skipped/empty_candidate"
	default:
		return airlockEligibilityUnknown, "compose/skipped/unknown"
	}
}

func rapidEligibilityCheck(t rapidTB, hits map[string]int, token string) {
	var sinkRecs []airlockTraceRecord
	sink := func(rec airlockTraceRecord) { sinkRecs = append(sinkRecs, rec) }
	s := newAirlockRouteState(true)
	s, specs := s.eligibilitySkip(token, airlockFunnelModeFor(outboundcompose.ModeEnforce), sink)
	wantState, wantEvent := rapidEligibilityOracle(token)
	if s.eligibility != wantState {
		t.Fatalf("eligibilitySkip(%q) state = %q, want %q", token, s.eligibility, wantState)
	}
	if s.lastEvent != wantEvent || !rapidClosedEvents()[s.lastEvent] {
		t.Fatalf("eligibilitySkip(%q) lastEvent = %q, want %q", token, s.lastEvent, wantEvent)
	}
	if s.routeStage != airlockStageTerminal || s.terminal != airlockTerminalFrozenBaseline || !s.frozenBaseline || s.adopted {
		t.Fatalf("eligibilitySkip(%q) did not freeze baseline: %+v", token, s)
	}
	if s.legacyConsulted || s.rawLeak {
		t.Fatalf("eligibilitySkip(%q) violated anonymity: %+v", token, s)
	}
	if len(specs) != 1 || len(sinkRecs) != 1 {
		t.Fatalf("eligibilitySkip(%q) specs=%d traces=%d, want 1", token, len(specs), len(sinkRecs))
	}
	spec := specs[0]
	if spec.Checker != FunnelCheckerCompose || spec.Stage != FunnelStageSkipped || !rapidClosedReasons()[spec.Reason] {
		t.Fatalf("eligibilitySkip(%q) spec = %+v", token, spec)
	}
	if wantReason := strings.TrimPrefix(wantEvent, "compose/skipped/"); spec.Reason != wantReason {
		t.Fatalf("eligibilitySkip(%q) spec reason = %q, want %q", token, spec.Reason, wantReason)
	}
	if sinkRecs[0].Route == nil || *sinkRecs[0].Route != s.snapshot() || sinkRecs[0].Action != "EligibilitySkip" {
		t.Fatalf("eligibilitySkip(%q) trace snapshot mismatch", token)
	}
	hits["token:"+token]++
	hits["state:"+s.eligibility]++
}

func TestRapidAirlockEligibilityReasons(t *testing.T) {
	tokens := []string{
		"owner_authored", "bot_identity", "fast_path_standing", "fast_path_composite",
		"fast_path_delegated", "privacy_blocked", "self_chat", "empty_candidate",
		"unknown", "garbage",
	}
	requiredTokens := make([]string, 0, len(tokens))
	for _, token := range tokens {
		requiredTokens = append(requiredTokens, "token:"+token)
	}
	witnessHits := map[string]int{}
	for _, token := range tokens {
		rapidEligibilityCheck(t, witnessHits, token)
	}
	rapidRequireWitnessHits(t, witnessHits, requiredTokens)

	genHits := map[string]int{}
	rapid.Check(t, func(rt *rapid.T) {
		reps := rapid.IntRange(1, 3).Draw(rt, "reps")
		for i := 0; i < reps; i++ {
			token := tokens[rapid.IntRange(0, len(tokens)-1).Draw(rt, fmt.Sprintf("token%d", i))]
			rapidEligibilityCheck(rt, genHits, token)
		}
	})
	rapidRequireBranchHits(t, genHits, requiredTokens)
}

// --- FunnelEvent anonymity --------------------------------------------------

func rapidFunnelCheck(t rapidTB, hits map[string]int, checker, stage, reason, raw string, withRef bool) {
	ts := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	ev := NewFunnelEvent(checker, stage,
		WithFunnelEventID(raw),
		WithFunnelReason(reason),
		WithFunnelChannel(raw),
		WithFunnelOrigin(raw),
		WithFunnelIdentity(raw),
		WithFunnelMode(raw),
		WithFunnelFindings(3, []string{raw, "RAW PROSE", "https://evil.example.com/secret/ou_123456", "ok.code"}),
		WithFunnelHasMessageRef(withRef),
		WithFunnelLatencyMS(7),
	)
	checkerValid := rapidClosedCheckers()[checker]
	stageValid := rapidClosedStages()[stage]
	if checkerValid && stageValid {
		if !ev.Valid() {
			t.Fatalf("valid checker/stage produced invalid event: %q/%q", checker, stage)
		}
		wire, ok := ev.toWire(ts)
		if !ok {
			t.Fatalf("valid event dropped by toWire: %q/%q", checker, stage)
		}
		if !rapidClosedCheckers()[wire.Checker] || !rapidClosedStages()[wire.Stage] {
			t.Fatalf("wire checker/stage not closed: %+v", wire)
		}
		if wire.Reason != "" && !rapidClosedReasons()[wire.Reason] {
			t.Fatalf("wire reason not closed: %q", wire.Reason)
		}
		if wire.Channel != "" && !rapidClosedChannels()[wire.Channel] {
			t.Fatalf("wire channel not closed: %q", wire.Channel)
		}
		if !rapidClosedOrigins()[wire.Origin] || !rapidClosedIdentities()[wire.Identity] || !rapidClosedModes()[wire.Mode] {
			t.Fatalf("wire metadata not closed: %+v", wire)
		}
		if wire.EventID != "" {
			t.Fatalf("raw event id survived normalization: %q", wire.EventID)
		}
		for _, code := range wire.Codes {
			if !rapidClosedSanitizedCode(code) {
				t.Fatalf("wire finding code not sanitized: %q", code)
			}
		}
		if stage == FunnelStagePlatformReceipt {
			if wire.HasMessageRef != withRef {
				t.Fatalf("platform_receipt has_message_ref = %v, want %v", wire.HasMessageRef, withRef)
			}
		} else if wire.HasMessageRef {
			t.Fatalf("non-receipt stage kept has_message_ref: %+v", wire)
		}
		encoded, err := json.Marshal(wire)
		if err != nil {
			t.Fatalf("marshal wire: %v", err)
		}
		text := string(encoded) + "\n" + formatFunnelLogFields(wire)
		for _, secret := range []string{"RAWPROSE", "RAW PROSE", "https://evil.example.com/secret", "ou_123456"} {
			if strings.Contains(text, secret) {
				t.Fatalf("anonymous funnel wire/log leaked %q: %s", secret, text)
			}
		}
		hits["wire_ok"]++
		if wire.Reason == FunnelReasonUnknown {
			hits["reason_unknown"]++
		} else if wire.Reason != "" {
			hits["reason_known"]++
		}
		if wire.HasMessageRef {
			hits["has_ref_kept"]++
		} else {
			hits["has_ref_stripped"]++
		}
	} else {
		if ev.Valid() {
			t.Fatalf("invalid checker/stage produced valid event: %q/%q", checker, stage)
		}
		if _, ok := ev.toWire(ts); ok {
			t.Fatalf("invalid event survived toWire: %q/%q", checker, stage)
		}
		hits["wire_dropped"]++
	}
	if checkerValid {
		hits["valid_checker"]++
	} else {
		hits["invalid_checker"]++
	}
	if stageValid {
		hits["valid_stage"]++
	} else {
		hits["invalid_stage"]++
	}
	if stage == FunnelStagePlatformReceipt {
		hits["platform_receipt"]++
	} else {
		hits["non_receipt"]++
	}
}

func TestRapidFunnelEventAnonymity(t *testing.T) {
	checkers := []string{FunnelCheckerVoiceLint, FunnelCheckerVisibleWrite, FunnelCheckerOutboundHook, FunnelCheckerCompose}
	stages := []string{
		FunnelStageEligible, FunnelStageInvoked, FunnelStageApplied,
		FunnelStageSkipped, FunnelStageFailed, FunnelStagePlatformReceipt,
	}
	reasons := []string{
		"", FunnelReasonModeOff, FunnelReasonOwnerAuthored, FunnelReasonNoProvider,
		FunnelReasonTimeout, FunnelReasonAirlockRejected, FunnelReasonSent, FunnelReasonUnknown,
	}
	raw := "RAWPROSE-12 https://evil.example.com/secret/ou_123456"

	required := []string{
		"valid_checker", "invalid_checker", "valid_stage", "invalid_stage",
		"platform_receipt", "non_receipt", "wire_ok", "wire_dropped",
		"reason_unknown", "reason_known", "has_ref_kept", "has_ref_stripped",
	}
	witnessHits := map[string]int{}
	for _, stage := range stages {
		rapidFunnelCheck(t, witnessHits, FunnelCheckerCompose, stage, FunnelReasonSent, raw, true)
		rapidFunnelCheck(t, witnessHits, FunnelCheckerCompose, stage, raw, raw, false)
	}
	rapidFunnelCheck(t, witnessHits, "bad_checker", FunnelStageInvoked, FunnelReasonSent, raw, false)
	rapidFunnelCheck(t, witnessHits, FunnelCheckerCompose, "bad_stage", FunnelReasonSent, raw, false)
	rapidRequireWitnessHits(t, witnessHits, required)

	genHits := map[string]int{}
	rapid.Check(t, func(rt *rapid.T) {
		reps := rapid.IntRange(1, 3).Draw(rt, "reps")
		for i := 0; i < reps; i++ {
			checker := checkers[rapid.IntRange(0, len(checkers)-1).Draw(rt, fmt.Sprintf("checker%d", i))]
			if rapid.IntRange(0, 3).Draw(rt, fmt.Sprintf("checkerValid%d", i)) == 0 {
				checker = "bad_checker"
			}
			stage := stages[rapid.IntRange(0, len(stages)-1).Draw(rt, fmt.Sprintf("stage%d", i))]
			if rapid.IntRange(0, 3).Draw(rt, fmt.Sprintf("stageValid%d", i)) == 0 {
				stage = "bad_stage"
			}
			reason := reasons[rapid.IntRange(0, len(reasons)-1).Draw(rt, fmt.Sprintf("reason%d", i))]
			if rapid.Bool().Draw(rt, fmt.Sprintf("rawReason%d", i)) {
				reason = raw
			}
			withRef := rapid.Bool().Draw(rt, fmt.Sprintf("withRef%d", i))
			rapidFunnelCheck(rt, genHits, checker, stage, reason, raw, withRef)
		}
	})
	rapidRequireBranchHits(t, genHits, required)
}

// --- Mode bridge ------------------------------------------------------------

func rapidBridgeLegacyRaw(pin bool) json.RawMessage {
	if pin {
		return json.RawMessage(`{"revision":2,"binding":{"provider":"launcher.x","model":"m-x"}}`)
	}
	return json.RawMessage(`{"revision":1,"binding":{}}`)
}

func rapidBridgeTargetKey(domain string) string {
	if domain == ModeBridgeDomainDoc {
		return modeBridgeModelKey("extension.test-doc-brief")
	}
	return modeBridgeModelKey("extension.test-compose-style")
}

// rapidBridgeContributorSource injects the fixed test owners whose stable
// storage keys match rapidBridgeTargetKey. Both models grants are explicit.
func rapidBridgeContributorSource() *bridgeContributorSource {
	return &bridgeContributorSource{contributors: testBridgeContributors()}
}

func rapidBridgeOtherDomain(domain string) string {
	if domain == ModeBridgeDomainDoc {
		return ModeBridgeDomainCompose
	}
	return ModeBridgeDomainDoc
}

func rapidBridgeNewKV(t rapidTB, domain string, sentinelPresent, legacyPin, userSlot bool) *bridgeKV {
	kv := newBridgeKV()
	ctx := context.Background()
	if err := kv.PutSettingIfUnset(ctx, legacyComposeModelKey, rapidBridgeLegacyRaw(legacyPin)); err != nil {
		t.Fatalf("seed legacy record: %v", err)
	}
	if userSlot {
		if err := kv.PutSettingIfUnset(ctx, rapidBridgeTargetKey(domain),
			json.RawMessage(`{"revision":1,"binding":{"provider":"user.provider","model":"user-model"}}`)); err != nil {
			t.Fatalf("seed user slot: %v", err)
		}
	}
	if sentinelPresent {
		if err := kv.PutSettingIfUnset(ctx, modeBridgeSentinelKey(domain), true); err != nil {
			t.Fatalf("seed sentinel: %v", err)
		}
	}
	return kv
}

func rapidBridgeComponent(sh *stubHost, kv *bridgeKV, domain string, mode outboundcompose.Mode) *Component {
	host := &bridgeHost{stubHost: sh, kv: kv, docMode: outboundcompose.ModeOff}
	if domain == ModeBridgeDomainDoc {
		host.docMode = mode
		sh.mode = outboundcompose.ModeOff
	} else {
		sh.mode = mode
	}
	return New(host, WithDocPolicy(host), WithHookProviders(rapidBridgeContributorSource()))
}

func rapidBridgeModeActive(mode outboundcompose.Mode) bool {
	return mode == outboundcompose.ModeShadow || mode == outboundcompose.ModeEnforce
}

func rapidBridgeExpect(mode outboundcompose.Mode, sentinelPresent, legacyPin, userSlot bool) (completed, sentinel bool, slot string) {
	if !rapidBridgeModeActive(mode) {
		return false, sentinelPresent, rapidBridgeSlotOracle(userSlot, false)
	}
	if sentinelPresent {
		return true, true, rapidBridgeSlotOracle(userSlot, false)
	}
	return true, true, rapidBridgeSlotOracle(userSlot, legacyPin)
}

func rapidBridgeSlotOracle(userSlot, seed bool) string {
	if userSlot {
		return airlockBridgeSlotUser
	}
	if seed {
		return airlockBridgeSlotSeeded
	}
	return airlockBridgeSlotUnset
}

func rapidBridgeCheckRaw(t rapidTB, kv *bridgeKV, domain string, wantSentinel bool, wantSlot string) {
	sentinelKey := modeBridgeSentinelKey(domain)
	if wantSentinel {
		if got := string(kv.raw(sentinelKey)); got != "true" {
			t.Fatalf("domain %s sentinel = %q, want true", domain, got)
		}
	} else if kv.raw(sentinelKey) != nil {
		t.Fatalf("domain %s sentinel = %s, want absent", domain, kv.raw(sentinelKey))
	}
	slotKey := rapidBridgeTargetKey(domain)
	switch wantSlot {
	case airlockBridgeSlotUser:
		want := string(json.RawMessage(`{"revision":1,"binding":{"provider":"user.provider","model":"user-model"}}`))
		if got := string(kv.raw(slotKey)); got != want {
			t.Fatalf("domain %s user slot = %s, want %s", domain, got, want)
		}
	case airlockBridgeSlotSeeded:
		want := string(rapidBridgeLegacyRaw(true))
		if got := string(kv.raw(slotKey)); got != want {
			t.Fatalf("domain %s seeded slot = %s, want %s", domain, got, want)
		}
	default:
		if kv.raw(slotKey) != nil {
			t.Fatalf("domain %s slot = %s, want unset", domain, kv.raw(slotKey))
		}
	}
}

func rapidBridgeSingleCheck(
	t rapidTB,
	hits map[string]int,
	sh *stubHost,
	domain string,
	mode outboundcompose.Mode,
	sentinelPresent, legacyPin, userSlot bool,
	fault string,
) {
	kv := rapidBridgeNewKV(t, domain, sentinelPresent, legacyPin, userSlot)
	baselinePuts := kv.putCount()
	comp := rapidBridgeComponent(sh, kv, domain, mode)
	active := rapidBridgeModeActive(mode)
	faultApplied := active && !sentinelPresent && fault != "none"
	if faultApplied {
		switch fault {
		case "sentinel_read":
			kv.readFailKeys = map[string]bool{modeBridgeSentinelKey(domain): true}
		case "legacy_read":
			kv.readFailKeys = map[string]bool{legacyComposeModelKey: true}
		case "slot_read":
			kv.readFailKeys = map[string]bool{rapidBridgeTargetKey(domain): true}
		case "apply":
			kv.putErr = errors.New("store unavailable")
		}
	}
	comp.runDomainModeBridge(context.Background(), kv, domain)

	wantCompleted, wantSentinel, wantSlot := rapidBridgeExpect(mode, sentinelPresent, legacyPin, userSlot)
	if faultApplied {
		wantCompleted = false
		wantSentinel = false
		wantSlot = rapidBridgeSlotOracle(userSlot, false)
	}
	if comp.bridge.completed(domain) != wantCompleted {
		t.Fatalf("domain %s mode %s sentinel=%v fault=%s completed = %v, want %v",
			domain, mode, sentinelPresent, fault, comp.bridge.completed(domain), wantCompleted)
	}
	rapidBridgeCheckRaw(t, kv, domain, wantSentinel, wantSlot)

	other := rapidBridgeOtherDomain(domain)
	if comp.bridge.completed(other) {
		t.Fatalf("domain %s migrated %s", domain, other)
	}
	if kv.raw(modeBridgeSentinelKey(other)) != nil || kv.raw(rapidBridgeTargetKey(other)) != nil {
		t.Fatalf("domain %s touched %s settings", domain, other)
	}
	wantWrote := active && !sentinelPresent && !faultApplied
	if gotWrote := kv.putCount() > baselinePuts; gotWrote != wantWrote {
		t.Fatalf("domain %s mode %s sentinel=%v fault=%s wrote=%v, want %v (puts %d -> %d)",
			domain, mode, sentinelPresent, fault, gotWrote, wantWrote, baselinePuts, kv.putCount())
	}

	if faultApplied {
		kv.readFailKeys = nil
		kv.putErr = nil
		comp.runDomainModeBridge(context.Background(), kv, domain)
		retryCompleted, retrySentinel, retrySlot := rapidBridgeExpect(mode, false, legacyPin, userSlot)
		if comp.bridge.completed(domain) != retryCompleted {
			t.Fatalf("domain %s fault %s retry completed = %v, want %v",
				domain, fault, comp.bridge.completed(domain), retryCompleted)
		}
		rapidBridgeCheckRaw(t, kv, domain, retrySentinel, retrySlot)
		if retryCompleted {
			hits["retry_completed"]++
		}
	}
	if comp.bridge.completed(domain) {
		putsBefore := kv.putCount()
		comp.runDomainModeBridge(context.Background(), kv, domain)
		if kv.putCount() != putsBefore {
			t.Fatalf("domain %s second run wrote again: %d -> %d", domain, putsBefore, kv.putCount())
		}
		hits["idempotent"]++
	}

	hits["domain:"+domain]++
	hits["mode:"+mode.String()]++
	switch {
	case !active:
		hits["outcome_off"]++
	case sentinelPresent:
		hits["outcome_sentinel_present"]++
	case faultApplied:
		hits["outcome_fault:"+fault]++
	default:
		hits["outcome_migrated"]++
	}
	if comp.bridge.completed(domain) {
		hits["completed"]++
	} else {
		hits["incomplete"]++
	}
	if kv.putCount() > baselinePuts {
		hits["wrote"]++
	} else {
		hits["no_write"]++
	}
}

func TestRapidModeBridgeSingleDomain(t *testing.T) {
	sh := newStubHost(t)
	domains := []string{ModeBridgeDomainCompose, ModeBridgeDomainDoc}
	modes := []outboundcompose.Mode{outboundcompose.ModeOff, outboundcompose.ModeShadow, outboundcompose.ModeEnforce}
	faults := []string{"none", "sentinel_read", "legacy_read", "slot_read", "apply"}

	required := []string{
		"domain:" + ModeBridgeDomainCompose, "domain:" + ModeBridgeDomainDoc,
		"mode:off", "mode:shadow", "mode:enforce",
		"outcome_off", "outcome_sentinel_present", "outcome_migrated",
		"outcome_fault:sentinel_read", "outcome_fault:legacy_read",
		"outcome_fault:slot_read", "outcome_fault:apply",
		"completed", "incomplete", "wrote", "no_write", "retry_completed", "idempotent",
	}
	witnessHits := map[string]int{}
	witnesses := []struct {
		domain        string
		mode          outboundcompose.Mode
		sentinel, pin bool
		userSlot      bool
		fault         string
	}{
		{ModeBridgeDomainCompose, outboundcompose.ModeOff, false, false, false, "none"},
		{ModeBridgeDomainDoc, outboundcompose.ModeShadow, false, false, false, "none"},
		{ModeBridgeDomainCompose, outboundcompose.ModeEnforce, true, false, false, "none"},
		{ModeBridgeDomainCompose, outboundcompose.ModeEnforce, false, true, false, "none"},
		{ModeBridgeDomainCompose, outboundcompose.ModeEnforce, false, true, true, "none"},
		{ModeBridgeDomainDoc, outboundcompose.ModeEnforce, false, false, false, "none"},
		{ModeBridgeDomainCompose, outboundcompose.ModeEnforce, false, true, false, "sentinel_read"},
		{ModeBridgeDomainCompose, outboundcompose.ModeEnforce, false, true, false, "legacy_read"},
		{ModeBridgeDomainCompose, outboundcompose.ModeEnforce, false, true, false, "slot_read"},
		{ModeBridgeDomainCompose, outboundcompose.ModeEnforce, false, true, false, "apply"},
		{ModeBridgeDomainDoc, outboundcompose.ModeShadow, false, false, false, "apply"},
	}
	for _, w := range witnesses {
		rapidBridgeSingleCheck(t, witnessHits, sh, w.domain, w.mode, w.sentinel, w.pin, w.userSlot, w.fault)
	}
	rapidRequireWitnessHits(t, witnessHits, required)

	genHits := map[string]int{}
	rapid.Check(t, func(rt *rapid.T) {
		reps := rapid.IntRange(1, 3).Draw(rt, "reps")
		for i := 0; i < reps; i++ {
			domain := domains[rapid.IntRange(0, len(domains)-1).Draw(rt, fmt.Sprintf("domain%d", i))]
			mode := modes[rapid.IntRange(0, len(modes)-1).Draw(rt, fmt.Sprintf("mode%d", i))]
			fault := faults[rapid.IntRange(0, len(faults)-1).Draw(rt, fmt.Sprintf("fault%d", i))]
			sentinelPresent := rapid.Bool().Draw(rt, fmt.Sprintf("sentinel%d", i))
			legacyPin := rapid.Bool().Draw(rt, fmt.Sprintf("legacyPin%d", i))
			userSlot := rapid.Bool().Draw(rt, fmt.Sprintf("userSlot%d", i))
			rapidBridgeSingleCheck(rt, genHits, sh, domain, mode, sentinelPresent, legacyPin, userSlot, fault)
		}
	})
	rapidRequireBranchHits(t, genHits, required)
}

func rapidBridgeBothCheck(
	t rapidTB,
	hits map[string]int,
	sh *stubHost,
	composeMode, docMode outboundcompose.Mode,
	composeSentinel, docSentinel, legacyPin, composeUser, docUser bool,
) {
	kv := newBridgeKV()
	ctx := context.Background()
	if err := kv.PutSettingIfUnset(ctx, legacyComposeModelKey, rapidBridgeLegacyRaw(legacyPin)); err != nil {
		t.Fatalf("seed legacy record: %v", err)
	}
	if composeUser {
		if err := kv.PutSettingIfUnset(ctx, rapidBridgeTargetKey(ModeBridgeDomainCompose),
			json.RawMessage(`{"revision":1,"binding":{"provider":"user.provider","model":"user-model"}}`)); err != nil {
			t.Fatalf("seed compose user slot: %v", err)
		}
	}
	if docUser {
		if err := kv.PutSettingIfUnset(ctx, rapidBridgeTargetKey(ModeBridgeDomainDoc),
			json.RawMessage(`{"revision":1,"binding":{"provider":"user.provider","model":"user-model"}}`)); err != nil {
			t.Fatalf("seed doc user slot: %v", err)
		}
	}
	if composeSentinel {
		if err := kv.PutSettingIfUnset(ctx, modeBridgeSentinelKey(ModeBridgeDomainCompose), true); err != nil {
			t.Fatalf("seed compose sentinel: %v", err)
		}
	}
	if docSentinel {
		if err := kv.PutSettingIfUnset(ctx, modeBridgeSentinelKey(ModeBridgeDomainDoc), true); err != nil {
			t.Fatalf("seed doc sentinel: %v", err)
		}
	}
	baselinePuts := kv.putCount()
	sh.mode = composeMode
	host := &bridgeHost{stubHost: sh, kv: kv, docMode: docMode}
	comp := New(host, WithDocPolicy(host), WithHookProviders(rapidBridgeContributorSource()))
	comp.runModeBridge(context.Background())

	composeCompleted, composeSent, composeSlot := rapidBridgeExpect(composeMode, composeSentinel, legacyPin, composeUser)
	docCompleted, docSent, docSlot := rapidBridgeExpect(docMode, docSentinel, legacyPin, docUser)
	if comp.bridge.completed(ModeBridgeDomainCompose) != composeCompleted || comp.bridge.completed(ModeBridgeDomainDoc) != docCompleted {
		t.Fatalf("completed = (%v,%v), want (%v,%v)",
			comp.bridge.completed(ModeBridgeDomainCompose), comp.bridge.completed(ModeBridgeDomainDoc), composeCompleted, docCompleted)
	}
	rapidBridgeCheckRaw(t, kv, ModeBridgeDomainCompose, composeSent, composeSlot)
	rapidBridgeCheckRaw(t, kv, ModeBridgeDomainDoc, docSent, docSlot)
	expectedPuts := 0
	for _, item := range []struct {
		mode     outboundcompose.Mode
		sentinel bool
		user     bool
	}{{composeMode, composeSentinel, composeUser}, {docMode, docSentinel, docUser}} {
		if rapidBridgeModeActive(item.mode) && !item.sentinel {
			expectedPuts++
			if legacyPin && !item.user {
				expectedPuts++
			}
		}
	}
	if got := kv.putCount() - baselinePuts; got != expectedPuts {
		t.Fatalf("bridge puts = %d, want %d", got, expectedPuts)
	}

	putsBefore := kv.putCount()
	comp.runModeBridge(context.Background())
	if kv.putCount() != putsBefore {
		t.Fatalf("second runModeBridge wrote again: %d -> %d", putsBefore, kv.putCount())
	}

	outcome := func(mode outboundcompose.Mode, sentinel bool) string {
		switch {
		case !rapidBridgeModeActive(mode):
			return "off"
		case sentinel:
			return "sentinel_present"
		default:
			return "migrated"
		}
	}
	hits["compose:"+outcome(composeMode, composeSentinel)]++
	hits["doc:"+outcome(docMode, docSentinel)]++
	if legacyPin {
		hits["legacy_pin"]++
	} else {
		hits["no_legacy_pin"]++
	}
	if composeCompleted && docCompleted {
		hits["both_completed"]++
	} else {
		hits["partial_completed"]++
	}
	if kv.putCount() > baselinePuts {
		hits["wrote"]++
	} else {
		hits["no_write"]++
	}
	if composeMode != outboundcompose.ModeOff || docMode != outboundcompose.ModeOff {
		hits["idempotent"]++
	} else {
		hits["all_off"]++
	}
}

func TestRapidModeBridgeBothDomains(t *testing.T) {
	sh := newStubHost(t)
	modes := []outboundcompose.Mode{outboundcompose.ModeOff, outboundcompose.ModeShadow, outboundcompose.ModeEnforce}
	required := []string{
		"compose:off", "compose:sentinel_present", "compose:migrated",
		"doc:off", "doc:sentinel_present", "doc:migrated",
		"legacy_pin", "no_legacy_pin", "both_completed", "partial_completed",
		"wrote", "no_write", "idempotent", "all_off",
	}
	witnessHits := map[string]int{}
	for _, c := range []outboundcompose.Mode{outboundcompose.ModeOff, outboundcompose.ModeEnforce} {
		for _, d := range []outboundcompose.Mode{outboundcompose.ModeOff, outboundcompose.ModeShadow, outboundcompose.ModeEnforce} {
			for _, sentinel := range []bool{false, true} {
				rapidBridgeBothCheck(t, witnessHits, sh, c, d, sentinel, false, false, false, false)
				rapidBridgeBothCheck(t, witnessHits, sh, c, d, false, sentinel, true, true, false)
			}
		}
	}
	rapidRequireWitnessHits(t, witnessHits, required)

	genHits := map[string]int{}
	rapid.Check(t, func(rt *rapid.T) {
		reps := rapid.IntRange(1, 2).Draw(rt, "reps")
		for i := 0; i < reps; i++ {
			composeMode := modes[rapid.IntRange(0, len(modes)-1).Draw(rt, fmt.Sprintf("composeMode%d", i))]
			docMode := modes[rapid.IntRange(0, len(modes)-1).Draw(rt, fmt.Sprintf("docMode%d", i))]
			composeSentinel := rapid.Bool().Draw(rt, fmt.Sprintf("composeSentinel%d", i))
			docSentinel := rapid.Bool().Draw(rt, fmt.Sprintf("docSentinel%d", i))
			legacyPin := rapid.Bool().Draw(rt, fmt.Sprintf("legacyPin%d", i))
			composeUser := rapid.Bool().Draw(rt, fmt.Sprintf("composeUser%d", i))
			docUser := rapid.Bool().Draw(rt, fmt.Sprintf("docUser%d", i))
			rapidBridgeBothCheck(rt, genHits, sh, composeMode, docMode, composeSentinel, docSentinel, legacyPin, composeUser, docUser)
		}
	})
	rapidRequireBranchHits(t, genHits, required)
}

// --- Doc write ledger -------------------------------------------------------

func rapidSHA16(raw string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(raw)))
	return hex.EncodeToString(sum[:])[:16]
}

func rapidSHA32(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])[:32]
}

func rapidSanitizeLedger(raw string, max int) string {
	s := strings.TrimSpace(raw)
	var b strings.Builder
	for i := 0; i < len(s) && b.Len() < max; i++ {
		c := s[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') ||
			c == '.' || c == '_' || c == '-' || c == ':' {
			b.WriteByte(c)
		}
	}
	return b.String()
}

func rapidScopeRank(scope visiblewrite.PrivacyScope) int {
	switch scope.String() {
	case "owner_private":
		return 0
	case "internal_workspace":
		return 1
	case "external_shared":
		return 2
	default:
		return 3
	}
}

func rapidLedgerZeroPIICheck(
	t rapidTB,
	hits map[string]int,
	root string,
	docNum int,
	pathDelim string,
	accountScope string,
	scope visiblewrite.PrivacyScope,
	origin visiblewrite.ProvenanceOrigin,
	toolRaw, revisionRaw string,
	targetAccount string,
	targetScope visiblewrite.PrivacyScope,
) {
	dir, err := os.MkdirTemp(root, "ledger-")
	if err != nil {
		t.Fatalf("mkdirtemp: %v", err)
	}
	base := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	ledger := NewDocWriteLedger(dir, func() time.Time { return base })
	rawKey := fmt.Sprintf("https://docs.example.com/doc/token%04d%s?secret=SUPERSECRETQUERY%04d#frag", docNum, pathDelim, docNum)
	expectedNorm := fmt.Sprintf("url:docs.example.com/doc/token%04d%s", docNum, pathDelim)
	expectedKeyHash := rapidSHA32(expectedNorm)
	writtenAt := base.Add(time.Duration(docNum%60) * time.Minute)

	if !ledger.Record(rawKey, writtenAt, revisionRaw, origin, toolRaw, accountScope, scope) {
		t.Fatalf("Record rejected a valid key/origin/scope")
	}
	normKey := NormalizeDocKey(rawKey)
	if normKey != expectedNorm {
		t.Fatalf("NormalizeDocKey(%q) = %q, want %q", rawKey, normKey, expectedNorm)
	}
	if againNorm := NormalizeDocKey(normKey); againNorm != normKey {
		t.Fatalf("NormalizeDocKey not idempotent: %q -> %q", normKey, againNorm)
	}
	activePath := filepath.Join(dir, docLedgerFileName)
	raw, err := os.ReadFile(activePath)
	if err != nil {
		t.Fatalf("read ledger file: %v", err)
	}
	text := string(raw)
	for _, forbidden := range []string{"SUPERSECRETQUERY", "#frag", "https://", "docs.example.com", "bad tool / secret", "rev 2/secret", "%3F", "%23"} {
		if strings.Contains(text, forbidden) {
			t.Fatalf("ledger file leaked %q: %s", forbidden, text)
		}
	}
	if accountScope != "" && strings.Contains(text, accountScope) {
		t.Fatalf("ledger file leaked raw account scope %q: %s", accountScope, text)
	}
	lines := strings.Split(strings.TrimSpace(text), "\n")
	if len(lines) != 1 {
		t.Fatalf("fresh ledger wrote %d lines, want 1", len(lines))
	}
	var wire docWriteLedgerEntry
	if err := json.Unmarshal([]byte(lines[0]), &wire); err != nil {
		t.Fatalf("unmarshal ledger wire: %v", err)
	}
	if wire.DocKeyHash != expectedKeyHash {
		t.Fatalf("doc_key_hash = %q, want %q", wire.DocKeyHash, expectedKeyHash)
	}
	expectedAcctHash := ""
	if accountScope != "" {
		expectedAcctHash = rapidSHA16(strings.ToLower(strings.TrimSpace(accountScope)))
	}
	if wire.AccountScopeHash != expectedAcctHash {
		t.Fatalf("account_scope_hash = %q, want %q", wire.AccountScopeHash, expectedAcctHash)
	}
	if wire.Origin != origin.String() || wire.PrivacyScope != scope.String() {
		t.Fatalf("wire enums = (%q,%q), want (%q,%q)", wire.Origin, wire.PrivacyScope, origin.String(), scope.String())
	}
	wantTool := rapidSanitizeLedger(toolRaw, 48)
	if wire.Tool != wantTool {
		t.Fatalf("wire tool = %q, want %q", wire.Tool, wantTool)
	}
	wantRevision := rapidSanitizeLedger(revisionRaw, 128)
	if wire.Revision != wantRevision {
		t.Fatalf("wire revision = %q, want %q", wire.Revision, wantRevision)
	}
	parsedAt, err := time.Parse(time.RFC3339Nano, wire.LastWrittenAt)
	if err != nil || !parsedAt.Equal(writtenAt.UTC()) {
		t.Fatalf("last_written_at = %q (%v), want %v", wire.LastWrittenAt, err, writtenAt.UTC())
	}

	same, ok := ledger.Lookup(rawKey, accountScope, scope)
	if !ok {
		t.Fatalf("same-account same-scope lookup missed")
	}
	if same.DocKey() != expectedNorm || !same.LastWrittenAt().Equal(writtenAt.UTC()) ||
		same.Origin() != origin || same.Tool() != wantTool || same.Revision() != wantRevision {
		t.Fatalf("lookup record = %+v, want normalized key/revision/origin/tool", same)
	}
	sameCanon, okCanon := ledger.Lookup(normKey, accountScope, scope)
	if !okCanon || sameCanon.DocKey() != same.DocKey() || !sameCanon.LastWrittenAt().Equal(same.LastWrittenAt()) ||
		sameCanon.Origin() != same.Origin() || sameCanon.Tool() != same.Tool() || sameCanon.Revision() != same.Revision() {
		t.Fatalf("canonical lookup parity mismatch: ok=%v rec=%+v want %+v", okCanon, sameCanon, same)
	}

	scopeBlocked := rapidScopeRank(scope) < rapidScopeRank(targetScope)
	targetAcctHash := ""
	if targetAccount != "" {
		targetAcctHash = rapidSHA16(strings.ToLower(strings.TrimSpace(targetAccount)))
	}
	accountBlocked := false
	if expectedAcctHash != "" && (targetAcctHash == "" || expectedAcctHash != targetAcctHash) {
		accountBlocked = true
	}
	if targetAcctHash != "" && scope != visiblewrite.PrivacyPublic && expectedAcctHash == "" {
		accountBlocked = true
	}
	wantFound := !scopeBlocked && !accountBlocked
	got, found := ledger.Lookup(rawKey, targetAccount, targetScope)
	if found != wantFound {
		t.Fatalf("lookup(targetAccount=%q,targetScope=%s) found=%v, want %v (record scope=%s account=%q)",
			targetAccount, targetScope, found, wantFound, scope, accountScope)
	}
	if found && got.DocKey() != expectedNorm {
		t.Fatalf("target lookup doc key = %q, want %q", got.DocKey(), expectedNorm)
	}
	gotCanon, foundCanon := ledger.Lookup(normKey, targetAccount, targetScope)
	if foundCanon != found {
		t.Fatalf("canonical target lookup found=%v, want %v", foundCanon, found)
	}
	if found && gotCanon.DocKey() != got.DocKey() {
		t.Fatalf("canonical target lookup doc key = %q, want %q", gotCanon.DocKey(), got.DocKey())
	}

	hits["scope:"+scope.String()]++
	hits["origin:"+origin.String()]++
	hits["path_delim:"+pathDelim]++
	if found {
		hits["lookup_found"]++
	} else {
		hits["lookup_miss"]++
	}
	if scopeBlocked {
		hits["scope_blocked"]++
	}
	if accountBlocked {
		hits["account_blocked"]++
	}
}

func TestRapidDocWriteLedgerZeroPIIAndLookupIsolation(t *testing.T) {
	root := t.TempDir()
	accounts := []string{"", "acct-alpha", "acct-beta"}
	scopes := visiblewrite.AllPrivacyScopes()
	origins := visiblewrite.AllProvenanceOrigins()
	tools := []string{"doc.write", "lark.doc.write", "bad tool / secret"}
	revisions := []string{"rev-1", "rev 2/secret"}
	pathDelims := []string{"%3Fdraft", "%23v2"}

	required := []string{
		"scope:owner_private", "scope:internal_workspace", "scope:external_shared", "scope:public",
		"origin:human", "origin:system", "origin:agent",
		"lookup_found", "lookup_miss", "scope_blocked", "account_blocked",
		"path_delim:%3Fdraft", "path_delim:%23v2",
	}
	witnessHits := map[string]int{}
	docNum := 1000
	for _, scope := range scopes {
		for _, origin := range origins {
			docNum++
			rapidLedgerZeroPIICheck(t, witnessHits, root, docNum, pathDelims[docNum%len(pathDelims)], accounts[docNum%len(accounts)], scope, origin,
				tools[docNum%len(tools)], revisions[docNum%len(revisions)],
				accounts[(docNum+1)%len(accounts)], scopes[(docNum+2)%len(scopes)])
		}
	}
	rapidRequireWitnessHits(t, witnessHits, required)

	genHits := map[string]int{}
	rapid.Check(t, func(rt *rapid.T) {
		reps := rapid.IntRange(1, 2).Draw(rt, "reps")
		for i := 0; i < reps; i++ {
			docNum := rapid.IntRange(1, 9999).Draw(rt, fmt.Sprintf("doc%d", i))
			pathDelim := pathDelims[rapid.IntRange(0, len(pathDelims)-1).Draw(rt, fmt.Sprintf("pathDelim%d", i))]
			account := accounts[rapid.IntRange(0, len(accounts)-1).Draw(rt, fmt.Sprintf("acct%d", i))]
			scope := scopes[rapid.IntRange(0, len(scopes)-1).Draw(rt, fmt.Sprintf("scope%d", i))]
			origin := origins[rapid.IntRange(0, len(origins)-1).Draw(rt, fmt.Sprintf("origin%d", i))]
			tool := tools[rapid.IntRange(0, len(tools)-1).Draw(rt, fmt.Sprintf("tool%d", i))]
			revision := revisions[rapid.IntRange(0, len(revisions)-1).Draw(rt, fmt.Sprintf("rev%d", i))]
			targetAccount := accounts[rapid.IntRange(0, len(accounts)-1).Draw(rt, fmt.Sprintf("targetAcct%d", i))]
			targetScope := scopes[rapid.IntRange(0, len(scopes)-1).Draw(rt, fmt.Sprintf("targetScope%d", i))]
			rapidLedgerZeroPIICheck(rt, genHits, root, docNum, pathDelim, account, scope, origin, tool, revision, targetAccount, targetScope)
		}
	})
	rapidRequireBranchHits(t, genHits, required)
}

func rapidLedgerRotationCheck(t rapidTB, hits map[string]int, root string, n, maxCap, maxSize int) {
	dir, err := os.MkdirTemp(root, "rotate-")
	if err != nil {
		t.Fatalf("mkdirtemp: %v", err)
	}
	base := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	ledger := NewDocWriteLedger(dir, func() time.Time { return base })
	ledger.maxCap = maxCap
	ledger.maxSize = int64(maxSize)
	for i := 0; i < n; i++ {
		key := fmt.Sprintf("https://docs.example.com/doc/rot%04d?secret=ROTSECRET%04d", i, i)
		if !ledger.Record(key, base.Add(time.Duration(i)*time.Minute), "rev-1", visiblewrite.ProvenanceAgent, "doc.write", "acct-rot", visiblewrite.PrivacyExternalShared) {
			t.Fatalf("rotation record %d rejected", i)
		}
	}
	if ledger.Len() > maxCap {
		t.Fatalf("ledger Len = %d, exceeds maxCap %d", ledger.Len(), maxCap)
	}
	activeInfo, err := os.Stat(filepath.Join(dir, docLedgerFileName))
	if err != nil {
		t.Fatalf("stat active ledger: %v", err)
	}
	if activeInfo.Size() > int64(maxSize) {
		t.Fatalf("active ledger size %d exceeds maxSize %d", activeInfo.Size(), maxSize)
	}
	backupPath := filepath.Join(dir, docLedgerFileName+".1")
	rotated := false
	if backupInfo, err := os.Stat(backupPath); err == nil {
		rotated = true
		if backupInfo.Size() > int64(maxSize) {
			t.Fatalf("backup ledger size %d exceeds maxSize %d", backupInfo.Size(), maxSize)
		}
	}
	for _, path := range []string{filepath.Join(dir, docLedgerFileName), backupPath} {
		if data, err := os.ReadFile(path); err == nil {
			text := string(data)
			if strings.Contains(text, "ROTSECRET") || strings.Contains(text, "docs.example.com") {
				t.Fatalf("rotated ledger %s leaked raw key: %s", path, text)
			}
		}
	}
	hits["n:"+fmt.Sprint(n)]++
	hits["cap:"+fmt.Sprint(maxCap)]++
	if rotated {
		hits["rotated"]++
	} else {
		hits["not_rotated"]++
	}
	if n > maxCap {
		if ledger.Len() != maxCap {
			t.Fatalf("capped ledger Len = %d, want %d", ledger.Len(), maxCap)
		}
		hits["capped"]++
	} else if ledger.Len() != n {
		t.Fatalf("uncapped ledger Len = %d, want %d", ledger.Len(), n)
	} else {
		hits["not_capped"]++
	}
}

func TestRapidDocWriteLedgerBoundedRotation(t *testing.T) {
	root := t.TempDir()
	required := []string{
		"n:1", "n:2", "n:3", "n:4", "n:5", "n:6",
		"cap:2", "cap:4",
		"rotated", "not_rotated", "capped", "not_capped",
	}
	witnessHits := map[string]int{}
	for _, n := range []int{1, 2, 3, 4, 5, 6} {
		for _, cap := range []int{2, 4} {
			for _, size := range []int{300, 4000} {
				rapidLedgerRotationCheck(t, witnessHits, root, n, cap, size)
			}
		}
	}
	rapidRequireWitnessHits(t, witnessHits, required)

	genHits := map[string]int{}
	rapid.Check(t, func(rt *rapid.T) {
		reps := rapid.IntRange(1, 2).Draw(rt, "reps")
		for i := 0; i < reps; i++ {
			n := rapid.IntRange(1, 6).Draw(rt, fmt.Sprintf("n%d", i))
			maxCap := []int{2, 4}[rapid.IntRange(0, 1).Draw(rt, fmt.Sprintf("cap%d", i))]
			maxSize := []int{300, 4000}[rapid.IntRange(0, 1).Draw(rt, fmt.Sprintf("size%d", i))]
			rapidLedgerRotationCheck(rt, genHits, root, n, maxCap, maxSize)
		}
	})
	rapidRequireBranchHits(t, genHits, required)
}

// --- URL truncation guard privacy boundaries --------------------------------

func rapidURLGuardScenario(t rapidTB, hits map[string]int, comp *Component, scenario string) {
	var chat *kb.Chat
	var vis *assistantwire.InboxVisibilityConfig
	wantAllowed := true
	switch scenario {
	case "allowed_group":
		chat = &kb.Chat{ID: "chat_1", Source: "lark", SourceID: "oc_1", Kind: "group"}
	case "allowed_group_vis":
		chat = &kb.Chat{ID: "chat_1", Source: "lark", SourceID: "oc_1", Kind: "group"}
		vis = &assistantwire.InboxVisibilityConfig{Sources: []string{"lark"}, DirectChats: true}
	case "allowed_mail_other_sources":
		chat = &kb.Chat{ID: "chat_1", Source: "lark", SourceID: "oc_1", Kind: "mail"}
		vis = &assistantwire.InboxVisibilityConfig{Sources: []string{"other"}, DirectChats: true}
	case "nil_chat":
		wantAllowed = false
	case "bot_chat":
		chat = &kb.Chat{ID: "chat_1", Source: "lark", SourceID: "oc_1", Kind: "bot"}
		wantAllowed = false
	case "sensitive_chat":
		chat = &kb.Chat{ID: "chat_1", Source: "lark", SourceID: "oc_1", Kind: "group"}
		chat.Tagging = kb.Tagging{SensitiveCategories: []string{"health"}}
		wantAllowed = false
	case "excluded_chat":
		chat = &kb.Chat{ID: "chat_1", Source: "lark", SourceID: "oc_1", Kind: "group"}
		vis = &assistantwire.InboxVisibilityConfig{Chats: []string{"chat_1"}}
		wantAllowed = false
	case "direct_blocked":
		chat = &kb.Chat{ID: "chat_1", Source: "lark", SourceID: "oc_1", Kind: "dm"}
		vis = &assistantwire.InboxVisibilityConfig{DirectChats: true}
		wantAllowed = false
	default:
		t.Fatalf("unknown URL guard scenario %q", scenario)
	}
	got := isTargetChatAllowedForURLGuard(chat, vis, "lark", "chat_1")
	if got != wantAllowed {
		t.Fatalf("scenario %s allowed = %v, want %v", scenario, got, wantAllowed)
	}
	// Fail-open boundary: with no authoritative URL source available, the
	// truncation check must never block the outbound draft.
	text := "Check https://tracker.example.com/item?id=1"
	if err := comp.CheckMessageSendURLTruncation(context.Background(), nil, vis, false, "m1", "s1", "lark", "chat_1", "", "", text); err != nil {
		t.Fatalf("scenario %s CheckMessageSendURLTruncation returned %v, want fail-open nil", scenario, err)
	}
	hits["scenario:"+scenario]++
	if got {
		hits["allowed"]++
	} else {
		hits["blocked"]++
	}
}

func TestRapidURLGuardPrivacyBoundaries(t *testing.T) {
	comp := New(newStubHost(t))
	scenarios := []string{
		"allowed_group", "allowed_group_vis", "allowed_mail_other_sources",
		"nil_chat", "bot_chat", "sensitive_chat", "excluded_chat", "direct_blocked",
	}
	required := []string{
		"scenario:allowed_group", "scenario:allowed_group_vis", "scenario:allowed_mail_other_sources",
		"scenario:nil_chat", "scenario:bot_chat", "scenario:sensitive_chat",
		"scenario:excluded_chat", "scenario:direct_blocked",
		"allowed", "blocked",
	}
	witnessHits := map[string]int{}
	for _, scenario := range scenarios {
		rapidURLGuardScenario(t, witnessHits, comp, scenario)
	}
	rapidRequireWitnessHits(t, witnessHits, required)

	genHits := map[string]int{}
	rapid.Check(t, func(rt *rapid.T) {
		reps := rapid.IntRange(1, 3).Draw(rt, "reps")
		for i := 0; i < reps; i++ {
			scenario := scenarios[rapid.IntRange(0, len(scenarios)-1).Draw(rt, fmt.Sprintf("scenario%d", i))]
			rapidURLGuardScenario(rt, genHits, comp, scenario)
		}
	})
	rapidRequireBranchHits(t, genHits, required)
}
