package manager

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"html"
	"io"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/clitext"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/link"
	"github.com/nwverse/persona/server/internal/managerconf"
)

const (
	builtinNodeUnit      = "personad-node.service"
	builtinNodeLabel     = "com.persona.node"
	personaLinkNodeLabel = "com.persona.link.node"
	builtinNodeDropin    = "90-persona-compat.conf"
	maxNodeSocketPath    = 103
)

var (
	nodeProbeWait  = time.Second
	nodeStopWait   = 10 * time.Second
	nodeCheckEvery = 200 * time.Millisecond
)

var errNodeServiceConflict = errors.New("another Persona service has this name")

type nodeTarget struct {
	builtin bool
	id      string
	home    string
	service string
	file    string
}

func (n nodeTarget) program() string {
	if n.builtin {
		return filepath.Join(n.home, "bin", "personad")
	}
	return filepath.Join(n.home, "bin", "node", "personad")
}

func (n nodeTarget) socket() string { return filepath.Join(n.home, "node-attach.sock") }
func (n nodeTarget) log() string    { return filepath.Join(n.home, "node-attach.log") }
func (n nodeTarget) dropin() string { return filepath.Join(n.file+".d", builtinNodeDropin) }

func (n nodeTarget) flags() string {
	if n.builtin {
		return "--builtin"
	}
	return "--dir " + shellQuote(n.home)
}

func (e *env) nodeServiceFile(service string) string {
	switch e.goos {
	case "linux":
		base := e.compatConfigHome()
		if base == "" {
			base = filepath.Join(e.home, ".config")
		}
		return filepath.Join(base, "systemd", "user", service)
	case "darwin":
		return filepath.Join(e.home, "Library", "LaunchAgents", service+".plist")
	}
	return ""
}

func (e *env) builtinNode() nodeTarget {
	services := []string{builtinNodeUnit, "persona-node.service", compat.HubService + "-node.service"}
	if e.goos == "darwin" {
		services = []string{builtinNodeLabel, compat.NodeLabel}
	}
	n := nodeTarget{builtin: true, id: assistantwire.AssistantID, home: dataDir(), service: services[0]}
	for _, service := range services {
		if fileExists(e.nodeServiceFile(service)) {
			n.service = service
			break
		}
	}
	n.file = e.nodeServiceFile(n.service)
	return n
}

func (e *env) managerNode(dir, id string) nodeTarget {
	n := nodeTarget{id: id, home: dir, service: "persona-manager-node-" + id + ".service"}
	if e.goos == "darwin" {
		n.service = "com.persona.manager-node." + id
	}
	n.file = e.nodeServiceFile(n.service)
	return n
}

func cmdNode(ctx context.Context, e *env, args []string) error {
	if len(args) == 0 {
		return errUsage
	}
	action := args[0]
	switch action {
	case "-h", "--help", "help":
		fmt.Fprint(e.stdout, clitext.Named(Usage(e.l())))
		return nil
	case "install", "uninstall", "status":
	default:
		return errUsage
	}
	n, err := e.parseNodeTarget(action, args[1:])
	if err != nil {
		return err
	}
	switch action {
	case "install":
		return e.installNode(ctx, n)
	case "uninstall":
		return e.uninstallNode(ctx, n)
	}
	fmt.Fprint(e.stdout, i18n.T(e.l(), "manager-cli.node_status", i18n.Args{"id": n.id, "directory": n.home, "state": e.nodeState(ctx, n)}))
	return nil
}

func (e *env) parseNodeTarget(action string, args []string) (nodeTarget, error) {
	flags := flag.NewFlagSet("manager node "+action, flag.ContinueOnError)
	flags.SetOutput(e.stdout)
	builtin := flags.Bool("builtin", false, i18n.T(e.l(), "manager-cli.flag_node_builtin"))
	dir := flags.String("dir", "", i18n.T(e.l(), "manager-cli.flag_dir"))
	pos, err := parseInterleaved(flags, args)
	if err != nil {
		return nodeTarget{}, err
	}
	if len(pos) != 0 || *builtin && *dir != "" {
		return nodeTarget{}, errUsage
	}
	if *builtin {
		return e.builtinNode(), nil
	}
	if *dir == "" && len(localManagers()) == 0 {
		return nodeTarget{}, errors.New(i18n.T(e.l(), "manager-cli.node_no_manager", i18n.Args{"directory": managersRoot(), "action": action}))
	}
	d, c, err := e.managerAt(*dir)
	if err != nil {
		return nodeTarget{}, err
	}
	return e.managerNode(d, c.ID), nil
}

