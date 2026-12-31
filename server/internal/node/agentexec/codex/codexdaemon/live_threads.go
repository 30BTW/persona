package codexdaemon

import (
	"iter"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/proto"
)

// ThreadIsIdle reports whether a daemon thread has no active turn, pending
// Persona turn start, post-exit phone plan, or working/blocked status.
func ThreadIsIdle(status, turn string, startingPersonaTurn, hasPhonePlan bool) bool {
	return turn == "" && !startingPersonaTurn && !hasPhonePlan &&
		status != proto.StatusWorking && status != proto.StatusBlocked
}

// CollectLiveCodexThreads collects live, non-botmux, non-guessed Codex pane
// session IDs along with any panes whose identity was transiently unknown, so
// exit tracking never treats an unknown-identity pane as exited.
func CollectLiveCodexThreads(
	agents iter.Seq2[string, host.Agent],
	guessed, unknown map[string]string,
	isWaitID func(string) bool,
	serverInfo func(string) (string, string),
) (ids []string, live map[string]LiveThread) {
	live = map[string]LiveThread{}
	for id, a := range agents {
		if a.Agent == "codex" && a.PaneID != "" && host.ParsePane(a.PaneID).Kind != host.Botmux &&
			!isWaitID(id) && guessed[a.PaneID] != id {
			ids = append(ids, id)
			sid, home := serverInfo(id)
			live[id] = NewLiveThread(sid, home)
		}
	}
	for _, id := range unknown {
		if id == "" {
			continue
		}
		if _, ok := live[id]; !ok {
			sid, home := serverInfo(id)
			live[id] = NewLiveThread(sid, home)
		}
	}
	return ids, live
}
