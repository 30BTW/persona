package localext

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/node/agentexec/usagequota"
	"github.com/nwverse/persona/server/internal/node/agyswarm"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
	"github.com/nwverse/persona/server/internal/wireids"
	"gopkg.in/yaml.v3"
)

// ContextSources stays on the node. Only ContextDetail crosses the wire.
type ContextSources struct {
	Home, Profile, AssistantDir, MemoryDir, TranscriptPath, CanonicalSession string
	Tools, Deferred                                                          []string
	Visitor                                                                  bool
	DiscoverMCP                                                              func(context.Context, assistantwire.MCPToolsQuery) (assistantwire.MCPToolsReply, error)
}

type ContextDetail struct {
	Rules       []contextDocument `json:"rules"`
	Skills      []contextDocument `json:"skills"`
	MCPServers  []contextServer   `json:"mcp_servers"`
	MemoryIndex *contextDocument  `json:"memory_index,omitempty"`
	Injections  []contextDocument `json:"injections,omitempty"`
	Truncated   bool              `json:"truncated,omitempty"`
}

type contextDocument struct {
	ID              string `json:"id"`
	Label           string `json:"label"`
	Scope           string `json:"scope"`
	Kind            string `json:"kind,omitempty"`
	Name            string `json:"name,omitempty"`
	Description     string `json:"description,omitempty"`
	EstimatedTokens int    `json:"estimated_tokens"`
	Preview         string `json:"preview"`
	Truncated       bool   `json:"truncated"`
}

type contextServer struct {
	proto.ContextMCPServer
	Eager []string `json:"eager_tool_names"`
	Lazy  []string `json:"lazy_tool_names"`
}

// The shared sanitizer masks credentials in prose and URLs. Also remove
// environment assignments and local paths, including those in Markdown links.
var privatePath = lazyre.New(`(?m)(^|[^\pL\pN_./-])(?:[A-Za-z]:[\\/]|/)[^\s"'<>\x60)\]]+`)
var envBlock = lazyre.New(`(?im)["']?\b(?:env|environment)\b["']?[ \t]*[:=][ \t]*(?:\{[^}]*\}?|\n(?:[ \t]+[^\n]*\n?)*)`)
var privateSetting = lazyre.New(`(?i)(?:\b(?:env|environment|token|secret|password|api[_-]?key|authorization|cookie)\b["']?\s*[:=]|\b[A-Z_][A-Z0-9_]*_(?:TOKEN|KEY|SECRET|PASSWORD)\s*[:=]|\bexport\s+\w+=|\b(?:gh[pousr]_|sk-|github_pat_)\w+)|\b[A-Z_][A-Z_0-9]+=`)

func cleanPreview(text string) string {
	text, err := transcript.SanitizeShareText(text)
	if err != nil {
		return ""
	}
	text = envBlock.ReplaceAllString(text, "…")
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		if privateSetting.MatchString(line) {
			lines[i] = "…"
		}
	}
	return privatePath.ReplaceAllString(strings.Join(lines, "\n"), "${1}~/…")
}

func cutPreview(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	for limit > 0 && !utf8.RuneStart(s[limit]) {
		limit--
	}
	return s[:limit]
}

// Read only an explicitly named regular file beneath the selected directory.
// In particular a repository cannot point AGENTS.md at another file on the host.
func readDocument(root, rel, scope string, limit int) *contextDocument {
	if !filepath.IsAbs(root) {
		return nil
	}
	dir, err := os.OpenRoot(root)
	if err != nil {
		return nil
	}
	defer dir.Close()
	info, err := dir.Lstat(rel)
	if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
		return nil
	}
	f, err := dir.Open(rel)
	if err != nil {
		return nil
	}
	defer f.Close()
	actual, err := f.Stat()
	if err != nil || !os.SameFile(info, actual) {
		return nil
	}
	b, err := io.ReadAll(io.LimitReader(f, int64(limit+1)))
	if err != nil || slices.Contains(b, byte(0)) {
		return nil
	}
	text := strings.ToValidUTF8(string(b), "")
	clean := cleanPreview(text)
	label := filepath.Base(rel)
	return &contextDocument{
		ID: scope + "-" + label, Label: label, Scope: scope,
		EstimatedTokens: transcript.EstimateTokens(min(info.Size(), 1<<30)),
		Preview:         cutPreview(clean, limit), Truncated: len(b) > limit || len(clean) > limit,
	}
}