func (e *env) installNode(ctx context.Context, n nodeTarget) error {
	if n.file == "" {
		return errors.New(i18n.T(e.l(), "manager-cli.node_unsupported", i18n.Args{"os": e.goos}))
	}
	if registered, running := e.personaLinkAppNode(ctx, n); registered {
		fmt.Fprint(e.stdout, i18n.T(e.l(), "manager-cli.node_persona_link_app", i18n.Args{"state": e.runningOrStopped(personaLinkNodeLabel, n.log(), running)}))
		return nil
	}
	if n.builtin {
		release, err := e.lockNodeSwitch(n)
		if err != nil {
			return err
		}
		defer release()
		n = e.builtinNode()
	}
	installed, err := e.nodeInstalled(n)
	if err != nil {
		return err
	}
	if installed {
		fmt.Fprint(e.stdout, i18n.T(e.l(), "manager-cli.node_already_installed", i18n.Args{"path": n.file, "state": e.nodeState(ctx, n)}))
		return nil
	}
	if size := len(n.socket()); size > maxNodeSocketPath {
		return errors.New(i18n.T(e.l(), "manager-cli.node_socket_too_long", i18n.Args{"path": n.socket(), "size": size, "limit": maxNodeSocketPath}))
	}
	if !n.builtin {
		if err := admitManagerChanges(n.home, e.l()); err != nil {
			return err
		}
	}
	if e.goos == "linux" {
		if why := e.noSystemd(ctx); why != "" {
			return errors.New(i18n.T(e.l(), "manager-cli.node_install_unavailable", i18n.Args{"reason": why,
				"directory": shellQuote(n.home), "binary": shellQuote(e.nodeProgramByHand(n))}))
		}
	}
	program := n.program()
	if !n.builtin {
		if program, err = e.exe(); err != nil {
			return err
		}
	}
	if !fileExists(program) {
		return errors.New(i18n.T(e.l(), "manager-cli.node_program_missing", i18n.Args{"path": program}))
	}
	finishProgram := func(bool) error { return nil }
	if n.builtin {
		err = e.removeNodeLeftovers(n)
	} else {
		finishProgram, err = placeNodeProgram(program, n.program())
	}
	if err != nil {
		return err
	}
	_, socketErr := os.Lstat(n.socket())
	if err := e.startNode(ctx, n); err != nil {
		undo := e.undoStartNode(context.WithoutCancel(ctx), n, errors.Is(socketErr, fs.ErrNotExist))
		return errors.Join(err, undo, finishProgram(false))
	}
	if err := finishProgram(true); err != nil {
		return err
	}
	fmt.Fprint(e.stdout, i18n.T(e.l(), "manager-cli.node_installed", i18n.Args{"service": n.service, "log": n.log()}))
	if e.goos == "linux" && e.user != "" && !fileExists("/var/lib/systemd/linger/"+e.user) {
		fmt.Fprint(e.stdout, i18n.T(e.l(), "manager-cli.linger_disabled", i18n.Args{"user": e.user}))
	}
	if file, missing := n.lacksLocalMachine(); missing {
		fmt.Fprint(e.stdout, i18n.T(e.l(), "manager-cli.node_no_local_machine", i18n.Args{"path": file}))
	}
	return nil
}

func (e *env) nodeProgramByHand(n nodeTarget) string {
	if n.builtin && fileExists(n.program()) {
		return n.program()
	}
	if program, err := e.exe(); err == nil {
		return program
	}
	return e.self()
}

