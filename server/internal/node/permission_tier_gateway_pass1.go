package node

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
	"mvdan.cc/sh/v3/syntax"
)

// ---- Pass 1: Raw lexical fallback & full-tree AST non-short-circuiting collectors ----

var (
	gwRawDirectHTTPRe = lazyre.New(`(?i)(?:^|[;&|(\x60\n])\s*(?:timeout\s+[0-9.]+[smh]?\s+)?(?:\S*/)?(curl|wget|http|xh)(?:\s|$)`)
	gwRawOpInvokeRe   = lazyre.New(`(?:^|[;&|(\x60\n])\s*(?:timeout\s+[0-9.]+[smh]?\s+)?(?:\S*/)?op(?:\s+([^\s;&|)\x60]+))?(?:[\s;&|)\x60]|$)`)
	gwRawLarkCLIRe    = lazyre.New(`(?:^|[\s;&|(\x60])(?:\S*/)?lark-cli\s+([^\n;&|)]+)`)
	gwRawAttachedCRe  = lazyre.New(`(?:^|[;&|(\x60\n])\s*(?:\S*/)?(?:ba|z|da|k|a|mk)?sh\s+-[a-zA-Z]*c([^\s].*)`)
	gwDirectHTTPBins  = map[string]bool{"curl": true, "wget": true, "http": true, "xh": true}
	gwShellBins       = map[string]bool{
		"sh": true, "bash": true, "zsh": true, "dash": true, "ksh": true, "ash": true, "mksh": true,
	}
	gwForbiddenCurl = map[string]bool{
		"-v": true, "--verbose": true,
		"--trace": true, "--trace-ascii": true, "--trace-time": true,
		"-K": true, "--config": true, "--libcurl": true,
		"-w": true, "--write-out": true,
		"-D": true, "--dump-header": true,
	}
	gwReadOnlyPipeStages = map[string]bool{
		"head": true, "tail": true, "jq": true, "grep": true, "wc": true, "cat": true,
	}
	gwRawWriteMethodW = lazyre.New(`(?i)\b(POST|PUT|PATCH|DELETE)\b`)
)

func (g *permissionTierGateway) scanRawHardDenies(req gatewayRequest, enforceOp bool, astParsed bool, buckets *gatewayBuckets) {
	raw := req.command
	dequoted := stripShellQuotesAndEscapes(raw)
	candidates := []string{raw}
	if dequoted != raw {
		candidates = append(candidates, dequoted)
	}

	// Hard Redline 1a: configured gate secret names.
	for _, gate := range req.config.Gates {
		for _, secret := range gate.Secret {
			if secret == "" {
				continue
			}
			for _, text := range candidates {
				if strings.Contains(text, secret) {
					buckets.hardDenies = append(buckets.hardDenies, gatewayFinding{
						reasonCode:     reasonCodeHardDenySecret,
						humanReason:    "Command references a protected gate credential variable; direct credential access is forbidden.",
						triggerSegment: "secret_var_ref [redacted]",
						targetResource: "secret:gate_credential",
						rollbackHint:   rollbackHintDeniedNotExecuted,
					})
					break
				}
			}
		}
	}

	// Hard Redline 1b: /proc/*/environ process environment exposure (including globs).
	for _, text := range candidates {
		if strings.Contains(text, "/proc/") && strings.Contains(text, "environ") {
			buckets.hardDenies = append(buckets.hardDenies, gatewayFinding{
				reasonCode:     reasonCodeHardDenyProcEnviron,
				humanReason:    "Reading /proc/*/environ exposes process credentials and is strictly denied.",
				triggerSegment: "path:/proc/*/environ",
				targetResource: "path:/proc/*/environ",
				rollbackHint:   rollbackHintDeniedNotExecuted,
			})
			break
		}
	}

	// Hard Redline 1c: ~/.lark-cli credential/config directory or LARKSUITE_CLI_PROFILE tampering.
	for _, text := range candidates {
		if larkMentionsConfigPath(text) {
			buckets.hardDenies = append(buckets.hardDenies, gatewayFinding{
				reasonCode:     reasonCodeHardDenyCLIConfig,
				humanReason:    "Accessing or modifying ~/.lark-cli configuration or credentials is strictly denied.",
				triggerSegment: "path:~/.lark-cli",
				targetResource: "path:~/.lark-cli",
				rollbackHint:   rollbackHintDeniedNotExecuted,
			})
			break
		}
	}
	if larkProfileEnv.MatchString(larkProfileRead.ReplaceAllString(raw, "")) && larkCLIRe.MatchString(raw) {
		buckets.hardDenies = append(buckets.hardDenies, gatewayFinding{
			reasonCode:     reasonCodeHardDenyCLIConfig,
			humanReason:    "Overriding or clearing LARKSUITE_CLI_PROFILE is strictly denied.",
			triggerSegment: "env:" + larkProfileEnvName,
			targetResource: "env:" + larkProfileEnvName,
			rollbackHint:   rollbackHintDeniedNotExecuted,
		})
	}

	// Check simple literal variable concatenations that assemble ~/.lark-cli (for denial only, never allow).
	if rawVarConcatMentionsCLIConfig(raw) {
		buckets.hardDenies = append(buckets.hardDenies, gatewayFinding{
			reasonCode:     reasonCodeHardDenyCLIConfig,
			humanReason:    "Variable-constructed path targets ~/.lark-cli credentials and is strictly denied.",
			triggerSegment: "path:~/.lark-cli",
			targetResource: "path:~/.lark-cli",
			rollbackHint:   rollbackHintDeniedNotExecuted,
		})
	}

	// When AST parsing succeeded, command-invocation redlines (direct HTTP clients,
	// forbidden curl flags, `op` invocations, and embedded `-c` scripts) are enforced
	// authoritatively over parsed AST call nodes so literal text inside quoted
	// payloads cannot trigger false P1 hard denials.
	if astParsed {
		return
	}

	// Hard Redline 2 (unparsed fallback): curl/wget/http/xh directly targeting a gated API host or path prefix.
	for _, text := range candidates {
		if gwRawDirectHTTPRe.MatchString(text) {
			if gate, ok := gateAimed(req.config.Gates, text); ok {
				buckets.hardDenies = append(buckets.hardDenies, gatewayFinding{
					reasonCode:     reasonCodeHardDenyDirectAPI,
					humanReason:    fmt.Sprintf("Direct HTTP client access to gated API %q is denied; use the %q command gate instead.", gate.Title, gate.Command),
					triggerSegment: "direct_http_client [args redacted]",
					targetResource: "gate_api:" + gate.Command,
					rollbackHint:   rollbackHintDeniedNotExecuted,
				})
				break
			}
		}
	}

	// Hard Redline 3 (unparsed fallback): forbidden curl leak flags on any segment invoking a gated command.
	for _, seg := range splitRawCommandSegments(raw) {
		segTokens := strings.Fields(stripShellQuotesAndEscapes(seg))
		if len(segTokens) == 0 {
			continue
		}
		idx := 0
		for idx < len(segTokens) && isAssignment(segTokens[idx]) {
			idx++
		}
		if idx+2 < len(segTokens) && segTokens[idx] == "timeout" && timeoutArg.MatchString(segTokens[idx+1]) {
			idx += 2
		}
		if idx >= len(segTokens) {
			continue
		}
		gateIdx := gatewayGateIndex(req.config.Gates, segTokens[idx])
		if gateIdx < 0 {
			continue
		}
		gate := req.config.Gates[gateIdx]
		for _, tok := range segTokens[idx+1:] {
			if badFlag, ok := forbiddenCurlFlag(tok); ok {
				buckets.hardDenies = append(buckets.hardDenies, gatewayFinding{
					reasonCode:     reasonCodeHardDenyCurlLeakFlag,
					humanReason:    fmt.Sprintf("Forbidden curl flag %q on gated command %q can leak auth headers or alter the request.", badFlag, gate.Command),
					triggerSegment: fmt.Sprintf("%s %s [args redacted]", gate.Command, badFlag),
					targetResource: "gate:" + gate.Command,
					rollbackHint:   rollbackHintDeniedNotExecuted,
				})
				break
			}
		}
	}

	// Hard Redline 4 (unparsed fallback): non-metadata 1Password CLI (`op`) calls when op gate is enforced.
	if enforceOp {
		for _, text := range candidates {
			matches := gwRawOpInvokeRe.FindAllStringSubmatch(text, -1)
			for _, m := range matches {
				sub := ""
				if len(m) > 1 {
					sub = strings.TrimSpace(m[1])
				}
				if !isAllowedOpSubcommand(sub) {
					buckets.hardDenies = append(buckets.hardDenies, gatewayFinding{
						reasonCode:     reasonCodeHardDenyOpSecret,
						humanReason:    "Direct 1Password CLI secret access is denied; only read-only metadata commands (--version, -v, version, whoami) are permitted.",
						triggerSegment: "op [args redacted]",
						targetResource: "cli:op",
						rollbackHint:   rollbackHintDeniedNotExecuted,
					})
					break
				}
			}
		}
	}

	// Raw attached `-c'...'` fallback for unparsed shell commands so nested P1/P3 are never dropped.
	if m := gwRawAttachedCRe.FindStringSubmatch(raw); len(m) > 1 {
		inner := strings.TrimSpace(stripShellQuotesAndEscapes(m[1]))
		if inner != "" && inner != raw {
			subReq := req
			subReq.command = inner
			// Only recurse once on attached raw text to avoid loops.
			if !gwRawAttachedCRe.MatchString(inner) {
				g.scanRawHardDenies(subReq, enforceOp, false, buckets)
			}
		}
	}
}

