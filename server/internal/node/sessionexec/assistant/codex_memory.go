package assistant

import (
	"os"
	"path/filepath"
	"strings"
	"unicode"

	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/shellcmd"
)

func memoryPath(p string) string { return localpath.ResolveExisting(p, filepath.EvalSymlinks) }

// memoryReaders are the commands ReadsOnlyMemory lets through, with the flags that would make one write or run
// something (sed -i / w, rg --pre…): refused.
var memoryReaders = map[string][]string{"cat": nil, "head": nil, "tail": {"-f", "--follow", "-F"}, "ls": nil, "wc": nil, "nl": nil,
	"grep": nil, "rg": {"--pre", "--pre-glob"}, "sed": {"-i", "--in-place"}}

// ReadsOnlyMemory: a command that only reads, and only the memory directory (cat / head / rg … on paths in it, a
// timeout in front, output to /dev/null at most). What it reads is what the "Memory" page shows anyway.
func ReadsOnlyMemory(command, cwd, dir string, isTimeout, safeRedirect func(string) bool) bool {
	if dir == "" {
		return false
	}
	segs, ok := shellcmd.Split(command)
	if !ok || len(segs) == 0 {
		return false
	}
	touched := false
	for _, sg := range segs {
		w := sg.Words
		if len(w) > 2 && w[0] == "timeout" && isTimeout(w[1]) {
			w = w[2:]
		}
		if len(w) == 0 || sg.Subst || !safeRedirect(sg.Redirect) || strings.Contains(sg.Redirect, "/tmp/") {
			return false
		}
		bad, known := memoryReaders[w[0]]
		if !known {
			return false
		}
		for _, a := range w[1:] {
			for _, b := range bad {
				if a == b || strings.HasPrefix(a, b+"=") || (b == "-i" && strings.HasPrefix(a, "-i")) {
					return false
				}
			}
			if w[0] == "sed" && !strings.HasPrefix(a, "-") && strings.ContainsAny(a, "wWeE") && !strings.Contains(a, "/") {
				return false // a sed script that writes (w file) or runs (e) something
			}
			if strings.Contains(a, "/") && !strings.HasPrefix(a, "-") {
				if p := a; !UnderMemory([]string{p}, cwd, dir) && memoryPath(filepath.Clean(p)) != memoryPath(dir) {
					return false
				}
				touched = true
			}
		}
	}
	return touched
}

// UnderMemory: there are paths, and each (relative ones from cwd) is inside dir. filepath.Rel answers in the system's
// own separator: on Windows a path outside dir comes back as ..\x, which a "../" test took for one inside it and so
// accepted Codex's edits anywhere on the memory's drive unasked (#32626).
func UnderMemory(paths []string, cwd, dir string) bool {
	if dir == "" || len(paths) == 0 {
		return false
	}
	dir = memoryPath(dir)
	for _, p := range paths {
		if !filepath.IsAbs(p) {
			p = filepath.Join(cwd, p)
		}
		rel, err := filepath.Rel(dir, memoryPath(filepath.Clean(p)))
		if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
			return false
		}
	}
	return true
}

// CodexMemoryPrompt tells Codex about the assistant's memory: the same directory and format as Claude Code's
// auto-memory for the assistant's directory (memory.go), so both agents read and write one memory and the app's
// "Memory" page shows it whichever runs. The index (MEMORY.md) goes in as it is now; the files are read when needed.
func CodexMemoryPrompt(dir string, cfg proto.AssistantLark) string {
	if cfg.AutoMemoryOff {
		if !cfg.PrimaryMemoryWriter {
			return ""
		}
		dir = ""
	}
	m := prompts.CodexMemory{Dir: dir, PrimaryMemoryWriter: cfg.PrimaryMemoryWriter}
	if dir == "" {
		return prompts.RenderCodexMemory(m)
	}
	index, _ := os.ReadFile(filepath.Join(dir, "MEMORY.md"))
	if len(index) > 24*1024 {
		m.Index, m.Truncated = strings.TrimLeftFunc(string(index[:24*1024]), unicode.IsSpace), true
	} else {
		m.Index = strings.TrimSpace(string(index))
	}
	return prompts.RenderCodexMemory(m)
}
