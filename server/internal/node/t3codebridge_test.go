//go:build !node_shard || node_t3codebridge

package node

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/t3code"
	"github.com/nwverse/persona/server/internal/node/agentexec/t3code/visit/t3codevisittest"
	"github.com/nwverse/persona/server/internal/proto"
)

// fakeT3Code is a compact T3 Code server MCP/CLI stand-in for the *Node / RuntimeHost integration tests retained in
// package node. Pure bridge protocol, queue, title, picture, question and steer unit tests live in agentexec/t3code.
type fakeT3Code struct {
	t     *testing.T
	token string
	srv   *httptest.Server

	mu          sync.Mutex
	initialized bool
	pinged      bool
	interrupts  []string
	archived    []string
	sends       []string // "<thread> <message>"
	starts      []string // "<project> <message>"
	revoked     []string
	seen        t3codevisittest.StandIn // its RPC socket and the sessions issued for it

	threads   []map[string]any // what t3_thread_list answers (t3codeFakeThreads when nil)
	listCalls int              // t3_thread_list calls: one a refresh
	startID   string           // the thread `t3 thread start` makes ("thr-new" when "")

	allDefault  map[string]any // settings.json defaultModelSelection (setAllProjectsDefault)
	startModels []string       // "<project> <instance>/<model>"
	launches    []string       // "<how> <instance>/<model> <options> <runtimeMode>/<interactionMode>"

	// Full-access sign-in used when TestT3CodeBridgeSessionsAndOperations stops full-access thr-1.
	clients   map[string]string
	pairings  []string
	approved  map[string][2]string
	full      map[string]string
	fullIDs   map[string]string
	fullCalls []string
}

const t3codeFakeLaunched = "mcp:1b4e28ba-2fa1-41d2-883f-0016d3cca427"

func t3codeFakeProviders() []map[string]any {
	models := func(ids ...string) []map[string]any {
		out := []map[string]any{}
		for _, id := range ids {
			out = append(out, t3codeFakeModel(id))
		}
		return out
	}
	return []map[string]any{
		{"providerInstanceId": "codex", "driverKind": "codex", "displayName": "Codex", "models": models("gpt-5", "gpt-5-mini"), "constraints": []string{}},
		{"providerInstanceId": "claudeAgent", "driverKind": "claudeAgent", "displayName": "Claude",
			"models": models("claude-sonnet", "claude-opus"), "constraints": []string{}},
	}
}

func t3codeFakeModel(id string) map[string]any {
	opts := map[string][]any{
		"claude-sonnet": {map[string]any{"id": "effort", "values": []any{"low", "medium", "high", "xhigh", "max", "ultrathink"}, "default": "medium"}},
		"claude-opus":   {map[string]any{"id": "effort", "values": []any{"default", "low", "medium", "high"}, "default": "default"}},
		"gpt-5":         {map[string]any{"id": "reasoningEffort", "values": []any{"low", "medium", "high", "xhigh", "max", "ultra"}, "default": "low"}},
	}[id]
	if opts == nil {
		return map[string]any{"id": id}
	}
	return map[string]any{"id": id, "options": opts}
}

func t3codeFakeThreads() []map[string]any {
	return []map[string]any{
		{"threadId": "thr-1", "projectId": "proj-1", "title": "Tidy the build", "status": "running",
			"providerInstanceId": "claudeAgent", "model": "claude-sonnet", "runtimeMode": "full-access",
			"interactionMode": "default", "itemCount": 5, "updatedAt": "2026-11-20T10:00:00.000Z"},
		{"threadId": "thr-2", "projectId": "proj-2", "title": "", "status": "waiting",
			"providerInstanceId": "codex", "model": "gpt-5", "runtimeMode": "approval-required",
			"interactionMode": "plan", "itemCount": 0, "updatedAt": "2026-11-20T09:00:00.000Z"},
	}
}

