//persona:layer library
package main

import (
	"bytes"
	"errors"
	"io"
	"net/netip"
	"os"
	"regexp"
	"strconv"
	"strings"
)

const (
	maxStatusFileBytes = 256 * 1024 // 256 KiB ceiling for status.json
	maxLogReadBytes    = 64 * 1024  // read at most the trailing 64 KiB of backup.log
	maxLogRenderRunes  = 3200       // keep rendered log block compact on mobile and web
)

var (
	reAuthHeader = regexp.MustCompile(`(?i)\b(Bearer|Basic)(\s+)([A-Za-z0-9._~+/=-]+)`)
	reQuotedKV   = regexp.MustCompile(`(?im)(["']?[A-Za-z0-9_.-]*(?:password|passwd|secret|token|api[_-]?key|access[_-]?key|private[_-]?key|authorization|cookie)[A-Za-z0-9_.-]*["']?\s*[:=]\s*)(?:"(?:[^"\\\r\n]|\\[^\r\n])*"|'(?:[^'\\\r\n]|\\[^\r\n])*'|"(?:[^"\\\r\n]|\\[^\r\n])*\\?\r?$|'(?:[^'\\\r\n]|\\[^\r\n])*\\?\r?$)`)
	reUnquotedKV = regexp.MustCompile(`(?i)(["']?[A-Za-z0-9_.-]*(?:password|passwd|secret|token|api[_-]?key|access[_-]?key|private[_-]?key|authorization|cookie)[A-Za-z0-9_.-]*["']?\s*[:=]\s*)([^\s"',}\]]+)`)
	reTokenPref  = regexp.MustCompile(`\b(jd_[A-Za-z0-9_-]{8,}|sk-[A-Za-z0-9_-]{8,}|gh[pousr]_[A-Za-z0-9_]{12,}|AKIA[0-9A-Z]{16})\b`)
	rePEMBlock   = regexp.MustCompile(`(?s)-----BEGIN [^-]+-----.*?-----END [^-]+-----`)
	reCtrlUnsafe = regexp.MustCompile(`[\x00-\x08\x0b\x0c\x0e-\x1f\x7f]`)
)

// redactURLUserinfo scrubs userinfo (user:password@ or token@) from URLs up to the
// last '@' before the authority terminator, so passwords containing '@' or ':' and
// token-only userinfo never leak while adjacent URLs remain intact.
func redactURLUserinfo(s string) string {
	var out strings.Builder
	for i := 0; i < len(s); {
		idx := strings.Index(s[i:], "://")
		if idx < 0 {
			out.WriteString(s[i:])
			break
		}
		authStart := i + idx + 3
		out.WriteString(s[i:authStart])
		rest := s[authStart:]
		end := 0
		for end < len(rest) {
			b := rest[end]
			if b == '/' || b == '?' || b == '#' || b == ' ' || b == '\t' || b == '\r' || b == '\n' ||
				b == '"' || b == '\'' || b == ')' || b == ']' || b == '>' || b == ',' || b == ';' {
				break
			}
			if b == ':' && strings.HasPrefix(rest[end:], "://") {
				for end > 0 {
					p := rest[end-1]
					if (p >= 'a' && p <= 'z') || (p >= 'A' && p <= 'Z') || (p >= '0' && p <= '9') || p == '+' || p == '-' || p == '.' {
						end--
					} else {
						break
					}
				}
				break
			}
			end++
		}
		authority := rest[:end]
		if at := strings.LastIndexByte(authority, '@'); at >= 0 {
			out.WriteString("[REDACTED]@")
			out.WriteString(authority[at+1:])
			i = authStart + end
		} else {
			i = authStart
		}
	}
	return out.String()
}

