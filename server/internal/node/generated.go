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

const hooksPluginDescription = "Persona's hooks for the sessions it starts: questions, permission requests and turn ends go to the phone"

// hookSettings builds Persona's shell-form settings map (native args on Windows) for bin and dir.
func hookSettings(bin, dir string, assistant bool) map[string]any {
	return hookSettingsForOS(runtime.GOOS, bin, dir, assistant)
}

func hookSettingsForOS(goos, bin, dir string, assistant bool) map[string]any {
	return secgate.HookSettingsForOS(goos, bin, dir, secgate.HookCmd(bin, dir, "hook", shellQuote, rootAssign), nodeclient.HomeFlag, nodeclient.ResultContextFlag, cuaMCPMatcher, claude.PowerShellToolEnv)
}

// generatedFiles computes every generated config file under dir without writing: shell-form settings files,
// native command+args hooks plugins (>=2.1.150), the live replies plugin, and mcp.json.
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
		cmd := secgate.HookCmd(bin, dir, "hook", shellQuote, rootAssign)
		pHooks := secgate.PluginHooksForOS(runtime.GOOS, true, bin, dir, cmd, nodeclient.HomeFlag, nodeclient.ResultContextFlag, cuaMCPMatcher)
		files, err := hooks.PluginFiles(hooksPluginName, hooksPluginDescription, pHooks, marshalJSON)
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

// writeNodePluginFile ensures path's parent directory exists and writes content atomically.
func writeNodePluginFile(path string, content []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return writeFileAtomic(path, content)
}

// writeAgentMCPConfig refreshes only the shared mcp.json on start and resume.
func (n *Node) writeAgentMCPConfig() error {
	if n.dir == "" || !filepath.IsAbs(n.dir) {
		return nil
	}
	f, err := agentMCPGeneratedFile(n.bin, n.dir)
	if err != nil {
		return err
	}
	return writeNodePluginFile(filepath.Join(n.dir, f.Rel), f.Content)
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
		if err := writeNodePluginFile(filepath.Join(dir, f.Rel), f.Content); err != nil {
			return err
		}
	}
	if err := secgate.EnsureOpGuard(dir); err != nil {
		return err
	}
	return assistantskills.WritePlugin(filepath.Join(dir, agentPluginGroup))
}
