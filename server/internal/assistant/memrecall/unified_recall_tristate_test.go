package memrecall_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/memrecall"
	"pgregory.net/rapid"
)

type providerRecallCaller struct {
	fakeRecallCaller
	extID string
}

func (p *providerRecallCaller) MemoryRecallWithProvider(ctx context.Context, provider string, params wire.MemoryRecallParams) (wire.MemoryRecallResult, string, error) {
	res, err := p.fakeRecallCaller.MemoryRecall(ctx, provider, params)
	return res, p.extID, err
}

func TestUnifiedRecallItemAllowedRunsBeforeRenderingAndAccounting(t *testing.T) {
	own := memrecall.NewSpaceOwnership("", "general").WithOwnerPersonal(true).WithSpaceKnown(true).WithRole("main")
	const sharedText = "Verify deployment checklist before release."
	const blockedLargeText = "Blocked long todo-bound entry that must not consume recall byte budget at all."

	caller := &providerRecallCaller{
		extID: " qa-ext-a ",
		fakeRecallCaller: fakeRecallCaller{
			handle: func(_ context.Context, _ string, _ wire.MemoryRecallParams) (wire.MemoryRecallResult, error) {
				return wire.MemoryRecallResult{
					Items: []wire.MemoryRecallItem{
						{ID: "blocked-dup", Text: sharedText, Status: wire.MemoryRecallItemStatusActive, Domain: wire.MemoryBriefDomainWork},
						{ID: "blocked-big", Text: blockedLargeText, Status: wire.MemoryRecallItemStatusActive, Domain: wire.MemoryBriefDomainWork},
						{ID: "allowed-plain", Text: sharedText, Status: wire.MemoryRecallItemStatusActive, Domain: wire.MemoryBriefDomainWork},
					},
					TotalBytes: 256,
				}, nil
			},
		},
	}

	var seenCalls []string
	ledger := memrecall.NewTurnRecallLedger(8)
	dedup := memrecall.NewTurnDedup()
	in := memrecall.NewUnifiedRecallInput(true, "sess-guard", "deployment checklist", own).
		WithMaxBytes(len(sharedText)).
		WithItemAllowed(func(_ context.Context, source string, itemID wire.MemoryRecallItemID) bool {
			seenCalls = append(seenCalls, source+":"+string(itemID))
			return itemID == "allowed-plain"
		})

	out := memrecall.ExecuteUnifiedRecall(t.Context(), caller, ledger, dedup, in, nil, nil)
	if !out.Called() || out.FallbackLegacy() {
		t.Fatalf("unexpected outcome flags: %+v", out)
	}
	wantCalls := []string{"qa-ext-a:blocked-dup", "qa-ext-a:blocked-big", "qa-ext-a:allowed-plain"}
	if !slices.Equal(seenCalls, wantCalls) {
		t.Fatalf("guard calls = %q, want %q", seenCalls, wantCalls)
	}
	if !slices.Equal(out.Lines(), []string{sharedText}) {
		t.Fatalf("lines = %q, want [%q]", out.Lines(), sharedText)
	}
	if !slices.Equal(out.ItemIDs(), []wire.MemoryRecallItemID{"allowed-plain"}) {
		t.Fatalf("itemIDs = %q, want [allowed-plain]", out.ItemIDs())
	}
	if dedup.Has("blocked-dup", "") || dedup.Has("memory-extension:blocked-dup", "") ||
		dedup.Has("blocked-big", "") || dedup.Has("memory-extension:blocked-big", "") {
		t.Fatal("rejected item IDs leaked into TurnDedup")
	}
	if !dedup.Has("allowed-plain", "") || !dedup.Has("memory-extension:allowed-plain", "") {
		t.Fatal("allowed item ID missing from TurnDedup")
	}
	trigger, exclude := ledger.PlanUnifiedRecall("sess-guard")
	if trigger != wire.MemoryRecallTriggerPhaseShift {
		t.Fatalf("next trigger = %q, want phase_shift", trigger)
	}
	if !slices.Equal(exclude, []wire.MemoryRecallItemID{"allowed-plain"}) {
		t.Fatalf("ledger exclude IDs = %q, want [allowed-plain] only", exclude)
	}
}

