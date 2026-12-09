package proto

import (
	"slices"
	"testing"
)

// Hidden folders use the blocked folders' syntax: the same cleaning, validity and matcher.
func TestAgentDirPatterns(t *testing.T) {
	for in, want := range map[string]string{" ~/work/ ": "~/work", "/opt/b//": "/opt/b", "*botfarm*": "*botfarm*", "~/*": "~/*", "/opt/*": "/opt/*"} {
		if got, ok := CleanDirPattern(in); !ok || got != want {
			t.Errorf("clean %q = %q %v", in, got, ok)
		}
	}
	for _, everything := range []string{"", "~", "~/", "/", "//", "~/..", "*", "**", "*/", "/*", "/**", "//*/"} {
		if _, ok := CleanDirPattern(everything); ok {
			t.Errorf("%q covers everything", everything)
		}
	}
	rules := []HiddenAgentDir{{Pattern: "/work", Enabled: true}, {Pattern: "/off", Enabled: false}, {Pattern: "*botfarm*", Enabled: true}}
	patterns := HiddenAgentDirPatterns(rules)
	if !slices.Equal(patterns, []string{"/work", "*botfarm*"}) {
		t.Fatalf("enabled patterns %v", patterns)
	}
	for dir, want := range map[string]string{
		"/work/a/src": "/work", "/home/me/.bots/botfarm/workspaces/x": "*botfarm*", "/off/a": "", "/workshop": "",
	} {
		if got := DirPatternMatchedBy(dir, "/home/me", patterns); got != want {
			t.Errorf("%q matched by %q, want %q", dir, got, want)
		}
	}
	if got := ClaudeDirBlockedBy("/work/a", "", []string{"/work"}); got != DirPatternMatchedBy("/work/a", "", []string{"/work"}) {
		t.Fatal("the two lists match differently")
	}
	// Recursive "**" glob segments match zero or more nested directories (e.g. ephemeral automation workspaces).
	recPat := []string{"~/multica_workspaces_*/**/codex-home"}
	for _, tc := range []struct {
		dir  string
		want bool
	}{
		{"/home/me/multica_workspaces_1/codex-home", true},
		{"/home/me/multica_workspaces_1/ws1/codex-home", true},
		{"/home/me/multica_workspaces_1/ws1/issue-42/codex-home", true},
		{"/home/me/multica_workspaces_1/ws1/issue-42/codex-home/sessions", true},
		{"/home/me/multica_workspaces_1/ws1/other-home", false},
		{"/home/me/.codex", false},
	} {
		if got := DirPatternMatchedBy(tc.dir, "/home/me", recPat) != ""; got != tc.want {
			t.Errorf("recursive glob %q: got %v, want %v", tc.dir, got, tc.want)
		}
	}
	if _, ok := CleanDirPattern("~/**"); ok {
		t.Error("~/** covers everything under home and must be rejected")
	}
}

func TestCleanDirPatternRejectsRecursiveWildcardCatchAlls(t *testing.T) {
	for _, everything := range []string{
		"/**/**", "/**/*", "/*/**", "**/*", "**/**", "*/**",
		"//**//*//", "/a/../**/*",
		"~/**/**", "~/*/**", "~/**/*", "~/a/../**",
	} {
		if got, ok := CleanDirPattern(everything); ok {
			t.Errorf("CleanDirPattern(%q) = (%q, true), want rejected catch-all", everything, got)
		}
	}
	for in, want := range map[string]string{
		"~/*":         "~/*",
		"/opt/*":      "/opt/*",
		"/opt/**":     "/opt/**",
		"~/work/**":   "~/work/**",
		"/*/*":        "/*/*",
		"*botfarm*":   "*botfarm*",
		"/opt/a/../b": "/opt/a/../b",
	} {
		if got, ok := CleanDirPattern(in); !ok || got != want {
			t.Errorf("CleanDirPattern(%q) = (%q, %v), want (%q, true)", in, got, ok, want)
		}
	}
}

