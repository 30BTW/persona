package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

const (
	maxChatMemberPages     = 5
	chatMemberPageSize     = 100
	maxChatMembersCap      = 500
	maxHandoffMentions     = 2
	maxBatchEmailCount     = 50
	maxDomainOwnersBytes   = 2 << 20
	maxHandoffServiceRunes = 80
	maxHandoffReasonRunes  = 120
	maxHandoffTargetRunes  = 80
	domainOwnersFilename   = "domain-owners.local.json"
)

var (
	handoffAtElementRe   = regexp.MustCompile(`(?is)<at\b[^>]*>.*?</at>`)
	handoffHTMLTagRe     = regexp.MustCompile(`(?s)<[^>]*>`)
	handoffHTTPStatusRe  = regexp.MustCompile(`(?i)(?:http[\s/_-]*|status(?:_code|code)?[\s:=]+)?\b(400|401|403|404|408|429|500|502|503|504)\b`)
	handoffLarkErrCodeRe = regexp.MustCompile(`(?i)(?:"code"\s*:\s*|\bcode[\s:=]+)(\d{4,9})\b`)
)

// classifyHandoffError maps an error to a bounded, privacy-safe category label
// (HTTP status / Lark error code / exit code / error class) without echoing raw CLI stderr,
// chat IDs, emails, or URLs into logs.
func classifyHandoffError(err error) string {
	if err == nil {
		return "none"
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "timeout"
	}
	if errors.Is(err, context.Canceled) {
		return "canceled"
	}
	if errors.Is(err, errLarkRateLimited) {
		return "rate_limited"
	}
	msg := err.Error()
	low := strings.ToLower(msg)
	var parts []string
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		parts = append(parts, fmt.Sprintf("cli_exit_%d", exitErr.ExitCode()))
	}
	if m := handoffHTTPStatusRe.FindStringSubmatch(msg); len(m) == 2 {
		parts = append(parts, "http_"+m[1])
	}
	if m := handoffLarkErrCodeRe.FindStringSubmatch(msg); len(m) == 2 {
		parts = append(parts, "lark_code_"+m[1])
	}
	if len(parts) > 0 {
		return strings.Join(parts, ":")
	}
	switch {
	case strings.Contains(low, "timeout") || strings.Contains(low, "deadline exceeded"):
		return "timeout"
	case strings.Contains(low, "invalid json"):
		return "invalid_json"
	case strings.Contains(low, "empty chat_id"):
		return "empty_chat_id"
	case strings.Contains(low, "forbidden") || strings.Contains(low, "permission"):
		return "forbidden"
	default:
		return "api_error"
	}
}

// sanitizeHandoffField strips Feishu <at ...>...</at> tags and all angle-bracket
// markup (defending against <at user_id="all"> injection), normalizes whitespace,
// and truncates to maxRunes.
func sanitizeHandoffField(s string, maxRunes int) string {
	cleaned := handoffAtElementRe.ReplaceAllString(s, " ")
	// Loop to defeat nested/smuggled tags like <<at user_id="all">>foo</at>>.
	for i := 0; i < 4; i++ {
		next := handoffHTMLTagRe.ReplaceAllString(cleaned, " ")
		if next == cleaned {
			break
		}
		cleaned = next
	}
	cleaned = strings.NewReplacer("<", " ", ">", " ").Replace(cleaned)
	cleaned = strings.Join(strings.Fields(cleaned), " ")
	if maxRunes > 0 {
		cleaned = strings.TrimSpace(truncRunesRaw(cleaned, maxRunes))
	}
	return cleaned
}

type domainOwnersDoc struct {
	Version int                `json:"version"`
	Domains []domainOwnerGroup `json:"domains"`
}

type domainOwnerGroup struct {
	ID       string             `json:"id"`
	Name     string             `json:"name"`
	Services []string           `json:"services"`
	Keywords []string           `json:"keywords"`
	Owners   []domainOwnerEntry `json:"owners"`
}

