package wa

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Short-command prefix routes (agent_prefix_routes) and model aliases (agent_model_aliases),
// matching the existing Feishu extension's /agent behavior:
//   - main: deliver into Persona's active main conversation (falling back to a new assistant conversation)
//   - conversation: start or continue an isolated assistant conversation
//   - session: start or continue a direct session on a machine via POST /api/v1/sessions

const (
	agentRouteTargetMain         = "main"
	agentRouteTargetConversation = "conversation"
	agentRouteTargetSession      = "session"

	agentRouteSourcePrefixRoute = "prefix_route"
	agentRouteSourceModelAlias  = "model_alias"

	maxAgentPrefixRoutes = 32
	maxAgentModelAliases = 32
	maxAgentRouteHostLen = 100
	maxAgentRouteDirLen  = 500
)

type agentPrefixRoute struct {
	Prefix         string
	Target         string // main | conversation | session
	Source         string // prefix_route | model_alias
	Launcher       string
	Model          string
	Effort         string
	Host           string
	Machine        string
	Dir            string
	PermissionMode string
	Promote        bool
	Fallbacks      []agentRouteCandidate
	Retry          agentRouteRetry
}

func (r agentPrefixRoute) key() string {
	return strings.ToLower(strings.TrimSpace(r.Prefix)) + "|" + r.Target + "|" + r.Source
}

// AgentRouteConfigItem is one configured entry of Config.AgentPrefixRoutes or Config.AgentModelAliases.
// It unmarshals both structured objects and legacy "<prefix>=k=v,..." strings.
type AgentRouteConfigItem struct {
	Raw              string `json:"-"`
	Prefix           string `json:"prefix"`
	Target           string `json:"target,omitempty"`
	Launcher         string `json:"launcher,omitempty"`
	Model            string `json:"model,omitempty"`
	Effort           string `json:"effort,omitempty"`
	Host             string `json:"host,omitempty"`
	Machine          string `json:"machine,omitempty"`
	Dir              string `json:"dir,omitempty"`
	PermissionMode   string `json:"permission_mode,omitempty"`
	Promote          *bool  `json:"promote,omitempty"`
	Fallbacks        string `json:"fallbacks,omitempty"`
	RetryMaxAttempts *int   `json:"retry_max_attempts,omitempty"`
	RetryBaseMs      *int   `json:"retry_base_ms,omitempty"`
	RetryMaxMs       *int   `json:"retry_max_ms,omitempty"`
	CooldownSeconds  *int   `json:"cooldown_seconds,omitempty"`
	fromObject       bool   `json:"-"`
}

func decodeStrictRouteBool(raw json.RawMessage, field string) (*bool, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, nil
	}
	var b bool
	if err := json.Unmarshal(trimmed, &b); err != nil {
		return nil, fmt.Errorf("field %q must be a boolean", field)
	}
	return &b, nil
}

func parseRouteBoolLiteral(raw string) (bool, bool) {
	switch {
	case strings.EqualFold(raw, "true"):
		return true, true
	case strings.EqualFold(raw, "false"):
		return false, true
	default:
		return false, false
	}
}

func decodeStrictRouteInt(raw json.RawMessage, field string) (*int, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, nil
	}
	n, err := strconv.Atoi(string(trimmed))
	if err != nil {
		return nil, fmt.Errorf("field %q must be an integer", field)
	}
	return &n, nil
}

