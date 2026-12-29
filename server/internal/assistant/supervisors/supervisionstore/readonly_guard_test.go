package supervisionstore

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

type launchRecords struct {
	row              *db.CustodyRow
	readErr, saveErr error
	saved            []db.CustodyRow
}

func (r *launchRecords) Custody(context.Context, string, string) (*db.CustodyRow, error) {
	return r.row, r.readErr
}

func (r *launchRecords) PutCustody(_ context.Context, row db.CustodyRow) error {
	r.saved = append(r.saved, row)
	return r.saveErr
}

// Only the way a resumed session is held back changes in its record: a resume does not know its role, its checkout or
// who answers for it, and the next follow-up needs them (#46122).
func TestKeepReadonlyGuard(t *testing.T) {
	launch := func(capability, mode string) assistantwire.ResolvedLaunchWire {
		return assistantwire.ResolvedLaunchWire{
			Machine: "box", Runtime: "claude", LegacyLauncher: "claude", Capability: capability, ReadonlyMode: mode,
			LegacyMode: "plan", Preset: "auditor", Workdir: "/code/app", Todo: "todo_1",
		}
	}
	resumed := func(mode string) assistantwire.ResolvedLaunchWire {
		return assistantwire.ResolvedLaunchWire{Machine: "box", Runtime: "claude", Capability: "readonly", ReadonlyMode: mode}
	}
	for _, tc := range []struct {
		name             string
		stored           *assistantwire.ResolvedLaunchWire
		resumed          assistantwire.ResolvedLaunchWire
		readErr, saveErr error
		saves, logs      int
	}{
		{name: "instructions, then enforced", stored: new(launch("readonly", "prompt")), resumed: resumed("sandbox"), saves: 1},
		{name: "instructions throughout", stored: new(launch("readonly", "prompt")), resumed: resumed("prompt")},
		{name: "enforced throughout", stored: new(launch("readonly", "sandbox")), resumed: resumed("sandbox")},
		{name: "enforced by an older hub", stored: new(launch("readonly", "")), resumed: resumed("")},
		{name: "writable", stored: new(launch("full", "")), resumed: assistantwire.ResolvedLaunchWire{Runtime: "claude", Capability: "full"}},
		{name: "nothing recorded", resumed: resumed("sandbox")},
		{name: "unreadable", resumed: resumed("sandbox"), readErr: errors.New("down"), logs: 1},
		{name: "not saved", stored: new(launch("readonly", "prompt")), resumed: resumed("sandbox"), saveErr: errors.New("down"), saves: 1, logs: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := &launchRecords{readErr: tc.readErr, saveErr: tc.saveErr}
			if tc.stored != nil {
				raw, err := json.Marshal(tc.stored)
				if err != nil {
					t.Fatal(err)
				}
				st.row = &db.CustodyRow{
					ChildMachine: "box", ChildSession: "s1", ParentKind: db.CustodyParentAgent, ParentMachine: "box", ParentSession: "parent",
					Origin: "spawned", TodoID: "todo_1", ResolvedLaunch: raw,
				}
			}
			logs := 0
			KeepReadonlyGuard(t.Context(), st, "box", "s1", tc.resumed, func(string, ...any) { logs++ })
			if len(st.saved) != tc.saves || logs != tc.logs {
				t.Fatalf("%d saves and %d log lines, want %d and %d", len(st.saved), logs, tc.saves, tc.logs)
			}
			if tc.saves == 0 {
				return
			}
			var got assistantwire.ResolvedLaunchWire
			if err := json.Unmarshal(st.saved[0].ResolvedLaunch, &got); err != nil {
				t.Fatal(err)
			}
			if want := tc.stored.WithReadonlyMode("sandbox"); !reflect.DeepEqual(got, want) {
				t.Errorf("saved launch = %+v, want %+v", got, want)
			}
			st.saved[0].ResolvedLaunch = st.row.ResolvedLaunch
			if !reflect.DeepEqual(st.saved[0], *st.row) {
				t.Errorf("saved row = %+v, want the rest of %+v", st.saved[0], *st.row)
			}
		})
	}
}
