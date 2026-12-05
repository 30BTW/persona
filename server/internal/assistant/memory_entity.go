package assistant

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/memrecall"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// memoryMainEntityMax caps the non-sensitive local memory attached automatically to a main-chat turn when the
// current user message mentions high-discriminability entities (projects, repos, people, machines, tools/services).
const (
	memoryMainEntityMax        = 1536
	memoryMainKBStyleMaxCount  = 2
	memoryMainKBStyleTimeLimit = 100 * time.Millisecond
)

// genericEntityStopwords filters high-frequency generic nouns and scene labels so only discriminative entity names
// (project/repo names, people, machines, concrete tools/services) trigger automatic main-chat local memory.
var genericEntityStopwords = map[string]bool{
	// Generic English terms & scene/facet labels
	"persona": true, "assistant": true, "agent": true, "agents": true,
	"task": true, "tasks": true, "todo": true, "todos": true,
	"test": true, "tests": true, "testing": true, "doc": true, "docs": true, "document": true,
	"system": true, "model": true, "models": true, "config": true, "configuration": true,
	"tool": true, "tools": true, "plan": true, "plans": true, "report": true, "reports": true,
	"note": true, "notes": true, "project": true, "projects": true, "memory": true,
	"code": true, "deploy": true, "release": true, "issue": true, "issues": true,
	"fix": true, "bug": true, "feature": true, "data": true, "file": true, "files": true,
	"script": true, "scripts": true, "service": true, "services": true, "server": true, "client": true,
	"user": true, "users": true, "work": true, "chat": true, "message": true, "messages": true,
	"status": true, "review": true, "launch": true, "push": true, "pull": true, "merge": true,
	"build": true, "check": true, "dispatch": true, "ask": true, "reply": true,
	"workflow": true, "judgement": true, "interaction": true, "world": true, "people": true,
	"profile": true, "general": true, "global": true, "default": true, "main": true, "core": true,
	"update": true, "change": true, "list": true, "read": true, "write": true, "run": true, "start": true, "stop": true,
	// Generic Chinese terms & scene labels
	"任务": true, "测试": true, "文档": true, "系统": true, "模型": true, "配置": true, "工具": true, // i18n-ignore: matched against memory subjects, not display copy
	"方案": true, "实验": true, "报告": true, "笔记": true, "项目": true, "助手": true, "对话": true, // i18n-ignore: matched against memory subjects, not display copy
	"记忆": true, "平台": true, "代码": true, "开发": true, "部署": true, "发布": true, "问题": true, // i18n-ignore: matched against memory subjects, not display copy
	"修复": true, "需求": true, "计划": true, "日志": true, "数据": true, "文件": true, "目录": true, // i18n-ignore: matched against memory subjects, not display copy
	"脚本": true, "接口": true, "服务": true, "版本": true, "用户": true, "工作": true, "沟通": true, // i18n-ignore: matched against memory subjects, not display copy
	"协作": true, "汇报": true, "提问": true, "派活": true, "评审": true, "验收": true, "开工": true, // i18n-ignore: matched against memory subjects, not display copy
	"回复": true, "排期": true, "门禁": true, "待办": true, "设置": true, "消息": true, "通知": true, // i18n-ignore: matched against memory subjects, not display copy
	"提醒": true, "摘要": true, "总结": true, "规则": true, "规矩": true, "原则": true, "策略": true, // i18n-ignore: matched against memory subjects, not display copy
	"状态": true, "进展": true, "结果": true, "决定": true, "决策": true, "背景": true, "信息": true, // i18n-ignore: matched against memory subjects, not display copy
	"内容": true, "方式": true, "流程": true, "时间": true, "今天": true, "明天": true, "昨天": true, // i18n-ignore: matched against memory subjects, not display copy
	"最近": true, "现在": true, "所有": true, "全部": true, "通用": true, "全局": true, "默认": true, // i18n-ignore: matched against memory subjects, not display copy
	"其他": true, "个人": true, "主要": true, "基础": true, "核心": true, "用户侧写": true, // i18n-ignore: matched against memory subjects, not display copy
}

func isASCIIString(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}

func isASCIIAlnum(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9')
}

func hasASCIILetter(s string) bool {
	for i := 0; i < len(s); i++ {
		if (s[i] >= 'a' && s[i] <= 'z') || (s[i] >= 'A' && s[i] <= 'Z') {
			return true
		}
	}
	return false
}

