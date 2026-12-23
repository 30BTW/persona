package manager

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"io"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/link"
	"github.com/nwverse/persona/server/internal/managerconf"
	"github.com/nwverse/persona/server/internal/update"
)

type nodeServices struct {
	calls []string
	fail  map[string]string
	reply map[string]string
}

func (f *nodeServices) run(_ context.Context, name string, args ...string) (string, error) {
	call := name + " " + strings.Join(args, " ")
	f.calls = append(f.calls, call)
	for prefix, out := range f.fail {
		if strings.HasPrefix(call, prefix) {
			return out, errors.New("exit status 1")
		}
	}
	for prefix, out := range f.reply {
		if strings.HasPrefix(call, prefix) {
			return out, nil
		}
	}
	return "", nil
}

func (f *nodeServices) count(prefix string) int {
	n := 0
	for _, call := range f.calls {
		if strings.HasPrefix(call, prefix) {
			n++
		}
	}
	return n
}

type nodeRig struct {
	*env
	services *nodeServices
	out      *bytes.Buffer
	program  string
}

func newNodeRig(t *testing.T, goos string) *nodeRig {
	t.Helper()
	isolate(t)
	base := ""
	if runtime.GOOS != "windows" {
		base = "/tmp"
	}
	home, err := os.MkdirTemp(base, "pn")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("PERSONA_HOME", filepath.Join(home, ".persona"))
	shorten(t, &bootstrapWait, time.Millisecond)
	shorten(t, &nodeProbeWait, 20*time.Millisecond)
	shorten(t, &nodeStopWait, 40*time.Millisecond)
	shorten(t, &nodeCheckEvery, time.Millisecond)

	program := filepath.Join(home, "download", "personad")
	writeTestFile(t, program, "current program")
	services := &nodeServices{fail: map[string]string{"launchctl print gui/501/" + personaLinkNodeLabel: "Could not find service"}, reply: map[string]string{}}
	out := &bytes.Buffer{}
	return &nodeRig{services: services, out: out, program: program, env: &env{stdout: out, lang: i18n.En, goos: goos, home: home, uid: 501,
		exe:    func() (string, error) { return program, nil },
		look:   func(name string) (string, error) { return "/usr/bin/" + name, nil },
		getenv: func(string) string { return "" }, run: services.run}}
}

func shorten(t *testing.T, wait *time.Duration, to time.Duration) {
	t.Helper()
	was := *wait
	*wait = to
	t.Cleanup(func() { *wait = was })
}

func (r *nodeRig) manager(t *testing.T, id string, machines string) string {
	t.Helper()
	return r.managerIn(t, managerconf.DefaultManagerDir(id), id, machines)
}

func (r *nodeRig) managerIn(t *testing.T, dir, id, machines string) string {
	t.Helper()
	text := `{"id": "` + id + `", "name": "Work", "hub": "http://127.0.0.1:18660", "token": "t"`
	if machines != "" {
		text += `, "machines_from_hub": {"at": "2026-12-01T00:00:00Z"}, "machines": ` + machines
	}
	writeTestFile(t, filepath.Join(dir, managerconf.File), text+"}")
	return dir
}

func (r *nodeRig) builtinProgram(t *testing.T) string {
	t.Helper()
	program := filepath.Join(r.home, ".persona", "bin", "personad")
	writeTestFile(t, program, "hub program")
	return program
}

func (r *nodeRig) node(args ...string) (string, error) {
	r.out.Reset()
	err := cmdNode(context.Background(), r.env, args)
	return r.out.String(), err
}

func (r *nodeRig) mustNode(t *testing.T, args ...string) string {
	t.Helper()
	out, err := r.node(args...)
	if err != nil {
		t.Fatalf("node %v: %v\n%s", args, err, strings.Join(r.services.calls, "\n"))
	}
	return out
}

func writeTestFile(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func readTestFile(t *testing.T, path string) string {
	t.Helper()
	text, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(text)
}

func mustBeAbsent(t *testing.T, paths ...string) {
	t.Helper()
	for _, path := range paths {
		if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s is still there (%v)", path, err)
		}
	}
}

func mustContain(t *testing.T, text string, parts ...string) {
	t.Helper()
	for _, part := range parts {
		if !strings.Contains(text, part) {
			t.Errorf("no %q in:\n%s", part, text)
		}
	}
}

const localMachine = `[{"id": "box", "kind": "local"}]`

func TestNodeServiceFiles(t *testing.T) {
	builtin := nodeTarget{builtin: true, id: "assistant", home: "/home/me/.persona", service: builtinNodeUnit}
	mustContain(t, nodeUnit(builtin), `ExecStart="/home/me/.persona/bin/personad" node --attach`+"\n",
		`Environment="PERSONA_HOME=/home/me/.persona"`+"\n", "Restart=always\n", "StandardError=append:/home/me/.persona/node-attach.log\n", "WantedBy=default.target\n")

	if program := (nodeTarget{id: "m-1", home: "/srv/m-1"}).program(); program != filepath.Join("/srv/m-1", "bin", "node", "personad") {
		t.Errorf("a manager's own node runs %s", program)
	}
	odd := nodeTarget{id: "m-1", home: `/srv/50% "a"\b $x & <c>`, service: "persona-manager-node-m-1.service"}
	unit := nodeUnit(odd)
	mustContain(t, unit, `ExecStart="/srv/50%% \"a\"\\b $$x & <c>/bin/node/personad" node --attach`+"\n",
		`Environment="PERSONA_HOME=/srv/50%% \"a\"\\b $x & <c>"`+"\n", `StandardError=append:/srv/50%% "a"\b $x & <c>/node-attach.log`+"\n")
	if home := residentNodeHome(unit); home != odd.home {
		t.Errorf("the unit's home reads %q, want %q", home, odd.home)
	}
	if program := serviceProgram(unit); program != odd.program() {
		t.Errorf("the unit's program reads %q, want %q", program, odd.program())
	}

	odd.service = "com.persona.manager-node.m-1"
	plist := nodePlist(odd, "/Users/a&b")
	mustContain(t, plist, "<key>Label</key><string>com.persona.manager-node.m-1</string>", "<string>node</string><string>--attach</string>",
		"<key>ProcessType</key><string>Interactive</string>", "/Users/a&amp;b/.local/bin:", "&amp; &lt;c&gt;/node-attach.log</string>")
	if home := residentNodeHome(plist); home != odd.home {
		t.Errorf("the plist's home reads %q, want %q", home, odd.home)
	}
	if program := serviceProgram(plist); program != odd.program() {
		t.Errorf("the plist's program reads %q, want %q", program, odd.program())
	}
	decoder := xml.NewDecoder(strings.NewReader(plist))
	for {
		if _, err := decoder.Token(); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			t.Fatalf("the plist is not XML: %v\n%s", err, plist)
		}
	}
	if home := residentNodeHome(serviceUnit("m-1", "/opt/personad", "/srv/m-1")); home != "" {
		t.Errorf("a manager's own unit reads as the resident node of %q", home)
	}
}

