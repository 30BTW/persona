package models

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// A launcher's field errors read in each language and keep the values they name.
func TestLauncherProviderErrorsInEachLanguage(t *testing.T) {
	neg, effort := -1, "turbo"
	modelList := []proto.ProviderModel{{ID: "m1", Efforts: []string{"high"}, DefaultEffort: "max"}}
	for _, c := range []struct {
		in       LauncherInput
		zh, en   string
		contains string
	}{
		{LauncherInput{TimeoutMS: &neg}, "超时不能是负数", "Timeout can’t be negative", ""},
		{LauncherInput{Effort: &effort}, "默认的思考档位 \"turbo\" 不支持", "Default thinking effort \"turbo\" isn’t supported", "low"},
		{LauncherInput{Models: &modelList}, "模型 m1 的默认思考档位不在它支持的档位里", "The default thinking effort of model m1 isn’t one it supports", ""},
	} {
		err := c.in.CheckProvider()
		if err == nil {
			t.Fatalf("%+v: no error", c.in)
		}
		zh, en := err.Error(), i18n.Localize(err, i18n.En)
		if !strings.HasPrefix(zh, c.zh) || !strings.HasPrefix(en, c.en) || !strings.Contains(en, c.contains) {
			t.Fatalf("zh %q / en %q", zh, en)
		}
	}
	if err := checkHeaders("X-Ok: 1\nbroken"); i18n.Localize(err, i18n.En) != "Header line 2 must be “Name: value”" {
		t.Fatalf("headers: %v", err)
	}
	if err := CheckEnv("A=1\nbroken"); i18n.Localize(err, i18n.En) != "Environment line 2 must be NAME=value, NAME made of letters, digits and _" {
		t.Fatalf("env: %v", err)
	}
	if err := CheckEnv(strings.Repeat("A=1\n", 51)); i18n.Localize(err, i18n.En) != "At most 50 environment variables" {
		t.Fatalf("env count: %v", err)
	}
}