func newFakeT3Code(t *testing.T) *fakeT3Code {
	f := &fakeT3Code{
		t:        t,
		token:    "synthetic-t3-token",
		clients:  map[string]string{},
		approved: map[string][2]string{},
		full:     map[string]string{},
		fullIDs:  map[string]string{},
	}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeT3Code) defaultOf(project string) any {
	if project == "proj-2" {
		return map[string]any{"instanceId": "codex", "model": "gpt-5-mini"}
	}
	return nil
}

func (f *fakeT3Code) startModel(project, instance, model string) (string, []string, error) {
	var opts []string
	if instance == "" {
		def, _ := f.defaultOf(project).(map[string]any)
		if def == nil {
			def = f.allDefault
		}
		if def == nil {
			return "", nil, errors.New("Pass modelSelection: the project has no default model.")
		}
		instance, model = fmt.Sprint(def["instanceId"]), fmt.Sprint(def["model"])
		list, _ := def["options"].([]map[string]any)
		for _, o := range list {
			opts = append(opts, fmt.Sprintf("%v=%v", o["id"], o["value"]))
		}
	}
	f.startModels = append(f.startModels, project+" "+instance+"/"+model)
	return instance + "/" + model, opts, nil
}

func (f *fakeT3Code) setAllProjectsDefault(t *testing.T, sel map[string]any) {
	t.Helper()
	f.mu.Lock()
	f.allDefault = sel
	f.mu.Unlock()
	raw, _ := json.Marshal(map[string]any{"defaultModelSelection": sel, "projectSettingsFolded": true})
	if err := os.WriteFile(filepath.Join(t3codeHome(), "userdata", "settings.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func (f *fakeT3Code) serve(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/ws" {
		f.seen.ServeHTTP(w, r)
		return
	}
	if r.URL.Path != "/mcp" {
		f.serveSignIn(w, r)
		return
	}
	auth := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	f.mu.Lock()
	_, fullAccess := f.full[auth]
	f.mu.Unlock()
	if auth != f.token && !fullAccess {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	if r.Header.Get("Origin") != "" {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	if r.Method == http.MethodDelete {
		w.WriteHeader(http.StatusOK)
		return
	}
	var msg struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		Params struct {
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
		} `json:"params"`
		Result json.RawMessage `json:"result"`
	}
	_ = json.NewDecoder(r.Body).Decode(&msg)
	switch {
	case msg.Method == "" && len(msg.Result) > 0:
		f.mu.Lock()
		f.pinged = true
		f.mu.Unlock()
		w.WriteHeader(http.StatusAccepted)
		return
	case msg.Method == "initialize":
		w.Header().Set("Mcp-Session-Id", "mcp-session-1")
		writeT3Result(w, msg.ID, map[string]any{"protocolVersion": "2025-03-26", "capabilities": map[string]any{}})
		return
	case msg.Method == "notifications/initialized":
		f.mu.Lock()
		f.initialized = true
		f.mu.Unlock()
		w.WriteHeader(http.StatusAccepted)
		return
	case r.Header.Get("Mcp-Session-Id") != "mcp-session-1":
		w.WriteHeader(http.StatusBadRequest)
		return
	case msg.Method == "tools/list":
		writeT3Result(w, msg.ID, map[string]any{"tools": []map[string]any{
			{"name": "t3_thread_list", "inputSchema": map[string]any{"type": "object", "properties": map[string]any{}}},
			{"name": "t3_thread_launch", "inputSchema": map[string]any{"type": "object", "properties": map[string]any{
				"projectId":     map[string]any{"type": "string"},
				"title":         map[string]any{"type": "string"},
				"message":       map[string]any{"type": "string"},
				"generateTitle": map[string]any{"type": "boolean"},
			}, "required": []string{"title"}}},
		}})
		return
	}
	args := msg.Params.Arguments
	if fullAccess && msg.Params.Name != "" {
		f.mu.Lock()
		f.fullCalls = append(f.fullCalls, strings.Join(slices.DeleteFunc([]string{msg.Params.Name, fmt.Sprint(args["action"]),
			fmt.Sprint(args["threadId"])}, func(s string) bool { return s == "<nil>" }), " "))
		f.mu.Unlock()
	}
	switch msg.Params.Name {
	case "t3_project_list":
		projects := []map[string]any{
			{"id": "proj-1", "title": "Demo App", "workspaceRoot": "/code/demo", "defaultModelSelection": f.defaultOf("proj-1")},
			{"id": "proj-2", "title": "Demo App Docs", "workspaceRoot": "/code/demo/docs", "defaultModelSelection": f.defaultOf("proj-2")},
		}
		writeT3Tool(w, msg.ID, map[string]any{"projects": projects, "nextCursor": nil})
	case "orchestrator_capabilities":
		writeT3Tool(w, msg.ID, map[string]any{"parentThreadId": nil, "runtimeMode": "approval-required", "interactionMode": "default",
			"providers": t3codeFakeProviders()})
	case "t3_thread_list":
		f.mu.Lock()
		src := f.threads
		f.listCalls++
		var threads []map[string]any
		if src != nil {
			threads = make([]map[string]any, len(src))
			for i, th := range src {
				threads[i] = maps.Clone(th)
			}
		}
		f.mu.Unlock()
		if threads == nil {
			threads = t3codeFakeThreads()
		}
		writeT3Tool(w, msg.ID, map[string]any{"threads": threads, "nextCursor": nil, "total": len(threads)})
	case "t3_thread_read":
		f.read(w, msg.ID, args)
	case "t3_pending_request":
		if args["action"] == "list" {
			writeT3Tool(w, msg.ID, map[string]any{"requestIds": []string{}})
			return
		}
		writeT3Failure(w, msg.ID, "invalid_request", "unknown action")
	case "t3_queue":
		writeT3Tool(w, msg.ID, map[string]any{"items": []map[string]any{}, "nextCursor": nil})
	case "t3_thread_interrupt":
		tid, _ := args["threadId"].(string)
		if tid == "thr-1" && !fullAccess {
			writeT3Failure(w, msg.ID, "runtime_mode_escalation_denied", "This session's access is approval-required.")
			return
		}
		f.mu.Lock()
		f.interrupts = append(f.interrupts, tid)
		f.mu.Unlock()
		writeT3Tool(w, msg.ID, map[string]any{"threadId": tid, "runId": "run-2", "status": "interrupt_requested"})
	case "t3_thread_organize":
		tid, _ := args["threadId"].(string)
		f.mu.Lock()
		f.archived = append(f.archived, fmt.Sprint(tid, " ", args["action"]))
		f.mu.Unlock()
		writeT3Tool(w, msg.ID, map[string]any{"sequence": 1})
	case "t3_thread_launch":
		f.mu.Lock()
		defer f.mu.Unlock()
		ceiling, how := "approval-required", "mcp"
		if fullAccess {
			ceiling, how = "full-access", "full"
		}
		mode := cmp.Or(fmt.Sprint(args["runtimeMode"]), ceiling)
		if args["runtimeMode"] == nil {
			mode = ceiling
		}
		sel, _ := args["modelSelection"].(map[string]any)
		instance, model := "", ""
		if sel != nil {
			instance, model = fmt.Sprint(sel["instanceId"]), fmt.Sprint(sel["model"])
		}
		ran, defOpts, err := f.startModel(fmt.Sprint(args["projectId"]), instance, model)
		if err != nil {
			writeT3Failure(w, msg.ID, "invalid_request", err.Error())
			return
		}
		interaction, _ := args["interactionMode"].(string)
		interaction = cmp.Or(interaction, "default")
		opts := defOpts
		if sel != nil {
			list, _ := sel["options"].([]any)
			for _, raw := range list {
				o, _ := raw.(map[string]any)
				opts = append(opts, fmt.Sprintf("%v=%v", o["id"], o["value"]))
			}
		}
		f.launches = append(f.launches, how+" "+ran+" "+cmp.Or(strings.Join(opts, ","), "-")+" "+mode+"/"+interaction)
		writeT3Tool(w, msg.ID, map[string]any{"threadId": t3codeFakeLaunched, "projectId": args["projectId"], "runId": "run-10", "status": "starting",
			"modelSelection": map[string]any{"instanceId": instance, "model": model}})
	default:
		writeT3Failure(w, msg.ID, "invalid_request", "unknown tool")
	}
}

func (f *fakeT3Code) serveSignIn(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	resource := f.srv.URL + "/mcp"
	f.mu.Lock()
	defer f.mu.Unlock()
	switch r.URL.Path {
	case "/oauth/mcp/register":
		var in struct {
			Name      string   `json:"client_name"`
			Redirects []string `json:"redirect_uris"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		id := fmt.Sprintf("client-%d", len(f.clients)+1)
		f.clients[id] = in.Name
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{"client_id": id, "client_name": in.Name, "redirect_uris": in.Redirects,
			"grant_types": []string{"authorization_code"}, "response_types": []string{"code"}, "token_endpoint_auth_method": "none"})
	case "/oauth/mcp/decision":
		var in struct {
			Authorization map[string]string `json:"authorization"`
			Decision      map[string]string `json:"decision"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		a, d := in.Authorization, in.Decision
		if f.clients[a["client_id"]] == "" || a["response_type"] != "code" || a["code_challenge_method"] != "S256" ||
			a["code_challenge"] == "" || a["resource"] != resource || d["_tag"] != "pairing-code" || d["access"] != "full-access" ||
			d["code"] != "PAIRCODE2345" || len(f.pairings) == 0 {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]any{"_tag": "AuthMcpApprovalError", "message": "Not approved."})
			return
		}
		code := fmt.Sprintf("code-%d", len(f.approved)+1)
		f.approved[code] = [2]string{a["client_id"], a["code_challenge"]}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"redirectTo": a["redirect_uri"] + "?code=" + code + "&state=" + a["state"] + "&iss=x"})
	case "/oauth/mcp/token":
		_ = r.ParseForm()
		got, ok := f.approved[r.PostForm.Get("code")]
		sum := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
		if !ok || got[0] != r.PostForm.Get("client_id") || got[1] != base64.RawURLEncoding.EncodeToString(sum[:]) ||
			r.PostForm.Get("grant_type") != "authorization_code" || r.PostForm.Get("resource") != resource {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": "invalid_grant", "error_description": "The code is invalid."})
			return
		}
		delete(f.approved, r.PostForm.Get("code"))
		token := fmt.Sprintf("synthetic-full-token-%d", len(f.fullIDs)+1)
		f.full[token] = f.clients[got[0]]
		f.fullIDs[fmt.Sprintf("sess-full-%d", len(f.fullIDs)+1)] = token
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": token, "token_type": "Bearer", "expires_in": 2592000,
			"scope": "orchestration:read orchestration:operate"})
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func (f *fakeT3Code) read(w http.ResponseWriter, id json.RawMessage, args map[string]any) {
	text := func(s string) *string { return &s }
	all := []map[string]any{
		{"position": 0, "itemId": "i0", "type": "user_message", "status": "completed", "text": text("Tidy the build please"), "updatedAt": "2026-11-20T09:59:00.000Z"},
		{"position": 1, "itemId": "i1", "type": "reasoning", "status": "completed", "text": text("Looking at the Makefile"), "updatedAt": "2026-11-20T09:59:01.000Z"},
		{"position": 2, "itemId": "i2", "type": "command_execution", "status": "completed", "title": text("make lint"), "text": text("ok"), "updatedAt": "2026-11-20T09:59:02.000Z"},
		{"position": 3, "itemId": "i3", "type": "checkpoint", "status": "completed", "updatedAt": "2026-11-20T09:59:03.000Z"},
		{"position": 4, "itemId": "i4", "type": "assistant_message", "status": "completed", "text": text("The build "), "textTruncated": true, "nextTextOffset": 10, "updatedAt": "2026-11-20T09:59:04.000Z"},
	}
	limit := min(2, int(args["limit"].(float64)))
	end := len(all)
	if v, ok := args["beforePosition"].(float64); ok {
		end = int(v)
	}
	start := max(0, end-limit)
	if v, ok := args["afterPosition"].(float64); ok {
		start = int(v) + 1
		end = min(len(all), start+limit)
	}
	page := all[start:end]
	if args["itemId"] == "i4" && args["textOffset"] == float64(10) {
		page = []map[string]any{{"position": 4, "itemId": "i4", "type": "assistant_message", "text": "is tidy."}}
	}
	var next any
	if len(page) > 0 {
		next = page[len(page)-1]["position"]
	}
	tid, _ := args["threadId"].(string)
	thread := map[string]any{"threadId": tid, "itemCount": len(all), "activeRunId": nil}
	if tid != "thr-2" {
		thread["pendingRequestCount"] = 0
	}
	res := map[string]any{"thread": thread, "recentRuns": []any{}, "items": page, "nextPosition": next,
		"hasMore": len(page) > 0 && page[len(page)-1]["position"].(int) < len(all)-1}
	raw, _ := json.Marshal(res)
	w.Header().Set("Content-Type", "text/event-stream")
	_, _ = fmt.Fprintf(w, "event: message\ndata: {\"jsonrpc\":\"2.0\",\"id\":\"srv-1\",\"method\":\"ping\"}\n\n")
	body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{
		"content": []map[string]any{{"type": "text", "text": string(raw)}}, "structuredContent": json.RawMessage(raw)}})
	_, _ = fmt.Fprintf(w, "event: message\ndata: %s\n\n", body)
}

