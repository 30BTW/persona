package node

import (
	"cmp"
	"context"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"
)

// Antigravity data directories besides the default (#17097). A launcher can run each agy account in its own data
// directory: it sets HOME (or ANTIGRAVITY_CLI_CONFIG_DIR) per account before it starts agy, so a conversation lives
// under <that HOME>/.gemini/antigravity-cli/brain/<id>, not under the node's agyDataRoot. herdr still names the
// conversation (agent_session), so the node only has to read it where it is: agyRootFor checks the default first,
// which is the whole story on a computer whose agy uses one directory, then the directories the agy processes in the
// node's panes use. Those are read from the processes' environment, only for panes whose conversation was not found,
// at most once every agyRootsRescan, and kept in memory; every read stays inside the conversation's directory
// (agyBrain), and only the user's own processes are read, as for the language server (agyinput.go).

// agyRootsRescan is how often the panes' processes may be read again for a conversation found nowhere.
const agyRootsRescan = 30 * time.Second

// agyRootsMaxProcs bounds the processes read under one pane.
const agyRootsMaxProcs = 64

// agyRootsScanTimeout bounds one scan.
const agyRootsScanTimeout = 5 * time.Second

// agyRootsState is what the node knows of the other data directories.
type agyRootsState struct {
	mu           sync.Mutex
	extra        []string
	paneScanned  map[string]time.Time
	paneScanning map[string]chan struct{}
}

// agyRootOfPID is the agy data directory pid's environment names ("" when it names none); tests stand in for it.
var agyRootOfPID = readAgyRootOfPID

// agyRootsNow is the scan's clock; tests stand in for it.
var agyRootsNow = time.Now

// agyPaneRoots are the data directories the processes under a pane use; tests stand in for it.
var agyPaneRoots = (*Node).readAgyPaneRoots

var (
	agyConfigDirRe = envVarRe("ANTIGRAVITY_CLI_CONFIG_DIR")
	agyHomeRe      = envVarRe("HOME")
)

// readAgyRootOfPID reads ANTIGRAVITY_CLI_CONFIG_DIR, else HOME/.gemini/antigravity-cli, from pid's environment as it
// was started (/proc/<pid>/environ on Linux, ps -E on macOS: procEnvBytes).
func readAgyRootOfPID(pid int) string {
	return agyRootOfEnv(procEnvBytes(pid))
}

// agyRootOfEnv is the agy data directory an environment listing names, "" when it names none.
func agyRootOfEnv(env []byte) string {
	if len(env) == 0 {
		return ""
	}
	if m := agyConfigDirRe.FindSubmatch(env); m != nil {
		return string(m[1])
	}
	if m := agyHomeRe.FindSubmatch(env); m != nil {
		return filepath.Join(string(m[1]), ".gemini", "antigravity-cli")
	}
	return ""
}

// agyHasConversation: root holds the conversation's directory (a real directory, as agyBrain requires).
func agyHasConversation(root, conversation string) bool {
	if root == "" {
		return false
	}
	st, err := os.Lstat(filepath.Join(root, "brain", conversation))
	return err == nil && st.IsDir()
}

// agyRootFor is the agy data directory that holds conversation: the default when it does, or when nothing else does.
func (n *Node) agyRootFor(conversation string) string {
	def := n.agyDataRoot()
	if !validID(conversation) || agyHasConversation(def, conversation) {
		return def
	}
	root, knownLen := n.agyKnownRootWithCount(conversation)
	if root != "" {
		return root
	}
	n.agyScanRoots()
	if root := n.agyKnownRootFrom(conversation, knownLen); root != "" {
		return root
	}
	return def
}

// agyRootKnownFor is agyRootFor without a scan, for a caller that may hold n.mu (a session row's metadata): the
// default, or a directory an earlier scan found.
func (n *Node) agyRootKnownFor(conversation string) string {
	def := n.agyDataRoot()
	if !validID(conversation) || agyHasConversation(def, conversation) {
		return def
	}
	return cmp.Or(n.agyKnownRootWith(conversation), def)
}

