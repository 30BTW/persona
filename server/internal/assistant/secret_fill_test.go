//go:build !assistant_shard || assistant_models

package assistant

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// Filling secrets into a page (secret_fill.go): the extensions' browser_run asks here for its hand-off card.

const fillSiteForTest = "https://login.example.com"

func fillCardForTest() proto.SecretHandoffInput {
	return proto.SecretHandoffInput{Agent: "Browser", MachineName: "Box", Cwd: fillSiteForTest, Prompt: `await page.fill("@3", {secret: …});`,
		Variables: []proto.SecretHandoffVariable{{Name: "username", Provider: "example-vault", ProviderName: "Example Vault", Title: "Example Login › username"},
			{Name: "password", Provider: "example-vault", ProviderName: "Example Vault", Title: "Example Login › password"}}}
}

// approveFill runs ApproveSecretFill as the extensions' browser_run calls it from conversation s1; its answer comes on
// the channel.
func (r *handoffRig) approveFill() chan [3]string {
	ctx, cancel := context.WithCancel(context.Background())
	r.t.Cleanup(cancel)
	done := make(chan [3]string, 1)
	go func() {
		by, answer, err := r.s.ApproveSecretFill(ctx, "server", "s1", "box", fillSiteForTest, []string{"op://Personal/Example Login"}, fillCardForTest())
		e := ""
		if err != nil {
			e = err.Error()
		}
		done <- [3]string{by, answer, e}
	}()
	return done
}

func waitFill(t *testing.T, done chan [3]string) [3]string {
	t.Helper()
	select {
	case got := <-done:
		return got
	case <-time.After(5 * time.Second):
		t.Fatal("ApproveSecretFill did not return")
		return [3]string{}
	}
}

func TestSecretFillCardApprovedOnlyByAVouchedDevice(t *testing.T) {
	r := newHandoffRig(t)
	if err := r.s.SecretFillReady(context.Background(), "box"); err != nil {
		t.Fatal(err)
	}
	done := r.approveFill()
	ix := r.card()
	if ix.ToolName != proto.SecretHandoffTool || ix.Kind != proto.IxPermission || ix.MachineID != "server" || ix.SessionID != "s1" ||
		!strings.Contains(ix.Summary, "login.example.com") || !strings.Contains(ix.Summary, "Box") || !strings.Contains(ix.Summary, "iPhone") ||
		!strings.Contains(ix.AlwaysLabel, "login.example.com") || ix.ToolTitle == "" {
		t.Fatalf("card %+v", ix)
	}
	card, _ := json.Marshal(ix)
	if strings.Contains(string(card), "op://") {
		t.Fatalf("the card carries a reference: %s", card)
	}
	if w := r.post(ix.ID, `{"allow":true,"always":true}`, nil); w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), proto.CodeSecretHandoffElsewhere) {
		t.Fatalf("an approval without the hub's word: %d %s", w.Code, w.Body)
	}
	if w := r.post(ix.ID, `{"allow":true,"always":true}`, &assistantwire.HandoffApprover{DeviceID: "phone-1", DeviceName: "iPhone"}); w.Code != http.StatusOK {
		t.Fatalf("the app's approval: %d %s", w.Code, w.Body)
	}
	got := waitFill(t, done)
	if got != [3]string{"device:phone-1", "", ""} {
		t.Fatalf("approved = %q", got)
	}
	if len(r.secrets.rules) != 1 || r.secrets.rules[0].Kind != "fill" || r.secrets.rules[0].Reference != "op://Personal/Example Login" ||
		r.secrets.rules[0].Launcher != fillSiteForTest || r.secrets.rules[0].Machine != "box" || r.secrets.rules[0].By != "device:phone-1" {
		t.Fatalf("rules %+v", r.secrets.rules)
	}
	// The rule spares the next card in a turn the user sent themselves.
	if got := waitFill(t, r.approveFill()); got != [3]string{"rule", "", ""} {
		t.Fatalf("with the rule: %q", got)
	}
	if qs := r.s.pendingQuestions(); len(qs) != 0 {
		t.Fatalf("a card was shown anyway: %d", len(qs))
	}
	// An Agent's hand-off of the same item is not spared by it.
	if r.secrets.HandoffRuleCovers(context.Background(), "op://Personal/Example Login", fillSiteForTest, "box") {
		t.Fatal("a fill rule covers an Agent hand-off")
	}
}

