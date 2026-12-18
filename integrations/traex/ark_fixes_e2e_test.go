package traex_test

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/integrations/codex-sdk-go/appserver"
	runtimesdk "github.com/nwverse/persona/integrations/runtime-sdk-go"

	"github.com/nwverse/persona/integrations/traex/internal/apprun"
	"github.com/nwverse/persona/integrations/traex/internal/driver"
)

// tinyPNG is a valid 1x1 PNG used by the image forwarding regression.
const tinyPNG = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg=="

type arkAuditRecord struct {
	Dir    string          `json:"dir"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
}

func (h *e2eHarness) arkAudit() []arkAuditRecord {
	raw, err := os.ReadFile(h.audit)
	if err != nil {
		return nil
	}
	var recs []arkAuditRecord
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var rec arkAuditRecord
		if json.Unmarshal([]byte(line), &rec) == nil {
			recs = append(recs, rec)
		}
	}
	return recs
}

func (h *e2eHarness) arkInParams(method string) []map[string]any {
	var out []map[string]any
	for _, rec := range h.arkAudit() {
		if rec.Dir != "in" || rec.Method != method {
			continue
		}
		var p map[string]any
		if len(rec.Params) > 0 && json.Unmarshal(rec.Params, &p) == nil {
			out = append(out, p)
		}
	}
	return out
}

func paramsContainingText(params []map[string]any, want string) map[string]any {
	for _, p := range params {
		raw, _ := json.Marshal(p["input"])
		if strings.Contains(string(raw), want) {
			return p
		}
	}
	return nil
}

func writeArkRollout(t *testing.T, home, id string, mod time.Time) {
	t.Helper()
	day := filepath.Join(home, "sessions", "2026", "12", "18")
	if err := os.MkdirAll(day, 0o755); err != nil {
		t.Fatal(err)
	}
	meta := `{"timestamp":"2026-12-18T09:00:00Z","type":"session_meta","payload":{"id":"` + id + `","cwd":"/work/ark"}}` + "\n"
	user := `{"timestamp":"2026-12-18T09:00:05Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"ark question ` + id + `"}]}}` + "\n"
	asst := `{"timestamp":"2026-12-18T09:00:06Z","type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ark answer ` + id + `"}]}}` + "\n"
	path := filepath.Join(day, "rollout-2026-12-18T09-00-00-"+id+".jsonl")
	if err := os.WriteFile(path, []byte(meta+user+asst), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, mod, mod); err != nil {
		t.Fatal(err)
	}
}

// rebuildDriver starts a second driver over the same home/node, used by the
// restart-persistence regression.
func (h *e2eHarness) rebuildDriver(t *testing.T, mutate func(*driver.Config)) (*driver.Driver, context.CancelFunc) {
	t.Helper()
	cfg := driver.Config{
		SocketPath:   h.node.SocketPath,
		Home:         h.home,
		Bin:          h.exe,
		Version:      "e2e-test",
		CLIVersion:   "traex 0.215.0-fake",
		PollInterval: 40 * time.Millisecond,
		BaseRetry:    40 * time.Millisecond,
		MaxRetry:     200 * time.Millisecond,
		VersionProbe: func(context.Context) (string, error) { return "traex 0.215.0-fake", nil },
		NewAppServer: func(ctx context.Context, events appserver.EventHandler, approval appserver.ApprovalHandler) (*apprun.Server, error) {
			return apprun.Start(ctx, apprun.Config{
				Bin:          h.exe,
				Home:         h.home,
				StartTimeout: 10 * time.Second,
				Stderr:       io.Discard,
				Env: []string{
					fakeAppEnv + "=1",
					"TRAEX_FAKE_AUDIT=" + h.audit,
				},
				NewClient: func(tr appserver.Transport) *appserver.Client {
					return appserver.NewClient(tr,
						appserver.WithEventHandler(events),
						appserver.WithApprovalHandler(approval))
				},
			})
		},
	}
	if mutate != nil {
		mutate(&cfg)
	}
	d, err := driver.New(cfg)
	if err != nil {
		t.Fatalf("rebuild driver.New: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	if err := d.Start(ctx); err != nil {
		t.Fatalf("rebuild driver.Start: %v", err)
	}
	readyCtx, readyCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer readyCancel()
	if _, err := d.WaitReady(readyCtx); err != nil {
		t.Fatalf("rebuild driver not ready: %v", err)
	}
	return d, cancel
}

// TestW73bPlanPolicyModesImages covers P1-1, P2-4, P2-8 and the mapping part
// of P2-11 through the real runtime.sock + fake app-server.
func TestW73bPlanPolicyModesImages(t *testing.T) {
	h := newHarness(t, func(context.Context, string, *appserver.ApprovalRequest) (driver.ApprovalDecision, string, error) {
		return driver.DecisionAccept, "", nil
	})
	defer h.driver.Close()
	ctx := context.Background()

	// P1-1: plan mode must send readOnly sandbox on thread/start AND turn/start.
	if err := h.call(ctx, "session.start", map[string]any{
		"session_id":      "ark-plan-1",
		"cwd":             "/work/ark-plan",
		"prompt":          "plan readonly check",
		"permission_mode": "plan",
	}, nil); err != nil {
		t.Fatalf("plan start: %v", err)
	}
	waitFor(t, 5*time.Second, func() bool {
		return len(h.arkInParams("thread/start")) > 0 && len(h.arkInParams("turn/start")) > 0
	}, "plan thread/start and turn/start audited")

	threadStarts := h.arkInParams("thread/start")
	var planThread map[string]any
	for _, p := range threadStarts {
		if p["cwd"] == "/work/ark-plan" {
			planThread = p
		}
	}
	if planThread == nil {
		t.Fatalf("no thread/start for plan cwd; audit=%s", mustAuditJSON(h))
	}
	if planThread["approvalPolicy"] != "never" {
		t.Fatalf("plan thread approvalPolicy = %v, want never", planThread["approvalPolicy"])
	}
	sb, ok := planThread["sandboxPolicy"].(map[string]any)
	if !ok || sb["type"] != "readOnly" {
		t.Fatalf("plan thread sandboxPolicy = %#v, want readOnly", planThread["sandboxPolicy"])
	}
	if net, _ := sb["networkAccess"].(bool); !net {
		t.Fatal("plan readOnly sandbox should allow networkAccess")
	}

	turnStarts := h.arkInParams("turn/start")
	planTurn := paramsContainingText(turnStarts, "plan readonly check")
	if planTurn == nil {
		t.Fatal("plan turn/start not audited with its input text")
	}
	if planTurn["approvalPolicy"] != "never" {
		t.Fatalf("plan turn approvalPolicy = %v, want never", planTurn["approvalPolicy"])
	}
	tsb, ok := planTurn["sandboxPolicy"].(map[string]any)
	if !ok || tsb["type"] != "readOnly" {
		t.Fatalf("plan turn sandboxPolicy = %#v, want readOnly", planTurn["sandboxPolicy"])
	}

	// P1-1 resume path: a resumed plan turn must still carry readOnly on
	// turn/start even though thread/start is not re-sent.
	resumePlanID := "aaaaaaaa-7777-4777-8777-aaaaaaaaaaaa"
	writeArkRollout(t, h.home, resumePlanID, time.Now().Add(-time.Hour))
	if err := h.call(ctx, "session.start", map[string]any{
		"session_id":      "ark-plan-resume",
		"resume":          resumePlanID,
		"prompt":          "resume plan readonly check",
		"permission_mode": "plan",
	}, nil); err != nil {
		t.Fatalf("plan resume start: %v", err)
	}
	waitFor(t, 5*time.Second, func() bool {
		return paramsContainingText(h.arkInParams("turn/start"), "resume plan readonly check") != nil
	}, "resumed plan turn/start audited")
	resumeTurn := paramsContainingText(h.arkInParams("turn/start"), "resume plan readonly check")
	if resumeTurn["approvalPolicy"] != "never" {
		t.Fatalf("resume plan turn approval = %v want never", resumeTurn["approvalPolicy"])
	}
	rtsb, ok := resumeTurn["sandboxPolicy"].(map[string]any)
	if !ok || rtsb["type"] != "readOnly" {
		t.Fatalf("resume plan turn sandbox = %#v want readOnly", resumeTurn["sandboxPolicy"])
	}

	// P2-4: modes updates model/effort and forwards thread/settings/update;
	// switching to auto applies workspaceWrite/on-request to the next turn.
	var modesRes map[string]any
	if err := h.call(ctx, "session.modes", map[string]any{
		"session_id":      "ark-plan-1",
		"permission_mode": "auto",
		"model":           "gpt-5",
		"effort":          "high",
	}, &modesRes); err != nil {
		t.Fatalf("session.modes: %v", err)
	}
	if modesRes["permission_mode"] != "auto" {
		t.Fatalf("modes result = %v", modesRes)
	}
	waitFor(t, 5*time.Second, func() bool {
		for _, p := range h.arkInParams("thread/settings/update") {
			if p["model"] == "gpt-5" && p["effort"] == "high" {
				return true
			}
		}
		return false
	}, "thread/settings/update with model+effort")

	if err := h.call(ctx, "session.send", map[string]any{
		"session_id":    "ark-plan-1",
		"text":          "auto mode turn",
		"client_msg_id": "ark-msg-auto-1",
	}, nil); err != nil {
		t.Fatalf("send after modes: %v", err)
	}
	waitFor(t, 5*time.Second, func() bool {
		return paramsContainingText(h.arkInParams("turn/start"), "auto mode turn") != nil
	}, "auto-mode turn/start audited")
	autoTurn := paramsContainingText(h.arkInParams("turn/start"), "auto mode turn")
	if autoTurn["approvalPolicy"] != "on-request" {
		t.Fatalf("auto turn approval = %v want on-request", autoTurn["approvalPolicy"])
	}
	asb, _ := autoTurn["sandboxPolicy"].(map[string]any)
	if asb["type"] != "workspaceWrite" {
		t.Fatalf("auto turn sandbox = %v want workspaceWrite", autoTurn["sandboxPolicy"])
	}

	// P2-8: image-only start materializes a private localImage input.
	if err := h.call(ctx, "session.start", map[string]any{
		"session_id": "ark-img-1",
		"cwd":        "/work/ark-img",
		"images": []map[string]any{{
			"mime": "image/png", "data": tinyPNG, "name": "shot.png",
		}},
	}, nil); err != nil {
		t.Fatalf("image start: %v", err)
	}
	waitFor(t, 5*time.Second, func() bool {
		return paramsContainingImage(h.arkInParams("turn/start")) != nil
	}, "image turn/start with localImage")
	imgTurn := paramsContainingImage(h.arkInParams("turn/start"))
	input, _ := imgTurn["input"].([]any)
	var imagePath string
	for _, in := range input {
		block, _ := in.(map[string]any)
		if block["type"] == "localImage" {
			imagePath, _ = block["path"].(string)
		}
	}
	if imagePath == "" {
		t.Fatalf("no localImage path in input %#v", input)
	}
	info, err := os.Stat(imagePath)
	if err != nil {
		t.Fatalf("materialized image missing: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("image perm = %o want 0600", info.Mode().Perm())
	}

	// Image + text send carries both blocks.
	if err := h.call(ctx, "session.send", map[string]any{
		"session_id":    "ark-img-1",
		"text":          "describe this",
		"client_msg_id": "ark-msg-img-1",
		"images": []map[string]any{{
			"mime": "image/png", "data": tinyPNG,
		}},
	}, nil); err != nil {
		t.Fatalf("image send: %v", err)
	}
	waitFor(t, 5*time.Second, func() bool {
		p := paramsContainingText(h.arkInParams("turn/start"), "describe this")
		return p != nil && paramsHasLocalImage(p)
	}, "image+text turn carries both blocks")

	// P2-11: the node alias is the row id; the app-server thread id is mapped.
	var listResp struct {
		Sessions []runtimesdk.SessionRow `json:"sessions"`
	}
	if err := h.call(ctx, "session.list", map[string]any{}, &listResp); err != nil {
		t.Fatalf("session.list: %v", err)
	}
	var foundPlan bool
	for _, row := range listResp.Sessions {
		if row.SessionID == "ark-plan-1" {
			foundPlan = true
			if !row.StartedByPersona {
				t.Fatal("persona-started row must be started_by_persona=true")
			}
		}
		if strings.HasPrefix(row.SessionID, "thread-") {
			t.Fatalf("raw app-server thread id leaked as row id: %s", row.SessionID)
		}
	}
	if !foundPlan {
		t.Fatal("ark-plan-1 missing from session.list under its node id")
	}
}

func paramsContainingImage(params []map[string]any) map[string]any {
	for _, p := range params {
		if paramsHasLocalImage(p) {
			return p
		}
	}
	return nil
}

func paramsHasLocalImage(p map[string]any) bool {
	input, ok := p["input"].([]any)
	if !ok {
		return false
	}
	for _, in := range input {
		if block, ok := in.(map[string]any); ok && block["type"] == "localImage" {
			return true
		}
	}
	return false
}

func mustAuditJSON(h *e2eHarness) string {
	b, _ := json.Marshal(h.arkAudit())
	return string(b)
}

// TestW73bWatchPagingHistory covers P1-2, P2-5 and P2-6 over the wire.
func TestW73bWatchPagingHistory(t *testing.T) {
	h := newHarness(t, nil)
	defer h.driver.Close()
	ctx := context.Background()

	seedID := "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	writeRolloutSeed(t, h.home, seedID, false)

	// Additional fixed-time sessions for history ordering/cursor.
	base := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	idA := "aaaaaaaa-1111-4111-8111-aaaaaaaaaaaa"
	idB := "bbbbbbbb-2222-4222-8222-bbbbbbbbbbbb"
	idC := "cccccccc-3333-4333-8333-cccccccccccc"
	writeArkRollout(t, h.home, idA, base)
	writeArkRollout(t, h.home, idB, base.Add(time.Hour))
	writeArkRollout(t, h.home, idC, base.Add(2*time.Hour))

	// Let the watcher discover the seed before watch backfill.
	waitFor(t, 5*time.Second, func() bool {
		var resp itemsPageResp
		return h.call(ctx, "session.items", map[string]any{"session_id": seedID}, &resp) == nil && resp.ToSeq == 2
	}, "seed readable with to_seq=2")

	// P1-2: default backward window truthful flags.
	var page itemsPageResp
	if err := h.call(ctx, "session.items", map[string]any{"session_id": seedID}, &page); err != nil {
		t.Fatalf("items: %v", err)
	}
	if len(page.Items) != 2 || page.ToSeq != 2 || page.HasMore || page.MoreAfter {
		t.Fatalf("default page = %+v", page)
	}
	if page.History == "" {
		t.Fatal("history token required")
	}

	// after_seq catch-up.
	if err := h.call(ctx, "session.items", map[string]any{"session_id": seedID, "after_seq": 1}, &page); err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 1 || page.Items[0].Seq != 2 || page.ToSeq != 2 || page.MoreAfter || page.HasMore || page.FromSeq != 1 {
		t.Fatalf("after page = %+v", page)
	}

	// before_seq reports the actual window end.
	if err := h.call(ctx, "session.items", map[string]any{"session_id": seedID, "before_seq": 2, "limit": 1}, &page); err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 1 || page.Items[0].Seq != 1 || page.ToSeq != 1 || !page.MoreAfter {
		t.Fatalf("before page = %+v", page)
	}

	// Range uses the canonical "more" field and exact window.
	if err := h.call(ctx, "session.items", map[string]any{
		"session_id": seedID, "from_seq": 1, "through_seq": 2,
	}, &page); err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 2 || page.More || page.ToSeq != 2 {
		t.Fatalf("range page = %+v", page)
	}

	// P2-5: watch with since_seq backfills as a session.items notification.
	if err := h.call(ctx, "session.watch", map[string]any{
		"session_id": seedID, "since_seq": 1,
	}, nil); err != nil {
		t.Fatalf("session.watch: %v", err)
	}
	waitFor(t, 5*time.Second, func() bool {
		for _, ev := range h.node.EventsNamed("session.items") {
			var batch runtimesdk.SessionItemsEvent
			if json.Unmarshal(ev.Params, &batch) != nil || batch.SessionID != seedID {
				continue
			}
			for _, it := range batch.Items {
				if it.Seq == 2 && strings.Contains(it.Text, "seed answer") {
					return true
				}
			}
		}
		return false
	}, "watch since_seq backfill")

	// Idempotent re-watch and unwatch never return unsupported.
	if err := h.call(ctx, "session.watch", map[string]any{
		"session_id": seedID, "since_seq": 0,
	}, nil); err != nil {
		t.Fatalf("rewatch: %v", err)
	}
	if err := h.call(ctx, "session.unwatch", map[string]any{"session_id": seedID}, nil); err != nil {
		t.Fatalf("unwatch: %v", err)
	}
	if err := h.call(ctx, "session.unwatch", map[string]any{"session_id": seedID}, nil); err != nil {
		t.Fatalf("unwatch idempotent: %v", err)
	}

	// P2-6: history keyset pagination walks newest-first and terminates.
	since := base.Add(-time.Hour).Format(time.RFC3339Nano)
	until := base.Add(3 * time.Hour).Format(time.RFC3339Nano)
	var cursor string
	var collected []string
	for i := 0; i < 10; i++ {
		params := map[string]any{"since": since, "until": until, "limit": 1}
		if cursor != "" {
			params["cursor"] = cursor
		}
		var hist historyWireResp
		if err := h.call(ctx, "sessions.history", params, &hist); err != nil {
			t.Fatalf("history page %d: %v", i, err)
		}
		if !hist.Complete {
			t.Fatal("history complete must be true")
		}
		for _, r := range hist.Rows {
			collected = append(collected, r.SessionID)
		}
		cursor = hist.NextCursor
		if cursor == "" {
			break
		}
	}
	positions := map[string]int{}
	for idx, id := range collected {
		if _, ok := positions[id]; !ok {
			positions[id] = idx
		}
	}
	if positions[idC] >= positions[idB] || positions[idB] >= positions[idA] {
		t.Fatalf("history order wrong: collected=%v positions=%v want %s before %s before %s", collected, positions, idC, idB, idA)
	}
}

type itemsPageResp struct {
	Items     []runtimesdk.SessionItem `json:"items"`
	ToSeq     int64                    `json:"to_seq"`
	FromSeq   int64                    `json:"from_seq"`
	HasMore   bool                     `json:"has_more"`
	MoreAfter bool                     `json:"more_after"`
	More      bool                     `json:"more"`
	History   string                   `json:"history"`
}

type historyWireResp struct {
	Rows       []runtimesdk.SessionRow `json:"rows"`
	NextCursor string                  `json:"next_cursor"`
	Complete   bool                    `json:"complete"`
}

// TestW73bStartedByPersonaRestart covers P2-7 (and durable P2-11 mapping).
func TestW73bStartedByPersonaRestart(t *testing.T) {
	h := newHarness(t, nil)
	ctx := context.Background()

	restartID := "dddddddd-4444-4444-8444-dddddddddddd"
	writeArkRollout(t, h.home, restartID, time.Now().Add(-time.Hour))

	const nodeSID = "ark-restart-1"
	if err := h.call(ctx, "session.start", map[string]any{
		"session_id": nodeSID,
		"resume":     restartID,
		"prompt":     "resume persistence check",
	}, nil); err != nil {
		t.Fatalf("resume start: %v", err)
	}
	waitFor(t, 5*time.Second, func() bool {
		return len(h.arkInParams("turn/start")) > 0
	}, "resume turn started")

	var listResp struct {
		Sessions []runtimesdk.SessionRow `json:"sessions"`
	}
	findRow := func() *runtimesdk.SessionRow {
		if err := h.call(ctx, "session.list", map[string]any{}, &listResp); err != nil {
			t.Fatalf("list: %v", err)
		}
		for i := range listResp.Sessions {
			if listResp.Sessions[i].SessionID == nodeSID {
				return &listResp.Sessions[i]
			}
		}
		return nil
	}
	row := findRow()
	if row == nil || !row.StartedByPersona {
		t.Fatalf("before restart row=%+v want owned node id", row)
	}

	// Restart the driver against the same home and node.
	if err := h.driver.Close(); err != nil {
		t.Fatal(err)
	}
	d2, cancel := h.rebuildDriver(t, nil)
	defer cancel()
	defer d2.Close()
	h.driver = d2

	waitFor(t, 5*time.Second, func() bool { return findRow() != nil }, "row reappears after restart")
	row = findRow()
	if row == nil {
		t.Fatal("owned session missing after restart")
	}
	if !row.StartedByPersona {
		t.Fatal("started_by_persona must survive a driver restart via persisted identity")
	}
	if row.SessionID != nodeSID {
		t.Fatalf("session id after restart = %q want %q", row.SessionID, nodeSID)
	}

	// A native rollout never bound by Persona stays unowned.
	nativeID := "eeeeeeee-5555-4555-8555-eeeeeeeeeeee"
	writeArkRollout(t, h.home, nativeID, time.Now().Add(-2*time.Hour))
	waitFor(t, 5*time.Second, func() bool {
		if err := h.call(ctx, "session.list", map[string]any{}, &listResp); err != nil {
			return false
		}
		for _, r := range listResp.Sessions {
			if r.SessionID == nativeID {
				return true
			}
		}
		return false
	}, "native rollout discovered")
	if err := h.call(ctx, "session.list", map[string]any{}, &listResp); err != nil {
		t.Fatal(err)
	}
	for _, r := range listResp.Sessions {
		if r.SessionID == nativeID && r.StartedByPersona {
			t.Fatal("native TRAE session must not be marked started_by_persona")
		}
	}
}

// TestW73bCrashRecovery covers P2-9: a dead app-server handle is detected and
// replaced on the next request.
func TestW73bCrashRecovery(t *testing.T) {
	h := newHarness(t, nil)
	defer h.driver.Close()
	ctx := context.Background()

	if err := h.call(ctx, "session.start", map[string]any{
		"session_id": "ark-crash-1",
		"cwd":        "/work/crash",
		"prompt":     "crash-now please",
	}, nil); err != nil {
		t.Fatalf("crash start should acknowledge before exit: %v", err)
	}
	oldPID := h.driver.AppPID()
	waitFor(t, 5*time.Second, h.driver.AppProcessExited, "fake app-server crashed")
	if oldPID == 0 {
		t.Fatal("app PID was never captured")
	}

	before := len(h.arkInParams("thread/start"))
	if err := h.call(ctx, "session.start", map[string]any{
		"session_id": "ark-recovered-1",
		"cwd":        "/work/recovered",
		"prompt":     "recovered after crash",
	}, nil); err != nil {
		t.Fatalf("start after crash must restart the app-server: %v", err)
	}
	waitFor(t, 5*time.Second, func() bool {
		return len(h.arkInParams("thread/start")) > before
	}, "new app-server received thread/start after recovery")

	newPID := h.driver.AppPID()
	if newPID == 0 || newPID == oldPID {
		t.Fatalf("restarted app PID = %d (old %d), want a new live process", newPID, oldPID)
	}
	if h.driver.AppProcessExited() {
		t.Fatal("restarted app-server must be alive")
	}
}

// TestW73bInterruptSettled covers P2-10: settled only after turn/completed,
// and settled:false on a turn that never settles within the bound.
func TestW73bInterruptSettled(t *testing.T) {
	h := newHarnessWith(t, nil, func(cfg *driver.Config) {
		cfg.InterruptSettleTimeout = 800 * time.Millisecond
	})
	defer h.driver.Close()
	ctx := context.Background()

	// Settled:true path.
	if err := h.call(ctx, "session.start", map[string]any{
		"session_id": "ark-int-ok",
		"cwd":        "/work/int-ok",
		"prompt":     "long-run task please",
	}, nil); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, func() bool {
		for _, ev := range h.node.EventsNamed("session.delta") {
			var d runtimesdk.SessionDeltaEvent
			if json.Unmarshal(ev.Params, &d) == nil && d.SessionID == "ark-int-ok" && d.Text == "working…" {
				return true
			}
		}
		return false
	}, "long turn streaming")

	var settled map[string]any
	if err := h.call(ctx, "session.interrupt", map[string]any{"session_id": "ark-int-ok"}, &settled); err != nil {
		t.Fatalf("interrupt: %v", err)
	}
	if settled["settled"] != true {
		t.Fatalf("interrupt result = %v, want settled=true after turn/completed", settled)
	}

	// Settled:false path: fake ignores interrupt and never completes.
	if err := h.call(ctx, "session.start", map[string]any{
		"session_id": "ark-int-hang",
		"cwd":        "/work/int-hang",
		"prompt":     "no-settle task",
	}, nil); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, func() bool {
		for _, ev := range h.node.EventsNamed("session.delta") {
			var d runtimesdk.SessionDeltaEvent
			if json.Unmarshal(ev.Params, &d) == nil && d.SessionID == "ark-int-hang" && d.Text == "still running" {
				return true
			}
		}
		return false
	}, "hung turn streaming")

	start := time.Now()
	var hung map[string]any
	if err := h.call(ctx, "session.interrupt", map[string]any{"session_id": "ark-int-hang"}, &hung); err != nil {
		t.Fatalf("interrupt hung: %v", err)
	}
	if hung["settled"] != false {
		t.Fatalf("hung interrupt result = %v, want settled=false", hung)
	}
	if elapsed := time.Since(start); elapsed < 500*time.Millisecond {
		t.Fatalf("settled:false returned after %v; expected the bounded wait", elapsed)
	}
}

// TestW73bSequenceConvergence is the P1-3 regression: one rollout seeded
// before a live turn, then the same stable identities appended from disk.
// Live and disk must share one monotonic sequence space and never duplicate.
func TestW73bSequenceConvergence(t *testing.T) {
	h := newHarness(t, nil)
	defer h.driver.Close()
	ctx := context.Background()

	threadID := "ffffffff-6666-4666-8666-ffffffffffff"
	sid := "ark-seq-1"
	day := filepath.Join(h.home, "sessions", "2026", "12", "19")
	if err := os.MkdirAll(day, 0o755); err != nil {
		t.Fatal(err)
	}
	rollout := filepath.Join(day, "rollout-2026-12-19T10-00-00-"+threadID+".jsonl")
	seed := `{"timestamp":"2026-12-19T10:00:00Z","type":"session_meta","payload":{"id":"` + threadID + `","cwd":"/work/seq"}}` + "\n" +
		`{"timestamp":"2026-12-19T10:00:01Z","type":"response_item","payload":{"type":"message","id":"disk-seed-1","role":"assistant","content":[{"type":"output_text","text":"disk seed line"}]}}` + "\n"
	if err := os.WriteFile(rollout, []byte(seed), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := h.call(ctx, "session.start", map[string]any{
		"session_id": sid, "resume": threadID, "prompt": "converge please",
	}, nil); err != nil {
		t.Fatalf("resume start: %v", err)
	}

	// Capture the live item identity and its assigned sequence.
	var liveID string
	var liveSeq int64
	waitFor(t, 5*time.Second, func() bool {
		for _, ev := range h.node.EventsNamed("session.items") {
			var batch runtimesdk.SessionItemsEvent
			if json.Unmarshal(ev.Params, &batch) != nil || batch.SessionID != sid {
				continue
			}
			for _, it := range batch.Items {
				if strings.HasPrefix(it.ID, "item-") {
					liveID, liveSeq = it.ID, it.Seq
					return true
				}
			}
		}
		return false
	}, "live item pushed")
	turnID := strings.TrimPrefix(liveID, "item-")

	// Append the very same identities the live bridge claimed, plus one new
	// disk-only item. The watcher tails from the seeded byte cursor.
	appended := strings.Join([]string{
		`{"timestamp":"2026-12-19T10:01:00Z","type":"response_item","payload":{"type":"message","id":"` + liveID + `","role":"assistant","content":[{"type":"output_text","text":"live item also on disk"}]}}`,
		`{"timestamp":"2026-12-19T10:01:01Z","type":"event_msg","payload":{"type":"task_complete","turn_id":"` + turnID + `","last_agent_message":"done"}}`,
		`{"timestamp":"2026-12-19T10:01:02Z","type":"response_item","payload":{"type":"message","id":"disk-tail-2","role":"assistant","content":[{"type":"output_text","text":"disk tail new line"}]}}`,
	}, "\n") + "\n"
	f, err := os.OpenFile(rollout, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(appended); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	var tailSeq int64
	waitFor(t, 5*time.Second, func() bool {
		for _, ev := range h.node.EventsNamed("session.items") {
			var batch runtimesdk.SessionItemsEvent
			if json.Unmarshal(ev.Params, &batch) != nil || batch.SessionID != sid {
				continue
			}
			for _, it := range batch.Items {
				if it.ID == "disk-tail-2" {
					tailSeq = it.Seq
					return true
				}
			}
		}
		return false
	}, "disk-tail new item pushed once")

	// Count push occurrences of each identity across the whole event log.
	countID := func(want string) int {
		n := 0
		for _, ev := range h.node.EventsNamed("session.items") {
			var batch runtimesdk.SessionItemsEvent
			if json.Unmarshal(ev.Params, &batch) != nil || batch.SessionID != sid {
				continue
			}
			for _, it := range batch.Items {
				if it.ID == want {
					n++
				}
			}
		}
		return n
	}
	if got := countID(liveID); got != 1 {
		t.Fatalf("live item %s pushed %d times, want exactly 1 (disk tail must dedupe)", liveID, got)
	}
	if got := countID("disk-tail-2"); got != 1 {
		t.Fatalf("disk-tail item pushed %d times, want exactly 1", got)
	}
	if tailSeq != liveSeq+2 {
		t.Fatalf("tail seq=%d, live seq=%d; expected live+2 (marker claims the intermediate seq)", tailSeq, liveSeq)
	}

	// The durable read path must number the same identities identically.
	var page itemsPageResp
	if err := h.call(ctx, "session.items", map[string]any{"session_id": sid}, &page); err != nil {
		t.Fatal(err)
	}
	byID := map[string]runtimesdk.SessionItem{}
	for _, it := range page.Items {
		byID[it.ID] = it
	}
	if byID[liveID].Seq != liveSeq {
		t.Fatalf("disk page seq for live id = %d, live push seq = %d (sequence authority diverged)", byID[liveID].Seq, liveSeq)
	}
	markerID := "turn:" + turnID
	if byID[markerID].Seq != liveSeq+1 {
		t.Fatalf("marker disk seq = %d want %d", byID[markerID].Seq, liveSeq+1)
	}
	if byID["disk-tail-2"].Seq != tailSeq {
		t.Fatalf("disk-tail disk seq = %d vs pushed seq %d", byID["disk-tail-2"].Seq, tailSeq)
	}
	if page.ToSeq != tailSeq {
		t.Fatalf("page to_seq = %d want %d", page.ToSeq, tailSeq)
	}
}
