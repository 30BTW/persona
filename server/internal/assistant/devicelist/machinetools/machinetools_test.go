package machinetools_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/devicelist/machinetools"
	"github.com/nwverse/persona/server/internal/assistant/placement"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
)

// fleet is the computers a test has and what the tools asked of them.
type fleet struct {
	devices    []assistantwire.Device
	incomplete bool
	listErr    error
	fails      error
	redeployed []string
	dropped    int
	catalogOf  []string
}

func (f *fleet) Redeploy(_ context.Context, id string) error {
	f.redeployed = append(f.redeployed, id)
	return f.fails
}

func (f *fleet) tools(can bool) platformtest.ToolCaller {
	return platformtest.RegisterTools(machinetools.NewModule(machinetools.Ports{
		Snapshots: func(context.Context) ([]placement.ResourceSnapshot, bool, int, error) {
			facts := placement.NewMachineFacts("box-1", "Studio", placement.UnknownFact("off"))
			return []placement.ResourceSnapshot{placement.NewResourceSnapshot(facts, assistantwire.MachineResourceSummary{}, assistantwire.Device{}, nil)}, true, 2, f.listErr
		},
		Recommend: func(_ context.Context, snaps []placement.ResourceSnapshot) []assistantwire.MachinePlacementRecommendation {
			return make([]assistantwire.MachinePlacementRecommendation, 0, len(snaps))
		},
		LaunchCatalog: func(_ context.Context, machine string) []assistantwire.LaunchCatalogMachine {
			f.catalogOf = append(f.catalogOf, machine)
			return []assistantwire.LaunchCatalogMachine{}
		},
		Devices: func(context.Context) ([]assistantwire.Device, bool, error) {
			return f.devices, !f.incomplete, f.listErr
		},
		Redeployer: func() machinetools.Redeployer {
			if !can {
				return nil
			}
			return f
		},
		Redeployed: func() { f.dropped++ },
	}))
}

func TestList(t *testing.T) {
	f := &fleet{}
	call := f.tools(true)
	for _, args := range []string{``, `{}`, `{"detail":" "}`} {
		text, err := call(t.Context(), "", "", "machines_list", args)
		if err != nil || !strings.HasPrefix(text, `{"complete":true,"excluded_count":2,"machines":[{`) || !strings.HasSuffix(text, `],"recommendations":[]}`) {
			t.Fatalf("%q: %s %v", args, text, err)
		}
	}
	text, err := call(t.Context(), "", "", "machines_list", `{"detail":" launch ","machine_id":" box-1 "}`)
	if err != nil || text != `{"detail":"launch","computers":[]}` || !slices.Equal(f.catalogOf, []string{"box-1"}) {
		t.Fatalf("launch: %s %v, asked %q", text, err, f.catalogOf)
	}
	for args, want := range map[string]string{`{"detail":"all"}`: `unsupported machines_list detail "all" (supported: "launch")`, `[]`: "invalid machines_list arguments: "} {
		if _, err := call(t.Context(), "", "", "machines_list", args); err == nil || !strings.HasPrefix(err.Error(), want) {
			t.Errorf("%s: %v", args, err)
		}
	}
	f.listErr = errors.New("down")
	if _, err := call(t.Context(), "", "", "machines_list", `{}`); !errors.Is(err, f.listErr) {
		t.Errorf("a list that failed: %v", err)
	}
}

