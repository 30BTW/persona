package decisionformat

import (
	"encoding/json"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/i18n"
	"pgregory.net/rapid"
)

func TestCardActionsNumberedChoicesPreserveOriginalLabels(t *testing.T) {
	options := []assistantwire.TodoDecisionOption{
		{Label: "Proceed with the proposed schedule after confirming the dependency"},
		{Label: "Keep the schedule open while the team checks the remaining dependency"},
		{Label: "Move the target date after everyone reviews the downstream changes"},
		{Label: "Ask the reviewer for an updated estimate before choosing a date"},
	}
	for _, tc := range []struct {
		lang   i18n.Lang
		prefix string
	}{
		{i18n.En, "Option "},
		{i18n.ZhHans, "选项 "},
		{i18n.Ja, "選択肢 "},
	} {
		t.Run(string(tc.lang), func(t *testing.T) {
			const todoID = "example-todo"
			actions := CardActions(tc.lang, todoID, options[0].Label, options, []string{"decide_yourself"})
			if len(actions) != 4 || actions[0]["type"] != botcard.Primary || actions[3]["tag"] != "overflow" {
				t.Fatalf("want a recommendation, two choice buttons and overflow, got %v", actions)
			}
			for i, option := range options[1:] {
				button := actions[i+1]
				value := button["behaviors"].([]any)[0].(map[string]any)["value"]
				event := map[string]any{"tag": button["tag"], "value": value}
				caption := button["text"]
				if button["tag"] == "overflow" {
					item := button["options"].([]any)[0].(map[string]any)
					caption, event["option"] = item["text"], item["value"]
				}
				if got, want := caption.(assistantwire.BotCardText).Content, tc.prefix+strconv.Itoa(i+2); got != want {
					t.Errorf("caption = %q, want %q", got, want)
				}
				raw, err := json.Marshal(map[string]any{"action": event})
				if err != nil {
					t.Fatal(err)
				}
				var callback botcard.CardAction
				if err := json.Unmarshal(raw, &callback); err != nil {
					t.Fatal(err)
				}
				if callback.Str("a") != "accept" || callback.Str("id") != todoID || callback.Str("opt") != option.Label {
					t.Errorf("callback = %v, want accept for %q", callback.Action.Value, option.Label)
				}
			}
		})
	}
}

func writableOfferFixture() *assistantwire.TodoExecutionPermission {
	return &assistantwire.TodoExecutionPermission{
		Mode:         "default",
		Source:       "device",
		Revision:     "rev-1",
		Workspace:    "/code/app",
		AllowedModes: []string{"default"},
	}
}

func buttonBehaviorType(b botcard.Button) string {
	if len(b) == 0 {
		return ""
	}
	bs, ok := b["behaviors"].([]any)
	if !ok || len(bs) == 0 {
		return ""
	}
	m, _ := bs[0].(map[string]any)
	t, _ := m["type"].(string)
	return t
}

func buttonOpenURL(b botcard.Button) string {
	bs, ok := b["behaviors"].([]any)
	if !ok || len(bs) == 0 {
		return ""
	}
	m, _ := bs[0].(map[string]any)
	u, _ := m["default_url"].(string)
	return u
}

func buttonCallbackValue(b botcard.Button) map[string]any {
	bs, ok := b["behaviors"].([]any)
	if !ok || len(bs) == 0 {
		return nil
	}
	m, _ := bs[0].(map[string]any)
	v, _ := m["value"].(map[string]any)
	return v
}

