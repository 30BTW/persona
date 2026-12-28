package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

type uiStrings struct {
	title            string
	cardTitle        string
	noMachines       string
	waitingForSync   string
	todayHeader      string
	noStepsToday     string
	stepsUnit        string
	reasonLabel      string
	visibleLabel     string
	activeMeanLabel  string
	estTPSLabel      string
	ttftLabel        string
	multiToolLabel   string
	perToolStepLabel string
	callsLabel       string
	footnote         string
	cardEmpty        string
	cardSummary      string
	cardTopModel     string
	cardMachines     string
	trendLine        string
	trendNoBaseline  string
	fieldSep         string
	unitSpace        string
}

var uiLocaleStrings = map[string]uiStrings{
	"en": {
		title:            "Model Vitals",
		cardTitle:        "Model Vitals · Today",
		noMachines:       "No computers selected yet. Choose one or more computers in Model Vitals settings to collect local speed, reasoning, and tool telemetry.",
		waitingForSync:   "Waiting for the first sync from selected computers. Only derived numeric aggregates are collected.",
		todayHeader:      "Today · %s  Updated %s",
		noStepsToday:     "No model calls recorded today.",
		stepsUnit:        "steps",
		reasonLabel:      "Reasoning",
		visibleLabel:     "Visible proxy",
		activeMeanLabel:  "Active mean",
		estTPSLabel:      "Est. TPS",
		ttftLabel:        "Turn TTFT",
		multiToolLabel:   "Multi-tool",
		perToolStepLabel: "Tools/step",
		callsLabel:       "Calls",
		footnote:         "— indicates no available sample. Visible proxy reflects thinking text markers only; multi-tool steps do not imply overlapping execution.",
		trendLine:        "Vs yesterday: steps {steps} · TTFT {ttft} · est. TPS {tps}",
		trendNoBaseline:  "Vs yesterday: no earlier baseline recorded yet.",
		cardEmpty:        "Select computers in extension settings to compare local model speed, reasoning, and tool behavior.",
		cardSummary:      "%d steps across %d variants today (%d models).",
		cardTopModel:     "Most active: %s (%d steps)",
		cardMachines:     "Computers: %d configured (%d online)",
		fieldSep:         " ",
		unitSpace:        " ",
	},
	"zh-Hans": {
		title:            "模型体检",
		cardTitle:        "模型体检 · 今日",
		noMachines:       "尚未选择电脑。请在「模型体检」扩展设置中选择一台或多台电脑，以汇总本机模型的响应速度、思考和工具调用指标。",
		waitingForSync:   "正在等待已选电脑完成首次同步。仅同步派生的数值统计，不上传原始对话内容。",
		todayHeader:      "今日 · %s  更新于 %s",
		noStepsToday:     "今日还没有模型调用记录。",
		stepsUnit:        "步",
		reasonLabel:      "思考触发",
		visibleLabel:     "可见思考",
		activeMeanLabel:  "触发均值",
		estTPSLabel:      "估算 TPS",
		ttftLabel:        "轮次 TTFT",
		multiToolLabel:   "多工具步",
		perToolStepLabel: "每工具步",
		callsLabel:       "调用",
		footnote:         "— 表示暂无可用样本。可见思考仅依据日志文本标记；多工具步不代表执行时间真正重叠。",
		trendLine:        "对比昨日：步数 {steps} · TTFT {ttft} · 估算 TPS {tps}",
		trendNoBaseline:  "对比昨日：暂无更早基线数据。",
		cardEmpty:        "请在扩展设置中选择电脑，以对比本机模型的响应速度、思考和工具行为。",
		cardSummary:      "今日共 %d 步，覆盖 %d 个配置档位（%d 个模型）。",
		cardTopModel:     "最活跃：%s（%d 步）",
		cardMachines:     "电脑：已选 %d 台（在线 %d 台）",
		fieldSep:         " ",
		unitSpace:        " ",
	},
	"ja": {
		title:            "モデルバイタル",
		cardTitle:        "モデルバイタル · 今日",
		noMachines:       "コンピューターがまだ選択されていません。拡張機能の設定で1台以上のコンピューターを選ぶと、応答速度・推論・ツール利用の統計を集計します。",
		waitingForSync:   "選択されたコンピューターからの初回同期を待っています。派生数値のみを集計し、プロンプトや本文は送信しません。",
		todayHeader:      "今日（%s）更新%s",
		noStepsToday:     "今日のモデル呼び出し記録はまだありません。",
		stepsUnit:        "ステップ",
		reasonLabel:      "推論率",
		visibleLabel:     "可視推論",
		activeMeanLabel:  "発動平均",
		estTPSLabel:      "推定TPS",
		ttftLabel:        "ターンTTFT",
		multiToolLabel:   "複数ツール",
		perToolStepLabel: "ツール/ステップ",
		callsLabel:       "呼び出し",
		footnote:         "—はサンプルなしを示します。可視推論はテキスト記号のみに基づき、複数ツールステップは並列実行の重複を意味しません。",
		trendLine:        "昨日比：ステップ{steps}・TTFT{ttft}・推定TPS{tps}",
		trendNoBaseline:  "昨日比：比較できる過去データがまだありません。",
		cardEmpty:        "拡張機能の設定でコンピューターを選択すると、ローカルモデルの速度・推論・ツール挙動を比較できます。",
		cardSummary:      "今日%dステップ、%dバリアント（%dモデル）。",
		cardTopModel:     "最多：%s（%dステップ）",
		cardMachines:     "コンピューター：%d台設定（%d台オンライン）",
		fieldSep:         "",
		unitSpace:        "",
	},
}

