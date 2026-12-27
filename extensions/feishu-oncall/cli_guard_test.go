package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func useCLIStub(t *testing.T, script string) {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "cli-stub")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nset -eu\n"+script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FEISHU_ONCALL_LARK_CLI_BIN", bin)
	t.Setenv("PERSONA_EXTENSION_DATA", t.TempDir())
	t.Setenv("PERSONA_EXTENSION_SANDBOXED", "1")
}

func TestCLIPrivateInputsAndEnvironment(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("TMPDIR", dir)
	t.Setenv("HOME", t.TempDir())
	seedLegacyDB(t, os.Getenv("HOME"))
	t.Setenv("HTTPS_PROXY", "https://proxy.example.com")
	t.Setenv("NODE_USE_ENV_PROXY", "1")
	t.Setenv("TEST_PRIVATE", "example-private")
	t.Setenv("NODE_OPTIONS", "example-private")
	t.Setenv("PERSONA_EXTENSION_SOCKET", "example-private")
	t.Setenv("LARK_CLI_CONFIG_DIR", dir)
	useCLIStub(t, `
[ "$HOME" = "$PERSONA_EXTENSION_DATA" ]
[ "$PERSONA_EXTENSION_SANDBOXED" = 1 ]
[ "$HTTPS_PROXY" = https://proxy.example.com ]
[ "$NODE_USE_ENV_PROXY" = 1 ]
[ "$LARK_CLI_CONFIG_DIR" = "$TMPDIR" ]
[ -z "${TEST_PRIVATE+x}${NODE_OPTIONS+x}${PERSONA_EXTENSION_SOCKET+x}" ]
case "$*" in *example-private*) exit 1 ;; esac
case "$*" in
  *"--params @params.json"*"--data -")
    grep -q example-private params.json
    grep -q example-private
    ;;
  *"--params -"|*"--data -") grep -q example-private ;;
  *) exit 1 ;;
esac
printf '{"ok":true,"data":{"result":"ok"}}'
`)
	bot := newFeishuBot(nil, defaultExtConfig(), nil)
	ctx := context.Background()
	params := map[string]string{"page_token": "example-private"}
	data := map[string]any{"content": "example-private"}
	for _, tt := range []struct {
		method string
		params map[string]string
		body   map[string]any
	}{{"GET", params, nil}, {"POST", nil, data}, {"POST", params, data}} {
		response, err := bot.larkAPI(ctx, tt.method, "/example", tt.params, tt.body)
		if err != nil || response["result"] != "ok" {
			t.Errorf("unsafe or missing CLI input for %s: %v", tt.method, err)
		}
	}
	ok, _, err := newCLIFeishuBridge().InviteBotToChat(ctx, "oc_example-private", "cli_example-private")
	if !ok || err != nil {
		t.Fatalf("unsafe invitation input: %v", err)
	}
	if files, err := os.ReadDir(dir); err != nil || len(files) != 0 {
		t.Fatal("request inputs survived CLI exit")
	}
}

