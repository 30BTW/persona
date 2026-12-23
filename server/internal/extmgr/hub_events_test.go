package extmgr

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// The extensions are told the words of what the hub saw only when the assistant says so.
func TestHubEventsAreToldWithoutUntoldWords(t *testing.T) {
	h, _ := extensionTestHub(t)
	var mu sync.Mutex
	var texts []string
	h.opts.Assistant = func(_ context.Context, method string, params json.RawMessage) (json.RawMessage, error) {
		var asked assistantwire.ExtensionText
		if err := json.Unmarshal(params, &asked); err != nil || method != assistantwire.MethodExtensionText {
			return nil, errors.New("unknown method " + method)
		}
		mu.Lock()
		texts = append(texts, asked.Text)
		mu.Unlock()
		if strings.Contains(asked.Text, "Unsaid") {
			return nil, errors.New("the to-dos cannot be read")
		}
		if strings.Contains(asked.Text, "Broken") {
			panic("a fault of the assistant")
		}
		return json.Marshal(assistantwire.ExtensionTextTold{Told: !strings.Contains(asked.Text, "Plan a gift") && asked.InteractionID != "ix_apart"})
	}
	installEventPackage(t, h, "example-ui", map[string]any{"hub_api": true}, []string{"agent.finished", "agent.needs_you", "agent.changed"})
	waitLong(t, "the extension running", func() bool { p := h.extensions.get("example-ui"); return p != nil && p.proc != nil && p.proc.Ready() })

	b1Emit(h, "agent.finished", map[string]any{"session_id": "s1", "title": "Plan a gift"})
	b1Emit(h, "agent.finished", map[string]any{"session_id": "s2", "title": "Plan a trip"})
	b1Emit(h, "agent.needs_you", map[string]any{"session_id": "s3", "interaction_id": "ix_apart", "summary": "Delete it?"})
	b1Emit(h, "agent.needs_you", map[string]any{"session_id": "s4", "interaction_id": "ix_open", "summary": "Which form?"})
	b1Emit(h, "agent.finished", map[string]any{"session_id": "s5", "title": "Unsaid"})
	b1Emit(h, "agent.finished", map[string]any{"session_id": "s6", "title": "Broken"})
	b1Emit(h, "agent.changed", map[string]any{"session_id": "s7"})
	var view string
	waitLong(t, "the events told", func() bool {
		_, out := call(t, h.routes(), "POST", "/api/v1/extensions/example-ui/-/ui/home", h.cfg.Token, `{}`)
		view = fmt.Sprint(out["view"])
		return strings.Contains(view, "value:7")
	})
	for _, want := range []string{ // the program takes them in any order
		`<agent.finished {"session_id":"s1","title":""}>`,
		`<agent.finished {"session_id":"s2","title":"Plan a trip"}>`,
		`<agent.needs_you {"interaction_id":"ix_apart","session_id":"s3","summary":""}>`,
		`<agent.needs_you {"interaction_id":"ix_open","session_id":"s4","summary":"Which form?"}>`,
		`<agent.finished {"session_id":"s5","title":""}>`,
		`<agent.finished {"session_id":"s6","title":""}>`,
		`<agent.changed {"session_id":"s7"}>`,
	} {
		if !strings.Contains(view, want) {
			t.Errorf("%s is not told: %s", want, view)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if want := []string{"Broken", "Delete it?", "Plan a gift", "Plan a trip", "Unsaid", "Which form?"}; !slices.Equal(slices.Sorted(slices.Values(texts)), want) {
		t.Errorf("the assistant was asked about %q, want %q", texts, want)
	}
}

// An assistant that does not answer holds no event up for longer than its time, however many came together, and a slow extension before
// them costs them no words the assistant gave in time.
func TestHubEventsDoNotWaitForASlowAssistant(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		over := make(chan struct{})
		h := &Manager{}
		h.opts.Assistant = func(_ context.Context, _ string, params json.RawMessage) (json.RawMessage, error) {
			if strings.Contains(string(params), "never") {
				<-over // it does not mind that nobody waits any more
			}
			return json.Marshal(assistantwire.ExtensionTextTold{Told: true})
		}
		ps, came := &extensions{h: h}, time.Now()
		holdEvents(&ps.hubEvents)
		for _, title := range []string{"never 1", "never 2", "Plan a trip", "never 3"} {
			ps.hubEvent("agent.finished", map[string]any{"title": title})
		}
		waiting := ps.hubEvents.pending
		for _, n := range waiting[:2] {
			if n.withoutUntoldWords(); n.payload["title"] != "" {
				t.Errorf("told %v", n.payload)
			}
		}
		if waited := time.Since(came); waited != assistantGateRulesTimeout {
			t.Errorf("two events waited %v, want %v", waited, assistantGateRulesTimeout)
		}
		since := time.Now() // as late as this the queue comes to the next, as behind an extension that takes nothing
		for _, n := range waiting[2:] {
			n.withoutUntoldWords()
		}
		if told := waiting[2].payload["title"]; told != "Plan a trip" || waiting[3].payload["title"] != "" || time.Since(since) != 0 {
			t.Errorf("after a slow extension: told %v and %v after %v", told, waiting[3].payload["title"], time.Since(since))
		}
		close(over)
	})
}
