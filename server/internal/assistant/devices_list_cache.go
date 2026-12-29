package assistant

import (
	"context"
	"slices"

	"github.com/nwverse/persona/server/internal/assistant/devicelist"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/devices"
)

type devicesListReply struct {
	Devices     []Device    `json:"devices"`
	PhoneOnline bool        `json:"phone_online"`
	Apps        []ClientApp `json:"apps"`
}

type requestDeviceMemoKey = devicelist.MemoKey[devicesListReply]

var withCachedDevices, requestDevicesMemo = devicelist.WithCachedDevices, devicelist.MemoFrom[devicesListReply]

// withRequestDeviceMemo shares the first inventory read and memoizes settings for this request (#22794).
func withRequestDeviceMemo(ctx context.Context) context.Context {
	return devicelist.WithMemo[devicesListReply](models.WithSettingsMemo(ctx))
}

// withRequestDevices is ctx with a request's device memo seeded with devs (no hub list read).
func withRequestDevices(ctx context.Context, devs ...Device) context.Context {
	return devicelist.WithSeededMemo(ctx, devicesListReply{Devices: devs})
}

// withTaskViewMemo shares the hub's inventory, settings, and launcher views across task rows (#22219).
func withTaskViewMemo(ctx context.Context) context.Context {
	return models.WithLauncherViewMemo(withRequestDeviceMemo(withCachedDevices(ctx)))
}

// withoutRequestDeviceMemo keeps caller metadata for a launcher refresh while clearing read-only snapshots.
func withoutRequestDeviceMemo(ctx context.Context) context.Context {
	if requestDevicesMemo(ctx) == nil {
		return ctx
	}
	return context.WithValue(devicelist.WithoutMemo[devicesListReply](ctx), models.SettingsMemoKey{}, nil)
}

func (s *Service) invalidateDevicesList() {
	s.devicesList.Invalidate()
	s.todoListResponses.sessions.Invalidate("")
}

func (s *Service) fetchDevicesList(ctx context.Context) (devicesListReply, error) {
	var reply devicesListReply
	err := s.call(ctx, DeviceAll, DeviceDevicesList, map[string]any{}, &reply)
	if err != nil {
		s.logf("assistant: devices: %v", err)
	}
	return reply, err
}

func (s *Service) deviceInventoryWithErr(ctx context.Context) (devicesListReply, error) {
	return devicelist.ReadWithMemo(ctx, s.devicesList, s.fetchDevicesList)
}

func (s *Service) machineReachability(ctx context.Context) map[string]bool {
	reply, err := s.deviceInventoryWithErr(ctx)
	return devicelist.Reachability(reply.Devices, err)
}

func (s *Service) deviceInventory(ctx context.Context) devicesListReply {
	reply, _ := s.deviceInventoryWithErr(ctx)
	return reply
}

func (s *Service) deviceWithErr(ctx context.Context, id string) (Device, bool, error) {
	reply, err := s.deviceInventoryWithErr(ctx)
	return devicelist.Find(reply.Devices, id, err)
}

func (s *Service) resolveDeviceForTarget(ctx context.Context, id string) (Device, bool, error) {
	var local func(string) (devices.Summary, bool)
	if s.devs != nil {
		local = s.devs.Summary
	}
	return devicelist.Lookup(ctx, id, local, func(ctx context.Context) ([]Device, error) {
		reply, err := s.deviceInventoryWithErr(ctx)
		return reply.Devices, err
	})
}

// devicesAndPhone is the hub's machine inventory, phone connection, and app versions.
func (s *Service) devicesAndPhone(ctx context.Context) ([]Device, bool, []ClientApp) {
	reply := s.deviceInventory(ctx)
	return slices.Clone(reply.Devices), reply.PhoneOnline, slices.Clone(reply.Apps)
}
