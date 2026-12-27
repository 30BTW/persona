package main

import (
	"context"
	"slices"
)

// Candidates are preordered by progress, saved time and opaque ID. At most
// 200 fit in the queue scan, so a fixed eight-byte path can identify every
// document in a choice without retaining a copy of the article metadata.
type completionSet struct {
	picked  [maxSessionItems]uint8
	count   int
	resumed int
	words   int64
	valid   bool
}

func (x completionSet) better(y completionSet) bool {
	if !x.valid {
		return false
	}
	if !y.valid {
		return true
	}
	if x.count != y.count {
		return x.count > y.count
	}
	if x.resumed != y.resumed {
		return x.resumed > y.resumed
	}
	if x.words != y.words {
		return x.words > y.words
	}
	return slices.Compare(x.picked[:x.count], y.picked[:y.count]) < 0
}

// best[k,cost] keeps the preferred subset of exactly k documents that
// uses that many minutes. Charge a switch only after the first document.
// Descending cardinality prevents reusing the same document in one step.
func finishPlan(ctx context.Context, q sessionRequest, docs []sessionDocument) (readingPlan, error) {
	result := readingPlan{Unused: q.Minutes, Items: []readingStep{}}
	if len(docs) == 0 {
		return result, nil
	}
	width := q.Minutes + 1
	limit := min(q.Limit, len(docs))
	best := make([]completionSet, (limit+1)*width)
	best[0].valid = true
	chosen := best[0]
	for i, item := range docs {
		if err := ctx.Err(); err != nil {
			return readingPlan{}, err
		}
		if item.minutes > q.Minutes {
			continue
		}
		for count := min(i+1, limit); count >= 1; count-- {
			cost := item.minutes
			if count > 1 {
				cost += q.Switch
			}
			for minutes := cost; minutes <= q.Minutes; minutes++ {
				previous := best[(count-1)*width+minutes-cost]
				if !previous.valid {
					continue
				}
				next := previous
				next.picked[next.count] = uint8(i)
				next.count++
				next.words += item.remaining
				if item.progress.Sign() > 0 {
					next.resumed++
				}
				slot := count*width + minutes
				if next.better(best[slot]) {
					best[slot] = next
					if next.better(chosen) {
						chosen = next
					}
				}
			}
		}
	}
	indexes := chosen.picked[:chosen.count]
	for _, i := range indexes {
		result.add(q, docs[i], false)
	}
	if q.Partial && len(result.Items) < q.Limit {
		// At most one unfinished document can consume the spare time.
		// If another whole one fit, the chosen set was not maximal.
		for i, item := range docs {
			if !slices.Contains(indexes, uint8(i)) {
				result.add(q, item, true)
				break
			}
		}
	}
	return result, ctx.Err()
}
