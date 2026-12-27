package memoryapp

import (
	"math/bits"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/lazyre"
)

// Independent facets describe the scope and type of evidence, never answers.
// A topical synonym alone cannot admit an archive hit.
type evidenceFacets struct{ mask uint64 }

const (
	unbound uint64 = 1 << iota
	bound
	global
	shared
	private
	role
	waiting
	approval
	polling
	testScope
	language
	reporting
	theme
	screenshot
	partition
	alert
	backup
	rollback
	deployment
	revision
	measurement
	verification
	pairedThemes
	testBreadth
	workspace
	modification
	inspection
	delivery
	readReceipt
	runtimeState
	browser
	webPage
	externalMessage
	ticket
	productionChange
)

var unboundPattern = lazyre.New(`(?i)无项目|(?:没[有]?|未|不|无|尚未)绑定|项目(?:名)?为空|未指定项目|unbound|without (?:a )?(?:bound )?project|no project`) // i18n-ignore: query vocabulary

var facetPatterns = []struct {
	facet uint64
	re    *lazyre.Regexp
}{
	{browser, lazyre.New(`(?i)浏览器|\bbrowser\b`)},                                                     // i18n-ignore: query vocabulary
	{webPage, lazyre.New(`(?i)网页|页面|原型|\bweb\b|\bprototype\b`)},                                      // i18n-ignore: query vocabulary
	{externalMessage, lazyre.New(`(?i)对外(?:发|说)|外部群|发消息|发言|external (?:message|post)`)},              // i18n-ignore: query vocabulary
	{ticket, lazyre.New(`(?i)工单|提单|ticket`)},                                                         // i18n-ignore: query vocabulary
	{productionChange, lazyre.New(`(?i)(?:线上|生产)(?:环境)?(?:变更|写入|操作|部署)|production change`)},          // i18n-ignore: query vocabulary
	{workspace, lazyre.New(`(?i)工作区|工作树|目录|路径|工作空间|worktree|workspace|directory`)},                   // i18n-ignore: query vocabulary
	{modification, lazyre.New(`(?i)只读|读写|写入|写文件|改文件|修改|改动|改代码|改码|直接改|能写|可写|read.only|modify|write`)}, // i18n-ignore: query vocabulary
	{inspection, lazyre.New(`(?i)复核|审查|审阅|评审|review|inspect`)},                                       // i18n-ignore: query vocabulary
	{delivery, lazyre.New(`(?i)通知|送达|投递|收件箱|notification|inbox|delivered`)},                          // i18n-ignore: query vocabulary
	{readReceipt, lazyre.New(`(?i)已读|未读|读过|看到|看过|阅读|查收|read receipt|seen by`)},                       // i18n-ignore: query vocabulary
	{runtimeState, lazyre.New(`(?i)运行|跑起来|在服|健康|生效|进程|槽位|health|running|runtime`)},                   // i18n-ignore: query vocabulary
	{unbound, unboundPattern},
	{bound, lazyre.New(`(?i)绑定项目|已绑定|项目绑定|bound project|project binding`)},  // i18n-ignore: query vocabulary
	{global, lazyre.New(`(?i)全局|通用|global`)},                                // i18n-ignore: query vocabulary
	{shared, lazyre.New(`(?i)共享|分享|shared`)},                                // i18n-ignore: query vocabulary
	{private, lazyre.New(`(?i)私有|私密|私下|个人|private`)},                        // i18n-ignore: query vocabulary
	{role, lazyre.New(`(?i)派活|派发|派出|执行者|worker|delegate`)},                  // i18n-ignore: query vocabulary
	{waiting, lazyre.New(`(?i)等候|等待|等结果|等审批|等通知|等外部|等多久|wait\b|wait_`)},     // i18n-ignore: query vocabulary
	{approval, lazyre.New(`(?i)审批|批准|授权|先问|直接操作|点头|同意|approv`)},             // i18n-ignore: query vocabulary
	{polling, lazyre.New(`(?i)轮询|刷新|一直刷|反复查|反复跑|循环查|重复查|定时查|polling`)},      // i18n-ignore: query vocabulary
	{testScope, lazyre.New(`(?i)测试|用例|\btests?\b|testing`)},                 // i18n-ignore: query vocabulary
	{language, lazyre.New(`(?i)语言|中文|英文|汉语|language`)},                      // i18n-ignore: query vocabulary
	{reporting, lazyre.New(`(?i)报告|汇报|回复|report`)},                          // i18n-ignore: query vocabulary
	{theme, lazyre.New(`(?i)主题|明暗|深色|浅色|暗色|亮色|theme|dark mode|light mode`)}, // i18n-ignore: query vocabulary
	{screenshot, lazyre.New(`(?i)截图|截屏|screenshot`)},                        // i18n-ignore: query vocabulary
	{partition, lazyre.New(`(?i)分区|partition`)},                             // i18n-ignore: query vocabulary
	{alert, lazyre.New(`(?i)告警|报警|alert`)},                                  // i18n-ignore: query vocabulary
	{backup, lazyre.New(`(?i)备份|backup`)},                                   // i18n-ignore: query vocabulary
	{rollback, lazyre.New(`(?i)回滚|回退|还原|rollback|restore`)},                 // i18n-ignore: query vocabulary
	{deployment, lazyre.New(`(?i)部署|在服|上线|deploy`)},                         // i18n-ignore: query vocabulary
	{revision, lazyre.New(`(?i)版本|提交|构建|revision|commit|build`)},            // i18n-ignore: query vocabulary
	{measurement, lazyre.New(`(?i)口径|指标|读数|数值|metric`)},                     // i18n-ignore: query vocabulary
	{pairedThemes, lazyre.New(`(?i)明暗|深浅|浅深|亮暗|(?:浅色|亮色|light).{0,20}(?:深色|暗色|dark)|(?:深色|暗色|dark).{0,20}(?:浅色|亮色|light)`)}, // i18n-ignore: query vocabulary
	{testBreadth, lazyre.New(`(?i)全量|整包|定向|精确|full suite|targeted`)},                                                        // i18n-ignore: query vocabulary
	{verification, lazyre.New(`(?i)验收|核对|验证|verification`)},                                                                 // i18n-ignore: query vocabulary
}