func writeT3Result(w http.ResponseWriter, id json.RawMessage, result any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": id, "result": result})
}

func writeT3Tool(w http.ResponseWriter, id json.RawMessage, structured any) {
	raw, _ := json.Marshal(structured)
	writeT3Result(w, id, map[string]any{"content": []map[string]any{{"type": "text", "text": string(raw)}}, "structuredContent": structured})
}

func writeT3Failure(w http.ResponseWriter, id json.RawMessage, code, message string) {
	raw, _ := json.Marshal(map[string]any{"_tag": "OrchestratorMcpFailure", "code": code, "message": message})
	writeT3Result(w, id, map[string]any{"isError": true, "content": []map[string]any{{"type": "text", "text": string(raw)}}})
}

func (f *fakeT3Code) cli(_ context.Context, stdin string, args ...string) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	joined := strings.Join(args, " ")
	switch {
	case strings.Contains(joined, "--label Persona read marks") || strings.HasPrefix(joined, "auth session revoke seen-"):
		return f.seen.Run(context.Background(), stdin, args...)
	case strings.HasPrefix(joined, "auth session issue "):
		if !strings.Contains(joined, "--subject mcp-client") || !strings.Contains(joined, "--json") {
			return nil, errors.New("t3 auth: unexpected flags " + joined)
		}
		return json.Marshal(map[string]any{"sessionId": "sess-1", "token": f.token, "expiresAt": "2026-11-28T00:00:00.000Z"})
	case strings.HasPrefix(joined, "auth session revoke "):
		sid := args[len(args)-1]
		f.revoked = append(f.revoked, sid)
		delete(f.full, f.fullIDs[sid])
		return []byte("{}"), nil
	case joined == "auth session list --json":
		list := []map[string]any{{"sessionId": "sess-1", "client": map[string]any{"label": "Persona"}}}
		for _, sid := range slices.Sorted(maps.Keys(f.fullIDs)) {
			if label, ok := f.full[f.fullIDs[sid]]; ok {
				list = append(list, map[string]any{"sessionId": sid, "client": map[string]any{"label": label}})
			}
		}
		return json.Marshal(list)
	case strings.HasPrefix(joined, "auth pairing create "):
		label, ok := strings.CutPrefix(joined[strings.Index(joined, "--label "):], "--label ")
		label = strings.TrimSuffix(label, " --json")
		if !ok || !strings.HasSuffix(joined, " --json") {
			return nil, errors.New("t3 auth: unexpected flags " + joined)
		}
		f.pairings = append(f.pairings, label)
		return json.Marshal(map[string]any{"id": "pair-1", "credential": "PAIRCODE2345", "label": label})
	case strings.HasPrefix(joined, "thread send --json "):
		f.sends = append(f.sends, args[3]+" "+stdin)
		return json.Marshal(map[string]any{"threadId": args[3], "status": "started", "delivery": "started"})
	case strings.HasPrefix(joined, "thread start --json "):
		rest, flags, opts := args[3:], map[string]string{}, []string{}
		for len(rest) > 2 && strings.HasPrefix(rest[0], "--") {
			if v, ok := strings.CutPrefix(rest[0], "--title="); ok {
				flags["--title"], rest = v, rest[1:]
				continue
			}
			switch rest[0] {
			case "--generate-title":
				rest = rest[1:]
				continue
			case "--option":
				opts = append(opts, rest[1])
			default:
				flags[rest[0]] = rest[1]
			}
			rest = rest[2:]
		}
		project := rest[0]
		ran, defOpts, err := f.startModel(project, flags["--provider"], flags["--model"])
		if err != nil {
			return nil, errors.New("t3 thread: " + err.Error())
		}
		opts = append(opts, defOpts...)
		f.launches = append(f.launches, "cli "+ran+" "+cmp.Or(strings.Join(opts, ","), "-")+" full-access/default")
		f.starts = append(f.starts, project+" "+stdin)
		return json.Marshal(map[string]any{"threadId": cmp.Or(f.startID, "thr-new"), "projectId": project, "runId": "run-9"})
	}
	return nil, errors.New("t3: unexpected command " + joined)
}

