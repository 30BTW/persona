package weeklyreview

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modapi"
)

// settingKey is the module's persona_settings key; the core keeps what is stored under it (Settings.WeeklyReview).
const settingKey = "assistant.weekly_review"

// defaultSettings are the settings while nothing is stored: not prepared on its own (the owner turns it on), Friday
// 17:00 in the owner's zone, every source (health is never one), and a booked meeting rings (#19127: booking the time
// is the owner's consent to the call).
func defaultSettings() assistantwire.WeeklyReviewSettings {
	return assistantwire.WeeklyReviewSettings{
		Enabled: false, Weekday: 5, Time: "17:00",
		Sources: assistantwire.WeeklyReviewSettingsSources{
			Todos: true, Assistant: true, Conversations: true, Agents: true, Chats: true, Knowledge: true,
		},
		Call: assistantwire.WeeklyReviewCallModeRing,
	}
}

// settingsOf is the settings in force for what is stored: the defaults when nothing is, or when what is stored no
// longer reads (a value an older or newer module wrote that this one refuses). A source an older module did not know
// is on, as by default.
func settingsOf(stored json.RawMessage) assistantwire.WeeklyReviewSettings {
	if len(stored) == 0 {
		return defaultSettings()
	}
	v, err := parseSettings(stored, defaultSettings())
	if err != nil {
		return defaultSettings()
	}
	return v
}