func evidenceFor(s string) evidenceFacets {
	var f evidenceFacets
	for _, p := range facetPatterns {
		input := s
		if p.facet == bound && unboundPattern.MatchString(s) {
			input = unboundPattern.ReplaceAllString(s, " ")
		}
		if p.re.MatchString(input) {
			f.mask |= p.facet
		}
	}
	return f
}

func (f evidenceFacets) has(mask uint64) bool { return f.mask&mask == mask }

func (f evidenceFacets) overlap(other evidenceFacets) evidenceFacets {
	return evidenceFacets{mask: f.mask & other.mask}
}

func (f evidenceFacets) count() int { return bits.OnesCount64(f.mask) }

func (q evidenceFacets) applicable(f evidenceFacets) bool {
	if q.has(delivery|readReceipt) && !f.has(delivery|readReceipt) {
		return false
	}
	if q.has(deployment|runtimeState) && !f.has(runtimeState) {
		return false
	}
	if q.has(unbound) && !q.has(bound) && f.has(bound) && !f.has(unbound) {
		return false
	}
	if q.has(bound) && !q.has(unbound) && f.has(unbound) && !f.has(bound) {
		return false
	}
	if q.has(theme|screenshot) && !f.has(pairedThemes|screenshot) && q.mask&(deployment|revision|approval) == 0 {
		return false
	}
	if q.has(role|private) && !f.has(private) && !f.has(role|shared) {
		return false
	}
	if q.has(partition|alert) && !f.has(partition) {
		return false
	}
	return true
}

