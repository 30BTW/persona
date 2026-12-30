package larkcli

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/i18n"
	adapter "github.com/nwverse/persona/server/internal/modules/lark/larkcli"
)

// writeIncrementalLoginFakeCLI creates a deterministic fake lark-cli that reads
// its auth status JSON from statusPath and logs every invocation's argv to
// argsLog. On `auth login`, if afterLoginStatusPath is non-empty and exists, it
// atomically copies that file onto statusPath before exiting 0 so tests can
// simulate incremental scope grants (or partial grants) across a single login.
func writeIncrementalLoginFakeCLI(t *testing.T, statusPath, afterLoginStatusPath, argsLog, releasePath string) string {
	t.Helper()
	script := filepath.Join(t.TempDir(), "fake-lark-cli-inc.sh")
	body := `#!/bin/sh
set -eu
printf '%s\n' "$*" >> "` + argsLog + `"
if [ "${1:-}" = "--profile" ]; then
  shift 2
fi
case "${1:-}" in
  --version)
    printf '%s\n' 'lark-cli version 1.0.99'
    exit 0
    ;;
  auth)
    if [ "${2:-}" = "login" ]; then
      printf '%s\n' 'Open https://accounts.feishu.cn/oauth/v1/device/verify?user_code=INC-5678&state=example'
      if [ -n "` + releasePath + `" ]; then
        while [ ! -e "` + releasePath + `" ]; do sleep 0.02; done
      fi
      if [ -n "` + afterLoginStatusPath + `" ] && [ -f "` + afterLoginStatusPath + `" ]; then
        cp "` + afterLoginStatusPath + `" "` + statusPath + `"
      fi
      exit 0
    fi
    cat "` + statusPath + `"
    exit 0
    ;;
  im)
    if [ "${2:-}" = "chats" ] && [ "${3:-}" = "get" ]; then
      printf '%s\n' '{"ok":true,"data":{"chat_id":"oc_example_group","name":"Example Group","chat_type":"group","chat_mode":"group"}}'
      exit 0
    fi
    printf '%s\n' '{"ok":true,"data":{}}'
    exit 0
    ;;
esac
printf '%s\n' '{"ok":true,"data":{}}'
`
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	return script
}

func authJSONWithScopes(brand string, scopes []string) string {
	return `{"appId":"cli_example","brand":"` + brand + `","identities":{"user":{"status":"ready","available":true,"openId":"ou_example_user","userName":"Example User","tokenStatus":"valid","scope":"` + strings.Join(scopes, " ") + `","expiresAt":"2030-01-08T12:00:00Z","refreshExpiresAt":"2030-01-15T12:00:00Z"}}}`
}

func TestLoginStepDefaultPreservesLeastPrivilege(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX fake lark-cli script requires /bin/sh")
	}
	dir := t.TempDir()
	statusPath := filepath.Join(dir, "status.json")
	argsLog := filepath.Join(dir, "args.log")
	if err := os.WriteFile(statusPath, []byte(authJSONWithScopes("feishu", adapter.ReadAsMeScopes)), 0o600); err != nil {
		t.Fatal(err)
	}
	bin := writeIncrementalLoginFakeCLI(t, statusPath, "", argsLog, "")
	now := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	c := &Connector{
		runner:  adapter.New(adapter.Config{Bin: bin, Profile: "example", Timeout: 2 * time.Second, Now: func() time.Time { return now }}),
		now:     func() time.Time { return now },
		profile: "example",
	}

	for _, values := range []map[string]string{nil, {}, {LoginValueExtraScopes: ""}} {
		p, err := c.LoginStep(context.Background(), "", values)
		if err != nil || p.Kind != connectorwire.PromptDeviceCode || p.Step != "device" || p.UserCode != "INC-5678" {
			t.Fatalf("start(%v) = (%+v, %v)", values, p, err)
		}
		done := waitForLogin(t, c)
		if !done.Done || done.Account != "Example User" || done.Error != "" {
			t.Fatalf("done(%v) = %+v", values, done)
		}
	}
	rawArgs, err := os.ReadFile(argsLog)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawArgs), adapter.SendAsUserScope) {
		t.Fatalf("default LoginStep unexpectedly requested %q:\n%s", adapter.SendAsUserScope, string(rawArgs))
	}
}

