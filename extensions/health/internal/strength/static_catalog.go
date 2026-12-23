package strength

import (
	"context"
	"strings"
)

// StaticCatalog serves the built-in movement catalog without external state.
type StaticCatalog struct{}

var _ Catalog = (*StaticCatalog)(nil)

type staticCatalogDefinition struct {
	key       CatalogKey
	equipment string
	name      LocalizedText
	aliases   []string
	primary   []string
	secondary []string
}

// NewStaticCatalog returns the read-only built-in catalog.
func NewStaticCatalog() *StaticCatalog {
	return &StaticCatalog{}
}

// LookupCatalog finds one movement by its stable catalog key.
func (c *StaticCatalog) LookupCatalog(_ context.Context, key CatalogKey) (CatalogEntry, bool, error) {
	for i := range staticCatalogMovements {
		definition := &staticCatalogMovements[i]
		if definition.key == key {
			return cloneStaticCatalogEntry(definition), true, nil
		}
	}
	return CatalogEntry{}, false, nil
}

// SearchCatalog searches localized names and aliases in legacy table order.
func (c *StaticCatalog) SearchCatalog(_ context.Context, query string, limit int) ([]CatalogEntry, error) {
	normalizedQuery := normalizeStaticCatalogText(query)
	matches := make([]CatalogEntry, 0)
	for i := range staticCatalogMovements {
		definition := &staticCatalogMovements[i]
		if normalizedQuery != "" && !staticCatalogMatches(definition, normalizedQuery) {
			continue
		}
		matches = append(matches, cloneStaticCatalogEntry(definition))
		if limit > 0 && len(matches) == limit {
			break
		}
	}
	return matches, nil
}

func staticCatalogMatches(definition *staticCatalogDefinition, normalizedQuery string) bool {
	names := [...]string{definition.name.En, definition.name.ZhHans, definition.name.Ja}
	for _, name := range names {
		if strings.Contains(normalizeStaticCatalogText(name), normalizedQuery) {
			return true
		}
	}
	for _, alias := range definition.aliases {
		if strings.Contains(normalizeStaticCatalogText(alias), normalizedQuery) {
			return true
		}
	}
	return false
}

func normalizeStaticCatalogText(value string) string {
	return strings.ToLower(strings.Join(strings.Fields(value), " "))
}

func cloneStaticCatalogEntry(definition *staticCatalogDefinition) CatalogEntry {
	return CatalogEntry{
		Key:       definition.key,
		Name:      definition.name,
		Equipment: definition.equipment,
		Primary:   append([]string(nil), definition.primary...),
		Secondary: append([]string(nil), definition.secondary...),
	}
}

