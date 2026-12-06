package node

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
	"mvdan.cc/sh/v3/syntax"
)

// ---- Redaction & Payload Sanitization Helpers ----

var (
	gwSafeIdentRe    = lazyre.New(`^[A-Za-z_][A-Za-z0-9_]*$`)
	gwScrubBearerRe  = lazyre.New(`(?i)\b(bearer|basic|token)\s+[A-Za-z0-9._~+/=-]{4,}`)
	gwScrubKeyValRe  = lazyre.New(`(?i)\b([A-Za-z0-9_.-]*(?:pass(?:word)?|secret|token|api[_-]?key|auth(?:orization)?|credential)[A-Za-z0-9_.-]*)\s*[:=]\s*[^\s,;\]})'"]+`)
	gwScrubJSONObjRe = lazyre.New(`\{[^{}]+\}`)
	gwScrubQuotedRe  = lazyre.New(`'[^']+'|"[^"]+"`)
	// Closed allowlist of fixed static API route segments safe to display in redacted reasons.
	// Any segment outside this closed set is unconditionally replaced with "[segment]".
	gwSafeStaticRouteSegments = map[string]bool{
		"v1": true, "v2": true, "v3": true, "v4": true,
		"api": true, "open-apis": true,
		"me": true, "messages": true, "message": true,
		"chats": true, "chat": true, "feeds": true, "feed": true,
		"users": true, "user": true, "docs": true, "doc": true, "docx": true,
		"wiki": true, "sheets": true, "bitable": true,
		"calendar": true, "events": true, "tasks": true, "minutes": true,
		"drive": true, "files": true, "search": true,
		"health": true, "status": true, "version": true, "help": true,
		"reply": true, "replies": true, "reactions": true, "members": true,
		"items": true, "conversations": true, "threads": true, "im": true,
		"auth": true,
		"list": true, "get": true, "create": true, "update": true, "delete": true, "send": true,
	}
)

// redactNodeTrigger produces a structural, payload-free trigger label for any AST node.
func redactNodeTrigger(node syntax.Node, gates []proto.CommandGate) string {
	if node == nil {
		return "shell_node [redacted]"
	}
	switch x := node.(type) {
	case *syntax.CallExpr:
		if len(x.Args) == 0 {
			if len(x.Assigns) > 0 {
				return redactNodeTrigger(x.Assigns[0], gates)
			}
			return "call [redacted]"
		}
		words := make([]string, len(x.Args))
		for i, arg := range x.Args {
			words[i], _ = executionWord(arg)
		}
		return redactCommandWords(words, gates)
	case *syntax.Redirect:
		return fmt.Sprintf("redirect:%s [target redacted]", redirectOpLabel(x.Op))
	case *syntax.Assign:
		return fmt.Sprintf("assign:%s [value redacted]", safeIdentName(x.Name))
	case *syntax.FuncDecl:
		return fmt.Sprintf("func:%s [body redacted]", safeIdentName(x.Name))
	case *syntax.CmdSubst:
		return "cmd_subst:$(...) [redacted]"
	case *syntax.ProcSubst:
		return "proc_subst:<(...) [redacted]"
	case *syntax.ParamExp:
		return fmt.Sprintf("param_exp:$%s", safeIdentName(x.Param))
	case *syntax.ArithmExp:
		return "arithm_exp:$((...)) [redacted]"
	case *syntax.ExtGlob:
		return "extglob [redacted]"
	case *syntax.BraceExp:
		return "brace_exp [redacted]"
	case *syntax.Subshell:
		return "subshell:(...) [redacted]"
	case *syntax.Block:
		return "block:{...} [redacted]"
	case *syntax.ForClause:
		return "control_flow:for [redacted]"
	case *syntax.WhileClause:
		return "control_flow:while [redacted]"
	case *syntax.IfClause:
		return "control_flow:if [redacted]"
	case *syntax.CaseClause:
		return "control_flow:case [redacted]"
	case *syntax.CoprocClause:
		return "control_flow:coproc [redacted]"
	case *syntax.DeclClause:
		variant := "decl"
		if x.Variant != nil && gwSafeIdentRe.MatchString(x.Variant.Value) {
			variant = x.Variant.Value
		}
		return fmt.Sprintf("decl:%s [redacted]", variant)
	case *syntax.TestClause:
		return "control_flow:test [redacted]"
	case *syntax.ArithmCmd:
		return "control_flow:arithm [redacted]"
	case *syntax.TimeClause:
		return "control_flow:time [redacted]"
	case *syntax.LetClause:
		return "control_flow:let [redacted]"
	case *syntax.BinaryCmd:
		return fmt.Sprintf("binary_cmd:%s [redacted]", x.Op.String())
	case *syntax.Stmt:
		if x.Background {
			return "stmt:background [redacted]"
		}
		if x.Coprocess {
			return "stmt:coproc [redacted]"
		}
		if x.Negated {
			return "stmt:negated [redacted]"
		}
		return "stmt [redacted]"
	default:
		return "shell_expr [redacted]"
	}
}

