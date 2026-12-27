package node

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/memguard"
)

// ---- each Agent session in a systemd scope of its own (Linux, #18675) ----
//
// A start that runs from a start file (typedstart.go) moves the pane's shell into a transient scope
// (persona-agent-<id>.scope under app-persona-agents.slice) and raises /proc/$$/oom_score_adj as an
// unprivileged fallback (essential on cgroup v1). PERSONA_AGENT_SCOPE=off turns it off.

// agentScopeEnv is the switch: "off" (or 0, false, no) keeps Agents in the pane's cgroup.
const agentScopeEnv = "PERSONA_AGENT_SCOPE"

// agentScopePrefix names the transient scope units of Agent sessions.
const agentScopePrefix = "persona-agent-"

// scopeOOMPolicyVersion is the first systemd whose scope units take OOMPolicy=; older ones refuse the whole request.
const scopeOOMPolicyVersion = memguard.ScopeOOMPolicyVersion

// agentScopeSupport is what the node found: whether scopes can be made, and the systemd version (0: unknown). A var
// for tests.
var agentScopeSupport = probeAgentScope

// agentScopeOff: the owner turned agent scopes off.
func agentScopeOff() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(agentScopeEnv))) {
	case "off", "0", "false", "no", "disabled":
		return true
	}
	return false
}

// agentScopeUnit is the scope unit name for a start: anchor (the session id, when known) for people reading
// `systemctl --user list-units`, and a hash with salt (the start's own) so two starts never share one.
func agentScopeUnit(anchor, salt string) string {
	safe := strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' {
			return r
		}
		return '_'
	}, anchor)
	if len(safe) > 64 {
		safe = safe[:64]
	}
	sum := sha256.Sum256([]byte(anchor + "\x00" + salt))
	if safe == "" {
		return fmt.Sprintf("%s%x.scope", agentScopePrefix, sum[:8])
	}
	return fmt.Sprintf("%s%s-%x.scope", agentScopePrefix, safe, sum[:8])
}

// agentScopeLines is the part of a start file that moves the sourcing shell ($$) into unit before the command runs,
// for a POSIX shell; "" where it does not apply (turned off, no systemd user manager, fish, PowerShell).
func agentScopeLines(unit string, shells ...string) string {
	if agentScopeOff() || len(shells) == 0 || powerShellPane(shells...) {
		return ""
	}
	for _, s := range shells {
		if strings.TrimPrefix(filepath.Base(s), "-") == "fish" {
			return ""
		}
	}
	ok, version := agentScopeSupport()
	if !ok {
		return ""
	}
	return memguard.AgentScopeShellPrelude(unit, version, memguard.AgentOOMScoreAdj(os.Getenv))
}
