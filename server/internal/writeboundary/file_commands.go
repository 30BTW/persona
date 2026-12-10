package writeboundary

import (
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/lazyre"
)

func (c *shellCheck) fileCommand(command string, args []shellWord, state *shellState) {
	if command == "sed" {
		c.sed(args, state)
		return
	}
	short, long := fileCommandOptions(command)
	paths, ok := fileOperands(args, short, long)
	if !ok {
		c.refuse("unverified shell file command", command)
		return
	}
	switch command {
	case "mv", "cp":
		c.transfer(command, args, paths, state)
	default:
		for _, path := range paths {
			c.writeTarget(state, path, command == "mkdir", command == "tee")
		}
	}
}

func fileCommandOptions(command string) (short string, long []string) {
	switch command {
	case "tee":
		return "ai", []string{"--append", "--ignore-interrupts"}
	case "touch":
		return "amc", []string{"--no-create"}
	case "mkdir":
		return "pv", []string{"--parents", "--verbose"}
	case "rm":
		return "fdiIrRv", []string{"--force", "--recursive", "--interactive", "--verbose", "--one-file-system", "--preserve-root"}
	case "rmdir":
		return "v", []string{"--verbose", "--ignore-fail-on-non-empty"}
	case "cp":
		return "aPfinprRv", []string{"--archive", "--force", "--interactive", "--no-clobber", "--recursive", "--verbose"}
	case "mv":
		return "finv", []string{"--force", "--interactive", "--no-clobber", "--verbose"}
	default:
		return "", nil
	}
}

// fileOperands handles options with no arguments and never ignores unknown flags that can change an operation's target.
func fileOperands(args []shellWord, short string, long []string) ([]shellWord, bool) {
	return fileOperandsWithShortArgs(args, short, "", long)
}

// fileOperandsWithShortArgs additionally accepts valued short options in valuedShort
// (either attached, e.g. -k2,2n / -t: / -L2, or consuming the next argument).
func fileOperandsWithShortArgs(args []shellWord, short, valuedShort string, long []string) ([]shellWord, bool) {
	var paths []shellWord
	options := true
	for i := 0; i < len(args); i++ {
		word := args[i]
		if word.dynamic {
			return nil, false
		}
		if options && strings.HasPrefix(word.text, "-") && word.text != "-" {
			if word.text == "--" {
				options = false
			} else if strings.HasPrefix(word.text, "--") {
				if !slices.Contains(long, word.text) {
					return nil, false
				}
			} else {
				flags := word.text[1:]
				for j := 0; j < len(flags); j++ {
					ch := flags[j]
					if strings.IndexByte(short, ch) >= 0 {
						continue
					}
					if strings.IndexByte(valuedShort, ch) >= 0 {
						if j+1 == len(flags) {
							if i+1 >= len(args) || args[i+1].dynamic {
								return nil, false
							}
							i++
						}
						break
					}
					return nil, false
				}
			}
		} else {
			paths = append(paths, word)
		}
	}
	return paths, true
}

func cpRecursive(args []shellWord) bool {
	for _, arg := range args {
		if arg.text == "--" {
			break
		}
		if arg.text == "--recursive" || arg.text == "--archive" {
			return true
		}
		if strings.HasPrefix(arg.text, "-") && !strings.HasPrefix(arg.text, "--") && strings.ContainsAny(arg.text[1:], "rRa") {
			return true
		}
	}
	return false
}

func (c *shellCheck) existingTreeSafe(root string) bool {
	info, err := os.Lstat(root)
	if err != nil {
		return os.IsNotExist(err)
	}
	if !info.IsDir() {
		return true
	}
	const maxEntries = 1024
	count := 0
	safe := true
	err = filepath.WalkDir(root, func(p string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			safe = false
			return filepath.SkipAll
		}
		count++
		if count > maxEntries {
			safe = false
			return filepath.SkipAll
		}
		if d.Type()&os.ModeSymlink != 0 {
			if _, ok := c.writablePath(filepath.Dir(p), p, false); !ok {
				safe = false
				return filepath.SkipAll
			}
			return nil
		}
		if !d.IsDir() {
			info, infoErr := d.Info()
			if infoErr != nil || !info.Mode().IsRegular() || !singleFileLink(info) {
				safe = false
				return filepath.SkipAll
			}
		}
		return nil
	})
	return err == nil && safe
}

