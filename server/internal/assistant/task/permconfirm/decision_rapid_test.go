package permconfirm

// Property tests for U1 ("what you see is what you approve") and the decision
// confirmation rules. Pure and deterministic: no clock, database, network or
// goroutines. Oracles are stated from the invariants, not read from the
// implementation under test.

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

var rapidDecisionModes = []string{"", proto.ModeDefault, "acceptEdits", "auto", proto.ModePlan, proto.ModeBypass}

func rapidDrawPreview(t *rapid.T, tag string) assistantwire.TaskPermissionPreview {
	allowed := make([]string, 0, 4)
	for _, m := range []string{proto.ModeDefault, "acceptEdits", "auto", proto.ModeBypass} {
		if rapid.Bool().Draw(t, tag+"_allows_"+m) {
			allowed = append(allowed, m)
		}
	}
	return assistantwire.TaskPermissionPreview{
		Requested:       rapid.SampledFrom(rapidDecisionModes).Draw(t, tag+"_requested"),
		Effective:       rapid.SampledFrom(rapidDecisionModes).Draw(t, tag+"_effective"),
		Source:          rapid.SampledFrom([]string{"", "launcher", "explicit", "agent", "space", "role", "native", "once"}).Draw(t, tag+"_source"),
		Reason:          rapid.SampledFrom([]string{"", "", "", "unverified", "unsupported", "readonly"}).Draw(t, tag+"_reason"),
		UnverifiedCause: rapid.SampledFrom([]assistantwire.PlanUnverifiedCause{"", assistantwire.PlanUnverifiedCauseAgentUnknown, assistantwire.PlanUnverifiedCauseComputerOffline, assistantwire.PlanUnverifiedCauseTargetUnresolved}).Draw(t, tag+"_cause"),
		Revision:        rapid.SampledFrom([]string{"", "rev-a", "rev-b", "rev-c"}).Draw(t, tag+"_rev"),
		AllowedModes:    allowed,
		Machine:         rapid.SampledFrom([]string{"", "mac", "box"}).Draw(t, tag+"_machine"),
		RoleHandle:      rapid.SampledFrom([]string{"", "dev", "review"}).Draw(t, tag+"_role"),
		RoleLabel:       rapid.SampledFrom([]string{"", "Developer", "Reviewer"}).Draw(t, tag+"_label"),
		Workspace:       rapid.SampledFrom([]string{"", "/Users/me", "/code/app"}).Draw(t, tag+"_workspace"),
		Launcher:        rapid.SampledFrom([]string{"", "claude", "cc-wrap"}).Draw(t, tag+"_launcher"),
		Host:            rapid.SampledFrom([]string{"", proto.EngineHerdr, proto.EngineOrca}).Draw(t, tag+"_host"),
		Agent:           rapid.SampledFrom([]string{"", "claude", "codex"}).Draw(t, tag+"_agent"),
		Model:           rapid.SampledFrom([]string{"", "opus", "sonnet"}).Draw(t, tag+"_model"),
	}
}

func rapidDrawConfirmable(t *rapid.T, tag string) assistantwire.TaskPermissionPreview {
	return assistantwire.TaskPermissionPreview{
		Requested:       rapid.SampledFrom([]string{proto.ModeDefault, "acceptEdits", "auto", proto.ModeBypass}).Draw(t, tag+"_requested"),
		Source:          "launcher",
		Reason:          "unverified",
		UnverifiedCause: assistantwire.PlanUnverifiedCauseAgentUnknown,
		Revision:        rapid.SampledFrom([]string{"rev-0", "rev-1", "rev-2", "rev-3"}).Draw(t, tag+"_rev"),
		AllowedModes:    []string{},
		Machine:         rapid.SampledFrom([]string{"mac", "box"}).Draw(t, tag+"_machine"),
		Launcher:        rapid.SampledFrom([]string{"cc-wrap", "claude"}).Draw(t, tag+"_launcher"),
		Host:            rapid.SampledFrom([]string{proto.EngineHerdr, "companion"}).Draw(t, tag+"_host"),
		Agent:           rapid.SampledFrom([]string{"claude", "codex"}).Draw(t, tag+"_agent"),
		Workspace:       rapid.SampledFrom([]string{"/Users/me", "/code/app"}).Draw(t, tag+"_workspace"),
	}
}