// agyKnownRootWith is the first other directory already known that holds conversation.
func (n *Node) agyKnownRootWith(conversation string) string {
	root, _ := n.agyKnownRootWithCount(conversation)
	return root
}

func (n *Node) agyKnownRootWithCount(conversation string) (string, int) {
	n.agyRoots.mu.Lock()
	roots := slices.Clone(n.agyRoots.extra)
	n.agyRoots.mu.Unlock()
	for _, root := range roots {
		if agyHasConversation(root, conversation) {
			return root, len(roots)
		}
	}
	return "", len(roots)
}

func (n *Node) agyKnownRootFrom(conversation string, start int) string {
	n.agyRoots.mu.Lock()
	var added []string
	if len(n.agyRoots.extra) > start {
		added = slices.Clone(n.agyRoots.extra[start:])
	}
	n.agyRoots.mu.Unlock()
	for _, root := range added {
		if agyHasConversation(root, conversation) {
			return root
		}
	}
	return ""
}

// agyScanRoots reads the data directories of the agy panes whose conversation no known directory holds, coalescing
// overlapping scans and throttling at most once per agyRootsRescan per pane. The caller must not hold n.mu.
func (n *Node) agyScanRoots() bool {
	def := n.agyDataRoot()
	type paneConversation struct{ pane, conversation string }
	var reported []paneConversation
	n.mu.Lock()
	for _, agents := range n.hostAgents {
		for _, a := range agents {
			if a.Agent != agyAgent || a.PaneID == "" {
				continue
			}
			herdr := n.agyHerdrReportedLocked(a)
			hook := n.agyHookReportedLocked(a.PaneID)
			if validID(herdr) {
				reported = append(reported, paneConversation{a.PaneID, herdr})
			}
			if validID(hook) && hook != herdr {
				reported = append(reported, paneConversation{a.PaneID, hook})
			}
		}
	}
	n.mu.Unlock()
	if len(reported) == 0 {
		return false
	}

	n.agyRoots.mu.Lock()
	known := slices.Clone(n.agyRoots.extra)
	n.agyRoots.mu.Unlock()
	var panes []paneConversation
	seenPane := make(map[string]bool, len(reported))
	for _, r := range reported {
		if seenPane[r.pane] || agyHasConversation(def, r.conversation) ||
			slices.ContainsFunc(known, func(root string) bool { return agyHasConversation(root, r.conversation) }) {
			continue
		}
		seenPane[r.pane] = true
		panes = append(panes, r)
	}
	if len(panes) == 0 {
		return false
	}

	ctx, cancel := context.WithTimeout(context.Background(), agyRootsScanTimeout)
	defer cancel()
	scanned := false
	for _, p := range panes {
		if ctx.Err() != nil {
			break
		}
		if n.agyKnownRootFrom(p.conversation, len(known)) != "" {
			continue
		}
		if n.agyScanPaneRootsCtx(ctx, p.pane) {
			scanned = true
		}
	}
	return scanned
}

// agyScanPaneRoots reads the data directories of the processes under pane, at most once per agyRootsRescan per pane,
// coalescing overlapping scans for the same pane so concurrent callers wait for any newly discovered roots to be
// published in n.agyRoots.extra. The caller must not hold n.mu.
func (n *Node) agyScanPaneRoots(pane string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), agyRootsScanTimeout)
	defer cancel()
	return n.agyScanPaneRootsCtx(ctx, pane)
}