func TestSecretFillCardDeclined(t *testing.T) {
	r := newHandoffRig(t)
	done := r.approveFill()
	ix := r.card()
	if w := r.post(ix.ID, `{"allow":false,"always":true}`, &assistantwire.HandoffApprover{DeviceID: "phone-1"}); w.Code != http.StatusOK {
		t.Fatalf("deny: %d %s", w.Code, w.Body)
	}
	got := waitFill(t, done)
	if got[0] != "" || !strings.Contains(got[1], "declined") || !strings.Contains(got[1], "Nothing was filled") || len(r.secrets.rules) != 0 {
		t.Fatalf("declined = %q, rules %+v", got, r.secrets.rules)
	}
}

func TestSecretFillReadyNeedsTheGateAndTheNode(t *testing.T) {
	r := newHandoffRig(t)
	r.devs.mu.Lock()
	r.devs.without["box"] = true
	r.devs.mu.Unlock()
	if err := r.s.SecretFillReady(context.Background(), "box"); err == nil ||
		!strings.Contains(err.Error(), "Box runs a Persona Link older than this, so no secret can be filled there: update Persona on it") {
		t.Fatalf("a resident node without the capability: %v", err)
	}
	// The hub starts its node over ssh: the answer says to install Persona Link (its resident node) and reconnect.
	r.devs.mu.Lock()
	r.devs.stdio["box"] = true
	r.devs.mu.Unlock()
	if err := r.s.SecretFillReady(context.Background(), "box"); err == nil || !strings.Contains(err.Error(), "Box has no resident node") ||
		!strings.Contains(err.Error(), "install Persona Link on Box") || !strings.Contains(err.Error(), "reconnect it on the Machines page") {
		t.Fatalf("no resident node: %v", err)
	}
	// Offline: said as such, not as a node to install.
	r.f.mu.Lock()
	r.f.devices[1].Reachable, r.f.devices[1].Online = false, false
	r.f.mu.Unlock()
	if err := r.s.SecretFillReady(context.Background(), "box"); err == nil || !strings.Contains(err.Error(), "Box is not connected right now") {
		t.Fatalf("offline: %v", err)
	}
	r.devs.mu.Lock()
	r.devs.foreign["box"] = true
	r.devs.mu.Unlock()
	if err := r.s.SecretFillReady(context.Background(), "box"); err == nil || !strings.Contains(err.Error(), "not connected by this manager") {
		t.Fatalf("another manager's computer: %v", err)
	}
	r.f.mu.Lock()
	r.f.hello.SecretHandoffGate = false
	r.f.mu.Unlock()
	if err := r.s.SecretFillReady(context.Background(), "server"); err == nil || !strings.Contains(err.Error(), "older than secret hand-offs") {
		t.Fatalf("an older hub: %v", err)
	}
}

// A computer_run fill's card (site app://<bundle id>, card.App) names the app, not a website, and its Always rule
// keeps the app.
func TestSecretFillCardForAnApp(t *testing.T) {
	r := newHandoffRig(t)
	card := fillCardForTest()
	card.Agent, card.Cwd, card.Prompt, card.App, card.AppID = "Example Sign In", "", "", "Example Sign In", "com.example.SignIn"
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	done := make(chan [3]string, 1)
	go func() {
		by, answer, err := r.s.ApproveSecretFill(ctx, "server", "s1", "box", "app://com.example.signin", []string{"op://Personal/Example Login"}, card)
		e := ""
		if err != nil {
			e = err.Error()
		}
		done <- [3]string{by, answer, e}
	}()
	ix := r.card()
	if !strings.Contains(ix.Summary, "Example Sign In") || strings.Contains(ix.Summary, "app://") || !strings.Contains(ix.Summary, "Box") ||
		!strings.Contains(ix.AlwaysLabel, "Example Sign In") || strings.Contains(ix.AlwaysLabel, "app://") || !strings.Contains(strings.ToLower(ix.ToolTitle), "app") {
		t.Fatalf("card %q / %q / %q", ix.ToolTitle, ix.Summary, ix.AlwaysLabel)
	}
	if w := r.post(ix.ID, `{"allow":true,"always":true}`, &assistantwire.HandoffApprover{DeviceID: "phone-1", DeviceName: "iPhone"}); w.Code != http.StatusOK {
		t.Fatalf("the app's approval: %d %s", w.Code, w.Body)
	}
	if got := waitFill(t, done); got != [3]string{"device:phone-1", "", ""} {
		t.Fatalf("approved = %q", got)
	}
	if len(r.secrets.rules) != 1 || r.secrets.rules[0].Launcher != "app://com.example.signin" || r.secrets.rules[0].Kind != "fill" {
		t.Fatalf("rules %+v", r.secrets.rules)
	}
}