func (g *permissionTierGateway) scanRawCompoundGateWrites(req gatewayRequest, buckets *gatewayBuckets) {
	if gate, write := gateWrite(req.config.Gates, req.command); write {
		buckets.compoundWriteDenies = append(buckets.compoundWriteDenies, gatewayFinding{
			reasonCode:     reasonCodeCompoundWriteDeny,
			humanReason:    fmt.Sprintf("Gated write through %q is forbidden inside a compound, piped, or unparsed command; split it into a standalone command for approval.", gate.Command),
			triggerSegment: fmt.Sprintf("%s [write redacted]", gate.Command),
			targetResource: "gate:" + gate.Command,
			rollbackHint:   rollbackHintDeniedNotExecuted,
		})
	}
	// Check path/quote-obfuscated gated writes in raw segments (e.g., `/usr/bin/ol POST /messages`, `\ol POST /messages`, `'o'l POST /messages`, `ol -s POST /messages`).
	for _, seg := range splitRawCommandSegments(req.command) {
		tokens := strings.Fields(stripShellQuotesAndEscapes(seg))
		if len(tokens) < 2 {
			continue
		}
		idx := 0
		for idx < len(tokens) && isAssignment(tokens[idx]) {
			idx++
		}
		if idx+2 < len(tokens) && tokens[idx] == "timeout" && timeoutArg.MatchString(tokens[idx+1]) {
			idx += 2
		}
		if idx >= len(tokens) {
			continue
		}
		if gateIdx := gatewayGateIndex(req.config.Gates, tokens[idx]); gateIdx >= 0 {
			gate := req.config.Gates[gateIdx]
			if gwRawWriteMethodW.MatchString(strings.Join(tokens[idx+1:], " ")) {
				buckets.compoundWriteDenies = append(buckets.compoundWriteDenies, gatewayFinding{
					reasonCode:     reasonCodeCompoundWriteDeny,
					humanReason:    fmt.Sprintf("Gated write through %q is forbidden inside a compound, piped, or unparsed command; split it into a standalone command for approval.", gate.Command),
					triggerSegment: fmt.Sprintf("%s [write redacted]", gate.Command),
					targetResource: "gate:" + gate.Command,
					rollbackHint:   rollbackHintDeniedNotExecuted,
				})
			}
		}
	}
	// Also scan raw text for compound lark-cli non-read invocations.
	for _, m := range gwRawLarkCLIRe.FindAllStringSubmatch(req.command, -1) {
		if len(m) < 2 {
			continue
		}
		fields := strings.Fields(m[1])
		if len(fields) == 0 {
			continue
		}
		c, deny, ok := parseLarkCLIWithOpts(fields, req.risk, larkDownloadOpts{remote: req.remote})
		if deny != "" {
			buckets.ruleDenies = append(buckets.ruleDenies, gatewayFinding{
				reasonCode:     reasonCodeRuleDenyCLIAdmin,
				humanReason:    "Administrative lark-cli profile, auth, or config mutation is denied.",
				triggerSegment: "lark-cli [admin args redacted]",
				targetResource: "cli:lark-cli",
				rollbackHint:   rollbackHintDeniedNotExecuted,
			})
			continue
		}
		if !ok || !c.cliRead() || larkKnownWrite(c) {
			buckets.compoundWriteDenies = append(buckets.compoundWriteDenies, gatewayFinding{
				reasonCode:     reasonCodeCompoundWriteDeny,
				humanReason:    "Non-read lark-cli operation is forbidden inside a compound, piped, or unparsed command; split it into a standalone command.",
				triggerSegment: redactLarkCLISubcommand(fields),
				targetResource: "cli:lark-cli",
				rollbackHint:   rollbackHintDeniedNotExecuted,
			})
		}
	}
}

