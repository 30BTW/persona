package node

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

var errWebBundleReviewSession = i18n.Err("web-bundle.restricted_session")

func webBundleSessionReserved(ids ...string) bool {
	return slices.ContainsFunc(ids, extwire.IsWebBundleReviewSession)
}

func init() { nodeRPC(extwire.DeviceWebBundleReview, (*Node).webBundleReview) }

func (n *Node) webBundleReview(ctx context.Context, req extwire.WebBundleNodeReview) (extwire.WebBundleReviewCompletion, error) {
	job := req.Run.Job
	b := job.Binding
	if b.MachineID == "" || !req.Run.Valid() {
		return extwire.WebBundleReviewCompletion{}, errors.New("invalid custom Web review binding")
	}
	ctx, cancel := context.WithDeadline(ctx, job.ExpiresAt)
	defer cancel()
	out := extwire.WebBundleReviewCompletion{Binding: b}
	out.Result = n.runWebBundleReview(ctx, req)
	return out, nil
}

func (n *Node) runWebBundleReview(ctx context.Context, req extwire.WebBundleNodeReview) extwire.WebBundleReviewResult {
	incomplete := extwire.IncompleteWebBundleReview
	input, failure := extwire.WebBundleReviewData(req.Run.Snapshot)
	if failure != "" {
		return incomplete(failure)
	}
	select {
	case modelRunSlots <- struct{}{}:
		defer func() { <-modelRunSlots }()
	case <-ctx.Done():
		return incomplete(extwire.ReviewTimeout)
	}
	agent := n.webBundleReviewAgent(req.Launcher)
	if agent == "" {
		return incomplete(extwire.ReviewIsolation)
	}
	if (modelExecution{Model: req.Model}).checkModel() != nil || validModesFor(agent, "", req.Effort) != nil ||
		agent == agyAgent && proto.IsOrchestratorModelID(req.Model) {
		return incomplete(extwire.ReviewUnavailable)
	}
	dir, err := mkModelRunTempDir()
	if err != nil {
		return incomplete(extwire.ReviewUnavailable)
	}
	defer os.RemoveAll(dir)
	cmd, failure := n.webBundleReviewCommand(ctx, dir, agent, req, input)
	if failure != "" {
		return incomplete(failure)
	}
	output, stderr := &cappedBuffer{max: 256 << 10}, &cappedBuffer{max: 32 << 10}
	cmd.Stdout, cmd.Stderr = output, stderr
	killGroupOnCancel(cmd)
	err = cmd.Run()
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return incomplete(extwire.ReviewTimeout)
	case output.dropped > 0:
		return incomplete(extwire.ReviewTruncated)
	case err != nil || ctx.Err() != nil:
		if diagnostic := string(stderr.buf); isIsolationFlagError(diagnostic) || agent == agyAgent && isAgyMissingAgentError(diagnostic) ||
			agent == "codex" && codexReviewIsolationError(diagnostic) {
			return incomplete(extwire.ReviewIsolation)
		}
		return incomplete(extwire.ReviewUnavailable)
	}
	switch agent {
	case "claude":
		return decodeWebBundleReview(output.buf, string(req.Run.Job.Binding.SessionID))
	case "codex":
		if codexReviewIsolationError(string(stderr.buf)) {
			return incomplete(extwire.ReviewIsolation)
		}
		return decodeCodexWebBundleReview(output.buf)
	default:
		return decodeAgyWebBundleReview(output.buf)
	}
}

// Run only verified local CLIs. A wrapper could append flags that load tools or
// run hooks, so use the executable itself with only the credential and transport
// settings needed for the selected launcher.
func (n *Node) webBundleReviewAgent(launcher string) string {
	if proto.IsExternalLauncher(launcher) || n.launcherRemoteAgent(launcher) {
		return ""
	}
	if l, managed := n.managedLauncher(launcher); managed {
		if l.AgentType() == "claude" && l.Kind != "api" {
			return "claude"
		}
		return ""
	}
	if rt := n.runtimeOf(launcher); rt != nil {
		if launcher == agyAgent && n.isBuiltinAgyRuntime(rt) {
			return agyAgent
		}
		return ""
	}
	switch launcher {
	case "claude", "codex", agyAgent:
		return launcher
	default:
		return ""
	}
}