// U1: the execution offer revision binds the preview, session, link time and
// scope; changing any of them yields a different revision, and the same inputs
// yield the same revision.
func TestRapidExecutionOfferRevisionBinding(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		preview := rapidDrawPreview(rt, "preview")
		sessionID := rapid.SampledFrom([]string{"", "sess-1", "sess-2"}).Draw(rt, "session")
		linkedAt := time.Unix(rapid.Int64Range(1_600_000_000, 1_800_000_000).Draw(rt, "linked"), 0).UTC()
		scope := rapid.SampledFrom([]string{"", "ask", "owner-card", "resume"}).Draw(rt, "scope")

		offer := BuildExecutionOffer(preview, sessionID, linkedAt, scope)
		if offer == nil {
			rt.Fatal("BuildExecutionOffer returned nil")
		}
		if again := BuildExecutionOffer(preview, sessionID, linkedAt, scope); !reflect.DeepEqual(offer, again) {
			rt.Fatalf("offer is not deterministic: %+v vs %+v", offer, again)
		}
		mode := proto.ModeDefault
		if preview.Effective != "" {
			mode = preview.Effective
		} else if preview.Requested != "" {
			mode = preview.Requested
		}
		source, rev := preview.Source, preview.Revision
		alternative := preview.Reason == "unsupported" && rev != "" && preview.Effective == "" &&
			preview.Requested != "" && preview.Requested != proto.ModePlan &&
			slices.Contains([]string{"agent", "role", "space"}, source) &&
			len(preview.AllowedModes) > 0 && !slices.Contains(preview.AllowedModes, proto.ModeDefault)
		if alternative {
			mode, source = preview.AllowedModes[0], "once"
			rev = Revision([]any{rev, mode, source})
		}
		if offer.Mode != mode || offer.Source != source {
			rt.Fatalf("offer = %q/%q, want %q/%q", offer.Mode, offer.Source, mode, source)
		}
		if want := Revision([]any{rev, sessionID, linkedAt, scope}); offer.Revision != want || offer.Revision == "" {
			rt.Fatalf("offer revision = %q, want %q", offer.Revision, want)
		}

		// Every bound input is part of the revision.
		for _, mut := range []struct {
			name string
			fn   func() *assistantwire.TodoExecutionPermission
		}{
			{"preview.revision", func() *assistantwire.TodoExecutionPermission {
				changed := preview
				changed.Revision += "-mutated"
				return BuildExecutionOffer(changed, sessionID, linkedAt, scope)
			}},
			{"session", func() *assistantwire.TodoExecutionPermission {
				return BuildExecutionOffer(preview, sessionID+"-mutated", linkedAt, scope)
			}},
			{"linkedAt", func() *assistantwire.TodoExecutionPermission {
				return BuildExecutionOffer(preview, sessionID, linkedAt.Add(time.Second), scope)
			}},
			{"scope", func() *assistantwire.TodoExecutionPermission {
				return BuildExecutionOffer(preview, sessionID, linkedAt, scope+"-mutated")
			}},
		} {
			if mutated := mut.fn(); mutated.Revision == offer.Revision {
				rt.Fatalf("changing %s did not change the offer revision %q", mut.name, offer.Revision)
			}
		}

		// Native, read-only plan and other blocked offers never carry
		// confirmable modes; an unsupported default-only offer narrows to the
		// single explicit default alternative.
		wantReason, wantAllowed := preview.Reason, slices.Clone(preview.AllowedModes)
		switch {
		case preview.Source == "native":
			wantReason, wantAllowed = "unverified", []string{}
		case offer.Mode == proto.ModePlan || wantReason == "readonly":
			wantReason, wantAllowed = "readonly", []string{}
		case wantReason == "unsupported" && slices.Contains(wantAllowed, proto.ModeDefault):
			wantAllowed = []string{proto.ModeDefault}
		case alternative:
			wantReason = ""
		case wantReason != "":
			wantAllowed = []string{}
		}
		if offer.Reason != wantReason || !slices.Equal(offer.AllowedModes, wantAllowed) {
			rt.Fatalf("offer reason/modes = %q/%v, want %q/%v (preview=%+v)", offer.Reason, offer.AllowedModes, wantReason, wantAllowed, preview)
		}
	})
}

