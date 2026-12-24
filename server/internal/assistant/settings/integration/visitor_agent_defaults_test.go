package integration_test

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestVisitorAgentDefaultsAcrossStarts(t *testing.T) {
	w := newVisitorWorld(t)
	set := func(id, launcher, model string) {
		must(t, w.db.PutSetting(t.Context(), models.ModelRecordKey(id), models.ModelRecord{Revision: 1, Binding: assistantwire.ModelBinding{Provider: "launcher." + launcher, Model: model}}))
	}
	check := func(where, model string, visitor bool) {
		t.Helper()
		starts := w.hub.agentStarts()
		p := starts[len(starts)-1]
		if p["model"] != model || (p["visitor"] == true) != visitor {
			t.Errorf("%s: model %v, visitor %v; want %s, %v", where, p["model"], p["visitor"], model, visitor)
		}
	}
	set("agent.new", "claude", "claude-opus-4-6")
	w.restart(w.db)
	w.open(w.full, "agent_start")
	check("inherited", "claude-opus-4-6", true)
	set(models.PurposeLarkxGuestAgent, "claude", "claude-sonnet-4-6")
	w.restart(w.db)
	w.open("owner-main", "agent_start")
	check("owner", "claude-opus-4-6", false)
	w.open(w.child, "agent_start")
	check("child conversation", "claude-sonnet-4-6", true)
	w.planned(w.full, true, `{"tasks":[{"title":"Check the totals","prompt":"Read the totals","machine":"server","cwd":"/home/u/work/totals","role":"worker","readonly":true,"why":"the repository is there","goal":"check totals"}]}`, func(string) {})
	check("planned", "claude-sonnet-4-6", true)
	agent := w.on("existing visitor Agent", w.agent, false)
	if out, refused := agent.Call("task_spawn", `{"title":"Look at foo","prompt":"Read foo.go and report."}`); refused {
		t.Fatal(out)
	}
	check("spawned", "claude-sonnet-4-6", true)
	if out, refused := agent.Call("dispatch_start", `{"machine":"box","cwd":"/home/u/work/box","prompt":"check the build"}`); refused {
		t.Fatal(out)
	}
	check("dispatched", "claude-sonnet-4-6", true)
	full := w.on("visitor", w.full, true)
	if out, refused := full.Call("agent_start", `{"machine":"server","cwd":"/home/u/work/explicit","launcher":"claude","model":"claude-opus-4-6","prompt":"check the parser"}`); refused {
		t.Fatal(out)
	}
	check("explicit", "claude-opus-4-6", true)
	before := len(w.hub.agentStarts())
	if out, refused := full.Call("agent_start", `{"machine":"server","cwd":"/home/u/work/picked","launcher":"codex","prompt":"check the parser"}`); !refused || !strings.Contains(out, "picks its own") || len(w.hub.agentStarts()) != before {
		t.Fatalf("explicit launcher bypassed visitor isolation: %s", out)
	}
	set(models.PurposeLarkxGuestAgent, "codex", "gpt-5.4")
	w.restart(w.db)
	full = w.on("visitor with incompatible default", w.full, true)
	if out, refused := full.Call("agent_start", `{"machine":"server","cwd":"/home/u/work/default","prompt":"check the parser"}`); !refused || !strings.Contains(out, "picks its own") || len(w.hub.agentStarts()) != before {
		t.Fatalf("configured default bypassed visitor isolation: %s", out)
	}
}
