package node

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdaemon"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexstart"
	"github.com/nwverse/persona/server/internal/node/sessionexec/panes"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// Codex panes on a shared app-server (docs/integrations/codex.md "Sessions on the daemon"). From 0.163 a plain `codex` runs its thread on
// the shared daemon (<CODEX_HOME>/app-server-control/app-server-control.sock) and its TUI is one client of it; the
// node keeps a connection to every app-server it finds (codex_remote.go). A herdr pane whose thread is loaded on one is
// joined — Persona becomes a second client of that thread, asking it for nothing and changing none of its settings —
// and from then on the thread's questions, approvals and the phone's messages go through the protocol: whoever answers
// first wins, and serverRequest/resolved takes the other side's card away. A pane that is not on one (a launcher with
// -c, a session running in its own process, 0.153 without a daemon, a compatible CLI) keeps the terminal route (codexask.go); so
// does a joined one whose app-server goes away, until it is back.

// Background join throttling and retry backoff (#13578): cap concurrent joins per app-server so an app-server restart
// with hundreds of resumable panes never stampedes the daemon, and space retries with capped exponential backoff + jitter.
const (
	codexJoinRetry    = 30 * time.Second
	codexJoinRetryMax = 5 * time.Minute
)

func (n *Node) codexExitedIdle(id string, t remoteThread) bool {
	return n.codices != nil && n.codices.exits.IsExited(id) &&
		codexdaemon.ThreadIsIdle(t.status, t.turn, t.startingPersonaTurn, t.plan != nil && t.plan.phoneTurn)
}

func (n *Node) codexThreadServerInfo(id string) (serverID, home string) {
	if c, _, err := n.codexOwner(id); err == nil {
		return c.spec.ID, c.spec.Home
	}
	if n.codices == nil {
		return "", ""
	}
	n.codices.mu.Lock()
	serverID = n.codices.config.Joined[id]
	if src, ok := n.codices.threads[id]; ok {
		home = src.home
	}
	n.codices.mu.Unlock()
	return serverID, home
}

// CodexExits returns the node's Codex exit-release book, or nil when Codex is uninitialized.
func (n *Node) CodexExits() *codexdaemon.ExitBook {
	if n == nil || n.codices == nil {
		return nil
	}
	return n.codices.exits
}

func (n *Node) codexReleaseTarget(id, serverID, home string) codexdaemon.ReleaseTarget {
	r := n.codices
	if r == nil {
		return codexdaemon.NewReleaseTarget(false, serverID, "", true, true, false)
	}
	src, hasSrc := n.codexSource(id)
	if hasSrc && home == "" {
		home = src.home
	}
	// Copy registry metadata and remote pointers under r.mu, then release r.mu before
	// locking any codexRemote.mu (matching codexSourceOwner's lock order to avoid ABBA deadlock).
	r.mu.Lock()
	if serverID == "" {
		serverID = r.config.Joined[id]
	}
	remotes := make([]*codexRemote, 0, len(r.remotes))
	serverHomes := make(map[string]string, len(r.config.Servers)+len(r.remotes))
	for _, s := range r.config.Servers {
		serverHomes[s.ID] = s.Home
	}
	for sid, c := range r.remotes {
		serverHomes[sid] = c.spec.Home
		remotes = append(remotes, c)
	}
	r.mu.Unlock()

	probes := make([]codexdaemon.RemoteProbe, 0, len(remotes))
	for _, c := range remotes {
		c.mu.Lock()
		t, hasThread := remoteThread{}, false
		inLoaded, releasable := false, false
		if hasSrc {
			t, hasThread = c.threads[src.thread]
			inLoaded = c.release.HasLoaded(src.thread)
			if hasThread {
				releasable = c.threadReleasableLocked(t)
			}
		}
		probes = append(probes, codexdaemon.NewRemoteProbe(c.spec.ID, c.spec.Home, c.generation,
			c.ready && c.wire != nil, c.release.LoadedFresh(), hasThread, t.provisional, inLoaded, releasable))
		c.mu.Unlock()
	}
	return codexdaemon.EvaluateReleaseProbes(serverID, home, hasSrc, serverHomes, probes)
}

func (n *Node) releaseCodexThreads(ctx context.Context) {
	if n == nil || ctx.Err() != nil || n.codices == nil {
		return
	}
	due := n.codices.exits.PlanRelease(n.codices.exits.Now(), n.codexReleaseTarget)
	if len(due) == 0 {
		return
	}
	byRemote := map[*codexRemote][]string{}
	for _, id := range due {
		if c, t, err := n.codexOwner(id); err == nil && c.threadReleasable(t) {
			byRemote[c] = append(byRemote[c], id)
		}
	}
	for c, batch := range byRemote {
		c.enqueueBackgroundReleases(batch)
	}
}

