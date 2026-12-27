//go:build !assistant_shard || assistant_fleet

package assistant

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
)

// machineRedeployDevices records the shared devices-manager operation the app route and the assistant tool must use.
// An unavailable machine is refused by that operation before a deployment starts, just as Machine.startDeploy refuses it.
type machineRedeployDevices struct {
	*fleetDevs
	mu          sync.Mutex
	calls       []string
	started     []string
	results     map[string]error
	unavailable map[string]error
}

func (d *machineRedeployDevices) Redeploy(ctx context.Context, id string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.calls = append(d.calls, id)
	if err := d.unavailable[id]; err != nil {
		return err
	}
	d.started = append(d.started, id)
	return d.results[id]
}

func (d *machineRedeployDevices) startedIDs() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.started)
}

func newMachineRedeployService(t *testing.T, machines ...Device) (*Service, *machineRedeployDevices) {
	t.Helper()
	f := newFakeHub()
	f.devices = machines
	f.devicesFull = true
	d := &machineRedeployDevices{
		fleetDevs:   newFleetDevs(),
		results:     map[string]error{},
		unavailable: map[string]error{},
	}
	for _, machine := range machines {
		node := d.add(machine.ID, machine.Name)
		node.away = !machine.Online || !machine.Reachable
		if !machine.Online || !machine.Reachable {
			d.unavailable[machine.ID] = errors.New("machine is offline")
		}
	}
	s := newTestService(t, f)
	s.devs = d
	return s, d
}

func callMachineRedeploy(t *testing.T, s *Service, machine string) (string, error) {
	t.Helper()
	return runJSON(t, s, "supervising-conversation", "machine_redeploy", map[string]any{"machine": machine})
}

func TestMachineRedeployByIDAndExactName(t *testing.T) {
	for _, selector := range []string{"box-1", "Studio Mac"} {
		t.Run(selector, func(t *testing.T) {
			s, d := newMachineRedeployService(t, Device{ID: "box-1", Name: "Studio Mac", Online: true, Reachable: true})
			out, err := callMachineRedeploy(t, s, selector)
			if err != nil {
				t.Fatalf("redeploy %q: %v", selector, err)
			}
			if !strings.Contains(strings.ToLower(out), "success") || !strings.Contains(out, "box-1") || !strings.Contains(out, "Studio Mac") {
				t.Fatalf("the result does not read back a successful redeploy of the selected machine: %q", out)
			}
			if got := d.startedIDs(); !slices.Equal(got, []string{"box-1"}) {
				t.Fatalf("shared manager operation started deployments on %v, want only box-1", got)
			}
		})
	}
}
