package views

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestToolsNeedTheCallingConversation(t *testing.T) {
	call := platformtest.RegisterTools(NewToolModule(newComponent(t, newFakeHub().withMachine(), nil)))
	for _, name := range []string{"view_show", "view_update", "view_get"} {
		if _, err := call(t.Context(), "", "", name, `{}`); err == nil || err.Error() != "forbidden: view tools require the calling assistant conversation" {
			t.Errorf("%s: %v", name, err)
		}
		if _, err := call(t.Context(), "server", "s", name, `{}`); err == nil || err.Error() != "forbidden: only assistant conversations may create or update views" {
			t.Errorf("%s for an unknown conversation: %v", name, err)
		}
	}
	if _, err := call(t.Context(), "server", "s", PageToolName, `[]`); err == nil || !strings.HasPrefix(err.Error(), "invalid arguments: ") {
		t.Errorf("page: %v", err)
	}
}

// Deleting a dashboard's routine needs the right to write the dashboard, where dashboards are kept at all.
func TestRoutinePageWritable(t *testing.T) {
	const id = "pg_0123456789abcdef"
	st := &scopeContractPageStore{page: db.AssistantPageRow{ID: id, OwnerKind: db.AssistantPageOwnerConversation, OwnerMachine: "server", OwnerRef: "side-1"}}
	hub := newFakeHub().withMachine()
	hub.base.SetSessions("server", proto.Session{SessionID: "side-1", Assistant: true}, proto.Session{SessionID: "side-2", Assistant: true})
	h := &contractViewsHost{onStore: onStore{fakeHub: hub, store: st}, dashboards: true, routines: &contractPageRoutines{}}
	writable := func(self string) error { return New(h).RoutinePageWritable(t.Context(), "server", self, id) }
	if err := writable("side-1"); err != nil {
		t.Errorf("the dashboard's own conversation: %v", err)
	}
	if err := writable("side-2"); err == nil || !strings.HasPrefix(err.Error(), "forbidden: another conversation keeps this page") {
		t.Errorf("another conversation: %v", err)
	}
	h.outward = true
	if err := writable("side-1"); err == nil {
		t.Error("a conversation that writes to other people may write the dashboard")
	}
	h.store = &platformtest.MemStore{}
	if err := writable("side-2"); err != nil {
		t.Errorf("a store without dashboards has none to protect: %v", err)
	}
}