// U1: a stale, missing, unknown or mismatched revision is refused fail-closed,
// and only the complete conjunction of owner-card authority, an offered grant,
// the exact displayed revision, matching workspace and an allowed mode approves.
func TestRapidCheckExecutionModeFailClosed(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		// Bias the displayed offer to a valid, confirmable mode list so the
		// deep revision/workspace/mode checks and the approval branch occur at
		// high frequency under the default 100 examples.
		preview := rapidDrawPreview(rt, "displayed")
		preview.Source = rapid.SampledFrom([]string{"explicit", "launcher", "once"}).Draw(rt, "displayed_source")
		preview.Reason, preview.UnverifiedCause = "", ""
		preview.Effective = rapid.SampledFrom([]string{proto.ModeDefault, "acceptEdits", "auto", proto.ModeBypass}).Draw(rt, "displayed_effective")
		preview.Requested = preview.Effective
		preview.AllowedModes = []string{proto.ModeDefault, "acceptEdits", "auto", proto.ModeBypass}
		displayed := BuildExecutionOffer(preview, "sess-1", time.Unix(1_700_000_000, 0).UTC(), "ask")
		other := BuildExecutionOffer(rapidDrawPreview(rt, "other"), "sess-2", time.Unix(1_700_000_100, 0).UTC(), "ask")

		// Explicitly sample the deep-validation shapes: exact-match is the
		// approval path; stale-revision, other-workspace and narrowed-modes
		// must refuse fail-closed.
		currentKind := rapid.SampledFrom([]string{
			"exact-match", "exact-match", "exact-match", "exact-match",
			"stale-revision", "stale-revision",
			"other-workspace", "narrowed-modes", "nil",
		}).Draw(rt, "current")
		var current *assistantwire.TodoExecutionPermission
		switch currentKind {
		case "exact-match":
			cp := *displayed
			cp.AllowedModes = slices.Clone(displayed.AllowedModes)
			current = &cp
		case "stale-revision":
			cp := *displayed
			cp.AllowedModes = slices.Clone(displayed.AllowedModes)
			cp.Revision = displayed.Revision + "-stale"
			current = &cp
		case "other-workspace":
			cp := *displayed
			cp.AllowedModes = slices.Clone(displayed.AllowedModes)
			cp.Workspace = displayed.Workspace + "-moved"
			current = &cp
		case "narrowed-modes":
			cp := *displayed
			cp.AllowedModes = []string{}
			current = &cp
		default:
			current = nil
		}

		// The answer names a non-empty offered mode and the displayed revision
		// unless a small minority exercises the no-mode or stale-revision
		// refusals; authority flags are mostly true so the deep checks run.
		mode := rapid.SampledFrom(preview.AllowedModes).Draw(rt, "mode")
		revision := displayed.Revision
		invalidRoute := false
		if currentKind == "nil" && rapid.IntRange(0, 2).Draw(rt, "no_mode") == 0 {
			mode = ""
			revision = rapid.SampledFrom([]string{"", displayed.Revision, "stale"}).Draw(rt, "empty_mode_revision")
			invalidRoute = rapid.IntRange(0, 4).Draw(rt, "empty_mode_invalid") == 0
		}
		ownerCard, hasOption, grantsExecute, offerProvided := true, true, true, true
		byDefault, check, outsideID := false, "", ""
		if rapid.IntRange(0, 9).Draw(rt, "authority_ok") == 0 {
			switch rapid.IntRange(0, 5).Draw(rt, "authority_flip") {
			case 0:
				ownerCard = false
			case 1:
				hasOption = false
			case 2:
				grantsExecute = false
			case 3:
				offerProvided = false
			case 4:
				byDefault = true
			default:
				if rapid.Bool().Draw(rt, "flip_check") {
					check = "approve"
				} else {
					outsideID = "outside"
				}
			}
		}
		if rapid.IntRange(0, 9).Draw(rt, "stale_revision") == 0 {
			revision = rapid.SampledFrom([]string{"", other.Revision, "stale", "unknown"}).Draw(rt, "stale_revision_value")
		}

		bad := false
		base := context.Background()
		ctx, routeOK := ParseRouteExecution(base, mode, revision, invalidRoute, func() { bad = true })
		wantRouteOK := mode != "" && !invalidRoute || mode == "" && revision == ""
		if routeOK != wantRouteOK {
			rt.Fatalf("ParseRouteExecution(mode=%q, revision=%q, invalid=%v) = %v, want %v", mode, revision, invalidRoute, routeOK, wantRouteOK)
		}
		if !routeOK {
			if !bad {
				rt.Fatal("refused route did not call writeBad")
			}
			if ExecutionMode(ctx) != "" || ExecutionRevision(ctx) != "" || VerifiedOffer(ctx) != nil {
				rt.Fatalf("refused route attached execution data: %q %q", ExecutionMode(ctx), ExecutionRevision(ctx))
			}
		} else if mode == "" {
			if bad || ExecutionMode(ctx) != "" || ExecutionRevision(ctx) != "" {
				rt.Fatalf("empty route attached execution data or called writeBad: bad=%v mode=%q rev=%q", bad, ExecutionMode(ctx), ExecutionRevision(ctx))
			}
		} else if ExecutionMode(ctx) != mode || ExecutionRevision(ctx) != revision {
			rt.Fatalf("parsed route lost data: mode=%q rev=%q", ExecutionMode(ctx), ExecutionRevision(ctx))
		}

		var offer *assistantwire.TodoExecutionPermission
		if offerProvided {
			offer = displayed
		}
		gotCtx, err := CheckExecutionMode(ctx, ownerCard, byDefault, check, outsideID, hasOption, grantsExecute, offer,
			func() *assistantwire.TodoExecutionPermission { return current })

		requester := ExecutionMode(ctx)
		requesterRev := ExecutionRevision(ctx)
		if requester == "" {
			wantErr := hasOption && offer != nil && ownerCard
			if (err != nil) != wantErr {
				rt.Fatalf("no-mode answer error = %v, want error %v (hasOption=%v offer=%v ownerCard=%v)", err, wantErr, hasOption, offer != nil, ownerCard)
			}
			if wantErr {
				if !errors.Is(err, ErrExecutionPermissionChanged) || gotCtx != ctx || VerifiedOffer(gotCtx) != nil {
					rt.Fatalf("no-mode refusal = (%v, verified=%v), want ErrExecutionPermissionChanged", err, VerifiedOffer(gotCtx))
				}
			}
			return
		}
		allowed := hasOption && ownerCard && !byDefault && check == "" && outsideID == "" && grantsExecute &&
			offer != nil && current != nil && requesterRev != "" && requesterRev == current.Revision &&
			offer.Workspace == current.Workspace && slices.Contains(current.AllowedModes, requester)
		if !allowed {
			if !errors.Is(err, ErrExecutionPermissionChanged) {
				rt.Fatalf("want fail-closed ErrExecutionPermissionChanged, got %v (mode=%q rev=%q current=%+v offer=%+v)", err, requester, requesterRev, current, offer)
			}
			if gotCtx != ctx || VerifiedOffer(gotCtx) != nil {
				rt.Fatal("refused execution mode attached a verified offer")
			}
			return
		}
		if err != nil {
			rt.Fatalf("unexpected refusal: %v (mode=%q rev=%q)", err, requester, requesterRev)
		}
		if VerifiedOffer(gotCtx) != current || ExecutionMode(gotCtx) != requester || ExecutionRevision(gotCtx) != requesterRev {
			rt.Fatalf("verified context lost data: offer=%v mode=%q rev=%q", VerifiedOffer(gotCtx), ExecutionMode(gotCtx), ExecutionRevision(gotCtx))
		}
		// Approval is idempotent when the same answer is checked again.
		againCtx, againErr := CheckExecutionMode(gotCtx, ownerCard, byDefault, check, outsideID, hasOption, grantsExecute, offer,
			func() *assistantwire.TodoExecutionPermission { return current })
		if againErr != nil || VerifiedOffer(againCtx) != current {
			rt.Fatalf("idempotent re-check failed: %v", againErr)
		}
	})
}

