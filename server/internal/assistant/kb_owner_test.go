package assistant

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/kb"
)

// ownerTestService is an assistant with a knowledge base in dir (handles.key in keyDir), in UTC, whose hub's mail
// knows no owner identity.
func ownerTestService(t *testing.T, dir, keyDir string) *Service {
	t.Helper()
	f := newFakeHub().withMachine()
	f.hello.Owner = "示例用户"
	f.hello.KB = &KBSettings{}
	f.answerApp(AppConnectors, assistantwire.ConnectorsOwner, func(json.RawMessage) (any, error) {
		return assistantwire.KBOwnerSources{Sources: []assistantwire.KBOwnerSource{}}, nil
	})
	s := New(Options{Hub: f, KB: &knowledge.Options{Dir: dir, KeyDir: keyDir}, Logf: testLogf(t)})
	setSettings(t, s, func(v *Settings) { v.Timezone = "UTC" })
	t.Cleanup(s.knowledge.End)
	return s
}

func TestKBOwnerLiveMailAndEditableAliases(t *testing.T) {
	s := ownerTestService(t, t.TempDir(), "")
	f := s.hub.(*fakeHub)
	f.answerApp(AppConnectors, assistantwire.ConnectorsOwner, func(json.RawMessage) (any, error) {
		return assistantwire.KBOwnerSources{Sources: []assistantwire.KBOwnerSource{{Source: "mail", Handles: []kb.Handle{{Kind: kb.HandleEmail, Value: "MAIL@EXAMPLE.COM"}}}}}, nil
	})
	put := func(body string) {
		t.Helper()
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/api/v1/assistant", strings.NewReader(body)))
		if rec.Code != 200 {
			t.Fatalf("settings: %d %s", rec.Code, rec.Body.String())
		}
	}
	put(`{"owner_aliases":[" Alias ","Alias",""]}`)
	put(`{"notes":"updated"}`)
	owner, err := kbOwnerOf(s)
	if err != nil || !slices.Equal(owner.Aliases, []string{"Alias"}) || !slices.Equal(owner.Handles, []kb.Handle{{Kind: kb.HandleEmail, Value: "mail@example.com"}}) {
		t.Fatalf("live owner: %+v %v", owner, err)
	}
	put(`{"owner_aliases":[]}`)
	owner, err = kbOwnerOf(s)
	if err != nil || len(owner.Aliases) != 0 {
		t.Fatalf("aliases not cleared: %+v %v", owner, err)
	}
	p, _ := json.Marshal(s.profile(context.Background(), []TaskView{}, &TodoReport{}))
	if bytes.Contains(p, []byte("mail@example.com")) {
		t.Fatal("profile exposes raw identity")
	}
	out, ok, err := s.knowledge.Request(context.Background(), assistantwire.MethodKBOwner, json.RawMessage(`{}`))
	if !ok || err != nil {
		t.Fatalf("rpc: %+v %v %v", out, ok, err)
	}
	if _, _, err := s.knowledge.Request(context.Background(), assistantwire.MethodKBOwner, json.RawMessage(`{"aliases":["other"]}`)); err == nil {
		t.Fatal("owner read accepted a mutation")
	}
}

// kbOwnerOf is the knowledge base's owner as the hub's kb.owner reads it.
func kbOwnerOf(s *Service) (assistantwire.KBOwner, error) {
	out, _, err := s.knowledge.Request(context.Background(), assistantwire.MethodKBOwner, json.RawMessage(`{}`))
	owner, _ := out.(assistantwire.KBOwner)
	return owner, err
}
