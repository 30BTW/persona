package node

import (
	"context"
	"os"
	"os/exec"
	"runtime"
	"time"

	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/proto"
)

// ---- a fallback that can hold the conversation (#10277) ----
//
// The bounded recovery (#3204) once moved a Codex conversation from a 1M-context model to the next entry of the
// launcher's list, a 131k one, while the conversation's fixed part (instructions, tool declarations, the message) was
// 166-194k tokens: Codex compacted before every step and the turn never ended. The list Codex's model/list gives
// carries no window; `codex debug models` renders the same catalog with each model's. Claude Code's lists declare
// none, so their order stays the list's.
//
// The window math, fit predicates, catalog cache and script formatting live in assistantrecovery and node/assistant;
// this file keeps the transcript/catalog IO and the Node method that assembles the fit.

// assistantFit is the node shell's fit value, carrying the same three inputs as assistantrecovery.Fit: need, the
// conversation's last request with room to answer (0 when the transcript has not said); prefer, the asked model's
// window (0 when not known); and windows, the launcher catalog's declared windows by model id.
type assistantFit struct {
	need, prefer int
	windows      map[string]int
}

// assistantFallbackFit is the fit for conversation id on launcher: its last request from its transcript, the asked-for
// model's window (configured, else the launcher default it stands for, else the model that failed; else the window
// the transcript recorded), and the launcher's declared windows.
func (n *Node) assistantFallbackFit(ctx context.Context, id, launcher string, list proto.LauncherModels, configured, current string) assistantFit {
	var windows map[string]int
	if list.Agent == "codex" {
		windows = n.codexModelWindows(ctx, launcher)
	}
	m := n.metaOf(id)
	need, prefer := nodeassistant.FallbackFitValues(list, windows, m.contextTokens, m.contextWindow, configured, current)
	return assistantFit{need: need, prefer: prefer, windows: windows}
}

// codexModelWindows is launcher's models' windows, read from its codex's `debug models` and kept for CodexWindowsTTL.
func (n *Node) codexModelWindows(ctx context.Context, launcher string) map[string]int {
	key := n.home + "\x00" + launcher
	windows, err := nodeassistant.CachedCodexWindows(key, time.Now(), func() ([]byte, error) {
		return codexDebugModels(ctx, n, launcher)
	})
	if err != nil {
		n.logger.Printf("assistant recovery: %s's model windows: %v", launcher, err)
	}
	return windows
}

// codexDebugModelsScript runs launcher's codex as `codex debug models`, the way codexmodels runs it as an
// app-server: a managed launcher's `personad launch` runs codex itself, so the subcommand follows its words.
func (n *Node) codexDebugModelsScript(launcher string) string {
	_, managed := n.managed.Launcher(launcher)
	return nodeassistant.CodexDebugModelsScript(n.launcherForScript(launcher), managed)
}

// codexDebugModels is the output of launcher's `codex debug models`, run in an empty directory; a variable for tests.
var codexDebugModels = func(ctx context.Context, n *Node, launcher string) ([]byte, error) {
	shell, err := interactiveShell()
	if err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp("", "persona-models-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	ctx, cancel := context.WithTimeout(ctx, launcherModelsTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, shell, shellFlag(shell), n.codexDebugModelsScript(launcher), "persona")
	if runtime.GOOS == "windows" {
		cmd = shellCLICommand(ctx, shell, n.launcherForScript(launcher)+" debug models", nil)
	}
	cmd.Dir = dir
	killGroupOnCancel(cmd)
	return cmd.Output()
}
