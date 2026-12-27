package codexhooks

import (
	"encoding/json"
	"log"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdiscovery"
	"github.com/nwverse/persona/server/internal/nodeclient"
)

// Handler is one entry in a Codex hook group's "hooks" list. Field order is the
// alphabetical key order encoding/json produced for the historical map literal
// (async, command, timeout, type), so hooks.json bytes stay identical.
type Handler = handler

type handler struct {
	Async   bool   `json:"async"`
	Command string `json:"command"`
	Timeout int    `json:"timeout"`
	Type    string `json:"type"`
}

func handlerBinary(path string) bool {
	name := strings.TrimSuffix(strings.ToLower(codexdiscovery.CrossBaseName(path)), ".exe")
	name = strings.TrimSuffix(name, ".cmd")
	return Binary(name) || name == "persona-codex-hook"
}

// IsPersonaHook reports whether raw is a Persona-owned Codex hook handler: the
// current "codex-hook" subcommand or the legacy "hook --codex" spelling.
func IsPersonaHook(raw json.RawMessage) bool {
	var hook struct{ Command string }
	if json.Unmarshal(raw, &hook) != nil {
		return false
	}
	words := shellWords(hook.Command)
	if len(words) > 0 && (words[0] == "exec" || words[0] == "&") {
		words = words[1:]
	}
	if len(words) < 2 || !handlerBinary(words[0]) {
		return false
	}
	if words[1] == Command {
		return true
	}
	// Also clean up older entries written like the other Persona hook commands.
	if words[1] != "hook" {
		return false
	}
	args := words[2:]
	if len(args) >= 2 && args[0] == nodeclient.HomeFlag {
		args = args[2:]
	}
	return len(args) > 0 && args[0] == "--codex"
}

// InstallHooks adds/updates Persona's hook groups in the hooks.json file at path
// and reports whether it changed. launcher is StableCommand's; handlers that all
// run the installed node keep their command (registeredCommand). The ordered
// object keeps matcher before hooks and every pre-existing key/order.
func InstallHooks(path, launcher string) (bool, error) {
	return EditSettings(path, true, func(top *JSONObject) (bool, error) {
		original, _ := top.Get("hooks")
		events, err := HooksMember(top, true)
		if err != nil {
			return false, err
		}
		if owner, held := runningOtherOwner(*events, commandDir(launcher, runtime.GOOS)); held {
			log.Printf("codex hooks (%s): left unchanged; the node using data directory %s is running", filepath.Dir(path), owner)
			return false, nil
		}
		command := registeredCommand(*events, launcher)
		wanted := make(map[string]json.RawMessage, len(Events))
		for _, event := range Events {
			var group JSONObject
			if event == EventPreTool || event == EventPostTool {
				group.Set("matcher", EventQuestion)
			}
			timeout := 5
			if event == EventInterrupt {
				timeout = 3
			}
			group.Set("hooks", []Handler{{Async: true, Command: command, Timeout: timeout, Type: "command"}})
			want, _ := MarshalPlain(group)
			wanted[event] = want
		}
		var updatedEvents JSONObject
		for _, event := range *events {
			want := wanted[event.Key]
			delete(wanted, event.Key)
			var groups []json.RawMessage
			if json.Unmarshal(event.Val, &groups) != nil {
				updatedEvents = append(updatedEvents, event)
				continue
			}
			clean := ReplaceHookGroups(groups, want)
			if want != nil || len(clean) != 0 {
				updatedEvents.Set(event.Key, clean)
			} else if len(groups) == 0 {
				updatedEvents = append(updatedEvents, event)
			}
		}
		for _, event := range Events {
			if raw := wanted[event]; raw != nil {
				updatedEvents.Set(event, []json.RawMessage{raw})
			}
		}
		updated, err := MarshalPlain(updatedEvents)
		if err != nil || SameGroups([]json.RawMessage{original}, []json.RawMessage{updated}) {
			return false, err
		}
		top.Set("hooks", json.RawMessage(updated))
		return true, nil
	})
}