func (n *Node) webBundleReviewCommand(ctx context.Context, dir, agent string, req extwire.WebBundleNodeReview, input []byte) (*exec.Cmd, extwire.WebBundleReviewFailure) {
	var args, env []string
	var bin string
	p := proto.ModelRunParams{Model: req.Model, Effort: req.Effort, System: prompts.RenderWebBundleReview(prompts.WebBundleReview{Language: req.Lang})}
	switch agent {
	case "claude":
		var ok bool
		env, ok = n.webBundleReviewEnv(ctx, req.Launcher)
		if !ok {
			return nil, extwire.ReviewIsolation
		}
		bin = agentExecutableOnDisk(agent)
		args = webBundleReviewArgs(string(req.Run.Job.Binding.SessionID), p.System)
		if p.Model != "" {
			args = append(args, "--model", p.Model)
		}
		if p.Effort != "" && p.Effort != effortAuto {
			args = append(args, "--effort", p.Effort)
		}
		env = append(env, "CLAUDE_CONFIG_DIR="+dir, "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1",
			"CLAUDE_CODE_DISABLE_REFUSAL_FALLBACK=1", "DISABLE_AUTO_COMPACT=1", "DISABLE_AUTOUPDATER=1")
	case "codex":
		bin = agentExecutableOnDisk(agent)
		if bin == "" {
			bin = bundledCodexCLI()
		}
		if p.Effort == effortAuto {
			p.Effort = ""
		}
		env = webBundleReviewProcessEnv("HOME", "USERPROFILE", "CODEX_HOME", "OPENAI_API_KEY", "CODEX_API_KEY", "OPENAI_BASE_URL")
		var failure extwire.WebBundleReviewFailure
		args, failure = codexWebBundleReviewArgs(ctx, bin, dir, p)
		if failure != "" {
			return nil, failure
		}
		args = append(codexProviderArgs(nil, env, ""), args...)
	case agyAgent:
		bin = n.builtinAgyExecutable()
		settings, err := n.writeAgyModelRunFiles(dir, p.System, "", nil, nil)
		if err != nil {
			return nil, extwire.ReviewUnavailable
		}
		home, err := n.prepareAgyIsolatedHome(dir, true)
		if err != nil {
			return nil, extwire.ReviewUnavailable
		}
		args = agyModelRunArgs(p, settings)
		input = agyModelRunInput(string(input))
		env = webBundleReviewProcessEnv("DBUS_SESSION_BUS_ADDRESS", "XDG_RUNTIME_DIR")
		env = append(env, "HOME="+home, "USERPROFILE="+home, "XDG_CONFIG_HOME="+filepath.Join(home, ".config"),
			"XDG_DATA_HOME="+filepath.Join(home, ".local", "share"), "XDG_CACHE_HOME="+filepath.Join(home, ".cache"),
			"AGY_CLI_DISABLE_AUTO_UPDATE=true")
		env = withAgyFileSignIn(env, filepath.Join(home, ".gemini", "antigravity-cli"))
	}
	if !filepath.IsAbs(bin) {
		return nil, extwire.ReviewUnavailable
	}
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir, cmd.Stdin = dir, bytes.NewReader(input)
	cmd.Env = append(env, "PATH="+filepath.Dir(bin)+string(os.PathListSeparator)+os.Getenv("PATH"))
	return cmd, ""
}

func webBundleReviewProcessEnv(extra ...string) []string {
	return slices.DeleteFunc(os.Environ(), func(entry string) bool {
		name, _, _ := strings.Cut(entry, "=")
		switch name {
		case "HTTPS_PROXY", "HTTP_PROXY", "NO_PROXY", "https_proxy", "http_proxy", "no_proxy", "NODE_EXTRA_CA_CERTS",
			"SSL_CERT_FILE", "SSL_CERT_DIR", "SYSTEMROOT", "SystemRoot", "TMP", "TEMP", "TMPDIR", "LANG":
			return false
		default:
			return !slices.Contains(extra, name)
		}
	})
}

func webBundleReviewArgs(cliID, system string) []string {
	return []string{"--bare", "--print", "--tools", "", "--strict-mcp-config", "--mcp-config", `{"mcpServers":{}}`,
		"--setting-sources", "", "--settings", `{"disableAllHooks":true}`, "--disable-slash-commands",
		"--no-session-persistence", "--session-id", cliID, "--max-turns", "1", "--output-format", "stream-json", "--verbose",
		"--json-schema", extwire.WebBundleReviewSchema, "--system-prompt", system}
}