// U1: a granting decision records exactly the verified mode/source/workspace
// and target once; re-applying provenance is idempotent; non-granting or
// unverified rows never gain execution provenance; a replayed answer must ask
// for the same mode.
func TestRapidDecisionProvenanceReplayAndSingleEffective(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		offer := BuildExecutionOffer(rapidDrawPreview(rt, "offer"), "sess-1", time.Unix(1_700_000_000, 0).UTC(), "ask")
		offer.Reason = rapid.SampledFrom([]string{"", "", "unsupported", "unverified"}).Draw(rt, "offer_reason")
		mode := rapid.SampledFrom(append(slices.Clone(rapidDecisionModes), "unknown-mode")).Draw(rt, "mode")
		revision := rapid.SampledFrom([]string{"", offer.Revision, "stale"}).Draw(rt, "revision")
		ctx := WithExecution(context.Background(), mode, revision)
		if rapid.Bool().Draw(rt, "verified") {
			ctx = WithVerifiedOffer(ctx, offer)
		}
		if rapid.Bool().Draw(rt, "verified_nil") {
			var missing *assistantwire.TodoExecutionPermission
			ctx = WithVerifiedOffer(ctx, missing)
		}

		row := db.TodoDecisionRow{
			ID: rapid.SampledFrom([]string{"dec-1", "dec-2"}).Draw(rt, "id"), TodoID: "todo-1",
			Choice: rapid.SampledFrom([]string{"yes", "no"}).Draw(rt, "choice"), GrantsExecute: rapid.Bool().Draw(rt, "grants"),
		}
		before := row
		ApplyDecisionProvenance(ctx, &row)

		verified := VerifiedOffer(ctx)
		switch {
		case !before.GrantsExecute || mode == "" || verified == nil:
			if !reflect.DeepEqual(row, before) {
				rt.Fatalf("non-granting/unverified row gained provenance: %+v -> %+v", before, row)
			}
		default:
			wantSource := verified.Source
			if mode != verified.Mode || verified.Reason == "unsupported" {
				wantSource = "once"
			}
			if row.ExecutionMode != mode || row.ExecutionWorkspace != verified.Workspace ||
				row.ExecutionSource != wantSource || row.ExecutionRole != verified.RoleHandle ||
				row.ExecutionLauncher != verified.Launcher || row.ExecutionHost != verified.Host || row.ExecutionAgent != verified.Agent {
				rt.Fatalf("provenance = %+v, want mode=%q source=%q workspace=%q offer=%+v", row, mode, wantSource, verified.Workspace, verified)
			}
			if row.ID != before.ID || row.TodoID != before.TodoID || row.Choice != before.Choice || row.GrantsExecute != before.GrantsExecute {
				rt.Fatalf("provenance overwrote decision identity: %+v vs %+v", row, before)
			}
		}
		// Applying provenance twice is idempotent (idempotent replay).
		once := row
		ApplyDecisionProvenance(ctx, &row)
		if !reflect.DeepEqual(row, once) {
			rt.Fatalf("ApplyDecisionProvenance is not idempotent: %+v -> %+v", once, row)
		}

		// Replay guard: an explicit request must name the recorded mode.
		recorded := rapid.SampledFrom(rapidDecisionModes).Draw(rt, "recorded")
		requested := rapid.SampledFrom(rapidDecisionModes).Draw(rt, "requested")
		replayCtx := WithExecution(context.Background(), requested, offer.Revision)
		err := CheckReplayExecutionMode(replayCtx, recorded)
		wantReplayErr := requested != "" && requested != recorded
		if wantReplayErr != errors.Is(err, ErrExecutionPermissionChanged) {
			rt.Fatalf("CheckReplayExecutionMode(requested=%q, recorded=%q) = %v", requested, recorded, err)
		}
		// Replaying this answer against the row it produced agrees with that
		// row exactly when the row recorded the requested mode.
		replayRecorded := CheckReplayExecutionMode(ctx, row.ExecutionMode)
		wantRecordedErr := mode != "" && row.ExecutionMode != mode
		if wantRecordedErr != errors.Is(replayRecorded, ErrExecutionPermissionChanged) {
			rt.Fatalf("replay of recorded row: mode=%q row=%q err=%v", mode, row.ExecutionMode, replayRecorded)
		}
	})
}