// highDiscriminabilitySubject normalizes a subject and reports whether it is specific enough to trigger
// automatic entity recall without matching generic prose or short ASCII substrings.
func highDiscriminabilitySubject(raw string) (norm string, ascii bool, ok bool) {
	norm = strings.ToLower(strings.Join(strings.Fields(raw), " "))
	if norm == "" || genericEntityStopwords[norm] {
		return "", false, false
	}
	if isASCIIString(norm) {
		if len(norm) < 3 || !hasASCIILetter(norm) {
			return "", true, false
		}
		return norm, true, true
	}
	if utf8.RuneCountInString(norm) < 2 || !stringContainsLetter(norm) {
		return "", false, false
	}
	return norm, false, true
}

// matchASCIIWholeWord reports whether termLower occurs in textLower with non-alphanumeric boundaries on both sides.
func matchASCIIWholeWord(textLower, termLower string) bool {
	if termLower == "" || len(termLower) > len(textLower) {
		return false
	}
	start := 0
	for {
		idx := strings.Index(textLower[start:], termLower)
		if idx < 0 {
			return false
		}
		pos := start + idx
		end := pos + len(termLower)
		leftOK := pos == 0 || !isASCIIAlnum(textLower[pos-1])
		rightOK := end == len(textLower) || !isASCIIAlnum(textLower[end])
		if leftOK && rightOK {
			return true
		}
		start = pos + 1
	}
}

// matchEntityInQuery checks whether a high-discriminability subject appears in queryLower.
// Pure ASCII subjects require whole-word boundaries (and >=3 chars); org/repo also allows matching its repo segment
// when that segment itself passes the high-discriminability check.
func matchEntityInQuery(queryLower, subject string) (int, bool) {
	norm, ascii, ok := highDiscriminabilitySubject(subject)
	if !ok {
		return 0, false
	}
	if ascii {
		if matchASCIIWholeWord(queryLower, norm) {
			return len(norm), true
		}
		if slash := strings.LastIndexByte(norm, '/'); slash >= 0 && slash+1 < len(norm) {
			if repo, repoASCII, repoOK := highDiscriminabilitySubject(norm[slash+1:]); repoOK && repoASCII && matchASCIIWholeWord(queryLower, repo) {
				return len(repo), true
			}
		}
		return 0, false
	}
	if strings.Contains(queryLower, norm) {
		return utf8.RuneCountInString(norm), true
	}
	return 0, false
}

// nonSensitiveExtensionEntries returns the entries from b that conversation session may use and that carry no
// sensitive category (strictly non-sensitive and known).
func (s *Service) nonSensitiveExtensionEntries(ctx context.Context, session string, b memoryExtensionBatch) []memoryExtensionEntry {
	if len(b.Entries) == 0 {
		return nil
	}
	f := s.assembleForConversation(ctx, session, assembleStanding)
	info := s.memoryExtensionUses(ctx, b.Tagged)
	var out []memoryExtensionEntry
	for _, e := range b.Entries {
		ae := proto.AssistantEntry{
			ID:          proto.AssistantEntryID(memoryExtensionIDPrefix + e.ID),
			Text:        e.Text,
			OriginSpace: e.OriginSpace,
			Category:    e.Categories,
			Tag:         e.Tags,
			Scope:       proto.AssistantEntryScope{Executor: "any", Personal: true},
			Status:      "active",
		}
		u := info(ae)
		if !u.Known || u.sensitive() {
			continue
		}
		rule := usage(u, entryScene(u, f), extensionGrant{})
		if rule != usageAllow && rule != usageRelevant {
			continue
		}
		out = append(out, e)
	}
	return out
}

func normalizeMemoryLine(text string) string {
	return strings.ToLower(strings.Join(strings.Fields(oneLine(prompts.ContextBody(text))), " "))
}

// standingTurnDedup returns a TurnDedup seeded with the standing entries for session,
// used when entity or leader project sections are invoked outside a Context() pass.
func (s *Service) standingTurnDedup(ctx context.Context, session string, b memoryExtensionBatch) *memrecall.TurnDedup {
	d := memrecall.NewTurnDedup()
	standing := b.standingOnly()
	if len(standing.Entries) == 0 {
		return d
	}
	a := s.assembleExtension(ctx, s.assembleForConversation(ctx, session, assembleStanding), standing)
	for _, e := range a.Entries {
		d.Add(string(e.ID), normalizeMemoryLine(e.Text))
	}
	return d
}

// mainEntityMemorySection deterministically attaches up to memoryMainEntityMax bytes of relevant non-sensitive
// extension memory entries (and compact KB contact/chat communication_style notes) when the current main-chat
// user turn mentions high-discriminability entities.
func (s *Service) mainEntityMemorySection(ctx context.Context, machine, session, query string) string {
	return s.mainEntityMemorySectionWith(ctx, machine, session, query, nil)
}

