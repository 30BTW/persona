package nodekit

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestAttachBackgroundMetadataKeepsCompanionInventory(t *testing.T) {
	rows := []proto.BackgroundTask{{ID: "build"}, {ID: "preview"}}
	s := proto.Session{Background: rows}
	AttachBackgroundMetadata(&s, []proto.BackgroundTask{{ID: "preview", Daemon: true}, {ID: "rewound", Daemon: true}}, nil)
	if len(s.Background) != 2 || s.Background[0].Daemon || !s.Background[1].Daemon || rows[1].Daemon {
		t.Fatalf("joined rows %+v, cached rows %+v", s.Background, rows)
	}
}
