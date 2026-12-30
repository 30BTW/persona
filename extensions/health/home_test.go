package main

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/persona-extensions/extensions/health/internal/activity"
	"github.com/nwverse/persona-extensions/extensions/health/internal/devices"
	"github.com/nwverse/persona-extensions/extensions/health/internal/healthapi"
	"github.com/nwverse/persona-extensions/extensions/health/internal/healthtest"
	"github.com/nwverse/persona-extensions/extensions/health/internal/strength"
)

type slowHomeRelay struct{ cancelled chan struct{} }

func (slowHomeRelay) DeviceRelayDevices(context.Context, wire.DeviceRelayDevicesParams) (wire.DeviceRelayDevicesResult, error) {
	return wire.DeviceRelayDevicesResult{Devices: []wire.DeviceRelayDevice{{
		DeviceID: "phone-selected", Online: true,
		OriginBinding: &wire.DeviceRelayOriginSupport{Version: 1, Required: true},
	}}}, nil
}

func (r slowHomeRelay) DeviceRelayCall(context.Context, wire.DeviceRelayCallParams) (wire.DeviceRelayCallResult, error) {
	<-r.cancelled
	return wire.DeviceRelayCallResult{}, context.Canceled
}

func (r slowHomeRelay) DeviceRelayCancel(ctx context.Context, _ wire.DeviceRelayCancelParams) (wire.DeviceRelayCancelResult, error) {
	defer close(r.cancelled)
	<-ctx.Done()
	return wire.DeviceRelayCancelResult{}, ctx.Err()
}

func TestHomeBudgetKeepsLocalRecordsVisible(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		env := newX4Env(t)
		svc := env.svc
		code, _, body := x4Post(t, svc, compatToolsIntakePath, x4ToolBody("log", map[string]any{
			"kind": "water", "amount": 275,
		}, "conv-home"))
		if code != 200 {
			t.Fatalf("log water: %d %s", code, body)
		}
		exercise := x4CreateExercise(t, env)
		if _, err := env.mem.AddSets(t.Context(), []strength.Set{{
			ID: "set-home", ExerciseID: strength.ExerciseID(exercise), WeightKg: 20, Reps: 8, At: fixedNow,
		}}); err != nil {
			t.Fatal(err)
		}
		svc.registry.Replace(svc.currentStrength().Feature())
		relay := slowHomeRelay{cancelled: make(chan struct{})}
		d, err := devices.New(devices.Options{
			Store: env.devStore, Transport: devices.NewRelayTransport(relay),
			DeviceID: "phone-selected", Clock: svc.clock,
		})
		if err != nil {
			t.Fatal(err)
		}
		svc.registry.Replace(d.Feature())
		activityRelay := slowHomeRelay{cancelled: make(chan struct{})}
		activityPhone, err := devices.New(devices.Options{
			Store: env.devStore, Transport: devices.NewRelayTransport(activityRelay),
			DeviceID: "phone-selected", Clock: svc.clock,
		})
		if err != nil {
			t.Fatal(err)
		}
		svc.registry.Replace(activity.New(activityPhone, nil, svc.clock, time.UTC).Feature())

		start := time.Now()
		view, err := svc.render(t.Context(), uiRequest("en", "", ""))
		if err != nil {
			t.Fatal(err)
		}
		elapsed := time.Since(start)
		t.Logf("home render with blocked relay and cancel: %v", elapsed)
		if elapsed != homeDeviceBudget {
			t.Errorf("both phone cards should share one deadline: got %v, want %v", elapsed, homeDeviceBudget)
		}
		if row := rowByKey(t, view, "intake"); !strings.Contains(row.Value, "275") {
			t.Errorf("local water total missing: %+v", row)
		}
		if row := rowByKey(t, view, "strength"); row.Value != "1 set" {
			t.Errorf("local set count missing: %+v", row)
		}
		if row := rowByKey(t, view, "devices"); row.Value != "No response yet" || row.Action == nil {
			t.Errorf("slow phone should keep the device page reachable: %+v", row)
		}
		if row := rowByKey(t, view, "activity"); row.Value != "No response yet" || row.Action == nil {
			t.Errorf("slow phone should keep the activity page reachable: %+v", row)
		}
		<-relay.cancelled
		<-activityRelay.cancelled
		synctest.Wait()
	})
}

func TestOpenDevicesKeepsFullRelayTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d, err := devices.New(devices.Options{
			Store: devices.NewMemoryStore(), Transport: devices.NewRelayTransport(slowHomeRelay{cancelled: make(chan struct{})}),
			DeviceID: "phone-selected",
		})
		if err != nil {
			t.Fatal(err)
		}
		registry := healthapi.NewRegistry()
		registry.Replace(d.Feature())
		svc := newTestService(t, registry, nil)
		start := time.Now()
		result, err := svc.action(t.Context(), uiRequest("en", "", "open:devices"))
		if err != nil || result.View == nil {
			t.Fatalf("open devices: %+v, %v", result, err)
		}
		if elapsed := time.Since(start); elapsed != 25*time.Second {
			t.Errorf("explicit device page used %v for relay and cancellation, want 25s", elapsed)
		}
	})
}

func TestActivityHomeOpensProductionPage(t *testing.T) {
	const phone = "dev_activity"
	clock := healthtest.NewClock(fixedNow)
	transport := devices.NewMemoryTransport(devices.Device{
		ID: phone, Online: true, Permission: devices.PermissionGranted,
		ProtocolVersions: []int{devices.ProtocolVersion},
	})
	today := fixedNow.Truncate(24 * time.Hour)
	transport.AddSummaries(
		devices.Summary{Type: devices.TypeSteps, Value: 1234, Start: today, End: fixedNow},
		devices.Summary{Type: devices.TypeSteps, Value: 400, Start: today.AddDate(0, 0, -20), End: today.AddDate(0, 0, -19)},
	)
	d, err := devices.New(devices.Options{
		Store: devices.NewMemoryStore(), Transport: transport, DeviceID: phone, Clock: clock,
	})
	if err != nil {
		t.Fatal(err)
	}
	svc := newService(Options{Devices: d, Clock: clock})
	exttest.StartWith(t, manifest, exttest.Serve(t, svc.program()), func(p *wire.InitializeParams) {
		p.Hub.OwnerRef = "owner-test"
		p.Hub.InstallationRef = "installation-test"
		p.Hub.Timezone = "UTC"
		p.Granted.Storage = &wire.StoragePermission{Records: []string{"devices_tells", "devices_clients", "devices_workouts"}}
	})
	req := uiRequest("en", "", "")
	req.UIVersion = 17
	view, err := svc.render(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	row := rowByKey(t, view, "activity")
	if !strings.Contains(row.Value, "1234") || row.Action == nil || row.Action.Push == nil {
		t.Fatalf("activity summary and navigation = %+v", row)
	}

	req.State = row.Action.Push.State
	page, err := svc.render(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	points := rowByKey(t, page, "trend-steps").Series[0].Points
	if len(points) != 7 || points[6].Value != 1234 || !points[0].Missing || !page.NoCache {
		t.Fatalf("seven-day view = %+v", page)
	}
	req.State, req.Action = page.State, "activity.range"
	req.Values = map[string]string{"days": "30"}
	result, err := svc.action(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	points = rowByKey(t, result.View, "trend-steps").Series[0].Points
	if len(points) != 30 || points[9].Value != 400 || points[9].Missing {
		t.Fatalf("thirty-day points = %+v", points)
	}
	if err := wire.CheckView(result.View); err != nil {
		t.Fatal(err)
	}
	req.State, req.Action = result.View.State, "back"
	result, err = svc.action(t.Context(), req)
	if err != nil || result.View == nil || result.View.State != "" {
		t.Fatalf("back to Health = %+v, %v", result, err)
	}
}

func TestActivityHomeUsesOnlyFreshOptedInSnapshotForSelectedPhone(t *testing.T) {
	const phone = "dev_selected"
	svc, _, clock := newOfflineCacheTest(t)
	transport := devices.NewMemoryTransport(devices.Device{ID: phone})
	d, err := devices.New(devices.Options{
		Store: devices.NewMemoryStore(), Transport: transport, DeviceID: phone, Clock: clock,
	})
	if err != nil {
		t.Fatal(err)
	}
	svc.registry.Replace(activity.New(d, svc.currentOfflineCache().activitySummary, clock, time.UTC).Feature())
	handler := svc.compatHTTP()
	enableOfflineCacheTest(t, handler)
	asOf := fixedNow.Add(-10 * time.Minute)
	for id, body := range map[string]string{
		phone:       offlineCacheTestSummary(asOf, 2468),
		"dev_other": offlineCacheTestSummary(fixedNow, 9999),
	} {
		if resp := uploadOfflineCacheTestSummary(t, handler, id, body); resp.Code != 200 {
			t.Fatalf("upload = %d %s", resp.Code, resp.Body)
		}
	}
	req := uiRequest("en", "", "")
	req.UIVersion = 17
	view, err := svc.render(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	row := rowByKey(t, view, "activity")
	if row.Value != "2468 steps" || !strings.Contains(row.Subtitle, "2026-12-23 08:20 UTC") || row.Action == nil {
		t.Fatalf("activity offline summary = %+v", row)
	}
	pageReq := *req
	pageReq.State = row.Action.Push.State
	page, err := svc.render(t.Context(), &pageReq)
	if err != nil {
		t.Fatal(err)
	}
	if status := rowByKey(t, page, "phone-status").Text; !strings.Contains(status, "2026-12-23 08:20 UTC") {
		t.Errorf("activity offline page status = %q", status)
	}
	if points := rowByKey(t, page, "trend-steps").Series[0].Points; points[6].Value != 2468 || points[6].Missing {
		t.Errorf("activity offline page points = %+v", points)
	}

	transport.SetDevices([]devices.Device{{ID: phone, Online: true, Permission: devices.PermissionDenied}})
	view, err = svc.render(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	row = rowByKey(t, view, "activity")
	if row.Value != "" || !strings.Contains(row.Subtitle, "denied") {
		t.Errorf("a denial must not use the saved readings: %+v", row)
	}

	transport.SetDevices([]devices.Device{{ID: phone}})
	clock.Set(asOf.Add(48 * time.Hour))
	view, err = svc.render(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	row = rowByKey(t, view, "activity")
	if row.Value != "" || row.Subtitle != "Your selected phone is offline." {
		t.Errorf("the expired snapshot and the other phone's fresh snapshot must be excluded: %+v", row)
	}

	clock.Set(fixedNow)
	snapshot, err := svc.currentOfflineCache().activitySummary(t.Context(), phone, fixedNow)
	if err != nil || snapshot.AsOf.IsZero() {
		t.Fatalf("expected snapshot before opt-out, got %+v, %v", snapshot, err)
	}
	settings := offlineCacheForwardedPath + "/settings"
	response := compatTestRequest(t, handler, "PUT", settings, `{"enabled":false,"revision":1}`, nil)
	if response.Code != 200 {
		t.Fatalf("disable = %d %s", response.Code, response.Body)
	}
	view, err = svc.render(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	row = rowByKey(t, view, "activity")
	if row.Value != "" || row.Subtitle != "Your selected phone is offline." {
		t.Errorf("opt-out should remove saved readings from the activity card: %+v", row)
	}
}

func TestHomeRendersAllLanguagesAsUnavailableWithoutPretendingZero(t *testing.T) {
	svc := newTestService(t, nil, nil)
	titles := map[string]string{"en": "Health", "ja": "ヘルス", "zh-Hans": "健康"}
	for lang, title := range titles {
		t.Run(lang, func(t *testing.T) {
			view, err := svc.render(t.Context(), uiRequest(lang, "", ""))
			if err != nil {
				t.Fatal(err)
			}
			if view.Title != title || !view.NoCache || view.State != "" {
				t.Fatalf("title=%q no_cache=%v state=%q", view.Title, view.NoCache, view.State)
			}
			rows := view.Sections[1].Items
			if len(rows) != len(healthapi.Areas()) {
				t.Fatalf("got %d area rows, want %d", len(rows), len(healthapi.Areas()))
			}
			for _, area := range healthapi.Areas() {
				row := rowByKey(t, view, string(area))
				if row.Value != text(lang, "status.not_connected") {
					t.Errorf("%s value = %q, want not-connected label", area, row.Value)
				}
				if row.Action != nil {
					t.Errorf("%s advertises an action without a registered page: %+v", area, row.Action)
				}
			}
			for _, section := range view.Sections {
				for _, item := range section.Items {
					if item.Type == "metric" || item.Type == "progress" {
						t.Errorf("home shows a numeric %s without a source: %+v", item.Type, item)
					}
				}
			}
			raw, err := json.Marshal(view)
			if err != nil {
				t.Fatal(err)
			}
			if err := exttest.CheckView(raw, false); err != nil {
				t.Fatalf("view contract: %v\n%s", err, raw)
			}
		})
	}
}

func TestHomeAndDevicePageDistinguishPhoneStatesInAllLanguages(t *testing.T) {
	const selected = "phone-selected"
	for _, state := range []struct {
		name, boundID   string
		present, online bool
		permission      devices.Permission
		en, zh, ja      string
	}{
		{"no selection", "", true, true, devices.PermissionGranted, "No phone selected", "尚未选择手机", "スマホが未選択"},
		{"not reachable", selected, false, false, devices.PermissionUnknown, "isn’t reachable", "暂时无法连接所选手机", "選択したスマホに接続できません"},
		{"offline", selected, true, false, devices.PermissionUnknown, "phone is offline", "所选手机已离线", "スマホはオフライン"},
		{"permission needed", selected, true, true, devices.PermissionUnknown, "Health access is needed", "尚未授权访问健康数据", "アクセスが必要"},
		{"permission denied", selected, true, true, devices.PermissionDenied, "Health access was denied", "健康数据访问被拒绝", "アクセスが拒否"},
	} {
		for lang, want := range map[string]string{"en": state.en, "zh-Hans": state.zh, "ja": state.ja} {
			t.Run(state.name+"/"+lang, func(t *testing.T) {
				transport := devices.NewMemoryTransport()
				if state.present {
					transport.SetDevices([]devices.Device{{
						ID: selected, Name: "Test phone", Online: state.online, Permission: state.permission,
						ProtocolVersions: []int{devices.ProtocolVersion},
					}})
				}
				d, err := devices.New(devices.Options{Store: devices.NewMemoryStore(), Transport: transport, DeviceID: state.boundID})
				if err != nil {
					t.Fatal(err)
				}
				registry := healthapi.NewRegistry()
				registry.Replace(d.Feature())
				svc := newTestService(t, registry, healthtest.Allow(healthapi.CapabilityDeviceWrite))
				home, err := svc.render(t.Context(), uiRequest(lang, "", ""))
				if err != nil {
					t.Fatal(err)
				}
				row := rowByKey(t, home, "devices")
				if !strings.Contains(row.Subtitle, want) || row.Value != "" {
					t.Fatalf("home phone status = %q, %q, want %q", row.Subtitle, row.Value, want)
				}
				if row.Action == nil || row.Action.ID != "open:devices" || row.Action.Push == nil ||
					row.Action.Push.State != healthapi.StateForArea(healthapi.AreaDevices) {
					t.Fatalf("home phone action = %+v", row.Action)
				}
				page, err := svc.action(t.Context(), uiRequest(lang, "", row.Action.ID))
				if err != nil {
					t.Fatal(err)
				}
				if got := rowByKey(t, page.View, "dev-availability").Text; !strings.Contains(got, want) {
					t.Errorf("device page status = %q, want %q", got, want)
				}
				if state.boundID == "" && (d.SelectedDevice() != "" || buttonWithID(page.View, "devices.select") == nil) {
					t.Fatal("the user should be able to choose a phone without an implicit selection")
				}
			})
		}
	}
}

func TestHomeUsesFeatureStatusAndKeepsFailuresLocal(t *testing.T) {
	registry := healthapi.NewRegistry()
	intakeStatus := &healthtest.Status{Value: healthapi.Status{Ready: true, Value: "1,250 ml", Detail: "Today"}}
	intakePage := &healthtest.Page{}
	if err := registry.Register(healthapi.Feature{Area: healthapi.AreaIntake, Page: intakePage, Status: intakeStatus}); err != nil {
		t.Fatal(err)
	}
	strengthStatus := &healthtest.Status{Err: errors.New("source offline")}
	if err := registry.Register(healthapi.Feature{Area: healthapi.AreaStrength, Status: strengthStatus}); err != nil {
		t.Fatal(err)
	}
	archiveStatus := &healthtest.Status{Value: healthapi.Status{Ready: false}}
	if err := registry.Register(healthapi.Feature{Area: healthapi.AreaArchive, Status: archiveStatus}); err != nil {
		t.Fatal(err)
	}
	svc := newTestService(t, registry, nil)
	view, err := svc.render(t.Context(), uiRequest("en", "", ""))
	if err != nil {
		t.Fatal(err)
	}
	intake := rowByKey(t, view, "intake")
	if intake.Value != "1,250 ml" || intake.Subtitle != "Today" || intake.Action == nil {
		t.Fatalf("ready intake row: %+v", intake)
	}
	if intake.Action.ID != "open:intake" || intake.Action.Push == nil || intake.Action.Push.State != `{"page":"intake"}` {
		t.Fatalf("intake navigation: %+v", intake.Action)
	}
	if strength := rowByKey(t, view, "strength"); strength.Value != text("en", "status.unavailable") {
		t.Fatalf("failed status should be unavailable, got %+v", strength)
	}
	if archive := rowByKey(t, view, "archive"); archive.Value != text("en", "status.unavailable") {
		t.Fatalf("not-ready empty status must not look like zero: %+v", archive)
	}
	lang, now := intakeStatus.LastRequest()
	if lang != "en" || !now.Equal(fixedNow) {
		t.Fatalf("status request locale=%q now=%v", lang, now)
	}
}

func TestOpenActionFallsBackForOldClientsAndMissingPages(t *testing.T) {
	registry := healthapi.NewRegistry()
	page := &healthtest.Page{}
	if err := registry.Register(healthapi.Feature{Area: healthapi.AreaIntake, Page: page}); err != nil {
		t.Fatal(err)
	}
	svc := newTestService(t, registry, nil)

	result, err := svc.action(t.Context(), uiRequest("en", "", "open:intake"))
	if err != nil {
		t.Fatal(err)
	}
	if result.View == nil || !result.View.NoCache {
		t.Fatalf("open result: %+v", result)
	}
	renders, _ := page.Calls()
	if len(renders) != 1 || renders[0] != `{"page":"intake"}` {
		t.Fatalf("feature render states %v", renders)
	}

	missing, err := svc.action(t.Context(), uiRequest("en", "", "open:archive"))
	if err != nil {
		t.Fatal(err)
	}
	if missing.View == nil || missing.Toast != text("en", "toast.unavailable") {
		t.Fatalf("missing page: %+v", missing)
	}

	unknown, err := svc.action(t.Context(), uiRequest("en", "", "drink"))
	if err != nil {
		t.Fatal(err)
	}
	if unknown.Toast != text("en", "toast.unknown_action") {
		t.Fatalf("unknown home action: %+v", unknown)
	}
}

func TestInvalidStateHasLocalizedRecovery(t *testing.T) {
	svc := newTestService(t, nil, nil)
	view, err := svc.render(t.Context(), uiRequest("ja", `{"page":`, ""))
	if err != nil {
		t.Fatal(err)
	}
	if view.Title != text("ja", "unavailable.title") || view.State != "" {
		t.Fatalf("recovery view: %+v", view)
	}
	if buttonWithID(view, "home") == nil {
		t.Fatal("recovery page has no home action")
	}
	result, err := svc.action(t.Context(), uiRequest("ja", `{"page":`, "home"))
	if err != nil || result.View.Title != text("ja", "home.title") {
		t.Fatalf("home recovery: %+v %v", result, err)
	}
}

func TestFeatureViewKeepsRouteAndCannotDisableNoCache(t *testing.T) {
	registry := healthapi.NewRegistry()
	page := &healthtest.Page{RenderFn: func(context.Context, healthapi.PageRequest) (*wire.View, error) {
		return &wire.View{Title: "Intake", Sections: []wire.Section{{Items: []wire.Component{{Type: "text", Text: "x"}}}}}, nil
	}}
	if err := registry.Register(healthapi.Feature{Area: healthapi.AreaIntake, Page: page}); err != nil {
		t.Fatal(err)
	}
	svc := newTestService(t, registry, nil)
	state := `{"page":"intake","kind":"water"}`
	view, err := svc.render(t.Context(), uiRequest("en", state, ""))
	if err != nil {
		t.Fatal(err)
	}
	if !view.NoCache || view.State != state {
		t.Fatalf("state=%q no_cache=%v", view.State, view.NoCache)
	}

	oversized := &healthtest.Page{RenderFn: func(context.Context, healthapi.PageRequest) (*wire.View, error) {
		return &wire.View{State: strings.Repeat("x", healthapi.MaxStateBytes+1)}, nil
	}}
	if err := registry.Register(healthapi.Feature{Area: healthapi.AreaArchive, Page: oversized}); err != nil {
		t.Fatal(err)
	}
	_, err = svc.render(t.Context(), uiRequest("en", healthapi.StateForArea(healthapi.AreaArchive), ""))
	if !errors.Is(err, healthapi.ErrInvalidState) {
		t.Fatalf("oversized feature state: %v", err)
	}
}

func TestWriteGateFailsClosedBeforeFeatureAction(t *testing.T) {
	page := &healthtest.Page{WriteFn: func(action string) (healthapi.Capability, bool) {
		switch action {
		case "log", "undo":
			return healthapi.CapabilityIntakeWrite, true
		default:
			return "", false
		}
	}}
	registry := healthapi.NewRegistry()
	if err := registry.Register(healthapi.Feature{Area: healthapi.AreaIntake, Page: page}); err != nil {
		t.Fatal(err)
	}
	state := healthapi.StateForArea(healthapi.AreaIntake)
	denied := newTestService(t, registry, healthtest.Access{})
	_, err := denied.action(t.Context(), uiRequest("en", state, "log"))
	var wireErr *ext.Error
	if !errors.As(err, &wireErr) || wireErr.Code != wire.ErrorCodePermissionDenied {
		t.Fatalf("denied write: %v", err)
	}
	if _, actions := page.Calls(); len(actions) != 0 {
		t.Fatalf("denied action reached the feature: %v", actions)
	}

	if _, err := denied.action(t.Context(), uiRequest("en", state, "edit")); err != nil {
		t.Fatalf("read-only action should pass without a write grant: %v", err)
	}
	allowed := newTestService(t, registry, healthtest.Allow(healthapi.CapabilityIntakeWrite))
	if _, err := allowed.action(t.Context(), uiRequest("en", state, "log")); err != nil {
		t.Fatalf("allowed write: %v", err)
	}
	_, actions := page.Calls()
	if len(actions) != 2 || actions[0] != "edit" || actions[1] != "log" {
		t.Fatalf("forwarded actions %v", actions)
	}
}

func TestPageRenderSeesAccessBeforeDrawingWriteControls(t *testing.T) {
	canWrite := true
	page := &healthtest.Page{RenderFn: func(_ context.Context, req healthapi.PageRequest) (*wire.View, error) {
		canWrite = req.Can(healthapi.CapabilityIntakeWrite)
		view := healthtest.PageView("Intake")
		if canWrite {
			view.Sections[0].Items = append(view.Sections[0].Items, wire.Component{
				Type: "button", Title: "Record", Action: &wire.Action{ID: "log"},
			})
		}
		return view, nil
	}}
	registry := healthapi.NewRegistry()
	if err := registry.Register(healthapi.Feature{Area: healthapi.AreaIntake, Page: page}); err != nil {
		t.Fatal(err)
	}
	state := healthapi.StateForArea(healthapi.AreaIntake)

	denied := newTestService(t, registry, healthtest.Access{})
	view, err := denied.render(t.Context(), uiRequest("en", state, ""))
	if err != nil {
		t.Fatal(err)
	}
	if canWrite || buttonWithID(view, "log") != nil {
		t.Fatalf("denied render advertised a write action: canWrite=%v view=%+v", canWrite, view)
	}

	allowed := newTestService(t, registry, healthtest.Allow(healthapi.CapabilityIntakeWrite))
	view, err = allowed.render(t.Context(), uiRequest("en", state, ""))
	if err != nil {
		t.Fatal(err)
	}
	if !canWrite || buttonWithID(view, "log") == nil {
		t.Fatalf("allowed render did not receive access: canWrite=%v view=%+v", canWrite, view)
	}
}

func TestBackOnlyReturnsHomeAtTrueAreaRoot(t *testing.T) {
	page := &healthtest.Page{}
	registry := healthapi.NewRegistry()
	if err := registry.Register(healthapi.Feature{Area: healthapi.AreaIntake, Page: page}); err != nil {
		t.Fatal(err)
	}
	svc := newTestService(t, registry, healthtest.Allow(healthapi.CapabilityIntakeWrite))
	root := `{"page":"intake","kind":"water"}`
	result, err := svc.action(t.Context(), uiRequest("en", root, "back"))
	if err != nil || result.View == nil || result.View.Title != text("en", "home.title") {
		t.Fatalf("root back did not return home: %+v %v", result, err)
	}

	for _, state := range []string{
		`{"page":"intake","kind":"water","edit":true,"op":"op-1"}`,
		`{"page":"intake","kind":"water","panel":"items"}`,
		`{"page":"intake.settings"}`,
	} {
		beforeRenders, beforeActions := page.Calls()
		result, err = svc.action(t.Context(), uiRequest("en", state, "back"))
		if err != nil {
			t.Fatalf("child back %s: %v", state, err)
		}
		if result.View != nil && result.View.Title == text("en", "home.title") {
			t.Fatalf("child back %s was intercepted by home", state)
		}
		_, actions := page.Calls()
		if len(actions) != len(beforeActions)+1 || actions[len(actions)-1] != "back" {
			t.Fatalf("child back %s did not reach feature: before=%v after=%v renders=%v", state, beforeActions, actions, beforeRenders)
		}
	}
}

func TestNilFeatureViewIsAnErrorForRenderAndOpen(t *testing.T) {
	page := &healthtest.Page{RenderFn: func(context.Context, healthapi.PageRequest) (*wire.View, error) {
		return nil, nil
	}}
	registry := healthapi.NewRegistry()
	if err := registry.Register(healthapi.Feature{Area: healthapi.AreaIntake, Page: page}); err != nil {
		t.Fatal(err)
	}
	svc := newTestService(t, registry, nil)
	if _, err := svc.render(t.Context(), uiRequest("en", healthapi.StateForArea(healthapi.AreaIntake), "")); err == nil {
		t.Fatal("render accepted a nil view")
	}
	if _, err := svc.action(t.Context(), uiRequest("en", "", "open:intake")); err == nil {
		t.Fatal("open accepted a nil view")
	}
}

func TestHealthTimezoneValidationAndCalendarBoundaries(t *testing.T) {
	for _, name := range []string{"", "Local", "Not/A_Zone"} {
		if got := healthLocation(name); got != time.UTC {
			t.Fatalf("healthLocation(%q) = %v, want UTC", name, got)
		}
	}
	location := healthLocation("America/New_York")
	winter := time.Date(2026, time.January, 15, 12, 0, 0, 0, location)
	summer := time.Date(2026, time.July, 15, 12, 0, 0, 0, location)
	if _, offset := winter.Zone(); offset != -5*3600 {
		t.Fatalf("winter offset = %d, want -5h", offset)
	}
	if _, offset := summer.Zone(); offset != -4*3600 {
		t.Fatalf("DST summer offset = %d, want -4h", offset)
	}
	localEvening := time.Date(2026, time.December, 23, 20, 30, 0, 0, location)
	if localEvening.UTC().Day() != 24 {
		t.Fatalf("cross-day instant = %s, want UTC December 24", localEvening.UTC())
	}

	svc := newTestService(t, nil, nil)
	if _, err := svc.initialize(t.Context(), &ext.Init{InitializeParams: wire.InitializeParams{Hub: wire.HubInfo{Timezone: "America/New_York"}}}, nil); err != nil {
		t.Fatal(err)
	}
	if got := svc.currentLocation(); got.String() != "America/New_York" {
		t.Fatalf("initialized location = %v", got)
	}
}
