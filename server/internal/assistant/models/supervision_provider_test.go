package models

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestProviderOfBackgroundSupervisorIsNotDeleted(t *testing.T) {
	s, f, _ := modelService(t)
	f.mu.Lock()
	f.launcherList = []proto.Launcher{{Name: "claude", Source: "builtin"}}
	f.mu.Unlock()
	ctx := context.Background()
	putLaunchers(t, s, StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "supervise-only"}}, StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "unused"}})
	if uses, err := s.ProviderModelUses(ctx, "launcher.supervise-only"); err != nil || len(uses) != 0 {
		t.Fatalf("before it is chosen: %v %v", uses, err)
	}
	if r := modelRequest(s, "PATCH", PurposeSupervise, `{"revision":0,"provider":"launcher.supervise-only","model":"small-model"}`); r.Code != 200 {
		t.Fatalf("giving it its own provider: %d %s", r.Code, r.Body.String())
	}
	if main, err := s.ResolveModel(ctx, "assistant"); err != nil || main.Provider == "launcher.supervise-only" {
		t.Fatalf("the main chat runs on it too: %+v %v", main, err)
	}
	before, err := s.ReadStoredLaunchers(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		name := PurposeName(l, PurposeSupervise)
		res, err := serveHTTP(ctx, f, assistantwire.HTTPRequest{
			Method: "DELETE", Path: "/api/v1/launchers/supervise-only", Header: map[string][]string{"Accept-Language": {string(l)}},
		}, f.Lang)
		if err != nil {
			t.Fatal(err)
		}
		var body struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(res.Body, &body)
		want := i18n.T(l, "assistant-models_launchers.err_in_use", i18n.Args{"uses": name})
		if res.Status != 409 || body.Error != want || name == "" || strings.HasPrefix(name, "assistant-models.") {
			t.Fatalf("%s delete: %d %s; want 409 %q", l, res.Status, res.Body, want)
		}
	}
	if after, err := s.ReadStoredLaunchers(ctx); err != nil || !reflect.DeepEqual(after, before) {
		t.Fatalf("the refused deletion changed the providers: %+v %v", after, err)
	}
	if r := request(s, "DELETE", "/api/v1/launchers/unused", ""); r.Code != 200 {
		t.Fatalf("an unused provider: %d %s", r.Code, r.Body.String())
	}
	rev := purposeOf(t, s, PurposeSupervise).Revision
	if r := modelRequest(s, "PATCH", PurposeSupervise, fmt.Sprintf(`{"revision":%d,"provider":null,"model":null}`, rev)); r.Code != 200 {
		t.Fatalf("following the main chat again: %d %s", r.Code, r.Body.String())
	}
	if r := request(s, "DELETE", "/api/v1/launchers/supervise-only", ""); r.Code != 200 {
		t.Fatalf("once nothing runs on it: %d %s", r.Code, r.Body.String())
	}
}
func TestProviderUsesNameTheBackgroundSupervisor(t *testing.T) {
	s, _, _ := modelService(t)
	putLaunchers(t, s, StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "shared"}}, StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "supervise-only"}})
	l := s.RequestCtxLang(context.Background())
	main, own, room, mainOnly := PurposeName(l, "assistant"), PurposeName(l, PurposeSupervise), PurposeName(l, kb.PurposeMeetingRoom), PurposeName(l, PurposeMain)
	lark, guest := PurposeName(l, PurposeLarkAgent), PurposeName(l, PurposeLarkxGuest) // Lark /agent and its private-chat guests follow the main chat's defaults too (#25834, #29628)
	uses := func(name string) []string {
		t.Helper()
		r := request(s, "GET", "/api/v1/launchers/"+name+"/uses", "")
		var body struct {
			Uses []string `json:"uses"`
		}
		if err := json.Unmarshal(r.Body.Bytes(), &body); r.Code != 200 || err != nil {
			t.Fatalf("uses of %s: %d %s %v", name, r.Code, r.Body.String(), err)
		}
		return body.Uses
	}
	rev := purposeOf(t, s, "assistant").Revision
	if r := modelRequest(s, "PATCH", "assistant", fmt.Sprintf(`{"revision":%d,"provider":"launcher.shared","model":"big-model"}`, rev)); r.Code != 200 {
		t.Fatalf("the main chat's provider: %d %s", r.Code, r.Body.String())
	}
	if p := purposeOf(t, s, PurposeSupervise); p.Override.Provider != "" || p.Effective.Provider != "launcher.shared" {
		t.Fatalf("it does not follow the main chat: %+v", p)
	}
	if got := uses("shared"); !reflect.DeepEqual(got, []string{main, lark, guest, own, room, mainOnly}) || main == own {
		t.Fatalf("uses while it follows the main chat: %v; want %q, %q, %q, %q, %q and %q", got, main, lark, guest, own, room, mainOnly)
	}
	r := request(s, "DELETE", "/api/v1/launchers/shared", "")
	sep := i18n.T(l, "assistant-models_launchers.list_sep")
	want := i18n.T(l, "assistant-models_launchers.err_in_use", i18n.Args{"uses": main + sep + lark + sep + guest + sep + own + sep + room + sep + mainOnly})
	var refused struct {
		Error string `json:"error"`
	}
	_ = json.Unmarshal(r.Body.Bytes(), &refused)
	if r.Code != 409 || refused.Error != want {
		t.Fatalf("deleting the provider both run on: %d %s; want 409 %q", r.Code, r.Body.String(), want)
	}
	if got := uses("supervise-only"); len(got) != 0 {
		t.Fatalf("uses before it is chosen: %v", got)
	}
	if r := modelRequest(s, "PATCH", PurposeSupervise, `{"revision":0,"provider":"launcher.supervise-only","model":"small-model"}`); r.Code != 200 {
		t.Fatalf("giving it its own provider: %d %s", r.Code, r.Body.String())
	}
	if got := uses("supervise-only"); !reflect.DeepEqual(got, []string{own}) {
		t.Fatalf("uses of its own provider: %v; want %q", got, own)
	}
	if got := uses("shared"); !reflect.DeepEqual(got, []string{main, lark, guest, room, mainOnly}) {
		t.Fatalf("uses of the main chat's provider once it has its own: %v; want %q, %q, %q, %q and %q", got, main, lark, guest, room, mainOnly)
	}
}
