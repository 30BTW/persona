package orchestrator

import (
	"context"
	"maps"
	"os"
	"path/filepath"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/cursor"
	"github.com/nwverse/persona/server/internal/node/agentexec/usagequota"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	usageWindowsEvery = 5 * time.Minute
	usageWindowsFirst = 20 * time.Second
	usageWindowsScan  = 12 // rollouts looked into per Codex home
)

// codexHomes lists the default and registered Codex homes, deduplicated by
// real path, after the Codex owner filtered unreachable homes.
func (w *Windows) codexHomes() []string {
	seen := map[string]bool{}
	var out []string
	for _, home := range w.sources.codexHomes() {
		path := w.realPath(home)
		if seen[path] {
			continue
		}
		seen[path] = true
		out = append(out, home)
	}
	return out
}

func (w *Windows) realPath(p string) string {
	if w.sources.realPath != nil {
		return w.sources.realPath(p)
	}
	if resolved, err := filepath.EvalSymlinks(p); err == nil {
		return resolved
	}
	return p
}

// Refresh keeps CLI / app-server calls outside the lock, so an RPC can still
// read local files or return the last sample while the CLIs check accounts.
// Disabling polling also cancels and discards an in-flight round.
func (w *Windows) Refresh(ctx context.Context, mode RefreshMode) {
	w.Restore(w.nowTime())
	w.round.Lock()
	defer w.round.Unlock()
	w.mu.Lock()
	if w.off || w.cancel != nil || ctx.Err() != nil {
		w.mu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(ctx)
	w.cancel = cancel
	cursorCtx, stopCursor := context.WithCancel(ctx)
	w.cancelCursor = stopCursor
	cursorReady := !w.awaitingConfig
	disabledProviders := w.disabledProviders
	prevClaudeProbes := maps.Clone(w.claudeProbes)
	prevAgyProbes := maps.Clone(w.agyProbes)
	prevCursorProbe := w.cursorProbe
	prevAccounts := maps.Clone(w.accounts)
	w.mu.Unlock()
	defer cancel()

	homes := w.codexHomes()
	claudeDirs := w.sources.claudeDirs()
	found := w.collectWithClaudeDirs(w.nowTime(), homes, claudeDirs)
	maps.Copy(found, w.collectLocalFiles(ctx, w.nowTime()))
	if registry := w.sources.driverRegistry(); registry != nil {
		maps.Copy(found, CollectDriverUsage(ctx, registry, w.sources.runtimeLaunchers(), disabledProviders, w.nowTime()))
	}
	w.collectCodexAppUsage(ctx, w.codexCLI, homes, found)
	probeUpdates := w.collectClaudeCLIUsage(ctx, claudeDirs, prevClaudeProbes, found)
	agyUpdates := w.collectAgyWrapperUsage(ctx, prevAgyProbes, prevAccounts, found, mode.Manual)
	var cursorUpdate cursor.UsageProbe
	var cursorRan bool
	if cursorReady {
		env := cursor.NewUsageProbeEnv(
			w.Home(), w.Dir(), disabledProviders,
			w.sources.seedEnv,
			w.sources.dirReadable,
			func(since time.Time) bool {
				if w.sources.cursorActiveSince == nil {
					return false
				}
				return w.sources.cursorActiveSince(since)
			},
		)
		cursorUpdate, cursorRan = cursor.CollectCLIUsage(cursorCtx, env, prevCursorProbe, found, mode.Manual)
	}

	w.mu.Lock()
	w.cancel, w.cancelCursor = nil, nil
	if ctx.Err() == nil {
		at := w.nowTime()
		if len(probeUpdates) > 0 {
			if w.claudeProbes == nil {
				w.claudeProbes = map[string]claudeProbeState{}
			}
			for k, v := range probeUpdates {
				w.claudeProbes[k] = v
			}
		}
		if len(agyUpdates) > 0 {
			if w.agyProbes == nil {
				w.agyProbes = map[string]agyProbeState{}
			}
			maps.Copy(w.agyProbes, agyUpdates)
		}
		accounts := usagequota.MergeUsage(w.accounts, found, at)
		if cursorCtx.Err() != nil || cursor.UsageProbeDisabled(w.Dir(), w.disabledProviders) {
			w.cursorProbe = cursor.UsageProbe{}
			accounts = usagequota.WithoutCursorCLIUsage(accounts)
		} else if cursorRan {
			w.cursorProbe = cursorUpdate
		}
		w.setAccounts(accounts, at)
		w.scanRestored = false
		w.scanGen++
	}
	w.mu.Unlock()
	w.persist()
}

// collectLocalWindowFiles is the snapshot fallback: Codex rollouts and Claude
// status-line drops only. Local registered usage files are scanned by a refresh
// round, not by the regular snapshot RPC, matching the historical behavior.
func (w *Windows) collectLocalWindowFiles(now time.Time) map[string]proto.UsageNodeAccount {
	homes := w.codexHomes()
	// Snapshot collection leaves Claude dir discovery lazy: pass no dirs so
	// collectWithClaudeDirs scans them only for one unnamed status drop that
	// needs local plan enrichment, matching collectUsageWindows' nil argument.
	return w.collectWithClaudeDirs(now, homes, nil)
}

// collectWithClaudeDirs reads the Codex rollouts and Claude status drops once.
func (w *Windows) collectWithClaudeDirs(now time.Time, homes, claudeDirs []string) map[string]proto.UsageNodeAccount {
	out := map[string]proto.UsageNodeAccount{}
	scan := w.sources.beginCodexScan()
	for _, home := range homes {
		if !w.codexHomeReadable(home) {
			continue
		}
		if a, ok := w.codexUsageAccountIn(home, now, scan); ok {
			source := usagequota.HashKey(w.realPath(home))
			out["codex:"+source] = proto.UsageNodeAccount{UsageAccount: a, SourceKey: source}
		}
	}
	files, _ := filepath.Glob(filepath.Join(w.Dir(), "usage", "claude*.json"))
	var statusKeys []string
	for _, p := range files {
		st, err := os.Stat(p)
		if err != nil || !st.Mode().IsRegular() || st.Size() > 1<<20 || now.Sub(st.ModTime()) > MaxAge {
			continue
		}
		data, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		if a, ok := usagequota.ParseClaudeStatusLimits(data, st.ModTime(), now); ok {
			key := "claude:" + filepath.Base(p)
			out[key] = proto.UsageNodeAccount{UsageAccount: a, SourceKey: key, Details: usagequota.ParseClaudeStatusAccount(data)}
			statusKeys = append(statusKeys, key)
		}
	}
	// Enrich a status-line-only Claude account from .claude.json only when both the drop and the computer's
	// Claude config directory are unambiguous (one unnamed drop and one Claude config directory).
	if len(statusKeys) == 1 {
		key := statusKeys[0]
		entry := out[key]
		if entry.Details == nil {
			dirs := claudeDirs
			if dirs == nil {
				dirs = w.sources.claudeDirs()
			}
			if len(dirs) == 1 {
				configPath := w.sources.claudeConfigPath(dirs[0])
				local := ReadClaudeLocalPlan(configPath)
				if entry.Plan == "" {
					usagequota.ApplyClaudeLocalPlan(&entry.UsageAccount, local.Plan(), local.FromDisplayName(), local.AccountKey())
				}
				if entry.AccountKey == "" {
					entry.AccountKey = local.AccountKey()
				}
				out[key] = entry
			}
		}
	}
	return out
}

func (w *Windows) codexHomeReadable(home string) bool {
	if w.sources.codexHomeReadable == nil {
		return true
	}
	return w.sources.codexHomeReadable(home)
}

func (w *Windows) codexUsageAccountIn(home string, now time.Time, scan CodexScan) (proto.UsageAccount, bool) {
	var listed []CodexRolloutFile
	if scan != nil {
		listed = scan.Rollouts(home)
	}
	for i, r := range listed {
		if i >= usageWindowsScan || now.Sub(r.modTime) > MaxAge {
			break
		}
		if account, ok := CodexRolloutUsageAccount(r.path, now); ok {
			return account, true
		}
	}
	return proto.UsageAccount{}, false
}

// collectLocalFiles runs the bounded POSIX source scan behind the same
// single-flight localFileScan lock.
func (w *Windows) collectLocalFiles(ctx context.Context, now time.Time) map[string]proto.UsageNodeAccount {
	if w.Dir() == "" || ctx.Err() != nil || !w.localFileScan.TryLock() {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, LocalFileScanBudget)
	defer cancel()
	found := make(chan map[string]proto.UsageNodeAccount, 1)
	go func() {
		samples := ReadLocalUsageFiles(ctx, w.Dir(), now)
		w.localFileScan.Unlock()
		found <- samples
	}()
	select {
	case samples := <-found:
		if ctx.Err() == nil {
			return samples
		}
	case <-ctx.Done():
	}
	return nil
}