func TestNodeInstallBuiltin(t *testing.T) {
	for goos, file := range map[string]string{"linux": ".config/systemd/user/personad-node.service", "darwin": "Library/LaunchAgents/com.persona.node.plist"} {
		t.Run(goos, func(t *testing.T) {
			r := newNodeRig(t, goos)
			if _, err := r.node("install", "--builtin"); err == nil || !strings.Contains(err.Error(), filepath.Join(".persona", "bin", "personad")) {
				t.Fatalf("without its program: %v", err)
			}
			program := r.builtinProgram(t)
			out := r.mustNode(t, "install", "--builtin")
			text := readTestFile(t, filepath.Join(r.home, filepath.FromSlash(file)))
			if residentNodeHome(text) != filepath.Join(r.home, ".persona") || serviceProgram(text) != program || readTestFile(t, program) != "hub program" {
				t.Fatalf("service file:\n%s", text)
			}
			started := "systemctl --user enable --now personad-node.service"
			if goos == "darwin" {
				started = "launchctl bootstrap gui/501 "
			}
			if r.services.count(started) != 1 || !strings.Contains(out, "node-attach.log") || strings.Contains(out, "kind local") {
				t.Fatalf("calls:\n%s\n%s", strings.Join(r.services.calls, "\n"), out)
			}
		})
	}
}

func TestNodeInstallKeepsAManagersNodesApart(t *testing.T) {
	for _, goos := range []string{"linux", "darwin"} {
		t.Run(goos, func(t *testing.T) {
			r := newNodeRig(t, goos)
			r.builtinProgram(t)
			one, two := r.manager(t, "m-one", localMachine), r.manager(t, "m-two", localMachine)
			r.mustNode(t, "install", "--builtin")
			r.mustNode(t, "install", "--dir", one)
			r.mustNode(t, "install", "--dir", two)
			files := map[string]bool{}
			for _, n := range []nodeTarget{r.builtinNode(), r.managerNode(one, "m-one"), r.managerNode(two, "m-two")} {
				text := readTestFile(t, n.file)
				if residentNodeHome(text) != n.home || serviceProgram(text) != n.program() {
					t.Errorf("%s:\n%s", n.file, text)
				}
				files[n.file] = true
			}
			if len(files) != 3 {
				t.Fatalf("services share a file: %v", files)
			}
			for _, dir := range []string{one, two} {
				info, err := os.Stat(filepath.Join(dir, "bin", "node", "personad"))
				if err != nil || runtime.GOOS != "windows" && info.Mode().Perm() != 0o755 {
					t.Fatalf("program of %s: %v %v", dir, info, err)
				}
				if entries, _ := os.ReadDir(filepath.Join(dir, "bin", "node")); len(entries) != 1 {
					t.Fatalf("left in %s/bin/node: %v", dir, entries)
				}
			}
			r.mustNode(t, "uninstall", "--dir", one)
			mustBeAbsent(t, r.managerNode(one, "m-one").file)
			for _, n := range []nodeTarget{r.builtinNode(), r.managerNode(two, "m-two")} {
				if !fileExists(n.file) {
					t.Errorf("removing one took %s", n.file)
				}
			}
		})
	}
}

func TestNodeInstallLeavesAnExistingServiceAlone(t *testing.T) {
	for goos, files := range map[string][]string{
		"linux":  {".config/systemd/user/personad-node.service", ".config/systemd/user/persona-node.service"},
		"darwin": {"Library/LaunchAgents/com.persona.node.plist"},
	} {
		for _, file := range files {
			t.Run(goos+"/"+filepath.Base(file), func(t *testing.T) {
				r := newNodeRig(t, goos)
				r.builtinProgram(t)
				path := filepath.Join(r.home, filepath.FromSlash(file))
				writeTestFile(t, path, "written by someone else")
				out := r.mustNode(t, "install", "--builtin")
				mustContain(t, out, "already installed", path)
				if readTestFile(t, path) != "written by someone else" || r.services.count("systemctl --user enable")+r.services.count("launchctl bootstrap") != 0 {
					t.Fatalf("the service was touched:\n%s", strings.Join(r.services.calls, "\n"))
				}
			})
		}
	}
	t.Run("Persona Link.app", func(t *testing.T) {
		r := newNodeRig(t, "darwin")
		r.builtinProgram(t)
		query := "launchctl print gui/501/" + personaLinkNodeLabel
		delete(r.services.fail, query)
		socket := r.builtinNode().socket()
		writeTestFile(t, socket, "")
		for _, c := range []struct{ out, want string }{
			{"gui/501/x = {\n\tstate = running\n\tpid = 7\n}", " running"},
			{"gui/501/x = {\n\tstate = not running\n}", " stopped"},
			{"gui/501/x = {\n\tstate = spawn scheduled\n}", " stopped"},
		} {
			r.services.reply[query] = c.out
			mustContain(t, r.mustNode(t, "install", "--builtin"), "Persona Link.app", personaLinkNodeLabel+c.want)
			mustContain(t, r.mustNode(t, "uninstall", "--builtin"), "Persona Link.app", personaLinkNodeLabel+c.want)
			mustContain(t, r.mustNode(t, "status", "--builtin"), personaLinkNodeLabel+c.want)
		}
		mustBeAbsent(t, r.builtinNode().file)
		if !fileExists(socket) || r.services.count("launchctl bootstrap")+r.services.count("launchctl bootout") != 0 {
			t.Fatalf("Persona Link.app's node was touched:\n%s", strings.Join(r.services.calls, "\n"))
		}
		for _, out := range []string{"", "Could not find service"} {
			r.services.reply[query] = out
			mustContain(t, r.mustNode(t, "status", "--builtin"), "not installed (personad manager node install --builtin)")
		}
		mustContain(t, r.mustNode(t, "install", "--builtin"), "the resident node runs as "+builtinNodeLabel)
	})
	t.Run("a manager's own", func(t *testing.T) {
		r := newNodeRig(t, "linux")
		dir := r.manager(t, "m-one", localMachine)
		r.mustNode(t, "install", "--dir", dir)
		writeTestFile(t, r.program, "a later program")
		mustContain(t, r.mustNode(t, "install", "--dir", dir), "already installed")
		if readTestFile(t, filepath.Join(dir, "bin", "node", "personad")) != "current program" || r.services.count("systemctl --user enable") != 1 {
			t.Fatalf("installed over itself:\n%s", strings.Join(r.services.calls, "\n"))
		}
	})
}

