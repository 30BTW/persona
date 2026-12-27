package main

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math/big"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

const (
	maxGroceryRecipes     = 8
	maxGroceryLines       = 240
	groceryPageSize       = 20
	maxGroceryResultBytes = 24 << 10
)

var (
	errGroceryInput   = errors.New("choose up to eight distinct recipes, with either servings or batches for each")
	errGroceryChanged = errors.New("the recipe selection or connection changed, refresh the grocery checklist")
	errGroceryData    = errors.New("Mealie could not verify the selected recipes")
	errGrocerySize    = errors.New("select fewer recipes for a complete grocery list")
	groceryID         = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
)

type groceryRecipe struct {
	ID          string              `json:"id"`
	Slug        string              `json:"slug"`
	Name        string              `json:"name"`
	Servings    json.RawMessage     `json:"recipeServings"`
	Ingredients []groceryIngredient `json:"recipeIngredient"`
	Updated     string              `json:"dateUpdated"`
}

type groceryIdentity struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type groceryIngredient struct {
	Quantity   json.RawMessage  `json:"quantity"`
	Food       *groceryIdentity `json:"food"`
	Unit       *groceryIdentity `json:"unit"`
	Note       string           `json:"note"`
	Display    string           `json:"display"`
	Original   string           `json:"originalText"`
	Referenced json.RawMessage  `json:"referencedRecipe"`
}

type groceryDish struct {
	Number     int    `json:"recipe"`
	Name       string `json:"name"`
	Base       string `json:"original_servings,omitempty"`
	Wanted     int    `json:"requested_servings,omitempty"`
	Multiplier string `json:"multiplier,omitempty"`
	Issue      string `json:"issue,omitempty"`
}

type grocerySource struct {
	Recipe int `json:"recipe"`
	Line   int `json:"line"`
}

type groceryRow struct {
	Number   int  `json:"row"`
	CanCount bool `json:"can_count"`
	amount   *big.Rat
	Kind     string          `json:"kind"`
	Food     string          `json:"food,omitempty"`
	Unit     string          `json:"unit,omitempty"`
	Quantity string          `json:"quantity,omitempty"`
	Note     string          `json:"note,omitempty"`
	Original string          `json:"original_unscaled_text,omitempty"`
	Reason   string          `json:"reason,omitempty"`
	Sources  []grocerySource `json:"sources"`
}

type groceryCounts struct {
	Lines     int `json:"source_lines"`
	Measured  int `json:"measured_lines"`
	Checklist int `json:"checklist_rows"`
	Separate  int `json:"separate_rows"`
	Review    int `json:"review_lines"`
}

type groceryReport struct {
	Section  string        `json:"section"`
	Recipes  []groceryDish `json:"recipes"`
	Counts   groceryCounts `json:"counts"`
	Matches  int           `json:"matches"`
	Rows     []groceryRow  `json:"rows"`
	Next     int           `json:"next_offset,omitempty"`
	Revision string        `json:"revision"`
}

// Parse the written JSON decimal exactly. Validate the exponent before
// handing a number to math/big so a short malformed field cannot force
// unbounded allocation. A zero amount means no measured quantity.
func groceryNumber(raw json.RawMessage) *big.Rat {
	if len(raw) < 1 || len(raw) > 32 || raw[0] < '0' || raw[0] > '9' || !json.Valid(raw) {
		return nil
	}
	text := string(raw)
	if i := strings.IndexAny(text, "Ee"); i >= 0 {
		e, err := strconv.Atoi(text[i+1:])
		if err != nil || e < -18 || e > 18 {
			return nil
		}
	}
	n, ok := new(big.Rat).SetString(text)
	if !ok || n.Sign() <= 0 || n.Cmp(big.NewRat(1000000, 1)) > 0 {
		return nil
	}
	return n
}

func groceryAmount(n *big.Rat) string {
	if digits, exact := n.FloatPrec(); exact && digits <= 6 {
		return n.FloatString(digits)
	}
	return n.RatString()
}

