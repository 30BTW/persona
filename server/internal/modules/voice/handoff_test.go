package voice

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/i18n"
	"pgregory.net/rapid"
)

func TestVoiceSwitchDecision(t *testing.T) {
	raw, err := os.ReadFile("../../../../extensions/voice/persona-extension.json")
	if err != nil {
		t.Fatal(err)
	}
	var target struct {
		Configuration struct {
			Properties map[string]json.RawMessage `json:"properties"`
		} `json:"configuration"`
	}
	if err := json.Unmarshal(raw, &target); err != nil {
		t.Fatal(err)
	}
	accepts := func(properties map[string]json.RawMessage) func(json.RawMessage) bool {
		return func(raw json.RawMessage) bool {
			var options map[string]string
			if err := json.Unmarshal(raw, &options); err != nil {
				t.Fatal(err)
			}
			for key := range options {
				if _, ok := properties[key]; !ok {
					return false
				}
			}
			return true
		}
	}
	current := target.Configuration.Properties
	legacy := maps.Clone(current)
	delete(legacy, "chat_headers")
	delete(legacy, "chat_extra")
	for _, field := range []string{"chat_headers", "chat_extra"} {
		f := Sources{Saved: []byte(fmt.Sprintf(`{"%s":"{}"}`, field))}
		_, oldErr := Handoff(f, accepts(legacy))
		_, err := Handoff(f, accepts(current))
		if oldErr == nil || err != nil {
			t.Fatalf("lost %s on downgrade", field)
		}
	}
	for _, field := range []string{"key_command", "ssh", "key_file"} {
		f := Sources{File: true, HubJSON: []byte(fmt.Sprintf(`{"providers":[{"%s":"unread"}]}`, field))}
		if _, err := Handoff(f, accepts(current)); err == nil || !strings.Contains(i18n.Localize(err, i18n.En), field) {
			t.Fatalf("missing %s reason", field)
		}
	}
	rapid.Check(t, func(rt *rapid.T) {
		ready := rapid.Bool().Draw(rt, "own service")
		f := Sources{File: rapid.Bool().Draw(rt, "file"), Unreadable: rapid.Bool().Draw(rt, "unknown source")}
		if ready {
			f.Form, f.Key = []byte(`{"url":"wss://live.example.com/v1/live"}`), "set"
		}
		archive := rapid.Bool().Draw(rt, "archive")
		if archive {
			f.Saved = []byte(`{"archive_machine":"machine"}`)
		}
		count := rapid.IntRange(0, 4).Draw(rt, "sources")
		f.Revisions = map[string]uint64{"form": 2}
		var want []string
		for i := range count {
			name := fmt.Sprintf("source-%d", i)
			f.Services = append(f.Services, name)
			want = append(want, name)
			f.Revisions[name] = rapid.Uint64().Draw(rt, name)
		}
		f.Model = rapid.SampledFrom([]string{"", "custom/own", "gateway/live", "volc/voice", "deepseek/chat", "legacy", "missing/chat"}).Draw(rt, "selected")
		revisions := maps.Clone(f.Revisions)
		services, err := Handoff(f, accepts(current))
		block := archive || f.File || f.Unreadable || count != 0 && (!ready || f.Model != "" && f.Model != "custom/own")
		if (err != nil) != block || !block && (!maps.Equal(f.Revisions, revisions) || !slices.Equal(services, want)) {
			rt.Fatal("decision lost a reason or a service")
		}
	})
}
