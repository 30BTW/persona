package codexstart

import "path/filepath"

// stockLauncher is Codex's own command, which is a launcher of its own name.
const stockLauncher = "codex"

// RestoreLauncher is the command that names launcher name in a pane's saved resume command, quoted by q. words is what
// discovery knows it as and managed is the command that runs it when Persona manages it, "" when it does not. It keeps
// alias credentials out of the saved command.
func RestoreLauncher(name string, words []string, managed string, q func(string) string) string {
	switch {
	case len(words) == 0 && managed != "":
		return managed
	case len(words) == 0 && name == stockLauncher:
		return stockLauncher // codex-start resolves the stock CLI even before discovery
	case name == stockLauncher && len(words) == 1 && (words[0] == stockLauncher || filepath.IsAbs(words[0])):
		return q(words[0])
	}
	// Rediscover custom launcher words in the marked shell on restore.
	return "--launcher " + q(name)
}

// RestoredLauncher is the words launcher name runs, by the launchers the restoring shell knows; nil when it knows none.
func RestoredLauncher(name string, launchers map[string][]string) []string {
	if words := launchers[name]; len(words) > 0 {
		return words
	}
	if name == stockLauncher {
		return []string{stockLauncher}
	}
	return nil
}
