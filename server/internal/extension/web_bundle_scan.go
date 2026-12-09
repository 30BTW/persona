package extension

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"math"
	"net/http"
	"net/url"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/lazyre"
	"golang.org/x/net/html"
)

// The signals the manager's scanner emits, as staticScanFinding.Kind.
const (
	StaticScriptFile             = "script_file"
	StaticScriptElement          = "script_element"
	StaticEventHandler           = "event_handler"
	StaticScriptURL              = "javascript_url"
	StaticDynamicCode            = "dynamic_code"
	StaticExternalURL            = "external_url"
	StaticForm                   = "form"
	StaticPasswordField          = "password_field"
	StaticCredentialAutocomplete = "credential_autocomplete"
	StaticObfuscatedScript       = "obfuscated_script"
	StaticPrivilegedBridge       = "privileged_bridge"
	StaticCrossBundle            = "cross_bundle_reference"
)

type staticScanFinding struct {
	Path string `json:"path"`
	Kind string `json:"kind"`
}

// staticScanReport lists one finding per signal and file in path and kind order.
type staticScanReport struct {
	Findings []staticScanFinding `json:"findings"`
}

const (
	webOther = iota
	webHTML
	webJS
	webWASM
	webSVG
	webCSS
)

const webProbeBytes = 4096

// checkedWebDirs finds directories handled by the standalone shell and surface
// contracts. A surface cannot alias a shell, another surface or a Deno backend.
func checkedWebDirs(m *Manifest, root string) ([]string, error) {
	dirs, err := checkedWebShellDirs(m, root)
	if err != nil {
		return nil, err
	}
	for _, item := range m.WebSurfaces() {
		if err := CheckWebSurfaceFiles(item, root); err != nil {
			return nil, err
		}
		if slices.ContainsFunc(dirs, func(dir string) bool {
			return underFoldedPath(item.Dir, dir) || underFoldedPath(dir, item.Dir)
		}) {
			return nil, fmt.Errorf("web_surface %s: dir %s overlaps another contribution", item.ID, item.Dir)
		}
		if m.Runtime.IsDeno() && underFoldedPath(m.Runtime.Source.Bundle, item.Dir) {
			return nil, webPackageError("overlapping_backend", item.Dir)
		}
		dirs = append(dirs, item.Dir)
	}
	return dirs, nil
}

// checkedWebShellDirs verifies and resolves the directories owned by the existing Web Shell contribution.
func checkedWebShellDirs(m *Manifest, root string) ([]string, error) {
	shells := m.WebShells()
	if len(shells) == 0 {
		return nil, nil
	}
	base, err := filepath.EvalSymlinks(root)
	if err != nil {
		return nil, err
	}
	var dirs []string
	for _, shell := range shells {
		if err := CheckWebShellFiles(shell, root); err != nil {
			return nil, err
		}
		dir, err := filepath.EvalSymlinks(filepath.Join(base, filepath.FromSlash(shell.Dir)))
		if err != nil {
			return nil, err
		}
		rel, err := filepath.Rel(base, dir)
		if err == nil && inside(filepath.ToSlash(rel)) {
			dirs = append(dirs, filepath.ToSlash(rel))
		}
	}
	return dirs, nil
}

