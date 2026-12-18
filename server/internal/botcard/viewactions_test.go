package botcard

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestViewActionEncodeDecodeRoundTrip(t *testing.T) {
	reply := "用 300 万情景详细讲解"
	val, err := EncodeViewAction("fv-abc123", "detail-3m", reply)
	if err != nil {
		t.Fatalf("EncodeViewAction: %v", err)
	}
	if val["a"] != PVactKind {
		t.Fatalf("discriminator = %v, want %q", val["a"], PVactKind)
	}

	// Feishu round-trips the callback value as JSON inside card.action.trigger.
	raw, err := json.Marshal(map[string]any{"action": map[string]any{"value": val}})
	if err != nil {
		t.Fatal(err)
	}
	var a CardAction
	if err := json.Unmarshal(raw, &a); err != nil {
		t.Fatal(err)
	}
	ref, ok := DecodeViewActionCard(&a)
	if !ok {
		t.Fatal("DecodeViewActionCard rejected a valid envelope")
	}
	if ref.View != "fv-abc123" || ref.Action != "detail-3m" || ref.Reply != reply {
		t.Fatalf("ref = %+v, want view/action/reply preserved", ref)
	}

	// The runner's idempotency identity is stable for the same press.
	id1 := PVactMessageID(ref, "om_card_1")
	id2 := PVactMessageID(ref, "om_card_1")
	if id1 != id2 || !strings.HasPrefix(id1, PVactKind+"-") {
		t.Fatalf("message id unstable: %q %q", id1, id2)
	}
	if PVactMessageID(ref, "om_card_2") == id1 {
		t.Fatal("different card message must change the identity")
	}
}

func TestViewActionEncodeBoundsAndInjection(t *testing.T) {
	tests := []struct {
		name    string
		view    string
		id      string
		reply   string
		wantErr bool
	}{
		{"valid", "key", "act", "回复内容", false},
		{"empty id", "key", "", "reply", true},
		{"id too long", "key", strings.Repeat("a", PVactMaxIDRunes+1), "reply", true},
		{"view too long", strings.Repeat("v", PVactMaxViewRunes+1), "act", "reply", true},
		{"reply empty", "key", "act", "   ", true},
		{"reply too long", "key", "act", strings.Repeat("好", PVactMaxReplyRunes+1), true},
		{"control in id", "key", "a\x00b", "reply", true},
		{"control in reply", "key", "act", "line1\x00line2", true},
		{"newline allowed in reply", "key", "act", "line1\nline2", false},
		{"tab allowed in reply", "key", "act", "a\tb", false},
		{"delete char in reply", "key", "act", "a\x7fb", true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := EncodeViewAction(tc.view, tc.id, tc.reply)
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tc.wantErr)
			}
		})
	}

	// A maximal reply still fits the payload cap.
	if _, err := EncodeViewAction("k", "a", strings.Repeat("好", PVactMaxReplyRunes)); err != nil {
		t.Fatalf("max-length reply should encode: %v", err)
	}
	// A reply whose UTF-8 bytes blow the JSON cap is rejected.
	big := strings.Repeat("好", PVactMaxReplyRunes) // 6000 bytes; with fields under 8192
	if _, err := EncodeViewAction("k", "a", big); err != nil {
		t.Fatalf("6000-byte reply should fit %d cap: %v", PVactMaxValueBytes, err)
	}
}

func TestViewActionDecodeRejectsTamperedEnvelopes(t *testing.T) {
	valid, _ := EncodeViewAction("k", "a", "reply")
	cases := map[string]map[string]any{
		"wrong kind":        {"a": "ix", "id": "a", "r": "reply"},
		"missing action":    {"a": PVactKind, "r": "reply"},
		"bad action":        {"a": PVactKind, "id": "a\x00", "r": "reply"},
		"bad reply control": {"a": PVactKind, "id": "a", "r": "x\x00y"},
		"reply too long":    {"a": PVactKind, "id": "a", "r": strings.Repeat("x", PVactMaxReplyRunes+1)},
	}
	for name, v := range cases {
		t.Run(name, func(t *testing.T) {
			if _, ok := DecodeViewActionValue(v); ok {
				t.Fatalf("tampered envelope %s accepted", name)
			}
		})
	}
	// Reference-only (no reply) with a view+action is structurally decodable for future resolution.
	refOnly := map[string]any{"a": PVactKind, "v": "k", "id": "a"}
	if ref, ok := DecodeViewActionValue(refOnly); !ok || ref.Reply != "" || ref.View != "k" {
		t.Fatalf("reference-only envelope = %+v ok=%v", ref, ok)
	}
	// The valid envelope decodes.
	if _, ok := DecodeViewActionValue(valid); !ok {
		t.Fatal("valid envelope rejected")
	}
	if _, ok := DecodeViewActionValue(nil); ok {
		t.Fatal("nil map accepted")
	}
}

