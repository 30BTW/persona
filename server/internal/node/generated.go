package node

import (
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"

	"github.com/nwverse/persona/server/internal/assistantskills"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude"
	"github.com/nwverse/persona/server/internal/node/hooks"
	"github.com/nwverse/persona/server/internal/node/secgate"
	"github.com/nwverse/persona/server/internal/nodeclient"
)

// generatedFile is a file the node writes for the sessions it starts: Group is the unit the doctor reports on, Rel
// the path under the node's directory.
type generatedFile struct {
	Group   string
	Rel     string
	Content []byte
}

// generatedGroups are the groups of generatedFiles, then the skills plugin (agent-plugin, assistantskills).
var generatedGroups = []string{"claude-settings.json", "claude-hooks", "assistant-settings.json", "assistant-hooks", "mcp.json"}

const agentPluginGroup = "agent-plugin"

// cuaMCPMatcher is the PreToolUse matcher of Cua Driver's MCP tools, under whatever name with "cua" in it the
// user gave the server (cuaToolOf decides).
const cuaMCPMatcher = "mcp__.*cua.*__.*"

// hookSettings is the settings with Persona's hooks for a claude whose program is bin, of the node whose directory is
// dir: the agents' (assistant false) or the assistant's, which add the Feishu gate on Bash (larkgate.go). The hook
// names dir itself (rootAssign): Claude Code runs it with the claude's environment, which is its pane's (agentenv.go).
func hookSettings(bin, dir string, assistant bool) map[string]any {
	return hookSettingsForOS(runtime.GOOS, bin, dir, assistant)
}

func hookSettingsForOS(goos, bin, dir string, assistant bool) map[string]any {
	return secgate.HookSettingsForOS(goos, bin, dir, secgate.HookCmd(bin, dir, "hook", shellQuote, rootAssign), nodeclient.HomeFlag, nodeclient.ResultContextFlag, cuaMCPMatcher, claude.PowerShellToolEnv)
}

func readonlyPreToolEntry(goos, bin, dir string) map[string]any {
	return secgate.ReadonlyPreToolEntry(goos, bin, dir, secgate.HookCmd(bin, dir, "hook "+nodeclient.DispatchReadonlyFlag, shellQuote, rootAssign), nodeclient.HomeFlag, nodeclient.DispatchReadonlyFlag)
}

// displayHooks is the MessageDisplay hook of the Agents Persona starts, the live replies plugin's (hooksplugin.go,
// livereply.go, #1309), for the node whose directory is dir: Claude Code hands it each batch of whole lines of a reply
// as it shows them. It shows the lines only once the hook is done, whatever "async" says (2.1.319), so the hook just
// passes them to the node and prints nothing (nodeclient.Display, at most 150 ms after it started); the timeout
// (seconds, the shortest whole one) bounds one that hangs, after which Claude shows the lines as they are. It is in
// exec form ("command" the program, "args" its arguments): Claude Code starts it directly instead of through /bin/sh -c,
// which costs every batch 6–8 ms more on a Mac (docs/integrations/claude-integration.md "What the terminal pays").
// Every Claude Code with the event takes exec form (2.1.150 has exec form and not the event; 2.1.200 has both). With
// no shell to put PERSONA_HOME in front (hookSettings), the hook is told dir as an argument (nodeclient.HomeFlag).
// The headless assistant streams its replies itself and has none.
func displayHooks(bin, dir string) []any {
	args := []string{"hook"}
	if dir != "" {
		args = append(args, nodeclient.HomeFlag, dir)
	}
	return []any{map[string]any{"hooks": []any{map[string]any{"type": "command", "command": bin, "args": args, "async": true, "timeout": 1}}}}
}

