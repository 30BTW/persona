package node

import (
	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/node/larkgate"
	"github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/proto"
)

func readsOnlyMemory(command, cwd, dir string) bool {
	return assistant.ReadsOnlyMemory(command, cwd, dir, larkgate.TimeoutArg.MatchString, larkgate.SafeRedirect)
}
func codexMemoryPrompt(dir string) string {
	return assistant.CodexMemoryPrompt(dir, proto.AssistantLark{})
}

// realPath is p with its symlinks resolved as far as it exists: its longest existing ancestor (a file about to be
// written, a checkout to be made, need not exist yet), so two spellings of one place compare — a path written through a
// link (~/.claude/..., macOS's /var for /private/var) and a resolved one. p as it is when nothing of it resolves.
func realPath(p string) string {
	return realPathIn(p, nil)
}

func realPathIn(p string, pass *listFS) string {
	return localpath.ResolveExisting(p, pass.evalSymlinks)
}
