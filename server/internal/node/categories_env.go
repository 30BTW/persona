package node

import (
	"cmp"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/nodeclient"
)

// The information categories of an assistant process's conversation (#13246, docs/extensions/extensions.md
// "Assistant"): next to PERSONA_SPACE and PERSONA_TRACK_KIND, the process gets PERSONA_CATEGORIES. Pure normalization,
// env extraction and strictness rules live in internal/node/assistant/categories.go; this file keeps only Node's lock
// and per-session state map. An idle process restarts when its categories become stricter. A working Claude process whose
// Bash commands read them live (updateLiveCategories) takes them in place, so background work never holds a message back;
// any other one refuses the message.

// categoriesEnv is the variable, and categoriesFileEnv the file a Claude process's Bash commands read it from.
const categoriesEnv, categoriesFileEnv = nodeassistant.CategoriesEnv, nodeclient.CategoriesFileEnv

func categoriesValue(cats []string) (string, bool) { return nodeassistant.CategoriesValue(cats) }

// setSessionCategories records the manager-attested categories for conversation id (assistant.send, session.send,
// assistant.model). An older manager that sends neither categories nor categories_unknown leaves existing state alone.
func (n *Node) setSessionCategories(id string, cats *[]string, unknown bool) {
	if id == "" || (!unknown && cats == nil) {
		return
	}
	var st agentexec.CategoriesState
	if !unknown && cats != nil {
		st.Value, st.Known = categoriesValue(*cats)
	}
	n.mu.Lock()
	if n.assistantState.assistantCategories == nil {
		n.assistantState.assistantCategories = map[string]agentexec.CategoriesState{}
	}
	n.assistantState.assistantCategories[id] = st
	n.mu.Unlock()
}

// failClosedUnattestedSessionCategories marks conversation id's categories as unknown (PERSONA_CATEGORIES unset)
// when recovery or cold start has no fresh manager attestation and no prior session state on this node.
func (n *Node) failClosedUnattestedSessionCategories(id string) {
	if id == "" {
		return
	}
	n.mu.Lock()
	if n.assistantState.assistantCategories == nil {
		n.assistantState.assistantCategories = map[string]agentexec.CategoriesState{}
	}
	if _, ok := n.assistantState.assistantCategories[id]; !ok {
		n.assistantState.assistantCategories[id] = agentexec.CategoriesState{}
	}
	n.mu.Unlock()
}

func (n *Node) processCategoriesLocked(cwd, session string) agentexec.CategoriesState {
	key := assistantPrepareDir(cwd)
	if session != "" {
		if st, ok := n.assistantState.assistantCategories[session]; ok {
			return st
		}
	}
	prep := n.assistantPrepared[key]
	return agentexec.CategoriesState{Value: prep.categories, Known: prep.categoriesKnown}
}

func (n *Node) processCategories(cwd, session string) (string, bool) {
	n.mu.Lock()
	st := n.processCategoriesLocked(cwd, session)
	n.mu.Unlock()
	return st.Value, st.Known
}

func categoriesFromEnv(env []string) agentexec.CategoriesState {
	v, ok := nodeassistant.CategoriesFromEnv(env)
	return agentexec.CategoriesState{Value: v, Known: ok}
}

func categoriesStricter(have, want agentexec.CategoriesState) bool {
	return nodeassistant.CategoriesStricter(have.Value, have.Known, want.Value, want.Known)
}

// noteLiveCategories: the SessionStart hook of the process that owns file made its Bash commands read them from it.
func noteLiveCategories(file string) {
	nodeassistant.EachLive(func(p *nodeassistant.Process) bool {
		if file != "" && p.StartedWith().CategoriesFile == file {
			p.ReadsCategoriesLive()
		}
		return true
	})
}

// updateLiveCategories gives the commands p starts from now on the categories its conversation has now, without a new
// process, and reports whether they have them. False: p's commands do not read them live (an older hook, Codex, Windows).
func (n *Node) updateLiveCategories(p *nodeassistant.Process, cwd string) bool {
	n.mu.Lock()
	want := n.processCategoriesLocked(cmp.Or(cwd, p.StartedWith().Cwd), p.ID())
	n.mu.Unlock()
	return p.GiveCategories(want)
}

func (n *Node) categoriesStale(p *nodeassistant.Process, cwd string) bool {
	if p == nil || p.StartedWith().Guest {
		return false
	}
	n.mu.Lock()
	want := n.processCategoriesLocked(cmp.Or(cwd, p.StartedWith().Cwd), p.ID())
	n.mu.Unlock()
	return categoriesStricter(p.CurrentCategories(), want)
}

func (n *Node) categoriesStaleSpareLocked(p *nodeassistant.Process) bool {
	if p == nil || p.StartedWith().Guest {
		return false
	}
	return p.CurrentCategories() != n.processCategoriesLocked(p.StartedWith().Cwd, "")
}

func (n *Node) categoriesChangeWord(p *nodeassistant.Process, cwd string) string {
	n.mu.Lock()
	want := n.processCategoriesLocked(cmp.Or(cwd, p.StartedWith().Cwd), p.ID())
	n.mu.Unlock()
	have := p.CurrentCategories()
	return runtimeextras.CategoriesChangeWord(have.Value, have.Known, want.Value, want.Known, categoriesStricter(have, want))
}
