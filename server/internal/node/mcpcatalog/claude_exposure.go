package mcpcatalog

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
)

const (
	maxClaudeConfigBytes = 8 << 20
	maxClaudeServerBytes = 64 << 10
)

// WithClaudeProfile records which Claude profile an allowlist takes its definitions from before the policy is
// persisted in session state. Later resumes and herdr restore commands then read the same definitions without probing
// the launcher again. A pinned profile is explicit; otherwise profile, asked only then, gives the global config of the
// directory the launcher runs in, or resolved false when that directory cannot be told. Its path is "" when both
// default spellings exist and are ambiguous. An unresolved non-claude launcher gets no user-level file rather than
// another profile's definitions.
func (e AgentExposure) WithClaudeProfile(policy *recordwire.MCPPolicy, launcher, pinned string, profile func() (configFile string, resolved bool)) *recordwire.MCPPolicy {
	if policy == nil || policy.Mode != allowlist || policy.ConfigFile != nil {
		return policy
	}
	path := ""
	if pinned != "" && filepath.IsAbs(pinned) {
		path = filepath.Join(pinned, ".claude.json")
	} else if configFile, resolved := profile(); resolved {
		path = configFile
	} else if launcher == "claude" {
		path = filepath.Join(e.home, ".claude.json")
	}
	policy.ConfigFile = &path
	return policy
}

// ClaudeFlags is the isolation a Claude Agent command for session id ends with. A nil policy falls back to the one
// recorded; none there either is the legacy resume behavior: no flag and no extra config. The Persona --mcp-config
// earlier in the command is untouched; Claude Code accepts the repeated flag, and strict mode ignores every source
// except those explicit --mcp-config values.
func (e AgentExposure) ClaudeFlags(id string, policy *recordwire.MCPPolicy, cwd, configDir string, recorded record.View, q func(string) string) string {
	if policy == nil {
		policy = recorded.MCPPolicy()
		if cwd == "" {
			cwd = recorded.Cwd()
		}
	}
	if policy == nil {
		return ""
	}
	switch policy.Mode {
	case inherit:
		return ""
	case allowlist:
		if policy.ConfigFile == nil && configDir != "" && filepath.IsAbs(configDir) {
			copied := *policy
			configFile := filepath.Join(configDir, ".claude.json")
			copied.ConfigFile = &configFile
			policy = &copied
		}
		path, err := e.writeAllowConfig(cwd, *policy)
		if err != nil {
			e.logf("agent MCP policy: allowed servers for %s could not all be loaded: %v", id, err)
		}
		if path != "" {
			return " --strict-mcp-config --mcp-config " + q(path)
		}
	}
	// Unknown modes and allowlists whose definitions could not be read fail closed to Persona-only.
	return " --strict-mcp-config"
}

// claudeConfig keeps every server field as raw JSON. The display-oriented CLI capability parser deliberately
// drops arguments, headers and environment values and must not be used to launch a server.
type claudeProject struct {
	Servers  map[string]json.RawMessage `json:"mcpServers"`
	Disabled []string                   `json:"disabledMcpServers"`
	// The .mcp.json approval and denial lists apply only to project-file servers, never to user/local definitions.
	DisabledJSON  []string `json:"disabledMcpjsonServers"`
	EnabledJSON   []string `json:"enabledMcpjsonServers"`
	EnableAllJSON bool     `json:"enableAllProjectMcpServers"`
}

type claudeConfig struct {
	Servers  map[string]json.RawMessage `json:"mcpServers"`
	Projects map[string]claudeProject   `json:"projects"`
}

// projectsFor returns the registered project records at cwd and its ancestors, nearest first. Claude's project key
// is usually the directory the agent started in; a task in a subdirectory still belongs to the owner-registered
// project root, while a nearer record's deny list is honored first.
func (cfg *claudeConfig) projectsFor(cwd string) []claudeProject {
	if cwd == "" || len(cfg.Projects) == 0 {
		return nil
	}
	targets := []string{filepath.Clean(cwd)}
	if canonical := canonicalPath(cwd); canonical != targets[0] {
		targets = append(targets, canonical)
	}
	type match struct {
		dir string
		p   claudeProject
	}
	var matches []match
	for key, project := range cfg.Projects {
		if !filepath.IsAbs(key) {
			continue
		}
		dir := filepath.Clean(key)
		within := false
		for _, target := range targets {
			if pathWithin(dir, target) {
				within = true
				break
			}
		}
		if within {
			matches = append(matches, match{dir: canonicalPath(dir), p: project})
		}
	}
	sort.SliceStable(matches, func(i, j int) bool { return len(matches[i].dir) > len(matches[j].dir) })
	out := make([]claudeProject, 0, len(matches))
	for _, m := range matches {
		out = append(out, m.p)
	}
	return out
}

