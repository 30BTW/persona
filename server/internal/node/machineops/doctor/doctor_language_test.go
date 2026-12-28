package doctor_test

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/extension/sandbox"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/machineops/doctor"
)

func TestDoctorCommandErrorsSpeakTerminalLanguage(t *testing.T) {
	for _, tc := range []struct {
		name   string
		env    map[string]string
		expect string
	}{
		{name: "English", env: map[string]string{"PERSONA_LANG": "en"}, expect: "node doctor does not accept positional arguments"},
		{name: "Chinese", env: map[string]string{"PERSONA_LANG": "zh-Hans"}, expect: "node doctor 不接受位置参数"},
		{name: "Japanese", env: map[string]string{"PERSONA_LANG": "ja"}, expect: "node doctorは位置引数を受け付けません"},
		{name: "unknown falls back to English", env: map[string]string{"PERSONA_LANG": "fr"}, expect: "node doctor does not accept positional arguments"},
		{name: "POSIX locale", env: map[string]string{"LANG": "en_US.UTF-8"}, expect: "node doctor does not accept positional arguments"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, key := range i18n.TerminalEnv {
				t.Setenv(key, "")
			}
			for key, value := range tc.env {
				t.Setenv(key, value)
			}
			var out strings.Builder
			_, err := doctor.RunCommand(context.Background(), []string{"extra"}, &out, func() (doctor.Options, error) {
				t.Fatal("defaults must not be called for invalid args")
				return doctor.Options{}, nil
			}, nil)
			if err == nil || err.Error() != tc.expect {
				t.Fatalf("error = %v, want %q", err, tc.expect)
			}
		})
	}
}

func TestRunCommandPreflightChildAndJSONMode(t *testing.T) {
	var childArgs []string
	var childOut strings.Builder
	failed, err := doctor.RunCommand(context.Background(), []string{"--preflight-child", "a", "b"}, &childOut, func() (doctor.Options, error) {
		t.Fatal("defaults must not be called in preflight-child mode")
		return doctor.Options{}, nil
	}, func(args []string, out io.Writer) {
		childArgs = args
		_, _ = io.WriteString(out, "ok")
	})
	if failed || err != nil || strings.Join(childArgs, ",") != "a,b" || childOut.String() != "ok" {
		t.Fatalf("preflight child: failed=%v err=%v args=%v out=%q", failed, err, childArgs, childOut.String())
	}

	for _, key := range i18n.TerminalEnv {
		t.Setenv(key, "")
	}
	t.Setenv("PERSONA_LANG", "en")
	var jsonOut strings.Builder
	dir := t.TempDir()
	_, err = doctor.RunCommand(context.Background(), []string{"--json"}, &jsonOut, func() (doctor.Options, error) {
		return doctor.Options{
			Dir:             dir,
			Bin:             filepath.Join(dir, "personad"),
			NodeSock:        filepath.Join(dir, "missing.sock"),
			RuntimeSock:     filepath.Join(dir, "r.sock"),
			ClaudeConfigDir: t.TempDir(),
			GenerateFiles:   func(_, _ string) ([]doctor.GeneratedFile, error) { return nil, nil },
			WriteFiles:      func(_ string, _ []doctor.GeneratedFile) error { return nil },
			SandboxOn:       func(string) (bool, string) { return false, "" },
			SandboxProbe:    func() sandbox.Support { return sandbox.Support{OS: "linux", Why: "no bwrap"} },
			ReadSandboxStatus: func(string) map[string]doctor.SandboxStatus {
				return map[string]doctor.SandboxStatus{}
			},
		}, nil
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	var rep doctor.Report
	if err := json.Unmarshal([]byte(jsonOut.String()), &rep); err != nil {
		t.Fatalf("invalid json: %v\n%s", err, jsonOut.String())
	}
	// JSON output keeps legacy zh-Hans wording even under English terminal locale.
	if rep.Checks[0].Name != "node.sock" || rep.Checks[0].Detail != i18n.T(i18n.Default, "node-doctor.socket_missing") {
		t.Fatalf("json check = %+v, want legacy default wording", rep.Checks[0])
	}
}

func TestCheckAgentSandboxLocalizesStructuredReasonAndKeepsLegacyVerbatim(t *testing.T) {
	probeReason := sandbox.NewStatusReason("extension-status.sandbox_no_bwrap", nil)
	c := doctor.CheckAgentSandbox(
		t.TempDir(),
		i18n.En,
		func(string) (bool, string) { return false, "" },
		func() sandbox.Support {
			return sandbox.Support{OS: "linux", Why: probeReason.Error(), Reason: probeReason}
		},
		func(string) map[string]doctor.SandboxStatus { return map[string]doctor.SandboxStatus{} },
	)
	if !strings.Contains(c.Detail, probeReason.Text(i18n.En)) {
		t.Fatalf("live probe reason not localized: %+v", c)
	}

	legacyWhy := i18n.T(i18n.Default, "extension-status.sandbox_no_bwrap")
	c = doctor.CheckAgentSandbox(
		t.TempDir(),
		i18n.En,
		func(string) (bool, string) { return true, "file" },
		func() sandbox.Support { return sandbox.Support{OS: "darwin", SandboxExec: true} },
		func(string) map[string]doctor.SandboxStatus {
			return map[string]doctor.SandboxStatus{
				"pane": {
					At:          time.Unix(1700000000, 0),
					AgentStatus: sandbox.AgentStatus{State: sandbox.AgentSkipped, Why: legacyWhy},
				},
			}
		},
	)
	if c.Status != doctor.DoctorWarn || !strings.Contains(c.Detail, legacyWhy) {
		t.Fatalf("legacy opaque why changed: %+v", c)
	}
}

func TestExtensionHookOwnerRespectsOwnsPredicate(t *testing.T) {
	dataDir := t.TempDir()
	pkgDir := filepath.Join(dataDir, "node-plugins", "approver", "1.4.0")
	binDir := filepath.Join(pkgDir, "bin")
	if err := os.MkdirAll(binDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, "node-plugins", "approver", ".persona-node"), []byte("1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pkgDir, ".persona-digest"), []byte(strings.Repeat("ab", 32)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pkgDir, "persona-extension.json"), []byte(`{"id":"approver","name":"Example Approver"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	prog := filepath.Join(binDir, "approve-hook")
	if err := os.WriteFile(prog, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := doctor.ExtensionHookOwner(dataDir, prog, nil); got != "Example Approver" {
		t.Fatalf("default owner = %q, want Example Approver", got)
	}
	if got := doctor.ExtensionHookOwner(dataDir, prog, func(_, _ string) bool { return false }); got != "" {
		t.Fatalf("rejected owner = %q, want empty", got)
	}
}