func (it *AgentRouteConfigItem) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return fmt.Errorf("route item must be an object or legacy string")
	}
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(trimmed, &s); err != nil {
			return err
		}
		*it = AgentRouteConfigItem{Raw: s}
		return nil
	}
	if trimmed[0] != '{' {
		return fmt.Errorf("route item must be an object or legacy string")
	}
	if err := checkStrictJSONObject(trimmed, maxConfigJSONBytes, true, nil); err != nil {
		return err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &fields); err != nil {
		return err
	}
	out := AgentRouteConfigItem{fromObject: true}
	seen := map[string]bool{}
	claimField := func(canonical string) error {
		if seen[canonical] {
			return fmt.Errorf("sets %q more than once", canonical)
		}
		seen[canonical] = true
		return nil
	}
	setStr := func(canonical, rawKey string, rawVal json.RawMessage) (string, error) {
		if err := claimField(canonical); err != nil {
			return "", err
		}
		if bytes.Equal(bytes.TrimSpace(rawVal), []byte("null")) {
			return "", nil
		}
		var s string
		if err := json.Unmarshal(rawVal, &s); err != nil {
			return "", fmt.Errorf("field %q must be a string", rawKey)
		}
		return strings.TrimSpace(s), nil
	}
	for k, v := range fields {
		switch k {
		case "prefix":
			s, err := setStr("prefix", k, v)
			if err != nil {
				return err
			}
			out.Prefix = s
		case "target":
			s, err := setStr("target", k, v)
			if err != nil {
				return err
			}
			out.Target = s
		case "launcher":
			s, err := setStr("launcher", k, v)
			if err != nil {
				return err
			}
			out.Launcher = s
		case "model":
			s, err := setStr("model", k, v)
			if err != nil {
				return err
			}
			out.Model = s
		case "effort":
			s, err := setStr("effort", k, v)
			if err != nil {
				return err
			}
			out.Effort = s
		case "host":
			s, err := setStr("host", k, v)
			if err != nil {
				return err
			}
			out.Host = s
		case "machine", "machine_id":
			s, err := setStr("machine", k, v)
			if err != nil {
				return err
			}
			out.Machine = s
		case "dir", "cwd":
			s, err := setStr("dir", k, v)
			if err != nil {
				return err
			}
			out.Dir = s
		case "permission_mode":
			s, err := setStr("permission_mode", k, v)
			if err != nil {
				return err
			}
			out.PermissionMode = s
		case "promote":
			if err := claimField("promote"); err != nil {
				return err
			}
			b, err := decodeStrictRouteBool(v, k)
			if err != nil {
				return err
			}
			out.Promote = b
		case "fallbacks":
			s, err := setStr("fallbacks", k, v)
			if err != nil {
				return err
			}
			out.Fallbacks = s
		case "retry_max_attempts":
			if err := claimField("retry_max_attempts"); err != nil {
				return err
			}
			n, err := decodeStrictRouteInt(v, k)
			if err != nil {
				return err
			}
			out.RetryMaxAttempts = n
		case "retry_base_ms":
			if err := claimField("retry_base_ms"); err != nil {
				return err
			}
			n, err := decodeStrictRouteInt(v, k)
			if err != nil {
				return err
			}
			out.RetryBaseMs = n
		case "retry_max_ms":
			if err := claimField("retry_max_ms"); err != nil {
				return err
			}
			n, err := decodeStrictRouteInt(v, k)
			if err != nil {
				return err
			}
			out.RetryMaxMs = n
		case "cooldown_seconds":
			if err := claimField("cooldown_seconds"); err != nil {
				return err
			}
			n, err := decodeStrictRouteInt(v, k)
			if err != nil {
				return err
			}
			out.CooldownSeconds = n
		default:
			return fmt.Errorf("unknown field %q", k)
		}
	}
	*it = out
	return nil
}

func splitAgentRouteFallbacks(raw, listField, prefix string) ([]string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, nil
	}
	if len(trimmed) > maxAgentRouteFallbacksBytes {
		return nil, fmt.Errorf("%s: %q fallbacks exceeds %d bytes", listField, prefix, maxAgentRouteFallbacksBytes)
	}
	norm := strings.ReplaceAll(trimmed, "\r\n", "\n")
	rawParts := strings.Split(strings.ReplaceAll(norm, "\n", ";"), ";")
	for len(rawParts) > 0 && strings.TrimSpace(rawParts[len(rawParts)-1]) == "" {
		rawParts = rawParts[:len(rawParts)-1]
	}
	if len(rawParts) == 0 {
		return nil, fmt.Errorf("%s: %q fallback entry must not be empty", listField, prefix)
	}
	out := make([]string, 0, len(rawParts))
	for _, p := range rawParts {
		s := strings.TrimSpace(p)
		if s == "" {
			return nil, fmt.Errorf("%s: %q fallback entry must not be empty", listField, prefix)
		}
		out = append(out, s)
	}
	return out, nil
}

