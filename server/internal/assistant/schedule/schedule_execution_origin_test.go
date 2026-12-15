package schedule

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestTaskExecutionOriginEdits(t *testing.T) {
	for _, tc := range []struct {
		name, patch string
		want        int
		own         bool
	}{
		{"inherit computer only", `"execution_machine_id":""`, http.StatusOK, false},
		{"clear defaults", `"execution_machine_id":"","cwd":"","launcher":"","model":"","effort":""`, http.StatusOK, false},
		{"pin inherited computer", `"execution_machine_id":"server"`, http.StatusBadRequest, false},
		{"set directory", `"cwd":"/work/project"`, http.StatusBadRequest, false},
		{"set model", `"model":"test-model"`, http.StatusBadRequest, false},
		{"own chat can pin computer", `"execution_machine_id":"server"`, http.StatusOK, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeHubST().withMachine()
			s := newTestServiceST(t, f)
			setTasks(s, Task{ID: "job", Title: "Check", Prompt: "Check files", Repeat: RepeatInterval, EveryMinutes: 30, Enabled: true, MachineID: "server", SessionID: "origin"})
			sessionID := "origin"
			machine := ""
			if tc.own {
				sessionID, machine = "", "server"
			}
			body := fmt.Sprintf(`{"title":"Check","prompt":"Check files","repeat":"interval","every_minutes":30,"enabled":true,"session_id":%q,%s}`, sessionID, tc.patch)
			r := request(s, "PUT", "/api/v1/assistant/tasks/job", body)
			if r.Code != tc.want {
				t.Fatalf("save: %d %s", r.Code, r.Body.String())
			}
			if tc.want == http.StatusBadRequest && !strings.Contains(r.Body.String(), "execution_own_chat") && !strings.Contains(r.Body.String(), "原来的对话") {
				t.Fatalf("unrelated validation: %s", r.Body.String())
			}
			got, _ := taskByID(s, "job")
			if got.Title != "Check" || got.Prompt != "Check files" || got.Repeat != RepeatInterval || got.EveryMinutes != 30 || !got.Enabled {
				t.Fatalf("execution edit changed task content or schedule: %+v", got)
			}
			if got.SessionID != sessionID || got.ExecutionMachineID != machine {
				t.Fatalf("execution edit changed the wrong context: %+v", got)
			}
		})
	}
}

func TestTaskExecutionOriginClearsHistoricalOverrides(t *testing.T) {
	f := newFakeHubST().withMachine()
	s := newTestServiceST(t, f)
	setTasks(s, Task{ID: "job", Title: "Check", Prompt: "Check files", Repeat: RepeatInterval, EveryMinutes: 30, Enabled: true, MachineID: "server", SessionID: "origin", ExecutionMachineID: "server", Cwd: "/work/project"})
	setModel(t, s, "task.job", assistantwire.ModelBinding{Provider: "launcher.claude", Model: "test-model"})
	body := `{"title":"Changed","prompt":"Check files","repeat":"interval","every_minutes":30,"enabled":true,"session_id":"origin"}`
	if r := request(s, "PUT", "/api/v1/assistant/tasks/job", body); r.Code != http.StatusBadRequest {
		t.Fatalf("historical overrides silently retained: %d %s", r.Code, r.Body.String())
	}
	body = strings.TrimSuffix(body, "}") + `,"execution_machine_id":"","cwd":"","launcher":"","model":"","effort":""}`
	// Clearing overrides to continue the source needs no live model or directory validation.
	f.setDevices(assistantwire.Device{ID: "server", Online: false})
	if r := request(s, "PUT", "/api/v1/assistant/tasks/job", body); r.Code != http.StatusOK {
		t.Fatalf("clear historical overrides: %d %s", r.Code, r.Body.String())
	}
	task, _ := taskByID(s, "job")
	record, err := s.host.Models().ModelRecord(context.Background(), "task.job")
	if err != nil || task.SessionID != "origin" || task.Cwd != "" || task.ExecutionMachineID != "" || record.Binding != (assistantwire.ModelBinding{}) {
		t.Fatalf("did not restore inheritance: %+v %+v %v", task, record, err)
	}
}

// An inherited task still follows the defaults. A tier counts as a choice, but only
// for the task's own current conversation and only until an explicit defaults reset.
func TestFollowupKeepsModelScope(t *testing.T) {
	ctx := t.Context()
	c := newTestServiceST(t, readyHubST())
	parent := Task{ID: "routine", RunMachineID: "server", RunSessionID: "chat"}
	setTasks(c, parent)
	follow := TaskMessageSource(Task{Repeat: RepeatOnce, SessionID: "chat"})
	check := func(machine, sid string, source *proto.MessageSource, want bool) {
		t.Helper()
		if keep, err := c.FollowupKeepsModel(ctx, machine, sid, source); err != nil || keep != want {
			t.Fatalf("%s/%s source=%+v: keep=%t, want %t, err=%v", machine, sid, source, keep, want, err)
		}
	}
	check("server", "chat", follow, false)
	parent.Tier = "deep"
	setTasks(c, parent)
	check("server", "chat", follow, true)
	check("other", "chat", follow, false)
	check("server", "chat", nil, false)
	check("server", "chat", TaskMessageSource(Task{Repeat: RepeatDaily}), false)
	check("server", "old", follow, false)
	if err := c.store().PutSetting(ctx, models.FollowDefaultsKey, map[string]any{"chat": map[string]string{"machine_id": "server"}}); err != nil {
		t.Fatal(err)
	}
	c = newServiceOnST(t, readyHubST(), c.store())
	setTasks(c, parent)
	check("server", "chat", follow, false)
}