func (s *Service) mainEntityMemorySectionWith(ctx context.Context, machine, session, query string, dedup *memrecall.TurnDedup) string {
	if strings.TrimSpace(query) == "" || !s.isMain(ctx, session) || !s.ownersPersonal(ctx, machine, session) {
		return ""
	}
	queryLower := strings.ToLower(query)
	lang := answerLanguage(s.hello(ctx).Locale)
	d := prompts.StandingMemory{Language: lang}
	left := memoryMainEntityMax
	seenNorm := map[string]bool{}
	appendLine := func(raw string) bool {
		line := oneLine(prompts.ContextBody(raw))
		if line == "" {
			return false
		}
		norm := normalizeMemoryLine(line)
		if norm == "" || seenNorm[norm] {
			return false
		}
		if len(line) > left {
			return false
		}
		seenNorm[norm] = true
		left -= len(line)
		d.Entries = append(d.Entries, prompts.MemoryEntry{Text: line})
		return true
	}

	b := s.cachedExtensionMemoryBatch(ctx)
	if len(b.Entries) > 0 {
		checkDedup := dedup
		if checkDedup == nil {
			checkDedup = s.standingTurnDedup(ctx, session, b)
		}
		visible := s.nonSensitiveExtensionEntries(ctx, session, b)
		type matchedEntry struct {
			entry      memoryExtensionEntry
			hitCount   int
			longestHit int
			order      int
		}
		var matches []matchedEntry
		for idx, e := range visible {
			normText := normalizeMemoryLine(e.Text)
			if normText == "" || checkDedup.Has(memoryExtensionIDPrefix+e.ID, normText) {
				continue
			}
			hits, longest := 0, 0
			seenSubjects := map[string]bool{}
			for _, subj := range e.Tags {
				if n, ok := matchEntityInQuery(queryLower, subj); ok {
					key := strings.ToLower(strings.TrimSpace(subj))
					if !seenSubjects[key] {
						seenSubjects[key] = true
						hits++
					}
					if n > longest {
						longest = n
					}
				}
			}
			if hits == 0 {
				continue
			}
			matches = append(matches, matchedEntry{entry: e, hitCount: hits, longestHit: longest, order: idx})
		}
		slices.SortStableFunc(matches, func(x, y matchedEntry) int {
			if c := cmp.Compare(y.hitCount, x.hitCount); c != 0 {
				return c
			}
			if c := cmp.Compare(y.longestHit, x.longestHit); c != 0 {
				return c
			}
			if c := cmp.Compare(y.entry.Rank, x.entry.Rank); c != 0 {
				return c
			}
			return cmp.Compare(y.order, x.order)
		})
		for _, m := range matches {
			if left == 0 {
				break
			}
			if appendLine(m.entry.Text) {
				dedup.Add(memoryExtensionIDPrefix+m.entry.ID, normalizeMemoryLine(m.entry.Text))
			}
		}
	}

	if left > 0 {
		for _, line := range s.mainKBEntityStyleLines(ctx, machine, session, queryLower, lang) {
			if left == 0 {
				break
			}
			appendLine(line)
		}
	}
	if len(d.Entries) == 0 {
		return ""
	}
	return prompts.RenderEntityMemory(d)
}

