package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/loadadmit"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestAdaptivePlacementDispatchRecommendationEndToEnd(t *testing.T) {
	disk := proto.DiskSpace{Mount: "/", Total: 500 * testGiB, Free: 200 * testGiB}
	post := func(svc *assistant.Service, body string) assistantwire.PlacementRecommendResponse {
		t.Helper()
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/v1/assistant/placement/recommend", strings.NewReader(body))
		req.Header.Set(assistant.RoleHeader, "full")
		svc.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("POST recommend %s = %d %s", body, rec.Code, rec.Body.String())
		}
		var resp assistantwire.PlacementRecommendResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		return resp
	}

	setHostSample := func(devs *intTestDevices, id string, load1 float64, totalBytes, availBytes int64, stale bool) {
		s := makeSample(load1, 16, 12, 0, disk)
		s.MemTotal = totalBytes
		s.MemUsed = totalBytes - availBytes
		if stale {
			s.T = time.Now().Add(-2 * time.Minute).Unix()
		}
		devs.mu.Lock()
		devs.samples[id] = s
		devs.mu.Unlock()
	}

	t.Run("disabled switch preserves legacy ordering", func(t *testing.T) {
		svc, _, devs, _ := newIntegrationService(t, map[string]any{
			"enabled":          true,
			"min_memory_bytes": 2 * testGiB,
			"adaptive_placement": map[string]any{
				"enabled":                     false,
				"heavy_min_total_bytes":       24 * testGiB,
				"heavy_preferred_total_bytes": 48 * testGiB,
			},
		})
		// low-disk has 0 working agents while healthy-disk has 1, so legacy ordering picks low-disk.
		setHostSample(devs, "hub-box", 0.2, 16*testGiB, 12*testGiB, false)
		setHostSample(devs, "low-disk", 0.2, 24*testGiB, 14*testGiB, false)
		setHostSample(devs, "healthy-disk", 0.5, 64*testGiB, 14*testGiB, false)

		resp := post(svc, `{"workload":"heavy"}`)
		if resp.AutoMachineID != "low-disk" {
			t.Fatalf("disabled switch auto = %q, want legacy low-disk (%+v)", resp.AutoMachineID, resp)
		}
		if !dispatchRecommendation(t, resp.Recommendations, "hub-box").Eligible {
			t.Fatalf("disabled switch must leave hub-box eligible: %+v", resp.Recommendations)
		}
	})

	t.Run("zero-config adaptive placement matches heavy, light, and standard across 16G+32G+64G", func(t *testing.T) {
		svc, _, devs, _ := newIntegrationService(t, map[string]any{
			"enabled":              true,
			"min_memory_bytes":     2 * testGiB,
			"hub_min_memory_bytes": 2 * testGiB,
			"machines": map[string]any{
				"healthy-disk": map[string]any{"min_memory_bytes": 2 * testGiB},
				"low-disk":     map[string]any{"min_memory_bytes": 2 * testGiB},
			},
			"adaptive_placement": map[string]any{
				"enabled": true,
			},
		})
		// 16 GiB (hub-box), 32 GiB (low-disk, 0 working), 64 GiB (healthy-disk, 1 working).
		// Proportional heavy budget on 64 GiB is 8 GiB -> exact boundary = floor(2 GiB) + 8 GiB = 10 GiB.
		setHostSample(devs, "hub-box", 0.2, 16*testGiB, 12*testGiB, false)
		setHostSample(devs, "low-disk", 0.2, 32*testGiB, 22*testGiB, false)
		setHostSample(devs, "healthy-disk", 0.5, 64*testGiB, 10*testGiB, false)

		// 1. heavy picks 64 GiB healthy-disk at exact proportional headroom boundary.
		heavyResp := post(svc, `{"workload":"heavy"}`)
		if heavyResp.AutoMachineID != "healthy-disk" {
			t.Fatalf("zero-config adaptive heavy auto = %q, want healthy-disk (%+v)", heavyResp.AutoMachineID, heavyResp)
		}

		// 2. heavy drops 1 byte below proportional headroom on 64 GiB -> MemoryReserveKey and fallback to 32 GiB low-disk.
		setHostSample(devs, "healthy-disk", 0.5, 64*testGiB, 10*testGiB-1, false)
		heavyFB := post(svc, `{"workload":"heavy"}`)
		if heavyFB.AutoMachineID != "low-disk" {
			t.Fatalf("zero-config heavy fallback auto = %q, want low-disk (%+v)", heavyFB.AutoMachineID, heavyFB)
		}
		dispatchExclusion(t, dispatchRecommendation(t, heavyFB.Recommendations, "healthy-disk"), loadadmit.MemoryReserveKey)

		// 3. light prefers healthy non-large host (low-disk) even when 64 GiB healthy-disk has 48 GiB free.
		setHostSample(devs, "healthy-disk", 0.2, 64*testGiB, 48*testGiB, false)
		lightResp := post(svc, `{"workload":"light"}`)
		if lightResp.AutoMachineID == "healthy-disk" || lightResp.AutoMachineID == "" {
			t.Fatalf("zero-config light auto = %q, want healthy non-large host releasing 64 GiB (%+v)", lightResp.AutoMachineID, lightResp)
		}

		// 4. When both non-large hosts are under memory pressure (< 1/3 RAM free), light falls back cleanly to 64 GiB healthy-disk.
		setHostSample(devs, "hub-box", 0.2, 16*testGiB, 4*testGiB, false)
		setHostSample(devs, "low-disk", 0.2, 32*testGiB, 8*testGiB, false)
		lightFB := post(svc, `{"workload":"light"}`)
		if lightFB.AutoMachineID != "healthy-disk" {
			t.Fatalf("light fallback when small hosts pressured = %q, want healthy-disk (%+v)", lightFB.AutoMachineID, lightFB)
		}

		// 5. standard preserves balanced legacy ranking (low-disk with 0 working beats healthy-disk with 1 working).
		setHostSample(devs, "low-disk", 0.2, 32*testGiB, 22*testGiB, false)
		stdResp := post(svc, `{"workload":"standard"}`)
		if stdResp.AutoMachineID != "low-disk" {
			t.Fatalf("standard workload auto = %q, want balanced low-disk (%+v)", stdResp.AutoMachineID, stdResp)
		}
	})

	t.Run("single-host 8 GiB cluster runs heavy, standard, and light without hardcoded 6 GiB deadlock", func(t *testing.T) {
		svc, hub, devs, _ := newIntegrationService(t, map[string]any{
			"enabled":              true,
			"hub_min_memory_bytes": 2 * testGiB,
			"adaptive_placement": map[string]any{
				"enabled": true,
			},
		})
		hub.mu.Lock()
		hub.devices = hub.devices[:1] // single 8 GiB hub-box only
		hub.mu.Unlock()

		// Exact 8 GiB proportional heavy threshold: floor(2 GiB) + budget(2.5 GiB) = 4.5 GiB.
		exact8G := 2*testGiB + loadadmit.MemoryStandardBytes
		setHostSample(devs, "hub-box", 0.2, 8*testGiB, exact8G, false)
		for _, wl := range []string{"heavy", "standard", "light"} {
			resp := post(svc, `{"workload":"`+wl+`"}`)
			if resp.AutoMachineID != "hub-box" {
				t.Fatalf("single 8 GiB host failed for %s: got %+v", wl, resp)
			}
		}

		// 1 byte below proportional safety headroom -> heavy refused with MemoryReserveKey (never downgraded to standard).
		setHostSample(devs, "hub-box", 0.2, 8*testGiB, exact8G-1, false)
		shortHeavy := post(svc, `{"workload":"heavy"}`)
		if shortHeavy.AutoMachineID != "" {
			t.Fatalf("single 8 GiB host 1 byte below heavy safety line must refuse: %+v", shortHeavy)
		}
		dispatchExclusion(t, dispatchRecommendation(t, shortHeavy.Recommendations, "hub-box"), loadadmit.MemoryReserveKey)
	})

	t.Run("optional heavy_min_total_bytes, stale sample, and candidate_machines whitelist never skip admission", func(t *testing.T) {
		svc, _, devs, _ := newIntegrationService(t, map[string]any{
			"enabled":              true,
			"min_memory_bytes":     2 * testGiB,
			"hub_min_memory_bytes": 2 * testGiB,
			"machines": map[string]any{
				"healthy-disk": map[string]any{"min_memory_bytes": 2 * testGiB},
			},
			"adaptive_placement": map[string]any{
				"enabled":                     true,
				"heavy_min_total_bytes":       24 * testGiB,
				"heavy_preferred_total_bytes": 48 * testGiB,
			},
		})
		setHostSample(devs, "hub-box", 0.2, 16*testGiB, 12*testGiB, false)
		setHostSample(devs, "low-disk", 0.2, 24*testGiB, 14*testGiB, false)
		setHostSample(devs, "healthy-disk", 0.5, 64*testGiB, 10*testGiB, false)

		resp := post(svc, `{"workload":"heavy"}`)
		if resp.AutoMachineID != "healthy-disk" {
			t.Fatalf("heavy auto = %q, want healthy-disk (%+v)", resp.AutoMachineID, resp)
		}
		hubRec := dispatchRecommendation(t, resp.Recommendations, "hub-box")
		if hubRec.Eligible {
			t.Fatalf("16 GiB hub-box must be refused when heavy_min_total_bytes=24 GiB: %+v", hubRec)
		}
		dispatchExclusion(t, hubRec, loadadmit.MemoryTotalKey)
		var foundTotalArgs bool
		for _, ex := range hubRec.Exclusions {
			if ex.Key == loadadmit.MemoryTotalKey && ex.Args != nil && ex.Args.Total == "16.0 GiB" && ex.Args.Limit == "24.0 GiB" {
				foundTotalArgs = true
			}
		}
		if !foundTotalArgs {
			t.Fatalf("unexpected MemoryTotalKey args in %+v", hubRec.Exclusions)
		}
		if !dispatchRecommendation(t, post(svc, `{"workload":"standard"}`).Recommendations, "hub-box").Eligible {
			t.Fatal("standard workload must keep 16 GiB hub-box eligible")
		}

		// Stale low-disk + 1 byte short healthy-disk + below-min hub-box with explicit candidate_machines whitelist.
		setHostSample(devs, "low-disk", 0.2, 24*testGiB, 14*testGiB, true)
		setHostSample(devs, "healthy-disk", 0.5, 64*testGiB, 10*testGiB-1, false)
		wlResp := post(svc, `{"workload":"heavy","candidate_machines":["hub-box","low-disk","healthy-disk"]}`)
		if wlResp.AutoMachineID != "" {
			t.Fatalf("candidate_machines must not skip admission or downgrade heavy: got %+v", wlResp)
		}
		dispatchExclusion(t, dispatchRecommendation(t, wlResp.Recommendations, "hub-box"), loadadmit.MemoryTotalKey)
		dispatchExclusion(t, dispatchRecommendation(t, wlResp.Recommendations, "healthy-disk"), loadadmit.MemoryReserveKey)
		dispatchExclusion(t, dispatchRecommendation(t, wlResp.Recommendations, "low-disk"), "assistant-tasks.admission_stale")
	})

	t.Run("task_plan auto-placement routes light to healthy small host and tracks proportional heavy reservation", func(t *testing.T) {
		svc, hub, devs, _ := newIntegrationService(t, map[string]any{
			"enabled":              true,
			"min_memory_bytes":     2 * testGiB,
			"hub_min_memory_bytes": 2 * testGiB,
			"machines": map[string]any{
				"healthy-disk": map[string]any{"min_memory_bytes": 2 * testGiB},
				"low-disk":     map[string]any{"min_memory_bytes": 2 * testGiB},
			},
			"adaptive_placement": map[string]any{
				"enabled": true,
			},
		})
		// hub-box=16 GiB (busy with 2 working agents), low-disk=16 GiB (12 GiB free, 0 working),
		// healthy-disk=64 GiB (14 GiB free: fits ONE 8 GiB proportional heavy session above 2 GiB floor; 2nd needs 18 GiB).
		setHostSample(devs, "hub-box", 0.2, 16*testGiB, 12*testGiB, false)
		setHostSample(devs, "low-disk", 0.2, 16*testGiB, 12*testGiB, false)
		setHostSample(devs, "healthy-disk", 0.5, 64*testGiB, 14*testGiB, false)

		submitTask := func(title, workload string) string {
			t.Helper()
			res := svc.Tool(context.Background(), assistant.ToolCall{
				MachineID: "hub-box",
				SessionID: "main-sess",
				Name:      "task_plan",
				Arguments: json.RawMessage(`{"tasks":[{"title":"` + title + `","prompt":"Run adaptive task","cwd":"/home/dev/repo","role":"worker","readonly":true,"goal":"Verify adaptive placement","user_requested":true,"why":"Test adaptive placement","placement_constraints":{"workload":"` + workload + `"}}]}`),
			})
			if res.IsError {
				t.Fatalf("task_plan %q (%s) failed: %+v", title, workload, res)
			}
			select {
			case picked := <-hub.starts:
				return picked
			case <-time.After(10 * time.Second):
				t.Fatalf("timed out waiting for automatic placement start of %q", title)
				return ""
			}
		}

		// 1. Light task picks healthy 16 GiB host (low-disk), preserving 64 GiB healthy-disk for heavy tasks.
		if lightHost := submitTask("Light pass", "light"); lightHost != "low-disk" {
			t.Fatalf("light task picked %q, want healthy small host low-disk", lightHost)
		}
		// 2. First heavy task picks 64 GiB healthy-disk and records its 8 GiB proportional warm-up reservation.
		if firstHeavy := submitTask("Heavy pass 1", "heavy"); firstHeavy != "healthy-disk" {
			t.Fatalf("first heavy task picked %q, want large host healthy-disk", firstHeavy)
		}
		// 3. Second immediate heavy task sees the 8 GiB reservation on healthy-disk (14 - 2 - 8 = 4 < 8 GiB)
		// and cleanly falls back to healthy 16 GiB low-disk (12 - 2 - 1 light reservation = 9 >= 4 GiB heavy budget).
		if secondHeavy := submitTask("Heavy pass 2", "heavy"); secondHeavy != "low-disk" {
			t.Fatalf("second heavy task picked %q, want fallback low-disk", secondHeavy)
		}
	})
}
