// Package workspacetargettest exercises workspace bindings through the manager's HTTP routes.
//
//persona:layer testkit
package workspacetargettest

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

type Route struct {
	handler    http.Handler
	path       string
	ownerToken string
	intent     string
}

func NewRoute(handler http.Handler, extension, page, token, intent string) Route {
	path := "/api/v1/extensions/" + extension + "/-/ui/" + page + "/conversation/"
	return Route{handler: handler, path: path, ownerToken: token, intent: intent}
}

type reply struct {
	status int
	body   map[string]any
}

func (r Route) post(t *testing.T, token, action, body string) reply {
	t.Helper()
	request := httptest.NewRequestWithContext(t.Context(), http.MethodPost, r.path+action, strings.NewReader(body))
	request.RemoteAddr = "127.0.0.1:12345"
	request.Header.Set("Authorization", "Bearer "+token)
	response := httptest.NewRecorder()
	r.handler.ServeHTTP(response, request)
	result := reply{status: response.Code}
	if err := json.Unmarshal(response.Body.Bytes(), &result.body); err != nil {
		t.Error(err)
	}
	return result
}

func (r Route) resolve() string { return `{"intent":` + r.intent + `}` }

func (r Route) send(operation string) string {
	return fmt.Sprintf(`{"intent":%s,"operation_id":%q,"text":"Review"}`, r.intent, operation)
}

func (r Route) replace(operation string, revision int64) string {
	return fmt.Sprintf(`{"revision":%d,`, revision) + r.send(operation)[1:]
}

func (r Route) CheckFirstTurn(t *testing.T, senders map[string]string, checkRows func(int)) {
	t.Helper()
	if initial := r.post(t, r.ownerToken, "resolve", r.resolve()); initial.status != 200 || !reflect.DeepEqual(initial.body, map[string]any{"status": "unbound", "revision": float64(0), "start_available": true}) {
		t.Fatalf("preflight: %+v", initial)
	}
	checkRows(0)
	results := make(chan reply, len(senders))
	start := make(chan struct{})
	for operation, token := range senders {
		go func() {
			<-start
			results <- r.post(t, token, "send", r.send(operation))
		}()
	}
	close(start)
	winner, loser := <-results, <-results
	if winner.status != 200 {
		winner, loser = loser, winner
	}
	operation, _ := winner.body["turn_id"].(string)
	if _, sent := senders[operation]; winner.status != 200 || loser.status != 409 || !sent {
		t.Fatalf("competing sends: %+v, %+v", winner, loser)
	}
	if _, present := winner.body["space_id"]; present {
		t.Fatalf("ordinary binding disclosed a space: %v", winner.body)
	}
	if replay := r.post(t, r.ownerToken, "send", r.send(operation)); !reflect.DeepEqual(replay, winner) {
		t.Fatalf("replay: %+v vs %+v", replay, winner)
	}
	delete(winner.body, "turn_id")
	if !reflect.DeepEqual(winner.body, loser.body) || loser.body["status"] != "active" || loser.body["revision"].(float64) <= 0 {
		t.Fatalf("conflict: %+v vs %+v", loser, winner)
	}
	root := winner.body["conversation"].(map[string]any)
	if len(root) != 2 || root["mid"] != "machine" || !strings.HasPrefix(root["sid"].(string), "root-") {
		t.Fatalf("unexpected target: %v", root)
	}
	winner.body["start_available"] = true
	if resolved := r.post(t, r.ownerToken, "resolve", r.resolve()); !reflect.DeepEqual(resolved, winner) {
		t.Fatalf("second visit: %+v", resolved)
	}
	changed := r.post(t, r.ownerToken, "send", strings.Replace(r.send(operation), "Review", "Changed", 1))
	if changed.status != 409 || changed.body["code"] != "operation_reused" {
		t.Fatalf("changed draft: %+v", changed)
	}
	checkRows(1)
}

func (r Route) CheckProtectedBinding(t *testing.T, space, first, second string, archive func(string) error) {
	t.Helper()
	post := func(action, input string, status int, state string) map[string]any {
		t.Helper()
		response := r.post(t, r.ownerToken, action, input)
		if response.status != status || response.body["status"] != state || response.body["space_id"] != space {
			t.Fatalf("%s: %+v, want %d %s with space %q", action, response, status, state, space)
		}
		return response.body
	}
	post("resolve", r.resolve(), 200, "unbound")
	firstReply := post("send", r.send(first), 200, "active")
	if firstReply["turn_id"] != first {
		t.Fatalf("first turn: %v", firstReply)
	}
	if resolved := post("resolve", r.resolve(), 200, "active"); !reflect.DeepEqual(resolved["conversation"], firstReply["conversation"]) {
		t.Fatalf("fresh visit: %v", resolved)
	}
	revision := int64(firstReply["revision"].(float64))
	post("send", r.send(second), 409, "active")
	post("replace", r.replace(second, revision+1), 409, "active")
	next := post("replace", r.replace(second, revision), 200, "active")
	if next["turn_id"] != second || reflect.DeepEqual(next["conversation"], firstReply["conversation"]) {
		t.Fatalf("replacement: %v", next)
	}
	root := next["conversation"].(map[string]any)["sid"].(string)
	if err := archive(root); err != nil {
		t.Fatal(err)
	}
	if archived := post("resolve", r.resolve(), 200, "archived"); archived["start_available"] != false {
		t.Fatalf("protected archive allows a new turn: %v", archived)
	}
	post("replace", r.replace("07156a76-321a-46a6-87ac-d85d25f67022", int64(next["revision"].(float64))), 409, "archived")
}

func (r Route) CheckUnavailable(t *testing.T, operation string) {
	t.Helper()
	for action, input := range map[string]string{"resolve": r.resolve(), "send": r.send(operation), "replace": r.replace(operation, 1)} {
		response := r.post(t, r.ownerToken, action, input)
		if _, present := response.body["space_id"]; present || response.status != 404 || response.body["code"] != "workspace_unavailable" || response.body["conversation"] != nil {
			t.Errorf("%s: revoked workspace returned %+v", action, response)
		}
	}
}