func (n *Node) dismissExitedCodexArtifacts(ids []string) {
	if n == nil || n.codices == nil || len(ids) == 0 {
		return
	}
	for _, id := range ids {
		if c, _, err := n.codexOwner(id); err == nil {
			c.dismissExitedStaleInteractions(id)
		}
	}
}

func (n *Node) observeCodexExits() []string {
	if n == nil || n.codices == nil {
		return nil
	}
	view := n.panes.View()
	guessed, unknown := n.codexPanes.Provenance()
	return n.observeCodexExitsWith(view, guessed, unknown)
}

func (n *Node) observeCodexExitsWith(view panes.View, guessed, unknown map[string]string) []string {
	if n == nil || n.codices == nil {
		return nil
	}
	ids, live := codexdaemon.CollectLiveCodexThreads(view.Agents(), guessed, unknown, isCodexWaitID, n.codexThreadServerInfo)
	if newlyExited := n.codices.exits.Observe(live, n.codices.exits.Now(), n.codexThreadServerInfo); len(newlyExited) > 0 {
		forgot := false
		n.codices.mu.Lock()
		for _, id := range newlyExited {
			if _, ok := n.codices.config.Joined[id]; ok {
				delete(n.codices.config.Joined, id)
				forgot = true
			}
		}
		n.codices.mu.Unlock()
		n.dismissExitedCodexArtifacts(newlyExited)
		if forgot {
			n.rememberCodex()
		}
		n.notifyCodex()
	}
	return ids
}

// joinCodexPanes enqueues, on each owning app-server's bounded background worker pool, every live Codex pane whose
// thread runs on a connected app-server and is not joined yet, plus active or blocked threads on connected app-servers.
// Failed joins back off with jitter before retrying. It also observes exited Codex panes and releases idle exited
// daemon threads after the exit grace period.
func (n *Node) joinCodexPanes(ctx context.Context) {
	if n == nil || ctx.Err() != nil || n.codices == nil {
		return
	}
	ids := n.observeCodexExits()
	n.releaseCodexThreads(ctx)
	n.codices.mu.Lock()
	remotes := slices.Collect(maps.Values(n.codices.remotes))
	n.codices.mu.Unlock()
	for _, c := range remotes {
		c.mu.Lock()
		for _, t := range c.threads {
			if c.ready && !t.joined && (t.status == proto.StatusWorking || t.status == proto.StatusBlocked) {
				ids = append(ids, t.publicID)
			}
		}
		c.mu.Unlock()
	}
	slices.Sort(ids)
	ids = slices.Compact(ids)
	if len(ids) == 0 {
		return
	}
	byRemote := map[*codexRemote][]string{}
	for _, id := range ids {
		if n.codices.exits.IsExited(id) {
			continue
		}
		c, t, err := n.codexOwner(id)
		if err != nil || t.joined || !n.cx.joins.Due(id, time.Now(), codexJoinRetry) {
			continue
		}
		byRemote[c] = append(byRemote[c], id)
	}
	for c, batch := range byRemote {
		c.enqueueBackgroundJoins(batch)
	}
}

// codexRoute says how Persona reaches a live Codex pane now, and why when it is the terminal.
func (n *Node) codexRoute(id string) (route, note string) {
	_, t, err := n.codexOwner(id)
	switch {
	case err == nil:
		return codexdaemon.RouteDecision(codexdaemon.NewRouteFacts(t.joined, t.parent, n.cx.joins.Note(id), false, "", "", ""))
	case errors.Is(err, errCodexNoOwner):
		launcher, flag := "", ""
		if st, ok := n.state.Get(id); ok && st.Launcher() != "" {
			launcher = st.Launcher()
			if argv, ok := n.codexArgv(st.Launcher()); ok {
				flag = codexstart.OwnProcess(argv)
			}
		}
		return codexdaemon.RouteDecision(codexdaemon.NewRouteFacts(false, "", "", true, launcher, flag, ""))
	default:
		return codexdaemon.RouteDecision(codexdaemon.NewRouteFacts(false, "", "", false, "", "", err.Error()))
	}
}

// codexReplyRemote answers async questions of a joined thread: the same reply envelope as typed into its box
// (codexReply), sent as a message through the app-server — the TUI's box and anything drafted in it stay as they are.
func (n *Node) codexReplyRemote(ctx context.Context, session string, card *codexCard, r proto.Resolution) error {
	var replies []transcript.CodexReply
	for _, q := range card.ask.Questions {
		if a := strings.TrimSpace(r.Answers[q.Question]); a != "" {
			replies = append(replies, transcript.CodexReply{QuestionItemID: transcript.QuestionItemID(card.ask.CallID, q.Index), Question: q.Question, Answer: a})
		}
	}
	if len(replies) == 0 {
		return errors.New("没有回答任何一道题")
	}
	if err := n.sendCodex(ctx, session, transcript.CodexReplyMessage(replies), nil); err != nil {
		return err
	}
	return n.codexTaken(ctx, session, card, nil)
}