func placeNodeProgram(from, to string) (finish func(keep bool) error, err error) {
	source, err := os.Open(from)
	if err != nil {
		return nil, err
	}
	defer source.Close()
	info, err := source.Stat()
	if err != nil {
		return nil, err
	}
	if current, err := os.Stat(to); err == nil && os.SameFile(info, current) {
		return func(bool) error { return nil }, nil
	}
	dir := filepath.Dir(to)
	var newDirs []string
	for d := dir; ; d = filepath.Dir(d) {
		if _, err := os.Lstat(d); !errors.Is(err, fs.ErrNotExist) {
			break
		}
		newDirs = append(newDirs, d)
	}
	removeNewDirs := func() {
		for _, d := range newDirs {
			_ = os.Remove(d)
		}
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		removeNewDirs()
		return nil, err
	}
	staged, err := os.CreateTemp(dir, ".personad-install-*")
	if err != nil {
		removeNewDirs()
		return nil, err
	}
	_, err = io.Copy(staged, source)
	err = errors.Join(err, staged.Chmod(0o755), staged.Sync(), staged.Close())
	previous := to + ".before-node-install"
	replaced := false
	if err == nil {
		err = os.Rename(to, previous)
		replaced = err == nil
		if errors.Is(err, fs.ErrNotExist) {
			err = nil
		}
	}
	if err == nil {
		err = os.Rename(staged.Name(), to)
	}
	if err != nil {
		_ = os.Remove(staged.Name())
		if replaced {
			err = errors.Join(err, os.Rename(previous, to))
		}
		removeNewDirs()
		return nil, err
	}
	return func(keep bool) error {
		switch {
		case keep && replaced:
			return os.Remove(previous)
		case keep:
			return nil
		case replaced:
			return os.Rename(previous, to)
		}
		err := os.Remove(to)
		removeNewDirs()
		return err
	}, nil
}

func (e *env) startNode(ctx context.Context, n nodeTarget) error {
	if err := os.MkdirAll(filepath.Dir(n.file), 0o755); err != nil {
		return err
	}
	if e.goos == "darwin" {
		if err := writeServiceFile(n.file, nodePlist(n, e.home)); err != nil {
			return err
		}
		_, _ = e.run(ctx, "launchctl", "bootout", e.launchdTarget(n.service))
		if out, err := bootstrapAgent(ctx, e, "gui/"+strconv.Itoa(e.uid), n.file); err != nil {
			return errors.New(i18n.T(e.l(), "manager-cli.launchctl_bootstrap_failed", i18n.Args{"error": firstLine(out + " " + err.Error())}))
		}
		return nil
	}
	if err := writeServiceFile(n.file, nodeUnit(n)); err != nil {
		return err
	}
	for _, step := range [][]string{{"daemon-reload"}, {"enable", "--now", n.service}} {
		if err := e.systemctlStep(ctx, step...); err != nil {
			return err
		}
	}
	return nil
}

func (e *env) undoStartNode(ctx context.Context, n nodeTarget, removeSocket bool) error {
	if e.goos == "darwin" {
		_, _ = e.run(ctx, "launchctl", "bootout", e.launchdTarget(n.service))
	} else {
		_, _ = e.systemctl(ctx, "disable", "--now", n.service)
	}
	err := removeIfThere(n.file)
	if e.goos == "linux" {
		_, _ = e.systemctl(ctx, "daemon-reload")
	}
	if removeSocket {
		err = errors.Join(err, removeIfThere(n.socket()))
	}
	return err
}

func (e *env) uninstallNode(ctx context.Context, n nodeTarget) error {
	if n.file == "" {
		return errors.New(i18n.T(e.l(), "manager-cli.node_unsupported", i18n.Args{"os": e.goos}))
	}
	removed, err := e.removeNode(ctx, n)
	if err != nil || removed.service != "" {
		e.reportRemovedNode(n, removed)
		return err
	}
	if registered, running := e.personaLinkAppNode(ctx, n); registered {
		fmt.Fprint(e.stdout, i18n.T(e.l(), "manager-cli.node_persona_link_app", i18n.Args{"state": e.runningOrStopped(personaLinkNodeLabel, n.log(), running)}))
		return nil
	}
	fmt.Fprint(e.stdout, i18n.T(e.l(), "manager-cli.node_not_installed", i18n.Args{"path": n.file}))
	return nil
}

type removedNode struct {
	service string
	program string
	running bool
}

func (e *env) reportRemovedNode(n nodeTarget, removed removedNode) {
	switch {
	case removed.service == "":
	case removed.running:
		fmt.Fprint(e.stdout, i18n.T(e.l(), "manager-cli.node_removed_running", i18n.Args{"service": removed.service, "program": removed.program, "socket": n.socket()}))
	default:
		fmt.Fprint(e.stdout, i18n.T(e.l(), "manager-cli.node_removed", i18n.Args{"service": removed.service, "program": removed.program}))
	}
}

