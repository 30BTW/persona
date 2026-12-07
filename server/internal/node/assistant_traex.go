package node

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"slices"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/proto"
)

var errTraexAssistantOrigin = refusal(
	proto.CodeLauncherIncompatible,
	"TRAE CLI headless execution requires a supported, attested conversation origin",
	map[string]any{"retryable": false, "reason": "traex_assistant_origin"},
)

// A missing origin decision on a cold resume may belong to an Inbox thread.
func traexAssistantOrigin(origin string, known bool) bool {
	return known && slices.Contains([]string{"", "user", "task", "spawned", originInbox}, origin)
}

// Inbox receives only its manager-selected modes. Other conversations may also run read-only Plan turns.
func traexPermissionMode(origin, mode string) string {
	if origin != originInbox && mode == proto.ModePlan {
		return mode
	}
	return inboxPermissionMode(mode, "", false)
}

func (n *Node) traexAssistantArgs(key, effort string) ([]string, bool) {
	personaMCPOnly := n.hubSupportsPersonaContracts()
	args := codexArgsForHome(n.bin, key, n.dir, !personaMCPOnly)
	args = append(args,
		"-c", "features.tool_call_mcp_elicitation=true",
		"-c", "features.request_permissions_tool=false",
		"-c", "features.skill_mcp_dependency_install=false",
		"-c", "features.hooks=false",
		"-c", "features.plugins=false",
	)
	if effort != "" {
		value, _ := json.Marshal(effort)
		args = append(args, "-c", "model_reasoning_effort="+string(value))
	}
	return args, personaMCPOnly
}

func (n *Node) traexAssistantCommand(shell, launcher string, args []string) *exec.Cmd {
	// app-server accepts -c and --stdio. Model and effort are also set in the RPC;
	// the terminal-only -m flag cannot follow this subcommand.
	env := identity.Environment(withoutEnv(os.Environ(), []string{categoriesEnv}), "PERSONA_ASSISTANT=1")
	cmd := shellCLICommand(context.Background(), shell, n.launcherForScript(launcher)+" app-server --stdio", args)
	cmd.Env = withOpGuardEnv(env, n.dir)
	return cmd
}

func (c *codexConn) traexMCPNames() []string {
	names := []string{"persona"}
	if !c.p.personaMCPOnly {
		names = append(names, compat.MCPServer)
	}
	return names
}

func (c *codexConn) isTraexPersonaMCP(server string) bool {
	return server == "persona" || !c.p.personaMCPOnly && server == compat.MCPServer
}