func TestLoginStepIncrementalSendAsUserRefreshesStatusAndUnlocksOutbound(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX fake lark-cli script requires /bin/sh")
	}
	dir := t.TempDir()
	statusPath := filepath.Join(dir, "status.json")
	afterPath := filepath.Join(dir, "after.json")
	argsLog := filepath.Join(dir, "args.log")
	readOnlyJSON := authJSONWithScopes("feishu", adapter.ReadAsMeScopes)
	withSendJSON := authJSONWithScopes("feishu", append(slices.Clone(adapter.ReadAsMeScopes), adapter.SendAsUserCompanionScope, adapter.SendAsUserScope))
	if err := os.WriteFile(statusPath, []byte(readOnlyJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(afterPath, []byte(withSendJSON), 0o600); err != nil {
		t.Fatal(err)
	}

	bin := writeIncrementalLoginFakeCLI(t, statusPath, afterPath, argsLog, "")
	now := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	c := &Connector{
		runner:  adapter.New(adapter.Config{Bin: bin, Profile: "example", Timeout: 2 * time.Second, Now: func() time.Time { return now }}),
		now:     func() time.Time { return now },
		profile: "example",
	}

	// Prime the auth status cache with the pre-login read-only scopes.
	ctx := connectorwire.WithPreferredOutboundIdentity(context.Background(), connectorwire.OutboundIdentityUser)
	if st := c.Status(ctx); st.State != connectorwire.StateOK {
		t.Fatalf("pre-login Status = %+v, want StateOK", st)
	}
	beforePrep, err := c.PrepareOutbound(ctx, connectorwire.OutboundPrepare{Channel: "larkcli", Target: "oc_example_group"})
	if err != nil {
		t.Fatalf("pre-login PrepareOutbound: %v", err)
	}
	if len(beforePrep.Options) < 2 || !beforePrep.Options[1].Disabled {
		t.Fatalf("expected user outbound option disabled before incremental auth: %+v", beforePrep.Options)
	}

	// Start incremental device-code login for im:message.send_as_user.
	p, err := c.LoginStep(ctx, "", map[string]string{LoginValueExtraScopes: adapter.SendAsUserScope})
	if err != nil || p.Kind != connectorwire.PromptDeviceCode || p.Step != "device" || p.UserCode != "INC-5678" {
		t.Fatalf("incremental start = (%+v, %v)", p, err)
	}
	done := waitForLogin(t, c)
	if !done.Done || done.Account != "Example User" || done.Error != "" {
		t.Fatalf("incremental done = %+v", done)
	}

	// Verify argv requested ReadAsMeScopes + im:message + im:message.send_as_user.
	rawArgs, err := os.ReadFile(argsLog)
	if err != nil {
		t.Fatal(err)
	}
	wantScopes := strings.Join(append(slices.Clone(adapter.ReadAsMeScopes), adapter.SendAsUserCompanionScope, adapter.SendAsUserScope), " ")
	if !strings.Contains(string(rawArgs), "auth login --scope "+wantScopes) {
		t.Fatalf("login args did not contain expected incremental scopes:\n%s", string(rawArgs))
	}

	// Auth cache must already reflect the freshly granted scope without advancing clock/TTL.
	afterPrep, err := c.PrepareOutbound(ctx, connectorwire.OutboundPrepare{Channel: "larkcli", Target: "oc_example_group"})
	if err != nil {
		t.Fatalf("post-login PrepareOutbound: %v", err)
	}
	if len(afterPrep.Options) < 2 || afterPrep.Options[1].OptionKey != "user" || afterPrep.Options[1].Disabled {
		t.Fatalf("expected user outbound option enabled immediately after incremental auth: %+v", afterPrep.Options)
	}
}

func TestLoginStepIncrementalReportsMissingPermissionWhenNotGranted(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX fake lark-cli script requires /bin/sh")
	}
	dir := t.TempDir()
	statusPath := filepath.Join(dir, "status.json")
	argsLog := filepath.Join(dir, "args.log")
	// Even after login completes, granted scopes still omit im:message and im:message.send_as_user.
	if err := os.WriteFile(statusPath, []byte(authJSONWithScopes("feishu", adapter.ReadAsMeScopes)), 0o600); err != nil {
		t.Fatal(err)
	}
	bin := writeIncrementalLoginFakeCLI(t, statusPath, "", argsLog, "")
	now := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	c := &Connector{
		runner:  adapter.New(adapter.Config{Bin: bin, Profile: "example", Timeout: 2 * time.Second, Now: func() time.Time { return now }}),
		now:     func() time.Time { return now },
		profile: "example",
	}

	for _, lang := range []i18n.Lang{"en", i18n.ZhHans, "ja"} {
		ctx := i18n.With(context.Background(), lang)
		if _, err := c.LoginStep(ctx, "", map[string]string{LoginValueExtraScopes: adapter.SendAsUserScope}); err != nil {
			t.Fatalf("lang=%s start err: %v", lang, err)
		}
		var prompt connectorwire.Prompt
		timer := time.NewTimer(2 * time.Second)
		ticker := time.NewTicker(10 * time.Millisecond)
		for {
			var err error
			prompt, err = c.LoginStep(ctx, "device", nil)
			if err != nil {
				timer.Stop()
				ticker.Stop()
				t.Fatalf("lang=%s poll err: %v", lang, err)
			}
			if prompt.Done || prompt.Error != "" {
				break
			}
			select {
			case <-ticker.C:
			case <-timer.C:
				timer.Stop()
				ticker.Stop()
				t.Fatalf("lang=%s login did not settle: %+v", lang, prompt)
			}
		}
		timer.Stop()
		ticker.Stop()

		if prompt.Done {
			t.Fatalf("lang=%s expected Done=false when requested scope was not granted: %+v", lang, prompt)
		}
		if !strings.Contains(prompt.Error, adapter.SendAsUserScope) {
			t.Fatalf("lang=%s error = %q, want mention of %q", lang, prompt.Error, adapter.SendAsUserScope)
		}
		if prompt.Link != "https://open.feishu.cn/app/cli_example/auth" {
			t.Fatalf("lang=%s Link = %q, want Feishu Open Platform auth URL", lang, prompt.Link)
		}
	}
}