func parseRouteFallbackCandidate(entry, listField, prefix string, isAlias bool) (agentRouteCandidate, error) {
	if len(entry) > maxAgentRouteFallbackLen {
		return agentRouteCandidate{}, fmt.Errorf("%s: %q fallback entry exceeds %d bytes", listField, prefix, maxAgentRouteFallbackLen)
	}
	cand := agentRouteCandidate{Target: agentRouteTargetConversation}
	seen := map[string]bool{}
	for _, part := range strings.Split(entry, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			return agentRouteCandidate{}, fmt.Errorf("%s: %q fallback has empty key=value part", listField, prefix)
		}
		k, v, ok := strings.Cut(part, "=")
		if !ok {
			return agentRouteCandidate{}, fmt.Errorf("%s: %q fallback part %q must be key=value", listField, prefix, part)
		}
		key := strings.ToLower(strings.TrimSpace(k))
		val := strings.TrimSpace(v)
		if val == "" {
			return agentRouteCandidate{}, fmt.Errorf("%s: %q fallback %q must not be empty", listField, prefix, key)
		}
		claimFallbackKey := func(canon string) error {
			if seen[canon] {
				return fmt.Errorf("%s: %q fallback sets %s more than once", listField, prefix, canon)
			}
			seen[canon] = true
			return nil
		}
		switch key {
		case "target":
			if err := claimFallbackKey("target"); err != nil {
				return agentRouteCandidate{}, err
			}
			cand.Target = strings.ToLower(val)
		case "launcher":
			if err := claimFallbackKey("launcher"); err != nil {
				return agentRouteCandidate{}, err
			}
			cand.Launcher = val
		case "model":
			if err := claimFallbackKey("model"); err != nil {
				return agentRouteCandidate{}, err
			}
			cand.Model = val
		case "effort":
			if err := claimFallbackKey("effort"); err != nil {
				return agentRouteCandidate{}, err
			}
			cand.Effort = val
		case "host":
			if err := claimFallbackKey("host"); err != nil {
				return agentRouteCandidate{}, err
			}
			cand.Host = val
		case "machine", "machine_id":
			if err := claimFallbackKey("machine"); err != nil {
				return agentRouteCandidate{}, err
			}
			cand.Machine = val
		case "dir", "cwd":
			if err := claimFallbackKey("dir"); err != nil {
				return agentRouteCandidate{}, err
			}
			cand.Dir = val
		case "permission_mode":
			if err := claimFallbackKey("permission_mode"); err != nil {
				return agentRouteCandidate{}, err
			}
			cand.PermissionMode = val
		default:
			return agentRouteCandidate{}, fmt.Errorf("%s: %q fallback has unknown key %q", listField, prefix, key)
		}
	}
	if isAlias {
		if cand.Target != agentRouteTargetConversation {
			return agentRouteCandidate{}, fmt.Errorf("%s: %q fallback target must be conversation", listField, prefix)
		}
		if cand.Host != "" || cand.Dir != "" {
			return agentRouteCandidate{}, fmt.Errorf("%s: %q fallback cannot set host or dir", listField, prefix)
		}
	} else {
		switch cand.Target {
		case agentRouteTargetConversation, agentRouteTargetSession:
		default:
			return agentRouteCandidate{}, fmt.Errorf("%s: %q fallback target must be conversation or session", listField, prefix)
		}
		if cand.Target != agentRouteTargetSession && (cand.Host != "" || cand.Dir != "") {
			return agentRouteCandidate{}, fmt.Errorf("%s: %q fallback host/dir require target=session", listField, prefix)
		}
	}
	if cand.PermissionMode != "" && cand.PermissionMode != agentPermissionDefault && cand.PermissionMode != agentPermissionBypass {
		return agentRouteCandidate{}, fmt.Errorf("%s: %q fallback invalid permission_mode %q", listField, prefix, cand.PermissionMode)
	}
	if cand.Launcher == "" && cand.Model == "" && cand.Effort == "" && cand.Host == "" && cand.Machine == "" && cand.Dir == "" {
		return agentRouteCandidate{}, fmt.Errorf("%s: %q fallback must specify at least one target option", listField, prefix)
	}
	return cand, nil
}

