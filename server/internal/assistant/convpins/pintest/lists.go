// Package pintest builds the saved sidebar lists the assistant's integration tests start from.
//
//persona:layer testkit
package pintest

import (
	"encoding/json"

	"github.com/nwverse/persona/server/internal/assistant/convpins"
	w "github.com/nwverse/persona/server/internal/assistantwire"
)

// Pinned are the sidebar lists with these pins, from before the directions were pinned once.
func Pinned(pins ...w.ConversationPin) (s convpins.Settings) {
	s.SetPins(pins)
	return s
}

// Migrated are the sidebar lists with these pins, after the directions were pinned once.
func Migrated(pins ...w.ConversationPin) convpins.Settings {
	s := Pinned(pins...)
	s.SetMigrated(true)
	return s
}

// Listed adds chats listed with the Agents to s, as storage holds them.
func Listed(s convpins.Settings, chats ...w.ConversationPlacement) convpins.Settings {
	raw, err := json.Marshal(map[string]any{"agent_conversations": chats})
	if err == nil {
		err = json.Unmarshal(raw, &s)
	}
	if err != nil {
		panic(err)
	}
	return s
}

// Ordered are the sidebar lists in the user's manual order.
func Ordered(ids ...string) (s convpins.Settings) {
	s.SetOrder(ids)
	return s
}