func scanUndeclaredWebAssets(ctx context.Context, m *Manifest, root string, shells []string, sealed webBundleSnapshots) error {
	declared := make(map[string]bool, len(sealed))
	for id, page := range sealed {
		declared["web/"+string(page.Tier())+"/"+id] = true
	}
	var backend string
	if m.Runtime.IsDeno() {
		if _, err := CheckSourceBundleIntegrity(root, m.Runtime.Source); err != nil {
			return err
		}
		backend = m.Runtime.Source.Bundle
	}
	program := runsPackagedProcess(m)
	var probe [webProbeBytes]byte
	return filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		name, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		rel := filepath.ToSlash(name)
		if rel == "." {
			if !d.IsDir() {
				return webPackageError("invalid_path", ".")
			}
			return nil
		}
		if declared[rel] && d.IsDir() {
			return filepath.SkipDir
		}
		// These specific bytes already belong to independent host contracts.
		// Other files in the same extension still go through the package scan.
		if d.IsDir() && slices.Contains(shells, rel) {
			return filepath.SkipDir
		}
		if webTierPath(rel) && !(d.IsDir() && (rel == "web/static" || rel == "web/privileged")) {
			if !d.IsDir() || !slices.ContainsFunc(shells, func(dir string) bool { return underFoldedPath(dir, rel) }) {
				return webPackageError("unlisted_file", rel)
			}
		}
		if d.IsDir() || rel == backend {
			return nil
		}
		byName := webKindByName(rel)
		scripts := program && !underFoldedPath(rel, "web")
		switch byName {
		case webHTML, webWASM:
			return webPackageError("undeclared_asset", rel)
		case webJS:
			if !scripts {
				return webPackageError("undeclared_asset", rel)
			}
		}
		if !d.Type().IsRegular() {
			// Regular targets are scanned at their physical path.
			return nil
		}
		return scanUnlistedWebFile(root, rel, byName, scripts, probe[:])
	})
}

// runsPackagedProcess says whether the package carries a process program: the default process runtime on the hub or
// a node program on computers. Such a program already runs arbitrary code with the consent given at install, so
// JavaScript outside the web/ namespace is its code, not a Web asset. A browser can only reach that code through an
// HTML or SVG document, and those stay refused outside declared pages. Static-only and Deno packages run no package
// script besides the verified Deno bundle, so every other script in them stays refused.
func runsPackagedProcess(m *Manifest) bool {
	return (m.Runtime != nil && !m.Runtime.IsDeno()) || m.NodeProgram() != nil
}

// scanUnlistedWebFile sniffs a file outside declared pages. scripts allows content recognized as JavaScript; HTML,
// WebAssembly and scripted SVG are refused either way.
func scanUnlistedWebFile(root, name string, byName int, scripts bool, probe []byte) error {
	file, err := openUnlinkedPackageFile(root, name)
	if err != nil {
		return err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return webPackageError("invalid_path", name)
	}
	head, err := readWebProbe(file, probe)
	if err != nil {
		return err
	}
	kind := sniffWebContent(head)
	switch kind {
	case webJS:
		if !scripts {
			return webPackageError("undeclared_asset", name)
		}
	case webHTML, webWASM:
		return webPackageError("undeclared_asset", name)
	case webSVG:
		byName = webSVG
	}
	if byName != webSVG {
		return nil
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return err
	}
	body, err := io.ReadAll(io.LimitReader(file, PackageMost+1))
	if err != nil {
		return err
	}
	if len(body) > PackageMost {
		return webPackageError("invalid_path", name)
	}
	scan := webFileScan{name: name, found: map[string]bool{}}
	scan.markup(webText(string(body)))
	if scan.found[StaticScriptElement] || scan.found[StaticEventHandler] || scan.found[StaticScriptURL] {
		return webPackageError("undeclared_asset", name)
	}
	return nil
}

func webKindByName(name string) int {
	switch strings.ToLower(path.Ext(name)) {
	case ".html", ".htm":
		return webHTML
	case ".js", ".mjs", ".cjs":
		return webJS
	case ".wasm":
		return webWASM
	case ".svg":
		return webSVG
	case ".css":
		return webCSS
	default:
		return webOther
	}
}

const (
	webEncRaw = iota
	webEncUTF16LE
	webEncUTF16BE
)

func utf16Unit(a, b byte, bigEndian bool) uint16 {
	if bigEndian {
		return uint16(a)<<8 | uint16(b)
	}
	return uint16(b)<<8 | uint16(a)
}