// personaHookCommands returns the command of every Persona handler in events, in file order.
func personaHookCommands(events JSONObject) []string {
	var commands []string
	for _, event := range events {
		var groups []json.RawMessage
		_ = json.Unmarshal(event.Val, &groups) // What can't be read has no handler to keep.
		for _, raw := range groups {
			var group JSONObject // Exact keys, as ReplaceHookGroups reads them.
			_ = json.Unmarshal(raw, &group)
			entries, _ := group.Get("hooks")
			var handlers []json.RawMessage
			_ = json.Unmarshal(entries, &handlers)
			for _, raw := range handlers {
				if !IsPersonaHook(raw) {
					continue
				}
				var hook struct{ Command string }
				_ = json.Unmarshal(raw, &hook)
				commands = append(commands, hook.Command)
			}
		}
	}
	return commands
}

// runningOtherOwner reports whether every Persona handler names one absolute data directory
// other than ownDir and a node accepts a socket there. Mixed or unreadable directories return
// false, so the install takes over exactly as before.
func runningOtherOwner(events JSONObject, ownDir string) (string, bool) {
	if !filepath.IsAbs(ownDir) {
		return "", false
	}
	var owner string
	for _, command := range personaHookCommands(events) {
		dir := commandDir(command, runtime.GOOS)
		if !filepath.IsAbs(dir) {
			return "", false
		}
		if localpath.SameDir(dir, ownDir) {
			return "", false
		}
		if owner == "" {
			owner = dir
		} else if !localpath.SameDir(dir, owner) {
			return "", false
		}
	}
	if owner == "" || !nodeclient.NodeListeningIn(owner) {
		return "", false
	}
	return owner, true
}

// registeredCommand is the command Persona's handlers in events get: the one they all have when it runs the installed
// node, else launcher. Both are the same in every version, and Codex keys the owner's trust on the command's text, so
// moving from one to the other would only make Codex ask for a new review (#39963).
func registeredCommand(events JSONObject, launcher string) string {
	commands := personaHookCommands(events)
	if commands = slices.Compact(commands); len(commands) == 1 && runsInstalledNode(commands[0], launcher) {
		return commands[0]
	}
	return launcher
}

// runsInstalledNode reports whether command, a Persona hook's, is exactly what CommandLine writes for the installed node
// of launcher's data directory, in any spelling of that directory. The hook cleans the path it is given, so one with a
// link/.. in it can lead there to another directory. A missing node binary never matches.
func runsInstalledNode(command, launcher string) bool {
	dir := commandDir(command, runtime.GOOS)
	return filepath.IsAbs(dir) && dir == filepath.Clean(dir) &&
		localpath.SameDir(dir, commandDir(launcher, runtime.GOOS)) && command == CommandLine(dir, "")
}

// commandDir is the data directory at the end of a command CommandLineFor or StableCommand wrote for goos. The Windows
// quotes have no escapes: shellWords would take a backslash off a UNC path.
func commandDir(command, goos string) string {
	if goos == "windows" {
		_, dir, _ := strings.Cut(command, `" `+Command+" "+nodeclient.HomeFlag+` "`)
		return strings.TrimSuffix(dir, `"`)
	}
	words := shellWords(command)
	if len(words) == 0 {
		return ""
	}
	return words[len(words)-1]
}

// ReplaceHookGroups removes Persona handlers from groups and appends want (the
// canonical group) when it is non-nil. A group reduced to nothing is dropped by
// the caller unless want takes its place.
func ReplaceHookGroups(groups []json.RawMessage, want json.RawMessage) []json.RawMessage {
	clean := make([]json.RawMessage, 0, len(groups))
	for _, raw := range groups {
		var group JSONObject
		_ = json.Unmarshal(raw, &group)
		entries, _ := group.Get("hooks")
		var handlers []json.RawMessage
		if json.Unmarshal(entries, &handlers) == nil {
			kept := slices.DeleteFunc(handlers, IsPersonaHook)
			if len(kept) != len(handlers) {
				_, matcher := group.Get("matcher")
				if len(kept) == 0 && (len(group) == 1 || len(group) == 2 && matcher) {
					if want != nil {
						clean, want = append(clean, want), nil
					}
					continue
				}
				group.Set("hooks", kept)
				raw, _ = MarshalPlain(group)
			}
		}
		clean = append(clean, raw)
	}
	if want != nil {
		clean = append(clean, want)
	}
	return clean
}
