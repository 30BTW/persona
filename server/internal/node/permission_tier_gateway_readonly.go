package node

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/node/larkgateport"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/shellread"
	"mvdan.cc/sh/v3/syntax"
)

// ---- Pass 2 Stage B: Per-argument strict read-only allowlist proof ----

var (
	gwCmdNameRe = lazyre.New(`^[A-Za-z0-9._-]+$`)
	gwDigitsRe  = lazyre.New(`^[0-9]+$`)
)

func (g *permissionTierGateway) proveReadOnlySegment(call *syntax.CallExpr, isPipedStage bool, req gatewayRequest, enforceOp bool) *gatewayFinding {
	redactedTrigger := redactNodeTrigger(call, req.config.Gates)
	if call == nil || len(call.Assigns) != 0 || len(call.Args) == 0 {
		return &gatewayFinding{
			reasonCode:     reasonCodeAssignFuncOrExpansion,
			humanReason:    "Command segment contains assignments or no executable command.",
			triggerSegment: redactedTrigger,
			targetResource: "bash:segment",
			rollbackHint:   rollbackHintUnprovenReadOnlySplit,
		}
	}

	words, allLiteral := literalOnlyWords(call.Args)
	if !allLiteral || len(words) == 0 {
		return &gatewayFinding{
			reasonCode:     reasonCodeUnallowlistedCmdOrArg,
			humanReason:    "Command arguments contain unallowlisted shell metacharacters, unquoted globs/braces, or unsafe escapes.",
			triggerSegment: redactedTrigger,
			targetResource: "bash:arguments",
			rollbackHint:   rollbackHintUnprovenReadOnlySplit,
		}
	}

	// Optional static `timeout <duration>` wrapper.
	if words[0] == "timeout" && gateOf(req.config.Gates, "timeout") < 0 {
		if len(words) < 3 || !timeoutArg.MatchString(words[1]) {
			return &gatewayFinding{
				reasonCode:     reasonCodeUnallowlistedCmdOrArg,
				humanReason:    "timeout wrapper must supply a static numeric duration and target command.",
				triggerSegment: "timeout [args redacted]",
				targetResource: "command:timeout",
				rollbackHint:   rollbackHintUnprovenReadOnlySplit,
			}
		}
		words = words[2:]
	}

	cmd := words[0]
	args := words[1:]
	if cmd == "" || strings.Contains(cmd, "/") || strings.Contains(cmd, `\`) || strings.HasPrefix(cmd, "=") {
		return &gatewayFinding{
			reasonCode:     reasonCodeUnallowlistedCmdOrArg,
			humanReason:    "Executable must be a bare allowlisted command name without path prefixes.",
			triggerSegment: filepath.Base(cmd) + " [args redacted]",
			targetResource: "command:path_prefixed",
			rollbackHint:   rollbackHintUnprovenReadOnlySplit,
		}
	}

	if isPipedStage && !gwReadOnlyPipeStages[cmd] {
		return &gatewayFinding{
			reasonCode:     reasonCodeNonReadOnlyPipeStage,
			humanReason:    fmt.Sprintf("Pipeline stage %q is not in the strict read-only pipe filter allowlist.", cmd),
			triggerSegment: cmd + " [args redacted]",
			targetResource: "pipe:" + cmd,
			rollbackHint:   rollbackHintUnprovenReadOnlySplit,
		}
	}

	// 1. Configured command gate (Usage or rule-allowed static GET/HEAD).
	if gateIdx := gateOf(req.config.Gates, cmd); gateIdx >= 0 {
		gate := req.config.Gates[gateIdx]
		if gateUsageRequested(args) {
			if req.hasManagedWrapper != nil && !req.hasManagedWrapper(gate) {
				return &gatewayFinding{
					reasonCode:     reasonCodeUnallowlistedCmdOrArg,
					humanReason:    fmt.Sprintf("Command gate %q does not have a verified managed usage wrapper.", gate.Command),
					triggerSegment: fmt.Sprintf("%s %s", gate.Command, args[0]),
					targetResource: "gate:" + gate.Command,
					rollbackHint:   rollbackHintUnprovenReadOnlySplit,
				}
			}
			return nil
		}
		if proveGateReadOnlyArgs(gate, gateIdx, args, req, func(int) bool { return allLiteral }) {
			return nil
		}
		return &gatewayFinding{
			reasonCode:     reasonCodeUnknownSubcommand,
			humanReason:    fmt.Sprintf("Command gate %q arguments are not a proven read-only usage or rule-allowed GET/HEAD call.", gate.Command),
			triggerSegment: fmt.Sprintf("%s [args redacted]", gate.Command),
			targetResource: "gate:" + gate.Command,
			rollbackHint:   rollbackHintUnprovenReadOnlySplit,
		}
	}

	// 2. lark-cli read-only commands.
	if cmd == "lark-cli" {
		if proveLarkCLIReadOnlyArgs(args, req, false) == "" {
			return nil
		}
		return &gatewayFinding{
			reasonCode:     reasonCodeUnallowlistedCmdOrArg,
			humanReason:    "lark-cli arguments could not be statically proven read-only.",
			triggerSegment: redactLarkCLISubcommand(args),
			targetResource: "cli:lark-cli",
			rollbackHint:   rollbackHintUnprovenReadOnlySplit,
		}
	}

	// 3. Built-in strict per-argument read-only allowlist.
	// Note: cat, head, tail, grep, wc, and jq are strictly restricted to pure
	// piped stdin filters (isPipedStage == true AND zero file operands) so Tier 0
	// can never silently read arbitrary local files such as `.env` or `~/.config`.
	switch cmd {
	case "op":
		if len(args) == 1 && isAllowedOpSubcommand(args[0]) {
			return nil
		}
		if enforceOp {
			return &gatewayFinding{
				reasonCode:     reasonCodeHardDenyOpSecret,
				humanReason:    "Only read-only op metadata subcommands (--version, -v, version, whoami) are allowed.",
				triggerSegment: "op [args redacted]",
				targetResource: "cli:op",
				rollbackHint:   rollbackHintUnprovenReadOnlySplit,
			}
		}
		return failArgProof(cmd, "op arguments are restricted to --version, -v, version, or whoami.")
	case "which":
		if proveWhichArgs(args) {
			return nil
		}
		return failArgProof(cmd, "which only permits optional -a and static command names.")
	case "command":
		if proveCommandVArgs(args) {
			return nil
		}
		return failArgProof(cmd, "command only permits lookup flags (`-v`/`-V`, optional `-p`) with static command names.")
	case "ls":
		if proveLSArgs(args) {
			return nil
		}
		return failArgProof(cmd, "ls arguments contain an unallowlisted option, recursive traversal, or sensitive path.")
	case "find":
		if proveFindArgs(args) {
			return nil
		}
		return failArgProof(cmd, "find only permits strict read-only predicates (-maxdepth, -mindepth, -type f|d|l, -name, -iname, -path, -print, -print0) on non-sensitive paths.")
	case "ps":
		if provePsArgs(args) {
			return nil
		}
		return failArgProof(cmd, "ps arguments are outside the strict read-only allowlist (environment dump flags such as `e` are forbidden).")
	case "head":
		if isPipedStage && proveStdinHeadTailArgs(args, false) {
			return nil
		}
		return failArgProof(cmd, "head is allowed in Tier 0 only as a piped stdin filter with no file operands.")
	case "tail":
		if isPipedStage && proveStdinHeadTailArgs(args, true) {
			return nil
		}
		return failArgProof(cmd, "tail is allowed in Tier 0 only as a piped stdin filter with no file operands and no -f/-F follow flags.")
	case "jq":
		if isPipedStage && proveStdinJqArgs(args) {
			return nil
		}
		return failArgProof(cmd, "jq is allowed in Tier 0 only as a piped stdin filter with no file operands and safe static expressions.")
	case "cat":
		if isPipedStage && proveStdinCatArgs(args) {
			return nil
		}
		return failArgProof(cmd, "cat is allowed in Tier 0 only as a piped stdin passthrough with no file operands.")
	case "grep":
		if isPipedStage && proveStdinGrepArgs(args) {
			return nil
		}
		return failArgProof(cmd, "grep is allowed in Tier 0 only as a non-recursive piped stdin filter with no file operands.")
	case "wc":
		if isPipedStage && proveStdinWCArgs(args) {
			return nil
		}
		return failArgProof(cmd, "wc is allowed in Tier 0 only as a piped stdin counter with no file operands.")
	}

	return failArgProof(cmd, fmt.Sprintf("Command %q is not in the Tier 0 strict read-only allowlist.", cmd))
}

func failArgProof(cmd, reason string) *gatewayFinding {
	return &gatewayFinding{
		reasonCode:     reasonCodeUnallowlistedCmdOrArg,
		humanReason:    reason,
		triggerSegment: cmd + " [args redacted]",
		targetResource: "command:" + cmd,
		rollbackHint:   rollbackHintUnprovenReadOnlySplit,
	}
}

func proveGateReadOnlyArgs(gate proto.CommandGate, gateIdx int, args []string, req gatewayRequest, literal func(int) bool) bool {
	if !larkgateport.LocalQuery(gate.Command, args, nil, literal) && !staticGateRequest(args) {
		return false
	}
	c, deny, ok := parseGateCall(gate, args, nil, nil, req.cwd, literal)
	if !ok || deny != "" || c.fileBody || c.queryUnknown || c.dataInQuery {
		return false
	}
	c.Gate = gateIdx
	return larkCallRead(req.config.Gates, c) && larkDecision(req.config, c) == "allow" && larkCallCanBypass(req.config.Gates, c)
}

func staticGateRequest(args []string) bool {
	if len(args) < 2 {
		return false
	}
	method := strings.ToUpper(args[0])
	if method != "GET" && method != "HEAD" {
		return false
	}
	if !strings.HasPrefix(args[1], "/") {
		return false
	}
	for i := 2; i < len(args); i++ {
		arg := args[i]
		if _, bad := forbiddenCurlFlag(arg); bad {
			return false
		}
		key, val, inline := strings.Cut(arg, "=")
		switch key {
		case "-s", "--silent", "-S", "--show-error", "-i", "--include":
			if inline {
				return false
			}
		case "-m", "--max-time", "--url-query", "-H", "--header":
			if !inline {
				if i+1 >= len(args) {
					return false
				}
				i++
				val = args[i]
			}
			if strings.HasPrefix(val, "@") {
				return false
			}
		default:
			return false
		}
	}
	return true
}

func proveLarkCLIReadOnlyArgs(args []string, req gatewayRequest, actual bool) string {
	if !larkgateport.ReadonlyArgs(args, larkCLIKnownBoolFlags, larkCLIKnownValueFlags, larkCLIRead) {
		return "node-larkgate.readonly_required"
	}
	risk := req.readonlyRisk
	if risk == nil {
		risk = req.risk
	}
	c, deny, ok := parseLarkCLIArgs(args, risk, req.remote, actual)
	if !ok || deny != "" || c.Risk == larkCLIMissing || larkInvalidClientIDReason(c) != "" ||
		!c.cliRead() || !larkCallRead(req.config.Gates, c) || c.isCLIResourceDownload() || larkDeletionCall(c) ||
		c.Method == "CLI" && larkCLIKnownWrites[strings.Trim(c.Path, "/")] {
		return "node-larkgate.readonly_required"
	}
	if larkDecision(req.config, c) != "allow" {
		return "node-larkgate.runtime_denied"
	}
	return ""
}

func proveWhichArgs(a []string) bool { return shellread.CommandLookup(append([]string{"which"}, a...)) }
func proveCommandVArgs(a []string) bool {
	return shellread.CommandLookup(append([]string{"command"}, a...))
}
func proveLSArgs(args []string) bool {
	// Non-recursive display flags only (no -R / --recursive).
	const shortAllowed = "laAh1dtrFS"
	afterEnd := false
	for _, a := range args {
		if !afterEnd && a == "--" {
			afterEnd = true
			continue
		}
		if !afterEnd && strings.HasPrefix(a, "--") {
			switch a {
			case "--color=never", "--color=auto", "--all", "--almost-all", "--directory", "--human-readable":
				continue
			default:
				return false
			}
		}
		if !afterEnd && strings.HasPrefix(a, "-") && len(a) > 1 {
			for j := 1; j < len(a); j++ {
				if !strings.ContainsRune(shortAllowed, rune(a[j])) {
					return false
				}
			}
			continue
		}
		if !isSafeReadOnlyPath(a) {
			return false
		}
	}
	return true
}

func proveFindArgs(args []string) bool {
	i := 0
	// Leading static non-sensitive start paths.
	for i < len(args) {
		a := args[i]
		if strings.HasPrefix(a, "-") || a == "(" || a == ")" || a == "!" || a == "," {
			break
		}
		if !isSafeReadOnlyPath(a) {
			return false
		}
		i++
	}
	// Strictly allowlisted read-only predicates only.
	for i < len(args) {
		pred := args[i]
		switch pred {
		case "-maxdepth", "-mindepth":
			if i+1 >= len(args) || !gwDigitsRe.MatchString(args[i+1]) {
				return false
			}
			i += 2
		case "-type":
			if i+1 >= len(args) {
				return false
			}
			switch args[i+1] {
			case "f", "d", "l":
			default:
				return false
			}
			i += 2
		case "-name", "-iname", "-path":
			if i+1 >= len(args) || args[i+1] == "" {
				return false
			}
			if pred == "-path" && !isSafeReadOnlyPath(args[i+1]) {
				return false
			}
			i += 2
		case "-print", "-print0":
			i++
		default:
			return false
		}
	}
	return true
}

func provePsArgs(a []string) bool { return shellread.ProcessQuery(append([]string{"ps"}, a...)) }

// proveStdinHeadTailArgs permits head/tail ONLY with line/byte count options and zero file operands.
func proveStdinHeadTailArgs(args []string, isTail bool) bool {
	for i := 0; i < len(args); i++ {
		a := args[i]
		if !strings.HasPrefix(a, "-") || len(a) <= 1 || a == "--" {
			return false // file operand rejected
		}
		if isTail && (a == "-f" || a == "-F" || a == "--follow" || strings.HasPrefix(a, "--follow=") || a == "--retry") {
			return false
		}
		switch a {
		case "-n", "-c", "--lines", "--bytes":
			if i+1 >= len(args) || !isCountSpec(args[i+1]) {
				return false
			}
			i++
		case "-q", "--quiet", "--silent":
		default:
			if val, ok := strings.CutPrefix(a, "-n"); ok && isCountSpec(val) {
				continue
			}
			if val, ok := strings.CutPrefix(a, "-c"); ok && isCountSpec(val) {
				continue
			}
			if val, ok := strings.CutPrefix(a, "--lines="); ok && isCountSpec(val) {
				continue
			}
			if val, ok := strings.CutPrefix(a, "--bytes="); ok && isCountSpec(val) {
				continue
			}
			if gwDigitsRe.MatchString(a[1:]) {
				continue
			}
			return false
		}
	}
	return true
}

func proveStdinJqArgs(a []string) bool { return shellread.StreamFilter(append([]string{"jq"}, a...)) }

// proveStdinCatArgs permits cat ONLY as a stdin passthrough with display flags and zero file operands.
func proveStdinCatArgs(args []string) bool {
	const shortBool = "nbsvETA"
	for _, a := range args {
		if strings.HasPrefix(a, "--") {
			switch a {
			case "--number", "--number-nonblank", "--squeeze-blank", "--show-ends", "--show-tabs", "--show-all":
				continue
			default:
				return false
			}
		}
		if strings.HasPrefix(a, "-") && len(a) > 1 {
			for j := 1; j < len(a); j++ {
				if !strings.ContainsRune(shortBool, rune(a[j])) {
					return false
				}
			}
			continue
		}
		// Any file operand is rejected for Tier 0.
		return false
	}
	return true
}

// proveStdinGrepArgs permits grep ONLY as a non-recursive stdin filter with zero file operands.
func proveStdinGrepArgs(args []string) bool {
	// Strictly excludes -r, -R (recursive), -d (directories), -f (pattern file).
	const shortBool = "ivnclLqEFwxohHs"
	afterEnd := false
	patternSeen := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		if !afterEnd && a == "--" {
			afterEnd = true
			continue
		}
		if !afterEnd && strings.HasPrefix(a, "--") {
			key, val, inline := strings.Cut(a, "=")
			switch key {
			case "--ignore-case", "--invert-match", "--line-number", "--count",
				"--files-with-matches", "--quiet", "--silent", "--extended-regexp",
				"--fixed-strings", "--word-regexp", "--line-regexp", "--only-matching",
				"--no-filename", "--with-filename":
				if inline {
					return false
				}
				continue
			case "--color":
				if !inline || (val != "never" && val != "auto") {
					return false
				}
				continue
			case "--regexp":
				if !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
				}
				patternSeen = true
				continue
			case "--max-count", "--after-context", "--before-context", "--context":
				if !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
					val = args[i]
				}
				if !gwDigitsRe.MatchString(val) {
					return false
				}
				continue
			default:
				return false
			}
		}
		if !afterEnd && strings.HasPrefix(a, "-") && len(a) > 1 {
			for j := 1; j < len(a); j++ {
				ch := a[j]
				switch ch {
				case 'e':
					if j+1 == len(a) {
						if i+1 >= len(args) {
							return false
						}
						i++
					}
					patternSeen = true
					j = len(a)
				case 'm', 'A', 'B', 'C':
					val := a[j+1:]
					if val == "" {
						if i+1 >= len(args) {
							return false
						}
						i++
						val = args[i]
					}
					if !gwDigitsRe.MatchString(val) {
						return false
					}
					j = len(a)
				default:
					if !strings.ContainsRune(shortBool, rune(ch)) {
						return false
					}
				}
			}
			continue
		}
		if !patternSeen {
			patternSeen = true
			continue
		}
		// Any positional argument after the pattern is a file/directory operand: rejected for Tier 0.
		return false
	}
	return patternSeen
}

// proveStdinWCArgs permits wc ONLY with count flags and zero file operands.
func proveStdinWCArgs(args []string) bool {
	const shortBool = "lwcmL"
	for _, a := range args {
		if strings.HasPrefix(a, "--") {
			switch a {
			case "--lines", "--words", "--bytes", "--chars", "--max-line-length":
				continue
			default:
				return false
			}
		}
		if strings.HasPrefix(a, "-") && len(a) > 1 {
			for j := 1; j < len(a); j++ {
				if !strings.ContainsRune(shortBool, rune(a[j])) {
					return false
				}
			}
			continue
		}
		// Any file operand is rejected for Tier 0.
		return false
	}
	return true
}

func gatewayReadOnlyRedirAllowed(r *syntax.Redirect) bool {
	if r == nil || r.Hdoc != nil || r.Word == nil {
		return false
	}
	target, ok := literalOnlyWord(r.Word)
	if !ok {
		return false
	}
	switch r.Op {
	case syntax.DplOut:
		if r.N == nil {
			return target == "2"
		}
		return (r.N.Value == "2" && target == "1") || (r.N.Value == "1" && target == "2")
	case syntax.RdrOut:
		if r.N != nil && r.N.Value != "1" && r.N.Value != "2" {
			return false
		}
		return target == "/dev/null"
	case syntax.RdrAll:
		return r.N == nil && target == "/dev/null"
	default:
		return false
	}
}

// isSafeReadOnlyPath rejects credential files, secret directories, parent
// traversal, and sensitive system paths for directory-listing tools (ls/find).
func isSafeReadOnlyPath(p string) bool {
	if p == "" || strings.ContainsAny(p, "\x00$`*?[]{}") {
		return false
	}
	if strings.HasPrefix(p, "~") && p != "~" && !strings.HasPrefix(p, "~/") {
		return false // reject ~otheruser
	}
	slash := filepath.ToSlash(p)
	lower := strings.ToLower(slash)
	if larkMentionsConfigPath(p) || (strings.Contains(lower, "/proc/") && strings.Contains(lower, "environ")) {
		return false
	}
	// Reject parent-directory traversal segments.
	for _, seg := range strings.Split(lower, "/") {
		if seg == ".." {
			return false
		}
		if seg == ".env" || strings.HasPrefix(seg, ".env.") || strings.HasSuffix(seg, ".env") {
			return false
		}
		switch seg {
		case ".config", ".ssh", ".aws", ".kube", ".docker", ".gnupg",
			".netrc", ".npmrc", ".pypirc", "hub.json",
			"credentials", "secrets", "id_rsa", "id_ed25519":
			return false
		}
		if strings.Contains(seg, "secret") || strings.Contains(seg, "credential") ||
			strings.Contains(seg, "token") || strings.HasSuffix(seg, ".pem") || strings.HasSuffix(seg, ".key") {
			return false
		}
	}
	if strings.HasPrefix(lower, "/etc/shadow") || strings.HasPrefix(lower, "/etc/gshadow") {
		return false
	}
	return true
}

func isCountSpec(s string) bool {
	if s == "" {
		return false
	}
	if s[0] == '+' {
		s = s[1:]
	}
	return gwDigitsRe.MatchString(s)
}
