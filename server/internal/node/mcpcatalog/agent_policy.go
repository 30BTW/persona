package mcpcatalog

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
)

const (
	policyFileName = "agent-mcp-policy.json"

	personaOnly = "persona_only"
	allowlist   = "allowlist"
	inherit     = "inherit"

	maxPolicyBytes    = 64 << 10
	maxPolicyRules    = 128
	maxAllowedServers = 64
)

// AgentExposure decides which third-party MCP servers an Agent this node starts may load. Agent starts inherit the
// CLI's own user/project MCP registrations unless the launch isolates them. The rules are node-local and
// owner-controlled on purpose: a repository or a task prompt must not be able to grant itself MCP servers. A launcher
// rule names the launcher a task explicitly chose; a workspace rule names the canonical directory the task runs in.
// Existing sessions keep the policy in their record when they resume, where nil on an older session means the
// historical behavior (inherit), not persona-only. The zero AgentExposure has no policy file: persona-only.
type AgentExposure struct {
	dir, home string
	logf      func(string, ...any)
}

// NewAgentExposure reads the owner's rules and writes the generated configs in dir, the Node directory; home is where
// "~" and the default Claude profile are.
func NewAgentExposure(dir, home string, logf func(string, ...any)) AgentExposure {
	return AgentExposure{dir: dir, home: home, logf: logf}
}

// VisitorPolicy is what a visitor's session runs with, whatever the owner's rules or its record say.
func VisitorPolicy() *recordwire.MCPPolicy { return &recordwire.MCPPolicy{Mode: personaOnly} }

// ForNew is the policy of a session that has none yet: the owner's rule for launcher and cwd.
func (e AgentExposure) ForNew(launcher, cwd string, visitor bool) recordwire.MCPPolicy {
	if visitor {
		return *VisitorPolicy()
	}
	path := ""
	if e.dir != "" {
		path = filepath.Join(e.dir, policyFileName)
	}
	cfg, err := loadPolicyFile(path, e.home)
	if err != nil {
		// A broken policy must never widen exposure. Persona-only still starts; the log names the file and the
		// validation problem but no server environment or secret.
		e.logf("agent MCP policy: %v; using persona_only", err)
		return recordwire.MCPPolicy{Mode: personaOnly}
	}
	return cfg.policyFor(launcher, cwd)
}

// ForStart keeps a resumed session on what it started with; previous is its record, recorded false without one. A row
// from before this field existed and with a real Persona launcher/start record keeps inheriting (nil). A start that
// resumes nothing is always a new process for this policy purpose, even when async start reserved the id and wrote an
// initial row first; an external CLI placeholder row (ExternalResume with no launcher) is likewise not an old Persona
// session, so its resume uses the configured default.
func (e AgentExposure) ForStart(previous record.View, recorded, resumes, visitor bool, launcher, cwd string) *recordwire.MCPPolicy {
	if recorded && !visitor {
		if policy := previous.MCPPolicy(); policy != nil {
			return policy
		}
		if resumes && isLegacyStarted(previous) {
			return nil
		}
	}
	policy := e.ForNew(launcher, cwd, visitor)
	return &policy
}

// ForFork carries the source's exposure into a branch or side chat. A recorded old session keeps nil (legacy inherit);
// an external source, unrecorded or only a placeholder row, gets the configured default for the launcher and directory:
// the branch's row names a launcher, so nil there would make its first resume look like an old session's.
func (e AgentExposure) ForFork(source record.View, recorded bool, launcher, cwd string) *recordwire.MCPPolicy {
	if recorded {
		if policy := source.MCPPolicy(); policy != nil || isLegacyStarted(source) {
			return policy
		}
	}
	policy := e.ForNew(launcher, cwd, false)
	return &policy
}

// isLegacyStarted says a record without a policy is a session Persona started before the field existed.
func isLegacyStarted(previous record.View) bool {
	return previous.Launcher() != "" || !previous.ExternalResume() && !previous.StartedAt().IsZero()
}

// policyFile is the optional agent-mcp-policy.json in the Node directory. An absent file keeps the
// secure default for newly started sessions; an explicit {"default":{"mode":"inherit"}} preserves the old behavior
// for every new session.
type policyFile struct {
	Default    recordwire.MCPPolicy            `json:"default"`
	Launchers  map[string]recordwire.MCPPolicy `json:"launchers,omitempty"`
	Workspaces []workspaceRule                 `json:"workspaces,omitempty"`
}

// workspaceRule applies to cwd and its descendants. The longest matching prefix wins over launcher and
// default rules.
type workspaceRule struct {
	Prefix  string   `json:"prefix"`
	Mode    string   `json:"mode,omitempty"`
	Servers []string `json:"servers,omitempty"`
}

func normalizePolicy(p *recordwire.MCPPolicy) error {
	if p.Mode == "" {
		p.Mode = personaOnly
	}
	switch p.Mode {
	case personaOnly, inherit:
		if len(p.Servers) != 0 {
			return fmt.Errorf("agent MCP policy: mode %s cannot name servers", p.Mode)
		}
	case allowlist:
		if len(p.Servers) > maxAllowedServers {
			return fmt.Errorf("agent MCP policy: more than %d allowed servers", maxAllowedServers)
		}
	default:
		return fmt.Errorf("agent MCP policy: unknown mode %q", p.Mode)
	}
	seen := make(map[string]bool, len(p.Servers))
	for _, name := range p.Servers {
		if !validServerName(name) {
			return fmt.Errorf("agent MCP policy: invalid server name %q", name)
		}
		if seen[name] {
			return fmt.Errorf("agent MCP policy: duplicate server name %q", name)
		}
		seen[name] = true
	}
	sort.Strings(p.Servers)
	return nil
}