// RedactSensitive strips credentials, tokens, URL passwords, JSON/quoted secrets with spaces,
// prefixed secret env vars, PEM blocks, and control characters before any log line or error
// string reaches Persona UI or Inbox surfaces.
func RedactSensitive(s string) string {
	if s == "" {
		return ""
	}
	out := rePEMBlock.ReplaceAllString(s, "[REDACTED_PEM]")
	out = redactURLUserinfo(out)
	out = reAuthHeader.ReplaceAllString(out, "${1}${2}[REDACTED]")
	out = reQuotedKV.ReplaceAllString(out, `${1}"[REDACTED]"`)
	out = reUnquotedKV.ReplaceAllStringFunc(out, func(match string) string {
		sub := reUnquotedKV.FindStringSubmatch(match)
		if len(sub) < 3 || strings.HasPrefix(sub[2], "[REDACTED") {
			return match
		}
		return sub[1] + "[REDACTED]"
	})
	out = reTokenPref.ReplaceAllString(out, "[REDACTED]")
	out = reCtrlUnsafe.ReplaceAllString(out, "")
	return out
}

// readBoundedFile reads at most maxBytes from path, rejecting files that exceed the cap.
func readBoundedFile(path string, maxBytes int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	data, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, errors.New("file exceeds maximum allowed size")
	}
	return data, nil
}

// readTailLines reads up to maxLines trailing non-empty lines from path, reading at most
// maxLogReadBytes from the end of the file, and redacts sensitive material from each line.
func readTailLines(path string, maxLines int) ([]string, error) {
	if path == "" || maxLines <= 0 {
		return nil, nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	size := info.Size()
	if size == 0 {
		return nil, nil
	}
	offset := int64(0)
	if size > maxLogReadBytes {
		offset = size - maxLogReadBytes
	}
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return nil, err
	}
	buf, err := io.ReadAll(io.LimitReader(f, maxLogReadBytes))
	if err != nil {
		return nil, err
	}
	// If we seeked into the middle of a line, drop the leading partial fragment.
	if offset > 0 {
		if idx := bytes.IndexByte(buf, '\n'); idx >= 0 {
			buf = buf[idx+1:]
		}
	}

	rawLines := strings.Split(strings.ReplaceAll(string(buf), "\r\n", "\n"), "\n")
	filtered := make([]string, 0, len(rawLines))
	for _, ln := range rawLines {
		cleaned := strings.TrimRight(RedactSensitive(ln), " \t")
		if strings.TrimSpace(cleaned) == "" {
			continue
		}
		filtered = append(filtered, cleaned)
	}
	if len(filtered) > maxLines {
		filtered = filtered[len(filtered)-maxLines:]
	}
	return filtered, nil
}

const (
	pathFirst      = `[^ \t\r\n"'<>|;,:,\(\)\[\]]`
	pathRest       = `[^\t\r\n"'<>|;,:,\(\)\[\]]`
	sshBracketHost = `\[[0-9A-Fa-f:.]*:[0-9A-Fa-f:.]*(?:%[A-Za-z0-9._-]+)?\]`
)