// useFakeT3Code points the bridge's discovery and command line at f: a T3 home whose state names f's server.
func useFakeT3Code(t *testing.T, f *fakeT3Code) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("T3CODE_HOME", home)
	if err := os.MkdirAll(filepath.Join(home, "userdata"), 0o755); err != nil {
		t.Fatal(err)
	}
	st, _ := json.Marshal(map[string]any{"version": 1, "pid": os.Getpid(), "port": 1, "origin": f.srv.URL, "serverVersion": "0.1.11"})
	if err := os.WriteFile(filepath.Join(home, "userdata", "server-runtime.json"), st, 0o600); err != nil {
		t.Fatal(err)
	}
	swap(t, &t3codeBin, func() string { return "/fake/bin/t3" })
	swap(t, &t3code.Bin, func() string { return "/fake/bin/t3" })
	swap(t, &t3code.Run, f.cli)
	swap(t, &t3code.Alive, func(int) bool { return true })
	swap(t, &t3code.PollInterval, 30*time.Millisecond)
	swap(t, &t3code.RestartInterval, 30*time.Millisecond)
}

// useT3CodeEngine makes T3 Code n's engine, its bridge stopped when the test ends.
func useT3CodeEngine(t *testing.T, n *Node) {
	t.Helper()
	if _, err := nodeCall(t, n, "engine.use", map[string]any{"engine": proto.EngineT3Code}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { n.runtimeHost.setT3CodeBridge(false) })
}

