package larkgate

import (
	"strings"

	"github.com/nwverse/persona/server/internal/lazyre"
)

var (
	// Node/JS dynamic code evaluation and builtin/native module loaders (matched on lexically stripped JS).
	nodeCodeRunsRe = lazyre.New(`\b(?:new\s+)?Function\s*\(|\b(?:getBuiltinModule|createRequire|dlopen|spawn_sync)\b|\bprocess\s*\.\s*(?:binding|mainModule|dlopen|getBuiltinModule)\b|\b(?:globalThis|global)\s*\[|\bnew\s+Worker\b|(?:^|[^.\w])vm\s*\.`)
	// Lua allows string/table calls without parens (os.execute "id", load "code"()) and dynamic global/table lookups.
	luaCodeRunsRe = lazyre.New(`\bos\s*(?:\.\s*execute|\[)|\bio\s*(?:\.\s*popen|\[)|\b(?:dofile|loadfile|loadstring|package\s*\.\s*loadlib|debug)\b|\b(?:_G|_ENV)\s*[\[.]|(?:^|[^.\w])load\s*(?:\(|["'\[]|\{)`)
	// PHP execution and dynamic include primitives (matched on lexically stripped PHP).
	phpCodeRunsRe = lazyre.New(`(?i)\b(?:shell_exec|passthru|proc_open|popen|pcntl_exec|assert|create_function|call_user_func|include|include_once|require|require_once)\b`)
)

func interpreterCodeRuns(base, code string) bool {
	switch {
	case strings.HasPrefix(base, "ruby"):
		stripped, _, unsafe := stripRubyData(code, 0, false, 0)
		if unsafe {
			return true
		}
		return LarkCodeRuns.MatchString(stripped) || rubyCodeRuns(stripped)
	case strings.HasPrefix(base, "perl"):
		stripped, unsafe := stripPerlData(code)
		if unsafe {
			return true
		}
		return LarkCodeRuns.MatchString(stripped) || perlCodeRuns(stripped)
	case strings.HasPrefix(base, "node"):
		stripped, unsafe := stripJSData(code)
		if unsafe {
			return true
		}
		return LarkCodeRuns.MatchString(stripped) || nodeCodeRunsRe.MatchString(stripped)
	case strings.HasPrefix(base, "lua"):
		stripped, unsafe := stripLuaData(code)
		if unsafe {
			return true
		}
		return LarkCodeRuns.MatchString(stripped) || luaCodeRunsRe.MatchString(stripped)
	case strings.HasPrefix(base, "php"):
		stripped, unsafe := stripPHPData(code)
		if unsafe {
			return true
		}
		return LarkCodeRuns.MatchString(stripped) || phpCodeRunsRe.MatchString(stripped)
	default:
		return LarkCodeRuns.MatchString(code)
	}
}

func isASCIIIdentStart(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || b == '_'
}

func isASCIIIdentCont(b byte) bool {
	return isASCIIIdentStart(b) || (b >= '0' && b <= '9')
}

func pairedClosingDelim(open byte) (byte, bool) {
	switch open {
	case '(':
		return ')', true
	case '[':
		return ']', true
	case '{':
		return '}', true
	case '<':
		return '>', true
	default:
		return 0, false
	}
}

// scanBalancedDelim scans a single delimited literal (e.g. /.../, (...), {...}, !...!) starting at
// code[start]. Paired delimiters nest; backslashes escape the next byte. Returns the inner text,
// opening delimiter, next index after the closing delimiter, and whether the literal closed cleanly.
func scanBalancedDelim(code string, start int) (content string, delim byte, next int, ok bool) {
	if start >= len(code) {
		return "", 0, len(code), false
	}
	delim = code[start]
	closeCh, paired := pairedClosingDelim(delim)
	if !paired {
		closeCh = delim
	}
	depth := 1
	for i := start + 1; i < len(code); i++ {
		c := code[i]
		if c == '\\' {
			if i+1 >= len(code) {
				return "", 0, len(code), false
			}
			i++
			continue
		}
		if paired && c == delim {
			depth++
			continue
		}
		if c == closeCh {
			depth--
			if depth == 0 {
				return code[start+1 : i], delim, i + 1, true
			}
		}
	}
	return "", 0, len(code), false
}