func TestRedeploySelectsOneComputer(t *testing.T) {
	studio, other := assistantwire.Device{ID: "box-1", Name: "Studio Mac"}, assistantwire.Device{ID: "box-2", Name: "Studio Mac"}
	for _, tc := range []struct {
		name, selector string
		devices        []assistantwire.Device
		incomplete     bool
		cannot         bool
		want           string // the error, "" when it is redeployed
	}{
		{name: "by id", selector: "box-1", devices: []assistantwire.Device{studio, other}},
		{name: "by its exact name", selector: " Studio Mac ", devices: []assistantwire.Device{studio}},
		{name: "by id in an incomplete list", selector: "box-1", devices: []assistantwire.Device{studio}, incomplete: true},
		{name: "by name in an incomplete list", selector: "Studio Mac", devices: []assistantwire.Device{studio}, incomplete: true, want: "machine list is incomplete; use a machine ID"},
		{name: "none", selector: " ", want: "machine is required"},
		{name: "unknown", selector: "missing", devices: []assistantwire.Device{studio}, want: `no machine "missing"`},
		{name: "a name two have", selector: "Studio Mac", devices: []assistantwire.Device{studio, other}, want: `machine name "Studio Mac" is ambiguous; use its ID`},
		{name: "the name in another case", selector: "studio mac", devices: []assistantwire.Device{studio}, want: `no machine "studio mac"`},
		{name: "the caller's own", selector: "here", devices: []assistantwire.Device{{ID: "here"}}, want: "cannot redeploy the machine running this conversation; call this tool from another machine"},
		{name: "no manager that can", selector: "box-1", devices: []assistantwire.Device{studio}, cannot: true, want: "machine redeployment is unavailable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &fleet{devices: tc.devices, incomplete: tc.incomplete}
			text, err := f.tools(!tc.cannot)(t.Context(), "here", "conversation", "machine_redeploy", `{"machine":"`+tc.selector+`"}`)
			if tc.want == "" {
				if err != nil || text != "Redeploy of Studio Mac (box-1) was successful." || !slices.Equal(f.redeployed, []string{"box-1"}) || f.dropped != 1 {
					t.Fatalf("%q %v, redeployed %v, dropped %d", text, err, f.redeployed, f.dropped)
				}
				return
			}
			if err == nil || err.Error() != tc.want || len(f.redeployed) != 0 || f.dropped != 0 {
				t.Fatalf("%q %v, redeployed %v", text, err, f.redeployed)
			}
		})
	}
}

func TestRedeployThatFailsKeepsWhatIsRemembered(t *testing.T) {
	f := &fleet{devices: []assistantwire.Device{{ID: "box-1"}}, fails: errors.New("copy failed: no space left")}
	if _, err := f.tools(true)(t.Context(), "here", "", "machine_redeploy", `{"machine":"box-1"}`); !errors.Is(err, f.fails) || f.dropped != 0 {
		t.Fatalf("%v, dropped %d", err, f.dropped)
	}
	f.listErr = errors.New("hub down")
	if _, err := f.tools(true)(t.Context(), "here", "", "machine_redeploy", `{"machine":"box-1"}`); err == nil || err.Error() != "machine list unavailable: hub down" {
		t.Fatal(err)
	}
}

func TestRedeployRequiresOneSelector(t *testing.T) {
	var schema struct {
		Properties map[string]json.RawMessage `json:"properties"`
		Required   []string                   `json:"required"`
	}
	raw := prompts.Tool("machine_redeploy").InputSchema
	if err := json.Unmarshal(raw, &schema); err != nil {
		t.Fatal(err)
	}
	if _, ok := schema.Properties["machine"]; !ok || !slices.Contains(schema.Required, "machine") {
		t.Fatalf("machine_redeploy must require one machine selector: %s", raw)
	}
}

func TestListIncludesMacBrowserLoginWindowFact(t *testing.T) {
	call := platformtest.RegisterTools(machinetools.NewModule(machinetools.Ports{
		Snapshots: func(context.Context) ([]placement.ResourceSnapshot, bool, int, error) {
			facts := placement.NewMachineFacts("mac-1", "Studio Mac", placement.UnknownFact("off"))
			var sum assistantwire.MachineResourceSummary
			placement.RecordPlatform(&facts, &sum, assistantwire.Device{ID: "mac-1", Reachable: true, BrowserDesktop: "away"}, nil, nil)
			return []placement.ResourceSnapshot{placement.NewResourceSnapshot(facts, sum, assistantwire.Device{ID: "mac-1"}, nil)}, true, 0, nil
		},
		Recommend: func(_ context.Context, snaps []placement.ResourceSnapshot) []assistantwire.MachinePlacementRecommendation {
			return make([]assistantwire.MachinePlacementRecommendation, 0, len(snaps))
		},
	}))
	text, err := call(t.Context(), "", "", "machines_list", `{}`)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, `"browser_desktop":{"value":"away","reason":"no one is logged in to this Mac's desktop (login window)`) ||
		strings.Contains(strings.ToLower(text), "automatic login") {
		t.Fatalf("machines_list output missing login window fact: %s", text)
	}
}
