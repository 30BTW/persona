package main

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestReviewCreateTrimsOptionalStateInsteadOfRejectingDraft(t *testing.T) {
	openprojectClearProxyEnv(t)
	f := newFakeOpenProject(t)
	a := f.app()
	description := strings.Repeat("D", 15000)
	startState := ext.EncodeState(pageState{
		Mode:        "create",
		ProjectHref: "/api/v3/projects/7",
		ProjectName: strings.Repeat("字", maxSubjectChars),
		TypeHref:    "/api/v3/types/1",
		TypeName:    strings.Repeat("字", maxSubjectChars),
		DraftID:     "draft-keep",
		Offset:      2,
		Next:        3,
		DueFilter:   "overdue",
	})
	res, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale:    "en",
		UIVersion: 6,
		Action:    "review-create",
		State:     startState,
		Values: map[string]string{
			"subject":     "Keep title",
			"description": description,
			"start_date":  "2026-11-10",
			"due_date":    "2026-11-30",
		},
	}})
	if err != nil || res.View == nil {
		t.Fatalf("review-create with oversized optional fields was rejected: %v %+v", err, res)
	}
	if err := wire.CheckView(res.View); err != nil {
		t.Fatalf("review-create CheckView: %v", err)
	}
	if len(res.View.State) > wire.StateMost {
		t.Fatalf("review state exceeds wire limit: %d", len(res.View.State))
	}
	if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: res.View.State}}); err != nil {
		t.Fatalf("review state rejected by readState: %v", err)
	}
	var st pageState
	if err := json.Unmarshal([]byte(res.View.State), &st); err != nil {
		t.Fatal(err)
	}
	if st.Mode != "review-create" || st.Subject != "Keep title" || st.Description != description || st.StartDate != "2026-11-10" || st.DueDate != "2026-11-30" || st.ProjectHref != "/api/v3/projects/7" || st.TypeHref != "/api/v3/types/1" || st.DraftID != "draft-keep" {
		t.Fatalf("review state dropped core draft payload: %+v", st)
	}
	if st.DueFilter != "" || st.Offset != 0 || st.Next != 0 || st.ProjectName != "" || st.TypeName != "" {
		t.Fatalf("review state kept optional fields: %+v", st)
	}

	confirm, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale:    "en",
		UIVersion: 6,
		Action:    "confirm-create",
		State:     res.View.State,
	}})
	if err != nil || !confirm.Pop {
		t.Fatalf("confirm-create after trimmed review state: %v %+v", err, confirm)
	}
	if len(f.creates) != 1 {
		t.Fatalf("creates = %d, want 1", len(f.creates))
	}
	if f.creates[0]["subject"] != "Keep title" {
		t.Fatalf("created subject = %v", f.creates[0]["subject"])
	}
	if desc, _ := f.creates[0]["description"].(map[string]any); desc["raw"] != description {
		t.Fatalf("created description was altered or dropped")
	}

	// A core draft that cannot fit even after trimming optional fields is
	// still refused rather than silently dropping the user's payload.
	if _, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale:    "en",
		UIVersion: 6,
		Action:    "review-create",
		State:     startState,
		Values: map[string]string{
			"subject":     "Oversized",
			"description": strings.Repeat("详", 10500),
		},
	}}); err == nil {
		t.Fatal("oversized core draft was accepted")
	}
}

func TestReviewCreateViewCapsLongDescriptionComponents(t *testing.T) {
	openprojectClearProxyEnv(t)
	f := newFakeOpenProject(t)
	a := f.app()
	var desc strings.Builder
	for i := 0; i < 500; i++ {
		desc.WriteString("line with content ")
		desc.WriteString(strings.Repeat("x", 8))
		if i < 499 {
			desc.WriteByte('\n')
		}
	}
	st := pageState{
		Mode:        "review-create",
		ProjectHref: "/api/v3/projects/7",
		TypeHref:    "/api/v3/types/1",
		DraftID:     "draft-long",
		Subject:     "Long description",
		Description: desc.String(),
	}
	if len(ext.EncodeState(st)) > wire.StateMost {
		t.Fatalf("fixture state unexpectedly exceeds wire limit")
	}
	v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, st)
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatalf("review view CheckView: %v", err)
	}
	if n := focusComponentCount(v); n > wire.ItemsMost {
		t.Fatalf("review view components = %d, want at most %d", n, wire.ItemsMost)
	}
	items := make([]wire.Component, wire.ItemsMost)
	for i := range items {
		items[i] = wire.Component{Type: wire.ComponentText, Text: "x"}
	}
	capped := capComponents(items, wire.ItemsMost-4)
	if len(capped) != wire.ItemsMost-4 {
		t.Fatalf("capComponents len = %d, want %d", len(capped), wire.ItemsMost-4)
	}
	if !strings.Contains(capped[len(capped)-1].Text, " […]") {
		t.Fatalf("capComponents did not mark the cut: %q", capped[len(capped)-1].Text)
	}
}