func redactCommandWords(words []string, gates []proto.CommandGate) string {
	if len(words) == 0 {
		return "call [redacted]"
	}
	eff := words
	if len(eff) >= 3 && eff[0] == "timeout" && timeoutArg.MatchString(eff[1]) {
		eff = eff[2:]
	}
	cmd := strings.TrimPrefix(eff[0], "=")
	base := filepath.Base(cmd)
	if !gwCmdNameRe.MatchString(base) {
		return "command [redacted]"
	}
	if gateIdx := gatewayGateIndex(gates, cmd); gateIdx >= 0 {
		gate := gates[gateIdx]
		if gateUsageRequested(eff[1:]) {
			return fmt.Sprintf("%s %s", gate.Command, eff[1])
		}
		if len(eff) >= 3 && httpMethod.MatchString(strings.ToUpper(eff[1])) && strings.HasPrefix(eff[2], "/") {
			return fmt.Sprintf("%s %s %s [payload redacted]", gate.Command, strings.ToUpper(eff[1]), sanitizeRoutePath(eff[2]))
		}
		return fmt.Sprintf("%s [args redacted]", gate.Command)
	}
	if isLarkCLI(cmd) {
		return redactLarkCLISubcommand(eff[1:])
	}
	return base + " [args redacted]"
}

func redactLarkCLISubcommand(args []string) string {
	var sub []string
	for _, a := range args {
		if strings.HasPrefix(a, "-") {
			break
		}
		if gwCmdNameRe.MatchString(strings.TrimPrefix(a, "+")) {
			sub = append(sub, a)
			if len(sub) == 2 {
				break
			}
		} else {
			break
		}
	}
	if len(sub) == 0 {
		return "lark-cli [args redacted]"
	}
	return "lark-cli " + strings.Join(sub, " ") + " [args redacted]"
}

func redactCallListSummary(calls []*syntax.CallExpr, gates []proto.CommandGate) string {
	if len(calls) == 0 {
		return "shell_command [redacted]"
	}
	var names []string
	for _, c := range calls {
		if len(c.Args) == 0 {
			continue
		}
		w, _ := executionWord(c.Args[0])
		base := filepath.Base(strings.TrimPrefix(w, "="))
		if base == "timeout" && len(c.Args) >= 3 {
			w2, _ := executionWord(c.Args[2])
			base = filepath.Base(strings.TrimPrefix(w2, "="))
		}
		if !gwCmdNameRe.MatchString(base) {
			base = "cmd"
		}
		names = append(names, base)
		if len(names) >= 4 {
			break
		}
	}
	if len(names) == 0 {
		return "shell_command [redacted]"
	}
	return "commands:" + strings.Join(names, ";")
}

func sanitizeRoutePath(p string) string {
	route, _, _ := strings.Cut(p, "?")
	route, _, _ = strings.Cut(route, "#")
	if route == "" {
		return "/"
	}
	parts := strings.Split(strings.TrimPrefix(route, "/"), "/")
	out := make([]string, 0, len(parts))
	for _, seg := range parts {
		if seg == "" {
			continue
		}
		if gwSafeStaticRouteSegments[seg] {
			out = append(out, seg)
		} else {
			out = append(out, "[segment]")
		}
	}
	if len(out) == 0 {
		return "/"
	}
	return "/" + strings.Join(out, "/")
}

func redirectOpLabel(op syntax.RedirOperator) string {
	switch op {
	case syntax.RdrOut:
		return ">"
	case syntax.AppOut:
		return ">>"
	case syntax.RdrIn:
		return "<"
	case syntax.RdrInOut:
		return "<>"
	case syntax.DplIn:
		return "<&"
	case syntax.DplOut:
		return ">&"
	case syntax.ClbOut:
		return ">|"
	case syntax.Hdoc:
		return "<<"
	case syntax.DashHdoc:
		return "<<-"
	case syntax.WordHdoc:
		return "<<<"
	case syntax.RdrAll:
		return "&>"
	case syntax.AppAll:
		return "&>>"
	default:
		return "redir"
	}
}

func safeIdentName(lit *syntax.Lit) string {
	if lit != nil && gwSafeIdentRe.MatchString(lit.Value) {
		return lit.Value
	}
	return "var"
}

// scrubSensitiveLiterals is a defense-in-depth sanitizer ensuring no bearer
// token, key=value secret, raw JSON payload, or quoted literal leaks through
// any verdict explanation field.
func scrubSensitiveLiterals(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	s = gwScrubBearerRe.ReplaceAllString(s, "$1 [redacted]")
	s = gwScrubKeyValRe.ReplaceAllString(s, "$1=[redacted]")
	s = gwScrubJSONObjRe.ReplaceAllString(s, "[payload redacted]")
	s = gwScrubQuotedRe.ReplaceAllString(s, "[redacted]")
	runes := []rune(s)
	if len(runes) > 200 {
		return string(runes[:200]) + "..."
	}
	return s
}