func decodeUTF16Chunk(data []byte, bigEndian, eof bool) (string, []byte) {
	n := len(data)
	rem := 0
	if !eof {
		if n%2 == 1 {
			rem = 1
			n--
		}
		if n >= 2 {
			last := utf16Unit(data[n-2], data[n-1], bigEndian)
			if last >= 0xd800 && last <= 0xdbff {
				rem += 2
				n -= 2
			}
		}
	}
	units := make([]uint16, 0, n/2)
	for i := 0; i+1 < n; i += 2 {
		units = append(units, utf16Unit(data[i], data[i+1], bigEndian))
	}
	var out strings.Builder
	out.Grow(len(units))
	for _, r := range utf16.Decode(units) {
		out.WriteRune(r)
	}
	if eof && n%2 == 1 {
		out.WriteRune(utf8.RuneError)
	}
	return out.String(), data[n : n+rem]
}

func trimLeadingSpaceBytes(b []byte) []byte {
	for len(b) > 0 {
		r, size := utf8.DecodeRune(b)
		if r == utf8.RuneError && size == 1 {
			break
		}
		if !unicode.IsSpace(r) {
			break
		}
		b = b[size:]
	}
	return b
}

// readWebProbe detects any initial BOM once, skips leading Unicode whitespace across chunk boundaries
// (including UTF-16 and split multi-byte UTF-8 sequences), and collects up to webProbeBytes of decoded
// non-whitespace content for content sniffing.
func readWebProbe(r io.Reader, probe []byte) (string, error) {
	if len(probe) < 8 {
		probe = make([]byte, webProbeBytes)
	}
	enc := webEncRaw
	first := true
	var carry [4]byte
	carryN := 0
	var out strings.Builder
	for out.Len() < webProbeBytes {
		n, err := io.ReadFull(r, probe)
		if err != nil && err != io.ErrUnexpectedEOF && err != io.EOF {
			return "", err
		}
		eof := err != nil
		var rawBuf []byte
		if carryN == 0 {
			rawBuf = probe[:n]
		} else {
			rawBuf = make([]byte, carryN+n)
			copy(rawBuf, carry[:carryN])
			copy(rawBuf[carryN:], probe[:n])
			carryN = 0
		}
		if first {
			first = false
			if bytes.HasPrefix(rawBuf, []byte("\x00asm")) {
				return "\x00asm", nil
			}
			switch {
			case bytes.HasPrefix(rawBuf, []byte("\xff\xfe")):
				enc = webEncUTF16LE
				rawBuf = rawBuf[2:]
			case bytes.HasPrefix(rawBuf, []byte("\xfe\xff")):
				enc = webEncUTF16BE
				rawBuf = rawBuf[2:]
			case bytes.HasPrefix(rawBuf, []byte("\xef\xbb\xbf")):
				rawBuf = rawBuf[3:]
			}
		}
		var text string
		if enc == webEncRaw {
			if out.Len() == 0 {
				rawBuf = trimLeadingSpaceBytes(rawBuf)
				if !eof && len(rawBuf) > 0 && len(rawBuf) < utf8.UTFMax && !utf8.FullRune(rawBuf) {
					carryN = copy(carry[:], rawBuf)
					continue
				}
			}
			text = string(rawBuf)
		} else {
			var rem []byte
			text, rem = decodeUTF16Chunk(rawBuf, enc == webEncUTF16BE, eof)
			carryN = copy(carry[:], rem)
			if out.Len() == 0 {
				text = strings.TrimLeftFunc(text, unicode.IsSpace)
			}
		}
		if text != "" {
			out.WriteString(text)
		}
		if eof {
			break
		}
	}
	return out.String(), nil
}

// Decode the BOMs that browsers recognize before tokenizing a text asset.
func webText(s string) string {
	if strings.HasPrefix(s, "\xff\xfe") {
		decoded, _ := decodeUTF16Chunk([]byte(s[2:]), false, true)
		return decoded
	}
	if strings.HasPrefix(s, "\xfe\xff") {
		decoded, _ := decodeUTF16Chunk([]byte(s[2:]), true, true)
		return decoded
	}
	return strings.TrimPrefix(s, "\ufeff")
}

