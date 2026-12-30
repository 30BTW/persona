package managerhost

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/healthhost"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

type fakeHealthDrainSource struct {
	report extmgr.ExtensionDrainReport
}

func (s fakeHealthDrainSource) DrainExtensions(context.Context, extmgr.ExtensionDrainRequest) extmgr.ExtensionDrainReport {
	return s.report
}

func (s fakeHealthDrainSource) ResumeExtensions(context.Context, []string) extmgr.ExtensionDrainReport {
	return s.report
}

func (s fakeHealthDrainSource) StartExtension(context.Context, string, string) error { return nil }

// The item says what became of a program that runs. A report without it is one of a program that does not run.
func TestHealthMigrationResumeUsesItemResultNotDrainedFlag(t *testing.T) {
	for name, tc := range map[string]struct {
		item  *extmgr.ExtensionDrainItem
		fails bool
	}{
		"resumed":     {&extmgr.ExtensionDrainItem{Result: wire.DrainResult{Resumed: true}}, false},
		"not resumed": {&extmgr.ExtensionDrainItem{}, true},
		"failed":      {&extmgr.ExtensionDrainItem{Result: wire.DrainResult{Resumed: true}, Error: "process failed"}, true},
		"not running": {nil, false},
	} {
		report := extmgr.ExtensionDrainReport{AllSafe: true}
		if tc.item != nil {
			tc.item.ID = wireids.ExtensionID(healthhost.ProviderID)
			report.Extensions = []extmgr.ExtensionDrainItem{{ID: "other", Error: "not ours"}, *tc.item}
		}
		err := healthMigrationDrain{source: fakeHealthDrainSource{report: report}}.ResumeLegacyHealth(t.Context())
		if (err != nil) != tc.fails {
			t.Errorf("%s: %v", name, err)
		}
	}
}

type fakeHealthInspectionSource struct {
	t        *testing.T
	snapshot *extwire.ExtensionDataSnapshot
}

func (s fakeHealthInspectionSource) InspectClaimedMigrationTarget(
	context.Context, modapi.ClaimedModuleContract) (db.HealthMigrationInstallation, error) {
	return db.HealthMigrationInstallation{}, nil
}

func (s fakeHealthInspectionSource) ExtensionDataSnapshot(
	_ context.Context, id, stateFile string, readState bool) (*extwire.ExtensionDataSnapshot, error) {
	if id != healthWaterExtensionID || stateFile != healthWaterStateFile {
		s.t.Errorf("unexpected Water request id=%q state=%q", id, stateFile)
	}
	if !readState {
		s.t.Error("Water preflight must read the persisted state")
	}
	return s.snapshot, nil
}

func (s fakeHealthInspectionSource) DisableExtensionData(http.ResponseWriter, *http.Request,
	string, string, string) bool {
	return true
}

const (
	healthWaterExtensionID = "water"
	healthWaterStateFile   = "water.json"
)

func TestHealthMigrationInspectorWiresExtensionDataSource(t *testing.T) {
	snapshot := &extwire.ExtensionDataSnapshot{
		StorageKey: "water-key", Version: "1.2.3", Enabled: true,
		Config: extwire.ExtensionConfigDocument(`{"goal_ml":2000}`), State: extwire.ExtensionStateDocument(`{"pending":true}`),
	}
	inspector := healthMigrationInspector{source: fakeHealthInspectionSource{t: t, snapshot: snapshot}}
	var _ healthhost.ExtensionDataSource = inspector

	water := healthhost.NewWaterExtensions(inspector)
	if water == nil {
		t.Fatal("WaterExtensions was not adapted from the manager data source")
	}
	extension, err := water.WaterExtension(t.Context(), true)
	if err != nil {
		t.Fatalf("WaterExtension: %v", err)
	}
	if extension == nil || extension.StorageKey != "water-key" || !extension.Enabled ||
		string(extension.State) != `{"pending":true}` {
		t.Fatalf("water snapshot = %+v", extension)
	}
}

type fakeMigrationProcess struct {
	calls  int
	err    error
	closed bool
}

func (p *fakeMigrationProcess) ConvertMigrationPage(context.Context, string, json.RawMessage) ([]db.HealthMigrationSeedOp, error) {
	p.calls++
	return nil, p.err
}

func (p *fakeMigrationProcess) Close() error {
	p.closed = true
	return nil
}

