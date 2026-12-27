package runtimeextras

import (
	"os"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/prompts"
)

// RuntimeMemory is what a runtime is told of the memory in dir with each message: told is the folder, nil to say nothing
// of it, and an empty one takes it back from a runtime that keeps it (standing). Such a runtime gets the rules as a layer
// of their own; first is the folder whose index goes with the first message for one that does not.
func RuntimeMemory(dir string, standing bool, primary ...bool) (told *string, rules, first string) {
	writer := len(primary) > 0 && primary[0]
	if dir != "" || standing || writer {
		told = &dir
	}
	if !standing {
		return told, "", dir
	}
	if dir != "" || writer {
		rules = prompts.RenderRuntimeInstructions(prompts.RuntimeInstructions{Dir: dir, Standing: true, PrimaryMemoryWriter: writer})
	}
	return told, rules, ""
}

// CopyStartMemory prepares the system layer before the runtime opens the session.
// Legacy runtimes only receive memory_dir on send.
func CopyStartMemory(start map[string]any, turn agentexec.SendRequest) {
	if turn.MemoryRules != "" {
		start["memory_dir"] = *turn.MemoryDir
		start["memory_instructions"] = turn.MemoryRules
	}
}

func clipUTF8Bytes(b []byte, limit int) []byte {
	if len(b) <= limit {
		return b
	}
	n := limit
	for n > 0 && limit-n < utf8.UTFMax && !utf8.RuneStart(b[n]) {
		n--
	}
	if n < limit {
		if r, size := utf8.DecodeRune(b[n:]); r == utf8.RuneError && size == 1 {
			return b[:limit]
		} else if n+size <= limit {
			return b[:n+size]
		}
	}
	return b[:n]
}

// FirstTurnInstructions preserves skill gates even when a local runtime owns the index.
func FirstTurnInstructions(r prompts.RuntimeInstructions) string {
	if r.Dir != "" {
		index, _ := os.ReadFile(filepath.Join(r.Dir, "MEMORY.md"))
		if len(index) > 24*1024 {
			r.Index, r.Truncated = strings.TrimLeftFunc(string(clipUTF8Bytes(index, 24*1024)), unicode.IsSpace), true
		} else {
			r.Index = strings.TrimSpace(string(index))
		}
	}
	return prompts.RenderRuntimeInstructions(r)
}

// MemoryUnderHome expands a home alias before a standing runtime checks every
// ancestor for symlinks. Never resolve links inside the granted home directory.
func MemoryUnderHome(home, dir string) string {
	if dir == "" || !filepath.IsAbs(home) {
		return dir
	}
	rel, err := filepath.Rel(home, dir)
	if err != nil || !filepath.IsLocal(rel) {
		return dir
	}
	real, err := filepath.EvalSymlinks(home)
	if err != nil {
		return dir
	}
	return filepath.Join(real, rel)
}