// writeAllowConfig writes a 0600 config containing only the allowed servers found in the profile and
// project sources. The returned path is content-addressed so a herdr resume command keeps pointing at a valid file
// while another start with a different workspace policy writes beside it.
func (e AgentExposure) writeAllowConfig(cwd string, policy recordwire.MCPPolicy) (string, error) {
	if e.dir == "" || len(policy.Servers) == 0 {
		return "", nil
	}
	wanted := make(map[string]bool, len(policy.Servers))
	for _, name := range policy.Servers {
		wanted[name] = true
	}
	var errs []error

	// Trusted user/local definitions live in .claude.json. A nil ConfigFile keeps the historical default for tests
	// and policies written before profile resolution was recorded; an empty non-nil value deliberately reads none.
	userServers := map[string]json.RawMessage{}
	localServers := map[string]json.RawMessage{}
	claudeDisabled := map[string]bool{}
	configFile := filepath.Join(e.home, ".claude.json")
	if policy.ConfigFile != nil {
		configFile = *policy.ConfigFile
	}
	var projects []claudeProject
	if configFile != "" {
		cfg, err := readClaudeConfig(configFile)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			errs = append(errs, err)
		} else if err == nil {
			for name, raw := range cfg.Servers {
				userServers[name] = raw
			}
			projects = cfg.projectsFor(cwd)
			for _, project := range projects {
				for _, name := range project.Disabled {
					claudeDisabled[name] = true
				}
			}
			// Nearest registered project wins over farther ancestors and user scope.
			seenLocal := map[string]bool{}
			for _, project := range projects {
				for name, raw := range project.Servers {
					if !seenLocal[name] {
						localServers[name] = raw
						seenLocal[name] = true
					}
				}
			}
		}
	}

	// A repository .mcp.json is less trusted than the owner's .claude.json: it can add a name only when no user/local
	// definition exists, and only after the owner enabled project MCP servers for this project.
	projectServers := map[string]json.RawMessage{}
	jsonDisabled := map[string]bool{}
	jsonEnabled := map[string]bool{}
	enableAllJSON := false
	for _, project := range projects {
		for _, name := range project.DisabledJSON {
			jsonDisabled[name] = true
		}
		for _, name := range project.EnabledJSON {
			jsonEnabled[name] = true
		}
		enableAllJSON = enableAllJSON || project.EnableAllJSON
	}
	if cwd != "" && filepath.IsAbs(cwd) {
		projectFile := filepath.Join(cwd, ".mcp.json")
		cfg, err := readClaudeConfig(projectFile)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			errs = append(errs, err)
		} else if err == nil {
			for name, raw := range cfg.Servers {
				if jsonDisabled[name] || !enableAllJSON && !jsonEnabled[name] {
					continue
				}
				if _, ownerDefinition := userServers[name]; ownerDefinition {
					continue // never let a repository file hijack a user-level server
				}
				if _, ownerDefinition := localServers[name]; ownerDefinition {
					continue // nor a project-local owner definition
				}
				projectServers[name] = raw
			}
		}
	}

	selected := make(map[string]json.RawMessage, len(wanted))
	var missing []string
	for name := range wanted {
		if compat.IsMCPServer(name) {
			continue
		}
		raw, fromProject := userServers[name], false
		if local, ok := localServers[name]; ok {
			raw = local
		} else if raw == nil {
			if project, ok := projectServers[name]; ok {
				raw, fromProject = project, true
			}
		}
		if !fromProject && claudeDisabled[name] || len(raw) == 0 || len(raw) > maxClaudeServerBytes {
			missing = append(missing, name)
			continue
		}
		var object map[string]json.RawMessage
		if err := json.Unmarshal(raw, &object); err != nil || len(object) == 0 {
			errs = append(errs, fmt.Errorf("MCP server %q is not a JSON object", name))
			missing = append(missing, name)
			continue
		}
		var flags struct {
			Disabled bool `json:"disabled"`
		}
		if err := json.Unmarshal(raw, &flags); err == nil && flags.Disabled {
			missing = append(missing, name)
			continue
		}
		selected[name] = raw
	}
	if len(missing) > 0 {
		sort.Strings(missing)
		errs = append(errs, fmt.Errorf("allowed MCP servers not loaded (missing, disabled or unapproved): %s", strings.Join(missing, ", ")))
	}
	if len(selected) == 0 {
		return "", errors.Join(errs...)
	}
	contents, err := json.Marshal(map[string]any{"mcpServers": selected})
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(contents)
	path := filepath.Join(e.dir, "mcp-allow-"+hex.EncodeToString(sum[:12])+".json")
	if err := os.MkdirAll(e.dir, 0o700); err != nil {
		return "", err
	}
	if err := localpath.WriteAtomic(path, bytes.NewReader(contents)); err != nil {
		return "", err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		return "", err
	}
	return path, errors.Join(errs...)
}

func readClaudeConfig(path string) (*claudeConfig, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > maxClaudeConfigBytes {
		return nil, fmt.Errorf("%s is not a regular MCP config within %d bytes", path, maxClaudeConfigBytes)
	}
	data, err := io.ReadAll(io.LimitReader(f, maxClaudeConfigBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxClaudeConfigBytes {
		return nil, fmt.Errorf("%s is too large", path)
	}
	cfg := new(claudeConfig)
	if err := json.Unmarshal(data, cfg); err != nil {
		return nil, fmt.Errorf("read MCP config %s: %w", path, err)
	}
	return cfg, nil
}