func groceryScale(index int, r groceryRecipe, choice groceryChoice) (groceryDish, *big.Rat) {
	d := groceryDish{Number: index, Name: clipText(r.Name, 100), Wanted: choice.Servings}
	base := groceryNumber(r.Servings)
	if base != nil {
		d.Base = groceryAmount(base)
	}
	factor := big.NewRat(int64(max(choice.Batches, 1)), 1)
	if choice.Servings > 0 {
		if base == nil {
			d.Issue = "missing_servings"
			return d, nil
		}
		factor.Quo(big.NewRat(int64(choice.Servings), 1), base)
	}
	d.Multiplier = groceryAmount(factor)
	if len(r.Ingredients) == 0 {
		d.Issue = "no_ingredients"
	}
	return d, factor
}

func groceryLabel(s, token string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || isBiDiControl(r) {
			return ' '
		}
		return r
	}, s)
	return redactSecrets(strings.Join(strings.Fields(s), " "), token)
}

func groceryIdentityOK(s string) bool {
	return groceryID.MatchString(s) && s != "00000000-0000-0000-0000-000000000000"
}

type groceryKey struct{ food, unit, note string }
type groceryGroup struct {
	foodName, unitName string
	row                groceryRow
	total              *big.Rat
}

type groceries struct {
	counts groceryCounts
	groups []*groceryGroup
	index  map[groceryKey]*groceryGroup
	review []groceryRow
}

// Keep unmeasured and linked recipe rows visible without assigning a
// quantity or following a nested recipe. Preparation notes participate in
// grouping so different uses of the same ingredient remain distinct.
func (g *groceries) include(item groceryIngredient, source grocerySource, factor *big.Rat) error {
	g.counts.Lines++
	row := groceryRow{Note: clipText(item.Note, 160), Sources: []grocerySource{source}}
	if item.Food != nil {
		row.Food = clipText(item.Food.Name, 100)
	}
	if item.Unit != nil {
		row.Unit = clipText(item.Unit.Name, 60)
	}
	quantity := groceryNumber(item.Quantity)
	switch {
	case len(item.Referenced) > 0 && !bytes.Equal(item.Referenced, []byte("null")):
		row.Reason = "referenced_recipe"
	case factor == nil:
		row.Reason = "missing_servings"
	case row.Food == "":
		row.Reason = "unstructured_ingredient"
	case quantity == nil:
		row.Reason = "unmeasured"
	case item.Unit != nil && row.Unit == "":
		row.Reason = "unknown_unit"
	}
	if row.Reason != "" {
		row.Kind = "review"
		row.Original = clipText(cmp.Or(item.Original, item.Display), 200)
		g.review = append(g.review, row)
		g.counts.Review++
		return nil
	}
	quantity.Mul(quantity, factor)
	g.counts.Measured++
	key := groceryKey{food: strings.ToLower(item.Food.ID), note: item.Note}
	if item.Unit != nil {
		key.unit = strings.ToLower(item.Unit.ID)
	}
	if !groceryIdentityOK(key.food) || item.Unit != nil && !groceryIdentityOK(key.unit) {
		row.Kind, row.Reason = "separate", "missing_identity"
		g.groups = append(g.groups, &groceryGroup{row: row, total: quantity})
		g.counts.Separate++
		return nil
	}
	unitName := ""
	if item.Unit != nil {
		unitName = item.Unit.Name
	}
	if same := g.index[key]; same != nil {
		if same.foodName != item.Food.Name || same.unitName != unitName {
			return errGroceryData
		}
		same.total.Add(same.total, quantity)
		same.row.Sources = append(same.row.Sources, source)
		return nil
	}
	row.Kind = "measured"
	// A shortened label cannot establish the exact food or unit being counted.
	row.CanCount = row.Food == item.Food.Name && row.Unit == unitName && row.Note == item.Note
	group := &groceryGroup{foodName: item.Food.Name, unitName: unitName, row: row, total: quantity}
	g.index[key] = group
	g.groups = append(g.groups, group)
	return nil
}

