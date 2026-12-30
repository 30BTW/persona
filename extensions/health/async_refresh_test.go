package main

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/persona-extensions/extensions/health/internal/devices"
)

func TestTellLifecycleInvalidatesHomeAfterEachCommit(t *testing.T) {
	env := newX4Env(t)
	svc := env.svc
	host := exttest.Start(t, manifest, exttest.Serve(t, svc.program()))
	svc.setHostInstallation(x4Installation)

	code, body, raw := x4Post(t, svc, compatTellPath, `{"client_id":"client-refresh","text":"Remember this workout"}`)
	if code != http.StatusAccepted {
		t.Fatalf("receive tell: %d %s", code, raw)
	}
	id := body["id"].(string)
	x4AssertHomeInvalidations(t, host, "received", 1)

	execute := `{"tell_id":"` + id + `","execution_id":"exec-refresh"}`
	if code, _, _ := x4Post(t, svc, compatTellExecutedPath, execute); code != http.StatusConflict {
		t.Fatalf("execution before delivery returned %d", code)
	}
	x4AssertHomeInvalidations(t, host, "rejected execution", 1)

	round, err := env.devices.TellInbox().DeliverPending(t.Context(), 1)
	if err != nil || round.Delivered != 1 {
		t.Fatalf("deliver pending: %+v, %v", round, err)
	}
	x4AssertHomeInvalidations(t, host, "delivered", 2)

	if code, _, raw := x4Post(t, svc, compatTellExecutedPath, execute); code != http.StatusOK {
		t.Fatalf("execute tell: %d %s", code, raw)
	}
	x4AssertHomeInvalidations(t, host, "executed", 3)
	if code, _, raw := x4Post(t, svc, compatTellExecutedPath, execute); code != http.StatusOK {
		t.Fatalf("repeat execution: %d %s", code, raw)
	}
	x4AssertHomeInvalidations(t, host, "repeated execution", 3)
}

func TestWorkoutUploadInvalidatesHomeAfterNewReceipt(t *testing.T) {
	env := newCompatTestEnv(t)
	svc := env.svc
	host := exttest.Start(t, manifest, exttest.Serve(t, svc.program()))
	upload := svc.compatHTTP()
	headers := map[string]string{"X-Health-Workout-Task": devices.TaskID(compatWorkoutID)}
	body := compatValidWorkoutBody()

	for _, step := range []struct {
		name, method, path, body string
		wantStatus, wantEvents   int
	}{
		{"invalid upload", http.MethodPost, compatWorkoutsPath, `{}`, http.StatusBadRequest, 0},
		{"new receipt", http.MethodPost, compatWorkoutsPath, body, http.StatusOK, 1},
		{"receipt lookup", http.MethodGet, compatWorkoutsPath + "/" + compatWorkoutID, "", http.StatusOK, 1},
		{"duplicate upload", http.MethodPost, compatWorkoutsPath, body, http.StatusOK, 1},
	} {
		t.Run(step.name, func(t *testing.T) {
			response := compatTestRequest(t, upload, step.method, step.path, step.body, headers)
			if response.Code != step.wantStatus {
				t.Fatalf("status = %d, want %d: %s", response.Code, step.wantStatus, response.Body)
			}
			x4AssertHomeInvalidations(t, host, step.name, step.wantEvents)
		})
	}

	failedStore := compatFailingWorkoutStore{WorkoutStore: devices.NewMemoryStore()}
	d, err := devices.New(devices.Options{WorkoutStore: failedStore, Clock: svc.clock})
	if err != nil {
		t.Fatal(err)
	}
	svc.setDevices(d)
	response := compatTestRequest(t, upload, http.MethodPost, compatWorkoutsPath, body, headers)
	if response.Code != http.StatusServiceUnavailable {
		t.Fatalf("failed commit: %d %s", response.Code, response.Body)
	}
	x4AssertHomeInvalidations(t, host, "failed commit", 1)
}

func acceptDeviceWorkout(_ context.Context, task devices.WorkoutTask) (devices.WorkoutTaskConfirmation, error) {
	return devices.WorkoutTaskConfirmation{TaskID: task.ID, Created: true}, nil
}

func TestDeviceToolWritesInvalidateHomeAfterCommit(t *testing.T) {
	svc := newTestService(t, nil, nil)
	host := exttest.Start(t, manifest, exttest.Serve(t, svc.program()))
	svc.setHostInstallation(x4Installation)
	d, err := devices.New(devices.Options{
		Store: devices.NewMemoryStore(), Clock: svc.clock, InstallationID: x4Installation,
		Tasks: devices.WorkoutTaskFunc(acceptDeviceWorkout),
	})
	if err != nil {
		t.Fatal(err)
	}
	svc.setDevices(d)
	mcp := svc.mcpNamespace()
	report, err := json.Marshal(devices.WorkoutReport{
		ID: "workout-tool-test", Title: "Example workout", Activity: "walking",
		Start: fixedNow.Add(-time.Hour), End: fixedNow, Duration: 3600,
	})
	if err != nil {
		t.Fatal(err)
	}
	tellArgs := wire.MCPToolArguments(`{"client_id":"client-tool","text":"Example note"}`)

	for _, step := range []struct {
		name, method, contribution, requestID string
		args                                  wire.MCPToolArguments
		wantEvents                            int
		wantError                             bool
	}{
		{"read inbox", "call", devices.ToolTellList, "", nil, 0, false},
		{"receive tell", "do", devices.ToolTellReceive, "tell-1", tellArgs, 1, false},
		{"duplicate tell", "do", devices.ToolTellReceive, "tell-2", tellArgs, 1, false},
		{"invalid report", "do", devices.ToolWorkoutReport, "report-0", wire.MCPToolArguments("{}"), 1, true},
		{"submit report", "do", devices.ToolWorkoutReport, "report-1", wire.MCPToolArguments(report), 2, false},
		{"duplicate report", "do", devices.ToolWorkoutReport, "report-2", wire.MCPToolArguments(report), 2, false},
	} {
		t.Run(step.name, func(t *testing.T) {
			var raw []byte
			var err error
			if step.method == "do" {
				raw, err = json.Marshal(wire.MCPToolDoParams{
					Contribution: wire.MCPToolName(step.contribution), ConversationID: "conv-tools",
					RequestID: wire.MCPToolRequestID(step.requestID), Args: step.args,
				})
			} else {
				raw, err = json.Marshal(wire.MCPToolCallParams{
					Contribution: wire.MCPToolName(step.contribution), ConversationID: "conv-tools", Args: step.args,
				})
			}
			if err != nil {
				t.Fatal(err)
			}
			if _, err := mcp(t.Context(), step.method, raw); (err != nil) != step.wantError {
				t.Fatalf("tool %s/%s: %v", step.method, step.contribution, err)
			}
			x4AssertHomeInvalidations(t, host, step.name, step.wantEvents)
		})
	}
}