var (
	jsShebang = lazyre.New(`^#![ \t]*(?:[^\s]*/)?(?:env[ \t]+(?:-S[ \t]+)?)?(?:node|nodejs|deno|bun)(?:\s|$)`)
	jsLead    = lazyre.New(`^(?:(?:async\s+)?function\s*[$\w(]|(?:const|let|var)\s+[$\w{\[][^\n;=]*=|(?:import|export)\s*(?:[{'"*]|\s+(?:default|const|let|var|class|function|[\w$]+\s+from)\b)|["']use strict["']\s*;|(?:document|window|globalThis|console)\s*\.|(?:alert|eval|fetch|require)\s*\(|!?\(?function\b|\(\s*\([^)]*\)\s*=>)`)
)

func sniffWebContent(body string) int {
	if strings.HasPrefix(body, "\x00asm") {
		return webWASM
	}
	head := strings.TrimSpace(body)
	if strings.HasPrefix(head, "<") {
		// Look past XML headers and comments so a normal SVG is not mistaken for HTML.
		if kind := sniffWebMarkup(head); kind != webOther {
			return kind
		}
		// A closed leading comment alone is common in Markdown and config files.
		if strings.HasPrefix(head, "<!--") && strings.Contains(head, "-->") {
			return webOther
		}
	}
	media := http.DetectContentType([]byte(body))
	if strings.HasPrefix(media, "text/html;") {
		return webHTML
	}
	if !strings.HasPrefix(media, "text/plain;") {
		return webOther
	}
	if jsShebang.MatchString(head) || jsLead.MatchString(jsAfterComments(head)) {
		return webJS
	}
	return webOther
}

func sniffWebMarkup(head string) int {
	tokens := html.NewTokenizer(strings.NewReader(head))
	for {
		switch tokens.Next() {
		case html.ErrorToken:
			return webOther
		case html.DoctypeToken:
			if strings.EqualFold(strings.TrimSpace(string(tokens.Text())), "html") {
				return webHTML
			}
		case html.TextToken:
			if strings.TrimSpace(string(tokens.Text())) != "" {
				return webOther
			}
		case html.StartTagToken, html.SelfClosingTagToken:
			name, _ := tokens.TagName()
			switch localWebName(string(name)) {
			case "svg":
				return webSVG
			case "html", "head", "body", "script", "iframe", "style", "link", "meta", "title",
				"main", "section", "article", "div", "span", "p", "a", "img", "form", "input", "button", "table":
				return webHTML
			}
			return webOther
		}
	}
}

func jsAfterComments(s string) string {
	for {
		switch {
		case strings.HasPrefix(s, "//"):
			_, s, _ = strings.Cut(s, "\n")
		case strings.HasPrefix(s, "/*"):
			_, s, _ = strings.Cut(s, "*/")
		default:
			return s
		}
		s = strings.TrimSpace(s)
	}
}

var (
	externalWebURL = lazyre.New(`(?i)(?:\b(?:https?|wss?)://|(?:^|[\s"'=(,])//)[a-z0-9\[]`)
	dynamicJS      = lazyre.New(`\b(?:eval\s*\(|new\s+Function\s*\(|WebAssembly\b)`)
	bridgeJS       = lazyre.New(`(?i)\b(?:persona(?:Privileged)?Bridge|__persona_bridge__|persona:action)\b|\bpersona\s*(?:\.\s*(?:actions?|callAction|invokeAction|call|invoke|rpc)\b|\[\s*["'](?:actions?|callAction|invokeAction|call|invoke|rpc)["']\s*\])`)
	cssReference   = lazyre.New(`(?i)url\(\s*([^)]+)\)|@import\s+(["'][^"']+["'])`)
	jsReference    = lazyre.New(`\b(?:from|import|fetch|new\s+URL)\s*\(?\s*(["'][^"'\r\n]+["'])`)
)

