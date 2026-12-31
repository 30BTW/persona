// Package warmtest exercises idle renewal through the node's real assistant.send endpoint.
//
//persona:layer testkit
package warmtest

import (
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
)

// The isolated fake CLI uses the last --settings env over its launcher's process
// env, as Claude does. It calls a fake provider, then emits that provider message
// id on the root stream. It never invokes a real CLI or reads real configuration.
const WirePython = `import json, os, sys, urllib.request
args=sys.argv[1:]
base=os.environ.get('ANTHROPIC_BASE_URL','')
for i, arg in enumerate(args):
 if arg=='--settings' and i+1<len(args):
  try:
   with open(args[i+1]) as f: base=json.load(f).get('env',{}).get('ANTHROPIC_BASE_URL',base)
  except FileNotFoundError: pass
body=os.environ['CACHE_FIXTURE_BODY'].encode()
req=urllib.request.Request(base.rstrip('/')+'/v1/messages',body,{'Content-Type':'application/json','X-Api-Key':'fixture-key'})
with urllib.request.urlopen(req,timeout=5) as r: raw=r.read().decode()
for line in raw.splitlines():
 if line.startswith('data: '):
  e=json.loads(line[6:])
  if e.get('type')=='message_start':
   print(json.dumps({'type':'stream_event','parent_tool_use_id':('tool_child' if os.environ.get('CACHE_FIXTURE_CHILD') else None),'event':e}),flush=True)
`

// Upstream records requests and marked renewals while enforcing the original payload.
func Upstream(t *testing.T, body string, portProbeAgents []string) (*httptest.Server, *atomic.Int32, *atomic.Int32) {
	t.Helper()
	requests, marked := new(atomic.Int32), new(atomic.Int32)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/" && slices.Contains(portProbeAgents, r.Header.Get("User-Agent")) {
			// A Persona node on the machine running these tests (they run under its agents) finds this server
			// among an agent's ports and probes it (ports.go). It is not a provider request: counted, it let
			// the wait below pass before the CLI's own request and failed the byte check.
			return
		}
		b, _ := io.ReadAll(r.Body)
		requests.Add(1)
		if r.Header.Get("X-Persona-Request-Kind") == "cache-keepalive" {
			marked.Add(1)
			_, _ = io.WriteString(w, `{"usage":{"cache_read_input_tokens":1234,"cache_creation_input_tokens":0,"output_tokens":1}}`)
			return
		}
		if string(b) != body {
			t.Error("normal provider bytes changed")
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_fixture\",\"model\":\"example-model\",\"usage\":{\"input_tokens\":1,\"cache_creation_input_tokens\":1234}}}\n\n")
	}))
	t.Cleanup(upstream.Close)
	return upstream, requests, marked
}

// Send delivers a message and returns the idle process and the provider's renewal count.
type Send func(map[string]any) (*assistant.Process, *atomic.Int32)

// CheckAfterSend uses an independent manager reply and advances the actual sweep clock.
func CheckAfterSend(t *testing.T, newID func() string, setup func(*testing.T, map[string]any) (*record.Store, Send, func(time.Time))) {
	for _, tc := range []struct {
		name         string
		legacy, stop bool
	}{
		{name: "frozen"}, {name: "legacy", legacy: true},
		{name: "model", stop: true}, {name: "revoked", stop: true},
		{name: "changed", legacy: true, stop: true}, {name: "compacted", stop: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cwd := t.TempDir()
			if err := assistant.WritePreparedInstructions(cwd, "fixture fixed", ""); err != nil {
				t.Fatal(err)
			}
			model := map[string]any{"launcher": "gw", "model": "example-model", "model_fingerprint": "fp", "is_main": true,
				"supervision_role": assistantwire.SupervisionRoleMain, "supervision_instructions": "fixture policy",
				"cache_keepalive": &assistantwire.CacheKeepalive{Enabled: true, IntervalMinutes: 55, MaxRequests: 24}}
			msg := maps.Clone(model)
			msg["cwd"], msg["text"] = cwd, "fixture"
			switch tc.name {
			case "model":
				model["model"] = "other-model"
			case "revoked":
				delete(model, "cache_keepalive")
			}
			state, send, checkAt := setup(t, model)
			if tc.legacy {
				id := newID()
				recordtest.Put(state, id, recordtest.Row{Cwd: cwd, Launcher: "gw", Model: "example-model", ModelFingerprint: "fp",
					IsMain: true, OriginKnown: true, SupervisionInstructions: "fixture policy", SupervisionRole: assistantwire.SupervisionRoleMain})
				msg["session_id"] = id
			}
			proc, renewals := send(msg)
			if proc == nil || proc.RunnerProc() == nil || proc.RunnerProc().Endpoints().CacheBase == "" {
				t.Fatal("no hosted cache proxy")
			}
			id := proc.ID()
			st, ok := state.Get(id)
			if !ok || (tc.legacy && id != msg["session_id"]) || st.Opening().Frozen() == tc.legacy || proc.Runs().FixedInstructions == "" {
				t.Fatal("wrong opening at start")
			}
			switch tc.name {
			case "frozen", "changed":
				if err := assistant.WritePreparedInstructions(cwd, "new fixed", ""); err != nil {
					t.Fatal(err)
				}
			case "compacted":
				state.ContextCompacted(id, newID)
			}
			at := time.Now()
			sweep := func(minute int) { checkAt(at.Add(time.Duration(minute) * time.Minute)) }
			sweep(1)
			proc.Stop()
			select {
			case <-proc.Exited():
			case <-time.After(10 * time.Second):
				t.Fatal("idle CLI did not exit")
			}
			for _, check := range []struct {
				minute int
				want   int32
			}{{54, 0}, {55, 1}, {109, 1}, {110, 2}} {
				sweep(check.minute)
				if tc.stop {
					check.want = 0
				}
				if got := renewals.Load(); got != check.want {
					t.Errorf("+%dm after first sweep and idle release: %d renewals, want %d", check.minute, got, check.want)
				}
			}
		})
	}
}