type domainOwnerEntry struct {
	Name  string `json:"name"`
	Email string `json:"email"`
	Role  string `json:"role,omitempty"`
}

type chatMember struct {
	OpenID  string `json:"member_id"`
	Name    string `json:"name"`
	IsAgent bool   `json:"is_agent"`
}

type handoffCandidate struct {
	Name        string
	Email       string
	Allowlisted bool
}

type handoffMentionResult struct {
	Active         bool
	Matched        []chatMember
	SuggestedNames []string
	TargetLabel    string
	CandidateEmail []string
}

func readDomainOwnersFile(path string) (domainOwnersDoc, bool) {
	p := strings.TrimSpace(path)
	if p == "" {
		return domainOwnersDoc{}, false
	}
	info, err := os.Lstat(p)
	if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > maxDomainOwnersBytes {
		return domainOwnersDoc{}, false
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		return domainOwnersDoc{}, false
	}
	var doc domainOwnersDoc
	if err := json.Unmarshal(raw, &doc); err != nil || len(doc.Domains) == 0 {
		return domainOwnersDoc{}, false
	}
	return doc, true
}

func loadDomainOwners(dataDir string) domainOwnersDoc {
	candidates := make([]string, 0, 3)
	if env := strings.TrimSpace(os.Getenv("FEISHU_ONCALL_DOMAIN_OWNERS_PATH")); env != "" {
		candidates = append(candidates, expandHomePath(env))
	}
	dir := strings.TrimSpace(dataDir)
	if dir != "" {
		dir = expandHomePath(dir)
	} else {
		dir = defaultDataDir()
	}
	candidates = append(candidates, filepath.Join(dir, domainOwnersFilename))
	if exe, err := os.Executable(); err == nil {
		candidates = append(candidates, filepath.Join(filepath.Dir(exe), domainOwnersFilename))
	}

	for _, p := range candidates {
		if doc, ok := readDomainOwnersFile(p); ok {
			return doc
		}
	}
	return domainOwnersDoc{Version: 1}
}

func hasHandoffIntent(meta parsedOncallMeta) bool {
	if sanitizeHandoffField(meta.HandoffService, maxHandoffServiceRunes) != "" {
		return true
	}
	for _, t := range meta.HandoffTargets {
		if sanitizeHandoffField(t, maxHandoffTargetRunes) != "" {
			return true
		}
	}
	return false
}

func collectHandoffCandidates(meta parsedOncallMeta, owners domainOwnersDoc) []handoffCandidate {
	byEmail := map[string]domainOwnerEntry{}
	byName := map[string]domainOwnerEntry{}
	for _, g := range owners.Domains {
		for _, o := range g.Owners {
			email := strings.TrimSpace(o.Email)
			name := strings.TrimSpace(o.Name)
			if email != "" {
				if _, exists := byEmail[strings.ToLower(email)]; !exists {
					byEmail[strings.ToLower(email)] = domainOwnerEntry{Name: name, Email: email, Role: o.Role}
				}
			}
			if name != "" {
				if prev, exists := byName[name]; !exists || (prev.Email == "" && email != "") {
					byName[name] = domainOwnerEntry{Name: name, Email: email, Role: o.Role}
				}
			}
		}
	}

	seen := map[string]bool{}
	out := make([]handoffCandidate, 0, 4)
	addCand := func(name, email string, allowlisted bool) {
		n := sanitizeHandoffField(name, maxHandoffTargetRunes)
		e := sanitizeHandoffField(email, maxHandoffTargetRunes)
		if n == "" && e == "" {
			return
		}
		key := strings.ToLower(e)
		if key == "" {
			key = "name:" + n
		}
		if seen[key] {
			return
		}
		seen[key] = true
		out = append(out, handoffCandidate{Name: n, Email: e, Allowlisted: allowlisted})
	}

	hasExplicitTargets := false
	for _, raw := range meta.HandoffTargets {
		t := sanitizeHandoffField(raw, maxHandoffTargetRunes)
		if t == "" {
			continue
		}
		hasExplicitTargets = true
		if strings.Contains(t, "@") {
			if known, ok := byEmail[strings.ToLower(t)]; ok {
				addCand(known.Name, known.Email, true)
			} else {
				// Never allow unregistered emails to bypass domain-owners.local.json.
				addCand("", t, false)
			}
		} else {
			if known, ok := byName[t]; ok {
				addCand(known.Name, known.Email, true)
			} else {
				// Never allow unregistered names to bypass domain-owners.local.json.
				addCand(t, "", false)
			}
		}
	}
	if hasExplicitTargets {
		return out
	}

	targetService := strings.ToLower(sanitizeHandoffField(meta.HandoffService, maxHandoffServiceRunes))
	if targetService == "" {
		return nil
	}
	for _, g := range owners.Domains {
		matchedService := false
		for _, p := range g.Services {
			if strings.ToLower(strings.TrimSpace(p)) == targetService {
				matchedService = true
				break
			}
		}
		if !matchedService {
			continue
		}
		for _, o := range g.Owners {
			addCand(o.Name, o.Email, true)
		}
	}
	return out
}

