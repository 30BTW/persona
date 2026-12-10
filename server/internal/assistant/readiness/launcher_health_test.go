package readiness

import (
	"context"
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/proto"
)

// A managed provider whose setting cannot be read is not a launcher that was deleted: a message must not be refused as
// launcher_missing on a failed read (#4437).
func TestUnreadableProviderListIsNotALauncherDeletion(t *testing.T) {
	st := &platformtest.MemStore{}
	f := newFakeHubRD1().withMachine()
	f.launcherList = []proto.Launcher{{Name: "work"}}
	s := newServiceOnRD1(t, f, st)
	ctx := context.Background()
	if err := s.host.Models().PutSetting(ctx, models.LaunchersManagedKey, []models.StoredLauncher{{Name: "gw", BaseURL: "http://127.0.0.1:1", Model: "m"}}); err != nil {
		t.Fatal(err)
	}
	if _, state := s.readinessLauncher(ctx, "server", "gw"); state != launcherThere {
		t.Fatalf("a configured managed launcher is not seen: %d", state)
	}
	st.FailKey(models.LaunchersManagedKey, errors.New("database is restarting"))
	if _, state := s.readinessLauncher(ctx, "server", "gw"); state != launcherUnknownHere {
		t.Fatalf("an unreadable provider list was read as a deletion: %d", state)
	}
}