func TestCLIFailuresNeverExposeOutput(t *testing.T) {
	for _, tt := range []struct {
		name   string
		script string
		want   error
	}{
		{"exit", `echo example-private >&2; echo example-private; exit 1`, errLarkFailed},
		{"not_json", `echo example-private`, errLarkInvalidJSON},
		{"envelope", `echo '{"ok":false,"error":{"message":"example-private"}}'`, errLarkRejected},
		{"code", `echo '{"code":"example-private"}'`, errLarkRejected},
	} {
		t.Run(tt.name, func(t *testing.T) {
			useCLIStub(t, tt.script)
			ctx := context.Background()
			bot := newFeishuBot(nil, defaultExtConfig(), nil)
			_, botErr := bot.larkAPI(ctx, "GET", "/example-private", nil, nil)
			_, userErr := newCLIFeishuBridge().GetChatInfo(ctx, "oc_example")
			for _, err := range []error{botErr, userErr} {
				if !errors.Is(err, tt.want) || strings.Contains(err.Error(), "example-private") {
					t.Fatalf("unexpected CLI failure: %v", err)
				}
			}
			bot.resolveBotIdentity(ctx)
			if status := bot.Status(); status.LastError == "" || strings.Contains(status.LastError, "example-private") {
				t.Fatal("unclassified or unsafe bot status")
			}
		})
	}
	t.Run("downloads", func(t *testing.T) {
		useCLIStub(t, `echo example-private >&2; exit 1`)
		bot := newFeishuBot(nil, defaultExtConfig(), nil)
		ctx := context.Background()
		_, botErr := bot.downloadChatImage(ctx, "om_example", "img_example", t.TempDir())
		_, userErr := newCLIFeishuBridge().DownloadMessageImage(ctx, "om_example", "img_example", t.TempDir())
		if botErr != errLarkFailed || userErr != errLarkFailed {
			t.Fatalf("unsafe download failure: %v %v", botErr, userErr)
		}
	})
	t.Run("consumer", func(t *testing.T) {
		useCLIStub(t, `
echo 'error example-private' >&2
echo '{"ok":false,"error":{"subtype":"failed_precondition","hint":"example-private"}}'
exit 2
`)
		bot := newFeishuBot(nil, defaultExtConfig(), nil)
		bot.stopped = false
		bot.runEventConsumerOnce(context.Background(), "im.message.receive_v1")
		if got := bot.Status().LastError; got == "" || strings.Contains(got, "example-private") {
			t.Fatal("unclassified or unsafe event error")
		}
		bot.runEventConsumerOnce(context.Background(), "card.action.trigger")
		if bot.cardHint == "" || strings.Contains(bot.cardHint, "example-private") {
			t.Fatal("unfiltered event hint")
		}
	})
}

func TestMemoryPrivateReplacementAndDirectoryChecks(t *testing.T) {
	if !defaultExtConfig().GroupMessagesOnly {
		t.Fatal("direct messages must require opt-in")
	}
	dir := t.TempDir()
	dest := filepath.Join(dir, "report.md")
	target := filepath.Join(dir, "other.md")
	if err := os.WriteFile(target, []byte("original"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, dest); err != nil {
		t.Fatal(err)
	}
	if err := atomicWriteFile(dest, "new"); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(target)
	if err != nil || string(got) != "original" {
		t.Fatal("replaced symlink target")
	}
	info, err := os.Lstat(dest)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 {
		t.Fatal("non-private replacement")
	}
	if err := atomicWriteFile(dir+"/.", "fail"); err == nil {
		t.Fatal("expected rename failure")
	}
	if files, err := os.ReadDir(dir); err != nil || len(files) != 2 {
		t.Fatal("temporary file left behind")
	}
	if err := os.Symlink(t.TempDir(), filepath.Join(dir, "memory")); err != nil {
		t.Fatal(err)
	}
	if ensureDataDirs(dir) == nil {
		t.Fatal("followed a linked memory directory")
	}
	shared := t.TempDir()
	if err := os.Chmod(shared, 0o777); err != nil {
		t.Fatal(err)
	}
	if ensureDataDirs(shared) == nil {
		t.Fatal("accepted shared writable storage")
	}
}

func TestCLIConfigDropsUnusedFields(t *testing.T) {
	const raw = `{"model":"old","worker_machine":"old","worker_model":"old","manage_process":true,"service_dir":"old","base_url":"old","exec_mode":"old","business_skills":"queue","knowledge_repo_dir":"notes"}`
	var cfg extConfig
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(b, &fields); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"model", "worker_machine", "worker_model", "manage_process", "service_dir", "base_url", "exec_mode"} {
		if _, ok := fields[key]; ok {
			t.Errorf("retained unused config key %q", key)
		}
	}
	if fields["business_skills"] != "queue" || fields["knowledge_repo_dir"] != "notes" {
		t.Fatal("dropped active routing fields")
	}
}
