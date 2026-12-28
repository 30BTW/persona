package traex

import (
	"context"
	"slices"

	"github.com/nwverse/persona/server/internal/host"
)

func resolveForegroundResumed(ctx context.Context, pane string, p *host.Agent, allowAnyProgram, allowHostQuery bool,
	argv func(pid int) ([]string, error), paneProcesses func(context.Context, string) ([]int, error),
	isManaged, isShell func(name string) bool,
) string {
	parse := func(argv []string, permissive bool) string {
		return ResumedIDFromArgs(argv, permissive, isManaged, isShell)
	}
	if p != nil && len(p.ForegroundArgv) > 0 {
		if id := parse(p.ForegroundArgv, false); id != "" {
			return id
		}
		if allowAnyProgram {
			return parse(p.ForegroundArgv, true)
		}
		return ""
	}
	if p != nil && p.ForegroundPID > 0 && argv != nil {
		if a, err := argv(p.ForegroundPID); err == nil && len(a) > 0 {
			if id := parse(a, false); id != "" {
				return id
			}
			if allowAnyProgram {
				return parse(a, true)
			}
			return ""
		}
	}
	if !allowHostQuery || pane == "" || paneProcesses == nil || argv == nil {
		return ""
	}
	pids, err := paneProcesses(ctx, pane)
	if err != nil || len(pids) == 0 {
		return ""
	}
	argvs := make([][]string, 0, len(pids))
	for _, pid := range pids {
		if a, err := argv(pid); err == nil && len(a) > 0 {
			argvs = append(argvs, a)
		}
	}
	for _, a := range argvs {
		if id := parse(a, false); id != "" {
			return id
		}
	}
	if allowAnyProgram {
		for _, a := range argvs {
			if id := parse(a, true); id != "" {
				return id
			}
		}
	}
	return ""
}

