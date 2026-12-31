package history

import (
	"bytes"
	"encoding/json"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/provenance"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/schema"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/speaker"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/triage"
)

const (
	// DefaultPackMaxBodyTokens is the target body-token ceiling (~8K tokens) for
	// packing consecutive days of the same chat into one composite daily request.
	// A single day exceeding this ceiling stays a 1-day pack (the 1-day special
	// case) and is chunked by dailyParts if it also exceeds the daily batch limit.
	DefaultPackMaxBodyTokens = 8000

	// DefaultPackMaxSpanDays is the maximum calendar-day span (lastDay - firstDay)
	// allowed inside one multi-day composite pack. "Consecutive days" here means
	// chronologically sorted active message days of the same chat with distinct
	// calendar dates per pack (gaps with no messages do not split a pack as long
	// as lastDay - firstDay <= DefaultPackMaxSpanDays; duplicate calendar dates
	// with different fingerprints are never packed together).
	DefaultPackMaxSpanDays = 90

	// maxPackBisectDepth caps recursive date-bisect depth (2^8 = 256 > 91 max days).
	maxPackBisectDepth = 8
)

type packCandidate struct {
	Ranked         RankedQueueItem
	Day            KBDay
	RemovedLines   int
	Tokens         int
	RawFingerprint string
	// Provenance holds the day's derived birth-context provenance (System, Space,
	// Workspace, SessionClass) when known. Days with different provenance keys
	// never pack together so a scheduled/cron day cannot share classification with
	// a direct human day of the same chat.
	Provenance *schema.Provenance
}

func provenancePackKey(p *schema.Provenance) string {
	if p == nil {
		return ""
	}
	return p.System + "\x00" + p.Space + "\x00" + p.Workspace + "\x00" + p.SessionClass
}

type chatDayPack struct {
	Chat string
	Days []packCandidate // sorted chronologically (oldest -> newest)
}

func dayBodyTokens(msgs []KBMessage) int {
	total := 0
	for _, m := range msgs {
		l := norm.Parse(m.N, m.Text)
		total += norm.Tokens(l.Speaker+": "+l.Body) + 4
	}
	return total
}

func spanDaysInclusive(firstDay, lastDay string) (int, bool) {
	a, err1 := time.Parse(DayLayout, strings.TrimSpace(firstDay))
	b, err2 := time.Parse(DayLayout, strings.TrimSpace(lastDay))
	if err1 != nil || err2 != nil {
		return 0, false
	}
	diff := int(b.Sub(a) / (24 * time.Hour))
	if diff < 0 {
		diff = -diff
	}
	return diff, true
}

// buildChatDayPacks groups fresh-extraction candidates of the same chat (preserving
// first-appearance chat priority order), sorts each chat's active message days
// chronologically, and greedily packs consecutive active days up to maxBodyTokens
// and maxSpanDays (calendar span lastDay - firstDay <= maxSpanDays).
//
// Invariants enforced by packing:
//   - Single-day units are the exact 1-day special case.
//   - Duplicate calendar dates with distinct fingerprints (H13) are NEVER placed
//     in the same composite pack so per-day maps and raw archives never collide.
//   - Days with unequal provenance (System, Space, Workspace, SessionClass) (H11)
//     are NEVER packed together so each day retains its true classification.
func buildChatDayPacks(cands []packCandidate, maxBodyTokens, maxSpanDays int) []chatDayPack {
	if len(cands) == 0 {
		return nil
	}
	if maxBodyTokens <= 0 {
		maxBodyTokens = DefaultPackMaxBodyTokens
	}
	if maxSpanDays <= 0 {
		maxSpanDays = DefaultPackMaxSpanDays
	}

	var chatOrder []string
	byChat := make(map[string][]packCandidate)
	for _, c := range cands {
		if c.Tokens <= 0 {
			c.Tokens = dayBodyTokens(c.Day.Messages)
		}
		chat := c.Ranked.Item.Chat
		if _, exists := byChat[chat]; !exists {
			chatOrder = append(chatOrder, chat)
		}
		byChat[chat] = append(byChat[chat], c)
	}

	packs := make([]chatDayPack, 0, len(cands))
	for _, chat := range chatOrder {
		days := byChat[chat]
		sort.SliceStable(days, func(i, j int) bool {
			if days[i].Ranked.Item.Day != days[j].Ranked.Item.Day {
				return days[i].Ranked.Item.Day < days[j].Ranked.Item.Day
			}
			return days[i].Ranked.Item.Fingerprint < days[j].Ranked.Item.Fingerprint
		})

		var cur []packCandidate
		curTokens := 0
		flush := func() {
			if len(cur) == 0 {
				return
			}
			packs = append(packs, chatDayPack{Chat: chat, Days: cur})
			cur = nil
			curTokens = 0
		}
		for _, d := range days {
			if len(cur) == 0 {
				cur = []packCandidate{d}
				curTokens = d.Tokens
				continue
			}
			// H13: never merge duplicate calendar dates (different fingerprints) into
			// the same pack (days are sorted by Day, so checking cur's tail is exact).
			sameDay := cur[len(cur)-1].Ranked.Item.Day == d.Ranked.Item.Day
			// H11: never merge days with different provenance/space/session-class.
			sameProv := provenancePackKey(cur[0].Provenance) == provenancePackKey(d.Provenance)
			span, ok := spanDaysInclusive(cur[0].Ranked.Item.Day, d.Ranked.Item.Day)
			if !sameDay && sameProv && ok && span <= maxSpanDays && curTokens+d.Tokens <= maxBodyTokens {
				cur = append(cur, d)
				curTokens += d.Tokens
				continue
			}
			flush()
			cur = []packCandidate{d}
			curTokens = d.Tokens
		}
		flush()
	}
	return packs
}