func (g *groceries) rows(section string) []groceryRow {
	g.counts.Checklist = len(g.groups)
	rows := []groceryRow{}
	if section != "review" {
		for _, group := range g.groups {
			row := group.row
			row.Quantity = groceryAmount(group.total)
			row.amount = group.total
			rows = append(rows, row)
		}
		slices.SortStableFunc(rows, func(a, b groceryRow) int {
			return cmp.Or(strings.Compare(a.Food, b.Food), strings.Compare(a.Unit, b.Unit), strings.Compare(a.Note, b.Note))
		})
	}
	if section != "checklist" {
		rows = append(rows, g.review...)
	}
	for i := range rows {
		rows[i].Number = i + 1
	}
	return rows
}

// A single preparation is the documented default. Resolve it before
// fingerprinting the plan, preserving explicit serving targets and order.
func effectiveRecipes(choices []groceryChoice) []groceryChoice {
	normalized := slices.Clone(choices)
	for i, c := range normalized {
		if c.Servings == 0 && c.Batches == 0 {
			normalized[i].Batches = 1
		}
	}
	return normalized
}

// Build all reviewed rows before slicing any page. A pantry selection
// can therefore refer to an item on a different checklist page.
func completeGroceries(q groceryRequest, recipes []groceryRecipe, scope string) (groceryReport, error) {
	q.Recipes = effectiveRecipes(q.Recipes)
	if len(recipes) != len(q.Recipes) || len(recipes) == 0 {
		return groceryReport{}, errGroceryData
	}
	hash := sha256.New()
	if err := json.NewEncoder(hash).Encode([]any{"mealie-groceries-v1", scope, q.Recipes, q.Section, recipes}); err != nil {
		return groceryReport{}, errGroceryData
	}
	out := groceryReport{Section: q.Section, Revision: hex.EncodeToString(hash.Sum(nil))}
	if q.Revision != "" && q.Revision != out.Revision {
		return groceryReport{}, errGroceryChanged
	}
	g := groceries{index: map[groceryKey]*groceryGroup{}}
	seen := map[string]bool{}
	for i, recipe := range recipes {
		id := strings.ToLower(recipe.ID)
		if !groceryIdentityOK(id) || seen[id] || recipe.Slug != q.Recipes[i].Slug || recipe.Ingredients == nil {
			return groceryReport{}, errGroceryData
		}
		seen[id] = true
		if g.counts.Lines+len(recipe.Ingredients) > maxGroceryLines {
			return groceryReport{}, errGrocerySize
		}
		dish, scale := groceryScale(i+1, recipe, q.Recipes[i])
		out.Recipes = append(out.Recipes, dish)
		for j, line := range recipe.Ingredients {
			if err := g.include(line, grocerySource{i + 1, j + 1}, scale); err != nil {
				return groceryReport{}, err
			}
		}
	}
	out.Rows = g.rows(q.Section)
	out.Counts, out.Matches = g.counts, len(out.Rows)
	return out, nil
}

func planGroceries(q groceryRequest, recipes []groceryRecipe, scope string) (groceryReport, error) {
	out, err := completeGroceries(q, recipes, scope)
	if err != nil {
		return groceryReport{}, err
	}
	rows := out.Rows
	if q.Offset < 0 || q.Offset != 0 && (q.Revision == "" || q.Offset >= len(rows)) {
		return groceryReport{}, errGroceryInput
	}
	end := min(len(rows), q.Offset+groceryPageSize)
	for {
		out.Rows = rows[q.Offset:end]
		if end < len(rows) {
			out.Next = end
		}
		data, err := json.Marshal(out)
		if err != nil {
			return groceryReport{}, errGroceryData
		}
		if len(data) <= maxGroceryResultBytes {
			return out, nil
		}
		end--
		if end <= q.Offset {
			return groceryReport{}, errGrocerySize
		}
	}
}
