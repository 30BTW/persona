package assistant

import (
	"io"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/resident"
)

// hearing is a connection that says which event reached it.
type hearing struct {
	quietConnection
	heard chan string
}

func (h *hearing) AssistantLine(_ *Process, line []byte) { h.heard <- h.name + " " + string(line) }
func (h *hearing) AssistantExited(*Process, error)       { h.heard <- h.name + " exit" }

// A process whose connection changes while it is read goes on with the next one: its later lines and its exit reach that
// one, and nothing more the one before, nor the one it was started on.
func TestTheNextConnectionHearsTheRestOfAProcess(t *testing.T) {
	for _, agent := range []string{"claude", "codex"} {
		heard, router := make(chan string, 8), resident.NewRouter[Connection]()
		on := func(name string) *hearing { return &hearing{quietConnection{name}, heard} }
		p, first, next := newProcess(agentexec.ProcessStart{Agent: agent}), on("first"), on("next")
		p.WatchedOn(nil, nil, false)
		if agent == "codex" {
			NewCodexConn(p, agentexec.CodexLink{Key: "proc-test"}, nil)
		}
		out, in := io.Pipe()
		exit, read := make(chan struct{}), make(chan struct{})
		go func() { p.Read(on("start"), out); close(read) }()
		go p.watchExit(on("start"), func() error { <-exit; return nil })
		var got []string
		say := func(line string) {
			if _, err := io.WriteString(in, line+"\n"); err != nil {
				t.Fatal(err)
			}
			got = append(got, <-heard)
		}
		say(`{"n":1}`)
		p.OnConnection(first, router)
		say(`{"n":2}`)
		router.Bind(next)
		say(`{"n":3}`)
		close(exit)
		got = append(got, <-heard)
		_ = in.Close()
		<-read
		want := []string{`start {"n":1}`, `first {"n":2}`, `next {"n":3}`, "next exit"}
		if !slices.Equal(got, want) || len(heard) != 0 {
			t.Errorf("%s: heard %q and %d more, want %q", agent, got, len(heard), want)
		}
	}
}