// mainKBEntityStyleLines returns up to memoryMainKBStyleMaxCount compact communication_style lines
// for non-sensitive, visibility-allowed KB contacts/chats explicitly named in queryLower.
func (s *Service) mainKBEntityStyleLines(ctx context.Context, machine, session, queryLower, lang string) []string {
	if s == nil || ctx.Err() != nil {
		return nil
	}
	if s.justMeNow(machine, session) || s.sessionSpacePolicyBlocked(ctx, machine, session) || s.outwardReader(ctx, machine, session) {
		return nil
	}
	lookupCtx, cancel := context.WithTimeout(ctx, memoryMainKBStyleTimeLimit)
	defer cancel()

	e, err := s.knowledge.Get(lookupCtx)
	if err != nil || e == nil || e.Store == nil {
		return nil
	}
	cfg, cfgErr := s.inboxConfigFresh(lookupCtx)
	if cfgErr != nil {
		// Authorization boundary: unknown visibility policy must fail closed.
		return nil
	}
	visCfg := cfg.Visibility
	deadline, hasDeadline := lookupCtx.Deadline()
	if !hasDeadline {
		deadline = time.Now().Add(memoryMainKBStyleTimeLimit)
	}
	peopleDeadline := deadline
	if rem := time.Until(deadline); rem > 0 {
		peopleDeadline = time.Now().Add(rem / 2)
	}

	type styleHit struct {
		kind       string
		id         string
		name       string
		style      string
		longestHit int
		relevance  int
	}
	var hits []styleHit

	for _, p := range e.Store.PeopleWithCommunicationStyle(peopleDeadline) {
		if lookupCtx.Err() != nil || time.Now().After(peopleDeadline) {
			break
		}
		if p == nil || p.Status == "ignored" || p.Status == "self" {
			continue
		}
		hitLen, ok := matchEntityInQuery(queryLower, p.Name)
		if !ok {
			continue
		}
		siblings, okSib := ownerStylePersonSiblingsStrict(e, p)
		if !okSib {
			continue
		}
		sensitive := false
		for _, sp := range siblings {
			if kbEntitySensitive(e, sp.Tagging, sp.Projects) {
				sensitive = true
				break
			}
			for _, cid := range sp.Chats {
				c, exists, chatErr := e.Store.ChatStrict(cid)
				if chatErr != nil || (exists && c != nil && kbEntitySensitive(e, c.Tagging, c.Projects)) {
					sensitive = true
					break
				}
			}
			if sensitive {
				break
			}
		}
		if sensitive {
			continue
		}
		style, safe := ownerStyleProfileContentSafe(p.CommunicationStyle)
		if !safe {
			continue
		}
		// Enforce visibility/privacy boundaries for the contact, sibling records, and linked chats.
		personTarget := ownerStyleTarget{source: kbPersonConnector(p), conversation: p.SourceID, contactID: p.SourceID, isDirect: true}
		if s.ownerStyleVisibilityExcluded(lookupCtx, personTarget, nil, collectOwnerStyleTargetIDs(personTarget, nil), visCfg) {
			continue
		}
		if s.ownerStylePersonDMExcluded(lookupCtx, e, p, visCfg) {
			continue
		}
		hits = append(hits, styleHit{
			kind:       kb.KindPerson,
			id:         p.ID,
			name:       p.Name,
			style:      style,
			longestHit: hitLen,
			relevance:  p.Relevance,
		})
	}

	for _, c := range e.Store.ChatsWithCommunicationStyle(deadline) {
		if lookupCtx.Err() != nil || time.Now().After(deadline) {
			break
		}
		if c == nil || c.Ended() {
			continue
		}
		hitLen, ok := matchEntityInQuery(queryLower, c.Name)
		if !ok {
			continue
		}
		if kbEntitySensitive(e, c.Tagging, c.Projects) || kbChatDirectPersonSensitive(e, c) {
			continue
		}
		style, safe := ownerStyleProfileContentSafe(c.CommunicationStyle)
		if !safe {
			continue
		}
		ct := ownerStyleTarget{source: knowledge.ChatConnector(c), conversation: c.SourceID, kbChat: c.ID, isDirect: c.Kind != "group"}
		chats, okChats := resolveOwnerStyleChats(e, ct)
		if !okChats {
			continue
		}
		if len(chats) == 0 {
			chats = []*kb.Chat{c}
		}
		peerBlocked := false
		for _, pc := range chats {
			if kbEntitySensitive(e, pc.Tagging, pc.Projects) ||
				kbChatDirectPersonSensitive(e, pc) ||
				s.ownerStyleChatDirectPeopleExcluded(lookupCtx, e, pc, visCfg) {
				peerBlocked = true
				break
			}
		}
		if peerBlocked {
			continue
		}
		if s.ownerStyleVisibilityExcluded(lookupCtx, ct, chats, collectOwnerStyleTargetIDs(ct, chats), visCfg) {
			continue
		}
		hits = append(hits, styleHit{
			kind:       kb.KindChat,
			id:         c.ID,
			name:       c.Name,
			style:      style,
			longestHit: hitLen,
			relevance:  c.Relevance,
		})
	}

	if len(hits) == 0 {
		return nil
	}
	slices.SortStableFunc(hits, func(x, y styleHit) int {
		if c := cmp.Compare(y.longestHit, x.longestHit); c != 0 {
			return c
		}
		if c := cmp.Compare(y.relevance, x.relevance); c != 0 {
			return c
		}
		if c := cmp.Compare(x.kind, y.kind); c != 0 {
			return c
		}
		return cmp.Compare(x.id, y.id)
	})
	if len(hits) > memoryMainKBStyleMaxCount {
		hits = hits[:memoryMainKBStyleMaxCount]
	}
	out := make([]string, 0, len(hits))
	for _, h := range hits {
		if line := prompts.FormatEntityCommunicationStyle(lang, h.name, h.style); line != "" {
			out = append(out, line)
		}
	}
	return out
}

func appendSnapshotSection(snapshot, section string) string {
	if section == "" {
		return snapshot
	}
	if snapshot != "" && !strings.HasSuffix(snapshot, "\n") {
		snapshot += "\n"
	}
	return snapshot + section + "\n"
}