func TestViewActionEntriesCollectsButtonCarriers(t *testing.T) {
	v := &wire.View{Sections: []wire.Section{{Items: []wire.Component{
		{Type: wire.ComponentButton, Title: "用 300 万情景详细讲解", Action: &wire.Action{ID: "scenario-3m", Reply: "请按 300 万情景详细讲解"}},
		{Type: "empty", Button: &wire.EmptyButton{Title: "空态按钮", Action: wire.Action{ID: "empty", Reply: "空态回复"}}},
		{Type: "composer", Buttons: []wire.ComposerButton{{Title: "组合按钮", Action: wire.Action{ID: "composer", Reply: "组合回复"}}}},
		{Type: "row", Title: "一行", Actions: []wire.RowAction{{Title: "行内动作", Action: wire.Action{ID: "row-act", Reply: "行回复"}}}},
	}}}}
	entries := ViewActionEntries(v)
	got := map[string]string{}
	for _, e := range entries {
		got[e.Action.ID] = e.Label
	}
	want := map[string]string{
		"scenario-3m": "用 300 万情景详细讲解",
		"empty":       "空态按钮",
		"composer":    "组合按钮",
		"row-act":     "行内动作",
	}
	if len(got) != len(want) {
		t.Fatalf("entries = %#v, want %d", got, len(want))
	}
	for id, label := range want {
		if got[id] != label {
			t.Errorf("entry %s label = %q, want %q", id, got[id], label)
		}
	}
}

func TestViewActionNonReplyActionsOmittedAndClassified(t *testing.T) {
	open := &wire.Action{ID: "open-1", Open: "https://example.com"}
	push := &wire.Action{ID: "push-1", Push: &wire.Push{}}
	pop := &wire.Action{ID: "pop-1", Pop: true}
	set := &wire.Action{ID: "set-1", Set: &wire.SetActionTarget{}}
	reply := &wire.Action{ID: "reply-1", Reply: "go"}
	for _, tc := range []struct {
		a    *wire.Action
		want string
	}{{open, "open"}, {push, "push"}, {pop, "pop"}, {set, "set"}, {reply, "reply"}, {nil, "none"}} {
		if got := ClassifyViewAction(tc.a); got != tc.want {
			t.Errorf("classify %v = %q, want %q", tc.a.ID, got, tc.want)
		}
	}
	v := &wire.View{Sections: []wire.Section{{Items: []wire.Component{
		{Type: wire.ComponentButton, Title: "打开", Action: open},
		{Type: wire.ComponentButton, Title: "推送", Action: push},
		{Type: wire.ComponentButton, Title: "弹出", Action: pop},
		{Type: wire.ComponentButton, Title: "设置", Action: set},
		{Type: wire.ComponentButton, Title: "回复", Action: reply},
	}}}}
	bs := ViewActionButtons(v, "key")
	if len(bs) != 1 {
		t.Fatalf("buttons = %d, want only the reply action", len(bs))
	}
	row := ViewActionButtonRow(v, "key", 0)
	if row == nil || row["tag"] != "column_set" {
		t.Fatalf("row = %#v, want column_set", row)
	}
}