func (n *Node) agyScanPaneRootsCtx(ctx context.Context, pane string) bool {
	if pane == "" || ctx.Err() != nil {
		return false
	}
	now := agyRootsNow()
	n.agyRoots.mu.Lock()
	if inFlight, ok := n.agyRoots.paneScanning[pane]; ok {
		n.agyRoots.mu.Unlock()
		select {
		case <-inFlight:
			return true
		case <-ctx.Done():
			return false
		}
	}
	if last, ok := n.agyRoots.paneScanned[pane]; ok && now.Sub(last) < agyRootsRescan {
		n.agyRoots.mu.Unlock()
		return false
	}
	if n.agyRoots.paneScanning == nil {
		n.agyRoots.paneScanning = map[string]chan struct{}{}
	}
	done := make(chan struct{})
	n.agyRoots.paneScanning[pane] = done
	known := slices.Clone(n.agyRoots.extra)
	n.agyRoots.mu.Unlock()

	var found []string
	defer func() {
		end := agyRootsNow()
		n.agyRoots.mu.Lock()
		for _, root := range found {
			if !slices.Contains(n.agyRoots.extra, root) {
				n.agyRoots.extra = append(n.agyRoots.extra, root)
			}
		}
		if n.agyRoots.paneScanned == nil {
			n.agyRoots.paneScanned = map[string]time.Time{}
		} else if len(n.agyRoots.paneScanned) >= 64 {
			maps.DeleteFunc(n.agyRoots.paneScanned, func(_ string, at time.Time) bool {
				return end.Sub(at) >= agyRootsRescan
			})
			if len(n.agyRoots.paneScanned) >= 64 {
				var oldestKey string
				var oldestAt time.Time
				for k, at := range n.agyRoots.paneScanned {
					if oldestKey == "" || at.Before(oldestAt) {
						oldestKey, oldestAt = k, at
					}
				}
				delete(n.agyRoots.paneScanned, oldestKey)
			}
		}
		n.agyRoots.paneScanned[pane] = end
		delete(n.agyRoots.paneScanning, pane)
		n.agyRoots.mu.Unlock()
		close(done)
	}()

	def := filepath.Clean(n.agyDataRoot())
	for _, root := range agyPaneRoots(n, ctx, pane) {
		root = filepath.Clean(root)
		if !filepath.IsAbs(root) || root == def || slices.Contains(known, root) || slices.Contains(found, root) {
			continue
		}
		if st, err := os.Stat(filepath.Join(root, "brain")); err != nil || !st.IsDir() {
			continue
		}
		found = append(found, root)
	}
	return len(found) > 0
}

// agyValidTranscriptPath reports whether path is empty or lies inside agy's default data directory or a verified
// multi-account data directory discovered for pane. The caller must not hold n.mu.
func (n *Node) agyValidTranscriptPath(pane, path string) bool {
	if path == "" {
		return true
	}
	if pathUnder(n.agyDataRoot(), path) {
		return true
	}
	n.agyRoots.mu.Lock()
	known := slices.Clone(n.agyRoots.extra)
	n.agyRoots.mu.Unlock()
	for _, root := range known {
		if pathUnder(root, path) {
			return true
		}
	}
	n.agyScanPaneRoots(pane)
	// Recheck any roots appended while we checked known or while a concurrent scan completed.
	n.agyRoots.mu.Lock()
	var added []string
	if len(n.agyRoots.extra) > len(known) {
		added = slices.Clone(n.agyRoots.extra[len(known):])
	}
	n.agyRoots.mu.Unlock()
	for _, root := range added {
		if pathUnder(root, path) {
			return true
		}
	}
	return false
}

// readAgyPaneRoots are the data directories named by the processes under pane (its engine's process and their
// descendants, as agyLanguageServer walks them).
func (n *Node) readAgyPaneRoots(ctx context.Context, pane string) []string {
	roots, err := n.paneProcesses(ctx, pane)
	if err != nil || len(roots) == 0 {
		return nil
	}
	procs, err := listProcs(ctx)
	if err != nil {
		return nil
	}
	children := procChildren(procs)
	seen := map[int]bool{}
	queue := slices.Clone(roots)
	var out []string
	for len(queue) > 0 && len(seen) < agyRootsMaxProcs && ctx.Err() == nil {
		pid := queue[0]
		queue = queue[1:]
		if seen[pid] || pid <= 0 {
			continue
		}
		seen[pid] = true
		queue = append(queue, children[pid]...)
		if root := agyRootOfPID(pid); root != "" && !slices.Contains(out, root) {
			out = append(out, root)
		}
	}
	return out
}
