package assistant

import (
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/resident"
)

type quietConnection struct{ name string }

func (*quietConnection) AssistantLog(string, ...any) {}

func boundTarget(t *testing.T, o *Owner, id string) Target {
	t.Helper()
	target, err := o.Bind(id, Input{})
	if err != nil {
		t.Fatal(err)
	}
	return target
}

// A request acts on the process it was bound to: another process under the same id, or the same one on another
// connection, is not that.
func TestTargetTellsAnotherProcessOrConnection(t *testing.T) {
	var o Owner
	router := resident.NewRouter[Connection]()
	p, next := newProcess(agentexec.ProcessStart{ID: "conv", Launcher: "work"}), newProcess(agentexec.ProcessStart{ID: "conv"})
	p.OnConnection(&quietConnection{"first"}, router)
	none := boundTarget(t, &o, "conv")
	o.Register("conv", "", p)
	target := boundTarget(t, &o, "conv")
	if b := target.Binding(); b.SessionID != "conv" || b.Launcher != "work" {
		t.Fatalf("bound to %+v", b)
	}
	if !target.stands() || none.stands() {
		t.Fatalf("stands %v, and %v for a request made before there was a process", target.stands(), none.stands())
	}
	router.Bind(&quietConnection{"second"})
	if target.stands() {
		t.Fatal("the process went to another connection")
	}
	target = boundTarget(t, &o, "conv")
	o.Register("conv", "", next)
	if target.stands() {
		t.Fatal("another process has the conversation")
	}
}

// Whoever made the request reads the conversation its start made.
func TestCopiesOfATargetShareItsBinding(t *testing.T) {
	var o Owner
	target := boundTarget(t, &o, "")
	func(copied Target) {
		p := newProcess(agentexec.ProcessStart{ID: "new", Launcher: "work"})
		o.Register("new", "", p)
		copied.bindTo("new", p)
	}(target)
	if b := target.Binding(); b.SessionID != "new" || b.Launcher != "work" || !target.stands() {
		t.Fatalf("bound to %+v, stands %v", b, target.stands())
	}
}

func TestAProvisionalKeyIsNoTarget(t *testing.T) {
	var o Owner
	p := newProcess(agentexec.ProcessStart{})
	o.Register("", "proc-1", p)
	if _, err := o.Bind("proc-1", Input{}); !errors.Is(err, errProvisional) {
		t.Fatalf("a provisional key was bound: %v", err)
	}
	o.Register("proc-1", "", p)
	if target := boundTarget(t, &o, "proc-1"); !target.stands() {
		t.Fatal("a conversation of that name was refused")
	}
}