var (
	// reAnyURL scrubs whole URLs (database DSNs, SSH URLs, web links) before host or path
	// fragments can survive into assistant tool output.
	reAnyURL = regexp.MustCompile(`(?i)\b[a-z][a-z0-9+.-]*://[^\s"'<>]+`)
	// reWinUNCPath matches Windows UNC paths with literal or JSON-escaped backslashes,
	// including path segments with spaces.
	reWinUNCPath = regexp.MustCompile(`(?:\\\\){1,2}[A-Za-z0-9_.-]+(?:\\{1,2}` + pathFirst + pathRest + `*)+`)
	// reWinDrivePath matches Windows drive paths such as C:\Users\alice, C:\\Users\\alice
	// and C:\Program Files\Persona\status.json, including spaces in path segments.
	reWinDrivePath = regexp.MustCompile(`\b[A-Za-z]:(?:\\{1,2}|/)` + pathFirst + pathRest + `*`)
	// reSSHUserAtHost matches user@host[:port|:path] SSH targets (including bracketed IPv6
	// hosts with optional zone IDs or IPv4-mapped tails, and bare :: IPv6 literals) and
	// login-style account names.
	reSSHUserAtHost = regexp.MustCompile(`(^|[\s"'=(,:;{\[])[A-Za-z0-9][A-Za-z0-9._-]*@(?:` + sshBracketHost + `|::[0-9A-Fa-f:.]*(?:%[A-Za-z0-9._-]+)?|[A-Za-z0-9][A-Za-z0-9._-]*)(?::[0-9]{1,5}|:[^\s"'<>]+)?`)
	// reSSHHostAbsPath matches host:~/dir and host:/abs/dir SSH/rsync targets, including
	// bracketed IPv6 hosts and already-redacted user@host markers followed by a path.
	reSSHHostAbsPath = regexp.MustCompile(`(?:\b[A-Za-z0-9][A-Za-z0-9._-]*|` + sshBracketHost + `|\[REDACTED_SSH\]):~?/` + pathFirst + pathRest + `*`)
	// reSSHHostRelPath matches scp/rsync relative targets such as host:backups/hub or
	// [2001:db8::1]:backups/hub.
	reSSHHostRelPath = regexp.MustCompile(`(?:\b[A-Za-z0-9][A-Za-z0-9._-]*|` + sshBracketHost + `|\[REDACTED_SSH\]):[A-Za-z0-9._-]+/` + pathFirst + pathRest + `*`)
	// reHostContext matches host-like tokens after common connection phrases (hostnames with
	// a dot, hyphen, digit or localhost), preserving the leading phrase.
	reHostContext = regexp.MustCompile(`(?i)(\b(?:connect(?:ing)? to|dial(?:ing)?(?:\s+(?:tcp|udp))?|to host|hostname|host|ssh|scp|rsync)\s+)(?:[A-Za-z0-9][A-Za-z0-9._-]*[.-][A-Za-z0-9._-]*|[A-Za-z0-9][A-Za-z0-9._-]*[0-9][A-Za-z0-9._-]*|localhost)\b`)
	// reHostErrorPhrase catches a bare host alias in host ... timed out/refused/failed errors.
	reHostErrorPhrase = regexp.MustCompile(`(?i)(\b(?:to host|host|hostname)\s+)([A-Za-z0-9][A-Za-z0-9._-]*)(\s+(?:timed out|refused|unreachable|failed|denied|not found|not known|unavailable|name or service not known|no such host|nodename nor servname provided|temporary failure in name resolution|unknown host))`)
	// reHostnameAliasQuoted and reHostnameAliasBare scrub pure-word host aliases after
	// hostname/resolve and libpq host name / server at phrases, preserving the phrase and
	// trailing delimiter.
	reHostnameAliasQuoted = regexp.MustCompile(`(?i)(\b(?:could not resolve hostname|cannot resolve hostname|resolve hostname|resolve host|hostname|host\s+name|server\s+at)\s+)("[^"\r\n]*"|'[^'\r\n]*')([:;,.!?'"\)\]\}\s]|$)`)
	reHostnameAliasBare   = regexp.MustCompile(`(?i)(\b(?:could not resolve hostname|cannot resolve hostname|resolve hostname|resolve host|hostname|host\s+name|server\s+at)\s+)([A-Za-z0-9][A-Za-z0-9._-]*)([:;,.!?'"\)\]\}\s]|$)`)
	// reServerPortPhrase matches libpq "server at <alias>, port <port>" wording and redacts
	// both the host alias and the port while preserving the prefix, quotes and "port ".
	reServerPortPhrase = regexp.MustCompile(`(?i)(\bserver\s+at\s+)("[^"\r\n]*"|'[^'\r\n]*'|\[REDACTED_HOST\]|[A-Za-z0-9][A-Za-z0-9._-]*)(\s*,\s*port\s+)([0-9]{1,5})\b`)
	// reHostAliasQuoted and reHostAliasBarePunct scrub quoted aliases and bare aliases with
	// explicit punctuation/end-of-line after host/to host without touching ordinary prose such
	// as "Host access was denied".
	reHostAliasQuoted    = regexp.MustCompile(`(?i)(\b(?:to host|host)\s+)("[^"\r\n]*"|'[^'\r\n]*')([:;,.!?'"\)\]\}\s]|$)`)
	reHostAliasBarePunct = regexp.MustCompile(`(?i)(\b(?:to host|host)\s+)([A-Za-z0-9][A-Za-z0-9._-]*)([:;,.!?'"\)\]\}\r\n\t]|$)`)
	// reHostPortPhrase matches the standard OpenSSH "connect to host <alias> port <port>"
	// wording, redacting both the pure-word host alias and the port while keeping "port ".
	reHostPortPhrase = regexp.MustCompile(`(?i)(\b(?:to host|host|hostname)\s+)("[^"\r\n]*"|'[^'\r\n]*'|\[REDACTED_HOST\]|[A-Za-z0-9][A-Za-z0-9._-]*)(\s+port\s+)([0-9]{1,5})\b`)
	// Database authentication/role error user rules preserve the phrase prefix and replace
	// the user name with [REDACTED].
	reDBUserForQuoted = regexp.MustCompile(`(?i)(\bfor user\s+)("[^"\r\n]*"|'[^'\r\n]*')`)
	reDBUserForBare   = regexp.MustCompile(`(?i)(\bfor user\s+)([^\s"',;}\]\[]+)`)
	reUserQuoted      = regexp.MustCompile(`(?i)(\buser\s+)("[^"\r\n]*"|'[^'\r\n]*')`)
	reRoleQuoted      = regexp.MustCompile(`(?i)(\brole\s+)("[^"\r\n]*"|'[^'\r\n]*')`)
	reRoleBare        = regexp.MustCompile(`(?i)(\brole\s+)([^\s"',;}\]\[]+)(\s+(?:does not exist|already exists|not found|does not|is not))`)
	reUserAssign      = regexp.MustCompile(`(?i)(\b(?:pg)?(?:username|user|role)\s*[:=]\s*)("[^"\r\n]*"|'[^'\r\n]*'|[^\s"',;}\]\[]+)`)
	// reFQDN matches bare fully-qualified hostnames with common internal/public TLDs while
	// leaving ordinary file names such as status.json or backup.log intact.
	reFQDN = regexp.MustCompile(`(?i)\b(?:[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?\.)+(?:com|net|org|io|internal|local|lan|corp|home|arpa|example|test|invalid|co|ai|dev|cloud|edu|gov|info|biz|me|xyz|top|site|online|tech|app)\b`)
	// reHostPort matches host:port pairs starting with a letter so ISO timestamps stay intact.
	reHostPort = regexp.MustCompile(`\b[A-Za-z][A-Za-z0-9._-]*:[0-9]{1,5}\b`)
	// reIPv4 matches IPv4 addresses with an optional port.
	reIPv4 = regexp.MustCompile(`\b(?:25[0-5]|2[0-4][0-9]|1[0-9]{2}|[1-9]?[0-9])(?:\.(?:25[0-5]|2[0-4][0-9]|1[0-9]{2}|[1-9]?[0-9])){3}(?::[0-9]{1,5})?\b`)
	// rePortPhrase matches "port 22" style phrases so SSH/DB ports are never echoed.
	rePortPhrase = regexp.MustCompile(`(?i)\bport\s+[0-9]{1,5}\b`)
	// reMarkerPort drops a valid port that trails an already-redacted marker so repeated
	// redaction stays idempotent while out-of-range numeric suffixes stay preserved.
	reMarkerPort = regexp.MustCompile(`(\[REDACTED[^\]]*\]):([0-9]{1,5})\b`)
	// reUnixPath matches absolute and home-relative Unix paths (including path segments with
	// spaces) after a boundary so URL host/path pairs without a scheme are not partially preserved.
	reUnixPath = regexp.MustCompile(`(^|[\s"'=(,:;\[\]{}])((?:~[A-Za-z0-9._-]*)?/` + pathFirst + pathRest + `*)`)
)