var staticCatalogMovements = [...]staticCatalogDefinition{
	{
		key: "machine_incline_chest_press", equipment: "machine",
		name: staticCatalogName("Machine incline chest press", "固定器械上斜推胸", "マシンインクラインチェストプレス"), // i18n-ignore: exercise aliases
		aliases: []string{
			"machine incline chest press", "incline machine chest press", "incline press",
			"固定器械上斜推胸", "器械上斜推胸", "上斜推胸", // i18n-ignore: exercise aliases
		},
		primary:   []string{"chest"},
		secondary: []string{"shoulders", "triceps"},
	},
	{
		key: "dumbbell_incline_bench_press", equipment: "dumbbell",
		name: staticCatalogName("Incline dumbbell bench press", "上斜哑铃卧推", "インクラインダンベルベンチプレス"), // i18n-ignore: exercise aliases
		aliases: []string{
			"incline dumbbell bench press", "incline dumbbell press", "dumbbell incline bench press", "incline press",
			"上斜哑铃卧推", "哑铃上斜卧推", "上斜推胸", // i18n-ignore: exercise aliases
		},
		primary:   []string{"chest"},
		secondary: []string{"shoulders", "triceps"},
	},
	{
		key: "barbell_incline_bench_press", equipment: "barbell",
		name: staticCatalogName("Incline barbell bench press", "上斜杠铃卧推", "インクラインバーベルベンチプレス"), // i18n-ignore: exercise aliases
		aliases: []string{
			"incline barbell bench press", "barbell incline bench press", "incline press",
			"上斜杠铃卧推", "杠铃上斜卧推", "上斜推胸", // i18n-ignore: exercise aliases
		},
		primary:   []string{"chest"},
		secondary: []string{"shoulders", "triceps"},
	},
	{
		key: "barbell_bench_press", equipment: "barbell",
		name: staticCatalogName("Barbell bench press", "杠铃卧推", "バーベルベンチプレス"), // i18n-ignore: exercise aliases
		aliases: []string{
			"barbell bench press", "flat barbell bench press", "bench press",
			"flat bench press", "medium grip barbell bench press", "medium-grip barbell bench press",
			"杠铃卧推", "平板杠铃卧推", "平板卧推", "卧推", "中握距杠铃卧推", // i18n-ignore: exercise aliases
			"バーベルベンチプレス", "フラットベンチプレス", "ミディアムグリップベンチプレス", "ベンチプレス", // i18n-ignore: exercise aliases
		},
		primary:   []string{"chest"},
		secondary: []string{"shoulders", "triceps"},
	},
	{
		key: "dumbbell_bench_press", equipment: "dumbbell",
		name: staticCatalogName("Dumbbell bench press", "哑铃卧推", "ダンベルベンチプレス"), // i18n-ignore: exercise aliases
		aliases: []string{
			"dumbbell bench press", "flat dumbbell bench press", "bench press", "flat bench press",
			"哑铃卧推", "平板哑铃卧推", "平板卧推", "卧推", // i18n-ignore: exercise aliases
			"ダンベルベンチプレス", "フラットダンベルプレス", "フラットベンチプレス", "ベンチプレス", // i18n-ignore: exercise aliases
		},
		primary:   []string{"chest"},
		secondary: []string{"shoulders", "triceps"},
	},
	{
		key: "barbell_close_grip_bench_press", equipment: "barbell",
		name: staticCatalogName("Close-grip barbell bench press", "窄握杠铃卧推", "ナローグリップベンチプレス"), // i18n-ignore: exercise aliases
		aliases: []string{
			"close-grip barbell bench press", "close grip barbell bench press", "close-grip bench press", "close grip bench press",
			"窄握杠铃卧推", "窄握卧推", // i18n-ignore: exercise aliases
			"ナローグリップベンチプレス", "クローズグリップベンチプレス", // i18n-ignore: exercise aliases
		},
		primary:   []string{"triceps"},
		secondary: []string{"chest", "shoulders"},
	},
	{
		key: "dumbbell_neutral_grip_bench_press", equipment: "dumbbell",
		name: staticCatalogName("Neutral-grip dumbbell bench press", "对握哑铃卧推", "ニュートラルグリップダンベルベンチプレス"), // i18n-ignore: exercise aliases
		aliases: []string{
			"neutral-grip dumbbell bench press", "neutral grip dumbbell bench press", "dumbbell bench press with neutral grip",
			"对握哑铃卧推", "中立握哑铃卧推", // i18n-ignore: exercise aliases
			"ニュートラルグリップダンベルベンチプレス", "ニュートラルグリップダンベルプレス", // i18n-ignore: exercise aliases
		},
		primary:   []string{"chest"},
		secondary: []string{"shoulders", "triceps"},
	},
	{
		key: "machine_seated_triceps_dip", equipment: "machine",
		name: staticCatalogName("Seated triceps dip machine", "坐姿臂屈伸器械", "シーテッドトライセプスディップマシン"), // i18n-ignore: exercise aliases
		aliases: []string{
			"seated triceps dip machine", "machine seated triceps dip", "seated machine pressdown",
			"坐姿臂屈伸器械", "器械坐姿臂屈伸", "坐姿器械下压", // i18n-ignore: exercise aliases
		},
		primary:   []string{"triceps"},
		secondary: []string{"chest", "shoulders"},
	},
	{
		key: "machine_pullover", equipment: "machine",
		name: staticCatalogName("Machine pullover", "坐姿器械直臂下拉", "マシンプルオーバー"), // i18n-ignore: exercise aliases
		aliases: []string{
			"machine pullover", "seated pullover machine", "seated machine pressdown",
			"坐姿器械直臂下拉", "器械上拉", "坐姿器械下压", // i18n-ignore: exercise aliases
		},
		primary:   []string{"upper_back"},
		secondary: []string{"triceps", "chest"},
	},
	{
		key: "cable_triceps_pushdown", equipment: "cable",
		name: staticCatalogName("Cable triceps pushdown", "绳索下压", "ケーブルトライセプスプッシュダウン"), // i18n-ignore: exercise aliases
		aliases: []string{
			"cable triceps pushdown", "rope pushdown",
			"绳索下压", "绳索肱三头肌下压", // i18n-ignore: exercise aliases
		},
		primary: []string{"triceps"},
	},
	{
		key: "cable_lat_pulldown", equipment: "cable",
		name: staticCatalogName("Lat pulldown", "高位下拉", "ラットプルダウン"), // i18n-ignore: exercise aliases
		aliases: []string{
			"lat pulldown", "cable lat pulldown", "lat pulldown machine",
			"wide grip lat pulldown", "wide-grip lat pulldown", "wide overhand lat pulldown",
			"高位下拉", "绳索高位下拉", "高位下拉机", "宽握高位下拉", "宽握正手下拉", // i18n-ignore: exercise aliases
			"ラットプルダウン", "ワイドグリップラットプルダウン", // i18n-ignore: exercise aliases
		},
		primary:   []string{"upper_back"},
		secondary: []string{"biceps", "forearms"},
	},
	{
		key: "cable_close_grip_lat_pulldown", equipment: "cable",
		name: staticCatalogName("Close-grip overhand lat pulldown", "窄握正手高位下拉", "ナローグリップラットプルダウン"), // i18n-ignore: exercise aliases
		aliases: []string{
			"close-grip overhand lat pulldown", "close grip overhand lat pulldown", "close-grip front lat pulldown",
			"close-grip lat pulldown", "close grip lat pulldown",
			"窄握正手高位下拉", "窄握高位下拉", // i18n-ignore: exercise aliases
			"ナローグリップラットプルダウン", "ナローオーバーグリップラットプルダウン", // i18n-ignore: exercise aliases
		},
		primary:   []string{"upper_back"},
		secondary: []string{"biceps", "shoulders"},
	},
	{
		key: "cable_underhand_lat_pulldown", equipment: "cable",
		name: staticCatalogName("Underhand lat pulldown", "反手高位下拉", "リバースグリップラットプルダウン"), // i18n-ignore: exercise aliases
		aliases: []string{
			"underhand lat pulldown", "reverse grip lat pulldown", "reverse-grip lat pulldown", "underhand cable pulldown",
			"反手高位下拉", "反握高位下拉", // i18n-ignore: exercise aliases
			"リバースグリップラットプルダウン", "アンダーグリップラットプルダウン", // i18n-ignore: exercise aliases
		},
		primary:   []string{"upper_back"},
		secondary: []string{"biceps", "shoulders"},
	},
	{
		key: "cable_v_bar_lat_pulldown", equipment: "cable",
		name: staticCatalogName("V-bar lat pulldown", "v把高位下拉", "vバーラットプルダウン"), // i18n-ignore: exercise aliases
		aliases: []string{
			"v-bar lat pulldown", "v-bar pulldown", "v bar lat pulldown",
			"close neutral-grip lat pulldown", "close-grip lat pulldown", "close grip lat pulldown",
			"v把高位下拉", "窄握对握高位下拉", "窄握高位下拉", "v 把高位下拉", // i18n-ignore: exercise aliases
			"vバーラットプルダウン", "ナローグリップラットプルダウン", "vバープルダウン", // i18n-ignore: exercise aliases
		},
		primary:   []string{"upper_back"},
		secondary: []string{"biceps", "shoulders"},
	},
	{
		key: "cable_seated_row", equipment: "cable",
		name: staticCatalogName("Cable seated row", "坐姿绳索划船", "ケーブルシーテッドロウ"), // i18n-ignore: exercise aliases
		aliases: []string{
			"cable seated row", "seated cable row",
			"坐姿绳索划船", "绳索坐姿划船", // i18n-ignore: exercise aliases
		},
		primary:   []string{"upper_back"},
		secondary: []string{"biceps", "shoulders"},
	},
	{
		key: "machine_leg_press", equipment: "machine",
		name: staticCatalogName("Leg press", "腿举", "レッグプレス"), // i18n-ignore: exercise aliases
		aliases: []string{
			"leg press", "machine leg press", "seated leg press", "45-degree leg press", "sled leg press",
			"腿举", "器械腿举", "腿部推蹬", "坐姿腿举", "倒蹬机", "45度腿举", "斜轨腿举", // i18n-ignore: exercise aliases
			"レッグプレス", "シーテッドレッグプレス", "45度レッグプレス", "マシン・レッグプレス", // i18n-ignore: exercise aliases
		},
		primary:   []string{"quads", "glutes"},
		secondary: []string{"adductors", "hamstrings"},
	},
	{
		key: "machine_horizontal_leg_press", equipment: "machine",
		name: staticCatalogName("Horizontal leg press", "水平腿举", "ホリゾンタルレッグプレス"), // i18n-ignore: exercise aliases
		aliases: []string{
			"horizontal leg press", "seated horizontal leg press", "seated leg press", "leg press", "machine leg press",
			"水平腿举", "水平坐姿腿举", "坐姿水平腿举", "坐姿腿举", "腿举", "器械腿举", "腿部推蹬", // i18n-ignore: exercise aliases
			"水平レッグプレス", "ホリゾンタルレッグプレス", "シーテッドレッグプレス", "レッグプレス", "マシン・レッグプレス", // i18n-ignore: exercise aliases
		},
		primary:   []string{"quads"},
		secondary: []string{"glutes", "hamstrings"},
	},
	{
		key: "machine_seated_leg_curl", equipment: "machine",
		name: staticCatalogName("Seated leg curl", "坐姿腿弯举", "シーテッドレッグカール"), // i18n-ignore: exercise aliases
		aliases: []string{
			"seated leg curl", "seated leg curl machine", "seated hamstring curl",
			"坐姿腿弯举", "坐姿屈腿", "坐姿腿弯举机", // i18n-ignore: exercise aliases
			"シーテッドレッグカール", "シーテッドレッグカールマシン", "座位レッグカール", // i18n-ignore: exercise aliases
		},
		primary: []string{"hamstrings"},
	},
	{
		key: "machine_hip_adduction", equipment: "machine",
		name: staticCatalogName("Hip adduction", "髋内收", "ヒップアダクション"), // i18n-ignore: exercise aliases
		aliases: []string{
			"hip adduction", "hip adduction machine", "seated hip adduction", "seated adductor machine", "thigh adductor",
			"髋内收", "坐姿髋内收", "坐姿夹腿机", "夹腿机", "髋内收机", "大腿内收机", // i18n-ignore: exercise aliases
			"ヒップアダクション", "ヒップアダクションマシン", "アダクターマシン", // i18n-ignore: exercise aliases
		},
		primary:   []string{"adductors"},
		secondary: []string{"glutes", "hamstrings"},
	},
	{
		key: "cable_single_arm_lateral_raise", equipment: "cable",
		name: staticCatalogName("Single-arm cable lateral raise", "绳索单臂侧平举", "片手ケーブルサイドレイズ"), // i18n-ignore: exercise aliases
		aliases: []string{
			"single-arm cable lateral raise", "single arm cable lateral raise", "one-arm cable lateral raise",
			"one arm cable lateral raise", "standing low-pulley deltoid raise", "lateral raise",
			"绳索单臂侧平举", "单臂绳索侧平举", "单手滑轮侧平举", "侧平举", // i18n-ignore: exercise aliases
			"片手ケーブルサイドレイズ", "ワンハンドケーブルサイドレイズ", "サイドレイズ", // i18n-ignore: exercise aliases
		},
		primary:   []string{"shoulders"},
		secondary: []string{"forearms"},
	},
	{
		key: "dumbbell_lateral_raise", equipment: "dumbbell",
		name: staticCatalogName("Dumbbell lateral raise", "哑铃侧平举", "ダンベルサイドレイズ"), // i18n-ignore: exercise aliases
		aliases: []string{
			"dumbbell lateral raise", "standing dumbbell lateral raise", "dumbbell side raise", "lateral raise",
			"哑铃侧平举", "站姿哑铃侧平举", "侧平举", // i18n-ignore: exercise aliases
			"ダンベルサイドレイズ", "スタンディングダンベルサイドレイズ", "サイドレイズ", // i18n-ignore: exercise aliases
		},
		primary: []string{"shoulders"},
	},
	{
		key: "machine_chest_fly", equipment: "machine",
		name: staticCatalogName("Pec deck", "蝴蝶机夹胸", "ペックデック"), // i18n-ignore: exercise aliases
		aliases: []string{
			"pec deck", "pec-deck fly", "machine chest fly", "butterfly machine",
			"蝴蝶机夹胸", "蝴蝶机飞鸟", "蝴蝶机", "器械夹胸", "坐姿夹胸", // i18n-ignore: exercise aliases
			"ペックデック", "ペックデックフライ", "マシンチェストフライ", "バタフライマシン", // i18n-ignore: exercise aliases
		},
		primary: []string{"chest"},
	},
	{
		key: "barbell_back_squat", equipment: "barbell",
		name: staticCatalogName("Barbell back squat", "杠铃深蹲", "バーベルバックスクワット"), // i18n-ignore: exercise aliases
		aliases: []string{
			"barbell back squat", "back squat",
			"杠铃深蹲", "杠铃后蹲", // i18n-ignore: exercise aliases
		},
		primary:   []string{"quads", "glutes"},
		secondary: []string{"adductors", "lower_back"},
	},
}

func staticCatalogName(en, zhHans, ja string) LocalizedText {
	return LocalizedText{En: en, ZhHans: zhHans, Ja: ja}
}
