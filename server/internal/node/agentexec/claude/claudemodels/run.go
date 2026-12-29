package claudemodels

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelpool"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/hostproc"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// RunHost is what one isolated request needs of the node.
type RunHost interface {
	// Launcher is the command that starts launcher name in a script, LoginShell the shell a script runs in.
	Launcher(name string) string
	LoginShell(ctx context.Context, script string) *exec.Cmd
	// RunSettings is the --settings of a request by launcher in dir: ours with the launcher's own and its purpose.
	RunSettings(ctx context.Context, launcher, ours, dir, purpose string) (string, error)
	// Forget removes what Claude Code keeps of a run in dir.
	Forget(dir string)
	// Summary is a CLI's output redacted and cut to its error line, Clip an error redacted and shortened.
	Summary(output string) string
	Clip(text string) string
}

// Invoker answers one request via `claude -p` in a fresh directory, with no tools, MCP servers, hooks or kept session.
type Invoker struct{ host RunHost }

var _ agentexec.ModelInvoker = Invoker{}

// NewInvoker is the invoker of one node.
func NewInvoker(host RunHost) Invoker { return Invoker{host: host} }

func (v Invoker) Invoke(ctx context.Context, req agentexec.ModelInvokeRequest) (proto.ModelRunAnswer, error) {
	dir, err := modelpool.NewRunDir()
	if err != nil {
		return proto.ModelRunAnswer{}, err
	}
	defer os.RemoveAll(dir)
	defer v.host.Forget(dir)
	cmd, input, err := v.command(ctx, req.Params, dir)
	if err != nil {
		return proto.ModelRunAnswer{}, err
	}
	if input != nil {
		defer input.Close()
	}
	raw, runErr := cmd.CombinedOutput() // claude -p repeats no prompt: what it prints is its result or its error
	if ctx.Err() != nil {
		return proto.ModelRunAnswer{}, req.Timeout
	}
	return v.answer(req.Params.Launcher, strings.TrimSpace(string(raw)), runErr)
}

// command is the audited run in dir. input is the prompt where a script cannot redirect it.
func (v Invoker) command(ctx context.Context, p proto.ModelRunParams, dir string) (cmd *exec.Cmd, input *os.File, err error) {
	quote := hostproc.LocalShellQuote
	var b strings.Builder
	// -p: headless non-interactive print mode (reads prompt from stdin, exits after completion).
	b.WriteString(" -p")
	// --output-format json: emits a structured JSON envelope with result text, modelUsage, and token usage.
	b.WriteString(" --output-format json")
	// --max-turns 1: hard cap at a single model turn so no multi-step agent loop can occur.
	b.WriteString(" --max-turns 1")
	// --no-session-persistence: prevents writing session transcripts to disk or polluting user session history.
	b.WriteString(" --no-session-persistence")
	// --tools '': disables every built-in Claude Code tool (Bash, Read, Write, Edit, WebFetch, etc.).
	b.WriteString(" --tools ''")
	// --strict-mcp-config: ignores user/project MCP server configs so zero MCP tools are loaded.
	b.WriteString(" --strict-mcp-config")
	if p.System != "" {
		// --system-prompt-file: loads the system prompt from a 0600 temp file instead of exposing it on argv.
		path, err := writeFile(dir, "system.md", p.System)
		if err != nil {
			return nil, nil, err
		}
		b.WriteString(" --system-prompt-file " + quote(path))
	}
	if p.Model != "" {
		b.WriteString(" --model " + quote(p.Model))
	}
	if p.Effort != "" {
		b.WriteString(" --effort " + p.Effort)
	}
	// disableAllHooks: prevents user/project/Persona lifecycle hooks from executing during a background API run.
	// verbose:false keeps the output one result object whatever the user's verbose setting is (#24079).
	ours, err := writeFile(dir, "settings.json", `{"disableAllHooks":true,"verbose":false}`)
	if err != nil {
		return nil, nil, err
	}
	settings, err := v.host.RunSettings(ctx, p.Launcher, ours, dir, p.Purpose)
	if err != nil {
		return nil, nil, err
	}
	b.WriteString(" --settings " + quote(settings))
	prompt, err := writeFile(dir, "prompt.md", p.Prompt)
	if err != nil {
		return nil, nil, err
	}
	if runtime.GOOS != "windows" {
		return v.host.LoginShell(ctx, "cd "+quote(dir)+" && "+v.host.Launcher(p.Launcher)+b.String()+" < "+quote(prompt)), nil, nil
	}
	if input, err = os.Open(prompt); err != nil {
		return nil, nil, err
	}
	cmd = v.host.LoginShell(ctx, v.host.Launcher(p.Launcher)+b.String())
	cmd.Dir, cmd.Stdin = dir, input
	return cmd, input, nil
}

func (v Invoker) answer(launcher, text string, runErr error) (proto.ModelRunAnswer, error) {
	if r, ok := modelpool.ParseClaudeResult(text); ok && !r.IsError() {
		return proto.ModelRunAnswer{Text: r.Result(), Model: r.Model(), Usage: r.Usage()}, nil
	} else if ok {
		text = r.Result()
	}
	if low := strings.ToLower(text); strings.Contains(low, "not logged in") || strings.Contains(low, "run /login") {
		return proto.ModelRunAnswer{}, &rpc.Error{Code: proto.CodeModelRunLoggedOut, Message: "model.run: " + launcher + " is not logged in here"}
	}
	if modelpool.IsIsolationFlagError(text) {
		return proto.ModelRunAnswer{}, fmt.Errorf("model.run: %s CLI does not support required isolation flags; update %s: %s", launcher, launcher, v.host.Summary(text))
	}
	msg := v.host.Summary(text)
	if msg == "" && runErr != nil {
		msg = v.host.Clip(runErr.Error())
	}
	return proto.ModelRunAnswer{}, errors.New("model.run: " + msg)
}

func writeFile(dir, name, text string) (string, error) {
	path := filepath.Join(dir, name)
	return path, os.WriteFile(path, []byte(text), 0o600)
}