func (e *env) removeNode(ctx context.Context, n nodeTarget) (removedNode, error) {
	if n.builtin {
		release, err := e.lockNodeSwitch(n)
		if err != nil {
			return removedNode{}, err
		}
		defer release()
		n = e.builtinNode()
	}
	installed, err := e.nodeInstalled(n)
	if err != nil {
		return removedNode{}, err
	}
	registered, _ := e.personaLinkAppNode(ctx, n)
	if !installed && (registered || socketAnswers(n.socket())) {
		return removedNode{}, nil
	}
	removed, answerWait := removedNode{}, nodeProbeWait
	if installed {
		removed = removedNode{service: n.service, program: installedNodeProgram(n)}
		stopping, err := e.stopNode(ctx, n)
		if err != nil {
			return removedNode{}, err
		}
		if stopping {
			answerWait = nodeStopWait
		}
	}
	if n.builtin {
		if err := e.removeNodeLeftovers(n); err != nil {
			return removedNode{}, err
		}
	}
	if installed {
		if err := removeIfThere(n.file); err != nil {
			return removedNode{}, err
		}
		if e.goos == "linux" {
			_, _ = e.systemctl(ctx, "daemon-reload")
		}
	}
	if registered {
		return removed, nil
	}
	stopped := doneWithin(ctx, answerWait, func() bool { return !socketAnswers(n.socket()) })
	if removed.running = !stopped; removed.running {
		return removed, ctx.Err()
	}
	return removed, removeIfThere(n.socket())
}

func (e *env) lockNodeSwitch(n nodeTarget) (release func(), err error) {
	if err := os.MkdirAll(n.home, 0o700); err != nil {
		return nil, err
	}
	release, err = link.LockFile(filepath.Join(n.home, "node-switch.lock"), false)
	if errors.Is(err, link.ErrLocked) {
		return nil, withTerminalCause(i18n.T(e.l(), "manager-cli.node_switch_running"), err)
	}
	return release, err
}

func (e *env) removeNodeLeftovers(n nodeTarget) error {
	if err := removeIfThere(filepath.Join(n.home, "node-switch.backup")); err != nil {
		return err
	}
	if e.goos != "linux" {
		return nil
	}
	if err := removeIfThere(n.dropin()); err != nil {
		return err
	}
	_ = os.Remove(filepath.Dir(n.dropin()))
	return nil
}

func installedNodeProgram(n nodeTarget) string {
	for _, path := range []string{n.dropin(), n.file} {
		text, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		if program := serviceProgram(string(text)); program != "" {
			return program
		}
	}
	return n.program()
}

func (e *env) removeManagerNode(ctx context.Context, n nodeTarget) error {
	if n.file == "" {
		return nil
	}
	removed, err := e.removeNode(ctx, n)
	if errors.Is(err, errNodeServiceConflict) {
		fmt.Fprintln(e.stdout, err)
		return nil
	}
	e.reportRemovedNode(n, removed)
	return err
}

func (e *env) stopNode(ctx context.Context, n nodeTarget) (stopping bool, err error) {
	if e.goos == "darwin" {
		target := e.launchdTarget(n.service)
		out, err := e.run(ctx, "launchctl", "bootout", target)
		if err == nil {
			return true, nil
		}
		unloaded := func() bool {
			_, printErr := e.run(ctx, "launchctl", "print", target)
			return printErr != nil && ctx.Err() == nil
		}
		if unloaded() {
			return false, nil
		}
		if doneWithin(ctx, nodeStopWait, unloaded) {
			return true, nil
		}
		return false, errors.New(i18n.T(e.l(), "manager-cli.launchctl_bootout_failed", i18n.Args{"error": firstLine(out + " " + err.Error())}))
	}
	if e.noSystemd(ctx) != "" {
		return false, nil
	}
	if err = e.systemctlStep(ctx, "disable", "--now", n.service); err == nil {
		return false, nil
	}
	out, _ := e.systemctl(ctx, "is-active", n.service)
	switch firstLine(out) {
	case "inactive", "failed", "unknown":
		return false, nil
	}
	return false, err
}