// resolveHandoffMentions matches downstream handoff candidates against current chat members.
// Priority:
//  1. Email -> open_id (via contact batch_get_id), verified present in chatMembers.
//  2. Cross-department fallback: exact unique Chinese name match in chatMembers (ambiguous >1 skipped).
//     Disabled when membersTruncated is true (large group truncated beyond 5 pages / 500 members),
//     because homonym uniqueness cannot be guaranteed across unfetched pages.
//
// Excludes agents (is_agent=true) and excludeOpenIDs (e.g. bot itself & trigger sender).
// At most maxHandoffMentions (2) members are placed into Matched; remaining/unmatched/ambiguous go to SuggestedNames.
func resolveHandoffMentions(
	meta parsedOncallMeta,
	owners domainOwnersDoc,
	chatMembers []chatMember,
	membersTruncated bool,
	emailToOpenID map[string]string,
	excludeOpenIDs map[string]bool,
) handoffMentionResult {
	if !hasHandoffIntent(meta) {
		return handoffMentionResult{}
	}
	res := handoffMentionResult{
		Active:      true,
		TargetLabel: nonEmpty(sanitizeHandoffField(meta.HandoffService, maxHandoffServiceRunes), "相关下游模块"),
	}
	cands := collectHandoffCandidates(meta, owners)
	if membersTruncated {
		res.SuggestedNames = candidateDisplayNames(cands)
		return res
	}
	if len(cands) == 0 {
		return res
	}
	for _, c := range cands {
		if c.Allowlisted && c.Email != "" {
			res.CandidateEmail = append(res.CandidateEmail, c.Email)
		}
	}

	nonAgentByOpenID := map[string]chatMember{}
	nonAgentByName := map[string][]chatMember{}
	for _, m := range chatMembers {
		oid := strings.TrimSpace(m.OpenID)
		if !validFeishuOpenIDRe.MatchString(oid) || m.IsAgent {
			continue
		}
		clean := chatMember{
			OpenID:  oid,
			Name:    strings.TrimSpace(m.Name),
			IsAgent: false,
		}
		nonAgentByOpenID[oid] = clean
		if clean.Name != "" {
			nonAgentByName[clean.Name] = append(nonAgentByName[clean.Name], clean)
		}
	}

	matchedSeen := map[string]bool{}
	suggestedSeen := map[string]bool{}
	addSuggested := func(label string) {
		l := strings.TrimSpace(label)
		if l == "" || suggestedSeen[l] {
			return
		}
		suggestedSeen[l] = true
		res.SuggestedNames = append(res.SuggestedNames, l)
	}
	addMatched := func(m chatMember, fallbackLabel string) {
		if excludeOpenIDs != nil && excludeOpenIDs[m.OpenID] {
			return
		}
		if matchedSeen[m.OpenID] {
			return
		}
		if len(res.Matched) >= maxHandoffMentions {
			addSuggested(nonEmpty(m.Name, fallbackLabel))
			return
		}
		matchedSeen[m.OpenID] = true
		res.Matched = append(res.Matched, m)
	}

	lowerEmailToOID := map[string]string{}
	for k, v := range emailToOpenID {
		ek := strings.ToLower(strings.TrimSpace(k))
		ov := strings.TrimSpace(v)
		if ek != "" && ov != "" {
			lowerEmailToOID[ek] = ov
		}
	}

	for _, cand := range cands {
		display := nonEmpty(cand.Name, cand.Email)

		// Strict allowlist: candidates not registered in domain-owners.local.json
		// may only appear as plain-text suggestions and must never trigger a real @.
		if !cand.Allowlisted {
			addSuggested(display)
			continue
		}

		// Path 1: Email -> open_id exact match.
		if cand.Email != "" {
			if oid, ok := lowerEmailToOID[strings.ToLower(cand.Email)]; ok {
				if excludeOpenIDs != nil && excludeOpenIDs[oid] {
					continue
				}
				if m, inChat := nonAgentByOpenID[oid]; inChat {
					addMatched(m, display)
					continue
				}
				// Resolved to a real user who is not in the chat -> suggest only, do not fall back to name.
				addSuggested(display)
				continue
			}
		}

		// Path 2: Cross-department fallback — exact unique Chinese name match in chat.
		// Disabled when the chat member list was truncated so homonym collisions on unfetched pages cannot be mis-mentioned.
		if !membersTruncated && cand.Name != "" {
			matches := nonAgentByName[cand.Name]
			if len(matches) == 1 {
				if excludeOpenIDs != nil && excludeOpenIDs[matches[0].OpenID] {
					continue
				}
				addMatched(matches[0], display)
				continue
			}
			// Ambiguous (>1) or not found (0): never guess @, add to suggestions.
			addSuggested(display)
			continue
		}

		addSuggested(display)
	}
	return res
}