// compositePackInput holds the rendered DailyInput and verification metadata for
// either a single-day unit or a multi-day composite pack of the same chat.
type compositePackInput struct {
	Input         schema.DailyInput
	ParsedLines   []norm.Line
	Who           map[int]string
	WhoAuthority  map[int]entry.SpeakerAuthority
	WhoReportedBy map[int]string
	LineDay       map[int]string
	LineOrigN     map[int]int
	InputMeta     []string

	// Per-day maps keyed by each day's original line number N (for per-day
	// RawEntry archival and zero-model replay compatibility).
	DayLineWho     []map[int]string
	DayLineSpeaker []map[int]string
	DayLineBody    []map[int]string
	DayInputMeta   [][]string
}

func buildCompositePackInput(days []packCandidate, ictx DailyInputContext, language string, prov *schema.Provenance, pf InputPrivacy) compositePackInput {
	if language == "" {
		language = "en"
	}
	if pf.DisplayName == "" && strings.TrimSpace(ictx.ChatName) != "" {
		pf.DisplayName = strings.TrimSpace(ictx.ChatName)
	}
	firstItem := days[0].Ranked.Item
	multi := len(days) > 1

	parsedLines := make([]norm.Line, 0)
	var lineDay map[int]string
	var lineOrigN map[int]int
	if multi {
		lineDay = make(map[int]string)
		lineOrigN = make(map[int]int)
	}

	type lineOrigin struct {
		dayIdx int
		origN  int
	}
	origins := make([]lineOrigin, 0)
	compN := 0
	for di, d := range days {
		for _, m := range d.Day.Messages {
			if !pf.admit(m) {
				continue
			}
			l := norm.Parse(m.N, m.Text)
			l.AutomatedAuthor = m.AutomatedAuthor
			if multi {
				compN++
				l.N = compN
				if l.Time != "" {
					l.Time = d.Ranked.Item.Day + " " + l.Time
				} else {
					l.Time = d.Ranked.Item.Day
				}
				lineDay[compN] = d.Ranked.Item.Day
				lineOrigN[compN] = m.N
			}
			parsedLines = append(parsedLines, l)
			origins = append(origins, lineOrigin{dayIdx: di, origN: m.N})
		}
	}

	entityKind, chatID, normRef := provenance.SplitRef(firstItem.Chat)
	if strings.TrimSpace(ictx.Entity) != "" {
		entityKind = strings.TrimSpace(ictx.Entity)
	}
	if entityKind == "" {
		entityKind = "chats"
	}
	if chatID == "" {
		chatID = firstItem.Chat
	}
	if normRef == "" {
		normRef = unitRef(firstItem.Chat)
	}
	src := strings.TrimSpace(ictx.Source)
	if src == "" {
		src = strings.TrimSpace(firstItem.Source)
	}
	if src == "" && entityKind == "chats" {
		s, _, _ := strings.Cut(chatID, "-")
		src = s
	}

	metaKind := strings.TrimSpace(ictx.Kind)
	resolved := speaker.Resolve(speaker.Unit{
		Entity:       entityKind,
		Source:       src,
		Kind:         metaKind,
		ID:           chatID,
		MailSourceID: strings.TrimSpace(ictx.MailSourceID),
		Tags:         ictx.Tags,
		Members:      ictx.Members,
		Lines:        parsedLines,
	}, ictx.Owner)

	privatePersonID := map[string]bool{}
	if len(pf.Keywords) > 0 {
		for _, m := range ictx.Members {
			if m.ID == "" {
				continue
			}
			if privatePersonRef(m.ID, pf.Keywords) || triage.PrivateLine(m.Name, pf.Keywords) {
				privatePersonID[m.ID] = true
			}
		}
	}

	dayLineWho := make([]map[int]string, len(days))
	dayLineSpeaker := make([]map[int]string, len(days))
	dayLineBody := make([]map[int]string, len(days))
	for i := range days {
		dayLineWho[i] = map[int]string{}
		dayLineSpeaker[i] = map[int]string{}
		dayLineBody[i] = map[int]string{}
	}

	whoMap := make(map[int]string, len(parsedLines))
	lines := make([]schema.MsgLine, 0, len(parsedLines))
	speakers := make(map[string]bool, len(parsedLines))
	whoPeople := make(map[string]bool)
	var bodies strings.Builder
	for idx, l := range parsedLines {
		who := resolved.Who[l.N]
		if len(pf.Keywords) > 0 && who != "" {
			if pid := speaker.PersonID(who); pid != "" && (privatePersonID[pid] || privatePersonRef(pid, pf.Keywords)) {
				who = ""
			} else if triage.PrivateLine(who, pf.Keywords) {
				who = ""
			}
		}
		whoMap[l.N] = who
		orig := origins[idx]
		dayLineWho[orig.dayIdx][orig.origN] = who
		dayLineSpeaker[orig.dayIdx][orig.origN] = l.Speaker
		dayLineBody[orig.dayIdx][orig.origN] = l.Body
		lines = append(lines, schema.MsgLine{
			N:       l.N,
			Time:    l.Time,
			Speaker: l.Speaker,
			Text:    l.Body,
			Who:     who,
		})
		if q := norm.Q(l.Speaker); q != "" {
			speakers[q] = true
		}
		if pid := speaker.PersonID(who); pid != "" {
			whoPeople[pid] = true
		}
		bodies.WriteString(l.Body)
		bodies.WriteByte('\n')
	}

	kind := metaKind
	if kind == "" {
		kind = firstItem.Source
	}
	chat := firstItem.Chat
	chatName := strings.TrimSpace(ictx.ChatName)
	if chatName == "" {
		chatName = firstItem.Chat
	}
	chatPrivate, namePrivate := pf.privateChatIdentity(firstItem.Chat)
	if namePrivate {
		chatName = ""
		if chatPrivate {
			chat = ""
		}
	}

	ownerNames := ictx.OwnerNames
	if len(ownerNames) == 0 {
		ownerNames = ictx.Owner.Names
	}
	var filteredOwner []string
	for _, n := range ownerNames {
		n = strings.TrimSpace(n)
		if n == "" {
			continue
		}
		if len(pf.Keywords) > 0 && triage.PrivateLine(n, pf.Keywords) {
			continue
		}
		filteredOwner = append(filteredOwner, n)
	}

	var known []schema.Entity
	canonText := ""
	canonReady := false
	rawBodies := bodies.String()
	seenPeople := map[string]bool{}
	for _, m := range ictx.Members {
		if m.ID == "" || seenPeople[m.ID] {
			continue
		}
		name := strings.TrimSpace(m.Name)
		if name == "" {
			continue
		}
		if len(pf.Keywords) > 0 && (privatePersonID[m.ID] || privatePersonRef(m.ID, pf.Keywords) || triage.PrivateLine(name, pf.Keywords)) {
			continue
		}
		qName := norm.Q(name)
		matched := whoPeople[m.ID] || speakers[qName]
		if !matched && utf8.RuneCountInString(name) >= 2 && qName != "" {
			if !canonReady {
				canonText = norm.Q(rawBodies)
				canonReady = true
			}
			matched = strings.Contains(canonText, qName)
		}
		if !matched {
			continue
		}
		seenPeople[m.ID] = true
		var aliases []string
		for _, a := range m.Aliases {
			a = strings.TrimSpace(a)
			if a == "" {
				continue
			}
			if len(pf.Keywords) > 0 && triage.PrivateLine(a, pf.Keywords) {
				continue
			}
			aliases = append(aliases, a)
		}
		known = append(known, schema.Entity{
			ID:      "people/" + m.ID,
			Type:    "person",
			Name:    name,
			Aliases: aliases,
		})
	}
	for _, proj := range ictx.Projects {
		id := strings.TrimSpace(proj.ID)
		name := strings.TrimSpace(proj.Name)
		if id == "" || name == "" {
			continue
		}
		if len(pf.Keywords) > 0 && (privateProjectRef(id, pf.Keywords) || triage.PrivateLine(name, pf.Keywords)) {
			continue
		}
		if !strings.HasPrefix(id, "projects/") {
			id = "projects/" + id
		}
		known = append(known, schema.Entity{ID: id, Type: "project", Name: name})
	}
	if entityKind == "chats" && !chatPrivate && !(len(pf.Keywords) > 0 && triage.PrivateLine(normRef, pf.Keywords)) {
		known = append(known, schema.Entity{ID: normRef, Type: "chat", Name: chatName})
	}

	dayField := firstItem.Day
	if multi {
		dayField = days[0].Ranked.Item.Day + ".." + days[len(days)-1].Ranked.Item.Day
	}

	in := schema.DailyInput{
		Day:        dayField,
		Chat:       chat,
		ChatName:   chatName,
		Kind:       kind,
		Owner:      filteredOwner,
		Lines:      lines,
		Known:      known,
		Language:   language,
		UserWord:   UserWordFor(language),
		Source:     firstItem.Source,
		Graph:      false,
		Provenance: prov,
	}
	inputMeta := collectInputMeta(in)
	dayInputMeta := make([][]string, len(days))
	for i := range days {
		dayInputMeta[i] = inputMeta
	}
	return compositePackInput{
		Input:          in,
		ParsedLines:    parsedLines,
		Who:            whoMap,
		WhoAuthority:   resolved.Authority,
		WhoReportedBy:  resolved.ReportedBy,
		LineDay:        lineDay,
		LineOrigN:      lineOrigN,
		InputMeta:      inputMeta,
		DayLineWho:     dayLineWho,
		DayLineSpeaker: dayLineSpeaker,
		DayLineBody:    dayLineBody,
		DayInputMeta:   dayInputMeta,
	}
}

