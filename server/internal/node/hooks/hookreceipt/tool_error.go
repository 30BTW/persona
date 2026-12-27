package hookreceipt

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/node/hooks/hookwire"
)

const (
	// ToolErrorAntidoteMaxBytes caps a single first-error hint attached to
	// PostToolUseFailure additionalContext.
	ToolErrorAntidoteMaxBytes = 256

	toolErrorRPCTimeout       = 150 * time.Millisecond
	toolErrorErrorSigMaxBytes = 96
	toolErrorMaxSessions      = 256
	toolErrorMaxItemsPerSess  = 64
	toolErrorScopeTokenMaxLen = 32
)

type toolErrorSession struct {
	seen     map[string]bool
	order    []string
	lastSeen time.Time
}

type toolErrorCache struct {
	sessions map[string]*toolErrorSession
}

func (q *Queue) markToolErrorSeen(session, itemID string) bool {
	session = strings.TrimSpace(session)
	itemID = strings.TrimSpace(itemID)
	if session == "" || itemID == "" {
		return false
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.toolErrors == nil {
		q.toolErrors = &toolErrorCache{sessions: make(map[string]*toolErrorSession)}
	}
	now := time.Now()
	s := q.toolErrors.sessions[session]
	if s == nil {
		if len(q.toolErrors.sessions) >= toolErrorMaxSessions {
			var oldestKey string
			var oldestTime time.Time
			first := true
			for k, v := range q.toolErrors.sessions {
				if first || v.lastSeen.Before(oldestTime) {
					oldestKey, oldestTime, first = k, v.lastSeen, false
				}
			}
			delete(q.toolErrors.sessions, oldestKey)
		}
		s = &toolErrorSession{seen: make(map[string]bool), lastSeen: now}
		q.toolErrors.sessions[session] = s
	}
	s.lastSeen = now
	if s.seen[itemID] {
		return false
	}
	s.seen[itemID] = true
	s.order = append(s.order, itemID)
	for len(s.order) > toolErrorMaxItemsPerSess {
		evicted := s.order[0]
		s.order = s.order[1:]
		delete(s.seen, evicted)
	}
	return true
}

func (q *Queue) resetToolErrorsLocked(session string) {
	if q.toolErrors == nil || session == "" {
		return
	}
	delete(q.toolErrors.sessions, session)
}

// ToolError queries the assistant's read-only memory.recall(trigger="tool_error")
// bridge after a local shell or CLI PostToolUseFailure. It enforces a strict
// timeout, fails open on any error, caps the attached antidote at 256 UTF-8
// bytes, and deduplicates each (session_id, item_id) once per session.
func (q *Queue) ToolError(ctx context.Context, in hookwire.Input, out any, call callFunc) any {
	if q == nil || call == nil || in.SessionID == "" || ctx.Err() != nil {
		return out
	}
	scope, sig, ok := ExtractToolError(in)
	if !ok {
		return out
	}
	receipt, ok := out.(result)
	if out != nil && !ok {
		return out
	}
	rctx, cancel := context.WithTimeout(ctx, toolErrorRPCTimeout)
	defer cancel()
	req := assistantwire.ToolErrorRecallQuery{
		SessionID: in.SessionID,
		ToolName:  in.ToolName,
		ToolScope: scope,
		ErrorSig:  sig,
		Cwd:       in.Cwd,
	}
	var reply assistantwire.ToolErrorRecallReply
	if err := call(rctx, assistantwire.NodeToolErrorRecall, req, &reply); err != nil || rctx.Err() != nil {
		return out
	}
	antidote := trimUTF8Bytes(collapseLine(reply.Antidote), ToolErrorAntidoteMaxBytes)
	if antidote == "" {
		return out
	}
	itemID := strings.TrimSpace(string(reply.ItemID))
	if itemID == "" {
		itemID = scope + ":" + sig
	}
	if !q.markToolErrorSeen(in.SessionID.String(), itemID) {
		return out
	}
	receipt.Output.Event = "PostToolUseFailure"
	if receipt.Output.Text != "" {
		receipt.Output.Text += "\n\n" + antidote
	} else {
		receipt.Output.Text = antidote
	}
	return receipt
}

// ExtractToolError derives a canonical (tool_scope, error_sig) pair from a
// local shell or CLI PostToolUseFailure hook input. Persona MCP tools, user
// interrupts and non-shell tools are skipped.
func ExtractToolError(in hookwire.Input) (scope, sig string, ok bool) {
	if in.HookEventName != "PostToolUseFailure" || in.IsInterrupt {
		return "", "", false
	}
	if _, persona := compat.PersonaMCPTool(in.ToolName); persona || in.ToolName == "" {
		return "", "", false
	}
	fallbackScope, shellTool := localShellFallbackScope(in.ToolName)
	if !shellTool {
		return "", "", false
	}
	cmd := extractCommandText(in.ToolInput)
	scope = deriveToolScope(cmd, fallbackScope)
	rawErr := strings.TrimSpace(in.FailureDetail)
	if rawErr == "" {
		rawErr = extractErrorText(in.ToolResponse)
	}
	sig = NormalizeErrorSig(rawErr)
	if scope == "" || sig == "" {
		return "", "", false
	}
	return scope, sig, true
}

func localShellFallbackScope(toolName string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(toolName)) {
	case "bash", "shell", "sh", "zsh":
		return "shell:bash", true
	case "powershell", "pwsh":
		return "shell:powershell", true
	default:
		return "", false
	}
}

