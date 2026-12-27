package integration_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/healthtell"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/healthhost"
)

type noticeHub struct {
	pluginTestHub
	pushed chan assistantwire.Notification
}

func (h *noticeHub) NotifyRequest(_ context.Context, r assistantwire.NotifyRequest) (assistantwire.NotifyResult, error) {
	h.pushed <- r.Notification
	return assistantwire.NotifyResult{OK: true}, nil
}

type noticeStore struct{ *platformtest.MemStore }

func (noticeStore) HealthAuthorityState(context.Context) (string, int64, error) {
	return healthhost.AuthorityLegacy, 1, nil
}
func (noticeStore) HasLegacyHealthRecords(context.Context) (bool, error) { return true, nil }

// An upgraded manager pushes the notice when it starts, once: the next start says nothing.
func TestUpgradedManagerTellsOwnerToClaimHealthOnce(t *testing.T) {
	st := noticeStore{&platformtest.MemStore{}}
	start := func() []assistantwire.Notification {
		t.Helper()
		hub := &noticeHub{pushed: make(chan assistantwire.Notification, 16)}
		s := assistant.New(assistant.Options{ID: "assistant", Hub: hub, Store: func() assistant.Store { return st }, Logf: t.Logf,
			ModulesOff: assistant.ReadModuleSwitch(t.Context(), st, t.Logf)})
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() { defer close(done); s.Run(ctx) }()
		defer func() { cancel(); <-done; s.Close() }()
		var got []assistantwire.Notification
		quiet := time.After(3 * time.Second)
		for {
			select {
			case n := <-hub.pushed:
				if n.ID != healthtell.ClaimNoticeID {
					continue
				}
				got = append(got, n)
				quiet = time.After(300 * time.Millisecond) // the rest of this start
			case <-quiet:
				return got
			}
		}
	}
	first := start()
	if len(first) != 1 {
		t.Fatalf("first start pushed %d notices", len(first))
	}
	if n := first[0]; n.Kind != assistantwire.NotifyPush || n.GateClass != assistantwire.PushGateSubscribed || n.Link != healthtell.ClaimNoticeLink() ||
		n.Title == "" || !strings.Contains(n.Body, "Health") {
		t.Fatalf("notice = %+v", n)
	}
	var sw db.ModuleSwitch
	if _, err := st.Setting(t.Context(), db.ModulesSettingKey, &sw); err != nil || len(sw.Enabled) != 0 {
		t.Fatalf("telling changed the module switch: %+v %v", sw, err)
	}
	if again := start(); len(again) != 0 {
		t.Fatalf("the next start pushed %+v", again)
	}
}
