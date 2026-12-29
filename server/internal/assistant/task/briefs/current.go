package briefs

// continuationHops bounds how far a closed task's link follows the tasks that continue it.
const continuationHops = 8

// Current reports the task id stands for now: itself while it is open; once closed, the one open task that continues
// it down its continuation line. state says whether a to-do is known and whether it is open. The continuation map is
// copied and its lock released before state is called, so no briefs lock is held across to-do reads. "" when the id is
// unknown, has no open continuation, or more than one open continuation exists.
func (b *Book) Current(id string, state func(id string) (known, open bool)) (string, bool) {
	if known, open := state(id); !known {
		return "", false
	} else if open {
		return id, true
	}
	next := b.ContinuationMap()
	seen := map[string]bool{id: true}
	var openIDs []string
	for hop, line := 0, next[id]; hop < continuationHops && len(line) > 0; hop++ {
		var deeper []string
		for _, c := range line {
			if seen[c] {
				continue
			}
			seen[c] = true
			known, open := state(c)
			if known && open {
				openIDs = append(openIDs, c) // the one doing the work: what continues it is not looked at
			} else if known {
				deeper = append(deeper, next[c]...)
			}
		}
		line = deeper
	}
	if len(openIDs) != 1 {
		return "", false
	}
	return openIDs[0], true
}
