package node

import (
	"errors"

	"github.com/nwverse/persona/server/internal/localpath"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/larkgate"
	"github.com/nwverse/persona/server/internal/node/secgate"
	"github.com/nwverse/persona/server/internal/node/secgate/cmdrules"
	"github.com/nwverse/persona/server/internal/node/secgate/inboxpolicy"
	"github.com/nwverse/persona/server/internal/proto"
)

// inboxBashHost binds the secgate Inbox read-only Bash core to the authoritative Node
// environment: home/state directories, symlink resolution, the Node secret-path guard,
// the executable-env classifier, and the shared read-outside policy predicates. The core
// stays free of imports from the internal/node root package and the larkgate engine.
func (n *Node) inboxBashHost() secgate.InboxBashHost {
	return secgate.NewInboxBashHost(
		secgate.WithInboxHome(n.home),
		secgate.WithInboxDir(n.dir),
		secgate.WithInboxStateDirs(n.workRoots.StateAndWorkDirs(n.home, n.dir), n.workRoots.Err(n.home, n.dir)),
		secgate.WithInboxRealPath(func(p string) (string, error) {
			real, err := n.realPath(p)
			if err != nil && (errors.Is(err, localpath.ErrOffLimits) || errors.Is(err, localpath.ErrTooManyLinks)) {
				return real, secgate.ErrPathResolutionDenied
			}
			return real, err
		}),
		secgate.WithInboxResolveExisting(realPath),
		secgate.WithInboxSecretPathDenied(n.inboxSecretPathDeniedWithMode),
		secgate.WithInboxEnvManaged(func(name string) bool { return cmdrules.IsExecEnvName(name) || larkgate.LarkShellManaged(name) }),
		secgate.WithInboxInspectSortArgs(larkgate.InspectSortArgs),
		secgate.WithInboxReadGuarded(nodeassistant.ReadGuarded),
		secgate.WithInboxSearchCovers(nodeassistant.SearchCovers),
		secgate.WithInboxGrepReadsCredentials(nodeassistant.GrepReadsCredentials),
		secgate.WithInboxCredentialName(larkgate.CredentialName),
		secgate.WithInboxJoinUncleaned(inboxpolicy.JoinUncleaned),
		secgate.WithInboxExpandHomeUncleaned(inboxpolicy.ExpandHomeUncleaned),
		secgate.WithInboxLiteralTildePresent(inboxpolicy.LiteralTildePresent),
		secgate.WithInboxOriginalAndResolved(inboxpolicy.OriginalAndResolved),
	)
}

// inboxLocalReadOnlyBash proves that a Bash command run by an origin:inbox default-mode
// session is strictly local and read-only through the four fail-closed layers implemented
// in server/internal/node/secgate/inbox_readonly_bash.go. This adapter precomputes the
// Lark gate verdict (the one piece that closes over internal/node/larkgate) into the strong
// typed secgate.InboxGateVerdict and supplies the Node host.
func (n *Node) inboxLocalReadOnlyBash(command, cwd, launchCwd string, cfg proto.AssistantLark, v larkgate.LarkVerdict) bool {
	clean := len(v.Deny) == 0 && !v.CliWrite && len(v.Unread) == 0 && !v.Unparsed && !v.Dynamic && !v.Unsure
	allCallsReadOnlyAllowed := true
	calls := make([]secgate.InboxGateCall, 0, len(v.Calls))
	for _, c := range v.Calls {
		if !larkgate.LarkCallRead(cfg.Gates, c) || larkgate.LarkDecision(cfg, c) != "allow" || !larkgate.LarkCallCanBypass(cfg.Gates, c) ||
			c.IsCLIResourceDownload() || c.FileBody || c.QueryUnknown || c.DataInQuery {
			allCallsReadOnlyAllowed = false
		}
		calls = append(calls, secgate.NewInboxGateCall(c.CLI, c.Gate, c.Args))
	}
	verdict := secgate.NewInboxGateVerdict(clean, allCallsReadOnlyAllowed, calls)
	return secgate.CheckInboxBash(n.inboxBashHost(), command, cwd, launchCwd, cfg.Gates, verdict)
}

// inboxReadOnlyLocalCommand delegates the Category A/B local read-only command classifier
// (used by the Cursor probe seam) to the secgate core.
func (n *Node) inboxReadOnlyLocalCommand(cmd string, args []string, baseCwd string, pipedIn bool) bool {
	return secgate.CheckInboxLocalCommand(n.inboxBashHost(), cmd, args, baseCwd, pipedIn)
}

// inboxReadOnlyPathAllowed delegates the Layer-3 path guard (used by the Cursor probe and
// pathguard climb tests) to the secgate core with the Node host bound.
func (n *Node) inboxReadOnlyPathAllowed(arg, baseCwd string, recursive bool) bool {
	return secgate.CheckInboxPathAllowed(n.inboxBashHost(), arg, baseCwd, recursive)
}
