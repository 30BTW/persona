package wa

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Structured trusted sender rules (agent_trusted_rules), matching the existing Feishu extension's
// /agent behavior with WhatsApp PN <-> LID bidirectional identity matching.

const (
	agentTrustedScopeChat  = "chat"
	agentTrustedScopeDM    = "dm"
	agentTrustedScopeGroup = "group"
	agentTrustedScopeAll   = "all"

	maxAgentTrustedRules           = 64
	maxAgentTrustedIDLen           = 200
	maxAgentTrustedPrefixesLen     = 500
	maxAgentTrustedPrefixesPerRule = 20
)

var agentTrustedIDPattern = regexp.MustCompile(`^[+A-Za-z0-9_.:@-]+$`)

// AgentTrustedPrefixes holds optional trigger prefixes on an AgentTrustedRule (scalar delimited
// string in the manifest form, or JSON string array for direct callers).
type AgentTrustedPrefixes struct {
	raw        string
	fromArray  bool
	arrayItems []string
}

func (p *AgentTrustedPrefixes) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		*p = AgentTrustedPrefixes{}
		return nil
	}
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(trimmed, &s); err != nil {
			return err
		}
		*p = AgentTrustedPrefixes{raw: s}
		return nil
	}
	if trimmed[0] == '[' {
		var items []string
		if err := json.Unmarshal(trimmed, &items); err != nil {
			return fmt.Errorf("prefixes must be a string or string list")
		}
		*p = AgentTrustedPrefixes{fromArray: true, arrayItems: items, raw: strings.Join(items, ", ")}
		return nil
	}
	return fmt.Errorf("prefixes must be a string or string list")
}

func (p AgentTrustedPrefixes) MarshalJSON() ([]byte, error) {
	if p.fromArray {
		return json.Marshal(strings.Join(p.arrayItems, ", "))
	}
	return json.Marshal(p.raw)
}

func (p AgentTrustedPrefixes) parse() ([]string, error) {
	if p.fromArray {
		if len(p.arrayItems) == 0 {
			return []string{defaultAgentPrefix}, nil
		}
		if len(p.arrayItems) > maxAgentTrustedPrefixesPerRule {
			return nil, fmt.Errorf("allows at most %d prefixes", maxAgentTrustedPrefixesPerRule)
		}
		out := make([]string, 0, len(p.arrayItems))
		for _, item := range p.arrayItems {
			tok := strings.TrimSpace(item)
			if tok == "" {
				return nil, fmt.Errorf("contains an empty prefix")
			}
			out = append(out, tok)
		}
		return out, nil
	}
	if utf8.RuneCountInString(p.raw) > maxAgentTrustedPrefixesLen {
		return nil, fmt.Errorf("must be at most %d characters", maxAgentTrustedPrefixesLen)
	}
	trimmed := strings.TrimSpace(p.raw)
	if trimmed == "" {
		return []string{defaultAgentPrefix}, nil
	}
	parts := strings.FieldsFunc(trimmed, func(r rune) bool {
		return unicode.IsSpace(r) || r == ',' || r == '，' || r == ';' || r == '；'
	})
	if len(parts) == 0 {
		return nil, fmt.Errorf("contains no valid prefix")
	}
	if len(parts) > maxAgentTrustedPrefixesPerRule {
		return nil, fmt.Errorf("allows at most %d prefixes", maxAgentTrustedPrefixesPerRule)
	}
	return parts, nil
}

// AgentTrustedRule is one structured entry in Config.AgentTrustedRules.
type AgentTrustedRule struct {
	SenderID       string               `json:"sender_id"`
	Scope          string               `json:"scope"`
	ChatID         string               `json:"chat_id,omitempty"`
	Prefixes       AgentTrustedPrefixes `json:"prefixes,omitempty"`
	AllowMention   bool                 `json:"allow_mention,omitempty"`
	RequireMention bool                 `json:"require_mention,omitempty"`
}

func (r *AgentTrustedRule) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return fmt.Errorf("agent_trusted_rules entry must be an object")
	}
	if err := checkStrictJSONObject(trimmed, maxConfigJSONBytes, true, nil); err != nil {
		return fmt.Errorf("agent_trusted_rules entry: %w", err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &fields); err != nil {
		return err
	}
	var out AgentTrustedRule
	seenChatID := false
	for k, v := range fields {
		switch k {
		case "sender_id":
			if bytes.Equal(bytes.TrimSpace(v), []byte("null")) {
				continue
			}
			if err := json.Unmarshal(v, &out.SenderID); err != nil {
				return fmt.Errorf("agent_trusted_rules.sender_id must be a string")
			}
		case "scope":
			if bytes.Equal(bytes.TrimSpace(v), []byte("null")) {
				continue
			}
			if err := json.Unmarshal(v, &out.Scope); err != nil {
				return fmt.Errorf("agent_trusted_rules.scope must be a string")
			}
		case "chat_id", "feed_id":
			if seenChatID {
				return fmt.Errorf("agent_trusted_rules sets chat_id/feed_id more than once")
			}
			seenChatID = true
			if bytes.Equal(bytes.TrimSpace(v), []byte("null")) {
				continue
			}
			if err := json.Unmarshal(v, &out.ChatID); err != nil {
				return fmt.Errorf("agent_trusted_rules.%s must be a string", k)
			}
		case "prefixes":
			if err := json.Unmarshal(v, &out.Prefixes); err != nil {
				return fmt.Errorf("agent_trusted_rules.prefixes: %w", err)
			}
		case "allow_mention":
			if bytes.Equal(bytes.TrimSpace(v), []byte("null")) {
				continue
			}
			if err := json.Unmarshal(v, &out.AllowMention); err != nil {
				return fmt.Errorf("agent_trusted_rules.allow_mention must be a boolean")
			}
		case "require_mention":
			if bytes.Equal(bytes.TrimSpace(v), []byte("null")) {
				continue
			}
			if err := json.Unmarshal(v, &out.RequireMention); err != nil {
				return fmt.Errorf("agent_trusted_rules.require_mention must be a boolean")
			}
		default:
			return fmt.Errorf("agent_trusted_rules contains unknown field %q", k)
		}
	}
	*r = out
	return nil
}