func (e *env) nodeState(ctx context.Context, n nodeTarget) string {
	if n.file == "" {
		return i18n.T(e.l(), "manager-cli.service_unsupported_os")
	}
	if registered, running := e.personaLinkAppNode(ctx, n); registered {
		return e.runningOrStopped(personaLinkNodeLabel, n.log(), running)
	}
	installed, err := e.nodeInstalled(n)
	switch {
	case err != nil:
		return err.Error()
	case !installed:
		return i18n.T(e.l(), "manager-cli.service_not_installed_hint", i18n.Args{"command": e.self() + " manager node install " + n.flags()})
	}
	return e.runningOrStopped(n.service, n.log(), e.nodeRunning(ctx, n))
}

func (e *env) runningOrStopped(service, log string, running bool) string {
	if running {
		return i18n.T(e.l(), "manager-cli.node_state_running", i18n.Args{"service": service})
	}
	return i18n.T(e.l(), "manager-cli.node_state_stopped", i18n.Args{"service": service, "log": log})
}

func (e *env) nodeRunning(ctx context.Context, n nodeTarget) bool {
	if e.goos == "linux" {
		out, _ := e.systemctl(ctx, "is-active", n.service)
		state := firstLine(out)
		return state == "active" || state == "reloading"
	}
	_, running := e.launchdService(ctx, n.service)
	return running
}

func (e *env) launchdService(ctx context.Context, label string) (registered, running bool) {
	out, err := e.run(ctx, "launchctl", "print", e.launchdTarget(label))
	if err != nil || !strings.Contains(out, "=") {
		return false, false
	}
	for _, line := range strings.Split(out, "\n") {
		if state, ok := strings.CutPrefix(strings.TrimSpace(line), "state = "); ok {
			return true, strings.TrimSpace(state) == "running"
		}
	}
	return true, false
}

func (e *env) nodeInstalled(n nodeTarget) (bool, error) {
	text, err := os.ReadFile(n.file)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if n.builtin || sameFilePath(residentNodeHome(string(text)), n.home) {
		return true, nil
	}
	return false, e.nodeServiceConflict(n.file, n.id)
}

func (e *env) nodeServiceConflict(path, id string) error {
	return withTerminalCause(i18n.T(e.l(), "manager-cli.node_service_conflict", i18n.Args{"path": path, "id": id}), errNodeServiceConflict)
}

func (e *env) refuseResidentNodeUnit(id string) error {
	if e.goos != "linux" {
		return nil
	}
	path := e.nodeServiceFile(unitName(id))
	text, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if residentNodeHome(string(text)) == "" {
		return nil
	}
	return e.nodeServiceConflict(path, id)
}

func (e *env) personaLinkAppNode(ctx context.Context, n nodeTarget) (registered, running bool) {
	if !n.builtin || e.goos != "darwin" {
		return false, false
	}
	return e.launchdService(ctx, personaLinkNodeLabel)
}

func (e *env) launchdTarget(label string) string {
	return "gui/" + strconv.Itoa(e.uid) + "/" + label
}

func (e *env) systemctlStep(ctx context.Context, step ...string) error {
	if out, err := e.systemctl(ctx, step...); err != nil {
		return errors.New(i18n.T(e.l(), "manager-cli.systemctl_failed", i18n.Args{"arguments": strings.Join(step, " "), "error": firstLine(out + " " + err.Error())}))
	}
	return nil
}

func (n nodeTarget) lacksLocalMachine() (file string, missing bool) {
	file = filepath.Join(n.home, managerconf.File)
	if n.builtin {
		file = managerconf.DefaultFile(n.home)
	}
	machines, _, listed, err := managerconf.OwnMachines(file)
	if err != nil {
		return file, false
	}
	if !listed && n.builtin {
		file = filepath.Join(n.home, "hub.json")
		if machines, listed = hubMachines(file); !listed {
			return file, false
		}
	}
	for _, raw := range machines {
		var machine struct {
			Kind string `json:"kind"`
		}
		if json.Unmarshal(raw, &machine) == nil && machine.Kind == "local" {
			return file, false
		}
	}
	return file, true
}

func hubMachines(file string) (machines []json.RawMessage, listed bool) {
	text, err := managerconf.ReadFile(file)
	if err != nil || text == nil {
		return nil, false
	}
	config, err := managerconf.ParseObject(text)
	if err != nil {
		return nil, false
	}
	raw, listed := config.Get(managerconf.MachinesKey)
	if !listed || json.Unmarshal(raw, &machines) != nil {
		return nil, false
	}
	return machines, true
}

