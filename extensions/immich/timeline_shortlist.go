package main

import (
	"cmp"
	"slices"
	"time"
)

type timeGroup struct {
	Date      string `json:"date"`
	First     string `json:"first"`
	Last      string `json:"last"`
	Images    int    `json:"images"`
	Videos    int    `json:"videos"`
	Favorites int    `json:"favorites"`
}

type reviewPick struct {
	ID       string `json:"asset_id"`
	Kind     string `json:"type"`
	At       string `json:"captured"`
	Favorite bool   `json:"favorite"`
}

type candidateGroup struct {
	group timeGroup
	pick  capture
}

// Each burst contributes at most one candidate. Prefer already-favorited
// media, then a capture near the middle of the group. Break ties by the
// stable chronological order of the input. No visual quality is inferred.
func timeGroups(day string, rows []capture, gap int) []candidateGroup {
	var groups []candidateGroup
	for start := 0; start < len(rows); {
		end := start + 1
		for end < len(rows) && rows[end].at.Sub(rows[end-1].at) <= time.Duration(gap)*time.Minute {
			end++
		}
		segment := rows[start:end]
		first, last := segment[0], segment[len(segment)-1]
		group := timeGroup{Date: day, First: first.at.Format(time.RFC3339), Last: last.at.Format(time.RFC3339)}
		middle := first.at.Add(last.at.Sub(first.at) / 2)
		pick := first
		for _, m := range segment {
			if m.kind == "IMAGE" {
				group.Images++
			} else {
				group.Videos++
			}
			if m.favorite {
				group.Favorites++
			}
			if m.favorite && !pick.favorite || m.favorite == pick.favorite && m.at.Sub(middle).Abs() < pick.at.Sub(middle).Abs() {
				pick = m
			}
		}
		groups = append(groups, candidateGroup{group, pick})
		start = end
	}
	return groups
}

func selectTimeline(days [][]candidateGroup, limit int) []reviewPick {
	if limit == 0 || len(days) == 0 {
		return nil
	}
	// If there are fewer places than days, spread the selection across
	// the entire interval instead of returning only the first days.
	if len(days) > limit {
		chosen := make([][]candidateGroup, 0, limit)
		for i := range limit {
			at := (len(days) - 1) / 2
			if limit > 1 {
				at = (i*(len(days)-1) + (limit-1)/2) / (limit - 1)
			}
			chosen = append(chosen, days[at])
		}
		days = chosen
	}
	for _, groups := range days {
		slices.SortStableFunc(groups, func(a, b candidateGroup) int {
			if a.pick.favorite != b.pick.favorite {
				if a.pick.favorite {
					return -1
				}
				return 1
			}
			return cmp.Compare(b.group.Images+b.group.Videos, a.group.Images+a.group.Videos)
		})
	}
	var picks []capture
	for round := 0; len(picks) < limit; round++ {
		before := len(picks)
		for _, groups := range days {
			if round < len(groups) {
				picks = append(picks, groups[round].pick)
			}
			if len(picks) == limit {
				break
			}
		}
		if len(picks) == before {
			break
		}
	}
	slices.SortFunc(picks, func(a, b capture) int { return cmp.Or(a.at.Compare(b.at), cmp.Compare(a.id, b.id)) })
	out := make([]reviewPick, len(picks))
	for i, m := range picks {
		out[i] = reviewPick{ID: m.id, Kind: m.kind, At: m.at.Format(time.RFC3339), Favorite: m.favorite}
	}
	return out
}