func parseRouteConfigItem(item AgentRouteConfigItem, listField, source, suffix string, isAlias bool) (agentPrefixRoute, error) {
	if !item.fromObject && item.Raw != "" {
		return parseLegacyRouteString(item.Raw, listField, source, suffix, isAlias)
	}
	r := agentPrefixRoute{
		Prefix:         strings.TrimSpace(item.Prefix),
		Target:         strings.ToLower(strings.TrimSpace(item.Target)),
		Source:         source,
		Launcher:       strings.TrimSpace(item.Launcher),
		Model:          strings.TrimSpace(item.Model),
		Effort:         strings.TrimSpace(item.Effort),
		Host:           strings.TrimSpace(item.Host),
		Machine:        strings.TrimSpace(item.Machine),
		Dir:            strings.TrimSpace(item.Dir),
		PermissionMode: strings.TrimSpace(item.PermissionMode),
	}
	if isAlias && r.Target == "" {
		r.Target = agentRouteTargetConversation
	}
	if item.Promote != nil {
		r.Promote = *item.Promote
	}
	if item.RetryMaxAttempts != nil {
		r.Retry.MaxAttempts = *item.RetryMaxAttempts
	}
	if item.RetryBaseMs != nil {
		r.Retry.BaseMs = *item.RetryBaseMs
	}
	if item.RetryMaxMs != nil {
		r.Retry.MaxMs = *item.RetryMaxMs
	}
	if item.CooldownSeconds != nil {
		r.Retry.CooldownSeconds = *item.CooldownSeconds
	} else {
		r.Retry.CooldownSeconds = -1 // sentinel for default when fallbacks present
	}
	if item.Fallbacks != "" {
		entries, err := splitAgentRouteFallbacks(item.Fallbacks, listField, r.Prefix)
		if err != nil {
			return agentPrefixRoute{}, err
		}
		if len(entries) > maxAgentRouteFallbacks {
			return agentPrefixRoute{}, fmt.Errorf("%s: %q allows at most %d fallbacks", listField, r.Prefix, maxAgentRouteFallbacks)
		}
		for _, entry := range entries {
			cand, err := parseRouteFallbackCandidate(entry, listField, r.Prefix, isAlias)
			if err != nil {
				return agentPrefixRoute{}, err
			}
			r.Fallbacks = append(r.Fallbacks, cand)
		}
	}
	if err := validateParsedRoute(&r, listField, suffix, isAlias); err != nil {
		return agentPrefixRoute{}, err
	}
	return r, nil
}

func parseLegacyRouteString(raw, listField, source, suffix string, isAlias bool) (agentPrefixRoute, error) {
	line := strings.TrimSpace(raw)
	prefixRaw, rest, ok := strings.Cut(line, "=")
	if !ok {
		return agentPrefixRoute{}, fmt.Errorf("%s: legacy rule %q must use prefix=...", listField, line)
	}
	r := agentPrefixRoute{
		Prefix: strings.TrimSpace(prefixRaw),
		Source: source,
		Retry:  agentRouteRetry{CooldownSeconds: -1},
	}
	if isAlias {
		r.Target = agentRouteTargetConversation
	}
	for _, part := range strings.Split(rest, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		k, v, hasEq := strings.Cut(part, "=")
		if !hasEq {
			if !isAlias && r.Target == "" {
				r.Target = strings.ToLower(part)
				continue
			}
			return agentPrefixRoute{}, fmt.Errorf("%s: %q invalid token %q", listField, r.Prefix, part)
		}
		key := strings.ToLower(strings.TrimSpace(k))
		val := strings.TrimSpace(v)
		switch key {
		case "target":
			r.Target = strings.ToLower(val)
		case "launcher":
			r.Launcher = val
		case "model":
			r.Model = val
		case "effort":
			r.Effort = val
		case "host":
			r.Host = val
		case "machine", "machine_id":
			r.Machine = val
		case "dir", "cwd":
			r.Dir = val
		case "permission_mode":
			r.PermissionMode = val
		case "promote":
			b, ok := parseRouteBoolLiteral(val)
			if !ok {
				return agentPrefixRoute{}, fmt.Errorf("%s: %q promote must be true or false", listField, r.Prefix)
			}
			r.Promote = b
		default:
			return agentPrefixRoute{}, fmt.Errorf("%s: %q unknown key %q", listField, r.Prefix, key)
		}
	}
	if err := validateParsedRoute(&r, listField, suffix, isAlias); err != nil {
		return agentPrefixRoute{}, err
	}
	return r, nil
}

