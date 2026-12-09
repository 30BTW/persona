package node

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/modelhttp"
	"github.com/nwverse/persona/server/internal/shellcmd"
)

// nativeModelRunCodexCommand uses argv, a working directory and file stdin, with no PowerShell or Bash prerequisite.
// Managed launchers keep Launch's provider, proxy and sandbox handling. Parsed aliases can run natively too;
// functions and arbitrary shell scripts retain the compatible shell path rather than silently changing accounts.
func (n *Node) nativeModelRunCodexCommand(ctx context.Context, launcher string, args []string, dir string, input *os.File) (*exec.Cmd, bool, error) {
	source := modelSourceEnvironment(modelhttp.Source{Role: "background"}, n.bin)
	env := append(withoutEnv(os.Environ(), envNames(source)), source...)
	if provider, ok := n.managedLauncher(launcher); ok && provider.AgentType() == "codex" {
		bin := n.bin
		if bin == "" {
			var err error
			bin, err = os.Executable()
			if err != nil || bin == "" {
				return nil, true, fmt.Errorf("model.run: cannot resolve current executable for managed launcher: %v", err)
			}
		}
		cmd := exec.CommandContext(ctx, bin, append([]string{"launch", launcher}, args...)...)
		cmd.Dir, cmd.Stdin, cmd.Env = dir, input, env
		return cmd, true, nil
	}
	words, ok := n.codexArgv(launcher)
	if !ok {
		return nil, false, nil
	}
	for len(words) > 0 && shellcmd.AssignRe.MatchString(words[0]) {
		name, _, _ := strings.Cut(words[0], "=")
		env = append(withoutEnv(env, []string{name}), words[0])
		words = words[1:]
	}
	if len(words) == 0 {
		return nil, true, fmt.Errorf("model.run: Codex launcher has no executable")
	}
	if filepath.IsAbs(words[0]) && filepath.Ext(words[0]) == "" {
		return nil, false, nil // a discovered POSIX wrapper, not a native Windows executable
	}
	// Do not reinterpret a custom wrapper (for example ssh or a shell function) as the local Codex executable.
	name := strings.TrimSuffix(strings.ToLower(filepath.Base(words[0])), ".exe")
	if name != "codex" && name != "codex.cmd" {
		return nil, false, nil
	}
	path, err := exec.LookPath(words[0])
	if err != nil && name == "codex" && filepath.Dir(words[0]) == "." {
		path = agentExecutableOnDisk("codex")
	}
	if path == "" {
		return nil, true, fmt.Errorf("model.run: Codex executable not found; add its bin directory to the node PATH")
	}
	// An extensionless wrapper found by discovery still needs its shell. Native .exe and npm's supported .cmd shim
	// are never retried through a shell after failure: an auth, isolation or provider error must remain a failure.
	if ext := strings.ToLower(filepath.Ext(path)); ext != ".exe" && ext != ".com" && ext != ".cmd" && ext != ".bat" {
		return nil, false, nil
	}
	path, env, err = codexStartProgram(path, true, env)
	if err != nil {
		return nil, true, err
	}
	argv := append(append([]string(nil), words...), args...)
	home, _ := os.UserHomeDir()
	if err := guardCodexWritableSymlinks(ctx, argv, env, dir, home); err != nil {
		return nil, true, err
	}
	argv, env = codexModelSource(argv, env, dir, home)
	cmd := exec.CommandContext(ctx, path, argv[1:]...)
	cmd.Dir, cmd.Stdin, cmd.Env = dir, input, env
	return cmd, true, nil
}
