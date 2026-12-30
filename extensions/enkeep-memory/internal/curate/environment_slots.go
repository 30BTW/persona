package curate

import (
	"regexp"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

var (
	environmentSetting = regexp.MustCompile(`(?i)(?:\b(memory threshold|memory limit|memory capacity|installed memory|total memory|physical memory|ram|available memory floor|minimum available memory|cpu cores?|disk capacity|storage capacity)\b|(可用内存下限|可用内存阈值|内存阈值|内存上限|内存容量|总内存|内存|处理器核数|CPU核数|磁盘容量|存储容量))\s*(?::|：|=|is(?: now)?\s+|(?:was )?(?:changed|updated|raised|lowered) to\s+|(?:现在)?(?:是|为)|(?:已)?(?:改为|调整为|更新为|升到|降到))\s*([0-9]+(?:\.[0-9]+)?)\s*(GiB|MiB|TiB|GB|MB|TB|cores?\b|核|%|％)(?:[\s.。！!]|$)`)
	environmentRAM     = regexp.MustCompile(`(?i)(?:\bhas\s+|配备\s*)([0-9]+(?:\.[0-9]+)?)\s*(GiB|MiB|TiB|GB|MB|TB)\s*(?:\b(?:of\s+)?(?:ram|memory)\b|内存)(?:[\s.。！!]|$)`)
	environmentHedged  = regexp.MustCompile(`(?i)\b(?:if|unless|should|could|may|might|maybe|planned|would|assuming|not|or|previously|formerly|example)\b|[?？]|假如|如果|建议|计划|可能|假设|示例|不是`)
)

func environmentSettingValue(text string) (field, value string) {
	if environmentHedged.MatchString(text) {
		return "", ""
	}
	parts := environmentSetting.FindAllStringSubmatch(text, 2)
	if len(parts) == 0 {
		if ram := environmentRAM.FindStringSubmatch(text); ram != nil {
			return "memory", ram[1] + strings.ToLower(ram[2])
		}
		return "", ""
	}
	if len(parts) != 1 {
		return "", ""
	}
	p := parts[0]
	switch strings.ToLower(firstNonEmpty(p[1], p[2])) {
	case "memory threshold", "内存阈值":
		field = "memory_threshold"
	case "memory limit", "内存上限":
		field = "memory_limit"
	case "available memory floor", "minimum available memory", "可用内存下限", "可用内存阈值":
		field = "memory_floor"
	case "cpu core", "cpu cores", "处理器核数", "cpu核数":
		field = "cpu_cores"
	case "disk capacity", "storage capacity", "磁盘容量", "存储容量":
		field = "storage"
	default:
		field = "memory"
	}
	unit := strings.ToLower(p[4])
	switch unit {
	case "core", "cores", "核":
		unit = "cores"
	case "％":
		unit = "%"
	}
	if unit == "%" {
		field += "_percent"
	}
	return field, p[3] + unit
}

// A user verdict or direct owner quote must confirm the same attribute and
// value. A model's wording or a tool report alone cannot close another entry.
func (c *Curator) environmentConfirmation(e *entry.Entry, field, value string) (string, bool) {
	for i := len(e.Verdicts) - 1; i >= 0; i-- {
		v := e.Verdicts[i]
		if v.By != "user" {
			continue
		}
		if v.Mark == ActRight {
			if at, err := time.Parse(time.RFC3339, v.At); err == nil {
				return at.In(c.loc()).Format(time.DateOnly), true
			}
			if claimRereadValidDay(v.At) {
				return v.At, true
			}
		}
		break
	}
	if e.Inferred || e.ReportedOnly {
		return "", false
	}
	var day string
	for _, ev := range c.St.S.EntryEvidence(e) {
		if ev.Unc || ev.Era == entry.EraHistory || !claimRereadValidDay(ev.Day) ||
			(e.Status != entry.Stable && !ev.Chg && ev.Authority != entry.AuthDirectSelfCorrection) ||
			!entry.IsOwnerQuote(ev, c.St.S.QuoteHint(ev.Ref), entry.ProfileDefault) {
			continue
		}
		if f, v := environmentSettingValue(c.St.S.QuoteOf(ev)); f == field && v == value {
			day = maxDay(day, ev.Day)
		}
	}
	return day, false
}

func (c *Curator) supersedeEnvironmentSlots(today, runID string) {
	type setting struct {
		id, value, confirmed string
		explicit             bool
	}
	s := c.St.S
	groups := map[string][]setting{}
	for _, id := range sortedKeys(s.Entries) {
		e := s.Entries[id]
		if e == nil || e.Facet != entry.Tools || !e.Live() || (e.Kind != "" && e.Kind != entry.KindState) {
			continue
		}
		scope := store.EntryObjectScope(e)
		field, value := environmentSettingValue(e.Shown())
		if scope == "" || field == "" {
			continue
		}
		confirmed, explicit := c.environmentConfirmation(e, field, value)
		if e.Vt != nil && claimRereadValidDay(e.Vt.F) && confirmed != "" {
			confirmed = e.Vt.F // use the effective day of a confirmed change
		}
		key := strings.Join([]string{scope, field, norm.Q(e.Situation), norm.Q(e.Exception), norm.Q(e.Qual)}, "\x1c")
		groups[key] = append(groups[key], setting{id, value, confirmed, explicit})
	}
	for _, key := range sortedKeys(groups) {
		settings := groups[key]
		if len(settings) < 2 {
			continue
		}
		var winner setting
		ambiguous := false
		for _, x := range settings {
			if x.confirmed == "" || x.confirmed > today {
				continue
			}
			if x.confirmed > winner.confirmed || (x.confirmed == winner.confirmed && x.explicit && !winner.explicit) {
				winner, ambiguous = x, false
			} else if x.confirmed == winner.confirmed && x.explicit == winner.explicit && x.value != winner.value {
				ambiguous = true
			}
		}
		if winner.id == "" || ambiguous {
			continue
		}
		for _, old := range settings {
			e := s.Entries[old.id]
			start := firstNonEmpty(e.ValidFrom, e.First)
			if e.Vt != nil && claimRereadValidDay(e.Vt.F) {
				start = e.Vt.F
			}
			if old.value == winner.value || old.confirmed > winner.confirmed ||
				!claimRereadValidDay(start) || start > winner.confirmed ||
				(start == winner.confirmed && !winner.explicit) {
				continue
			}
			_ = c.Invalidate(old.id, winner.id, winner.confirmed, runID)
		}
	}
}
