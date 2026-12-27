package extension_test

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/extension"
)

func TestCheckView(t *testing.T) {
	ratio := 0.4
	ok := extension.View{Sections: []extension.Section{{Items: []extension.UIElem{
		{Type: "text", Text: "x"}, {Type: "progress", Label: "l", Ratio: &ratio, Tone: "caution"},
		{Type: "row", Title: "r", Badge: &extension.Badge{Text: "b", Tone: "danger"}, Action: &extension.UIAction{ID: "a"}},
		{Type: "link", Title: "l", URL: "https://example.com"}, {Type: "field", Name: "f", Label: "F", Kind: "choice", Choices: []extension.UIChoice{{Value: "1"}}},
		{Type: "divider"},
		{Type: "chart", Kind: "bar", Unit: "tokens", Stacked: true, Series: []extension.ChartSeries{
			{Name: "in", Tone: "positive", Points: []extension.ChartPoint{{Label: "一", Value: 1}, {Label: "二", Value: -2, Display: "-2"}}},
			{Name: "out", Points: []extension.ChartPoint{{Label: "一", Value: 3}, {Label: "二", Value: 4}}}}},
		{Type: "stat_grid", Stats: []extension.Stat{{Label: "a", Value: "1"}, {Label: "b", Value: "2", Detail: "+3%", Tone: "positive"}}},
		{Type: "segmented", Name: "range", Value: "7d", Action: &extension.UIAction{ID: "range"}, Choices: []extension.UIChoice{{Value: "1d", Title: "今天"}, {Value: "7d", Title: "7 天"}}}}}}}
	if err := extension.CheckView(&ok); err != nil {
		t.Fatal(err)
	}
	bad := map[string]extension.UIElem{
		"unknown type":   {Type: "html"},
		"tone":           {Type: "metric", Label: "a", Value: "b", Tone: "#ff0000"},
		"http link":      {Type: "link", Title: "x", URL: "http://example.com"},
		"secret value":   {Type: "field", Name: "s", Label: "S", Kind: "secret", Value: "leak"},
		"button":         {Type: "button", Title: "x"},
		"ratio":          {Type: "progress", Label: "x", Ratio: func() *float64 { v := 1.5; return &v }()},
		"long text":      {Type: "text", Text: strings.Repeat("长", extension.StringMost+1)},
		"empty choices":  {Type: "field", Name: "c", Label: "C", Kind: "choice"},
		"action without": {Type: "row", Title: "x", Action: &extension.UIAction{}},
		"chart kind":     {Type: "chart", Kind: "pie", Series: []extension.ChartSeries{{Points: []extension.ChartPoint{{Label: "a", Value: 1}}}}},
		"chart empty":    {Type: "chart", Kind: "bar"},
		"chart labels": {Type: "chart", Kind: "line", Series: []extension.ChartSeries{
			{Name: "a", Points: []extension.ChartPoint{{Label: "x", Value: 1}}}, {Name: "b", Points: []extension.ChartPoint{{Label: "y", Value: 1}}}}},
		"chart unnamed": {Type: "chart", Kind: "line", Series: []extension.ChartSeries{
			{Points: []extension.ChartPoint{{Label: "x", Value: 1}}}, {Points: []extension.ChartPoint{{Label: "x", Value: 1}}}}},
		"chart tone":    {Type: "chart", Kind: "bar", Series: []extension.ChartSeries{{Tone: "blue", Points: []extension.ChartPoint{{Label: "x"}}}}},
		"segment one":   {Type: "segmented", Name: "r", Action: &extension.UIAction{ID: "r"}, Choices: []extension.UIChoice{{Value: "a"}}, Value: "a"},
		"segment value": {Type: "segmented", Name: "r", Action: &extension.UIAction{ID: "r"}, Choices: []extension.UIChoice{{Value: "a"}, {Value: "b"}}, Value: "c"},
		"segment act":   {Type: "segmented", Name: "r", Choices: []extension.UIChoice{{Value: "a"}, {Value: "b"}}, Value: "a"},
		"stats empty":   {Type: "stat_grid"},
		"stats many":    {Type: "stat_grid", Stats: make([]extension.Stat, extension.StatsMost+1)},
		"table cells":   {Type: "table", Columns: []wire.TableColumn{{Title: "a"}, {Title: "b"}}, Rows: [][]string{{"1"}}},
		"row pictures":  {Type: "row", Title: "x", Icon: "doc", Avatar: &wire.Avatar{Text: "A"}},
		"avatar empty":  {Type: "row", Title: "x", Avatar: &wire.Avatar{}},
		"md http link":  {Type: "markdown", Text: "[x](http://example.com)"},
		"md image":      {Type: "markdown", Text: "![x](https://example.com/a.png)"},
		"md too long":   {Type: "markdown", Text: strings.Repeat("长", extension.MarkdownMost+1)},
		"empty button":  {Type: "empty", Title: "x", Button: &wire.EmptyButton{Title: "y"}},
		"push state":    {Type: "row", Title: "x", Action: &extension.UIAction{ID: "x", Push: &extension.Push{State: strings.Repeat("s", extension.StateMost+1)}}},
	}
	md := extension.View{Sections: []extension.Section{{Items: []extension.UIElem{{Type: "markdown", Text: "a `![not](an image)` b, [ok](https://example.com)"}}}}}
	if err := extension.CheckView(&md); err != nil {
		t.Errorf("an https link: %v", err)
	}
	twice := extension.View{Sections: []extension.Section{{Items: []extension.UIElem{{Type: "text", Text: "a", Key: "k"}, {Type: "text", Text: "b", Key: "k"}}}}}
	if extension.CheckView(&twice) == nil {
		t.Error("a key twice: drawn")
	}
	filter := extension.View{Sections: []extension.Section{}, Filter: &wire.Filter{Name: "f", Value: "z", Action: extension.UIAction{ID: "f"},
		Choices: []extension.UIChoice{{Value: "a"}, {Value: "b"}}}}
	if extension.CheckView(&filter) == nil {
		t.Error("a filter's value not among its choices: drawn")
	}
	for name, e := range bad {
		if err := extension.CheckView(&extension.View{Sections: []extension.Section{{Items: []extension.UIElem{e}}}}); err == nil {
			t.Errorf("%s: drawn", name)
		}
	}
}