func validateParsedRoute(r *agentPrefixRoute, listField, suffix string, isAlias bool) error {
	if err := validateSingleAgentPrefix(r.Prefix, fmt.Sprintf("%s prefix %q", listField, r.Prefix), suffix, true); err != nil {
		return err
	}
	if isAlias {
		if r.Target != agentRouteTargetConversation {
			return fmt.Errorf("%s: %q target must be conversation", listField, r.Prefix)
		}
		if r.Host != "" || r.Dir != "" {
			return fmt.Errorf("%s: %q cannot set host or dir", listField, r.Prefix)
		}
	} else {
		switch r.Target {
		case agentRouteTargetMain, agentRouteTargetConversation, agentRouteTargetSession:
		default:
			return fmt.Errorf("%s: %q target must be main, conversation, or session", listField, r.Prefix)
		}
		if r.Target == agentRouteTargetMain && (r.Model != "" || r.Effort != "" || r.Host != "" || r.Dir != "" || r.Promote) {
			return fmt.Errorf("%s: %q target=main cannot set model, effort, host, dir, or promote", listField, r.Prefix)
		}
		if r.Target == agentRouteTargetConversation && (r.Host != "" || r.Dir != "") {
			return fmt.Errorf("%s: %q target=conversation cannot set host or dir", listField, r.Prefix)
		}
	}
	if utf8.RuneCountInString(r.Host) > maxAgentRouteHostLen {
		return fmt.Errorf("%s: %q host exceeds %d characters", listField, r.Prefix, maxAgentRouteHostLen)
	}
	if utf8.RuneCountInString(r.Dir) > maxAgentRouteDirLen {
		return fmt.Errorf("%s: %q dir exceeds %d characters", listField, r.Prefix, maxAgentRouteDirLen)
	}
	if r.PermissionMode != "" && r.PermissionMode != agentPermissionDefault && r.PermissionMode != agentPermissionBypass {
		return fmt.Errorf("%s: %q invalid permission_mode %q", listField, r.Prefix, r.PermissionMode)
	}
	if r.Retry.MaxAttempts < 0 || r.Retry.MaxAttempts > maxAgentRouteRetryAttempts {
		return fmt.Errorf("%s: %q retry_max_attempts must be 0..%d", listField, r.Prefix, maxAgentRouteRetryAttempts)
	}
	if r.Retry.BaseMs != 0 && (r.Retry.BaseMs < minAgentRouteRetryMs || r.Retry.BaseMs > maxAgentRouteRetryBaseMs) {
		return fmt.Errorf("%s: %q retry_base_ms must be %d..%d", listField, r.Prefix, minAgentRouteRetryMs, maxAgentRouteRetryBaseMs)
	}
	if r.Retry.MaxMs != 0 && (r.Retry.MaxMs < minAgentRouteRetryMs || r.Retry.MaxMs > maxAgentRouteRetryMaxMs) {
		return fmt.Errorf("%s: %q retry_max_ms must be %d..%d", listField, r.Prefix, minAgentRouteRetryMs, maxAgentRouteRetryMaxMs)
	}
	if r.Retry.BaseMs > 0 && r.Retry.MaxMs > 0 && r.Retry.MaxMs < r.Retry.BaseMs {
		return fmt.Errorf("%s: %q retry_max_ms must be >= retry_base_ms", listField, r.Prefix)
	}
	if r.Retry.CooldownSeconds == -1 {
		if len(r.Fallbacks) > 0 {
			r.Retry.CooldownSeconds = defaultAgentRouteCooldownSeconds
		} else {
			r.Retry.CooldownSeconds = 0
		}
	} else if r.Retry.CooldownSeconds < 0 || r.Retry.CooldownSeconds > maxAgentRouteCooldownSeconds {
		return fmt.Errorf("%s: %q cooldown_seconds must be 0..%d", listField, r.Prefix, maxAgentRouteCooldownSeconds)
	}
	return nil
}