// U1 owner confirmation: only a fresh row the owner may confirm, at the exact
// revision it showed, is accepted; duplicate, negative and out-of-range
// indices are ignored; stale revisions and drifted rows fail closed; a
// confirmed row has one effective mode (its requested mode).
func TestRapidOwnerConfirmationAndReviewFailClosed(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		// MarkOwnerConfirmed marks only in-range unverified rows, is order
		// independent and idempotent, and never mutates its input.
		n := rapid.IntRange(0, 4).Draw(rt, "n")
		original := make([]assistantwire.TaskPermissionPreview, n)
		for i := range original {
			switch rapid.SampledFrom([]string{"confirmable", "confirmable", "other-unverified", "ready", "unsupported"}).Draw(rt, "row_kind") {
			case "confirmable":
				original[i] = rapidDrawConfirmable(rt, "confirmable")
			case "other-unverified":
				p := rapidDrawConfirmable(rt, "other")
				p.UnverifiedCause = assistantwire.PlanUnverifiedCauseComputerOffline
				original[i] = p
			case "ready":
				p := rapidDrawPreview(rt, "ready")
				p.Reason, p.UnverifiedCause = "", ""
				original[i] = p
			default:
				p := rapidDrawConfirmable(rt, "unsupported")
				p.Reason = "unsupported"
				original[i] = p
			}
		}
		indices := make([]int, rapid.IntRange(0, 6).Draw(rt, "indices"))
		for i := range indices {
			indices[i] = rapid.IntRange(-2, n+2).Draw(rt, "index")
		}
		before := slices.Clone(original)
		marked := MarkOwnerConfirmed(original, indices)
		if !reflect.DeepEqual(original, before) {
			rt.Fatal("MarkOwnerConfirmed mutated its input slice")
		}
		allowed := make([]bool, n)
		for _, idx := range indices {
			if idx >= 0 && idx < n && original[idx].Reason == "unverified" {
				allowed[idx] = true
			}
		}
		for i := range marked {
			want := original[i]
			if allowed[i] {
				want.Source = OwnerConfirmedSource
			}
			if !reflect.DeepEqual(marked[i], want) {
				rt.Fatalf("marked[%d] = %+v, want %+v", i, marked[i], want)
			}
		}
		// Reversed and duplicated indices mark the same rows.
		reversed := slices.Clone(indices)
		slices.Reverse(reversed)
		reversed = append(reversed, indices...)
		if got := MarkOwnerConfirmed(original, reversed); !reflect.DeepEqual(got, marked) {
			rt.Fatalf("index order changed the marking: %+v vs %+v", got, marked)
		}
		if again := MarkOwnerConfirmed(marked, indices); !reflect.DeepEqual(again, marked) {
			rt.Fatal("MarkOwnerConfirmed is not idempotent")
		}

		// Confirmable rows become a single effective requested mode carrying
		// the exact revision the owner saw.
		for i, row := range original {
			if !OwnerConfirmable(row) {
				continue
			}
			confirmed := asOwnerConfirmed(row)
			if confirmed.Effective != row.Requested || confirmed.Source != OwnerConfirmedSource ||
				!slices.Equal(confirmed.AllowedModes, []string{row.Requested}) || confirmed.Revision != row.Revision {
				rt.Fatalf("asOwnerConfirmed(%+v) = %+v", row, confirmed)
			}
			if !ownerConfirmed(confirmed) {
				rt.Fatalf("confirmed row not recognized: %+v", confirmed)
			}
			if !ownerConfirms(confirmed, row) {
				rt.Fatalf("confirmation of row %d does not match its fresh preview", i)
			}
		}

		// A review of a confirmable plan row set: ready/blocked counts adjust
		// by one per owner confirmation, and any drift fails closed.
		n = rapid.IntRange(1, 4).Draw(rt, "review_n")
		fresh := make([]assistantwire.TaskPermissionPreview, n)
		confirmIdx := make([]int, 0, n)
		readyCount, blockedCount := 0, 0
		for i := range fresh {
			switch rapid.SampledFrom([]string{"confirmable", "confirmable", "ready", "blocked"}).Draw(rt, "review_kind") {
			case "confirmable":
				fresh[i] = rapidDrawConfirmable(rt, "review_confirmable")
				confirmIdx = append(confirmIdx, i)
			case "ready":
				p := rapidDrawPreview(rt, "review_ready")
				p.Reason, p.UnverifiedCause = "", ""
				p.Revision = "rev-ready"
				fresh[i] = p
			default:
				p := rapidDrawConfirmable(rt, "review_blocked")
				p.UnverifiedCause = assistantwire.PlanUnverifiedCauseComputerOffline
				fresh[i] = p
			}
			if fresh[i].Reason == "" {
				readyCount++
			} else {
				blockedCount++
			}
		}
		// Confirm a random subset of the confirmable rows.
		picked := make([]int, 0, len(confirmIdx))
		for _, i := range confirmIdx {
			if rapid.Bool().Draw(rt, "confirm_pick") {
				picked = append(picked, i)
			}
		}
		submitted := MarkOwnerConfirmed(fresh, picked)
		startReadyOnly := rapid.Bool().Draw(rt, "start_ready_only")
		wantReady, wantBlocked := readyCount, blockedCount
		for i := range min(len(submitted), len(fresh)) {
			if ownerConfirms(submitted[i], fresh[i]) {
				wantReady++
				wantBlocked--
			}
		}
		wantReviewErr := wantBlocked > 0 && (!startReadyOnly || wantReady == 0)
		if err := CheckConfirmedReview(submitted, fresh, readyCount, blockedCount, startReadyOnly); (err != nil) != wantReviewErr {
			rt.Fatalf("CheckConfirmedReview error = %v, want error %v (confirmed=%v ready=%d blocked=%d)", err, wantReviewErr, picked, wantReady, wantBlocked)
		} else if err != nil {
			review, ok := ConflictReview(err)
			if !ok || !reflect.DeepEqual(review.Permissions, fresh) || review.ReadyCount != readyCount || review.BlockedCount != blockedCount {
				rt.Fatalf("conflict review = %+v, %v", review, ok)
			}
		}

		if len(confirmIdx) > 0 {
			idx := confirmIdx[rapid.IntRange(0, len(confirmIdx)-1).Draw(rt, "stale_pick")]
			// Stale revision: a confirmation of an earlier preview is refused.
			stale := slices.Clone(fresh)
			stale[idx].Revision += "-stale"
			if err := CheckConfirmedReview(MarkOwnerConfirmed(stale, []int{idx}), fresh, readyCount, blockedCount, true); err == nil {
				rt.Fatal("a confirmation of a stale revision was accepted")
			}
			// Drifting the fresh target after the owner saw it is refused too.
			drifted := slices.Clone(fresh)
			drifted[idx].Workspace += "-moved"
			if err := CheckConfirmedReview(MarkOwnerConfirmed(fresh, []int{idx}), drifted, readyCount, blockedCount, true); err == nil {
				rt.Fatal("a confirmation of a drifted target was accepted")
			}
			// A confirmation of one row cannot confirm a different fresh target
			// at the same index and revision.
			confirmableRow := rapidDrawConfirmable(rt, "markable")
			markedRow := confirmableRow
			markedRow.Source = OwnerConfirmedSource
			unconfirmableRow := confirmableRow
			unconfirmableRow.UnverifiedCause = assistantwire.PlanUnverifiedCauseComputerOffline
			if err := CheckConfirmedReview(
				[]assistantwire.TaskPermissionPreview{markedRow},
				[]assistantwire.TaskPermissionPreview{unconfirmableRow}, 0, 1, false); err == nil {
				rt.Fatal("a confirmation marked on one row was accepted for another")
			}
			// A row the owner may not confirm is never accepted by marking it.
			nonConfirm := rapidDrawConfirmable(rt, "nonconfirm")
			nonConfirm.UnverifiedCause = assistantwire.PlanUnverifiedCauseTargetUnresolved
			if err := CheckConfirmedReview(
				MarkOwnerConfirmed([]assistantwire.TaskPermissionPreview{nonConfirm}, []int{0}),
				[]assistantwire.TaskPermissionPreview{nonConfirm}, 0, 1, false); err == nil {
				rt.Fatal("an unresolved row was accepted on owner confirmation")
			}
		}
	})
}