func redactMarkerPort(s string) string {
	return reMarkerPort.ReplaceAllStringFunc(s, func(m string) string {
		sub := reMarkerPort.FindStringSubmatch(m)
		if len(sub) < 3 {
			return m
		}
		port, err := strconv.Atoi(sub[2])
		if err != nil || port < 1 || port > 65535 {
			return m
		}
		return sub[1]
	})
}

func isIPv6Delimiter(b byte) bool {
	if (b >= '0' && b <= '9') || (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') {
		return false
	}
	switch b {
	case '.', ':', '_', '%', '-':
		return false
	}
	return true
}

func redactIPv6Candidate(cand string) (string, bool) {
	if cand == "" {
		return "", false
	}
	if addr, err := netip.ParseAddr(cand); err == nil && addr.Is6() {
		return "[REDACTED_HOST]", true
	}
	idx := strings.LastIndexByte(cand, ':')
	if idx <= 0 || idx == len(cand)-1 {
		return "", false
	}
	portStr := cand[idx+1:]
	for i := 0; i < len(portStr); i++ {
		if portStr[i] < '0' || portStr[i] > '9' {
			return "", false
		}
	}
	addr, err := netip.ParseAddr(cand[:idx])
	if err != nil || !addr.Is6() {
		return "", false
	}
	if port, err := strconv.Atoi(portStr); err == nil && port >= 1 && port <= 65535 {
		return "[REDACTED_HOST]", true
	}
	return "[REDACTED_HOST]" + cand[idx:], true
}