// perlInterpolatedTextUnsafe reports whether text inside a Perl double-quoted string, qq(...),
// regex (/.../, m//, qr//), or substitution (s///) can execute code via regex code assertions
// ((?{...}), (??{...}), (?p{...})), deref interpolation (@{[...]}, ${\...}), or non-constant
// interpolated subscripts ($x[expr], $x{expr}, $x->[expr], $x->{expr}).
// Provably constant subscripts such as $F[0], $F[-1], $F[$i], $h{foo}, $h{'key'}, and $row->{name}
// are permitted.
func perlInterpolatedTextUnsafe(text string, isRegex, singleQuoted bool) bool {
	if isRegex && (strings.Contains(text, "(?{") || strings.Contains(text, "(??{") || strings.Contains(text, "(?p{")) {
		return true
	}
	if singleQuoted {
		return false
	}
	for i := 0; i < len(text); i++ {
		if text[i] == '\\' {
			i++
			continue
		}
		if text[i] == '@' && i+1 < len(text) && text[i+1] == '{' {
			return true
		}
		if text[i] == '$' && i+1 < len(text) && text[i+1] == '{' {
			k := i + 2
			if k >= len(text) || !isASCIIIdentStart(text[k]) {
				return true
			}
			for k < len(text) && isASCIIIdentCont(text[k]) {
				k++
			}
			if k >= len(text) || text[k] != '}' {
				return true
			}
			after := k + 1
			if after < len(text) && (text[after] == '[' || text[after] == '{' ||
				strings.HasPrefix(text[after:], "->[") || strings.HasPrefix(text[after:], "->{")) {
				return true
			}
			i = k
			continue
		}
		if text[i] != '$' && text[i] != '@' {
			continue
		}
		j := i + 1
		if j >= len(text) {
			continue
		}
		arrowOnly := false
		switch {
		case text[j] == '^':
			j++
			if j < len(text) && ((text[j] >= 'A' && text[j] <= 'Z') || (text[j] >= 'a' && text[j] <= 'z')) {
				j++
			}
		case text[j] == '+' || text[j] == '-' || text[j] == '!':
			j++
		case text[j] >= '0' && text[j] <= '9':
			// Perl does not subscript capture variables directly ($1[ok] is literal),
			// but DOES evaluate arrow derefs ($1->[expr], $1->{expr}).
			for j < len(text) && text[j] >= '0' && text[j] <= '9' {
				j++
			}
			arrowOnly = true
		case isASCIIIdentStart(text[j]) || text[j] == ':':
			for j < len(text) && (isASCIIIdentCont(text[j]) || text[j] == ':' || text[j] == '\'') {
				j++
			}
		default:
			continue
		}
		for j < len(text) {
			hasArrow := strings.HasPrefix(text[j:], "->[") || strings.HasPrefix(text[j:], "->{")
			if hasArrow {
				j += 2
				arrowOnly = false
			}
			if arrowOnly || (text[j] != '[' && text[j] != '{') {
				break
			}
			openCh := text[j]
			closeCh := byte(']')
			if openCh == '{' {
				closeCh = '}'
			}
			rel := strings.IndexByte(text[j+1:], closeCh)
			if rel < 0 {
				return true
			}
			inner := text[j+1 : j+1+rel]
			if openCh == '[' {
				if !perlConstantArraySubscript(inner) {
					return true
				}
			} else {
				if !perlConstantHashSubscript(inner) {
					return true
				}
			}
			j += rel + 2
		}
		i = j - 1
	}
	return false
}

func perlPlainScalarIdent(s string) bool {
	if len(s) < 2 || s[0] != '$' || !isASCIIIdentStart(s[1]) {
		return false
	}
	for i := 2; i < len(s); i++ {
		if !isASCIIIdentCont(s[i]) {
			return false
		}
	}
	return true
}