func resolveUILang(locale string) string {
	first, _, _ := strings.Cut(locale, ",")
	first, _, _ = strings.Cut(first, ";")
	base, _, _ := strings.Cut(strings.ReplaceAll(strings.ToLower(strings.TrimSpace(first)), "_", "-"), "-")
	switch base {
	case "zh":
		return "zh-Hans"
	case "ja":
		return "ja"
	default:
		return "en"
	}
}

func ratioText(num, den float64, unit string) string {
	if den <= 0 {
		return "—"
	}
	return fmt.Sprintf("%.1f%s", num/den, unit)
}

func formatDeltaPct(cur, prev float64) string {
	if prev <= 0 || math.IsNaN(cur) || math.IsNaN(prev) || math.IsInf(cur, 0) || math.IsInf(prev, 0) {
		return "—"
	}
	pct := (cur - prev) / prev * 100
	rounded := math.Round(pct*10) / 10
	if rounded == 0 {
		return "0.0%"
	}
	if rounded > 0 {
		return fmt.Sprintf("+%.1f%%", rounded)
	}
	return fmt.Sprintf("%.1f%%", rounded)
}

// dayTrendLine compares today with yesterday for the declarative summary page and overview card.
// It reports ok=false when today has no recorded steps; hasBaseline=false when yesterday has no
// baseline data, in which case line is the truthful no-baseline note rather than a fabricated 0%.
func dayTrendLine(rows []AggRow, today string, str uiStrings) (line string, hasBaseline bool, ok bool) {
	yesterday, valid := shiftYMD(today, -1)
	if !valid {
		return "", false, false
	}
	todayAgg := aggregateMergedRows(rows, today, today, "")
	if todayAgg.Counters.Steps == 0 {
		return "", false, false
	}
	ydayAgg := aggregateMergedRows(rows, yesterday, yesterday, "")
	if ydayAgg.Counters.Steps == 0 {
		return str.trendNoBaseline, false, true
	}
	cur := buildCoreMetrics(todayAgg)
	prev := buildCoreMetrics(ydayAgg)
	steps := formatDeltaPct(float64(todayAgg.Counters.Steps), float64(ydayAgg.Counters.Steps))
	ttft := "—"
	if todayAgg.Counters.TTFTN > 0 && todayAgg.Counters.TTFTMs > 0 && ydayAgg.Counters.TTFTN > 0 && ydayAgg.Counters.TTFTMs > 0 {
		curMean := float64(todayAgg.Counters.TTFTMs) / float64(todayAgg.Counters.TTFTN)
		prevMean := float64(ydayAgg.Counters.TTFTMs) / float64(ydayAgg.Counters.TTFTN)
		ttft = formatDeltaPct(curMean, prevMean)
	}
	tps := "—"
	if cur.EstStepTPS != nil && prev.EstStepTPS != nil && *prev.EstStepTPS > 0 {
		tps = formatDeltaPct(*cur.EstStepTPS, *prev.EstStepTPS)
	}
	line = strings.NewReplacer("{steps}", steps, "{ttft}", ttft, "{tps}", tps).Replace(str.trendLine)
	return line, true, true
}

func (a *app) querySnapshot(ctx context.Context, r *ext.QueryRequest) (*wire.UIQueryResult, error) {
	if r.Query != "snapshot" {
		return nil, &ext.Error{Code: "invalid", Message: "unsupported query"}
	}
	a.maybeRefreshOnDemand(ctx)
	snap := a.mergedSnapshot(ctx)
	raw, err := json.Marshal(snap)
	if err != nil {
		return nil, &ext.Error{Code: "unavailable", Message: "failed to encode model vitals snapshot"}
	}
	return &wire.UIQueryResult{Data: raw}, nil
}