func TestUnifiedRecallItemAllowedPassesEmptySourceForPlainCallerAndSkipsZeroItems(t *testing.T) {
	own := memrecall.NewSpaceOwnership("", "general").WithOwnerPersonal(true).WithSpaceKnown(true).WithRole("main")

	called := 0
	emptyCaller := &fakeRecallCaller{
		handle: func(_ context.Context, _ string, _ wire.MemoryRecallParams) (wire.MemoryRecallResult, error) {
			return wire.MemoryRecallResult{Items: []wire.MemoryRecallItem{}}, nil
		},
	}
	inEmpty := memrecall.NewUnifiedRecallInput(true, "sess-empty", "release notes", own).
		WithItemAllowed(func(context.Context, string, wire.MemoryRecallItemID) bool {
			called++
			return false
		})
	_ = memrecall.ExecuteUnifiedRecall(t.Context(), emptyCaller, memrecall.NewTurnRecallLedger(8), memrecall.NewTurnDedup(), inEmpty, nil, nil)
	if called != 0 {
		t.Fatalf("guard called %d times on empty items, want 0", called)
	}

	var gotSource string
	plainCaller := &fakeRecallCaller{
		handle: func(_ context.Context, _ string, _ wire.MemoryRecallParams) (wire.MemoryRecallResult, error) {
			return wire.MemoryRecallResult{
				Items: []wire.MemoryRecallItem{
					{ID: "plain-1", Text: "Plain caller rule.", Status: wire.MemoryRecallItemStatusActive, Domain: wire.MemoryBriefDomainWork},
				},
			}, nil
		},
	}
	inPlain := memrecall.NewUnifiedRecallInput(true, "sess-plain", "release notes", own).
		WithItemAllowed(func(_ context.Context, source string, _ wire.MemoryRecallItemID) bool {
			gotSource = source
			return false
		})
	out := memrecall.ExecuteUnifiedRecall(t.Context(), plainCaller, memrecall.NewTurnRecallLedger(8), memrecall.NewTurnDedup(), inPlain, nil, nil)
	if gotSource != "" || len(out.Lines()) != 0 || len(out.ItemIDs()) != 0 {
		t.Fatalf("plain caller source=%q lines=%v ids=%v", gotSource, out.Lines(), out.ItemIDs())
	}
}

func TestUnifiedRecallItemGuardProperties(t *testing.T) {
	own := memrecall.NewSpaceOwnership("", "general").WithOwnerPersonal(true).WithSpaceKnown(true).WithRole("main")
	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(0, 12).Draw(rt, "count")
		source := rapid.SampledFrom([]string{"", "ext-a", "ext-b"}).Draw(rt, "source")
		items := make([]wire.MemoryRecallItem, n)
		allowByID := make(map[wire.MemoryRecallItemID]bool, n)
		for i := range n {
			id := wire.MemoryRecallItemID(fmt.Sprintf("item-%d", i))
			allowed := rapid.Bool().Draw(rt, fmt.Sprintf("allow-%d", i))
			allowByID[id] = allowed
			items[i] = wire.MemoryRecallItem{
				ID:     id,
				Text:   fmt.Sprintf("Distinct rule line number %d.", i),
				Status: wire.MemoryRecallItemStatusActive,
				Domain: wire.MemoryBriefDomainWork,
			}
		}

		caller := &providerRecallCaller{
			extID: source,
			fakeRecallCaller: fakeRecallCaller{
				handle: func(_ context.Context, _ string, _ wire.MemoryRecallParams) (wire.MemoryRecallResult, error) {
					return wire.MemoryRecallResult{Items: items, TotalBytes: 1024}, nil
				},
			},
		}
		ledger := memrecall.NewTurnRecallLedger(8)
		dedup := memrecall.NewTurnDedup()
		in := memrecall.NewUnifiedRecallInput(true, "sess-prop", "release checklist", own).
			WithItemAllowed(func(_ context.Context, gotSrc string, itemID wire.MemoryRecallItemID) bool {
				if gotSrc != strings.TrimSpace(source) {
					rt.Fatalf("source = %q, want %q", gotSrc, strings.TrimSpace(source))
				}
				return allowByID[itemID]
			})

		out := memrecall.ExecuteUnifiedRecall(t.Context(), caller, ledger, dedup, in, nil, nil)

		var wantIDs []wire.MemoryRecallItemID
		var wantLines []string
		for _, it := range items {
			if allowByID[it.ID] {
				wantIDs = append(wantIDs, it.ID)
				wantLines = append(wantLines, it.Text)
			} else {
				if dedup.Has(string(it.ID), "") || dedup.Has("memory-extension:"+string(it.ID), "") {
					rt.Fatalf("rejected item %q leaked into TurnDedup", it.ID)
				}
			}
		}
		if !slices.Equal(out.ItemIDs(), wantIDs) {
			rt.Fatalf("ItemIDs = %q, want %q", out.ItemIDs(), wantIDs)
		}
		if !slices.Equal(out.Lines(), wantLines) {
			rt.Fatalf("Lines = %q, want %q", out.Lines(), wantLines)
		}
		_, exclude := ledger.PlanUnifiedRecall("sess-prop")
		if !slices.Equal(exclude, wantIDs) {
			rt.Fatalf("ledger exclude = %q, want %q", exclude, wantIDs)
		}
	})
}

