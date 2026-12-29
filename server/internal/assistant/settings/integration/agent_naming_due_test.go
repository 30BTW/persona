package integration_test

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/agentnaming"
	"github.com/nwverse/persona/server/internal/proto"
)

// TestAgentNameDue moved out of the assistant root unchanged in cases and assertions.
func TestAgentNameDue(t *testing.T) {
	now := time.Now()
	c := proto.Session{SessionID: "s1", Title: "Claude Code", TitleSource: proto.TitleSourcePrompt, Status: proto.StatusWorking, UpdatedAt: now}
	c.SetOutputTokens(100)
	if !agentnaming.Due((assistant.Settings{}).Naming.Prefs(), agentnaming.Record{}, c, now) {
		t.Fatal("fresh defaults must correct a placeholder")
	}
	r := agentnaming.Record{Changes: 1, NamedAt: now.Add(-25 * time.Hour), NamedOutput: 90}
	if agentnaming.Due((assistant.Settings{}).Naming.Prefs(), r, c, now) {
		t.Fatal("default one change was exceeded")
	}
	max, interval := 3, 24
	var v assistant.Settings
	v.Naming.Limit(max, interval)
	if !agentnaming.Due(v.Naming.Prefs(), r, c, now) {
		t.Fatal("active output did not qualify for daily refresh")
	}
	good := c
	good.Title = "Fix export"
	r.Changes = 0
	if !agentnaming.Due(v.Naming.Prefs(), r, good, now) {
		t.Fatal("periodic opt-in must refresh an existing meaningful name too")
	}
	r.Changes = 1
	for _, mutate := range []func(*assistant.Settings, *agentnaming.Record, *proto.Session){
		func(v *assistant.Settings, r *agentnaming.Record, c *proto.Session) {
			v.Naming.Turn(false)
		},
		func(v *assistant.Settings, r *agentnaming.Record, c *proto.Session) { r.Changes = 3 },
		func(v *assistant.Settings, r *agentnaming.Record, c *proto.Session) { c.SetOutputTokens(r.NamedOutput) },
		func(v *assistant.Settings, r *agentnaming.Record, c *proto.Session) { c.Status = proto.StatusIdle },
		func(v *assistant.Settings, r *agentnaming.Record, c *proto.Session) {
			c.UpdatedAt = now.Add(-time.Hour)
		},
		func(v *assistant.Settings, r *agentnaming.Record, c *proto.Session) { r.NamedAt = now.Add(-time.Hour) },
		func(v *assistant.Settings, r *agentnaming.Record, c *proto.Session) { r.Manual = true },
		func(v *assistant.Settings, r *agentnaming.Record, c *proto.Session) { c.TitleManual = true },
		func(v *assistant.Settings, r *agentnaming.Record, c *proto.Session) {
			c.TitleSource = proto.TitleSourceManual
		},
		func(v *assistant.Settings, r *agentnaming.Record, c *proto.Session) {
			c.TitleSource = proto.TitleSourceUnknown
		},
		func(v *assistant.Settings, r *agentnaming.Record, c *proto.Session) { c.Assistant = true },
		func(v *assistant.Settings, r *agentnaming.Record, c *proto.Session) { c.Archived = true },
		func(v *assistant.Settings, r *agentnaming.Record, c *proto.Session) {
			r.NextAttempt = now.Add(time.Hour)
		},
		func(v *assistant.Settings, r *agentnaming.Record, c *proto.Session) {
			r.Failures = agentnaming.FailureLimit
		},
	} {
		vv, rr, cc := v, r, c
		mutate(&vv, &rr, &cc)
		if agentnaming.Due(vv.Naming.Prefs(), rr, cc, now) {
			t.Errorf("ineligible state accepted: %+v %+v %+v", vv, rr, cc)
		}
	}
	if agentnaming.Key("a/b", "c") == agentnaming.Key("a", "b/c") {
		t.Fatal("opaque session keys collide")
	}
}
