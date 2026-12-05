package settings

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/settingscatalog"
)

type catalogHost struct {
	*platformtest.FakeBase
	enabled     bool
	own, ext    []assistantwire.Setting
	extFilter   assistantwire.SettingsFilter
	extErr      error
	extRequests int
}

func (h *catalogHost) SettingsV2Enabled(context.Context) bool { return h.enabled }

func (h *catalogHost) ManagerSettings(context.Context) iter.Seq[assistantwire.Setting] {
	return slices.Values(h.own)
}

func (h *catalogHost) ListExtensionSettings(_ context.Context, f assistantwire.SettingsFilter) (assistantwire.SettingsCatalog, error) {
	h.extFilter = f
	h.extRequests++
	return settingscatalog.Filter(f, slices.Values(h.ext)), h.extErr
}

func (*catalogHost) SkipLegacySetting(key string) bool { return key == "assistant.disabled_module" }
func (*catalogHost) RunHubSetting(context.Context, assistantwire.ToolCall) proto.ToolResult {
	return proto.TextResult("hub action", false)
}

func (*catalogHost) AskSetting(context.Context, proto.Interaction) (proto.Resolution, error) {
	return proto.Resolution{}, errors.New("unexpected approval")
}

func runList(t *testing.T, h toolHost, args string) proto.ToolResult {
	t.Helper()
	return Tool(t.Context(), h, assistantwire.ToolCall{Name: ToolName, Arguments: json.RawMessage(args)}, "list", func() (proto.ToolResult, bool) {
		t.Fatal("a list entered the write dispatcher")
		return proto.ToolResult{}, false
	})
}

func TestSettingsListLegacyOutput(t *testing.T) {
	h := &catalogHost{FakeBase: platformtest.NewBase(t), own: []assistantwire.Setting{
		{Key: "assistant.notes", Title: "About me", About: "the owner's notes", Value: "a string", Actions: []string{"get", "set"}},
	}}
	var hubErr error
	h.HandleAppCalls(func(_ context.Context, app, method string, p any) (any, error) {
		raw, _ := json.Marshal(p)
		if app != assistantwire.AppSettings || method != assistantwire.SettingsList || string(raw) != "{}" {
			t.Fatalf("legacy request = %s %s %s", app, method, raw)
		}
		return assistantwire.SettingsCatalog{Settings: []assistantwire.Setting{
			{Key: "inbox.rules", Title: "Inbox rules", About: "how to sort", Actions: []string{"get"}},
			{Key: "assistant.disabled_module", Title: "Obsolete"},
		}}, hubErr
	})
	const want = "Settings you can read and (with the user's approval on the phone) change:\n" +
		"- assistant.notes (About me): the owner's notes. Actions: get, set. Value: a string.\n" +
		"- inbox.rules (Inbox rules): how to sort. Actions: get.\n" +
		"Routines and follow-ups have their own tools (schedule_routine, schedule_followup); knowledge base tags are kb_update. " +
		"Not changeable here: tokens, pairing, devices, the machines the hub reaches, permission modes."
	res := runList(t, h, `{"category":"inbox","query":{"legacy_ignored_this":true}}`)
	if res.IsError || res.Content[0].Text != want || h.extRequests != 0 {
		t.Fatalf("legacy output = %+v; extension calls = %d", res, h.extRequests)
	}
	hubErr = errors.New("hub unavailable")
	if res := runList(t, h, `{}`); !res.IsError || res.Content[0].Text != hubErr.Error() {
		t.Fatalf("legacy error = %+v", res)
	}
}

func TestSettingsV2FiltersAndIsolatesOwners(t *testing.T) {
	h := &catalogHost{FakeBase: platformtest.NewBase(t), enabled: true, own: []assistantwire.Setting{
		{Key: "assistant.notes", Title: "About me", About: "the owner's notes", Category: "future-category"},
		{Key: "assistant.timezone", Title: "Timezone", Category: "future-category"},
	}, ext: []assistantwire.Setting{
		{Key: "extension.example", About: "example extension with notes", Category: "future-category"},
		{Key: "extension.unrelated", About: "notes in a different category"},
	}}
	h.SetHello(assistantwire.Hello{Locale: string(i18n.En)})
	f := assistantwire.SettingsFilter{Category: " FUTURE-category ", Query: "NOTE"}
	hubErr := errors.New("hub connection closed")
	h.HandleAppCalls(func(_ context.Context, app, method string, p any) (any, error) {
		if app != assistantwire.AppSettings || method != assistantwire.SettingsListFiltered || p != f {
			t.Fatalf("filtered hub request = %s %s %+v", app, method, p)
		}
		// The hub's own settings as they are: the manager matches them (#23437).
		return assistantwire.SettingsCatalog{Settings: []assistantwire.Setting{
			{Key: "hub.notes", Category: "future-category"},
			{Key: "hub.unrelated", About: "notes in a different category"},
		}}, hubErr
	})
	list := func() string {
		res := runList(t, h, `{"category":" FUTURE-category ","query":"NOTE"}`)
		if res.IsError || h.extFilter != f {
			t.Fatalf("filtered output = %+v; extension filter = %+v", res, h.extFilter)
		}
		return res.Content[0].Text
	}
	partial := list()
	if !strings.Contains(partial, "assistant.notes") || !strings.Contains(partial, "extension.example") ||
		!strings.Contains(partial, "Hub settings are unavailable") || strings.Contains(partial, "assistant.timezone") ||
		strings.Contains(partial, "extension.unrelated") || strings.Contains(partial, "hub connection closed") {
		t.Fatal(partial)
	}
	hubErr, h.extErr = nil, errors.New("extension catalog unavailable")
	partial = list()
	if !strings.Contains(partial, "assistant.notes") || !strings.Contains(partial, "hub.notes") ||
		!strings.Contains(partial, "Extension settings are unavailable") || strings.Contains(partial, "extension.example") ||
		strings.Contains(partial, "hub.unrelated") {
		t.Fatal(partial)
	}
	t.Log("filtered requests reached each owner; either owner can fail independently")
	if res := runList(t, h, `{"category":42}`); !res.IsError {
		t.Fatalf("the opted-in list accepted a non-string category: %+v", res)
	}
}

func TestSettingsV2BoundedCatalog(t *testing.T) {
	h := &catalogHost{FakeBase: platformtest.NewBase(t), enabled: true}
	h.SetHello(assistantwire.Hello{Locale: string(i18n.En)})
	const lastMatch = "the phrase near the end"
	for i := range 100 {
		h.own = append(h.own, assistantwire.Setting{Key: fmt.Sprintf("assistant.entry_%03d", i),
			Title: strings.Repeat("設定", 120), About: strings.Repeat("説明", 300) + lastMatch, Value: strings.Repeat("入力", 160)})
	}
	h.HandleAppCalls(func(context.Context, string, string, any) (any, error) {
		return assistantwire.SettingsCatalog{}, nil
	})
	run := runList(t, h, `{"query":"THE PHRASE NEAR THE END"}`)
	result := run.Content[0].Text
	if run.IsError || !strings.Contains(result, "assistant.entry_000") || !strings.Contains(result, "Some results were omitted") ||
		len(result) > maxListBytes || strings.Count(result, "\n- ") > settingscatalog.MaxEntries || !utf8.ValidString(result) {
		t.Fatalf("bounded list = %d bytes, error=%t, rows=%d", len(result), run.IsError, strings.Count(result, "\n- "))
	}
	t.Logf("100 matching entries with long UTF-8 metadata: %d rows, %d bytes (cap %d)", strings.Count(result, "\n- "), len(result), maxListBytes)
}