// validServerName deliberately accepts only the ASCII server-name characters Claude Code can put in an MCP
// namespace. It never matches a path or a shell fragment.
func validServerName(name string) bool {
	if name == "" || len(name) > 128 || name == "." || name == ".." || strings.Contains(name, "__") || compat.IsMCPServer(name) {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-' || c == '.' {
			continue
		}
		return false
	}
	return true
}

func loadPolicyFile(path, home string) (policyFile, error) {
	var cfg policyFile
	cfg.Default.Mode = personaOnly
	if path == "" {
		return cfg, nil
	}
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return cfg, nil
	}
	if err != nil {
		return cfg, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return cfg, err
	}
	if !info.Mode().IsRegular() || info.Size() > maxPolicyBytes {
		return cfg, fmt.Errorf("%s is not a regular policy file within %d bytes", path, maxPolicyBytes)
	}
	data, err := io.ReadAll(io.LimitReader(f, maxPolicyBytes+1))
	if err != nil {
		return cfg, err
	}
	if len(data) > maxPolicyBytes {
		return cfg, fmt.Errorf("%s is too large", path)
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&cfg); err != nil {
		return cfg, err
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		return cfg, fmt.Errorf("%s: trailing data after the JSON document", path)
	}
	if err := normalizePolicy(&cfg.Default); err != nil {
		return cfg, err
	}
	if len(cfg.Launchers) > maxPolicyRules {
		return cfg, fmt.Errorf("agent MCP policy: more than %d launcher rules", maxPolicyRules)
	}
	for launcher, policy := range cfg.Launchers {
		if launcher == "" || len(launcher) > 128 || strings.ContainsAny(launcher, "\x00\r\n") {
			return cfg, fmt.Errorf("agent MCP policy: invalid launcher name")
		}
		if err := normalizePolicy(&policy); err != nil {
			return cfg, fmt.Errorf("launcher %q: %w", launcher, err)
		}
		cfg.Launchers[launcher] = policy
	}
	if len(cfg.Workspaces) > maxPolicyRules {
		return cfg, fmt.Errorf("agent MCP policy: more than %d workspace rules", maxPolicyRules)
	}
	for i := range cfg.Workspaces {
		rule := &cfg.Workspaces[i]
		rule.Prefix = expandHome(rule.Prefix, home)
		if !filepath.IsAbs(rule.Prefix) {
			return cfg, fmt.Errorf("agent MCP policy: workspace prefix %q must be absolute", rule.Prefix)
		}
		rule.Prefix = canonicalPath(rule.Prefix)
		policy := recordwire.MCPPolicy{Mode: rule.Mode, Servers: rule.Servers}
		if err := normalizePolicy(&policy); err != nil {
			return cfg, fmt.Errorf("workspace %q: %w", rule.Prefix, err)
		}
		rule.Mode, rule.Servers = policy.Mode, policy.Servers
	}
	return cfg, nil
}

func expandHome(path, home string) string {
	if path == "~" {
		return home
	}
	if strings.HasPrefix(path, "~/") || strings.HasPrefix(path, `~\`) {
		return filepath.Join(home, path[2:])
	}
	return path
}

func canonicalPath(path string) string {
	if path == "" {
		return ""
	}
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	// Resolve the nearest existing ancestor and keep the not-yet-created tail: a workspace rule must also match a
	// task directory that is about to be created under a symlinked home or temporary root.
	var missing []string
	for current := path; ; current = filepath.Dir(current) {
		if resolved, err := filepath.EvalSymlinks(current); err == nil {
			path = resolved
			for i := len(missing) - 1; i >= 0; i-- {
				path = filepath.Join(path, missing[i])
			}
			break
		}
		parent := filepath.Dir(current)
		if parent == current {
			break
		}
		missing = append(missing, filepath.Base(current))
	}
	path = filepath.Clean(path)
	if runtime.GOOS == "windows" {
		path = strings.ToLower(path)
	}
	return path
}

func pathWithin(prefix, target string) bool {
	if prefix == "" || target == "" {
		return false
	}
	rel, err := filepath.Rel(prefix, target)
	if err != nil {
		return false
	}
	if rel == "." {
		return true
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

func (cfg policyFile) policyFor(launcher, cwd string) recordwire.MCPPolicy {
	if cwd != "" {
		canonical := canonicalPath(cwd)
		best := -1
		var selected *workspaceRule
		for i := range cfg.Workspaces {
			rule := &cfg.Workspaces[i]
			if !pathWithin(rule.Prefix, canonical) {
				continue
			}
			if len(rule.Prefix) > best {
				best = len(rule.Prefix)
				selected = rule
			}
		}
		if selected != nil {
			return recordwire.MCPPolicy{Mode: selected.Mode, Servers: append([]string(nil), selected.Servers...)}
		}
	}
	if policy, ok := cfg.Launchers[launcher]; ok {
		return recordwire.MCPPolicy{Mode: policy.Mode, Servers: append([]string(nil), policy.Servers...)}
	}
	return recordwire.MCPPolicy{Mode: cfg.Default.Mode, Servers: append([]string(nil), cfg.Default.Servers...)}
}
