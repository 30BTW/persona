package node

import (
	"cmp"
	"context"
	"path/filepath"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy/panebind"
	"github.com/nwverse/persona/server/internal/proto"
)

type agyTitleBook = panebind.AgyTitleBook

func (n *Node) agyPaneTitleIn(s *proto.Session, conversation string, pass *agyRound) bool {
	return panebind.ResolvePaneTitle(
		s,
		conversation,
		agyAgent,
		panebind.StandInTitle,
		isStartScriptTitle,
		func(string) (proto.Session, bool) {
			r, _, ok := n.runtimes.rowOf(cmp.Or(n.agyPrefixForRoot(n.agyRootKnownFor(conversation)), agyAgent+"-") + conversation)
			return r, ok
		},
		func() string { return n.agyNativeTitleIn(conversation, pass) },
		func() string {
			if u, ok := n.agyTranscriptMetaForList(conversation, pass); ok {
				return promptTitle(u.First())
			}
			return ""
		},
		func() string {
			if n.state == nil {
				return ""
			}
			if st, ok := n.state.Get(s.SessionID); ok {
				return st.StartTitle()
			}
			return ""
		},
	)
}

// syncAgyHerdrTitle propagates a resolved non-stand-in Antigravity conversation or manual title to Herdr via
// agent.rename so Herdr displays readable names for agy panes (which emit no OSC terminal title).
func (n *Node) syncAgyHerdrTitle(id, pane, conversation string, s proto.Session) {
	ref := host.ParsePane(pane)
	if pane == "" || ref.Kind != host.Herdr {
		return
	}
	title := panebind.AgyHerdrSyncTitle(s, panebind.StandInTitle, agyAgent, isStartScriptTitle)
	if title == "" {
		return
	}
	h, _, err := n.paneHost(pane)
	launch, ok := h.(host.Launcher)
	if err != nil || !ok {
		return
	}
	n.agyHerdrTitles.SyncAsync(pane, id, conversation, title, func(curID, curConv string) bool {
		a, ok := n.agent(curID)
		return ok && a.Agent == agyAgent && a.PaneID == pane && (curConv == "" || n.agyConversation(curID, pane) == curConv)
	}, func(ctx context.Context, name string) error {
		return launch.NameAgent(ctx, ref, name)
	})
}

func (n *Node) agyNativeTitleIn(conversation string, pass *agyRound) string {
	return n.agyNativeTitleInRoot(n.agyRootKnownFor(conversation), conversation, pass)
}

func (n *Node) agyNativeTitleInRoot(rootDir, conversation string, pass *agyRound) string {
	if rootDir == "" || conversation == "" {
		return ""
	}
	var passBooks *map[string]*agyTitleBook
	if pass != nil {
		passBooks = &pass.agyTitleBooks
	}
	return panebind.AgyResolveNativeTitle(
		filepath.Join(rootDir, filepath.FromSlash(panebind.MetadataRelPath)), conversation, panebind.MetadataMaxBytes, passBooks,
		func(path string) *agyTitleBook { n.mu.Lock(); defer n.mu.Unlock(); return n.agyTitles[path] },
		func(path string, book *agyTitleBook) {
			n.mu.Lock()
			if n.agyTitles == nil {
				n.agyTitles = map[string]*agyTitleBook{}
			}
			n.agyTitles[path] = book
			n.mu.Unlock()
		}, sameAgyFile,
	)
}