func TestNodeInstallRefusesAnotherManagersService(t *testing.T) {
	for _, goos := range []string{"linux", "darwin"} {
		t.Run(goos, func(t *testing.T) {
			r := newNodeRig(t, goos)
			first := r.manager(t, "m-one", localMachine)
			second := r.managerIn(t, filepath.Join(r.home, "copy"), "m-one", localMachine)
			r.mustNode(t, "install", "--dir", first)
			file := r.managerNode(first, "m-one").file
			before := readTestFile(t, file)
			for _, action := range []string{"install", "uninstall"} {
				if _, err := r.node(action, "--dir", second); !errors.Is(err, errNodeServiceConflict) || !strings.Contains(err.Error(), file) {
					t.Fatalf("%s over another manager's: %v", action, err)
				}
			}
			mustContain(t, r.mustNode(t, "status", "--dir", second), "belongs to another Persona service")
			if readTestFile(t, file) != before {
				t.Fatal("the other manager's service changed")
			}
			mustBeAbsent(t, filepath.Join(second, "bin"))
			if err := cmdUninstall(context.Background(), r.env, []string{"--dir", second}); err != nil || !fileExists(file) {
				t.Fatalf("manager uninstall took another manager's node: %v", err)
			}
		})
	}
}

func TestManagerAndNodeUnitsDoNotReplaceEachOther(t *testing.T) {
	r := newNodeRig(t, "linux")
	(&fakeDocker{}).wire(r.env)
	plain, named := r.manager(t, "foo", localMachine), r.manager(t, "node-foo", localMachine)
	r.mustNode(t, "install", "--dir", plain)
	file := r.managerNode(plain, "foo").file
	if file != r.unitPath("node-foo") {
		t.Fatalf("%s and %s do not collide", file, r.unitPath("node-foo"))
	}
	before := readTestFile(t, file)
	r.services.reply["systemctl --user is-active"] = "active\n"
	r.out.Reset()
	if err := cmdStatus(context.Background(), r.env, []string{"--dir", named}); err != nil {
		t.Fatal(err)
	}
	mustContain(t, r.out.String(), "Service: "+file+" belongs to another Persona service")
	if state := r.serviceState(context.Background(), "node-foo"); strings.Contains(state, "active") {
		t.Errorf("the resident node reads as the manager's service: %s", state)
	}
	for name, command := range map[string]func(context.Context, *env, []string) error{"install": cmdInstall, "uninstall": cmdUninstall} {
		if err := command(context.Background(), r.env, []string{"--dir", named}); !errors.Is(err, errNodeServiceConflict) || readTestFile(t, file) != before {
			t.Fatalf("manager %s over a resident node: %v", name, err)
		}
	}
	r.mustNode(t, "uninstall", "--dir", plain)
	own := serviceUnit("node-foo", "/opt/personad", named)
	writeTestFile(t, file, own)
	if _, err := r.node("install", "--dir", plain); !errors.Is(err, errNodeServiceConflict) || readTestFile(t, file) != own {
		t.Fatalf("a resident node over a manager: %v", err)
	}
}

func TestNodeInstallKeepsTheManagersOwnProgram(t *testing.T) {
	for _, goos := range []string{"linux", "darwin"} {
		t.Run(goos, func(t *testing.T) {
			r := newNodeRig(t, goos)
			dir := r.manager(t, "m-one", localMachine)
			own := filepath.Join(dir, "bin", "personad")
			writeTestFile(t, own, "the manager's own program")
			file, text := r.unitPath("m-one"), serviceUnit("m-one", own, dir)
			if goos == "darwin" {
				file, text = r.plistPath("m-one"), servicePlist("m-one", own, dir, r.home)
			}
			writeTestFile(t, file, text)
			r.mustNode(t, "install", "--dir", dir)
			copied := filepath.Join(dir, "bin", "node", "personad")
			if program := serviceProgram(readTestFile(t, r.managerNode(dir, "m-one").file)); program != copied || readTestFile(t, copied) != "current program" {
				t.Fatalf("the node runs %s", program)
			}
			mustContain(t, r.mustNode(t, "uninstall", "--dir", dir), copied)
			if readTestFile(t, own) != "the manager's own program" || readTestFile(t, file) != text {
				t.Fatal("the manager's own program or service changed")
			}
		})
	}
}

func TestNodeInstallUndoesAFailedStep(t *testing.T) {
	for _, tc := range []struct{ name, goos, fail, stop string }{
		{"daemon-reload", "linux", "systemctl --user daemon-reload", "systemctl --user disable --now persona-manager-node-m-one.service"},
		{"enable", "linux", "systemctl --user enable", "systemctl --user disable --now persona-manager-node-m-one.service"},
		{"bootstrap", "darwin", "launchctl bootstrap", "launchctl bootout gui/501/com.persona.manager-node.m-one"},
	} {
		for _, earlier := range []bool{false, true} {
			name := tc.name
			if earlier {
				name += " with an earlier program"
			}
			t.Run(name, func(t *testing.T) {
				r := newNodeRig(t, tc.goos)
				dir := r.manager(t, "m-one", localMachine)
				n := r.managerNode(dir, "m-one")
				if earlier {
					writeTestFile(t, n.program(), "earlier program")
				}
				r.services.fail[tc.fail] = "it broke"
				run := r.run
				r.env.run = func(ctx context.Context, name string, args ...string) (string, error) {
					out, err := run(ctx, name, args...)
					if err != nil && strings.HasPrefix(name+" "+strings.Join(args, " "), tc.fail) {
						writeTestFile(t, n.socket(), "")
					}
					return out, err
				}
				if _, err := r.node("install", "--dir", dir); err == nil || !strings.Contains(err.Error(), "it broke") {
					t.Fatalf("install = %v", err)
				}
				mustBeAbsent(t, n.file)
				if tc.name != "daemon-reload" {
					mustBeAbsent(t, n.socket())
				}
				if r.services.count(tc.stop) == 0 {
					t.Errorf("not stopped:\n%s", strings.Join(r.services.calls, "\n"))
				}
				if !earlier {
					mustBeAbsent(t, filepath.Join(dir, "bin"))
				} else if entries, _ := os.ReadDir(filepath.Dir(n.program())); len(entries) != 1 || readTestFile(t, n.program()) != "earlier program" {
					t.Errorf("bin after a failed install: %v", entries)
				}
			})
		}
	}
	t.Run("only the directories it made", func(t *testing.T) {
		r := newNodeRig(t, "linux")
		dir := r.manager(t, "m-one", localMachine)
		if err := os.Mkdir(filepath.Join(dir, "bin"), 0o755); err != nil {
			t.Fatal(err)
		}
		r.services.fail["systemctl --user enable"] = "it broke"
		if _, err := r.node("install", "--dir", dir); err == nil {
			t.Fatal("installed")
		}
		mustBeAbsent(t, filepath.Join(dir, "bin", "node"))
		if info, err := os.Stat(filepath.Join(dir, "bin")); err != nil || !info.IsDir() {
			t.Fatalf("a directory that was there is gone: %v", err)
		}
	})
	t.Run("the program cannot be read", func(t *testing.T) {
		r := newNodeRig(t, "linux")
		dir := r.manager(t, "m-one", localMachine)
		r.exe = func() (string, error) { return filepath.Join(r.home, "gone"), nil }
		if _, err := r.node("install", "--dir", dir); err == nil {
			t.Fatal("installed without a program")
		}
		mustBeAbsent(t, filepath.Join(dir, "bin"), r.managerNode(dir, "m-one").file)
	})
}

