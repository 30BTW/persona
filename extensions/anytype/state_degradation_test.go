package main

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func pushStateView(state string) *wire.View {
	return &wire.View{Sections: []wire.Section{{Items: []wire.Component{{
		Type:   wire.ComponentButton,
		Title:  "Create page",
		Action: &wire.Action{ID: "create", Push: &wire.Push{Title: "Create page", State: state}},
	}}}}}
}

func decodePushState(t *testing.T, encoded string) pageState {
	t.Helper()
	var st pageState
	if err := (&ext.UIRequest{UIParams: wire.UIParams{State: encoded}}).DecodeState(&st); err != nil {
		t.Fatalf("decode push state: %v", err)
	}
	return st
}

func TestObjectsCreatePushStateDegradesTypeFilterThenSpaceName(t *testing.T) {
	encoded, err := encodeCreatePushState("space-1", "Personal", "Page")
	if err != nil {
		t.Fatal(err)
	}
	full := decodePushState(t, encoded)
	if full.Mode != "create" || full.SpaceID != "space-1" || full.SpaceName != "Personal" || full.TypeFilter != "Page" || validDraftID(full.DraftID) != nil {
		t.Fatalf("full push state = %+v", full)
	}
	if err := wire.CheckView(pushStateView(encoded)); err != nil {
		t.Fatalf("full push state CheckView: %v", err)
	}

	hugeFilter := strings.Repeat("f", wire.StateMost)
	encoded, err = encodeCreatePushState("space-1", "Personal", hugeFilter)
	if err != nil {
		t.Fatal(err)
	}
	if len(encoded) > wire.StateMost {
		t.Fatalf("degraded filter push state is %d bytes", len(encoded))
	}
	noFilter := decodePushState(t, encoded)
	if noFilter.Mode != "create" || noFilter.SpaceID != "space-1" || noFilter.SpaceName != "Personal" || noFilter.TypeFilter != "" || validDraftID(noFilter.DraftID) != nil {
		t.Fatalf("type-filter degraded push state = %+v", noFilter)
	}
	if err := wire.CheckView(pushStateView(encoded)); err != nil {
		t.Fatalf("type-filter degraded push state CheckView: %v", err)
	}

	hugeName := strings.Repeat("n", wire.StateMost)
	encoded, err = encodeCreatePushState("space-1", hugeName, hugeFilter)
	if err != nil {
		t.Fatal(err)
	}
	if len(encoded) > wire.StateMost {
		t.Fatalf("degraded space-name push state is %d bytes", len(encoded))
	}
	noName := decodePushState(t, encoded)
	if noName.Mode != "create" || noName.SpaceID != "space-1" || noName.SpaceName != "" || noName.TypeFilter != "" || validDraftID(noName.DraftID) != nil {
		t.Fatalf("space-name degraded push state = %+v", noName)
	}
	if err := wire.CheckView(pushStateView(encoded)); err != nil {
		t.Fatalf("space-name degraded push state CheckView: %v", err)
	}
}

func nearLimitDetailState(t *testing.T, base pageState) pageState {
	t.Helper()
	start := wire.StateMost - len(ext.EncodeState(base)) - 64
	if start < 0 {
		start = 0
	}
	for n := start; n <= maxBodyChars && n <= start+512; n++ {
		base.Body = strings.Repeat("x", n)
		if len(ext.EncodeState(base)) <= wire.StateMost {
			toggled := base
			toggled.ShowMarkdown = true
			if len(ext.EncodeState(toggled)) > wire.StateMost {
				return base
			}
		}
	}
	t.Fatalf("could not size a near-limit detail state: %+v", base)
	return pageState{}
}

