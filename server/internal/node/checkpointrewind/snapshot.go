package checkpointrewind

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Working-tree checkpoints for a turn (#12533). A turn's end is captured in a hidden commit under
// refs/persona/checkpoints/<session>/<turn>; the end of turn N is the base of turn N+1. The capture uses a private
// index seeded from the real one (so Git's stat cache avoids re-reading unchanged files) and a private object
// directory that is published only once the snapshot is complete. The user's index, HEAD, branches, stash and working
// tree are never changed.

// limits bounds one capture. A zero field takes its default.
type limits struct {
	timeout          time.Duration
	maxTracked       int
	disableAbove     int
	maxSnapshotBytes int64 // set, it also overrides the repository's and the node's own setting (ResolveMaxSnapshotBytes)
	maxChangedBytes  int64
	keep             int
	refTimeout       time.Duration // each git step once the snapshot is published: the ref write, the prune
}

func (l limits) orDefault() limits {
	if l.timeout <= 0 {
		l.timeout = 2 * time.Second
	}
	if l.maxTracked <= 0 {
		l.maxTracked = 15000
	}
	if l.disableAbove <= 0 {
		l.disableAbove = 50000
	}
	if l.maxSnapshotBytes <= 0 {
		l.maxSnapshotBytes = 250 << 20
	}
	if l.maxChangedBytes <= 0 {
		l.maxChangedBytes = 20 << 20
	}
	if l.keep <= 0 {
		l.keep = 20
	}
	if l.refTimeout <= 0 {
		l.refTimeout = 10 * time.Second
	}
	return l
}

// snapshot is one capture to take.
type snapshot struct {
	cwd     string
	session string
	turn    int64  // zero is the turn after the refs already present
	ref     string // the ref to write instead of the turn's, the pre-restore backup; only a turn's capture prunes
	locked  bool   // the caller already holds the repository's Lock (a restore writing its backup)
	limits  limits
}

type skipError struct{ reason string }

func (e *skipError) Error() string { return "checkpoint skipped: " + e.reason }

func sessionLabel(session string) string {
	if len(session) <= 12 {
		return session
	}
	return session[:12]
}

// take writes one snapshot commit and its ref. It returns a skipError for every expected refusal: outside Git, too large,
// too slow, or no index space.
func take(ctx context.Context, p Port, logf func(string, ...any), s snapshot) (ref, error) {
	session, turn, cfg := s.session, s.turn, s.limits.orDefault()
	ctx, cancel := context.WithTimeout(ctx, cfg.timeout)
	defer cancel()
	fail := func(reason string) (ref, error) {
		return ref{}, &skipError{reason: reason}
	}
	if strings.TrimSpace(session) == "" {
		return fail("empty session")
	}
	dir, err := p.GitDir(s.cwd)
	if err != nil {
		return fail(err.Error())
	}
	if _, err := os.Stat(dir); err != nil {
		return fail("folder is not there")
	}
	revOut, err := p.Git(ctx, dir, nil, "rev-parse", "--show-toplevel", "--absolute-git-dir", "--git-common-dir")
	if err != nil {
		if ctx.Err() != nil {
			return fail("timed out")
		}
		return fail("not a Git repository")
	}
	revLines := strings.Split(strings.TrimRight(revOut, "\r\n"), "\n")
	if len(revLines) < 3 {
		return fail("not a Git repository")
	}
	root := strings.TrimSpace(revLines[0])
	gitDir := strings.TrimSpace(revLines[1])
	commonDir := strings.TrimSpace(revLines[2])
	if root == "" {
		return fail("not a Git repository")
	}
	cleanupTemps(gitDir)
	if !filepath.IsAbs(commonDir) {
		commonDir = filepath.Join(dir, commonDir)
	}
	commonDir = filepath.Clean(commonDir)
	objectsDir := filepath.Join(commonDir, "objects")
	if st, err := os.Stat(objectsDir); err != nil || !st.IsDir() {
		return fail("Git object directory is not there")
	}

	head, _ := p.Git(ctx, root, nil, "rev-parse", "--verify", "-q", "HEAD")
	head = strings.TrimSpace(head)
	refs, err := Refs(ctx, p.Git, root, session)
	if err != nil {
		return fail(errReason(ctx, err))
	}
	if turn <= 0 {
		if len(refs) > 0 {
			turn = refs[len(refs)-1].Turn + 1
		} else {
			turn = 1
		}
	}

	maxSnapshotBytes, limitWarn := ResolveMaxSnapshotBytes(ctx, p.Git, root, s.limits.maxSnapshotBytes, cfg.maxSnapshotBytes)
	if limitWarn != "" {
		logf("checkpoint %s: %s", sessionLabel(session), limitWarn)
	}
	plan, skipReason, err := PlanCapture(ctx, p.Git, p.GitInput, root, gitDir, head,
		cfg.maxTracked, cfg.disableAbove, maxSnapshotBytes, cfg.maxChangedBytes)
	if err != nil {
		return fail(errReason(ctx, err))
	}
	if skipReason != "" {
		return fail(skipReason)
	}
	if err := ctx.Err(); err != nil {
		return fail("timed out")
	}

	indexPath, err := SeedIndex(gitDir)
	if err != nil {
		return fail(errReason(ctx, err))
	}
	defer func() {
		_ = os.Remove(indexPath)
		_ = os.Remove(indexPath + ".lock")
	}()
	tmpObjects, err := os.MkdirTemp(gitDir, TempPrefix("objects"))
	if err != nil {
		return fail(errReason(ctx, err))
	}
	defer os.RemoveAll(tmpObjects)
	if err := os.MkdirAll(filepath.Join(tmpObjects, "pack"), 0o700); err != nil {
		return fail(errReason(ctx, err))
	}
	captureEnv := []string{
		"GIT_INDEX_FILE=" + indexPath,
		"GIT_OBJECT_DIRECTORY=" + tmpObjects,
		"GIT_ALTERNATE_OBJECT_DIRECTORIES=" + objectsDir,
	}
	if err := StageCapture(ctx, p.Git, p.GitInput, root, captureEnv, head, plan); err != nil {
		return fail(errReason(ctx, err))
	}
	tree, err := p.Git(ctx, root, captureEnv, "write-tree")
	if err != nil {
		return fail(errReason(ctx, err))
	}
	tree = strings.TrimSpace(tree)
	args := []string{"commit-tree", tree}
	if head != "" {
		args = append(args, "-p", head)
	}
	commitEnv := append(append([]string{}, captureEnv...),
		"GIT_AUTHOR_NAME=Persona Checkpoints",
		"GIT_AUTHOR_EMAIL=persona@localhost",
		"GIT_COMMITTER_NAME=Persona Checkpoints",
		"GIT_COMMITTER_EMAIL=persona@localhost",
	)
	commit, err := p.GitInput(ctx, root, commitEnv, strings.NewReader(fmt.Sprintf("persona checkpoint: turn %d\n", turn)), args...)
	if err != nil {
		return fail(errReason(ctx, err))
	}
	commit = strings.TrimSpace(commit)
	if commit == "" {
		return fail("commit-tree wrote no commit")
	}
	publishDir := filepath.Join(tmpObjects, "publish")
	if err := os.MkdirAll(publishDir, 0o700); err != nil {
		return fail(errReason(ctx, err))
	}
	packPrefix := filepath.Join(publishDir, "pack")
	var revisions strings.Builder
	revisions.WriteString(commit + "\n")
	if head != "" {
		revisions.WriteString("^" + head + "\n")
	}
	packName, err := p.GitInput(ctx, root, captureEnv, strings.NewReader(revisions.String()), "pack-objects", "--revs", "--delta-base-offset", packPrefix)
	if err != nil {
		return fail(errReason(ctx, err))
	}
	packName = strings.TrimSpace(packName)
	if packName == "" {
		return fail("pack-objects wrote no pack")
	}
	tmpIdx := packPrefix + "-" + packName + ".idx"
	tmpPack := packPrefix + "-" + packName + ".pack"
	if _, err := os.Stat(tmpIdx); err != nil {
		return fail("pack index is not there")
	}
	if _, err := os.Stat(tmpPack); err != nil {
		return fail("pack is not there")
	}
	if !s.locked {
		repoUnlock := Lock(commonDir)
		defer repoUnlock()
	}
	gcLock, err := acquireGCLock(commonDir)
	if err != nil {
		return fail(err.Error())
	}
	defer gcLock()
	mainPackDir := filepath.Join(objectsDir, "pack")
	if err := os.MkdirAll(mainPackDir, 0o755); err != nil {
		return fail(errReason(ctx, err))
	}
	dstIdx := filepath.Join(mainPackDir, filepath.Base(tmpIdx))
	dstPack := filepath.Join(mainPackDir, filepath.Base(tmpPack))
	_, idxErr := os.Stat(dstIdx)
	_, packErr := os.Stat(dstPack)
	hadIdx, hadPack := idxErr == nil, packErr == nil
	if hadIdx != hadPack {
		return fail("published pack is incomplete")
	}
	published := !hadIdx
	if published {
		if err := os.Rename(tmpIdx, dstIdx); err != nil {
			return fail(errReason(ctx, err))
		}
		if err := os.Rename(tmpPack, dstPack); err != nil {
			_ = os.Remove(dstIdx)
			return fail(errReason(ctx, err))
		}
		defer func() {
			if published {
				_ = os.Remove(dstPack)
				_ = os.Remove(dstIdx)
			}
		}()
	}
	// Objects are in the repository before the ref exists; the pack goes again only if the ref needs none (#32447).
	if err := ctx.Err(); err != nil {
		return fail("timed out")
	}
	name := s.ref
	if name == "" {
		name = RefName(session, turn)
	}
	keep, err := CreateRef(ctx, p.Git, root, name, commit, cfg.refTimeout)
	published = published && !keep
	if err != nil {
		return fail(errReason(ctx, err))
	}
	if s.ref == "" {
		// The prune has its own deadline, not what the capture left of its own.
		pctx, pcancel := context.WithTimeout(context.WithoutCancel(ctx), cfg.refTimeout)
		defer pcancel()
		if err := Prune(pctx, p.Git, p.GitInput, root, session, cfg.keep); err != nil {
			logf("checkpoint %s: prune: %v", sessionLabel(session), err)
		}
	}
	DropBrokenOnce(ctx, p.Git, p.GitInput, root, commonDir, logf)
	return ref{Ref: name, Hash: commit, Turn: turn}, nil
}

func errReason(ctx context.Context, err error) string {
	if ctx.Err() != nil || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return "timed out"
	}
	return err.Error()
}

