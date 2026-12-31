package codexdesktop

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexstart"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
)

func missingCodexDesktopBus(err error) bool {
	return errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ECONNREFUSED)
}

const codexQueueProbeTimeout = 3 * time.Second
const codexQueueFailedProbeTTL = 15 * time.Second

// A successful probe lasts for the installed build. Failed probes are retried after a short interval.
var queueBuild struct {
	sync.Mutex
	byHome map[string]codexQueueProbe
}

type codexQueueProbe struct {
	info    os.FileInfo
	help    string
	err     error
	retryAt time.Time
}

func unixCodexDesktopQueueCLI(home string) string {
	if home == "" {
		return ""
	}
	userHome, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	defaultHome := canonicalCodexHome(filepath.Join(userHome, ".codex"), userHome)
	// A bundle can open the default profile. A different profile needs a live desktop route of its own.
	live := false
	if canonicalCodexHome(home, userHome) != defaultHome {
		live = codexDesktopQueueProfileLive(home, defaultHome, userHome)
		if !live {
			return ""
		}
	}
	ctx := context.Background()
	for _, cli := range BundledCodexCLIs() {
		if _, err := codexQueueHelp(ctx, cli, home); err == nil {
			return cli
		}
	}
	if !live && !codexDesktopQueueProfileLive(home, defaultHome, userHome) {
		return ""
	}
	// A PATH CLI cannot open the desktop app. Use it only with a live route for this home.
	if cli := AgentExecutableOnDisk("codex"); cli != "" {
		if _, err := codexQueueHelp(ctx, cli, home); err == nil {
			return cli
		}
	}
	return ""
}

func codexDesktopQueueProfileLive(home, defaultHome, userHome string) bool {
	if CodexDesktopBusAvailable(home) {
		return true
	}
	target := canonicalCodexHome(home, userHome)
	for _, p := range ScanCodexProcesses() {
		if p.desktop && canonicalCodexHome(firstNonEmpty(p.home, defaultHome), userHome) == target && codexQueueDesktopProcess(p.pid, "") {
			return true
		}
	}
	return false
}

// sameQueueProbe reports whether a cached probe describes the exact same CLI file identity.
func sameQueueProbe(a, b os.FileInfo) bool {
	if a == nil || b == nil {
		return false
	}
	return os.SameFile(a, b) && a.ModTime() == b.ModTime() && a.Size() == b.Size()
}

func codexQueueHelp(ctx context.Context, cli, home string) (help string, err error) {
	info, err := os.Stat(cli)
	if err != nil {
		return "", err
	}
	key := cli + "\x00" + home

	// The cache lock only guards the map and file identity. It is released before running the child
	// process so a slow probe for one home cannot block other homes' cold probes or cached hits.
	queueBuild.Lock()
	last, found := queueBuild.byHome[key]
	queueBuild.Unlock()
	if found && sameQueueProbe(last.info, info) && (last.err == nil || time.Now().Before(last.retryAt)) {
		return last.help, last.err
	}

	if err = ctx.Err(); err != nil {
		return "", err
	}
	probeCtx, cancel := context.WithTimeout(ctx, codexQueueProbeTimeout)
	defer cancel()
	cmd, err := codexQueueCommand(probeCtx, cli, home, "queue", "--help")
	var out []byte
	if err == nil {
		out, err = cmd.CombinedOutput()
	}
	help = string(out)
	if err != nil {
		err = fmt.Errorf("codex queue --help failed: %w: %s", err, strings.TrimSpace(help))
	} else if !HasFlag(help, "--resume") && !(HasFlag(help, "--thread") && HasFlag(help, "--message")) {
		err = errors.New("this Codex CLI does not support queue delivery; update Codex or reopen the desktop app")
	}
	if ctx.Err() != nil { // A canceled send does not establish a CLI capability.
		return help, err
	}

	// Re-stat outside the lock: if the binary changed while the probe ran, do not adopt the old identity.
	fresh, statErr := os.Stat(cli)
	if statErr != nil || !sameQueueProbe(info, fresh) {
		return help, err
	}

	now := time.Now()
	queueBuild.Lock()
	defer queueBuild.Unlock()
	// A probe that committed while this one ran is the later word: reuse it for the same version, and leave another's.
	if current, ok := queueBuild.byHome[key]; ok && current.info != last.info {
		if sameQueueProbe(current.info, info) {
			return current.help, current.err
		}
		return help, err
	}
	if queueBuild.byHome == nil {
		queueBuild.byHome = map[string]codexQueueProbe{}
	}
	queueBuild.byHome[key] = codexQueueProbe{info: info, help: help, err: err, retryAt: now.Add(codexQueueFailedProbeTTL)}
	return help, err
}

