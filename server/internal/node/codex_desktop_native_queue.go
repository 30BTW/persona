package node

import (
	"bytes"
	"context"
	"encoding/json"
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

var codexDesktopQueueCLI = func(home string) string {
	// Windows sends through the follower pipe. Listing must use the same transport as sending.
	if home == "" || runtime.GOOS == "windows" {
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
	for _, cli := range bundledCodexCLIs() {
		if _, err := codexQueueHelp(ctx, cli, home); err == nil {
			return cli
		}
	}
	if !live && !codexDesktopQueueProfileLive(home, defaultHome, userHome) {
		return ""
	}
	// A PATH CLI cannot open the desktop app. Use it only with a live route for this home.
	if cli := agentExecutableOnDisk("codex"); cli != "" {
		if _, err := codexQueueHelp(ctx, cli, home); err == nil {
			return cli
		}
	}
	return ""
}

func codexDesktopQueueProfileLive(home, defaultHome, userHome string) bool {
	if codexDesktopBusAvailable(home) {
		return true
	}
	target := canonicalCodexHome(home, userHome)
	for _, p := range scanCodexProcesses() {
		if p.desktop && canonicalCodexHome(firstNonEmpty(p.home, defaultHome), userHome) == target && codexQueueDesktopProcess(p.pid, "") {
			return true
		}
	}
	return false
}

func codexQueueHelp(ctx context.Context, cli, home string) (string, error) {
	info, err := os.Stat(cli)
	if err != nil {
		return "", err
	}
	queueBuild.Lock()
	defer queueBuild.Unlock()
	key := cli + "\x00" + home
	if last := queueBuild.byHome[key]; last.info != nil && os.SameFile(last.info, info) && last.info.ModTime() == info.ModTime() && last.info.Size() == info.Size() {
		if last.err == nil || time.Now().Before(last.retryAt) {
			return last.help, last.err
		}
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if queueBuild.byHome == nil {
		queueBuild.byHome = map[string]codexQueueProbe{}
	}
	probeCtx, cancel := context.WithTimeout(ctx, codexQueueProbeTimeout)
	defer cancel()
	cmd, err := codexQueueCommand(probeCtx, cli, home, "queue", "--help")
	var out []byte
	if err == nil {
		out, err = cmd.CombinedOutput()
	}
	help := string(out)
	if err != nil {
		err = fmt.Errorf("codex queue --help failed: %w: %s", err, strings.TrimSpace(help))
	} else if !codexQueueHasFlag(help, "--resume") && !(codexQueueHasFlag(help, "--thread") && codexQueueHasFlag(help, "--message")) {
		err = errors.New("this Codex CLI does not support queue delivery; update Codex or reopen the desktop app")
	}
	if ctx.Err() == nil { // A canceled send does not establish a CLI capability.
		queueBuild.byHome[key] = codexQueueProbe{info: info, help: help, err: err, retryAt: time.Now().Add(codexQueueFailedProbeTTL)}
	}
	return help, err
}

func codexQueueHasFlag(help, flag string) bool {
	for _, field := range strings.Fields(help) {
		field = strings.Trim(field, "[],")
		if field == flag || strings.HasPrefix(field, flag+"=") {
			return true
		}
	}
	return false
}

func codexQueueCommand(ctx context.Context, cli, home string, args ...string) (*exec.Cmd, error) {
	base := withoutEnv(desktopSeedEnv(os.Environ()), []string{"CODEX_HOME"})
	program, env, err := codexStartProgram(cli, true, append(base, "CODEX_HOME="+home))
	if err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, program, args...)
	cmd.Dir, cmd.Env = os.TempDir(), env
	if bin := codexAppNodeBin(cli); bin != "" {
		path := withDirsAfter(envValue(env, "PATH"), []string{bin})
		cmd.Env = append(withoutEnv(env, []string{"PATH"}), "PATH="+path)
	}
	killGroupOnCancel(cmd)
	prepareDesktopChild(cmd)
	return cmd, nil
}

func codexQueueApp(cli string) string {
	for dir := filepath.Dir(cli); dir != filepath.Dir(dir); dir = filepath.Dir(dir) {
		if name := filepath.Base(dir); name == "Codex.app" || name == "ChatGPT.app" {
			return dir
		}
	}
	return ""
}

// A bundled app-server launched by Persona is not a desktop owner. Verify the GUI process or its ancestry.
func codexQueueDesktopProcess(pid int, app string) bool {
	for pid > 1 && pid != os.Getpid() {
		path, err := processExecPath(pid)
		if err != nil {
			return false
		}
		if runtime.GOOS == "darwin" {
			bundle := codexQueueApp(path)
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

var codexQueueDesktopWriter = func(ctx context.Context, app string, src codexSource) bool {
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

func codexQueueThreadCLI(ctx context.Context, cli string, src codexSource) string {
	for _, candidate := range bundledCodexCLIs() {
		if app := codexQueueApp(candidate); app != "" && app != codexQueueApp(cli) && codexQueueDesktopWriter(ctx, app, src) {
			if _, err := codexQueueHelp(ctx, candidate, src.home); err == nil {
				return candidate
			}
		}
	}
	return cli
}

func codexQueueCanOpen(cli, home string) bool {
	return codexQueueCanOpenIn(cli, home, nil)
}

func codexQueueCanOpenIn(cli, home string, pass *codexListPass) bool {
	userHome, err := os.UserHomeDir()
	return runtime.GOOS == "darwin" && codexQueueApp(cli) != "" && err == nil &&
		canonicalCodexHomeIn(home, userHome, pass) == canonicalCodexHomeIn(filepath.Join(userHome, ".codex"), userHome, pass)
}

func (p *codexListPass) desktopQueueAvailable(src codexSource) bool {
	cli := p.desktopQueueCLI(src.home)
	return cli != "" && (codexQueueCanOpenIn(cli, src.home, p) || codexQueueDesktopWriter(context.Background(), "", src))
}

// Target the same bundle as the sender CLI even when a second app handles codex:// links.
var openCodexQueueThread = func(ctx context.Context, cli string, src codexSource) error {
	// A loaded thread already has an owner to drain the queue. Only open a window
	// when necessary, so a phone send to another loaded chat leaves the Mac's focus alone.
	if codexQueueLegacyOwner(ctx, "", src) {
		return nil
	}
	if !codexQueueCanOpen(cli, src.home) {
		return errors.New("no desktop owner for this Codex thread")
	}
	return exec.CommandContext(ctx, "/usr/bin/open", "-a", codexQueueApp(cli), "codex://threads/"+src.thread).Run()
}

func (n *Node) enqueueCodexDesktop(ctx context.Context, cli string, src codexSource, input []map[string]any) (deliveryErr error) {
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
	id, _ := ctx.Value(sendTraceKey{}).(string)
	if id == "" {
		id = newUUID()
		ctx = context.WithValue(ctx, sendTraceKey{}, id)
	}
	cli = codexQueueThreadCLI(ctx, cli, src)
	s, err := startCodexStdio(ctx, cli, src.home, os.TempDir())
	if err != nil {
		return n.fallbackCodexDesktopQueue(ctx, cli, src, input, err, false)
	}
	defer s.close()

	// list verifies queue support before opening a window. A retry during a restart may
	// refer to a submission that Codex already persisted but has not yet consumed.
	pending, err := codexSubmissionPending(ctx, s, src.thread, id)
	if err != nil {
		// Listing is read-only: no message was submitted even if its response was lost.
		s.close()
		return n.fallbackCodexDesktopQueue(ctx, cli, src, input, err, false)
	}
	if err := openCodexQueueThread(ctx, cli, src); err != nil && !pending {
		return refusal("codex_read_only", fmt.Sprintf("Could not open the conversation in the Codex app: %v", err), nil)
	}
	if pending {
		markSendQueued(ctx)
		return nil
	}
	params := map[string]any{"threadId": src.thread, "clientUserMessageId": id, "input": input}
	var ack struct {
		QueuedSubmission struct {
			ID                  string `json:"id"`
			ClientUserMessageID string `json:"clientUserMessageId"`
		} `json:"queuedSubmission"`
	}
	if err := s.call(ctx, "thread/queue/add", params, &ack); err != nil {
		var rejected *codexAppServerError
		if errors.As(err, &rejected) {
			if rejected.Code == -32601 { // Method missing is a confirmed non-delivery, safe to fall back.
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
	markSendQueued(ctx)
	n.notifyCodex()
	return nil
}

func (n *Node) fallbackCodexDesktopQueue(ctx context.Context, cli string, src codexSource, input []map[string]any, nativeErr error, opened bool) error {
	if !opened {
		if err := openCodexQueueThread(ctx, cli, src); err != nil {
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

func (n *Node) enqueueCodexDesktopCLI(ctx context.Context, cli string, src codexSource, input []map[string]any) error {
	help, err := codexQueueHelp(ctx, cli, src.home)
	if err != nil {
		return refusal("codex_read_only", err.Error(), nil)
	}
	id, _ := ctx.Value(sendTraceKey{}).(string)
	if id != "" && !codexQueueHasFlag(help, "--client-user-message-id") {
		return refusal("codex_read_only", "This Codex queue CLI cannot preserve the message ID", nil)
	}
	args := []string{"queue"}
	if codexQueueHasFlag(help, "--thread") {
		args = append(args, "--thread", src.thread)
	} else {
		if !codexQueueLegacyOwner(ctx, cli, src) {
			return refusal("codex_read_only", "Legacy Codex queue requires a verified desktop thread owner", nil)
		}
		args = append(args, "--resume", src.thread)
	}
	var texts []string
	for _, item := range input {
		switch item["type"] {
		case "text":
			text, ok := item["text"].(string)
			if !ok {
				return refusal("codex_read_only", "Invalid Codex queue text input", nil)
			}
			texts = append(texts, text)
		case "localImage":
			path, ok := item["path"].(string)
			if !ok || !codexQueueHasFlag(help, "--image") {
				return refusal("codex_read_only", "This Codex queue CLI cannot deliver these attachments; update Codex", nil)
			}
			args = append(args, "--image", path)
		default:
			return refusal("codex_read_only", "This Codex queue CLI cannot deliver this input type", nil)
		}
	}
	if id != "" {
		args = append(args, "--client-user-message-id", id)
	}
	text := strings.Join(texts, "\n\n")
	if codexQueueHasFlag(help, "--message") {
		args = append(args, "--message="+text)
	} else {
		args = append(args, "--", text)
	}
	cmd, err := codexQueueCommand(ctx, cli, src.home, args...)
	if err != nil {
		return refusal("codex_read_only", err.Error(), nil)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Start(); err != nil {
		return refusal("codex_read_only", fmt.Sprintf("Could not start codex queue: %v", err), nil)
	}
	err = cmd.Wait()
	diagnostic := strings.TrimSpace(stderr.String() + "\n" + stdout.String())
	lower := strings.ToLower(diagnostic)
	parserFailure := strings.HasPrefix(lower, "usage:") || strings.HasPrefix(lower, "error: unexpected argument") || strings.HasPrefix(lower, "error: unrecognized subcommand")
	if parserFailure || strings.HasPrefix(lower, "error:") {
		var rejected *exec.ExitError
		if parserFailure && errors.As(err, &rejected) && rejected.ExitCode() == 2 {
			return refusal("codex_read_only", "Codex queue rejected the command: "+diagnostic, nil)
		}
		return uncertain(fmt.Errorf("Codex queue returned an error or help without a delivery receipt: %s", diagnostic))
	}
	if err != nil {
		// Any failure after startup can follow persistence. Exit code alone is not a receipt.
		return uncertain(fmt.Errorf("codex queue delivery failed: %w: %s", err, diagnostic))
	}
	if !codexQueueReceipt(strings.TrimSpace(stdout.String()), src.thread, id) {
		return uncertain(fmt.Errorf("Codex queue returned no matching message receipt: %s", diagnostic))
	}
	markSendQueued(ctx)
	n.notifyCodex()
	return nil
}

func codexQueueLegacyOwner(ctx context.Context, cli string, src codexSource) bool {
	if codexQueueDesktopWriter(ctx, codexQueueApp(cli), src) {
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

func codexQueueReceipt(output, thread, clientID string) bool {
	type receipt struct {
		ID       string `json:"id"`
		Thread   string `json:"threadId"`
		ClientID string `json:"clientUserMessageId"`
	}
	var ack struct {
		QueuedSubmission receipt `json:"queuedSubmission"`
		Result           struct {
			QueuedSubmission receipt `json:"queuedSubmission"`
		} `json:"result"`
	}
	if json.Unmarshal([]byte(output), &ack) == nil {
		r := ack.QueuedSubmission
		if r.ID == "" {
			r = ack.Result.QueuedSubmission
		}
		return r.ID != "" && (r.Thread == "" || r.Thread == thread) && (clientID == "" || r.ClientID == clientID)
	}
	if clientID != "" {
		return false
	}
	switch strings.ToLower(output) {
	case "queued", "message queued", "message queued.":
		return true
	}
	return strings.EqualFold(output, "Queued message for thread "+thread)
}

func codexSubmissionPending(ctx context.Context, s *codexStdio, thread, id string) (bool, error) {
	params := map[string]any{"threadId": thread}
	for {
		var page struct {
			Data []struct {
				ClientID string `json:"clientUserMessageId"`
			} `json:"data"`
			Next string `json:"nextCursor"`
		}
		if err := s.call(ctx, "thread/queue/list", params, &page); err != nil {
			return false, err
		}
		for _, message := range page.Data {
			if message.ClientID == id {
				return true, nil
			}
		}
		if page.Next == "" {
			return false, nil
		}
		params["cursor"] = page.Next
	}
}