// startT3CodeNode runs a node on f with T3 Code as its engine, its threads listed.
func startT3CodeNode(t *testing.T, f *fakeT3Code) *Node {
	t.Helper()
	useFakeT3Code(t, f)
	n, _ := runtimeNode(t)
	useT3CodeEngine(t, n)
	waitFor(t, "T3 Code threads listed", func() bool { return listed(t, n)["t3code-thr-1"].SessionID != "" })
	return n
}

func TestT3CodeEngineDetected(t *testing.T) {
	n, _ := runtimeNode(t)
	t.Setenv("T3CODE_HOME", t.TempDir())
	swap(t, &t3codeBin, func() string { return "" })
	if e := n.t3codeEngine(context.Background()); e.ID != proto.EngineT3Code || e.Name != "T3 Code" || e.Available {
		t.Fatalf("without T3 Code: %+v", e)
	}
	t3codeBin = func() string { return "/fake/bin/t3" }
	if e := n.t3codeEngine(context.Background()); !e.Available || e.Version != "" {
		t.Fatalf("t3 installed, server not running: %+v", e)
	}

	f := newFakeT3Code(t)
	useFakeT3Code(t, f)
	t3codeBin = func() string { return "" }
	if e := n.t3codeEngine(context.Background()); !e.Available || e.Version != "0.1.11" || !strings.Contains(e.Note, "t3") {
		t.Fatalf("server running without the t3 command line: %+v", e)
	}

	var found bool
	for _, x := range n.engines(context.Background(), "") {
		found = found || x.ID == proto.EngineT3Code
	}
	if !found {
		t.Fatal("node.info's engines leave T3 Code out")
	}
}