func TestActiveRecallItemAllowedRunsBeforeBudgetAndLedgerAccounting(t *testing.T) {
	own := memrecall.NewSpaceOwnership("", "general").WithOwnerPersonal(true).WithSpaceKnown(true).WithRole("main")
	const sharedText = "Verify staging rollback steps."
	caller := &providerRecallCaller{
		extID: " qa-active-ext ",
		fakeRecallCaller: fakeRecallCaller{
			handle: func(_ context.Context, _ string, _ wire.MemoryRecallParams) (wire.MemoryRecallResult, error) {
				return wire.MemoryRecallResult{
					Items: []wire.MemoryRecallItem{
						{ID: "closed-dup", Text: sharedText, Status: wire.MemoryRecallItemStatusActive, Domain: wire.MemoryBriefDomainWork},
						{ID: "closed-extra", Text: "Blocked second item.", Status: wire.MemoryRecallItemStatusActive, Domain: wire.MemoryBriefDomainWork},
						{ID: "open-ok", Text: sharedText, Status: wire.MemoryRecallItemStatusActive, Domain: wire.MemoryBriefDomainWork},
					},
					TotalBytes: 256,
				}, nil
			},
		},
	}
	var calls []string
	ledger := memrecall.NewTurnRecallLedger(8)
	in := memrecall.NewActiveRecallInput(true, "sess-active-guard", "rollback steps", own).
		WithMaxItems(1).
		WithMaxBytes(len(sharedText)).
		WithItemAllowed(func(_ context.Context, source string, itemID wire.MemoryRecallItemID) bool {
			calls = append(calls, source+":"+string(itemID))
			return itemID == "open-ok"
		})
	out := memrecall.ExecuteActiveRecall(t.Context(), caller, ledger, in, nil, nil)
	wantCalls := []string{"qa-active-ext:closed-dup", "qa-active-ext:closed-extra", "qa-active-ext:open-ok"}
	if !slices.Equal(calls, wantCalls) {
		t.Fatalf("active guard calls = %q, want %q", calls, wantCalls)
	}
	if len(out.Items()) != 1 || out.Items()[0].ID() != "open-ok" || out.Extension() != "qa-active-ext" {
		t.Fatalf("active outcome = items=%+v ext=%q", out.Items(), out.Extension())
	}
	exclude := ledger.ActiveRecallExcludeIDs("sess-active-guard")
	if !slices.Equal(exclude, []wire.MemoryRecallItemID{"open-ok"}) {
		t.Fatalf("active exclude = %q, want [open-ok] only", exclude)
	}
}

func TestToolErrorRecallItemAllowedAndProviderSource(t *testing.T) {
	own := memrecall.NewSpaceOwnership("", "general").WithOwnerPersonal(true).WithSpaceKnown(true).WithRole("main")
	caller := &providerRecallCaller{
		extID: " qa-err-ext ",
		fakeRecallCaller: fakeRecallCaller{
			handle: func(_ context.Context, _ string, _ wire.MemoryRecallParams) (wire.MemoryRecallResult, error) {
				return wire.MemoryRecallResult{
					Items: []wire.MemoryRecallItem{
						{ID: "err-closed", DoInstead: "blocked closed antidote", Status: wire.MemoryRecallItemStatusActive, Domain: wire.MemoryBriefDomainWork},
						{ID: "err-open", DoInstead: "allowed safe antidote", Status: wire.MemoryRecallItemStatusActive, Domain: wire.MemoryBriefDomainWork},
					},
					TotalBytes: 128,
				}, nil
			},
		},
	}
	var calls []string
	ledger := memrecall.NewTurnRecallLedger(8)
	in := memrecall.NewToolErrorInput(true, "sess-err-guard", "go_test", "exit_1", own).
		WithItemAllowed(func(_ context.Context, source string, itemID wire.MemoryRecallItemID) bool {
			calls = append(calls, source+":"+string(itemID))
			return itemID == "err-open"
		})
	reply := memrecall.ExecuteToolErrorRecall(t.Context(), caller, ledger, in)
	if !slices.Equal(calls, []string{"qa-err-ext:err-closed", "qa-err-ext:err-open"}) {
		t.Fatalf("tool_error guard calls = %q", calls)
	}
	if reply.ItemID != "err-open" || reply.Antidote != "allowed safe antidote" {
		t.Fatalf("tool_error reply = %+v", reply)
	}
	if seen := ledger.ToolErrorSeenIDs("sess-err-guard"); !slices.Equal(seen, []wire.MemoryRecallItemID{"err-open"}) {
		t.Fatalf("tool_error seen = %q, want [err-open] only", seen)
	}
}