func perlSignedInteger(s string) bool {
	if s == "" {
		return false
	}
	if s[0] == '+' || s[0] == '-' {
		s = s[1:]
	}
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func perlConstantArraySubscript(inner string) bool {
	s := strings.TrimSpace(inner)
	return perlSignedInteger(s) || perlPlainScalarIdent(s)
}

func perlConstantHashSubscript(inner string) bool {
	s := strings.TrimSpace(inner)
	if s == "" {
		return false
	}
	if perlSignedInteger(s) || perlPlainScalarIdent(s) {
		return true
	}
	if isASCIIIdentStart(s[0]) {
		for i := 1; i < len(s); i++ {
			if !isASCIIIdentCont(s[i]) {
				return false
			}
		}
		return true
	}
	if len(s) >= 2 && s[0] == '\'' && s[len(s)-1] == '\'' {
		return !strings.ContainsAny(s[1:len(s)-1], "'\\")
	}
	return false
}

func isPerlQuoteDelim(b byte) bool {
	if b <= ' ' || b >= 0x7f || isASCIIIdentCont(b) {
		return false
	}
	switch b {
	case ';', ',', ')', ']', '}':
		return false
	}
	return true
}

func isPerlRegexKeyword(w string) bool {
	switch w {
	case "if", "unless", "while", "until", "elsif", "else", "and", "or", "not", "xor",
		"split", "grep", "map", "return", "print", "printf", "say", "next", "last", "redo":
		return true
	}
	return false
}

// stripPerlData removes safe Perl string, regex, substitution, quote-like, and comment payloads while
// failing closed (unsafe=true) on backticks, qx, heredocs, s///e, regex code assertions, unsafe
// interpolation, unclosed literals, or division/comment desync.
func stripPerlData(code string) (string, bool) {
	var out strings.Builder
	out.Grow(len(code))
	regexAllowed := true
	sawDivOnLine := false
	const (
		ptOther = iota
		ptVar
		ptArrow
		ptSubscriptClose
	)
	prevTok := ptOther
	var braceSubscript []bool

	for i := 0; i < len(code); {
		c := code[i]
		switch {
		case c == ' ' || c == '\t':
			out.WriteByte(c)
			i++
		case c == '\n' || c == '\r':
			out.WriteByte('\n')
			sawDivOnLine = false
			i++
		case c == '`':
			return "", true
		case c == '#':
			if sawDivOnLine {
				return "", true
			}
			for i < len(code) && code[i] != '\n' && code[i] != '\r' {
				i++
			}
		case c == '\'':
			j := i + 1
			closed := false
			for j < len(code) {
				if code[j] == '\\' {
					if j+1 >= len(code) {
						return "", true
					}
					j += 2
					continue
				}
				if code[j] == '\'' {
					j++
					closed = true
					break
				}
				j++
			}
			if !closed {
				return "", true
			}
			out.WriteString(`""`)
			i = j
			regexAllowed = false
			prevTok = ptOther
		case c == '"':
			j := i + 1
			closed := false
			for j < len(code) {
				if code[j] == '\\' {
					if j+1 >= len(code) {
						return "", true
					}
					j += 2
					continue
				}
				if code[j] == '"' {
					closed = true
					break
				}
				j++
			}
			if !closed {
				return "", true
			}
			if perlInterpolatedTextUnsafe(code[i+1:j], false, false) {
				return "", true
			}
			out.WriteString(`""`)
			i = j + 1
			regexAllowed = false
			prevTok = ptOther
		case c == '/':
			if !regexAllowed {
				if i+1 < len(code) && code[i+1] == '/' {
					// Perl defined-or operator `//` (or `//=`), not division.
					out.WriteString("//")
					i += 2
					if i < len(code) && code[i] == '=' {
						out.WriteByte('=')
						i++
					}
					regexAllowed = true
					prevTok = ptOther
					continue
				}
				out.WriteByte('/')
				i++
				if i < len(code) && code[i] == '=' {
					out.WriteByte('=')
					i++
				}
				regexAllowed = true
				sawDivOnLine = true
				prevTok = ptOther
				continue
			}
			content, _, next, ok := scanBalancedDelim(code, i)
			if !ok || perlInterpolatedTextUnsafe(content, true, false) {
				return "", true
			}
			i = next
			for i < len(code) && ((code[i] >= 'a' && code[i] <= 'z') || (code[i] >= 'A' && code[i] <= 'Z')) {
				i++
			}
			out.WriteString("//")
			regexAllowed = false
			prevTok = ptOther
		case c == '<' && i+1 < len(code) && code[i+1] == '<':
			// Reject Perl heredocs (<<EOF, <<'EOF', <<"EOF", <<~EOF, <<`EOF`); allow numeric/var bitshift.
			k := i + 2
			for k < len(code) && (code[k] == ' ' || code[k] == '\t') {
				k++
			}
			if k >= len(code) || code[k] == '\'' || code[k] == '"' || code[k] == '`' ||
				code[k] == '\\' || code[k] == '~' || isASCIIIdentStart(code[k]) {
				return "", true
			}
			out.WriteString("<<")
			i += 2
			regexAllowed = true
			prevTok = ptOther
		case c == '-' && i+1 < len(code) && code[i+1] == '>':
			out.WriteString("->")
			i += 2
			regexAllowed = false
			prevTok = ptArrow
		case c == '=' && i+1 < len(code) && code[i+1] == '~', c == '!' && i+1 < len(code) && code[i+1] == '~':
			out.WriteString(code[i : i+2])
			i += 2
			regexAllowed = true
			prevTok = ptOther
		case c == '$' || c == '@' || c == '%':
			// Keep Perl sigiled variables intact so perlCodeRuns distinguishes $system from system.
			start := i
			i++
			if i < len(code) {
				switch {
				case code[i] == '^':
					i++
					if i < len(code) && ((code[i] >= 'A' && code[i] <= 'Z') || (code[i] >= 'a' && code[i] <= 'z')) {
						i++
					}
				case isASCIIIdentStart(code[i]) || code[i] == ':':
					for i < len(code) && (isASCIIIdentCont(code[i]) || code[i] == ':' || code[i] == '\'') {
						i++
					}
				case code[i] >= '0' && code[i] <= '9':
					for i < len(code) && code[i] >= '0' && code[i] <= '9' {
						i++
					}
				case code[i] == '_' || code[i] == '+' || code[i] == '-' || code[i] == '!' || code[i] == '?' ||
					code[i] == '.' || code[i] == '/' || code[i] == '\\' || code[i] == '"' || code[i] == ',' ||
					code[i] == '&' || code[i] == '`':
					if c == '$' && code[i] == '`' {
						// $` is PREMATCH; don't let backtick trigger anything, normalize to $_.
						out.WriteString("$_")
						i++
						regexAllowed = false
						prevTok = ptVar
						continue
					}
					i++
				}
			}
			out.WriteString(code[start:i])
			regexAllowed = false
			prevTok = ptVar
		case c == '{':
			braceSubscript = append(braceSubscript, prevTok == ptVar || prevTok == ptArrow || prevTok == ptSubscriptClose)
			out.WriteByte('{')
			i++
			regexAllowed = true
			prevTok = ptOther
		case c == '}':
			wasSub := false
			if len(braceSubscript) > 0 {
				wasSub = braceSubscript[len(braceSubscript)-1]
				braceSubscript = braceSubscript[:len(braceSubscript)-1]
			}
			out.WriteByte('}')
			i++
			if wasSub {
				regexAllowed = false
				prevTok = ptSubscriptClose
			} else {
				regexAllowed = true
				prevTok = ptOther
			}
		case c == ']':
			out.WriteByte(']')
			i++
			regexAllowed = false
			prevTok = ptSubscriptClose
		case c == ')':
			out.WriteByte(')')
			i++
			regexAllowed = false
			prevTok = ptOther
		case c == '(' || c == '[' || c == ',' || c == ';' || c == '?' || c == ':' ||
			c == '=' || c == '!' || c == '&' || c == '|' || c == '^' || c == '+' || c == '-' || c == '*' || c == '.' || c == '<' || c == '>' || c == '~':
			out.WriteByte(c)
			i++
			regexAllowed = true
			prevTok = ptOther
		case isASCIIIdentStart(c):
			start := i
			for i < len(code) && isASCIIIdentCont(code[i]) {
				i++
			}
			word := code[start:i]
			// Check Perl quote-like operators when not preceded by -> or : and not followed by =>.
			isHashKey := len(braceSubscript) > 0 && braceSubscript[len(braceSubscript)-1]
			k := i
			for k < len(code) && (code[k] == ' ' || code[k] == '\t') {
				k++
			}
			followedByFatComma := k+1 < len(code) && code[k] == '=' && code[k+1] == '>'
			if prevTok != ptArrow && !followedByFatComma && !(isHashKey && k < len(code) && code[k] == '}') {
				switch word {
				case "qx":
					if i < len(code) && (isPerlQuoteDelim(code[i]) || (k < len(code) && isPerlQuoteDelim(code[k]))) {
						return "", true
					}
				case "s", "tr", "y":
					delimPos := -1
					if i < len(code) && isPerlQuoteDelim(code[i]) {
						delimPos = i
					} else if k > i && k < len(code) && isPerlQuoteDelim(code[k]) && code[k] != '#' {
						delimPos = k
					}
					if regexAllowed && delimPos >= 0 &&
						!(code[delimPos] == '=' && delimPos+1 < len(code) && (code[delimPos+1] == '>' || code[delimPos+1] == '=')) {
						pat, delim1, next1, ok := scanBalancedDelim(code, delimPos)
						if !ok {
							return "", true
						}
						var repl string
						var delim2 byte
						var next2 int
						if _, paired := pairedClosingDelim(delim1); paired {
							p2 := next1
							for p2 < len(code) && (code[p2] == ' ' || code[p2] == '\t' || code[p2] == '\n' || code[p2] == '\r') {
								p2++
							}
							repl, delim2, next2, ok = scanBalancedDelim(code, p2)
						} else {
							repl, delim2, next2, ok = scanBalancedDelim(code, next1-1)
						}
						if !ok {
							return "", true
						}
						flagStart := next2
						for next2 < len(code) && ((code[next2] >= 'a' && code[next2] <= 'z') || (code[next2] >= 'A' && code[next2] <= 'Z')) {
							next2++
						}
						flags := code[flagStart:next2]
						if word == "s" {
							if strings.ContainsAny(flags, "eE") {
								return "", true
							}
							if perlInterpolatedTextUnsafe(pat, true, delim1 == '\'') ||
								perlInterpolatedTextUnsafe(repl, false, delim2 == '\'') {
								return "", true
							}
						}
						out.WriteString(`""`)
						i = next2
						regexAllowed = false
						prevTok = ptOther
						continue
					}
				case "m", "qr", "q", "qq", "qw":
					delimPos := -1
					if i < len(code) && isPerlQuoteDelim(code[i]) {
						delimPos = i
					} else if k > i && k < len(code) && isPerlQuoteDelim(code[k]) && code[k] != '#' {
						delimPos = k
					}
					if delimPos >= 0 &&
						!(code[delimPos] == '=' && delimPos+1 < len(code) && (code[delimPos+1] == '>' || code[delimPos+1] == '=')) {
						content, delim, next, ok := scanBalancedDelim(code, delimPos)
						if !ok {
							return "", true
						}
						if word == "m" || word == "qr" {
							if perlInterpolatedTextUnsafe(content, true, delim == '\'') {
								return "", true
							}
							for next < len(code) && ((code[next] >= 'a' && code[next] <= 'z') || (code[next] >= 'A' && code[next] <= 'Z')) {
								next++
							}
							out.WriteString("//")
						} else {
							if word == "qq" && perlInterpolatedTextUnsafe(content, false, delim == '\'') {
								return "", true
							}
							out.WriteString(`""`)
						}
						i = next
						regexAllowed = false
						prevTok = ptOther
						continue
					}
				}
			}
			out.WriteString(word)
			regexAllowed = isPerlRegexKeyword(word)
			prevTok = ptOther
		default:
			out.WriteByte(c)
			i++
			regexAllowed = false
			prevTok = ptOther
		}
	}
	return out.String(), false
}

// perlCodeRuns reports whether lexically stripped Perl code invokes a process, eval, open,
// module-loading, or dynamic-file primitive in code position (ignoring $/@/% variables,
// autoquoted fat-comma barewords, and autoquoted hash subscript keys such as $h{system}).
func perlCodeRuns(s string) bool {
	if strings.Contains(s, "(?{") || strings.Contains(s, "(??{") || strings.Contains(s, "(?p{") {
		return true
	}
	const (
		ptOther = iota
		ptVar
		ptArrow
		ptSubscriptClose
	)
	prevTok := ptOther
	var braceSubscript []bool

	for i := 0; i < len(s); {
		c := s[i]
		switch {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r':
			i++
		case c == '-' && i+1 < len(s) && s[i+1] == '>':
			i += 2
			prevTok = ptArrow
		case c == '$' || c == '@' || c == '%':
			i++
			if i < len(s) {
				switch {
				case s[i] == '^':
					i++
					if i < len(s) && ((s[i] >= 'A' && s[i] <= 'Z') || (s[i] >= 'a' && s[i] <= 'z')) {
						i++
					}
				case isASCIIIdentStart(s[i]) || s[i] == ':':
					for i < len(s) && (isASCIIIdentCont(s[i]) || s[i] == ':' || s[i] == '\'') {
						i++
					}
				case s[i] >= '0' && s[i] <= '9':
					for i < len(s) && s[i] >= '0' && s[i] <= '9' {
						i++
					}
				case s[i] == '_' || s[i] == '+' || s[i] == '-' || s[i] == '!' || s[i] == '?':
					i++
				}
			}
			prevTok = ptVar
		case c == '{':
			braceSubscript = append(braceSubscript, prevTok == ptVar || prevTok == ptArrow || prevTok == ptSubscriptClose)
			i++
			prevTok = ptOther
		case c == '}':
			wasSub := false
			if len(braceSubscript) > 0 {
				wasSub = braceSubscript[len(braceSubscript)-1]
				braceSubscript = braceSubscript[:len(braceSubscript)-1]
			}
			i++
			if wasSub {
				prevTok = ptSubscriptClose
			} else {
				prevTok = ptOther
			}
		case c == ']':
			i++
			prevTok = ptSubscriptClose
		case isASCIIIdentStart(c):
			start := i
			for i < len(s) && isASCIIIdentCont(s[i]) {
				i++
			}
			word := s[start:i]
			k := i
			for k < len(s) && (s[k] == ' ' || s[k] == '\t') {
				k++
			}
			// Fat-comma autoquotes the bareword on its left (`system => 1`).
			if k+1 < len(s) && s[k] == '=' && s[k+1] == '>' {
				prevTok = ptOther
				continue
			}
			// Bareword hash subscript (`$h{system}`, `$row->{eval}`) autoquotes the key.
			if len(braceSubscript) > 0 && braceSubscript[len(braceSubscript)-1] && k < len(s) && s[k] == '}' {
				p := start - 1
				for p >= 0 && (s[p] == ' ' || s[p] == '\t') {
					p--
				}
				if p >= 0 && s[p] == '{' {
					prevTok = ptOther
					continue
				}
			}
			switch word {
			case "system", "exec", "eval", "open", "sysopen", "require", "use", "fork", "syscall", "readpipe", "qx":
				return true
			case "do":
				// `do { ... }` is an inline block (its body is scanned); `do EXPR` loads and executes a file.
				if k >= len(s) || s[k] != '{' {
					return true
				}
			}
			prevTok = ptOther
		default:
			i++
			prevTok = ptOther
		}
	}
	return false
}

func isRubyRegexKeyword(w string) bool {
	switch w {
	case "if", "unless", "while", "until", "elsif", "else", "when", "and", "or", "not", "then",
		"do", "begin", "return", "puts", "print", "p", "gsub", "sub", "match", "scan", "split", "grep", "select", "reject":
		return true
	}
	return false
}

func isRubyNonArgKeyword(w string) bool {
	switch w {
	case "if", "unless", "while", "until", "and", "or", "then", "else", "elsif", "end", "rescue", "ensure", "when":
		return true
	}
	return false
}

// scanRubyInterpolated scans an interpolated Ruby literal (double-quoted string, regex, or %Q/%W/%I/%r/%)
// starting at code[start], delegating #{...} interpolation bodies to stripRubyData(stopAtBrace=true) so
// nested strings, regexes, comments, and braces share one consistent lexer.
func scanRubyInterpolated(code string, start int, delim byte, depth int) (interpCode string, next int, unsafe bool) {
	const maxInterpDepth = 16
	if depth >= maxInterpDepth || start >= len(code) {
		return "", len(code), true
	}
	closeCh, paired := pairedClosingDelim(delim)
	if !paired {
		closeCh = delim
	}
	pairDepth := 1
	var interp strings.Builder
	for i := start; i < len(code); i++ {
		c := code[i]
		if c == '\\' {
			if i+1 >= len(code) {
				return "", len(code), true
			}
			i++
			continue
		}
		if c == '#' && i+1 < len(code) && code[i+1] == '{' {
			inner, afterBrace, bad := stripRubyData(code, i+2, true, depth+1)
			if bad {
				return "", len(code), true
			}
			interp.WriteByte(' ')
			interp.WriteString(inner)
			interp.WriteByte(' ')
			i = afterBrace - 1
			continue
		}
		if paired && c == delim {
			pairDepth++
			continue
		}
		if c == closeCh {
			pairDepth--
			if pairDepth == 0 {
				return interp.String(), i + 1, false
			}
		}
	}
	return "", len(code), true
}

// stripRubyData removes safe Ruby string, regex, %-literal, and comment payloads while extracting
// #{...} interpolation code and failing closed on backticks, %x<delim>, heredocs, unclosed literals,
// and division/comment desync. When stopAtBrace is true, scanning terminates at the unmatched '}'.
func stripRubyData(code string, start int, stopAtBrace bool, depth int) (string, int, bool) {
	if depth > 16 {
		return "", len(code), true
	}
	var out strings.Builder
	if start == 0 {
		out.Grow(len(code))
	}
	regexAllowed := true
	sawDivOnLine := false
	braceDepth := 0

	for i := start; i < len(code); {
		c := code[i]
		switch {
		case c == ' ' || c == '\t':
			out.WriteByte(c)
			i++
		case c == '\n' || c == '\r':
			out.WriteByte('\n')
			sawDivOnLine = false
			i++
		case c == '`':
			return "", len(code), true
		case c == '#':
			if sawDivOnLine {
				return "", len(code), true
			}
			for i < len(code) && code[i] != '\n' && code[i] != '\r' {
				i++
			}
		case c == '\'':
			j := i + 1
			closed := false
			for j < len(code) {
				if code[j] == '\\' {
					if j+1 >= len(code) {
						return "", len(code), true
					}
					j += 2
					continue
				}
				if code[j] == '\'' {
					j++
					closed = true
					break
				}
				j++
			}
			if !closed {
				return "", len(code), true
			}
			out.WriteString(`""`)
			i = j
			regexAllowed = false
		case c == '"':
			interp, next, bad := scanRubyInterpolated(code, i+1, '"', depth)
			if bad {
				return "", len(code), true
			}
			out.WriteString(`""`)
			if interp != "" {
				out.WriteString(interp)
			}
			i = next
			regexAllowed = false
		case c == '%':
			// Ruby %x<non-word> command literal: always reject outside strings/regexes/comments.
			if i+2 < len(code) && code[i+1] == 'x' && !isASCIIIdentCont(code[i+2]) {
				return "", len(code), true
			}
			if regexAllowed && i+2 < len(code) && !isASCIIIdentCont(code[i+2]) && code[i+2] > ' ' {
				switch code[i+1] {
				case 'q', 'w', 'i', 's':
					_, _, next, ok := scanBalancedDelim(code, i+2)
					if !ok {
						return "", len(code), true
					}
					out.WriteString(`""`)
					i = next
					regexAllowed = false
					continue
				case 'Q', 'W', 'I', 'r':
					interp, next, bad := scanRubyInterpolated(code, i+3, code[i+2], depth)
					if bad {
						return "", len(code), true
					}
					if code[i+1] == 'r' {
						for next < len(code) && ((code[next] >= 'a' && code[next] <= 'z') || (code[next] >= 'A' && code[next] <= 'Z')) {
							next++
						}
						out.WriteString("//")
					} else {
						out.WriteString(`""`)
					}
					if interp != "" {
						out.WriteString(interp)
					}
					i = next
					regexAllowed = false
					continue
				}
			}
			if regexAllowed && i+1 < len(code) && !isASCIIIdentCont(code[i+1]) && code[i+1] > ' ' && code[i+1] != '=' {
				interp, next, bad := scanRubyInterpolated(code, i+2, code[i+1], depth)
				if bad {
					return "", len(code), true
				}
				out.WriteString(`""`)
				if interp != "" {
					out.WriteString(interp)
				}
				i = next
				regexAllowed = false
				continue
			}
			out.WriteByte('%')
			i++
			regexAllowed = true
		case c == '/':
			if !regexAllowed {
				out.WriteByte('/')
				i++
				regexAllowed = true
				sawDivOnLine = true
				continue
			}
			interp, next, bad := scanRubyInterpolated(code, i+1, '/', depth)
			if bad {
				return "", len(code), true
			}
			for next < len(code) && ((code[next] >= 'a' && code[next] <= 'z') || (code[next] >= 'A' && code[next] <= 'Z')) {
				next++
			}
			out.WriteString("//")
			if interp != "" {
				out.WriteString(interp)
			}
			i = next
			regexAllowed = false
		case c == '<' && i+1 < len(code) && code[i+1] == '<':
			// Reject backtick heredocs unconditionally and multiline heredocs fail-closed; allow single-line `arr << item`.
			if i+2 < len(code) && code[i+2] == '`' {
				return "", len(code), true
			}
			if i+2 < len(code) && strings.ContainsAny(code[i+2:], "\n\r") &&
				(code[i+2] == '-' || code[i+2] == '~' || code[i+2] == '\'' || code[i+2] == '"' || isASCIIIdentStart(code[i+2])) {
				return "", len(code), true
			}
			out.WriteString("<<")
			i += 2
			regexAllowed = true
		case c == '$' || c == '@':
			sStart := i
			i++
			if c == '@' && i < len(code) && code[i] == '@' {
				i++
			}
			if i < len(code) && (isASCIIIdentStart(code[i]) || code[i] == '_' || (code[i] >= '0' && code[i] <= '9')) {
				for i < len(code) && isASCIIIdentCont(code[i]) {
					i++
				}
			}
			out.WriteString(code[sStart:i])
			regexAllowed = false
		case c == '{':
			braceDepth++
			out.WriteByte('{')
			i++
			regexAllowed = true
		case c == '}':
			if stopAtBrace && braceDepth == 0 {
				return out.String(), i + 1, false
			}
			if braceDepth > 0 {
				braceDepth--
			}
			out.WriteByte('}')
			i++
			regexAllowed = false
		case c == ')' || c == ']':
			out.WriteByte(c)
			i++
			regexAllowed = false
		case c == '(' || c == '[' || c == ',' || c == ';' || c == '?' || c == ':' ||
			c == '=' || c == '!' || c == '&' || c == '|' || c == '^' || c == '+' || c == '-' || c == '*' || c == '<' || c == '>' || c == '~':
			out.WriteByte(c)
			i++
			regexAllowed = true
		case isASCIIIdentStart(c):
			wStart := i
			for i < len(code) && isASCIIIdentCont(code[i]) {
				i++
			}
			word := code[wStart:i]
			out.WriteString(word)
			regexAllowed = isRubyRegexKeyword(word)
		default:
			out.WriteByte(c)
			i++
			regexAllowed = false
		}
	}
	if stopAtBrace {
		return "", len(code), true
	}
	return out.String(), len(code), false
}

// rubyCodeRuns reports whether lexically stripped Ruby code invokes process/eval/loader/reflection
// primitives in code position (ignoring symbols such as :system and hash keys such as system: 1).
func rubyCodeRuns(s string) bool {
	for i := 0; i < len(s); {
		if !isASCIIIdentStart(s[i]) {
			i++
			continue
		}
		start := i
		for i < len(s) && isASCIIIdentCont(s[i]) {
			i++
		}
		word := s[start:i]
		// Skip single-colon symbols (`:system`), but keep `::Kernel` constant lookup.
		if start > 0 && s[start-1] == ':' && !(start >= 2 && s[start-2] == ':') {
			continue
		}
		// Skip hash-key symbol labels (`{system: 1}`), but keep `Kernel::system`.
		if i < len(s) && s[i] == ':' && !(i+1 < len(s) && s[i+1] == ':') {
			continue
		}
		// Skip $var / @var / @@var identifiers.
		if start > 0 && (s[start-1] == '$' || s[start-1] == '@') {
			continue
		}
		switch word {
		case "Open3", "PTY", "Kernel", "Process":
			return true
		case "IO":
			k := i
			for k < len(s) && (s[k] == ' ' || s[k] == '\t') {
				k++
			}
			if k < len(s) && s[k] == '.' {
				k++
				for k < len(s) && (s[k] == ' ' || s[k] == '\t') {
					k++
				}
				if strings.HasPrefix(s[k:], "popen") && (k+5 >= len(s) || !isASCIIIdentCont(s[k+5])) {
					return true
				}
			}
		case "fork":
			k := i
			for k < len(s) && (s[k] == ' ' || s[k] == '\t') {
				k++
			}
			// Allow local assignment `fork = 1` (single '=' not '=='), reject `fork`, `fork()`, `fork { ... }`.
			if !(k < len(s) && s[k] == '=' && (k+1 >= len(s) || (s[k+1] != '=' && s[k+1] != '>'))) {
				return true
			}
		case "system", "exec", "spawn", "eval", "instance_eval", "class_eval", "module_eval",
			"require", "require_relative", "load", "open", "popen", "syscall", "send", "public_send", "__send__":
			k := i
			for k < len(s) && (s[k] == ' ' || s[k] == '\t') {
				k++
			}
			if k >= len(s) {
				continue
			}
			next := s[k]
			switch {
			case next == '(' || next == '"' || next == '\'' || next == '`' || next == '[' ||
				next == '%' || next == ':' || next == '@' || next == '$' || next == '{':
				return true
			case k > i && isASCIIIdentStart(next):
				wEnd := k
				for wEnd < len(s) && isASCIIIdentCont(s[wEnd]) {
					wEnd++
				}
				if !isRubyNonArgKeyword(s[k:wEnd]) {
					return true
				}
			}
		}
	}
	return false
}

func isJSRegexKeyword(w string) bool {
	switch w {
	case "return", "throw", "case", "in", "instanceof", "typeof", "void", "delete", "new", "yield", "await", "of", "else", "do":
		return true
	}
	return false
}

// stripJSData removes safe JavaScript string, regex, and comment payloads while failing closed on
// template literals (backticks), bare backslash unicode-escape identifiers, U+2028/U+2029 line-comment
// terminators, and unclosed literals.
func stripJSData(code string) (string, bool) {
	var out strings.Builder
	out.Grow(len(code))
	regexAllowed := true
	expectCtrlParen := false
	var ctrlParens []bool

	for i := 0; i < len(code); {
		c := code[i]
		if c != ' ' && c != '\t' && c != '\n' && c != '\r' && c != '(' {
			expectCtrlParen = false
		}
		switch {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r':
			out.WriteByte(c)
			i++
		case c == '`' || c == '\\':
			// Reject template literals (interpolation/tagged templates) and bare backslash identifier escapes.
			return "", true
		case c == '\'' || c == '"':
			quote := c
			j := i + 1
			closed := false
			for j < len(code) {
				if code[j] == '\n' || code[j] == '\r' {
					return "", true
				}
				if code[j] == '\\' {
					if j+1 >= len(code) || code[j+1] == '\n' || code[j+1] == '\r' {
						return "", true
					}
					j += 2
					continue
				}
				if code[j] == quote {
					j++
					closed = true
					break
				}
				j++
			}
			if !closed {
				return "", true
			}
			out.WriteString(`""`)
			i = j
			regexAllowed = false
		case c == '/' && i+1 < len(code) && code[i+1] == '/':
			i += 2
			for i < len(code) && code[i] != '\n' && code[i] != '\r' {
				// JS treats U+2028 (E2 80 A8) and U+2029 (E2 80 A9) as line terminators inside // comments.
				if code[i] == 0xe2 && i+2 < len(code) && code[i+1] == 0x80 && (code[i+2] == 0xa8 || code[i+2] == 0xa9) {
					i += 3
					break
				}
				i++
			}
			out.WriteByte('\n')
		case c == '/' && i+1 < len(code) && code[i+1] == '*':
			end := strings.Index(code[i+2:], "*/")
			if end < 0 {
				return "", true
			}
			out.WriteByte(' ')
			i += 2 + end + 2
		case c == '/':
			if !regexAllowed {
				out.WriteByte('/')
				i++
				if i < len(code) && code[i] == '=' {
					out.WriteByte('=')
					i++
				}
				regexAllowed = true
				continue
			}
			j := i + 1
			inClass := false
			closed := false
			for j < len(code) {
				ch := code[j]
				if ch == '\n' || ch == '\r' ||
					(ch == 0xe2 && j+2 < len(code) && code[j+1] == 0x80 && (code[j+2] == 0xa8 || code[j+2] == 0xa9)) {
					return "", true
				}
				if ch == '\\' {
					if j+1 >= len(code) || code[j+1] == '\n' || code[j+1] == '\r' {
						return "", true
					}
					j += 2
					continue
				}
				if inClass {
					if ch == ']' {
						inClass = false
					}
					j++
					continue
				}
				if ch == '[' {
					inClass = true
					j++
					continue
				}
				if ch == '/' {
					j++
					closed = true
					break
				}
				j++
			}
			if !closed || inClass {
				return "", true
			}
			for j < len(code) && ((code[j] >= 'a' && code[j] <= 'z') || (code[j] >= 'A' && code[j] <= 'Z')) {
				j++
			}
			out.WriteString("//")
			i = j
			regexAllowed = false
		case c == '(':
			ctrlParens = append(ctrlParens, expectCtrlParen)
			expectCtrlParen = false
			out.WriteByte('(')
			i++
			regexAllowed = true
		case c == ')':
			wasCtrl := false
			if len(ctrlParens) > 0 {
				wasCtrl = ctrlParens[len(ctrlParens)-1]
				ctrlParens = ctrlParens[:len(ctrlParens)-1]
			}
			out.WriteByte(')')
			i++
			regexAllowed = wasCtrl
		case c == '+' || c == '-':
			if i+1 < len(code) && code[i+1] == c {
				out.WriteString(code[i : i+2])
				i += 2
				regexAllowed = false
			} else {
				out.WriteByte(c)
				i++
				regexAllowed = true
			}
		case c == '[' || c == '{' || c == '}' || c == ',' || c == ';' || c == '?' || c == ':' ||
			c == '=' || c == '!' || c == '&' || c == '|' || c == '^' || c == '~' || c == '*' || c == '%' || c == '<' || c == '>':
			out.WriteByte(c)
			i++
			regexAllowed = true
		case c == ']':
			out.WriteByte(']')
			i++
			regexAllowed = false
		case isASCIIIdentStart(c) || c == '$':
			start := i
			for i < len(code) && (isASCIIIdentCont(code[i]) || code[i] == '$') {
				i++
			}
			word := code[start:i]
			out.WriteString(word)
			if word == "if" || word == "while" || word == "for" || word == "with" {
				expectCtrlParen = true
				regexAllowed = true
			} else {
				regexAllowed = isJSRegexKeyword(word)
			}
		default:
			out.WriteByte(c)
			i++
			regexAllowed = false
		}
	}
	return out.String(), false
}

// scanLuaLongBracket scans a Lua long bracket literal ([=[...]=]) starting at code[start] == '['.
// Returns (nextIndex, isLongBracket, ok).
func scanLuaLongBracket(code string, start int) (int, bool, bool) {
	if start >= len(code) || code[start] != '[' {
		return start, false, true
	}
	eq := 0
	j := start + 1
	for j < len(code) && code[j] == '=' {
		eq++
		j++
	}
	if j >= len(code) || code[j] != '[' {
		return start, false, true
	}
	closer := "]" + strings.Repeat("=", eq) + "]"
	rel := strings.Index(code[j+1:], closer)
	if rel < 0 {
		return len(code), true, false
	}
	return j + 1 + rel + len(closer), true, true
}

// stripLuaData removes Lua string literals ('...', "...", [=[...]=]) and comments (--..., --[=[...]=]),
// emitting "" for strings so parentheseless calls (`os.execute "id"`, `load [[...]]()`) stay matched.
func stripLuaData(code string) (string, bool) {
	var out strings.Builder
	out.Grow(len(code))
	for i := 0; i < len(code); {
		c := code[i]
		switch {
		case c == '-' && i+1 < len(code) && code[i+1] == '-':
			i += 2
			if i < len(code) && code[i] == '[' {
				next, isLong, ok := scanLuaLongBracket(code, i)
				if !ok {
					return "", true
				}
				if isLong {
					out.WriteByte(' ')
					i = next
					continue
				}
			}
			for i < len(code) && code[i] != '\n' && code[i] != '\r' {
				i++
			}
			out.WriteByte('\n')
		case c == '[':
			next, isLong, ok := scanLuaLongBracket(code, i)
			if !ok {
				return "", true
			}
			if isLong {
				out.WriteString(`""`)
				i = next
				continue
			}
			out.WriteByte('[')
			i++
		case c == '\'' || c == '"':
			quote := c
			j := i + 1
			closed := false
			for j < len(code) {
				if code[j] == '\n' || code[j] == '\r' {
					return "", true
				}
				if code[j] == '\\' {
					if j+1 >= len(code) {
						return "", true
					}
					j += 2
					continue
				}
				if code[j] == quote {
					j++
					closed = true
					break
				}
				j++
			}
			if !closed {
				return "", true
			}
			out.WriteString(`""`)
			i = j
		default:
			out.WriteByte(c)
			i++
		}
	}
	return out.String(), false
}

// stripPHPData removes safe PHP single/double-quoted strings and comments while failing closed on
// backticks, heredocs/nowdocs (<<<), and complex string interpolation ({$...} / ${...}).
func stripPHPData(code string) (string, bool) {
	var out strings.Builder
	out.Grow(len(code))
	for i := 0; i < len(code); {
		c := code[i]
		switch {
		case c == '`':
			return "", true
		case c == '<' && i+2 < len(code) && code[i+1] == '<' && code[i+2] == '<':
			return "", true
		case (c == '/' && i+1 < len(code) && code[i+1] == '/') || c == '#':
			for i < len(code) && code[i] != '\n' && code[i] != '\r' {
				i++
			}
			out.WriteByte('\n')
		case c == '/' && i+1 < len(code) && code[i+1] == '*':
			end := strings.Index(code[i+2:], "*/")
			if end < 0 {
				return "", true
			}
			out.WriteByte(' ')
			i += 2 + end + 2
		case c == '\'':
			j := i + 1
			closed := false
			for j < len(code) {
				if code[j] == '\\' {
					if j+1 >= len(code) {
						return "", true
					}
					j += 2
					continue
				}
				if code[j] == '\'' {
					j++
					closed = true
					break
				}
				j++
			}
			if !closed {
				return "", true
			}
			out.WriteString(`""`)
			i = j
		case c == '"':
			j := i + 1
			closed := false
			for j < len(code) {
				if code[j] == '\\' {
					if j+1 >= len(code) {
						return "", true
					}
					j += 2
					continue
				}
				if (code[j] == '{' && j+1 < len(code) && code[j+1] == '$') ||
					(code[j] == '$' && j+1 < len(code) && code[j+1] == '{') {
					return "", true
				}
				if code[j] == '"' {
					j++
					closed = true
					break
				}
				j++
			}
			if !closed {
				return "", true
			}
			out.WriteString(`""`)
			i = j
		default:
			out.WriteByte(c)
			i++
		}
	}
	return out.String(), false
}
