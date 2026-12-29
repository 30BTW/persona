package fleetinventory

import (
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

// FilterSeenByID returns copies of the seen times whose session id is in ids.
func FilterSeenByID(seen map[[2]string]time.Time, ids []string) map[[2]string]time.Time {
	out := make(map[[2]string]time.Time, len(ids))
	for k, at := range seen {
		if slices.Contains(ids, k[1]) {
			out[k] = at
		}
	}
	return out
}

// MaxUserMsgAt returns the latest LastUserMsgAt over the given engagement keys.
func MaxUserMsgAt(engagement map[[2]string]db.SessionEngagement, keys [][2]string) (last time.Time) {
	for _, k := range keys {
		if t := engagement[k].LastUserMsgAt; t.After(last) {
			last = t
		}
	}
	return last
}