func (c Config) parseAgentPrefixRoutes() ([]agentPrefixRoute, error) {
	if len(c.AgentPrefixRoutes) > maxAgentPrefixRoutes {
		return nil, fmt.Errorf("agent_prefix_routes allows at most %d items", maxAgentPrefixRoutes)
	}
	suffix := c.agentReplySuffix()
	out := make([]agentPrefixRoute, 0, len(c.AgentPrefixRoutes))
	for _, it := range c.AgentPrefixRoutes {
		r, err := parseRouteConfigItem(it, "agent_prefix_routes", agentRouteSourcePrefixRoute, suffix, false)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, nil
}

func (c Config) parseAgentModelAliases() ([]agentPrefixRoute, error) {
	if len(c.AgentModelAliases) > maxAgentModelAliases {
		return nil, fmt.Errorf("agent_model_aliases allows at most %d items", maxAgentModelAliases)
	}
	suffix := c.agentReplySuffix()
	out := make([]agentPrefixRoute, 0, len(c.AgentModelAliases))
	for _, it := range c.AgentModelAliases {
		r, err := parseRouteConfigItem(it, "agent_model_aliases", agentRouteSourceModelAlias, suffix, true)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, nil
}

func (c Config) agentPrefixRoutes() []agentPrefixRoute {
	routes, err := c.parseAgentPrefixRoutes()
	if err != nil {
		return nil
	}
	return routes
}

func (c Config) agentModelAliases() []agentPrefixRoute {
	aliases, err := c.parseAgentModelAliases()
	if err != nil {
		return nil
	}
	return aliases
}

func (c Config) effectiveAgentRoutes() []agentPrefixRoute {
	routes := c.agentPrefixRoutes()
	aliases := c.agentModelAliases()
	out := make([]agentPrefixRoute, 0, len(routes)+len(aliases))
	out = append(out, routes...)
	out = append(out, aliases...)
	sort.Slice(out, func(i, j int) bool {
		ri, rj := utf8.RuneCountInString(out[i].Prefix), utf8.RuneCountInString(out[j].Prefix)
		if ri != rj {
			return ri > rj
		}
		return out[i].Prefix < out[j].Prefix
	})
	return out
}

func (c Config) validateAgentRoutesAndAliases() error {
	routes, err := c.parseAgentPrefixRoutes()
	if err != nil {
		return err
	}
	aliases, err := c.parseAgentModelAliases()
	if err != nil {
		return err
	}
	defaults := c.agentDefaultPrefixes()
	all := make([]agentPrefixRoute, 0, len(routes)+len(aliases))
	all = append(all, routes...)
	all = append(all, aliases...)

	for i, r := range all {
		for _, def := range defaults {
			// A prefix route may intentionally override an equal default prefix, or must not overlap another prefix.
			if strings.EqualFold(r.Prefix, def) {
				if r.Source == agentRouteSourceModelAlias {
					return fmt.Errorf("agent_model_aliases prefix %q conflicts with default prefix %q", r.Prefix, def)
				}
				continue
			}
			if prefixesOverlap(r.Prefix, def) {
				return fmt.Errorf("%s prefix %q overlaps with default prefix %q", r.Source, r.Prefix, def)
			}
		}
		for j := 0; j < i; j++ {
			if prefixesOverlap(r.Prefix, all[j].Prefix) {
				return fmt.Errorf("route prefix %q conflicts with %q", r.Prefix, all[j].Prefix)
			}
		}
	}
	return nil
}

// matchAgentPrefixDetail matches configured route prefixes, model aliases, and default prefixes,
// picking the longest matching prefix (in runes).
func matchAgentPrefixDetail(text string, cfg Config, allowRoutes bool) (task, matchedPrefix string, route *agentPrefixRoute, ok bool) {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return "", "", nil, false
	}
	type candidate struct {
		prefix string
		route  *agentPrefixRoute
	}
	var cands []candidate
	if allowRoutes {
		routes := cfg.effectiveAgentRoutes()
		for i := range routes {
			r := routes[i]
			cands = append(cands, candidate{prefix: r.Prefix, route: &r})
		}
	}
	for _, p := range cfg.agentDefaultPrefixes() {
		cands = append(cands, candidate{prefix: p})
	}
	sort.SliceStable(cands, func(i, j int) bool {
		ri, rj := utf8.RuneCountInString(cands[i].prefix), utf8.RuneCountInString(cands[j].prefix)
		if ri != rj {
			return ri > rj
		}
		// Prefer explicit route over default prefix when identical.
		if (cands[i].route != nil) != (cands[j].route != nil) {
			return cands[i].route != nil
		}
		return cands[i].prefix < cands[j].prefix
	})
	for _, cand := range cands {
		if t, matched := matchRawAgentPrefix(trimmed, cand.prefix); matched {
			return t, cand.prefix, cand.route, true
		}
	}
	return "", "", nil, false
}
