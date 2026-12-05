package memrecall

import (
	"slices"
	"strings"
)

// UniqueQueryTerms splits tag on whitespace, lowercases each term, and removes duplicates
// while preserving first-seen order.
func UniqueQueryTerms(tag string) []string {
	var out []string
	for _, t := range strings.Fields(strings.ToLower(tag)) {
		if t != "" && !slices.Contains(out, t) {
			out = append(out, t)
		}
	}
	return out
}

// ScoreEntry counts query term hits across an entry's text, facet, tags, and categories
// without changing the existing recall scoring model.
func ScoreEntry(text, facet string, tags, categories, terms []string) (matched, subjectHits, exactSubjectHits int) {
	textLower := strings.ToLower(text)
	facetLower := strings.ToLower(facet)
	tagsLower := make([]string, len(tags))
	for i, v := range tags {
		tagsLower[i] = strings.ToLower(v)
	}
	catsLower := make([]string, len(categories))
	for i, v := range categories {
		catsLower[i] = strings.ToLower(v)
	}
	for _, term := range terms {
		inTag := false
		exactTag := false
		for _, v := range tagsLower {
			if strings.Contains(v, term) {
				inTag = true
				if v == term {
					exactTag = true
				}
			}
		}
		inFacet := facetLower != "" && strings.Contains(facetLower, term)
		inText := strings.Contains(textLower, term)
		inCat := false
		for _, v := range catsLower {
			if strings.Contains(v, term) {
				inCat = true
				break
			}
		}
		if inTag || inFacet || inText || inCat {
			matched++
			if inTag || inFacet {
				subjectHits++
			}
			if exactTag || facetLower == term {
				exactSubjectHits++
			}
		}
	}
	return matched, subjectHits, exactSubjectHits
}