type webFileScan struct {
	dir, name string
	found     map[string]bool
}

func scanWebFile(dir, name, b string) []staticScanFinding {
	byName := webKindByName(name)
	var probe [webProbeBytes]byte
	head, _ := readWebProbe(strings.NewReader(b), probe[:])
	byContent := sniffWebContent(head)
	scan := webFileScan{dir: dir, name: name, found: map[string]bool{}}
	var text string
	decoded := false
	decode := func() string {
		if !decoded {
			text = webText(b)
			decoded = true
		}
		return text
	}
	if byName == webJS || byContent == webJS {
		scan.found[StaticScriptFile] = true
		scan.script(decode())
	}
	if byName == webWASM || byContent == webWASM {
		scan.found[StaticDynamicCode] = true
	}
	if byName == webHTML || byName == webSVG || byContent == webHTML || byContent == webSVG {
		scan.markup(decode())
	}
	if byName == webCSS {
		scan.css(decode())
	}
	var findings []staticScanFinding
	for _, kind := range slices.Sorted(maps.Keys(scan.found)) {
		findings = append(findings, staticScanFinding{Path: name, Kind: kind})
	}
	return findings
}

const maxMarkupDepth = 8

func (s webFileScan) markup(body string) {
	s.markupDepth(body, 0)
}

func (s webFileScan) markupDepth(body string, depth int) {
	if bridgeJS.MatchString(body) {
		s.found[StaticPrivilegedBridge] = true
	}
	tokens := html.NewTokenizer(strings.NewReader(body))
	var section string
	for {
		switch tokens.Next() {
		case html.ErrorToken:
			return
		case html.TextToken:
			switch section {
			case "script":
				s.script(string(tokens.Text()))
			case "style":
				s.css(string(tokens.Text()))
			}
		case html.EndTagToken:
			section = ""
		case html.StartTagToken, html.SelfClosingTagToken:
			token := tokens.Token()
			tag := localWebName(token.Data)
			switch tag {
			case "script":
				s.found[StaticScriptElement] = true
				section = tag
			case "style":
				section = tag
			case "form":
				s.found[StaticForm] = true
			}
			for _, attr := range token.Attr {
				key := localWebName(attr.Key)
				switch {
				case strings.HasPrefix(key, "on") && len(key) > 2:
					s.found[StaticEventHandler] = true
					s.script(attr.Val)
				case tag == "input" && key == "type" && strings.EqualFold(strings.TrimSpace(attr.Val), "password"):
					s.found[StaticPasswordField] = true
				case key == "autocomplete" && credentialAutocomplete(attr.Val):
					s.found[StaticCredentialAutocomplete] = true
				case key == "style":
					s.css(attr.Val)
				case key == "srcdoc":
					// srcdoc itself creates an executable HTML document.
					s.found[StaticScriptElement] = true
					if depth < maxMarkupDepth {
						s.markupDepth(attr.Val, depth+1)
					} else {
						s.script(attr.Val)
					}
				case key == "srcset":
					for candidate := range strings.SplitSeq(attr.Val, ",") {
						if fields := strings.Fields(candidate); len(fields) > 0 {
							s.reference(fields[0])
						}
					}
				case key == "values" && (tag == "animate" || tag == "set"):
					for value := range strings.SplitSeq(attr.Val, ";") {
						s.reference(value)
					}
				case key == "src" || key == "href" || key == "action" || key == "formaction" || key == "poster" || key == "data" || key == "to" || key == "from":
					s.reference(attr.Val)
				case attr.Key != "xmlns" && !strings.HasPrefix(attr.Key, "xmlns:"):
					s.network(attr.Val)
				}
			}
		}
	}
}

func localWebName(s string) string {
	return s[strings.LastIndexByte(s, ':')+1:]
}