func TestT3CodeBridgeSessionsAndOperations(t *testing.T) {
	f := newFakeT3Code(t)
	useFakeT3Code(t, f)
	n, _ := runtimeNode(t)
	if _, err := nodeCall(t, n, "engine.use", map[string]any{"engine": proto.EngineT3Code}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { n.runtimeHost.setT3CodeBridge(false) })

	waitFor(t, "T3 Code threads listed", func() bool {
		m := listed(t, n)
		return m["t3code-thr-1"].SessionID != "" && m["t3code-thr-2"].SessionID != ""
	})
	got := listed(t, n)
	s1, s2 := got["t3code-thr-1"], got["t3code-thr-2"]
	if s1.Host != proto.EngineT3Code || s1.Title != "Tidy the build" || s1.Cwd != "/code/demo" || s1.SpaceName != "Demo App" ||
		s1.Agent != "claude" || s1.Status != proto.StatusWorking || s1.PermissionMode != proto.ModeBypass || s1.Model != "claude-sonnet" {
		t.Fatalf("thr-1 = %+v", s1)
	}
	if s2.Title != "Demo App Docs" || s2.Status != proto.StatusBlocked || s2.PermissionMode != "plan" || s2.Agent != "codex" {
		t.Fatalf("thr-2 = %+v", s2)
	}

	raw, err := nodeCall(t, n, "session.items", map[string]any{"session_id": "t3code-thr-1", "limit": 50})
	if err != nil {
		t.Fatal(err)
	}
	var page struct {
		Items   []proto.Item `json:"items"`
		ToSeq   int          `json:"to_seq"`
		HasMore bool         `json:"has_more"`
	}
	_ = json.Unmarshal(raw, &page)
	if page.ToSeq != 5 || page.HasMore || len(page.Items) != 4 {
		t.Fatalf("page = %+v", page)
	}
	if it := page.Items[0]; it.Role != "user" || it.Kind != proto.KindText || it.Text != "Tidy the build please" || it.Seq != 1 {
		t.Fatalf("first item = %+v", it)
	}
	if it := page.Items[1]; it.Kind != proto.KindThinking {
		t.Fatalf("reasoning = %+v", it)
	}
	if it := page.Items[2]; it.Kind != proto.KindToolUse || it.ToolName != "make lint" {
		t.Fatalf("command = %+v", it)
	}
	if it := page.Items[3]; it.Role != "assistant" || it.Text != "The build is tidy." || it.Seq != 5 {
		t.Fatalf("last item = %+v", it)
	}

	raw, err = nodeCall(t, n, "session.items", map[string]any{"session_id": "t3code-thr-1", "limit": 2})
	if err != nil {
		t.Fatal(err)
	}
	page.Items = nil
	_ = json.Unmarshal(raw, &page)
	if !page.HasMore || len(page.Items) != 1 || page.Items[0].Seq != 5 {
		t.Fatalf("last two positions = %+v", page)
	}

	if _, err := nodeCall(t, n, "session.send", map[string]any{"session_id": "t3code-thr-1", "text": "also the tests", "client_msg_id": "msg-1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := nodeCall(t, n, "session.interrupt", map[string]any{"session_id": "t3code-thr-1"}); err != nil {
		t.Fatalf("interrupting a full-access thread: %v", err) // with a full-access session of its own
	}
	if _, err := nodeCall(t, n, "session.interrupt", map[string]any{"session_id": "t3code-thr-2"}); err != nil {
		t.Fatal(err)
	}
	if _, err := nodeCall(t, n, "session.close", map[string]any{"session_id": "t3code-thr-2"}); err != nil {
		t.Fatal(err)
	}
	if _, err := nodeCall(t, n, "session.start", map[string]any{"cwd": "/code/demo/docs/guide", "prompt": "Write the guide"}); err != nil {
		t.Fatal(err)
	}
	if _, err := nodeCall(t, n, "session.start", map[string]any{"cwd": "/elsewhere", "prompt": "Nothing"}); err == nil {
		t.Fatal("a start outside every T3 project was taken")
	}

	f.mu.Lock()
	if !f.initialized || !f.pinged {
		t.Errorf("initialized=%v pinged=%v", f.initialized, f.pinged)
	}
	if len(f.sends) != 1 || f.sends[0] != "thr-1 also the tests" {
		t.Errorf("sends = %q", f.sends)
	}
	if !slices.Equal(f.interrupts, []string{"thr-1", "thr-2"}) || len(f.archived) != 1 || f.archived[0] != "thr-2 archive" {
		t.Errorf("interrupts = %q archived = %q", f.interrupts, f.archived)
	}
	if len(f.starts) != 1 || f.starts[0] != "proj-2 Write the guide" { // the deepest project holding the folder
		t.Errorf("starts = %q", f.starts)
	}
	if len(f.pairings) != 1 || !strings.HasPrefix(f.pairings[0], "Persona stop ") || !slices.Equal(f.fullCalls, []string{"t3_thread_interrupt thr-1"}) {
		t.Errorf("pairings = %q, full-access calls = %q: want one sign-in, for stopping thr-1", f.pairings, f.fullCalls)
	}
	f.mu.Unlock()

	n.runtimeHost.setT3CodeBridge(false)
	f.mu.Lock()
	defer f.mu.Unlock()
	if !slices.Equal(f.revoked, []string{"sess-full-1", "sess-1"}) { // the stop's session, then the bridge's
		t.Errorf("the bridge's session was not revoked when it stopped: %q", f.revoked)
	}
}

// A Codex runtime's capabilities decide whether it receives a native steer
// or an interrupt followed by an ordinary message.
func TestRuntimeSteerCapForwarding(t *testing.T) {
	n, _ := runtimeNode(t)
	for _, id := range []string{"withsteer", "nosteer"} {
		native := id == "withsteer"
		caps := map[string]any{"send": true, "interrupt": true, "steer": native}
		rt := dialRuntime(t, n, map[string]any{"runtime": id, "agent": "codex", "caps": caps})
		rt.mu.Lock()
		rt.answer = func(method string, _ json.RawMessage) (any, error) {
			return map[string]bool{"ok": true, "settled": method == "session.interrupt"}, nil
		}
		rt.mu.Unlock()
		if err := rt.peer.Notify("runtime.sessions", map[string]any{
			"sessions": []map[string]any{{"session_id": id + "-s1", "title": id, "status": proto.StatusWorking}},
		}); err != nil {
			t.Fatal(err)
		}
		waitFor(t, id+" listed", func() bool { return listed(t, n)[id+"-s1"].SessionID != "" })
		if _, err := nodeCall(t, n, "session.send", map[string]any{
			"session_id": id + "-s1", "text": "hello", "steer": true, "client_msg_id": "m-" + id,
		}); err != nil {
			t.Fatalf("session.send %s: %v", id, err)
		}
		sent, stops := rt.got("session.send"), rt.got("session.interrupt")
		if len(sent) != 1 || strings.Contains(string(sent[0]), `"steer":true`) != native || len(stops) > 1 || (len(stops) == 0) != native {
			t.Fatalf("%s got sends %s, interrupts %s", id, sent, stops)
		}
	}
}
