package larkgate

import (
	"context"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/hostproc"
	"github.com/nwverse/persona/server/internal/node/larkgateport"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
)

// LoginShell runs script in the user's login shell and returns what it printed.
type LoginShell func(ctx context.Context, script string) []byte

// CLI is what one hub connection's node has learned about lark-cli on this computer: each command's risk level as
// lark-cli reported it, where the program is, and the directories on the login shell's PATH. The zero CLI has learned
// nothing.
type CLI struct {
	mu        sync.Mutex
	risks     map[string]string
	paths     map[string]string
	loginPATH []string
	loginAt   time.Time
}

// CLILookup answers from what is known and asks lark-cli, or the login shell, for the rest. No lock is held while it
// asks.
type CLILookup struct {
	known *CLI
	shell LoginShell
}

// Through is c asking through shell for what it does not know yet.
func (c *CLI) Through(shell LoginShell) CLILookup { return CLILookup{known: c, shell: shell} }

// Risk is each command's risk level under cfg, kept once lark-cli has answered for it.
func (l CLILookup) Risk(cfg proto.AssistantLark) LarkRisk {
	return l.RiskIn(context.Background(), cfg, false)
}

// RiskIn is Risk within parent. strict asks lark-cli every time and takes only what proves a command changes nothing
// on this computer either.
func (l CLILookup) RiskIn(parent context.Context, cfg proto.AssistantLark, strict bool) LarkRisk {
	if cfg.CLI == nil {
		cfg.CLI = &proto.LarkCLI{}
	}
	return func(words []string) string {
		key := cfg.CLI.Profile + "\x00" + strings.Join(words, " ")
		l.known.mu.Lock()
		r, ok := l.known.risks[key]
		l.known.mu.Unlock()
		if ok && !strict {
			return r
		}
		bin := l.BinIn(parent, cfg.CLI)
		if bin == "" {
			return ""
		}
		ctx, cancel := context.WithTimeout(parent, 10*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, bin, append(append(LarkCLIProfile(cfg.CLI), words...), "--help")...)
		cmd.Env = nodeclient.LarkCLIEnv(bin, LarkCLIProfile(cfg.CLI))
		cmd.WaitDelay = time.Second
		out, err := cmd.CombinedOutput()
		r = larkgateport.RiskOf(out, words)
		if strict {
			// A managed risk cache entry has no evidence about local side effects.
			return larkgateport.ReadonlyRisk(out, r, err, LarkCLIKnownReads[strings.Join(words, "/")])
		}
		if r == "" || (r == LarkCLIMissing && err != nil) {
			return "" // not cached: lark-cli may be updating, or missing for now; only a clean run says "no such command"
		}
		l.known.mu.Lock()
		if l.known.risks == nil {
			l.known.risks = map[string]string{}
		}
		l.known.risks[key] = r
		l.known.mu.Unlock()
		return r
	}
}

// Bin is where c's program is ("" when nothing finds it).
func (l CLILookup) Bin(c *proto.LarkCLI) string { return l.BinIn(context.Background(), c) }

// BinIn is Bin within parent.
func (l CLILookup) BinIn(parent context.Context, c *proto.LarkCLI) string {
	if parent.Err() != nil {
		return ""
	}
	bin := c.Bin
	if bin == "" {
		bin = "lark-cli"
	}
	if filepath.IsAbs(bin) {
		return bin
	}
	l.known.mu.Lock()
	p, ok := l.known.paths[bin]
	l.known.mu.Unlock()
	if ok {
		return p
	}
	if p, _ = exec.LookPath(bin); p == "" {
		ctx, cancel := context.WithTimeout(parent, 15*time.Second)
		out := l.shell(ctx, hostproc.LocalCommandPath(bin))
		cancel()
		lines := strings.Split(strings.TrimSpace(string(out)), "\n")
		if last := strings.TrimSpace(lines[len(lines)-1]); filepath.IsAbs(last) {
			p = last
		}
	}
	if p != "" {
		l.known.mu.Lock()
		if l.known.paths == nil {
			l.known.paths = map[string]string{}
		}
		l.known.paths[bin] = p
		l.known.mu.Unlock()
	}
	return p
}

// loginPATH is the login shell's PATH directories: the ones the assistant's Bash resolves programs in. Claude Code runs
// each command through the user's shell snapshot (larkgate_env.go), which restores that PATH, and an npm global lark-cli
// and the node it starts live in a version manager's directory that this process's own PATH need not have (#12483).
// Asked at most once per LarkLoginPATHRetry; nil when the shell cannot say.
func (l CLILookup) loginPATH() []string {
	l.known.mu.Lock()
	dirs, at := l.known.loginPATH, l.known.loginAt
	l.known.mu.Unlock()
	if dirs != nil || time.Since(at) < LarkLoginPATHRetry {
		return dirs
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	out := l.shell(ctx, hostproc.LocalEnvironmentRead("PATH", LarkLoginPATHMark))
	cancel()
	dirs = ParseLoginPATH(out)
	l.known.mu.Lock()
	l.known.loginAt = time.Now()
	if dirs != nil {
		l.known.loginPATH = dirs
	}
	l.known.mu.Unlock()
	return dirs
}

// TrustedPATH is the login shell's PATH directories plus the directory of the configured or resolved lark-cli binary, so
// explicit PATH prefixes pointing at lark-cli's bin directory stay trusted even when the login shell defaults to another
// version or accesses HOME through a symlink.
func (l CLILookup) TrustedPATH(cfg proto.AssistantLark) LarkExtraPATH {
	return func() []string {
		dirs := append([]string(nil), l.loginPATH()...)
		if cfg.CLI != nil {
			if bin := l.Bin(cfg.CLI); filepath.IsAbs(bin) {
				dirs = append(dirs, filepath.Dir(bin))
			}
		}
		return dirs
	}
}
