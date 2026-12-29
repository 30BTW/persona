package main

import (
	"context"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func viewCodeTexts(v *wire.View) []string {
	var out []string
	for _, s := range v.Sections {
		for _, c := range s.Items {
			if c.Type == wire.ComponentCode {
				out = append(out, c.Text)
			}
		}
	}
	return out
}

func seedLocalScan(t *testing.T, a *app) {
	t.Helper()
	if err := a.db().update(func(st *State, now time.Time) error {
		m := st.machine("local")
		st.Scans[m.ID] = ParseProbeOutput(m, sampleProbeLocal, now)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestMainPageSearchClipsLongQueryAndKeepsStateBounded(t *testing.T) {
	a := newTestApp(t)
	seedLocalScan(t, a)
	long := strings.Repeat("长查询 ", 4000)
	res, err := a.action(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{
		UIVersion: 8,
		State:     ext.EncodeState(page{Machine: "local", Tab: tabItems}),
		Action:    "search",
		Values:    map[string]string{"q": long},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(res.View); err != nil {
		t.Fatalf("long main-page search produced an invalid view: %v", err)
	}
	if res.View.Search == nil || utf8.RuneCountInString(res.View.Search.Value) > coldQueryRunes {
		t.Fatalf("search value not clipped: %+v", res.View.Search)
	}
	v, err := a.render(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{UIVersion: 8, State: res.View.State}})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatalf("state after long search is invalid: %v", err)
	}
}

func TestPagesClipHandEditedStateFields(t *testing.T) {
	a := newTestApp(t)
	seedLocalScan(t, a)
	long := strings.Repeat("x", 20000)
	mainState := ext.EncodeState(page{
		Machine: long, Tab: long, Mode: long, Query: long, SessQuery: long, Open: long,
	})
	v, err := a.render(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{UIVersion: 8, State: mainState}})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatalf("main page with hand-edited long state invalid: %v", err)
	}
	sessState := ext.EncodeState(sessPage{Machine: long, Query: long, Open: long})
	sv, err := a.renderSessions(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{UIVersion: 8, State: sessState}})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(sv); err != nil {
		t.Fatalf("sessions page with hand-edited long state invalid: %v", err)
	}
	res, err := a.actionSessions(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{
		UIVersion: 8, State: ext.EncodeState(sessPage{}), Action: "machine", Values: map[string]string{"machine": long},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(res.View); err != nil {
		t.Fatalf("sessions page with long machine value invalid: %v", err)
	}
}

func TestDetailsToggleOpensForLongMachineID(t *testing.T) {
	a := newTestApp(t)
	longID := "m-" + strings.Repeat("a", 123)
	if err := a.db().update(func(st *State, now time.Time) error {
		if _, err := st.upsertMachine(MachineInput{ID: longID, Host: "host.example.com", Name: "Long ID", Source: "manual"}, now); err != nil {
			return err
		}
		st.setCold(longID, &ColdCatalog{
			MachineID: longID, State: ColdCLIOld, CheckedAt: now, RefreshedAt: now,
			CLI:    ColdCLI{Version: "disklessly 0.1.0"},
			Error:  "这台电脑上的配套小工具 disklessly 0.1.0 太旧",
			Detail: "unknown sessions command list",
		})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	key := detailsKey("cold", longID)
	res, err := a.actionSessions(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{
		UIVersion: 8,
		State:     ext.EncodeState(sessPage{Machine: longID}),
		Action:    "details",
		Values:    map[string]string{"k": key},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(res.View); err != nil {
		t.Fatalf("details action view invalid: %v", err)
	}
	v, err := a.renderSessions(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{UIVersion: 8, State: res.View.State}})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, text := range viewCodeTexts(v) {
		if strings.Contains(text, "unknown sessions command list") {
			found = true
		}
	}
	if !found {
		t.Fatalf("details did not open for a long machine id (key %d runes): %s", utf8.RuneCountInString(key), texts(v))
	}
}

func TestMachineNameAtLimitRendersWithinViewBudget(t *testing.T) {
	a := newTestApp(t)
	if err := a.db().update(func(st *State, now time.Time) error {
		m, err := st.upsertMachine(MachineInput{Host: "long-name-box", Name: strings.Repeat("名", 300), Source: "manual"}, now)
		if err != nil {
			return err
		}
		st.Scans[m.ID] = ParseProbeOutput(m, sampleProbeLocal, now)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, uiVer := range []int{1, 8} {
		v, err := a.render(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{
			UIVersion: uiVer, State: ext.EncodeState(page{Machine: "long-name-box"}),
		}})
		if err != nil {
			t.Fatal(err)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("main page uiVer=%d: %v", uiVer, err)
		}
		sv, err := a.renderSessions(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{
			UIVersion: uiVer, State: ext.EncodeState(sessPage{Machine: "long-name-box"}),
		}})
		if err != nil {
			t.Fatal(err)
		}
		if err := wire.CheckView(sv); err != nil {
			t.Fatalf("sessions page uiVer=%d: %v", uiVer, err)
		}
	}
}