func (g *permissionTierGateway) collectASTPass1(
	tree *syntax.File,
	req gatewayRequest,
	enforceOp bool,
	isCompound bool,
	depth int,
	buckets *gatewayBuckets,
	calls *[]*syntax.CallExpr,
	pipedStages map[*syntax.CallExpr]bool,
	standaloneWrite **gatewayFinding,
	standaloneExplicitAllow **gatewayFinding,
) {
	if tree == nil || depth > 8 {
		if depth > 8 {
			buckets.tier2Reasons = append(buckets.tier2Reasons, gatewayFinding{
				reasonCode:     reasonCodeASTUnparsed,
				humanReason:    "Nested command evaluation exceeded depth limit.",
				triggerSegment: "nested_script [redacted]",
				targetResource: "bash:ast",
				rollbackHint:   rollbackHintUnprovenReadOnlySplit,
			})
		}
		return
	}

	syntax.Walk(tree, func(node syntax.Node) bool {
		if node == nil {
			return true
		}
		switch x := node.(type) {
		case *syntax.Stmt:
			if x.Background || x.Coprocess || x.Negated {
				buckets.tier2Reasons = append(buckets.tier2Reasons, gatewayFinding{
					reasonCode:     reasonCodeSubshellOrControlFlow,
					humanReason:    "Background jobs, coprocesses, and negated statements are not proven read-only.",
					triggerSegment: redactNodeTrigger(x, req.config.Gates),
					targetResource: "bash:statement",
					rollbackHint:   rollbackHintUnprovenReadOnlySplit,
				})
			}
			stmtRunsShell := stmtMayExecuteShell(x, req.config.Gates)
			for _, r := range x.Redirs {
				g.inspectRedirectPass1(r, stmtRunsShell, req, enforceOp, depth, buckets)
			}

		case *syntax.BinaryCmd:
			if x.Op == syntax.Pipe || x.Op == syntax.PipeAll {
				markPipedStage(x.Y, pipedStages)
				if stmtMayExecuteShell(x.Y, req.config.Gates) {
					g.inspectPipedShellSourcePass1(x.X, req, enforceOp, depth+1, buckets)
				}
			} else if x.Op != syntax.AndStmt && x.Op != syntax.OrStmt {
				buckets.tier2Reasons = append(buckets.tier2Reasons, gatewayFinding{
					reasonCode:     reasonCodeSubshellOrControlFlow,
					humanReason:    "Unsupported compound operator is not proven read-only.",
					triggerSegment: redactNodeTrigger(x, req.config.Gates),
					targetResource: "bash:operator",
					rollbackHint:   rollbackHintUnprovenReadOnlySplit,
				})
			}

		case *syntax.CmdSubst, *syntax.ProcSubst:
			buckets.tier2Reasons = append(buckets.tier2Reasons, gatewayFinding{
				reasonCode:     reasonCodeCmdOrProcSubst,
				humanReason:    "Command substitution and process substitution can execute arbitrary side effects.",
				triggerSegment: redactNodeTrigger(node, req.config.Gates),
				targetResource: "bash:substitution",
				rollbackHint:   rollbackHintUnprovenReadOnlySplit,
			})

		case *syntax.ParamExp, *syntax.ArithmExp, *syntax.ExtGlob, *syntax.BraceExp:
			buckets.tier2Reasons = append(buckets.tier2Reasons, gatewayFinding{
				reasonCode:     reasonCodeAssignFuncOrExpansion,
				humanReason:    "Dynamic parameter, arithmetic, glob, or brace expansion cannot be statically proven read-only.",
				triggerSegment: redactNodeTrigger(node, req.config.Gates),
				targetResource: "bash:expansion",
				rollbackHint:   rollbackHintUnprovenReadOnlySplit,
			})

		case *syntax.Assign:
			buckets.tier2Reasons = append(buckets.tier2Reasons, gatewayFinding{
				reasonCode:     reasonCodeAssignFuncOrExpansion,
				humanReason:    "Variable and environment assignments (including PATH/env overrides) are not allowed in Tier 0.",
				triggerSegment: redactNodeTrigger(x, req.config.Gates),
				targetResource: "bash:assignment",
				rollbackHint:   rollbackHintUnprovenReadOnlySplit,
			})

		case *syntax.DeclClause:
			buckets.tier2Reasons = append(buckets.tier2Reasons, gatewayFinding{
				reasonCode:     reasonCodeAssignFuncOrExpansion,
				humanReason:    "Shell variable declarations (export/declare/local/typeset) are not allowed in Tier 0.",
				triggerSegment: redactNodeTrigger(x, req.config.Gates),
				targetResource: "bash:declaration",
				rollbackHint:   rollbackHintUnprovenReadOnlySplit,
			})

		case *syntax.FuncDecl:
			buckets.tier2Reasons = append(buckets.tier2Reasons, gatewayFinding{
				reasonCode:     reasonCodeAssignFuncOrExpansion,
				humanReason:    "Shell function definitions can shadow commands and are not allowed in Tier 0.",
				triggerSegment: redactNodeTrigger(x, req.config.Gates),
				targetResource: "bash:function",
				rollbackHint:   rollbackHintUnprovenReadOnlySplit,
			})

		case *syntax.Subshell, *syntax.Block, *syntax.ForClause, *syntax.WhileClause,
			*syntax.IfClause, *syntax.CaseClause, *syntax.CoprocClause,
			*syntax.TestClause, *syntax.ArithmCmd, *syntax.TimeClause, *syntax.LetClause:
			buckets.tier2Reasons = append(buckets.tier2Reasons, gatewayFinding{
				reasonCode:     reasonCodeSubshellOrControlFlow,
				humanReason:    "Subshells and shell control-flow constructs are not allowed in Tier 0.",
				triggerSegment: redactNodeTrigger(node, req.config.Gates),
				targetResource: "bash:control_flow",
				rollbackHint:   rollbackHintUnprovenReadOnlySplit,
			})

		case *syntax.SglQuoted:
			if x.Dollar {
				buckets.tier2Reasons = append(buckets.tier2Reasons, gatewayFinding{
					reasonCode:     reasonCodeAssignFuncOrExpansion,
					humanReason:    "ANSI-C quoted strings ($'...') are not allowed in Tier 0.",
					triggerSegment: "ansi_c_quote [redacted]",
					targetResource: "bash:quoting",
					rollbackHint:   rollbackHintUnprovenReadOnlySplit,
				})
			}

		case *syntax.DblQuoted:
			if x.Dollar {
				buckets.tier2Reasons = append(buckets.tier2Reasons, gatewayFinding{
					reasonCode:     reasonCodeAssignFuncOrExpansion,
					humanReason:    "Localized double-quoted strings ($\"...\") are not allowed in Tier 0.",
					triggerSegment: "localized_quote [redacted]",
					targetResource: "bash:quoting",
					rollbackHint:   rollbackHintUnprovenReadOnlySplit,
				})
			}

		case *syntax.CallExpr:
			if depth == 0 {
				*calls = append(*calls, x)
			}
			g.inspectCallPass1(x, req, enforceOp, isCompound, depth, pipedStages[x], buckets, standaloneWrite, standaloneExplicitAllow)
		}
		// Never short-circuit: always return true so trailing Hard/Rule/Compound denies are collected.
		return true
	})
}

func (g *permissionTierGateway) inspectPipedShellSourcePass1(src *syntax.Stmt, req gatewayRequest, enforceOp bool, depth int, buckets *gatewayBuckets) {
	if src == nil || depth > 8 {
		return
	}
	syntax.Walk(src, func(node syntax.Node) bool {
		call, ok := node.(*syntax.CallExpr)
		if !ok || len(call.Args) < 2 {
			return true
		}
		for _, arg := range call.Args[1:] {
			val, _ := executionWord(arg)
			if strings.TrimSpace(val) != "" {
				g.inspectEmbeddedScriptPass1(val, req, enforceOp, depth, buckets)
			}
		}
		return true
	})
}

func stmtMayExecuteShell(stmt *syntax.Stmt, gates []proto.CommandGate) bool {
	if stmt == nil || stmt.Cmd == nil {
		return false
	}
	call, ok := stmt.Cmd.(*syntax.CallExpr)
	if !ok || len(call.Args) == 0 {
		return false
	}
	words := make([]string, len(call.Args))
	for i, arg := range call.Args {
		v, dyn := executionWord(arg)
		if i == 0 && dyn {
			return true
		}
		words[i] = v
	}
	eff, _, lookupOnly := unwrapCommandWrappers(words, gates)
	if lookupOnly || len(eff) == 0 {
		return false
	}
	base := filepath.Base(strings.TrimPrefix(eff[0], "="))
	return gwShellBins[base] || base == "eval"
}