func TestNodeUninstall(t *testing.T) {
	for _, goos := range []string{"linux", "darwin"} {
		t.Run(goos, func(t *testing.T) {
			r := newNodeRig(t, goos)
			dir := r.manager(t, "m-one", localMachine)
			r.mustNode(t, "install", "--dir", dir)
			n := r.managerNode(dir, "m-one")
			writeTestFile(t, n.socket(), "")
			mustContain(t, r.mustNode(t, "uninstall", "--dir", dir), "Stopped and removed", n.program())
			mustBeAbsent(t, n.file, n.socket())
			stop := "systemctl --user disable --now " + n.service
			if goos == "darwin" {
				stop = "launchctl bootout gui/501/" + n.service
			}
			if r.services.count(stop) == 0 || !fileExists(n.program()) {
				t.Fatalf("calls:\n%s", strings.Join(r.services.calls, "\n"))
			}
			mustContain(t, r.mustNode(t, "uninstall", "--dir", dir), "not installed")
		})
	}
	t.Run("a service that does not stop stays", func(t *testing.T) {
		for goos, fail := range map[string]string{"linux": "systemctl --user disable", "darwin": "launchctl bootout"} {
			r := newNodeRig(t, goos)
			dir := r.manager(t, "m-one", localMachine)
			r.mustNode(t, "install", "--dir", dir)
			n := r.managerNode(dir, "m-one")
			writeTestFile(t, n.socket(), "")
			r.services.fail[fail] = "still busy"
			if _, err := r.node("uninstall", "--dir", dir); err == nil || !strings.Contains(err.Error(), "still busy") || !fileExists(n.file) || !fileExists(n.socket()) {
				t.Fatalf("%s: %v", goos, err)
			}
		}
	})
}

func TestNodeUninstallNamesTheProgramThatRan(t *testing.T) {
	for _, goos := range []string{"linux", "darwin"} {
		t.Run(goos, func(t *testing.T) {
			r := newNodeRig(t, goos)
			n := r.builtinNode()
			other := filepath.Join(r.home, ".persona", "bin", "persona-node")
			text := "[Service]\nExecStart=" + systemdQuote(other) + " node --attach\n"
			if goos == "darwin" {
				text = "<key>ProgramArguments</key><array><string>" + other + "</string><string>node</string><string>--attach</string></array>"
			}
			writeTestFile(t, n.file, text)
			out := r.mustNode(t, "uninstall", "--builtin")
			mustContain(t, out, "Its program "+other+" was kept")
			mustBeAbsent(t, n.file)
		})
	}
}

func TestNodeUninstallBuiltinClearsWhatOtherInstallersLeft(t *testing.T) {
	for _, goos := range []string{"linux", "darwin"} {
		t.Run(goos, func(t *testing.T) {
			r := newNodeRig(t, goos)
			r.builtinProgram(t)
			r.mustNode(t, "install", "--builtin")
			n := r.builtinNode()
			backup := filepath.Join(n.home, "node-switch.backup")
			writeTestFile(t, backup, "an unfinished switch's old service")
			if goos == "linux" {
				writeTestFile(t, n.dropin(), "[Service]\nExecStart=\nExecStart=\"/opt/from-the-dropin\" node --attach\n")
			}
			release, err := link.LockFile(filepath.Join(n.home, "node-switch.lock"), false)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := r.node("uninstall", "--builtin"); !errors.Is(err, link.ErrLocked) || !strings.Contains(err.Error(), "switching the node service now") {
				t.Fatalf("uninstall during a switch: %v", err)
			}
			if !fileExists(n.file) || !fileExists(backup) || r.services.count("systemctl --user disable")+r.services.count("launchctl bootout gui/501/"+n.service) > 1 {
				t.Fatalf("a running switch was disturbed:\n%s", strings.Join(r.services.calls, "\n"))
			}
			release()
			out := r.mustNode(t, "uninstall", "--builtin")
			mustBeAbsent(t, n.file, backup, n.file+".d")
			if goos == "linux" {
				mustContain(t, out, "/opt/from-the-dropin")
			}
			mustContain(t, r.mustNode(t, "uninstall", "--builtin"), "not installed")
		})
	}
	t.Run("another drop-in stays", func(t *testing.T) {
		r := newNodeRig(t, "linux")
		n := r.builtinNode()
		mine := filepath.Join(n.file+".d", "10-mine.conf")
		writeTestFile(t, n.file, "[Service]\nExecStart=/opt/personad node --attach\n")
		writeTestFile(t, n.dropin(), "[Service]\n")
		writeTestFile(t, mine, "[Service]\nNice=5\n")
		mustContain(t, r.mustNode(t, "uninstall", "--builtin"), "Its program /opt/personad was kept")
		mustBeAbsent(t, n.file, n.dropin())
		if !fileExists(mine) {
			t.Fatal("a drop-in of the user's own is gone")
		}
	})
	t.Run("a manager's own node leaves the switch alone", func(t *testing.T) {
		r := newNodeRig(t, "linux")
		dir := r.manager(t, "m-one", localMachine)
		backup := filepath.Join(r.home, ".persona", "node-switch.backup")
		writeTestFile(t, backup, "the hub node's")
		r.mustNode(t, "install", "--dir", dir)
		r.mustNode(t, "uninstall", "--dir", dir)
		if !fileExists(backup) {
			t.Fatal("the hub node's switch backup is gone")
		}
		mustBeAbsent(t, filepath.Join(dir, "node-switch.lock"))
	})
}

func TestNodeUninstallClearsOnlyADeadSocket(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the resident node's socket is a Unix socket here")
	}
	r := newNodeRig(t, "linux")
	socket := r.managerNode(r.manager(t, "m-one", localMachine), "m-one").socket()
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	listener.(*net.UnixListener).SetUnlinkOnClose(false)
	r.mustNode(t, "uninstall")
	if _, err := os.Lstat(socket); err != nil {
		t.Fatalf("a node run by hand lost its socket: %v", err)
	}
	_ = listener.Close()
	r.mustNode(t, "uninstall")
	mustBeAbsent(t, socket)
}