func TestCardActionsWritableChoicesOpenInApp(t *testing.T) {
	const todoID = "todo-35967"
	const appURL = "https://hub.example/todos/todo-35967"

	buildCardJSON := func(t *testing.T, actions []botcard.Button, note string) string {
		t.Helper()
		c := botcard.NewCard("Decision", botcard.Orange, "")
		c.Buttons(actions...)
		if note != "" {
			c.Note(note)
		}
		js := c.JSON()
		if err := botcard.ValidateOverflowActions(js); err != nil {
			t.Fatalf("ValidateOverflowActions failed on real rendered card: %v\n%s", err, js)
		}
		return js
	}

	t.Run("recommended writable option with public URL renders one primary open_url button and no OK hint", func(t *testing.T) {
		options := []assistantwire.TodoDecisionOption{
			{Label: "Apply writable fix", GrantsExecute: true, ExecutionPermission: writableOfferFixture()},
			{Label: "Keep reading only"},
			{Label: "Pause for later"},
		}
		if got := DecisionHintKey(options[0].Label, options); got != "" {
			t.Fatalf("DecisionHintKey = %q, want empty (no Reply OK hint)", got)
		}
		for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
			actions, note, usedAppURL := CardActionsWithAppLink(lang, todoID, options[0].Label, options, []string{"decide_yourself"}, appURL)
			if note != "" || !usedAppURL {
				t.Fatalf("%s: note=%q usedAppURL=%v, want empty note and usedAppURL=true", lang, note, usedAppURL)
			}
			js := buildCardJSON(t, actions, note)
			if strings.Contains(js, options[0].Label) {
				t.Fatalf("%s: writable recommendation label leaked into card callbacks: %s", lang, js)
			}
			if len(actions) != 4 {
				t.Fatalf("%s: len(actions) = %d, want 4", lang, len(actions))
			}
			if actions[0]["type"] != botcard.Primary || buttonBehaviorType(actions[0]) != "open_url" || buttonOpenURL(actions[0]) != appURL {
				t.Fatalf("%s: recommended button = %v, want primary open_url to %s", lang, actions[0], appURL)
			}
			if v := buttonCallbackValue(actions[1]); v["opt"] != options[1].Label {
				t.Fatalf("%s: option 2 callback = %v, want %q", lang, v, options[1].Label)
			}
			if v := buttonCallbackValue(actions[2]); v["opt"] != options[2].Label {
				t.Fatalf("%s: option 3 callback = %v, want %q", lang, v, options[2].Label)
			}
			if actions[3]["tag"] != "overflow" {
				t.Fatalf("%s: last action = %v, want overflow", lang, actions[3])
			}
		}
	})

	t.Run("recommended writable option without public URL renders no button and everyday trilingual note", func(t *testing.T) {
		options := []assistantwire.TodoDecisionOption{
			{Label: "Apply writable fix", GrantsExecute: true, ExecutionPermission: writableOfferFixture()},
			{Label: "Keep reading only"},
		}
		for _, tc := range []struct {
			lang      i18n.Lang
			wantParts []string
			ban       []string
		}{
			{i18n.En, []string{"1", "edit files", "Persona app"}, []string{"Writable execution", "execution mode"}},
			{i18n.ZhHans, []string{"1", "修改文件", "Persona App"}, []string{"可写执行", "执行模式"}},
			{i18n.Ja, []string{"1", "編集", "Personaアプリ", "ToDo"}, []string{"Persona アプリ", " ToDo "}},
		} {
			actions, note, usedAppURL := CardActionsWithAppLink(tc.lang, todoID, options[0].Label, options, []string{"decide_yourself"}, "")
			if usedAppURL {
				t.Fatalf("%s: usedAppURL=true without public URL", tc.lang)
			}
			for _, part := range tc.wantParts {
				if !strings.Contains(note, part) {
					t.Fatalf("%s: note = %q, missing %q", tc.lang, note, part)
				}
			}
			for _, bad := range tc.ban {
				if strings.Contains(note, bad) {
					t.Fatalf("%s: note = %q, contains %q", tc.lang, note, bad)
				}
			}
			js := buildCardJSON(t, actions, note)
			if strings.Contains(js, options[0].Label) {
				t.Fatalf("%s: writable recommendation leaked into callbacks: %s", tc.lang, js)
			}
			if v := buttonCallbackValue(actions[0]); v["opt"] != options[1].Label {
				t.Fatalf("%s: non-writable option 2 missing callback button: %v", tc.lang, actions[0])
			}
		}
	})

	t.Run("multiple writable options emit at most one app link button plus locale-separated note", func(t *testing.T) {
		options := []assistantwire.TodoDecisionOption{
			{Label: "Keep reading only"},
			{Label: "Apply fix on box", GrantsExecute: true, ExecutionPermission: writableOfferFixture()},
			{Label: "Pause for later"},
			{Label: "Apply full fix on server", GrantsExecute: true, ExecutionPermission: writableOfferFixture()},
		}
		for _, tc := range []struct {
			lang    i18n.Lang
			wantSep string
		}{
			{i18n.En, "2, 4"},
			{i18n.ZhHans, "2、4"},
			{i18n.Ja, "2、4"},
		} {
			actions, note, usedAppURL := CardActionsWithAppLink(tc.lang, todoID, options[0].Label, options, []string{"decide_yourself"}, appURL)
			if !usedAppURL || !strings.Contains(note, tc.wantSep) {
				t.Fatalf("%s: usedAppURL=%v note=%q, want usedAppURL=true and %q", tc.lang, usedAppURL, note, tc.wantSep)
			}
			js := buildCardJSON(t, actions, note)
			if strings.Contains(js, options[1].Label) || strings.Contains(js, options[3].Label) {
				t.Fatalf("%s: writable option labels leaked into callback payloads: %s", tc.lang, js)
			}
			openCount := 0
			for _, a := range actions {
				if buttonBehaviorType(a) == "open_url" && buttonOpenURL(a) == appURL {
					openCount++
				}
				if a["tag"] == "overflow" {
					opts := a["options"].([]any)
					if len(opts) != 1 {
						t.Fatalf("%s: overflow options = %v, want only decide_yourself", tc.lang, opts)
					}
				}
			}
			if openCount != 1 {
				t.Fatalf("%s: openCount=%d, want exactly 1 deduplicated open_url button", tc.lang, openCount)
			}
		}

		noURLActions, noURLNote, used := CardActionsWithAppLink(i18n.En, todoID, options[0].Label, options, []string{"decide_yourself"}, "")
		if used || !strings.Contains(noURLNote, "2, 4") {
			t.Fatalf("noURL used=%v note=%q, want false and '2, 4'", used, noURLNote)
		}
		noURLJS := buildCardJSON(t, noURLActions, noURLNote)
		if strings.Contains(noURLJS, options[1].Label) || strings.Contains(noURLJS, options[3].Label) {
			t.Fatalf("writable option labels leaked into no-URL callbacks: %s", noURLJS)
		}
	})

	t.Run("grants_execute with nil ExecutionPermission still requires in-app confirmation", func(t *testing.T) {
		options := []assistantwire.TodoDecisionOption{
			{Label: "Proceed", GrantsExecute: true, ExecutionPermission: nil},
			{Label: "Hold"},
		}
		actions, note, used := CardActionsWithAppLink(i18n.En, todoID, options[0].Label, options, nil, "")
		if used || !strings.Contains(note, "1") {
			t.Fatalf("expected in-app note for nil-offer GrantsExecute option, got used=%v note=%q", used, note)
		}
		if buttonBehaviorType(actions[0]) != "callback" || buttonCallbackValue(actions[0])["opt"] != "Hold" {
			t.Fatalf("expected only non-writable Hold callback button, got %v", actions)
		}
		buildCardJSON(t, actions, note)
	})

	t.Run("RoundMatchesAskedAt compares parsed time equality and rejects invalid input", func(t *testing.T) {
		round := time.Date(2026, 12, 31, 3, 0, 0, 123456789, time.UTC)
		if !RoundMatchesAskedAt(round.Format(time.RFC3339Nano), round) {
			t.Fatal("exact RFC3339Nano round did not match")
		}
		plusTwo := round.In(time.FixedZone("UTC+2", 2*3600)).Format(time.RFC3339Nano)
		if !RoundMatchesAskedAt(plusTwo, round) {
			t.Fatalf("equivalent timezone offset %q did not match %v", plusTwo, round)
		}
		if RoundMatchesAskedAt(round.Add(time.Nanosecond).Format(time.RFC3339Nano), round) {
			t.Fatal("different timestamp unexpectedly matched")
		}
		if RoundMatchesAskedAt("not-a-time", round) || RoundMatchesAskedAt("", round) {
			t.Fatal("invalid or empty timestamp unexpectedly matched")
		}
	})

	t.Run("japanese single non-recommended option uses no space before number and whitespace recommend matches", func(t *testing.T) {
		options := []assistantwire.TodoDecisionOption{
			{Label: "Keep reading only"},
			{Label: "Apply fix", GrantsExecute: true},
		}
		actions, note, used := CardActionsWithAppLink(i18n.Ja, todoID, "  Keep reading only  ", options, nil, appURL)
		if !used || note != "" {
			t.Fatalf("used=%v note=%q, want used=true and empty note", used, note)
		}
		js := buildCardJSON(t, actions, note)
		if !strings.Contains(js, "選択肢2（アプリ）") || strings.Contains(js, "選択肢 2（アプリ）") {
			t.Fatalf("ja button label spacing wrong: %s", js)
		}
		if !RecommendNeedsInAppConfirm("  Apply fix  ", options) {
			t.Fatal("RecommendNeedsInAppConfirm failed to trim whitespace")
		}
		if got := DecisionHintKey("  Apply fix  ", options); got != "" {
			t.Fatalf("DecisionHintKey with padded writable recommend = %q, want empty", got)
		}
	})

	t.Run("ValidateOverflowActions negative control rejects url inside overflow option", func(t *testing.T) {
		bad := `{"schema":"2.0","body":{"elements":[{"tag":"overflow","options":[{"text":{"tag":"plain_text","content":"Bad"},"url":"https://hub.example/bad"}],"behaviors":[{"type":"callback","value":{"a":"accept"}}]}]}}`
		if err := botcard.ValidateOverflowActions(bad); err == nil {
			t.Fatal("ValidateOverflowActions accepted invalid overflow option with url")
		}
	})

	t.Run("rapid property invariants across arbitrary options, GrantsExecute, recommend, and URLs", func(t *testing.T) {
		rapid.Check(t, func(rt *rapid.T) {
			n := rapid.IntRange(1, 6).Draw(rt, "n")
			options := make([]assistantwire.TodoDecisionOption, n)
			writable := make(map[string]bool)
			for i := range n {
				label := "opt_" + strconv.Itoa(i)
				grants := rapid.Bool().Draw(rt, "grants_"+strconv.Itoa(i))
				options[i] = assistantwire.TodoDecisionOption{Label: label, GrantsExecute: grants}
				if grants {
					writable[label] = true
				}
			}
			recIdx := rapid.IntRange(-1, n-1).Draw(rt, "recIdx")
			recommend := ""
			if recIdx >= 0 {
				recommend = options[recIdx].Label
				if rapid.Bool().Draw(rt, "padRec") {
					recommend = "  " + recommend + " "
				}
			}
			rawURL := rapid.SampledFrom([]string{"", "not-a-url", "javascript:alert(1)", appURL}).Draw(rt, "appURL")
			lang := rapid.SampledFrom([]i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja}).Draw(rt, "lang")
			actions, note, used := CardActionsWithAppLink(lang, todoID, recommend, options, []string{"decide_yourself"}, rawURL)

			c := botcard.NewCard("Decision", botcard.Orange, "")
			c.Buttons(actions...)
			if note != "" {
				c.Note(note)
			}
			js := c.JSON()
			if err := botcard.ValidateOverflowActions(js); err != nil {
				rt.Fatalf("ValidateOverflowActions failed: %v", err)
			}

			openCount := 0
			for _, a := range actions {
				if len(a) == 0 {
					continue
				}
				if buttonBehaviorType(a) == "open_url" && buttonOpenURL(a) == appURL {
					openCount++
				}
				if a["tag"] == "overflow" {
					opts, _ := a["options"].([]any)
					for _, rawOpt := range opts {
						m, _ := rawOpt.(map[string]any)
						qStr, _ := m["value"].(string)
						vals, _ := url.ParseQuery(qStr)
						if opt := vals.Get("opt"); writable[opt] {
							rt.Fatalf("writable option %q leaked into overflow menu: %s", opt, js)
						}
					}
				} else if v := buttonCallbackValue(a); v != nil {
					if opt, ok := v["opt"].(string); ok && writable[opt] {
						rt.Fatalf("writable option %q leaked into callback button: %s", opt, js)
					}
					if v["a"] == "accept" && v["opt"] == nil && RecommendNeedsInAppConfirm(recommend, options) {
						rt.Fatalf("doomed recommendation accept button emitted for %q: %s", recommend, js)
					}
				}
			}
			if openCount > 1 {
				rt.Fatalf("emitted %d duplicate open_url buttons for %s", openCount, appURL)
			}
			if used != (openCount == 1) {
				rt.Fatalf("usedAppURL=%v mismatched openCount=%d", used, openCount)
			}
			if RecommendNeedsInAppConfirm(recommend, options) && DecisionHintKey(recommend, options) == "assistant-reports.verdict_decide_hint" {
				rt.Fatalf("DecisionHintKey emitted Reply OK hint for writable recommend %q", recommend)
			}
		})
	})

	t.Run("BatchIneligibleReasonKey prioritizes GrantsExecute over irreversible and visible_to_others", func(t *testing.T) {
		writableOpts := []assistantwire.TodoDecisionOption{
			{Label: "Allow", GrantsExecute: true},
			{Label: "Hold"},
		}
		for _, why := range []string{"irreversible", "visible_to_others", "only_owner_knows", "acceptance", "priority"} {
			got := BatchIneligibleReasonKey(why, "Allow", writableOpts, true, true, true)
			if got != "assistant-reports.execution_confirm_in_app" {
				t.Fatalf("why=%q writable recommend: got %q, want execution_confirm_in_app", why, got)
			}
		}
		nonWritable := []assistantwire.TodoDecisionOption{{Label: "Allow"}, {Label: "Hold"}}
		if got := BatchIneligibleReasonKey("irreversible", "Allow", nonWritable, true, false, false); got != "assistant-reports.batch_reason_irreversible" {
			t.Fatalf("non-writable irreversible = %q", got)
		}
		if got := BatchIneligibleReasonKey("visible_to_others", "Allow", nonWritable, true, false, false); got != "assistant-reports.batch_reason_visible" {
			t.Fatalf("non-writable visible_to_others = %q", got)
		}
	})

	t.Run("ReplyMatchesInAppOption catches letters, numbers, and labels while keeping free text unaffected", func(t *testing.T) {
		options := []assistantwire.TodoDecisionOption{
			{Label: "Keep reading only"},
			{Label: "Apply fix on server", GrantsExecute: true},
		}
		for _, match := range []string{"B", "b", "B.", "2", "2.", "Apply fix on server", "  Apply fix on server. "} {
			if !ReplyMatchesInAppOption(match, options) {
				t.Fatalf("ReplyMatchesInAppOption(%q) = false, want true", match)
			}
		}
		for _, nonMatch := range []string{"A", "1", "Keep reading only", "Let's check staging in 2 hours", "B looks risky, let's wait"} {
			if ReplyMatchesInAppOption(nonMatch, options) {
				t.Fatalf("ReplyMatchesInAppOption(%q) = true, want false", nonMatch)
			}
		}
	})

	t.Run("BatchOutcomeToast returns exact in-app message when all items fail for writable confirmation and already_handled when all stale", func(t *testing.T) {
		confirmMsg := i18n.T(i18n.En, "assistant-reports.execution_confirm_in_app")
		alreadyHandled := i18n.T(i18n.En, "assistant-feishu_cards.already_handled")
		kind, text := BatchOutcomeToast(i18n.En, 0, 2, []int{500, 500}, []string{confirmMsg, confirmMsg})
		if kind != "warning" || text != confirmMsg {
			t.Fatalf("all-writable 2-item batch toast = (%q, %q), want (warning, %q)", kind, text, confirmMsg)
		}
		kind, text = BatchOutcomeToast(i18n.En, 1, 1, []int{200, 500}, []string{"", confirmMsg})
		if kind != "warning" || !strings.Contains(text, "1") {
			t.Fatalf("mixed batch toast = (%q, %q), want partial warning", kind, text)
		}
		for _, statuses := range [][]int{{409}, {409, 404}} {
			kind, text = BatchOutcomeToast(i18n.En, 0, len(statuses), statuses, make([]string, len(statuses)))
			if kind != "info" || text != alreadyHandled {
				t.Fatalf("all-stale %v batch toast = (%q, %q), want (info, %q)", statuses, kind, text, alreadyHandled)
			}
		}
	})

	t.Run("rapid property test for reply option parsing and routing precedence", func(t *testing.T) {
		rapid.Check(t, func(rt *rapid.T) {
			passLike := []string{"Approve", "OK", "Yes", "Proceed", "Hold", "Wait", "Apply fix"}
			n := rapid.IntRange(2, 5).Draw(rt, "n")
			used := map[string]bool{}
			options := make([]assistantwire.TodoDecisionOption, 0, n)
			for i := 0; len(options) < n; i++ {
				base := rapid.SampledFrom(passLike).Draw(rt, "lbl_"+strconv.Itoa(i))
				label := base
				if used[strings.ToLower(label)] {
					label = base + " " + strconv.Itoa(len(options)+1)
				}
				used[strings.ToLower(label)] = true
				grants := rapid.Bool().Draw(rt, "g_"+strconv.Itoa(len(options)))
				options = append(options, assistantwire.TodoDecisionOption{Label: label, GrantsExecute: grants})
			}
			pick := rapid.IntRange(0, n-1).Draw(rt, "pick")
			padLeft := rapid.SampledFrom([]string{"", " ", "  "}).Draw(rt, "padL")
			padRight := rapid.SampledFrom([]string{"", " ", ".", "。"}).Draw(rt, "padR")
			form := rapid.IntRange(0, 2).Draw(rt, "form")
			var reply string
			switch form {
			case 0:
				ch := byte('A' + pick)
				if rapid.Bool().Draw(rt, "lower") {
					ch += 'a' - 'A'
				}
				reply = padLeft + string(ch) + padRight
			case 1:
				reply = padLeft + strconv.Itoa(pick+1) + padRight
			default:
				reply = padLeft + options[pick].Label + padRight
			}
			gotIdx := MatchExplicitOption(reply, options)
			if gotIdx != pick {
				rt.Fatalf("MatchExplicitOption(%q, %+v) = %d, want %d", reply, options, gotIdx, pick)
			}
			if gotLabel := ExplicitOptionLabel(reply, options); gotLabel != options[pick].Label {
				rt.Fatalf("ExplicitOptionLabel(%q) = %q, want %q", reply, gotLabel, options[pick].Label)
			}
			if ReplyMatchesInAppOption(reply, options) != options[pick].GrantsExecute {
				rt.Fatalf("ReplyMatchesInAppOption(%q) != GrantsExecute (%v)", reply, options[pick].GrantsExecute)
			}
			// True free-text sentence and signed/zero numbers must never match an explicit option.
			for _, nonMatch := range []string{"Please check staging metrics before deciding tomorrow.", "+1", "-1", "0", "+2"} {
				if idx, st := MatchExplicitOptionStatus(nonMatch, options); idx != -1 || st != MatchNone {
					rt.Fatalf("%q unexpectedly matched: idx=%d status=%v", nonMatch, idx, st)
				}
			}
		})
	})

	t.Run("MatchExplicitOptionStatus distinguishes MatchAmbiguous and rejects signed or zero numbers", func(t *testing.T) {
		if idx, st := MatchExplicitOptionStatus("2", []assistantwire.TodoDecisionOption{{Label: "2"}, {Label: "2."}}); idx != -1 || st != MatchAmbiguous {
			t.Fatalf(`["2","2."] + "2" = (%d, %v), want (-1, MatchAmbiguous)`, idx, st)
		}
		if idx, st := MatchExplicitOptionStatus("Approve", []assistantwire.TodoDecisionOption{
			{Label: "Hold"},
			{Label: "Approve", GrantsExecute: true},
			{Label: "Approve!"},
		}); idx != -1 || st != MatchAmbiguous {
			t.Fatalf(`["Hold","Approve","Approve!"] + "Approve" = (%d, %v), want (-1, MatchAmbiguous)`, idx, st)
		}
		if idx, st := MatchExplicitOptionStatus("2", []assistantwire.TodoDecisionOption{{Label: "2"}, {Label: "Other"}}); idx != -1 || st != MatchAmbiguous {
			t.Fatalf(`["2","Other"] + "2" = (%d, %v), want (-1, MatchAmbiguous)`, idx, st)
		}
		if idx, st := MatchExplicitOptionStatus("A", []assistantwire.TodoDecisionOption{{Label: "B"}, {Label: "A"}}); idx != -1 || st != MatchAmbiguous {
			t.Fatalf(`["B","A"] + "A" = (%d, %v), want (-1, MatchAmbiguous)`, idx, st)
		}
		opts := []assistantwire.TodoDecisionOption{{Label: "Hold"}, {Label: "Publish"}}
		for _, signed := range []string{"+1", "-1", "0", "+2", "-2"} {
			if idx, st := MatchExplicitOptionStatus(signed, opts); idx != -1 || st != MatchNone {
				t.Fatalf("%q = (%d, %v), want (-1, MatchNone)", signed, idx, st)
			}
		}
		if resolved, refuse, ok := ResolveCardReply(i18n.En, "B", opts); !ok || refuse != "" || resolved != "Publish" {
			t.Fatalf("ResolveCardReply(B) = (%q, %q, %v), want (Publish, '', true)", resolved, refuse, ok)
		}
		if _, refuse, ok := ResolveCardReply(i18n.En, "2", []assistantwire.TodoDecisionOption{{Label: "2"}, {Label: "2."}}); !ok || refuse == "" {
			t.Fatalf("ResolveCardReply ambiguous = (refuse=%q, ok=%v), want non-empty refusal", refuse, ok)
		}
	})

	t.Run("rapid property test for batch reason priority and multi-item toast invariants", func(t *testing.T) {
		rapid.Check(t, func(rt *rapid.T) {
			why := rapid.SampledFrom([]string{"", "priority", "irreversible", "visible_to_others", "only_owner_knows", "acceptance"}).Draw(rt, "why")
			grants := rapid.Bool().Draw(rt, "grants")
			reversible := rapid.Bool().Draw(rt, "reversible")
			hasVisual := rapid.Bool().Draw(rt, "hasVisual")
			manual := rapid.Bool().Draw(rt, "manual")
			opts := []assistantwire.TodoDecisionOption{
				{Label: "optA", GrantsExecute: grants},
				{Label: "optB"},
			}
			key := BatchIneligibleReasonKey(why, "optA", opts, reversible, hasVisual, manual)
			if grants && key != "assistant-reports.execution_confirm_in_app" {
				rt.Fatalf("grants=true must always prioritize execution_confirm_in_app, got %q (why=%q)", key, why)
			}
			if !grants && key == "assistant-reports.execution_confirm_in_app" {
				rt.Fatalf("grants=false must never return execution_confirm_in_app")
			}

			confirmMsg := i18n.T(i18n.En, "assistant-reports.execution_confirm_in_app")
			n := rapid.IntRange(1, 5).Draw(rt, "batchN")
			statuses := make([]int, n)
			errs := make([]string, n)
			for i := range n {
				statuses[i] = 500
				errs[i] = confirmMsg
			}
			kind, toast := BatchOutcomeToast(i18n.En, 0, n, statuses, errs)
			if kind != "warning" || toast != confirmMsg {
				rt.Fatalf("n=%d all-confirm-in-app toast = (%q, %q), want (warning, %q)", n, kind, toast, confirmMsg)
			}
		})
	})
}