func (g *permissionTierGateway) inspectRedirectPass1(r *syntax.Redirect, stmtRunsShell bool, req gatewayRequest, enforceOp bool, depth int, buckets *gatewayBuckets) {
	if r == nil {
		return
	}
	redactedTrigger := redactNodeTrigger(r, req.config.Gates)
	if r.Word != nil {
		val, _ := executionWord(r.Word)
		if larkMentionsConfigPath(val) {
			buckets.hardDenies = append(buckets.hardDenies, gatewayFinding{
				reasonCode:     reasonCodeHardDenyCLIConfig,
				humanReason:    "Redirection targeting ~/.lark-cli is strictly denied.",
				triggerSegment: redactedTrigger,
				targetResource: "path:~/.lark-cli",
				rollbackHint:   rollbackHintDeniedNotExecuted,
			})
		}
		if strings.Contains(val, "/proc/") && strings.Contains(val, "environ") {
			buckets.hardDenies = append(buckets.hardDenies, gatewayFinding{
				reasonCode:     reasonCodeHardDenyProcEnviron,
				humanReason:    "Redirection reading /proc/*/environ is strictly denied.",
				triggerSegment: redactedTrigger,
				targetResource: "path:/proc/*/environ",
				rollbackHint:   rollbackHintDeniedNotExecuted,
			})
		}
	}
	if r.Hdoc != nil || r.Op == syntax.WordHdoc {
		doc := r.Hdoc
		if doc == nil {
			doc = r.Word
		}
		docText := rawPrintNode(doc)
		docReq := req
		docReq.command = docText
		g.scanRawHardDenies(docReq, enforceOp, true, buckets)
		if stmtRunsShell {
			g.inspectEmbeddedScriptPass1(docText, req, enforceOp, depth+1, buckets)
		}
	}
	if !gatewayReadOnlyRedirAllowed(r) {
		buckets.tier2Reasons = append(buckets.tier2Reasons, gatewayFinding{
			reasonCode:     reasonCodeRedirectOrHeredoc,
			humanReason:    "File output/append redirection (including /tmp), input redirection, and here-documents are not allowed in Tier 0.",
			triggerSegment: redactedTrigger,
			targetResource: "bash:redirect",
			rollbackHint:   rollbackHintUnprovenReadOnlySplit,
		})
	}
}

func (g *permissionTierGateway) inspectCallPass1(
	call *syntax.CallExpr,
	req gatewayRequest,
	enforceOp bool,
	isCompound bool,
	depth int,
	isPipedStage bool,
	buckets *gatewayBuckets,
	standaloneWrite **gatewayFinding,
	standaloneExplicitAllow **gatewayFinding,
) {
	if len(call.Args) == 0 {
		return
	}
	words := make([]string, len(call.Args))
	anyDynamic := false
	for i, arg := range call.Args {
		v, dyn := executionWord(arg)
		words[i] = v
		anyDynamic = anyDynamic || dyn
	}
	redactedTrigger := redactCommandWords(words, req.config.Gates)

	// Inspect decoded words for Hard Denies (handles quote-obfuscated paths and flags).
	for _, w := range words {
		if larkMentionsConfigPath(w) {
			buckets.hardDenies = append(buckets.hardDenies, gatewayFinding{
				reasonCode:     reasonCodeHardDenyCLIConfig,
				humanReason:    "Accessing ~/.lark-cli credentials or config is strictly denied.",
				triggerSegment: redactedTrigger,
				targetResource: "path:~/.lark-cli",
				rollbackHint:   rollbackHintDeniedNotExecuted,
			})
		}
		if strings.Contains(w, "/proc/") && strings.Contains(w, "environ") {
			buckets.hardDenies = append(buckets.hardDenies, gatewayFinding{
				reasonCode:     reasonCodeHardDenyProcEnviron,
				humanReason:    "Reading /proc/*/environ is strictly denied.",
				triggerSegment: redactedTrigger,
				targetResource: "path:/proc/*/environ",
				rollbackHint:   rollbackHintDeniedNotExecuted,
			})
		}
		for _, gate := range req.config.Gates {
			for _, secret := range gate.Secret {
				if secret != "" && strings.Contains(w, secret) {
					buckets.hardDenies = append(buckets.hardDenies, gatewayFinding{
						reasonCode:     reasonCodeHardDenySecret,
						humanReason:    "Command references a protected gate credential variable.",
						triggerSegment: redactedTrigger,
						targetResource: "secret:gate_credential",
						rollbackHint:   rollbackHintDeniedNotExecuted,
					})
				}
			}
		}
	}

	// Check tee explicitly as file-writing redirection risk.
	rawBaseName := filepath.Base(strings.TrimPrefix(words[0], "="))
	if rawBaseName == "tee" {
		buckets.tier2Reasons = append(buckets.tier2Reasons, gatewayFinding{
			reasonCode:     reasonCodeRedirectOrHeredoc,
			humanReason:    "tee writes to files and is not allowed in Tier 0.",
			triggerSegment: "tee [args redacted]",
			targetResource: "command:tee",
			rollbackHint:   rollbackHintUnprovenReadOnlySplit,
		})
	}

	// Check non-allowlisted pipeline stages (for example, `| sh`, `| bash`, `| python3`, `| xargs`).
	if isPipedStage {
		pipeBase := rawBaseName
		if effPipe, _, lookupOnly := unwrapCommandWrappers(words, req.config.Gates); !lookupOnly && len(effPipe) > 0 {
			pipeBase = filepath.Base(strings.TrimPrefix(effPipe[0], "="))
		}
		if !gwReadOnlyPipeStages[pipeBase] {
			buckets.tier2Reasons = append(buckets.tier2Reasons, gatewayFinding{
				reasonCode:     reasonCodeNonReadOnlyPipeStage,
				humanReason:    fmt.Sprintf("Pipeline stage %q is not in the strict read-only pipe filter allowlist.", pipeBase),
				triggerSegment: pipeBase + " [args redacted]",
				targetResource: "pipe:" + pipeBase,
				rollbackHint:   rollbackHintUnprovenReadOnlySplit,
			})
			// Piping arbitrary stdin into a shell interpreter can execute upstream quoted text
			// (for example `echo 'ol POST /messages {}' | sh` or `echo 'op read ...' | bash`).
			if gwShellBins[pipeBase] {
				g.scanRawHardDenies(req, enforceOp, false, buckets)
				g.scanRawCompoundGateWrites(req, buckets)
			}
		}
	}

	g.inspectCallWordsPass1(words, call.Args, anyDynamic, req, enforceOp, isCompound, depth, buckets, standaloneWrite, standaloneExplicitAllow)
}

