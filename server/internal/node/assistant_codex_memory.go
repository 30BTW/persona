package node

import (
	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
)

func readsOnlyMemory(command, cwd, dir string) bool {
	return assistant.ReadsOnlyMemory(command, cwd, dir, timeoutArg.MatchString, safeRedirect)
}
func allUnder(paths []string, cwd, dir string) bool { return assistant.UnderMemory(paths, cwd, dir) }
func codexMemoryPrompt(dir string) string           { return assistant.CodexMemoryPrompt(dir) }

// realPath is p with its symlinks resolved as far as it exists: its longest existing ancestor (a file about to be
// written, a checkout to be made, need not exist yet), so two spellings of one place compare — a path written through a
// link (~/.claude/..., macOS's /var for /private/var) and a resolved one. p as it is when nothing of it resolves.
func realPath(p string) string {
	return realPathIn(p, nil)
}

func realPathIn(p string, pass *codexListPass) string {
	return localpath.ResolveExisting(p, pass.evalSymlinks)
}