// normalizeWhatsAppTrustedID normalizes a configured sender_id or chat_id into a canonical WhatsApp JID.
// Accepts full JIDs (<digits>@s.whatsapp.net, <id>@lid, <id>@g.us) or E.164 phone numbers (+12025550101 / 12025550101).
func normalizeWhatsAppTrustedID(raw string, allowGroup bool) (string, error) {
	s := strings.TrimSpace(raw)
	if len(s) == 0 || len(s) > maxAgentTrustedIDLen || !agentTrustedIDPattern.MatchString(s) {
		return "", fmt.Errorf("must be a valid WhatsApp JID or E.164 phone number without spaces or wildcards")
	}
	if strings.Contains(s, "@") {
		norm := NormalizeJID(s)
		if !IsSupportedChatJID(norm) {
			return "", fmt.Errorf("invalid WhatsApp JID %q", s)
		}
		if !allowGroup && IsGroupJID(norm) {
			return "", fmt.Errorf("sender_id %q cannot be a group JID", s)
		}
		return norm, nil
	}
	jid, err := PhoneToJID(s)
	if err != nil {
		return "", fmt.Errorf("invalid WhatsApp phone number %q: %w", s, err)
	}
	return jid, nil
}

func (c Config) validateAgentTrustedRules() error {
	if len(c.AgentTrustedRules) > maxAgentTrustedRules {
		return fmt.Errorf("agent_trusted_rules allows at most %d rules", maxAgentTrustedRules)
	}
	suffix := c.agentReplySuffix()
	seen := make(map[string]bool, len(c.AgentTrustedRules))
	for i, rule := range c.AgentTrustedRules {
		senderNorm, err := normalizeWhatsAppTrustedID(rule.SenderID, false)
		if err != nil {
			return fmt.Errorf("agent_trusted_rules[%d].sender_id: %w", i, err)
		}
		var chatNorm string
		switch rule.Scope {
		case agentTrustedScopeChat:
			chatNorm, err = normalizeWhatsAppTrustedID(rule.ChatID, true)
			if err != nil {
				return fmt.Errorf("agent_trusted_rules[%d].chat_id: %w", i, err)
			}
		case agentTrustedScopeDM, agentTrustedScopeGroup, agentTrustedScopeAll:
			if strings.TrimSpace(rule.ChatID) != "" {
				return fmt.Errorf("agent_trusted_rules[%d].chat_id must be empty when scope is %q", i, rule.Scope)
			}
		default:
			return fmt.Errorf("agent_trusted_rules[%d].scope must be one of chat, dm, group, or all", i)
		}
		prefixes, err := rule.Prefixes.parse()
		if err != nil {
			return fmt.Errorf("agent_trusted_rules[%d].prefixes: %w", i, err)
		}
		seenP := make(map[string]bool, len(prefixes))
		normP := make([]string, 0, len(prefixes))
		for _, p := range prefixes {
			if err := validateSingleAgentPrefix(p, fmt.Sprintf("agent_trusted_rules[%d].prefixes (%q)", i, p), suffix, false); err != nil {
				return err
			}
			folded := foldJSONKey(p)
			if seenP[folded] {
				return fmt.Errorf("agent_trusted_rules[%d].prefixes duplicates prefix %q", i, p)
			}
			seenP[folded] = true
			normP = append(normP, folded)
		}
		if rule.AllowMention && rule.RequireMention {
			return fmt.Errorf("agent_trusted_rules[%d] cannot enable both allow_mention and require_mention", i)
		}
		slices.Sort(normP)
		sig := fmt.Sprintf("%s|%s|%s|%s|%t|%t", senderNorm, rule.Scope, chatNorm, strings.Join(normP, "\x00"), rule.AllowMention, rule.RequireMention)
		if seen[sig] {
			return fmt.Errorf("agent_trusted_rules[%d] duplicates an earlier rule", i)
		}
		seen[sig] = true
	}
	return nil
}

type effectiveTrustedRule struct {
	SenderNorm     string
	Scope          string
	ChatNorm       string
	Prefixes       []string
	AllowMention   bool
	RequireMention bool
}