// generatedFiles is every file writeGeneratedConfig writes under the node's directory dir (but the skills plugin),
// computed without writing. Each set of hooks is there twice: as a plugin for a claude that loads plugins, in a
// settings file for one that does not (hooksplugin.go). The hooks and the MCP server are told dir, as PERSONA_HOME.
// The Agents' live replies plugin is part of their hooks (claude-hooks), written whatever the setting says: a start
// loads it or not (liveRepliesPlugin).
func generatedFiles(bin, dir string) ([]generatedFile, error) {
	var out []generatedFile
	for _, kind := range []string{"claude", "assistant"} {
		assistant := kind == "assistant"
		settings := hookSettings(bin, dir, assistant)
		b, err := marshalJSON(settings)
		if err != nil {
			return nil, err
		}
		out = append(out, generatedFile{Group: kind + "-settings.json", Rel: kind + "-settings.json", Content: b})
		files, err := hooks.PluginFiles(hooksPluginName, "Persona's hooks for the sessions it starts: questions, permission requests and turn ends go to the phone", settings["hooks"], marshalJSON)
		if err != nil {
			return nil, err
		}
		for _, rel := range slices.Sorted(maps.Keys(files)) {
			out = append(out, generatedFile{Group: kind + "-hooks", Rel: filepath.Join(kind+"-hooks", rel), Content: files[rel]})
		}
		if assistant { // only the Agents' group carries the live replies plugin
			continue
		}
		live, err := liveRepliesPluginFiles(bin, dir)
		if err != nil {
			return nil, err
		}
		for _, rel := range slices.Sorted(maps.Keys(live)) {
			out = append(out, generatedFile{Group: kind + "-hooks", Rel: filepath.Join(liveRepliesDir, rel), Content: live[rel]})
		}
	}
	mcpFile, err := agentMCPGeneratedFile(bin, dir)
	if err != nil {
		return nil, err
	}
	return append(out, mcpFile), nil
}

// agentMCPGeneratedFile builds the shared mcp.json the Claude Agent start and herdr resume commands pass with
// --mcp-config (Node.agentMCPConfig). The Paseo bridge reads the same file beside the runtime socket.
func agentMCPGeneratedFile(bin, dir string) (generatedFile, error) {
	server := map[string]any{"command": bin, "args": []string{"mcp"}}
	if dir != "" {
		server["env"] = map[string]string{"PERSONA_HOME": dir}
	}
	mcp, err := marshalJSON(map[string]any{"mcpServers": compat.MCPRegistrationServers(map[string]any{"persona": server})})
	if err != nil {
		return generatedFile{}, err
	}
	return generatedFile{Group: "mcp.json", Rel: "mcp.json", Content: mcp}, nil
}

// writeAgentMCPConfig refreshes only the shared mcp.json on start and resume.
// A command-line fixture without an absolute directory has no shared file.
func (n *Node) writeAgentMCPConfig() error {
	if n.dir == "" || !filepath.IsAbs(n.dir) {
		return nil
	}
	f, err := agentMCPGeneratedFile(n.bin, n.dir)
	if err != nil {
		return err
	}
	path := filepath.Join(n.dir, f.Rel)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return writeFileAtomic(path, f.Content)
}

// writeClaudeConfig writes the hooks, MCP config and skills plugin at startup.
func (n *Node) writeClaudeConfig() error {
	files, err := generatedFiles(n.bin, n.dir)
	if err != nil {
		return err
	}
	return writeGeneratedFiles(n.dir, files)
}

// writeGeneratedFiles writes the supplied config files, the op guard and the skills plugin.
func writeGeneratedFiles(dir string, files []generatedFile) error {
	for _, f := range files {
		path := filepath.Join(dir, f.Rel)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return err
		}
		if err := writeFileAtomic(path, f.Content); err != nil {
			return err
		}
	}
	if err := secgate.EnsureOpGuard(dir); err != nil {
		return err
	}
	// The skills the agents Persona starts load, by version (agentplugin.go): the current one is written beside the
	// previous, which sessions started before keep using.
	return assistantskills.WritePlugin(filepath.Join(dir, agentPluginGroup))
}