func extractCommandText(raw hookwire.Payload) string {
	if len(raw) == 0 {
		return ""
	}
	var fields struct {
		Command string `json:"command"`
		Cmd     string `json:"cmd"`
	}
	if json.Unmarshal(raw, &fields) != nil {
		return ""
	}
	if strings.TrimSpace(fields.Command) != "" {
		return fields.Command
	}
	return fields.Cmd
}

func deriveToolScope(command, fallback string) string {
	words := splitShellWords(command)
	for i := 0; i < len(words); i++ {
		tok := words[i]
		if tok == "" {
			continue
		}
		if isEnvAssignment(tok) {
			continue
		}
		base := strings.ToLower(filepath.Base(tok))
		switch base {
		case "sudo", "env", "time", "command", "nohup", "nice", "exec":
			i = skipWrapperOptions(base, words, i+1) - 1
			continue
		}
		if strings.Contains(base, "persona") {
			return fallback
		}
		clean := sanitizeScopeToken(base)
		if clean == "" {
			continue
		}
		switch clean {
		case "bash", "zsh", "sh", "fish", "powershell", "pwsh":
			return "shell:" + clean
		case "docker", "podman", "nerdctl", "colima":
			return "runtime:" + clean
		case "ssh", "scp", "rsync", "sftp":
			return "host:" + clean
		default:
			return "cli:" + clean
		}
	}
	return fallback
}

func splitShellWords(command string) []string {
	var words []string
	var cur strings.Builder
	inWord := false
	var quote byte
	for i := 0; i < len(command); i++ {
		c := command[i]
		if quote != 0 {
			if quote == '"' && c == '\\' && i+1 < len(command) {
				next := command[i+1]
				if next == '"' || next == '\\' || next == '$' || next == '`' {
					cur.WriteByte(next)
					i++
					continue
				}
			}
			if c == quote {
				quote = 0
				continue
			}
			cur.WriteByte(c)
			continue
		}
		switch c {
		case ' ', '\t', '\n', '\r':
			if inWord {
				words = append(words, cur.String())
				cur.Reset()
				inWord = false
			}
		case '\'', '"':
			quote = c
			inWord = true
		case '\\':
			inWord = true
			if i+1 < len(command) {
				i++
				cur.WriteByte(command[i])
			}
		default:
			cur.WriteByte(c)
			inWord = true
		}
	}
	if inWord {
		words = append(words, cur.String())
	}
	return words
}

