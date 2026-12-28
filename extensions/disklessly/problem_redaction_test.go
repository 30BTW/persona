package main

import (
	"strings"
	"testing"
)

func TestSSHProblemRedactsHubHomePath(t *testing.T) {
	noSandbox(t)
	fakeHome := t.TempDir()
	t.Setenv("HOME", fakeHome)
	t.Setenv("USERPROFILE", fakeHome)
	m := &Machine{ID: "box", Host: "box", Name: "box", Enabled: true}
	raw := "SSH 连接 box 失败：Bad owner or permissions on " + fakeHome + "/.ssh/config"
	p := sshProblem(m, raw)
	for _, field := range []struct{ name, text string }{
		{"reason", p.Reason},
		{"next", p.Next},
		{"command", p.Command},
		{"raw", p.Raw},
	} {
		if strings.Contains(field.text, fakeHome) {
			t.Fatalf("%s leaked the hub home path: %q", field.name, field.text)
		}
	}
	if !strings.Contains(p.Reason, "~/.ssh/config") || !strings.Contains(p.Command, "~/.ssh/config") {
		t.Fatalf("redacted path missing: reason=%q command=%q", p.Reason, p.Command)
	}
	if !strings.Contains(p.Raw, "~/.ssh/config") {
		t.Fatalf("raw lost the redacted path: %q", p.Raw)
	}
}

func TestErrorTextRedactsHubHomePath(t *testing.T) {
	fakeHome := t.TempDir()
	t.Setenv("HOME", fakeHome)
	t.Setenv("USERPROFILE", fakeHome)
	raw := "open " + fakeHome + "/.config/persona/secret: permission denied"
	err := rawError("读写设置没有成功", raw)
	msg, detail := humanizeErr(err)
	if strings.Contains(msg, fakeHome) || strings.Contains(detail, fakeHome) {
		t.Fatalf("error text leaked the hub home path: msg=%q detail=%q", msg, detail)
	}
	if !strings.Contains(detail, "~/.config/persona/secret") {
		t.Fatalf("redacted detail missing: %q", detail)
	}
	if got, _ := humanize("stat " + fakeHome + "/.ssh/config: no such file"); strings.Contains(got, fakeHome) || !strings.Contains(got, "~/.ssh/config") {
		t.Fatalf("humanize leaked or lost path: %q", got)
	}
	if got := toolErrorText(err); strings.Contains(got, fakeHome) || !strings.Contains(got, "~/.config/persona/secret") {
		t.Fatalf("tool error text leaked or lost path: %q", got)
	}
	if got := redactHomePath("failed at " + fakeHome); got != "failed at ~" {
		t.Fatalf("home at end not redacted: %q", got)
	}
	nested := "/opt" + fakeHome + "/file"
	if got := redactHomePath(nested); got != nested {
		t.Fatalf("longer path containing the home prefix was changed: %q", got)
	}
	for _, sibling := range []string{fakeHome + "数据", fakeHome + "+work", fakeHome + ".bak"} {
		if got := redactHomePath("failed at " + sibling); got != "failed at "+sibling {
			t.Fatalf("longer sibling path %q was redacted: %q", sibling, got)
		}
	}
}

func TestSessionRunDetailErrorRedactsHubHomePath(t *testing.T) {
	fakeHome := t.TempDir()
	t.Setenv("HOME", fakeHome)
	t.Setenv("USERPROFILE", fakeHome)
	o := sessionRunOutcome{
		ran: true, exitCode: 2,
		report: &sessionReport{OK: false, Error: &cliError{Name: "EX_CONFIG", Message: "no backend configured at " + fakeHome + "/.config/disklessly"}},
	}
	err := o.err()
	if err == nil {
		t.Fatal("no-backend run did not fail")
	}
	msg, raw := humanizeErr(err)
	if strings.Contains(msg, fakeHome) || strings.Contains(raw, fakeHome) {
		t.Fatalf("session detail error leaked the hub home path: msg=%q raw=%q", msg, raw)
	}
	if !strings.Contains(raw, "~/.config/disklessly") {
		t.Fatalf("session detail error lost the redacted path: %q", raw)
	}
}

func TestLocalJobErrorPrefixRedactsHubHomePath(t *testing.T) {
	fakeHome := t.TempDir()
	t.Setenv("HOME", fakeHome)
	t.Setenv("USERPROFILE", fakeHome)
	err := rawError("从 "+fakeHome+"/.local/opt 复制安装失败：SSH 连接 box 失败：Connection timed out", "")
	msg, _ := humanizeErrFor(&Machine{ID: "local", IsLocal: true}, err)
	if strings.Contains(msg, fakeHome) {
		t.Fatalf("local job error prefix leaked the hub home path: %q", msg)
	}
	if !strings.Contains(msg, "~/.local/opt") {
		t.Fatalf("local job error prefix lost the redacted path: %q", msg)
	}
}