// SnapshotAgents turns the panes running a compatible CLI into agents, preserving native host lifecycle state,
// preferring an explicitly resumed foreground conversation ID over shared app-server writer metadata, and never
// assigning an unrelated shared-server conversation to a terminal.
//
// threads and ownerSet are what the CLI data home records, its writer locks included, and paneByPID is the pane each
// writer's environment names: the node collects them once, before recognition.
// parentOf, argv and paneProcesses are the process reads the lineage/foreground steps need; cwdOf reads a
// conversation's rollout metadata and status reads a pane's screen. They are supplied by the node at the step that
// needs them so the recognition stays pure over what it is given and reads only what a branch actually uses.
func SnapshotAgents(ctx context.Context, home string, threads map[string]Thread, ownerSet OwnerSet, paneByPID map[int]string,
	panes []host.Agent, agents []host.Agent,
	parentOf func(pid int) (int, error),
	argv func(pid int) ([]string, error),
	paneProcesses func(context.Context, string) ([]int, error),
	isManaged, isShell func(name string) bool,
	cwdOf func(home, thread string) string,
	status func(context.Context, host.Agent) string,
) []host.Agent {
	isAgent := map[string]bool{}
	compatible := map[string]int{}
	for i, a := range agents {
		// PaneReportResume claims a compatible-CLI pane in herdr so resume_argv persists, which makes herdr list a
		// session-less traex entry in snap.Agents; keep filling its session id and screen status when not native.
		if a.Agent != agent {
			isAgent[a.PaneID] = true
		} else {
			compatible[a.PaneID] = i
			if t, known := threads[a.SessionID()]; known && !Conversation(t) {
				agents[i].AgentSession = nil // a stale host claim cannot promote a known guardian to a terminal chat
			}
		}
	}
	directByPane := map[string]map[int][]string{}
	hasMultiThreadWriter := false
	for pid, ids := range ownerSet.Direct {
		if len(ids) > 1 {
			hasMultiThreadWriter = true
		}
		pane := paneByPID[pid]
		if pane == "" {
			continue
		}
		if directByPane[pane] == nil {
			directByPane[pane] = map[int][]string{}
		}
		directByPane[pane][pid] = ids
	}
	hasSharedOrMulti := len(ownerSet.Shared) > 0 || hasMultiThreadWriter

	// Inspect foreground resumed conversation IDs. Hosts that already include ForegroundArgv (herdr-core) are checked
	// with zero extra RPCs; classic herdr queries pane.process_info only when shared/multi-thread writers exist or a
	// host-detected traex pane lacks a direct writer lock.
	fgResumed := map[string]string{}
	paneByID := make(map[string]host.Agent, len(panes))
	for i := range panes {
		p := panes[i]
		pane := p.PaneID
		paneByID[pane] = p
		if isAgent[pane] {
			continue
		}
		_, isCompat := compatible[pane]
		allowHostQuery := hasSharedOrMulti || (isCompat && len(directByPane[pane]) == 0)
		id := resolveForegroundResumed(ctx, pane, &p, isCompat || p.Agent == agent, allowHostQuery,
			argv, paneProcesses, isManaged, isShell)
		if id != "" {
			if t, known := threads[id]; !known || Conversation(t) {
				fgResumed[pane] = id
			}
		}
	}

	// Defense in depth: if a writer PID mapped to one pane owns a conversation explicitly claimed by a different
	// terminal (via foreground resume or host session), treat that writer as shared so it cannot cross-bind panes.
	paneClaims := map[string]map[string]bool{}
	addClaim := func(id, pane string) {
		if id == "" || pane == "" {
			return
		}
		if paneClaims[id] == nil {
			paneClaims[id] = map[string]bool{}
		}
		paneClaims[id][pane] = true
	}
	for pane, id := range fgResumed {
		addClaim(id, pane)
	}
	for pane, i := range compatible {
		if fgResumed[pane] == "" {
			addClaim(agents[i].SessionID(), pane)
		}
	}
	for ownerPane, byPID := range directByPane {
		for pid, ids := range byPID {
			// A writer that explicitly owns a conversation claimed by another
			// terminal is shared, so it cannot cross-bind panes.
			crossPane := false
			for _, id := range ids {
				for claimPane := range paneClaims[id] {
					if claimPane != ownerPane {
						crossPane = true
						break
					}
				}
				if crossPane {
					break
				}
			}
			if crossPane {
				delete(byPID, pid)
				ownerSet.Shared[pid] = ids
				for _, id := range ids {
					ownerSet.SharedThreads[id] = true
				}
			}
		}
		if len(byPID) == 0 {
			delete(directByPane, ownerPane)
		}
	}

	var out []host.Agent
	claimedByPane := map[string]string{}
	resolved := map[string]bool{}
	apply := func(pane string, p host.Agent, hasPane bool, thread, source string) {
		applyCwd := func(a *host.Agent) {
			// A host workspace is a terminal container, which may be unrelated to where
			// Run started this CLI. Keep its placement, but report the conversation's cwd.
			if t, ok := threads[thread]; ok && t.Cwd != "" {
				a.Cwd = t.Cwd
			} else if cwd := cwdOf(home, thread); cwd != "" {
				a.Cwd = cwd
			}
		}
		if i, ok := compatible[pane]; ok {
			orig := agents[i]
			dst := orig
			if hasPane {
				if p.RawTitle != "" {
					dst.RawTitle = p.RawTitle
				}
				if p.Title != "" {
					dst.Title = p.Title
				}
				if dst.Cwd == "" {
					dst.Cwd = p.Cwd
				}
				if dst.ForegroundCwd == "" {
					dst.ForegroundCwd = p.ForegroundCwd
				}
				if dst.ForegroundPID == 0 {
					dst.ForegroundPID = p.ForegroundPID
				}
				if len(dst.ForegroundArgv) == 0 && len(p.ForegroundArgv) > 0 {
					dst.ForegroundArgv = p.ForegroundArgv
				}
				if dst.TabID == "" {
					dst.TabID = p.TabID
				}
				if dst.WorkspaceID == "" {
					dst.WorkspaceID = p.WorkspaceID
				}
			}
			dst.Agent = agent
			if orig.AgentSession != nil && orig.SessionID() == thread {
				source = orig.AgentSession.Source
			}
			dst.AgentSession = &host.AgentSession{Source: source, Agent: agent, Kind: "id", Value: thread}
			applyCwd(&dst)
			if st := appliedStatus(orig, source, foregroundSource, resumeSource); st != "" {
				dst.AgentStatus = st
			} else {
				dst.AgentStatus = status(ctx, dst)
			}
			agents[i] = dst
			return
		}
		original := p
		p.Agent = agent
		p.AgentSession = &host.AgentSession{Source: source, Agent: agent, Kind: "id", Value: thread}
		applyCwd(&p)
		st := nativeStatus(p, resumeSource)
		if source == foregroundSource {
			st = appliedStatus(original, source, foregroundSource, resumeSource)
		}
		if st != "" {
			p.AgentStatus = st
		} else {
			p.AgentStatus = status(ctx, p)
		}
		out = append(out, p)
	}

	// Pass 1: Explicit foreground resumed conversation IDs take precedence over writer metadata and host claims.
	for _, p := range panes {
		pane := p.PaneID
		if isAgent[pane] {
			continue
		}
		thread := fgResumed[pane]
		if thread == "" {
			continue
		}
		if owner, taken := claimedByPane[thread]; taken && owner != pane {
			if i, ok := compatible[pane]; ok {
				agents[i].AgentSession = nil
			}
			resolved[pane] = true
			continue
		}
		claimedByPane[thread] = pane
		resolved[pane] = true
		apply(pane, p, true, thread, "")
	}

	// Pass 2: Dedicated (non-shared) per-pane writer locks resolve panes without an explicit foreground resume.
	for _, p := range panes {
		pane := p.PaneID
		if isAgent[pane] || resolved[pane] || len(directByPane[pane]) == 0 {
			continue
		}
		filtered := map[int][]string{}
		for pid, ids := range directByPane[pane] {
			var keep []string
			for _, id := range ids {
				if owner := claimedByPane[id]; owner == "" || owner == pane {
					keep = append(keep, id)
				}
			}
			if len(keep) > 0 {
				filtered[pid] = keep
			}
		}
		if len(filtered) == 0 {
			continue
		}
		preferred := ""
		if i, ok := compatible[pane]; ok {
			preferred = agents[i].SessionID()
		}
		hostID := preferred
		thread := paneThread(filtered, preferred, parentOf)
		if thread == "" {
			continue
		}
		source := ""
		for pid, ids := range filtered {
			if len(directByPane[pane][pid]) > 1 && slices.Contains(ids, thread) && thread != hostID {
				// A different host may know this writer is shared. Keep the
				// distinction until both Herdr inventories have been merged.
				source = multiWriterSource
				break
			}
		}
		claimedByPane[thread] = pane
		resolved[pane] = true
		apply(pane, p, true, thread, source)
	}

	// Pass 3: Retain valid host-reported sessions on compatible panes not resolved above, clearing any session
	// already claimed by another terminal. Never assign unrelated shared-server conversations to sessionless panes.
	for i, a := range agents {
		if a.Agent != agent || resolved[a.PaneID] {
			continue
		}
		hostID := a.SessionID()
		if hostID == "" {
			continue
		}
		if owner, taken := claimedByPane[hostID]; taken && owner != a.PaneID {
			agents[i].AgentSession = nil
			resolved[a.PaneID] = true
			continue
		}
		claimedByPane[hostID] = a.PaneID
		resolved[a.PaneID] = true
		p, hasPane := paneByID[a.PaneID]
		apply(a.PaneID, p, hasPane, hostID, "")
	}

	return out
}