func redactIPv6Token(tok string) (string, bool) {
	end := len(tok)
	for end > 0 {
		c := tok[end-1]
		if c == '.' || c == '!' || c == '?' {
			end--
			continue
		}
		if c == ':' && !(end >= 2 && tok[end-2] == ':') {
			end--
			continue
		}
		break
	}
	work := tok[:end]
	suffix := tok[end:]
	if rep, ok := redactIPv6Candidate(work); ok {
		return rep + suffix, true
	}
	for i := 0; i < len(work); i++ {
		if work[i] != ':' {
			continue
		}
		if i+1 < len(work) && work[i+1] == ':' {
			break
		}
		if i == 0 || i+1 >= len(work) {
			continue
		}
		if rep, ok := redactIPv6Candidate(work[i+1:]); ok {
			return work[:i+1] + rep + suffix, true
		}
	}
	return "", false
}

func bracketPortEnd(s string, start int) (int, bool) {
	if start >= len(s) || s[start] != ':' {
		return 0, false
	}
	i := start + 1
	j := i
	for j < len(s) && s[j] >= '0' && s[j] <= '9' {
		j++
	}
	if j-i < 1 || j-i > 5 {
		return 0, false
	}
	port, err := strconv.Atoi(s[i:j])
	if err != nil || port < 1 || port > 65535 {
		return 0, false
	}
	return j, true
}

func redactBracketedIPv6(s string) string {
	var b strings.Builder
	i := 0
	changed := false
	for i < len(s) {
		if s[i] != '[' {
			b.WriteByte(s[i])
			i++
			continue
		}
		rel := strings.IndexByte(s[i+1:], ']')
		if rel < 0 {
			b.WriteString(s[i:])
			break
		}
		closeIdx := i + 1 + rel
		inner := s[i+1 : closeIdx]
		if addr, err := netip.ParseAddr(inner); err == nil && addr.Is6() {
			end := closeIdx + 1
			if next, ok := bracketPortEnd(s, end); ok {
				end = next
			}
			b.WriteString("[REDACTED_HOST]")
			i = end
			changed = true
			continue
		}
		b.WriteByte(s[i])
		i++
	}
	if !changed {
		return s
	}
	return b.String()
}

func redactBareIPv6(s string) string {
	var b strings.Builder
	i := 0
	changed := false
	for i < len(s) {
		if isIPv6Delimiter(s[i]) {
			b.WriteByte(s[i])
			i++
			continue
		}
		j := i
		for j < len(s) && !isIPv6Delimiter(s[j]) {
			j++
		}
		tok := s[i:j]
		if strings.ContainsRune(tok, ':') {
			if rep, ok := redactIPv6Token(tok); ok {
				b.WriteString(rep)
				changed = true
				i = j
				continue
			}
		}
		b.WriteString(tok)
		i = j
	}
	if !changed {
		return s
	}
	return b.String()
}

func redactedHostAlias(val string) string {
	if len(val) >= 2 && (val[0] == '"' || val[0] == '\'') && val[len(val)-1] == val[0] {
		inner := val[1 : len(val)-1]
		if strings.HasPrefix(inner, "[REDACTED") {
			return val
		}
		return val[:1] + "[REDACTED_HOST]" + val[:1]
	}
	if strings.HasPrefix(val, "[REDACTED") {
		return val
	}
	return "[REDACTED_HOST]"
}