func TestActiveAndToolErrorRecallItemGuardProperties(t *testing.T) {
	own := memrecall.NewSpaceOwnership("", "general").WithOwnerPersonal(true).WithSpaceKnown(true).WithRole("main")
	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(0, 8).Draw(rt, "count")
		source := rapid.SampledFrom([]string{"", "ext-a", "ext-b"}).Draw(rt, "source")
		items := make([]wire.MemoryRecallItem, n)
		allowByID := make(map[wire.MemoryRecallItemID]bool, n)
		var wantAllowed []wire.MemoryRecallItemID
		for i := range n {
			id := wire.MemoryRecallItemID(fmt.Sprintf("item-%d", i))
			allowed := rapid.Bool().Draw(rt, fmt.Sprintf("allow-%d", i))
			allowByID[id] = allowed
			if allowed {
				wantAllowed = append(wantAllowed, id)
			}
			items[i] = wire.MemoryRecallItem{
				ID:        id,
				Text:      fmt.Sprintf("Active rule line %d.", i),
				DoInstead: fmt.Sprintf("Safe tool fix %d.", i),
				Status:    wire.MemoryRecallItemStatusActive,
				Domain:    wire.MemoryBriefDomainWork,
			}
		}

		caller := &providerRecallCaller{
			extID: source,
			fakeRecallCaller: fakeRecallCaller{
				handle: func(_ context.Context, _ string, _ wire.MemoryRecallParams) (wire.MemoryRecallResult, error) {
					return wire.MemoryRecallResult{Items: items, TotalBytes: 1024}, nil
				},
			},
		}
		guard := func(_ context.Context, gotSrc string, itemID wire.MemoryRecallItemID) bool {
			if gotSrc != strings.TrimSpace(source) {
				rt.Fatalf("source = %q, want %q", gotSrc, strings.TrimSpace(source))
			}
			return allowByID[itemID]
		}

		activeLedger := memrecall.NewTurnRecallLedger(8)
		activeOut := memrecall.ExecuteActiveRecall(t.Context(), caller, activeLedger,
			memrecall.NewActiveRecallInput(true, "sess-active-prop", "rollback check", own).WithItemAllowed(guard),
			nil, nil)
		wantActive := wantAllowed[:min(len(wantAllowed), memrecall.ActiveRecallMaxItems)]
		gotActive := make([]wire.MemoryRecallItemID, 0, len(activeOut.Items()))
		for _, it := range activeOut.Items() {
			gotActive = append(gotActive, wire.MemoryRecallItemID(it.ID()))
		}
		if !slices.Equal(gotActive, wantActive) {
			rt.Fatalf("active items = %q, want %q", gotActive, wantActive)
		}
		if exclude := activeLedger.ActiveRecallExcludeIDs("sess-active-prop"); len(exclude) != len(wantActive) {
			rt.Fatalf("active exclude len = %d (%q), want %d (%q)", len(exclude), exclude, len(wantActive), wantActive)
		}

		errLedger := memrecall.NewTurnRecallLedger(8)
		errReply := memrecall.ExecuteToolErrorRecall(t.Context(), caller, errLedger,
			memrecall.NewToolErrorInput(true, "sess-err-prop", "go_test", "exit_1", own).WithItemAllowed(guard))
		if len(wantAllowed) == 0 {
			if errReply.ItemID != "" || errReply.Antidote != "" || len(errLedger.ToolErrorSeenIDs("sess-err-prop")) != 0 {
				rt.Fatalf("disallowed tool_error leaked: reply=%+v seen=%q", errReply, errLedger.ToolErrorSeenIDs("sess-err-prop"))
			}
		} else {
			if string(errReply.ItemID) != string(wantAllowed[0]) {
				rt.Fatalf("tool_error ItemID = %q, want first allowed %q", errReply.ItemID, wantAllowed[0])
			}
			if seen := errLedger.ToolErrorSeenIDs("sess-err-prop"); !slices.Equal(seen, []wire.MemoryRecallItemID{wantAllowed[0]}) {
				rt.Fatalf("tool_error seen = %q, want [%q]", seen, wantAllowed[0])
			}
		}
	})
}