func buildHandoffMentionText(matched []chatMember, meta parsedOncallMeta) string {
	if len(matched) == 0 {
		return ""
	}
	atParts := make([]string, 0, len(matched))
	for _, m := range matched {
		oid := strings.TrimSpace(m.OpenID)
		if oid == "" || strings.ContainsAny(oid, "<>\"'\r\n\t ") {
			continue
		}
		label := nonEmpty(sanitizeHandoffField(m.Name, maxHandoffTargetRunes), "同事")
		atParts = append(atParts, fmt.Sprintf(`<at user_id="%s">%s</at>`, oid, label))
	}
	if len(atParts) == 0 {
		return ""
	}
	target := nonEmpty(sanitizeHandoffField(meta.HandoffService, maxHandoffServiceRunes), "相关下游模块")
	reason := sanitizeHandoffField(meta.HandoffReason, maxHandoffReasonRunes)
	reasonPart := ""
	if reason != "" {
		reasonPart = "（" + reason + "）"
	}
	return fmt.Sprintf("%s 您好，上述诊断卡片已定位到该问题涉及 %s%s，卡片内已附上关键 LogID 与排查链路，麻烦帮忙看下~",
		strings.Join(atParts, " "), target, reasonPart)
}

func buildHandoffSuggestionNote(targetLabel string, suggestedNames []string) string {
	if len(suggestedNames) == 0 {
		return ""
	}
	target := nonEmpty(sanitizeHandoffField(targetLabel, maxHandoffServiceRunes), "相关下游模块")
	safeNames := make([]string, 0, len(suggestedNames))
	for _, raw := range suggestedNames {
		if n := sanitizeHandoffField(raw, maxHandoffTargetRunes); n != "" {
			safeNames = append(safeNames, n)
		}
	}
	if len(safeNames) == 0 {
		return ""
	}
	return fmt.Sprintf("\n\n> **建议协同**：上述定位涉及 `%s`，当前群内暂未匹配到对应接口人，如需协同可自行邀请：%s（本助手不自动拉人）。",
		target, strings.Join(safeNames, "、"))
}