func listenOn(t *testing.T, socket string) net.Listener {
	t.Helper()
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	listener.(*net.UnixListener).SetUnlinkOnClose(false)
	t.Cleanup(func() { _ = listener.Close() })
	return listener
}

func TestNodeUninstallWhenSystemdDoesNotStopIt(t *testing.T) {
	const stop = "systemctl --user disable --now"
	for state, removed := range map[string]bool{"inactive": true, "failed": true, "unknown": true,
		"active": false, "reloading": false, "activating": false, "deactivating": false, "": false} {
		t.Run("is-active says "+state, func(t *testing.T) {
			r := newNodeRig(t, "linux")
			dir := r.manager(t, "m-one", localMachine)
			r.mustNode(t, "install", "--dir", dir)
			n := r.managerNode(dir, "m-one")
			writeTestFile(t, n.socket(), "")
			r.services.fail[stop] = "Failed to stop: unit not loaded"
			r.services.fail["systemctl --user is-active"] = state + "\n"
			reloads := r.services.count("systemctl --user daemon-reload")
			out, err := r.node("uninstall", "--dir", dir)
			if !removed {
				if err == nil || !strings.Contains(err.Error(), "unit not loaded") || !fileExists(n.file) || !fileExists(n.socket()) {
					t.Fatalf("a service that still runs: %v\n%s", err, out)
				}
				return
			}
			if err != nil || r.services.count("systemctl --user daemon-reload") != reloads+1 {
				t.Fatalf("a service that does not run: %v\n%s", err, strings.Join(r.services.calls, "\n"))
			}
			mustContain(t, out, "Stopped and removed", n.program())
			mustBeAbsent(t, n.file, n.socket())
		})
	}
}

func TestUninstallWithoutASystemdUserInstance(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the resident node's socket is a Unix socket here")
	}
	for name, breakIt := range map[string]func(*nodeRig){
		"no user bus": func(r *nodeRig) { r.services.fail["systemctl"] = "Failed to connect to bus" },
		"no systemctl": func(r *nodeRig) {
			r.look = func(name string) (string, error) {
				if name == "systemctl" {
					return "", errors.New("not found")
				}
				return "/usr/bin/" + name, nil
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newNodeRig(t, "linux")
			docker := &fakeDocker{}
			docker.wire(r.env)
			dir := r.manager(t, "m-one", localMachine)
			if err := cmdInstall(context.Background(), r.env, []string{"--dir", dir}); err != nil {
				t.Fatal(err)
			}
			r.mustNode(t, "install", "--dir", dir)
			n := r.managerNode(dir, "m-one")
			listener := listenOn(t, n.socket())
			breakIt(r)
			r.out.Reset()
			if err := cmdUninstall(context.Background(), r.env, []string{"--dir", dir, "--purge"}); err != nil {
				t.Fatal(err)
			}
			mustBeAbsent(t, n.file, r.unitPath("m-one"))
			mustContain(t, r.out.String(), "a resident node still answers on "+n.socket(), "was left running", n.program())
			if strings.Contains(r.out.String(), "Stopped and removed the resident node") {
				t.Errorf("a node left running reads as stopped:\n%s", r.out.String())
			}
			if _, err := os.Lstat(n.socket()); err != nil {
				t.Fatalf("a running node lost its socket: %v", err)
			}
			c, err := managerconf.ReadManagerConfig(dir)
			if err != nil || c.DatabaseContainer != "" || c.DatabaseURL != "" || !strings.Contains(strings.Join(docker.calls, "\n"), "docker volume rm") {
				t.Fatalf("the database was not purged: %v\n%s", err, strings.Join(docker.calls, "\n"))
			}
			_ = listener.Close()
			if err := cmdUninstall(context.Background(), r.env, []string{"--dir", dir, "--purge"}); err != nil {
				t.Fatal(err)
			}
			mustBeAbsent(t, n.socket())
		})
	}
}

func TestNodeUninstallKeepsTheSocketOfANodeRunByHand(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the resident node's socket is a Unix socket here")
	}
	for _, goos := range []string{"linux", "darwin"} {
		t.Run(goos, func(t *testing.T) {
			r := newNodeRig(t, goos)
			dir := r.manager(t, "m-one", localMachine)
			r.mustNode(t, "install", "--dir", dir)
			n := r.managerNode(dir, "m-one")
			listenOn(t, n.socket())
			mustContain(t, r.mustNode(t, "uninstall", "--dir", dir), n.service, "was left running")
			mustBeAbsent(t, n.file)
			if _, err := os.Lstat(n.socket()); err != nil {
				t.Fatalf("a node run by hand lost its socket: %v", err)
			}
		})
	}
}