func redactServerPortPhrase(re *regexp.Regexp, s string) string {
	return re.ReplaceAllStringFunc(s, func(m string) string {
		sub := re.FindStringSubmatch(m)
		if len(sub) < 5 {
			return m
		}
		return sub[1] + redactedHostAlias(sub[2]) + sub[3] + "[REDACTED_PORT]"
	})
}

func redactHostPortPhrase(re *regexp.Regexp, s string) string {
	return re.ReplaceAllStringFunc(s, func(m string) string {
		sub := re.FindStringSubmatch(m)
		if len(sub) < 5 {
			return m
		}
		return sub[1] + redactedHostAlias(sub[2]) + sub[3] + "[REDACTED_PORT]"
	})
}

func redactQuotedValue(re *regexp.Regexp, s string) string {
	return re.ReplaceAllStringFunc(s, func(m string) string {
		sub := re.FindStringSubmatch(m)
		if len(sub) < 3 || len(sub[2]) < 2 {
			return m
		}
		val := sub[2]
		quote := val[:1]
		inner := val[1 : len(val)-1]
		if strings.HasPrefix(inner, "[REDACTED") {
			return m
		}
		return sub[1] + quote + "[REDACTED]" + quote
	})
}

func redactBareValue(re *regexp.Regexp, s string) string {
	return re.ReplaceAllStringFunc(s, func(m string) string {
		sub := re.FindStringSubmatch(m)
		if len(sub) < 3 {
			return m
		}
		if strings.HasPrefix(sub[2], "[REDACTED") {
			return m
		}
		return sub[1] + "[REDACTED]"
	})
}

func redactRoleBareValue(re *regexp.Regexp, s string) string {
	return re.ReplaceAllStringFunc(s, func(m string) string {
		sub := re.FindStringSubmatch(m)
		if len(sub) < 4 {
			return m
		}
		if strings.HasPrefix(sub[2], "[REDACTED") {
			return m
		}
		return sub[1] + "[REDACTED]" + sub[3]
	})
}

func redactAssignValue(re *regexp.Regexp, s string) string {
	return re.ReplaceAllStringFunc(s, func(m string) string {
		sub := re.FindStringSubmatch(m)
		if len(sub) < 3 || sub[2] == "" {
			return m
		}
		val := sub[2]
		if len(val) >= 2 && (val[0] == '"' || val[0] == '\'') && val[len(val)-1] == val[0] {
			inner := val[1 : len(val)-1]
			if strings.HasPrefix(inner, "[REDACTED") {
				return m
			}
			return sub[1] + val[:1] + "[REDACTED]" + val[:1]
		}
		if strings.HasPrefix(val, "[REDACTED") {
			return m
		}
		return sub[1] + "[REDACTED]"
	})
}

func redactHostAliasValue(re *regexp.Regexp, s string) string {
	return re.ReplaceAllStringFunc(s, func(m string) string {
		sub := re.FindStringSubmatch(m)
		if len(sub) < 4 || sub[2] == "" {
			return m
		}
		val := sub[2]
		if len(val) >= 2 && (val[0] == '"' || val[0] == '\'') && val[len(val)-1] == val[0] {
			inner := val[1 : len(val)-1]
			if strings.HasPrefix(inner, "[REDACTED") {
				return m
			}
			return sub[1] + val[:1] + "[REDACTED_HOST]" + val[:1] + sub[3]
		}
		if strings.HasPrefix(val, "[REDACTED") {
			return m
		}
		return sub[1] + "[REDACTED_HOST]" + sub[3]
	})
}