func codexQueueCommand(ctx context.Context, cli, home string, args ...string) (*exec.Cmd, error) {
	base := withoutEnv(DesktopSeedEnv(os.Environ()), []string{"CODEX_HOME"})
	program, env, err := codexstart.StartProgram(cli, true, append(base, "CODEX_HOME="+home))
	if err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, program, args...)
	cmd.Dir, cmd.Env = os.TempDir(), env
	if bin := codexAppNodeBin(cli); bin != "" {
		path := withDirsAfter(envValue(env, "PATH"), []string{bin})
		cmd.Env = append(withoutEnv(env, []string{"PATH"}), "PATH="+path)
	}
	KillGroupOnCancel(cmd)
	PrepareDesktopChild(cmd)
	return cmd, nil
}

// A bundled app-server launched by Persona is not a desktop owner. Verify the GUI process or its ancestry.
func codexQueueDesktopProcess(pid int, app string) bool {
	for pid > 1 && pid != os.Getpid() {
		path, err := ProcessExecPath(pid)
		if err != nil {
			return false
		}
		if runtime.GOOS == "darwin" {
			bundle := AppBundle(path)
			if (app == "" || app == bundle) && (filepath.Base(bundle) == "Codex.app" || filepath.Base(bundle) == "ChatGPT.app") &&
				(path == filepath.Join(bundle, "Contents/MacOS/ChatGPT") || path == filepath.Join(bundle, "Contents/MacOS/Codex")) {
				return true
			}
		} else if codexDesktopAppGUI(path) {
			return true
		}
		parent, err := parentPID(pid)
		if err != nil || parent == pid {
			return false
		}
		pid = parent
	}
	return false
}

var CodexQueueDesktopWriter = func(ctx context.Context, app string, src Source) bool {
	if !rolloutUUID(src.thread) || !codexWriterLockHeldOS(src) {
		return false
	}
	lock := filepath.Join(src.home, "thread-writer-locks", src.thread+".lock")
	lsof := "lsof"
	if runtime.GOOS == "darwin" {
		lsof = "/usr/sbin/lsof"
	}
	probe, stop := context.WithTimeout(ctx, 2*time.Second)
	defer stop()
	out, _ := exec.CommandContext(probe, lsof, "-nP", "-t", "--", lock).Output()
	for _, field := range strings.Fields(string(out)) {
		pid, _ := strconv.Atoi(field)
		if codexQueueDesktopProcess(pid, app) {
			return true
		}
	}
	return false
}

func codexQueueThreadCLI(ctx context.Context, cli string, src Source) string {
	for _, candidate := range BundledCodexCLIs() {
		if app := AppBundle(candidate); app != "" && app != AppBundle(cli) && CodexQueueDesktopWriter(ctx, app, src) {
			if _, err := codexQueueHelp(ctx, candidate, src.home); err == nil {
				return candidate
			}
		}
	}
	return cli
}

// A codex:// link carries only a thread ID, so it cannot select a different profile.
func codexQueueDefaultHome(home, user string) bool {
	target := canonicalCodexHome(home, user)
	return target != "" && strings.EqualFold(target, canonicalCodexHome(filepath.Join(user, ".codex"), user))
}