func (c *shellCheck) transfer(command string, args, paths []shellWord, state *shellState) {
	if len(paths) < 2 {
		c.refuse("unverified shell file command", command)
		return
	}
	recursive := command == "cp" && cpRecursive(args)
	target := paths[len(paths)-1]
	for _, cwd := range state.cwds {
		dir, ok := c.writablePath(cwd, target.text, true)
		if !ok {
			c.refuse("shell write outside writable roots", target.text)
			return
		}
		info, err := os.Stat(dir)
		isDir := err == nil && info.IsDir()
		for _, source := range paths[:len(paths)-1] {
			if command == "mv" {
				c.writeTarget(state, source, false, false)
			}
			if isDir {
				if recursive && len(source.text) > 0 && os.IsPathSeparator(source.text[len(source.text)-1]) && !c.existingTreeSafe(dir) {
					c.refuse("shell write outside writable roots", target.text)
					return
				}
				dest := dir + string(filepath.Separator) + filepath.Base(source.text)
				resolved, ok := c.writablePath(cwd, dest, false)
				if !ok || (recursive && !c.existingTreeSafe(resolved)) {
					c.refuse("shell write outside writable roots", dest)
					return
				}
			} else {
				resolved, ok := c.writablePath(cwd, target.text, false)
				if !ok || (recursive && !c.existingTreeSafe(resolved)) {
					c.refuse("shell write outside writable roots", target.text)
					return
				}
			}
		}
	}
}

// Restrict scripts to printing, deleting or quitting on addressed lines, and slash-delimited substitution without
// e/w flags. Sed's read/write/execute language is distinct from the outer shell AST.
var inertSedScript = lazyre.New(`^(?:[0-9$]+(?:,[0-9$]+)?[ \t]*)?(?:[pqd]|s/(?:[^/\\\n]|\\.)*/(?:[^/\\\n]|\\.)*/[gIp0-9]*)$`)

func (c *shellCheck) sed(args []shellWord, state *shellState) {
	var scripts, paths []shellWord
	inPlace, options := false, true
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg.dynamic {
			c.refuse("unverified sed arguments", "sed")
			return
		}
		if options {
			switch {
			case arg.text == "--":
				options = false
				continue
			case arg.text == "-n" || arg.text == "-E" || arg.text == "-r" || arg.text == "-u":
				continue
			case arg.text == "-e" || arg.text == "--expression":
				i++
				if i < len(args) {
					scripts = append(scripts, args[i])
				}
				continue
			case strings.HasPrefix(arg.text, "-i") || arg.text == "--in-place":
				inPlace = true
				// BSD sed may take a separate empty backup suffix. Only the empty suffix has no second write path.
				if arg.text == "-i" && i+1 < len(args) && args[i+1].text == "" && !args[i+1].dynamic {
					i++
				} else if arg.text != "-i" && arg.text != "--in-place" {
					c.refuse("unverified sed backup path", "sed "+arg.text)
					return
				}
				continue
			case strings.HasPrefix(arg.text, "-"):
				c.refuse("unverified sed arguments", "sed "+arg.text)
				return
			}
		}
		if len(scripts) == 0 {
			scripts = append(scripts, arg)
			options = false
		} else {
			paths = append(paths, arg)
		}
	}
	if len(scripts) == 0 || slices.ContainsFunc(scripts, func(script shellWord) bool {
		return script.dynamic || !inertSedScript.MatchString(script.text)
	}) {
		c.refuse("unverified sed script", "sed")
		return
	}
	if inPlace {
		for _, target := range paths {
			c.writeTarget(state, target, false, false)
		}
	}
}
