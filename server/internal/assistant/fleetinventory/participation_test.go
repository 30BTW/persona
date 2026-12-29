package fleetinventory

import (
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

// Session ids can be long (UUIDs / provider ids); filtering and max must preserve the full key.
func TestParticipationHelpersKeepFullIDs(t *testing.T) {
	id := "sess_" + strings.Repeat("a", 120) + "_tail"
	other := "sess_short"
	seen := map[[2]string]time.Time{
		[2]string{"mac", id}:    time.Unix(100, 0),
		[2]string{"mac", other}: time.Unix(50, 0),
	}
	got := FilterSeenByID(seen, []string{id})
	if _, ok := got[[2]string{"mac", id}]; !ok {
		t.Fatalf("long id was shortened or dropped: %+v", got)
	}
	if _, ok := got[[2]string{"mac", other}]; ok {
		t.Fatal("filtered out id still present")
	}

	eng := map[[2]string]db.SessionEngagement{
		[2]string{"mac", id}: {LastUserMsgAt: time.Unix(200, 0)},
	}
	max := MaxUserMsgAt(eng, [][2]string{[2]string{"mac", id}, [2]string{"mac", "missing"}})
	if !max.Equal(time.Unix(200, 0)) {
		t.Fatalf("max = %v", max)
	}
}