func isEnvAssignment(tok string) bool {
	eq := strings.IndexByte(tok, '=')
	if eq <= 0 {
		return false
	}
	for i := 0; i < eq; i++ {
		c := tok[i]
		if i == 0 {
			if !((c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || c == '_') {
				return false
			}
		} else if !((c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '_') {
			return false
		}
	}
	return true
}

func skipWrapperOptions(wrapper string, words []string, i int) int {
	for i < len(words) {
		w := words[i]
		if w == "--" {
			return i + 1
		}
		if w == "-" {
			if wrapper == "env" {
				i++
				continue
			}
			return i
		}
		if !strings.HasPrefix(w, "-") {
			return i
		}
		if strings.HasPrefix(w, "--") {
			flag, _, inline := strings.Cut(w, "=")
			i++
			if !inline && wrapperLongTakesValue(wrapper, flag) && i < len(words) {
				i++
			}
			continue
		}
		i++
		if wrapperShortClusterTakesNext(wrapper, w[1:]) && i < len(words) {
			i++
		}
	}
	return i
}

func wrapperLongTakesValue(wrapper, flag string) bool {
	switch wrapper {
	case "env":
		switch flag {
		case "--unset", "--chdir", "--argv0", "--block-signal", "--default-signal", "--ignore-signal":
			return true
		}
	case "sudo":
		switch flag {
		case "--user", "--group", "--host", "--prompt", "--role", "--type",
			"--close-from", "--command-timeout", "--other-user", "--chdir", "--chroot":
			return true
		}
	case "nice":
		return flag == "--adjustment"
	case "time":
		return flag == "--format" || flag == "--output"
	}
	return false
}

func wrapperShortClusterTakesNext(wrapper, cluster string) bool {
	var valued string
	switch wrapper {
	case "env":
		valued = "uCPa"
	case "sudo":
		valued = "ughprtCTUDR"
	case "nice":
		valued = "n"
	case "time":
		valued = "fo"
	case "exec":
		valued = "a"
	default:
		return false
	}
	for j := 0; j < len(cluster); j++ {
		if strings.IndexByte(valued, cluster[j]) >= 0 {
			return j == len(cluster)-1
		}
	}
	return false
}

func sanitizeScopeToken(raw string) string {
	var b strings.Builder
	for _, r := range raw {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_' || r == '.' {
			b.WriteRune(r)
			if b.Len() >= toolErrorScopeTokenMaxLen {
				break
			}
		}
	}
	return strings.Trim(b.String(), ".-_")
}

func extractErrorText(raw hookwire.Payload) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return strings.TrimSpace(s)
	}
	var obj struct {
		Stderr  string `json:"stderr"`
		Detail  string `json:"error"`
		Message string `json:"message"`
		Output  string `json:"output"`
		Stdout  string `json:"stdout"`
	}
	if json.Unmarshal(raw, &obj) != nil {
		return ""
	}
	for _, cand := range []string{obj.Stderr, obj.Detail, obj.Message, obj.Output, obj.Stdout} {
		if strings.TrimSpace(cand) != "" {
			return cand
		}
	}
	return ""
}

// NormalizeErrorSig collapses free-form failure text into a compact, lowercase
// underscore-delimited signature (<= 96 bytes) matching memory.recall's O(1)
// tool_error index key format.
func NormalizeErrorSig(raw string) string {
	raw = strings.ToLower(strings.TrimSpace(raw))
	if raw == "" {
		return ""
	}
	var b strings.Builder
	inSep := false
	for _, r := range raw {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			if inSep && b.Len() > 0 {
				if b.Len()+1 > toolErrorErrorSigMaxBytes {
					break
				}
				b.WriteByte('_')
			}
			if b.Len()+1 > toolErrorErrorSigMaxBytes {
				break
			}
			b.WriteRune(r)
			inSep = false
		} else if b.Len() > 0 {
			inSep = true
		}
	}
	return strings.Trim(b.String(), "_")
}

func collapseLine(s string) string {
	return strings.Join(strings.Fields(strings.TrimSpace(s)), " ")
}

func trimUTF8Bytes(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	n := maxBytes
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return strings.TrimSpace(s[:n])
}