func TestNodeUninstallWaitsForASlowStopOnAMac(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the resident node's socket is a Unix socket here")
	}
	const slow = 200 * time.Millisecond
	install := func(t *testing.T) (*nodeRig, string, nodeTarget) {
		r := newNodeRig(t, "darwin")
		dir := r.manager(t, "m-one", localMachine)
		r.mustNode(t, "install", "--dir", dir)
		shorten(t, &nodeStopWait, time.Minute)
		return r, dir, r.managerNode(dir, "m-one")
	}
	onBootout := func(r *nodeRig, act func() (string, error)) {
		run := r.run
		r.run = func(ctx context.Context, name string, args ...string) (string, error) {
			out, err := run(ctx, name, args...)
			if name == "launchctl" && args[0] == "bootout" {
				return act()
			}
			return out, err
		}
	}
	for name, uninstall := range map[string]func(*nodeRig, string) error{
		"node uninstall": func(r *nodeRig, dir string) error {
			_, err := r.node("uninstall", "--dir", dir)
			return err
		},
		"manager uninstall": func(r *nodeRig, dir string) error {
			r.out.Reset()
			return cmdUninstall(context.Background(), r.env, []string{"--dir", dir})
		},
	} {
		t.Run(name+" waits until the socket is quiet", func(t *testing.T) {
			r, dir, n := install(t)
			listener := listenOn(t, n.socket())
			onBootout(r, func() (string, error) {
				time.AfterFunc(slow, func() { _ = listener.Close() })
				return "", nil
			})
			if err := uninstall(r, dir); err != nil {
				t.Fatal(err)
			}
			mustContain(t, r.out.String(), "Stopped and removed the resident node")
			mustBeAbsent(t, n.file, n.socket())
		})
	}
	t.Run("launchd says the stop is still in progress", func(t *testing.T) {
		r, dir, n := install(t)
		listener := listenOn(t, n.socket())
		stopped := make(chan struct{})
		onBootout(r, func() (string, error) {
			time.AfterFunc(slow, func() {
				r.services.fail["launchctl print gui/501/"+n.service] = "Could not find service"
				_ = listener.Close()
				close(stopped)
			})
			return "Boot-out failed: 36: Operation now in progress", errors.New("exit status 36")
		})
		run := r.run
		r.run = func(ctx context.Context, name string, args ...string) (string, error) {
			if name == "launchctl" && args[0] == "print" {
				select {
				case <-stopped:
				default:
					return "gui/501/" + n.service + " = {", nil
				}
			}
			return run(ctx, name, args...)
		}
		mustContain(t, r.mustNode(t, "uninstall", "--dir", dir), "Stopped and removed the resident node")
		mustBeAbsent(t, n.file, n.socket())
	})
	t.Run("an interrupted wait keeps the socket", func(t *testing.T) {
		r, dir, n := install(t)
		listenOn(t, n.socket())
		ctx, cancel := context.WithCancel(context.Background())
		onBootout(r, func() (string, error) {
			time.AfterFunc(slow, cancel)
			return "", nil
		})
		r.out.Reset()
		if err := cmdNode(ctx, r.env, []string{"uninstall", "--dir", dir}); !errors.Is(err, context.Canceled) {
			t.Fatalf("an interrupted uninstall: %v", err)
		}
		mustContain(t, r.out.String(), "a resident node still answers on "+n.socket())
		if _, err := os.Lstat(n.socket()); err != nil {
			t.Fatalf("a node that still answers lost its socket: %v", err)
		}
	})
	t.Run("an interrupted stop keeps the service", func(t *testing.T) {
		r, dir, n := install(t)
		ctx, cancel := context.WithCancel(context.Background())
		r.services.fail["launchctl print"] = "interrupted"
		onBootout(r, func() (string, error) {
			cancel()
			return "Boot-out failed: 36: Operation now in progress", errors.New("exit status 36")
		})
		if err := cmdNode(ctx, r.env, []string{"uninstall", "--dir", dir}); err == nil || !fileExists(n.file) {
			t.Fatalf("an interrupted stop: %v, service file kept: %v", err, fileExists(n.file))
		}
	})
	t.Run("a service launchd had not loaded is only probed", func(t *testing.T) {
		r, dir, n := install(t)
		listenOn(t, n.socket())
		r.services.fail["launchctl bootout"] = "Boot-out failed: 3: No such process"
		r.services.fail["launchctl print"] = "Could not find service"
		began := time.Now()
		mustContain(t, r.mustNode(t, "uninstall", "--dir", dir), "was left running")
		if took := time.Since(began); took >= nodeStopWait {
			t.Fatalf("waited %s for a node this uninstall did not stop", took)
		}
	})
}

func TestResidentNodeHomeReadsAnEditedUnit(t *testing.T) {
	const home = "/srv/m one"
	for name, tc := range map[string]struct{ unit, home string }{
		"as written":                      {nodeUnit(nodeTarget{id: "m-1", home: home}), home},
		"more arguments":                  {"[Service]\nExecStart=\"/opt/personad\" node --attach --supervised\nEnvironment=\"PERSONA_HOME=/srv/m one\"\n", home},
		"arguments before --attach":       {"[Service]\nExecStart=/opt/personad node --supervised --attach\nEnvironment=\"PERSONA_HOME=/srv/m one\"\n", home},
		"no quotes":                       {"[Service]\nExecStart=/opt/personad node --attach\nEnvironment=PERSONA_HOME=/srv/m-1\n", "/srv/m-1"},
		"single quotes":                   {"[Service]\nExecStart=/opt/personad node --attach\nEnvironment='PERSONA_HOME=/srv/m one'\n", home},
		"several variables on one line":   {"[Service]\nExecStart=/opt/personad node --attach\nEnvironment=LANG=C \"PERSONA_HOME=/srv/m one\" TZ=UTC\n", home},
		"spaces around the equals sign":   {"[Service]\nExecStart = /opt/personad node --attach\nEnvironment = PERSONA_HOME=/srv/m-1 \r\n", "/srv/m-1"},
		"a path that is not UTF-8":        {"[Service]\nExecStart=/opt/personad node --attach\nEnvironment=\"PERSONA_HOME=/srv/\xff\"\n", "/srv/\xff"},
		"a longer word":                   {"[Service]\nExecStart=/opt/personad node --attachment\nEnvironment=PERSONA_HOME=/srv/m-1\n", ""},
		"a directory named node --attach": {"[Service]\nExecStart=/opt/personad manager run --dir \"/srv/node --attach\"\nEnvironment=PERSONA_HOME=/srv/m-1\n", ""},
		"another variable":                {"[Service]\nExecStart=/opt/personad node --attach\nEnvironment=OLD_PERSONA_HOME=/srv/m-1\n", ""},
		"a commented line":                {"[Service]\nExecStart=/opt/personad node --attach\n#Environment=PERSONA_HOME=/srv/m-1\n", ""},
		"a quote left open":               {"[Service]\nExecStart=/opt/personad node --attach\nEnvironment=\"PERSONA_HOME=/srv/m-1\n", ""},
	} {
		if got := residentNodeHome(tc.unit); got != tc.home {
			t.Errorf("%s: %q, want %q", name, got, tc.home)
		}
	}
}

func TestNodeCommandsManageAnEditedUnit(t *testing.T) {
	r := newNodeRig(t, "linux")
	dir := r.manager(t, "m-one", localMachine)
	r.mustNode(t, "install", "--dir", dir)
	n := r.managerNode(dir, "m-one")
	edited := strings.Replace(readTestFile(t, n.file), " node --attach\n", " node --attach --supervised\n", 1)
	edited = strings.Replace(edited, systemdEnvQuote("PERSONA_HOME="+dir), "PERSONA_HOME="+dir, 1)
	if strings.Contains(edited, `"PERSONA_HOME`) || !strings.Contains(edited, "--supervised") {
		t.Fatalf("the unit was not edited:\n%s", edited)
	}
	writeTestFile(t, n.file, edited)
	r.services.reply["systemctl --user is-active"] = "active\n"
	mustContain(t, r.mustNode(t, "status", "--dir", dir), n.service, "running")
	mustContain(t, r.mustNode(t, "install", "--dir", dir), "already installed")
	if err := r.refuseResidentNodeUnit("node-m-one"); !errors.Is(err, errNodeServiceConflict) {
		t.Fatalf("a manager named node-m-one may take the edited unit: %v", err)
	}
	mustContain(t, r.mustNode(t, "uninstall", "--dir", dir), "Stopped and removed")
	mustBeAbsent(t, n.file)
}