// filterDailyInputByChunk returns a shallow copy of in containing only the lines
// admitted by chunk.Shown, preserving the exact input metadata and ordering.
func filterDailyInputByChunk(in schema.DailyInput, shown map[int]bool) schema.DailyInput {
	if len(shown) == 0 {
		return in
	}
	out := in
	out.Lines = make([]schema.MsgLine, 0, len(shown))
	for _, l := range in.Lines {
		if shown[l.N] {
			out.Lines = append(out.Lines, l)
		}
	}
	return out
}

// mergeChunkAnswers combines multiple dailyParts chunk answers for a single day
// into one valid daily JSON envelope so one RawEntry is archived per day.
func mergeChunkAnswers(raws []string) string {
	if len(raws) == 0 {
		return `{"summary":[],"facts":[],"mentions":[],"assertions":[],"observations":[]}`
	}
	if len(raws) == 1 {
		return raws[0]
	}
	type envelope struct {
		Summary      []json.RawMessage `json:"summary"`
		Facts        []json.RawMessage `json:"facts"`
		Mentions     []json.RawMessage `json:"mentions"`
		Assertions   []json.RawMessage `json:"assertions"`
		Observations []json.RawMessage `json:"observations"`
	}
	merged := envelope{
		Summary:      []json.RawMessage{},
		Facts:        []json.RawMessage{},
		Mentions:     []json.RawMessage{},
		Assertions:   []json.RawMessage{},
		Observations: []json.RawMessage{},
	}
	for _, raw := range raws {
		var part envelope
		if err := json.Unmarshal([]byte(extractContractJSON(raw)), &part); err != nil {
			continue
		}
		merged.Summary = append(merged.Summary, part.Summary...)
		merged.Facts = append(merged.Facts, part.Facts...)
		merged.Mentions = append(merged.Mentions, part.Mentions...)
		merged.Assertions = append(merged.Assertions, part.Assertions...)
		merged.Observations = append(merged.Observations, part.Observations...)
	}
	b, err := json.Marshal(merged)
	if err != nil {
		return raws[0]
	}
	return string(b)
}