// webBundleReviewEnv keeps model and transport configuration from a local
// Claude launcher. The launcher cannot attach arguments, tools, hooks or plugins.
func (n *Node) webBundleReviewEnv(ctx context.Context, launcher string) ([]string, bool) {
	profile := os.Getenv("CLAUDE_CONFIG_DIR")
	if d := n.claudeStartDir.Load(); d != nil && *d != "" {
		profile = *d
	}
	if profile == "" {
		profile = filepath.Join(n.home, ".claude")
	}
	profile = shellPath(profile, n.home)
	for _, p := range claudePolicyPaths(profile) {
		if _, err := os.Lstat(p); !errors.Is(err, os.ErrNotExist) {
			return nil, false
		}
	}
	env := os.Environ()
	if _, managed := n.managedLauncher(launcher); managed {
		l, err := n.readyManagedLauncher(ctx, launcher)
		if err != nil || l.AgentType() != "claude" {
			return nil, false
		}
		clear := envClearFor(l)
		env = slices.DeleteFunc(env, func(entry string) bool {
			name, _, _ := strings.Cut(entry, "=")
			return slices.Contains(clear, name)
		})
		env = append(env, managedEnv(l)...)
	} else if launcher != "claude" || n.runtimeOf(launcher) != nil {
		return nil, false
	} else if settings, err := readLauncherSettings(filepath.Join(profile, "settings.json"), profile, n.home); err == nil {
		if values, ok := settings["env"].(map[string]any); ok {
			for k, v := range values {
				if value, ok := v.(string); ok {
					env = append(env, k+"="+value)
				}
			}
		}
		if model, ok := settings["model"].(string); ok {
			env = append(env, "ANTHROPIC_MODEL="+model)
		}
	}
	return slices.DeleteFunc(env, func(entry string) bool {
		name, _, _ := strings.Cut(entry, "=")
		switch name {
		case "ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_BASE_URL", "ANTHROPIC_CUSTOM_HEADERS", "ANTHROPIC_MODEL",
			"ANTHROPIC_DEFAULT_OPUS_MODEL", "ANTHROPIC_DEFAULT_SONNET_MODEL", "ANTHROPIC_DEFAULT_HAIKU_MODEL",
			"HTTPS_PROXY", "HTTP_PROXY", "NO_PROXY", "https_proxy", "http_proxy", "no_proxy", "NODE_EXTRA_CA_CERTS",
			"SYSTEMROOT", "SystemRoot", "TMP", "TEMP", "TMPDIR", "LANG":
			return false
		default:
			return true
		}
	}), true
}

func decodeWebBundleReview(raw []byte, cliID string) extwire.WebBundleReviewResult {
	incomplete := extwire.IncompleteWebBundleReview
	var result extwire.WebBundleReviewResult
	var isolated bool
	for _, line := range bytes.Split(bytes.TrimSpace(raw), []byte{'\n'}) {
		var e struct {
			Type       string                  `json:"type"`
			Subtype    string                  `json:"subtype"`
			SessionID  string                  `json:"session_id"`
			Tools      []string                `json:"tools"`
			MCPServers []json.RawMessage       `json:"mcp_servers"`
			Skills     []string                `json:"skills"`
			Plugins    []struct{ Path string } `json:"plugins"`
			IsError    *bool                   `json:"is_error"`
			StopReason string                  `json:"stop_reason"`
			Structured json.RawMessage         `json:"structured_output"`
			ParentTool string                  `json:"parent_tool_use_id"`
			Message    json.RawMessage         `json:"message"`
		}
		if json.Unmarshal(line, &e) != nil || e.SessionID != cliID {
			return incomplete(extwire.ReviewTruncated)
		}
		if e.ParentTool != "" || e.Type == "assistant" && !webBundleReviewToolUse(e.Message) {
			return incomplete(extwire.ReviewIsolation)
		}
		if e.Type == "system" && e.Subtype == "init" {
			if isolated || !slices.Equal(e.Tools, []string{"StructuredOutput"}) || len(e.MCPServers) != 0 || len(e.Skills) != 0 ||
				slices.ContainsFunc(e.Plugins, func(p struct{ Path string }) bool { return p.Path != "builtin" }) {
				return incomplete(extwire.ReviewIsolation)
			}
			isolated = true
		}
		if e.Type != "result" {
			continue
		}
		if !isolated {
			return incomplete(extwire.ReviewIsolation)
		}
		if result.Verdict != "" || e.Subtype != "success" || e.IsError == nil || *e.IsError || e.StopReason != "tool_use" {
			return incomplete(extwire.ReviewTruncated)
		}
		result = extwire.DecodeWebBundleReviewResult(e.Structured)
		if result.Failure != "" {
			return result
		}
	}
	if !isolated || !result.Valid() {
		return incomplete(extwire.ReviewTruncated)
	}
	return result
}

func webBundleReviewToolUse(raw json.RawMessage) bool {
	type block struct{ Type, Name string }
	var message struct{ Content []block }
	return json.Unmarshal(raw, &message) == nil && !slices.ContainsFunc(message.Content, func(b block) bool {
		return b.Type == "server_tool_use" || b.Type == "tool_use" && b.Name != "StructuredOutput"
	})
}
