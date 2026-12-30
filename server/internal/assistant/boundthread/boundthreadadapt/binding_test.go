package boundthreadadapt_test

import (
	"reflect"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/boundthread"
	"github.com/nwverse/persona/server/internal/assistant/boundthread/boundthreadadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extwire"
)

func TestPresentPreservesVerifiedSpace(t *testing.T) {
	root := assistantwire.SessionRef{MachineID: "machine", SessionID: "root"}
	ref := extwire.UIConversationRef{Machine: "machine", Session: "root"}
	for _, test := range []struct {
		status   boundthread.Status
		root     *assistantwire.SessionRef
		wireRef  *extwire.UIConversationRef
		revision int64
	}{
		{boundthread.StatusUnbound(), nil, nil, 0},
		{boundthread.StatusInvalidated(), nil, nil, 2},
		{boundthread.StatusActive(), &root, &ref, 3},
		{boundthread.StatusArchived(), &root, &ref, 3},
	} {
		t.Run(test.status.Wire(), func(t *testing.T) {
			for _, space := range []string{"", "reading-room"} {
				body := boundthreadadapt.Present(test.status, test.root, test.revision, space)
				if string(body.Status) != test.status.Wire() || body.Revision != test.revision || string(body.SpaceID) != space {
					t.Errorf("space %q: unexpected binding %+v", space, body)
				}
				if !reflect.DeepEqual(body.Conversation, test.wireRef) {
					t.Errorf("space %q: unexpected conversation %v", space, body.Conversation)
				}
			}
		})
	}
}