func TestDetailStateDegradesSpaceNameThenTypeFilter(t *testing.T) {
	item := sampleObject()
	f := newFilteredAnytype(t, []knowledgeObject{item})
	a := f.app()
	r := uiReq("en", 6)

	// Case A: toggling ShowMarkdown overflows; SpaceName is dropped first.
	baseA := nearLimitDetailState(t, pageState{Mode: "detail", SpaceID: "space-1", SpaceName: strings.Repeat("n", 120), ObjectID: item.ID, TypeFilter: "Page"})
	ra := uiReq("en", 6)
	ra.Action = "markdown"
	ra.State = ext.EncodeState(baseA)
	resA, err := a.action(t.Context(), ra)
	if err != nil || resA.View == nil {
		t.Fatalf("markdown toggle with near-limit state: %v %+v", err, resA)
	}
	if err := wire.CheckView(resA.View); err != nil {
		t.Fatalf("degraded space-name view CheckView: %v", err)
	}
	if len(resA.View.State) > wire.StateMost {
		t.Fatalf("degraded space-name state is %d bytes", len(resA.View.State))
	}
	dsA := decodeViewState(t, resA.View)
	if !dsA.ShowMarkdown || dsA.SpaceName != "" || dsA.TypeFilter != "Page" || dsA.ObjectID != item.ID {
		t.Fatalf("space-name degradation state = %+v", dsA)
	}
	if markdownComponentIn(resA.View) == nil {
		t.Fatal("degraded space-name view lost the markdown export")
	}

	// Direct detail view rendering with the overflowing toggled state also
	// degrades instead of emitting an oversized view state.
	toggledA := baseA
	toggledA.ShowMarkdown = true
	directA := detailViewWithToken(r, toggledA, item, testToken)
	if err := wire.CheckView(directA); err != nil {
		t.Fatalf("direct degraded detail view CheckView: %v", err)
	}
	if len(directA.State) > wire.StateMost || decodeViewState(t, directA).SpaceName != "" {
		t.Fatalf("direct degraded detail view state is %d bytes", len(directA.State))
	}

	// Case B: SpaceName is already empty, so TypeFilter is dropped next.
	baseB := nearLimitDetailState(t, pageState{Mode: "detail", SpaceID: "space-1", ObjectID: item.ID, TypeFilter: strings.Repeat("f", 64)})
	rb := uiReq("en", 6)
	rb.Action = "markdown"
	rb.State = ext.EncodeState(baseB)
	resB, err := a.action(t.Context(), rb)
	if err != nil || resB.View == nil {
		t.Fatalf("markdown toggle with near-limit filter state: %v %+v", err, resB)
	}
	if err := wire.CheckView(resB.View); err != nil {
		t.Fatalf("degraded type-filter view CheckView: %v", err)
	}
	if len(resB.View.State) > wire.StateMost {
		t.Fatalf("degraded type-filter state is %d bytes", len(resB.View.State))
	}
	dsB := decodeViewState(t, resB.View)
	if !dsB.ShowMarkdown || dsB.SpaceName != "" || dsB.TypeFilter != "" || dsB.ObjectID != item.ID {
		t.Fatalf("type-filter degradation state = %+v", dsB)
	}
	if markdownComponentIn(resB.View) == nil {
		t.Fatal("degraded type-filter view lost the markdown export")
	}

	// Case C: SpaceName and TypeFilter are both empty, so the carried Body is
	// dropped after the named fields to keep the toggled view bounded.
	baseC := nearLimitDetailState(t, pageState{Mode: "detail", SpaceID: "space-1", ObjectID: item.ID})
	rc := uiReq("en", 6)
	rc.Action = "markdown"
	rc.State = ext.EncodeState(baseC)
	resC, err := a.action(t.Context(), rc)
	if err != nil || resC.View == nil {
		t.Fatalf("markdown toggle with near-limit body state: %v %+v", err, resC)
	}
	if err := wire.CheckView(resC.View); err != nil {
		t.Fatalf("degraded body view CheckView: %v", err)
	}
	if len(resC.View.State) > wire.StateMost {
		t.Fatalf("degraded body state is %d bytes", len(resC.View.State))
	}
	dsC := decodeViewState(t, resC.View)
	if !dsC.ShowMarkdown || dsC.Body != "" || dsC.ObjectID != item.ID {
		t.Fatalf("body degradation state = %+v", dsC)
	}

	// The un-degraded state still keeps its filter when it fits.
	small := pageState{Mode: "detail", SpaceID: "space-1", SpaceName: "Personal", ObjectID: item.ID, TypeFilter: "Page", ShowMarkdown: true}
	smallView, err := a.page(t.Context(), r, small)
	if err != nil || wire.CheckView(smallView) != nil {
		t.Fatalf("small detail state: %v", err)
	}
	if got := decodeViewState(t, smallView); got.SpaceName != "Personal" || got.TypeFilter != "Page" {
		t.Fatalf("small detail state was degraded: %+v", got)
	}
}