type factCoverage struct {
	terms  map[string]bool
	facets evidenceFacets
}

func (c factCoverage) sharesObject(other factCoverage) bool {
	for term := range c.terms {
		if other.terms[term] && !taskFiller.MatchString(term) && evidenceFor(term).mask == 0 {
			return true
		}
	}
	return false
}

func (c factCoverage) novelty(other factCoverage) int {
	// A new action on a different object is not additional coverage.
	if !c.sharesObject(other) {
		return 0
	}
	n := bits.OnesCount64(c.facets.mask &^ other.facets.mask)
	for term := range c.terms {
		if !other.terms[term] {
			n++
		}
	}
	return n
}

// Reward independent constraints before a second description of an already
// represented aspect. Keep the original stable order when coverage ties.
func preferCoverage(rows []Entry, coverage map[string]factCoverage) {
	used := factCoverage{terms: map[string]bool{}}
	for i := 0; i < len(rows) && i < FactCount; i++ {
		best := i
		for j := i + 1; j < len(rows) && i > 0; j++ {
			if rows[j].Inferred() != rows[i].Inferred() {
				continue
			}
			if coverage[rows[j].ID()].novelty(used) > coverage[rows[best].ID()].novelty(used) {
				best = j
			}
		}
		next := rows[best]
		copy(rows[i+1:best+1], rows[i:best])
		rows[i] = next
		c := coverage[next.ID()]
		used.facets.mask |= c.facets.mask
		for term := range c.terms {
			used.terms[term] = true
		}
	}
}

// i18n-ignore: diagnostic intent and causal evidence in source text.
var incidentQuestion = lazyre.New(`(?i)根因|原因|为何失败|为什么.{0,8}(?:卡住|失败|超时)|root cause|why .{0,40}(?:fail|stall|time out)`)

// i18n-ignore: causal statements, not pending investigation labels.
var incidentExplanation = lazyre.New(`(?i)原因是|根因是|由于|导致|引起|(?:冲突|故障|异常|超时).{0,24}(?:修复|解决|恢复)|due to|caused by|because`)

var draftChange = lazyre.New(`(?i)草稿|\bdraft\b`)                   // i18n-ignore: query vocabulary
var reviewTransition = lazyre.New(`(?i)合并|转正|\b(?:ready|merge)\b`) // i18n-ignore: query vocabulary

func draftTransition(text string) bool {
	return draftChange.MatchString(text) && reviewTransition.MatchString(text)
}

var clausePunctuation = strings.NewReplacer(",", " ", ".", " ", "!", " ", "?", " ")

func (q evidenceFacets) allowsRule(overlap evidenceFacets) bool {
	return overlap.has(approval) && overlap.mask&(externalMessage|ticket|productionChange) != 0 || overlap.has(browser|webPage) || overlap.has(workspace|modification) || overlap.has(workspace|inspection) ||
		overlap.has(reporting|language) || overlap.has(testScope|testBreadth) ||
		q.has(waiting) && q.mask&(approval|polling) != 0 && overlap.has(waiting)
}

// Do not compare unordered bags of words for directed or conditional claims.
// In ordinary summaries redundant articles and explicit temporal modifiers
// can differ after a clause moves to the front.
var orderedClaim = lazyre.New(`\b(from|to|into|not|never|unless|except|instead|replaces?|before .+ after)\b|[→←]`)

func summaryKey(text string) string {
	if orderedClaim.MatchString(text) {
		return ""
	}
	words := strings.Fields(clausePunctuation.Replace(text))
	before := slices.Contains(words, "before")
	words = slices.DeleteFunc(words, func(w string) bool {
		return w == "the" || w == "a" || w == "an" || before && w == "prior"
	})
	if len(words) < 4 {
		return ""
	}
	slices.Sort(words)
	return "summary\x00" + strings.Join(words, " ")
}