// parseSettings reads a whole settings object: enabled, weekday, time and sources, and call when it is there, nothing
// else, each within its range. Within sources a switch this module does not know is ignored (a newer client's), and
// one left out keeps its value in base (an older client's, which knows fewer); so does a call left out (an older
// client, or a value stored as ring, storedSettings).
func parseSettings(raw json.RawMessage, base assistantwire.WeeklyReviewSettings) (assistantwire.WeeklyReviewSettings, error) {
	var v assistantwire.WeeklyReviewSettings
	if err := strictFields(raw, []string{"enabled", "weekday", "time", "sources"}, "call"); err != nil {
		return v, err
	}
	var top struct {
		Enabled *bool                      `json:"enabled"`
		Weekday int                        `json:"weekday"`
		Time    string                     `json:"time"`
		Sources map[string]json.RawMessage `json:"sources"`
		Call    json.RawMessage            `json:"call"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&top); err != nil {
		return v, err
	}
	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return v, errors.New("unexpected trailing JSON value")
	}
	if top.Enabled == nil {
		return v, errors.New("enabled must be true or false")
	}
	if top.Sources == nil {
		return v, errors.New("sources must be an object")
	}
	v.Enabled, v.Weekday, v.Time, v.Sources, v.Call = *top.Enabled, top.Weekday, top.Time, base.Sources, base.Call
	if top.Call != nil {
		var mode *assistantwire.WeeklyReviewCallMode
		if err := json.Unmarshal(top.Call, &mode); err != nil || mode == nil || !mode.Valid() {
			return v, errors.New(`call must be "ring" or "notify"`)
		}
		v.Call = *mode
	}
	if v.Call == "" {
		v.Call = assistantwire.WeeklyReviewCallModeRing
	}
	for name, on := range map[string]*bool{
		"todos": &v.Sources.Todos, "assistant": &v.Sources.Assistant, "conversations": &v.Sources.Conversations,
		"agents": &v.Sources.Agents, "chats": &v.Sources.Chats, "knowledge": &v.Sources.Knowledge,
	} {
		raw, ok := top.Sources[name]
		if !ok {
			continue
		}
		var flag *bool
		if err := json.Unmarshal(raw, &flag); err != nil || flag == nil {
			return v, fmt.Errorf("sources.%s must be true or false", name)
		}
		*on = *flag
	}
	if v.Weekday < 1 || v.Weekday > 7 {
		return v, errors.New("weekday must be 1 (Monday) to 7 (Sunday)")
	}
	if _, ok := clockOf(v.Time); !ok {
		return v, errors.New(`time must be "HH:MM", 00:00 to 23:59`)
	}
	return v, nil
}

// strictFields refuses anything but an object with every required field and nothing but those and the optional ones.
func strictFields(raw json.RawMessage, required []string, optional ...string) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil || fields == nil {
		return errors.New("must be an object with " + strings.Join(required, ", "))
	}
	for _, n := range required {
		if _, ok := fields[n]; !ok {
			return errors.New(n + " is missing")
		}
	}
	for n := range fields {
		if !slices.Contains(required, n) && !slices.Contains(optional, n) {
			return errors.New("only " + strings.Join(append(slices.Clone(required), optional...), ", ") + " are allowed")
		}
	}
	return nil
}

// storedSettings is v as it is kept: a call that rings (the default) is left out, so a module from before #19127,
// which refuses a field it does not know, still reads the rest after a rollback.
func storedSettings(v assistantwire.WeeklyReviewSettings) json.RawMessage {
	if v.Call == assistantwire.WeeklyReviewCallModeRing {
		v.Call = ""
	}
	raw, _ := json.Marshal(v) // a struct of plain fields: never fails
	return raw
}

// clockOf reads "HH:MM" as minutes after midnight.
func clockOf(s string) (int, bool) {
	t, err := time.Parse("15:04", s)
	if err != nil || len(s) != 5 {
		return 0, false
	}
	return t.Hour()*60 + t.Minute(), true
}

// settingValue is modapi.Setting.Value: the settings in force, as persona_settings shows them.
func settingValue(stored json.RawMessage) json.RawMessage {
	raw, _ := json.Marshal(settingsOf(stored)) // a struct of plain fields: never fails
	return raw
}

// settingCheck is modapi.Setting.Check: a proposed value to store (nil for null, back to the defaults).
func settingCheck(proposed json.RawMessage) (json.RawMessage, error) {
	if len(bytes.TrimSpace(proposed)) == 0 || string(bytes.TrimSpace(proposed)) == "null" {
		return nil, nil
	}
	v, err := parseSettings(proposed, defaultSettings())
	if err != nil {
		return nil, err
	}
	return storedSettings(v), nil
}

// settingDescribe words the setting for the approval card in lang, through prompts (the host's catalog): on or off,
// the weekday and time, the sources and the meeting's call.
func settingDescribe(prompts modapi.PromptPort) func(json.RawMessage, string) string {
	return func(value json.RawMessage, lang string) string {
		say := func(key string) string { return prompts.Translate(lang, "assistant-settings_tool."+key, nil) }
		v := settingsOf(value)
		state := say("weekly_review_off")
		if v.Enabled {
			state = say("weekly_review_on")
		}
		weekdays := [...]string{"weekly_review_weekday_0", "weekly_review_weekday_1", "weekly_review_weekday_2",
			"weekly_review_weekday_3", "weekly_review_weekday_4", "weekly_review_weekday_5", "weekly_review_weekday_6"}
		var sources []string
		for _, src := range []struct {
			key string
			on  bool
		}{
			{"weekly_review_source_todos", v.Sources.Todos}, {"weekly_review_source_assistant", v.Sources.Assistant},
			{"weekly_review_source_conversations", v.Sources.Conversations}, {"weekly_review_source_agents", v.Sources.Agents},
			{"weekly_review_source_chats", v.Sources.Chats}, {"weekly_review_source_knowledge", v.Sources.Knowledge},
		} {
			if src.on {
				sources = append(sources, say(src.key))
			}
		}
		if len(sources) == 0 {
			sources = []string{say("weekly_review_source_none")}
		}
		call := string(v.Call)
		switch v.Call {
		case assistantwire.WeeklyReviewCallModeRing:
			call = say("weekly_review_call_ring")
		case assistantwire.WeeklyReviewCallModeNotify:
			call = say("weekly_review_call_notify")
		}
		return prompts.Translate(lang, "assistant-settings_tool.weekly_review_line", map[string]any{
			"state": state, "weekday": say(weekdays[v.Weekday%7]), "time": v.Time, "sources": strings.Join(sources, "+"), "call": call})
	}
}