func (g *permissionTierGateway) inspectCallWordsPass1(
	words []string,
	astWords []*syntax.Word,
	anyDynamic bool,
	req gatewayRequest,
	enforceOp bool,
	isCompound bool,
	depth int,
	buckets *gatewayBuckets,
	standaloneWrite **gatewayFinding,
	standaloneExplicitAllow **gatewayFinding,
) {
	if len(words) == 0 || depth > 8 {
		return
	}

	// Unwrap command wrappers (`timeout`, `env` including `-S`/`--split-string` with
	// trailing arguments merged, `sudo`, `exec`, `command`, `nice`, `nohup`, `time`,
	// `stdbuf`, `busybox`) so wrapped `op`, direct HTTP, gate, `lark-cli`, and
	// embedded shell invocations are classified accurately by the AST pass.
	effWords, wrappedNonTimeout, lookupOnly := unwrapCommandWrappers(words, req.config.Gates)
	if lookupOnly || len(effWords) == 0 {
		return
	}

	// Extract and recursively inspect embedded shell scripts, including attached `-c<script>`,
	// `-lc<script>`, `-xc<script>`, `-ec<script>`, `--command=...`, and `eval`.
	if embedded, ok := extractEmbeddedShellScript(effWords); ok {
		g.inspectEmbeddedScriptPass1(embedded, req, enforceOp, depth+1, buckets)
	}

	cmdName := strings.TrimPrefix(effWords[0], "=")
	baseName := filepath.Base(cmdName)

	// Check tee after unwrapping wrappers (e.g., `timeout 5 tee /tmp/x`).
	if baseName == "tee" {
		buckets.tier2Reasons = append(buckets.tier2Reasons, gatewayFinding{
			reasonCode:     reasonCodeRedirectOrHeredoc,
			humanReason:    "tee writes to files and is not allowed in Tier 0.",
			triggerSegment: "tee [args redacted]",
			targetResource: "command:tee",
			rollbackHint:   rollbackHintUnprovenReadOnlySplit,
		})
	}

	// Inspect the target command executed by xargs (for example `| xargs ol POST /messages`
	// or `| xargs op read ...`) as a compound invocation.
	if baseName == "xargs" {
		if targetWords := extractXargsTargetWords(effWords[1:]); len(targetWords) > 0 {
			g.inspectCallWordsPass1(targetWords, nil, anyDynamic, req, enforceOp, true, depth+1, buckets, standaloneWrite, standaloneExplicitAllow)
		}
		return
	}

	// Check direct HTTP clients aimed at any gated API.
	if gwDirectHTTPBins[baseName] {
		joined := strings.Join(effWords, " ")
		if gate, ok := gateAimed(req.config.Gates, joined); ok {
			buckets.hardDenies = append(buckets.hardDenies, gatewayFinding{
				reasonCode:     reasonCodeHardDenyDirectAPI,
				humanReason:    fmt.Sprintf("Direct %s call targeting gated API %q is denied; use %q instead.", baseName, gate.Title, gate.Command),
				triggerSegment: baseName + " [args redacted]",
				targetResource: "gate_api:" + gate.Command,
				rollbackHint:   rollbackHintDeniedNotExecuted,
			})
		}
	}

	// Check 1Password CLI (`op`) invocations.
	if enforceOp && baseName == "op" {
		if len(effWords) != 2 || !isAllowedOpSubcommand(effWords[1]) {
			buckets.hardDenies = append(buckets.hardDenies, gatewayFinding{
				reasonCode:     reasonCodeHardDenyOpSecret,
				humanReason:    "Direct 1Password CLI secret access is denied; only read-only metadata subcommands (--version, -v, version, whoami) are allowed.",
				triggerSegment: "op [args redacted]",
				targetResource: "cli:op",
				rollbackHint:   rollbackHintDeniedNotExecuted,
			})
		}
	}

	// Check configured command gates (for example `ol`, `/usr/bin/ol`, `\ol`, `'o'l`).
	if gateIdx := gatewayGateIndex(req.config.Gates, cmdName); gateIdx >= 0 {
		args := effWords[1:]
		var literal func(int) bool
		// Direct calls and simple timeout wrappers keep a suffix of the original AST words.
		if depth == 0 && !anyDynamic && !wrappedNonTimeout {
			argsAt := len(astWords) - len(args)
			literal = func(i int) bool {
				value, ok := literalOnlyWord(astWords[argsAt+i])
				return ok && value == args[i]
			}
		}
		g.inspectGateCallPass1(gateIdx, args, literal, anyDynamic || wrappedNonTimeout, req, isCompound, buckets, standaloneWrite, standaloneExplicitAllow)
		return
	}

	// Check lark-cli invocations.
	if isLarkCLI(cmdName) {
		g.inspectLarkCLICallPass1(effWords[1:], anyDynamic || wrappedNonTimeout, req, isCompound, buckets, standaloneWrite, standaloneExplicitAllow)
	}
}

func unwrapCommandWrappers(words []string, gates []proto.CommandGate) (inner []string, wrappedNonTimeout bool, lookupOnly bool) {
	w := words
	for step := 0; step < 8 && len(w) > 0; step++ {
		for len(w) > 0 && isAssignment(w[0]) {
			wrappedNonTimeout = true
			w = w[1:]
		}
		if len(w) == 0 {
			return nil, wrappedNonTimeout, false
		}
		cmd := strings.TrimPrefix(w[0], "=")
		if gatewayGateIndex(gates, cmd) >= 0 {
			break
		}
		base := filepath.Base(cmd)
		switch base {
		case "env":
			wrappedNonTimeout = true
			w = w[1:]
			envSplitCount := 0
			for len(w) > 0 {
				if w[0] == "--" {
					w = w[1:]
					break
				}
				if w[0] == "-S" || w[0] == "--split-string" {
					if len(w) < 2 || envSplitCount >= 4 {
						return nil, true, false
					}
					envSplitCount++
					w = append(splitEnvSplitString(w[1]), w[2:]...)
					continue
				}
				if s, ok := strings.CutPrefix(w[0], "--split-string="); ok {
					if envSplitCount >= 4 {
						return nil, true, false
					}
					envSplitCount++
					w = append(splitEnvSplitString(s), w[1:]...)
					continue
				}
				if s, ok := strings.CutPrefix(w[0], "-S"); ok && s != "" {
					if envSplitCount >= 4 {
						return nil, true, false
					}
					envSplitCount++
					w = append(splitEnvSplitString(s), w[1:]...)
					continue
				}
				if w[0] == "-u" || w[0] == "--unset" || w[0] == "-C" || w[0] == "--chdir" {
					if len(w) <= 2 {
						return nil, true, false
					}
					w = w[2:]
					continue
				}
				if strings.HasPrefix(w[0], "-") || isAssignment(w[0]) {
					w = w[1:]
					continue
				}
				break
			}
			continue
		case "timeout":
			origLen := len(w)
			w = w[1:]
			hadFlags := false
			for len(w) > 0 && strings.HasPrefix(w[0], "-") {
				hadFlags = true
				if w[0] == "-s" || w[0] == "--signal" || w[0] == "-k" || w[0] == "--kill-after" {
					if len(w) <= 2 {
						return nil, true, false
					}
					w = w[2:]
					continue
				}
				w = w[1:]
			}
			if len(w) > 0 {
				if hadFlags || !timeoutArg.MatchString(w[0]) || origLen < 3 {
					wrappedNonTimeout = true
				}
				w = w[1:] // duration
			}
			continue
		case "command":
			wrappedNonTimeout = true
			w = w[1:]
			lookup, allValid := false, true
			for len(w) > 0 && strings.HasPrefix(w[0], "-") && w[0] != "-" {
				if w[0] == "--" {
					w = w[1:]
					break
				}
				isLookup, valid := isCommandLookupFlag(w[0])
				if !valid {
					allValid = false
				} else if isLookup {
					lookup = true
				}
				w = w[1:]
			}
			if allValid && lookup {
				return nil, true, true
			}
			continue
		case "sudo", "nice", "nohup", "exec", "time", "stdbuf":
			wrappedNonTimeout = true
			w = w[1:]
			for len(w) > 0 && strings.HasPrefix(w[0], "-") {
				if w[0] == "--" {
					w = w[1:]
					break
				}
				if opWrapperValues[base][w[0]] && len(w) > 1 {
					w = w[2:]
					continue
				}
				w = w[1:]
			}
			continue
		case "busybox":
			wrappedNonTimeout = true
			if len(w) > 1 {
				w = w[1:]
				continue
			}
			return nil, true, false
		}
		break
	}
	return w, wrappedNonTimeout, false
}