func (a *agentRunner) matchesTrustedSender(ruleSenderNorm string, m Message) bool {
	if ruleSenderNorm == "" {
		return false
	}
	candidates := []string{m.SenderJID, m.SenderAltJID}
	if !IsGroupJID(m.ChatJID) && m.SenderJID == "" {
		candidates = append(candidates, m.ChatJID)
	}
	for _, cand := range candidates {
		if cand == "" {
			continue
		}
		if a.sameChatID(ruleSenderNorm, cand) {
			return true
		}
	}
	return false
}

func (a *agentRunner) matchesTrustedChat(r effectiveTrustedRule, chatJID, chatKind string) bool {
	if chatJID == "" {
		return false
	}
	switch r.Scope {
	case agentTrustedScopeChat:
		return r.ChatNorm != "" && a.sameChatID(r.ChatNorm, chatJID)
	case agentTrustedScopeDM:
		return chatKind == "dm"
	case agentTrustedScopeGroup:
		return chatKind == "group"
	case agentTrustedScopeAll:
		return chatKind == "dm" || chatKind == "group"
	default:
		return false
	}
}

func trustedScopeRank(scope string) int {
	switch scope {
	case agentTrustedScopeChat:
		return 1
	case agentTrustedScopeDM, agentTrustedScopeGroup:
		return 2
	case agentTrustedScopeAll:
		return 3
	default:
		return 4
	}
}

func (a *agentRunner) matchTrustedAgent(m Message, cfg Config, chatJID, chatKind string) (task, matchedPrefix string, route *agentPrefixRoute, ok bool) {
	if m.Mine || m.Edited || m.ViewOnce || m.Type == "SYSTEM" || chatJID == "" {
		return "", "", nil, false
	}
	if len(cfg.AgentTrustedRules) == 0 {
		return "", "", nil, false
	}
	var matchedRules []effectiveTrustedRule
	for _, raw := range cfg.AgentTrustedRules {
		if raw.AllowMention && raw.RequireMention {
			continue
		}
		senderNorm, err := normalizeWhatsAppTrustedID(raw.SenderID, false)
		if err != nil || !a.matchesTrustedSender(senderNorm, m) {
			continue
		}
		chatNorm := ""
		if raw.Scope == agentTrustedScopeChat {
			chatNorm, err = normalizeWhatsAppTrustedID(raw.ChatID, true)
			if err != nil {
				continue
			}
		} else if strings.TrimSpace(raw.ChatID) != "" {
			continue
		}
		prefixes, err := raw.Prefixes.parse()
		if err != nil {
			continue
		}
		eff := effectiveTrustedRule{
			SenderNorm:     senderNorm,
			Scope:          raw.Scope,
			ChatNorm:       chatNorm,
			Prefixes:       prefixes,
			AllowMention:   raw.AllowMention,
			RequireMention: raw.RequireMention,
		}
		if a.matchesTrustedChat(eff, chatJID, chatKind) {
			matchedRules = append(matchedRules, eff)
		}
	}
	if len(matchedRules) == 0 {
		return "", "", nil, false
	}

	suffix := cfg.agentReplySuffix()
	text := agentCandidateText(m)
	if agentReplyText(m.Text, suffix) || agentReplyText(text, suffix) {
		return "", "", nil, false
	}
	mentioned := m.MentionsSelf
	if mentioned {
		text = stripStructuredSelfMentions(text, m.SelfMentionTokens)
	}
	if agentReplyText(text, suffix) {
		return "", "", nil, false
	}

	if cfg.agentPrefixOn() {
		trimmed := strings.TrimSpace(stripLeadingMentions(text))
		routes := cfg.effectiveAgentRoutes()
		var (
			found      bool
			bestTask   string
			bestPrefix string
			bestRoute  *agentPrefixRoute
			bestScope  string
			bestRunes  int
		)
		consider := func(t, p string, rt *agentPrefixRoute, scope string) {
			rn := utf8.RuneCountInString(p)
			if !found || rn > bestRunes || (rn == bestRunes && trustedScopeRank(scope) < trustedScopeRank(bestScope)) {
				found, bestTask, bestPrefix, bestRoute, bestScope, bestRunes = true, t, p, rt, scope, rn
			}
		}
		for _, r := range matchedRules {
			if r.RequireMention && !mentioned {
				continue
			}
			for _, p := range r.Prefixes {
				t, matched := matchRawAgentPrefix(trimmed, p)
				if !matched {
					continue
				}
				var matchedRoute *agentPrefixRoute
				for i := range routes {
					if strings.EqualFold(routes[i].Prefix, p) {
						cp := routes[i]
						matchedRoute = &cp
						break
					}
				}
				consider(t, p, matchedRoute, r.Scope)
			}
		}
		if found {
			return bestTask, bestPrefix, bestRoute, true
		}
	}

	if mentioned && cfg.agentSelfMentionOn() {
		for _, r := range matchedRules {
			if r.AllowMention {
				return strings.TrimSpace(text), "", nil, true
			}
		}
	}
	return "", "", nil, false
}