func (a *app) renderSummary(ctx context.Context, r *ext.UIRequest) (*wire.View, error) {
	a.maybeRefreshOnDemand(ctx)
	snap := a.mergedSnapshot(ctx)
	lang := resolveUILang(r.Locale)
	str := uiLocaleStrings[lang]

	v := &wire.View{Title: str.title, RefreshAfter: 120}
	section := wire.Section{}
	add := func(t string) {
		section.Items = append(section.Items, wire.Component{Type: wire.ComponentText, Text: t})
	}

	if snap.ConfiguredMachines == 0 {
		add(str.noMachines)
		v.Sections = []wire.Section{section}
		return v, nil
	}

	hasAnySync := false
	for _, m := range snap.Machines {
		if m.SyncedAt != "" {
			hasAnySync = true
			break
		}
	}
	if !hasAnySync && len(snap.Rows) == 0 {
		add(str.waitingForSync)
		v.Sections = []wire.Section{section}
		return v, nil
	}

	add(fmt.Sprintf(str.todayHeader, snap.Today, strings.Replace(snap.GeneratedAt, "T", " ", 1)))

	by := map[string]*Counters{}
	for _, row := range snap.Rows {
		if row.Date != snap.Today || row.Counters == (Counters{}) {
			continue
		}
		k := fmt.Sprintf("%s · %s · %s", row.Model, row.Effort, row.Runtime)
		acc := by[k]
		if acc == nil {
			acc = &Counters{}
			by[k] = acc
		}
		acc.Add(row.Counters)
	}

	keys := make([]string, 0, len(by))
	for k := range by {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if by[keys[i]].Steps == by[keys[j]].Steps {
			return keys[i] < keys[j]
		}
		return by[keys[i]].Steps > by[keys[j]].Steps
	})

	if len(keys) == 0 {
		add(str.noStepsToday)
	}
	sep := str.fieldSep
	tokUnit := str.unitSpace + "tok"
	secUnit := str.unitSpace + "s"
	field := func(label, value string) string { return label + sep + value }
	for _, k := range keys[:min(40, len(keys))] {
		c := by[k]
		triggerLabel := str.reasonLabel
		triggerValue := ratioText(100*float64(c.Active), float64(c.ReasonN), "%")
		if c.ReasonN == 0 && c.VisibleN > 0 {
			triggerLabel = str.visibleLabel
			triggerValue = ratioText(100*float64(c.Visible), float64(c.VisibleN), "%")
		}
		add(fmt.Sprintf(
			"%s · %d%s%s\n%s · %s · %s\n%s · %s · %s · %s",
			k, c.Steps, sep, str.stepsUnit,
			field(triggerLabel, triggerValue),
			field(str.activeMeanLabel, ratioText(float64(c.Reason), float64(c.Active), tokUnit)),
			field(str.estTPSLabel, ratioText(float64(c.EstimateTokens)*1000, float64(c.EstimateMs), "")),
			field(str.ttftLabel, ratioText(float64(c.TTFTMs)/1000, float64(c.TTFTN), secUnit)),
			field(str.multiToolLabel, ratioText(100*float64(c.Multi), float64(c.ToolSteps), "%")),
			field(str.perToolStepLabel, ratioText(float64(c.Tools), float64(c.ToolSteps), "")),
			field(str.callsLabel, strconv.FormatInt(c.Tools, 10)),
		))
	}
	if line, _, ok := dayTrendLine(snap.Rows, snap.Today, str); ok {
		add(line)
	}
	add(str.footnote)
	v.Sections = []wire.Section{section}
	return v, nil
}

func (a *app) renderCard(ctx context.Context, r *ext.UIRequest) (*wire.View, error) {
	snap := a.mergedSnapshot(ctx)
	lang := resolveUILang(r.Locale)
	str := uiLocaleStrings[lang]

	v := &wire.View{Title: str.cardTitle, RefreshAfter: 120}
	section := wire.Section{}
	add := func(t string) {
		section.Items = append(section.Items, wire.Component{Type: wire.ComponentText, Text: t})
	}

	if snap.ConfiguredMachines == 0 {
		add(str.cardEmpty)
		v.Sections = []wire.Section{section}
		return v, nil
	}

	online := 0
	for _, m := range snap.Machines {
		if m.Status == machineStatusOnline {
			online++
		}
	}

	var todaySteps int64
	models := map[string]int64{}
	variants := map[string]bool{}
	for _, row := range snap.Rows {
		if row.Date != snap.Today {
			continue
		}
		todaySteps += row.Steps
		models[row.Model] += row.Steps
		variants[row.Runtime+"::"+row.Model+"::"+row.Effort] = true
	}

	if todaySteps == 0 {
		add(str.noStepsToday)
	} else {
		add(fmt.Sprintf(str.cardSummary, todaySteps, len(variants), len(models)))
		topModel := ""
		var topSteps int64
		for m, s := range models {
			if s > topSteps || (s == topSteps && m < topModel) {
				topModel = m
				topSteps = s
			}
		}
		if topModel != "" {
			add(fmt.Sprintf(str.cardTopModel, topModel, topSteps))
		}
		if line, hasBaseline, ok := dayTrendLine(snap.Rows, snap.Today, str); ok && hasBaseline {
			add(line)
		}
	}
	add(fmt.Sprintf(str.cardMachines, snap.ConfiguredMachines, online))

	v.Sections = []wire.Section{section}
	return v, nil
}