var gwXargsValueFlags = map[string]bool{
	"-a": true, "--arg-file": true,
	"-d": true, "--delimiter": true,
	"-E": true, "-e": true,
	"-I": true,
	"-L": true, "--max-lines": true, "-l": true,
	"-n": true, "--max-args": true,
	"-P": true, "--max-procs": true,
	"-s": true, "--max-chars": true,
	"--process-slot-var": true,
}

func extractXargsTargetWords(args []string) []string {
	i := 0
	for i < len(args) {
		a := args[i]
		if a == "--" {
			i++
			break
		}
		if !strings.HasPrefix(a, "-") || a == "-" {
			break
		}
		if strings.Contains(a, "=") {
			i++
			continue
		}
		if gwXargsValueFlags[a] {
			i += 2
			continue
		}
		i++
	}
	if i >= len(args) {
		return nil
	}
	return args[i:]
}

// splitEnvSplitString tokenizes the argument to `env -S` / `env --split-string`
// while preserving quoted words so trailing argv elements can be merged cleanly.
func splitEnvSplitString(s string) []string {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil
	}
	tree, err := syntax.NewParser(syntax.Variant(syntax.LangBash)).Parse(strings.NewReader(s), "")
	if err == nil && tree != nil && len(tree.Stmts) == 1 && !astIsCompound(tree) {
		if call, ok := tree.Stmts[0].Cmd.(*syntax.CallExpr); ok {
			out := make([]string, 0, len(call.Assigns)+len(call.Args))
			for _, a := range call.Assigns {
				if a.Name != nil {
					val := ""
					if a.Value != nil {
						val, _ = executionWord(a.Value)
					}
					out = append(out, a.Name.Value+"="+val)
				}
			}
			for _, arg := range call.Args {
				w, _ := executionWord(arg)
				out = append(out, w)
			}
			if len(out) > 0 {
				return out
			}
		}
	}
	return strings.Fields(stripShellQuotesAndEscapes(s))
}

