package hub

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

func TestRecentStartExactLookupReconcileAndBoundaries(t *testing.T) {
	h := newTestHub(t)
	m := newMachine(h, MachineConfig{ID: "box", Name: "Workstation"})
	other := newMachine(h, MachineConfig{ID: "box-other", Name: "Other"})
	h.devices.kept = map[string]string{"box-other": "m-other"}
	h.machines = []*Machine{m, other}
	h.byID[m.cfg.ID] = m
	h.byID[other.cfg.ID] = other

	startedAt := time.Date(2026, 12, 24, 12, 45, 51, 0, time.UTC)

	// 1. Observe a successful POST /api/v1/assistant/conversations reply before fleet.sessions includes it.
	conv := proto.Session{
		MachineID: "box",
		SessionID: "conv-new-1",
		Assistant: true,
		Status:    proto.StatusWorking,
		State:     proto.StateWorking,
		Cwd:       "/home/user/.persona/assistant",
		Launcher:  "claude",
		UpdatedAt: startedAt,
	}
	body, err := json.Marshal(map[string]any{"session": conv})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/assistant/conversations", nil)
	h.observeConversationStartReply(assistantwire.AssistantID, req, assistantwire.HTTPResponse{
		Status: http.StatusOK,
		Body:   body,
	})

	// Exact lookup finds the newly started conversation even while the machine's list is empty.
	hit := runtimePage(t, h, "summary=0&limit=50&machine_id=box&session_id=conv-new-1&include_archived=1")
	if hit.Total != 1 || len(hit.Sessions) != 1 || hit.Sessions[0].SessionID != "conv-new-1" || !hit.Sessions[0].Assistant {
		t.Fatalf("exact lookup before sessions.list = %+v, want conv-new-1", hit)
	}

	// Wrong manager cannot record a recent start on another manager's machine.
	forged := proto.Session{MachineID: "box-other", SessionID: "forged-1", Assistant: true, Status: proto.StatusWorking}
	forgedBody, _ := json.Marshal(map[string]any{"session": forged})
	h.observeConversationStartReply(assistantwire.AssistantID, req, assistantwire.HTTPResponse{
		Status: http.StatusOK,
		Body:   forgedBody,
	})
	missForged := runtimePage(t, h, "summary=0&limit=50&machine_id=box-other&session_id=forged-1")
	if missForged.Total != 0 || len(missForged.Sessions) != 0 {
		t.Fatalf("cross-manager start reply leaked into exact lookup: %+v", missForged)
	}

	// Private space conversation is hidden from restricted extension callers (NoPrivate).
	privateConv := proto.Session{
		MachineID: "box",
		SessionID: "conv-health-1",
		Assistant: true,
		Space:     "health",
		Status:    proto.StatusWorking,
		State:     proto.StateWorking,
		Cwd:       "/home/user/.persona/health",
		UpdatedAt: startedAt,
	}
	h.rememberRecentStart("box", assistantwire.AssistantID, privateConv)
	extReq := httptest.NewRequest(http.MethodGet, "/api/v1/sessions?summary=0&limit=50&machine_id=box&session_id=conv-health-1", nil)
	extReq = extReq.WithContext(context.WithValue(extReq.Context(), principalKey{}, principal{Role: roleExtension, Extension: "demo-ext"}))
	rec := httptest.NewRecorder()
	h.listSessions(rec, extReq)
	if rec.Code != http.StatusOK {
		t.Fatalf("extension exact lookup status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var extPage struct {
		Sessions []proto.Session `json:"sessions"`
		Total    int             `json:"total"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &extPage); err != nil {
		t.Fatal(err)
	}
	if extPage.Total != 0 || len(extPage.Sessions) != 0 {
		t.Fatalf("private space recent start leaked to extension caller: %+v", extPage)
	}

	// Authoritative fleet.sessions replaces the temporary row seamlessly.
	realConv := conv
	realConv.Title = "Real node title"
	realConv.Status = proto.StatusIdle
	realConv.State = proto.StateIdle
	h.takeFleetSessions(assistantwire.FleetSessions{
		MachineID: wireids.MachineID("box"),
		Sessions:  []proto.Session{realConv},
	})
	afterList := runtimePage(t, h, "summary=0&limit=50&machine_id=box&session_id=conv-new-1")
	if afterList.Total != 1 || len(afterList.Sessions) != 1 || afterList.Sessions[0].Title != "Real node title" || afterList.Sessions[0].Status != proto.StatusIdle {
		t.Fatalf("exact lookup after fleet.sessions = %+v, want real node row", afterList)
	}
	if _, stillCached := h.listCache.RecentStarts().Lookup("box", "conv-new-1", time.Now()); stillCached {
		t.Fatal("recentStarts entry should be cleared once fleet.sessions reports the session")
	}

	// Deleted conversation must never be returned by recent-start fallback.
	delConv := proto.Session{
		MachineID: "box",
		SessionID: "conv-del-1",
		Assistant: true,
		Status:    proto.StatusWorking,
		State:     proto.StateWorking,
		UpdatedAt: startedAt,
	}
	h.rememberRecentStart("box", assistantwire.AssistantID, delConv)
	tombstone := delConv
	tombstone.SetDeleted(true)
	m.rememberConversationDeleted(tombstone)
	h.listCache.RecentStarts().Forget("box", "conv-del-1")
	gone := runtimePage(t, h, "summary=0&limit=50&machine_id=box&session_id=conv-del-1&include_archived=1")
	if gone.Total != 0 || len(gone.Sessions) != 0 {
		t.Fatalf("deleted conversation leaked through recentStarts: %+v", gone)
	}
}