// QueueCanOpen is whether cli's App can be asked to open a chat of home, which only the default profile can: a codex://
// link names no home. canonical is how homes are compared.
func QueueCanOpen(cli, home string, canonical func(home, user string) string) bool {
	userHome, err := os.UserHomeDir()
	if runtime.GOOS == "windows" {
		return err == nil && cli != "" && codexQueueDefaultHome(home, userHome)
	}
	return runtime.GOOS == "darwin" && AppBundle(cli) != "" && err == nil &&
		canonical(home, userHome) == canonical(filepath.Join(userHome, ".codex"), userHome)
}

// Target the same bundle as the sender CLI even when a second app handles codex:// links.
var OpenCodexQueueThread = func(ctx context.Context, cli string, src Source) error {
	if runtime.GOOS == "windows" {
		if !rolloutUUID(src.thread) || !QueueCanOpen(cli, src.home, canonicalCodexHome) || !strings.EqualFold(cli, CodexDesktopQueueCLI(src.home)) {
			return errors.New("invalid Windows desktop queue target")
		}
		return OpenCodexThread(src.thread)
	}
	// A loaded thread already has an owner to drain the queue. Only open a window
	// when necessary, so a phone send to another loaded chat leaves the Mac's focus alone.
	if codexQueueLegacyOwner(ctx, "", src) {
		return nil
	}
	if !QueueCanOpen(cli, src.home, canonicalCodexHome) {
		return errors.New("no desktop owner for this Codex thread")
	}
	return exec.CommandContext(ctx, "/usr/bin/open", "-a", AppBundle(cli), "codex://threads/"+src.thread).Run()
}

type codexQueueAddParams struct {
	ThreadID            string      `json:"threadId"`
	ClientUserMessageID string      `json:"clientUserMessageId"`
	Input               []TurnInput `json:"input"`
}

// EnqueueCodexDesktop leaves input in the App's own queue for src, through the App's bundled CLI.
func (n *Driver) EnqueueCodexDesktop(ctx context.Context, cli string, src Source, input []TurnInput) (deliveryErr error) {
	defer func() {
		if deliveryErr != nil {
			n.logf("codex app %s: native queue delivery failed: %v", src.thread, deliveryErr)
			deliveryErr = codexDesktopDeliveryError(ctx, deliveryErr)
		}
	}()
	ctx, cancel := context.WithTimeout(ctx, codexDesktopTimeout)
	defer cancel()
	if src.home == "" || !filepath.IsAbs(src.home) {
		return refusal("codex_read_only", "The Codex thread's home is unavailable; reopen the thread before sending", nil)
	}
	if !rolloutUUID(src.thread) {
		return refusal("codex_read_only", "Invalid Codex desktop thread ID", nil)
	}
	if n.chats.QueuePaused(ctx, src) {
		return errCodexDesktopQueuePaused
	}
	id := sessionexec.SendTrace(ctx)
	if id == "" {
		id = newUUID()
		ctx = sessionexec.WithSendTrace(ctx, id)
	}
	cli = codexQueueThreadCLI(ctx, cli, src)
	s, err := StartCodexStdio(ctx, cli, src.home, os.TempDir())
	if err != nil {
		return n.fallbackCodexDesktopQueue(ctx, cli, src, input, err, false)
	}
	defer s.close()

	// list verifies queue support before opening a window. A retry during a restart may
	// refer to a submission that Codex already persisted but has not yet consumed.
	pending, err := SubmissionPending(ctx, s.call, src.thread, id)
	if err != nil {
		s.close()
		if errors.Is(err, ErrQueuePaginationIncomplete) {
			// Incomplete pagination cannot rule out an existing submission; never fall back to blind CLI enqueue.
			return uncertain(err)
		}
		// Listing is read-only: no message was submitted even if its response was lost.
		return n.fallbackCodexDesktopQueue(ctx, cli, src, input, err, false)
	}
	if err := OpenCodexQueueThread(ctx, cli, src); err != nil && !pending {
		return refusal("codex_read_only", fmt.Sprintf("Could not open the conversation in the Codex app: %v", err), nil)
	}
	if pending {
		sessionexec.MarkQueued(ctx, false)
		n.chats.Queued(src, id)
		return nil
	}
	params := codexQueueAddParams{ThreadID: src.thread, ClientUserMessageID: id, Input: input}
	var ack struct {
		QueuedSubmission struct {
			ID                  string `json:"id"`
			ClientUserMessageID string `json:"clientUserMessageId"`
		} `json:"queuedSubmission"`
	}
	if err := s.call(ctx, "thread/queue/add", params, &ack); err != nil {
		var rejected *codexError
		if errors.As(err, &rejected) {
			if rejected.code == -32601 { // Method missing is a confirmed non-delivery, safe to fall back.
				s.close()
				return n.fallbackCodexDesktopQueue(ctx, cli, src, input, err, true)
			}
			return refusal("codex_read_only", err.Error(), nil)
		}
		return uncertain(err)
	}
	if ack.QueuedSubmission.ID == "" || ack.QueuedSubmission.ClientUserMessageID != id {
		return uncertain(errors.New("Codex returned no matching message receipt"))
	}
	sessionexec.MarkQueued(ctx, false)
	n.chats.Queued(src, id)
	n.chats.Changed()
	return nil
}