func TestNodeBuiltinLeftoversWithoutAService(t *testing.T) {
	for _, goos := range []string{"linux", "darwin"} {
		for _, action := range []string{"install", "uninstall"} {
			t.Run(goos+"/"+action, func(t *testing.T) {
				r := newNodeRig(t, goos)
				r.builtinProgram(t)
				n := r.builtinNode()
				backup := filepath.Join(n.home, "node-switch.backup")
				writeTestFile(t, backup, "an unfinished switch's old service")
				if goos == "linux" {
					writeTestFile(t, n.dropin(), "[Service]\nExecStart=\nExecStart=/opt/gone node --attach\n")
				}
				release, err := link.LockFile(filepath.Join(n.home, "node-switch.lock"), false)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := r.node(action, "--builtin"); !errors.Is(err, link.ErrLocked) || !fileExists(backup) || goos == "linux" && !fileExists(n.dropin()) {
					t.Fatalf("%s during a switch: %v", action, err)
				}
				mustBeAbsent(t, n.file)
				release()
				out := r.mustNode(t, action, "--builtin")
				mustBeAbsent(t, backup, n.file+".d")
				if action == "uninstall" {
					mustContain(t, out, "not installed")
				}
				if fileExists(n.file) != (action == "install") {
					t.Fatalf("after %s the service file exists: %v", action, fileExists(n.file))
				}
				release, err = link.LockFile(filepath.Join(n.home, "node-switch.lock"), false)
				if err != nil {
					t.Fatalf("%s kept the lock: %v", action, err)
				}
				release()
			})
		}
	}
	t.Run("a refused install leaves them", func(t *testing.T) {
		r := newNodeRig(t, "linux")
		backup := filepath.Join(r.builtinNode().home, "node-switch.backup")
		writeTestFile(t, backup, "an unfinished switch's old service")
		if _, err := r.node("install", "--builtin"); err == nil || !fileExists(backup) {
			t.Fatalf("without its program: %v", err)
		}
	})
	t.Run("a node run by hand keeps them", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("the resident node's socket is a Unix socket here")
		}
		r := newNodeRig(t, "linux")
		n := r.builtinNode()
		backup := filepath.Join(n.home, "node-switch.backup")
		writeTestFile(t, backup, "an unfinished switch's old service")
		listenOn(t, n.socket())
		mustContain(t, r.mustNode(t, "uninstall", "--builtin"), "not installed")
		if !fileExists(backup) {
			t.Fatal("the backup is gone while a node runs")
		}
	})
}

func TestNodeConflictIsNamedBeforeAFormerManagerService(t *testing.T) {
	r := newNodeRig(t, "linux")
	(&fakeDocker{}).wire(r.env)
	plain, named := r.manager(t, "foo", localMachine), r.manager(t, "node-foo", localMachine)
	r.mustNode(t, "install", "--dir", plain)
	writeTestFile(t, r.nodeServiceFile(compat.LegacyManagerUnit("node-foo")), serviceUnit("node-foo", "/opt/personad", named))
	for name, command := range map[string]func(context.Context, *env, []string) error{"install": cmdInstall, "uninstall": cmdUninstall} {
		if err := command(context.Background(), r.env, []string{"--dir", named}); !errors.Is(err, errNodeServiceConflict) {
			t.Errorf("manager %s: %v", name, err)
		}
	}
	mustContain(t, r.serviceState(context.Background(), "node-foo"), "belongs to another Persona service")
}

func TestNodeServiceFileFollowsXDGConfigHome(t *testing.T) {
	r := newNodeRig(t, "linux")
	r.getenv = func(name string) string { return map[string]string{"XDG_CONFIG_HOME": "/srv/config"}[name] }
	if file := r.builtinNode().file; file != filepath.Join("/srv/config", "systemd", "user", builtinNodeUnit) {
		t.Errorf("the unit is at %s", file)
	}
}

func TestManagerUninstallTakesItsNode(t *testing.T) {
	for _, goos := range []string{"linux", "darwin"} {
		t.Run(goos, func(t *testing.T) {
			r := newNodeRig(t, goos)
			r.builtinProgram(t)
			dir := r.manager(t, "m-one", localMachine)
			r.mustNode(t, "install", "--builtin")
			r.mustNode(t, "install", "--dir", dir)
			n := r.managerNode(dir, "m-one")
			writeTestFile(t, n.socket(), "")
			for range 2 {
				if err := cmdUninstall(context.Background(), r.env, []string{"--dir", dir}); err != nil {
					t.Fatal(err)
				}
				mustBeAbsent(t, n.file, n.socket())
			}
			r.out.Reset()
			if err := cmdUninstallBuiltin(context.Background(), r.env, []string{"--builtin"}); err != nil || !fileExists(r.builtinNode().file) {
				t.Fatalf("uninstall --builtin took the hub's resident node: %v", err)
			}
			mustContain(t, r.out.String(), "personad manager node uninstall --builtin")
		})
	}
}

func TestNodeStatus(t *testing.T) {
	for _, tc := range []struct{ goos, query, running, stopped string }{
		{"linux", "systemctl --user is-active", "active\n", "failed\n"},
		{"darwin", "launchctl print gui/501/com.persona.manager-node.m-one", "gui/501/x = {\n\tstate = running\n\tpid = 7\n}", "gui/501/x = {\n\tstate = spawn scheduled\n}"},
	} {
		t.Run(tc.goos, func(t *testing.T) {
			r := newNodeRig(t, tc.goos)
			dir := r.manager(t, "m-one", localMachine)
			service := r.managerNode(dir, "m-one").service
			check := func(want string) {
				t.Helper()
				mustContain(t, r.mustNode(t, "status", "--dir", dir), want)
				r.out.Reset()
				if err := cmdStatus(context.Background(), r.env, []string{"--dir", dir}); err != nil {
					t.Fatal(err)
				}
				mustContain(t, r.out.String(), "Resident node: "+want)
			}
			check("not installed (personad manager node install --dir " + dir + ")")
			r.mustNode(t, "install", "--dir", dir)
			r.services.reply[tc.query] = tc.running
			check(service + " running")
			r.services.reply[tc.query] = tc.stopped
			check(service + " stopped")
			delete(r.services.reply, tc.query)
			r.services.fail[tc.query] = "inactive\n"
			check(service + " stopped")
		})
	}
	r := newNodeRig(t, "linux")
	r.builtinStatus(context.Background(), true)
	mustContain(t, r.out.String(), "Resident node: not installed (personad manager node install --builtin)")
}