// A home reached through a link: either name of it is the same folder, in the dir and in the pattern.
func TestDirPatternMatchedOnLinkedHome(t *testing.T) {
	const home, real = "/home/me", "/data/home/me"
	for _, c := range []struct {
		dir, pattern, real string
		want               bool
	}{
		{"/data/home/me/.bots/botfarm/workspaces/x", "~/.bots/botfarm/*", real, true},
		{"/data/home/me/.bots/botfarm", "~/.bots/botfarm", real, true},
		{"/home/me/.bots/botfarm/w", "/data/home/me/.bots/botfarm", real, true},
		{"/data/home/me/.bots/botfarm/workspaces/x", "~/.bots/botfarm/*", "", false}, // the node never said
		{"/data/home/meow/.bots/botfarm/x", "~/.bots/botfarm/*", real, false},
		{"/data/home/me/code", "~/.bots/botfarm/*", real, false},
	} {
		if got := DirPatternMatchedOn(c.dir, home, c.real, []string{c.pattern}) != ""; got != c.want {
			t.Errorf("%q by %q (real %q) = %v", c.dir, c.pattern, c.real, got)
		}
	}
	for dir, want := range map[string]string{"/data/home/me": home, "/data/home/me/x/": "/home/me/x", "/data/home/meow": "/data/home/meow", "/opt": "/opt"} {
		if got := HomeNamed(dir, home, real); got != want {
			t.Errorf("HomeNamed(%q) = %q", dir, got)
		}
	}
}

func TestDirPatternMatchedWindowsNodePaths(t *testing.T) {
	const home = `C:\Users\me`
	patterns := []string{
		"~/work",
		"~/.automation/*",
		"~/multica_workspaces_*/**/codex-home",
		"*botfarm",
		"/opt/bots",
	}
	for _, tc := range []struct {
		dir  string
		want string
	}{
		{`C:\Users\me\work`, "~/work"},
		{`C:\Users\me\work\a\src`, "~/work"},
		{`c:/users/ME/WORK/sub/`, "~/work"},
		{`C:\Users\me\workshop`, ""},
		{`C:\Users\me\.automation\claude-a`, "~/.automation/*"},
		{`C:\Users\me\.automation\claude-a\nested`, "~/.automation/*"},
		{`C:\Users\me\.automation`, ""},
		{`C:\Users\me\multica_workspaces_1\codex-home`, "~/multica_workspaces_*/**/codex-home"},
		{`C:\Users\me\multica_workspaces_1\ws1\codex-home\sessions`, "~/multica_workspaces_*/**/codex-home"},
		{`C:\Users\me\multica_workspaces_1\ws1\other-home`, ""},
		{`C:\Users\me\my-botfarm\workspaces\x`, "*botfarm"},
		{`C:\Users\me\My-BotFarm\sub`, "*botfarm"},
		{`C:\opt\bots\sub`, ""},
		{`C:\`, ""},
	} {
		if got := DirPatternMatchedBy(tc.dir, home, patterns); got != tc.want {
			t.Errorf("DirPatternMatchedBy(%q, %q) = %q, want %q", tc.dir, home, got, tc.want)
		}
	}

	const uncHome = `\\server\share\users\me`
	for _, tc := range []struct {
		dir  string
		want string
	}{
		{`\\server\share\users\me\work\app`, "~/work"},
		{`\\SERVER\SHARE\Users\Me\Work`, "~/work"},
		{`\\server\share\users\me\workshop`, ""},
	} {
		if got := DirPatternMatchedBy(tc.dir, uncHome, []string{"~/work"}); got != tc.want {
			t.Errorf("DirPatternMatchedBy(%q, %q) = %q, want %q", tc.dir, uncHome, got, tc.want)
		}
	}

	// Linked/junctioned Windows home via DirPatternMatchedOn.
	const realHome = `D:\Users\me`
	for _, tc := range []struct {
		dir, pattern string
		want         bool
	}{
		{`D:\Users\me\.bots\botfarm\workspaces\x`, "~/.bots/botfarm/*", true},
		{`d:/users/me/.bots/botfarm`, "~/.bots/botfarm", true},
		{`C:\Users\me\.bots\botfarm\w`, `D:\Users\me\.bots\botfarm`, true},
		{`D:\Users\meow\.bots\botfarm\x`, "~/.bots/botfarm/*", false},
		{`D:\Users\me\code`, "~/.bots/botfarm/*", false},
	} {
		if got := DirPatternMatchedOn(tc.dir, home, realHome, []string{tc.pattern}) != ""; got != tc.want {
			t.Errorf("DirPatternMatchedOn(%q, %q, %q, [%q]) = %v, want %v", tc.dir, home, realHome, tc.pattern, got, tc.want)
		}
	}
}