// cleanupTemps removes a crashed earlier node's private index/object/ignore files in this repository. Names
// carry the PID so this process's concurrent captures are left alone.
func cleanupTemps(gitDir string) {
	entries, err := os.ReadDir(gitDir)
	if err != nil {
		return
	}
	now := time.Now()
	for _, e := range entries {
		name := e.Name()
		kind := ""
		for _, k := range []string{"index", "objects", "ignore"} {
			if strings.HasPrefix(name, "persona-checkpoint-"+k+"-") {
				kind = k
				break
			}
		}
		if kind == "" {
			continue
		}
		rest := strings.TrimPrefix(name, "persona-checkpoint-"+kind+"-")
		pidText, _, ok := strings.Cut(rest, "-")
		if ok {
			if pid, err := strconv.Atoi(pidText); err == nil && pid == os.Getpid() {
				continue
			} else if err == nil && processAlive(pid) {
				continue
			}
		} else if info, err := e.Info(); err == nil && info.ModTime().After(now.Add(-time.Minute)) {
			continue // a name from before PIDs were added: give a live writer time to finish
		}
		_ = os.RemoveAll(filepath.Join(gitDir, name))
	}
}

// acquireGCLock keeps an automatic or explicit git gc from pruning the pack between its publication and the
// checkpoint ref. Git's own gc.pid check makes a concurrent gc refuse; the lock is removed as soon as the ref exists.
func acquireGCLock(gitDir string) (func(), error) {
	path := filepath.Join(gitDir, "gc.pid")
	host, _ := os.Hostname()
	content := fmt.Sprintf("%d %s\n", os.Getpid(), host)
	for attempt := 0; attempt < 2; attempt++ {
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err == nil {
			if _, writeErr := f.WriteString(content); writeErr != nil {
				_ = f.Close()
				_ = os.Remove(path)
				return nil, writeErr
			}
			if closeErr := f.Close(); closeErr != nil {
				_ = os.Remove(path)
				return nil, closeErr
			}
			return func() {
				if data, err := os.ReadFile(path); err == nil && string(data) == content {
					_ = os.Remove(path)
				}
			}, nil
		}
		if !errors.Is(err, os.ErrExist) {
			return nil, err
		}
		data, readErr := os.ReadFile(path)
		fields := strings.Fields(string(data))
		if readErr == nil && len(fields) > 0 {
			if pid, parseErr := strconv.Atoi(fields[0]); parseErr == nil && processAlive(pid) {
				return nil, fmt.Errorf("git gc is already running")
			}
			if len(fields) > 1 && fields[1] != host {
				if info, statErr := os.Stat(path); statErr == nil && info.ModTime().After(time.Now().Add(-12*time.Hour)) {
					return nil, fmt.Errorf("git gc is already running")
				}
			}
		}
		if info, statErr := os.Stat(path); statErr == nil && info.ModTime().After(time.Now().Add(-12*time.Hour)) && len(fields) == 0 {
			return nil, fmt.Errorf("git gc is already running")
		}
		_ = os.Remove(path)
	}
	return nil, fmt.Errorf("could not acquire the git gc lock")
}