func TestViewActionButtonsDedupCapAndLabelBounds(t *testing.T) {
	var items []wire.Component
	for i := 0; i < PVactMaxButtons+5; i++ {
		items = append(items, wire.Component{Type: wire.ComponentButton, Title: "按钮", Action: &wire.Action{ID: "a", Reply: "same id"}})
	}
	// distinct ids, long label and markup-ish text
	for i := 0; i < PVactMaxButtons+5; i++ {
		items = append(items, wire.Component{Type: wire.ComponentButton, Title: strings.Repeat("标", 100), Action: &wire.Action{ID: "b" + strconv.Itoa(i), Reply: "r"}})
	}
	v := &wire.View{Sections: []wire.Section{{Items: items}}}
	bs := ViewActionButtons(v, "k")
	if len(bs) != PVactMaxButtons {
		t.Fatalf("buttons = %d, want cap %d (dedup first + cap)", len(bs), PVactMaxButtons)
	}
	for _, b := range bs {
		text := b["text"].(plain)
		if r := len([]rune(text.Content)); r > PVactLabelRunes {
			t.Fatalf("label %q too long (%d)", text.Content, r)
		}
		if strings.Contains(text.Content, "\n") {
			t.Fatalf("label has newline: %q", text.Content)
		}
	}
}

func TestViewActionButtonValueRoundTripsThroughCardAction(t *testing.T) {
	v := &wire.View{Sections: []wire.Section{{Items: []wire.Component{
		{Type: wire.ComponentButton, Title: "详细讲解", Action: &wire.Action{ID: "d", Reply: "详细讲解"}},
	}}}}
	bs := ViewActionButtons(v, "view-key")
	if len(bs) != 1 {
		t.Fatalf("buttons = %d", len(bs))
	}
	b := bs[0]
	if b["tag"] != "button" || b["type"] != Default {
		t.Fatalf("button shape = %#v", b)
	}
	behaviors := b["behaviors"].([]any)
	cb := behaviors[0].(map[string]any)
	if cb["type"] != "callback" {
		t.Fatalf("behavior = %#v", cb)
	}
	val := cb["value"].(map[string]any)
	// Simulate Feishu returning the value in the action event.
	raw, _ := json.Marshal(map[string]any{"action": map[string]any{"value": val}})
	var a CardAction
	if err := json.Unmarshal(raw, &a); err != nil {
		t.Fatal(err)
	}
	ref, ok := DecodeViewActionCard(&a)
	if !ok || ref.Action != "d" || ref.Reply != "详细讲解" || ref.View != "view-key" {
		t.Fatalf("round trip ref=%+v ok=%v", ref, ok)
	}
	if key := PVactInFlightKey(&a); key != "" {
		// message id is absent here; key should be empty without a message id.
		t.Fatalf("in-flight key without mid = %q, want empty", key)
	}
	a.Context.MessageID = "om_1"
	if key := PVactInFlightKey(&a); key != PVactKind+":om_1:d" {
		t.Fatalf("in-flight key = %q", key)
	}
}

func TestViewFeishuElementsAddsActionRow(t *testing.T) {
	v := &wire.View{Title: "情景", Sections: []wire.Section{{Title: "方案", Items: []wire.Component{
		{Type: wire.ComponentMetric, Label: "预算", Value: "300万"},
		{Type: wire.ComponentButton, Title: "用 300 万情景详细讲解", Action: &wire.Action{ID: "detail", Reply: "请详细讲解 300 万情景"}},
	}}}}
	els := ViewFeishuElements(v)
	found := false
	for _, el := range els {
		m, ok := el.(map[string]any)
		if !ok || m["tag"] != "column_set" {
			continue
		}
		raw, _ := json.Marshal(m)
		if strings.Contains(string(raw), PVactKind) {
			found = true
		}
	}
	if !found {
		t.Fatalf("compiled elements lack pvact button row: %#v", els)
	}

	// A view without reply actions keeps the prior output shape (no pvact row).
	plain := &wire.View{Sections: []wire.Section{{Items: []wire.Component{
		{Type: wire.ComponentMetric, Label: "预算", Value: "300万"},
	}}}}
	for _, el := range ViewFeishuElements(plain) {
		raw, _ := json.Marshal(el)
		if strings.Contains(string(raw), PVactKind) {
			t.Fatalf("actionless view gained pvact row: %s", raw)
		}
	}
}

type fakeViewActionHost struct {
	runs []fakeViewRun
	rt   assistantwire.ChatResolved
	err  error
	lang i18n.Lang
}

type fakeViewRun struct {
	target   assistantwire.ChatTarget
	rt       assistantwire.ChatResolved
	replyTo  string
	clientID string
	text     string
}