func TestLoginStepRejectsDisallowedExtraScopesWithoutCancelingPendingLogin(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX fake lark-cli script requires /bin/sh")
	}
	dir := t.TempDir()
	statusPath := filepath.Join(dir, "status.json")
	argsLog := filepath.Join(dir, "args.log")
	releasePath := filepath.Join(dir, "release")
	if err := os.WriteFile(statusPath, []byte(authJSONWithScopes("feishu", adapter.ReadAsMeScopes)), 0o600); err != nil {
		t.Fatal(err)
	}
	bin := writeIncrementalLoginFakeCLI(t, statusPath, "", argsLog, releasePath)
	now := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	c := &Connector{
		runner:  adapter.New(adapter.Config{Bin: bin, Profile: "example", Timeout: 2 * time.Second, Now: func() time.Time { return now }}),
		now:     func() time.Time { return now },
		profile: "example",
	}

	// Start a legitimate blocking login first.
	if _, err := c.LoginStep(context.Background(), "", nil); err != nil {
		t.Fatalf("valid start failed: %v", err)
	}
	argsAfterValid, err := os.ReadFile(argsLog)
	if err != nil {
		t.Fatal(err)
	}

	// Disallowed requests must fail closed and must not spawn CLI or cancel the active login.
	for _, bad := range []string{
		"im:message:send_as_user",
		"--domain all",
		"im:message.send_as_user,evil:scope",
		" im:message.send_as_user ",
		"im:message.send_as_user\n--no-wait",
	} {
		p, err := c.LoginStep(context.Background(), "", map[string]string{LoginValueExtraScopes: bad})
		if !errors.Is(err, adapter.ErrDisallowedLoginScope) || p.Step != "" {
			t.Fatalf("LoginStep(%q) = (%+v, %v), want ErrDisallowedLoginScope", bad, p, err)
		}
	}

	argsAfterBad, err := os.ReadFile(argsLog)
	if err != nil {
		t.Fatal(err)
	}
	if string(argsAfterBad) != string(argsAfterValid) {
		t.Fatalf("disallowed LoginStep spawned lark-cli:\nbefore=%q\nafter=%q", string(argsAfterValid), string(argsAfterBad))
	}

	// Release the active legitimate login and confirm it still completes cleanly.
	if err := os.WriteFile(releasePath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	done := waitForLogin(t, c)
	if !done.Done || done.Account != "Example User" {
		t.Fatalf("pending login should still complete after rejected attempt: %+v", done)
	}
}

func TestLoginStepIncrementalReportsMissingCompanionImMessageScope(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX fake lark-cli script requires /bin/sh")
	}
	dir := t.TempDir()
	statusPath := filepath.Join(dir, "status.json")
	argsLog := filepath.Join(dir, "args.log")
	// Granted im:message.send_as_user without the companion im:message scope.
	partial := append(slices.Clone(adapter.ReadAsMeScopes), adapter.SendAsUserScope)
	if err := os.WriteFile(statusPath, []byte(authJSONWithScopes("feishu", partial)), 0o600); err != nil {
		t.Fatal(err)
	}
	bin := writeIncrementalLoginFakeCLI(t, statusPath, "", argsLog, "")
	now := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	c := &Connector{
		runner:  adapter.New(adapter.Config{Bin: bin, Profile: "example", Timeout: 2 * time.Second, Now: func() time.Time { return now }}),
		now:     func() time.Time { return now },
		profile: "example",
	}

	ctx := i18n.With(context.Background(), "en")
	if _, err := c.LoginStep(ctx, "", map[string]string{LoginValueExtraScopes: adapter.SendAsUserScope}); err != nil {
		t.Fatalf("start err: %v", err)
	}
	var prompt connectorwire.Prompt
	timer := time.NewTimer(2 * time.Second)
	ticker := time.NewTicker(10 * time.Millisecond)
	for {
		var err error
		prompt, err = c.LoginStep(ctx, "device", nil)
		if err != nil {
			timer.Stop()
			ticker.Stop()
			t.Fatalf("poll err: %v", err)
		}
		if prompt.Done || prompt.Error != "" {
			break
		}
		select {
		case <-ticker.C:
		case <-timer.C:
			timer.Stop()
			ticker.Stop()
			t.Fatalf("login did not settle: %+v", prompt)
		}
	}
	timer.Stop()
	ticker.Stop()

	if prompt.Done {
		t.Fatalf("expected Done=false when companion im:message scope was not granted: %+v", prompt)
	}
	if !strings.Contains(prompt.Error, adapter.SendAsUserCompanionScope) {
		t.Fatalf("error = %q, want mention of %q", prompt.Error, adapter.SendAsUserCompanionScope)
	}
}
