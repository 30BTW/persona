package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"pgregory.net/rapid"
)

// Cancelling an active task while a second task is queued for the same phone
// must finish the cancelled task's phone-side cancel/session teardown before
// releasing the device semaphore to the queued task, and must not send a
// duplicate or late "cancelled" session that clobbers the queued task.
func TestCancelActiveTaskOrdersSessionTeardownBeforeQueuedTask(t *testing.T) {
	dev := sampleDevice("dev_cancel_order", "Cancel Order Phone", "EX-CO", true, true)
	hub := newFakeDeviceRelayHub(dev)
	hub.onModel = testFinishModel()

	type sessionEvent struct {
		taskID string
		status string
	}
	var sessMu sync.Mutex
	var sessions []sessionEvent

	observeStarted := make(chan struct{})
	var observeOnce sync.Once
	cancelHookEntered := make(chan struct{})
	var cancelHookOnce sync.Once
	releaseCancelHook := make(chan struct{})
	var releaseCancelOnce sync.Once
	releaseCancel := func() { releaseCancelOnce.Do(func() { close(releaseCancelHook) }) }
	t.Cleanup(releaseCancel)

	const taskA = "11111111-aaaa-4111-8111-111111111111"
	const taskB = "22222222-bbbb-4222-8222-222222222222"

	var cancelCalls atomic.Int32
	hub.onCancel = func(ctx context.Context, p wire.DeviceRelayCancelParams) (wire.DeviceRelayCancelResult, error) {
		// Allow the first cancel (from Observe's cancelBestEffort or r.cancel)
		// to proceed if needed, and pause the second so we can deterministically
		// observe whether Task B starts while r.cancel is still mid-teardown.
		if cancelCalls.Add(1) == 1 {
			cancelHookOnce.Do(func() { close(cancelHookEntered) })
			select {
			case <-releaseCancelHook:
			case <-ctx.Done():
				return wire.DeviceRelayCancelResult{}, ctx.Err()
			}
		}
		return wire.DeviceRelayCancelResult{Cancelled: true}, nil
	}

	hub.onCall = func(ctx context.Context, p wire.DeviceRelayCallParams, payload phoneControlRelayPayload) (wire.DeviceRelayCallResult, error) {
		switch payload.Op {
		case phoneControlOpSession:
			var req screenSessionRequest
			_ = json.Unmarshal(payload.Args, &req)
			sessMu.Lock()
			sessions = append(sessions, sessionEvent{taskID: req.TaskID, status: req.Status})
			sessMu.Unlock()
			return okCallResult(p, screenSessionResponse{TaskID: req.TaskID}), nil
		case phoneControlOpObserve:
			var req screenObserveRequest
			_ = json.Unmarshal(payload.Args, &req)
			if req.TaskID == taskA {
				observeOnce.Do(func() { close(observeStarted) })
				<-ctx.Done()
				return wire.DeviceRelayCallResult{}, ctx.Err()
			}
			return testScreenObserveResult(p), nil
		default:
			return okCallResult(p, map[string]any{}), nil
		}
	}

	r := newHubRunner()
	baseCtx, cancelBase := context.WithCancel(context.Background())
	t.Cleanup(cancelBase)
	r.setBaseContext(baseCtx)
	bridge := newPhoneControlBridge(hub)
	devEntry := deviceEntry{id: "dev_cancel_order", name: "Cancel Order Phone", online: true, enabled: true, ready: true}

	if _, err := r.start(devEntry, hub, bridge, "task A", "", taskA, nil); err != nil {
		t.Fatalf("start A: %v", err)
	}
	awaitClosedSignal(t, observeStarted, "task A observe start")

	if _, err := r.start(devEntry, hub, bridge, "task B", "", taskB, nil); err != nil {
		t.Fatalf("start B: %v", err)
	}
	awaitTaskStatus(t, r, devEntry.id, taskB, "queued", 5*time.Second)

	cancelDone := make(chan error, 1)
	go func() {
		res, ok, err := r.cancel(devEntry.id, taskA)
		if err != nil {
			cancelDone <- err
			return
		}
		if !ok || !res.Accepted {
			cancelDone <- fmt.Errorf("cancel = (%+v, %t), want accepted", res, ok)
			return
		}
		cancelDone <- nil
	}()

	awaitClosedSignal(t, cancelHookEntered, "cancel hook entry")
	// While cancel is still finishing phone teardown, task B must NOT have
	// acquired the phone session yet.
	time.Sleep(40 * time.Millisecond)
	sessMu.Lock()
	for _, ev := range sessions {
		if ev.taskID == taskB {
			sessMu.Unlock()
			releaseCancel()
			t.Fatalf("queued task B started session %+v before cancelled task A finished teardown", ev)
		}
	}
	sessMu.Unlock()

	releaseCancel()
	select {
	case err := <-cancelDone:
		if err != nil {
			t.Fatalf("cancel A: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("cancel A did not finish")
	}

	awaitTaskStatus(t, r, devEntry.id, taskA, "cancelled", 5*time.Second)
	awaitTaskStatus(t, r, devEntry.id, taskB, "done", 5*time.Second)
	awaitSemaphoreFree(t, r, devEntry.id)

	sessMu.Lock()
	snapshot := append([]sessionEvent(nil), sessions...)
	sessMu.Unlock()

	cancelCountA := 0
	lastCancelAIdx := -1
	firstStartBIdx := -1
	for i, ev := range snapshot {
		if ev.taskID == taskA && ev.status == "cancelled" {
			cancelCountA++
			lastCancelAIdx = i
		}
		if ev.taskID == taskB && firstStartBIdx < 0 {
			firstStartBIdx = i
		}
	}
	if cancelCountA != 1 {
		t.Fatalf("task A cancelled session count = %d, want 1 (sessions=%+v)", cancelCountA, snapshot)
	}
	if firstStartBIdx < 0 || lastCancelAIdx >= firstStartBIdx {
		t.Fatalf("task A cancel session (%d) did not strictly precede task B start (%d): %+v", lastCancelAIdx, firstStartBIdx, snapshot)
	}
}

func TestCancelByRunIDUsesCanonicalTaskIDInSessionAndResponse(t *testing.T) {
	dev := sampleDevice("dev_runid_cancel", "RunID Phone", "EX-RC", true, true)
	hub := newFakeDeviceRelayHub(dev)
	observeStarted := make(chan struct{})
	var observeOnce sync.Once
	var cancelSessionTaskID string
	var mu sync.Mutex

	hub.onCall = func(ctx context.Context, p wire.DeviceRelayCallParams, payload phoneControlRelayPayload) (wire.DeviceRelayCallResult, error) {
		switch payload.Op {
		case phoneControlOpSession:
			var req screenSessionRequest
			_ = json.Unmarshal(payload.Args, &req)
			if req.Status == "cancelled" {
				mu.Lock()
				cancelSessionTaskID = req.TaskID
				mu.Unlock()
			}
			return okCallResult(p, screenSessionResponse{TaskID: req.TaskID}), nil
		case phoneControlOpObserve:
			observeOnce.Do(func() { close(observeStarted) })
			<-ctx.Done()
			return wire.DeviceRelayCallResult{}, ctx.Err()
		default:
			return okCallResult(p, map[string]any{}), nil
		}
	}

	r := newHubRunner()
	baseCtx, cancelBase := context.WithCancel(context.Background())
	t.Cleanup(cancelBase)
	r.setBaseContext(baseCtx)
	bridge := newPhoneControlBridge(hub)
	devEntry := deviceEntry{id: "dev_runid_cancel", name: "RunID Phone", online: true, enabled: true, ready: true}

	const canonID = "33333333-cccc-4333-8333-333333333333"
	started, err := r.start(devEntry, hub, bridge, "cancel by run id", "", canonID, nil)
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	awaitClosedSignal(t, observeStarted, "observe start")

	res, ok, err := r.cancel(devEntry.id, started.RunID)
	if err != nil || !ok || !res.Accepted {
		t.Fatalf("cancel by RunID = (%+v, %t, %v), want accepted", res, ok, err)
	}
	if res.TaskID != canonID {
		t.Fatalf("cancel response TaskID = %q, want canonical %q", res.TaskID, canonID)
	}
	mu.Lock()
	gotSessionID := cancelSessionTaskID
	mu.Unlock()
	if gotSessionID != canonID {
		t.Fatalf("cancel session TaskID = %q, want canonical %q", gotSessionID, canonID)
	}
	awaitSemaphoreFree(t, r, devEntry.id)
}

func TestAskUserPollHonorsOverlayUserCancelled(t *testing.T) {
	dev := sampleDevice("dev_ask_cancel", "Ask Cancel Phone", "EX-AC", true, true)
	hub := newFakeDeviceRelayHub(dev)
	hub.onModel = func(_ context.Context, _ wire.ModelCompleteParams) (wire.ModelCompleteResult, error) {
		return wire.ModelCompleteResult{
			Model: "test-model",
			JSON:  mustJSON(hubPlannedAction{Action: "ask_user", Question: "Proceed?"}),
		}, nil
	}
	hub.onCall = func(_ context.Context, p wire.DeviceRelayCallParams, payload phoneControlRelayPayload) (wire.DeviceRelayCallResult, error) {
		switch payload.Op {
		case phoneControlOpSession:
			var req screenSessionRequest
			_ = json.Unmarshal(payload.Args, &req)
			return okCallResult(p, screenSessionResponse{TaskID: req.TaskID}), nil
		case phoneControlOpObserve:
			return testScreenObserveResult(p), nil
		case phoneControlOpDeviceState:
			return okCallResult(p, deviceResponse{
				Status:         "ready",
				Ready:          true,
				OverlayControl: &overlayControlState{UserCancelled: true},
			}), nil
		default:
			return okCallResult(p, map[string]any{}), nil
		}
	}

	r := newHubRunner()
	r.overlayPollMs = 5 * time.Millisecond
	baseCtx, cancelBase := context.WithCancel(context.Background())
	t.Cleanup(cancelBase)
	r.setBaseContext(baseCtx)
	bridge := newPhoneControlBridge(hub)
	devEntry := deviceEntry{id: "dev_ask_cancel", name: "Ask Cancel Phone", online: true, enabled: true, ready: true}

	started, err := r.start(devEntry, hub, bridge, "ask then phone cancel", "", "", nil)
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	awaitTaskStatus(t, r, devEntry.id, started.TaskID, "cancelled", 2*time.Second)
	awaitSemaphoreFree(t, r, devEntry.id)
}

// When an origin wait returns a non-terminal status change (or timeout) and the
// task fails concurrently, either the wait must have observed "failed" OR a
// terminal failure wake event must be dispatched — never neither.
func TestOriginWaitNonTerminalReturnDoesNotDropFailureWake(t *testing.T) {
	for iter := 0; iter < 60; iter++ {
		a, hub, sched := newV044App(t)
		mt := newV044Task(hub, "starting")
		mt.task.TaskID = fmt.Sprintf("hp_wait_nonterm_%d", iter)
		v044RegisterTask(a, mt)

		waitCtx := &doneSignalContext{
			Context: withOriginConversationID(context.Background(), v044OriginConv),
			called:  make(chan struct{}),
		}
		type waitRes struct {
			task remoteTask
			err  error
		}
		resCh := make(chan waitRes, 1)
		go func() {
			task, _, err := a.runner.wait(waitCtx, mt.deviceID, mt.task.TaskID, 5)
			resCh <- waitRes{task: task, err: err}
		}()
		waitForWaitSelect(t, waitCtx.called)

		// Transition starting -> running (wakes wait with a non-terminal change),
		// and concurrently fail the task.
		failDone := make(chan struct{})
		a.runner.setState(mt, func(task *remoteTask) {
			task.Status = "running"
		})
		go func() {
			defer close(failDone)
			a.runner.finishFailed(mt, 1, "device_unavailable", "phone dropped")
		}()

		var wr waitRes
		select {
		case wr = <-resCh:
		case <-time.After(3 * time.Second):
			t.Fatalf("iter %d: wait did not return", iter)
		}
		<-failDone
		sched.fireAll()

		if wr.err != nil {
			t.Fatalf("iter %d: wait error: %v", iter, wr.err)
		}
		if wr.task.Status != "failed" {
			events := waitForAssistantEventCount(t, hub, 1, 2*time.Second)
			if len(events) != 1 || events[0].State != "failed" {
				t.Fatalf("iter %d: wait returned %q without terminal failure wake (events=%+v)", iter, wr.task.Status, events)
			}
		}
	}
}

func TestDirectTextBlocksReflessSensitiveCustomFields(t *testing.T) {
	yes := true
	sensitiveElements := []screenElement{
		{Ref: "@e1", Name: "Enter PIN", Focused: true},
		{Ref: "@e1", ResourceID: "com.bank:id/et_pin", Focused: true},
		{Ref: "@e1", Placeholder: "请输入密码"},
		{Ref: "@e1", Name: "短信验证码"},
		{Ref: "@e1", ResourceID: "com.bank:id/totp_input"},
		{Ref: "@e1", Placeholder: "CVV"},
		{Ref: "@e1", Name: "滑块验证"},
	}
	for _, el := range sensitiveElements {
		obs := screenObserveResponse{
			SnapshotID: "snap_custom",
			TopPackage: "com.bank.app",
			ImeVisible: &yes,
			Elements:   []screenElement{el},
		}
		plan := hubPlannedAction{Action: "input_text", Text: "MySecret!99"}
		if directTextAllowed(plan, obs) {
			t.Errorf("ref-less input_text allowed on screen with sensitive custom element: %+v", el)
		}
	}
	// Non-sensitive custom search screen remains allowed.
	plainObs := screenObserveResponse{
		SnapshotID: "snap_search",
		TopPackage: "com.shop.app",
		ImeVisible: &yes,
		Elements:   []screenElement{{Ref: "@e1", Name: "Hotpot search", Focused: true}},
	}
	if !directTextAllowed(hubPlannedAction{Action: "input_text", Text: "spicy broth"}, plainObs) {
		t.Fatal("ref-less input_text falsely blocked on plain search screen")
	}
}

func TestPastePreflightBlocksUnfocusedRefWhileSensitiveFieldFocused(t *testing.T) {
	proof := clipboardSHA256Hex("non-secret copy")
	dev := deviceEntry{id: "dev_paste", capabilities: []string{capabilitySafePaste}}

	obs := screenObserveResponse{
		Elements: []screenElement{
			{Ref: "@e1", Name: "Description", Editable: true, Focused: false},
			{Ref: "@e2", Name: "Password", Editable: true, Focused: true, Secret: true},
		},
	}
	if reason := pastePreflight(proof, dev, obs, map[string]any{"ref": "@e1"}); reason == "" {
		t.Fatal("pastePreflight allowed unfocused ref while a sensitive field was focused")
	}

	obsCustomPin := screenObserveResponse{
		Elements: []screenElement{
			{Ref: "@e1", Name: "Memo", Focused: false},
			{Ref: "@e2", ResourceID: "com.bank:id/et_pin", Focused: true},
		},
	}
	if reason := pastePreflight(proof, dev, obsCustomPin, map[string]any{"ref": "@e1"}); reason == "" {
		t.Fatal("pastePreflight allowed unfocused ref while a PIN field was focused")
	}

	// If the targeted non-sensitive ref IS focused, paste remains allowed even if
	// an unfocused password field exists elsewhere on the login form.
	obsFocusedNonSensitive := screenObserveResponse{
		Elements: []screenElement{
			{Ref: "@e1", Name: "Username", Editable: true, Focused: true},
			{Ref: "@e2", Name: "Password", Editable: true, Focused: false, Secret: true},
		},
	}
	if reason := pastePreflight(proof, dev, obsFocusedNonSensitive, map[string]any{"ref": "@e1"}); reason != "" {
		t.Fatalf("pastePreflight falsely blocked focused non-sensitive ref: %s", reason)
	}
}

func TestFormatScreenshotCaptureOmitsPasswordFieldImage(t *testing.T) {
	root := t.TempDir()
	obs := screenObserveResponse{
		DisplayID:        0,
		Width:            1080,
		Height:           2400,
		TopPackage:       "com.bank.login",
		HasPasswordField: true,
		Screenshot: &screenScreenshot{
			MimeType:   "image/png",
			Width:      100,
			Height:     100,
			DataBase64: base64.StdEncoding.EncodeToString([]byte("secret-password-pixels")),
		},
	}
	report, err := formatScreenshotCapture(deviceEntry{id: "dev_1", name: "Phone"}, obs, root)
	if err != nil {
		t.Fatalf("formatScreenshotCapture: %v", err)
	}
	if !strings.Contains(report, "password_field_visible") {
		t.Fatalf("report did not state password_field_visible:\n%s", report)
	}
	if strings.Contains(report, "Screenshot saved:") {
		t.Fatalf("password-field screenshot was saved to disk:\n%s", report)
	}
	if _, statErr := os.Stat(filepath.Join(root, "screenshots")); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("screenshots directory should not be created for password-field screen (err=%v)", statErr)
	}
}

func TestPruneOldScreenshotsPreservesInFlightTempFilesAndConcurrentCaptures(t *testing.T) {
	dir := t.TempDir()
	for i := 0; i < 25; i++ {
		name := filepath.Join(dir, fmt.Sprintf("phone-20261230-0100%02d-aa%02x.jpg", i, i))
		if err := os.WriteFile(name, []byte("old"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	inFlight := filepath.Join(dir, ".shot-inflight-12345")
	if err := os.WriteFile(inFlight, []byte("writing"), 0600); err != nil {
		t.Fatal(err)
	}

	pruneOldScreenshots(dir, 20)
	if _, err := os.Stat(inFlight); err != nil {
		t.Fatalf("pruneOldScreenshots deleted in-flight temp file: %v", err)
	}

	// Concurrent formatScreenshotCapture calls with >20 existing files must all
	// succeed without ENOENT from racing pruneOldScreenshots.
	root := t.TempDir()
	saveDir := filepath.Join(root, "screenshots")
	if err := os.MkdirAll(saveDir, 0700); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 22; i++ {
		name := filepath.Join(saveDir, fmt.Sprintf("phone-20261229-0000%02d-bb%02x.jpg", i, i))
		if err := os.WriteFile(name, []byte("seed"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	obs := screenObserveResponse{
		Width:  1080,
		Height: 2400,
		Screenshot: &screenScreenshot{
			MimeType:   "image/jpeg",
			Width:      10,
			Height:     10,
			DataBase64: base64.StdEncoding.EncodeToString([]byte("concurrent-jpeg-bytes")),
		},
	}
	const workers = 10
	const perWorker = 5
	var wg sync.WaitGroup
	errCh := make(chan error, workers*perWorker)
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < perWorker; i++ {
				if _, err := formatScreenshotCapture(deviceEntry{id: "dev_c", name: "C"}, obs, root); err != nil {
					errCh <- err
					return
				}
			}
		}()
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("concurrent formatScreenshotCapture failed: %v", err)
	}
}

func TestWriteStoreByteCapPreventsUnopenableRestartFile(t *testing.T) {
	dir := t.TempDir()
	store, err := openWriteStore(dir)
	if err != nil {
		t.Fatalf("openWriteStore: %v", err)
	}

	bigKey := strings.Repeat("A", 200*1024)
	bigText := strings.Repeat("B", 200*1024)
	hitCap := false
	for i := 0; i < 12; i++ {
		id := fmt.Sprintf("dev_1:req_%04d", i)
		var ran atomic.Bool
		_, err := store.commit(id, bigKey, func() (string, error) {
			ran.Store(true)
			return bigText, nil
		})
		if err != nil {
			if !errors.Is(err, errFileTooLarge) {
				t.Fatalf("commit %d unexpected error: %v", i, err)
			}
			hitCap = true
			break
		}
		if !ran.Load() {
			t.Fatalf("commit %d did not run callback", i)
		}
	}
	if !hitCap {
		t.Fatalf("expected commit to enforce maxWriteReceiptsBytes (%d) before writing >2 MiB", maxWriteReceiptsBytes)
	}

	// Restarting after hitting the byte cap MUST still open the receipt store cleanly.
	reopened, err := openWriteStore(dir)
	if err != nil {
		t.Fatalf("openWriteStore failed after hitting byte cap (self-bricked): %v", err)
	}
	text, err := reopened.commit("dev_1:req_0000", bigKey, func() (string, error) {
		t.Fatal("reopened replay executed callback")
		return "", nil
	})
	if err != nil || text != bigText {
		t.Fatalf("reopened replay = (len=%d, %v), want bigText", len(text), err)
	}

	// Phase 1 over-cap commit must not execute fn at all.
	var phase1Ran atomic.Bool
	_, err = reopened.commit("dev_1:req_overflow_phase1", strings.Repeat("Z", maxWriteReceiptsBytes), func() (string, error) {
		phase1Ran.Store(true)
		return "should-not-run", nil
	})
	if !errors.Is(err, errFileTooLarge) {
		t.Fatalf("oversized phase 1 commit error = %v, want errFileTooLarge", err)
	}
	if phase1Ran.Load() {
		t.Fatal("oversized phase 1 commit executed callback")
	}
	if _, err := openWriteStore(dir); err != nil {
		t.Fatalf("openWriteStore failed after rejected phase 1 write: %v", err)
	}
}

func TestDoActionCancelledRunnerBaseCtxRollsBackWriteReceipt(t *testing.T) {
	dev := sampleDevice("dev_shutdown", "Shutdown Phone", "EX-SD", true, true)
	hub := newFakeDeviceRelayHub(dev)
	hub.onModel = testFinishModel()
	hub.onCall = func(_ context.Context, p wire.DeviceRelayCallParams, payload phoneControlRelayPayload) (wire.DeviceRelayCallResult, error) {
		switch payload.Op {
		case phoneControlOpSession:
			var req screenSessionRequest
			_ = json.Unmarshal(payload.Args, &req)
			return okCallResult(p, screenSessionResponse{TaskID: req.TaskID}), nil
		case phoneControlOpObserve:
			return testScreenObserveResult(p), nil
		default:
			return okCallResult(p, map[string]any{}), nil
		}
	}

	dir := t.TempDir()
	a := newApp()
	baseCtx, cancelBase := context.WithCancel(context.Background())
	if _, err := a.initWithHub(baseCtx, testInitPayload(t, dir, map[string]any{
		"require_confirmation": true,
	}), hub); err != nil {
		t.Fatalf("initWithHub: %v", err)
	}
	// Cancel the extension's base context while the incoming action ctx is still live.
	cancelBase()

	args := json.RawMessage(`{"goal":"Check settings","device":"dev_shutdown","request_id":"44444444-4444-4444-8444-444444444444"}`)
	if _, err := a.doAction(context.Background(), "req-shutdown-1", "personaphone_run_task", args); err == nil {
		t.Fatal("doAction succeeded while runner baseCtx was cancelled")
	}

	// Simulate extension restart with a fresh baseCtx: retrying the same request_id
	// must succeed instead of being poisoned with a stuck pending receipt.
	a2 := newApp()
	freshCtx, cancelFresh := context.WithCancel(context.Background())
	t.Cleanup(cancelFresh)
	if _, err := a2.initWithHub(freshCtx, testInitPayload(t, dir, map[string]any{
		"require_confirmation": true,
	}), hub); err != nil {
		t.Fatalf("re-initWithHub: %v", err)
	}
	if _, err := a2.doAction(freshCtx, "req-shutdown-1", "personaphone_run_task", args); err != nil {
		t.Fatalf("retry after shutdown pre-write cancellation failed (receipt poisoned): %v", err)
	}
}

// Multi-seed model-based property test for writeStore byte/entry caps and
// restart reopenability: after any sequence of commits with varying payload
// sizes, openWriteStore always succeeds and every committed done receipt replays.
func TestPropertyWriteStoreByteCapAndReopenInvariant(t *testing.T) {
	checked := 0
	keySizes := []int{32, 4096, 300 * 1024, 700 * 1024}
	textSizes := []int{32, 4096, 300 * 1024, 800 * 1024}
	for seed := 0; seed < propertySeeds; seed++ {
		r := propRNG(seed)
		dir := t.TempDir()
		store, err := openWriteStore(dir)
		if err != nil {
			t.Fatalf("seed %d: initial openWriteStore: %v", seed, err)
		}
		doneTexts := map[string]string{}
		doneKeys := map[string]string{}
		steps := 5 + r.IntN(3)
		for step := 0; step < steps; step++ {
			id := fmt.Sprintf("dev_1:r_%d", r.IntN(5))
			keySize := keySizes[r.IntN(len(keySizes))]
			textSize := textSizes[r.IntN(len(textSizes))]
			key := fmt.Sprintf("k%d_", keySize) + strings.Repeat("k", keySize)
			wantText := fmt.Sprintf("t%d_", textSize) + strings.Repeat("v", textSize)
			if existingKey, ok := doneKeys[id]; ok {
				key = existingKey
			}
			text, replayed, err := store.commitWithReplay(id, key, func() (string, error) {
				return wantText, nil
			})
			if prev, ok := doneTexts[id]; ok {
				if err != nil || !replayed || text != prev {
					t.Fatalf("seed %d step %d: replay for %s got (len=%d, %v, %v)", seed, step, id, len(text), replayed, err)
				}
			} else if err == nil {
				doneTexts[id] = text
				doneKeys[id] = key
			} else if errors.Is(err, errFileTooLarge) {
				// Immediately verify the file stayed reopenable after a cap rejection.
				reopened, rerr := openWriteStore(dir)
				if rerr != nil {
					t.Fatalf("seed %d step %d: openWriteStore failed after cap rejection: %v", seed, step, rerr)
				}
				store = reopened
			}
			checked++
		}
		reopened, rerr := openWriteStore(dir)
		if rerr != nil {
			t.Fatalf("seed %d: final openWriteStore failed: %v", seed, rerr)
		}
		for id, wantText := range doneTexts {
			got, replayed, err := reopened.commitWithReplay(id, doneKeys[id], func() (string, error) {
				t.Fatalf("seed %d: re-executed committed receipt %s", seed, id)
				return "", nil
			})
			if err != nil || !replayed || got != wantText {
				t.Fatalf("seed %d: final replay %s = (len=%d, %v, %v)", seed, id, len(got), replayed, err)
			}
			checked++
		}
	}
	if checked < propertySeeds*5 {
		t.Fatalf("anti-vacuity gate: checked=%d, want >= %d", checked, propertySeeds*5)
	}
}

// Rapid property test verifying sensitive custom-field blocking across both
// ref-less input_text and explicit-ref paste with arbitrary sibling layouts.
func TestRapidSensitiveFieldAndPastePreflightInvariants(t *testing.T) {
	proof := clipboardSHA256Hex("rapid non-secret text")
	dev := deviceEntry{id: "dev_rapid", capabilities: []string{capabilitySafePaste}}
	sensitiveLabels := []string{"Password", "PIN码", "验证码", "CVV", "totp_code", "hotpinput", "captcha"}
	plainLabels := []string{"Search", "Hotpot", "Description", "Memo", "Title"}

	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(1, 6).Draw(rt, "elemCount")
		elements := make([]screenElement, 0, n)
		anySensitive := false
		anyFocusedSensitive := false
		for i := 0; i < n; i++ {
			isSens := rapid.Bool().Draw(rt, fmt.Sprintf("sens_%d", i))
			focused := rapid.Bool().Draw(rt, fmt.Sprintf("focused_%d", i))
			el := screenElement{
				Ref:     fmt.Sprintf("@e%d", i+1),
				Focused: focused,
			}
			if isSens {
				anySensitive = true
				if focused {
					anyFocusedSensitive = true
				}
				lbl := rapid.SampledFrom(sensitiveLabels).Draw(rt, fmt.Sprintf("slabel_%d", i))
				if i%2 == 0 {
					el.Name = lbl
				} else {
					el.ResourceID = "com.example:id/" + lbl
				}
			} else {
				el.Name = rapid.SampledFrom(plainLabels).Draw(rt, fmt.Sprintf("plabel_%d", i))
			}
			elements = append(elements, el)
		}
		yes := true
		obs := screenObserveResponse{
			SnapshotID: "snap_rapid",
			TopPackage: "com.example.app",
			ImeVisible: &yes,
			Elements:   elements,
		}
		allowed := directTextAllowed(hubPlannedAction{Action: "input_text", Text: "RapidText!"}, obs)
		if anySensitive && allowed {
			rt.Fatalf("ref-less input_text allowed despite sensitive element in %+v", elements)
		}
		if !anySensitive && !allowed {
			rt.Fatalf("ref-less input_text blocked on non-sensitive screen %+v", elements)
		}

		targetIdx := rapid.IntRange(0, n-1).Draw(rt, "targetIdx")
		target := elements[targetIdx]
		block := pastePreflight(proof, dev, obs, map[string]any{"ref": target.Ref})
		mustBlock := pasteElementSensitive(target) || (!target.Focused && anyFocusedSensitive)
		if mustBlock && block == "" {
			rt.Fatalf("pastePreflight allowed unsafe target %+v in %+v", target, elements)
		}
		if !mustBlock && block != "" {
			rt.Fatalf("pastePreflight falsely blocked safe target %+v in %+v: %s", target, elements, block)
		}
	})
}

// Multi-seed concurrency property test for per-device lease exclusivity and
// cancel teardown ordering: across concurrent tasks with randomized active and
// queued cancellations, no two tasks overlap on the device session and no
// cancelled task emits a duplicate or post-handoff terminal session.
func TestPropertyDeviceLeaseCancelOrdering(t *testing.T) {
	checked := 0
	for seed := 0; seed < propertySeeds; seed++ {
		rng := propRNG(seed)
		devID := fmt.Sprintf("dev_prop_lease_%d", seed)
		dev := sampleDevice(devID, "Lease Phone", "EX-LP", true, true)
		hub := newFakeDeviceRelayHub(dev)
		hub.onModel = testFinishModel()

		type sessEv struct {
			taskID string
			status string
		}
		var sessMu sync.Mutex
		var events []sessEv
		activeOwner := ""
		terminalCount := map[string]int{}
		var violation string

		obsDelay := time.Duration(1+rng.IntN(3)) * time.Millisecond
		hub.onCall = func(ctx context.Context, p wire.DeviceRelayCallParams, payload phoneControlRelayPayload) (wire.DeviceRelayCallResult, error) {
			switch payload.Op {
			case phoneControlOpSession:
				var req screenSessionRequest
				_ = json.Unmarshal(payload.Args, &req)
				sessMu.Lock()
				events = append(events, sessEv{taskID: req.TaskID, status: req.Status})
				if req.Status == "running" {
					if activeOwner != "" && activeOwner != req.TaskID && violation == "" {
						violation = fmt.Sprintf("task %s started running while %s still owned session", req.TaskID, activeOwner)
					}
					activeOwner = req.TaskID
				} else if isTerminalStatus(req.Status) {
					terminalCount[req.TaskID]++
					if terminalCount[req.TaskID] > 1 && violation == "" {
						violation = fmt.Sprintf("task %s sent duplicate terminal session %s", req.TaskID, req.Status)
					}
					if activeOwner != "" && activeOwner != req.TaskID && violation == "" {
						violation = fmt.Sprintf("task %s sent terminal session %s while %s owned session", req.TaskID, req.Status, activeOwner)
					}
					if activeOwner == req.TaskID {
						activeOwner = ""
					}
				}
				sessMu.Unlock()
				return okCallResult(p, screenSessionResponse{TaskID: req.TaskID}), nil
			case phoneControlOpObserve:
				select {
				case <-time.After(obsDelay):
				case <-ctx.Done():
					return wire.DeviceRelayCallResult{}, ctx.Err()
				}
				return testScreenObserveResult(p), nil
			default:
				return okCallResult(p, map[string]any{}), nil
			}
		}

		r := newHubRunner()
		baseCtx, cancelBase := context.WithCancel(context.Background())
		r.setBaseContext(baseCtx)
		bridge := newPhoneControlBridge(hub)
		devEntry := deviceEntry{id: devID, name: "Lease Phone", online: true, enabled: true, ready: true}

		taskCount := 3 + rng.IntN(3)
		tasks := make([]remoteTask, 0, taskCount)
		for i := 0; i < taskCount; i++ {
			st, err := r.start(devEntry, hub, bridge, fmt.Sprintf("goal-%d-%d", seed, i), "", "", nil)
			if err != nil {
				cancelBase()
				t.Fatalf("seed %d start %d: %v", seed, i, err)
			}
			tasks = append(tasks, st)
		}

		// Cancel a random subset of tasks concurrently (some by TaskID, some by RunID).
		var wg sync.WaitGroup
		for i, tk := range tasks {
			if rng.IntN(2) == 0 {
				wg.Add(1)
				useRunID := i%2 == 1
				go func(task remoteTask, byRunID bool) {
					defer wg.Done()
					target := task.TaskID
					if byRunID {
						target = task.RunID
					}
					res, ok, err := r.cancel(devID, target)
					if err != nil || !ok {
						return
					}
					if res.TaskID != task.TaskID {
						sessMu.Lock()
						if violation == "" {
							violation = fmt.Sprintf("cancel returned non-canonical id %q, want %q", res.TaskID, task.TaskID)
						}
						sessMu.Unlock()
					}
				}(tk, useRunID)
			}
		}
		wg.Wait()

		// Wait for every task to reach a terminal state.
		for _, tk := range tasks {
			waitCtx, waitCancel := context.WithTimeout(context.Background(), 5*time.Second)
			for {
				cur, ok := r.get(devID, tk.TaskID)
				if !ok {
					waitCancel()
					cancelBase()
					t.Fatalf("seed %d: task %s disappeared", seed, tk.TaskID)
				}
				if isTerminalStatus(cur.Status) {
					break
				}
				if _, _, err := r.wait(waitCtx, devID, tk.TaskID, 2); err != nil {
					waitCancel()
					cancelBase()
					t.Fatalf("seed %d: wait for %s failed: %v", seed, tk.TaskID, err)
				}
			}
			waitCancel()
			checked++
		}
		awaitSemaphoreFree(t, r, devID)
		cancelBase()

		sessMu.Lock()
		v := violation
		evSnap := append([]sessEv(nil), events...)
		sessMu.Unlock()
		if v != "" {
			t.Fatalf("seed %d: lease/session violation: %s (events=%+v)", seed, v, evSnap)
		}
	}
	if checked < propertySeeds*3 {
		t.Fatalf("anti-vacuity gate: checked=%d, want >= %d", checked, propertySeeds*3)
	}
}

// Multi-seed property test for sensitive custom-field guards across ref-less
// input_text and explicit-ref paste with focused/unfocused sensitive siblings.
func TestPropertySensitiveCustomFieldAndFocusedSiblingPasteGuard(t *testing.T) {
	checked := 0
	proof := clipboardSHA256Hex("safe listing text")
	dev := deviceEntry{id: "dev_prop", capabilities: []string{capabilitySafePaste}}
	sensitiveNames := []string{"Password", "PIN码", "验证码", "CVV", "totp_code", "hotpinput", "captcha"}
	plainNames := []string{"Search", "Hotpot", "Description", "Memo", "Title"}

	for seed := 0; seed < propertySeeds; seed++ {
		r := propRNG(seed)
		sens := sensitiveNames[r.IntN(len(sensitiveNames))]
		plain := plainNames[r.IntN(len(plainNames))]
		yes := true

		// Ref-less input_text must be blocked whenever a sensitive custom element is present.
		obsRefless := screenObserveResponse{
			SnapshotID: "snap_" + propString(r, propLowerAlnum, 4, 8),
			TopPackage: "com.example." + propString(r, propLowerAlnum, 3, 6),
			ImeVisible: &yes,
			Elements: []screenElement{
				{Ref: "@e1", Name: plain, Focused: r.IntN(2) == 0},
				{Ref: "@e2", ResourceID: "com.example:id/" + sens, Focused: r.IntN(2) == 0},
			},
		}
		if directTextAllowed(hubPlannedAction{Action: "input_text", Text: "NonOtpText!"}, obsRefless) {
			t.Fatalf("seed %d: ref-less input_text bypassed sensitive element %q", seed, sens)
		}
		checked++

		// Explicit unfocused non-sensitive ref must be blocked when a sensitive sibling is focused.
		obsPasteBlock := screenObserveResponse{
			Elements: []screenElement{
				{Ref: "@e1", Name: plain, Editable: true, Focused: false},
				{Ref: "@e2", Name: sens, Editable: true, Focused: true},
			},
		}
		if reason := pastePreflight(proof, dev, obsPasteBlock, map[string]any{"ref": "@e1"}); reason == "" {
			t.Fatalf("seed %d: pastePreflight allowed unfocused %q while sensitive %q was focused", seed, plain, sens)
		}
		checked++

		// Explicit focused non-sensitive ref remains allowed when sensitive sibling is NOT focused.
		obsPasteAllow := screenObserveResponse{
			Elements: []screenElement{
				{Ref: "@e1", Name: plain, Editable: true, Focused: true},
				{Ref: "@e2", Name: sens, Editable: true, Focused: false},
			},
		}
		if reason := pastePreflight(proof, dev, obsPasteAllow, map[string]any{"ref": "@e1"}); reason != "" {
			t.Fatalf("seed %d: pastePreflight falsely blocked focused %q: %s", seed, plain, reason)
		}
		checked++
	}
	if checked < propertySeeds*3 {
		t.Fatalf("anti-vacuity gate: checked=%d, want >= %d", checked, propertySeeds*3)
	}
}
