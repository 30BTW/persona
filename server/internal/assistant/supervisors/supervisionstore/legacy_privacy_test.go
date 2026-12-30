package supervisionstore_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
	a "github.com/nwverse/persona/server/internal/assistant/supervisors/supervisionstore"
)

func TestLegacyProjectionPrivacyPreservesPublicFieldsAndPrunesNestedAgents(t *testing.T) {
	type task struct {
		ID     string                           `json:"id"`
		Title  string                           `json:"title"`
		State  string                           `json:"state"`
		Agents []wire.SupervisorProjectionAgent `json:"agents"`
		Extra  string                           `json:"extra"`
	}
	type session struct {
		ID    string `json:"session_id"`
		Title string `json:"title"`
	}
	type group struct {
		ID       string                          `json:"id"`
		Tasks    []task                          `json:"tasks"`
		Sessions []session                       `json:"sessions,omitempty"`
		Counts   wire.SupervisorProjectionCounts `json:"counts"`
		Running  bool                            `json:"running"`
	}
	groups := []group{{ID: "main", Tasks: []task{
		{ID: "public-task", Title: "Visible work", State: "review", Extra: "preserved metadata", Agents: []wire.SupervisorProjectionAgent{{SessionID: "public-agent", Children: []wire.SupervisorProjectionAgent{{SessionID: "private-agent", Title: "Secret agent", State: "working"}, {SessionID: "public-child", State: "working"}}}}},
		{ID: "private-task", Title: "Secret work", State: "working"},
	}, Sessions: []session{{ID: "private-chat", Title: "Secret conversation"}, {ID: "public-chat", Title: "Visible conversation"}}}, {ID: "private-chat", Tasks: []task{}}}
	hidden := func(id string) bool { return id == "private-agent" || id == "private-chat" }
	got, err := a.RedactLegacyGroups(groups, map[string]bool{"private-task": true}, hidden, func(id string) bool { return id == "public-task" })
	if err != nil || len(got) != 1 {
		t.Fatal(got, err)
	}
	raw, _ := json.Marshal(got)
	for _, secret := range []string{"private-task", "Secret work", "private-agent", "Secret agent", "private-chat", "Secret conversation"} {
		if strings.Contains(string(raw), secret) {
			t.Fatalf("private data %q: %s", secret, raw)
		}
	}
	if len(got[0].Tasks) != 1 || got[0].Tasks[0].Extra != "preserved metadata" || got[0].Counts.Review != 1 || got[0].Counts.UserCheck != 1 || !got[0].Running || len(got[0].Sessions) != 1 {
		t.Fatal(string(raw))
	}
	if len(groups[0].Tasks) != 2 || len(groups[0].Tasks[0].Agents[0].Children) != 2 {
		t.Fatal("original projection was mutated")
	}
}

func TestLegacyProjectionPrivacyRedactsDeferredTasksAndRecomputesCanWait(t *testing.T) {
	type deferred struct {
		ID    string `json:"id"`
		Title string `json:"title"`
	}
	type task struct {
		ID     string                           `json:"id"`
		State  string                           `json:"state"`
		Agents []wire.SupervisorProjectionAgent `json:"agents"`
	}
	type group struct {
		ID       string                          `json:"id"`
		Tasks    []task                          `json:"tasks"`
		Deferred []deferred                      `json:"deferred_tasks,omitempty"`
		Counts   wire.SupervisorProjectionCounts `json:"counts"`
		Running  bool                            `json:"running"`
	}
	groups := []group{
		{
			ID:       "main",
			Tasks:    []task{{ID: "public-task", State: "needs_you"}},
			Deferred: []deferred{{ID: "private-deferred", Title: "Secret decision"}, {ID: "public-deferred", Title: "Visible decision"}},
			Counts:   wire.SupervisorProjectionCounts{NeedsYou: 1, CanWait: 2},
		},
		{
			ID:       "lead",
			Tasks:    []task{},
			Deferred: []deferred{{ID: "private-deferred", Title: "Secret decision"}},
			Counts:   wire.SupervisorProjectionCounts{CanWait: 1},
		},
	}
	got, err := a.RedactLegacyGroups(groups, map[string]bool{"private-deferred": true}, func(string) bool { return false }, func(string) bool { return false })
	if err != nil || len(got) != 2 {
		t.Fatal(got, err)
	}
	raw, _ := json.Marshal(got)
	for _, secret := range []string{"private-deferred", "Secret decision"} {
		if strings.Contains(string(raw), secret) {
			t.Fatalf("private deferred data %q leaked: %s", secret, raw)
		}
	}
	if len(got[0].Deferred) != 1 || got[0].Deferred[0].ID != "public-deferred" || got[0].Counts.CanWait != 1 || got[0].Counts.NeedsYou != 1 {
		t.Fatalf("main row after redaction = %+v", got[0])
	}
	if len(got[1].Deferred) != 0 || got[1].Counts.CanWait != 0 {
		t.Fatalf("lead row after redaction = %+v", got[1])
	}
	var rows []map[string]json.RawMessage
	if err := json.Unmarshal(raw, &rows); err != nil {
		t.Fatal(err)
	}
	if _, present := rows[1]["deferred_tasks"]; present {
		t.Fatalf("row with only private deferred tasks kept deferred_tasks: %s", rows[1]["deferred_tasks"])
	}
	if string(rows[1]["counts"]) == "" || strings.Contains(string(rows[1]["counts"]), "can_wait") {
		t.Fatalf("row counts after redaction = %s, want can_wait omitted", rows[1]["counts"])
	}
}
