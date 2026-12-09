package shellread

import "strings"

// plainReaders only read and print to standard output (cd only changes where later commands read), whatever their
// arguments are.
var plainReaders = map[string]bool{
	"basename": true, "cat": true, "cd": true, "cksum": true, "cmp": true, "column": true, "comm": true, "cut": true,
	"df": true, "diff": true, "dirname": true, "du": true, "echo": true, "egrep": true, "expand": true, "fgrep": true,
	"fold": true, "grep": true, "head": true, "hexdump": true, "id": true, "jq": true, "ls": true, "md5": true,
	"md5sum": true, "nl": true, "od": true, "paste": true, "printenv": true, "pwd": true, "readlink": true,
	"realpath": true, "rev": true, "sha1sum": true, "sha256sum": true, "sha512sum": true, "shasum": true, "stat": true,
	"strings": true, "tail": true, "tr": true, "type": true, "uname": true, "unexpand": true, "uptime": true, "wc": true,
	"whereis": true, "which": true, "whoami": true,
}

// findWrites are the find primaries that delete, write a file or run a program.
var findWrites = map[string]bool{
	"-delete": true, "-exec": true, "-execdir": true, "-ok": true, "-okdir": true,
	"-fprint": true, "-fprint0": true, "-fprintf": true, "-fls": true,
}

// programReads reports whether running name with args only reads. A name with a path could be any program.
func programReads(name string, args []string) bool {
	if name == "" || strings.ContainsAny(name, `/\`) {
		return false
	}
	if plainReaders[name] {
		return true
	}
	switch name {
	case "find":
		for _, a := range args {
			if findWrites[a] {
				return false
			}
		}
		return true
	case "sort":
		// -o FILE and --output write; --compress-program runs a program.
		return shortOptionsAvoid(args, 'o', "kStTo") && !anyLongOption(args, "--output", "--compress-program")
	case "rg":
		// --pre and --hostname-bin run a program (ripgrep takes no abbreviations).
		for _, a := range args {
			flag, _, _ := strings.Cut(a, "=")
			if flag == "--pre" || flag == "--hostname-bin" {
				return false
			}
		}
		return true
	case "file":
		return shortOptionsAvoid(args, 'C', "eFfmP") && !anyLongOption(args, "--compile")
	case "tree":
		// -o FILE writes; -R writes an index file into every directory.
		return shortOptionsAvoid(args, 'o', "") && shortOptionsAvoid(args, 'R', "") && !anyLongOption(args, "--output")
	case "uniq":
		return uniqReads(args)
	case "printf":
		return len(args) == 0 || !strings.HasPrefix(args[0], "-v") // the builtin's -v assigns a variable
	case "date":
		return dateReads(args)
	case "hostname":
		// Any operand or -F sets the name.
		return len(args) == 0 || len(args) == 1 && (args[0] == "-s" || args[0] == "-f" || args[0] == "--short" || args[0] == "--fqdn")
	case "env":
		return len(args) == 0 // with arguments it runs a program
	case "command":
		return len(args) > 1 && (args[0] == "-v" || args[0] == "-V") // without -v it runs one
	}
	return false
}

// shortOptionsAvoid reports whether no short option cluster in args holds option letter bad. A letter in valued takes
// a value, so the rest of its cluster is that value, not more options.
func shortOptionsAvoid(args []string, bad byte, valued string) bool {
	for _, a := range args {
		if len(a) < 2 || a[0] != '-' || a[1] == '-' {
			continue
		}
		for i := 1; i < len(a); i++ {
			if a[i] == bad {
				return false
			}
			if strings.IndexByte(valued, a[i]) >= 0 {
				break
			}
		}
	}
	return true
}

// anyLongOption reports whether args hold one of the long options, spelled out or abbreviated as getopt_long accepts
// (any prefix of at least three characters, `--o` for `--output`), with or without `=value`.
func anyLongOption(args []string, options ...string) bool {
	for _, a := range args {
		if !strings.HasPrefix(a, "--") {
			continue
		}
		flag, _, _ := strings.Cut(a, "=")
		for _, o := range options {
			if len(flag) >= 3 && strings.HasPrefix(o, flag) {
				return true
			}
		}
	}
	return false
}

// uniqReads allows at most one operand: uniq writes its second operand.
func uniqReads(args []string) bool {
	operands := 0
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--":
			operands += len(args) - i - 1
			i = len(args)
		case a == "-f" || a == "-s" || a == "-w":
			i++ // its value
		case strings.HasPrefix(a, "--") && !strings.Contains(a, "="):
			if anyLongOption([]string{a}, "--skip-fields", "--skip-chars", "--check-chars") {
				return false // a value may follow as the next word
			}
		case strings.HasPrefix(a, "-") && a != "-":
		default:
			operands++
		}
	}
	return operands <= 1
}

// dateReads allows only output formats and options that change how the date is printed: an operand, -s or --set
// sets the clock, and BSD's -d and -f differ from GNU's.
func dateReads(args []string) bool {
	for _, a := range args {
		switch {
		case strings.HasPrefix(a, "+"), a == "-u", a == "-R", a == "--utc", a == "--universal", a == "--rfc-email",
			strings.HasPrefix(a, "-I"), strings.HasPrefix(a, "--iso-8601"), strings.HasPrefix(a, "--rfc-3339="):
		default:
			return false
		}
	}
	return true
}