// Confirmation applies each plan task once; a started plan's non-deferred rows
// are terminal (excluded, never applied again); deferred and skipped rows are
// excluded without being applied.
func TestRapidConfirmPlanTasksApplyOnceAndTerminal(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(0, 4).Draw(rt, "n")
		fresh := make([]assistantwire.TaskPermissionPreview, n)
		for i := range fresh {
			switch rapid.SampledFrom([]string{"ready", "confirmable", "blocked", "placeholder"}).Draw(rt, "kind") {
			case "ready":
				p := rapidDrawPreview(rt, "ready")
				p.Reason, p.UnverifiedCause, p.Revision = "", "", "rev-ready"
				fresh[i] = p
			case "confirmable":
				fresh[i] = rapidDrawConfirmable(rt, "confirmable")
			case "blocked":
				p := rapidDrawConfirmable(rt, "blocked")
				p.UnverifiedCause = assistantwire.PlanUnverifiedCauseComputerOffline
				fresh[i] = p
			default:
				fresh[i] = assistantwire.TaskPermissionPreview{AllowedModes: []string{}}
			}
		}
		readyCount, blockedCount := 0, 0
		confirmableIdx := make([]int, 0, n)
		for i, p := range fresh {
			if p.Revision == "" && p.Reason == "" {
				continue
			}
			if p.Reason == "" {
				readyCount++
			} else {
				blockedCount++
			}
			if OwnerConfirmable(p) {
				confirmableIdx = append(confirmableIdx, i)
			}
		}
		confirmIdx := make([]int, 0, len(confirmableIdx))
		for _, idx := range confirmableIdx {
			if rapid.Bool().Draw(rt, "confirm") {
				confirmIdx = append(confirmIdx, idx)
			}
		}
		submitted := MarkOwnerConfirmed(fresh, confirmIdx)
		startReadyOnly := rapid.Bool().Draw(rt, "start_ready_only")
		started := rapid.Bool().Draw(rt, "started")

		type taskState struct {
			index    int
			deferred bool
			skipped  bool
		}
		tasks := make([]taskState, n)
		initialDeferred := make([]bool, n)
		for i := range tasks {
			tasks[i].index = i
			tasks[i].deferred = rapid.Bool().Draw(rt, "deferred")
			initialDeferred[i] = tasks[i].deferred
			tasks[i].skipped = fresh[i].Revision == "" && fresh[i].Reason == "" || rapid.Bool().Draw(rt, "skipped")
		}
		skipIndices := make([]int, 0, n)
		for i := range n {
			if rapid.Bool().Draw(rt, "skip") {
				skipIndices = append(skipIndices, i)
			}
		}
		initialStages := map[int]assistantwire.RolePipelineStage{}
		for i := range n {
			if rapid.Bool().Draw(rt, "has_stage") {
				initialStages[i] = assistantwire.RolePipelineStage{Role: "@dev", Prompt: "work"}
			}
		}
		review := PlanReview{
			review:        assistantwire.PlanPermissionReview{Permissions: fresh, ReadyCount: readyCount, BlockedCount: blockedCount},
			initialStages: initialStages,
		}

		excluded := map[int]bool{}
		deferredCalls := map[int]int{}
		deferredVal := map[int]bool{}
		prepared := map[int]assistantwire.RolePipelineStage{}
		preparedCalls := map[int]int{}
		applied := map[int]assistantwire.TaskPermissionPreview{}
		appliedCalls := map[int]int{}
		run := func(planStarted bool) error {
			return ConfirmPlanTasks(context.Background(), submitted, review, startReadyOnly, planStarted, tasks,
				func(tk *taskState) bool { return tk.deferred },
				func(tk *taskState) bool { return tk.skipped },
				skipIndices,
				func(i int) { excluded[i] = true },
				func(tk *taskState, d bool) {
					deferredCalls[tk.index]++
					deferredVal[tk.index] = d
					tk.deferred = d
				},
				func(i int, _ *taskState, st assistantwire.RolePipelineStage) {
					preparedCalls[i]++
					prepared[i] = st
				},
				func(tk *taskState, p assistantwire.TaskPermissionPreview) {
					appliedCalls[tk.index]++
					applied[tk.index] = p
				})
		}

		wantReady, wantBlocked := readyCount, blockedCount
		for i := range min(len(submitted), len(fresh)) {
			if ownerConfirms(submitted[i], fresh[i]) {
				wantReady++
				wantBlocked--
			}
		}
		wantErr := wantBlocked > 0 && (!startReadyOnly || wantReady == 0)
		err := run(started)
		if wantErr {
			if err == nil {
				rt.Fatalf("ConfirmPlanTasks accepted blocked review (ready=%d blocked=%d startReadyOnly=%v)", readyCount, blockedCount, startReadyOnly)
			}
			if len(excluded)+len(deferredCalls)+len(preparedCalls)+len(appliedCalls) != 0 {
				rt.Fatal("refused ConfirmPlanTasks invoked callbacks")
			}
			return
		}
		if err != nil {
			rt.Fatalf("ConfirmPlanTasks error = %v, want nil", err)
		}
		for i := range tasks {
			if started && !initialDeferred[i] {
				if !excluded[i] || deferredCalls[i] != 0 || preparedCalls[i] != 0 || appliedCalls[i] != 0 {
					rt.Fatalf("terminal row %d was reprocessed: excluded=%v deferredCalls=%d prepared=%d applied=%d",
						i, excluded[i], deferredCalls[i], preparedCalls[i], appliedCalls[i])
				}
				continue
			}
			row := fresh[i]
			if ownerConfirms(submitted[i], row) {
				row = asOwnerConfirmed(row)
			}
			deferred := row.Reason != "" && !ownerConfirmed(row)
			if deferredCalls[i] != 1 || deferredVal[i] != deferred {
				rt.Fatalf("row %d markDeferred calls=%d val=%v, want 1 and %v", i, deferredCalls[i], deferredVal[i], deferred)
			}
			if deferred {
				if !excluded[i] || preparedCalls[i] != 0 || appliedCalls[i] != 0 {
					rt.Fatalf("deferred row %d was applied: excluded=%v prepared=%d applied=%d", i, excluded[i], preparedCalls[i], appliedCalls[i])
				}
				continue
			}
			if tasks[i].skipped || slices.Contains(skipIndices, i) {
				if preparedCalls[i] != 0 || appliedCalls[i] != 0 {
					rt.Fatalf("skipped row %d was applied: prepared=%d applied=%d", i, preparedCalls[i], appliedCalls[i])
				}
				continue
			}
			if stage, ok := review.InitialStage(i); ok {
				if preparedCalls[i] != 1 || !reflect.DeepEqual(prepared[i], stage) {
					rt.Fatalf("row %d prepared=%d stage=%+v, want 1 and %+v", i, preparedCalls[i], prepared[i], stage)
				}
			} else if preparedCalls[i] != 0 {
				rt.Fatalf("row %d without an initial stage prepared %d times", i, preparedCalls[i])
			}
			if appliedCalls[i] != 1 || !reflect.DeepEqual(applied[i], row) {
				rt.Fatalf("row %d applied=%d preview=%+v, want 1 and %+v", i, appliedCalls[i], applied[i], row)
			}
		}

		// A second confirmation after the plan started is terminal: every row
		// is excluded and nothing is applied or prepared again.
		appliedBefore := len(appliedCalls)
		preparedBefore := len(preparedCalls)
		if err := run(true); err != nil {
			rt.Fatalf("second confirmation error = %v, want nil", err)
		}
		if len(appliedCalls) != appliedBefore || len(preparedCalls) != preparedBefore {
			rt.Fatalf("second confirmation applied or prepared again: applied %d -> %d, prepared %d -> %d",
				appliedBefore, len(appliedCalls), preparedBefore, len(preparedCalls))
		}
		for i := range tasks {
			if !excluded[i] {
				rt.Fatalf("row %d was not excluded after the plan started", i)
			}
			if appliedCalls[i] > 1 || preparedCalls[i] > 1 {
				rt.Fatalf("row %d was applied %d or prepared %d times across both confirmations", i, appliedCalls[i], preparedCalls[i])
			}
		}
	})
}
