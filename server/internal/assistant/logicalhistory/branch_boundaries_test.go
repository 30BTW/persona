package logicalhistory

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

type pagedTranscriptDevices struct {
	ports.Devices
	items          []proto.Item
	branches       []proto.BranchPoint
	pageSize       int
	emitFromSeq    bool
	beforeSeqCalls []int
	emptyPageGap   map[int]int // before_seq -> from_seq for an empty non-item page
}

func (d *pagedTranscriptDevices) CallNode(_ context.Context, _, method string, raw json.RawMessage) (json.RawMessage, error) {
	switch method {
	case assistantwire.DeviceSessionBranches:
		return json.Marshal(map[string]any{"branches": d.branches})
	case assistantwire.DeviceSessionItems:
		var p struct {
			Limit     int `json:"limit"`
			BeforeSeq int `json:"before_seq"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		d.beforeSeqCalls = append(d.beforeSeqCalls, p.BeforeSeq)
		if gapFrom, ok := d.emptyPageGap[p.BeforeSeq]; ok {
			return json.Marshal(map[string]any{
				"history":  "h1",
				"items":    []proto.Item{},
				"from_seq": gapFrom,
				"has_more": true,
			})
		}
		var eligible []proto.Item
		for _, it := range d.items {
			if p.BeforeSeq > 0 && it.Seq >= p.BeforeSeq {
				continue
			}
			eligible = append(eligible, it)
		}
		limit := d.pageSize
		if limit <= 0 || (p.Limit > 0 && p.Limit < limit) {
			limit = p.Limit
		}
		start := max(0, len(eligible)-limit)
		page := eligible[start:]
		hasMore := start > 0
		res := map[string]any{
			"history":  "h1",
			"items":    page,
			"has_more": hasMore,
		}
		if d.emitFromSeq {
			from := 0
			if hasMore && len(page) > 0 {
				from = page[0].Seq - 1
			}
			res["from_seq"] = from
		}
		return json.Marshal(res)
	}
	return json.RawMessage(`{}`), nil
}

type pagedBranchHost struct {
	fakeHost
	devs ports.Devices
}

func (h pagedBranchHost) PhysicalDevices() ports.Devices { return h.devs }

type waitingPreviewStore struct {
	*platformtest.MemStore
	waiting int
}

func (s *waitingPreviewStore) ConversationInputUnsettled(context.Context, string, string) (bool, error) {
	return false, nil
}

func (s *waitingPreviewStore) ConversationInputsWaiting(context.Context, string, string) (int, error) {
	return s.waiting, nil
}

func TestReadBackFromSeqBoundaryAndFirstSeq(t *testing.T) {
	base := time.Date(2026, 2, 1, 10, 0, 0, 0, time.UTC)
	items := make([]proto.Item, 5)
	for i := range items {
		seq := i + 1
		items[i] = proto.Item{
			ID:   fmt.Sprintf("u%d#0", seq),
			Seq:  seq,
			TS:   base.Add(time.Duration(seq) * time.Minute),
			Role: "user",
			Kind: proto.KindText,
			Text: fmt.Sprintf("turn %d", seq),
		}
	}

	t.Run("preserves boundary item and seq 1 with exclusive from_seq", func(t *testing.T) {
		devs := &pagedTranscriptDevices{items: items, pageSize: 2, emitFromSeq: true}
		c := New(pagedBranchHost{fakeHost{platformtest.NewBase(t)}, devs}, nil)
		got, _, whole := c.readBack(t.Context(), "server", "chat", nil, false, func([]proto.Item, bool) bool {
			return false
		})
		if !whole {
			t.Fatalf("expected whole=true after reading all pages, got whole=false (calls=%v)", devs.beforeSeqCalls)
		}
		var seqs []int
		for _, it := range got {
			seqs = append(seqs, it.Seq)
		}
		if want := []int{1, 2, 3, 4, 5}; !slices.Equal(seqs, want) {
			t.Fatalf("readBack dropped items across from_seq boundaries: got seqs %v, want %v (before_seq calls=%v)", seqs, want, devs.beforeSeqCalls)
		}
	})

	t.Run("preserves seq 1 when from_seq equals 1 with has_more true", func(t *testing.T) {
		devs := &pagedTranscriptDevices{items: items[:3], pageSize: 2, emitFromSeq: true}
		c := New(pagedBranchHost{fakeHost{platformtest.NewBase(t)}, devs}, nil)
		got, _, whole := c.readBack(t.Context(), "server", "chat", nil, false, func([]proto.Item, bool) bool {
			return false
		})
		if !whole {
			t.Fatalf("expected whole=true, got false (calls=%v)", devs.beforeSeqCalls)
		}
		var seqs []int
		for _, it := range got {
			seqs = append(seqs, it.Seq)
		}
		if want := []int{1, 2, 3}; !slices.Equal(seqs, want) {
			t.Fatalf("readBack dropped seq 1 when from_seq=1: got seqs %v, want %v (calls=%v)", seqs, want, devs.beforeSeqCalls)
		}
	})

	t.Run("advances past empty non-item page when from_seq is present", func(t *testing.T) {
		devs := &pagedTranscriptDevices{
			items:        items[:2],
			pageSize:     2,
			emitFromSeq:  true,
			emptyPageGap: map[int]int{0: 2},
		}
		c := New(pagedBranchHost{fakeHost{platformtest.NewBase(t)}, devs}, nil)
		got, _, whole := c.readBack(t.Context(), "server", "chat", nil, false, func([]proto.Item, bool) bool {
			return false
		})
		if !whole || len(got) != 2 || got[0].Seq != 1 || got[1].Seq != 2 {
			t.Fatalf("readBack failed to advance past empty page: whole=%v got=%+v calls=%v", whole, got, devs.beforeSeqCalls)
		}
	})
}

func TestReadActiveItemsForBranchMetaFromSeqBoundary(t *testing.T) {
	base := time.Date(2026, 2, 1, 10, 0, 0, 0, time.UTC)
	items := []proto.Item{
		{ID: "u1#0", Seq: 1, TS: base, Role: "user", Kind: proto.KindText, Text: "first"},
		{ID: "a1#0", Seq: 2, TS: base.Add(time.Minute), Role: "assistant", Kind: proto.KindText, Text: "reply 1"},
		{ID: "u2#0", Seq: 3, TS: base.Add(2 * time.Minute), Role: "user", Kind: proto.KindText, Text: "second"},
		{ID: "a2#0", Seq: 4, TS: base.Add(3 * time.Minute), Role: "assistant", Kind: proto.KindText, Text: "reply 2"},
	}
	devs := &pagedTranscriptDevices{items: items, pageSize: 2, emitFromSeq: true}
	c := New(pagedBranchHost{fakeHost{platformtest.NewBase(t)}, devs}, nil)
	got, whole := c.readActiveItemsForBranchMeta(t.Context(), "server", "chat", nil, map[proto.LineUUID]bool{"a1": true, "u1": true}, "")
	if !whole {
		t.Fatalf("expected whole=true after reading to start, got false (calls=%v)", devs.beforeSeqCalls)
	}
	var seqs []int
	for _, it := range got {
		seqs = append(seqs, it.Seq)
	}
	if want := []int{1, 2, 3, 4}; !slices.Equal(seqs, want) {
		t.Fatalf("readActiveItemsForBranchMeta dropped boundary items: got seqs %v, want %v (calls=%v)", seqs, want, devs.beforeSeqCalls)
	}
}

func TestOverlayBranchesRootAnchorRequiresConversationStart(t *testing.T) {
	ctx := t.Context()

	setup := func(t *testing.T) *Component {
		t.Helper()
		c := New(branchHost{fakeHost{platformtest.NewBase(t)}, &branchNode{}}, nil)
		if _, err := c.SnapshotBranch(ctx, db.ConversationBranchSnapshot{
			ID: "br_root", GroupID: "bg_root", MachineID: "server", SessionID: "chat",
			AnchorItemID: "", ReplacedItemID: "u1_old#0", Kind: proto.BranchKindRewind,
			Preview: "old opening", Items: []proto.Item{{ID: "u1_old#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: "old opening"}},
			CreatedAt: time.Date(2026, 2, 1, 10, 0, 0, 0, time.UTC),
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := c.CommitPendingBranch(ctx, "br_root"); err != nil {
			t.Fatal(err)
		}
		return c
	}

	t.Run("has_more tail page does not bind opening branch to later turn", func(t *testing.T) {
		c := setup(t)
		req := json.RawMessage(`{"session_id":"chat","turns":1}`)
		resp := json.RawMessage(`{"history":"h1","has_more":true,"items":[{"id":"u9#0","seq":17,"role":"user","kind":"text","text":"later turn"}]}`)
		out := c.OverlayBranches(ctx, "server", req, resp)
		branches, err := c.listCommittedBranches(ctx, "server", "chat")
		if err != nil || len(branches) != 1 {
			t.Fatalf("branches=%+v err=%v", branches, err)
		}
		if branches[0].SupersededByItemID != "" {
			t.Fatalf("opening branch bound to unrelated later turn on has_more page: %q (out=%s)", branches[0].SupersededByItemID, out)
		}
	})

	t.Run("after_seq delta does not bind opening branch or emit ghost tail_branches", func(t *testing.T) {
		c := setup(t)
		req := json.RawMessage(`{"session_id":"chat","after_seq":10}`)
		respUser := json.RawMessage(`{"history":"h1","from_seq":10,"to_seq":11,"more_after":false,"items":[{"id":"u6#0","seq":11,"role":"user","kind":"text","text":"delta turn"}]}`)
		_ = c.OverlayBranches(ctx, "server", req, respUser)
		branches, err := c.listCommittedBranches(ctx, "server", "chat")
		if err != nil || len(branches) != 1 {
			t.Fatalf("branches=%+v err=%v", branches, err)
		}
		if branches[0].SupersededByItemID != "" {
			t.Fatalf("opening branch bound on after_seq delta: %q", branches[0].SupersededByItemID)
		}

		respAssistantOnly := json.RawMessage(`{"history":"h1","from_seq":10,"to_seq":11,"more_after":false,"items":[{"id":"a5#0","seq":11,"role":"assistant","kind":"text","text":"reply"}]}`)
		out := c.OverlayBranches(ctx, "server", req, respAssistantOnly)
		var decoded struct {
			TailBranches []proto.BranchSummary `json:"tail_branches"`
		}
		if err := json.Unmarshal(out, &decoded); err != nil {
			t.Fatal(err)
		}
		if len(decoded.TailBranches) != 0 {
			t.Fatalf("emitted ghost tail_branches on after_seq delta: %+v", decoded.TailBranches)
		}
	})

	t.Run("has_more assistant-only tail page does not emit ghost tail_branches", func(t *testing.T) {
		c := setup(t)
		req := json.RawMessage(`{"session_id":"chat","limit":1}`)
		resp := json.RawMessage(`{"history":"h1","has_more":true,"items":[{"id":"a5#0","seq":10,"role":"assistant","kind":"text","text":"reply"}]}`)
		out := c.OverlayBranches(ctx, "server", req, resp)
		var decoded struct {
			TailBranches []proto.BranchSummary `json:"tail_branches"`
		}
		if err := json.Unmarshal(out, &decoded); err != nil {
			t.Fatal(err)
		}
		if len(decoded.TailBranches) != 0 {
			t.Fatalf("emitted ghost tail_branches on has_more page: %+v", decoded.TailBranches)
		}
	})
}

func TestReadBranchGroupsForPayloadPartialTailDoesNotMisbindRootAnchor(t *testing.T) {
	ctx := t.Context()
	base := time.Date(2026, 2, 1, 10, 0, 0, 0, time.UTC)
	devs := &pagedTranscriptDevices{
		pageSize:    2,
		emitFromSeq: true,
		items: []proto.Item{
			{ID: "u1_real#0", Seq: 1, TS: base, Role: "user", Kind: proto.KindText, Text: "real first"},
			{ID: "a1#0", Seq: 2, TS: base.Add(time.Minute), Role: "assistant", Kind: proto.KindText, Text: "reply 1"},
			{ID: "a2#0", Seq: 3, TS: base.Add(2 * time.Minute), Role: "assistant", Kind: proto.KindText, Text: "anchor 2"},
			{ID: "u3#0", Seq: 4, TS: base.Add(3 * time.Minute), Role: "user", Kind: proto.KindText, Text: "third turn"},
		},
		branches: []proto.BranchPoint{
			{RootUUID: "u3_old", AnchorUUID: "a2", SupersededUUID: "u3", Preview: "old third", ItemCount: 1, Manual: true},
		},
	}
	c := New(pagedBranchHost{fakeHost{platformtest.NewBase(t)}, devs}, nil)
	hubBranches := []db.ConversationBranch{
		{
			ID: "br_root", GroupID: "bg_root", MachineID: "server", SessionID: "chat",
			AnchorItemID: "", ReplacedItemID: "u1_old#0", ItemCount: 1, State: proto.BranchStateCommitted,
		},
	}
	groups := c.readBranchGroupsForPayload(ctx, "server", "chat", hubBranches)
	for _, g := range groups {
		if g.groupID == "bg_root" && g.entries[0].branch.SupersededByItemID == "u3#0" {
			t.Fatalf("opening branch mis-bound to later turn u3#0 from partial tail page: %+v", g.entries[0].branch)
		}
	}
}

func TestOverlayBranchesStalePageDoesNotSelfBindMultiRewindGroup(t *testing.T) {
	ctx := t.Context()
	c := New(branchHost{fakeHost{platformtest.NewBase(t)}, &branchNode{}}, nil)
	for _, snap := range []db.ConversationBranchSnapshot{
		{
			ID: "br_v1", GroupID: "bg_edit", MachineID: "server", SessionID: "chat",
			AnchorItemID: "a0#0", ReplacedItemID: "u1#0", Kind: proto.BranchKindRewind,
			Preview: "try 1", Items: []proto.Item{{ID: "u1#0", Seq: 2, Role: "user", Kind: proto.KindText, Text: "try 1"}},
			CreatedAt: time.Date(2026, 2, 1, 10, 0, 0, 0, time.UTC),
		},
		{
			ID: "br_v2", GroupID: "bg_edit", MachineID: "server", SessionID: "chat",
			AnchorItemID: "a0#0", ReplacedItemID: "u2#0", Kind: proto.BranchKindRewind,
			Preview: "try 2", Items: []proto.Item{{ID: "u2#0", Seq: 2, Role: "user", Kind: proto.KindText, Text: "try 2"}},
			CreatedAt: time.Date(2026, 2, 1, 10, 1, 0, 0, time.UTC),
		},
	} {
		if _, err := c.SnapshotBranch(ctx, snap); err != nil {
			t.Fatal(err)
		}
		if _, err := c.CommitPendingBranch(ctx, snap.ID); err != nil {
			t.Fatal(err)
		}
	}
	// Stale page captured before br_v2 truncated u2#0 must not bind bg_edit to u2#0 itself.
	req := json.RawMessage(`{"session_id":"chat","limit":80}`)
	stalePage := json.RawMessage(`{"history":"h1","items":[{"id":"a0#0","seq":1,"role":"assistant","kind":"text","text":"anchor"},{"id":"u2#0","seq":2,"role":"user","kind":"text","text":"try 2"}]}`)
	_ = c.OverlayBranches(ctx, "server", req, stalePage)
	branches, err := c.listCommittedBranches(ctx, "server", "chat")
	if err != nil || len(branches) != 2 {
		t.Fatalf("branches=%+v err=%v", branches, err)
	}
	for _, b := range branches {
		if b.SupersededByItemID == "u2#0" {
			t.Fatalf("stale page self-bound multi-rewind group to its own replaced item u2#0: %+v", branches)
		}
	}
}

func TestBranchJSONHelpersRejectNullPayload(t *testing.T) {
	ctx := t.Context()
	nullJSON := json.RawMessage(`null`)

	if _, err := editObject(nullJSON, func(doc map[string]json.RawMessage) {
		doc["report_cut"] = json.RawMessage("true")
	}); err == nil {
		t.Fatal("editObject accepted JSON null without error")
	}

	if got := attachBranchReplyFields(nullJSON, "br_1", "bg_1"); string(got) != "null" {
		t.Fatalf("attachBranchReplyFields(null) = %s, want null", got)
	}

	base := platformtest.NewBase(t)
	base.SetStore(&waitingPreviewStore{MemStore: base.MemStore(), waiting: 2})
	c := New(branchHost{fakeHost{base}, &branchNode{}}, nil)

	if got := c.PublicRewindPreview(ctx, assistantwire.DeviceSessionRewindPreview, "server", "chat", logwire.Segment{}, nullJSON); string(got) != "null" {
		t.Fatalf("PublicRewindPreview(null) = %s, want null", got)
	}

	if _, err := c.SnapshotBranch(ctx, db.ConversationBranchSnapshot{
		ID: "br_root", GroupID: "bg_root", MachineID: "server", SessionID: "chat",
		AnchorItemID: "", ReplacedItemID: "u1#0", Kind: proto.BranchKindRewind,
		Items: []proto.Item{{ID: "u1#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: "hi"}},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.CommitPendingBranch(ctx, "br_root"); err != nil {
		t.Fatal(err)
	}
	if got := c.OverlayBranches(ctx, "server", json.RawMessage(`{"session_id":"chat","limit":80}`), nullJSON); string(got) != "null" {
		t.Fatalf("OverlayBranches(null) = %s, want null", got)
	}
}

func TestNoteSendEditGroupPrunesExpiredAndCapsSize(t *testing.T) {
	c := New(fakeHost{platformtest.NewBase(t)}, nil)

	// Seed expired entries that are never read again.
	c.branches.mu.Lock()
	c.branches.pendingEdit = map[[2]string]pendingEditGroup{}
	oldAt := time.Now().UTC().Add(-2 * pendingEditGroupTTL)
	for i := range 50 {
		c.branches.pendingEdit[[2]string{"server", fmt.Sprintf("expired-%d", i)}] = pendingEditGroup{
			groupID: proto.BranchGroupID(fmt.Sprintf("bg-%d", i)),
			at:      oldAt,
		}
	}
	c.branches.mu.Unlock()

	c.NoteSendEditGroup("server", json.RawMessage(`{"session_id":"fresh","edit_group_id":"bg-fresh"}`))
	c.branches.mu.Lock()
	afterPrune := len(c.branches.pendingEdit)
	c.branches.mu.Unlock()
	if afterPrune != 1 {
		t.Fatalf("NoteSendEditGroup failed to prune expired entries: len=%d, want 1", afterPrune)
	}

	// Verify hard cap bounds growth even when all entries are fresh.
	for i := range pendingEditGroupMax + 128 {
		raw := json.RawMessage(fmt.Sprintf(`{"session_id":"s-%d","edit_group_id":"bg-%d"}`, i, i))
		c.NoteSendEditGroup("server", raw)
	}
	c.branches.mu.Lock()
	gotLen := len(c.branches.pendingEdit)
	c.branches.mu.Unlock()
	if gotLen > pendingEditGroupMax {
		t.Fatalf("pendingEdit grew unbounded: len=%d, cap=%d", gotLen, pendingEditGroupMax)
	}
}

func TestRapidReadBackPagingCompleteAndMonotonic(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		count := rapid.IntRange(1, 16).Draw(rt, "count")
		pageSize := rapid.IntRange(1, 6).Draw(rt, "pageSize")
		emitFromSeq := rapid.Bool().Draw(rt, "emitFromSeq")
		// Choose strictly increasing seq values (may include non-item line gaps).
		items := make([]proto.Item, count)
		seq := 0
		base := time.Date(2026, 2, 1, 10, 0, 0, 0, time.UTC)
		wantSeqs := make([]int, count)
		for i := range count {
			seq += rapid.IntRange(1, 3).Draw(rt, fmt.Sprintf("step_%d", i))
			wantSeqs[i] = seq
			items[i] = proto.Item{
				ID:   fmt.Sprintf("u%d#0", seq),
				Seq:  seq,
				TS:   base.Add(time.Duration(seq) * time.Second),
				Role: "user",
				Kind: proto.KindText,
				Text: fmt.Sprintf("msg %d", seq),
			}
		}
		devs := &pagedTranscriptDevices{items: items, pageSize: pageSize, emitFromSeq: emitFromSeq}
		c := New(pagedBranchHost{fakeHost{platformtest.NewBase(t)}, devs}, nil)
		got, _, whole := c.readBack(t.Context(), "server", "chat", nil, false, func([]proto.Item, bool) bool {
			return false
		})
		// Verify before_seq cursors strictly decrease after the initial 0 call.
		for i := 2; i < len(devs.beforeSeqCalls); i++ {
			if devs.beforeSeqCalls[i] >= devs.beforeSeqCalls[i-1] {
				rt.Fatalf("non-monotonic before_seq progression: %v", devs.beforeSeqCalls)
			}
		}
		maxReadable := branchSnapshotMaxPages * pageSize
		if count <= maxReadable {
			if !whole {
				rt.Fatalf("expected whole=true for count=%d pageSize=%d emitFromSeq=%v (calls=%v)", count, pageSize, emitFromSeq, devs.beforeSeqCalls)
			}
			gotSeqs := make([]int, len(got))
			for i, it := range got {
				gotSeqs[i] = it.Seq
			}
			if !slices.Equal(gotSeqs, wantSeqs) {
				rt.Fatalf("readBack seq mismatch: got %v want %v (pageSize=%d emitFromSeq=%v calls=%v)", gotSeqs, wantSeqs, pageSize, emitFromSeq, devs.beforeSeqCalls)
			}
		}
	})
}

func TestRapidOverlayRootAnchorInvariants(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		ctx := t.Context()
		c := New(branchHost{fakeHost{platformtest.NewBase(t)}, &branchNode{}}, nil)
		if _, err := c.SnapshotBranch(ctx, db.ConversationBranchSnapshot{
			ID: "br_root", GroupID: "bg_root", MachineID: "server", SessionID: "chat",
			AnchorItemID: "", ReplacedItemID: "u1_old#0", Kind: proto.BranchKindRewind,
			Preview: "opening", Items: []proto.Item{{ID: "u1_old#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: "opening"}},
			CreatedAt: time.Date(2026, 2, 1, 10, 0, 0, 0, time.UTC),
		}); err != nil {
			rt.Fatal(err)
		}
		if _, err := c.CommitPendingBranch(ctx, "br_root"); err != nil {
			rt.Fatal(err)
		}

		hasMore := rapid.Bool().Draw(rt, "hasMore")
		moreAfter := rapid.Bool().Draw(rt, "moreAfter")
		clearFloor := rapid.IntRange(0, 5).Draw(rt, "clearFloor")
		fromSeq := rapid.IntRange(0, 10).Draw(rt, "fromSeq")
		useAfter := rapid.Bool().Draw(rt, "useAfter")
		afterSeq := rapid.IntRange(0, 10).Draw(rt, "afterSeq")
		hasUserItem := rapid.Bool().Draw(rt, "hasUserItem")

		reqMap := map[string]any{"session_id": "chat", "limit": 20}
		if useAfter {
			reqMap["after_seq"] = afterSeq
		}
		reqRaw, _ := json.Marshal(reqMap)

		respItems := []proto.Item{{ID: "a9#0", Seq: 12, Role: "assistant", Kind: proto.KindText, Text: "reply"}}
		if hasUserItem {
			respItems = []proto.Item{{ID: "u9#0", Seq: 11, Role: "user", Kind: proto.KindText, Text: "later"}, respItems[0]}
		}
		respMap := map[string]any{
			"history":    "h1",
			"has_more":   hasMore,
			"more_after": moreAfter,
			"from_seq":   fromSeq,
			"items":      respItems,
		}
		if clearFloor > 0 {
			respMap["clear_floor_seq"] = clearFloor
		}
		respRaw, _ := json.Marshal(respMap)

		out := c.OverlayBranches(ctx, "server", reqRaw, respRaw)
		branches, err := c.listCommittedBranches(ctx, "server", "chat")
		if err != nil || len(branches) != 1 {
			rt.Fatalf("branches=%+v err=%v", branches, err)
		}
		var decoded struct {
			TailBranches []proto.BranchSummary `json:"tail_branches"`
		}
		if err := json.Unmarshal(out, &decoded); err != nil {
			rt.Fatal(err)
		}

		startsAtOrigin := !hasMore && (!useAfter || afterSeq <= clearFloor) && fromSeq <= clearFloor
		if !startsAtOrigin || moreAfter {
			if branches[0].SupersededByItemID != "" {
				rt.Fatalf("root-anchored branch bound when startsAtOrigin=%v moreAfter=%v: %q", startsAtOrigin, moreAfter, branches[0].SupersededByItemID)
			}
			if len(decoded.TailBranches) != 0 {
				rt.Fatalf("root-anchored ghost tail_branches emitted when startsAtOrigin=%v moreAfter=%v: %+v", startsAtOrigin, moreAfter, decoded.TailBranches)
			}
		} else if hasUserItem && branches[0].SupersededByItemID != "u9#0" {
			rt.Fatalf("expected root-anchored branch to bind at origin: %+v", branches[0])
		} else if !hasUserItem && len(decoded.TailBranches) != 1 {
			rt.Fatalf("expected root-anchored tail_branch at origin without user item, got %+v", decoded.TailBranches)
		}
	})
}
