package voice

import (
	"encoding/json"
	"net/http/httptest"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestSpoken(t *testing.T) {
	for _, c := range []struct {
		name, header, value, query, body string
		want                             bool
	}{
		{name: "nothing", body: `{"allow":true}`},
		{name: "input source header", header: "X-Persona-Input-Source", value: " Voice ", want: true},
		{name: "source header", header: "X-Persona-Source", value: "voice", want: true},
		{name: "input mode header", header: "X-Persona-Input-Mode", value: "voice", want: true},
		{name: "utterance header", header: "X-Persona-Voice-Utterance", value: "u1", want: true},
		{name: "live call header", header: "X-Persona-Voice-Origin-Device", value: "d1", want: true},
		{name: "a pinch", header: "X-Persona-Input-Source", value: "pinch"},
		{name: "query", query: "?input_source=voice", want: true},
		{name: "body source", body: `{"source":"voice"}`, want: true},
		{name: "body origin", body: `{"origin":"VOICE"}`, want: true},
		{name: "body utterance", body: `{"voice_utterance":{"utterance_id":"u1"}}`, want: true},
		{name: "no utterance", body: `{"voice_utterance":null,"source":{"voice":1}}`},
		{name: "not JSON", body: `voice`},
	} {
		r := httptest.NewRequest("POST", "/x"+c.query, nil)
		if c.header != "" {
			r.Header.Set(c.header, c.value)
		}
		if got := Spoken(r, []byte(c.body)); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

func TestNeedsGesture(t *testing.T) {
	no := false
	question := proto.Interaction{Kind: proto.IxQuestion}
	outward := proto.Interaction{Kind: proto.IxQuestion, DecisionClass: proto.DecisionOutward}
	risky := map[string]proto.Interaction{
		"outward class":      outward,
		"money":              {Kind: proto.IxQuestion, DecisionClass: proto.DecisionMoney},
		"unknown class":      {Kind: proto.IxQuestion, DecisionClass: "brand-new"},
		"outward write":      {Kind: proto.IxQuestion, OutwardWrite: true},
		"secret":             {Kind: proto.IxQuestion, Secret: true},
		"owner proposal":     {Kind: proto.IxQuestion, OwnerProposal: true},
		"irreversible":       {Kind: proto.IxQuestion, Reversible: &no},
		"permission":         {Kind: proto.IxPermission},
		"plan":               {Kind: proto.IxPlan},
		"screen":             {Kind: proto.IxScreen},
		"secret tool":        {Kind: proto.IxQuestion, ToolName: proto.SecretRunTool},
		"ui_confirm in caps": {Kind: proto.IxQuestion, ToolName: "UI_Confirm"},
	}
	for name, ix := range risky {
		if !NeedsGesture(ix, true, resolution(t, `{"allow":true}`)) {
			t.Errorf("voice may approve: %s", name)
		}
		if NeedsGesture(ix, true, resolution(t, `{"allow":false}`)) {
			t.Errorf("voice may not decline: %s", name)
		}
	}
	for _, c := range []struct {
		name    string
		ix      proto.Interaction
		pending bool
		body    string
		want    bool
	}{
		{"answers a question", question, true, `{"answers":{"q":"a"}}`, false},
		{"approves an ordinary card", question, true, `{"allow":true}`, false},
		{"a direction", proto.Interaction{Kind: proto.IxQuestion, DecisionClass: proto.DecisionDirection}, true, `{"allow":true}`, false},
		{"always", question, true, `{"allow":true,"always":true}`, true},
		{"always_allow", question, true, `{"allow":true,"always_allow":{"scope":"once"}}`, true},
		{"answers an outward card", outward, true, `{"answers":{"q":"send"}}`, true},
		{"approve hidden behind allow:false", outward, true, `{"allow":false,"approve":true}`, true},
		{"declines with approve:false", outward, true, `{"approve":false}`, false},
		{"approves a card the hub does not hold", proto.Interaction{}, false, `{"allow":true}`, true},
		{"switches the mode of one", proto.Interaction{}, false, `{"mode":"bypassPermissions"}`, true},
		{"declines one", proto.Interaction{}, false, `{"allow":false}`, false},
		{"answers one", proto.Interaction{}, false, `{"answers":{"q":"a"}}`, false},
	} {
		if got := NeedsGesture(c.ix, c.pending, resolution(t, c.body)); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

func resolution(t *testing.T, body string) (res proto.Resolution) {
	t.Helper()
	if err := json.Unmarshal([]byte(body), &res); err != nil {
		t.Fatal(err)
	}
	return res
}