func (f *fakeViewActionHost) ResolveTarget(_ context.Context, t assistantwire.ChatTarget) (assistantwire.ChatResolved, error) {
	return f.rt, f.err
}

func (f *fakeViewActionHost) ViewActionReply(_ context.Context, rt assistantwire.ChatResolved, t assistantwire.ChatTarget, replyTo, clientID, text string) error {
	if f.err != nil {
		return f.err
	}
	f.runs = append(f.runs, fakeViewRun{target: t, rt: rt, replyTo: replyTo, clientID: clientID, text: text})
	return nil
}

func (f *fakeViewActionHost) Lang(context.Context) i18n.Lang {
	if f.lang == "" {
		return i18n.En
	}
	return f.lang
}

func TestPersonaViewPartsEmitsPVactButton(t *testing.T) {
	fence := "```persona-view\n" + `{"title":"情景","fallback":"见卡片","sections":[{"title":"方案","items":[{"type":"button","title":"用 300 万情景详细讲解","action":{"id":"detail-3m","reply":"请按 300 万情景详细讲解"}}]}]}` + "\n```"
	parts := PersonaViewParts(fence, i18n.ZhHans)
	if len(parts) != 1 {
		t.Fatalf("parts = %d, want 1", len(parts))
	}
	c := parts[0].Card("")
	parts[0].Fill(c)
	raw := c.JSON()
	if !strings.Contains(string(raw), PVactKind) || !strings.Contains(string(raw), "detail-3m") ||
		!strings.Contains(string(raw), "请按 300 万情景详细讲解") {
		t.Fatalf("card JSON lacks pvact button payload: %s", raw)
	}
	// The button label is plain text and survives.
	if !strings.Contains(string(raw), "用 300 万情景详细讲解") {
		t.Fatalf("card JSON lacks button label: %s", raw)
	}
}

func TestViewActionRunDeliversOwnerReply(t *testing.T) {
	host := &fakeViewActionHost{rt: assistantwire.ChatResolved{Machine: "m1", Session: proto.Session{SessionID: "s1"}}}
	var targetSeen assistantwire.ChatTarget
	targetFor := func(root, parent string) assistantwire.ChatTarget {
		if root != "om_card" {
			t.Fatalf("targetFor root=%q", root)
		}
		targetSeen = assistantwire.ChatTarget{Kind: assistantwire.ChatAgent, MachineID: "m1", SessionID: "s1"}
		return targetSeen
	}
	val, _ := EncodeViewAction("k", "a1", "继续讲解")
	a := &CardAction{}
	a.Context.MessageID = "om_card"
	a.Action.Value = val
	run := ViewActionRun(a, host, targetFor)
	kind, text := run(context.Background())
	if kind != "success" {
		t.Fatalf("kind = %q text=%q", kind, text)
	}
	if len(host.runs) != 1 {
		t.Fatalf("runs = %d", len(host.runs))
	}
	r := host.runs[0]
	if r.text != "继续讲解" {
		t.Fatalf("delivered text = %q", r.text)
	}
	if r.target.SessionID != "s1" || r.rt.Session.SessionID != "s1" {
		t.Fatalf("target not resolved: %+v %+v", r.target, r.rt)
	}
	if r.replyTo != "om_card" {
		t.Fatalf("replyTo = %q, want real card message", r.replyTo)
	}
	if !strings.HasPrefix(r.clientID, PVactKind+"-") {
		t.Fatalf("clientID = %q", r.clientID)
	}
}

func TestViewActionRunErrorAndInvalid(t *testing.T) {
	host := &fakeViewActionHost{err: errors.New("node offline")}
	val, _ := EncodeViewAction("k", "a1", "reply")
	a := &CardAction{}
	a.Action.Value = val
	kind, text := ViewActionRun(a, host, nil)(context.Background())
	if kind != "error" || !strings.Contains(text, "node offline") {
		t.Fatalf("error path = %q %q", kind, text)
	}

	bad := &CardAction{}
	bad.Action.Value = map[string]any{"a": "pvact", "id": "a"} // reference-only, no reply
	kind, text = ViewActionRun(bad, &fakeViewActionHost{}, nil)(context.Background())
	if kind != "info" || text == "" {
		t.Fatalf("invalid path = %q %q", kind, text)
	}
}
