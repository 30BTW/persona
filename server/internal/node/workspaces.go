package node

import (
	"context"
	"errors"
	"fmt"
	"github.com/nwverse/persona/server/internal/identity"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/workspace"
	"github.com/nwverse/persona/server/internal/proto"
)

const workspaceDirectoryCacheTTL = 30 * time.Second

type workspaceDirectoryEntry struct {
	cwd string
	at  time.Time
}

type workspaceDirectoryCache struct {
	sync.Mutex
	entries map[string]workspaceDirectoryEntry
}

// sessionWorkspaceCwd verifies physical directory identity without changing the
// runtime's original cwd. Cache both successful and failed lookups: offline
// transcripts and live sessions are listed every second, often sharing a cwd.
func (n *Node) sessionWorkspaceCwd(cwd string) string {
	path := n.resolvePath(cwd, "")
	if path == "" || identity.InICloud(path) {
		return ""
	}
	c := &n.workspaceDirs
	c.Lock()
	defer c.Unlock()
	if entry, ok := c.entries[path]; ok && time.Since(entry.at) < workspaceDirectoryCacheTTL {
		return entry.cwd
	}
	real, err := filepath.EvalSymlinks(path)
	if err != nil || identity.InICloud(real) {
		real = ""
	} else if st, err := os.Stat(real); err != nil || !st.IsDir() {
		real = ""
	}
	// The catalog of recent session directories is bounded; discard old entries
	// if a long-lived node has visited more paths than the recent inventory holds.
	if c.entries == nil || len(c.entries) >= 512 {
		c.entries = map[string]workspaceDirectoryEntry{}
	}
	c.entries[path] = workspaceDirectoryEntry{cwd: real, at: time.Now()}
	return real
}

// cachedSessionWorkspaceCwd is sessionWorkspaceCwd's last answer for cwd, however old, without reading the
// filesystem: "" when nothing was cached (#29180, personal_folders.go).
func (n *Node) cachedSessionWorkspaceCwd(cwd string) string {
	path := n.resolvePath(cwd, "")
	if path == "" || identity.InICloud(path) {
		return ""
	}
	c := &n.workspaceDirs
	c.Lock()
	defer c.Unlock()
	return c.entries[path].cwd
}

// fillSpaceDirectories uses actual pane directories only when they agree. A
// workspace may contain panes opened in unrelated folders, so no root is guessed.
func fillSpaceDirectories(spaces []host.Space, panes []host.Agent) {
	dirs := map[string]string{}
	conflict := map[string]bool{}
	for _, p := range panes {
		if p.Cwd == "" {
			continue
		}
		if old := dirs[p.WorkspaceID]; old != "" && old != p.Cwd {
			conflict[p.WorkspaceID] = true
		}
		dirs[p.WorkspaceID] = p.Cwd
	}
	for i := range spaces {
		if spaces[i].Cwd == "" && !conflict[spaces[i].ID] {
			spaces[i].Cwd = dirs[spaces[i].ID]
		}
	}
}

// listWorkspaces is the machine's workspace catalog: native desktop projects, each terminal host's workspaces, and
// those of each engine runtime that keeps workspaces of its own (Paseo's, runtimeworkspaces.go), with or without sessions.
func (n *Node) listWorkspaces(ctx context.Context) (proto.WorkspacesResponse, error) {
	out := proto.WorkspacesResponse{Workspaces: []proto.Workspace{}}
	desktop, desktopSources, desktopErrors := n.desktopWorkspaces()
	out.Workspaces = append(out.Workspaces, desktop...)
	out.Errors = append(out.Errors, desktopErrors...)
	hs := n.hosts.All()
	runtimes, runtimeEngine := n.catalogRuntimes()
	if len(hs) == 0 && !runtimeEngine && desktopSources == 0 && len(desktopErrors) == 0 {
		return out, fmt.Errorf("unsupported: this node has no workspace host")
	}
	var failures []error
	for _, failure := range desktopErrors {
		failures = append(failures, fmt.Errorf("%s workspaces: %s", failure.Source, failure.Error))
	}
	succeeded := desktopSources
	untimed := map[int]bool{} // the rows a host pinned with no pin time (Orca's), by place in out.Workspaces
	for _, h := range hs {
		var spaces []host.Space
		var err error
		// Classic herdr's launcher listing predates snapshot support. Prefer the
		// full layout for its pane directories, keeping workspace.list as fallback.
		if classic, ok := h.(*herdrHost); ok {
			if l, e := h.Snapshot(ctx); e == nil && l != nil {
				spaces = l.Spaces
			} else {
				spaces, err = classic.Spaces(ctx)
			}
		} else if lister, ok := h.(host.SpaceLister); ok {
			spaces, err = lister.Spaces(ctx)
		} else {
			var l *host.Layout
			l, err = h.Snapshot(ctx)
			if err == nil && l != nil {
				spaces = l.Spaces
			} else if err == nil {
				err = fmt.Errorf("unsupported: host returned no workspace layout")
			}
		}
		if errors.Is(err, host.ErrNotRunning) {
			// Not running on this computer (Orca not started, no botmux daemon): it has no workspaces, as in the agents
			// list. Not a source error the board should show.
			continue
		}
		if err != nil {
			failures = append(failures, fmt.Errorf("%s workspaces: %w", h.Kind(), err))
			out.Errors = append(out.Errors, proto.WorkspaceSourceError{Source: h.Kind(), Error: err.Error()})
			continue
		}
		succeeded++
		seen := map[string]bool{}
		for _, s := range spaces {
			if s.ID == "" || seen[s.ID] {
				continue
			}
			if homeSpaceCandidate(h, s) {
				// The home space (or another workspace labelled as it is, which could take over from it) keeps the
				// user's own shells, not a folder an Agent works in: no row, so the Agents workspace tree, the board and
				// the task pickers neither show nor offer it, as the automatic placements leave it out (panes_home.go).
				// herdr's own "~" workspace is an ordinary one and keeps its row.
				continue
			}
			seen[s.ID] = true
			if s.Pinned {
				untimed[len(out.Workspaces)] = true
			}
			out.Workspaces = append(out.Workspaces, proto.Workspace{ID: s.ID, Source: h.Kind(), SourceID: s.ID,
				Title: firstOf(s.DisplayName, s.Label), Cwd: n.catalogDir(s.Cwd), Branch: s.Branch, Online: true, Available: true,
				ParentSourceID: s.ParentID, Index: s.Number,
				ProjectID: s.ProjectID, ProjectName: s.ProjectName, ProjectPath: s.ProjectPath, IsMain: s.IsMain,
				ProjectGroupID: proto.ProjectGroupID(s.ProjectGroupID), ProjectGroupName: s.ProjectGroupName,
				ProjectGroupOrder: s.ProjectGroupOrder, ProjectOrder: s.ProjectOrder,
				Unread: s.Unread, SidebarStatus: s.SidebarStatus, WorkspaceKind: s.WorkspaceKind, Head: s.Head})
		}
	}
	for _, h := range runtimes {
		succeeded++
		out.Workspaces = append(out.Workspaces, n.runtimeWorkspaceRows(h)...)
	}
	if succeeded == 0 && len(failures) > 0 {
		// Every source that runs here failed: an error, not an empty catalog.
		return proto.WorkspacesResponse{}, errors.Join(failures...)
	}
	workspace.RankNativePins(out.Workspaces, untimed, n.defaultKind())
	return out, nil
}