func TestNodeInstallSaysWhyItCannot(t *testing.T) {
	t.Run("another operating system", func(t *testing.T) {
		r := newNodeRig(t, "windows")
		dir := r.manager(t, "m-one", localMachine)
		for _, action := range []string{"install", "uninstall"} {
			if _, err := r.node(action, "--dir", dir); err == nil || !strings.Contains(err.Error(), "not on windows") {
				t.Fatalf("%s: %v", action, err)
			}
		}
		mustContain(t, r.mustNode(t, "status", "--dir", dir), "not installed on this operating system")
	})
	t.Run("no systemd user instance", func(t *testing.T) {
		r := newNodeRig(t, "linux")
		dir := r.manager(t, "m-one", localMachine)
		r.services.fail["systemctl --user show-environment"] = "Failed to connect to bus"
		if _, err := r.node("install", "--dir", dir); err == nil || !strings.Contains(err.Error(), "Failed to connect to bus") ||
			!strings.Contains(err.Error(), "PERSONA_HOME="+dir+" "+r.program+" node --attach") {
			t.Fatalf("install = %v", err)
		}
		r.look = func(string) (string, error) { return "", os.ErrNotExist }
		if _, err := r.node("install", "--dir", dir); err == nil || !strings.Contains(err.Error(), "In a container") {
			t.Fatalf("install = %v", err)
		}
		mustBeAbsent(t, filepath.Join(dir, "bin"), r.managerNode(dir, "m-one").file)

		byHand := "PERSONA_HOME=" + filepath.Join(r.home, ".persona") + " "
		if _, err := r.node("install", "--builtin"); err == nil || !strings.Contains(err.Error(), "In a container") ||
			!strings.Contains(err.Error(), byHand+r.program+" node --attach") {
			t.Fatalf("install --builtin without its program = %v", err)
		}
		exe := r.exe
		r.exe = func() (string, error) { return "", errors.New("unknown") }
		if _, err := r.node("install", "--builtin"); err == nil || !strings.Contains(err.Error(), byHand+"personad node --attach") {
			t.Fatalf("install --builtin with no known program = %v", err)
		}
		r.exe = exe
		program := r.builtinProgram(t)
		if _, err := r.node("install", "--builtin"); err == nil || !strings.Contains(err.Error(), byHand+program+" node --attach") {
			t.Fatalf("install --builtin with its program = %v", err)
		}
	})
	t.Run("a directory too long for a socket", func(t *testing.T) {
		r := newNodeRig(t, "linux")
		room := maxNodeSocketPath - len(filepath.Join(r.home, "x", "node-attach.sock")) + 1
		if room < 1 {
			t.Skip("the temporary directory is too long itself")
		}
		long := r.managerIn(t, filepath.Join(r.home, strings.Repeat("d", room+1)), "m-long", localMachine)
		if _, err := r.node("install", "--dir", long); err == nil || !strings.Contains(err.Error(), "is 104 bytes") || !strings.Contains(err.Error(), "103-byte") {
			t.Fatalf("a 104-byte socket path: %v", err)
		}
		mustBeAbsent(t, filepath.Join(long, "bin"), r.managerNode(long, "m-long").file)
		fits := r.managerIn(t, filepath.Join(r.home, strings.Repeat("d", room)), "m-fits", localMachine)
		if socket := r.managerNode(fits, "m-fits").socket(); len(socket) != 103 {
			t.Fatalf("%s is %d bytes", socket, len(socket))
		}
		r.mustNode(t, "install", "--dir", fits)
	})
	t.Run("arguments", func(t *testing.T) {
		r := newNodeRig(t, "linux")
		for _, args := range [][]string{nil, {"start"}, {"install", "--builtin", "--dir", "/x"}, {"status", "extra"}, {"status", "--json"}} {
			if _, err := r.node(args...); !errors.Is(err, errUsage) {
				t.Errorf("node %v = %v", args, err)
			}
		}
		if _, err := r.node("install"); err == nil || !strings.Contains(err.Error(), "personad manager node install --builtin") {
			t.Errorf("no manager to pick: %v", err)
		}
		if err := Main(context.Background(), update.Build{}, []string{"node", "-h"}, io.Discard); err != nil {
			t.Errorf("node -h = %v", err)
		}
	})
}

func TestNodeInstallHints(t *testing.T) {
	const unused = "lists no computer of kind local"
	for name, tc := range map[string]struct {
		machines string
		hint     bool
	}{
		"local":              {localMachine, false},
		"only other kinds":   {`[{"id": "box", "kind": "link"}, {"id": "far", "kind": "ssh"}]`, true},
		"none":               {"[]", true},
		"not taken over yet": {"", true},
	} {
		t.Run(name, func(t *testing.T) {
			r := newNodeRig(t, "linux")
			out := r.mustNode(t, "install", "--dir", r.manager(t, "m-one", tc.machines))
			if strings.Contains(out, unused) != tc.hint || strings.Contains(out, "Linger is off") {
				t.Fatalf("hint %v:\n%s", tc.hint, out)
			}
		})
	}
	for name, tc := range map[string]struct {
		hub  string
		hint bool
	}{
		"hub without a list": {`{}`, false},
		"hub with local":     {`{"machines": ` + localMachine + `}`, false},
		"hub without local":  {`{"machines": [{"id": "box", "kind": "link"}]}`, true},
	} {
		t.Run(name, func(t *testing.T) {
			r := newNodeRig(t, "linux")
			r.builtinProgram(t)
			writeTestFile(t, filepath.Join(r.home, ".persona", "hub.json"), tc.hub)
			if out := r.mustNode(t, "install", "--builtin"); strings.Contains(out, unused) != tc.hint {
				t.Fatalf("hint %v:\n%s", tc.hint, out)
			}
		})
	}
	r := newNodeRig(t, "linux")
	r.user = "nobody-lingers-here"
	mustContain(t, r.mustNode(t, "install", "--dir", r.manager(t, "m-one", localMachine)), "Linger is off", "enable-linger nobody-lingers-here")
}

func TestNodeCommandSpeaksTheTerminalLanguage(t *testing.T) {
	for lang, want := range map[i18n.Lang][2]string{
		i18n.En:     {"Installed: the resident node runs as", "Resident node: "},
		i18n.ZhHans: {"装好了：常驻 node", "常驻 node："},
		i18n.Ja:     {"インストールしました。常駐ノード", "常駐ノード："},
	} {
		t.Run(string(lang), func(t *testing.T) {
			r := newNodeRig(t, "linux")
			r.lang = lang
			dir := r.manager(t, "m-one", localMachine)
			mustContain(t, r.mustNode(t, "install", "--dir", dir), want[0])
			r.out.Reset()
			if err := cmdStatus(context.Background(), r.env, []string{"--dir", dir}); err != nil {
				t.Fatal(err)
			}
			mustContain(t, r.out.String(), want[1])
			mustContain(t, Usage(lang), "personad manager node install|uninstall|status [--builtin | --dir ")
		})
	}
}