// RedactToolText scrubs everything RedactSensitive removes plus whole URLs/DSNs, Unix and
// Windows paths (including JSON-escaped backslashes), SSH targets, host:port pairs and IP
// addresses. Assistant tool answers, tool errors and snapshot listings pass through it so no
// host path, remote account, endpoint or credential can leak.
func RedactToolText(s string) string {
	if s == "" {
		return ""
	}
	out := RedactSensitive(s)
	out = redactQuotedValue(reDBUserForQuoted, out)
	out = redactQuotedValue(reUserQuoted, out)
	out = redactBareValue(reDBUserForBare, out)
	out = redactQuotedValue(reRoleQuoted, out)
	out = redactRoleBareValue(reRoleBare, out)
	out = redactAssignValue(reUserAssign, out)
	out = reAnyURL.ReplaceAllString(out, "[REDACTED_URL]")
	out = reWinUNCPath.ReplaceAllString(out, "[REDACTED_PATH]")
	out = reWinDrivePath.ReplaceAllString(out, "[REDACTED_PATH]")
	out = reSSHUserAtHost.ReplaceAllString(out, "${1}[REDACTED_SSH]")
	out = reSSHHostAbsPath.ReplaceAllString(out, "[REDACTED_SSH]")
	out = reSSHHostRelPath.ReplaceAllString(out, "[REDACTED_SSH]")
	out = redactBracketedIPv6(out)
	out = redactBareIPv6(out)
	out = redactHostPortPhrase(reHostPortPhrase, out)
	out = redactServerPortPhrase(reServerPortPhrase, out)
	out = reHostContext.ReplaceAllString(out, "${1}[REDACTED_HOST]")
	out = reHostErrorPhrase.ReplaceAllString(out, "${1}[REDACTED_HOST]${3}")
	out = redactHostAliasValue(reHostnameAliasQuoted, out)
	out = redactHostAliasValue(reHostnameAliasBare, out)
	out = redactHostAliasValue(reHostAliasQuoted, out)
	out = redactHostAliasValue(reHostAliasBarePunct, out)
	out = reFQDN.ReplaceAllString(out, "[REDACTED_HOST]")
	out = reHostPort.ReplaceAllString(out, "[REDACTED_HOST]")
	out = reIPv4.ReplaceAllString(out, "[REDACTED_HOST]")
	out = rePortPhrase.ReplaceAllString(out, "[REDACTED_PORT]")
	out = redactMarkerPort(out)
	out = reUnixPath.ReplaceAllString(out, "${1}[REDACTED_PATH]")
	return out
}

// emittedRedactionMarkers is the exact closed set of redaction markers emitted by this package.
// Only these exact tokens are skipped during config-literal, host, and word redaction so forged
// uppercase bracketed text such as "[REDACTED_VAULT]" is still scrubbed.
var emittedRedactionMarkers = [...]string{
	"[REDACTED]",
	"[REDACTED_HOST]",
	"[REDACTED_PATH]",
	"[REDACTED_PEM]",
	"[REDACTED_PORT]",
	"[REDACTED_SSH]",
	"[REDACTED_URL]",
}

// redactedMarkerEnd returns the exclusive end index if s[i:] starts with one of the exact
// redaction markers emitted by this package.
func redactedMarkerEnd(s string, i int) (int, bool) {
	if i >= len(s) || s[i] != '[' || !strings.HasPrefix(s[i:], "[REDACTED") {
		return 0, false
	}
	rest := s[i:]
	for _, m := range emittedRedactionMarkers {
		if strings.HasPrefix(rest, m) {
			return i + len(m), true
		}
	}
	return 0, false
}

func isHostTokenByte(b byte) bool {
	return (b >= 'a' && b <= 'z') ||
		(b >= 'A' && b <= 'Z') ||
		(b >= '0' && b <= '9') ||
		b == '.' || b == '_' || b == '-'
}

func isWordByte(b byte) bool {
	return (b >= 'a' && b <= 'z') ||
		(b >= 'A' && b <= 'Z') ||
		(b >= '0' && b <= '9') ||
		b == '_'
}

