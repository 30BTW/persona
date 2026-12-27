package rules

import (
	"cmp"
	"slices"
)

// Seven requested meals have a very large search space even with a short
// recipe list. Count attempted assignments (including rejected ones), keep
// only one branch and the best complete path, and always disclose a cutoff.
const menuSearchBudget = 20000

type menuPath struct {
	choices                [MaxMenuSlots]*Proposal
	filled, soon, distinct int
}

func (p menuPath) better(best menuPath) bool {
	// The traversal order settles exact ties in favor of earlier slots
	// and stable recipe IDs. Never add grams to liters to score waste.
	return cmp.Or(cmp.Compare(p.filled, best.filled), cmp.Compare(p.soon, best.soon),
		cmp.Compare(p.distinct, best.distinct)) > 0
}

type menuSearch struct {
	rows     [][]Proposal
	allowed  int
	attempts int
	limited  bool
	used     map[string]Quantity
	times    map[string]int
	best     menuPath
}

func (s *menuSearch) fits(p *Proposal) bool {
	if s.times[p.RecipeID] >= s.allowed {
		return false
	}
	for _, in := range p.Ingredients {
		if s.used[in.ItemID]+in.Amount > in.Available {
			return false
		}
	}
	return true
}

func (s *menuSearch) visit(i int, path menuPath) {
	if i == len(s.rows) {
		if path.better(s.best) {
			s.best = path
		}
		return
	}
	if path.filled+len(s.rows)-i < s.best.filled {
		return
	}
	for j := range s.rows[i] {
		if s.attempts == menuSearchBudget {
			s.limited = true
			return
		}
		s.attempts++
		p := &s.rows[i][j]
		if !s.fits(p) {
			continue
		}
		next := path
		next.choices[i] = p
		next.filled++
		next.soon += p.UseSoon
		if s.times[p.RecipeID] == 0 {
			next.distinct++
		}
		s.times[p.RecipeID]++
		for _, in := range p.Ingredients {
			s.used[in.ItemID] += in.Amount
		}
		s.visit(i+1, next)
		for _, in := range p.Ingredients {
			s.used[in.ItemID] -= in.Amount
		}
		s.times[p.RecipeID]--
		if s.limited {
			return
		}
	}
	// A large meal today may prevent two smaller ones later.
	s.visit(i+1, path)
}

func (m *Menu) choose(slots []MenuSlot, rows [][]Proposal, maxPerRecipe int) {
	s := menuSearch{rows: rows, allowed: maxPerRecipe, used: map[string]Quantity{}, times: map[string]int{}}
	s.visit(0, menuPath{})
	m.SearchLimited = s.limited
	for i, slot := range slots {
		p := s.best.choices[i]
		if p == nil {
			reason := "insufficient_stock"
			switch {
			case m.Eligible == 0:
				reason = "no_eligible_recipe"
			case len(rows[i]) > 0:
				reason = "shared_stock_or_repeat_limit"
			}
			m.Gaps = append(m.Gaps, Gap{slot, reason})
			continue
		}
		for j := range p.Ingredients {
			in := &p.Ingredients[j]
			in.Available -= s.used[in.ItemID]
			in.Remaining = in.Available - in.Amount
			s.used[in.ItemID] += in.Amount
		}
		m.Proposals = append(m.Proposals, *p)
	}
}

func choices(k kitchen, holds pantryReserve, slot MenuSlot, recipes []RecipeSheet) []Proposal {
	var rows []Proposal
	for _, sheet := range recipes {
		recipe := k.recipes[sheet.RecipeID]
		p := Proposal{MenuSlot: slot, RecipeID: recipe.ID, Recipe: recipe.Title, Minutes: recipe.Minutes}
		for _, in := range sheet.Ingredients {
			item := k.items[in.ItemID]
			available, ok := holds.free(item, slot.Date)
			if !ok || available < in.Amount {
				break
			}
			if item.Expires != "" && item.Expires <= slot.Date.Add(2) {
				p.UseSoon++
			}
			p.Ingredients = append(p.Ingredients, MenuIngredient{Ingredient: in, Expires: item.Expires, Available: available})
		}
		if len(p.Ingredients) == len(sheet.Ingredients) {
			rows = append(rows, p)
		}
	}
	slices.SortFunc(rows, func(a, b Proposal) int {
		return cmp.Or(cmp.Compare(b.UseSoon, a.UseSoon), cmp.Compare(a.RecipeID, b.RecipeID))
	})
	return rows
}