func (b *feishuBot) listChatMembers(ctx context.Context, chatID string) ([]chatMember, bool, error) {
	cid := strings.TrimSpace(chatID)
	if cid == "" {
		return nil, false, fmt.Errorf("empty chat_id")
	}
	members := make([]chatMember, 0)
	pageToken := ""
	truncated := false
	for page := 0; page < maxChatMemberPages; page++ {
		params := map[string]string{
			"member_id_type": "open_id",
			"page_size":      strconv.Itoa(chatMemberPageSize),
		}
		if pageToken != "" {
			params["page_token"] = pageToken
		}
		data, err := b.larkAPI(ctx, "GET", "/open-apis/im/v1/chats/"+cid+"/members", params, nil)
		if err != nil {
			return members, false, err
		}
		hasMore, known := data["has_more"].(bool)
		if !known {
			return nil, true, fmt.Errorf("incomplete membership response")
		}
		if rawItems, ok := data["items"].([]any); ok {
			for idx, raw := range rawItems {
				m, ok := raw.(map[string]any)
				if !ok {
					continue
				}
				oid := strField(m, "member_id")
				if oid == "" {
					continue
				}
				isAgent := false
				if v, ok := m["is_agent"].(bool); ok {
					isAgent = v
				}
				members = append(members, chatMember{
					OpenID:  oid,
					Name:    strField(m, "name"),
					IsAgent: isAgent,
				})
				if len(members) >= maxChatMembersCap {
					if hasMore {
						truncated = true
					} else {
						for _, rem := range rawItems[idx+1:] {
							if rm, ok := rem.(map[string]any); ok && strField(rm, "member_id") != "" {
								truncated = true
								break
							}
						}
					}
					return members, truncated, nil
				}
			}
		}
		nextToken := strField(data, "page_token")
		if !hasMore {
			break
		}
		if page == maxChatMemberPages-1 || nextToken == "" {
			truncated = true
			break
		}
		pageToken = nextToken
	}
	return members, truncated, nil
}

func (b *feishuBot) batchGetOpenIDsByEmail(ctx context.Context, emails []string) (map[string]string, error) {
	seen := map[string]bool{}
	clean := make([]string, 0, len(emails))
	for _, raw := range emails {
		e := strings.ToLower(strings.TrimSpace(raw))
		if e == "" || !strings.Contains(e, "@") || seen[e] {
			continue
		}
		seen[e] = true
		clean = append(clean, e)
		if len(clean) >= maxBatchEmailCount {
			break
		}
	}
	out := map[string]string{}
	if len(clean) == 0 {
		return out, nil
	}
	data, err := b.larkAPI(ctx, "POST", "/open-apis/contact/v3/users/batch_get_id", map[string]string{
		"user_id_type": "open_id",
	}, map[string]any{
		"emails": clean,
	})
	if err != nil {
		return out, err
	}
	if rawList, ok := data["user_list"].([]any); ok {
		for _, raw := range rawList {
			item, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			email := strings.ToLower(strField(item, "email"))
			uid := strField(item, "user_id")
			if email != "" && uid != "" {
				out[email] = uid
			}
		}
	}
	return out, nil
}