// sliceCompositeAnswerByDay partitions one composite multi-day raw model answer
// into per-day raw JSON answers with citation line numbers remapped from composite
// N back to each day's original day-local line number (origN). This keeps monthly
// raw archives (history/raw/YYYY-MM.jsonl.gz) and zero-model history-replay 100%
// backward-compatible across single-day and multi-day extractions.
func sliceCompositeAnswerByDay(raw string, days []packCandidate, lineDay map[int]string, lineOrigN map[int]int) ([]string, error) {
	if len(days) == 1 {
		return []string{raw}, nil
	}
	var head struct {
		Summary      []json.RawMessage `json:"summary"`
		Facts        []json.RawMessage `json:"facts"`
		Mentions     []json.RawMessage `json:"mentions"`
		Assertions   []json.RawMessage `json:"assertions"`
		Observations []json.RawMessage `json:"observations"`
	}
	if err := json.Unmarshal([]byte(extractContractJSON(raw)), &head); err != nil {
		return nil, err
	}

	dayIdxByDay := make(map[string]int, len(days))
	for i, d := range days {
		dayIdxByDay[d.Ranked.Item.Day] = i
	}

	type dayEnv struct {
		Summary      []json.RawMessage `json:"summary"`
		Facts        []json.RawMessage `json:"facts"`
		Mentions     []json.RawMessage `json:"mentions"`
		Assertions   []json.RawMessage `json:"assertions"`
		Observations []json.RawMessage `json:"observations"`
	}
	envs := make([]dayEnv, len(days))
	for i := range envs {
		envs[i] = dayEnv{
			Summary:      []json.RawMessage{},
			Facts:        []json.RawMessage{},
			Mentions:     []json.RawMessage{},
			Assertions:   []json.RawMessage{},
			Observations: []json.RawMessage{},
		}
	}

	remapItem := func(itemRaw json.RawMessage) (int, json.RawMessage, bool) {
		var obj map[string]json.RawMessage
		if err := json.Unmarshal(bytes.TrimSpace(itemRaw), &obj); err != nil {
			return 0, nil, false
		}
		evField, ok := obj["evidence"]
		if !ok {
			return 0, nil, false
		}
		var evList []json.RawMessage
		if err := json.Unmarshal(evField, &evList); err != nil || len(evList) == 0 {
			return 0, nil, false
		}
		byDay := make(map[int][]json.RawMessage)
		bestIdx := -1
		for _, er := range evList {
			var evObj map[string]any
			if err := json.Unmarshal(er, &evObj); err != nil {
				continue
			}
			nf, ok := evObj["n"].(float64)
			if !ok {
				continue
			}
			compN := int(nf)
			d, ok := lineDay[compN]
			if !ok {
				continue
			}
			di, ok := dayIdxByDay[d]
			if !ok {
				continue
			}
			origN := compN
			if mapped := lineOrigN[compN]; mapped > 0 {
				origN = mapped
			}
			evObj["n"] = origN
			b, err := json.Marshal(evObj)
			if err != nil {
				continue
			}
			byDay[di] = append(byDay[di], b)
			if di > bestIdx {
				bestIdx = di
			}
		}
		if bestIdx < 0 || len(byDay[bestIdx]) == 0 {
			return 0, nil, false
		}
		rewrittenEv, err := json.Marshal(byDay[bestIdx])
		if err != nil {
			return 0, nil, false
		}
		obj["evidence"] = rewrittenEv
		outBytes, err := json.Marshal(obj)
		if err != nil {
			return 0, nil, false
		}
		return bestIdx, outBytes, true
	}

	for _, s := range head.Summary {
		if di, rewritten, ok := remapItem(s); ok {
			envs[di].Summary = append(envs[di].Summary, rewritten)
		}
	}
	for _, f := range head.Facts {
		if di, rewritten, ok := remapItem(f); ok {
			envs[di].Facts = append(envs[di].Facts, rewritten)
		}
	}
	for _, o := range head.Observations {
		if di, rewritten, ok := remapItem(o); ok {
			envs[di].Observations = append(envs[di].Observations, rewritten)
		}
	}

	out := make([]string, len(days))
	for i := range envs {
		b, err := json.Marshal(envs[i])
		if err != nil {
			return nil, err
		}
		out[i] = string(b)
	}
	return out, nil
}
