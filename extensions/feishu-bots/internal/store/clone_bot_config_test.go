package store

import (
	"encoding/json"
	"fmt"
	"sync"
	"testing"
)

func TestCloneBotConfigDeepCopiesMeetingRoles(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	roles := []MeetingRoleConfig{{
		ID:            "minutes",
		DisplayName:   "Minutes",
		EventTypes:    []string{"caption", "message"},
		WakeKeywords:  []string{"minutes", "notes"},
		Priority:      2,
		MinIntervalMs: 1000,
		QueueSize:     32,
	}}
	input := BotConfig{
		ID:      "clone-roles-bot",
		Name:    "Clone Roles Bot",
		Meeting: MeetingConfig{Roles: roles},
	}
	saved, err := st.UpsertBot(input)
	if err != nil {
		t.Fatal(err)
	}
	input.Meeting.Roles[0].ID = "mutated"
	input.Meeting.Roles[0].EventTypes[0] = "transcript"
	input.Meeting.Roles[0].WakeKeywords[0] = "mutated"
	input.Meeting.Roles = append(input.Meeting.Roles, MeetingRoleConfig{ID: "extra"})
	saved.Meeting.Roles[0].ID = "saved-mutated"
	saved.Meeting.Roles[0].EventTypes[0] = "transcript"
	saved.Meeting.Roles[0].WakeKeywords[0] = "saved-mutated"

	assertStoredRoles := func(stage string) {
		t.Helper()
		got, ok := st.GetBot("clone-roles-bot")
		if !ok {
			t.Fatalf("%s: stored bot missing", stage)
		}
		if len(got.Meeting.Roles) != 1 {
			t.Fatalf("%s: roles=%+v, want 1 role", stage, got.Meeting.Roles)
		}
		role := got.Meeting.Roles[0]
		if role.ID != "minutes" || role.DisplayName != "Minutes" {
			t.Fatalf("%s: role identity mutated: %+v", stage, role)
		}
		if len(role.EventTypes) != 2 || role.EventTypes[0] != "caption" || role.EventTypes[1] != "message" {
			t.Fatalf("%s: EventTypes mutated: %+v", stage, role.EventTypes)
		}
		if len(role.WakeKeywords) != 2 || role.WakeKeywords[0] != "minutes" || role.WakeKeywords[1] != "notes" {
			t.Fatalf("%s: WakeKeywords mutated: %+v", stage, role.WakeKeywords)
		}
	}
	assertStoredRoles("after input and saved mutation")

	list := st.ListBots()
	if len(list) != 1 {
		t.Fatalf("ListBots returned %d bots", len(list))
	}
	list[0].Meeting.Roles[0].ID = "bad id!"
	list[0].Meeting.Roles[0].EventTypes[0] = "transcript"
	list[0].Meeting.Roles[0].WakeKeywords[0] = "list-mutated"
	assertStoredRoles("after ListBots snapshot mutation")

	bad, ok := st.GetBot("clone-roles-bot")
	if !ok {
		t.Fatal("stored bot missing before failed validation")
	}
	bad.Meeting.Roles[0].ID = "bad id!"
	bad.Meeting.Roles[0].EventTypes[0] = "invalid"
	if _, err := st.UpsertBot(bad); err == nil {
		t.Fatal("UpsertBot accepted invalid role id")
	}
	assertStoredRoles("after failed validation")
}

func TestCloneBotConfigConcurrentSnapshotsAndUpsert(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	input := BotConfig{
		ID:   "clone-race-bot",
		Name: "Clone Race Bot",
		Meeting: MeetingConfig{Roles: []MeetingRoleConfig{{
			ID:           "minutes",
			EventTypes:   []string{"caption"},
			WakeKeywords: []string{"minutes"},
		}}},
	}
	if _, err := st.UpsertBot(input); err != nil {
		t.Fatal(err)
	}
	const iterations = 100
	var wg sync.WaitGroup
	wg.Add(3)
	go func() {
		defer wg.Done()
		for i := 0; i < iterations; i++ {
			for _, b := range st.ListBots() {
				if _, err := json.Marshal(b); err != nil {
					t.Errorf("marshal ListBots snapshot: %v", err)
				}
			}
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < iterations; i++ {
			b, ok := st.GetBot(input.ID)
			if !ok {
				t.Errorf("GetBot missing bot")
				continue
			}
			if _, err := json.Marshal(b); err != nil {
				t.Errorf("marshal GetBot snapshot: %v", err)
			}
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < iterations; i++ {
			if i%2 == 0 {
				input.Meeting.Roles[0].EventTypes[0] = "caption"
			} else {
				input.Meeting.Roles[0].EventTypes[0] = "transcript"
			}
			input.Meeting.Roles[0].WakeKeywords[0] = fmt.Sprintf("minutes-%d", i%5)
			if _, err := st.UpsertBot(input); err != nil {
				t.Errorf("UpsertBot iteration %d: %v", i, err)
			}
		}
	}()
	wg.Wait()
}