func (b *feishuBot) replyText(ctx context.Context, chatID, replyToMessageID string, replyInThread bool, text string) (string, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(map[string]string{"text": text}); err != nil {
		return "", err
	}
	rawContent := strings.TrimSpace(buf.String())
	if strings.TrimSpace(replyToMessageID) != "" {
		data, err := b.larkAPI(ctx, "POST", "/open-apis/im/v1/messages/"+replyToMessageID+"/reply", nil, map[string]any{
			"msg_type":        "text",
			"content":         rawContent,
			"reply_in_thread": replyInThread,
		})
		if err != nil {
			return "", err
		}
		return strField(data, "message_id"), nil
	}
	data, err := b.larkAPI(ctx, "POST", "/open-apis/im/v1/messages", map[string]string{
		"receive_id_type": "chat_id",
	}, map[string]any{
		"receive_id": chatID,
		"msg_type":   "text",
		"content":    rawContent,
	})
	if err != nil {
		return "", err
	}
	return strField(data, "message_id"), nil
}

func candidateDisplayNames(cands []handoffCandidate) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(cands))
	for _, c := range cands {
		lbl := nonEmpty(c.Name, c.Email)
		if lbl == "" || seen[lbl] {
			continue
		}
		seen[lbl] = true
		out = append(out, lbl)
	}
	return out
}

func (b *feishuBot) resolveHandoffForCase(ctx context.Context, caseSeq int, runID, chatID, triggerSenderID string, meta parsedOncallMeta) handoffMentionResult {
	if !hasHandoffIntent(meta) || strings.TrimSpace(chatID) == "" {
		return handoffMentionResult{}
	}
	targetLabel := nonEmpty(sanitizeHandoffField(meta.HandoffService, maxHandoffServiceRunes), "相关下游模块")
	owners := loadDomainOwners(b.cfg.effectiveDataDir())
	cands := collectHandoffCandidates(meta, owners)
	if len(cands) == 0 {
		return handoffMentionResult{
			Active:      true,
			TargetLabel: targetLabel,
		}
	}

	// Skip Feishu member/contact API calls when no candidate is in domain-owners.local.json.
	hasAllowlisted := false
	for _, c := range cands {
		if c.Allowlisted {
			hasAllowlisted = true
			break
		}
	}
	if !hasAllowlisted {
		return resolveHandoffMentions(meta, owners, nil, false, nil, nil)
	}

	// Fail closed to plain-text card suggestion when no trusted trigger_sender_id exists,
	// so we never accidentally @ the initiator when their identity could not be verified.
	trigOID := strings.TrimSpace(triggerSenderID)
	if trigOID == "" {
		return handoffMentionResult{
			Active:         true,
			SuggestedNames: candidateDisplayNames(cands),
			TargetLabel:    targetLabel,
		}
	}

	members, truncated, err := b.listChatMembers(ctx, chatID)
	if err != nil {
		log.Printf("[feishu-oncall] handoff failed case=#%d run=%s stage=list_chat_members reason=%s", caseSeq, runID, classifyHandoffError(err))
		return handoffMentionResult{
			Active:         true,
			SuggestedNames: candidateDisplayNames(cands),
			TargetLabel:    targetLabel,
		}
	}

	emails := make([]string, 0, len(cands))
	for _, c := range cands {
		if c.Allowlisted && c.Email != "" {
			emails = append(emails, c.Email)
		}
	}
	emailToOpenID := map[string]string{}
	if len(emails) > 0 {
		if resolved, err := b.batchGetOpenIDsByEmail(ctx, emails); err != nil {
			log.Printf("[feishu-oncall] handoff failed case=#%d run=%s stage=batch_get_id reason=%s", caseSeq, runID, classifyHandoffError(err))
		} else {
			emailToOpenID = resolved
		}
	}

	exclude := map[string]bool{trigOID: true}
	b.mu.Lock()
	botOID := strings.TrimSpace(b.botOpenID)
	b.mu.Unlock()
	if botOID != "" {
		exclude[botOID] = true
	}
	return resolveHandoffMentions(meta, owners, members, truncated, emailToOpenID, exclude)
}