func credentialAutocomplete(value string) bool {
	for _, token := range strings.Fields(strings.ToLower(value)) {
		switch token {
		case "username", "password", "current-password", "new-password", "one-time-code", "webauthn":
			return true
		}
		if strings.HasPrefix(token, "cc-") {
			return true
		}
	}
	return false
}

func (s webFileScan) script(code string) {
	if dynamicJS.MatchString(code) {
		s.found[StaticDynamicCode] = true
	}
	if !s.found[StaticPrivilegedBridge] && bridgeJS.MatchString(code) {
		s.found[StaticPrivilegedBridge] = true
	}
	s.network(code)
	if !s.found[StaticObfuscatedScript] && denseScript(code) {
		s.found[StaticObfuscatedScript] = true
	}
	for code != "" && s.dir != "" && !s.found[StaticCrossBundle] {
		match := jsReference.FindStringSubmatchIndex(code)
		if match == nil {
			break
		}
		s.reference(code[match[2]+1 : match[3]-1])
		code = code[match[1]:]
	}
}

func (s webFileScan) css(code string) {
	s.network(code)
	for code != "" && !s.found[StaticCrossBundle] {
		match := cssReference.FindStringSubmatchIndex(code)
		if match == nil {
			break
		}
		i := 2
		if match[i] < 0 {
			i = 4
		}
		s.reference(strings.Trim(strings.TrimSpace(code[match[i]:match[i+1]]), "\"'"))
		code = code[match[1]:]
	}
}

func (s webFileScan) network(text string) {
	if !s.found[StaticExternalURL] && externalWebURL.MatchString(text) {
		s.found[StaticExternalURL] = true
	}
}

// normalizeWebURL mirrors WHATWG URL preprocessing: trim leading/trailing C0 controls and space
// and remove ASCII tab and newline characters anywhere in the URL.
func normalizeWebURL(raw string) string {
	trimmed := strings.TrimFunc(raw, func(r rune) bool {
		return r <= 0x20 || unicode.IsSpace(r)
	})
	return strings.Map(func(r rune) rune {
		if r == '\n' || r == '\r' || r == '\t' {
			return -1
		}
		return r
	}, trimmed)
}

func (s webFileScan) reference(raw string) {
	value := normalizeWebURL(raw)
	scheme, code, hasScheme := strings.Cut(value, ":")
	if hasScheme && strings.EqualFold(scheme, "javascript") {
		s.found[StaticScriptURL] = true
		s.script(code)
		return
	}
	s.network(value)
	if s.dir == "" || s.found[StaticCrossBundle] {
		return
	}
	u, err := url.Parse(strings.ReplaceAll(value, "\\", "/"))
	if err != nil || u.IsAbs() || u.Host != "" || u.Path == "" {
		return
	}
	p := strings.ReplaceAll(u.Path, "\\", "/")
	if strings.HasPrefix(p, "/") {
		full := strings.TrimPrefix(path.Clean(p), "/")
		if webTierPath(full) && full != s.dir && !strings.HasPrefix(full, s.dir+"/") {
			s.found[StaticCrossBundle] = true
		}
		return
	}
	resolved := path.Join(path.Dir(s.name), p)
	if resolved == ".." || strings.HasPrefix(resolved, "../") {
		s.found[StaticCrossBundle] = true
	}
}

// A long, densely packed, high-entropy line is a review signal. Ordinary minifiers can also produce it.
func denseScript(code string) bool {
	for line := range strings.SplitSeq(code, "\n") {
		if len(line) < 512 {
			continue
		}
		var counts [256]int
		for i := range len(line) {
			counts[line[i]]++
		}
		if counts[' ']+counts['\t'] > len(line)/16 {
			continue
		}
		var bits float64
		for _, n := range counts {
			if n > 0 {
				f := float64(n) / float64(len(line))
				bits -= f * math.Log2(f)
			}
		}
		if bits >= 4.8 {
			return true
		}
	}
	return false
}