func TestHealthMigrationConverterRebuildsAfterCanceledRequest(t *testing.T) {
	var starts int
	var startCtx context.Context
	first := &fakeMigrationProcess{err: context.Canceled}
	second := &fakeMigrationProcess{}
	converter := &healthMigrationConverter{
		start: func(ctx context.Context, _ db.HealthMigrationTarget) (healthMigrationProcess, error) {
			starts++
			startCtx = ctx
			if starts == 1 {
				return first, nil
			}
			return second, nil
		},
	}

	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := converter.ConvertHealthLegacy(canceled, db.HealthMigrationTarget{}, db.HealthLegacyPage{Domain: "archive"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("first conversion error = %v, want canceled", err)
	}
	if !first.closed || converter.process != nil {
		t.Fatalf("dead process retained: closed=%v process=%v", first.closed, converter.process)
	}
	if startCtx.Err() != nil {
		t.Fatalf("process startup inherited request cancellation: %v", startCtx.Err())
	}

	if _, err := converter.ConvertHealthLegacy(t.Context(), db.HealthMigrationTarget{}, db.HealthLegacyPage{Domain: "archive"}); err != nil {
		t.Fatalf("rebuild conversion: %v", err)
	}
	if starts != 2 || second.calls != 1 {
		t.Fatalf("starts=%d second calls=%d", starts, second.calls)
	}

	if _, err := converter.ConvertHealthLegacy(t.Context(), db.HealthMigrationTarget{}, db.HealthLegacyPage{Domain: "archive"}); err != nil {
		t.Fatalf("cached process conversion: %v", err)
	}
	if starts != 2 || second.calls != 2 {
		t.Fatalf("process was restarted unnecessarily: starts=%d calls=%d", starts, second.calls)
	}
	if err := converter.Close(); err != nil || !second.closed || converter.process != nil {
		t.Fatalf("Close did not release process: err=%v closed=%v", err, second.closed)
	}
}

// What failed decides the owner's next step, and each step is worded in the owner's language.
func TestHealthMigrationConverterFailuresNameTheNextStep(t *testing.T) {
	rows := `{"workouts":[{"workout_id":"w1","report":"` + strings.Repeat("a", 2000) + `"}]}`
	broken := errors.New("fork/exec /home/me/.persona/extensions/health: exec format error")
	var logged strings.Builder
	convert := func(startErr, callErr error) error {
		converter := &healthMigrationConverter{logf: func(format string, args ...any) { fmt.Fprintf(&logged, format+"\n", args...) }, start: func(context.Context, db.HealthMigrationTarget) (healthMigrationProcess, error) {
			return &fakeMigrationProcess{err: callErr}, startErr
		}}
		_, err := converter.ConvertHealthLegacy(t.Context(), db.HealthMigrationTarget{}, db.HealthLegacyPage{Domain: "devices", Rows: json.RawMessage(rows)})
		return err
	}
	tooLarge := func(data string) error {
		return convert(nil, &rpc.Error{Code: "invalid_source", Message: "secret detail", Data: json.RawMessage(data)})
	}
	for name, c := range map[string]struct {
		err  error
		old  bool
		text string
	}{
		"old package":     {convert(nil, &rpc.Error{Code: "invalid_params", Message: "unsupported migration format"}), true, "先中止迁移"},
		"no such method":  {convert(nil, &rpc.Error{Code: "unknown_method", Message: "unknown method"}), true, "先中止迁移"},
		"large report":    {tooLarge(`{"workout_id":"w1","bytes":1025,"limit":1024}`), false, "训练 w1 的报告太大，交不过去：共 2 KB，上限 1 KB"},
		"unknown report":  {tooLarge(`{"workout_id":"/home/me","bytes":1025,"limit":1024}`), false, "有旧健康数据交不过去。"},
		"made-up size":    {tooLarge(`{"workout_id":"w1","bytes":9999999,"limit":1024}`), false, "有旧健康数据交不过去。"},
		"refused data":    {tooLarge(``), false, "有旧健康数据交不过去。"},
		"did not start":   {convert(broken, nil), false, "重试"},
		"stopped halfway": {convert(nil, io.EOF), false, "重试"},
	} {
		for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
			if text := i18n.Localize(c.err, lang) + c.err.Error(); strings.Contains(text, "/home/me") || strings.Contains(text, "secret") {
				t.Errorf("%s shows its cause: %s", name, text)
			}
		}
		if errors.Is(c.err, healthhost.ErrMigrationConverter) != c.old || !strings.Contains(i18n.Localize(c.err, i18n.ZhHans), c.text) {
			t.Errorf("%s = %q", name, i18n.Localize(c.err, i18n.ZhHans))
		}
	}
	if !errors.Is(convert(broken, nil), broken) || !errors.Is(convert(nil, io.EOF), io.EOF) {
		t.Error("the cause of a stopped converter is lost")
	}
	if text := logged.String(); !strings.Contains(text, broken.Error()) || !strings.Contains(text, "secret detail") || !strings.Contains(text, "unsupported migration format") {
		t.Errorf("the log lacks the causes: %s", text)
	}
}