func (n *Driver) fallbackCodexDesktopQueue(ctx context.Context, cli string, src Source, input []TurnInput, nativeErr error, opened bool) error {
	if !opened {
		if err := OpenCodexQueueThread(ctx, cli, src); err != nil {
			return refusal("codex_read_only", err.Error(), nil)
		}
	}
	err := n.enqueueCodexDesktopCLI(ctx, cli, src, input)
	if err == nil {
		return nil
	}
	message := fmt.Sprintf("Native Codex queue failed: %v; CLI queue fallback failed: %v", nativeErr, err)
	if maybeDelivered(err) {
		return uncertain(errors.New(message))
	}
	return refusal("codex_read_only", message, nil)
}

func (n *Driver) enqueueCodexDesktopCLI(ctx context.Context, cli string, src Source, input []TurnInput) error {
	help, err := codexQueueHelp(ctx, cli, src.home)
	if err != nil {
		return refusal("codex_read_only", err.Error(), nil)
	}
	id := sessionexec.SendTrace(ctx)
	var texts, images []string
	for _, item := range input {
		switch v := item.(type) {
		case turnTextInput:
			texts = append(texts, v.Text)
		case turnImageInput:
			images = append(images, v.Path)
		default:
			return refusal("codex_read_only", "This Codex queue CLI cannot deliver this input type", nil)
		}
	}
	args, err := Args(help, src.thread, id, texts, images, func() bool { return codexQueueLegacyOwner(ctx, cli, src) })
	if err != nil {
		return refusal("codex_read_only", err.Error(), nil)
	}
	cmd, err := codexQueueCommand(ctx, cli, src.home, args...)
	if err != nil {
		return refusal("codex_read_only", err.Error(), nil)
	}
	if rejected, err := Run(cmd, src.thread, id); err != nil {
		if rejected {
			return refusal("codex_read_only", err.Error(), nil)
		}
		return uncertain(err)
	}
	sessionexec.MarkQueued(ctx, false)
	n.chats.Queued(src, id)
	n.chats.Changed()
	return nil
}

func codexQueueLegacyOwner(ctx context.Context, cli string, src Source) bool {
	if CodexQueueDesktopWriter(ctx, AppBundle(cli), src) {
		return true
	}
	probe, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	c, err := dialCodexDesktop(probe, src.home)
	if err != nil {
		return false
	}
	defer c.close()
	_, err = c.owner(src.thread)
	return err == nil
}