// replaceLiteralSkippingMarkers replaces secret with token in a single O(n) pass while skipping
// existing "[REDACTED...]" markers verbatim.
func replaceLiteralSkippingMarkers(s, secret, token string) string {
	secret = strings.TrimSpace(secret)
	if len(secret) < 2 || !strings.Contains(s, secret) {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	changed := false
	for i := 0; i < len(s); {
		if end, ok := redactedMarkerEnd(s, i); ok {
			b.WriteString(s[i:end])
			i = end
			continue
		}
		if strings.HasPrefix(s[i:], secret) {
			b.WriteString(token)
			i += len(secret)
			changed = true
			continue
		}
		b.WriteByte(s[i])
		i++
	}
	if !changed {
		return s
	}
	return b.String()
}

// replaceHostToken replaces standalone occurrences of host (with optional :port) in a single O(n)
// linear pass. Existing "[REDACTED...]" markers are skipped verbatim, right boundaries are checked
// without being consumed (so adjacent occurrences such as "host/host:22" are both scrubbed in one
// pass), and emitted replacement tokens are never re-scanned.
func replaceHostToken(s, host, token string) string {
	host = strings.TrimSpace(host)
	if len(host) < 2 || !strings.Contains(s, host) {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	changed := false
	for i := 0; i < len(s); {
		if end, ok := redactedMarkerEnd(s, i); ok {
			b.WriteString(s[i:end])
			i = end
			continue
		}
		if (i == 0 || !isHostTokenByte(s[i-1])) && strings.HasPrefix(s[i:], host) {
			end := i + len(host)
			if end < len(s) && s[end] == ':' {
				dStart := end + 1
				dEnd := dStart
				for dEnd < len(s) && s[dEnd] >= '0' && s[dEnd] <= '9' && dEnd-dStart <= 5 {
					dEnd++
				}
				if dEnd-dStart >= 1 && dEnd-dStart <= 5 && (dEnd == len(s) || !isHostTokenByte(s[dEnd])) {
					end = dEnd
				}
			}
			if end == len(s) || !isHostTokenByte(s[end]) {
				b.WriteString(token)
				i = end
				changed = true
				continue
			}
		}
		b.WriteByte(s[i])
		i++
	}
	if !changed {
		return s
	}
	return b.String()
}

// replaceWordToken replaces whole-word occurrences of word in a single O(n) pass while skipping
// existing "[REDACTED...]" markers verbatim so configured user aliases such as "REDACTED_SSH"
// never double-wrap an existing marker.
func replaceWordToken(s, word, token string) string {
	word = strings.TrimSpace(word)
	if len(word) < 2 || !strings.Contains(s, word) {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	changed := false
	for i := 0; i < len(s); {
		if end, ok := redactedMarkerEnd(s, i); ok {
			b.WriteString(s[i:end])
			i = end
			continue
		}
		if (i == 0 || !isWordByte(s[i-1])) && strings.HasPrefix(s[i:], word) {
			end := i + len(word)
			if end == len(s) || !isWordByte(s[end]) {
				b.WriteString(token)
				i = end
				changed = true
				continue
			}
		}
		b.WriteByte(s[i])
		i++
	}
	if !changed {
		return s
	}
	return b.String()
}

// RedactToolTextForConfig applies RedactToolText, then also removes the exact configured
// paths, remote SSH target pieces and relative remote directory. This catches bare host aliases
// that generic patterns cannot recognize as hosts while keeping repeated redaction idempotent.
func RedactToolTextForConfig(s string, cfg Config) string {
	if s == "" {
		return ""
	}
	base := RedactToolText(s)
	out := base
	out = replaceLiteralSkippingMarkers(out, cfg.StatusFile, "[REDACTED_PATH]")
	out = replaceLiteralSkippingMarkers(out, cfg.LogFile, "[REDACTED_PATH]")
	if cfg.Mode == ModeBuiltin {
		out = replaceLiteralSkippingMarkers(out, cfg.Builtin.BackupDir, "[REDACTED_PATH]")
		out = replaceLiteralSkippingMarkers(out, cfg.Builtin.PersonaHome, "[REDACTED_PATH]")
		out = replaceLiteralSkippingMarkers(out, cfg.Builtin.PgBinDir, "[REDACTED_PATH]")
		if cfg.Builtin.Remote.Enabled() {
			out = replaceLiteralSkippingMarkers(out, cfg.Builtin.Remote.Dir(), "[REDACTED_SSH]")
			host := cfg.Builtin.Remote.Host()
			out = replaceHostToken(out, host, "[REDACTED_SSH]")
			if at := strings.LastIndexByte(host, '@'); at > 0 {
				out = replaceHostToken(out, host[at+1:], "[REDACTED_SSH]")
				out = replaceWordToken(out, host[:at], "[REDACTED_SSH]")
			}
		}
	}
	if out != base {
		out = RedactToolText(out)
	}
	return out
}