// Owner-managed rules and skills can be links. Resolve the destination
// before opening it and reuse the rooted regular-file checks. A link to a
// credential file is unsafe even when that file lives in the same home.
func readHomeDocument(home, root, rel, scope string, limit int) *contextDocument {
	if !filepath.IsAbs(home) || !filepath.IsAbs(root) {
		return nil
	}
	path := filepath.Join(root, rel)
	target, err := filepath.EvalSymlinks(path)
	if err != nil {
		return nil
	}
	if target == path {
		return readDocument(root, rel, scope, limit)
	}
	realHome, err := filepath.EvalSymlinks(home)
	if err != nil {
		return nil
	}
	relative, err := filepath.Rel(realHome, target)
	if err != nil || !filepath.IsLocal(relative) {
		return nil
	}
	label := filepath.Base(rel)
	if !strings.EqualFold(filepath.Base(target), label) {
		if label == "SKILL.md" || label == MemoryIndexName || !strings.EqualFold(filepath.Ext(target), ".md") {
			return nil
		}
	}
	doc := readDocument(realHome, relative, scope, limit)
	if doc != nil {
		doc.Label = label
		doc.ID = scope + "-" + label
	}
	return doc
}

func (src ContextSources) Collect(ctx context.Context, s *proto.Session) (*ContextDetail, error) {
	d := &ContextDetail{Rules: []contextDocument{}, Skills: []contextDocument{}, MCPServers: []contextServer{}}
	if !filepath.IsAbs(src.Home) {
		return d, nil
	}
	cwd := s.Cwd
	isAssistant := s.Assistant || (src.AssistantDir != "" && cwd != "" && filepath.Clean(cwd) == filepath.Clean(src.AssistantDir))
	scope := "workspace"
	if isAssistant {
		scope = "assistant"
	}
	rule := func(root, rel, scope string) {
		var doc *contextDocument
		if scope == "workspace" {
			doc = readDocument(root, rel, scope, 16<<10)
		} else {
			doc = readHomeDocument(src.Home, root, rel, scope, 16<<10)
		}
		if doc != nil {
			d.Rules = append(d.Rules, *doc)
		}
	}
	seenSkills := map[string]bool{}
	addSkills := func(root, rel, scope string) {
		d.skills(ctx, src.Home, root, rel, scope, seenSkills)
	}
	var configs []string
	switch s.Agent {
	case "agy":
		global := filepath.Join(src.Home, ".gemini")
		rule(global, "GEMINI.md", "global")
		if isAssistant && src.AssistantDir != cwd {
			rule(src.AssistantDir, "AGENTS.md", "assistant")
			addSkills(src.AssistantDir, ".agents/skills", "assistant")
			addSkills(src.AssistantDir, ".claude/skills", "assistant")
		}
		if isAssistant && cwd != src.AssistantDir {
			scope = "workspace"
		}
		if conv, _, ok := agyswarm.ExtractConversationID(s.SessionID, s.SourceInstanceID); ok && isAssistant {
			policies := filepath.Join(src.Profile, "persona-supervision")
			if filepath.Join(policies, conv) == cwd {
				scope = "supervision"
			} else {
				rule(policies, filepath.Join(conv, "AGENTS.md"), "supervision")
			}
		}
		rule(cwd, "AGENTS.md", scope)
		if cwd != global {
			rule(cwd, "GEMINI.md", scope)
		}
		addSkills(global, "skills", "user")
		addSkills(src.Profile, "builtin/skills", "builtin")
		addSkills(cwd, ".agents/skills", scope)
		addSkills(cwd, ".claude/skills", scope)
	case "codex":
		rule(src.Profile, "AGENTS.md", "global")
		if cwd != src.Profile {
			rule(cwd, "AGENTS.md", scope)
		}
		addSkills(src.Profile, "skills", "user")
		addSkills(src.Profile, "skills/.system", "builtin")
		addSkills(cwd, ".agents/skills", scope)
		configs = []string{filepath.Join(src.Profile, "config.toml")}
	case "claude":
		global := cmp.Or(src.Profile, filepath.Join(src.Home, ".claude"))
		rule(global, "CLAUDE.md", "global")
		if cwd != global {
			rule(cwd, "CLAUDE.md", scope)
		}
		addSkills(global, "skills", "user")
		addSkills(cwd, ".claude/skills", scope)
		configs = []string{usagequota.ClaudeGlobalConfigPath(src.Home, src.Profile), filepath.Join(cwd, ".mcp.json")}
	default:
		return d, nil
	}
	if isAssistant {
		d.MemoryIndex = readHomeDocument(src.Home, src.MemoryDir, MemoryIndexName, "assistant", 8<<10)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if src.TranscriptPath != "" {
		d.collectInjections(ctx, s.Agent, src.TranscriptPath)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if isAssistant && !src.Visitor && s.Agent != "agy" && src.DiscoverMCP != nil && !hasPersonaMCPTools(src.Tools, src.Deferred) {
		discoverCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		res, err := src.DiscoverMCP(discoverCtx, assistantwire.MCPToolsQuery{
			SessionID:            wireids.SessionID(cmp.Or(src.CanonicalSession, s.SessionID)),
			Assistant:            true,
			CallerCwd:            s.Cwd,
			WithVisibility:       true,
			WithSOTASurface:      true,
			WithSOTASurfaceScene: true,
		})
		cancel()
		if err == nil && res.Error == "" && len(res.Tools) > 0 {
			eager, lazy := PersonaMCPTools(res)
			src.Tools = append(append([]string(nil), src.Tools...), eager...)
			src.Deferred = append(append([]string(nil), src.Deferred...), lazy...)
		}
	}
	d.servers(src, s, configs)
	d.limitResponse()
	return d, ctx.Err()
}

func hasPersonaMCPTools(tools ...[]string) bool {
	for _, list := range tools {
		for _, name := range list {
			if strings.HasPrefix(name, "mcp__persona__") {
				return true
			}
		}
	}
	return false
}

// PersonaMCPTools projects an MCP tools discovery reply into eager and lazy
// mcp__persona__<tool> identifiers so mounted assistant tools appear alongside
// configured servers in ContextDetail.MCPServers.
func PersonaMCPTools(res assistantwire.MCPToolsReply) (eager, lazy []string) {
	for _, tool := range res.Tools {
		name := compat.MCPToolIdentity(tool.Name)
		if !proto.ValidContextIdentifier(name) || privateSetting.MatchString(name) {
			continue
		}
		qualified := "mcp__persona__" + name
		if res.Folding && tool.DeferLoading {
			lazy = append(lazy, qualified)
		} else {
			eager = append(eager, qualified)
		}
	}
	if res.Folding && len(lazy) > 0 {
		eager = append(eager, "mcp__persona__persona_tools_search", "mcp__persona__persona_tool_call")
	}
	if res.CodeMode {
		eager = append(eager, "mcp__persona__code_exec")
	}
	return eager, lazy
}

const (
	maxTranscriptScanBytes = 2 << 20
	maxTranscriptScanLines = 256
	maxRuntimeInjections   = 8
	runtimeInjectionLimit  = 16 << 10
	// Reserve headroom below proto.ContextDetailLimit for logical-history segment metadata.
	contextDetailHeadroom = 256
)

var agyContextResourceLabelRe = lazyre.New(`(?m)^Content of persona-context://[^\s<>]+:\r?\n`)

func (d *ContextDetail) collectInjections(ctx context.Context, agent, path string) {
	if !filepath.IsAbs(path) {
		return
	}
	rawUser, hitLimit := readFirstTurnUserText(ctx, agent, path)
	if hitLimit {
		d.Truncated = true
	}
	if rawUser == "" {
		return
	}
	if agent == "agy" {
		rawUser = unwrapAgyUserRequest(rawUser)
	}
	blocks, _ := compat.FindLeadingContextBlocks(rawUser)
	if len(blocks) == 0 {
		return
	}
	if len(blocks) > maxRuntimeInjections {
		blocks = blocks[:maxRuntimeInjections]
		d.Truncated = true
	}
	for i, b := range blocks {
		if ctx.Err() != nil {
			return
		}
		attrs := parseContextTagAttrs(b.Attrs())
		rawBlock := rawUser[b.Start():b.End()]
		rawBody := strings.TrimSpace(rawUser[b.OpenEnd():b.CloseAt()])
		kind := normalizeInjectionKind(attrs["kind"])
		title := cutPreview(strings.TrimSpace(cleanPreview(attrs["title"])), 160)
		cleanBody := strings.TrimSpace(cleanPreview(rawBody))
		desc := injectionDescription(kind, attrs)
		preview := cutPreview(cleanBody, runtimeInjectionLimit)
		d.Injections = append(d.Injections, contextDocument{
			ID:              fmt.Sprintf("runtime-injection-%d", i),
			Label:           title,
			Scope:           "runtime",
			Kind:            kind,
			Description:     desc,
			EstimatedTokens: transcript.EstimateTokens(int64(len(rawBlock))),
			Preview:         preview,
			Truncated:       len(rawBody) > runtimeInjectionLimit || len(cleanBody) > runtimeInjectionLimit,
		})
	}
}

func unwrapAgyUserRequest(raw string) string {
	s := strings.TrimSpace(raw)
	if start := strings.Index(s, "<USER_REQUEST>"); start >= 0 {
		body := s[start+len("<USER_REQUEST>"):]
		if end := strings.LastIndex(body, "</USER_REQUEST>"); end >= 0 {
			body = body[:end]
		}
		s = strings.TrimSpace(body)
	}
	return strings.TrimSpace(agyContextResourceLabelRe.ReplaceAllString(s, ""))
}

func normalizeInjectionKind(raw string) string {
	kind := strings.ToLower(strings.TrimSpace(raw))
	if kind == "" {
		return "snapshot"
	}
	if !proto.ValidContextIdentifier(kind) || privateSetting.MatchString(kind) {
		return "context"
	}
	return kind
}

func injectionDescription(kind string, attrs map[string]string) string {
	if kind != "engine-switch" {
		return ""
	}
	from := sanitizeTokenAttr(attrs["from"])
	to := sanitizeTokenAttr(attrs["to"])
	model := sanitizeTokenAttr(attrs["model"])
	var parts []string
	if from != "" && to != "" {
		parts = append(parts, from+" -> "+to)
	}
	if model != "" {
		parts = append(parts, model)
	}
	return strings.Join(parts, " · ")
}

func sanitizeTokenAttr(v string) string {
	v = strings.TrimSpace(v)
	if v == "" || !proto.ValidContextIdentifier(v) || privateSetting.MatchString(v) {
		return ""
	}
	return v
}

func parseContextTagAttrs(raw string) map[string]string {
	attrs := map[string]string{}
	s := raw
	for len(s) > 0 {
		s = strings.TrimLeft(s, " \t\r\n")
		if s == "" {
			break
		}
		eq := strings.IndexByte(s, '=')
		if eq <= 0 {
			break
		}
		key := strings.ToLower(strings.TrimSpace(s[:eq]))
		s = strings.TrimLeft(s[eq+1:], " \t\r\n")
		if s == "" {
			break
		}
		var val string
		if s[0] == '"' || s[0] == '\'' {
			quote := s[0]
			s = s[1:]
			end := strings.IndexByte(s, quote)
			if end < 0 {
				break
			}
			val = s[:end]
			s = s[end+1:]
		} else {
			end := strings.IndexAny(s, " \t\r\n")
			if end < 0 {
				val = s
				s = ""
			} else {
				val = s[:end]
				s = s[end:]
			}
		}
		if key != "" && proto.ValidContextIdentifier(key) {
			attrs[key] = val
		}
	}
	return attrs
}

func readFirstTurnUserText(ctx context.Context, agent, path string) (string, bool) {
	rootDir := filepath.Dir(path)
	base := filepath.Base(path)
	dir, err := os.OpenRoot(rootDir)
	if err != nil {
		return "", false
	}
	defer dir.Close()
	info, err := dir.Lstat(base)
	if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
		return "", false
	}
	f, err := dir.Open(base)
	if err != nil {
		return "", false
	}
	defer f.Close()
	actual, err := f.Stat()
	if err != nil || !os.SameFile(info, actual) {
		return "", false
	}
	reader := bufio.NewReaderSize(io.LimitReader(f, maxTranscriptScanBytes+1), 32<<10)
	var bytesRead int
	for lineNo := 0; lineNo < maxTranscriptScanLines; lineNo++ {
		if ctx.Err() != nil {
			return "", false
		}
		line, err := reader.ReadBytes('\n')
		bytesRead += len(line)
		if bytesRead > maxTranscriptScanBytes {
			return "", true
		}
		trimmed := strings.TrimSpace(string(line))
		if trimmed != "" {
			if text, ok := extractFirstTurnUserLine(agent, []byte(trimmed)); ok {
				return strings.ToValidUTF8(text, ""), false
			}
		}
		if err != nil {
			break
		}
	}
	return "", false
}

func extractFirstTurnUserLine(agent string, line []byte) (string, bool) {
	switch agent {
	case "codex":
		return extractCodexUserLine(line)
	case "claude":
		return extractClaudeUserLine(line)
	case "agy":
		return extractAgyUserLine(line)
	default:
		return "", false
	}
}

func extractCodexUserLine(line []byte) (string, bool) {
	var row struct {
		Type    string          `json:"type"`
		Payload json.RawMessage `json:"payload"`
	}
	if json.Unmarshal(line, &row) != nil {
		return "", false
	}
	switch row.Type {
	case "event_msg":
		var payload struct {
			Type    string `json:"type"`
			Message string `json:"message"`
			Item    *struct {
				Type    string `json:"type"`
				Content []struct {
					Type string `json:"type"`
					Text string `json:"text"`
				} `json:"content"`
			} `json:"item"`
		}
		if json.Unmarshal(row.Payload, &payload) != nil {
			return "", false
		}
		if payload.Type == "item_completed" && payload.Item != nil && payload.Item.Type == "UserMessage" {
			var parts []string
			for _, c := range payload.Item.Content {
				if (c.Type == "text" || c.Type == "input_text") && strings.TrimSpace(c.Text) != "" {
					parts = append(parts, c.Text)
				}
			}
			if len(parts) > 0 {
				return strings.Join(parts, "\n"), true
			}
		}
		if payload.Type == "user_message" && strings.TrimSpace(payload.Message) != "" {
			return payload.Message, true
		}
	case "response_item":
		var payload struct {
			Type    string `json:"type"`
			Role    string `json:"role"`
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		}
		if json.Unmarshal(row.Payload, &payload) != nil || payload.Type != "message" || payload.Role != "user" {
			return "", false
		}
		var parts []string
		for _, c := range payload.Content {
			if (c.Type == "input_text" || c.Type == "text") && strings.TrimSpace(c.Text) != "" {
				parts = append(parts, c.Text)
			}
		}
		if len(parts) == 0 {
			return "", false
		}
		joined := strings.TrimSpace(strings.Join(parts, "\n"))
		if isCodexBoilerplateMessage(joined) {
			return "", false
		}
		return joined, true
	}
	return "", false
}

func isCodexBoilerplateMessage(text string) bool {
	if compat.HasContextTag(text) {
		return false
	}
	return strings.HasPrefix(text, "<environment_context>") ||
		strings.HasPrefix(text, "<permissions instructions>") ||
		strings.HasPrefix(text, "<INSTRUCTIONS>") ||
		strings.HasPrefix(text, "# AGENTS.md instructions")
}

func extractClaudeUserLine(line []byte) (string, bool) {
	var row struct {
		Type        string `json:"type"`
		IsMeta      bool   `json:"isMeta"`
		IsSidechain bool   `json:"isSidechain"`
		Message     struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		} `json:"message"`
	}
	if json.Unmarshal(line, &row) != nil || row.Type != "user" || row.IsMeta || row.IsSidechain {
		return "", false
	}
	if len(row.Message.Content) == 0 {
		return "", false
	}
	var asString string
	if json.Unmarshal(row.Message.Content, &asString) == nil {
		if strings.TrimSpace(asString) != "" {
			return asString, true
		}
		return "", false
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(row.Message.Content, &blocks) != nil {
		return "", false
	}
	var parts []string
	for _, b := range blocks {
		if b.Type == "text" && strings.TrimSpace(b.Text) != "" {
			parts = append(parts, b.Text)
		}
	}
	if len(parts) == 0 {
		return "", false
	}
	return strings.Join(parts, "\n"), true
}

func extractAgyUserLine(line []byte) (string, bool) {
	var row struct {
		Type    string `json:"type"`
		Source  string `json:"source"`
		Content string `json:"content"`
	}
	if json.Unmarshal(line, &row) != nil {
		return "", false
	}
	if row.Type != "USER_INPUT" && row.Type != "CORTEX_STEP_TYPE_USER_INPUT" {
		return "", false
	}
	if strings.EqualFold(strings.TrimSpace(row.Source), "SYSTEM") || strings.TrimSpace(row.Content) == "" {
		return "", false
	}
	return row.Content, true
}

// Charge JSON escaping as well as text bytes. Keep the index searchable
// when bodies do not fit, leaving room for the response truncation marker.
func (d *ContextDetail) limitResponse() {
	limit := proto.ContextDetailLimit - contextDetailHeadroom
	raw, _ := json.Marshal(d)
	if over := len(raw) - limit; over > 0 {
		d.Truncated = true
		over += 32
		trim := func(doc *contextDocument) {
			if over <= 0 || doc == nil {
				return
			}
			encoded, _ := json.Marshal(doc.Preview)
			over -= len(encoded) - 2
			doc.Preview = ""
			doc.Truncated = true
		}
		for i := len(d.Skills) - 1; i >= 0 && over > 0; i-- {
			trim(&d.Skills[i])
		}
		for i := len(d.Skills) - 1; i >= 0 && over > 0; i-- {
			encoded, _ := json.Marshal(d.Skills[i].Description)
			over -= len(encoded) - 2
			d.Skills[i].Description = ""
		}
		trim(d.MemoryIndex)
		for i := len(d.Injections) - 1; i >= 0 && over > 0; i-- {
			trim(&d.Injections[i])
		}
		for i := len(d.Rules) - 1; i >= 0 && over > 0; i-- {
			trim(&d.Rules[i])
		}
	}
}

func (d *ContextDetail) skills(ctx context.Context, home, root, rel, scope string, seen map[string]bool) {
	if !filepath.IsAbs(root) {
		return
	}
	dir, err := os.OpenRoot(root)
	if err != nil {
		return
	}
	defer dir.Close()
	f, err := dir.Open(filepath.FromSlash(rel))
	if err != nil {
		return
	}
	defer f.Close()
	entries, _ := f.ReadDir(256)
	slices.SortFunc(entries, func(a, b os.DirEntry) int { return strings.Compare(a.Name(), b.Name()) })
	allowSymlink := scope != "workspace"
	for _, entry := range entries {
		if ctx.Err() != nil {
			return
		}
		if len(d.Skills) >= 128 {
			d.Truncated = true
			return
		}
		isLink := allowSymlink && entry.Type()&os.ModeSymlink != 0
		if (!entry.IsDir() && !isLink) || !proto.ValidContextIdentifier(entry.Name()) || privateSetting.MatchString(entry.Name()) {
			continue
		}
		var doc *contextDocument
		if allowSymlink {
			doc = readHomeDocument(home, root, filepath.Join(rel, entry.Name(), "SKILL.md"), scope, 4<<10)
		} else {
			doc = readDocument(root, filepath.Join(rel, entry.Name(), "SKILL.md"), scope, 4<<10)
		}
		if doc == nil {
			continue
		}
		var meta struct{ Name, Description string }
		if rest, ok := strings.CutPrefix(doc.Preview, "---\n"); ok {
			if front, body, ok := strings.Cut(rest, "\n---"); ok {
				_ = yaml.Unmarshal([]byte(front), &meta)
				doc.Preview = strings.TrimLeft(body, "\r\n")
			}
		}
		doc.Name = entry.Name()
		if proto.ValidContextIdentifier(meta.Name) && !privateSetting.MatchString(meta.Name) {
			doc.Name = meta.Name
		}
		key := scope + "\x00" + doc.Name
		if seen[key] {
			continue
		}
		seen[key] = true
		doc.Label = doc.Name
		doc.ID = scope + "-" + strings.ReplaceAll(rel, "/", "-") + "-" + entry.Name()
		doc.Description = cutPreview(cleanPreview(strings.TrimSpace(meta.Description)), 512)
		// The catalog injects metadata. The body is read only when invoked.
		doc.EstimatedTokens = transcript.EstimateTokens(int64(len(doc.Name) + len(doc.Description)))
		d.Skills = append(d.Skills, *doc)
	}
}

func (d *ContextDetail) servers(src ContextSources, s *proto.Session, configs []string) {
	byName := map[string]*contextServer{}
	server := func(name string) *contextServer {
		if !proto.ValidContextIdentifier(name) || privateSetting.MatchString(name) {
			return nil
		}
		if byName[name] == nil {
			if len(byName) >= proto.ContextInventoryLimit {
				d.Truncated = true
				return nil
			}
			byName[name] = &contextServer{ContextMCPServer: proto.ContextMCPServer{Name: name}, Eager: []string{}, Lazy: []string{}}
		}
		return byName[name]
	}
	if s.Agent == "agy" && filepath.IsAbs(src.Profile) {
		visitSchemas(src.Profile, func(summary proto.ContextMCPServer, names []string) {
			if m := server(summary.Name); m != nil {
				m.Lazy = names
			}
		}, true)
	}
	for i, tools := range [][]string{src.Tools, src.Deferred} {
		for _, name := range tools[:min(1024, len(tools))] {
			rest, ok := strings.CutPrefix(name, "mcp__")
			host, tool, found := strings.Cut(rest, "__")
			if !ok || !found || !proto.ValidContextIdentifier(tool) {
				continue
			}
			if m := server(host); m != nil {
				if i == 0 {
					m.Eager = append(m.Eager, tool)
				} else {
					m.Lazy = append(m.Lazy, tool)
				}
			}
		}
	}
	var inv ContextInventory
	for _, path := range configs {
		if !filepath.IsAbs(path) {
			continue
		}
		if fi, err := os.Lstat(path); err != nil || !fi.Mode().IsRegular() {
			continue
		}
		inv.visitConfigured(path, s.Cwd, func(name string, c inventoryEntry) {
			m := server(name)
			if m == nil || len(m.Eager)+len(m.Lazy) > 0 {
				return
			}
			m.ConfiguredOnly = true
			enabled := c.EnabledTools
			if len(enabled) == 0 {
				enabled = c.Tools
			}
			for _, tool := range enabled[:min(256, len(enabled))] {
				if !slices.Contains(c.DisabledTools, tool) {
					m.Eager = append(m.Eager, tool)
				}
			}
			m.Lazy = c.LazyTools[:min(len(c.LazyTools), 256)]
		})
	}
	budget := 128 << 10
	for _, name := range slices.Sorted(maps.Keys(byName)) {
		m := byName[name]
		catalog := func(tools, exclude []string) []string {
			slices.Sort(tools)
			names := []string{}
			for _, tool := range slices.Compact(tools) {
				if !proto.ValidContextIdentifier(tool) || privateSetting.MatchString(tool) || slices.Contains(exclude, tool) {
					continue
				}
				if budget < len(tool)+3 {
					d.Truncated = true
					break
				}
				budget -= len(tool) + 3
				names = append(names, tool)
				if !m.ConfiguredOnly {
					m.EstimatedTokens += transcript.EstimateTokens(int64(len(tool) + 1))
				}
			}
			return names
		}
		m.Lazy = catalog(m.Lazy, nil)
		m.Eager = catalog(m.Eager, m.Lazy)
		m.EagerTools, m.LazyTools = len(m.Eager), len(m.Lazy)
		d.MCPServers = append(d.MCPServers, *m)
	}
}

// ContextSession only accepts a live, local, explicitly listed session.
func ContextSession(rows []proto.Session, id, remote string) *proto.Session {
	for i := range rows {
		s := &rows[i]
		if id != "" && s.SessionID == id && s.Status != proto.StatusOffline && s.SourceInstanceID != remote {
			return s
		}
	}
	return nil
}