func nodeUnit(n nodeTarget) string {
	return `# Written by personad manager node install; personad manager node uninstall removes it (docs/assistant/managers.md).
[Unit]
Description=Persona resident node of manager ` + n.id + `

[Service]
ExecStart=` + systemdQuote(n.program()) + ` node --attach
Environment=` + systemdEnvQuote("PERSONA_HOME="+n.home) + `
Environment=PATH=%h/.local/bin:%h/bin:/usr/local/go/bin:/usr/local/bin:/usr/bin:/bin
Restart=always
RestartSec=10
StandardError=append:` + strings.ReplaceAll(n.log(), "%", "%%") + `

[Install]
WantedBy=default.target
`
}

func nodePlist(n nodeTarget, userHome string) string {
	x := html.EscapeString
	path := strings.Join([]string{filepath.Join(userHome, ".local", "bin"), filepath.Join(userHome, "bin"),
		filepath.Join(userHome, ".orbstack", "bin"), "/opt/homebrew/bin", "/usr/local/bin", "/usr/bin", "/bin", "/usr/sbin", "/sbin"}, ":")
	return `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
  <key>Label</key><string>` + x(n.service) + `</string>
  <key>ProgramArguments</key><array><string>` + x(n.program()) + `</string><string>node</string><string>--attach</string></array>
  <key>EnvironmentVariables</key><dict>
    <key>PERSONA_HOME</key><string>` + x(n.home) + `</string>
    <key>PATH</key><string>` + x(path) + `</string>
  </dict>
  <key>RunAtLoad</key><true/>
  <key>KeepAlive</key><true/>
  <key>ThrottleInterval</key><integer>10</integer>
  <key>ProcessType</key><string>Interactive</string>
  <key>StandardErrorPath</key><string>` + x(n.log()) + `</string>
</dict></plist>
`
}

func residentNodeHome(text string) string {
	if _, rest, ok := strings.Cut(text, "<key>PERSONA_HOME</key>"); ok && strings.Contains(text, "<string>--attach</string>") {
		_, rest, _ = strings.Cut(rest, "<string>")
		home, _, _ := strings.Cut(rest, "</string>")
		return html.UnescapeString(home)
	}
	attaches, home := false, ""
	for _, line := range strings.Split(text, "\n") {
		key, value, _ := strings.Cut(line, "=")
		words := unitWords(value)
		switch strings.TrimSpace(key) {
		case "ExecStart":
			i := slices.Index(words, "node")
			attaches = i > 0 && slices.Contains(words[i:], "--attach")
		case "Environment":
			for _, word := range words {
				if value, ok := strings.CutPrefix(word, "PERSONA_HOME="); ok {
					home = value
				}
			}
		}
	}
	if !attaches {
		return ""
	}
	return home
}

func unitWords(value string) []string {
	var words []string
	var word strings.Builder
	var quote byte
	started, escaped := false, false
	for _, c := range []byte(strings.ReplaceAll(value, "%%", "%") + " ") {
		switch {
		case escaped:
			word.WriteByte(c)
			escaped = false
		case c == '\\':
			started, escaped = true, true
		case quote != 0 && c == quote:
			quote = 0
		case quote == 0 && (c == '"' || c == '\''):
			started, quote = true, c
		case quote == 0 && strings.IndexByte(" \t\r", c) >= 0:
			if started {
				words = append(words, word.String())
				word.Reset()
				started = false
			}
		default:
			word.WriteByte(c)
			started = true
		}
	}
	return words
}

func sameFilePath(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	if filepath.Clean(a) == filepath.Clean(b) {
		return true
	}
	aInfo, aErr := os.Stat(a)
	bInfo, bErr := os.Stat(b)
	return aErr == nil && bErr == nil && os.SameFile(aInfo, bInfo)
}

func socketAnswers(path string) bool {
	conn, err := net.DialTimeout("unix", path, time.Second)
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}

func doneWithin(ctx context.Context, limit time.Duration, done func() bool) bool {
	deadline := time.Now().Add(limit)
	for !done() {
		if !time.Now().Before(deadline) {
			return false
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(nodeCheckEvery):
		}
	}
	return true
}

func removeIfThere(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}