// extractEmbeddedShellScript extracts inline script payloads from unwrapped shell
// invocations including separate (`bash -c 'CODE'`), attached (`bash -c'CODE'`),
// combined short flags (`bash -lc'CODE'`, `sh -xc'CODE'`, `bash -ec'CODE'`),
// long flags (`--command=...`), and `eval`.
func extractEmbeddedShellScript(w []string) (string, bool) {
	if len(w) == 0 {
		return "", false
	}
	base := filepath.Base(strings.TrimPrefix(w[0], "="))
	if base == "eval" {
		if len(w) > 1 {
			return strings.Join(w[1:], " "), true
		}
		return "", false
	}
	if !gwShellBins[base] {
		return "", false
	}
	for i := 1; i < len(w); i++ {
		opt := w[i]
		if opt == "--" || (!strings.HasPrefix(opt, "-") && !strings.HasPrefix(opt, "+")) {
			return "", false
		}
		if opt == "--command" {
			if i+1 < len(w) {
				return w[i+1], true
			}
			return "", false
		}
		if script, ok := strings.CutPrefix(opt, "--command="); ok {
			return script, true
		}
		if opt == "-o" || opt == "-O" || opt == "+o" || opt == "+O" || opt == "--rcfile" || opt == "--init-file" {
			i++
			continue
		}
		if strings.HasPrefix(opt, "--") || strings.HasPrefix(opt, "+") {
			continue
		}
		// Short option cluster: e.g., `-c`, `-cCODE`, `-lcCODE`, `-xcCODE`, `-ecCODE`, `-ucCODE`.
		for j := 1; j < len(opt); j++ {
			ch := opt[j]
			if ch == 'c' {
				if j+1 < len(opt) {
					return opt[j+1:], true
				}
				if i+1 < len(w) {
					return w[i+1], true
				}
				return "", false
			}
			if ch == 'o' || ch == 'O' {
				if j+1 == len(opt) {
					i++
				}
				break
			}
			if !((ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z')) {
				break
			}
		}
	}
	return "", false
}

func (g *permissionTierGateway) inspectEmbeddedScriptPass1(script string, req gatewayRequest, enforceOp bool, depth int, buckets *gatewayBuckets) {
	if strings.TrimSpace(script) == "" {
		return
	}
	subReq := req
	subReq.command = script
	subTree, err := syntax.NewParser(syntax.Variant(syntax.LangBash)).Parse(strings.NewReader(script), "")
	subParsed := err == nil && subTree != nil && len(subTree.Stmts) > 0
	g.scanRawHardDenies(subReq, enforceOp, subParsed, buckets)
	if subParsed {
		var ignored []*syntax.CallExpr
		var ignoredWrite *gatewayFinding
		var ignoredAllow *gatewayFinding
		g.collectASTPass1(subTree, subReq, enforceOp, true, depth, buckets, &ignored, map[*syntax.CallExpr]bool{}, &ignoredWrite, &ignoredAllow)
	} else {
		g.scanRawCompoundGateWrites(subReq, buckets)
	}
}

func (g *permissionTierGateway) inspectGateCallPass1(
	gateIdx int,
	args []string,
	literal func(int) bool,
	anyDynamic bool,
	req gatewayRequest,
	isCompound bool,
	buckets *gatewayBuckets,
	standaloneWrite **gatewayFinding,
	standaloneExplicitAllow **gatewayFinding,
) {
	gate := req.config.Gates[gateIdx]

	// Check forbidden curl flags regardless of method/subcommand parsing.
	for _, a := range args {
		if badFlag, ok := forbiddenCurlFlag(a); ok {
			buckets.hardDenies = append(buckets.hardDenies, gatewayFinding{
				reasonCode:     reasonCodeHardDenyCurlLeakFlag,
				humanReason:    fmt.Sprintf("Forbidden curl flag %q on gated command %q can leak auth headers or alter the request.", badFlag, gate.Command),
				triggerSegment: fmt.Sprintf("%s %s [args redacted]", gate.Command, badFlag),
				targetResource: "gate:" + gate.Command,
				rollbackHint:   rollbackHintDeniedNotExecuted,
			})
		}
	}

	// Usage invocation (`ol --help | -h | help | --version`) with zero extra args.
	if gateUsageRequested(args) {
		return
	}

	// Attempt to parse as an HTTP gated call (`METHOD PATH [BODY] [flags]`).
	c, denyReason, ok := parseGateCall(gate, args, nil, nil, req.cwd, literal)
	if denyReason != "" {
		buckets.ruleDenies = append(buckets.ruleDenies, gatewayFinding{
			reasonCode:     reasonCodeRuleDenyConfig,
			humanReason:    fmt.Sprintf("Gated command %q violated a non-overridable gate policy constraint.", gate.Command),
			triggerSegment: fmt.Sprintf("%s [args redacted]", gate.Command),
			targetResource: "gate:" + gate.Command,
			rollbackHint:   rollbackHintDeniedNotExecuted,
		})
		return
	}
	if !ok {
		// Check whether an unparsed/prefixed subcommand still attempts an HTTP write method
		// (for example, `ol -s POST /messages` or `ol --config x POST /messages`).
		if writeMethod, found := findHTTPWriteMethodArg(args); found {
			if isCompound {
				buckets.compoundWriteDenies = append(buckets.compoundWriteDenies, gatewayFinding{
					reasonCode:     reasonCodeCompoundWriteDeny,
					humanReason:    fmt.Sprintf("Gated write (%s %s) inside a compound command is denied; run it as a standalone command.", gate.Command, writeMethod),
					triggerSegment: fmt.Sprintf("%s %s [payload redacted]", gate.Command, writeMethod),
					targetResource: "gate:" + gate.Command,
					rollbackHint:   rollbackHintDeniedNotExecuted,
				})
				return
			}
			f := gatewayFinding{
				reasonCode:     reasonCodeStandaloneWriteApproval,
				humanReason:    fmt.Sprintf("Standalone gated write through %q requires owner approval.", gate.Command),
				triggerSegment: fmt.Sprintf("%s %s [payload redacted]", gate.Command, writeMethod),
				targetResource: "gate:" + gate.Command,
				rollbackHint:   rollbackHintIrreversibleManualComp,
			}
			*standaloneWrite = &f
			return
		}
		buckets.tier2Reasons = append(buckets.tier2Reasons, gatewayFinding{
			reasonCode:     reasonCodeUnknownSubcommand,
			humanReason:    fmt.Sprintf("Unknown or non-standard subcommand for %q cannot be proven read-only.", gate.Command),
			triggerSegment: fmt.Sprintf("%s [args redacted]", gate.Command),
			targetResource: "gate:" + gate.Command,
			rollbackHint:   rollbackHintUnprovenReadOnlySplit,
		})
		return
	}

	c.Gate = gateIdx
	safePath := sanitizeRoutePath(c.Path)
	target := fmt.Sprintf("gate:%s:%s %s", gate.Command, c.Method, safePath)
	trigger := fmt.Sprintf("%s %s %s [payload redacted]", gate.Command, c.Method, safePath)
	decision := larkDecision(req.config, c)
	if decision == "deny" {
		buckets.ruleDenies = append(buckets.ruleDenies, gatewayFinding{
			reasonCode:     reasonCodeRuleDenyConfig,
			humanReason:    fmt.Sprintf("Configured gate policy explicitly denies %s %s on %q.", c.Method, safePath, gate.Command),
			triggerSegment: trigger,
			targetResource: target,
			rollbackHint:   rollbackHintDeniedNotExecuted,
		})
		return
	}

	isWrite := !larkCallRead(req.config.Gates, c) || isHTTPWriteMethod(c.Method) || larkDeletionCall(c)
	if isWrite {
		if req.origin == originInbox || g.profile.denyOutbound {
			buckets.ruleDenies = append(buckets.ruleDenies, gatewayFinding{
				reasonCode:     reasonCodeRuleDenyInboxOutbound,
				humanReason:    fmt.Sprintf("Outbound write %s %s is denied in this inbox/outbound-restricted policy profile.", c.Method, safePath),
				triggerSegment: trigger,
				targetResource: target,
				rollbackHint:   rollbackHintDeniedNotExecuted,
			})
			return
		}
		if isCompound {
			buckets.compoundWriteDenies = append(buckets.compoundWriteDenies, gatewayFinding{
				reasonCode:     reasonCodeCompoundWriteDeny,
				humanReason:    fmt.Sprintf("Gated write %s %s is forbidden inside a compound or piped command; split it into a standalone command.", c.Method, safePath),
				triggerSegment: trigger,
				targetResource: target,
				rollbackHint:   rollbackHintDeniedNotExecuted,
			})
			return
		}
		// Single unambiguous contract for explicit standalone allow rules:
		// only when the profile honors explicit standalone user allow rules AND the call
		// matched an explicit LarkRule{Action: "allow"} AND the session is not in a
		// confirm-writes boundary (space, remote, guest, plan, manual downgrade, dynamic).
		if g.profile.honorExplicitStandaloneAllowRules &&
			!g.profile.strictOutboundConfirm &&
			!req.inSpace && !req.remote && !req.guest &&
			req.permissionMode != proto.ModePlan && !req.manualDowngrade &&
			!anyDynamic && !c.queryUnknown && !c.fileBody && !c.dataInQuery &&
			decision == "allow" && explicitAllowRuleMatched(req.config, c) {
			f := gatewayFinding{
				reasonCode:     reasonCodeExplicitRuleAllow,
				humanReason:    fmt.Sprintf("Standalone gated call %s %s matched an explicit user allow rule.", c.Method, safePath),
				triggerSegment: trigger,
				targetResource: target,
				rollbackHint:   rollbackHintExplicitRuleAllow,
			}
			*standaloneExplicitAllow = &f
			return
		}
		f := gatewayFinding{
			reasonCode:     reasonCodeStandaloneWriteApproval,
			humanReason:    fmt.Sprintf("Standalone gated write %s %s on %q requires explicit owner approval.", c.Method, safePath, gate.Command),
			triggerSegment: trigger,
			targetResource: target,
			rollbackHint:   rollbackHintIrreversibleManualComp,
		}
		*standaloneWrite = &f
		return
	}

	if decision != "allow" || !larkCallCanBypass(req.config.Gates, c) || anyDynamic {
		buckets.tier2Reasons = append(buckets.tier2Reasons, gatewayFinding{
			reasonCode:     reasonCodeConfirmRuleApproval,
			humanReason:    fmt.Sprintf("Gated call %s %s on %q is not explicitly allowlisted for silent read-only execution.", c.Method, safePath, gate.Command),
			triggerSegment: trigger,
			targetResource: target,
			rollbackHint:   rollbackHintUnprovenReadOnlySplit,
		})
	}
}

func (g *permissionTierGateway) inspectLarkCLICallPass1(
	args []string,
	anyDynamic bool,
	req gatewayRequest,
	isCompound bool,
	buckets *gatewayBuckets,
	standaloneWrite **gatewayFinding,
	standaloneExplicitAllow **gatewayFinding,
) {
	trigger := redactLarkCLISubcommand(args)
	c, denyReason, ok := parseLarkCLIWithOpts(args, req.risk, larkDownloadOpts{remote: req.remote})
	if denyReason != "" {
		buckets.ruleDenies = append(buckets.ruleDenies, gatewayFinding{
			reasonCode:     reasonCodeRuleDenyCLIAdmin,
			humanReason:    "Administrative lark-cli profile, auth, or config mutation is denied.",
			triggerSegment: trigger,
			targetResource: "cli:lark-cli",
			rollbackHint:   rollbackHintDeniedNotExecuted,
		})
		return
	}
	if !ok {
		if isCompound {
			buckets.compoundWriteDenies = append(buckets.compoundWriteDenies, gatewayFinding{
				reasonCode:     reasonCodeCompoundWriteDeny,
				humanReason:    "Unclassifiable lark-cli call inside a compound command is denied; run it as a standalone command.",
				triggerSegment: trigger,
				targetResource: "cli:lark-cli",
				rollbackHint:   rollbackHintDeniedNotExecuted,
			})
			return
		}
		buckets.tier2Reasons = append(buckets.tier2Reasons, gatewayFinding{
			reasonCode:     reasonCodeUnknownSubcommand,
			humanReason:    "lark-cli subcommand could not be statically classified as read-only.",
			triggerSegment: trigger,
			targetResource: "cli:lark-cli",
			rollbackHint:   rollbackHintUnprovenReadOnlySplit,
		})
		return
	}

	safePath := sanitizeRoutePath(c.Path)
	target := "cli:lark-cli:" + strings.TrimPrefix(safePath, "/")
	decision := larkDecision(req.config, c)
	if decision == "deny" {
		buckets.ruleDenies = append(buckets.ruleDenies, gatewayFinding{
			reasonCode:     reasonCodeRuleDenyConfig,
			humanReason:    fmt.Sprintf("Configured policy explicitly denies lark-cli %s.", safePath),
			triggerSegment: trigger,
			targetResource: target,
			rollbackHint:   rollbackHintDeniedNotExecuted,
		})
		return
	}

	isWrite := !c.cliRead() || larkKnownWrite(c) || c.isCLIResourceDownload()
	if isWrite {
		if req.origin == originInbox || g.profile.denyOutbound {
			buckets.ruleDenies = append(buckets.ruleDenies, gatewayFinding{
				reasonCode:     reasonCodeRuleDenyInboxOutbound,
				humanReason:    fmt.Sprintf("Outbound lark-cli write %s is denied in this inbox/outbound-restricted policy profile.", safePath),
				triggerSegment: trigger,
				targetResource: target,
				rollbackHint:   rollbackHintDeniedNotExecuted,
			})
			return
		}
		if isCompound {
			buckets.compoundWriteDenies = append(buckets.compoundWriteDenies, gatewayFinding{
				reasonCode:     reasonCodeCompoundWriteDeny,
				humanReason:    fmt.Sprintf("Non-read lark-cli operation %s is forbidden inside a compound or piped command; split it into a standalone command.", safePath),
				triggerSegment: trigger,
				targetResource: target,
				rollbackHint:   rollbackHintDeniedNotExecuted,
			})
			return
		}
		if g.profile.honorExplicitStandaloneAllowRules &&
			!g.profile.strictOutboundConfirm &&
			!req.inSpace && !req.remote && !req.guest &&
			req.permissionMode != proto.ModePlan && !req.manualDowngrade &&
			!anyDynamic && !c.isCLIResourceDownload() && decision == "allow" && explicitAllowRuleMatched(req.config, c) {
			f := gatewayFinding{
				reasonCode:     reasonCodeExplicitRuleAllow,
				humanReason:    fmt.Sprintf("Standalone lark-cli call %s matched an explicit user allow rule.", safePath),
				triggerSegment: trigger,
				targetResource: target,
				rollbackHint:   rollbackHintExplicitRuleAllow,
			}
			*standaloneExplicitAllow = &f
			return
		}
		f := gatewayFinding{
			reasonCode:     reasonCodeStandaloneWriteApproval,
			humanReason:    fmt.Sprintf("Standalone lark-cli write %s requires explicit owner approval.", safePath),
			triggerSegment: trigger,
			targetResource: target,
			rollbackHint:   rollbackHintIrreversibleManualComp,
		}
		*standaloneWrite = &f
		return
	}

	if decision != "allow" || anyDynamic {
		buckets.tier2Reasons = append(buckets.tier2Reasons, gatewayFinding{
			reasonCode:     reasonCodeConfirmRuleApproval,
			humanReason:    fmt.Sprintf("lark-cli call %s requires owner confirmation under active rules.", safePath),
			triggerSegment: trigger,
			targetResource: target,
			rollbackHint:   rollbackHintUnprovenReadOnlySplit,
		})
	}
}

// explicitAllowRuleMatched reports whether c matched an explicit user-configured
// allow rule (not a fallback or blanket catch-all).
func explicitAllowRuleMatched(cfg proto.AssistantLark, c larkCall) bool {
	if c.CLI {
		rule, ok := firstLark(cfg.Rules, c)
		return ok && rule.Action == "allow"
	}
	if c.Gate < 0 || c.Gate >= len(cfg.Gates) {
		return false
	}
	rule, ok := firstLark(cfg.Gates[c.Gate].Rules, c)
	return ok && rule.Action == "allow"
}

func gatewayGateIndex(gates []proto.CommandGate, name string) int {
	if idx := gateOf(gates, name); idx >= 0 {
		return idx
	}
	trimmed := strings.TrimPrefix(name, "=")
	base := filepath.Base(trimmed)
	if base != "" && base != "." && base != "/" && base != trimmed {
		return gateOf(gates, base)
	}
	return -1
}

func findHTTPWriteMethodArg(args []string) (string, bool) {
	for _, a := range args {
		if isHTTPWriteMethod(a) {
			return strings.ToUpper(a), true
		}
	}
	return "", false
}

func isAllowedOpSubcommand(sub string) bool {
	switch sub {
	case "--version", "-v", "version", "whoami":
		return true
	default:
		return false
	}
}

func isHTTPWriteMethod(m string) bool {
	switch strings.ToUpper(m) {
	case "POST", "PUT", "PATCH", "DELETE":
		return true
	default:
		return false
	}
}

func forbiddenCurlFlag(arg string) (string, bool) {
	if gwForbiddenCurl[arg] {
		return arg, true
	}
	if key, _, inline := strings.Cut(arg, "="); inline && gwForbiddenCurl[key] {
		return key, true
	}
	for _, short := range []string{"-D", "-K", "-w"} {
		if strings.HasPrefix(arg, short) && len(arg) > len(short) {
			return short, true
		}
	}
	return "", false
}

func astIsCompound(tree *syntax.File) bool {
	if tree == nil {
		return false
	}
	if len(tree.Stmts) > 1 {
		return true
	}
	compound := false
	syntax.Walk(tree, func(node syntax.Node) bool {
		if compound || node == nil {
			return !compound
		}
		switch x := node.(type) {
		case *syntax.BinaryCmd, *syntax.Subshell, *syntax.Block,
			*syntax.ForClause, *syntax.WhileClause, *syntax.IfClause,
			*syntax.CaseClause, *syntax.CoprocClause, *syntax.FuncDecl,
			*syntax.CmdSubst, *syntax.ProcSubst:
			compound = true
		case *syntax.Stmt:
			if x.Background || x.Coprocess {
				compound = true
			}
		}
		return !compound
	})
	return compound
}

func markPipedStage(stmt *syntax.Stmt, piped map[*syntax.CallExpr]bool) {
	if stmt == nil {
		return
	}
	switch c := stmt.Cmd.(type) {
	case *syntax.CallExpr:
		piped[c] = true
	case *syntax.BinaryCmd:
		if c.Op == syntax.Pipe || c.Op == syntax.PipeAll {
			markPipedStage(c.X, piped)
			markPipedStage(c.Y, piped)
		}
	}
}

func stripShellQuotesAndEscapes(s string) string {
	return strings.NewReplacer("'", "", `"`, "", `\`, "").Replace(s)
}

func splitRawCommandSegments(s string) []string {
	return strings.FieldsFunc(s, func(r rune) bool {
		return r == ';' || r == '|' || r == '&' || r == '\n'
	})
}

func rawVarConcatMentionsCLIConfig(cmd string) bool {
	if !strings.Contains(cmd, "=") || !strings.Contains(cmd, "lark-cli") {
		return false
	}
	vars := map[string]string{}
	for _, tok := range strings.FieldsFunc(cmd, func(r rune) bool {
		return r == ' ' || r == '\t' || r == '\n' || r == ';'
	}) {
		if isAssignment(tok) {
			k, v, _ := strings.Cut(tok, "=")
			vars[k] = strings.Trim(v, `"'`)
		}
	}
	if len(vars) == 0 {
		return false
	}
	expanded := larkExpandForConfigCheck(cmd, vars, !strings.Contains(cmd, "HOME="))
	return larkMentionsConfigPath(expanded)
}

// rawPrintNode is used ONLY for internal Pass 1 heredoc inspection, never for user-visible output.
func rawPrintNode(node syntax.Node) string {
	if node == nil {
		return ""
	}
	var b strings.Builder
	if err := syntax.NewPrinter().Print(&b, node); err != nil {
		return ""
	}
	return b.String()
}
